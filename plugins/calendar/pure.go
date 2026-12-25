package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"
)

// generateSaltToken returns 32 bytes of crypto/rand randomness as hex.
// The prefix only labels the call site; it is not part of the entropy.
// (Previously a SHA-256 of prefix|timestamp|counter, which leaked the
// generation order and was predictable from the timestamp.)
func generateSaltToken(_ string) string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failure is not recoverable for a security token;
		// panic rather than fall back to a predictable seed.
		panic(fmt.Sprintf("calendar: crypto/rand: %v", err))
	}
	return hex.EncodeToString(b[:])
}

// icsEscape escapes a TEXT value per RFC 5545 §3.3.11: backslash first,
// then line breaks (CRLF, lone CR and lone LF all become \n), then ; and ,.
func icsEscape(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\r\n", "\\n")
	s = strings.ReplaceAll(s, "\r", "\\n")
	s = strings.ReplaceAll(s, "\n", "\\n")
	s = strings.ReplaceAll(s, ";", "\\;")
	s = strings.ReplaceAll(s, ",", "\\,")
	return s
}

// truncateRune truncates s to at most maxRunes runes, never splitting a
// multi-byte UTF-8 rune (unlike a byte-slice cut).
func truncateRune(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i]
		}
		n++
	}
	return s
}

// uniqueRuleID returns a rune-safe, deduplicated rule ID of at most 32
// runes. On collision with a previously seen ID it appends a numeric
// suffix, shortening the base rune-wise so the result still fits.
func uniqueRuleID(id string, seen map[string]bool) string {
	base := truncateRune(id, 32)
	if base == "" {
		base = "rule"
	}
	if !seen[base] {
		seen[base] = true
		return base
	}
	for n := 2; ; n++ {
		suffix := fmt.Sprintf("-%d", n)
		cand := truncateRune(base, 32-len([]rune(suffix))) + suffix
		if !seen[cand] {
			seen[cand] = true
			return cand
		}
	}
}

// foldICSLine folds one logical iCal line into physical lines of at most
// 75 octets (RFC 5545 §3.1), breaking only on rune boundaries so no
// multi-byte UTF-8 sequence is split. Continuation lines are prefixed
// with a single space, which counts toward the 75-octet limit.
func foldICSLine(line string) string {
	if len(line) <= 75 {
		return line
	}
	var b strings.Builder
	rest := line
	first := true
	for len(rest) > 0 {
		limit := 75
		if !first {
			limit = 74 // leading continuation space counts
		}
		if len(rest) <= limit {
			if !first {
				b.WriteString(" ")
			}
			b.WriteString(rest)
			break
		}
		cut := limit
		for cut > 0 && !utf8.RuneStart(rest[cut]) {
			cut--
		}
		if cut == 0 {
			// A single rune wider than the limit: emit it whole.
			_, size := utf8.DecodeRuneInString(rest)
			cut = size
		}
		if !first {
			b.WriteString(" ")
		}
		b.WriteString(rest[:cut])
		b.WriteString("\r\n")
		rest = rest[cut:]
		first = false
	}
	return b.String()
}
