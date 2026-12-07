// Package rules — детерминированные правила извлечения фактов из текста документа.
// Дословный перенос app/documents/recognition/rules.py (prod-source) — без ИИ, без внешних API.
// Номера строк Python указаны в комментариях у каждой функции.
//
// Движок регулярок — dlclark/regexp2 (единственное отступление от stdlib): Python-шаблоны
// правил используют lookahead/lookbehind ((?=CUR), (?![0-9]), kokku(?!\s+…)), которых нет в RE2.
// Обёртка pyRe повторяет семантику Python: \s и [^\S\n] — Unicode-пробелы, \b и \w — Unicode,
// индексы совпадений — в рунах (как str-срезы Python).
package rules

import (
	"strings"

	"github.com/dlclark/regexp2"
)

const (
	wsChars = `\t\n\v\f\r\x{1C}-\x{1F} \x{85}\x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}`
	wsClass = `[` + wsChars + `]`
	hwsClas = `[\t\v\f\r\x{1C}-\x{1F} \x{85}\x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}]`
	wordCh  = `[\p{L}\p{N}_]` // Unicode-аналог \w
	// pyBoundary — точный Unicode-\b: граница между словом и не-словом в любую сторону.
	pyBoundary = `(?:(?<![\p{L}\p{N}_])(?=[\p{L}\p{N}_])|(?<=[\p{L}\p{N}_])(?![\p{L}\p{N}_]))`
	curAlt     = `EUR|USD|RUB|PLN|GBP|€|\$|₽|zł|£`
	symAlt     = `€|\$|₽|zł|£`
	numRe      = `-?[0-9][0-9 \.,'’]{0,14}`
)

// pyRe — обёртка над regexp2 с индексами в рунах.
type pyRe struct{ re *regexp2.Regexp }

type pyMatch struct {
	Start, End int      // руны
	Groups     [][]int  // [i] = {start, end} или nil
	Subs       []string // [0] — всё совпадение, дальше группы ("" если не участвовала)
}

func must(p string) *pyRe {
	re := regexp2.MustCompile(py(p), 0)
	return &pyRe{re}
}

func wrap(m *regexp2.Match, r []rune) pyMatch {
	pm := pyMatch{Start: m.Index, End: m.Index + m.Length, Groups: make([][]int, len(m.Groups()))}
	for i, g := range m.Groups() {
		if g.Index < 0 {
			pm.Subs = append(pm.Subs, "")
			continue
		}
		pm.Groups[i] = []int{g.Index, g.Index + g.Length}
		pm.Subs = append(pm.Subs, string(r[g.Index:g.Index+g.Length]))
	}
	return pm
}

func (p *pyRe) Find(s string) *pyMatch {
	m, err := p.re.FindStringMatch(s)
	if err != nil || m == nil {
		return nil
	}
	pm := wrap(m, []rune(s))
	return &pm
}

func (p *pyRe) FindAll(s string) []pyMatch {
	r := []rune(s)
	var out []pyMatch
	m, err := p.re.FindStringMatch(s)
	for err == nil && m != nil {
		out = append(out, wrap(m, r))
		m, err = p.re.FindNextMatch(m)
	}
	return out
}

func (p *pyRe) FindSub(s string) []string {
	if m := p.Find(s); m != nil {
		return m.Subs
	}
	return nil
}

func (p *pyRe) Match(s string) bool { return p.Find(s) != nil }

func (p *pyRe) ReplaceAll(s, repl string) string {
	out, err := p.re.Replace(s, repl, -1, -1)
	if err != nil {
		return s
	}
	return out
}

// py переводит Python-шаблон: \s → Unicode-класс, [^\S\n] → пробелы без \n, \b и \w → Unicode.
func py(p string) string {
	r := strings.NewReplacer(
		`[\s-]`, `[`+wsChars+`\-]`,
		`[.\s]`, `[.`+wsChars+`]`,
		`[^\S\n]+`, hwsClas+`+`,
		`[^\S\n]*`, hwsClas+`*`,
		`[^\S\n]`, hwsClas,
		`\s+`, wsClass+`+`,
		`\s*`, wsClass+`*`,
		`\s`, wsClass,
		`\b`, pyBoundary,
		`\w`, wordCh,
	)
	return r.Replace(p)
}

