// Package library — HTTP API библиотеки документов: порт app/documents/routes.py 1:1
// (список, карточка, факты, таксономия, комментарии, оригинал). Пакеты — в
// internal/documents/packages (фаза 4.11), страница /library — в web (4.12).
package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ddkolja/a-elita-go/internal/auth"
	"github.com/ddkolja/a-elita-go/internal/httpx"
)

// Deps — зависимости обработчиков.
type Deps struct {
	Pool    *pgxpool.Pool
	Uploads string // UPLOADS_PATH; "" — как в Python: <каталог БД>/uploads (там БД = PostgreSQL, поэтому пусто = только корень)
}

// errAPI — ответ с HTTP-статусом (Python: HTTPException(status, detail)).
func errAPI(status int, msg string) error { return &httpx.APIError{Status: status, Msg: msg} }

// Guard — сессия + принципал в контексте (auth.Middleware.Require); в тестах — подставной.
type Guard interface {
	Require(next http.Handler) http.Handler
	RequirePage(next http.Handler) http.Handler
}

// goHeader — `X-Handler: go` на ответах обработчиков вне wrapper `g` (файл, ZIP, страницы).
func goHeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Handler", "go")
		next.ServeHTTP(w, r)
	})
}

// Routes регистрирует маршруты; guard.Require — сессия (require_auth), раздел — как в Python.
func (d Deps) Routes(mux *http.ServeMux, mw Guard) {
	g := func(sections []string, h func(r *http.Request) (any, error)) http.Handler {
		return mw.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Handler", "go")
			p, _ := auth.FromContext(r.Context())
			if p == nil || !p.HasPerm(sections...) {
				httpx.Error(w, r, http.StatusForbidden, "Раздел недоступен")
				return
			}
			v, err := h(r)
			if err != nil {
				writeErr(w, r, err)
				return
			}
			if loc, ok := v.(redirect); ok {
				http.Redirect(w, r, string(loc), http.StatusSeeOther)
				return
			}
			httpx.WriteJSON(w, http.StatusOK, v)
		}))
	}
	acct := []string{"accounting"}
	both := []string{"accounting", "deals"}

	mux.Handle("GET /api/library/documents", g(both, d.listDocuments))
	mux.Handle("GET /api/library/docflow", g(acct, d.docflow))
	mux.Handle("GET /api/library/recognition/progress", g(acct, d.recognitionProgress))
	mux.Handle("GET /api/library/documents/{document_id}", g(both, d.documentDetail))
	mux.Handle("PATCH /api/library/documents/{document_id}", g(acct, d.updateDocument))
	mux.Handle("GET /api/library/documents/{document_id}/facts", g(both, d.documentFacts))
	mux.Handle("PUT /api/library/documents/{document_id}/facts", g(acct, d.editFact))
	mux.Handle("POST /api/library/documents/{document_id}/reanalyze", g(acct, d.reanalyze))
	mux.Handle("POST /api/library/documents/{document_id}/comments", g(both, d.addComment))
	mux.Handle("GET /api/library/documents/{document_id}/file", mw.Require(goHeader(d.fileHandler(both))))
	mux.Handle("POST /api/library/documents/bulk-classify", g(acct, d.bulkClassify))
	mux.Handle("GET /api/library/taxonomy", g(both, d.taxonomy))
	mux.Handle("POST /api/library/taxonomy/{name}", g(acct, d.taxonomyCreate))
	mux.Handle("PATCH /api/library/taxonomy/{name}/{item_id}", g(acct, d.taxonomyUpdate))
	mux.Handle("GET /api/library/trades", g(both, d.libraryTrades))
	mux.Handle("GET /api/library/months", g(both, d.months))
	mux.Handle("GET /api/library/exports", g(acct, d.exports))
	mux.Handle("POST /api/library/documents/{document_id}/verify", g(acct, d.verify))
	mux.Handle("DELETE /api/library/documents/{document_id}/facts/{field}", g(acct, d.deleteFact))
	mux.Handle("POST /api/library/drafts", g(acct, d.createDraft))
	mux.Handle("GET /api/library/drafts/{draft_id}", g(acct, d.getDraft))
	mux.Handle("PUT /api/library/drafts/{draft_id}/items", g(acct, d.updateDraft))
	mux.Handle("POST /api/library/packages", g(acct, d.createPackage))
	mux.Handle("GET /api/library/packages", g(acct, d.listPackages))
	mux.Handle("GET /api/library/packages/{package_id}", g(acct, d.packageDetail))
	mux.Handle("GET /api/library/packages/{package_id}/late-documents", g(acct, d.lateDocuments))
	mux.Handle("GET /api/library/packages/{package_id}/zip", mw.Require(goHeader(http.HandlerFunc(d.downloadPackage))))
	mux.Handle("POST /api/library/packages/{package_id}/transfers", g(acct, d.confirmTransfer))
	mux.Handle("GET /library/source/{source_type}/{source_id}", g(acct, d.sourceDocument))
}

