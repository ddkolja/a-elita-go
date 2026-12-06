// Package einvoice — разбор XML-счетов (UBL 2.1 / Peppol BIS) без OCR.
// Детерминированно: поля берутся из тегов, суммы не угадываются.
package einvoice

import (
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/ddkolja/a-elita-go/internal/rules"
)

// Party — продавец/покупатель в UBL.
type Party struct {
	PartyName struct {
		Name string `xml:"Name"`
	} `xml:"PartyName"`
	PartyTaxScheme struct {
		CompanyID string `xml:"CompanyID"`
	} `xml:"PartyTaxScheme"`
	PartyLegalEntity struct {
		RegistrationName string `xml:"RegistrationName"`
	} `xml:"PartyLegalEntity"`
}

// Invoice — минимальный набор UBL Invoice, нужный бухгалтерии.
type Invoice struct {
	XMLName              xml.Name `xml:"Invoice"`
	ID                   string   `xml:"ID"`
	IssueDate            string   `xml:"IssueDate"`
	DocumentCurrencyCode string   `xml:"DocumentCurrencyCode"`
	Supplier             struct {
		Party Party `xml:"Party"`
	} `xml:"AccountingSupplierParty"`
	Customer struct {
		Party Party `xml:"Party"`
	} `xml:"AccountingCustomerParty"`
	TaxTotal struct {
		TaxAmount   string `xml:"TaxAmount"`
		TaxSubtotal []struct {
			TaxableAmount string `xml:"TaxableAmount"`
			TaxAmount     string `xml:"TaxAmount"`
			TaxCategory   struct {
				Percent string `xml:"Percent"`
			} `xml:"TaxCategory"`
		} `xml:"TaxSubtotal"`
	} `xml:"TaxTotal"`
	LegalMonetaryTotal struct {
		LineExtensionAmount string `xml:"LineExtensionAmount"`
		TaxExclusiveAmount  string `xml:"TaxExclusiveAmount"`
		TaxInclusiveAmount  string `xml:"TaxInclusiveAmount"`
		PayableAmount       string `xml:"PayableAmount"`
	} `xml:"LegalMonetaryTotal"`
	Lines []struct {
		ID               string `xml:"ID"`
		InvoicedQuantity struct {
			Value string `xml:",chardata"`
		} `xml:"InvoicedQuantity"`
		LineExtensionAmount string `xml:"LineExtensionAmount"`
		Item                struct {
			Name                      string `xml:"Name"`
			SellersItemIdentification struct {
				ID string `xml:"ID"`
			} `xml:"SellersItemIdentification"`
		} `xml:"Item"`
		Price struct {
			PriceAmount string `xml:"PriceAmount"`
		} `xml:"Price"`
	} `xml:"InvoiceLine"`
}

// Item — позиция счёта.
type Item struct {
	Name      string
	Qty       string
	UnitPrice decimal.Decimal
	Amount    decimal.Decimal
}

// Doc — нормализованный XML-счёт.
type Doc struct {
	ID              string
	Date            time.Time
	Currency        string
	Seller          string
	Buyer           string
	SellerTaxNo     string
	BuyerTaxNo      string
	Net, Tax, Total decimal.Decimal
	VATRate         string
	Items           []Item
}

// ParseFile — прочитать UBL из файла (≤10 MB). ok=false — это не UBL Invoice.
func ParseFile(path string) (Doc, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return Doc{}, false, fmt.Errorf("einvoice open: %w", err)
	}
	defer func() { _ = f.Close() }()
	return Parse(io.LimitReader(f, 10<<20))
}

// Parse — разобрать UBL; ok=false, если корень не Invoice или нет ни номера, ни сумм.
func Parse(r io.Reader) (Doc, bool, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return Doc{}, false, err
	}
	var inv Invoice
	if err := xml.Unmarshal(raw, &inv); err != nil {
		return Doc{}, false, nil // не XML или чужой формат — молча пропускаем
	}
	if inv.XMLName.Local != "Invoice" {
		return Doc{}, false, nil
	}
	total := firstMoney(inv.LegalMonetaryTotal.PayableAmount,
		inv.LegalMonetaryTotal.TaxInclusiveAmount)
	net := firstMoney(inv.LegalMonetaryTotal.TaxExclusiveAmount,
		inv.LegalMonetaryTotal.LineExtensionAmount)
	tax := firstMoney(inv.TaxTotal.TaxAmount)
	if inv.ID == "" && total.IsZero() && net.IsZero() {
		return Doc{}, false, nil
	}
	if tax.IsZero() && len(inv.TaxTotal.TaxSubtotal) > 0 {
		for _, st := range inv.TaxTotal.TaxSubtotal {
			if v, ok := parseMoney(st.TaxAmount); ok {
				tax = tax.Add(v)
			}
		}
	}
	if total.IsZero() && (!net.IsZero() || !tax.IsZero()) {
		total = net.Add(tax)
	}
	if net.IsZero() && !total.IsZero() && !tax.IsZero() {
		net = total.Sub(tax)
	}

	d := Doc{
		ID:       strings.TrimSpace(inv.ID),
		Currency: strings.ToUpper(strings.TrimSpace(inv.DocumentCurrencyCode)),
		Net:      net, Tax: tax, Total: total,
		Seller:      partyName(inv.Supplier.Party),
		Buyer:       partyName(inv.Customer.Party),
		SellerTaxNo: strings.TrimSpace(inv.Supplier.Party.PartyTaxScheme.CompanyID),
		BuyerTaxNo:  strings.TrimSpace(inv.Customer.Party.PartyTaxScheme.CompanyID),
	}
	if len(inv.TaxTotal.TaxSubtotal) > 0 {
		d.VATRate = strings.TrimSpace(inv.TaxTotal.TaxSubtotal[0].TaxCategory.Percent)
	}
	if ts := strings.TrimSpace(inv.IssueDate); ts != "" {
		for _, layout := range []string{"2006-01-02", "02.01.2006"} {
			if t, err := time.Parse(layout, ts); err == nil {
				d.Date = t
				break
			}
		}
	}
	for _, ln := range inv.Lines {
		amount, _ := parseMoney(ln.LineExtensionAmount)
		price, _ := parseMoney(ln.Price.PriceAmount)
		qty := strings.TrimSpace(ln.InvoicedQuantity.Value)
		name := strings.TrimSpace(ln.Item.Name)
		if name == "" && ln.Item.SellersItemIdentification.ID != "" {
			name = strings.TrimSpace(ln.Item.SellersItemIdentification.ID)
		}
		if name == "" && amount.IsZero() {
			continue
		}
		d.Items = append(d.Items, Item{Name: name, Qty: qty, UnitPrice: price, Amount: amount})
	}
	return d, true, nil
}

