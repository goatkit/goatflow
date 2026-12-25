package main

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

func TestAnalyzeKeys(t *testing.T) {
	base := []string{"a", "b", "c"}
	lang := []string{"a", "b", "d"}
	translate := func(key string) string {
		if key == "b" {
			return key // untranslated: value equals the key
		}
		return strings.ToUpper(key)
	}

	stats := analyzeKeys(base, lang, translate)
	if strings.Join(stats.missing, ",") != "c" {
		t.Errorf("missing = %v", stats.missing)
	}
	if strings.Join(stats.untranslated, ",") != "b" {
		t.Errorf("untranslated = %v", stats.untranslated)
	}
	if strings.Join(stats.extra, ",") != "d" {
		t.Errorf("extra = %v", stats.extra)
	}
}

func TestAnalyzeKeysComplete(t *testing.T) {
	base := []string{"a"}
	stats := analyzeKeys(base, []string{"a"}, func(string) string { return "A" })
	if len(stats.missing) != 0 || len(stats.untranslated) != 0 || len(stats.extra) != 0 {
		t.Errorf("expected clean stats, got %+v", stats)
	}
}

func TestAnalyzeKeysEmptyLang(t *testing.T) {
	stats := analyzeKeys([]string{"a", "b"}, nil, func(string) string { return "x" })
	if len(stats.missing) != 2 {
		t.Errorf("missing = %v", stats.missing)
	}
	if len(stats.untranslated) != 0 || len(stats.extra) != 0 {
		t.Errorf("unexpected stats: %+v", stats)
	}
}

func TestPrintKeyList(t *testing.T) {
	var buf bytes.Buffer
	printKeyList(&buf, "❌ Missing keys", []string{"one", "two", "three", "four", "five", "six", "seven"})
	out := buf.String()
	if !strings.Contains(out, "❌ Missing keys (7):") {
		t.Errorf("heading wrong: %q", out)
	}
	if !strings.Contains(out, "     - one") || !strings.Contains(out, "     - five") {
		t.Errorf("first five keys not listed: %q", out)
	}
	if strings.Contains(out, "     - six") {
		t.Error("sixth key should be suppressed")
	}
	if !strings.Contains(out, "... and 2 more") {
		t.Errorf("tail count wrong: %q", out)
	}

	buf.Reset()
	printKeyList(&buf, "h", nil)
	if buf.Len() != 0 {
		t.Errorf("empty list should print nothing: %q", buf.String())
	}
}

func TestRunReport(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"test_i18n"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, stderr.String())
	}
	out := stdout.String()

	if !strings.Contains(out, "Supported languages: [") {
		t.Error("supported languages line missing")
	}
	if !strings.Contains(out, "Total translation keys: ") {
		t.Error("total keys line missing")
	}
	if !strings.Contains(out, "Checking language: en") {
		t.Error("per-language report missing")
	}
	if !strings.Contains(out, "Sample translations:") {
		t.Error("sample section missing")
	}

	// Every sample key block prints exactly four language lines with a
	// ✓/✗ status and a quoted translation.
	sampleLines := regexp.MustCompile(`(?m)^  [✓✗] (en|de|es|fr): ".*"$`).FindAllString(out, -1)
	if len(sampleLines) != 20 {
		t.Errorf("expected 5 sample keys x 4 languages = 20 lines, got %d", len(sampleLines))
	}

	if stderr.Len() != 0 {
		t.Errorf("unexpected stderr: %s", stderr.String())
	}
}
