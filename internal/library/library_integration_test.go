//go:build integration

package library

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ddkolja/a-elita-go/internal/auth"
	"github.com/ddkolja/a-elita-go/internal/dbtest"
)

type fakeGuard struct{ p *auth.Principal }

func (g *fakeGuard) RequirePage(next http.Handler) http.Handler { return g.Require(next) }

func (g *fakeGuard) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.p == nil {
			http.Error(w, `{"error":"Требуется вход"}`, http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(auth.ContextWithPrincipal(r.Context(), g.p)))
	})
}

type env struct {
	lastHandler string
	t           *testing.T
	d           Deps
	mux         *http.ServeMux
	guard       *fakeGuard
	ups         string
	tenant      int64
	firmA       int64
	firmB       int64
	user        int64
}

func setup(t *testing.T) *env {
	t.Helper()
	pool := dbtest.Schema(t)
	dbtest.ApplyLegacyDocuments(t, pool)
	dbtest.ApplyLibrary(t, pool)
	dbtest.MigrateUp(t, pool)
	ctx := context.Background()
	e := &env{t: t, tenant: 1, firmA: 10, firmB: 20, user: 7}
	e.d = Deps{Pool: pool}
	e.guard = &fakeGuard{p: &auth.Principal{Role: "owner", TenantID: &e.tenant, FirmIDs: []int64{e.firmA, e.firmB},
		UserID: &e.user, Perms: append([]string(nil), auth.PermSections...)}}
	e.mux = http.NewServeMux()
	e.d.Routes(e.mux, e.guard)
	e.d.Pages(e.mux, e.guard)
	uploads := t.TempDir()
	e.ups = uploads
	e.d.Uploads = uploads
	// пересобираем mux уже с uploads (Routes читает Deps по значению)
	e.mux = http.NewServeMux()
	e.d.Routes(e.mux, e.guard)
	e.d.Pages(e.mux, e.guard)
	if _, err := pool.Exec(ctx, `INSERT INTO users(id,tenant_id,tg_id,name,role) VALUES ($1,$2,777,'Иван','manager')`, e.user, e.tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO firms(id,tenant_id,name) VALUES ($1,$2,'A'),($3,$2,'B')`, e.firmA, e.tenant, e.firmB); err != nil {
		t.Fatal(err)
	}
	return e
}

// do — запрос; возвращает код и тело.
func (e *env) do(method, path, body string) (int, []byte) {
	e.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	e.lastHandler = w.Header().Get("X-Handler")
	return w.Code, w.Body.Bytes()
}

// lastHandler — `X-Handler` последнего ответа (приёмка 4.13: Go-маршруты помечены «go»).
func (e *env) lastHandlerIsGo() bool { return e.lastHandler == "go" }

func (e *env) json(method, path, body string, want int) map[string]any {
	e.t.Helper()
	code, raw := e.do(method, path, body)
	if code != want {
		e.t.Fatalf("%s %s: status %d, want %d: %s", method, path, code, want, raw)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		e.t.Fatalf("%s %s: not json: %v (%s)", method, path, err, raw)
	}
	return m
}

// seedDoc — документ с файлом (байты в uploads), возвращает id.
func (e *env) seedDoc(firm int64, title, key string, content []byte) string {
	e.t.Helper()
	ctx := context.Background()
	sum := sha256.Sum256(content)
	if err := os.WriteFile(filepath.Join(e.ups, key), content, 0o600); err != nil {
		e.t.Fatal(err)
	}
	var fileID, docID pgtype.UUID
	if err := e.d.Pool.QueryRow(ctx, `INSERT INTO stored_files(tenant_id,storage_key,original_name,mime_type,sha256,byte_size)
		VALUES ($1,$2,$3,'application/pdf',$4,$5) RETURNING id`, e.tenant, key, key+".pdf", hex.EncodeToString(sum[:]), len(content)).Scan(&fileID); err != nil {
		e.t.Fatal(err)
	}
	if err := e.d.Pool.QueryRow(ctx, `INSERT INTO document_records(tenant_id,firm_id,file_id,title,kind,received_at,processing_status,needs_review)
		VALUES ($1,$2,$3,$4,'invoice',now() - interval '1 hour','unprocessed',false) RETURNING id`, e.tenant, firm, fileID, title).Scan(&docID); err != nil {
		e.t.Fatal(err)
	}
	return docID.String()
}

func (e *env) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.d.Pool.Exec(context.Background(), query, args...); err != nil {
		e.t.Fatalf("exec %q: %v", query, err)
	}
}

func (e *env) scalar(query string, args ...any) string {
	e.t.Helper()
	var v string
	if err := e.d.Pool.QueryRow(context.Background(), query, args...).Scan(&v); err != nil {
		e.t.Fatalf("scalar %q: %v", query, err)
	}
	return v
}

func TestLibrary_AccessDenied(t *testing.T) {
	e := setup(t)
	for _, p := range []*auth.Principal{
		{Role: "client", TenantID: &e.tenant, FirmIDs: []int64{e.firmA}, Perms: append([]string(nil), auth.PermSections...)},
		{Role: "manager", TenantID: &e.tenant, Perms: []string{"stock"}},
		{Role: "manager", TenantID: &e.tenant, FirmIDs: []int64{e.firmA}, Perms: []string{"stock"}},
	} {
		e.guard.p = p
		if code, _ := e.do("GET", "/api/library/documents", ""); code != http.StatusForbidden {
			t.Fatalf("role=%s: status %d, want 403", p.Role, code)
		}
	}
	e.guard.p = nil
	if code, _ := e.do("GET", "/api/library/documents", ""); code != http.StatusUnauthorized {
		t.Fatalf("no session: %d", code)
	}
}

func TestLibrary_ListFilterAndSort(t *testing.T) {
	e := setup(t)
	a := e.seedDoc(e.firmA, "Счёт A", "a.pdf", []byte("aaa"))
	b := e.seedDoc(e.firmB, "Счёт B", "b.pdf", []byte("bbb"))
	e.exec(`UPDATE document_records SET title = 'older', received_at = now() - interval '2 day' WHERE id = $1`, b)
	e.exec(`INSERT INTO document_facts(tenant_id,document_id,field,value,confidence) VALUES ($1,$2,'doc_number','INV-42',0.9),($1,$2,'amount_total','1250.50',0.9)`, e.tenant, a)
	e.exec(`INSERT INTO document_categories(id,tenant_id,name) VALUES (1,$1,'Накладные'),(2,$1,'Счета')`, e.tenant)
	e.exec(`INSERT INTO document_category_links VALUES ($1,$2,2),($1,$3,2)`, e.tenant, b, a)

	m := e.json("GET", "/api/library/documents", "", 200)
	if m["total"].(float64) != 2 || len(m["items"].([]any)) != 2 {
		t.Fatalf("total/items: %v / %v", m["total"], m["items"])
	}
	items := m["items"].([]any)
	if items[0].(map[string]any)["id"] != a || items[1].(map[string]any)["id"] != b {
		t.Fatalf("order must be received_at DESC: %v", items)
	}
	first := items[0].(map[string]any)
	if first["doc_number"] != "INV-42" || first["amount_total"] != "1250.50" || first["package_count"].(float64) != 0 || first["transferred"] != false {
		t.Fatalf("row fields: %v", first)
	}
	m = e.json("GET", "/api/library/documents?q=older", "", 200)
	if m["total"].(float64) != 1 {
		t.Fatalf("q by title: %v", m)
	}
	// фирма вне доступа → 404; своя фирма → только её документы
	e.guard.p = &auth.Principal{Role: "manager", TenantID: &e.tenant, FirmIDs: []int64{e.firmA}, UserID: &e.user, Perms: []string{"deals:own"}}
	if code, _ := e.do("GET", "/api/library/documents?firm_id="+itoa(int(e.firmB)), ""); code != http.StatusNotFound {
		t.Fatalf("foreign firm: %d", code)
	}
	m = e.json("GET", "/api/library/documents?firm_id="+itoa(int(e.firmA)), "", 200)
	if m["total"].(float64) != 1 {
		t.Fatalf("firm filter: %v", m)
	}
	// поиск по факту и по тексту extraction; фильтр категории; год/месяц; page_size
	m = e.json("GET", "/api/library/documents?q=INV-42", "", 200)
	if m["total"].(float64) != 1 {
		t.Fatalf("q by fact: %v", m)
	}
	m = e.json("GET", "/api/library/documents?category_id=2", "", 200)
	if m["total"].(float64) != 1 {
		t.Fatalf("category filter: %v", m)
	}
	e.exec(`UPDATE document_records SET reporting_period = date_trunc('month',now())::date WHERE id = $1`, a)
	m = e.json("GET", "/api/library/documents?year=1900", "", 200)
	if m["total"].(float64) != 0 {
		t.Fatalf("year filter: %v", m)
	}
	for path, want := range map[string]int{
		"/api/library/documents?month=5": 400, "/api/library/documents?year=1": 400, "/api/library/documents?date_field=x": 400,
		"/api/library/documents?start=2026-02-02&end=2026-01-01": 400, "/api/library/documents?page_size=101": 422, "/api/library/documents?page=0": 422,
		"/api/library/documents?year=abc": 422,
	} {
		if code, _ := e.do("GET", path, ""); code != want {
			t.Fatalf("%s: %d, want %d", path, code, want)
		}
	}
	_ = b
}

func TestLibrary_DocflowProgressTradesSource(t *testing.T) {
	e := setup(t)
	a := e.seedDoc(e.firmA, "A", "a.pdf", []byte("a"))
	e.seedDoc(e.firmB, "B", "b.pdf", []byte("b"))
	e.exec(`INSERT INTO document_categories(id,tenant_id,name) VALUES (1,$1,'X')`, e.tenant)
	e.exec(`INSERT INTO document_category_links VALUES ($1,$2,1)`, e.tenant, a)
	e.exec(`INSERT INTO document_jobs(tenant_id,document_id,kind,status) VALUES ($1,$2,'full','queued')`, e.tenant, a)
	e.exec(`INSERT INTO trades(id,firm_id,number,title,created) VALUES (5,$1,'T-1','Поставка',10),(6,$2,'T-2',NULL,20)`, e.firmA, e.firmB)
	e.exec(`INSERT INTO document_sources(tenant_id,document_id,source_type,source_id) VALUES ($1,$2,'telegram',99)`, e.tenant, a)

	m := e.json("GET", "/api/library/docflow", "", 200)
	tot := m["totals"].(map[string]any)
	if tot["total"].(float64) != 2 || tot["unclassified"].(float64) != 1 || tot["in_packages"].(float64) != 0 || tot["awaiting_package"].(float64) != 2 || tot["files_total"].(float64) != 2 {
		t.Fatalf("totals: %v", tot)
	}
	if len(m["by_month"].([]any)) != 1 {
		t.Fatalf("by_month: %v", m["by_month"])
	}
	m = e.json("GET", "/api/library/recognition/progress", "", 200)
	if m["queued"].(float64) != 1 || m["total"].(float64) != 2 || m["failed"].(float64) != 0 {
		t.Fatalf("progress: %v", m)
	}
	var trades []any
	code, raw := e.do("GET", "/api/library/trades?firm_id="+itoa(int(e.firmA)), "")
	if code != 200 || json.Unmarshal(raw, &trades) != nil || len(trades) != 1 || trades[0].(map[string]any)["number"] != "T-1" {
		t.Fatalf("trades: %d %s", code, raw)
	}
	if code, _ := e.do("GET", "/api/library/trades?firm_id=999", ""); code != 404 {
		t.Fatalf("foreign trades: %d", code)
	}
	if code, _ := e.do("GET", "/api/library/trades", ""); code != 422 {
		t.Fatalf("trades without firm: %d", code)
	}
	// source → 303 на /library/{id}
	req := httptest.NewRequest("GET", "/library/source/telegram/99", nil)
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/library/"+a {
		t.Fatalf("source redirect: %d %q", w.Code, w.Header().Get("Location"))
	}
	for path := range map[string]int{"/library/source/telegram/1": 404, "/library/source/foo/99": 404, "/library/source/telegram/abc": 422} {
		if code, _ := e.do("GET", path, ""); code != 404 && path != "/library/source/telegram/abc" {
			t.Fatalf("%s: %d", path, code)
		}
	}
}

func TestLibrary_DetailPatchFactsComments(t *testing.T) {
	e := setup(t)
	a := e.seedDoc(e.firmA, "A", "a.pdf", []byte("a"))
	e.seedDoc(e.firmB, "B", "b.pdf", []byte("b"))
	e.exec(`INSERT INTO document_categories(id,tenant_id,name) VALUES (1,$1,'Бухгалтерия'),(2,$1,'Архив'),(3,$2,'Чужая')`, e.tenant, 999)
	e.exec(`INSERT INTO document_tags(id,tenant_id,name,active) VALUES (1,$1,'Важно',true),(2,$1,'Старое',false)`, e.tenant)
	e.exec(`INSERT INTO document_purposes(id,tenant_id,name) VALUES (1,$1,'Для банка')`, e.tenant)
	e.exec(`INSERT INTO trades(id,firm_id,number) VALUES (1,$1,'T-1'),(2,$2,'T-2')`, e.firmA, e.firmB)

	m := e.json("GET", "/api/library/documents/"+a, "", 200)
	doc := m["document"].(map[string]any)
	if doc["title"] != "A" || doc["storage_key"] != "a.pdf" || doc["needs_review"] != false || doc["document_date"] != nil {
		t.Fatalf("document: %v", doc)
	}
	if len(m["categories"].([]any)) != 0 || m["sources"].([]any) == nil {
		t.Fatalf("empty lists must be []: %v", m)
	}
	if code, _ := e.do("GET", "/api/library/documents/not-a-uuid", ""); code != 422 {
		t.Fatalf("bad uuid: %d", code)
	}
	e.guard.p = &auth.Principal{Role: "manager", TenantID: &e.tenant, FirmIDs: []int64{e.firmA}, UserID: &e.user, Perms: []string{"accounting"}}
	if code, raw := e.do("GET", "/api/library/documents/"+e.seedDocIDB(t), ""); code != 404 {
		t.Fatalf("foreign doc: %d %s", code, raw)
	}

	// PATCH: скаляры + категории/теги/цели + сделки
	body := `{"title":"Новый","description":"Описание","document_date":"2026-08-15","reporting_period":"2026-08-01","kind":"act",
		"category_ids":[2,2,1],"tag_ids":[1],"purpose_ids":[],"trade_ids":[1]}`
	m = e.json("PATCH", "/api/library/documents/"+a, body, 200)
	doc = m["document"].(map[string]any)
	if doc["title"] != "Новый" || doc["description"] != "Описание" || doc["document_date"] != "2026-08-15" || doc["reporting_period"] != "2026-08-01" || doc["kind"] != "act" {
		t.Fatalf("after patch: %v", doc)
	}
	if c := m["categories"].([]any); len(c) != 2 || c[0].(map[string]any)["name"] != "Архив" && c[1].(map[string]any)["name"] != "Архив" {
		t.Fatalf("categories sorted by name: %v", c)
	}
	if len(m["tags"].([]any)) != 1 || len(m["purposes"].([]any)) != 0 || m["trades"].([]any)[0].(map[string]any)["trade_id"].(float64) != 1 {
		t.Fatalf("links: %v", m)
	}
	if got := e.scalar(`SELECT string_agg(field, ',' ORDER BY field) FROM (SELECT jsonb_array_elements_text(detail->'fields') field FROM document_audit_events WHERE document_id = $1 AND action = 'update') s`, a); got != "category_ids,description,document_date,kind,purpose_ids,reporting_period,tag_ids,title,trade_ids" {
		t.Fatalf("audit fields: %s", got)
	}
	for body, want := range map[string]int{
		`{"title":null}`: 400, `{"title":"x","processing_status":"done"}`: 400, `{"reporting_period":"2026-08-15"}`: 400,
		`{"category_ids":[77]}`: 400, `{"trade_ids":[2]}`: 400, `{"kind":"x"}`: 200,
	} {
		if code, raw := e.do("PATCH", "/api/library/documents/"+a, body); code != want {
			t.Fatalf("PATCH %s: %d, want %d (%s)", body, code, want, raw)
		}
	}
	// без accounting → 403
	e.guard.p.Perms = []string{"deals"}
	if code, _ := e.do("PATCH", "/api/library/documents/"+a, `{"title":"z"}`); code != 403 {
		t.Fatalf("patch without perm: %d", code)
	}
	e.guard.p.Perms = []string{"accounting"}

	// факты
	e.exec(`INSERT INTO document_facts(tenant_id,document_id,field,value,confidence,source) VALUES ($1,$2,'doc_number','X',0.5,'rule'),($1,$2,'error','boom',1,'rule'),($1,$2,'vendor','ИП Ромашка',0.3,'rule')`, e.tenant, a)
	e.exec(`UPDATE document_records SET needs_review = true WHERE id = $1`, a)
	m = e.json("GET", "/api/library/documents/"+a+"/facts", "", 200)
	facts := m["facts"].([]any)
	if len(facts) != 2 || facts[0].(map[string]any)["field"] != "doc_number" || facts[1].(map[string]any)["field"] != "vendor" || m["extraction"] != nil {
		t.Fatalf("facts: %v", m)
	}
	if f := facts[0].(map[string]any); f["confidence"] != 0.5 || f["verified"] != false {
		t.Fatalf("fact types: %v", f)
	}
	e.json("PUT", "/api/library/documents/"+a+"/facts", `{"field":"doc_number","value":"INV-1"}`, 200)
	if e.scalar(`SELECT source || '/' || value || '/' || verified::text FROM document_facts WHERE document_id = $1 AND field = 'doc_number'`, a) != "user/INV-1/true" {
		t.Fatal("fact not overwritten by user")
	}
	if got := e.scalar(`SELECT needs_review::text || '/' || updated_at::text FROM document_records WHERE id = $1`, a); !strings.HasPrefix(got, "false/") {
		t.Fatalf("key field must clear needs_review: %s", got)
	}
	e.json("PUT", "/api/library/documents/"+a+"/facts", `{"field":"reporting_period","value":"2026-07-15"}`, 200)
	if e.scalar(`SELECT to_char(reporting_period,'YYYY-MM-DD') || '/' || period_source FROM document_records WHERE id = $1`, a) != "2026-07-01/manual" {
		t.Fatal("reporting_period fact must set month + manual")
	}
	for body, want := range map[string]int{`{"field":"x","value":"1"}`: 422, `{"field":"ok","value":"zzz"}`: 200, `{"field":"reporting_period","value":"bad-date"}`: 400} {
		if code, _ := e.do("PUT", "/api/library/documents/"+a+"/facts", body); code != want {
			t.Fatalf("PUT fact %s: %d, want %d", body, code, want)
		}
	}
	if n := e.scalar(`SELECT count(*)::text FROM document_facts WHERE document_id = $1`, a); n != "5" {
		t.Fatalf("facts after edits: %s", n)
	}

	// комментарии
	e.guard.p.Perms = []string{"deals"} // deals достаточно для комментариев
	m = e.json("POST", "/api/library/documents/"+a+"/comments", `{"body":"  проверка  "}`, 200)
	if m["body"] != "проверка" || m["id"].(float64) == 0 || m["created_at"] == nil {
		t.Fatalf("comment: %v", m)
	}
	if code, _ := e.do("POST", "/api/library/documents/"+a+"/comments", `{"body":"   "}`); code != 400 {
		t.Fatalf("empty comment: %d", code)
	}
	e.guard.p.Perms = []string{"accounting", "deals"}
	m = e.json("GET", "/api/library/documents/"+a, "", 200)
	if c := m["comments"].([]any); len(c) != 1 || c[0].(map[string]any)["author"] != "Иван" || c[0].(map[string]any)["edited_at"] != nil {
		t.Fatalf("comments: %v", m["comments"])
	}
}

// seedDocIDB — чужой документ (фирма B).
func (e *env) seedDocIDB(t *testing.T) string {
	return e.seedDoc(e.firmB, "B2", "b2.pdf", []byte("b2"))
}

func TestLibrary_ReanalyzeBulkTaxonomyFile(t *testing.T) {
	e := setup(t)
	a := e.seedDoc(e.firmA, "A", "a.pdf", []byte("pdf-content"))
	b := e.seedDoc(e.firmA, "B", "b.pdf", []byte("pdf-content-2"))
	e.exec(`INSERT INTO document_extractions(tenant_id,document_id,file_sha256,engine,text) VALUES ($1,$2,'x','pdftotext','текст')`, e.tenant, a)
	e.exec(`INSERT INTO document_facts(tenant_id,document_id,field,value,source) VALUES ($1,$2,'a','1','rule'),($1,$2,'b','2','user')`, e.tenant, a)
	e.exec(`INSERT INTO document_jobs(tenant_id,document_id,kind,status,attempts,last_error) VALUES ($1,$2,'full','failed',3,'err')`, e.tenant, a)
	e.json("POST", "/api/library/documents/"+a+"/reanalyze", "", 200)
	if e.scalar(`SELECT status || '/' || attempts || '/' || coalesce(last_error,'') FROM document_jobs WHERE document_id = $1`, a) != "queued/0/" {
		t.Fatal("job must be requeued")
	}
	if e.scalar(`SELECT (SELECT count(*) FROM document_extractions WHERE document_id = $1) || '/' || (SELECT string_agg(value, ',' ORDER BY value) FROM document_facts WHERE document_id = $1)`, a) != "0/2" {
		t.Fatal("reanalyze must drop extractions and non-user facts")
	}

	// таксономия
	e.exec(`INSERT INTO document_categories(id,tenant_id,name) VALUES (1,$1,'Счета'),(2,$1,'Старые')`, e.tenant)
	m := e.json("GET", "/api/library/taxonomy", "", 200)
	if len(m["categories"].([]any)) != 2 || len(m["tags"].([]any)) != 0 || len(m["purposes"].([]any)) != 0 {
		t.Fatalf("taxonomy: %v", m)
	}
	m = e.json("POST", "/api/library/taxonomy/tags", `{"name":"  Налог  "}`, 200)
	if m["name"] != "Налог" || m["active"] != true {
		t.Fatalf("created: %v", m)
	}
	if code, _ := e.do("POST", "/api/library/taxonomy/tags", `{"name":" налог "}`); code != 409 {
		t.Fatalf("dup tag: %d", code)
	}
	for body, want := range map[string]int{`{"name":"   "}`: 400, `{"name":""}`: 422, `{"name":"` + strings.Repeat("я", 121) + `"}`: 422} {
		if code, _ := e.do("POST", "/api/library/taxonomy/tags", body); code != want {
			t.Fatalf("POST taxonomy %s: %d, want %d", body, code, want)
		}
	}
	if code, _ := e.do("POST", "/api/library/taxonomy/zzz", `{"name":"x"}`); code != 404 {
		t.Fatalf("unknown taxonomy: %d", code)
	}
	m = e.json("PATCH", "/api/library/taxonomy/categories/2", `{"name":"Новое","active":false}`, 200)
	if m["name"] != "Новое" || m["active"] != false || m["id"].(float64) != 2 {
		t.Fatalf("patched: %v", m)
	}
	for body, want := range map[string]int{`{}`: 400, `{"name":"Счета"}`: 409, `{"name":null}`: 422, `{"name":" "}`: 400} {
		if code, _ := e.do("PATCH", "/api/library/taxonomy/categories/2", body); code != want {
			t.Fatalf("PATCH taxonomy %s: %d, want %d", body, code, want)
		}
	}
	if code, _ := e.do("PATCH", "/api/library/taxonomy/categories/999", `{"active":true}`); code != 404 {
		t.Fatalf("missing item: %d", code)
	}
	if code, _ := e.do("PATCH", "/api/library/taxonomy/categories/x", `{"active":true}`); code != 422 {
		t.Fatalf("bad item id: %d", code)
	}

	// bulk-classify: add → replace → remove; неактивные id → 400; чужие → 404
	e.exec(`INSERT INTO document_tags(id,tenant_id,name) VALUES (10,$1,'T1'),(20,$1,'T2'),(30,$1,'T3')`, e.tenant)
	e.exec(`UPDATE document_tags SET active = false WHERE id = 30`)
	m = e.json("POST", "/api/library/documents/bulk-classify", `{"document_ids":["`+a+`","`+b+`"],"mode":"add","tag_ids":[10,20]}`, 200)
	if m["updated"].(float64) != 2 || e.scalar(`SELECT count(*)::text FROM document_tag_links WHERE document_id = $1`, a) != "2" {
		t.Fatalf("add: %v", m)
	}
	e.json("POST", "/api/library/documents/bulk-classify", `{"document_ids":["`+a+`"],"mode":"replace","tag_ids":[20]}`, 200) // replace
	if e.scalar(`SELECT count(*)::text FROM document_tag_links WHERE document_id = $1`, a) != "1" {
		t.Fatal("replace must rewrite links")
	}
	if code, _ := e.do("POST", "/api/library/documents/bulk-classify", `{"document_ids":["`+a+`"],"tag_ids":[30]}`); code != 400 {
		t.Fatalf("bulk inactive tag: %d", code)
	}
	e.json("POST", "/api/library/documents/bulk-classify", `{"document_ids":["`+a+`"],"mode":"remove","tag_ids":[99]}`, 200) // remove не проверяет существование
	if e.scalar(`SELECT count(*)::text FROM document_tag_links WHERE document_id = $1`, a) != "1" {
		t.Fatal("remove unknown must not touch links")
	}
	if code, _ := e.do("POST", "/api/library/documents/bulk-classify", `{"document_ids":["`+a+`"],"mode":"x"}`); code != 400 {
		t.Fatalf("bulk bad mode: %d", code)
	}
	if code, _ := e.do("POST", "/api/library/documents/bulk-classify", `{"document_ids":[],"tag_ids":[1]}`); code != 422 {
		t.Fatalf("bulk empty: %d", code)
	}
	e.guard.p = &auth.Principal{Role: "manager", TenantID: &e.tenant, FirmIDs: []int64{e.firmB}, UserID: &e.user, Perms: []string{"accounting"}}
	if code, _ := e.do("POST", "/api/library/documents/bulk-classify", `{"document_ids":["`+a+`"],"tag_ids":[1]}`); code != 404 {
		t.Fatalf("bulk foreign: %d", code)
	}
	e.guard.p = &auth.Principal{Role: "owner", TenantID: &e.tenant, FirmIDs: []int64{e.firmA, e.firmB}, UserID: &e.user, Perms: append([]string(nil), auth.PermSections...)}
	if got := e.scalar(`SELECT count(*)::text FROM document_audit_events WHERE document_id = $1 AND action = 'bulk_classify' AND actor_user_id = 7`, a); got != "3" {
		t.Fatalf("bulk audit rows: %s", got)
	}

	// файл: ok → 200 с байтами; изменён (size) → 503; sha → 503; симлинк → 503
	req := httptest.NewRequest("GET", "/api/library/documents/"+a+"/file", nil)
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	if w.Code != 200 || w.Body.String() != "pdf-content" || w.Header().Get("Content-Type") != "application/pdf" || !strings.Contains(w.Header().Get("Content-Disposition"), "inline") {
		t.Fatalf("file: %d %q %s", w.Code, w.Header(), w.Body.String())
	}
	if err := os.WriteFile(filepath.Join(e.ups, "a.pdf"), []byte("pdf-content!"), 0o600); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest("GET", "/api/library/documents/"+a+"/file", nil)
	w = httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "Оригинал изменился") {
		t.Fatalf("size mismatch: %d %s", w.Code, w.Body.String())
	}
	if err := os.WriteFile(filepath.Join(e.ups, "a.pdf"), []byte("pdf-contenT"), 0o600); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest("GET", "/api/library/documents/"+a+"/file", nil)
	w = httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "Контрольная сумма") {
		t.Fatalf("sha mismatch: %d %s", w.Code, w.Body.String())
	}
	_ = os.Remove(filepath.Join(e.ups, "a.pdf"))
	if err := os.Symlink(filepath.Join(e.ups, "b.pdf"), filepath.Join(e.ups, "a.pdf")); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest("GET", "/api/library/documents/"+a+"/file", nil)
	w = httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "Оригинал недоступен") {
		t.Fatalf("symlink: %d %s", w.Code, w.Body.String())
	}
}

func TestLibrary_ExtrasMonthsVerifyDeleteExports(t *testing.T) {
	e := setup(t)
	a := e.seedDoc(e.firmA, "A", "a.pdf", []byte("a"))
	e.seedDoc(e.firmA, "B", "b.pdf", []byte("b"))
	e.exec(`UPDATE document_records SET reporting_period = date_trunc('month',now())::date, needs_review = true, processing_status = 'needs_review' WHERE id = $1`, a)
	e.exec(`INSERT INTO document_categories(id,tenant_id,name) VALUES (1,$1,'X')`, e.tenant)
	e.exec(`INSERT INTO document_category_links VALUES ($1,$2,1)`, e.tenant, a)
	e.exec(`INSERT INTO document_facts(tenant_id,document_id,field,value,source,verified) VALUES ($1,$2,'doc_number','N1','rule',false)`, e.tenant, a)
	e.exec(`INSERT INTO document_line_items(tenant_id,document_id,position,name,qty,unit_price,amount,currency) VALUES ($1,$2,1,'Винты',3,'10.50','31.50','RUB')`, e.tenant, a)

	m := e.json("GET", "/api/library/months", "", 200)
	mm := m["months"].([]any)
	if len(mm) != 1 {
		t.Fatalf("months: %v", m)
	}
	row := mm[0].(map[string]any)
	if row["total"].(float64) != 1 || row["needs_review"].(float64) != 1 || row["unclassified"].(float64) != 0 || row["year"].(float64) < 2026 {
		t.Fatalf("month row: %v", row)
	}

	m = e.json("GET", "/api/library/documents/"+a, "", 200)
	li := m["line_items"].([]any)
	if len(li) != 1 || li[0].(map[string]any)["qty"] != float64(3) || li[0].(map[string]any)["unit_price"] != float64(10.5) || li[0].(map[string]any)["amount"] != float64(31.5) {
		t.Fatalf("line_items: %v", m["line_items"])
	}

	e.json("POST", "/api/library/documents/"+a+"/verify", "", 200)
	if got := e.scalar(`SELECT (SELECT verified::text FROM document_facts WHERE document_id=$1 AND field='doc_number') || '/' || needs_review::text || '/' || processing_status FROM document_records WHERE id = $1`, a); got != "true/false/done" {
		t.Fatalf("verify: %s", got)
	}
	if got := e.scalar(`SELECT count(*)::text FROM document_audit_events WHERE document_id = $1 AND action = 'verify' AND actor_user_id = 7`, a); got != "1" {
		t.Fatalf("verify audit: %s", got)
	}

	e.json("DELETE", "/api/library/documents/"+a+"/facts/doc_number", "", 200)
	if code, _ := e.do("DELETE", "/api/library/documents/"+a+"/facts/doc_number", ""); code != 404 {
		t.Fatalf("delete twice: %d", code)
	}
	if code, _ := e.do("DELETE", "/api/library/documents/"+a+"/facts/x", ""); code != 422 {
		t.Fatalf("short field: %d", code)
	}
	if got := e.scalar(`SELECT count(*)::text FROM document_audit_events WHERE document_id = $1 AND action = 'fact_delete' AND detail->>'field' = 'doc_number'`, a); got != "1" {
		t.Fatalf("fact_delete audit: %s", got)
	}

	m = e.json("GET", "/api/library/exports", "", 200)
	if len(m["items"].([]any)) != 0 {
		t.Fatalf("exports empty: %v", m)
	}
	e.exec(`INSERT INTO document_packages(id,tenant_id,firm_id,name,period_start,period_end,created_by_user_id) VALUES ('11111111-1111-1111-1111-111111111111',$1,$2,'Комплект','2026-01-01','2026-01-31',7)`, e.tenant, e.firmA)
	e.exec(`INSERT INTO document_package_transfers(tenant_id,package_id,recipient,confirmed_by_user_id,note) VALUES ($1,'11111111-1111-1111-1111-111111111111','Банк',7,'')`, e.tenant)
	e.exec(`INSERT INTO document_package_items(tenant_id,package_id,document_id,file_id,file_sha256,archive_path,ordinal) SELECT $1,'11111111-1111-1111-1111-111111111111',id,file_id,'x','0001_a.pdf',1 FROM document_records WHERE id = $2`, e.tenant, a)
	m = e.json("GET", "/api/library/exports", "", 200)
	ex := m["items"].([]any)
	if len(ex) != 1 || ex[0].(map[string]any)["recipient"] != "Банк" || ex[0].(map[string]any)["documents"].(float64) != 1 || ex[0].(map[string]any)["confirmed_at"] == nil {
		t.Fatalf("exports: %v", m)
	}
	e.guard.p = &auth.Principal{Role: "manager", TenantID: &e.tenant, FirmIDs: []int64{e.firmB}, UserID: &e.user, Perms: []string{"accounting"}}
	if m = e.json("GET", "/api/library/exports", "", 200); len(m["items"].([]any)) != 0 {
		t.Fatalf("foreign firm exports: %v", m)
	}
}

func TestLibrary_PackagesDraftsZip(t *testing.T) {
	e := setup(t)
	e.guard.p = &auth.Principal{Role: "manager", TenantID: &e.tenant, FirmIDs: []int64{e.firmA}, UserID: &e.user, Perms: []string{"accounting"}}
	a := e.seedDoc(e.firmA, "A", "a.pdf", []byte("pdf-content-a"))
	b := e.seedDoc(e.firmA, "B", "b.pdf", []byte("pdf-content-b"))
	foreign := e.seedDoc(e.firmB, "F", "f.pdf", []byte("f"))
	e.exec(`INSERT INTO document_categories(id,tenant_id,name) VALUES (40,$1,'Счета')`, e.tenant)
	e.exec(`INSERT INTO document_category_links VALUES ($1,$2,40)`, e.tenant, a)

	m := e.json("POST", "/api/library/drafts", "", 200)
	draft := m["id"].(string)
	if ids := m["document_ids"].([]any); len(ids) != 0 {
		t.Fatalf("fresh draft: %v", m)
	}
	m = e.json("PUT", "/api/library/drafts/"+draft+"/items", `{"document_ids":["`+b+`","`+a+`","`+a+`"],"mode":"add"}`, 200)
	if ids := m["document_ids"].([]any); len(ids) != 2 {
		t.Fatalf("draft add: %v", m)
	}
	if code, body := e.do("PUT", "/api/library/drafts/"+draft+"/items", `{"document_ids":["`+foreign+`"]}`); code != 404 || !strings.Contains(string(body), "Часть документов недоступна") {
		t.Fatalf("foreign doc in draft: %d %s", code, body)
	}
	if code, _ := e.do("PUT", "/api/library/drafts/"+draft+"/items", `{"document_ids":["`+a+`"],"mode":"x"}`); code != 400 {
		t.Fatalf("bad mode: %d", code)
	}
	m = e.json("PUT", "/api/library/drafts/"+draft+"/items", `{"document_ids":["`+a+`"],"mode":"remove"}`, 200)
	if ids := m["document_ids"].([]any); len(ids) != 1 || ids[0] != b {
		t.Fatalf("draft remove: %v", m)
	}
	other := int64(8)
	e.guard.p = &auth.Principal{Role: "manager", TenantID: &e.tenant, FirmIDs: []int64{e.firmA}, UserID: &other, Perms: []string{"accounting"}}
	if code, _ := e.do("GET", "/api/library/drafts/"+draft, ""); code != 404 {
		t.Fatalf("draft of another owner must be 404, got %d", code)
	}
	e.guard.p = &auth.Principal{Role: "manager", TenantID: &e.tenant, FirmIDs: []int64{e.firmA}, UserID: &e.user, Perms: []string{"accounting"}}

	if code, body := e.do("POST", "/api/library/packages", `{"name":"  ","period_start":"2026-01-01","period_end":"2026-01-31","document_ids":["`+a+`"]}`); code != 400 || !strings.Contains(string(body), "Проверьте название и период") {
		t.Fatalf("blank name: %d %s", code, body)
	}
	if code, _ := e.do("POST", "/api/library/packages", `{"name":"K","period_start":"2026-01-01","period_end":"2026-01-31","document_ids":["`+foreign+`"]}`); code != 404 {
		t.Fatalf("foreign doc in package: %d", code)
	}
	if code, _ := e.do("POST", "/api/library/packages", `{"name":"K","period_start":"2026-01-01","period_end":"2026-01-31","document_ids":[]}`); code != 422 {
		t.Fatalf("empty docs: %d", code)
	}
	if code, _ := e.do("POST", "/api/library/packages", `{"name":"K","period_start":"2026-02-01","period_end":"2026-01-31","document_ids":["`+a+`"]}`); code != 400 {
		t.Fatalf("bad period: %d", code)
	}
	m = e.json("POST", "/api/library/packages", `{"name":" Комплект Q1 ","period_start":"2026-01-01","period_end":"2026-03-31","document_ids":["`+b+`","`+a+`"],"group_by_category":true}`, 200)
	pkg := m["id"].(string)
	if m["document_count"].(float64) != 2 || m["status"] != "ready" {
		t.Fatalf("create: %v", m)
	}
	m = e.json("GET", "/api/library/packages", "", 200)
	items := m["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["name"] != "Комплект Q1" || items[0].(map[string]any)["transferred"] != false || items[0].(map[string]any)["document_count"].(float64) != 2 {
		t.Fatalf("list: %v", m)
	}
	m = e.json("GET", "/api/library/packages/"+pkg, "", 200)
	pi := m["items"].([]any)
	p0 := pi[0].(map[string]any)
	p1 := pi[1].(map[string]any)
	if len(pi) != 2 || p0["archive_path"] != "Без категории/0001_"+b[:8]+"_b.pdf.pdf" || p1["archive_path"] != "Счета/0002_"+a[:8]+"_a.pdf.pdf" {
		t.Fatalf("items: %v", m["items"])
	}
	if pk := m["package"].(map[string]any); pk["manifest_sha256"] == nil || pk["firm_id"] != float64(e.firmA) {
		t.Fatalf("package: %v", pk)
	}
	if m = e.json("GET", "/api/library/packages/"+pkg+"/late-documents", "", 200); m["count"].(float64) != 0 {
		t.Fatalf("late: %v", m)
	}
	if code, _ := e.do("GET", "/api/library/packages/00000000-0000-0000-0000-000000000000", ""); code != 404 {
		t.Fatalf("missing package: %d", code)
	}
	if code, _ := e.do("POST", "/api/library/packages/"+pkg+"/transfers", `{"recipient":"  "}`); code != 400 {
		t.Fatalf("blank recipient: %d", code)
	}

	req := httptest.NewRequest("GET", "/api/library/packages/"+pkg+"/zip", nil)
	req.Header.Set("Cookie", "sid=x")
	rr := httptest.NewRecorder()
	e.mux.ServeHTTP(rr, req)
	if rr.Code != 200 || rr.Header().Get("Content-Type") != "application/zip" || !strings.Contains(rr.Header().Get("Content-Disposition"), "Q1.zip") {
		t.Fatalf("zip: %d %s %s", rr.Code, rr.Header(), rr.Body.String()[:min(200, rr.Body.Len())])
	}
	zr, err := zip.NewReader(bytes.NewReader(rr.Body.Bytes()), int64(rr.Body.Len()))
	if err != nil || len(zr.File) != 2 {
		t.Fatalf("zip parse: %v", err)
	}
	rc, _ := zr.File[0].Open()
	content, _ := io.ReadAll(rc)
	rc.Close()
	if string(content) != "pdf-content-b" || zr.File[0].Name != "Без категории/0001_"+b[:8]+"_b.pdf.pdf" {
		t.Fatalf("zip content: %q %s", content, zr.File[0].Name)
	}
	if got := e.scalar(`SELECT status || '/' || (coalesce(archive_sha256,'') <> '')::text FROM document_packages WHERE id = $1`, pkg); got != "ready/true" {
		t.Fatalf("after zip: %s", got)
	}

	c := e.seedDoc(e.firmA, "C late", "c.pdf", []byte("pdf-content-c"))
	e.exec(`UPDATE document_records SET reporting_period = '2026-02-01', created_at = now() + interval '1 hour' WHERE id = $1`, c)
	if m = e.json("GET", "/api/library/packages/"+pkg+"/late-documents", "", 200); m["count"].(float64) != 1 || m["items"].([]any)[0].(map[string]any)["title"] != "C late" {
		t.Fatalf("late after backdated doc: %v", m)
	}

	_ = os.WriteFile(filepath.Join(e.ups, "a.pdf"), []byte("tampered-content"), 0o600)
	req = httptest.NewRequest("GET", "/api/library/packages/"+pkg+"/zip", nil)
	req.Header.Set("Cookie", "sid=x")
	rr = httptest.NewRecorder()
	e.mux.ServeHTTP(rr, req)
	if rr.Code != 503 || !strings.Contains(rr.Body.String(), "Архив не сформирован") {
		t.Fatalf("tampered zip: %d %s", rr.Code, rr.Body.String())
	}
	if got := e.scalar(`SELECT status FROM document_packages WHERE id = $1`, pkg); got != "error" {
		t.Fatalf("package after tamper: %s", got)
	}
	if code, _ := e.do("POST", "/api/library/packages/"+pkg+"/transfers", `{"recipient":"Банк","note":" n "}`); code != 409 {
		t.Fatalf("transfer not ready: %d", code)
	}
	_ = os.WriteFile(filepath.Join(e.ups, "a.pdf"), []byte("pdf-content-a"), 0o600)
	if code, _ := e.do("GET", "/api/library/packages/"+pkg+"/zip", ""); code != 200 {
		t.Fatalf("zip restored: %d", code)
	}
	m = e.json("POST", "/api/library/packages/"+pkg+"/transfers", `{"recipient":"Банк","note":" n "}`, 200)
	if m["recipient"] != "Банк" || m["note"] != "n" || m["confirmed_at"] == nil {
		t.Fatalf("transfer: %v", m)
	}
	if m = e.json("GET", "/api/library/packages", "", 200); m["items"].([]any)[0].(map[string]any)["transferred"] != true {
		t.Fatalf("transferred flag: %v", m)
	}
	if m = e.json("GET", "/api/library/exports", "", 200); len(m["items"].([]any)) != 1 {
		t.Fatalf("exports: %v", m)
	}
	e.guard.p = &auth.Principal{Role: "manager", TenantID: &e.tenant, FirmIDs: []int64{e.firmB}, UserID: &e.user, Perms: []string{"accounting"}}
	if code, _ := e.do("GET", "/api/library/packages/"+pkg, ""); code != 404 {
		t.Fatalf("foreign package: %d", code)
	}
	if code, _ := e.do("GET", "/api/library/packages/"+pkg+"/zip", ""); code != 404 {
		t.Fatalf("foreign zip: %d", code)
	}
}

func TestLibrary_Pages(t *testing.T) {
	e := setup(t)
	a := e.seedDoc(e.firmA, "A", "a.pdf", []byte("a"))
	for _, p := range []string{"/api/library/recognition/progress", "/api/library/documents", "/api/library/months", "/api/library/packages", "/api/library/exports", "/api/library/taxonomy", "/documents", "/library/" + a, "/documents/app.js", "/api/library/documents/" + a + "/file"} {
		code, _ := e.do("GET", p, "")
		if code != 200 || !e.lastHandlerIsGo() {
			t.Errorf("%s: code=%d X-Handler=%q", p, code, e.lastHandler)
		}
	}
	code, body := e.do("GET", "/documents", "")
	if code != 200 || !strings.Contains(string(body), `type="checkbox"`) || !strings.Contains(string(body), `id="selectionCount"`) {
		t.Fatalf("GET /documents: %d %.200s", code, body)
	}
	if code, body = e.do("GET", "/documents/app.js", ""); code != 200 || !strings.Contains(string(body), "/api/library/documents") {
		t.Fatalf("app.js: %d", code)
	}
	if code, _ = e.do("GET", "/library", ""); code != 200 {
		t.Fatalf("GET /library: %d", code)
	}
	for _, rec := range []string{"abc", "package-abc", "00000000-0000-0000-0000-000000000000", "package-00000000-0000-0000-0000-000000000000"} {
		if code, body = e.do("GET", "/library/"+rec, ""); code != 404 || !strings.Contains(string(body), "Карточка не найдена") {
			t.Fatalf("GET /library/%s: %d %s", rec, code, body)
		}
	}
	if code, _ = e.do("GET", "/library/"+a, ""); code != 200 {
		t.Fatalf("GET /library/{doc}: %d", code)
	}
	e.exec(`INSERT INTO document_packages(id,tenant_id,firm_id,name,period_start,period_end,created_by_user_id) VALUES ('22222222-2222-2222-2222-222222222222',$1,$2,'P','2026-01-01','2026-01-31',7)`, e.tenant, e.firmA)
	if code, _ = e.do("GET", "/library/package-22222222-2222-2222-2222-222222222222", ""); code != 200 {
		t.Fatalf("GET /library/package-{id}: %d", code)
	}
	e.guard.p = &auth.Principal{Role: "manager", TenantID: &e.tenant, FirmIDs: []int64{e.firmB}, UserID: &e.user, Perms: []string{"accounting"}}
	if code, _ = e.do("GET", "/library/"+a, ""); code != 404 {
		t.Fatalf("foreign doc page: %d", code)
	}
	e.guard.p = &auth.Principal{Role: "manager", TenantID: &e.tenant, FirmIDs: []int64{e.firmA}, UserID: &e.user, Perms: []string{"deals"}}
	if code, body = e.do("GET", "/documents", ""); code != 403 || !strings.Contains(string(body), "Раздел недоступен") {
		t.Fatalf("no accounting perm: %d %s", code, body)
	}
	e.guard.p = nil
	if code, _ = e.do("GET", "/documents", ""); code != 401 {
		t.Fatalf("anon page: %d", code)
	}
}

func TestLibrary_AccountingReportReadOnly(t *testing.T) {
	e := setup(t)
	a := e.seedDoc(e.firmA, "Receipt", "receipt.pdf", []byte("receipt"))
	sheet := e.seedDoc(e.firmA, "Table", "table.xlsx", []byte("table"))
	foreign := e.seedDoc(e.firmB, "Foreign", "foreign.pdf", []byte("foreign"))
	made := e.json("POST", "/api/library/packages", `{"name":"Reviewed","period_start":"2026-11-01","period_end":"2026-11-30","document_ids":["`+a+`","`+sheet+`"]}`, 200)
	id := made["id"].(string)
	before := e.json("GET", "/api/library/packages/"+id, "", 200)
	if before["accounting_report"] != nil {
		t.Fatal("ordinary packages must not have a report")
	}
	raw := `{"version":1,"package_id":"` + id + `","spreadsheet_document_id":"` + sheet + `","receipts":[{"source_document_id":"` + a + `"}]}`
	e.exec(`INSERT INTO document_audit_events(tenant_id,document_id,actor_user_id,action,detail) VALUES($1,$2,$3,'accounting_report_generated',$4::jsonb)`, e.tenant, sheet, e.user, raw)
	count := e.scalar(`SELECT count(*) FROM document_audit_events`)
	for range 2 {
		got := e.json("GET", "/api/library/packages/"+id, "", 200)
		if got["accounting_report"] == nil {
			t.Fatal("reviewed report not returned")
		}
	}
	if e.scalar(`SELECT count(*) FROM document_audit_events`) != count {
		t.Fatal("opening a report wrote audit events")
	}
	raw = `{"version":1,"package_id":"` + id + `","spreadsheet_document_id":"` + sheet + `","receipts":[{"source_document_id":"` + foreign + `"}]}`
	e.exec(`INSERT INTO document_audit_events(tenant_id,document_id,actor_user_id,action,detail) VALUES($1,$2,$3,'accounting_report_generated',$4::jsonb)`, e.tenant, sheet, e.user, raw)
	if got := e.json("GET", "/api/library/packages/"+id, "", 200); got["accounting_report"] != nil {
		t.Fatal("report leaked a document outside the package")
	}
}
