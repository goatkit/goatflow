// Package main provides i18n testing utilities.
package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/goatkit/goatflow/internal/platform/i18n"
)

func main() {
	os.Exit(run(os.Args, os.Stdout, os.Stderr))
}

// run audits every supported language against the English base catalogue and
// prints per-language statistics plus sample translations. It always
// returns 0; the report is informational.
func run(args []string, stdout, stderr io.Writer) int {
	i18nInstance := i18n.GetInstance()

	// Get all supported languages
	languages := i18nInstance.GetSupportedLanguages()
	fmt.Fprintf(stdout, "Supported languages: %v\n\n", languages)

	// Get all keys from English (base language)
	baseKeys := i18nInstance.GetAllKeys("en")
	sort.Strings(baseKeys)

	fmt.Fprintf(stdout, "Total translation keys: %d\n", len(baseKeys))
	fmt.Fprintln(stdout, strings.Repeat("=", 80))

	// Check each language
	for _, lang := range languages {
		langKeys := i18nInstance.GetAllKeys(lang)
		stats := analyzeKeys(baseKeys, langKeys, func(key string) string {
			return i18nInstance.T(lang, key)
		})
		printLangStats(stdout, lang, stats, len(langKeys), len(baseKeys))
	}

	// Sample some translations to verify they work
	fmt.Fprintln(stdout, "\n"+strings.Repeat("=", 80))
	fmt.Fprintln(stdout, "Sample translations:")

	sampleKeys := []string{
		"app.name",
		"navigation.dashboard",
		"tickets.new_ticket",
		"common.all",
		"status.active",
	}

	for _, key := range sampleKeys {
		fmt.Fprintf(stdout, "\n%s:\n", key)
		for _, lang := range []string{"en", "de", "es", "fr"} {
			translation := i18nInstance.T(lang, key)
			status := "✓"
			if translation == key {
				status = "✗"
			}
			fmt.Fprintf(stdout, "  %s %s: %q\n", status, lang, translation)
		}
	}

	return 0
}

// langStats holds the per-language audit result.
type langStats struct {
	missing      []string
	untranslated []string
	extra        []string
}

// analyzeKeys compares a language's keys against the base keys. translate
// resolves a key to its current translation string for the language.
func analyzeKeys(baseKeys []string, langKeys []string, translate func(key string) string) langStats {
	langKeyMap := make(map[string]bool, len(langKeys))
	for _, key := range langKeys {
		langKeyMap[key] = true
	}

	var stats langStats
	for _, key := range baseKeys {
		if !langKeyMap[key] {
			stats.missing = append(stats.missing, key)
		} else if translate(key) == key {
			stats.untranslated = append(stats.untranslated, key)
		}
	}

	baseKeyMap := make(map[string]bool, len(baseKeys))
	for _, key := range baseKeys {
		baseKeyMap[key] = true
	}
	for _, key := range langKeys {
		if !baseKeyMap[key] {
			stats.extra = append(stats.extra, key)
		}
	}

	return stats
}

// printLangStats prints the audit report for one language.
func printLangStats(stdout io.Writer, lang string, stats langStats, langKeyCount, baseKeyCount int) {
	fmt.Fprintf(stdout, "\nChecking language: %s\n", lang)
	fmt.Fprintln(stdout, strings.Repeat("-", 40))

	// Print statistics
	coverage := float64(langKeyCount-len(stats.untranslated)) / float64(baseKeyCount) * 100
	fmt.Fprintf(stdout, "  Coverage: %.1f%% (%d/%d keys translated)\n",
		coverage, langKeyCount-len(stats.untranslated), baseKeyCount)

	printKeyList(stdout, "❌ Missing keys", stats.missing)
	printKeyList(stdout, "⚠️  Untranslated keys", stats.untranslated)
	printKeyList(stdout, "ℹ️  Extra keys not in base", stats.extra)

	if len(stats.missing) == 0 && len(stats.untranslated) == 0 && len(stats.extra) == 0 {
		fmt.Fprintln(stdout, "  ✅ All keys properly translated!")
	}
}

// printKeyList prints a capped list of keys under the given heading.
func printKeyList(stdout io.Writer, heading string, keys []string) {
	if len(keys) == 0 {
		return
	}
	fmt.Fprintf(stdout, "  %s (%d):\n", heading, len(keys))
	for i, key := range keys {
		if i < 5 {
			fmt.Fprintf(stdout, "     - %s\n", key)
		}
	}
	if len(keys) > 5 {
		fmt.Fprintf(stdout, "     ... and %d more\n", len(keys)-5)
	}
}
