// Package jobs — перенос app/documents/recognition/queue.py на Go (фаза 4.8, D4):
// таблица document_jobs как очередь, stale 'running' реактивируется, job создаётся только если
// нет extraction для текущего sha256 оригинала (ENSURE_SQL 1:1). Без ML/LLM — детерминированные SQL.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Параметры очереди — queue.py:23-25.
const (
	KindFull       = "full"
	StaleRunning   = 10 * time.Minute
	MaxAttempts    = 3
	StatusQueued   = "queued"
	StatusRunning  = "running"
	StatusDone     = "done"
	StatusFailed   = "failed"
	StatusSkipped  = "skipped"
	DocumentError  = "error"
	lastErrorLimit = 400
)

// ErrNoJob — очередь пуста.
var ErrNoJob = errors.New("jobs: no job available")

// Job — строка очереди, полученная Claim.
type Job struct {
	ID         int64
	TenantID   int64
	DocumentID string
	StorageKey string
	MimeType   string
	Attempts   int // до инкремента (как в queue.py)
}

// Queue — доступ к таблице document_jobs.
type Queue struct {
	db *pgxpool.Pool
}

// New — очередь поверх пула (схема задаётся в search_path подключения).
func New(db *pgxpool.Pool) *Queue { return &Queue{db: db} }

// ensureWhere — общее условие ENSURE_SQL (queue.py:27-42, 1:1).
const ensureWhere = `
SELECT d.tenant_id, d.id, 'full'
FROM document_records d
JOIN stored_files f ON f.tenant_id = d.tenant_id AND f.id = d.file_id
WHERE NOT EXISTS (
    SELECT 1 FROM document_extractions e
    WHERE e.tenant_id = d.tenant_id AND e.document_id = d.id
      AND e.file_sha256 = f.sha256
) AND NOT EXISTS (
    SELECT 1 FROM document_jobs j
    WHERE j.tenant_id = d.tenant_id AND j.document_id = d.id
      AND j.kind = 'full' AND j.status IN ('queued', 'running', 'done')
)`

