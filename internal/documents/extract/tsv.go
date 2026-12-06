package extract

import (
	"context"
	"strconv"
	"strings"
)

// parseTSV — текст и уверенность из `tesseract ... tsv`.
// Уверенность Tesseract: 0..100 на слово; -1 у пустых служебных строк.
// mean — среднее по всем словам, min — худшее слово (по нему ловим «грязный» скан).
func parseTSV(out string) (text string, mean, minConf float64) {
	type line struct {
		words []string
	}
	var lines []line
	idx := map[[3]int]int{}
	var sum float64
	n := 0
	minSet := false

	for i, row := range strings.Split(out, "\n") {
		if i == 0 || strings.TrimSpace(row) == "" {
			continue
		}
		c := strings.Split(row, "\t")
		if len(c) < 12 {
			continue
		}
		word := strings.TrimSpace(c[11])
		if word == "" || strings.TrimSpace(c[10]) == "-1" {
			continue
		}
		conf, err := strconv.ParseFloat(strings.TrimSpace(c[10]), 64)
		if err != nil {
			continue
		}
		b, _ := strconv.Atoi(strings.TrimSpace(c[2]))
		p, _ := strconv.Atoi(strings.TrimSpace(c[3]))
		l, _ := strconv.Atoi(strings.TrimSpace(c[4]))
		key := [3]int{b, p, l}
		li, ok := idx[key]
		if !ok {
			li = len(lines)
			idx[key] = li
			lines = append(lines, line{})
		}
		lines[li].words = append(lines[li].words, word)
		sum += conf
		n++
		if !minSet || conf < minConf {
			minConf, minSet = conf, true
		}
	}
	if n == 0 {
		return "", 0, 0
	}
	var sb strings.Builder
	for _, l := range lines {
		sb.WriteString(strings.Join(l.words, " "))
		sb.WriteString("\n")
	}
	return strings.TrimRight(sb.String(), "\n"), sum / float64(n), minConf
}

// tesseractPage — OCR одной страницы: сначала TSV (нужна уверенность), при
// пустом результате — обычный текст psm 4 (плотные/повёрнутые чеки).
func tesseractPage(ctx context.Context, image string, opt Options) (text string, mean, minConf float64, err error) {
	out, err := run(ctx, opt.Timeout, opt.TesseractBin, image, "-", "-l", opt.Langs, "--psm", "3", "tsv")
	if err == nil {
		text, mean, minConf := parseTSV(out)
		if strings.TrimSpace(text) != "" {
			return text, mean, minConf, nil
		}
	}
	text, err = run(ctx, opt.Timeout, opt.TesseractBin, image, "-", "-l", opt.Langs, "--psm", "4")
	if err != nil {
		return "", 0, 0, err
	}
	if len(strings.TrimSpace(text)) < 10 {
		text, err = run(ctx, opt.Timeout, opt.TesseractBin, image, "-", "-l", opt.Langs, "--psm", "3")
		if err != nil {
			return "", 0, 0, err
		}
	}
	return text, 0, 0, nil
}
