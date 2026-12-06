//go:build integration

package documents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ddkolja/a-elita-go/internal/dbtest"
	"github.com/ddkolja/a-elita-go/internal/rules"
)

// invoiceText — фрагмент реального инвойса (golden LayoutTable), дающий номер/дату/суммы/позиции.
const invoiceText = `INVOICE INV-2026-0042
Invoice date: 15.03.2026
Seller: Global Trade GmbH
Buyer: OOO "Alpha"
#  Item number  Description                 Qty  Unit price  Total price
1  A-100        Widget MHWL4                2    10.50       21.00
2  B-200        Gadget                      1    100.00      100.00
Subtotal                                               121.00
VAT 20%                                                24.20
Total                                                  145.20
`

func pipelineFixture(t *testing.T) (*Pipeline, *pgxpool.Pool, string) {
	t.Helper()
	pool := dbtest.Schema(t)
	dbtest.ApplyLegacyDocuments(t, pool)
	uploads := t.TempDir()
	// миграции (новые статусы D9, document_line_items) поверх легаси-схемы
	if _, err := pool.Exec(context.Background(), `CREATE TABLE users (id bigint PRIMARY KEY, tenant_id bigint);
	    CREATE UNIQUE INDEX IF NOT EXISTS firms_tenant_id_uq ON firms (tenant_id, id)`); err != nil {
		t.Fatal(err)
	}
	dbtest.MigrateUp(t, pool)
	return New(pool, uploads), pool, uploads
}

// seed — файл + stored_files + document_records + фирма; возвращает id документа.
func seed(t *testing.T, pool *pgxpool.Pool, uploads, key, content, status, periodSource string, received time.Time) string {
	t.Helper()
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(uploads, key), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	sha := hex.EncodeToString(sum[:])
	var id string
	err := pool.QueryRow(ctx, `WITH f AS (INSERT INTO stored_files (tenant_id, storage_key, sha256, original_name, mime_type)
	    VALUES (7, $1, $2, $3, 'text/plain') RETURNING id)
	    INSERT INTO document_records (tenant_id, firm_id, file_id, received_at, processing_status, period_source, title, kind)
	    SELECT 7, 3, f.id, $4, $5, $6, '', 'other' FROM f RETURNING id::text`, key, sha, "photo.pdf", received, status, periodSource).Scan(&id)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO firms (id, tenant_id, name) VALUES (3, 7, 'OOO "Alpha"') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	return id
}

