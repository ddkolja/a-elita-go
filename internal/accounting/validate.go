package accounting

import (
	"regexp"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

// Problem — результат проверки реквизитов распознанного документа.
type Problem struct {
	Code   string
	Detail string
}

// SeverityCritical — ошибка, из-за которой документ нельзя проводить
// (суммы не сходятся, валюта битая, итога нет). Остальное — предупреждения.
func SeverityCritical(code string) bool {
	switch code {
	case "totals_mismatch", "vat_mismatch", "missing_total", "currency_invalid":
		return true
	}
	return false
}

var (
	vatNoRE = regexp.MustCompile(`^[A-Z]{2}[0-9A-Z+*]{2,12}$`)
	eeVatRE = regexp.MustCompile(`^EE\d{9}$`)
)

// ValidateDoc проверяет факты распознавания до записи в бухгалтерию.
// Ничего не додумывает: отсутствующие суммы просто не участвуют в проверке,
// но отсутствие итога — критично.
func ValidateDoc(f map[string]string, today time.Time) []Problem {
	var out []Problem

	net, okNet := parseMoney(f["amount_net"])
	tax, okTax := parseMoney(f["amount_tax"])
	total, okTotal := parseMoney(f["amount_total"])
	if !okTotal || total.IsZero() {
		out = append(out, Problem{"missing_total", "amount_total is empty or zero"})
	}
	if okNet && okTax && okTotal {
		if net.Add(tax).Sub(total).Abs().GreaterThan(decimal.NewFromFloat(0.02)) {
			out = append(out, Problem{"totals_mismatch", "net+tax != total"})
		}
	}
	if rate, err := decimal.NewFromString(strings.TrimSpace(f["vat_rate"])); err == nil &&
		okNet && okTax && rate.IsPositive() {
		want := net.Mul(rate).Div(decimal.NewFromInt(100))
		tol := want.Mul(decimal.NewFromFloat(0.01))
		if tol.LessThan(decimal.NewFromFloat(0.02)) {
			tol = decimal.NewFromFloat(0.02)
		}
		if want.Sub(tax).Abs().GreaterThan(tol) {
			out = append(out, Problem{"vat_mismatch", "tax does not match rate"})
		}
	}
	if v := strings.TrimSpace(f["iban"]); v != "" && !ValidIBAN(v) {
		out = append(out, Problem{"iban_invalid", v})
	}
	if v := strings.TrimSpace(f["tax_no"]); v != "" && !validVATNo(v) {
		out = append(out, Problem{"vat_no_invalid", v})
	}
	if v := strings.TrimSpace(f["doc_date"]); v != "" {
		d, err := time.Parse("2006-01-02", v)
		switch {
		case err != nil:
			out = append(out, Problem{"date_invalid", v})
		case d.After(today.AddDate(0, 0, 1)) || d.Year() < 2000:
			out = append(out, Problem{"date_implausible", v})
		}
	}
	if c := strings.TrimSpace(f["currency"]); c != "" && (len(c) != 3 || strings.ToUpper(c) != c) {
		out = append(out, Problem{"currency_invalid", c})
	}
	return out
}

func validVATNo(s string) bool {
	s = strings.ToUpper(strings.TrimSpace(s))
	if !vatNoRE.MatchString(s) {
		return false
	}
	if strings.HasPrefix(s, "EE") {
		return eeVatRE.MatchString(s)
	}
	return true
}

// parseMoney — суммы из правил бывают "1 234,50", "1234.50", "1\u00a0234,50".
func parseMoney(s string) (decimal.Decimal, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return decimal.Zero, false
	}
	s = strings.NewReplacer(" ", "", "\u00a0", "", "\u2009", "", ",", ".").Replace(s)
	d, err := decimal.NewFromString(s)
	if err != nil {
		return decimal.Zero, false
	}
	return d, true
}

// ValidIBAN — mod 97 (ISO 13616): первые 4 символа в конец, буквы → 10..35.
func ValidIBAN(s string) bool {
	s = strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(s))
	if len(s) < 15 || len(s) > 34 {
		return false
	}
	re := s[4:] + s[:4]
	mod := 0
	for _, r := range re {
		switch {
		case r >= '0' && r <= '9':
			mod = (mod*10 + int(r-'0')) % 97
		case r >= 'A' && r <= 'Z':
			mod = (mod*100 + int(r-'A') + 10) % 97
		default:
			return false
		}
	}
	return mod == 1
}