// MONTHS — stem → номер месяца (rules.py:14-28; повторные ключи «июл»/«июля» в Python дают 7).
var MONTHS = map[string]int{
	"januar": 1, "jan": 1, "январ": 1, "янв": 1, "jaanuar": 1, "january": 1,
	"veebruar": 2, "februar": 2, "feb": 2, "феврал": 2, "фев": 2, "february": 2,
	"marts": 3, "märz": 3, "mar": 3, "март": 3, "мар": 3, "march": 3,
	"aprill": 4, "apr": 4, "апрел": 4, "апр": 4, "april": 4,
	"mai": 5, "may": 5, "ма[йя]": 5, "май": 5, "мая": 5,
	"juuni": 6, "juni": 6, "jun": 6, "июн": 6, "июля": 7, "июл": 7, "июнь": 6, "june": 6,
	"juuli": 7, "jul": 7, "июль": 7, "july": 7,
	"august": 8, "август": 8, "авг": 8, "aug": 8,
	"september": 9, "сентябр": 9, "сен": 9, "sep": 9,
	"oktoober": 10, "okt": 10, "октябр": 10, "october": 10, "oct": 10,
	"november": 11, "ноябр": 11, "ноя": 11, "nov": 11, "novembris": 11,
	"december": 12, "декабр": 12, "дек": 12, "dec": 12, "detsember": 12, "det": 12,
}

// monthAlt — sorted(MONTHS, key=len, reverse=True) ровно в порядке Python (stable sort).
const monthAlt = `september|novembris|detsember|veebruar|february|oktoober|november|december|jaanuar|january|februar|сентябр|october|januar|феврал|aprill|ма[йя]|august|август|октябр|декабр|январ|marts|march|апрел|april|juuni|juuli|ноябр|märz|март|juni|июля|июнь|june|июль|july|jan|янв|feb|фев|mar|мар|apr|апр|mai|may|май|мая|jun|июн|июл|jul|авг|aug|сен|sep|okt|окт|oct|ноя|nov|дек|dec|det`

var monthRe = `(?:` + monthAlt + `)`

var currencySymbols = map[string]string{"€": "EUR", "$": "USD", "₽": "RUB", "zł": "PLN", "£": "GBP"}

var currencyWords = []string{"EUR", "USD", "RUB", "PLN", "GBP", "₽", "€", "$", "zł", "£"}

