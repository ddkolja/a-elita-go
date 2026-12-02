package web

import (
	"strings"
	"testing"
)

// TestDocumentsPage — приёмка 4.12: страница содержит чекбоксы, счётчик выбранного,
// адаптив <900px и ссылку на API библиотеки; внешних зависимостей (CDN) нет.
func TestDocumentsPage(t *testing.T) {
	page, err := DocumentsPage()
	if err != nil {
		t.Fatal(err)
	}
	s := string(page)
	for _, want := range []string{`type="checkbox"`, `id="selectAll"`, `id="selectionCount"`, `id="months"`, `@media(max-width:900px)`, `src="/documents/app.js"`} {
		if !strings.Contains(s, want) {
			t.Errorf("index.html lacks %s", want)
		}
	}
	for _, banned := range []string{"http://", "https://", "<script>"} {
		if strings.Contains(s, banned) {
			t.Errorf("index.html must not reference external resources / inline scripts: %s", banned)
		}
	}
	js, err := DocumentsApp()
	if err != nil {
		t.Fatal(err)
	}
	j := string(js)
	for _, want := range []string{"/api/library/documents", "/api/library/months", "/api/library/packages", "/api/library/exports", "/verify", "method:'DELETE'", "/reanalyze", "/bulk-classify", "/api/library/drafts"} {
		if !strings.Contains(j, want) {
			t.Errorf("app.js lacks %s", want)
		}
	}
	for _, banned := range []string{"http://", "https://", "import(", "require("} {
		if strings.Contains(j, banned) {
			t.Errorf("app.js must be dependency-free: %s", banned)
		}
	}
}
