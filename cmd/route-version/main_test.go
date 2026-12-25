package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goatkit/goatflow/internal/platform/routing"
)

const routeYAML = `apiVersion: goatflow.io/v1
kind: RouteGroup
metadata:
  name: testgroup
  description: test
  namespace: core
  enabled: true
spec:
  prefix: /api
  routes:
    - path: /list
      method: GET
      handler: List
      name: list
      description: list things
`

func setupRoutesDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "testgroup.yaml"), []byte(routeYAML), 0644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// versionHashes lists the full hashes saved under routesDir/.versions.
func versionHashes(t *testing.T, routesDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(routesDir, ".versions"))
	if err != nil {
		t.Fatalf("read .versions: %v", err)
	}
	var hashes []string
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".json")
		parts := strings.SplitN(name, "_", 2)
		if len(parts) != 2 {
			t.Fatalf("unexpected version file %q", e.Name())
		}
		hashes = append(hashes, parts[1])
	}
	return hashes
}

func TestRunNoArgs(t *testing.T) {
	var stdout bytes.Buffer
	if code := run(nil, &stdout, io.Discard); code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(stdout.String(), "Usage: route-version") {
		t.Errorf("usage not printed:\n%s", stdout.String())
	}
}

func TestRunUnknownCommand(t *testing.T) {
	t.Setenv("ROUTES_DIR", t.TempDir())
	var stdout bytes.Buffer
	if code := run([]string{"bogus"}, &stdout, io.Discard); code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(stdout.String(), "Unknown command: bogus") {
		t.Errorf("missing unknown-command message:\n%s", stdout.String())
	}
}

func TestRunMissingSubArgs(t *testing.T) {
	t.Setenv("ROUTES_DIR", t.TempDir())
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"show"}, "Error: version or hash required"},
		{[]string{"rollback"}, "Error: version or hash required"},
		{[]string{"diff", "a"}, "Error: two versions required"},
	} {
		var stdout bytes.Buffer
		if code := run(tc.args, &stdout, io.Discard); code != 1 {
			t.Errorf("%v exit = %d, want 1", tc.args, code)
		}
		if !strings.Contains(stdout.String(), tc.want) {
			t.Errorf("%v output missing %q:\n%s", tc.args, tc.want, stdout.String())
		}
	}
}

