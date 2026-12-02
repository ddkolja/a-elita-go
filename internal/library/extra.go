package library

import (
	"encoding/json"
	"net/http"

	"github.com/ddkolja/a-elita-go/internal/auth"
	"github.com/jackc/pgx/v5/pgtype"
)

// Расширения ТЗ (план 4.10): их нет в routes.py — добавлены сверх parity.

// lineItemRow — позиция документа (D16).
type lineItemRow struct {
	ID        pgtype.UUID `json:"id"`
	Position  int32       `json:"position"`
	Name      string      `json:"name"`
	SKU       string      `json:"sku"`
	Qty       pyNum       `json:"qty"`
	UnitPrice pyNum       `json:"unit_price"`
	Amount    pyNum       `json:"amount"`
	Currency  string      `json:"currency"`
}

// months — GET /api/library/months: группировка год/месяц по reporting_period со счётчиками.
func (d Deps) months(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	type monthRow struct {
		Year         int32 `json:"year"`
		Month        int32 `json:"month"`
		Total        int64 `json:"total"`
		Unprocessed  int64 `json:"unprocessed"`
		NeedsReview  int64 `json:"needs_review"`
		Unclassified int64 `json:"unclassified"`
	}
	rows := []monthRow{}
	if err := scanAll(r.Context(), d.Pool, `SELECT EXTRACT(YEAR FROM d.reporting_period)::int y, EXTRACT(MONTH FROM d.reporting_period)::int m,
		count(*) total,
		count(*) FILTER (WHERE d.processing_status IN ('unprocessed','pending','processing')) unprocessed,
		count(*) FILTER (WHERE d.needs_review) needs_review,
		count(*) FILTER (WHERE NOT EXISTS (SELECT 1 FROM document_category_links c
			WHERE c.tenant_id = d.tenant_id AND c.document_id = d.id)) unclassified
		FROM document_records d
		WHERE d.tenant_id = $1 AND d.firm_id = ANY($2) AND d.reporting_period IS NOT NULL
		GROUP BY y, m ORDER BY y DESC, m DESC`, &rows, func(m *monthRow) []any {
		return []any{&m.Year, &m.Month, &m.Total, &m.Unprocessed, &m.NeedsReview, &m.Unclassified}
	}, tenant, firms); err != nil {
		return nil, err
	}
	return map[string]any{"months": rows}, nil
}

// verify — POST /documents/{id}/verify: все факты подтверждены, needs_review снят, статус done.
func (d Deps) verify(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // откат после коммита безвреден
	p, _ := auth.FromContext(ctx)
	actor, err := d.actorIDTx(ctx, tx, p, tenant)
	if err != nil {
		return nil, err
	}
	doc, err := d.visibleDocumentTx(ctx, tx, r, tenant, firms)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE document_facts SET verified = true, updated_at = now()
		WHERE tenant_id = $1 AND document_id = $2`, tenant, doc.ID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE document_records SET needs_review = false,
		processing_status = CASE WHEN processing_status = 'needs_review' THEN 'done' ELSE processing_status END,
		updated_at = now() WHERE tenant_id = $1 AND id = $2`, tenant, doc.ID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO document_audit_events(tenant_id,document_id,actor_user_id,action,detail)
		VALUES ($1,$2,$3,'verify','{}'::jsonb)`, tenant, doc.ID, actor); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

// deleteFact — DELETE /documents/{id}/facts/{field}: удалить факт, audit fact_delete.
func (d Deps) deleteFact(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	field := r.PathValue("field")
	if len([]rune(field)) < 2 || len([]rune(field)) > 40 {
		return nil, errAPI(http.StatusUnprocessableEntity, "field: 2..40")
	}
	ctx := r.Context()
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // откат после коммита безвреден
	p, _ := auth.FromContext(ctx)
	actor, err := d.actorIDTx(ctx, tx, p, tenant)
	if err != nil {
		return nil, err
	}
	doc, err := d.visibleDocumentTx(ctx, tx, r, tenant, firms)
	if err != nil {
		return nil, err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM document_facts WHERE tenant_id = $1 AND document_id = $2 AND field = $3`, tenant, doc.ID, field)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, errAPI(http.StatusNotFound, "Факт не найден")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO document_audit_events(tenant_id,document_id,actor_user_id,action,detail)
		VALUES ($1,$2,$3,'fact_delete',$4::jsonb)`, tenant, doc.ID, actor, `{"field": `+mustJSON(field)+`}`); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

// exports — GET /api/library/exports: история выгрузок (передачи комплектов).
func (d Deps) exports(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	type exportRow struct {
		ID          int64       `json:"id"`
		PackageID   pgtype.UUID `json:"package_id"`
		Name        string      `json:"name"`
		FirmID      *int64      `json:"firm_id"`
		Status      string      `json:"status"`
		Recipient   string      `json:"recipient"`
		ConfirmedBy int64       `json:"confirmed_by_user_id"`
		ConfirmedAt pyTime      `json:"confirmed_at"`
		Note        string      `json:"note"`
		CreatedAt   pyTime      `json:"created_at"`
		Documents   int64       `json:"documents"`
	}
	rows := []exportRow{}
	if err := scanAll(r.Context(), d.Pool, `SELECT t.id, p.id, p.name, p.firm_id, p.status, t.recipient, t.confirmed_by_user_id, t.confirmed_at,
		t.note, p.created_at, (SELECT count(*) FROM document_package_items i WHERE i.tenant_id = p.tenant_id AND i.package_id = p.id)
		FROM document_package_transfers t JOIN document_packages p ON p.tenant_id = t.tenant_id AND p.id = t.package_id
		WHERE t.tenant_id = $1 AND (p.firm_id IS NULL OR p.firm_id = ANY($2))
		ORDER BY t.confirmed_at DESC, t.id DESC LIMIT 200`, &rows, func(e *exportRow) []any {
		return []any{&e.ID, &e.PackageID, &e.Name, &e.FirmID, &e.Status, &e.Recipient, &e.ConfirmedBy, &e.ConfirmedAt,
			&e.Note, &e.CreatedAt, &e.Documents}
	}, tenant, firms); err != nil {
		return nil, err
	}
	return map[string]any{"items": rows}, nil
}

func mustJSON(v string) string {
	b, _ := json.Marshal(v)
	return string(b)
}
