// e3-document exposes Polypod's bounded local extraction to official account CLIs.
// Docker builds this command inside the pinned, E3-patched Polypod module.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/costa/polypod/internal/document"
)

type response struct {
	Text            string `json:"text"`
	Format          string `json:"format"`
	TotalChars      int    `json:"totalChars"`
	Start           int    `json:"start"`
	End             int    `json:"end"`
	NextStart       *int   `json:"nextStart,omitempty"`
	Pages           int    `json:"pages"`
	PageStart       int    `json:"pageStart"`
	PageCount       int    `json:"pageCount"`
	NextPage        *int   `json:"nextPage,omitempty"`
	UsedOCR         bool   `json:"usedOCR"`
	OCRTruncated    bool   `json:"ocrTruncated"`
	Partial         bool   `json:"partial"`
	CoverageLimited bool   `json:"coverageLimited"`
}

func run(ctx context.Context, args []string, out, diagnostics io.Writer) error {
	flags := flag.NewFlagSet("e3-document", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	start := flags.Int("start", 0, "Primeiro caractere Unicode (zero-based)")
	maxChars := flags.Int("max-chars", 50000, "Caracteres por resposta, entre 1 e 100000")
	pageStart := flags.Int("page-start", 0, "Primeira página de PDF (1-based)")
	pageEnd := flags.Int("page-end", 0, "Última página de PDF")
	ocr := flags.Bool("ocr", false, "Forçar OCR em PDF")
	language := flags.String("language", os.Getenv("POLYPOD_OCR_LANG"), "Idioma Tesseract")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return fmt.Errorf("informe um arquivo local após as opções")
	}
	if *start < 0 || *maxChars < 1 || *maxChars > 100000 {
		return fmt.Errorf("start deve ser não negativo e max-chars deve estar entre 1 e 100000")
	}
	if *pageStart < 0 || *pageEnd < 0 || (*pageEnd > 0 && (*pageStart == 0 || *pageEnd < *pageStart)) {
		return fmt.Errorf("intervalo de páginas inválido; page-end exige page-start")
	}
	if (*pageStart > 0 || *pageEnd > 0) && !strings.EqualFold(filepath.Ext(flags.Arg(0)), ".pdf") {
		return fmt.Errorf("page-start/page-end são exclusivos de PDF")
	}
	result, err := document.Extract(ctx, flags.Arg(0), document.Options{
		OCR: *ocr, StartPage: *pageStart, EndPage: *pageEnd, OCRLanguage: *language,
	})
	if err != nil {
		return err
	}
	part, err := paginate(result, *start, *maxChars)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(part)
}

func paginate(result document.Result, start, maxChars int) (response, error) {
	runes := []rune(result.Text)
	if start > len(runes) {
		return response{}, fmt.Errorf("start=%d excede os %d caracteres extraídos", start, len(runes))
	}
	end := start + min(maxChars, len(runes)-start)
	part := response{Text: string(runes[start:end]), Format: result.Format,
		TotalChars: len(runes), Start: start, End: end,
		Pages: result.Pages, PageStart: result.PageStart, PageCount: result.PageLimit,
		UsedOCR: result.UsedOCR, OCRTruncated: result.OCRTruncated,
		// OOXML output is a bounded structural reading; diagrams, embedded objects
		// and rows/slides beyond worker limits need separate inspection.
		CoverageLimited: result.Format == ".xlsx" || result.Format == ".docx" || result.Format == ".pptx",
		Partial:         end < len(runes) || result.TruncatedPDF || result.OCRTruncated}
	if end < len(runes) {
		part.NextStart = &end
	} else if result.TruncatedPDF {
		next := result.PageStart + result.PageLimit
		part.NextPage = &next
	}
	return part, nil
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "Extração não concluída:", err)
		os.Exit(1)
	}
}
