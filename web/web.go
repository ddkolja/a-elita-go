// Package web — статические страницы, дословно вынесенные из легаси скриптом
// scripts/extract_pages.py (app/web_ui.py → web/*.html). Правки только через скрипт.
package web

import (
	"embed"
	"strings"
)

//go:embed *.html
var fs embed.FS

// Render отдаёт страницу с подстановкой плейсхолдеров (как LOGIN_PAGE.replace в admin.py:1303).
func Render(name string, vars map[string]string) (string, error) {
	b, err := fs.ReadFile(name)
	if err != nil {
		return "", err
	}
	s := string(b)
	for k, v := range vars {
		s = strings.ReplaceAll(s, k, v)
	}
	return s, nil
}
