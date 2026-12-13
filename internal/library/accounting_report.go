package library

import "encoding/json"

// accountingReportForMembers keeps prepared report snapshots scoped to the
// package's already-authorized documents. Reading a snapshot never posts entries.
func accountingReportForMembers(raw []byte, members map[string]bool) json.RawMessage {
	var report struct {
		Version               int    `json:"version"`
		SpreadsheetDocumentID string `json:"spreadsheet_document_id"`
		Receipts              []struct {
			SourceDocumentID string `json:"source_document_id"`
		} `json:"receipts"`
	}
	if json.Unmarshal(raw, &report) != nil || report.Version != 1 || !members[report.SpreadsheetDocumentID] || len(report.Receipts) == 0 {
		return nil
	}
	for _, receipt := range report.Receipts {
		if !members[receipt.SourceDocumentID] {
			return nil
		}
	}
	return json.RawMessage(raw)
}