var (
	// rules.py:34-55. Группы: 1 = слово-валюта, 2 = число, 3 = символ.
	totalRE     = must(`(?i)(?:grand\s+total|total\s+due|amount\s+due|total\s+amount|total|итого|всего\s+к\s+оплате|всего|summa\s+kopā|kopā|итого\s+к\s+оплате)[^\S\n]*(?:[:\-—]?)[^\S\n]*(?:(` + curAlt + `)[^\S\n]*)?(` + numRe + `)[^\S\n]*(` + symAlt + `)?`) // в facts_from_text не используется (rules.py:443-444 — legacy, не воскрешать); оставлен для паритета
	subtotalRE  = must(`(?i)(?:subtotal|сумма\s+без\s+ндс|без\s+ндс|netto|net\s+amount|total\s+net)[^\S\n]*(?:[:\-—]?)[^\S\n]*(?:(` + curAlt + `)[^\S\n]*)?(` + numRe + `)[^\S\n]*(` + symAlt + `)?`)
	vatAmountRE = must(`(?i)(?:vat|pv[nm]|pvm|ндс|tax)\s*(?:\d{1,2}\s*%)?[^\S\n]*(?:[:\-—]?)[^\S\n]*(?:(` + curAlt + `)[^\S\n]*)?(` + numRe + `)[^\S\n]*(` + symAlt + `)?`)
	vatRateRE   = must(`(?i)(?:vat|pv[nm]|pvm|ндс)\s*[:\(]?\s*(\d{1,2})\s*%?`)

	// rules.py:58-66
	docNumberRE  = must(`(?i)(?:proforma\s+invoice|credit\s+note|invoice|сч[её]т|счет|rechnung|arve|fakt[ūu]ra|рахунок|акт|акт\s+выполненных\s+работ|упд)[^\S\n]*(?:№|nr\.?|no\.?|number|#)?[^\S\n]*[:#\-–—]?[^\S\n]*([A-ZА-ЯЁ0-9][A-ZА-ЯЁ0-9\/\-_.]{1,30})`)
	bareNumberRE = must(`(?i)\b((?:PI|INV|CI|PL|BL|CMR|TR)[- ]?\d{2,}[-/0-9A-Z]*)\b`)

	// rules.py:68-77
	dateNearRE  = must(`(?i)(?:invoice\s+date|date\s+of\s+issue|issue\s+date|date|дата|kuup[äa]ev|datum)[^\S\n]*[:\-—]?[^\S\n]*(\d{1,2}[./-]\d{1,2}[./-]\d{2,4}|\d{4}-\d{2}-\d{2})`)
	datePlainRE = must(`\b(\d{1,2}[./-]\d{1,2}[./-]\d{2,4}|\d{4}-\d{2}-\d{2})\b`)
	dateNameRE  = must(`(?i)\b(\d{1,2})[.\s]+(` + monthRe + `)\w*[.\s]+(\d{4})\b`)

	// rules.py:79-83
	periodRE = must(`(?i)(?:за|for\s+the\s+period|period|month|kuu)\s*[:\-—]?\s*(` + monthRe + `)\w*[.\s]+(\d{4})`)

	// rules.py:85-90
	partySupplierRE = must(`(?i)(?:supplier|vendor|seller|from|поставщик|продавец|m[üu]u[ij]a)[^\S\n]*[:\-—\n][^\S\n]*([^\n]{2,80})`)
	partyBuyerRE    = must(`(?i)(?:buyer|client|customer|bill\s+to|to|покупатель|клиент|заказчик|ost[ij]a)[^\S\n]*[:\-—\n][^\S\n]*([^\n]{2,80})`)

	// rules.py:92-96
	taxNoRE = must(`\b((?:LV|EE|LT|PL|DE|FI|SE|RU|BY)\s?[0-9]{9,12}|[0-9]{10,12})\b`)
	vatNoRE = must(`(?i)\b((?:LV|EE|LT|PL|DE|FI|SE|RU|BY)[\s-]?(?:VAT[^\S\n]*)?[0-9]{9,12})\b`)
	ibanRE  = must(`\b([A-Z]{2}[0-9]{2}[A-Z0-9]{10,26})\b`)

	// rules.py:225-237. Lookahead-ы сохранены дословно (regexp2).
	//nolint:misspell // «makse» — эстонское слово из rules.py:228
	totalLineMarkersRE = must(`(?i)(?:grand\s+total|total\s+due|total\s+amount|amount\s+due|итого\s+(?:к\s+оплате)?|всего\s+к\s+оплате|к\s+оплате|сумма\s+к\s+оплате|arve\s+summa|arve\s+ning\s+makse|summa\s+kopā|kopā\s+tasuda|payment\s+amount|in\s+total|tasumiseks|kokku\s+käibemaksuga|kokku(?!\s+(?:käibemaksuta|km-ta)))`)
	moneyRE            = must(`(` + numRe + `)(?=[^\S\n]*(?:` + curAlt + `)|$)`)
	moneyBeforeRE      = must(`(?:` + curAlt + `)[^\S\n]*(` + numRe + `)(?![0-9])`)

	// rules.py:301, 340-344, 363-367
	currencyTagRE        = must(`(?i)(?:` + curAlt + `)`)
	subtotalLineMarkerRE = must(`(?i)(?:subtotal|ilma\s+käibemaksuta|käibemaksuta|km-ta|bez\s+nds|без\s+ндс|сумма\s+без|netto|net\s+amount|total\s+net)`)
	vatLineMarkerRE      = must(`(?i)(?:vat|pv[nm]|pvm|käibemaks(?!uta)|ндс|tax)[^\S\n]*(?:\d{1,2}\s*%)?[^\S\n]*[:\-——]?`)
	percentRE            = must(`\d{1,2}\s*%`)
	vatTailCountryRE     = must(`(?i)^[^\S\n]*(?:nr|reg|code|number)?[^\S\n]*[A-Z]{2}\b`)
	dateLikeRE           = must(`^[0-9]{1,4}[.,][0-9]{1,2}[.,][0-9]{2,4}$`)
	isoRE                = must(`^(\d{4})-(\d{2})-(\d{2})$`)
	deadlinePrefixRE     = must(`(?i)(kuni|until|valid|kehtiv|aegu|expiry|expire|due|tähtaeg|pay\s+by)\s*$`)
	twoSpacesRE          = must(`\s{2,}`)
	splitDateSepRE       = must(`[./-]`)
	itemNumbersRE        = must(`\d+(?:[.,]\d+)?`)
	hyphenDecimalRE      = must(`\b(\d{1,6})-(\d{2})\b`)
	// OCR путает EUR и BUR на эстонских чеках («SUMMA : 56-75 BUR»).
	ocrCurrencyFixRE = must(`(?i)\bBUR\b`)
	digitRE          = must(`\d`)
	currencyWordRE   = compileCurrencyWords()
	fillers          = map[string]bool{"number": true, "no": true, "nr": true, "date": true, "num": true}
)