func one(t *testing.T, pool *pgxpool.Pool, q string, args ...any) string {
	t.Helper()
	var v string
	if err := pool.QueryRow(context.Background(), q, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return v
}

// TestPipeline_GoldenInvoice — сквозной прогон реального инвойса из golden-набора (локально):
// факты в БД == ожидания Python, период == Python, позиции D16, заголовок, audit, идемпотентность.
func TestPipeline_UBLInvoice(t *testing.T) {
	const ubl = `<?xml version="1.0" encoding="UTF-8"?>
<Invoice xmlns="urn:oasis:names:specification:ubl:schema:xsd:Invoice-2">
  <ID>INV-1</ID><IssueDate>2026-11-15</IssueDate><DocumentCurrencyCode>EUR</DocumentCurrencyCode>
  <AccountingSupplierParty><Party><PartyName><Name>ACME OÜ</Name></PartyName>
    <PartyTaxScheme><CompanyID>EE101010101</CompanyID></PartyTaxScheme></Party></AccountingSupplierParty>
  <AccountingCustomerParty><Party><PartyName><Name>Buyer OÜ</Name></PartyName></Party></AccountingCustomerParty>
  <TaxTotal><TaxAmount>24.20</TaxAmount></TaxTotal>
  <LegalMonetaryTotal><TaxExclusiveAmount>121.00</TaxExclusiveAmount>
    <TaxInclusiveAmount>145.20</TaxInclusiveAmount><PayableAmount>145.20</PayableAmount></LegalMonetaryTotal>
  <InvoiceLine><ID>1</ID><InvoicedQuantity>2</InvoicedQuantity><LineExtensionAmount>21.00</LineExtensionAmount>
    <Item><Name>Widget</Name></Item><Price><PriceAmount>10.50</PriceAmount></Price></InvoiceLine>
</Invoice>`
	p, pool, uploads := pipelineFixture(t)
	ctx := context.Background()
	id := seed(t, pool, uploads, "inv.xml", ubl, "pending", "", time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC))
	if _, err := pool.Exec(ctx, `INSERT INTO firms (id, tenant_id, name) VALUES (3, 7, 'F') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	res, err := p.ProcessDocument(ctx, 7, id)
	if err != nil {
		t.Fatalf("process: %v", err)
	}
	if res.Engine != "ubl" {
		t.Fatalf("engine=%q", res.Engine)
	}
	var total string
	if err := pool.QueryRow(ctx, `SELECT value FROM document_facts
	    WHERE tenant_id=7 AND document_id=$1 AND field='amount_total'`, id).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != "145.20" {
		t.Fatalf("amount_total=%q", total)
	}
	if got := one(t, pool, `SELECT count(*)::text FROM document_line_items WHERE document_id=$1`, id); got != "1" {
		t.Fatalf("line items=%s", got)
	}
}

func TestPipeline_WritesChecks(t *testing.T) {
	text := `INVOICE INV-2026-0042
Invoice date: 15.03.2026
Seller: Global Trade GmbH
Buyer: OOO "Alpha"
#  Item number  Description                 Qty  Unit price  Total price
1  A-100        Widget MHWL4                2    10.50       21.00
Subtotal                                               121.00
VAT 20%                                                24.20
Total amount                                           999.00
`
	p, pool, uploads := pipelineFixture(t)
	ctx := context.Background()
	id := seed(t, pool, uploads, "inv.txt", text, "pending", "", time.Date(2026, 3, 20, 0, 0, 0, 0, time.UTC))
	if _, err := pool.Exec(ctx, `INSERT INTO firms (id, tenant_id, name) VALUES (3, 7, 'F') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ProcessDocument(ctx, 7, id); err != nil {
		t.Fatalf("process: %v", err)
	}
	var code string
	if err := pool.QueryRow(ctx, `SELECT code FROM document_checks
	    WHERE tenant_id=7 AND document_id=$1 AND NOT ok`, id).Scan(&code); err != nil {
		t.Fatalf("check row: %v", err)
	}
	if code != "totals_mismatch" {
		t.Fatalf("code=%q", code)
	}
	var review bool
	if err := pool.QueryRow(ctx, `SELECT needs_review FROM document_records WHERE tenant_id=7 AND id=$1`, id).Scan(&review); err != nil {
		t.Fatal(err)
	}
	if !review {
		t.Fatal("needs_review=false, want true")
	}
}

func TestPipeline_GoldenInvoice(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "a58302985934fc8a.json"))
	if err != nil {
		t.Skipf("testdata/golden недоступен: %v", err)
	}
	var g struct {
		OriginalName string `json:"original_name"`
		Firms        []string
		ReceivedAt   string `json:"received_at"`
		Expected     struct {
			Facts  map[string]rules.Fact `json:"facts"`
			Period struct {
				ReportingPeriod string `json:"reporting_period"`
				Source          string `json:"source"`
			} `json:"period"`
		} `json:"expected"`
		Text string
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	received, err := time.Parse("2006-01-02", g.ReceivedAt)
	if err != nil {
		t.Fatal(err)
	}
	p, pool, uploads := pipelineFixture(t)
	ctx := context.Background()
	id := seed(t, pool, uploads, "inv.txt", g.Text, "pending", "", received)
	if _, err := pool.Exec(ctx, `INSERT INTO firms (id, tenant_id, name) VALUES (3, 7, $1) ON CONFLICT (id) DO UPDATE SET name=$1`, g.Firms[0]); err != nil {
		t.Fatal(err)
	}

	res, err := p.ProcessDocument(ctx, 7, id)
	if err != nil {
		t.Fatalf("process: %v", err)
	}
	if res.Status != "ready" || res.Chars != len(g.Text) {
		t.Fatalf("result: %+v", res)
	}
	// факты в БД == Python
	for field, want := range g.Expected.Facts {
		if strings.HasPrefix(field, "_") { // служебные (как в Python: FACT_FIELDS их не содержит)
			continue
		}
		var value string
		var conf float64
		err := pool.QueryRow(ctx, `SELECT value, confidence FROM document_facts WHERE document_id=$1 AND field=$2`, id, field).Scan(&value, &conf)
		if err != nil || value != want.Value {
			t.Fatalf("fact %s: db=%q err=%v, py=%q", field, value, err, want.Value)
		}
	}
	var period, source string
	if err := pool.QueryRow(ctx, `SELECT reporting_period::text, period_source FROM document_records WHERE id=$1`, id).Scan(&period, &source); err != nil {
		t.Fatal(err)
	}
	if period != g.Expected.Period.ReportingPeriod || source != g.Expected.Period.Source {
		t.Fatalf("period: go=%s/%s py=%s/%s", period, source, g.Expected.Period.ReportingPeriod, g.Expected.Period.Source)
	}
	// позиции D16 == rules.LineItems
	wantItems := len(rules.LineItems(g.Text))
	if got := one(t, pool, `SELECT count(*)::text FROM document_line_items WHERE document_id=$1`, id); got != strconv.Itoa(wantItems) || wantItems == 0 {
		t.Fatalf("line items=%s, want %d", got, wantItems)
	}
	title := one(t, pool, `SELECT title FROM document_records WHERE id=$1`, id)
	if title == "" || title == g.OriginalName {
		t.Fatalf("title=%q", title)
	}
	if got := one(t, pool, `SELECT detail->>'rules_version' FROM document_audit_events WHERE document_id=$1 AND action='recognition'`, id); got != RulesVersion {
		t.Fatalf("audit rules_version=%q", got)
	}
	// идемпотентность
	before := one(t, pool, `SELECT count(*)::text FROM document_facts WHERE document_id=$1`, id)
	for i := 0; i < 2; i++ {
		if _, err := p.ProcessDocument(ctx, 7, id); err != nil {
			t.Fatalf("process #%d: %v", i+2, err)
		}
	}
	if got := one(t, pool, `SELECT count(*)::text FROM document_extractions WHERE document_id=$1`, id); got != "1" {
		t.Fatalf("extractions=%s (must be idempotent)", got)
	}
	if got := one(t, pool, `SELECT count(*)::text FROM document_facts WHERE document_id=$1`, id); got != before {
		t.Fatalf("facts duplicated: %s → %s", before, got)
	}
	if got := one(t, pool, `SELECT count(*)::text FROM document_line_items WHERE document_id=$1`, id); got != strconv.Itoa(wantItems) {
		t.Fatalf("line items after reprocess=%s", got)
	}
}

