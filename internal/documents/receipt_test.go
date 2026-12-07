package documents

import (
	"testing"

	"github.com/ddkolja/a-elita-go/internal/rules"
)

func TestPOSReceiptFallback(t *testing.T) {
	cases := []struct{ name, text, want string }{
		{"summa_colon", "Kviitung: 7051\nVLIPEMAKSE KVITTUNG\nSUMMA : 2.40 EUR\n", "2.40"},
		{"hyphen", "Kviitung: 7\nVLIPEMAKSE KVITTUNG\nSUMMA : 56-75 BUR\n", "56.75"},
		{"bare_bur", "VEIPEMAKSE KVITTUNG\nMOOK\n56-75 BUR\n", "56.75"},
		{"vitpemakse", "VITPEMAKSE KVITTUNG\nSUMMA : 5.20 EUR\n", "5.20"},
		{"kokku_only", "Kviitung 1\nKokku EUR 45,80\n", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := rules.NewFacts()
			ok := applyReceiptFallback(f, c.text)
			if c.want == "" {
				if ok {
					t.Fatal("non-POS text accepted")
				}
				return
			}
			if !ok {
				t.Fatal("POS receipt not detected")
			}
			total, _ := f.Get("amount_total")
			if total.Value != c.want {
				t.Fatalf("amount_total=%q want %q", total.Value, c.want)
			}
			kind, _ := f.Get("doc_type")
			if kind.Value != "receipt" {
				t.Fatalf("doc_type=%q", kind.Value)
			}
		})
	}
}

func TestPOSReceiptDoesNotTouchInvoice(t *testing.T) {
	f := rules.NewFacts()
	f.Put("amount_total", "121.00", 0.8)
	applyReceiptFallback(f, "Invoice INV-1\nTotal amount 121.00 EUR\n")
	v, _ := f.Get("amount_total")
	if v.Value != "121.00" {
		t.Fatalf("invoice total overwritten: %q", v.Value)
	}
}
