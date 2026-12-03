package dbtest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// LegacySourcesDDL — минимальные копии легаси-таблиц, на которые ссылается importer.py
// (aelita_tg_inbox, work_diary_event_files, document_ingestions, trade_files, company_files,
// platform_files, expenses) — только колонки, читаемые запросами legacy.SOURCES.
// Требует firms/trades (DocumentsDDL).
const LegacySourcesDDL = `
CREATE TABLE aelita_tg_inbox (id bigserial PRIMARY KEY, tenant_id bigint, firm_id bigint, filename text, original_name text,
	mime text, file_hash text, created bigint, month text, mode text, trade_id bigint);
CREATE TABLE work_diary_notes (id bigserial PRIMARY KEY, firm_id bigint);
CREATE TABLE work_diary_event_files (id bigserial PRIMARY KEY, tenant_id bigint, source text, source_id bigint, filename text,
	original_name text, mime text, created bigint);
CREATE TABLE document_ingestions (id bigserial PRIMARY KEY, firm_id bigint, filename text, original_name text, file_hash text,
	created bigint, trade_id bigint, kind text);
CREATE TABLE trade_files (id bigserial PRIMARY KEY, trade_id bigint, filename text, orig_name text, created bigint, kind text);
CREATE TABLE companies (id bigserial PRIMARY KEY, firm_id bigint);
CREATE TABLE company_files (id bigserial PRIMARY KEY, company_id bigint, filename text, orig_name text, created bigint, kind text);
CREATE TABLE platforms (id bigserial PRIMARY KEY, firm_id bigint);
CREATE TABLE platform_files (id bigserial PRIMARY KEY, platform_id bigint, filename text, orig_name text, created bigint, kind text);
CREATE TABLE expenses (id bigserial PRIMARY KEY, firm_id bigint, receipt_file text, file_hash text, trade_id bigint, ts bigint, doc_kind text);
`

// ApplyLegacySources — применить LegacySourcesDDL в тестовой схеме.
func ApplyLegacySources(t testing.TB, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), LegacySourcesDDL); err != nil {
		t.Fatalf("legacy sources ddl: %v", err)
	}
}