func writeErr(w http.ResponseWriter, r *http.Request, err error) {
	var api *httpx.APIError
	if errors.As(err, &api) {
		httpx.Error(w, r, api.Status, api.Msg)
		return
	}
	slog.Error("library handler", "path", r.URL.Path, "err", err)
	httpx.Error(w, r, http.StatusInternalServerError, "Internal Server Error")
}

// access — routes.py:62: tenant и фирмы; role=client или нет фирм → 403.
func access(r *http.Request) (tenant int64, firms []int64, err error) {
	p, _ := auth.FromContext(r.Context())
	if p == nil || p.TenantID == nil || len(p.FirmIDs) == 0 || p.Role == "client" {
		return 0, nil, errAPI(http.StatusForbidden, "Документы недоступны")
	}
	return *p.TenantID, p.FirmIDs, nil
}

// documentRow — `d.*` + поля файла: ключи в порядке колонок (FastAPI dict_row).
type documentRow struct {
	ID               pgtype.UUID `json:"id"`
	TenantID         int64       `json:"tenant_id"`
	FirmID           int64       `json:"firm_id"`
	FileID           pgtype.UUID `json:"file_id"`
	Title            string      `json:"title"`
	Kind             string      `json:"kind"`
	ReceivedAt       pyTime      `json:"received_at"`
	DocumentDate     pyDate      `json:"document_date"`
	ReportingPeriod  pyDate      `json:"reporting_period"`
	ProcessingStatus string      `json:"processing_status"`
	Description      string      `json:"description"`
	CreatedAt        pyTime      `json:"created_at"`
	UpdatedAt        pyTime      `json:"updated_at"`
	PeriodSource     string      `json:"period_source"`
	NeedsReview      bool        `json:"needs_review"`
	StorageKey       string      `json:"storage_key"`
	OriginalName     string      `json:"original_name"`
	MimeType         string      `json:"mime_type"`
	ByteSize         int64       `json:"byte_size"`
	SHA256           string      `json:"sha256"`
}

// ---- сериализация в формате Python/FastAPI -----------------------------------

// pyDate — date: "YYYY-MM-DD" / null.
type pyDate struct {
	t  time.Time
	ok bool
}

func (d *pyDate) Scan(v any) error {
	if v == nil {
		d.ok = false
		return nil
	}
	t, ok := v.(time.Time)
	if !ok {
		return fmt.Errorf("pyDate: unsupported %T", v)
	}
	d.t, d.ok = t, true
	return nil
}

func (d pyDate) MarshalJSON() ([]byte, error) {
	if !d.ok {
		return []byte("null"), nil
	}
	return []byte(`"` + d.t.Format("2006-01-02") + `"`), nil
}

// pyTime — timestamptz так, как его печатает Python isoformat(): UTC, микросекунды только если есть.
type pyTime struct {
	t  time.Time
	ok bool
}

func (t *pyTime) Scan(v any) error {
	if v == nil {
		t.ok = false
		return nil
	}
	if ts, ok := v.(time.Time); ok {
		t.t, t.ok = ts.UTC(), true
		return nil
	}
	return fmt.Errorf("pyTime: unsupported %T", v)
}

func (t pyTime) MarshalJSON() ([]byte, error) {
	if !t.ok {
		return []byte("null"), nil
	}
	s := t.t.Format("2006-01-02T15:04:05")
	if us := t.t.Nanosecond() / 1000; us != 0 {
		s += fmt.Sprintf(".%06d", us)
	}
	return []byte(`"` + s + `+00:00"`), nil
}

// pyNum — numeric так, как FastAPI кодирует Decimal: целое → int, иначе float.
type pyNum struct {
	n  pgtype.Numeric
	ok bool
}

