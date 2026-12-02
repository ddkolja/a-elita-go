package rules

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// LineItem — позиция таблицы счёта (ТЗ §12/§14, D16). Числа — нормализованные строки
// (как amount_* в фактах); в БД превращаются в numeric.
type LineItem struct {
	Position  int    `json:"position"`
	Name      string `json:"name"`
	Qty       string `json:"qty,omitempty"`
	UnitPrice string `json:"unit_price,omitempty"`
	Amount    string `json:"amount"`
}

// lineCol — колонка таблицы по ячейке заголовка.
type lineCol struct {
	kind       string // pos | name | sku | qty | unit | price | amount | vat | other
	start, end int    // руны
	text       string // текст ячейки заголовка (для name — распознаём «# №» в начале)
}

// cellWords — ключевые слова ячейки заголовка; проверка по целым словам, без учёта регистра.
var cellWords = []struct {
	kind  string
	words []string
}{
	{"amount", []string{"amount", "sum", "summa", "total", "сумма", "итого", "value", "gross"}},
	{"price", []string{"price", "hind", "цена", "cost", "preis", "prijs", "rate", "fee", "netto", "net"}},
	{"qty", []string{"qty", "quantity", "kogus", "кол-во", "колво", "määr"}},
	{"vat", []string{"vat", "km", "ндс", "käibemaks", "tax"}},
	{"name", []string{"description", "item", "nimetus", "name", "product", "goods", "bezeichnung", "наименование", "товар", "teenus", "specification", "kaup", "nimitys"}},
	{"pos", []string{"#", "nr", "no", "code", "kood", "pos", "nr."}},
	{"unit", []string{"unit", "ühik", "ед", "uom", "unit"}},
}

func cellKind(cell string) string {
	r := []rune(strings.ToLower(cell))
	words := cellWordSpans(r)
	for _, g := range cellWords {
		for _, w := range g.words {
			for _, sp := range words {
				if string(r[sp[0]:sp[1]]) == w {
					return g.kind
				}
			}
		}
	}
	return "other"
}

// cellWordSpans — слова ячейки (буквы/цифры/#/процент) с границами.
func cellWordSpans(r []rune) [][2]int {
	var out [][2]int
	i := 0
	for i < len(r) {
		if !isWordRune(r[i]) && r[i] != '#' {
			i++
			continue
		}
		j := i
		for j < len(r) && (isWordRune(r[j]) || r[j] == '#') {
			j++
		}
		out = append(out, [2]int{i, j})
		i = j
	}
	return out
}

var cellGapRE = must(`[^\S\n]{2,}`)

// headerColumns — распознаёт строку заголовка: ячейки через ≥2 пробела, есть name и amount.
func headerColumns(line string) []lineCol {
	r := []rune(line)
	var cols []lineCol
	gaps := cellGapRE.FindAll(line)
	prev := 0
	cells := [][2]int{}
	for _, g := range gaps {
		cells = append(cells, [2]int{prev, g.Start})
		prev = g.End
	}
	cells = append(cells, [2]int{prev, len(r)})
	numeric := 0
	for _, c := range cells {
		cell := strings.TrimSpace(string(r[c[0]:c[1]]))
		if cell == "" {
			continue
		}
		kind := cellKind(cell)
		switch kind {
		case "qty", "price":
			numeric++
		case "other", "vat", "unit", "sku":
			if kind == "sku" {
				numeric++
			}
			continue
		}
		cols = append(cols, lineCol{kind: kind, start: c[0], end: c[1], text: cell})
	}
	_ = r
	hasName, hasAmount := false, false
	for _, c := range cols {
		if c.kind == "name" {
			hasName = true
		}
		if c.kind == "amount" {
			hasAmount = true
		}
	}
	if !hasName || !hasAmount || numeric == 0 {
		return nil
	}
	return cols
}

func isWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

var lineStopMarkers = []string{"kokku", "итого", "всего", "subtotal", "sub-total", "käibemaks", "ндс", "vat", "total", "summa", "в том числе", "tax", "afrundus", "округл", "km ", "km:", "maksumus"}

var inlineQtyRE = must(`(?i)\bqty\s*:\s*([\d.,]+)`)
var posLeadRE = must(`^\d{1,4}\s+`)

var numTokenRE = must(`-?\d[\d.,]*`)

