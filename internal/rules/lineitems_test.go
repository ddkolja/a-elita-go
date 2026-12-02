package rules

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/shopspring/decimal"
)

// TestLineItems_GoldenSumMatchesNet — проверка на реальных инвойсах: где таблица распознана,
// сумма позиций должна сходиться с amount_net (посчитанным Python-правилами) до цента.
// Требование плана 4.4 — ≥5 инвойсов с таблицами; пустой текст → пусто.
func TestLineItems_GoldenSumMatchesNet(t *testing.T) {
	if LineItems("") != nil {
		t.Fatal("пустой текст должен давать nil")
	}
	files, _ := filepath.Glob(filepath.Join("..", "..", "testdata", "golden", "*.json"))
	if len(files) == 0 {
		t.Skip("testdata/golden пуст")
	}
	sort.Strings(files)
	good, parsed := 0, 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var g struct {
			Expected struct {
				Facts map[string]Fact `json:"facts"`
			} `json:"expected"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(raw, &g); err != nil {
			t.Fatal(err)
		}
		items := LineItems(g.Text)
		if len(items) == 0 {
			continue
		}
		parsed++
		net, ok := g.Expected.Facts["amount_net"]
		if !ok {
			continue
		}
		sum := decimal.Zero
		for _, it := range items {
			d, err := decimal.NewFromString(it.Amount)
			if err != nil {
				t.Fatalf("%s: amount %q: %v", f, it.Amount, err)
			}
			sum = sum.Add(d)
		}
		want, err := decimal.NewFromString(net.Value)
		if err != nil {
			continue
		}
		if sum.Sub(want).Abs().LessThan(decimal.NewFromFloat(0.011)) {
			good++
			t.Logf("%s: %d позиций, сумма %s = amount_net", filepath.Base(f), len(items), sum)
		} else {
			t.Logf("%s: %d позиций, сумма %s ≠ amount_net %s", filepath.Base(f), len(items), sum, want)
		}
	}
	if good < 5 {
		t.Fatalf("инвойсов со сходящейся суммой позиций: %d (распознано таблиц: %d), нужно ≥5", good, parsed)
	}
}

func TestLineItems_LayoutTable(t *testing.T) {
	text := "Description                                   Qty   Unit price     Amount\n\n" +
		"Widget A                                      2       10.50        21.00\n" +
		"Widget B 1.234,56                            1    1.234,56     1.234,56\n" +
		"                           Subtotal                                1.255,56\n"
	items := LineItems(text)
	if len(items) != 2 {
		t.Fatalf("items=%+v", items)
	}
	if items[0].Name != "Widget A" || items[0].Qty != "2" || items[0].UnitPrice != "10.50" || items[0].Amount != "21.00" ||
		items[1].Amount != "1234.56" || items[1].Position != 2 {
		t.Fatalf("items=%+v", items)
	}
}
