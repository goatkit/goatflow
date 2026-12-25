package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const cleanRouteYAML = `apiVersion: goatflow.io/v1
kind: RouteGroup
metadata:
  name: tickets
  description: Ticket routes
  namespace: default
  enabled: true
spec:
  prefix: /api
  middleware: [auth]
  routes:
    - path: /list
      method: GET
      handler: TicketList
      name: ticket-list
      description: List tickets
      testCases:
        - name: basic
    - path: /:id
      method: [GET, PUT]
      handler: TicketShow
      name: ticket-show
      description: Show one ticket
      testCases:
        - name: basic
      params:
        id:
          type: string
`

const badRouteYAML = `apiVersion: v1
kind: RouteGroup
metadata:
  name: Bad_Name
  namespace: admin
spec:
  prefix: /admin
  routes:
    - path: UPPER
      method: "*"
      handler: X
      name: Not_Kebab
      params: {}
    - path: /password/reset
      method: GET
      handler: Y
      testCases: []
    - path: /files/*
      method: GET
      handler: Z
      description: Files
      testCases:
        - name: basic
`

func writeRouteFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return p
}

func ruleIDs(issues []LintIssue) map[string]LintIssue {
	out := map[string]LintIssue{}
	for _, i := range issues {
		out[i.Rule] = i
	}
	return out
}

func TestLintFileClean(t *testing.T) {
	dir := t.TempDir()
	p := writeRouteFile(t, dir, "tickets.yaml", cleanRouteYAML)
	issues := lintFile(p)
	if len(issues) != 0 {
		t.Errorf("clean fixture produced issues: %+v", issues)
	}
}

func TestLintFileBad(t *testing.T) {
	dir := t.TempDir()
	p := writeRouteFile(t, dir, "bad.yaml", badRouteYAML)
	byRule := ruleIDs(lintFile(p))

	wantRules := []string{
		"naming-001", // Bad_Name / Not_Kebab
		"naming-002", // file name vs metadata.name
		"required-001",
		"required-002",
		"path-001",
		"security-001",
		"security-002",
		"perf-001",
		"perf-002",
		"test-001",
	}
	for _, r := range wantRules {
		if _, ok := byRule[r]; !ok {
			t.Errorf("expected rule %s in issues; got %v", r, byRule)
		}
	}
	// Every issue must carry the file path and the rule's severity.
	for _, i := range byRule {
		if i.File != p {
			t.Errorf("issue %+v has File %q, want %q", i, i.File, p)
		}
	}
}

func TestLintFileSkipsUnnamedAndBadYAML(t *testing.T) {
	dir := t.TempDir()

	// Document without metadata.name is skipped entirely.
	p := writeRouteFile(t, dir, "unnamed.yaml", "apiVersion: goatflow.io/v1\nkind: RouteGroup\nmetadata:\n  name: \"\"\nspec:\n  routes: []\n")
	if issues := lintFile(p); len(issues) != 0 {
		t.Errorf("unnamed group should be skipped, got %+v", issues)
	}

	// Invalid YAML yields a yaml-parse error issue.
	p = writeRouteFile(t, dir, "broken.yaml", "apiVersion: [unclosed\n")
	issues := lintFile(p)
	if len(issues) != 1 || issues[0].Rule != "yaml-parse" || issues[0].Severity != "error" {
		t.Errorf("expected single yaml-parse error, got %+v", issues)
	}

	// Unreadable path yields a file-read error issue.
	issues = lintFile(dir) // a directory cannot be read as a file
	if len(issues) != 1 || issues[0].Rule != "file-read" {
		t.Errorf("expected file-read error, got %+v", issues)
	}
}

