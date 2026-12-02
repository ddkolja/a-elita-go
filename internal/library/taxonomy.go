package library

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// redirect — 303 на другой маршрут (RedirectResponse).
type redirect string

// scanAll — общий цикл по строкам (пустой результат → [] не null).
func scanAll[T any](ctx context.Context, pool *pgxpool.Pool, query string, dst *[]T, cols func(*T) []any, args ...any) error {
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	*dst = []T{}
	for rows.Next() {
		var v T
		if err := rows.Scan(cols(&v)...); err != nil {
			return err
		}
		*dst = append(*dst, v)
	}
	return rows.Err()
}

// visibleDocumentTx — visibleDocument внутри транзакции.
func (d Deps) visibleDocumentTx(ctx context.Context, tx pgx.Tx, r *http.Request, tenant int64, firms []int64) (*documentRow, error) {
	row, err := visibleDocumentQ(ctx, queryer{q: tx}, r, tenant, firms)
	if err != nil {
		return nil, err
	}
	return row, nil
}

// visibleDocument — routes.py:352: документ + файл, 404 если недоступен.
func (d Deps) visibleDocument(ctx context.Context, r *http.Request, tenant int64, firms []int64) (*documentRow, error) {
	return visibleDocumentQ(ctx, queryer{q: d.Pool}, r, tenant, firms)
}

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type queryer struct{ q queryRower }

func visibleDocumentQ(ctx context.Context, q queryer, r *http.Request, tenant int64, firms []int64) (*documentRow, error) {
	id, err := pathUUID(r, "document_id")
	if err != nil {
		return nil, err
	}
	row := &documentRow{}
	err = q.q.QueryRow(ctx, `SELECT d.id,d.tenant_id,d.firm_id,d.file_id,d.title,d.kind,d.received_at,d.document_date,d.reporting_period,
		d.processing_status,d.description,d.created_at,d.updated_at,d.period_source,d.needs_review,
		f.storage_key,f.original_name,f.mime_type,f.byte_size,f.sha256
		FROM document_records d JOIN stored_files f ON f.tenant_id = d.tenant_id AND f.id = d.file_id
		WHERE d.id = $1 AND d.tenant_id = $2 AND d.firm_id = ANY($3)`, id, tenant, firms).
		Scan(&row.ID, &row.TenantID, &row.FirmID, &row.FileID, &row.Title, &row.Kind, &row.ReceivedAt, &row.DocumentDate, &row.ReportingPeriod,
			&row.ProcessingStatus, &row.Description, &row.CreatedAt, &row.UpdatedAt, &row.PeriodSource, &row.NeedsReview,
			&row.StorageKey, &row.OriginalName, &row.MimeType, &row.ByteSize, &row.SHA256)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errAPI(http.StatusNotFound, "Документ не найден")
	}
	if err != nil {
		return nil, err
	}
	return row, nil
}

// taxItem — строка справочника (RETURNING / SELECT).
type taxItem struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

// taxonomy — routes.py:451 GET /api/library/taxonomy.
func (d Deps) taxonomy(r *http.Request) (any, error) {
	tenant, _, err := access(r)
	if err != nil {
		return nil, err
	}
	b := []byte("{")
	for i, t := range taxonomies {
		var items []taxItem
		if err := scanAll(r.Context(), d.Pool, "SELECT id,name,active FROM "+t.Table+" WHERE tenant_id = $1 ORDER BY name,id", &items,
			func(x *taxItem) []any { return []any{&x.ID, &x.Name, &x.Active} }, tenant); err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(items)
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, `"`+t.Name+`":`...)
		b = append(b, raw...)
	}
	b = append(b, '}')
	return json.RawMessage(b), nil
}

// taxonomyCreate — routes.py:476 POST /api/library/taxonomy/{name}.
func (d Deps) taxonomyCreate(r *http.Request) (any, error) {
	tenant, _, err := access(r)
	if err != nil {
		return nil, err
	}
	tx := taxonomyByName(r.PathValue("name"))
	if tx == nil {
		return nil, errAPI(http.StatusNotFound, "Справочник не найден")
	}
	body, err := bodySet(r)
	if err != nil {
		return nil, err
	}
	label, err := bodyStringMin(body, "name", 1, 120)
	if err != nil {
		return nil, err
	}
	label = trimSpace(label)
	if label == "" {
		return nil, errAPI(http.StatusBadRequest, "Укажите название")
	}
	var item taxItem
	err = d.Pool.QueryRow(r.Context(), "INSERT INTO "+tx.Table+"(tenant_id,name) VALUES ($1,$2) RETURNING id,name,active", tenant, label).
		Scan(&item.ID, &item.Name, &item.Active)
	if isUnique(err) {
		return nil, errAPI(http.StatusConflict, "Название уже существует")
	}
	if err != nil {
		return nil, err
	}
	return item, nil
}

// taxonomyUpdate — routes.py:498 PATCH /api/library/taxonomy/{name}/{id}.
func (d Deps) taxonomyUpdate(r *http.Request) (any, error) {
	tenant, _, err := access(r)
	if err != nil {
		return nil, err
	}
	tx := taxonomyByName(r.PathValue("name"))
	if tx == nil {
		return nil, errAPI(http.StatusNotFound, "Справочник не найден")
	}
	itemID, err := pathInt(r, "item_id")
	if err != nil {
		return nil, err
	}
	body, err := bodySet(r)
	if err != nil {
		return nil, err
	}
	name, hasName, err := bodyString(body, "name", 120)
	if err != nil {
		return nil, err
	}
	if hasName && name != nil {
		s := trimSpace(*name)
		if s == "" {
			return nil, errAPI(http.StatusBadRequest, "Укажите название")
		}
		*name = s
	}
	if hasName && name == nil {
		return nil, errAPI(http.StatusUnprocessableEntity, "name: 1..120")
	}
	active, hasActive, err := bodyBool(body, "active")
	if err != nil {
		return nil, err
	}
	var sets []string
	var vals []any
	if hasName {
		vals = append(vals, *name)
		sets = append(sets, "name = $"+itoa(len(vals)))
	}
	if hasActive {
		vals = append(vals, *active)
		sets = append(sets, "active = $"+itoa(len(vals)))
	}
	if len(sets) == 0 {
		return nil, errAPI(http.StatusBadRequest, "Нет изменений")
	}
	vals = append(vals, tenant, itemID)
	var item taxItem
	err = d.Pool.QueryRow(r.Context(), "UPDATE "+tx.Table+" SET "+join(sets, ",")+
		" WHERE tenant_id = $"+itoa(len(vals)-1)+" AND id = $"+itoa(len(vals))+" RETURNING id,name,active", vals...).
		Scan(&item.ID, &item.Name, &item.Active)
	if isUnique(err) {
		return nil, errAPI(http.StatusConflict, "Название уже существует")
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errAPI(http.StatusNotFound, "Значение не найдено")
	}
	if err != nil {
		return nil, err
	}
	return item, nil
}

func isUnique(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
