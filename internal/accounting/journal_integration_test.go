//go:build integration

package accounting

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"github.com/ddkolja/a-elita-go/internal/dbtest"
)

func setupDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := dbtest.Schema(t)
	dbtest.ApplyLegacyDocuments(t, pool)
	if _, err := pool.Exec(context.Background(),
		`CREATE UNIQUE INDEX IF NOT EXISTS firms_tenant_id_uq ON firms (tenant_id, id);
		 CREATE TABLE IF NOT EXISTS users (id bigint PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	dbtest.MigrateUp(t, pool)
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO firms(id,tenant_id,name) VALUES (3,7,'Test Firm') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	return pool
}

func seedDoc(t *testing.T, pool *pgxpool.Pool, kind string, facts map[string]string) string {
	t.Helper()
	ctx := context.Background()
	key := fmt.Sprintf("orig-%d.pdf", time.Now().UnixNano())
	sum := sha256.Sum256([]byte(key))
	sha := hex.EncodeToString(sum[:])
	var id string
	err := pool.QueryRow(ctx, `WITH f AS (
	        INSERT INTO stored_files (tenant_id, storage_key, sha256, original_name, mime_type)
	        VALUES (7, $1, $2, 'invoice.pdf', 'application/pdf') RETURNING id)
	    INSERT INTO document_records
	        (tenant_id, firm_id, file_id, received_at, document_date, processing_status, period_source, title, kind)
	    SELECT 7, 3, f.id, now(), '2026-11-15', 'done', 'rule', '', $3 FROM f
	    RETURNING id::text`, key, sha, kind).Scan(&id)
	if err != nil {
		t.Fatalf("seed doc: %v", err)
	}
	for field, value := range facts {
		if _, err := pool.Exec(ctx, `INSERT INTO document_facts(tenant_id,document_id,field,value,confidence,source)
		    VALUES (7,$1,$2,$3,0.9,'rule')`, id, field, value); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func standardFacts() map[string]string {
	return map[string]string{
		"amount_net": "121.00", "amount_tax": "24.20", "amount_total": "145.20",
		"currency": "EUR", "vendor": "ACME OÜ", "doc_date": "2026-11-15",
	}
}

func TestDraftIdempotentAndPost(t *testing.T) {
	pool := setupDB(t)
	svc := New(pool)
	ctx := context.Background()
	docID := seedDoc(t, pool, "invoice_in", standardFacts())

	id1, created, err := svc.DraftFromDocument(ctx, 7, docID)
	if err != nil || !created || id1 == "" {
		t.Fatalf("first draft: id=%q created=%v err=%v", id1, created, err)
	}
	id2, created2, err := svc.DraftFromDocument(ctx, 7, docID)
	if err != nil || created2 || id2 != id1 {
		t.Fatalf("second draft: id=%q created=%v err=%v", id2, created2, err)
	}

	var debit, credit string
	if err := pool.QueryRow(ctx, `SELECT sum(debit)::text, sum(credit)::text
	    FROM acct_journal_lines WHERE journal_id=$1`, id1).Scan(&debit, &credit); err != nil {
		t.Fatal(err)
	}
	if debit != credit || debit != "145.20" {
		t.Fatalf("debit=%s credit=%s", debit, credit)
	}

	if err := svc.Post(ctx, 7, id1); !errors.Is(err, ErrNotVerified) {
		t.Fatalf("post unverified: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE document_facts SET verified=true
	    WHERE tenant_id=7 AND document_id=$1 AND field IN ('amount_total','amount_net')`, docID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Post(ctx, 7, id1); err != nil {
		t.Fatalf("post verified: %v", err)
	}
	if err := svc.Post(ctx, 7, id1); !errors.Is(err, ErrNotDraft) {
		t.Fatalf("post twice: %v", err)
	}

	var balance string
	if err := pool.QueryRow(ctx, `SELECT COALESCE(sum(balance),0)::text FROM bi.trial_balance
	    WHERE tenant_id=7 AND firm_id=3`).Scan(&balance); err != nil {
		t.Fatal(err)
	}
	if b, err := decimal.NewFromString(balance); err != nil || !b.IsZero() {
		t.Fatalf("trial balance not zero: %s (%v)", balance, err)
	}
}

func TestPostClosedPeriod(t *testing.T) {
	pool := setupDB(t)
	svc := New(pool)
	ctx := context.Background()
	docID := seedDoc(t, pool, "invoice_out", standardFacts())
	id, _, err := svc.DraftFromDocument(ctx, 7, docID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE document_facts SET verified=true
	    WHERE tenant_id=7 AND document_id=$1 AND field IN ('amount_total','amount_net')`, docID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO acct_periods(tenant_id,firm_id,period,closed)
	    VALUES (7,3,'2026-11-01',true)`); err != nil {
		t.Fatal(err)
	}
	if err := svc.Post(ctx, 7, id); !errors.Is(err, ErrPeriodClosed) {
		t.Fatalf("post closed: %v", err)
	}
}

func TestUnbalancedJournalRejected(t *testing.T) {
	pool := setupDB(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := EnsureChart(ctx, tx, 7, 3); err != nil {
		t.Fatal(err)
	}
	var journalID string
	if err := tx.QueryRow(ctx, `INSERT INTO acct_journal(tenant_id,firm_id,entry_date,memo,source,status)
	    VALUES (7,3,'2026-11-15','manual','manual','draft') RETURNING id::text`).Scan(&journalID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO acct_journal_lines
	    (journal_id,line_no,tenant_id,firm_id,account_code,debit)
	    VALUES ($1,1,7,3,'6000',10.00)`, journalID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE acct_journal SET status='posted' WHERE id=$1`, journalID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err == nil {
		t.Fatal("unbalanced journal committed")
	}
}
