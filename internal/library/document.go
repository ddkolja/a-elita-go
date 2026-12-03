package library

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ddkolja/a-elita-go/internal/auth"
	"github.com/ddkolja/a-elita-go/internal/httpx"
)

type namedRow struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type sourceRow struct {
	SourceType string `json:"source_type"`
	SourceID   int64  `json:"source_id"`
}

type tradeLinkRow struct {
	TradeID int64 `json:"trade_id"`
}

type commentRow struct {
	ID        int64   `json:"id"`
	Body      string  `json:"body"`
	CreatedAt pyTime  `json:"created_at"`
	EditedAt  pyTime  `json:"edited_at"`
	Author    *string `json:"author"`
}

// documentDetail — routes.py:365 GET /api/library/documents/{id}.
func (d Deps) documentDetail(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	doc, err := d.visibleDocument(r.Context(), r, tenant, firms)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	list := func(query string, dst *[]namedRow) error {
		rows, err := d.Pool.Query(ctx, query, tenant, doc.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		*dst = []namedRow{}
		for rows.Next() {
			var n namedRow
			if err := rows.Scan(&n.ID, &n.Name); err != nil {
				return err
			}
			*dst = append(*dst, n)
		}
		return rows.Err()
	}
	var categories, tags, purposes []namedRow
	if err := list(`SELECT c.id,c.name FROM document_category_links x JOIN document_categories c
		ON c.tenant_id = x.tenant_id AND c.id = x.category_id
		WHERE x.tenant_id = $1 AND x.document_id = $2 ORDER BY c.name`, &categories); err != nil {
		return nil, err
	}
	if err := list(`SELECT t.id,t.name FROM document_tag_links x JOIN document_tags t
		ON t.tenant_id = x.tenant_id AND t.id = x.tag_id
		WHERE x.tenant_id = $1 AND x.document_id = $2 ORDER BY t.name`, &tags); err != nil {
		return nil, err
	}
	if err := list(`SELECT p.id,p.name FROM document_purpose_links x JOIN document_purposes p
		ON p.tenant_id = x.tenant_id AND p.id = x.purpose_id
		WHERE x.tenant_id = $1 AND x.document_id = $2 ORDER BY p.name`, &purposes); err != nil {
		return nil, err
	}
	sources := []sourceRow{}
	if err := scanAll(ctx, d.Pool, `SELECT source_type,source_id FROM document_sources
		WHERE tenant_id = $1 AND document_id = $2 ORDER BY source_type,source_id`, &sources,
		func(s *sourceRow) []any { return []any{&s.SourceType, &s.SourceID} }, tenant, doc.ID); err != nil {
		return nil, err
	}
	trades := []tradeLinkRow{}
	if err := scanAll(ctx, d.Pool, `SELECT trade_id FROM document_trade_links WHERE tenant_id = $1 AND document_id = $2`, &trades,
		func(t *tradeLinkRow) []any { return []any{&t.TradeID} }, tenant, doc.ID); err != nil {
		return nil, err
	}
	comments := []commentRow{}
	if err := scanAll(ctx, d.Pool, `SELECT c.id,c.body,c.created_at,c.edited_at,u.name author FROM document_comments c
		JOIN users u ON u.tenant_id = c.tenant_id AND u.id = c.author_user_id
		WHERE c.tenant_id = $1 AND c.document_id = $2 ORDER BY c.created_at,c.id`, &comments,
		func(c *commentRow) []any { return []any{&c.ID, &c.Body, &c.CreatedAt, &c.EditedAt, &c.Author} }, tenant, doc.ID); err != nil {
		return nil, err
	}
	items := []lineItemRow{}
	if err := scanAll(ctx, d.Pool, `SELECT id,position,name,sku,qty,unit_price,amount,currency FROM document_line_items
		WHERE tenant_id = $1 AND document_id = $2 ORDER BY position`, &items, func(i *lineItemRow) []any {
		return []any{&i.ID, &i.Position, &i.Name, &i.SKU, &i.Qty, &i.UnitPrice, &i.Amount, &i.Currency}
	}, tenant, doc.ID); err != nil {
		return nil, err
	}
	// 4.14: дубликаты по stored_files.sha256 — только помечаются в карточке, не удаляются.
	dupes := []string{}
	if err := scanAll(ctx, d.Pool, `SELECT d2.id::text FROM document_records d
		JOIN stored_files f ON f.tenant_id=d.tenant_id AND f.id=d.file_id
		JOIN stored_files f2 ON f2.tenant_id=f.tenant_id AND f2.sha256=f.sha256
		JOIN document_records d2 ON d2.tenant_id=f2.tenant_id AND d2.file_id=f2.id
		WHERE d.tenant_id=$1 AND d.id=$2 AND d2.id<>d.id ORDER BY d2.id`, &dupes, func(x *string) []any { return []any{x} }, tenant, doc.ID); err != nil {
		return nil, err
	}
	return map[string]any{"document": doc, "categories": categories, "tags": tags, "purposes": purposes,
		"sources": sources, "trades": trades, "comments": comments, "line_items": items, "duplicates": dupes}, nil
}

// setLinksTx — routes.py:89: связи с таксономией (replace/add/remove).
func setLinksTx(ctx context.Context, tx pgx.Tx, tenant int64, documentID pgtype.UUID, name string, ids []int64, mode string) error {
	txn := taxonomyByName(name)
	if txn == nil {
		return errAPI(http.StatusNotFound, "Справочник не найден")
	}
	ids = uniqueIDs(ids)
	if len(ids) > 0 && mode != "remove" {
		var n int64
		if err := tx.QueryRow(ctx, "SELECT count(*) n FROM "+txn.Table+" WHERE tenant_id = $1 AND id = ANY($2) AND active", tenant, ids).Scan(&n); err != nil {
			return err
		}
		if n != int64(len(ids)) {
			return errAPI(http.StatusBadRequest, "Неизвестные "+name)
		}
	}
	if mode == "replace" {
		if _, err := tx.Exec(ctx, "DELETE FROM "+txn.Link+" WHERE tenant_id = $1 AND document_id = $2", tenant, documentID); err != nil {
			return err
		}
	}
	if mode == "remove" {
		_, err := tx.Exec(ctx, "DELETE FROM "+txn.Link+" WHERE tenant_id = $1 AND document_id = $2 AND "+txn.Column+" = ANY($3)", tenant, documentID, ids)
		return err
	}
	for _, itemID := range ids {
		if _, err := tx.Exec(ctx, "INSERT INTO "+txn.Link+"(tenant_id,document_id,"+txn.Column+") VALUES ($1,$2,$3) ON CONFLICT DO NOTHING",
			tenant, documentID, itemID); err != nil {
			return err
		}
	}
	return nil
}

func (d Deps) actorIDTx(ctx context.Context, tx pgx.Tx, p *auth.Principal, tenant int64) (int64, error) {
	if p.UserID != nil {
		return *p.UserID, nil
	}
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM users WHERE tenant_id = $1 AND tg_id = $2 AND enabled = 1`, tenant, p.TgID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errAPI(http.StatusForbidden, "Пользователь не найден")
	}
	return id, err
}

func strOrNil(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func dateOrNil(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}

// updateDocument — routes.py:533 PATCH /api/library/documents/{id}.
func (d Deps) updateDocument(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	body, err := bodySet(r)
	if err != nil {
		return nil, err
	}
	title, hasTitle, err := bodyString(body, "title", 300)
	if err != nil {
		return nil, err
	}
	kind, hasKind, err := bodyString(body, "kind", 80)
	if err != nil {
		return nil, err
	}
	description, hasDesc, err := bodyString(body, "description", 10000)
	if err != nil {
		return nil, err
	}
	docDate, hasDocDate, err := bodyDate(body, "document_date")
	if err != nil {
		return nil, err
	}
	period, hasPeriod, err := bodyDate(body, "reporting_period")
	if err != nil {
		return nil, err
	}
	status, hasStatus, err := bodyString(body, "processing_status", 0)
	if err != nil {
		return nil, err
	}
	if hasPeriod && period != nil && period.Day() != 1 {
		return nil, errAPI(http.StatusBadRequest, "Отчётный период должен начинаться с первого числа")
	}
	if hasStatus && status != nil && *status != "unprocessed" && *status != "processing" && *status != "ready" && *status != "error" {
		return nil, errAPI(http.StatusBadRequest, "Неизвестный статус")
	}
	for name, v := range map[string]*string{"title": title, "kind": kind, "description": description, "processing_status": status} {
		if _, set := body[name]; set && v == nil {
			return nil, errAPI(http.StatusBadRequest, "Поле "+name+" не может быть пустым")
		}
	}
	catIDs, hasCat, err := bodyIDs(body, "category_ids")
	if err != nil {
		return nil, err
	}
	tagIDs, hasTag, err := bodyIDs(body, "tag_ids")
	if err != nil {
		return nil, err
	}
	purpIDs, hasPurp, err := bodyIDs(body, "purpose_ids")
	if err != nil {
		return nil, err
	}
	tradeIDs, hasTrade, err := bodyIDs(body, "trade_ids")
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
	doc, err := d.visibleDocumentTx(ctx, tx, r, tenant, firms)
	if err != nil {
		return nil, err
	}
	actor, err := d.actorIDTx(ctx, tx, p, tenant)
	if err != nil {
		return nil, err
	}
	// скаляры — в отсортированном порядке имён (sorted(scalar) в Python)
	scalars := map[string]any{}
	if hasTitle {
		scalars["title"] = strOrNil(title)
	}
	if hasKind {
		scalars["kind"] = strOrNil(kind)
	}
	if hasDesc {
		scalars["description"] = strOrNil(description)
	}
	if hasDocDate {
		scalars["document_date"] = dateOrNil(docDate)
	}
	if hasPeriod {
		scalars["reporting_period"] = dateOrNil(period)
	}
	if hasStatus {
		scalars["processing_status"] = strOrNil(status)
	}
	if len(scalars) > 0 {
		names := make([]string, 0, len(scalars))
		for k := range scalars {
			names = append(names, k)
		}
		sort.Strings(names)
		var sets []string
		var vals []any
		for _, k := range names {
			vals = append(vals, scalars[k])
			sets = append(sets, k+" = $"+itoa(len(vals)))
		}
		vals = append(vals, tenant, doc.ID)
		if _, err := tx.Exec(ctx, "UPDATE document_records SET "+strings.Join(sets, ",")+
			",updated_at = now() WHERE tenant_id = $"+itoa(len(vals)-1)+" AND id = $"+itoa(len(vals)), vals...); err != nil {
			return nil, err
		}
	}
	for _, l := range []struct {
		name string
		ids  []int64
		has  bool
	}{{"categories", catIDs, hasCat}, {"tags", tagIDs, hasTag}, {"purposes", purpIDs, hasPurp}} {
		if l.has {
			if err := setLinksTx(ctx, tx, tenant, doc.ID, l.name, l.ids, "replace"); err != nil {
				return nil, err
			}
		}
	}
	if hasTrade {
		ids := uniqueIDs(tradeIDs)
		if len(ids) > 0 {
			var n int64
			if err := tx.QueryRow(ctx, "SELECT count(*) n FROM trades WHERE firm_id = $1 AND id = ANY($2)", doc.FirmID, ids).Scan(&n); err != nil {
				return nil, err
			}
			if n != int64(len(ids)) {
				return nil, errAPI(http.StatusBadRequest, "Сделка относится к другой фирме")
			}
		}
		if _, err := tx.Exec(ctx, "DELETE FROM document_trade_links WHERE tenant_id = $1 AND document_id = $2", tenant, doc.ID); err != nil {
			return nil, err
		}
		for _, tradeID := range ids {
			if _, err := tx.Exec(ctx, "INSERT INTO document_trade_links(tenant_id,document_id,firm_id,trade_id) VALUES ($1,$2,$3,$4)",
				tenant, doc.ID, doc.FirmID, tradeID); err != nil {
				return nil, err
			}
		}
	}
	if len(body) > 0 {
		fields := make([]string, 0, len(body))
		for k := range body {
			fields = append(fields, k)
		}
		sort.Strings(fields)
		detail, _ := json.Marshal(map[string]any{"fields": fields})
		if _, err := tx.Exec(ctx, `INSERT INTO document_audit_events(tenant_id,document_id,actor_user_id,action,detail)
			VALUES ($1,$2,$3,'update',$4::jsonb)`, tenant, doc.ID, actor, detail); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return d.documentDetail(r)
}

// documentFacts — routes.py:265 GET …/facts.
func (d Deps) documentFacts(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	if _, err := d.visibleDocument(r.Context(), r, tenant, firms); err != nil {
		return nil, err
	}
	id, _ := pathUUID(r, "document_id")
	type factRow struct {
		Field      string `json:"field"`
		Value      string `json:"value"`
		Confidence pyNum  `json:"confidence"`
		Source     string `json:"source"`
		Verified   bool   `json:"verified"`
	}
	facts := []factRow{}
	if err := scanAll(r.Context(), d.Pool, `SELECT field,value,confidence,source,verified FROM document_facts
		WHERE tenant_id = $1 AND document_id = $2 AND field <> 'error' ORDER BY field`, &facts,
		func(f *factRow) []any { return []any{&f.Field, &f.Value, &f.Confidence, &f.Source, &f.Verified} }, tenant, id); err != nil {
		return nil, err
	}
	type extRow struct {
		Engine    string  `json:"engine"`
		PageCount int32   `json:"page_count"`
		Preview   *string `json:"preview"`
	}
	var ext *extRow
	var e extRow
	err = d.Pool.QueryRow(r.Context(), `SELECT engine,page_count,left(text,4000) preview FROM document_extractions
		WHERE tenant_id = $1 AND document_id = $2 ORDER BY created_at DESC LIMIT 1`, tenant, id).Scan(&e.Engine, &e.PageCount, &e.Preview)
	if err == nil {
		ext = &e
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return map[string]any{"facts": facts, "extraction": ext}, nil
}

// editFact — routes.py:287 PUT …/facts.
func (d Deps) editFact(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	var patch struct {
		Field string `json:"field"`
		Value string `json:"value"`
	}
	if err := decodeBody(r, &patch); err != nil {
		return nil, err
	}
	if n := len([]rune(patch.Field)); n < 2 || n > 40 {
		return nil, errAPI(http.StatusUnprocessableEntity, "field: 2..40")
	}
	if len([]rune(patch.Value)) > 400 {
		return nil, errAPI(http.StatusUnprocessableEntity, "value: не более 400")
	}
	ctx := r.Context()
	if _, err := d.visibleDocument(ctx, r, tenant, firms); err != nil {
		return nil, err
	}
	id, _ := pathUUID(r, "document_id")
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // откат после коммита безвреден
	if _, err := tx.Exec(ctx, `INSERT INTO document_facts(tenant_id,document_id,field,value,confidence,source,verified)
		VALUES ($1,$2,$3,$4,1,'user',true) ON CONFLICT (tenant_id,document_id,field) DO UPDATE SET
		value = EXCLUDED.value, confidence = 1, source = 'user', verified = true, updated_at = now()`,
		tenant, id, patch.Field, patch.Value); err != nil {
		return nil, err
	}
	switch patch.Field {
	case "doc_date", "reporting_period", "doc_number", "amount_total", "doc_type", "vendor":
		if _, err := tx.Exec(ctx, "UPDATE document_records SET needs_review = false, updated_at = now() WHERE tenant_id = $1 AND id = $2", tenant, id); err != nil {
			return nil, err
		}
	}
	if patch.Field == "reporting_period" {
		period, err := parseDate(firstN(patch.Value, 10))
		if err != nil {
			return nil, errAPI(http.StatusBadRequest, "Формат периода: YYYY-MM-DD")
		}
		if _, err := tx.Exec(ctx, `UPDATE document_records SET reporting_period = date_trunc('month',$3::date)::date,
			period_source = 'manual', updated_at = now() WHERE tenant_id = $1 AND id = $2`, tenant, id, period); err != nil {
			return nil, err
		}
	}
	detail, _ := json.Marshal(map[string]string{"field": patch.Field, "value": firstN(patch.Value, 200)})
	if _, err := tx.Exec(ctx, `INSERT INTO document_audit_events(tenant_id,document_id,actor_user_id,action,detail)
		VALUES ($1,$2,0,'fact_edit',$3::jsonb)`, tenant, id, detail); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

// reanalyze — routes.py:329 POST …/reanalyze.
func (d Deps) reanalyze(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	if _, err := d.visibleDocument(ctx, r, tenant, firms); err != nil {
		return nil, err
	}
	id, _ := pathUUID(r, "document_id")
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // откат после коммита безвреден
	if _, err := tx.Exec(ctx, "DELETE FROM document_extractions WHERE tenant_id = $1 AND document_id = $2", tenant, id); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM document_facts WHERE tenant_id = $1 AND document_id = $2 AND source <> 'user'", tenant, id); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO document_jobs(tenant_id,document_id,kind,status) VALUES ($1,$2,'full','queued')
		ON CONFLICT (tenant_id,document_id,kind) DO UPDATE SET status = 'queued', attempts = 0, last_error = '',
		started_at = NULL, finished_at = NULL`, tenant, id); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

// addComment — routes.py:587 POST …/comments.
func (d Deps) addComment(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	body, err := bodySet(r)
	if err != nil {
		return nil, err
	}
	message, err := bodyStringMin(body, "body", 1, 10000)
	if err != nil {
		return nil, err
	}
	message = strings.TrimSpace(message)
	if message == "" {
		return nil, errAPI(http.StatusBadRequest, "Комментарий пуст")
	}
	ctx := r.Context()
	p, _ := auth.FromContext(ctx)
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // откат после коммита безвреден
	if _, err := d.visibleDocumentTx(ctx, tx, r, tenant, firms); err != nil {
		return nil, err
	}
	actor, err := d.actorIDTx(ctx, tx, p, tenant)
	if err != nil {
		return nil, err
	}
	id, _ := pathUUID(r, "document_id")
	type outRow struct {
		ID        int64  `json:"id"`
		Body      string `json:"body"`
		CreatedAt pyTime `json:"created_at"`
	}
	var out outRow
	if err := tx.QueryRow(ctx, `INSERT INTO document_comments(tenant_id,document_id,author_user_id,body)
		VALUES ($1,$2,$3,$4) RETURNING id,body,created_at`, tenant, id, actor, message).Scan(&out.ID, &out.Body, &out.CreatedAt); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO document_audit_events(tenant_id,document_id,actor_user_id,action)
		VALUES ($1,$2,$3,'comment')`, tenant, id, actor); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return out, nil
}

// bulkClassify — routes.py:610 POST /api/library/documents/bulk-classify.
func (d Deps) bulkClassify(r *http.Request) (any, error) {
	tenant, firms, err := access(r)
	if err != nil {
		return nil, err
	}
	body, err := bodySet(r)
	if err != nil {
		return nil, err
	}
	rawIDs, ok, err := bodyStrings(body, "document_ids")
	if err != nil {
		return nil, err
	}
	if !ok || len(rawIDs) < 1 || len(rawIDs) > 500 {
		return nil, errAPI(http.StatusUnprocessableEntity, "document_ids: 1..500")
	}
	var uids []pgtype.UUID
	seen := map[string]bool{}
	for _, raw := range rawIDs {
		var u pgtype.UUID
		if err := u.Scan(raw); err != nil {
			return nil, errAPI(http.StatusUnprocessableEntity, "document_ids: UUID")
		}
		if !seen[u.String()] {
			seen[u.String()] = true
			uids = append(uids, u)
		}
	}
	mode := "add"
	if raw, has := body["mode"]; has && string(raw) != "null" {
		if err := json.Unmarshal(raw, &mode); err != nil {
			return nil, errAPI(http.StatusUnprocessableEntity, "Неверное значение: mode")
		}
	}
	if mode != "add" && mode != "remove" && mode != "replace" {
		return nil, errAPI(http.StatusBadRequest, "Неизвестная операция")
	}
	catIDs, _, err := bodyIDs(body, "category_ids")
	if err != nil {
		return nil, err
	}
	tagIDs, _, err := bodyIDs(body, "tag_ids")
	if err != nil {
		return nil, err
	}
	purpIDs, _, err := bodyIDs(body, "purpose_ids")
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // откат после коммита безвреден
	rows, err := tx.Query(ctx, "SELECT id FROM document_records WHERE tenant_id = $1 AND firm_id = ANY($2) AND id = ANY($3)", tenant, firms, uids)
	if err != nil {
		return nil, err
	}
	var found []pgtype.UUID
	for rows.Next() {
		var u pgtype.UUID
		if err := rows.Scan(&u); err != nil {
			rows.Close()
			return nil, err
		}
		found = append(found, u)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(found) != len(uids) {
		return nil, errAPI(http.StatusNotFound, "Часть документов недоступна")
	}
	p, _ := auth.FromContext(ctx)
	actor, err := d.actorIDTx(ctx, tx, p, tenant)
	if err != nil {
		return nil, err
	}
	detail, _ := json.Marshal(map[string]string{"mode": mode})
	for _, id := range uids {
		for _, l := range []struct {
			name string
			vals []int64
		}{{"categories", catIDs}, {"tags", tagIDs}, {"purposes", purpIDs}} {
			if l.vals != nil {
				if err := setLinksTx(ctx, tx, tenant, id, l.name, l.vals, mode); err != nil {
					return nil, err
				}
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO document_audit_events(tenant_id,document_id,actor_user_id,action,detail)
			VALUES ($1,$2,$3,'bulk_classify',$4::jsonb)`, tenant, id, actor, detail); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return map[string]int{"updated": len(uids)}, nil
}

