package extract

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
)

func haveBin(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		if _, err := exec.LookPath(n); err != nil {
			t.Skipf("нет %s — пропускаю", n)
		}
	}
}

func haveLang(t *testing.T) {
	t.Helper()
	out, err := exec.Command("tesseract", "--list-langs").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "rus") {
		t.Skip("tesseract без rus — пропускаю OCR")
	}
}

// writeTextPDF — минимальный одностраничный PDF с текстовым слоем (Helvetica).
func writeTextPDF(t *testing.T, lines ...string) string {
	t.Helper()
	var body strings.Builder
	body.WriteString("BT /F1 18 Tf 50 700 Td\n")
	for i, l := range lines {
		if i > 0 {
			body.WriteString("0 -28 Td\n")
		}
		body.WriteString(fmt.Sprintf("(%s) Tj\n", l))
	}
	body.WriteString("ET\n")
	stream := body.String()
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	var sb strings.Builder
	sb.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objects)+1)
	for i, o := range objects {
		offsets[i+1] = sb.Len()
		sb.WriteString(fmt.Sprintf("%d 0 obj\n%s\nendobj\n", i+1, o))
	}
	xref := sb.Len()
	sb.WriteString(fmt.Sprintf("xref\n0 %d\n0000000000 65535 f \n", len(objects)+1))
	for i := 1; i <= len(objects); i++ {
		sb.WriteString(fmt.Sprintf("%010d 00000 n \n", offsets[i]))
	}
	sb.WriteString(fmt.Sprintf("trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref))
	p := filepath.Join(t.TempDir(), "text.pdf")
	if err := os.WriteFile(p, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// writeImagePDF — одностраничный PDF, содержащий только картинку (RGB, Flate) — «скан».
func writeImagePDF(t *testing.T, img image.Image) string {
	t.Helper()
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	var raw bytes.Buffer
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			raw.WriteByte(byte(r >> 8))
			raw.WriteByte(byte(g >> 8))
			raw.WriteByte(byte(bl >> 8))
		}
	}
	var z bytes.Buffer
	zw, _ := zlib.NewWriterLevel(&z, zlib.BestCompression)
	_, _ = zw.Write(raw.Bytes())
	_ = zw.Close()
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /XObject << /Im1 5 0 R >> >> >>",
		"<< /Length 44 >>\nstream\nq 612 0 0 792 0 0 cm /Im1 Do Q\nendstream",
		fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /FlateDecode /Length %d >>\nstream\n", w, h, z.Len()),
	}
	// объект 5 (картинка) = заголовок + stream + данные
	var sb strings.Builder
	sb.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objects)+1)
	for i, o := range objects[:4] {
		offsets[i+1] = sb.Len()
		sb.WriteString(fmt.Sprintf("%d 0 obj\n%s\nendobj\n", i+1, o))
	}
	offsets[5] = sb.Len()
	sb.WriteString(fmt.Sprintf("5 0 obj\n%s", objects[4]))
	sb.Write(z.Bytes())
	sb.WriteString("\nendstream\nendobj\n")
	xref := sb.Len()
	sb.WriteString("xref\n0 6\n0000000000 65535 f \n")
	for i := 1; i <= 5; i++ {
		sb.WriteString(fmt.Sprintf("%010d 00000 n \n", offsets[i]))
	}
	sb.WriteString(fmt.Sprintf("trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref))
	p := filepath.Join(t.TempDir(), "scan.pdf")
	if err := os.WriteFile(p, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPDF_TextLayer(t *testing.T) {
	haveBin(t, "pdfinfo", "pdftotext")
	p := writeTextPDF(t, "Invoice INV-123 dated 12.11.2026", "Total EUR 100.00 Kokku EUR 100.00")
	r, err := Extract(context.Background(), p, "application/pdf", Default())
	if err != nil {
		t.Fatal(err)
	}
	if r.Engine != "text" || r.PageCount != 1 || !strings.Contains(r.Text, "INV-123") || len(r.Pages) != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestPDF_ScanOCR(t *testing.T) {
	haveBin(t, "pdfinfo", "pdftotext", "pdftoppm", "tesseract")
	haveLang(t)
	// Рендерим текстовый PDF в PNG → собираем картинку-PDF → OCR.
	src := writeTextPDF(t, "INVOICE 12345 TOTAL 100.00 EUR")
	tmp := t.TempDir()
	if out, err := exec.Command("pdftoppm", "-r", "150", "-png", src, filepath.Join(tmp, "pg")).CombinedOutput(); err != nil {
		t.Fatalf("pdftoppm: %v %s", err, out)
	}
	pngs, _ := filepath.Glob(filepath.Join(tmp, "pg-*.png"))
	if len(pngs) == 0 {
		t.Fatal("pdftoppm ничего не дал")
	}
	f, err := os.Open(pngs[0])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	scan := writeImagePDF(t, img)
	r, err := Extract(context.Background(), scan, "", Default())
	if err != nil {
		t.Fatal(err)
	}
	if r.Engine != "tesseract" || r.PageCount != 1 || len(r.Pages) != 1 {
		t.Fatalf("%+v", r)
	}
	up := strings.ToUpper(r.Text)
	if !strings.Contains(up, "INVOICE") || !strings.Contains(up, "100") {
		t.Fatalf("OCR не прочитал текст: %q", r.Text)
	}
}

func TestExec_TimeoutKills(t *testing.T) {
	start := time.Now()
	_, err := run(context.Background(), 300*time.Millisecond, "sleep", "5")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("процесс не убит за разумное время: %v", time.Since(start))
	}
}

func TestXlsx(t *testing.T) {
	f := excelize.NewFile()
	_ = f.SetSheetName("Sheet1", "Отчёт")
	_ = f.SetCellValue("Отчёт", "A1", "Наименование")
	_ = f.SetCellValue("Отчёт", "B1", "Сумма")
	_ = f.SetCellValue("Отчёт", "A2", "Услуга\x00 с NUL")
	_ = f.SetCellValue("Отчёт", "B2", 100.5)
	p := filepath.Join(t.TempDir(), "x.xlsx")
	if err := f.SaveAs(p); err != nil {
		t.Fatal(err)
	}
	r, err := Extract(context.Background(), p, "", Default())
	if err != nil {
		t.Fatal(err)
	}
	// excelize при чтении сам заменяет NUL на U+FFFD — главное, что NUL в текст не попадает.
	if r.Engine != "excelize" || strings.Contains(r.Text, "\x00") ||
		!strings.HasPrefix(r.Text, "[sheet: Отчёт]\nНаименование | Сумма\nУслуга") || !strings.HasSuffix(r.Text, "с NUL | 100.5\n") {
		t.Fatalf("engine=%s text=%q", r.Engine, r.Text)
	}
}

func writeDocx(t *testing.T, documentXML string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "d.docx")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("[Content_Types].xml")
	_, _ = w.Write([]byte(`<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`))
	w, _ = zw.Create("word/document.xml")
	_, _ = w.Write([]byte(documentXML))
	zw.Close()
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const docNS = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`

func TestDocx(t *testing.T) {
	doc := `<?xml version="1.0"?><w:document ` + docNS + `><w:body>
<w:p><w:r><w:t>Счёт № 5</w:t></w:r></w:p>
<w:tbl><w:tr><w:tc><w:p><w:r><w:t>Товар</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>10.00</w:t></w:r></w:p></w:tc></w:tr>
<w:tr><w:tc><w:p><w:r><w:t>Услуга</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>20.00</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
<w:p><w:r><w:t>Итого 30.00</w:t></w:r><w:r><w:tab/><w:t>подпись</w:t></w:r></w:p>
</w:body></w:document>`
	r, err := Extract(context.Background(), writeDocx(t, doc), "", Default())
	if err != nil {
		t.Fatal(err)
	}
	want := "Счёт № 5\nИтого 30.00\tподпись\nТовар\t10.00\nУслуга\t20.00"
	if r.Engine != "docx" || r.Text != want {
		t.Fatalf("engine=%s text=%q", r.Engine, r.Text)
	}
}

func TestUnsupportedAndFallback(t *testing.T) {
	tmp := t.TempDir()
	exe := filepath.Join(tmp, "a.exe")
	_ = os.WriteFile(exe, []byte("MZ\x00\x00binary"), 0o644)
	r, err := Extract(context.Background(), exe, "", Default())
	if !errors.Is(err, ErrUnsupported) || r.Engine != "unknown" {
		t.Fatalf("err=%v r=%+v", err, r)
	}
	txt := filepath.Join(tmp, "notes.txt")
	_ = os.WriteFile(txt, []byte("Invoice 7 total 5 EUR"), 0o644)
	r, err = Extract(context.Background(), txt, "", Default())
	if err != nil || r.Engine != "text" || r.Text != "Invoice 7 total 5 EUR" {
		t.Fatalf("err=%v r=%+v", err, r)
	}
	csvP := filepath.Join(tmp, "t.csv")
	_ = os.WriteFile(csvP, []byte("a,b\n1,\n,\"x\"\n"), 0o644)
	r, _ = Extract(context.Background(), csvP, "", Default())
	if r.Engine != "csv" || r.Text != "a | b\n1\nx\n" {
		t.Fatalf("csv r=%+v", r)
	}
	xmlP := filepath.Join(tmp, "t.xml")
	_ = os.WriteFile(xmlP, []byte("<a><b>Счёт</b><c>7</c></a>"), 0o644)
	r, _ = Extract(context.Background(), xmlP, "", Default())
	if r.Engine != "xml" || r.Text != "Счёт\n7" {
		t.Fatalf("xml r=%+v", r)
	}
}

func TestSanitize(t *testing.T) {
	r := Sanitize(Result{Text: "a\x00b", Pages: []string{"x\x00"}})
	if r.Text != "ab" || r.Pages[0] != "x" {
		t.Fatalf("%+v", r)
	}
}

func FuzzDocx(f *testing.F) {
	f.Add([]byte(`<?xml version="1.0"?><w:document ` + docNS + `><w:body><w:p><w:r><w:t>x</w:t></w:r></w:p></w:body></w:document>`))
	f.Add([]byte("not a zip"))
	f.Fuzz(func(t *testing.T, documentXML []byte) {
		p := filepath.Join(t.TempDir(), "d.docx")
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, _ := zw.Create("word/document.xml")
		_, _ = w.Write(documentXML)
		_ = zw.Close()
		_ = os.WriteFile(p, buf.Bytes(), 0o644)
		_, _ = Extract(context.Background(), p, "", Default()) // не должно паниковать
	})
}

func FuzzXlsx(f *testing.F) {
	f.Add([]byte("PK\x03\x04broken"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, raw []byte) {
		p := filepath.Join(t.TempDir(), "x.xlsx")
		_ = os.WriteFile(p, raw, 0o644)
		_, _ = Extract(context.Background(), p, "", Default()) // не должно паниковать
	})
}