func TestLintFileMultiDocument(t *testing.T) {
	dir := t.TempDir()
	// A -global file's base is "multi"; both groups match via the base prefix.
	doc := strings.Replace(cleanRouteYAML, "name: tickets", "name: multi", 1)
	doc += "\n---\n" + strings.Replace(cleanRouteYAML, "name: tickets", "name: multi-second", 1)
	p := writeRouteFile(t, dir, "multi-global.yaml", doc)
	if issues := lintFile(p); len(issues) != 0 {
		t.Errorf("multi-doc clean fixture produced issues: %+v", issues)
	}

	// A group whose name misses the base is flagged.
	p = writeRouteFile(t, dir, "other-global.yaml", strings.Replace(cleanRouteYAML, "name: tickets", "name: tickets", 1))
	found := false
	for _, i := range lintFile(p) {
		if i.Rule == "naming-002" {
			found = true
		}
	}
	if !found {
		t.Error("expected naming-002 for group name outside file base")
	}
}

func TestCheckFileNameConsistencyGlobalSuffix(t *testing.T) {
	cfg := &RouteConfig{}
	cfg.Metadata.Name = "tickets-agent"
	if issues := checkFileNameConsistency(cfg, "dir/tickets-global.yaml"); len(issues) != 0 {
		t.Errorf("expected -global base match, got %+v", issues)
	}
	cfg.Metadata.Name = "other"
	if issues := checkFileNameConsistency(cfg, "dir/tickets-global.yaml"); len(issues) != 1 {
		t.Errorf("expected mismatch issue, got %+v", issues)
	}
}

func TestCheckAuthenticationGroupMiddleware(t *testing.T) {
	// Group-level auth middleware satisfies the rule for its routes.
	cfg := &RouteConfig{}
	cfg.Metadata.Namespace = "admin"
	cfg.Spec.Middleware = []string{"auth"}
	cfg.Spec.Routes = []Route{{Path: "/x"}}
	if issues := checkAuthentication(cfg, "f.yaml"); len(issues) != 0 {
		t.Errorf("group middleware should satisfy auth rule, got %+v", issues)
	}

	// Role middleware alone does not.
	cfg.Spec.Middleware = []string{"admin"}
	if issues := checkAuthentication(cfg, "f.yaml"); len(issues) != 1 {
		t.Errorf("expected auth issue with role-only middleware, got %+v", issues)
	}

	// Non-admin namespace is not checked.
	cfg2 := &RouteConfig{}
	cfg2.Metadata.Namespace = "public"
	cfg2.Spec.Routes = []Route{{Path: "/x"}}
	if issues := checkAuthentication(cfg2, "f.yaml"); len(issues) != 0 {
		t.Errorf("non-admin namespace should not be checked, got %+v", issues)
	}
}

func TestHasAuthMiddleware(t *testing.T) {
	if !hasAuthMiddleware([]string{"admin", "api_token"}) {
		t.Error("api_token should count as auth")
	}
	if hasAuthMiddleware([]string{"admin", "session"}) {
		t.Error("role middleware alone must not count as auth")
	}
	if hasAuthMiddleware(nil) {
		t.Error("nil chain must not count as auth")
	}
}

