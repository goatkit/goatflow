package main

import (
	"bytes"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHasInjectionVerb(t *testing.T) {
	cases := []struct {
		format string
		want   bool
	}{
		{"SELECT * FROM t WHERE id = '%s'", true},
		{"SELECT %v", true},
		{"SELECT %[2]v", true},
		{"SELECT %-20s", true},
		{"SELECT %+v", true},
		{"100%% sure %s", true},
		{"SELECT %d", false},
		{"SELECT %.2f", false},
		{"SELECT %t", false},
		{"no verbs here", false},
		{"%%", false},
		{"trailing %", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := hasInjectionVerb(tc.format); got != tc.want {
			t.Errorf("hasInjectionVerb(%q) = %v, want %v", tc.format, got, tc.want)
		}
	}
}

func TestParseModulePath(t *testing.T) {
	got, err := parseModulePath([]byte("go 1.25\n\nmodule github.com/goatkit/goatflow\n"))
	if err != nil || got != "github.com/goatkit/goatflow" {
		t.Fatalf("parseModulePath = %q, %v", got, err)
	}
	if _, err := parseModulePath([]byte("go 1.25\n")); err == nil || err.Error() != "module directive not found" {
		t.Errorf("missing module directive: %v", err)
	}
}

func TestModuleRootFindsGoModFromSubdirectory(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.test/mod\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o750); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	gotRoot, gotModule, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	wantRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if gotRoot != wantRoot || gotModule != "example.test/mod" {
		t.Errorf("moduleRoot() = %q, %q; want %q, example.test/mod", gotRoot, gotModule, wantRoot)
	}
}

func TestModuleRootErrors(t *testing.T) {
	// A go.mod without a module directive is a parse error.
	noModule := t.TempDir()
	if err := os.WriteFile(filepath.Join(noModule, "go.mod"), []byte("go 1.25\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(noModule)
	if _, _, err := moduleRoot(); err == nil || !strings.Contains(err.Error(), "module directive not found") {
		t.Errorf("moduleRoot with a directive-less go.mod = %v", err)
	}

	// From the filesystem root there is no go.mod anywhere above.
	t.Chdir(string(filepath.Separator))
	if _, _, err := moduleRoot(); err == nil || !strings.Contains(err.Error(), "go.mod not found") {
		t.Errorf("moduleRoot from / = %v", err)
	}
}

func TestDirectoryHasGoFile(t *testing.T) {
	dir := t.TempDir()
	if has, err := directoryHasGoFile(dir); err != nil || has {
		t.Errorf("empty directory: %v, %v", has, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "readme.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if has, _ := directoryHasGoFile(dir); has {
		t.Error("directory without .go files reported as a package")
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if has, _ := directoryHasGoFile(dir); !has {
		t.Error("directory with a .go file not reported as a package")
	}
	if _, err := directoryHasGoFile(filepath.Join(dir, "missing")); err == nil {
		t.Error("missing directory: no error")
	}
}

func TestDiscoverProductPackagesAndScanDirectImports(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.test/mod\n")
	write("internal/models/models.go", "package models\n")
	write("internal/repository/repo.go", "package repository\n")
	write("internal/nogo/readme.txt", "no go files here\n")
	write("internal/platform/.hidden/h.go", "package hidden\n")
	write("internal/platform/boundary/x.go", `package boundary

import (
	"example.test/mod/internal/models"
	_ "example.test/mod/internal/repository"
	_ "example.test/mod/internal/platform/database"
	"fmt"
)

var _ = fmt.Sprint
`)

	packages, err := discoverProductPackages(root, "example.test/mod")
	if err != nil {
		t.Fatal(err)
	}
	if len(packages) != 2 || packages["example.test/mod/internal/models"] != "internal/models" ||
		packages["example.test/mod/internal/repository"] != "internal/repository" {
		t.Errorf("product packages = %v", packages)
	}

	violations, err := scanDirectImports(root, "example.test/mod")
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 2 {
		t.Fatalf("direct violations = %v, want the models and repository imports", violations)
	}
	for _, v := range violations {
		if v.Kind != "direct" || v.File != "internal/platform/boundary/x.go" {
			t.Errorf("violation = %+v", v)
		}
	}

	// An allowlisted import is honoured, exact match and subpackages alike.
	old := allowedProductImports
	allowedProductImports = []allowRule{{Import: "example.test/mod/internal/repository", Reason: "test"}}
	t.Cleanup(func() { allowedProductImports = old })
	violations, err = scanDirectImports(root, "example.test/mod")
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 1 || violations[0].Import != "example.test/mod/internal/models" {
		t.Errorf("after allowlisting repository: %v", violations)
	}
}

func TestScanTransitiveImportsOnRepoIsClean(t *testing.T) {
	root, modulePath, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	violations, err := scanTransitiveImports(root, modulePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 0 {
		t.Errorf("platform dependency closure includes product packages: %v", violations)
	}
}

func TestScanSQLSprintfFixtures(t *testing.T) {
	root := t.TempDir()
	content := strings.Join([]string{
		"package fixtures",                       // 1
		"",                                       // 2
		`import "fmt"`,                           // 3
		"",                                       // 4
		"func unsafeSprintf(id string) string {", // 5
		"\treturn fmt.Sprintf(\"SELECT * FROM t WHERE id = '%s'\", id)", // 6 flagged
		"}",                                    // 7
		"",                                     // 8
		"func safeIntSprintf(id int) string {", // 9
		"\treturn fmt.Sprintf(\"SELECT * FROM t WHERE id = %d\", id)", // 10 safe verb
		"}",                                 // 11
		"",                                  // 12
		"func suppressedSprintf() string {", // 13
		"\treturn fmt.Sprintf(\"SELECT 1\", \"x\") //nolint:gk-sql-sprintf", // 14 suppressed
		"}",                                      // 15
		"",                                       // 16
		"func suppressedAboveSprintf() string {", // 17
		"\t//nolint:gk-sql-sprintf",              // 18 suppressed
		"\treturn fmt.Sprintf(\"SELECT * FROM t WHERE name = '%s'\", n)", // 19 suppressed
		"}",                             // 20
		"",                              // 21
		"func notSQLSprintf() string {", // 22
		"\treturn fmt.Sprintf(\"hello %s\", \"world\")", // 23 not SQL
		"}", // 24
	}, "\n") + "\n"
	if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "a.go"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	// Test files build throwaway SQL constantly and are never reported.
	if err := os.WriteFile(filepath.Join(root, "pkg", "a_test.go"),
		[]byte("package fixtures\n\nimport \"fmt\"\n\nvar _ = fmt.Sprintf(\"SELECT * FROM t WHERE id = '%s'\", \"x\")\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	violations, err := scanSQLSprintf(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 1 {
		t.Fatalf("scanSQLSprintf = %v, want exactly the line-6 violation", violations)
	}
	v := violations[0]
	if v.Kind != "sql-sprintf" || v.File != "pkg/a.go" || v.Line != 6 {
		t.Errorf("violation = %+v", v)
	}
	if !strings.HasPrefix(v.Detail, "SELECT * FROM t") {
		t.Errorf("detail = %q", v.Detail)
	}
}

func TestNolintLineSet(t *testing.T) {
	content := "package p\n\n// nolint:gk-sql-sprintf above\nfunc f() {} // nolint:gk-sql-sprintf trailing\nfunc g() {}\n"
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", content, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	set := nolintLineSet(fset, file)
	if !set[3] || !set[4] {
		t.Errorf("nolintLineSet = %v, want lines 3 and 4", set)
	}
	if set[5] {
		t.Error("line without a directive is in the set")
	}
}

func TestPrintViolationsSorted(t *testing.T) {
	violations := []violation{
		{Kind: "sql-unconverted", File: "b.go", Line: 2, Detail: "SELECT 2"},
		{Kind: "direct", File: "a.go", Line: 9, Import: "example.test/mod/internal/models"},
		{Kind: "direct", File: "a.go", Line: 3, Import: "example.test/mod/internal/repository"},
		{Kind: "transitive", Import: "example.test/mod/internal/x"},
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	done := make(chan string)
	go func() {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r)
		done <- buf.String()
	}()
	printViolations(violations)
	_ = w.Close()
	os.Stderr = old
	out := <-done

	want := []string{
		"platform boundary violations: 4",
		"direct: a.go:3 imports product package example.test/mod/internal/repository",
		"direct: a.go:9 imports product package example.test/mod/internal/models",
		"transitive: internal/platform dependency closure includes product package example.test/mod/internal/x",
		"sql-unconverted: b.go:2",
		"SELECT 2",
	}
	for _, line := range want {
		if !strings.Contains(out, line) {
			t.Errorf("output missing %q:\n%s", line, out)
		}
	}
	// Sorted by kind, then file, then line: direct comes first.
	if strings.Index(out, "direct:") > strings.Index(out, "sql-unconverted:") {
		t.Errorf("violations are not sorted by kind:\n%s", out)
	}
}

func TestPrintViolationsOtherKinds(t *testing.T) {
	violations := []violation{
		{Kind: "sql-sprintf", File: "f.go", Line: 1, Detail: "SELECT 1"},
		{Kind: "weird", File: "x.go", Line: 2, Import: "some/import"},
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	done := make(chan string)
	go func() {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r)
		done <- buf.String()
	}()
	printViolations(violations)
	_ = w.Close()
	os.Stderr = old
	out := <-done
	if !strings.Contains(out, "sql-sprintf: f.go:1") || !strings.Contains(out, "SELECT 1") {
		t.Errorf("sql-sprintf violation output:\n%s", out)
	}
	if !strings.Contains(out, "weird: x.go some/import") {
		t.Errorf("unknown-kind fallback output:\n%s", out)
	}
}

func TestFirstSQLLine(t *testing.T) {
	if got := firstSQLLine("SELECT\n  *\nFROM\tt"); got != "SELECT * FROM t" {
		t.Errorf("firstSQLLine = %q", got)
	}
	long := strings.Repeat("x", 200)
	got := firstSQLLine(long)
	if got != long[:120]+"..." {
		t.Errorf("long query not truncated at 120: %q", got)
	}
}

func TestWithoutStringLiterals(t *testing.T) {
	// Quote characters survive; only the literal contents are blanked, and
	// INTERVAL '…' is kept whole because the quoted interval is the issue.
	cases := []struct{ in, want string }{
		{"SELECT 'Admin::Plugins' FROM t", "SELECT '" + strings.Repeat(" ", 14) + "' FROM t"},
		{"SELECT a || b FROM t", "SELECT a || b FROM t"}, // sql-converted: test fixture for withoutStringLiterals, never executed
		{"SELECT 'a || b' FROM t", "SELECT '" + strings.Repeat(" ", 6) + "' FROM t"},
		{"SELECT * FROM t WHERE x > NOW() - INTERVAL '1 day'", "SELECT * FROM t WHERE x > NOW() - INTERVAL '1 day'"}, // sql-converted: test fixture for withoutStringLiterals, never executed
	}
	for _, tc := range cases {
		if got := withoutStringLiterals(tc.in); got != tc.want {
			t.Errorf("withoutStringLiterals(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
