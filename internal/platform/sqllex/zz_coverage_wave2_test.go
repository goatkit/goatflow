package sqllex

import (
	"strings"
	"testing"
)

func kinds(toks []Token) string {
	var b strings.Builder
	for _, t := range toks {
		b.WriteByte(t.Kind)
		b.WriteString(":")
		b.WriteString(t.Text)
		if t.Name != "" {
			b.WriteString("(")
			b.WriteString(t.Name)
			b.WriteString(")")
		}
		b.WriteString(" ")
	}
	return strings.TrimSpace(b.String())
}

func TestWave2TokenizeWordsAndPunctuation(t *testing.T) {
	toks := Tokenize("select * from otrs.users where id = 42 and name like 'x%'")
	want := "w:SELECT(select) p:* w:FROM(from) w:OTRS.USERS(otrs.users) w:WHERE(where) w:ID(id) p:= w:42(42) w:AND(and) w:NAME(name) w:LIKE(like) s:"
	if got := kinds(toks); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestWave2TokenizeQualifiedAndQuotedNames(t *testing.T) {
	toks := Tokenize("SELECT `my col`, \"Other\".`t` FROM `schema`.`table`")
	if len(toks) != 6 {
		t.Fatalf("len=%d toks=%v", len(toks), toks)
	}
	if toks[1].Kind != 'q' || toks[1].Name != "my col" {
		t.Fatalf("backtick ident = %+v", toks[1])
	}
	if toks[3].Kind != 'q' || toks[3].Name != "other.t" {
		t.Fatalf("double-quoted qualified = %+v", toks[3])
	}
	if toks[5].Kind != 'q' || toks[5].Name != "schema.table" {
		t.Fatalf("backtick qualified = %+v", toks[5])
	}
	// Quoted tokens carry no upper-cased Text; word tokens do.
	if toks[1].Text != "" || toks[0].Text != "SELECT" {
		t.Fatalf("Text semantics wrong: %+v %+v", toks[0], toks[1])
	}
}

func TestWave2TokenizeUnterminatedQuotedIdent(t *testing.T) {
	toks := Tokenize("select `abc")
	if len(toks) != 2 || toks[1].Kind != 'q' || toks[1].Name != "abc" || toks[1].End != len("select `abc") {
		t.Fatalf("unterminated quoted: %v", toks)
	}
}

func TestWave2TokenizeStringLiterals(t *testing.T) {
	for _, in := range []string{
		"select 'it''s'",       // doubled quote escape
		`select 'a\'b'`,        // backslash escape
		"select 'unterminated", // runs to EOF
		"select ''",            // empty string
	} {
		toks := Tokenize(in)
		if len(toks) != 2 || toks[1].Kind != 's' {
			t.Fatalf("%q -> %v", in, toks)
		}
		if toks[1].Start != strings.Index(in, "'") || toks[1].End > len(in) {
			t.Fatalf("%q offsets wrong: %+v", in, toks[1])
		}
	}
	// Doubled quote keeps the literal open: following word must be a new token.
	toks := Tokenize("select 'a''b' from t")
	if len(toks) != 4 || toks[2].Text != "FROM" {
		t.Fatalf("doubled-quote handling: %v", toks)
	}
	// A quote inside a string must not start a comment scan.
	toks = Tokenize("select '--not a comment' -- real comment\n, x")
	if len(toks) != 4 || toks[1].Kind != 's' || toks[3].Text != "X" {
		t.Fatalf("string/comment interplay: %v", toks)
	}
}

func TestWave2TokenizeCommentsDropped(t *testing.T) {
	toks := Tokenize("-- line comment\nselect 1 # hash comment\n/* block */ from t /* unterminated")
	if len(toks) != 4 || toks[0].Text != "SELECT" || toks[3].Text != "T" {
		t.Fatalf("comments: %v", toks)
	}
	// Block comment containing a quote does not open a string.
	toks = Tokenize("/* ' */ select x")
	if len(toks) != 2 || toks[0].Text != "SELECT" {
		t.Fatalf("block comment quote: %v", toks)
	}
	// Lone '-' is punctuation, '--' needs the second dash.
	toks = Tokenize("select a-b")
	if len(toks) != 4 || toks[2].Text != "-" {
		t.Fatalf("lone dash: %v", toks)
	}
	// '#' comment runs to newline only.
	toks = Tokenize("select 1 # c\nfrom t")
	if len(toks) != 4 {
		t.Fatalf("hash comment newline: %v", toks)
	}
}

func TestWave2TokenizeEmptyAndWhitespace(t *testing.T) {
	if got := Tokenize(""); len(got) != 0 {
		t.Fatalf("empty: %v", got)
	}
	if got := Tokenize(" \t\r\n\f\v"); len(got) != 0 {
		t.Fatalf("whitespace: %v", got)
	}
}

func TestWave2TokenizeDottedStarAndOffsets(t *testing.T) {
	in := "select t.* from t"
	toks := Tokenize(in)
	// 't' word, '.' punct, '*' punct — star is not joined into the name.
	if len(toks) != 6 || toks[2].Text != "." || toks[3].Text != "*" {
		t.Fatalf("t.* : %v", toks)
	}
	for _, tk := range toks {
		if in[tk.Start:tk.End] == "" {
			t.Fatalf("empty span %+v", tk)
		}
	}
	if toks[0].Start != 0 || toks[0].End != 6 {
		t.Fatalf("SELECT span %+v", toks[0])
	}
}

func TestWave2TokenizeWordBytes(t *testing.T) {
	toks := Tokenize("select _x $y9 123abc café")
	if len(toks) != 5 {
		t.Fatalf("word bytes: %v", toks)
	}
	for _, want := range []string{"_X", "$Y9", "123ABC", "CAFÉ"} {
		ok := false
		for _, tk := range toks {
			if tk.Text == want {
				ok = true
			}
		}
		if !ok {
			t.Fatalf("missing %q in %v", want, toks)
		}
	}
}

func TestWave2IsIdentAndAliasStop(t *testing.T) {
	if !(Token{Kind: 'w'}).IsIdent() || !(Token{Kind: 'q'}).IsIdent() {
		t.Fatal("w/q must be idents")
	}
	if (Token{Kind: 's'}).IsIdent() || (Token{Kind: 'p'}).IsIdent() {
		t.Fatal("s/p must not be idents")
	}
	for _, w := range []string{"WHERE", "LEFT", "JOIN", "GROUP", "LIMIT", "UNION", "RETURNING", "INTO", "DROP", "ALTER"} {
		if !AliasStop[w] {
			t.Fatalf("%s missing from AliasStop", w)
		}
	}
	if AliasStop["FROM"] || AliasStop["users"] {
		t.Fatal("AliasStop must not contain FROM or arbitrary names")
	}
}

func TestWave2TokenizeDDLDetectionShape(t *testing.T) {
	// Callers detect DDL from the first word token; pin that shape.
	toks := Tokenize("CREATE TABLE `x` (id INT);")
	if len(toks) == 0 || toks[0].Kind != 'w' || toks[0].Text != "CREATE" || toks[1].Text != "TABLE" {
		t.Fatalf("DDL first words: %v", toks)
	}
	toks = Tokenize("  -- hi\n drop table t")
	if toks[0].Text != "DROP" {
		t.Fatalf("leading comment DDL: %v", toks)
	}
}
