package extract

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeStub(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDefaultOptions(t *testing.T) {
	o := Default()
	if o.Langs != "rus+est+eng" {
		t.Fatalf("Langs=%q", o.Langs)
	}
	if o.DPI != 300 || o.MaxOCRPages != 40 {
		t.Fatalf("DPI=%d MaxOCRPages=%d", o.DPI, o.MaxOCRPages)
	}
	if o.UnpaperBin != "unpaper" || o.QpdfBin != "qpdf" || !o.Preprocess {
		t.Fatalf("unpaper=%q qpdf=%q preprocess=%v", o.UnpaperBin, o.QpdfBin, o.Preprocess)
	}
}

func TestTSVConfidence(t *testing.T) {
	tsv := "level\tpage_num\tblock_num\tpar_num\tline_num\tword_num\tleft\ttop\twidth\theight\tconf\ttext\n" +
		"5\t1\t1\t1\t1\t1\t0\t0\t9\t9\t96.5\tHello\n" +
		"5\t1\t1\t1\t1\t2\t20\t0\t9\t9\t40.0\tWorld\n"
	text, mean, minConf := parseTSV(tsv)
	if text != "Hello World" {
		t.Fatalf("text=%q", text)
	}
	if mean < 68 || mean > 69 {
		t.Fatalf("mean=%v", mean)
	}
	if minConf != 40 {
		t.Fatalf("min=%v", minConf)
	}
}

func TestExtractPDF_MixedPages(t *testing.T) {
	dir := t.TempDir()
	pdf := filepath.Join(dir, "doc.pdf")
	if err := os.WriteFile(pdf, []byte("%PDF-1.4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	info := writeStub(t, dir, "pdfinfo", "echo 'Pages:          2'\n")
	text := writeStub(t, dir, "pdftotext", `
page=""; prev=""
for a in "$@"; do
  if [ "$prev" = "-l" ]; then page="$a"; fi
  prev="$a"
done
if [ "$page" = "1" ]; then
  printf 'TEXT PAGE ONE WITH ENOUGH CHARACTERS TO SKIP OCR 1234567890\n'
else
  printf '\n'
fi
`)
	ppm := writeStub(t, dir, "pdftoppm", `
prefix=""
for a in "$@"; do prefix="$a"; done
touch "$prefix-1.pgm" "$prefix-2.pgm"
`)
	tess := writeStub(t, dir, "tesseract", `printf 'level\tpage_num\tblock_num\tpar_num\tline_num\tword_num\tleft\ttop\twidth\theight\tconf\ttext\n5\t1\t1\t1\t1\t1\t0\t0\t9\t9\t95\tSCANNED\n'`+"\n")

	opt := Default()
	opt.PdfinfoBin, opt.PdftotextBin, opt.PdftoppmBin, opt.TesseractBin = info, text, ppm, tess
	res, err := Extract(context.Background(), pdf, "application/pdf", opt)
	if err != nil {
		t.Fatal(err)
	}
	if res.Engine != "mixed" {
		t.Fatalf("engine=%q", res.Engine)
	}
	if len(res.Pages) != 2 || !strings.Contains(res.Pages[0], "TEXT PAGE ONE") || !strings.Contains(res.Pages[1], "SCANNED") {
		t.Fatalf("pages=%q", res.Pages)
	}
	if res.OCRConfidence != 95 {
		t.Fatalf("ocr confidence=%v", res.OCRConfidence)
	}
}

func TestExtractPDF_EncryptedRetry(t *testing.T) {
	dir := t.TempDir()
	pdf := filepath.Join(dir, "enc.pdf")
	if err := os.WriteFile(pdf, []byte("%PDF-1.4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	info := writeStub(t, dir, "pdfinfo", `case "$1" in *.dec.pdf) echo 'Pages: 1' ;; *) echo 'not a pdf' >&2; exit 1 ;; esac`+"\n")
	text := writeStub(t, dir, "pdftotext", `
for a in "$@"; do
  case "$a" in
    *.dec.pdf) printf 'DECRYPTED TEXT WITH ENOUGH CHARACTERS 1234567890\n'; exit 0 ;;
  esac
done
echo "password required" >&2
exit 1
`)
	qpdf := writeStub(t, dir, "qpdf", `cp "$3" "$4"`+"\n")

	opt := Default()
	opt.PdfinfoBin, opt.PdftotextBin, opt.QpdfBin = info, text, qpdf
	res, err := Extract(context.Background(), pdf, "application/pdf", opt)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "DECRYPTED TEXT") {
		t.Fatalf("text=%q", res.Text)
	}
}
