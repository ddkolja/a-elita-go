package web

import "embed"

// documentsFS — раздел «Документы» (фаза 4.12, D11): ванильный HTML/JS без сборки,
// потребляет Go-API /api/library/*. Пишется вручную (не скриптом extract_pages.py).
//
//go:embed documents/*.html documents/*.js
var documentsFS embed.FS

// DocumentsPage — index.html раздела.
func DocumentsPage() ([]byte, error) { return documentsFS.ReadFile("documents/index.html") }

// DocumentsApp — app.js раздела.
func DocumentsApp() ([]byte, error) { return documentsFS.ReadFile("documents/app.js") }
