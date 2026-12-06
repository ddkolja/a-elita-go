// worker — фоновые процессы A-Elita: очередь распознавания документов (4.8/4.9), сверка легаси-файлов
// с библиотекой (4.14, порт reconcile.py). Разовые режимы:
//
//	-reprocess-all  — поставить job'ы всем документам без extraction для текущего sha256 и выйти
//	-duplicates      — отчёт по дублям оригиналов (stored_files.sha256) в JSON и выйти
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ddkolja/a-elita-go/internal/accounting"
	"github.com/ddkolja/a-elita-go/internal/config"
	"github.com/ddkolja/a-elita-go/internal/db"
	"github.com/ddkolja/a-elita-go/internal/documents"
	"github.com/ddkolja/a-elita-go/internal/documents/jobs"
)

func main() {
	cfgPath := flag.String("config", "config.yaml", "path to config.yaml")
	reprocess := flag.Bool("reprocess-all", false, "enqueue every document lacking extraction for current sha256, then exit")
	duplicates := flag.Bool("duplicates", false, "print duplicate-original report as JSON, then exit")
	flag.Parse()
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		slog.Error("config", "err", err)
		os.Exit(1)
	}
	if err := cfg.Validate(); err != nil {
		slog.Error("config", "err", err)
		os.Exit(1)
	}
	if *reprocess || *duplicates {
		if err := once(cfg, *reprocess, *duplicates); err != nil {
			slog.Error("worker mode exited", "err", err)
			os.Exit(1)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err = run(ctx, cfg)
	stop()
	if err != nil {
		slog.Error("worker exited", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg config.Config) error {
	pool, err := db.Connect(ctx, db.Config{DatabaseURL: cfg.DatabaseURL, PoolMaxConns: cfg.PoolMaxConns})
	if err != nil {
		return err
	}
	defer pool.Close()
	slog.Info("worker started")

	// Очередь распознавания документов (фаза 4.8/4.9): Ensure каждые 300 с, 2 воркера.
	queue := jobs.New(pool)
	pipeline := documents.New(pool, cfg.UploadsDir)
	var proc jobs.Processor = pipeline
	if cfg.AcctDraft {
		proc = accounting.Processor{Next: pipeline, Acct: accounting.New(pool)}
	}
	worker := jobs.NewWorker(queue, proc, jobs.DefaultWorker)

	// Сверка легаси-файлов с библиотекой (reconcile.py): каждые 300 с, advisory lock — один backfill на базу.
	go func() {
		for {
			st, err := documents.Backfill(ctx, pool, cfg.UploadsDir)
			if err != nil {
				if ctx.Err() == nil {
					slog.Error("document library reconciliation failed; originals remain untouched", "err", err)
				}
			} else if st.DocumentsCreated > 0 || st.SourcesLinked > 0 {
				slog.Info("document library reconciled", "stats", st)
			}
			if !sleepCtx(ctx, 300e9) {
				return
			}
		}
	}()

	errCh := make(chan error, 1)
	go func() { errCh <- worker.Run(ctx) }()
	<-ctx.Done()
	slog.Info("worker stopped")
	return <-errCh
}

// once — разовые режимы (-reprocess-all, -duplicates): те же подключения, без цикла.
func once(cfg config.Config, reprocess, duplicates bool) error {
	ctx := context.Background()
	pool, err := db.Connect(ctx, db.Config{DatabaseURL: cfg.DatabaseURL, PoolMaxConns: 2})
	if err != nil {
		return err
	}
	defer pool.Close()
	if reprocess {
		n, err := jobs.New(pool).ReprocessAll(ctx)
		if err != nil {
			return err
		}
		st, err := documents.Backfill(ctx, pool, cfg.UploadsDir)
		if err != nil {
			return err
		}
		slog.Info("reprocess-all", "jobs_enqueued", n, "backfill", st)
	}
	if duplicates {
		dups, err := documents.Duplicates(ctx, pool)
		if err != nil {
			return err
		}
		if dups == nil {
			dups = []documents.Duplicate{}
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"duplicates": dups, "count": len(dups)})
	}
	return nil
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
