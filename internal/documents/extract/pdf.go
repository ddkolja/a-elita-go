package extract

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// extractPDF — extractors.extract(), ветка PDF: pdfinfo → pdftotext постранично;
// страницы без текста OCR-ятся, остальные остаются текстовыми (engine "mixed").
// Текст = страницы через "\n\f\n" (как в Python).
func extractPDF(ctx context.Context, path string, opt Options) (Result, error) {
	res := Result{Engine: "text"}
	readable, cleanup, err := ensureReadablePDF(ctx, path, opt)
	if err != nil {
		return res, err
	}
	defer cleanup()
	path = readable

	count, err := pdfPageCount(ctx, path, opt)
	if err != nil {
		return res, err
	}
	res.PageCount = count
	if count == 0 {
		return res, nil
	}

	pages := make([]string, count)
	need := make([]bool, count)
	textPages, needPages := 0, 0
	for i := 1; i <= count; i++ {
		t, err := run(ctx, opt.Timeout, opt.PdftotextBin, "-layout",
			"-f", strconv.Itoa(i), "-l", strconv.Itoa(i), path, "-")
		if err != nil {
			t = ""
		}
		pages[i-1] = t
		if len(strings.TrimSpace(t)) >= opt.OCRMinChars {
			textPages++
		} else {
			need[i-1] = true
			needPages++
		}
	}
	if needPages == 0 {
		res.Pages = pages
		res.Text = strings.Join(pages, "\n\f\n")
		return res, nil
	}

	last := 0
	for i := count; i >= 1; i-- {
		if need[i-1] {
			last = i
			break
		}
	}
	dir, images, err := renderPages(ctx, path, last, opt)
	if err != nil {
		return res, err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	ocrDone := 0
	var confSum, confMin float64
	confPages := 0
	for i := 1; i <= last; i++ {
		if !need[i-1] || ocrDone >= opt.MaxOCRPages || images[i] == "" {
			continue
		}
		img, _ := preprocessPage(ctx, images[i], opt)
		t, mean, minConf, err := tesseractPage(ctx, img, opt)
		if err != nil {
			return res, err
		}
		pages[i-1] = t
		ocrDone++
		if mean > 0 {
			confSum += mean
			if confPages == 0 || minConf < confMin {
				confMin = minConf
			}
			confPages++
		}
	}
	if confPages > 0 {
		res.OCRConfidence = confSum / float64(confPages)
		res.OCRMinConfidence = confMin
	}
	switch {
	case textPages == 0:
		res.Engine = "tesseract"
	case textPages < count:
		res.Engine = "mixed"
	}
	res.Pages = pages
	res.Text = strings.Join(pages, "\n\f\n")
	return res, nil
}

// ensureReadablePDF — если pdfinfo не открывает файл (типично: PDF с пустым
// паролем от банка), один раз расшифровать qpdf во временный файл.
func ensureReadablePDF(ctx context.Context, path string, opt Options) (readable string, cleanup func(), err error) {
	noop := func() {}
	if _, err := pdfPageCount(ctx, path, opt); err == nil {
		return path, noop, nil
	}
	if opt.QpdfBin == "" {
		return path, noop, nil
	}
	if _, err := exec.LookPath(opt.QpdfBin); err != nil {
		return path, noop, nil
	}
	out := path + ".dec.pdf"
	if _, err := run(ctx, opt.Timeout, opt.QpdfBin, "--decrypt", "--password=",
		path, out); err != nil {
		return path, noop, nil
	}
	return out, func() { _ = os.Remove(out) }, nil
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

var pageFileRE = regexp.MustCompile(`page-(\d+)\.pgm$`)

// renderPages — рендер страниц 1..last в серый PGM (unpaper понимает только PNM).
// Возвращает каталог (удалять вызывающему) и карту номер страницы → путь.
func renderPages(ctx context.Context, path string, last int, opt Options) (dir string, pages map[int]string, err error) {
	dir, err = os.MkdirTemp("", "crm-ocr-")
	if err != nil {
		return "", nil, err
	}
	if _, err := run(ctx, opt.Timeout, opt.PdftoppmBin, "-gray", "-r", strconv.Itoa(opt.DPI),
		"-f", "1", "-l", strconv.Itoa(last), path, filepath.Join(dir, "page")); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	files, _ := filepath.Glob(filepath.Join(dir, "page-*.pgm"))
	out := make(map[int]string, len(files))
	for _, f := range files {
		m := pageFileRE.FindStringSubmatch(f)
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		out[n] = f
	}
	return dir, out, nil
}

// preprocessPage — unpaper (deskew/clean) поверх PGM; при любой проблеме
// возвращается исходный файл: препроцессинг не должен ломать распознавание.
func preprocessPage(ctx context.Context, in string, opt Options) (string, error) {
	if !opt.Preprocess || opt.UnpaperBin == "" {
		return in, nil
	}
	if _, err := exec.LookPath(opt.UnpaperBin); err != nil {
		return in, nil
	}
	out := strings.TrimSuffix(in, filepath.Ext(in)) + ".pp.pgm"
	if _, err := run(ctx, opt.Timeout, opt.UnpaperBin, "--layout", "none", in, out); err != nil {
		return in, nil
	}
	return out, nil
}
