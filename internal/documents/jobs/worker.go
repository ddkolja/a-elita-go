package jobs

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// Параметры цикла — queue.py:23-24 (poll 3 c, ensure 300 c).
const (
	PollInterval  = 3 * time.Second
	EnsureEvery   = 300 * time.Second
	DefaultWorker = 2
)

// Processor — обработка одного job'а (pipeline.ProcessDocument, фаза 4.9).
// Возвращает outcome "ready"/"skipped"/"done" или ошибку попытки.
type Processor interface {
	Process(ctx context.Context, j Job) (outcome string, err error)
}

// ProcessorFunc — адаптер для функции.
type ProcessorFunc func(ctx context.Context, j Job) (string, error)

// Process реализует Processor.
func (f ProcessorFunc) Process(ctx context.Context, j Job) (string, error) { return f(ctx, j) }

// Worker — цикл: Ensure каждые 300 c, N воркеров Claim → Process → Complete/Fail.
type Worker struct {
	q        *Queue
	proc     Processor
	workers  int
	poll     time.Duration
	ensure   time.Duration
	log      *slog.Logger
	onResult func(j Job, outcome string, err error) // для тестов
}

// NewWorker — воркер с параметрами Python-цикла по умолчанию.
func NewWorker(q *Queue, proc Processor, workers int) *Worker {
	if workers <= 0 {
		workers = DefaultWorker
	}
	return &Worker{q: q, proc: proc, workers: workers, poll: PollInterval, ensure: EnsureEvery, log: slog.Default()}
}

// SetTiming — интервалы (тесты).
func (w *Worker) SetTiming(poll, ensure time.Duration) {
	w.poll, w.ensure = poll, ensure
}

// SetLogger — логгер.
func (w *Worker) SetLogger(l *slog.Logger) { w.log = l }

// OnResult — callback после каждого job'а (тесты; nil в проде).
func (w *Worker) OnResult(f func(j Job, outcome string, err error)) { w.onResult = f }

// Run — блокирует до отмены ctx. Ошибка Ensure/Claim не останавливает цикл (queue.py:127-129).
func (w *Worker) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	wg.Add(w.workers)
	for i := 0; i < w.workers; i++ {
		go func() {
			defer wg.Done()
			w.loop(ctx)
		}()
	}
	// Периодический Ensure — одна горутина на воркера-цикла (не конкурирует за строки: ON CONFLICT DO NOTHING).
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(w.ensure)
		defer t.Stop()
		if n, err := w.q.Ensure(ctx); err != nil {
			w.log.Warn("recognition ensure", "err", err)
		} else if n > 0 {
			w.log.Info("recognition queue: new jobs", "count", n)
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if n, err := w.q.Ensure(ctx); err != nil {
					w.log.Warn("recognition ensure", "err", err)
				} else if n > 0 {
					w.log.Info("recognition queue: new jobs", "count", n)
				}
			}
		}
	}()
	wg.Wait()
	return nil
}

func (w *Worker) loop(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		j, err := w.q.Claim(ctx)
		switch {
		case errors.Is(err, ErrNoJob):
			if !sleepCtx(ctx, w.poll) {
				return
			}
			continue
		case err != nil:
			if !sleepCtx(ctx, w.poll*5) {
				return
			}
			continue
		}
		outcome, err := w.proc.Process(ctx, j)
		if w.onResult != nil {
			w.onResult(j, outcome, err)
		}
		if err != nil {
			if ferr := w.q.Fail(ctx, j, err); ferr != nil {
				w.log.Error("recognition job fail update", "job", j.ID, "err", ferr)
			}
			w.log.Warn("recognition job attempt failed", "job", j.ID, "attempt", j.Attempts+1, "err", err.Error())
			continue
		}
		if cerr := w.q.Complete(ctx, j.ID, outcome); cerr != nil {
			w.log.Error("recognition job complete update", "job", j.ID, "err", cerr)
		}
		w.log.Info("recognition job done", "job", j.ID, "outcome", outcome, "document", j.DocumentID)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
