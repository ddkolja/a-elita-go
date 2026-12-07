package documents

import (
	"regexp"
	"strings"

	"github.com/ddkolja/a-elita-go/internal/rules"
)

// Эстонские POS-чеки (Rimi, Selver, Ehituse ABC…): «Kviitung», «SUMMA : 2.40 EUR».
// Правила Python их не знают, поэтому добавляем узкий слой после rules.FactsFromText:
// golden-набор из 125 документов не меняется.
var (
	// OCR путает L/I и T, поэтому «VLIPEMAKSE / VITPEMAKSE / VEIPEMAKSE» = pemakse.
	posReceiptRE = regexp.MustCompile(`(?i)(?:pemakse\s*kvi+itung|kvi+itung|kvittung)`)
	posSummaRE   = regexp.MustCompile(`(?i)summa\s*:?\s*(?:EUR\s*)?(\d[\d .,-]*\d|\d)`)
	posAmountRE  = regexp.MustCompile(`(?i)\b(\d{1,6}[.,-]\d{2})\s*(?:EUR|BUR)\b`)
	hyphenDecRE  = regexp.MustCompile(`^(\d{1,6})-(\d{2})$`)
	money2RE     = regexp.MustCompile(`^\d+\.\d{2}$`)
)

func isPOSReceipt(text string) bool {
	if !posReceiptRE.MatchString(text) {
		return false
	}
	low := strings.ToLower(text)
	return strings.Contains(low, "summa") || strings.Contains(low, "pemakse") || strings.Contains(low, "mook")
}

func normalizeAmount(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), " ", "")
	s = strings.ReplaceAll(s, ",", ".")
	if h := hyphenDecRE.FindStringSubmatch(s); h != nil {
		s = h[1] + "." + h[2]
	}
	if !money2RE.MatchString(s) {
		return ""
	}
	return s
}

// posReceiptTotal — «SUMMA : 2.40 EUR», «SUMMA : 56-75 BUR» или просто «56-75 BUR».
func posReceiptTotal(text string) string {
	if m := posSummaRE.FindStringSubmatch(text); m != nil {
		if v := normalizeAmount(m[1]); v != "" {
			return v
		}
	}
	if m := posAmountRE.FindStringSubmatch(text); m != nil {
		return normalizeAmount(m[1])
	}
	return ""
}

func factValue(f *rules.Facts, key string) string {
	if v, ok := f.Get(key); ok {
		return v.Value
	}
	return ""
}

// applyReceiptFallback — если правила не справились: тип receipt, итог SUMMA/карта, EUR.
func applyReceiptFallback(f *rules.Facts, text string) bool {
	if !isPOSReceipt(text) {
		return false
	}
	if factValue(f, "doc_type") != "receipt" {
		f.Put("doc_type", "receipt", 0.95)
	}
	if factValue(f, "amount_total") == "" {
		if v := posReceiptTotal(text); v != "" {
			f.Put("amount_total", v, 0.95)
			if factValue(f, "currency") == "" {
				f.Put("currency", "EUR", 0.9)
			}
		}
	}
	return true
}
