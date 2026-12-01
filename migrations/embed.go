// Package migrations вшивает SQL-миграции в бинарник.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
