package main

import (
	"encoding/hex"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateRuneNeverSplitsRune(t *testing.T) {
	// 40 multi-byte runes: byte cut at 32 would split a rune.
	s := strings.Repeat("é", 40)
	got := truncateRune(s, 32)
	if !utf8.ValidString(got) {
		t.Fatalf("truncateRune split a rune: %q", got)
	}
	if n := len([]rune(got)); n != 32 {
		t.Fatalf("want 32 runes, got %d (%q)", n, got)
	}
	if got := truncateRune("abc", 32); got != "abc" {
		t.Fatalf("short string changed: %q", got)
	}
	if got := truncateRune("héllo", 2); got != "hé" {
		t.Fatalf("want hé, got %q", got)
	}
}

func TestUniqueRuleIDDedupesAndTruncates(t *testing.T) {
	seen := map[string]bool{}
	id1 := uniqueRuleID(strings.Repeat("é", 40), seen)
	id2 := uniqueRuleID(strings.Repeat("é", 40), seen)
	id3 := uniqueRuleID("plain", seen)
	if id1 == id2 {
		t.Fatalf("duplicate rule IDs: %q", id1)
	}
	for _, id := range []string{id1, id2, id3} {
		if n := len([]rune(id)); n > 32 {
			t.Fatalf("rule ID %q has %d runes, want <= 32", id, n)
		}
		if !utf8.ValidString(id) {
			t.Fatalf("rule ID %q is invalid UTF-8", id)
		}
	}
	if id3 != "plain" {
		t.Fatalf("unexpected id: %q", id3)
	}
	if got := uniqueRuleID("", seen); got == "" {
		t.Fatal("empty id should fall back to a non-empty id")
	}
}

func TestGenerateSaltTokenIs32RandomBytesHex(t *testing.T) {
	tok := generateSaltToken("calendar:1")
	raw, err := hex.DecodeString(tok)
	if err != nil {
		t.Fatalf("token is not hex: %v", err)
	}
	if len(raw) != 32 {
		t.Fatalf("token decodes to %d bytes, want 32", len(raw))
	}
	if generateSaltToken("calendar:1") == tok {
		t.Fatal("two tokens for the same prefix are identical")
	}
}

func TestICSEscapeLoneCR(t *testing.T) {
	if got := icsEscape("a\rb"); got != `a\nb` {
		t.Fatalf("lone CR: got %q, want %q", got, `a\nb`)
	}
	if got := icsEscape("a\r\nb\nc"); got != `a\nb\nc` {
		t.Fatalf("mixed breaks: got %q", got)
	}
	if got := icsEscape(`x;y,z\w`); got != `x\;y\,z\\w` {
		t.Fatalf("separators: got %q", got)
	}
}

func TestFoldICSLineRuneBoundaries(t *testing.T) {
	// Long line dense with 2-byte runes: every physical line must be
	// <= 75 octets, valid UTF-8, and unfold back to the original.
	line := "SUMMARY:" + strings.Repeat("é", 100)
	folded := foldICSLine(line)
	physical := strings.Split(folded, "\r\n")
	for i, p := range physical {
		if len(p) > 75 {
			t.Fatalf("physical line %d is %d octets: %q", i, len(p), p)
		}
		if !utf8.ValidString(p) {
			t.Fatalf("physical line %d is invalid UTF-8: %q", i, p)
		}
		if i > 0 && !strings.HasPrefix(p, " ") {
			t.Fatalf("continuation line %d missing leading space: %q", i, p)
		}
	}
	unfolded := strings.ReplaceAll(folded, "\r\n ", "")
	if unfolded != line {
		t.Fatalf("unfolded %q, want %q", unfolded, line)
	}
	if got := foldICSLine("SHORT:1"); got != "SHORT:1" {
		t.Fatalf("short line changed: %q", got)
	}
	// Mixed ASCII / 4-byte emoji: cut must not land inside an emoji.
	line = "SUMMARY:" + strings.Repeat("🚀", 30)
	folded = foldICSLine(line)
	for _, p := range strings.Split(folded, "\r\n") {
		if len(p) > 75 || !utf8.ValidString(p) {
			t.Fatalf("bad physical line %q", p)
		}
	}
	if strings.ReplaceAll(folded, "\r\n ", "") != line {
		t.Fatal("emoji line did not round-trip")
	}
}
