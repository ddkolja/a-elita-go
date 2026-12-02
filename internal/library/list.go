package library

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// listRow — строка /api/library/documents (routes.py:186-203, порядок колонок).
type listRow struct {
	ID               pgtype.UUID `json:"id"`
	FirmID           int64       `json:"firm_id"`
	Title            string      `json:"title"`
	Kind             string      `json:"kind"`
	ReceivedAt       pyTime      `json:"received_at"`
	DocumentDate     pyDate      `json:"document_date"`
	ReportingPeriod  pyDate      `json:"reporting_period"`
	ProcessingStatus string      `json:"processing_status"`
	Description      string      `json:"description"`
	CreatedAt        pyTime      `json:"created_at"`
	UpdatedAt        pyTime      `json:"updated_at"`
	NeedsReview      bool        `json:"needs_review"`
	PeriodSource     string      `json:"period_source"`
	OriginalName     string      `json:"original_name"`
	MimeType         string      `json:"mime_type"`
	ByteSize         int64       `json:"byte_size"`
	DocNumber        *string     `json:"doc_number"`
	AmountTotal      *string     `json:"amount_total"`
	Currency         *string     `json:"currency"`
	AmountTax        *string     `json:"amount_tax"`
	PackageCount     int64       `json:"package_count"`
	Transferred      bool        `json:"transferred"`
}

// qb — сборка WHERE с нумерованными $n (как список params в Python).
type qb struct {
	where []string
	args  []any
}

func (b *qb) add(cond string, vals ...any) {
	b.where = append(b.where, cond)
	b.args = append(b.args, vals...)
}

func (b *qb) cond() string { return strings.Join(b.where, " AND ") }

func containsID(ids []int64, v int64) bool {
	for _, id := range ids {
		if id == v {
			return true
		}
	}
	return false
}

