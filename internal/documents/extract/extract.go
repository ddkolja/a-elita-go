// Package extract — локальное извлечение текста из файлов (фаза 4.5 плана, D8).
// Порт 1:1 app/documents/recognition/extractors.py: poppler для PDF, tesseract для сканов/фото,
// excelize для xlsx, stdlib zip+xml для docx, stdlib для csv/xml, utf-8 fallback.
// Никаких ИИ/LLM: только детерминированные локальные утилиты.
package extract

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Result — то же, что dict из extractors.extract(): engine, page_count, text, pages,
// плюс уверенность OCR из Tesseract TSV (0 — если OCR не было).
type Result struct {
	Engine           string
	PageCount        int
	Text             string
	Pages            []string
	OCRConfidence    float64
	OCRMinConfidence float64
}

// Options — таймауты и параметры OCR. Отличия от extractors.py: est в языках,
// 300 dpi, 40 страниц, unpaper-препроцессинг и qpdf для PDF с пустым паролем.
type Options struct {
	Timeout      time.Duration // на каждый внешний вызов
	OCRMinChars  int           // короче — считаем сканом и идём в OCR
	MaxOCRPages  int
	DPI          int
	Langs        string
	MaxFallback  int // байт для utf-8 fallback (200_000)
	PdftotextBin string
	PdfinfoBin   string
	PdftoppmBin  string
	TesseractBin string
	UnpaperBin   string
	QpdfBin      string
	Preprocess   bool
}

func Default() Options {
	return Options{
		Timeout:      180 * time.Second,
		OCRMinChars:  40,
		MaxOCRPages:  40,
		DPI:          300,
		Langs:        "rus+est+eng",
		MaxFallback:  200_000,
		PdftotextBin: "pdftotext",
		PdfinfoBin:   "pdfinfo",
		PdftoppmBin:  "pdftoppm",
		TesseractBin: "tesseract",
		UnpaperBin:   "unpaper",
		QpdfBin:      "qpdf",
		Preprocess:   true,
	}
}

// ErrUnsupported — бинарник/неизвестный формат: Python отдавал сырые байты, Go честно отказывается (ТЗ: не выдумывать).
var ErrUnsupported = errors.New("unsupported file type")

var blockedSuffixes = map[string]bool{
	".exe": true, ".dll": true, ".so": true, ".dylib": true, ".bin": true, ".dmg": true,
	".zip": true, ".7z": true, ".rar": true, ".tar": true, ".gz": true, ".bz2": true, ".xz": true,
	".class": true, ".jar": true, ".pyc": true, ".o": true, ".a": true, ".woff": true, ".woff2": true,
}

var imageSuffixes = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".webp": true, ".heic": true, ".gif": true, ".tif": true, ".tiff": true, ".bmp": true,
}

// Extract — extractors.extract(): ошибок наружу не бросает только Python; здесь ошибка — возврат,
// а Result всегда с заполненным Engine (pipeline пишет её в факт «error»).
func Extract(ctx context.Context, path, mimeType string, opt Options) (Result, error) {
	mime := strings.ToLower(mimeType)
	suffix := strings.ToLower(filepath.Ext(path))
	res := Result{Engine: "text"}

	switch {
	case suffix == ".pdf" || strings.Contains(mime, "pdf"):
		return extractPDF(ctx, path, opt)

	case imageSuffixes[suffix] || strings.HasPrefix(mime, "image/"):
		res.Engine = "tesseract"
		text, mean, minConf, err := tesseractPage(ctx, path, opt)
		res.PageCount = 1
		if err != nil {
			return res, err
		}
		res.OCRConfidence, res.OCRMinConfidence = mean, minConf
		res.Pages, res.Text = []string{text}, text
		return res, nil

	case suffix == ".xlsx" || suffix == ".xlsm" || strings.Contains(mime, "spreadsheet") || strings.Contains(mime, "excel"):
		res.Engine = "excelize"
		text, err := xlsxText(path)
		if err != nil {
			return res, err
		}
		res.PageCount, res.Pages, res.Text = 1, []string{text}, text
		return res, nil

	case suffix == ".docx" || strings.Contains(mime, "wordprocessingml"):
		res.Engine = "docx"
		text, err := docxText(path)
		if err != nil {
			return res, err
		}
		res.PageCount, res.Pages, res.Text = 1, []string{text}, text
		return res, nil

	case suffix == ".csv":
		res.Engine = "csv"
		text, err := csvText(path, opt.MaxFallback)
		res.PageCount, res.Pages, res.Text = 1, []string{text}, text
		return res, err

	case suffix == ".xml":
		res.Engine = "xml"
		text, err := xmlText(path, opt.MaxFallback)
		res.PageCount, res.Pages, res.Text = 1, []string{text}, text
		return res, err

	case blockedSuffixes[suffix]:
		res.Engine = "unknown"
		return res, fmt.Errorf("%w: %s", ErrUnsupported, suffix)

	default:
		// Fallback: небольшие текстовые файлы (extractors.py:125-129).
		raw, err := os.ReadFile(path)
		if err != nil {
			return res, err
		}
		if len(raw) > opt.MaxFallback {
			raw = raw[:opt.MaxFallback]
		}
		if looksBinary(raw) {
			res.Engine = "unknown"
			return res, fmt.Errorf("%w: binary content", ErrUnsupported)
		}
		text := strings.ToValidUTF8(string(raw), "\uFFFD")
		res.PageCount, res.Pages, res.Text = 1, []string{text}, text
		return res, nil
	}
}

func looksBinary(raw []byte) bool {
	n := min(len(raw), 8000)
	for _, b := range raw[:n] {
		if b == 0 {
			return true
		}
	}
	return false
}

// Sanitize — PostgreSQL text не хранит NUL (extractors.sanitize).
func Sanitize(r Result) Result {
	r.Text = strings.ReplaceAll(r.Text, "\x00", "")
	for i, p := range r.Pages {
		r.Pages[i] = strings.ReplaceAll(p, "\x00", "")
	}
	return r
}
