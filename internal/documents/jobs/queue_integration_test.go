//go:build integration

package jobs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ddkolja/a-elita-go/internal/dbtest"
)

func fixture(t *testing.T) (*Queue, *pgxpool.Pool) {
	t.Helper()
	pool := dbtest.Schema(t)
	dbtest.ApplyLegacyDocuments(t, pool)
	return New(pool), pool
}

// doc — документ с оригиналом; возвращает id документа.
var docAge int

// doc — документ с оригиналом; каждый следующий на 1 секунду старше (свежие первыми в Claim).
func doc(t *testing.T, pool *pgxpool.Pool, tenant int64, sha string) string {
	t.Helper()
	var id string
	docAge++
	if err := pool.QueryRow(context.Background(),
		`WITH f AS (INSERT INTO stored_files (tenant_id, storage_key, sha256) VALUES ($1, 'k/'||$2::text, $2) RETURNING id)
		 INSERT INTO document_records (tenant_id, firm_id, file_id, received_at, processing_status)
		 SELECT $1, 1, f.id, now() - make_interval(secs => $3), 'unprocessed' FROM f RETURNING id`, tenant, sha, docAge).Scan(&id); err != nil {
		t.Fatalf("doc: %v", err)
	}
	return id
}

func count(t *testing.T, pool *pgxpool.Pool, q string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func TestQueue_EnsureOncePerDocument(t *testing.T) {
	q, pool := fixture(t)
	ctx := context.Background()
	doc(t, pool, 1, "aaaa1")
	doc(t, pool, 1, "bbbb2")
	// у этого документа extraction для текущего sha256 уже есть → job не нужен
	ready := doc(t, pool, 1, "cccc3")
	if _, err := pool.Exec(ctx, `INSERT INTO document_extractions (tenant_id, document_id, file_sha256, engine)
	    VALUES (1, $1, 'cccc3', 'text')`, ready); err != nil {
		t.Fatal(err)
	}
	n, err := q.Ensure(ctx)
	if err != nil || n != 2 {
		t.Fatalf("ensure: n=%d err=%v", n, err)
	}
	n, err = q.Ensure(ctx)
	if err != nil || n != 0 {
		t.Fatalf("ensure twice: n=%d err=%v", n, err)
	}
	// extraction для другого sha256 (файл заменён) → job нужен
	changed := doc(t, pool, 1, "dddd4")
	if _, err := pool.Exec(ctx, `INSERT INTO document_extractions (tenant_id, document_id, file_sha256, engine)
	    VALUES (1, $1, 'old', 'text')`, changed); err != nil {
		t.Fatal(err)
	}
	n, err = q.Ensure(ctx)
	if err != nil || n != 1 {
		t.Fatalf("ensure after sha change: n=%d err=%v", n, err)
	}
	if got := count(t, pool, `SELECT count(*) FROM document_jobs`); got != 3 {
		t.Fatalf("jobs=%d", got)
	}
}

func TestQueue_ConcurrentClaimDistinct(t *testing.T) {
	q, pool := fixture(t)
	ctx := context.Background()
	for _, s := range []string{"aaaa1", "bbbb2", "cccc3", "dddd4"} {
		doc(t, pool, 1, s)
	}
	if _, err := q.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := map[int64]bool{}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			j, err := q.Claim(ctx)
			if err != nil {
				t.Errorf("claim: %v", err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if seen[j.ID] {
				t.Errorf("job %d claimed twice", j.ID)
			}
			seen[j.ID] = true
		}()
	}
	wg.Wait()
	if len(seen) != 4 {
		t.Fatalf("distinct jobs=%d", len(seen))
	}
	if _, err := q.Claim(ctx); !errors.Is(err, ErrNoJob) {
		t.Fatalf("empty queue: err=%v", err)
	}
	if got := count(t, pool, `SELECT count(*) FROM document_jobs WHERE status='running' AND attempts=1 AND started_at IS NOT NULL`); got != 4 {
		t.Fatalf("running with attempts=1: %d", got)
	}
}

func TestQueue_StaleRunningRequeued(t *testing.T) {
	q, pool := fixture(t)
	ctx := context.Background()
	stale := doc(t, pool, 1, "aaaa1")
	fresh := doc(t, pool, 1, "bbbb2")
	if _, err := q.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE document_jobs SET status='running', started_at=now()-interval '11 minutes' WHERE document_id=$1`, stale); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE document_jobs SET status='running', started_at=now()-interval '2 minutes' WHERE document_id=$1`, fresh); err != nil {
		t.Fatal(err)
	}
	j, err := q.Claim(ctx)
	if err != nil {
		t.Fatalf("claim stale: %v", err)
	}
	if j.DocumentID != stale {
		t.Fatalf("claimed %s, want stale %s", j.DocumentID, stale)
	}
	if got := count(t, pool, `SELECT count(*) FROM document_jobs WHERE document_id=$1 AND status='running' AND started_at < now()-interval '90 seconds'`, fresh); got != 1 {
		t.Fatalf("fresh running must stay untouched: %d", got)
	}
	if _, err := q.Claim(ctx); !errors.Is(err, ErrNoJob) {
		t.Fatalf("fresh running must not be claimed: %v", err)
	}
}

