package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestDecodeOTRSBase64(t *testing.T) {
	// OTRS writes MIME::Base64: 76-character lines.
	payload := make([]byte, 200)
	for i := range payload {
		payload[i] = byte(i)
	}
	encoded := base64.StdEncoding.EncodeToString(payload)
	var wrapped bytes.Buffer
	for i := 0; i < len(encoded); i += 76 {
		end := i + 76
		if end > len(encoded) {
			end = len(encoded)
		}
		wrapped.WriteString(encoded[i:end])
		wrapped.WriteString("\r\n")
	}
	got, err := decodeOTRSBase64(wrapped.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Error("wrapped base64 did not round-trip")
	}
	// Spaces and tabs between lines are ignored too.
	spaced := []byte(strings.ReplaceAll(strings.ReplaceAll(encoded, "", " "), "", "\t"))
	if _, err := decodeOTRSBase64(spaced); err != nil {
		t.Errorf("space-separated base64: %v", err)
	}
	if _, err := decodeOTRSBase64([]byte("not base64!!")); err == nil {
		t.Error("invalid base64: no error")
	}
}

func TestPreImportName(t *testing.T) {
	if got := preImportName("Agent", "42"); got != "Agent (pre-import 42)" {
		t.Errorf("preImportName = %q", got)
	}
	long := strings.Repeat("x", 300)
	got := preImportName(long, "42")
	if runes := []rune(got); len(runes) != 200 {
		t.Errorf("preImportName length = %d runes, want 200", len(runes))
	}
	if !strings.HasSuffix(got, " (pre-import 42)") {
		t.Errorf("suffix lost: %q", got[len(got)-30:])
	}
}

func TestRowMapperMapsSourceOntoTargetColumns(t *testing.T) {
	im := &importer{
		schema: targetSchema{"t": {
			columns: []string{"id", "name", "blob", "b64"},
			binary:  map[string]bool{"blob": true},
		}},
		tables: map[string]*sourceTable{
			"t": {base64: map[string]bool{"b64": true}},
		},
	}
	m := im.mapper("t")
	encoded := base64.StdEncoding.EncodeToString([]byte("hi"))
	cols, args, err := m.row(
		[]string{"id", "name", "blob", "b64", "extra"},
		[]dumpValue{
			{data: []byte("1")},
			{data: []byte("n")},
			{data: []byte{0xff, 0x00}},
			{data: []byte(encoded)},
			{data: []byte("ignored")},
		})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cols, ",") != "id,name,blob,b64" {
		t.Errorf("columns = %v", cols)
	}
	if len(args) != 4 {
		t.Fatalf("args = %v", args)
	}
	if args[0] != "1" || args[1] != "n" {
		t.Errorf("plain columns = %v", args[:2])
	}
	blob, ok := args[2].([]byte)
	if !ok || !bytes.Equal(blob, []byte{0xff, 0x00}) {
		t.Errorf("binary column = %v", args[2])
	}
	decoded, ok := args[3].([]byte)
	if !ok || string(decoded) != "hi" {
		t.Errorf("base64 column = %v", args[3])
	}

	// NULL passes through as nil.
	_, args, err = m.row([]string{"id"}, []dumpValue{{null: true}})
	if err != nil || args[0] != nil {
		t.Errorf("null = %v, %v", args, err)
	}

	// A changed source column list is recomputed.
	cols, _, err = m.row([]string{"name", "id"}, []dumpValue{{data: []byte("n")}, {data: []byte("1")}})
	if err != nil || strings.Join(cols, ",") != "id,name" {
		t.Errorf("recomputed columns = %v, %v", cols, err)
	}

	// A base64 column that is not base64 fails the row.
	_, _, err = m.row([]string{"b64"}, []dumpValue{{data: []byte("!!!")}})
	if err == nil || !strings.Contains(err.Error(), "not base64") {
		t.Errorf("invalid base64 column: %v", err)
	}
}

// fakeAnalyzeSource is an in-memory source for analyzeSource.
type fakeAnalyzeSource struct {
	name    string
	tabs    map[string]*sourceTable
	counts  map[string]int
	closeFn func() error
}

