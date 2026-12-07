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
	posReceiptRE = regexp.MustCompile(`(?i)(?:vli?pemakse\s+kvi+itung|\bkviitung\b)`)
	posSummaRE   = regexp.MustCompile(`(?i)summa\s*:?\s*(?:EUR\s*)?([0-9][0-9 .,-]*[0-9]|[0-9])`)
	hyphenDecRE  = regexp.MustCompile(`^(\d{1,6})-(\d{2})$`)
	money2RE     = regexp.MustCompile(`^\d+\.\d{2}$`)
)

func isPOSReceipt(text string) bool {
	return posReceiptRE.MatchString(text) && strings.Contains(strings.ToLower(text), "summa")
}

// posReceiptTotal — «SUMMA : 2.40 EUR» / «SUMMA : 56-75 BUR» (OCR путает точку с дефисом).
func posReceiptTotal(text string) string {
	m := posSummaRE.FindStringSubmatch(text)
	if m == nil {
		return ""
	}
	s := strings.ReplaceAll(strings.TrimSpace(m[1]), " ", "")
	s = strings.ReplaceAll(s, ",", ".")
	if h := hyphenDecRE.FindStringSubmatch(s); h != nil {
		s = h[1] + "." + h[2]
	}
	if !money2RE.MatchString(s) {
		return ""
	}
	return s
}

func factValue(f *rules.Facts, key string) string {
	if v, ok := f.Get(key); ok {
		return v.Value
	}
	return ""
}

// applyReceiptFallback — распознать эстонский чек, если правила не справились:
// тип receipt, итог из строки SUMMA, валюта EUR.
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