func partyName(p Party) string {
	for _, s := range []string{p.PartyName.Name, p.PartyLegalEntity.RegistrationName} {
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	return ""
}

func firstMoney(vals ...string) decimal.Decimal {
	for _, v := range vals {
		if d, ok := parseMoney(v); ok {
			return d
		}
	}
	return decimal.Zero
}

func parseMoney(s string) (decimal.Decimal, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return decimal.Zero, false
	}
	s = strings.NewReplacer(" ", "", "\u00a0", "", ",", ".").Replace(s)
	d, err := decimal.NewFromString(s)
	if err != nil {
		return decimal.Zero, false
	}
	return d, true
}

// CanonicalText — текст для существующего конвейера правил (позиции + период),
// суммы затем перекрываются Override с уверенностью 1.0.
func (d Doc) CanonicalText() string {
	var sb strings.Builder
	if d.ID != "" {
		fmt.Fprintf(&sb, "INVOICE %s\n", d.ID)
	}
	if !d.Date.IsZero() {
		fmt.Fprintf(&sb, "Invoice date: %s\n", d.Date.Format("02.01.2006"))
	}
	if d.Seller != "" {
		fmt.Fprintf(&sb, "Seller: %s\n", d.Seller)
	}
	if d.Buyer != "" {
		fmt.Fprintf(&sb, "Buyer: %s\n", d.Buyer)
	}
	if len(d.Items) > 0 {
		// Колонки фиксированной ширины: правила сопоставляют числа по правому краю
		// колонок заголовка (±4 руны), поэтому строки обязаны быть выровнены.
		fmt.Fprintf(&sb, "%-1s  %-35s  %5s  %11s  %12s\n",
			"#", "Description", "Qty", "Unit price", "Amount")
		for i, it := range d.Items {
			qty := it.Qty
			if qty == "" {
				qty = "1"
			}
			fmt.Fprintf(&sb, "%-1d  %-35s  %5s  %11s  %12s\n", i+1, it.Name, qty,
				it.UnitPrice.StringFixed(2), it.Amount.StringFixed(2))
		}
	}
	fmt.Fprintf(&sb, "Subtotal  %s\n", d.Net.StringFixed(2))
	fmt.Fprintf(&sb, "VAT %s%%  %s\n", d.VATRate, d.Tax.StringFixed(2))
	fmt.Fprintf(&sb, "Total amount  %s\n", d.Total.StringFixed(2))
	return sb.String()
}

// Override — перекрыть факты правил значениями XML (confidence 1.0).
func (d Doc) Override(f *rules.Facts) {
	f.Put("doc_number", d.ID, 1)
	if !d.Date.IsZero() {
		f.Put("doc_date", d.Date.Format("2006-01-02"), 1)
	}
	if !d.Net.IsZero() {
		f.Put("amount_net", d.Net.StringFixed(2), 1)
	}
	if !d.Tax.IsZero() {
		f.Put("amount_tax", d.Tax.StringFixed(2), 1)
	}
	if !d.Total.IsZero() {
		f.Put("amount_total", d.Total.StringFixed(2), 1)
	}
	if d.Currency != "" {
		f.Put("currency", d.Currency, 1)
	}
	if d.Seller != "" {
		f.Put("vendor", d.Seller, 1)
	}
	if d.Buyer != "" {
		f.Put("buyer", d.Buyer, 1)
	}
	if d.SellerTaxNo != "" {
		f.Put("tax_no", d.SellerTaxNo, 1)
	}
	if d.VATRate != "" {
		f.Put("vat_rate", d.VATRate, 1)
	}
	f.Put("doc_type", "invoice", 1)
}
