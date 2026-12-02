package extract

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/xuri/excelize/v2"
)

// xlsxText — extractors._xlsx_text (openpyxl): «[sheet: название]», строки — непустые ячейки через " | ".
// NUL вычищается сразу (prod: «текст из xlsx чистить от NUL»). Битый архив → ошибка (Python давал "").
func xlsxText(path string) (string, error) {
	f, err := excelize.OpenFile(path)
	if err != nil {
		return "", fmt.Errorf("xlsx: %w", err)
	}
	defer func() { _ = f.Close() }()
	sheets := f.GetSheetList()
	var sb strings.Builder
	for _, name := range sheets {
		sb.WriteString("[sheet: ")
		sb.WriteString(name)
		sb.WriteString("]\n")
		rows, err := f.GetRows(name, excelize.Options{RawCellValue: false})
		if err != nil {
			return "", fmt.Errorf("xlsx: %w", err)
		}
		for _, row := range rows {
			cells := row[:0:0]
			for _, c := range row {
				if c != "" {
					cells = append(cells, c)
				}
			}
			if len(cells) > 0 {
				sb.WriteString(strings.Join(cells, " | "))
				sb.WriteString("\n")
			}
		}
	}
	return strings.ReplaceAll(sb.String(), "\x00", ""), nil
}

// docxText — extractors._docx_text (python-docx): абзацы тела, затем таблицы (ячейки через "\t").
// stdlib archive/zip + encoding/xml, без внешних библиотек (D8). Абзацы внутри таблиц в «тело» не идут.
func docxText(path string) (string, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return "", fmt.Errorf("docx: %w", err)
	}
	defer func() { _ = zr.Close() }()
	var doc *zip.File
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			doc = f
			break
		}
	}
	if doc == nil {
		return "", fmt.Errorf("docx: word/document.xml not found")
	}
	rc, err := doc.Open()
	if err != nil {
		return "", fmt.Errorf("docx: %w", err)
	}
	defer func() { _ = rc.Close() }()
	raw, err := io.ReadAll(io.LimitReader(rc, 64<<20))
	if err != nil {
		return "", fmt.Errorf("docx: %w", err)
	}
	text, err := docxParagraphs(raw)
	if err != nil {
		return "", fmt.Errorf("docx: %w", err)
	}
	return text, nil
}

// docxParagraphs — потоковый разбор document.xml: тело (w:body) → w:p и w:tbl на верхнем уровне.
func docxParagraphs(raw []byte) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var parts []string
	var tables []string
	var cur strings.Builder  // текущий абзац тела
	var cell strings.Builder // текущая ячейка таблицы
	var row []string
	var table []string
	inBody, tblDepth := false, 0
	inCell := false
	inT := false // внутри w:t/w:delText/w:instrText — только этот текст считается (как python-docx)
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "body":
				inBody = true
			case "tbl":
				if inBody {
					tblDepth++
					row, table = nil, nil
				}
			case "tr":
				if tblDepth > 0 {
					row = nil
				}
			case "tc":
				if tblDepth > 0 {
					inCell = true
					cell.Reset()
				}
			case "t", "delText", "instrText":
				inT = true
			case "tab":
				if tblDepth == 0 && inBody {
					cur.WriteString("\t")
				} else if inCell {
					cell.WriteString("\t")
				}
			case "br", "cr":
				if tblDepth == 0 && inBody {
					cur.WriteString("\n")
				} else if inCell {
					cell.WriteString("\n")
				}
			}
		case xml.CharData:
			if !inT {
				continue
			}
			s := string(t)
			if tblDepth == 0 && inBody {
				cur.WriteString(s)
			} else if inCell {
				cell.WriteString(s)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t", "delText", "instrText":
				inT = false
			case "tc":
				if tblDepth > 0 {
					inCell = false
					row = append(row, cell.String())
				}
			case "tr":
				if tblDepth > 0 {
					table = append(table, strings.Join(row, "\t"))
				}
			case "tbl":
				if tblDepth > 0 {
					tblDepth--
					tables = append(tables, table...)
				}
			case "p":
				if tblDepth == 0 && inBody {
					if s := cur.String(); s != "" {
						parts = append(parts, s)
					}
					cur.Reset()
				}
			}
		}
	}
	if s := cur.String(); s != "" {
		parts = append(parts, s)
	}
	parts = append(parts, tables...)
	return strings.Join(parts, "\n"), nil
}

// csvText — encoding/csv: строки через " | "; битый CSV → сырой текст (как fallback Python).
func csvText(path string, limit int) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if len(raw) > limit {
		raw = raw[:limit]
	}
	text := strings.ToValidUTF8(string(raw), "\uFFFD")
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	records, err := r.ReadAll()
	if err != nil {
		return text, nil
	}
	var sb strings.Builder
	for _, rec := range records {
		cells := rec[:0:0]
		for _, c := range rec {
			if c != "" {
				cells = append(cells, c)
			}
		}
		if len(cells) > 0 {
			sb.WriteString(strings.Join(cells, " | "))
			sb.WriteString("\n")
		}
	}
	return sb.String(), nil
}

// xmlText — текст узлов через "\n" (encoding/xml), без имён тегов и атрибутов.
func xmlText(path string, limit int) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if len(raw) > limit {
		raw = raw[:limit]
	}
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var lines []string
	var cur strings.Builder
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return strings.ToValidUTF8(string(raw), "\uFFFD"), nil
		}
		switch t := tok.(type) {
		case xml.CharData:
			cur.WriteString(string(t))
		case xml.EndElement:
			if s := strings.TrimSpace(cur.String()); s != "" {
				lines = append(lines, s)
			}
			cur.Reset()
		}
	}
	return strings.Join(lines, "\n"), nil
}