func (n *pyNum) Scan(v any) error {
	if v == nil {
		n.ok = false
		return nil
	}
	switch x := v.(type) {
	case pgtype.Numeric:
		n.n, n.ok = x, true
		return nil
	case string:
		if err := n.n.Scan(x); err != nil {
			return err
		}
		n.ok = true
		return nil
	case []byte:
		if err := n.n.Scan(string(x)); err != nil {
			return err
		}
		n.ok = true
		return nil
	}
	return fmt.Errorf("pyNum: unsupported %T", v)
}

func (n pyNum) MarshalJSON() ([]byte, error) {
	if !n.ok {
		return []byte("null"), nil
	}
	// целое (Decimal.as_tuple().exponent >= 0) → int
	if n.n.Int != nil && !n.n.NaN && n.n.InfinityModifier == 0 && n.n.Exp >= 0 {
		i := new(big.Int).Set(n.n.Int)
		if n.n.Exp > 0 {
			i.Mul(i, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n.n.Exp)), nil))
		}
		return []byte(i.String()), nil
	}
	f, _ := n.n.Float64Value()
	b, err := floatBytes(f.Float64)
	if err != nil {
		return nil, err
	}
	return b, nil
}

func floatBytes(f float64) ([]byte, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, fmt.Errorf("pyFloat: not finite")
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return []byte(s), nil
}

// ---- разбор запроса ------------------------------------------------------------

// pathUUID — path-параметр как UUID (FastAPI: невалидный → 422).
func pathUUID(r *http.Request, name string) (pgtype.UUID, error) {
	v := r.PathValue(name)
	var id pgtype.UUID
	if err := id.Scan(v); err != nil {
		return id, errAPI(http.StatusUnprocessableEntity, "Неверный идентификатор")
	}
	return id, nil
}

// queryInt — int | None из query; пусто → not set.
func queryInt(r *http.Request, name string) (val int64, ok bool, err error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return 0, false, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, false, errAPI(http.StatusUnprocessableEntity, "Неверное число")
	}
	return n, true, nil
}

// queryBool — needs_review: FastAPI принимает "true"/"1"/"false"/"0" (иначе 422).
func queryBool(r *http.Request, name string) (bool, error) {
	raw := r.URL.Query().Get(name)
	switch raw {
	case "", "false", "0", "off", "no":
		return false, nil
	case "true", "1", "on", "yes":
		return true, nil
	}
	return false, errAPI(http.StatusUnprocessableEntity, "Неверное значение")
}

// queryDate — date | None (YYYY-MM-DD, иначе 422).
func queryDate(r *http.Request, name string) (pgtype.Date, bool, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return pgtype.Date{}, false, nil
	}
	t, err := time.Parse("2006-01-02", raw)
	if err != nil {
		return pgtype.Date{}, false, errAPI(http.StatusUnprocessableEntity, "Неверная дата")
	}
	return pgtype.Date{Time: t, Valid: true}, true, nil
}

func parseDate(raw string) (time.Time, error) {
	return time.Parse("2006-01-02", raw)
}

// pathInt — path-параметр int (FastAPI: невалидный → 422).
func pathInt(r *http.Request, name string) (int64, error) {
	v, ok, err := func() (int64, bool, error) {
		raw := r.PathValue(name)
		n, err := strconv.ParseInt(raw, 10, 64)
		return n, raw != "", err
	}()
	if err != nil || !ok {
		return 0, errAPI(http.StatusUnprocessableEntity, "Неверное число")
	}
	return v, nil
}

func trimSpace(s string) string { return strings.TrimSpace(s) }

func join(parts []string, sep string) string { return strings.Join(parts, sep) }

func encodeUUID(id pgtype.UUID) string { return id.String() }

// bodySet — тело JSON как map (pydantic model_fields_set: только присутствующие ключи).
func bodySet(r *http.Request) (map[string]json.RawMessage, error) {
	var raw map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		return nil, errAPI(http.StatusUnprocessableEntity, "Неверное тело запроса")
	}
	if raw == nil {
		raw = map[string]json.RawMessage{}
	}
	return raw, nil
}

// bodyString — str | None с ограничением длины (Field(max_length)); ok=false — ключа нет.
func bodyString(m map[string]json.RawMessage, key string, maxLen int) (val *string, ok bool, err error) {
	raw, ok := m[key]
	if !ok {
		return nil, false, nil
	}
	if string(raw) == "null" {
		return nil, true, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, true, errAPI(http.StatusUnprocessableEntity, "Неверное значение: "+key)
	}
	if maxLen > 0 && len([]rune(s)) > maxLen {
		return nil, true, errAPI(http.StatusUnprocessableEntity, "Слишком длинное значение: "+key)
	}
	return &s, true, nil
}

