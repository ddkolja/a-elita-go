package accounting

import (
	"testing"

	"github.com/shopspring/decimal"
)

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func TestBuildLines(t *testing.T) {
	d := Doc{Kind: "invoice_in", Net: dec("121.00"), Tax: dec("24.20"), Total: dec("145.20"), Vendor: "ACME"}
	lines, err := buildLines(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 3 {
		t.Fatalf("lines=%+v", lines)
	}
	if lines[0].Account != "6000" || !lines[0].Debit.Equal(dec("121.00")) {
		t.Fatalf("debit line=%+v", lines[0])
	}
	if lines[1].Account != "2000" || !lines[1].Credit.Equal(dec("145.20")) {
		t.Fatalf("credit line=%+v", lines[1])
	}
	if lines[2].Account != "1400" || !lines[2].Debit.Equal(dec("24.20")) {
		t.Fatalf("vat line=%+v", lines[2])
	}

	out := Doc{Kind: "invoice_out", Net: dec("100.00"), Tax: dec("24.00"), Total: dec("124.00"), Buyer: "OÜ"}
	lines, err = buildLines(out)
	if err != nil {
		t.Fatal(err)
	}
	if lines[0].Account != "1200" || !lines[0].Debit.Equal(dec("124.00")) {
		t.Fatalf("ar line=%+v", lines[0])
	}
	if lines[2].Account != "2100" || !lines[2].Credit.Equal(dec("24.00")) {
		t.Fatalf("output vat line=%+v", lines[2])
	}

	if _, err := buildLines(Doc{Kind: "receipt", Total: dec("10.00"), Tax: dec("1.00")}); err == nil {
		t.Fatal("receipt with VAT must fail: no VAT account")
	}
}