// Ensure — создать job'ы для всех документов без extraction для текущего sha256.
// Возвращает число созданных. Периодический вызов — в Worker.
func (q *Queue) Ensure(ctx context.Context) (int, error) {
	tag, err := q.db.Exec(ctx, "INSERT INTO document_jobs(tenant_id, document_id, kind)"+ensureWhere+
		" ON CONFLICT (tenant_id, document_id, kind) DO NOTHING")
	if err != nil {
		return 0, fmt.Errorf("jobs ensure: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// EnsureDocument — job ровно для одного документа (reprocess-all, загрузка).
func (q *Queue) EnsureDocument(ctx context.Context, tenantID int64, documentID string) (int, error) {
	tag, err := q.db.Exec(ctx, "INSERT INTO document_jobs(tenant_id, document_id, kind)"+ensureWhere+
		" AND d.tenant_id = $1 AND d.id = $2 ON CONFLICT (tenant_id, document_id, kind) DO NOTHING", tenantID, documentID)
	if err != nil {
		return 0, fmt.Errorf("jobs ensure document: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// Claim — атомарно забрать один queued job (FOR UPDATE SKIP LOCKED: конкуренты не получают
// один job) и реактивировать stale running (started_at < now()-10 мин). Свежие первыми.
func (q *Queue) Claim(ctx context.Context) (Job, error) {
	tx, err := q.db.Begin(ctx)
	if err != nil {
		return Job{}, fmt.Errorf("jobs claim begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `UPDATE document_jobs SET status='queued', started_at=NULL
	    WHERE status='running' AND started_at < now() - make_interval(secs => $1)`, StaleRunning.Seconds()); err != nil {
		return Job{}, fmt.Errorf("jobs claim stale: %w", err)
	}
	row := tx.QueryRow(ctx, `
SELECT j.id, j.attempts, j.tenant_id, d.id::text, f.storage_key, f.mime_type
FROM document_jobs j
JOIN document_records d ON d.tenant_id = j.tenant_id AND d.id = j.document_id
JOIN stored_files f ON f.tenant_id = d.tenant_id AND f.id = d.file_id
WHERE j.status = 'queued'
ORDER BY d.received_at DESC, j.id
LIMIT 1 FOR UPDATE OF j SKIP LOCKED`)
	var j Job
	if err := row.Scan(&j.ID, &j.Attempts, &j.TenantID, &j.DocumentID, &j.StorageKey, &j.MimeType); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Job{}, ErrNoJob
		}
		return Job{}, fmt.Errorf("jobs claim pick: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE document_jobs SET status='running', started_at=now(), attempts=attempts+1
	    WHERE id=$1`, j.ID); err != nil {
		return Job{}, fmt.Errorf("jobs claim mark: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Job{}, fmt.Errorf("jobs claim commit: %w", err)
	}
	return j, nil
}

// Complete — job обработан: outcome "skipped" → skipped, иначе done (queue.py:118-123).
func (q *Queue) Complete(ctx context.Context, jobID int64, outcome string) error {
	status := StatusDone
	if outcome == StatusSkipped {
		status = StatusSkipped
	}
	_, err := q.db.Exec(ctx, `UPDATE document_jobs SET status=$1, finished_at=now() WHERE id=$2`, status, jobID)
	if err != nil {
		return fmt.Errorf("jobs complete: %w", err)
	}
	return nil
}

// Fail — попытка не удалась: <3 попыток → обратно в queued, иначе failed и документ в error
// (queue.py:100-116). attemptsAfter — фактическое число попыток после инкремента.
func (q *Queue) Fail(ctx context.Context, j Job, attemptErr error) error {
	attempts := j.Attempts + 1
	failed := attempts >= MaxAttempts
	status := StatusQueued
	if failed {
		status = StatusFailed
	}
	msg := attemptErr.Error()
	if len(msg) > lastErrorLimit {
		msg = msg[:lastErrorLimit]
	}
	tx, err := q.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("jobs fail begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE document_jobs SET status=$1, last_error=$2,
	    finished_at=CASE WHEN $3 THEN now() ELSE NULL END WHERE id=$4`, status, msg, failed, j.ID); err != nil {
		return fmt.Errorf("jobs fail update: %w", err)
	}
	if failed {
		if _, err := tx.Exec(ctx, `UPDATE document_records SET processing_status='error', updated_at=now()
		    WHERE tenant_id=$1 AND id=$2`, j.TenantID, j.DocumentID); err != nil {
			return fmt.Errorf("jobs fail document: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("jobs fail commit: %w", err)
	}
	return nil
}

// Progress — счётчики для UI (queue.py:132-141).
type Progress struct {
	Queued  int64 `json:"queued"`
	Running int64 `json:"running"`
	Done    int64 `json:"done"`
	Failed  int64 `json:"failed"`
}

func (q *Queue) Progress(ctx context.Context) (Progress, error) {
	var p Progress
	err := q.db.QueryRow(ctx, `SELECT
	    count(*) FILTER (WHERE status='queued'),
	    count(*) FILTER (WHERE status='running'),
	    count(*) FILTER (WHERE status='done'),
	    count(*) FILTER (WHERE status='failed')
	    FROM document_jobs`).Scan(&p.Queued, &p.Running, &p.Done, &p.Failed)
	if err != nil {
		return Progress{}, fmt.Errorf("jobs progress: %w", err)
	}
	return p, nil
}

// Requeue — принудительный пересчёт документа (routes.py:343-348): job в queued, attempts=0.
func (q *Queue) Requeue(ctx context.Context, tenantID int64, documentID string) error {
	_, err := q.db.Exec(ctx, `INSERT INTO document_jobs(tenant_id, document_id, kind, status)
	    VALUES ($1, $2, 'full', 'queued')
	    ON CONFLICT (tenant_id, document_id, kind) DO UPDATE SET
	        status='queued', attempts=0, last_error='', started_at=NULL, finished_at=NULL`, tenantID, documentID)
	if err != nil {
		return fmt.Errorf("jobs requeue: %w", err)
	}
	return nil
}

// Cancel — снять queued/running job'ы документа (удаление документа).
func (q *Queue) Cancel(ctx context.Context, tenantID int64, documentID string) error {
	_, err := q.db.Exec(ctx, `DELETE FROM document_jobs
	    WHERE tenant_id=$1 AND document_id=$2 AND status IN ('queued', 'running')`, tenantID, documentID)
	if err != nil {
		return fmt.Errorf("jobs cancel: %w", err)
	}
	return nil
}