// bodyStringMin — str с min_length..max_length (TaxonomyName: 1..120).
func bodyStringMin(m map[string]json.RawMessage, key string, minLen, maxLen int) (string, error) {
	raw, ok := m[key]
	if !ok || string(raw) == "null" {
		return "", errAPI(http.StatusUnprocessableEntity, "Обязательное поле: "+key)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", errAPI(http.StatusUnprocessableEntity, "Неверное значение: "+key)
	}
	if n := len([]rune(s)); n < minLen || (maxLen > 0 && n > maxLen) {
		return "", errAPI(http.StatusUnprocessableEntity, "Неверная длина: "+key)
	}
	return s, nil
}

// bodyBool — bool | None (TaxonomyPatch.active).
func bodyBool(m map[string]json.RawMessage, key string) (val *bool, ok bool, err error) {
	raw, ok := m[key]
	if !ok {
		return nil, false, nil
	}
	if string(raw) == "null" {
		return nil, true, nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, true, errAPI(http.StatusUnprocessableEntity, "Неверное значение: "+key)
	}
	return &b, true, nil
}

// bodyIDs — list[int] | None.
func bodyIDs(m map[string]json.RawMessage, key string) (ids []int64, ok bool, err error) {
	raw, has := m[key]
	if !has {
		return nil, false, nil
	}
	if string(raw) == "null" {
		return nil, true, nil
	}
	if err := json.Unmarshal(raw, &ids); err != nil {
		return nil, true, errAPI(http.StatusUnprocessableEntity, "Неверное значение: "+key)
	}
	return ids, true, nil
}

// bodyDate — date | None.
func bodyDate(m map[string]json.RawMessage, key string) (*time.Time, bool, error) {
	raw, ok := m[key]
	if !ok {
		return nil, false, nil
	}
	if string(raw) == "null" {
		return nil, true, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, true, errAPI(http.StatusUnprocessableEntity, "Неверное значение: "+key)
	}
	t, err := parseDate(s)
	if err != nil {
		return nil, true, errAPI(http.StatusUnprocessableEntity, "Неверная дата: "+key)
	}
	return &t, true, nil
}

// taxonomies — routes.py:83 TAXONOMY (порядок ключей как в Python: categories, tags, purposes).
var taxonomies = []struct{ Name, Table, Link, Column string }{
	{"categories", "document_categories", "document_category_links", "category_id"},
	{"tags", "document_tags", "document_tag_links", "tag_id"},
	{"purposes", "document_purposes", "document_purpose_links", "purpose_id"},
}

func taxonomyByName(name string) *struct{ Name, Table, Link, Column string } {
	for i := range taxonomies {
		if taxonomies[i].Name == name {
			return &taxonomies[i]
		}
	}
	return nil
}

// uniqueIDs — list(dict.fromkeys(ids)): без дублей, порядок сохранён.
func uniqueIDs(ids []int64) []int64 {
	seen := map[int64]bool{}
	var out []int64
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// bodyStrings — список строк (null → nil, ок).
func bodyStrings(m map[string]json.RawMessage, key string) (vals []string, ok bool, err error) {
	raw, has := m[key]
	if !has {
		return nil, false, nil
	}
	if string(raw) == "null" {
		return nil, true, nil
	}
	if err := json.Unmarshal(raw, &vals); err != nil {
		return nil, true, errAPI(http.StatusUnprocessableEntity, "Неверное значение: "+key)
	}
	return vals, true, nil
}

// resolveUpload — routes.py:415-422: путь оригинала; подмена/симлинк → ошибка.
func resolveUpload(root, key string) (string, error) {
	if filepath.Base(key) != key || key == "." || key == ".." || key == "" {
		return "", errAPI(http.StatusInternalServerError, "Неверный путь файла")
	}
	path := filepath.Join(root, key)
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink != 0 {
		return "", errAPI(http.StatusServiceUnavailable, "Оригинал недоступен")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", errAPI(http.StatusServiceUnavailable, "Оригинал недоступен")
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil || filepath.Dir(resolved) != resolvedRoot {
		return "", errAPI(http.StatusServiceUnavailable, "Оригинал недоступен")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", errAPI(http.StatusServiceUnavailable, "Оригинал недоступен")
	}
	return resolved, nil
}
