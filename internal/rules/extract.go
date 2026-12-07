package rules

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Date — дата без времени (аналог datetime.date в rules.py).
type Date struct{ Y, M, D int }

func (d Date) IsZero() bool { return d.Y == 0 && d.M == 0 && d.D == 0 }

func (d Date) ISO() string { return strconv.Itoa(d.Y) + "-" + two(d.M) + "-" + two(d.D) }

func two(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

func (d Date) before(o Date) bool {
	if d.Y != o.Y {
		return d.Y < o.Y
	}
	if d.M != o.M {
		return d.M < o.M
	}
	return d.D < o.D
}

// pyDate — date(y, m, d): False при ValueError.
func pyDate(y, m, d int) (Date, bool) {
	if y < 1 || m < 1 || m > 12 || d < 1 || d > daysInMonth(y, m) {
		return Date{}, false
	}
	return Date{y, m, d}, true
}

func daysInMonth(y, m int) int {
	switch m {
	case 1, 3, 5, 7, 8, 10, 12:
		return 31
	case 4, 6, 9, 11:
		return 30
	}
	if (y%4 == 0 && y%100 != 0) || y%400 == 0 {
		return 29
	}
	return 28
}

// Fact — значение + уверенность (rules.py:433).
type Fact struct {
	Value      string  `json:"value"`
	Confidence float64 `json:"confidence"`
}

// Facts — упорядоченный набор фактов (dict в Python хранит порядок вставки; put перезаписывает значение).
type Facts struct {
	keys []string
	m    map[string]Fact
}

func NewFacts() *Facts { return &Facts{m: map[string]Fact{}} }

// Put — rules.py:430-433: пустое значение не записывается.
func (f *Facts) Put(field, value string, confidence float64) {
	if value == "" {
		return
	}
	if _, ok := f.m[field]; !ok {
		f.keys = append(f.keys, field)
	}
	f.m[field] = Fact{runesPrefix(value, 400), confidence}
}

func (f *Facts) PutDate(field string, d Date, ok bool, confidence float64) {
	if !ok {
		return
	}
	f.Put(field, d.ISO(), confidence)
}

func (f *Facts) Get(field string) (Fact, bool) { v, ok := f.m[field]; return v, ok }
func (f *Facts) Keys() []string                { return f.keys }

// Map — для JSON/сравнений.
func (f *Facts) Map() map[string]Fact { return f.m }

func runesPrefix(s string, n int) string { // s[:n] в Python (по символам)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

// cleanAmount — rules.py:117-136.
func cleanAmount(raw string) string {
	c := strings.NewReplacer(" ", "", "\n", "", "'", "", "’", "").Replace(raw)
	switch {
	case strings.Contains(c, ",") && strings.Contains(c, "."):
		if strings.LastIndex(c, ",") > strings.LastIndex(c, ".") {
			c = strings.ReplaceAll(strings.ReplaceAll(c, ".", ""), ",", ".")
		} else {
			c = strings.ReplaceAll(c, ",", "")
		}
	case strings.Contains(c, ","):
		i := strings.LastIndex(c, ",")
		head, tail := c[:i], c[i+1:]
		switch {
		case len(tail) != 3:
			if head != "" {
				c = strings.ReplaceAll(head, ",", "") + "." + tail
			}
		case head != "":
			c = strings.ReplaceAll(head, ",", "") + "." + tail
		}
	case strings.Contains(c, "."):
		parts := strings.Split(c, ".")
		if len(parts) > 2 {
			c = strings.Join(parts[:len(parts)-1], "") + "." + parts[len(parts)-1]
		}
	}
	return c
}

var pyFloatRE = regexp.MustCompile(`^-?(?:\d+\.?\d*|\.\d+)$`)

// pyFloat — float(s) Python: принимает «12.» и «.5», остальное — ValueError.
func pyFloat(s string) (float64, bool) {
	if !pyFloatRE.MatchString(s) {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil
}

func moneyOK(v string) (float64, bool) { // 0 < float(value) < 100_000_000
	f, ok := pyFloat(v)
	return f, ok && f > 0 && f < 100_000_000
}

// currencyNear — rules.py:139-144.
func currencyNear(word, symbol string) string {
	if word != "" {
		return strings.ToUpper(word)
	}
	if symbol != "" {
		if c, ok := currencySymbols[symbol]; ok {
			return c
		}
		return symbol
	}
	return ""
}

// findDocNumber — rules.py:147-156.
func findDocNumber(text string) string {
	if m := docNumberRE.FindSub(text); m != nil {
		candidate := strings.Trim(m[1], " .,;:")
		if !fillers[strings.ToLower(candidate)] && digitRE.Match(candidate) {
			return candidate
		}
	}
	if m := bareNumberRE.FindSub(text); m != nil {
		return strings.ToUpper(m[1])
	}
	return ""
}

// parseDate — rules.py:159-180.
func parseDate(raw string) (Date, bool) {
	raw = strings.TrimSpace(raw)
	if m := isoRE.FindSub(raw); m != nil {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		return pyDate(y, mo, d)
	}
	parts := splitDateSepRE.Split(raw, -1)
	if len(parts) != 3 {
		return Date{}, false
	}
	day, _ := strconv.Atoi(parts[0])
	month, _ := strconv.Atoi(parts[1])
	year, _ := strconv.Atoi(parts[2])
	if year < 100 {
		year += 2000
	}
	if day > 12 && month <= 12 {
		// dd.mm.yyyy — стандарт
	} else if month > 12 && day <= 12 {
		day, month = month, day // mm/dd/yyyy — swap
	}
	return pyDate(year, month, day)
}

// Split — regexp.Split-аналог для pyRe.
func (p *pyRe) Split(s string, n int) []string {
	var out []string
	r := []rune(s)
	last := 0
	for _, m := range p.FindAll(s) {
		out = append(out, string(r[last:m.Start]))
		last = m.End
		if n > 0 && len(out) == n-1 {
			break
		}
	}
	out = append(out, string(r[last:]))
	return out
}

func (p *pyRe) SplitN(s string, n int) []string { return p.Split(s, n) }

// findDocDate — rules.py:183-209.
func findDocDate(text string) (Date, bool) {
	r := []rune(text)
	var candidates []Date
	for _, m := range dateNearRE.FindAll(text) {
		// «Valid until / kehtib kuni / expiry» — сроки, а не даты выдачи.
		lo := m.Start - 60
		if lo < 0 {
			lo = 0
		}
		if deadlinePrefixRE.Match(string(r[lo:m.Start])) {
			continue
		}
		if d, ok := parseDate(m.Subs[1]); ok {
			candidates = append(candidates, d)
		}
	}
	if len(candidates) > 0 {
		// Несколько датировок (issue, acceptance, release): документ датируется самой ранней разумной.
		earliest := candidates[0]
		for _, c := range candidates[1:] {
			if c.before(earliest) {
				earliest = c
			}
		}
		return earliest, true
	}
	for _, m := range dateNameRE.FindAll(text) {
		month, ok := MONTHS[strings.ToLower(m.Subs[2])]
		if !ok || month == 0 {
			continue
		}
		day, _ := strconv.Atoi(m.Subs[1])
		year, _ := strconv.Atoi(m.Subs[3])
		if d, ok := pyDate(year, month, day); ok {
			return d, true
		}
	}
	var dates []Date
	for _, m := range datePlainRE.FindAll(text) {
		if d, ok := parseDate(m.Subs[1]); ok && (Date{2000, 1, 1}).before(d) && d.before(Date{2100, 1, 1}) {
			dates = append(dates, d)
		}
	}
	if len(dates) > 0 {
		// Дата документа редко равна дате загрузки; берём самую раннюю разумную.
		earliest := dates[0]
		for _, c := range dates[1:] {
			if c.before(earliest) {
				earliest = c
			}
		}
		return earliest, true
	}
	return Date{}, false
}

// findPeriod — rules.py:212-222.
func findPeriod(text string) (Date, bool) {
	m := periodRE.FindSub(text)
	if m == nil {
		return Date{}, false
	}
	month, ok := MONTHS[strings.ToLower(m[1])]
	if !ok || month == 0 {
		return Date{}, false
	}
	year, _ := strconv.Atoi(m[2])
	return pyDate(year, month, 1)
}

// lineAmounts — rules.py:239-264: суммы в строке, последняя цифра побеждает (итоги — в правой колонке).
func lineAmounts(line string) []string {
	var found []string
	for _, m := range moneyRE.FindAll(line) {
		raw := m.Subs[1]
		if dateLikeRE.Match(raw) {
			continue
		}
		if value := cleanAmount(raw); func() bool { _, ok := moneyOK(value); return ok }() {
			found = append(found, value)
		}
	}
	if len(found) == 0 {
		for _, m := range moneyBeforeRE.FindAll(line) {
			raw := m.Subs[1]
			if dateLikeRE.Match(raw) {
				continue
			}
			if value := cleanAmount(raw); func() bool { _, ok := moneyOK(value); return ok }() {
				found = append(found, value)
			}
		}
	}
	return found
}

// firstAmount — rules.py:267-277 (группы: 1 = слово-валюта, 2 = число, 3 = символ).
func firstAmount(re *pyRe, text string) (value, currency string) {
	for _, m := range re.FindAll(text) {
		value := cleanAmount(m.Subs[2])
		currency := currencyNear(m.Subs[1], m.Subs[3])
		if _, ok := moneyOK(value); ok {
			return value, currency
		}
	}
	return "", ""
}

// totalAmount — rules.py:280-298: итог из строк-маркеров; ПОСЛЕДНЯЯ строка-маркер побеждает.
func totalAmount(text string) (total, currency string) {
	lines := splitlines(text)
	fallbackV, fallbackC := "", ""
	for index, line := range lines {
		m := totalLineMarkersRE.Find(line)
		if m == nil {
			continue
		}
		amounts := taggedAmounts(line[m.End:])
		if len(amounts) == 0 {
			// OCR часто читает десятичную точку как дефис: «SUMMA : 56-75 BUR».
			amounts = taggedAmounts(hyphenDecimalRE.ReplaceAll(line[m.End:], "$1.$2"))
		}
		if len(amounts) == 0 && index+1 < len(lines) {
			amounts = taggedAmounts(lines[index+1])
		}
		if len(amounts) == 0 {
			continue
		}
		currency := guessCurrency(line)
		// В Python: `guess_currency(line) or guess_currency(next) if next exists else guess_currency(line)`
		if index+1 < len(lines) {
			currency = firstNonEmpty(guessCurrency(line), guessCurrency(lines[index+1]))
		}
		fallbackV, fallbackC = amounts[len(amounts)-1], currency
	}
	return fallbackV, fallbackC
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// taggedAmounts — rules.py:304-337.
func taggedAmounts(line string) []string {
	var found []string
	type pair struct {
		value  string
		number float64
	}
	var tagged []pair
	collect := func(raw string) {
		if dateLikeRE.Match(raw) {
			return
		}
		value := cleanAmount(raw)
		if number, ok := moneyOK(value); ok {
			tagged = append(tagged, pair{value, number})
		}
	}
	for _, m := range moneyRE.FindAll(line) {
		collect(m.Subs[1])
	}
	if len(tagged) == 0 {
		for _, m := range moneyBeforeRE.FindAll(line) {
			collect(m.Subs[1])
		}
	}
	hasCurrency := currencyTagRE.Match(line)
	for _, p := range tagged {
		if hasCurrency || (strings.Contains(p.value, ".") && len(p.value)-strings.LastIndex(p.value, ".")-1 == 2 && p.number >= 5) {
			found = append(found, p.value)
		}
	}
	return found
}

// subtotalAmount — rules.py:347-360.
func subtotalAmount(text string) string {
	lines := splitlines(text)
	found := ""
	for index, line := range lines {
		m := subtotalLineMarkerRE.Find(line)
		if m == nil {
			continue
		}
		amounts := lineAmounts(line[m.End:])
		if len(amounts) == 0 && index+1 < len(lines) {
			amounts = lineAmounts(lines[index+1])
		}
		if len(amounts) > 0 {
			found = amounts[len(amounts)-1]
		}
	}
	return found
}

// taxAmount — rules.py:370-387: НДС из строк-маркеров; хвост «VAT: EE101522720» — регистрационный номер, не сумма.
func taxAmount(text string) string {
	lines := splitlines(text)
	for index, line := range lines {
		m := vatLineMarkerRE.Find(line)
		if m == nil {
			continue
		}
		tail := line[m.End:]
		if vatTailCountryRE.Match(tail) {
			continue
		}
		after := percentRE.ReplaceAll(tail, " ")
		amounts := lineAmounts(after)
		if len(amounts) == 0 && index+1 < len(lines) {
			amounts = lineAmounts(percentRE.ReplaceAll(lines[index+1], " "))
		}
		if len(amounts) > 0 {
			return amounts[len(amounts)-1]
		}
	}
	return ""
}

// party — rules.py:390-396.
func party(re *pyRe, text string) string {
	m := re.FindSub(text)
	if m == nil {
		return ""
	}
	value := strings.Trim(m[1], " \t:;|–—-")
	value = twoSpacesRE.ReplaceAll(value, " ")
	n := utf8.RuneCountInString(value)
	if n > 2 && n < 90 {
		return runesPrefix(value, 80)
	}
	return ""
}

// classify — rules.py:399-423.
func classify(text, filename string, ourFirmNames []string) (typeKey string, confidence float64) {
	haystack := strings.ToLower(filename + " " + runesPrefix(text, 6000))
	bestType, bestScore := "other", 0.0
	for _, tm := range typeMarkers {
		for _, re := range tm.re {
			if re.Match(haystack) {
				if tm.conf > bestScore {
					bestType, bestScore = tm.key, tm.conf
				}
				break
			}
		}
	}
	if bestType == "invoice" && bestScore >= 0.8 {
		// Направление: чьи реквизиты встретились первыми — продавца (исходящий) или наши как покупателя (входящий).
		lower := strings.ToLower(runesPrefix(text, 4000))
		supplier := ""
		if m := partySupplierRE.FindSub(lower); m != nil {
			supplier = strings.TrimSpace(m[1])
		}
		ourPos := -1
		for _, name := range ourFirmNames {
			if name == "" {
				continue
			}
			if p := strings.Index(lower, strings.ToLower(name)); p >= 0 && (ourPos < 0 || p < ourPos) {
				ourPos = p
			}
		}
		isOurSupplier := false
		for _, name := range ourFirmNames {
			if name != "" && (strings.Contains(strings.ToLower(supplier), strings.ToLower(name)) || strings.Contains(strings.ToLower(name), strings.ToLower(supplier))) {
				isOurSupplier = true
				break
			}
		}
		supplierFound := partySupplierRE.Match(lower)
		if supplierFound && !isOurSupplier && ourPos >= 0 {
			return "invoice_in", bestScore
		}
		if isOurSupplier {
			return "invoice_out", bestScore
		}
	}
	return bestType, bestScore
}

// guessCurrency — rules.py:498-508.
func guessCurrency(text string) string {
	upper := strings.ToUpper(runesPrefix(text, 4000))
	for i, word := range currencyWords {
		if _, isSym := currencySymbols[word]; isSym {
			if strings.Contains(upper, word) {
				return currencySymbols[word]
			}
			continue
		}
		if currencyWordRE[i].Match(upper) {
			return word
		}
	}
	return ""
}

// countItems — rules.py:511-517.
func countItems(text string) int {
	count := 0
	for _, line := range splitlines(text) {
		if len(itemNumbersRE.FindAll(line)) >= 2 && utf8.RuneCountInString(strings.TrimSpace(line)) > 8 {
			count++
		}
	}
	return min(count, 200)
}

// FactsFromText — rules.py:426-495: пустое значение = не найдено (ничего не выдумывается).
func FactsFromText(text, filename string, ourFirmNames []string) *Facts {
	result := NewFacts()

	result.Put("doc_number", findDocNumber(text), 0.85)
	docDate, hasDocDate := findDocDate(text)
	result.PutDate("doc_date", docDate, hasDocDate, 0.8)
	if period, ok := findPeriod(text); ok {
		result.PutDate("period_text", period, true, 0.75)
	}

	// Итоги — только из строгих строк-маркеров; прежний инлайновый «total <number>» хватал счётчики (Packages: 1).
	total, totalCurrency := totalAmount(text)
	if total != "" {
		result.Put("amount_total", total, 0.8)
		result.Put("currency", firstNonEmpty(totalCurrency, guessCurrency(text)), 0.7)
	}
	subtotal, _ := firstAmount(subtotalRE, text)
	if subtotal == "" {
		subtotal = subtotalAmount(text)
	}
	if subtotal != "" {
		result.Put("amount_net", subtotal, 0.75)
	}
	vat, _ := firstAmount(vatAmountRE, text)
	if vat == "" {
		vat = taxAmount(text)
	}
	var totalValue, subtotalValue, vatValue *float64
	if f, ok := moneyOK(total); total != "" && ok {
		totalValue = &f
	}
	if f, ok := moneyOK(subtotal); subtotal != "" && ok {
		subtotalValue = &f
	}
	if f, ok := moneyOK(vat); vat != "" && ok {
		vatValue = &f
	}
	// НДС не может превышать итог; больший «vat» — misread код.
	if vatValue != nil && totalValue != nil && *vatValue >= *totalValue {
		vat, vatValue = "", nil
	}
	if vat != "" {
		result.Put("amount_tax", vat, 0.7)
	}
	if m := vatRateRE.FindSub(text); m != nil {
		result.Put("vat_rate", m[1]+"%", 0.7)
	}

	// Арифметическая перекрёстная проверка (rules.py:472-478).
	if totalValue != nil && subtotalValue != nil && vatValue == nil && *subtotalValue > 0 && *subtotalValue <= *totalValue {
		result.Put("amount_tax", strconv.FormatFloat(*totalValue-*subtotalValue, 'f', 2, 64), 0.6)
	} else if totalValue != nil && vatValue != nil && subtotalValue == nil && *vatValue >= 0 && *vatValue < *totalValue {
		result.Put("amount_net", strconv.FormatFloat(*totalValue-*vatValue, 'f', 2, 64), 0.6)
	}

	result.Put("vendor", party(partySupplierRE, text), 0.6)
	result.Put("buyer", party(partyBuyerRE, text), 0.6)

	numberMatch := vatNoRE.FindSub(text)
	if numberMatch == nil {
		numberMatch = taxNoRE.FindSub(text)
	}
	if numberMatch != nil {
		result.Put("tax_no", strings.ReplaceAll(numberMatch[1], " ", ""), 0.65)
	}
	if m := ibanRE.FindSub(text); m != nil {
		result.Put("iban", m[1], 0.65)
	}

	typeKey, confidence := classify(text, filename, ourFirmNames)
	result.Put("doc_type", typeKey, confidence)
	result.Put("_items_count", strconv.Itoa(countItems(text)), 0.5)
	return result
}
