package accounting

import (
	"fmt"
	"time"

	"github.com/shopspring/decimal"
)

// Doc — документ, готовый к проводке: только факты распознавания, без догадок.
type Doc struct {
	TenantID, FirmID int64
	ID               string
	Kind             string
	Date             time.Time
	Currency         string
	Net, Tax, Total  decimal.Decimal
	Vendor, Buyer    string
	TaxNo, IBAN      string
}

// Line — строка журнала: дебет или кредит, не оба.
type Line struct {
	Account string
	Debit   decimal.Decimal
	Credit  decimal.Decimal
	VatCode string
	Party   string
}

type template struct {
	DebitAcct, CreditAcct, VatAcct, VatSide string
}

// templateFor — направление проводки по типу документа. Счета из chartSeed.
func templateFor(kind string) (template, bool) {
	switch kind {
	case "invoice_in":
		return template{"6000", "2000", "1400", "debit"}, true
	case "invoice_out":
		return template{"1200", "4000", "2100", "credit"}, true
	case "receipt":
		return template{"6000", "1000", "", ""}, true
	}
	return template{}, false
}

// buildLines — чистая сборка проводок; тест не требует БД.
func buildLines(d Doc) ([]Line, error) {
	t, ok := templateFor(d.Kind)
	if !ok {
		return nil, fmt.Errorf("no template for kind %q", d.Kind)
	}
	var lines []Line
	switch d.Kind {
	case "invoice_in": // покупка: Дт расход (net), Дт входной VAT, Кт поставщик (total)
		lines = []Line{
			{Account: t.DebitAcct, Debit: d.Net, Party: d.Vendor},
			{Account: t.CreditAcct, Credit: d.Total, Party: d.Vendor},
		}
	case "invoice_out": // продажа: Дт покупатель (total), Кт выручка (net), Кт выходной VAT
		lines = []Line{
			{Account: t.DebitAcct, Debit: d.Total, Party: d.Buyer},
			{Account: t.CreditAcct, Credit: d.Net, Party: d.Buyer},
		}
	case "receipt": // чек: Дт расход, Кт касса
		lines = []Line{
			{Account: t.DebitAcct, Debit: d.Total, Party: d.Vendor},
			{Account: t.CreditAcct, Credit: d.Total, Party: d.Vendor},
		}
	}
	if d.Tax.IsPositive() {
		if t.VatAcct == "" {
			return nil, fmt.Errorf("kind %q has no VAT account, but tax %s is present", d.Kind, d.Tax)
		}
		l := Line{Account: t.VatAcct, Party: d.Vendor, VatCode: "VAT"}
		if t.VatSide == "debit" {
			l.Debit = d.Tax
		} else {
			l.Credit = d.Tax
		}
		lines = append(lines, l)
	}
	var dr, cr decimal.Decimal
	for _, l := range lines {
		dr = dr.Add(l.Debit)
		cr = cr.Add(l.Credit)
	}
	if !dr.Equal(cr) {
		return nil, fmt.Errorf("unbalanced: debit %s credit %s", dr, cr)
	}
	return lines, nil
}
