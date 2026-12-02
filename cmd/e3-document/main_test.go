package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/costa/polypod/internal/document"
)

func TestLocalExtractionAndUnicodeContinuation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "documento.md")
	if err := os.WriteFile(path, []byte("ação ⚖ fim"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		start, limit int
		want         string
		partial      bool
	}{
		{0, 4, "ação", true}, {4, 100, " ⚖ fim", false}, {10, 1, "", false},
	} {
		var out, diagnostics bytes.Buffer
		args := []string{"--start", strconv.Itoa(test.start), "--max-chars", strconv.Itoa(test.limit), "--", path}
		if err := run(context.Background(), args, &out, &diagnostics); err != nil {
			t.Fatal(err)
		}
		var got response
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Text != test.want || got.Partial != test.partial || got.TotalChars != 10 ||
			(got.NextStart != nil) != test.partial {
			t.Fatalf("unexpected extraction: %+v", got)
		}
	}
}

func TestContinuationPreservesIncompletePages(t *testing.T) {
	result := document.Result{Text: "trecho", Format: ".pdf", Pages: 150,
		PageStart: 1, PageLimit: 100, TruncatedPDF: true}
	part, err := paginate(result, 0, 2)
	if err != nil || !part.Partial || part.NextStart == nil || *part.NextStart != 2 || part.NextPage != nil {
		t.Fatalf("expected text continuation first: %+v, %v", part, err)
	}
	part, err = paginate(result, 2, 100)
	if err != nil || !part.Partial || part.NextStart != nil || part.NextPage == nil || *part.NextPage != 101 {
		t.Fatalf("expected page continuation after text: %+v, %v", part, err)
	}
	result.TruncatedPDF, result.OCRTruncated = false, true
	part, err = paginate(result, 0, 100)
	if err != nil || !part.Partial || !part.OCRTruncated {
		t.Fatalf("omitted OCR must remain explicit: %+v, %v", part, err)
	}
}

func TestInvalidInputAndCancellationProduceNoText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fonte.txt")
	if err := os.WriteFile(path, []byte("fonte sintética"), 0600); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, test := range []struct {
		name string
		ctx  context.Context
		args []string
	}{
		{"missing", context.Background(), nil},
		{"negative", context.Background(), []string{"--start", "-1", path}},
		{"zero-limit", context.Background(), []string{"--max-chars", "0", path}},
		{"large-limit", context.Background(), []string{"--max-chars", "100001", path}},
		{"offset", context.Background(), []string{"--start", "100", path}},
		{"pages-on-text", context.Background(), []string{"--page-start", "1", path}},
		{"end-without-start", context.Background(), []string{"--page-end", "2", "a.pdf"}},
		{"reversed-pages", context.Background(), []string{"--page-start", "3", "--page-end", "2", "a.pdf"}},
		{"canceled", canceled, []string{path}},
		{"missing-file", context.Background(), []string{path + ".missing"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var out, diagnostics bytes.Buffer
			if err := run(test.ctx, test.args, &out, &diagnostics); err == nil || out.Len() != 0 {
				t.Fatalf("expected failure without extracted text: err=%v output=%s", err, out.String())
			}
		})
	}
	if err := os.WriteFile(path, []byte("binary\x00payload"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(context.Background(), []string{path}, &out, &out); err == nil || strings.Contains(out.String(), "payload") {
		t.Fatal("binary input must be rejected")
	}
}

func TestOfficeCoverageRemainsExplicit(t *testing.T) {
	for _, format := range []string{".xlsx", ".docx", ".pptx"} {
		part, err := paginate(document.Result{Text: "estrutura limitada", Format: format}, 0, 100)
		if err != nil || !part.CoverageLimited {
			t.Fatalf("Office coverage must remain limited: %+v, %v", part, err)
		}
	}
}
