//go:build integration

package documents

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/ddkolja/a-elita-go/internal/dbtest"
	"github.com/ddkolja/a-elita-go/migrations"
)

// TestMigration0003_StatusMappingUpThenDown — приёмка 4.6: на копии схемы (пустая схема +
// DocumentsDDL) up → счётчики статусов сходятся (sum старых = sum новых), down работает и
// возвращает старые статусы с сохранённым needs_review.
func TestMigration0003_StatusMappingUpThenDown(t *testing.T) {
	pool := dbtest.Schema(t)
	dbtest.ApplyLegacyDocuments(t, pool)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// Легаси-данные: 2 unprocessed, 1 processing, 3 ready (из них 1 needs_review), 1 error
	for i := 0; i < 7; i++ {
		status, review := "unprocessed", false
		switch {
		case i == 2:
			status = "processing"
		case i == 3 || i == 4 || i == 5:
			status = "ready"
			review = i == 5
		case i == 6:
			status = "error"
		}
		exec(`INSERT INTO document_records (tenant_id, firm_id, file_id, received_at, processing_status, needs_review)
		      VALUES (1, 1, gen_random_uuid(), now(), $1, $2)`, status, review)
	}
	exec(`INSERT INTO document_extractions (tenant_id, document_id, file_sha256, engine, text)
	      SELECT 1, id, 'abc', 'text', 'Invoice INV-123 Kokku EUR 100.00' FROM document_records WHERE processing_status = 'ready' LIMIT 1`)

	sqldb := stdlib.OpenDB(*pool.Config().ConnConfig)
	t.Cleanup(func() { _ = sqldb.Close() })
	// users — для 00002 (sessions FK)
	exec(`CREATE TABLE users (id bigint PRIMARY KEY, tenant_id bigint)`)

	goose.SetBaseFS(migrations.FS)
	t.Cleanup(func() { goose.SetBaseFS(nil) })
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpContext(ctx, sqldb, "."); err != nil {
		t.Fatalf("goose up: %v", err)
	}
	counts := func() map[string]int {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT processing_status, count(*) FROM document_records GROUP BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		m := map[string]int{}
		for rows.Next() {
			var s string
			var n int
			if err := rows.Scan(&s, &n); err != nil {
				t.Fatal(err)
			}
			m[s] = n
		}
		return m
	}
	got := counts()
	want := map[string]int{"pending": 2, "processing": 1, "done": 2, "needs_review": 1, "error": 1}
	if len(got) != len(want) {
		t.Fatalf("status counts = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("status %q = %d, want %d (all: %v)", k, got[k], v, got)
		}
	}
	// обратная совместимость: Python ('ready'/'unprocessed') продолжает работать после миграции
	if _, err := pool.Exec(ctx, `UPDATE document_records SET processing_status='ready'
	    WHERE id = (SELECT id FROM document_records WHERE processing_status='done' LIMIT 1)`); err != nil {
		t.Fatalf("legacy status 'ready' must stay allowed for Python during rollback: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE document_records SET processing_status='unprocessed'
	    WHERE id = (SELECT id FROM document_records WHERE processing_status='pending' LIMIT 1)`); err != nil {
		t.Fatalf("legacy status 'unprocessed' must stay allowed: %v", err)
	}
	// после этого в таблице 1 ready (бывш. done) и 1 unprocessed (бывш. pending) — учтено в проверке down
	// новые объекты
	var ok bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'document_records' AND column_name IN ('operation_date','verified_at') GROUP BY table_name HAVING count(*) = 2)`).Scan(&ok); err != nil || !ok {
		t.Fatalf("operation_date/verified_at: ok=%v err=%v", ok, err)
	}
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE schemaname = current_schema() AND indexname IN ('document_extractions_search_idx','document_facts_value_trgm_idx','document_jobs_doc_idx','stored_files_tenant_idx') GROUP BY schemaname HAVING count(*) = 4)`).Scan(&ok); err != nil || !ok {
		t.Fatalf("indexes: ok=%v err=%v", ok, err)
	}
	var hits int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM document_extractions WHERE search_vector @@ to_tsquery('simple', 'kokku')`).Scan(&hits); err != nil || hits != 1 {
		t.Fatalf("search_vector hits=%d err=%v", hits, err)
	}
	var ver string
	if err := pool.QueryRow(ctx, `SELECT v FROM kv WHERE k = 'rules_version'`).Scan(&ver); err != nil || ver == "" {
		t.Fatalf("kv rules_version=%q err=%v", ver, err)
	}
	var docID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM document_records WHERE processing_status = 'error' LIMIT 1`).Scan(&docID); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO document_line_items (tenant_id, document_id, position, name, qty, unit_price, amount, currency) VALUES (1, $1, 1, 'Widget', 2, 10.5, 21, 'EUR')`, docID)
	exec(`DELETE FROM document_records WHERE id = $1`, docID)
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM document_line_items`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("line items must cascade: n=%d err=%v", left, err)
	}

	// Down
	if err := goose.DownContext(ctx, sqldb, "."); err != nil {
		t.Fatalf("goose down: %v", err)
	}
	// document_records — легаси-таблица, она остаётся; проверяем обратное отображение статусов.
	got = counts()
	wantDown := map[string]int{"unprocessed": 2, "processing": 1, "ready": 3}
	for k, v := range wantDown {
		if got[k] != v {
			t.Fatalf("after down status %q = %d, want %d (all: %v)", k, got[k], v, got)
		}
	}
	var review int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM document_records WHERE processing_status = 'ready' AND needs_review`).Scan(&review); err != nil || review != 1 {
		t.Fatalf("needs_review preserved: n=%d err=%v", review, err)
	}
	if err := pool.QueryRow(ctx, `SELECT to_regclass('document_line_items') IS NULL`).Scan(&ok); err != nil || !ok {
		t.Fatalf("document_line_items dropped: ok=%v err=%v", ok, err)
	}
}