func TestQueue_FailAttemptsThenFailedAndDocumentError(t *testing.T) {
	q, pool := fixture(t)
	ctx := context.Background()
	id := doc(t, pool, 1, "aaaa1")
	if _, err := q.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("pdftotext failed: boom")
	for attempt := 1; attempt <= MaxAttempts; attempt++ {
		j, err := q.Claim(ctx)
		if err != nil {
			t.Fatalf("claim #%d: %v", attempt, err)
		}
		if j.Attempts != attempt-1 {
			t.Fatalf("attempt #%d: job.Attempts=%d", attempt, j.Attempts)
		}
		if err := q.Fail(ctx, j, boom); err != nil {
			t.Fatal(err)
		}
		if attempt < MaxAttempts {
			if got := count(t, pool, `SELECT count(*) FROM document_jobs WHERE id=$1 AND status='queued' AND attempts=$2 AND last_error LIKE 'pdftotext%'`, j.ID, attempt); got != 1 {
				t.Fatalf("attempt #%d: job must be queued again", attempt)
			}
			if got := count(t, pool, `SELECT count(*) FROM document_records WHERE id=$1 AND processing_status='error'`, id); got != 0 {
				t.Fatalf("attempt #%d: document must not be error yet", attempt)
			}
		}
	}
	if got := count(t, pool, `SELECT count(*) FROM document_jobs WHERE status='failed' AND attempts=3 AND finished_at IS NOT NULL`); got != 1 {
		t.Fatalf("failed job: %d", got)
	}
	if got := count(t, pool, `SELECT count(*) FROM document_records WHERE id=$1 AND processing_status='error'`, id); got != 1 {
		t.Fatal("document must be error after 3 attempts")
	}
}

func TestQueue_CompleteRequeueCancelProgress(t *testing.T) {
	q, pool := fixture(t)
	ctx := context.Background()
	a := doc(t, pool, 1, "aaaa1")
	b := doc(t, pool, 1, "bbbb2")
	c := doc(t, pool, 1, "cccc3")
	d := doc(t, pool, 1, "dddd4") // получит job только через Requeue (Ensure ниже — до его вставки нет)
	if _, err := q.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	// Complete: ready → done, skipped → skipped (fresh first: a, b; c остаётся queued)
	j, err := q.Claim(ctx)
	if err != nil || j.DocumentID != a {
		t.Fatalf("fresh first: %v %v", j.DocumentID, err)
	}
	if err := q.Complete(ctx, j.ID, "ready"); err != nil {
		t.Fatal(err)
	}
	j, err = q.Claim(ctx)
	if err != nil || j.DocumentID != b {
		t.Fatalf("second: %v %v", j.DocumentID, err)
	}
	if err := q.Complete(ctx, j.ID, "skipped"); err != nil {
		t.Fatal(err)
	}
	// Requeue существующего skipped → queued, attempts=0
	if err := q.Requeue(ctx, 1, b); err != nil {
		t.Fatal(err)
	}
	if got := count(t, pool, `SELECT count(*) FROM document_jobs WHERE document_id=$1 AND status='queued' AND attempts=0`, b); got != 1 {
		t.Fatalf("requeue: %d", got)
	}
	// Requeue нового (без job) — вставляет
	if err := q.Requeue(ctx, 1, d); err != nil {
		t.Fatal(err)
	}
	if got := count(t, pool, `SELECT count(*) FROM document_jobs WHERE document_id=$1 AND status='queued'`, d); got != 1 {
		t.Fatalf("requeue insert: %d", got)
	}
	p, err := q.Progress(ctx)
	if err != nil || p.Done != 1 || p.Queued != 3 {
		t.Fatalf("progress: %+v err=%v", p, err)
	}
	// Cancel: queued/running удаляются, done/skipped остаются
	if err := q.Cancel(ctx, 1, b); err != nil {
		t.Fatal(err)
	}
	if got := count(t, pool, `SELECT count(*) FROM document_jobs WHERE document_id=$1`, b); got != 0 {
		t.Fatalf("cancel: %d", got)
	}
	if got := count(t, pool, `SELECT count(*) FROM document_jobs WHERE document_id IN ($1,$2,$3)`, a, c, d); got != 3 {
		t.Fatalf("cancel must keep others: %d", got)
	}
}

func TestWorker_ProcessesAllAndRetries(t *testing.T) {
	q, pool := fixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	shas := []string{"aaaa1", "bbbb2", "cccc3", "dddd4", "eeee5", "ffff6"}
	for _, s := range shas {
		doc(t, pool, 1, s)
	}
	if _, err := q.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	processed := map[string]int{}
	done := make(chan struct{}, 32)
	w := NewWorker(q, ProcessorFunc(func(_ context.Context, j Job) (string, error) {
		mu.Lock()
		n := processed[j.DocumentID]
		processed[j.DocumentID] = n + 1
		mu.Unlock()
		if j.StorageKey == "k/aaaa1" && n == 0 {
			return "", errors.New("transient")
		}
		if j.StorageKey == "k/bbbb2" {
			return "skipped", nil
		}
		return "ready", nil
	}), 2)
	w.SetTiming(20*time.Millisecond, time.Hour)
	w.OnResult(func(_ Job, _ string, _ error) { done <- struct{}{} })
	go func() { _ = w.Run(ctx) }() //nolint:errcheck // результат проверяется по состоянию очереди
	// 6 job'ов + 1 повтор = 7 результатов
	for i := 0; i < 7; i++ {
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("timeout waiting result %d", i)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for count(t, pool, `SELECT count(*) FROM document_jobs WHERE status IN ('done','skipped')`) != 6 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if got := count(t, pool, `SELECT count(*) FROM document_jobs WHERE status IN ('done','skipped')`); got != 6 {
		t.Fatalf("finished=%d", got)
	}
	if got := count(t, pool, `SELECT count(*) FROM document_jobs WHERE status='skipped'`); got != 1 {
		t.Fatalf("skipped=%d", got)
	}
	mu.Lock()
	retries := 0
	for _, n := range processed {
		if n > 1 {
			retries++
		}
	}
	mu.Unlock()
	if retries != 1 {
		t.Fatalf("exactly one document must be processed twice, got %d", retries)
	}
}
