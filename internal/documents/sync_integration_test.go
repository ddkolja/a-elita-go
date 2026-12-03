//go:build integration

package documents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ddkolja/a-elita-go/internal/dbtest"
	"github.com/ddkolja/a-elita-go/internal/documents/jobs"
)

func writeFile(t *testing.T, uploads, name, content string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(uploads, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func mustExec(t *testing.T, pool *pgxpool.Pool, ctx context.Context, q string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func count(t *testing.T, pool *pgxpool.Pool, q string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// syncFixture — легаси-схема документов + библиотека + легаси-источники + миграции.
func syncFixture(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	pool := dbtest.Schema(t)
	dbtest.ApplyLegacyDocuments(t, pool)
	dbtest.ApplyLibrary(t, pool)
	dbtest.ApplyLegacySources(t, pool)
	dbtest.MigrateUp(t, pool)
	return pool, t.TempDir()
}

// TestBackfillIdempotent — 4.14: порт importer.backfill: создание из легаси-ссылок, связь со сделкой,
// повторный запуск — 0 создано; затем Ensure → 2 job'а, повторно → 0 (рестарт ничего не дублирует).
func TestBackfillIdempotent(t *testing.T) {
	pool, uploads := syncFixture(t)
	ctx := context.Background()
	writeFile(t, uploads, "tg.pdf", "tg-content")
	writeFile(t, uploads, "ing.pdf", "ing-content")
	mustExec(t, pool, ctx, `INSERT INTO firms (id, tenant_id, name) VALUES (3, 7, 'Alpha') ON CONFLICT DO NOTHING`)
	mustExec(t, pool, ctx, `INSERT INTO trades (id, firm_id, number) VALUES (11, 3, 'T-1')`)
	mustExec(t, pool, ctx, `INSERT INTO aelita_tg_inbox (id, tenant_id, firm_id, filename, original_name, mime, file_hash, created, month, mode)
		VALUES (1, 7, 3, 'tg.pdf', 'ТГ фото.pdf', 'application/pdf', $1, 1700000000, '2026-03', 'receipts')`, writeFile(t, uploads, "tg.pdf", "tg-content"))
	mustExec(t, pool, ctx, `INSERT INTO document_ingestions (id, firm_id, filename, original_name, file_hash, created, trade_id, kind)
		VALUES (5, 3, 'ing.pdf', 'ing.pdf', $1, 1700000001, 11, 'invoice')`, writeFile(t, uploads, "ing.pdf", "ing-content"))

	// 1) файл без оригинала → ошибка, транзакция откачена целиком (оригиналы не тронуты)
	mustExec(t, pool, ctx, `INSERT INTO company_files (id, company_id, filename, orig_name, created) VALUES (1, 1, 'missing.pdf', 'x', 1)`)
	mustExec(t, pool, ctx, `INSERT INTO companies (id, firm_id) VALUES (1, 3)`)
	if _, err := Backfill(ctx, pool, uploads); err == nil {
		t.Fatal("missing original must fail the whole backfill")
	}
	if n := count(t, pool, "SELECT count(*) FROM document_records"); n != 0 {
		t.Fatalf("backfill must be atomic, got %d records", n)
	}
	mustExec(t, pool, ctx, `DELETE FROM company_files`)

	// 2) первый запуск: 2 файла, 2 документа, 2 источника, 1 связь со сделкой
	st, err := Backfill(ctx, pool, uploads)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if st.FilesChecked != 2 || st.DocumentsCreated != 2 || st.SourcesLinked != 2 || st.StoredFilesCreated != 2 {
		t.Fatalf("first backfill stats: %+v", st)
	}
	if n := count(t, pool, "SELECT count(*) FROM document_trade_links"); n != 1 {
		t.Fatalf("trade links: %d", n)
	}
	if n := count(t, pool, "SELECT count(*) FROM document_records WHERE reporting_period = '2026-03-01'"); n != 1 {
		t.Fatalf("telegram doc with current month: %d", n)
	}
	var period string
	if err := pool.QueryRow(ctx, `SELECT to_char(reporting_period,'YYYY-MM-DD') FROM document_records WHERE reporting_period = '2026-03-01'`).Scan(&period); period != "2026-03-01" {
		t.Fatalf("telegram reporting_period: %q %v", period, err)
	}

	// 3) повторный запуск — идемпотентен
	st2, err := Backfill(ctx, pool, uploads)
	if err != nil {
		t.Fatalf("backfill 2: %v", err)
	}
	if st2.DocumentsCreated != 0 || st2.SourcesLinked != 0 || st2.AlreadyLinkedFiles != 2 || st2.StoredFilesCreated != 0 {
		t.Fatalf("second backfill must be no-op: %+v", st2)
	}
	if n := count(t, pool, "SELECT count(*) FROM document_records"); n != 2 {
		t.Fatalf("no duplicate documents: %d", n)
	}

	// 4) -reprocess-all: очередь для всех без extraction; повтор — 0 новых
	q := jobs.New(pool)
	if n, err := q.ReprocessAll(ctx); err != nil || n != 2 {
		t.Fatalf("reprocess-all first: %d %v", n, err)
	}
	if n, err := q.ReprocessAll(ctx); err != nil || n != 0 {
		t.Fatalf("reprocess-all second (restart): %d %v", n, err)
	}

	// 5) дубликаты: тот же контент под другим ключом — отчёт находит, ничего не удаляется
	writeFile(t, uploads, "tg-copy.pdf", "tg-content")
	mustExec(t, pool, ctx, `WITH f AS (INSERT INTO stored_files (tenant_id, storage_key, sha256, original_name, mime_type)
		VALUES (7, 'tg-copy.pdf', $1, 'copy.pdf', 'application/pdf') RETURNING id)
		INSERT INTO document_records (tenant_id, firm_id, file_id, title, kind, received_at) SELECT 7, 3, f.id, 'copy', 'other', now() FROM f`, writeFile(t, uploads, "tg-copy.pdf", "tg-content"))
	dups, err := Duplicates(ctx, pool)
	if err != nil || len(dups) != 1 || len(dups[0].DocumentIDs) != 2 || len(dups[0].StorageKeys) != 2 {
		b, _ := json.Marshal(dups)
		t.Fatalf("duplicates: %s %v", b, err)
	}
	if n := count(t, pool, "SELECT count(*) FROM document_records"); n != 3 {
		t.Fatalf("duplicates must not be deleted: %d", n)
	}
}

// TestSyncTelegramFile — sync.py: новая запись inbox → документ; повтор — без изменений; trade_id → связь.
func TestSyncTelegramFile(t *testing.T) {
	pool, uploads := syncFixture(t)
	ctx := context.Background()
	writeFile(t, uploads, "tg9.pdf", "nine")
	mustExec(t, pool, ctx, `INSERT INTO firms (id, tenant_id, name) VALUES (3, 7, 'Alpha') ON CONFLICT DO NOTHING`)
	mustExec(t, pool, ctx, `INSERT INTO trades (id, firm_id, number) VALUES (21, 3, 'T-9')`)
	mustExec(t, pool, ctx, `INSERT INTO aelita_tg_inbox (id, tenant_id, firm_id, filename, original_name, mime, file_hash, created, month, mode, trade_id)
		VALUES (9, 7, 3, 'tg9.pdf', 'Девять.pdf', NULL, $1, 1700000000, '2026-05', 'invoices', 21)`, writeFile(t, uploads, "tg9.pdf", "nine"))
	for i := 0; i < 2; i++ {
		if err := SyncTelegramFile(ctx, pool, uploads, 9); err != nil {
			t.Fatalf("sync %d: %v", i, err)
		}
	}
	if n := count(t, pool, "SELECT count(*) FROM document_records"); n != 1 {
		t.Fatalf("sync must create exactly one document: %d", n)
	}
	if n := count(t, pool, "SELECT count(*) FROM document_sources WHERE source_type='telegram' AND source_id=9"); n != 1 {
		t.Fatalf("telegram source: %d", n)
	}
	if n := count(t, pool, "SELECT count(*) FROM document_trade_links WHERE trade_id=21"); n != 1 {
		t.Fatalf("trade link: %d", n)
	}
	if n := count(t, pool, "SELECT count(*) FROM document_records WHERE kind='invoice' AND reporting_period = '2026-05-01'"); n != 1 {
		t.Fatalf("invoice doc: %d", n)
	}
	// подмена оригинала после сохранения — ошибка, БД не меняется
	goodHash := writeFile(t, uploads, "tg9.pdf", "nine")
	writeFile(t, uploads, "tg9.pdf", "tampered")
	mustExec(t, pool, ctx, `INSERT INTO aelita_tg_inbox (id, tenant_id, firm_id, filename, file_hash, created, mode) VALUES (10, 7, 3, 'tg9.pdf', $1, 1, 'receipts')`, goodHash)
	if err := SyncTelegramFile(ctx, pool, uploads, 10); err == nil {
		t.Fatal("checksum mismatch must fail")
	}
	if n := count(t, pool, "SELECT count(*) FROM document_sources WHERE source_id=10"); n != 0 {
		t.Fatalf("failed sync must not link: %d", n)
	}
}