func TestPipeline_UserFactSurvivesAndManualPeriodKept(t *testing.T) {
	p, pool, uploads := pipelineFixture(t)
	ctx := context.Background()
	id := seed(t, pool, uploads, "b.txt", invoiceText, "pending", "manual", time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC))
	if _, err := pool.Exec(ctx, `UPDATE document_records SET reporting_period='2026-01-01' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO document_facts (tenant_id, document_id, field, value, confidence, source, verified)
	    VALUES (7, $1, 'doc_number', 'USER-EDIT', 1, 'user', true)`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ProcessDocument(ctx, 7, id); err != nil {
		t.Fatal(err)
	}
	if got := one(t, pool, `SELECT value||' '||source FROM document_facts WHERE document_id=$1 AND field='doc_number'`, id); got != "USER-EDIT user" {
		t.Fatalf("user fact overwritten: %q", got)
	}
	if got := one(t, pool, `SELECT reporting_period::text||' '||period_source FROM document_records WHERE id=$1`, id); got != "2026-01-01 manual" {
		t.Fatalf("manual period replaced: %q", got)
	}
}

func TestPipeline_ErrorCases(t *testing.T) {
	p, pool, uploads := pipelineFixture(t)
	ctx := context.Background()
	// пустой текст → статус error + факт error
	empty := seed(t, pool, uploads, "empty.txt", "   \n", "pending", "", time.Now())
	res, err := p.ProcessDocument(ctx, 7, empty)
	if err != nil || res.Status != "error" {
		t.Fatalf("empty: %+v %v", res, err)
	}
	if got := one(t, pool, `SELECT processing_status FROM document_records WHERE id=$1`, empty); got != "error" {
		t.Fatalf("empty status=%q", got)
	}
	if got := one(t, pool, `SELECT value FROM document_facts WHERE document_id=$1 AND field='error'`, empty); got == "" {
		t.Fatal("error fact missing")
	}
	// подменённый оригинал → контрольная сумма
	tampered := seed(t, pool, uploads, "c.txt", "x", "pending", "", time.Now())
	if err := os.WriteFile(filepath.Join(uploads, "c.txt"), []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ProcessDocument(ctx, 7, tampered); !errors.Is(err, ErrChecksum) {
		t.Fatalf("tampered: %v", err)
	}
	// путь вне каталога
	bad := seed(t, pool, uploads, "d.txt", "x", "pending", "", time.Now())
	if _, err := pool.Exec(ctx, `UPDATE stored_files SET storage_key='../etc/passwd' WHERE storage_key='d.txt'`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ProcessDocument(ctx, 7, bad); !errors.Is(err, ErrBadPath) {
		t.Fatalf("bad path: %v", err)
	}
	// отсутствующий документ → skipped
	res, err = p.ProcessDocument(ctx, 7, "00000000-0000-0000-0000-000000000000")
	if err != nil || res.Status != "skipped" {
		t.Fatalf("missing: %+v %v", res, err)
	}
}

// TestApplyAnalysis_Recompute — пересчёт по сохранённому extraction (без re-OCR).
func TestApplyAnalysis_Recompute(t *testing.T) {
	p, pool, uploads := pipelineFixture(t)
	ctx := context.Background()
	id := seed(t, pool, uploads, "e.txt", invoiceText, "pending", "", time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC))
	if _, err := p.ProcessDocument(ctx, 7, id); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := p.loadRecord(ctx, 7, id)
	if err != nil || !ok {
		t.Fatalf("load: %v %v", ok, err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	facts := rules.NewFacts()
	facts.Put("doc_type", "invoice", 0.9)
	facts.Put("doc_number", "X-1", 0.9)
	facts.Put("amount_total", "5.00", 0.9)
	if _, err := ApplyAnalysis(ctx, tx, rec, facts, "text", "short"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// устаревшие авто-факты (vendor, amount_net…) удалены; только новые
	if got := one(t, pool, `SELECT string_agg(field, ',' ORDER BY field) FROM document_facts WHERE document_id=$1`, id); got != "amount_total,doc_number,doc_type,reporting_period" {
		t.Fatalf("facts after recompute=%q", got)
	}
	// audit дважды (recognition + recompute)
	if got := one(t, pool, `SELECT count(*)::text FROM document_audit_events WHERE document_id=$1`, id); got != "2" {
		t.Fatalf("audit=%s", got)
	}
}
