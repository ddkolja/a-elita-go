package rules

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// goldenDoc — формат scripts/export_golden.py: реальный текст + ожидаемый результат Python.
type goldenDoc struct {
	OriginalName string   `json:"original_name"`
	Firms        []string `json:"firms"`
	ReceivedAt   string   `json:"received_at"`
	Text         string   `json:"text"`
	Expected     struct {
		Facts  map[string]Fact `json:"facts"`
		Period struct {
			ReportingPeriod string `json:"reporting_period"`
			Source          string `json:"source"`
			NeedsReview     bool   `json:"needs_review"`
		} `json:"period"`
	} `json:"expected"`
}

// TestGolden_MatchesPython — критерий 4.2 плана: набор testdata/golden (реальные документы,
// ожидания посчитаны rules.py/periods.py из prod-source) должен совпадать с Go на 100%.
// Набор локальный (Q3 не решён) — при его отсутствии тест пропускается.
func TestGolden_MatchesPython(t *testing.T) {
	dir := filepath.Join("..", "..", "testdata", "golden")
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	if len(files) == 0 {
		t.Skip("testdata/golden пуст — набор создаётся scripts/export_golden.py fetch+build")
	}
	sort.Strings(files)
	var bad []string
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var g goldenDoc
		if err := json.Unmarshal(raw, &g); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		got := FactsFromText(g.Text, g.OriginalName, g.Firms).Map()
		for field, want := range g.Expected.Facts {
			h, ok := got[field]
			if !ok || h != want {
				bad = append(bad, filepath.Base(f)+" "+field+": go="+strconv.Quote(h.Value)+"/"+
					strconv.FormatFloat(h.Confidence, 'f', -1, 64)+" py="+strconv.Quote(want.Value)+"/"+
					strconv.FormatFloat(want.Confidence, 'f', -1, 64))
			}
		}
		for field := range got {
			if _, ok := g.Expected.Facts[field]; !ok {
				bad = append(bad, filepath.Base(f)+" "+field+": лишнее в go")
			}
		}
		dd, hasDD := findDocDate(g.Text)
		pt, hasPT := findPeriod(g.Text)
		y, _ := strconv.Atoi(g.ReceivedAt[:4])
		m, _ := strconv.Atoi(g.ReceivedAt[5:7])
		d, _ := strconv.Atoi(g.ReceivedAt[8:10])
		rp, src, review := DecidePeriod(dd, hasDD, pt, hasPT, Date{y, m, d})
		if rp.ISO() != g.Expected.Period.ReportingPeriod || src != g.Expected.Period.Source || review != g.Expected.Period.NeedsReview {
			bad = append(bad, filepath.Base(f)+" period: go="+rp.ISO()+"/"+src+"/"+strconv.FormatBool(review)+
				" py="+g.Expected.Period.ReportingPeriod+"/"+g.Expected.Period.Source+"/"+strconv.FormatBool(g.Expected.Period.NeedsReview))
		}
	}
	if len(bad) > 0 {
		t.Fatalf("%d расхождений из %d документов:\n%s", len(bad), len(files), strings.Join(bad, "\n"))
	}
	t.Logf("golden: %d документов, факты и периоды совпадают с Python", len(files))
}

// TestGolden_FactsKeyOrder — порядок вставки фактов как в Python (важно для детерминированной записи в БД).
func TestGolden_FactsKeyOrder(t *testing.T) {
	f := FactsFromText("Invoice INV-123\nKokku EUR 100.00", "inv.pdf", nil)
	want := []string{"doc_number", "amount_total", "currency", "doc_type", "_items_count"}
	if !reflect.DeepEqual(f.Keys(), want) {
		t.Fatalf("keys=%v want %v", f.Keys(), want)
	}
}