func TestRunCommitListShowStatsGraph(t *testing.T) {
	routesDir := setupRoutesDir(t)
	t.Setenv("ROUTES_DIR", routesDir)

	var stdout bytes.Buffer
	if code := run([]string{"commit", "first", "version"}, &stdout, io.Discard); code != 0 {
		t.Fatalf("commit exit = %d, output:\n%s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "Version created successfully") {
		t.Errorf("commit output missing success:\n%s", stdout.String())
	}
	hashes := versionHashes(t, routesDir)
	if len(hashes) != 1 {
		t.Fatalf("expected 1 saved version, got %d", len(hashes))
	}

	stdout.Reset()
	run([]string{"list"}, &stdout, io.Discard)
	out := stdout.String()
	if !strings.Contains(out, "Found 1 versions") || !strings.Contains(out, "first version") {
		t.Errorf("list output unexpected:\n%s", out)
	}

	stdout.Reset()
	if code := run([]string{"show", hashes[0]}, &stdout, io.Discard); code != 0 {
		t.Fatalf("show exit = %d, output:\n%s", code, stdout.String())
	}
	out = stdout.String()
	for _, want := range []string{"Version Details", "Total Routes:", "testgroup"} {
		if !strings.Contains(out, want) {
			t.Errorf("show output missing %q:\n%s", want, out)
		}
	}

	stdout.Reset()
	run([]string{"stats"}, &stdout, io.Discard)
	if !strings.Contains(stdout.String(), "Total Versions: 1") {
		t.Errorf("stats output unexpected:\n%s", stdout.String())
	}

	stdout.Reset()
	run([]string{"graph"}, &stdout, io.Discard)
	if !strings.Contains(stdout.String(), "Version History Graph") {
		t.Errorf("graph output unexpected:\n%s", stdout.String())
	}

	// Show of an unknown version fails.
	stdout.Reset()
	if code := run([]string{"show", "v9.9.9"}, &stdout, io.Discard); code != 1 {
		t.Errorf("show unknown exit = %d, want 1", code)
	}
}

func TestRunDiffAcrossCommits(t *testing.T) {
	routesDir := setupRoutesDir(t)
	t.Setenv("ROUTES_DIR", routesDir)

	var stdout bytes.Buffer
	run([]string{"commit", "base"}, &stdout, io.Discard)
	first := versionHashes(t, routesDir)[0]

	// Add a second route group and modify the first, then commit again.
	other := strings.Replace(routeYAML, "name: testgroup", "name: othergroup", 1)
	if err := os.WriteFile(filepath.Join(routesDir, "othergroup.yaml"), []byte(other), 0644); err != nil {
		t.Fatal(err)
	}
	extra := strings.Replace(routeYAML, "    - path: /list\n", "    - path: /extra\n      method: GET\n      handler: Extra\n      name: extra\n      description: extra thing\n    - path: /list\n", 1)
	if err := os.WriteFile(filepath.Join(routesDir, "testgroup.yaml"), []byte(extra), 0644); err != nil {
		t.Fatal(err)
	}
	run([]string{"commit", "second"}, &stdout, io.Discard)
	hashes := versionHashes(t, routesDir)
	if len(hashes) != 2 {
		t.Fatalf("expected 2 saved versions, got %d", len(hashes))
	}
	var second string
	for _, h := range hashes {
		if h != first {
			second = h
		}
	}

	stdout.Reset()
	if code := run([]string{"diff", first, second}, &stdout, io.Discard); code != 0 {
		t.Fatalf("diff exit = %d, output:\n%s", code, stdout.String())
	}
	out := stdout.String()
	// Diffs are per route group: the new group is Added, the changed group
	// is Modified with a route-count change.
	if !strings.Contains(out, "Added (1)") || !strings.Contains(out, "+ othergroup") {
		t.Errorf("diff output missing added group:\n%s", out)
	}
	if !strings.Contains(out, "Modified (1)") || !strings.Contains(out, "~ testgroup") || !strings.Contains(out, "routes: 1 -> 2") {
		t.Errorf("diff output missing modified group:\n%s", out)
	}

	// Diff against a missing version errors.
	stdout.Reset()
	if code := run([]string{"diff", first, "nope"}, &stdout, io.Discard); code != 1 {
		t.Errorf("diff unknown exit = %d, want 1", code)
	}
}

func TestRunRollbackConfirmation(t *testing.T) {
	routesDir := setupRoutesDir(t)
	t.Setenv("ROUTES_DIR", routesDir)

	var stdout bytes.Buffer
	run([]string{"commit", "rb-target"}, &stdout, io.Discard)
	hash := versionHashes(t, routesDir)[0]

	vm := routing.NewRouteVersionManager(routesDir)

	// Declining the prompt cancels.
	stdin := strings.NewReader("no\n")
	code := rollbackVersion(vm, hash, stdin, &stdout)
	if code != 0 || !strings.Contains(stdout.String(), "Rollback cancelled") {
		t.Errorf("declined rollback = (%d, %s)", code, stdout.String())
	}

	// Accepting performs it and writes route files back.
	stdin = strings.NewReader("yes\n")
	stdout.Reset()
	code = rollbackVersion(vm, hash, stdin, &stdout)
	if code != 0 || !strings.Contains(stdout.String(), "Successfully rolled back") {
		t.Fatalf("accepted rollback = (%d, %s)", code, stdout.String())
	}
	if _, err := os.Stat(filepath.Join(routesDir, "core", "testgroup.yaml")); err != nil {
		t.Errorf("rollback did not write route file: %v", err)
	}

	// Unknown version with confirmation errors.
	stdin = strings.NewReader("yes\n")
	stdout.Reset()
	if code := rollbackVersion(vm, "v0.0.0", stdin, &stdout); code != 1 {
		t.Errorf("rollback unknown exit = %d, want 1 (output: %s)", code, stdout.String())
	}
}

func TestRunValidate(t *testing.T) {
	routesDir := setupRoutesDir(t)
	t.Setenv("ROUTES_DIR", routesDir)

	var stdout bytes.Buffer
	if code := run([]string{"validate"}, &stdout, io.Discard); code != 0 {
		t.Fatalf("validate exit = %d, output:\n%s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "Valid:    1 route groups") {
		t.Errorf("validate summary unexpected:\n%s", stdout.String())
	}

	// A group missing apiVersion/kind fails validation.
	bad := "kind: RouteGroup\nmetadata:\n  name: bad\nspec:\n  routes:\n    - path: ''\n"
	if err := os.WriteFile(filepath.Join(routesDir, "bad.yaml"), []byte(bad), 0644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	if code := run([]string{"validate"}, &stdout, io.Discard); code != 1 {
		t.Errorf("validate with bad group exit = %d, want 1", code)
	}
	out := stdout.String()
	if !strings.Contains(out, "Missing apiVersion") || !strings.Contains(out, "missing path") {
		t.Errorf("validate output missing issues:\n%s", out)
	}

	// Missing directory errors.
	stdout.Reset()
	if code := validateRoutes(filepath.Join(routesDir, "nope"), &stdout); code != 1 {
		t.Errorf("validate missing dir exit = %d, want 1", code)
	}
}

func TestLoadRoutesFromDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.yaml"), []byte(routeYAML), 0644); err != nil {
		t.Fatal(err)
	}
	// Multi-document file: second group has no name and must be skipped.
	multi := routeYAML + "\n---\napiVersion: goatflow.io/v1\nkind: RouteGroup\nmetadata:\n  name: \"\"\nspec: {}\n"
	if err := os.WriteFile(filepath.Join(dir, "b.yml"), []byte(multi), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("ignored"), 0644); err != nil {
		t.Fatal(err)
	}

	routes, err := loadRoutesFromDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 1 {
		t.Fatalf("loaded %d groups, want 1: %v", len(routes), routes)
	}
	if routes["testgroup"] == nil {
		t.Errorf("expected group testgroup, got %v", routes)
	}

	// Invalid YAML surfaces as an error.
	if err := os.WriteFile(filepath.Join(dir, "broken.yaml"), []byte("a: ["), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadRoutesFromDir(dir); err == nil {
		t.Error("expected parse error")
	}

	if _, err := loadRoutesFromDir(filepath.Join(dir, "missing")); err == nil {
		t.Error("expected error for missing dir")
	}
}

// parseOne parses a single-document route YAML into a RouteConfig.
func parseOne(t *testing.T, yaml string) *routing.RouteConfig {
	t.Helper()
	docs, err := routing.ParseYAMLDocuments[routing.RouteConfig]([]byte(yaml))
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	if len(docs) != 1 {
		t.Fatalf("expected 1 document, got %d", len(docs))
	}
	return &docs[0]
}

func TestValidateRouteConfig(t *testing.T) {
	// Fully valid config produces no issues.
	cfg := parseOne(t, routeYAML)
	if issues := validateRouteConfig(cfg); len(issues) != 0 {
		t.Errorf("valid config produced issues: %v", issues)
	}

	// A config missing required fields trips every check.
	bad := parseOne(t, "apiVersion: ''\nkind: Deployment\nmetadata:\n  name: ''\nspec:\n  routes:\n    - path: ''\n      handler: ''\n")
	issues := validateRouteConfig(bad)
	joined := strings.Join(issues, "\n")
	for _, want := range []string{"Missing apiVersion", "Invalid kind: Deployment", "Missing metadata.name", "Route 0: missing path", "Route 0: missing method", "Route 0: no handler defined"} {
		if !strings.Contains(joined, want) {
			t.Errorf("issues missing %q:\n%v", want, issues)
		}
	}

	// No routes at all is a warning, not an error.
	warnOnly := parseOne(t, "apiVersion: goatflow.io/v1\nkind: RouteGroup\nmetadata:\n  name: g\nspec:\n  routes: []\n")
	issues = validateRouteConfig(warnOnly)
	if len(issues) != 1 || !strings.HasPrefix(issues[0], "Warning") {
		t.Errorf("expected single warning, got %v", issues)
	}
}

func TestFormatDuration(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{30 * time.Minute, "30 minutes"},
		{2 * time.Hour, "2 hours"},
		{26 * time.Hour, "1 days, 2 hours"},
		{0, "0 minutes"},
	}
	for _, tc := range cases {
		if got := formatDuration(tc.d); got != tc.want {
			t.Errorf("formatDuration(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}
}
