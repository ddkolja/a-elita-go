package library

// Страницы раздела «Документы» (4.12): /documents — новая статическая страница (web/documents),
// /library и /library/{record} — parity с app/documents/page.py (тот же HTML+JS).

import (
	"errors"
	"net/http"
	"regexp"

	"github.com/jackc/pgx/v5"

	"github.com/ddkolja/a-elita-go/internal/auth"
	"github.com/ddkolja/a-elita-go/internal/httpx"
	"github.com/ddkolja/a-elita-go/web"
)

var recordRE = regexp.MustCompile(`(?i)^(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|package-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)

// Pages регистрирует HTML-маршруты: /documents (+ app.js), /library, /library/{record}.
func (d Deps) Pages(mux *http.ServeMux, mw Guard) {
	page := func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		if p == nil || !p.HasPerm("accounting") {
			httpx.Error(w, r, http.StatusForbidden, "Раздел недоступен")
			return
		}
		b, err := web.DocumentsPage()
		if err != nil {
			writeErr(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(b) //nolint:errcheck // ответ клиенту; обрыв соединения не меняет состояние
	}
	mux.Handle("GET /documents", mw.RequirePage(goHeader(http.HandlerFunc(page))))
	mux.Handle("GET /documents/", mw.RequirePage(goHeader(http.HandlerFunc(page))))
	mux.Handle("GET /library", mw.RequirePage(goHeader(http.HandlerFunc(page))))
	mux.Handle("GET /library/{record}", mw.RequirePage(goHeader(http.HandlerFunc(d.recordPage))))
	mux.Handle("GET /documents/app.js", goHeader(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := web.DocumentsApp()
		if err != nil {
			writeErr(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(b) //nolint:errcheck // ответ клиенту
	})))
}

// recordPage — page.py library_record: путь = uuid или package-uuid, иначе 404; существование в доступных фирмах.
func (d Deps) recordPage(w http.ResponseWriter, r *http.Request) {
	record := r.PathValue("record")
	if !recordRE.MatchString(record) {
		httpx.Error(w, r, http.StatusNotFound, "Карточка не найдена")
		return
	}
	tenant, firms, err := access(r)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	ctx := r.Context()
	var found int
	if len(record) > 8 && record[:8] == "package-" {
		err = d.Pool.QueryRow(ctx, `SELECT 1 FROM document_packages p WHERE p.id = $1 AND p.tenant_id = $2
			AND (p.firm_id IS NULL OR p.firm_id = ANY($3))
			AND NOT EXISTS (SELECT 1 FROM document_package_items i JOIN document_records d ON d.tenant_id = i.tenant_id AND d.id = i.document_id
			WHERE i.tenant_id = p.tenant_id AND i.package_id = p.id AND NOT d.firm_id = ANY($4))`, record[8:], tenant, firms, firms).Scan(&found)
	} else {
		err = d.Pool.QueryRow(ctx, `SELECT 1 FROM document_records WHERE id = $1 AND tenant_id = $2 AND firm_id = ANY($3)`, record, tenant, firms).Scan(&found)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Error(w, r, http.StatusNotFound, "Карточка не найдена")
		return
	}
	if err != nil {
		writeErr(w, r, err)
		return
	}
	b, err := web.DocumentsPage()
	if err != nil {
		writeErr(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b) //nolint:errcheck // ответ клиенту
}
