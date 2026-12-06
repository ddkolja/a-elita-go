package accounting

import (
	"testing"
	"time"
)

func hasCode(ps []Problem, code string) bool {
	for _, p := range ps {
		if p.Code == code {
			return true
		}
	}
	return false
}

func TestValidIBAN(t *testing.T) {
	for _, s := range []string{"EE382200221020145685", "DE89370400440532013000", "GB82WEST12345698765432"} {
		if !ValidIBAN(s) {
			t.Fatalf("%s should be valid", s)
		}
	}
	for _, s := range []string{"EE382200221020145686", "DE8937040044053201300", "", "EEXX"} {
		if ValidIBAN(s) {
			t.Fatalf("%s should be invalid", s)
		}
	}
}

func TestValidateDoc(t *testing.T) {
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	ok := map[string]string{
		"amount_net": "121.00", "amount_tax": "24.20", "amount_total": "145.20",
		"vat_rate": "20", "currency": "EUR", "doc_date": "2026-11-30",
		"iban": "EE382200221020145685", "tax_no": "EE101010101",
	}
	if p := ValidateDoc(ok, now); len(p) != 0 {
		t.Fatalf("problems=%+v", p)
	}

	bad := map[string]string{}
	for k, v := range ok {
		bad[k] = v
	}
	bad["amount_total"] = "999.00"
	if p := ValidateDoc(bad, now); !hasCode(p, "totals_mismatch") || !SeverityCritical("totals_mismatch") {
		t.Fatalf("problems=%+v", p)
	}

	badVAT := map[string]string{}
	for k, v := range ok {
		badVAT[k] = v
	}
	badVAT["amount_tax"] = "0.00"
	if p := ValidateDoc(badVAT, now); !hasCode(p, "vat_mismatch") {
		t.Fatalf("problems=%+v", p)
	}

	badIBAN := map[string]string{}
	for k, v := range ok {
		badIBAN[k] = v
	}
	badIBAN["iban"] = "EE382200221020145686"
	if p := ValidateDoc(badIBAN, now); !hasCode(p, "iban_invalid") {
		t.Fatalf("problems=%+v", p)
	}

	badDate := map[string]string{}
	for k, v := range ok {
		badDate[k] = v
	}
	badDate["doc_date"] = "2027-01-01"
	if p := ValidateDoc(badDate, now); !hasCode(p, "date_implausible") {
		t.Fatalf("problems=%+v", p)
	}
}