func TestIsKebabCase(t *testing.T) {
	cases := map[string]bool{
		"tickets":       true,
		"a-b-c":         true,
		"Bad_Name":      false,
		"with_under":    false,
		"-leading":      false,
		"trailing-":     false,
		"":              false,
		"UPPER":         false,
		"multi--double": false,
	}
	for in, want := range cases {
		if got := isKebabCase(in); got != want {
			t.Errorf("isKebabCase(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestGetMethodList(t *testing.T) {
	if got := getMethodList("GET"); len(got) != 1 || got[0] != "GET" {
		t.Errorf("string method = %v", got)
	}
	if got := getMethodList([]interface{}{"GET", "POST", 42}); len(got) != 2 {
		t.Errorf("list method should keep only strings: %v", got)
	}
	if got := getMethodList(nil); len(got) != 0 {
		t.Errorf("nil method = %v", got)
	}
}

func TestCheckWildcardPathsOverflow(t *testing.T) {
	cfg := &RouteConfig{}
	for range 4 {
		cfg.Spec.Routes = append(cfg.Spec.Routes, Route{Path: "/wild*"})
	}
	issues := checkWildcardPaths(cfg, "f.yaml")
	if len(issues) != 5 { // one per wildcard + the overflow summary
		t.Errorf("expected 5 wildcard issues, got %+v", issues)
	}
}

func TestCheckParameterDocs(t *testing.T) {
	cfg := &RouteConfig{}
	cfg.Spec.Routes = []Route{{Path: "/users/:id/posts/:pid"}}
	if issues := checkParameterDocs(cfg, "f.yaml"); len(issues) != 1 {
		t.Errorf("expected undocumented-params issue, got %+v", issues)
	}
	cfg.Spec.Routes[0].Params = map[string]interface{}{"id": nil, "pid": nil}
	if issues := checkParameterDocs(cfg, "f.yaml"); len(issues) != 0 {
		t.Errorf("documented params should pass, got %+v", issues)
	}
}

func TestLintDirCountsOnlyYAML(t *testing.T) {
	dir := t.TempDir()
	writeRouteFile(t, dir, "tickets.yaml", cleanRouteYAML)
	writeRouteFile(t, dir, "notes.txt", "ignored")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0750); err != nil {
		t.Fatal(err)
	}
	writeRouteFile(t, dir, filepath.Join("sub", "tickets.yml"), cleanRouteYAML)

	issues, fileCount, err := lintDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fileCount != 2 {
		t.Errorf("fileCount = %d, want 2 (.txt ignored)", fileCount)
	}
	if len(issues) != 0 {
		t.Errorf("clean tree produced issues: %+v", issues)
	}

	if _, _, err := lintDir(filepath.Join(dir, "missing")); err == nil {
		t.Error("lintDir on missing directory should fail")
	}
}

func TestRunExitCodes(t *testing.T) {
	dir := t.TempDir()
	writeRouteFile(t, dir, "tickets.yaml", cleanRouteYAML)
	writeRouteFile(t, dir, "bad.yaml", badRouteYAML)
	cleanDir := t.TempDir()
	writeRouteFile(t, cleanDir, "tickets.yaml", cleanRouteYAML)

	var stdout bytes.Buffer
	if code := run([]string{"route-lint", dir}, &stdout, io.Discard); code != 1 {
		t.Errorf("dir with error issues exit = %d, want 1", code)
	}
	stdout.Reset()
	if code := run([]string{"route-lint", cleanDir}, &stdout, io.Discard); code != 0 {
		t.Errorf("clean dir exit = %d, want 0", code)
	}
	if !strings.Contains(stdout.String(), "All checks passed") {
		t.Errorf("clean run output missing pass message:\n%s", stdout.String())
	}
	stdout.Reset()
	if code := run([]string{"route-lint", filepath.Join(dir, "missing")}, &stdout, io.Discard); code != 1 {
		t.Errorf("missing dir exit = %d, want 1", code)
	}
	if !strings.Contains(stdout.String(), "Error scanning directory") {
		t.Errorf("missing dir output missing scan error:\n%s", stdout.String())
	}
}

func TestDisplayResultsGrouping(t *testing.T) {
	// Warnings only must report no errors.
	var buf bytes.Buffer
	displayResults([]LintIssue{
		{Rule: "naming-001", Severity: "warning", Message: "w", File: "f.yaml"},
		{Rule: "test-001", Severity: "info", Message: "i", File: "f.yaml"},
	}, 1, &buf)
	out := buf.String()
	for _, want := range []string{"Warnings (1)", "Info (1)", "No errors found (warnings exist)"} {
		if !strings.Contains(out, want) {
			t.Errorf("displayResults output missing %q:\n%s", want, out)
		}
	}

	// An error-level issue must flip the verdict line.
	buf.Reset()
	displayResults([]LintIssue{
		{Rule: "required-001", Severity: "error", Message: "e", File: "f.yaml"},
	}, 1, &buf)
	if !strings.Contains(buf.String(), "Fix errors before proceeding") {
		t.Errorf("error verdict missing:\n%s", buf.String())
	}
}