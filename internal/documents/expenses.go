package documents

import (
	"context"
	"fmt"
	"strconv"

	"github.com/ddkolja/a-elita-go/internal/rules"
	"github.com/jackc/pgx/v5"
)

// syncReceiptExpense — распознанный чек сразу становится записью в реестре
// (таблица expenses), а не «загруженным документом». Оттуда работают суммы,
// НДС к возврату, оригинал и редактирование. Идемпотентно по source_ref.
func syncReceiptExpense(ctx context.Context, tx pgx.Tx, rec record, f *rules.Facts, kind, title string) error {
	if kind != "receipt" {
		return nil
	}
	total := factValue(f, "amount_total")
	amount, err := strconv.ParseFloat(total, 64)
	if err != nil || amount <= 0 {
		return nil
	}
	var hasTable bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('expenses') IS NOT NULL`).Scan(&hasTable); err != nil {
		return fmt.Errorf("expenses lookup: %w", err)
	}
	if !hasTable {
		return nil
	}
	currency := factValue(f, "currency")
	if currency == "" {
		currency = "EUR"
	}
	date := rec.ReceivedAt.Format("2006-01-02")
	if d, ok := f.Get("doc_date"); ok && d.Value != "" {
		date = d.Value
	}
	var vatRate, vatAmount any
	vatSource := ""
	if v, ok := f.Get("vat_rate"); ok {
		if n, err := strconv.ParseFloat(v.Value, 64); err == nil {
			vatRate = n
		}
	}
	if v, ok := f.Get("amount_tax"); ok {
		if n, err := strconv.ParseFloat(v.Value, 64); err == nil {
			vatAmount = n
			vatSource = "ocr"
		}
	}
	taxMode := "review"
	deductible := 0
	if vatAmount != nil {
		taxMode = "refund"
		deductible = 1
	} else if vatRate == nil && currency == "EUR" {
		// Стандартная ставка Эстонии с 01.07.2025 — 24%; ставка с чека не считалась.
		vatRate = 24.0
		vatSource = "default 24% (EE)"
		taxMode = "refund"
		deductible = 1
	}
	if title == "" {
		title = fmt.Sprintf("Чек — %s %s", total, currency)
	}
	_, err = tx.Exec(ctx, `INSERT INTO expenses(firm_id,title,amount,ts,currency,acc_date,receipt_file,
	    vat_rate,deductible,verified,vat_amount,vat_source,source_ref,file_hash,doc_kind,
	    accounting_group,tax_mode,refund_status,declared_paid,region)
	    SELECT $1,$2,$3,$4,$5,$6,$7,$8,$14,0,$9,$10,$11,$12,'receipt','ordinary',$13,'prepare',0,'EU'
	    WHERE NOT EXISTS (SELECT 1 FROM expenses e WHERE e.firm_id=$1 AND e.source_ref=$11)`,
		rec.FirmID, title, amount, rec.ReceivedAt.Unix(), currency, date, rec.StorageKey,
		vatRate, vatAmount, vatSource, "doc:"+rec.ID, rec.SHA256, taxMode, deductible)
	if err != nil {
		return fmt.Errorf("expenses insert: %w", err)
	}
	return nil
}
