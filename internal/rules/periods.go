package rules

import "time"

// futureToleranceDays — periods.py:11.
const futureToleranceDays = 35

// firstOfMonth — date(y, m, 1).
func firstOfMonth(d Date) Date { return Date{d.Y, d.M, 1} }

// DecidePeriod — periods.py:14-40: отчётный период — дата документа, при её отсутствии дата прихода.
// Возвращает (reporting_period, period_source, needs_review); period_source ∈ {document, text, received}.
func DecidePeriod(docDate Date, hasDocDate bool, periodText Date, hasPeriodText bool, receivedAt Date) (Date, string, bool) {
	// Явное «за ноябрь 2026» в тексте — сильнейший сигнал намерения.
	if hasPeriodText {
		needsReview := false
		if hasDocDate {
			needsReview = absDays(docDate, periodText) > 45
		}
		if !needsReview {
			return periodText, "text", false
		}
	}
	if hasDocDate {
		// Документ, выписанный позже (2 декабря за ноябрь), всё равно принадлежит ноябрю.
		return firstOfMonth(docDate), "document", false
	}
	if hasPeriodText {
		return firstOfMonth(periodText), "text", false
	}
	// В содержимом ничего не читается: месяц прихода как запасной вариант, с пометкой.
	return firstOfMonth(receivedAt), "received", true
}

// SuspiciousDocumentDate — periods.py:43-47: дата документа далеко в будущем относительно прихода — вероятно, ошибка чтения.
func SuspiciousDocumentDate(docDate Date, hasDocDate bool, receivedAt Date) bool {
	if !hasDocDate {
		return false
	}
	return daysBetween(docDate, receivedAt) > futureToleranceDays
}

func toTime(d Date) time.Time { return time.Date(d.Y, time.Month(d.M), d.D, 0, 0, 0, 0, time.UTC) }

func absDays(a, b Date) int {
	n := daysBetween(a, b)
	if n < 0 {
		return -n
	}
	return n
}

func daysBetween(a, b Date) int { return int(toTime(a).Sub(toTime(b)).Hours() / 24) }

// ParseISO — строгий YYYY-MM-DD (date.fromisoformat в pipeline.py:132-144): иначе ok=false.
func ParseISO(s string) (Date, bool) {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return Date{}, false
	}
	for i := 0; i < 10; i++ {
		if i == 4 || i == 7 {
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			return Date{}, false
		}
	}
	y := int(s[0]-'0')*1000 + int(s[1]-'0')*100 + int(s[2]-'0')*10 + int(s[3]-'0')
	m := int(s[5]-'0')*10 + int(s[6]-'0')
	d := int(s[8]-'0')*10 + int(s[9]-'0')
	return pyDate(y, m, d)
}