// parseItemLine — числа строки, выровненные по правому краю колонок заголовка (±3 руны).
func parseItemLine(line string, cols []lineCol) (LineItem, bool) {
	r := []rune(line)
	item := LineItem{}
	nameStart, nameEnd := 0, 0
	for _, c := range cols {
		if c.kind == "name" {
			nameStart, nameEnd = c.start, c.end
			break
		}
	}
	if nameStart >= len(r) {
		return LineItem{}, false
	}
	posCell := false
	for _, c := range cols {
		if c.kind == "pos" {
			posCell = true
		}
		if c.kind == "name" {
			if strings.HasPrefix(c.text, "#") || strings.HasPrefix(strings.ToLower(c.text), "no.") || strings.HasPrefix(strings.ToLower(c.text), "nr") {
				posCell = true
			}
			break
		}
	}
	firstNumStart := len(r)
	for _, m := range numTokenRE.FindAll(line) {
		raw := strings.TrimSpace(m.Subs[0])
		tokEnd := m.End
		tokStart := m.Start + (len([]rune(m.Subs[0])) - len([]rune(raw)))
		if tokStart < nameEnd-1 {
			continue // число в описании
		}
		best, bestDist := "", 4
		for _, c := range cols {
			if c.kind == "name" || c.kind == "unit" || c.kind == "sku" {
				continue
			}
			if d := tokEnd - c.end; d >= -bestDist && d <= bestDist {
				bestDist = d
				best = c.kind
			}
		}
		if best == "" {
			continue
		}
		if tokStart < firstNumStart {
			firstNumStart = tokStart
		}
		switch best {
		case "qty":
			if item.Qty == "" {
				item.Qty = cleanAmount(raw)
			}
		case "price":
			if item.UnitPrice == "" {
				item.UnitPrice = cleanAmount(raw)
			}
		case "amount":
			if item.Amount == "" {
				item.Amount = cleanAmount(raw)
			}
		}
	}
	if item.Amount == "" || (item.Qty == "" && item.UnitPrice == "") {
		return LineItem{}, false
	}
	name := strings.TrimSpace(string(r[:firstNumStart]))
	if nameStart > 0 && nameStart < firstNumStart {
		name = strings.TrimSpace(string(r[nameStart:firstNumStart])) // отбрасываем колонку «#/№» слева
	}
	if utf8.RuneCountInString(name) < 2 {
		return LineItem{}, false
	}
	lower := strings.ToLower(name)
	for _, stop := range lineStopMarkers {
		if strings.Contains(lower, stop) {
			return LineItem{}, false
		}
	}
	// «Qty:3.00» внутри описания, когда колонка Qty не выровнена (rules.py так не делает — это только таблица).
	if item.Qty == "" {
		if m := inlineQtyRE.Find(name); m != nil {
			item.Qty = cleanAmount(strings.TrimSpace(m.Subs[1]))
			name = strings.TrimSpace(name[:m.Start])
		}
	}
	name = strings.TrimSpace(strings.TrimPrefix(name, "#"))
	if posCell && posLeadRE.Match(name) {
		name = strings.TrimSpace(posLeadRE.ReplaceAll(name, ""))
	}
	item.Name = runesPrefix(name, 300)
	return item, true
}

// LineItems — таблица позиций из текста `pdftotext -layout` (волна 4.4 плана).
// Детерминированно: строка заголовка (name + amount + ≥1 числовая колонка), дальше строки,
// чьи числа выровнены по правому краю колонок; строки-«продолжения» без чисел перед позицией —
// её описание. Таблица кончается строкой-маркером (итого/НДС/VAT). Не распознано — nil.
func LineItems(text string) []LineItem {
	var items []LineItem
	cols := []lineCol(nil)
	var pending []string // строки без выровненных чисел внутри таблицы
	for _, line := range splitlines(text) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if h := headerColumns(line); h != nil {
			cols = h
			pending = pending[:0]
			continue
		}
		if cols == nil {
			continue
		}
		if item, ok := parseItemLine(line, cols); ok {
			// «Висящие» строки без чисел перед позицией — это её описание (перенос по строкам).
			if lead := strings.Join(pending, " "); lead != "" {
				item.Name = strings.TrimSpace(lead + " " + item.Name)
			}
			pending = pending[:0]
			item.Position = len(items) + 1
			items = append(items, item)
			continue
		}
		if isStopLine(line) {
			if len(pending) > 0 && len(items) > 0 {
				for _, pl := range pending {
					items[len(items)-1].Name = runesPrefix(items[len(items)-1].Name+" "+pl, 300)
				}
			}
			cols = nil
			pending = pending[:0]
			continue
		}
		if len(pending) < 2 {
			pending = append(pending, continuationText(line, cols))
		}
	}
	return items
}

// isStopLine — итог/налог/доставка: таблица позиций закончилась.
func isStopLine(line string) bool {
	lower := strings.ToLower(line)
	for _, stop := range lineStopMarkers {
		if strings.Contains(lower, stop) {
			return true
		}
	}
	return false
}

// continuationText — текст строки-продолжения: от начала колонки name, если там есть текст.
func continuationText(line string, cols []lineCol) string {
	r := []rune(line)
	for _, c := range cols {
		if c.kind == "name" {
			if c.start < len(r) {
				return strings.TrimSpace(string(r[c.start:]))
			}
			break
		}
	}
	return strings.TrimSpace(line)
}
