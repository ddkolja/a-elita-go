// acct — ручные операции бухгалтерии: черновики по документам, проведение,
// пробный баланс. Всё только через БД прода (DSN из конфига), без HTTP.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ddkolja/a-elita-go/internal/accounting"
	"github.com/ddkolja/a-elita-go/internal/config"
	"github.com/ddkolja/a-elita-go/internal/db"
)

var errUsage = errors.New("no action given")

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if err := run(); err != nil {
		if errors.Is(err, errUsage) {
			flag.Usage()
			os.Exit(2)
		}
		slog.Error("acct", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfgPath := flag.String("config", "config.yaml", "path to config.yaml")
	draftAll := flag.Bool("draft-all", false, "create draft journals for recognized documents, then exit")
	postID := flag.String("post", "", "post one draft journal by uuid")
	trialFirm := flag.Int64("trial", 0, "print trial balance for firm id")
	month := flag.String("month", "", "trial balance month, YYYY-MM (default: current)")
	flag.Parse()

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx, db.Config{DatabaseURL: cfg.DatabaseURL, PoolMaxConns: cfg.PoolMaxConns})
	if err != nil {
		return fmt.Errorf("db: %w", err)
	}
	defer pool.Close()
	svc := accounting.New(pool)

	switch {
	case *draftAll:
		created, skipped, err := draftAllDocs(ctx, svc, pool)
		if err != nil {
			return err
		}
		out, _ := json.Marshal(map[string]int{"drafted": created, "skipped": skipped})
		fmt.Println(string(out))
	case *postID != "":
		var tenantID int64
		if err := pool.QueryRow(ctx, `SELECT tenant_id FROM acct_journal WHERE id=$1`, *postID).Scan(&tenantID); err != nil {
			return fmt.Errorf("post: journal not found: %w", err)
		}
		if err := svc.Post(ctx, tenantID, *postID); err != nil {
			return fmt.Errorf("post: %w", err)
		}
		fmt.Println("posted", *postID)
	case *trialFirm > 0:
		if err := printTrial(ctx, pool, *trialFirm, *month); err != nil {
			return err
		}
	default:
		return errUsage
	}
	return nil
}

func draftAllDocs(ctx context.Context, svc *accounting.Service, pool *pgxpool.Pool) (created, skipped int, err error) {
	rows, err := pool.Query(ctx, `SELECT dr.tenant_id, dr.id::text
	    FROM document_records dr
	    WHERE dr.processing_status IN ('done','ready','needs_review')
	      AND NOT EXISTS (SELECT 1 FROM acct_journal j
	                      WHERE j.source='document' AND j.source_id=dr.id::text AND j.status<>'void')
	    ORDER BY dr.received_at`)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	type key struct {
		tenant int64
		id     string
	}
	var docs []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.tenant, &k.id); err != nil {
			return 0, 0, err
		}
		docs = append(docs, k)
	}
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	for _, d := range docs {
		_, made, err := svc.DraftFromDocument(ctx, d.tenant, d.id)
		if err != nil {
			return created, skipped, fmt.Errorf("document %s: %w", d.id, err)
		}
		if made {
			created++
		} else {
			skipped++
		}
	}
	return created, skipped, nil
}

func printTrial(ctx context.Context, pool *pgxpool.Pool, firmID int64, month string) error {
	if month == "" {
		month = time.Now().Format("2006-01")
	}
	rows, err := pool.Query(ctx, `SELECT account_code, name, debit, credit, balance
	    FROM bi.trial_balance WHERE firm_id=$1 AND period=$2::date ORDER BY account_code`,
		firmID, month+"-01")
	if err != nil {
		return err
	}
	defer rows.Close()
	fmt.Println("account\tname\tdebit\tcredit\tbalance")
	for rows.Next() {
		var code, name string
		var debit, credit, balance any
		if err := rows.Scan(&code, &name, &debit, &credit, &balance); err != nil {
			return err
		}
		fmt.Printf("%s\t%s\t%v\t%v\t%v\n", code, name, debit, credit, balance)
	}
	return rows.Err()
}
