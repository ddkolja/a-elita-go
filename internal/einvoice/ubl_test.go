package einvoice

import (
	"strings"
	"testing"

	"github.com/ddkolja/a-elita-go/internal/rules"
)

const ublSample = `<?xml version="1.0" encoding="UTF-8"?>
<Invoice xmlns="urn:oasis:names:specification:ubl:schema:xsd:Invoice-2">
  <ID>INV-1</ID>
  <IssueDate>2026-11-15</IssueDate>
  <DocumentCurrencyCode>EUR</DocumentCurrencyCode>
  <AccountingSupplierParty><Party>
    <PartyName><Name>ACME OÜ</Name></PartyName>
    <PartyTaxScheme><CompanyID>EE101010101</CompanyID></PartyTaxScheme>
  </Party></AccountingSupplierParty>
  <AccountingCustomerParty><Party>
    <PartyName><Name>Buyer OÜ</Name></PartyName>
  </Party></AccountingCustomerParty>
  <TaxTotal>
    <TaxAmount>24.20</TaxAmount>
    <TaxSubtotal><TaxableAmount>121.00</TaxableAmount><TaxAmount>24.20</TaxAmount>
      <TaxCategory><Percent>20</Percent></TaxCategory></TaxSubtotal>
  </TaxTotal>
  <LegalMonetaryTotal>
    <TaxExclusiveAmount>121.00</TaxExclusiveAmount>
    <TaxInclusiveAmount>145.20</TaxInclusiveAmount>
    <PayableAmount>145.20</PayableAmount>
  </LegalMonetaryTotal>
  <InvoiceLine>
    <ID>1</ID><InvoicedQuantity>2</InvoicedQuantity><LineExtensionAmount>21.00</LineExtensionAmount>
    <Item><Name>Widget</Name></Item><Price><PriceAmount>10.50</PriceAmount></Price>
  </InvoiceLine>
</Invoice>`

func TestParseUBL(t *testing.T) {
	d, ok, err := Parse(strings.NewReader(ublSample))
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if d.ID != "INV-1" || d.Seller != "ACME OÜ" || d.Buyer != "Buyer OÜ" {
		t.Fatalf("doc=%+v", d)
	}
	if d.Net.StringFixed(2) != "121.00" || d.Tax.StringFixed(2) != "24.20" || d.Total.StringFixed(2) != "145.20" {
		t.Fatalf("amounts=%s/%s/%s", d.Net, d.Tax, d.Total)
	}
	if len(d.Items) != 1 || d.Items[0].Name != "Widget" || d.Items[0].Qty != "2" {
		t.Fatalf("items=%+v", d.Items)
	}
	if d.Date.Format("2006-01-02") != "2026-11-15" {
		t.Fatalf("date=%v", d.Date)
	}
	if !strings.Contains(d.CanonicalText(), "Subtotal  121.00") {
		t.Fatalf("text=%q", d.CanonicalText())
	}
	if got := rules.LineItems(d.CanonicalText()); len(got) != 1 || got[0].Name != "Widget" {
		t.Fatalf("rules items=%+v\ntext:\n%s", got, d.CanonicalText())
	}
	f := rules.NewFacts()
	d.Override(f)
	if got, _ := f.Get("amount_total"); got.Value != "145.20" || got.Confidence != 1 {
		t.Fatalf("override total=%+v", got)
	}
}

func TestParseRejectsForeignXML(t *testing.T) {
	if _, ok, _ := Parse(strings.NewReader(`<root><a>1</a></root>`)); ok {
		t.Fatal("foreign xml accepted")
	}
}