// listDocuments — routes.py:116 GET /api/library/documents.
func (d Deps) listDocuments(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	if v, ok, err := queryInt(r, "firm_id"); err != nil {
		return nil, err
	} else if ok {
		if !containsID(firms, v) {
			return nil, errAPI(http.StatusNotFound, "Фирма недоступна")
		}
		firms = []int64{v}
	}
	dateField := r.URL.Query().Get("date_field")
	if dateField == "" {
		dateField = "reporting_period"
	}
	fields := map[string]string{
		"received_at":      "d.received_at::date",
		"document_date":    "d.document_date",
		"reporting_period": "d.reporting_period",
	}
	field, ok := fields[dateField]
	if !ok {
		return nil, errAPI(http.StatusBadRequest, "Неизвестное поле даты")
	}
	year, hasYear, err := queryInt(r, "year")
	if err != nil {
		return nil, err
	}
	month, hasMonth, err := queryInt(r, "month")
	if err != nil {
		return nil, err
	}
	if hasMonth && (!hasYear || month < 1 || month > 12) {
		return nil, errAPI(http.StatusBadRequest, "Укажите год и месяц")
	}
	if hasYear && (year < 1900 || year > 2200) {
		return nil, errAPI(http.StatusBadRequest, "Неверный год")
	}
	start, hasStart, err := queryDate(r, "start")
	if err != nil {
		return nil, err
	}
	end, hasEnd, err := queryDate(r, "end")
	if err != nil {
		return nil, err
	}
	if hasStart && hasEnd && end.Time.Before(start.Time) {
		return nil, errAPI(http.StatusBadRequest, "Конец периода раньше начала")
	}
	page, hasPage, err := queryInt(r, "page")
	if err != nil || (hasPage && page < 1) {
		return nil, errAPI(http.StatusUnprocessableEntity, "page ≥ 1")
	}
	if !hasPage {
		page = 1
	}
	pageSize, hasSize, err := queryInt(r, "page_size")
	if err != nil || (hasSize && (pageSize < 1 || pageSize > 100)) {
		return nil, errAPI(http.StatusUnprocessableEntity, "page_size от 1 до 100")
	}
	if !hasSize {
		pageSize = 50
	}
	needsReview, err := queryBool(r, "needs_review")
	if err != nil {
		return nil, err
	}

	b := &qb{}
	b.add("d.tenant_id = $1", tenant)
	b.add("d.firm_id = ANY($2)", firms)
	if needle := strings.TrimSpace(r.URL.Query().Get("q")); needle != "" {
		if utf8.RuneCountInString(needle) > 200 {
			needle = string([]rune(needle)[:200])
		}
		needle = "%" + needle + "%"
		b.add("(d.title ILIKE $3 OR d.description ILIKE $4 OR f.original_name ILIKE $5 "+
			"OR EXISTS (SELECT 1 FROM document_extractions e WHERE e.tenant_id = d.tenant_id "+
			"  AND e.document_id = d.id AND e.file_sha256 = f.sha256 AND e.text ILIKE $6) "+
			"OR EXISTS (SELECT 1 FROM document_facts fc WHERE fc.tenant_id = d.tenant_id "+
			"  AND fc.document_id = d.id AND fc.value ILIKE $7))",
			needle, needle, needle, needle, needle)
	}
	if needsReview {
		b.add("d.needs_review")
	}
	if hasYear {
		b.add("EXTRACT(YEAR FROM "+field+") = $"+next(b), year)
	}
	if hasMonth {
		b.add("EXTRACT(MONTH FROM "+field+") = $"+next(b), month)
	}
	if hasStart {
		b.add(field+" >= $"+next(b), start.Time)
	}
	if hasEnd {
		b.add(field+" <= $"+next(b), end.Time)
	}
	if status := r.URL.Query().Get("status"); status != "" {
		b.add("d.processing_status = $"+next(b), status)
	}
	for _, f := range []struct {
		table, column, param string
	}{
		{"document_category_links", "category_id", "category_id"},
		{"document_tag_links", "tag_id", "tag_id"},
		{"document_purpose_links", "purpose_id", "purpose_id"},
	} {
		if v, ok, err := queryInt(r, f.param); err != nil {
			return nil, err
		} else if ok {
			b.add("EXISTS (SELECT 1 FROM "+f.table+" x WHERE x.tenant_id = d.tenant_id "+
				"AND x.document_id = d.id AND x."+f.column+" = $"+next(b)+")", v)
		}
	}
	condition := b.cond()
	base := "FROM document_records d JOIN stored_files f ON f.tenant_id = d.tenant_id AND f.id = d.file_id "

	var total int64
	if err := d.Pool.QueryRow(r.Context(), "SELECT count(*) n "+base+"WHERE "+condition, b.args...).Scan(&total); err != nil {
		return nil, err
	}
	rows, err := d.Pool.Query(r.Context(), `SELECT d.id,d.firm_id,d.title,d.kind,d.received_at,d.document_date,
		d.reporting_period,d.processing_status,d.description,d.created_at,d.updated_at,
		d.needs_review,d.period_source,
		f.original_name,f.mime_type,f.byte_size,
		(SELECT fc.value FROM document_facts fc WHERE fc.tenant_id = d.tenant_id
		 AND fc.document_id = d.id AND fc.field = 'doc_number') doc_number,
		(SELECT fc.value FROM document_facts fc WHERE fc.tenant_id = d.tenant_id
		 AND fc.document_id = d.id AND fc.field = 'amount_total') amount_total,
		(SELECT fc.value FROM document_facts fc WHERE fc.tenant_id = d.tenant_id
		 AND fc.document_id = d.id AND fc.field = 'currency') currency,
		(SELECT fc.value FROM document_facts fc WHERE fc.tenant_id = d.tenant_id
		 AND fc.document_id = d.id AND fc.field = 'amount_tax') amount_tax,
		(SELECT count(*) FROM document_package_items pi WHERE pi.tenant_id = d.tenant_id
		 AND pi.document_id = d.id) package_count,
		EXISTS(SELECT 1 FROM document_package_items pi JOIN document_package_transfers t
		 ON t.tenant_id = pi.tenant_id AND t.package_id = pi.package_id
		 WHERE pi.tenant_id = d.tenant_id AND pi.document_id = d.id) transferred `+
		base+"WHERE "+condition+" ORDER BY d.received_at DESC,d.id DESC LIMIT $"+itoa(len(b.args)+1)+" OFFSET $"+itoa(len(b.args)+2),
		append(b.args, pageSize, (page-1)*pageSize)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []listRow{}
	for rows.Next() {
		var it listRow
		if err := rows.Scan(&it.ID, &it.FirmID, &it.Title, &it.Kind, &it.ReceivedAt, &it.DocumentDate, &it.ReportingPeriod,
			&it.ProcessingStatus, &it.Description, &it.CreatedAt, &it.UpdatedAt, &it.NeedsReview, &it.PeriodSource,
			&it.OriginalName, &it.MimeType, &it.ByteSize,
			&it.DocNumber, &it.AmountTotal, &it.Currency, &it.AmountTax, &it.PackageCount, &it.Transferred); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return map[string]any{"items": items, "total": total, "page": page, "page_size": pageSize}, nil
}

// next — номер следующего $n (после уже добавленных args).
func next(b *qb) string {
	return itoa(len(b.args) + 1)
}

func itoa(n int) string { return strconv.Itoa(n) }

// docflow — routes.py:209 GET /api/library/docflow.
func (d Deps) docflow(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	var totals struct {
		Total        int64 `json:"total"`
		Unprocessed  int64 `json:"unprocessed"`
		Unclassified int64 `json:"unclassified"`
		InPackages   int64 `json:"in_packages"`
		AwaitingPkg  int64 `json:"awaiting_package"`
		Transferred  int64 `json:"transferred"`
	}
	if err := d.Pool.QueryRow(r.Context(), `SELECT count(*) total,
		count(*) FILTER (WHERE d.processing_status = 'unprocessed') unprocessed,
		count(*) FILTER (WHERE NOT EXISTS (SELECT 1 FROM document_category_links c
		  WHERE c.tenant_id = d.tenant_id AND c.document_id = d.id)) unclassified,
		count(*) FILTER (WHERE EXISTS (SELECT 1 FROM document_package_items i
		  WHERE i.tenant_id = d.tenant_id AND i.document_id = d.id)) in_packages,
		count(*) FILTER (WHERE NOT EXISTS (SELECT 1 FROM document_package_items i
		  WHERE i.tenant_id = d.tenant_id AND i.document_id = d.id)) awaiting_package,
		count(*) FILTER (WHERE EXISTS (SELECT 1 FROM document_package_items i
		  JOIN document_package_transfers t ON t.tenant_id = i.tenant_id AND t.package_id = i.package_id
		  WHERE i.tenant_id = d.tenant_id AND i.document_id = d.id)) transferred
		FROM document_records d WHERE d.tenant_id = $1 AND d.firm_id = ANY($2)`, tenant, firms).
		Scan(&totals.Total, &totals.Unprocessed, &totals.Unclassified, &totals.InPackages, &totals.AwaitingPkg, &totals.Transferred); err != nil {
		return nil, err
	}
	var filesTotal int64
	if err := d.Pool.QueryRow(r.Context(), "SELECT count(*) n FROM stored_files WHERE tenant_id = $1", tenant).Scan(&filesTotal); err != nil {
		return nil, err
	}
	rows, err := d.Pool.Query(r.Context(), `SELECT to_char(date_trunc('month', d.received_at),'YYYY-MM') AS month,
		count(*) files,
		count(*) FILTER (WHERE NOT EXISTS (SELECT 1 FROM document_category_links c
		  WHERE c.tenant_id = d.tenant_id AND c.document_id = d.id)) unclassified
		FROM document_records d WHERE d.tenant_id = $1 AND d.firm_id = ANY($2)
		GROUP BY 1 ORDER BY 1 DESC LIMIT 24`, tenant, firms)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type monthRow struct {
		Month        string `json:"month"`
		Files        int64  `json:"files"`
		Unclassified int64  `json:"unclassified"`
	}
	byMonth := []monthRow{}
	for rows.Next() {
		var m monthRow
		if err := rows.Scan(&m.Month, &m.Files, &m.Unclassified); err != nil {
			return nil, err
		}
		byMonth = append(byMonth, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return map[string]any{
		"totals": map[string]any{
			"total": totals.Total, "unprocessed": totals.Unprocessed, "unclassified": totals.Unclassified,
			"in_packages": totals.InPackages, "awaiting_package": totals.AwaitingPkg, "transferred": totals.Transferred,
			"files_total": filesTotal,
		},
		"by_month": byMonth,
	}, nil
}

// recognitionProgress — routes.py:246 GET /api/library/recognition/progress.
func (d Deps) recognitionProgress(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	var q, run, done, failed, total int64
	err = d.Pool.QueryRow(r.Context(), `SELECT
		count(*) FILTER (WHERE j.status = 'queued') queued,
		count(*) FILTER (WHERE j.status = 'running') running,
		count(*) FILTER (WHERE j.status = 'done') done,
		count(*) FILTER (WHERE j.status = 'failed') failed,
		(SELECT count(*) FROM document_records d WHERE d.tenant_id = $1 AND d.firm_id = ANY($2)) total
		FROM document_jobs j WHERE j.tenant_id = $3`, tenant, firms, tenant).Scan(&q, &run, &done, &failed, &total)
	if err != nil {
		return nil, err
	}
	return map[string]any{"queued": q, "running": run, "done": done, "failed": failed, "total": total}, nil
}

// libraryTrades — routes.py:463 GET /api/library/trades?firm_id=.
func (d Deps) libraryTrades(r *http.Request) (any, error) {
	_, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	firmID, ok, err := queryInt(r, "firm_id")
	if err != nil || !ok {
		return nil, errAPI(http.StatusUnprocessableEntity, "firm_id обязателен")
	}
	if !containsID(firms, firmID) {
		return nil, errAPI(http.StatusNotFound, "Фирма недоступна")
	}
	rows, err := d.Pool.Query(r.Context(),
		"SELECT id,number,title FROM trades WHERE firm_id = $1 ORDER BY created DESC,id DESC LIMIT 500", firmID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type tradeRow struct {
		ID     int64   `json:"id"`
		Number string  `json:"number"`
		Title  *string `json:"title"`
	}
	out := []tradeRow{}
	for rows.Next() {
		var t tradeRow
		if err := rows.Scan(&t.ID, &t.Number, &t.Title); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// sourceDocument — routes.py:431 GET /library/source/{type}/{id} → 303 /library/{doc}.
func (d Deps) sourceDocument(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	sourceType := r.PathValue("source_type")
	sourceID, err := strconv.ParseInt(r.PathValue("source_id"), 10, 64)
	if err != nil || (sourceType != "telegram" && sourceType != "diary_file") || sourceID < 1 {
		return nil, errAPI(http.StatusNotFound, "Вложение не найдено")
	}
	var id pgtype.UUID
	err = d.Pool.QueryRow(r.Context(), `SELECT d.id FROM document_sources s JOIN document_records d
		ON d.tenant_id = s.tenant_id AND d.id = s.document_id
		WHERE s.tenant_id = $1 AND s.source_type = $2 AND s.source_id = $3 AND d.firm_id = ANY($4)`,
		tenant, sourceType, sourceID, firms).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errAPI(http.StatusNotFound, "Вложение не найдено")
	}
	if err != nil {
		return nil, err
	}
	return redirect("/library/" + encodeUUID(id)), nil
}