func (f *fakeAnalyzeSource) tables() map[string]*sourceTable { return f.tabs }
func (f *fakeAnalyzeSource) count(table string) (int, error) {
	n, ok := f.counts[table]
	if !ok {
		return 0, fmt.Errorf("no such table %s", table)
	}
	return n, nil
}
func (f *fakeAnalyzeSource) rows(string, func([]string, []dumpValue) error) error { return nil }
func (f *fakeAnalyzeSource) describe() string                                     { return f.name }
func (f *fakeAnalyzeSource) Close() error {
	if f.closeFn != nil {
		return f.closeFn()
	}
	return nil
}

func TestAnalyzeSourceListsTablesAndActions(t *testing.T) {
	src := &fakeAnalyzeSource{
		name:   "fake database otrs",
		tabs:   map[string]*sourceTable{"users": {}, "add_on_tbl": {}, "ticket": {}},
		counts: map[string]int{"users": 2, "add_on_tbl": 0, "ticket": 5},
	}
	out := captureStdout(t, func() {
		if err := analyzeSource(src); err != nil {
			t.Errorf("analyzeSource: %v", err)
		}
	})
	for _, want := range []string{
		"fake database otrs",
		"users", "2", "merge",
		"add_on_tbl", "unknown", "GoatFlow has no such table",
		"ticket", "5", "import",
		"3 tables, 7 rows",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("analyze output missing %q:\n%s", want, out)
		}
	}
	// Sorted by table name, whatever order the source lists them in.
	if strings.Index(out, "add_on_tbl") > strings.Index(out, "ticket") ||
		strings.Index(out, "ticket") > strings.Index(out, "users") {
		t.Errorf("tables not sorted:\n%s", out)
	}
}

func TestAnalyzeSourcePropagatesCountError(t *testing.T) {
	src := &fakeAnalyzeSource{name: "fake", tabs: map[string]*sourceTable{"users": {}}, counts: nil}
	err := analyzeSource(src)
	if err == nil || !strings.Contains(err.Error(), "count users") {
		t.Errorf("analyzeSource = %v, want the count error", err)
	}
}

func TestOpenSource(t *testing.T) {
	if _, err := openSource("postgres://u:p@h/db", "dump.sql"); err == nil ||
		!strings.Contains(err.Error(), "use either -source or -sql") {
		t.Errorf("both sources: %v", err)
	}
	if _, err := openSource("", ""); err == nil || !strings.Contains(err.Error(), "an OTRS source is required") {
		t.Errorf("no source: %v", err)
	}

	path := writeDumpFile(t, "CREATE TABLE `t` (\n`id` int\n);\nINSERT INTO `t` VALUES (1);\n")
	src, err := openSource("", path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dump, ok := src.(*mysqlDump)
	if !ok {
		t.Fatalf("source type = %T", src)
	}
	if !strings.Contains(dump.describe(), path) {
		t.Errorf("describe = %q", dump.describe())
	}
	if _, ok := dump.tables()["t"]; !ok {
		t.Errorf("tables = %v", dump.tables())
	}
}

func TestOpenDBDriverSelection(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "postgres")
	db, err := openDB("postgres://u:p@127.0.0.1:1/db")
	if err != nil {
		t.Fatalf("postgres URL on a postgres driver: %v", err)
	}
	_ = db.Close()

	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, err = openDB("user:pw@tcp(127.0.0.1:1)/db")
	if err != nil {
		t.Fatalf("MySQL DSN on a mysql driver: %v", err)
	}
	_ = db.Close()

	if _, err := openDB("postgres://u:p@127.0.0.1:1/db"); err == nil ||
		!strings.Contains(err.Error(), "database URL is for postgres but DB_DRIVER selects mysql") {
		t.Errorf("postgres URL on a mysql driver: %v", err)
	}
}

// captureStdout runs fn with os.Stdout redirected to a pipe and returns what
// it printed.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r)
		done <- buf.String()
	}()
	fn()
	_ = w.Close()
	os.Stdout = old
	return <-done
}
