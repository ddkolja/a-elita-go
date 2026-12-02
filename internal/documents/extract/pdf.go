package extract

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// extractPDF — extractors.extract(), ветка PDF (строки 108-117): pdfinfo → pdftotext -layout;
// текста < OCRMinChars → скан: pdftoppm (≤MaxOCRPages) + tesseract на каждую страницу,
// текст = страницы через "\n\f\n".
func extractPDF(ctx context.Context, path string, opt Options) (Result, error) {
	res := Result{Engine: "text"}
	count, err := pdfPageCount(ctx, path, opt)
	if err != nil {
		return res, err
	}
	res.PageCount = count
	text, err := run(ctx, opt.Timeout, opt.PdftotextBin, "-layout", path, "-")
	if err != nil {
		return res, err
	}
	res.Pages = []string{text}
	if len(strings.TrimSpace(text)) >= opt.OCRMinChars {
		res.Text = text
		return res, nil
	}
	res.Engine = "tesseract"
	pages, err := ocrPDF(ctx, path, count, opt)
	if err != nil {
		return res, err
	}
	res.Pages = pages
	res.Text = strings.Join(pages, "\n\f\n")
	return res, nil
}

var pagesRE = regexp.MustCompile(`(?m)^Pages:\s+(\d+)`)

// pdfPageCount — extractors._pdf_page_count.
func pdfPageCount(ctx context.Context, path string, opt Options) (int, error) {
	info, err := run(ctx, opt.Timeout, opt.PdfinfoBin, path)
	if err != nil {
		return 0, err
	}
	m := pagesRE.FindStringSubmatch(info)
	if m == nil {
		return 0, nil
	}
	n, _ := strconv.Atoi(m[1])
	return n, nil
}

// ocrPDF — extractors._ocr_pdf: рендер страниц в mkdtemp (pdftoppm требует СУЩЕСТВУЮЩИЙ каталог),
// OCR по одной, каталог удаляется.
func ocrPDF(ctx context.Context, path string, pageCount int, opt Options) ([]string, error) {
	tmp, err := os.MkdirTemp("", "crm-ocr-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	last := min(pageCount, opt.MaxOCRPages)
	if last < 1 {
		last = 1
	}
	if _, err := run(ctx, opt.Timeout, opt.PdftoppmBin, "-r", strconv.Itoa(opt.DPI), "-png",
		"-f", "1", "-l", strconv.Itoa(last), path, filepath.Join(tmp, "page")); err != nil {
		return nil, err
	}
	images, _ := filepath.Glob(filepath.Join(tmp, "page-*.png"))
	sort.Strings(images)
	pages := make([]string, 0, len(images))
	for _, img := range images {
		t, err := tesseract(ctx, img, opt)
		if err != nil {
			return nil, err
		}
		pages = append(pages, t)
	}
	return pages, nil
}

// ocrImage — extractors._ocr_image.
func ocrImage(ctx context.Context, path string, opt Options) ([]string, error) {
	t, err := tesseract(ctx, path, opt)
	if err != nil {
		return nil, err
	}
	return []string{t}, nil
}

// tesseract — extractors._tesseract: psm 4; если <10 симв. — psm 3 (повёрнутые/плотные чеки).
func tesseract(ctx context.Context, image string, opt Options) (string, error) {
	text, err := run(ctx, opt.Timeout, opt.TesseractBin, image, "-", "-l", opt.Langs, "--psm", "4")
	if err != nil {
		return "", err
	}
	if len(strings.TrimSpace(text)) < 10 {
		text, err = run(ctx, opt.Timeout, opt.TesseractBin, image, "-", "-l", opt.Langs, "--psm", "3")
		if err != nil {
			return "", err
		}
	}
	return text, nil
}