var _ = totalRE

func compileCurrencyWords() []*pyRe {
	var out []*pyRe
	for _, w := range currencyWords {
		if _, isSym := currencySymbols[w]; isSym {
			out = append(out, nil)
			continue
		}
		out = append(out, must(`\b`+regexp2.Escape(w)+`\b`))
	}
	return out
}

// rules.py:98-110
type typeMarker struct {
	key  string
	conf float64
	re   []*pyRe
}

var typeMarkerPatterns = []struct {
	key  string
	conf float64
	pats []string
}{
	{"proforma", 0.9, []string{`proforma\s+invoice`, `проформа`}},
	{"credit_note", 0.9, []string{`credit\s+note`, `кредит-нота`}},
	{"receipt", 0.85, []string{`\bceks\b`, `ч[её]к\b`, `kassa`, `receipt\b`, `fiscal`, `kvitants`}},
	{"bank_doc", 0.8, []string{`bank\s+statement`, `выписка`, `payment\s+order`, `платёжное\s+поручение`, `maksekorraldus`}},
	{"payment_confirm", 0.8, []string{`payment\s+confirmation`, `подтверждение\s+оплаты`, `payment\s+received`}},
	{"customs", 0.85, []string{`customs\s+declaration`, `таможенная\s+декларация`, `mrn:`}},
	{"transport", 0.85, []string{`\bcmr\b`, `bill\s+of\s+lading`, `waybill`, `транспортная\s+накладная`}},
	{"act", 0.85, []string{`акт\s+выполненных`, `\bакт\s+№`, `\bупд\b`}},
	{"contract", 0.85, []string{`договор\s+№`, `contract\s+№`, `contract\s+no`}},
	{"tax_doc", 0.8, []string{`vat\s+return`, `налоговая\s+декларация`}},
	{"invoice", 0.8, []string{`\binvoice\b`, `сч[её]т\s+на\s+оплату`, `сч[её]т\s+№`, `rechnung`, `\barve\b`, `fakt[ūu]ra`}},
}

var typeMarkers = func() []typeMarker {
	out := make([]typeMarker, len(typeMarkerPatterns))
	for i, t := range typeMarkerPatterns {
		out[i] = typeMarker{key: t.key, conf: t.conf}
		for _, p := range t.pats {
			out[i].re = append(out[i].re, must(`(?i)`+p))
		}
	}
	return out
}()

// splitlines — str.splitlines() Python (rules.py:285 и др.).
func splitlines(s string) []string {
	r := []rune(s)
	var lines []string
	start := 0
	for i := 0; i < len(r); i++ {
		c := r[i]
		if c == '\r' || c == '\n' || c == '\v' || c == '\f' || (c >= 0x1c && c <= 0x1e) || c == 0x85 || c == 0x2028 || c == 0x2029 {
			end := i
			if c == '\r' && i+1 < len(r) && r[i+1] == '\n' {
				i++
			}
			lines = append(lines, string(r[start:end]))
			start = i + 1
		}
	}
	if start < len(r) {
		lines = append(lines, string(r[start:]))
	}
	return lines
}