// fileHandler — routes.py:409 GET …/file: оригинал с проверкой size + sha256.
func (d Deps) fileHandler(sections []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		if p == nil || !p.HasPerm(sections...) {
			httpx.Error(w, r, http.StatusForbidden, "Раздел недоступен")
			return
		}
		tenant, firms, err := access(r)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		doc, err := d.visibleDocument(r.Context(), r, tenant, firms)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		path, err := resolveUpload(d.Uploads, doc.StorageKey)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		f, err := os.Open(path)
		if err != nil {
			writeErr(w, r, errAPI(http.StatusServiceUnavailable, "Оригинал недоступен"))
			return
		}
		defer f.Close() //nolint:errcheck // только чтение
		info, err := f.Stat()
		if err != nil || info.Size() != doc.ByteSize {
			writeErr(w, r, errAPI(http.StatusServiceUnavailable, "Оригинал изменился"))
			return
		}
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			writeErr(w, r, err)
			return
		}
		if hex.EncodeToString(h.Sum(nil)) != doc.SHA256 {
			writeErr(w, r, errAPI(http.StatusServiceUnavailable, "Контрольная сумма оригинала не совпадает"))
			return
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			writeErr(w, r, err)
			return
		}
		w.Header().Set("Content-Type", doc.MimeType)
		w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": doc.OriginalName}))
		http.ServeContent(w, r, doc.OriginalName, info.ModTime(), f)
	})
}

// decodeBody — строгое тело запроса (невалидный JSON → 422).
func decodeBody(r *http.Request, dst any) error {
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return errAPI(http.StatusUnprocessableEntity, "Неверное тело запроса")
	}
	return nil
}

func firstN(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
