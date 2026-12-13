package library

import (
	"encoding/json"
	"testing"
)

func TestAccountingReportMembers(t *testing.T) {
	members := map[string]bool{"sheet": true, "receipt": true}
	for _, tc := range []struct {
		name, raw string
		visible   bool
	}{
		{"none", "", false},
		{"bad JSON", "{", false},
		{"valid", `{"version":1,"spreadsheet_document_id":"sheet","receipts":[{"source_document_id":"receipt"}]}`, true},
		{"foreign sheet", `{"version":1,"spreadsheet_document_id":"foreign","receipts":[{"source_document_id":"receipt"}]}`, false},
		{"foreign receipt", `{"version":1,"spreadsheet_document_id":"sheet","receipts":[{"source_document_id":"foreign"}]}`, false},
		{"unknown version", `{"version":2,"spreadsheet_document_id":"sheet","receipts":[{"source_document_id":"receipt"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := accountingReportForMembers([]byte(tc.raw), members)
			if (got != nil) != tc.visible {
				t.Fatalf("visibility = %v, want %v", got != nil, tc.visible)
			}
			if got != nil && !json.Valid(got) {
				t.Fatal("invalid JSON")
			}
		})
	}
}
