package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/yamlmgmt"
)

// captureStdout runs fn with os.Stdout redirected and returns what was
// printed together with fn's exit code.
func captureStdout(t *testing.T, fn func() int) (string, int) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = w
	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(&buf, r)
		close(done)
	}()
	code := fn()
	_ = w.Close()
	os.Stdout = old
	<-done
	_ = r.Close()
	return buf.String(), code
}

func newTestVersionManager(t *testing.T) *yamlmgmt.VersionManager {
	t.Helper()
	return yamlmgmt.NewVersionManager(t.TempDir())
}

func mkDoc(kind, name, description string) *yamlmgmt.YAMLDocument {
	return &yamlmgmt.YAMLDocument{
		APIVersion: "goatflow.io/v1",
		Kind:       kind,
		Metadata: yamlmgmt.Metadata{
			Name:        name,
			Description: description,
		},
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

const goodYAML = `apiVersion: goatflow.io/v1
kind: Custom
metadata:
  name: good-doc
  description: A good doc
`

const badNameYAML = `apiVersion: goatflow.io/v1
kind: Custom
metadata:
  description: No name here
`

func TestResolveStorageDir(t *testing.T) {
	assert.Equal(t, "./config", resolveStorageDir(func(string) string { return "" }))
	assert.Equal(t, "/data/cfg", resolveStorageDir(func(k string) string {
		if k == "GOATFLOW_CONFIG_DIR" {
			return "/data/cfg"
		}
		return ""
	}))
}

func TestParseKind(t *testing.T) {
	cases := map[string]yamlmgmt.YAMLKind{
		"route": "Route", "routes": "Route", "ROUTE": "Route",
		"config": "Config", "configuration": "Config", "Config": "Config",
		"dashboard": "Dashboard", "dashboards": "Dashboard",
		"compose": "Compose", "docker-compose": "Compose",
		"Custom": "Custom", "weird": "weird", "": "",
	}
	for in, want := range cases {
		assert.Equal(t, want, parseKind(in), "parseKind(%q)", in)
	}
}

func TestHasErrors(t *testing.T) {
	assert.False(t, hasErrors(nil))
	assert.False(t, hasErrors([]yamlmgmt.LintIssue{{Severity: "warning"}, {Severity: "info"}}))
	assert.True(t, hasErrors([]yamlmgmt.LintIssue{{Severity: "warning"}, {Severity: "error"}}))
	assert.False(t, hasErrors([]yamlmgmt.LintIssue{{Severity: "Error"}}), "severity match is case-sensitive")
}

func TestTruncateWithEllipsis(t *testing.T) {
	assert.Equal(t, "short", truncateWithEllipsis("short", 40))
	assert.Equal(t, strings.Repeat("x", 40), truncateWithEllipsis(strings.Repeat("x", 40), 40))
	assert.Equal(t, strings.Repeat("x", 37)+"...", truncateWithEllipsis(strings.Repeat("x", 41), 40))
	assert.Equal(t, strings.Repeat("y", 27)+"...", truncateWithEllipsis(strings.Repeat("y", 31), 30))
}

func TestParseYAMLDocument(t *testing.T) {
	doc, err := parseYAMLDocument([]byte(goodYAML))
	require.NoError(t, err)
	assert.Equal(t, "Custom", doc.Kind)
	assert.Equal(t, "good-doc", doc.Metadata.Name)

	_, err = parseYAMLDocument([]byte("a: [unclosed"))
	require.Error(t, err)
}

func TestCollectLintFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.yaml"), "a: 1")
	writeFile(t, filepath.Join(dir, "sub", "b.yml"), "b: 2")
	writeFile(t, filepath.Join(dir, "notes.txt"), "skip")
	writeFile(t, filepath.Join(dir, "sub", "deep.yaml"), "d: 3")

	files, err := collectLintFiles(filepath.Join(dir, "a.yaml"))
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(dir, "a.yaml")}, files)

	files, err = collectLintFiles(dir)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		filepath.Join(dir, "a.yaml"),
		filepath.Join(dir, "sub", "b.yml"),
		filepath.Join(dir, "sub", "deep.yaml"),
	}, files)

	_, err = collectLintFiles(filepath.Join(dir, "missing"))
	require.Error(t, err)
}

func TestRollbackConfirmed(t *testing.T) {
	assert.True(t, rollbackConfirmed(strings.NewReader("yes\n")))
	assert.False(t, rollbackConfirmed(strings.NewReader("no\n")))
	assert.False(t, rollbackConfirmed(strings.NewReader("YES\n")), "confirmation is case-sensitive")
	assert.False(t, rollbackConfirmed(strings.NewReader("")))
	assert.False(t, rollbackConfirmed(strings.NewReader("y\n")))
}

func TestSelectDiffVersions(t *testing.T) {
	versions := []*yamlmgmt.Version{{ID: "newest"}, {ID: "older"}, {ID: "oldest"}}
	from, to := selectDiffVersions(versions, nil)
	assert.Equal(t, "older", from)
	assert.Equal(t, "newest", to)
	from, to = selectDiffVersions(versions, []string{"only-one"})
	assert.Equal(t, "older", from, "a single explicit id is ignored")
	assert.Equal(t, "newest", to)
	from, to = selectDiffVersions(versions, []string{"a", "b", "ignored"})
	assert.Equal(t, "a", from)
	assert.Equal(t, "b", to)
}

func TestRunDispatch(t *testing.T) {
	env := func(k string) string {
		if k == "GOATFLOW_CONFIG_DIR" {
			return t.TempDir()
		}
		return ""
	}
	_, code := captureStdout(t, func() int { return run(nil, env) })
	assert.Equal(t, 1, code, "no args prints usage and exits 1")

	out, code := captureStdout(t, func() int { return run([]string{"--help"}, env) })
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "GoatFlow Unified Configuration Manager")

	_, code = captureStdout(t, func() int { return run([]string{"bogus"}, env) })
	assert.Equal(t, 1, code, "unknown command exits 1")

	out, code = captureStdout(t, func() int { return run([]string{"list"}, env) })
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "Total: 0 configurations")
}

func TestHandleListWithDocument(t *testing.T) {
	vm := newTestVersionManager(t)
	_, err := vm.CreateVersion(yamlmgmt.KindConfig, "sys-settings", mkDoc("Config", "sys-settings", "System settings"), "initial")
	require.NoError(t, err)

	out, code := captureStdout(t, func() int { return handleList([]string{"config"}, vm) })
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "sys-settings")
	assert.Contains(t, out, "Total: 1 configurations")

	// Listing all kinds also finds it.
	out, code = captureStdout(t, func() int { return handleList(nil, vm) })
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "Total: 1 configurations")
}

func TestHandleShow(t *testing.T) {
	vm := newTestVersionManager(t)
	_, err := vm.CreateVersion(yamlmgmt.KindConfig, "sys-settings", mkDoc("Config", "sys-settings", "System settings"), "initial")
	require.NoError(t, err)

	_, code := captureStdout(t, func() int { return handleShow([]string{"config"}, vm) })
	assert.Equal(t, 1, code, "name is required")

	_, code = captureStdout(t, func() int { return handleShow([]string{"config", "missing"}, vm) })
	assert.Equal(t, 1, code, "unknown document fails")

	out, code := captureStdout(t, func() int { return handleShow([]string{"config", "sys-settings"}, vm) })
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "sys-settings")
	assert.Contains(t, out, "System settings")
}

func TestHandleValidate(t *testing.T) {
	registry := yamlmgmt.NewSchemaRegistry()
	linter := yamlmgmt.NewUniversalLinter()

	_, code := captureStdout(t, func() int { return handleValidate(nil, registry, linter) })
	assert.Equal(t, 1, code, "file path is required")

	_, code = captureStdout(t, func() int {
		return handleValidate([]string{filepath.Join(t.TempDir(), "missing.yaml")}, registry, linter)
	})
	assert.Equal(t, 1, code, "missing file fails")

	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.yaml")
	writeFile(t, bad, "a: [unclosed")
	_, code = captureStdout(t, func() int { return handleValidate([]string{bad}, registry, linter) })
	assert.Equal(t, 1, code, "invalid YAML fails")

	good := filepath.Join(dir, "good.yaml")
	writeFile(t, good, goodYAML)
	out, code := captureStdout(t, func() int { return handleValidate([]string{good}, registry, linter) })
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "Schema validation: PASSED")

	badName := filepath.Join(dir, "badname.yaml")
	writeFile(t, badName, badNameYAML)
	_, code = captureStdout(t, func() int { return handleValidate([]string{badName}, registry, linter) })
	assert.Equal(t, 1, code, "lint error (missing metadata.name) fails validation")
}

func TestHandleLint(t *testing.T) {
	linter := yamlmgmt.NewUniversalLinter()

	_, code := captureStdout(t, func() int { return handleLint(nil, linter) })
	assert.Equal(t, 1, code, "path is required")

	_, code = captureStdout(t, func() int { return handleLint([]string{filepath.Join(t.TempDir(), "missing")}, linter) })
	assert.Equal(t, 1, code, "missing path fails")

	dir := t.TempDir()
	good := filepath.Join(dir, "good.yaml")
	writeFile(t, good, goodYAML)
	out, code := captureStdout(t, func() int { return handleLint([]string{good}, linter) })
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "No issues")

	writeFile(t, filepath.Join(dir, "bad.yaml"), badNameYAML)
	out, code = captureStdout(t, func() int { return handleLint([]string{dir}, linter) })
	assert.Equal(t, 1, code, "a lint error in the directory fails the run")
	assert.Contains(t, out, "Files scanned: 2")
}

func TestHandleVersion(t *testing.T) {
	vm := newTestVersionManager(t)

	_, code := captureStdout(t, func() int { return handleVersion(nil, vm) })
	assert.Equal(t, 1, code, "subcommand is required")

	_, code = captureStdout(t, func() int { return handleVersion([]string{"frobnicate"}, vm) })
	assert.Equal(t, 1, code, "unknown subcommand fails")

	_, code = captureStdout(t, func() int { return handleVersion([]string{"list"}, vm) })
	assert.Equal(t, 1, code, "kind and name are required")

	out, code := captureStdout(t, func() int { return handleVersion([]string{"list", "config", "nothing"}, vm) })
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "No versions found")

	version, err := vm.CreateVersion(yamlmgmt.KindConfig, "sys-settings", mkDoc("Config", "sys-settings", "System settings"), "initial import")
	require.NoError(t, err)

	out, code = captureStdout(t, func() int { return handleVersion([]string{"list", "config", "sys-settings"}, vm) })
	assert.Equal(t, 0, code)
	assert.Contains(t, out, version.Number)

	out, code = captureStdout(t, func() int { return handleVersion([]string{"show", "config", "sys-settings", version.ID}, vm) })
	assert.Equal(t, 0, code)
	assert.Contains(t, out, version.Number)

	_, code = captureStdout(t, func() int { return handleVersion([]string{"show", "config", "sys-settings", "no-such-id"}, vm) })
	assert.Equal(t, 1, code, "unknown version id fails")
}

func TestHandleRollback(t *testing.T) {
	vm := newTestVersionManager(t)
	_, err := vm.CreateVersion(yamlmgmt.KindConfig, "sys-settings", mkDoc("Config", "sys-settings", "System settings"), "initial")
	require.NoError(t, err)

	_, code := captureStdout(t, func() int { return handleRollback([]string{"config"}, vm, strings.NewReader("yes\n")) })
	assert.Equal(t, 1, code, "kind, name and version are required")

	out, code := captureStdout(t, func() int {
		return handleRollback([]string{"config", "sys-settings", "v1"}, vm, strings.NewReader("no\n"))
	})
	assert.Equal(t, 0, code, "declining a rollback is not an error")
	assert.Contains(t, out, "Rollback cancelled")
	versions, err := vm.ListVersions(yamlmgmt.KindConfig, "sys-settings")
	require.NoError(t, err)
	assert.Len(t, versions, 1, "cancelled rollback must not create a version")

	_, code = captureStdout(t, func() int {
		return handleRollback([]string{"config", "sys-settings", "no-such-version"}, vm, strings.NewReader("yes\n"))
	})
	assert.Equal(t, 1, code, "confirming a rollback to a missing version fails")
}

func TestHandleDiff(t *testing.T) {
	vm := newTestVersionManager(t)

	_, code := captureStdout(t, func() int { return handleDiff([]string{"config"}, vm) })
	assert.Equal(t, 1, code, "kind and name are required")

	_, code = captureStdout(t, func() int { return handleDiff([]string{"config", "sys-settings"}, vm) })
	assert.Equal(t, 1, code, "fewer than two versions cannot be diffed")

	doc1 := mkDoc("Config", "sys-settings", "First")
	doc1.Data = map[string]interface{}{"value": "one"}
	_, err := vm.CreateVersion(yamlmgmt.KindConfig, "sys-settings", doc1, "first")
	require.NoError(t, err)
	doc2 := mkDoc("Config", "sys-settings", "Second")
	doc2.Data = map[string]interface{}{"value": "two"}
	_, err = vm.CreateVersion(yamlmgmt.KindConfig, "sys-settings", doc2, "second")
	require.NoError(t, err)

	versions, err := vm.ListVersions(yamlmgmt.KindConfig, "sys-settings")
	require.NoError(t, err)
	require.Len(t, versions, 2)

	out, code := captureStdout(t, func() int { return handleDiff([]string{"config", "sys-settings"}, vm) })
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "From: "+versions[1].ID, "default diff compares the two newest versions")
	assert.Contains(t, out, "To:   "+versions[0].ID)

	out, code = captureStdout(t, func() int {
		return handleDiff([]string{"config", "sys-settings", versions[0].ID, versions[1].ID}, vm)
	})
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "From: "+versions[0].ID)
	assert.Contains(t, out, "To:   "+versions[1].ID)
}

func TestHandleApply(t *testing.T) {
	vm := newTestVersionManager(t)
	registry := yamlmgmt.NewSchemaRegistry()
	linter := yamlmgmt.NewUniversalLinter()

	_, code := captureStdout(t, func() int { return handleApply(nil, vm, registry, linter) })
	assert.Equal(t, 1, code, "file path is required")

	dir := t.TempDir()
	_, code = captureStdout(t, func() int { return handleApply([]string{filepath.Join(dir, "missing.yaml")}, vm, registry, linter) })
	assert.Equal(t, 1, code, "missing file fails")

	bad := filepath.Join(dir, "bad.yaml")
	writeFile(t, bad, "a: [unclosed")
	_, code = captureStdout(t, func() int { return handleApply([]string{bad}, vm, registry, linter) })
	assert.Equal(t, 1, code, "invalid YAML fails")

	badName := filepath.Join(dir, "badname.yaml")
	writeFile(t, badName, badNameYAML)
	_, code = captureStdout(t, func() int { return handleApply([]string{badName}, vm, registry, linter) })
	assert.Equal(t, 1, code, "lint errors block apply")

	good := filepath.Join(dir, "good.yaml")
	writeFile(t, good, goodYAML)
	out, code := captureStdout(t, func() int { return handleApply([]string{good}, vm, registry, linter) })
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "Configuration applied successfully")
	versions, err := vm.ListVersions(yamlmgmt.YAMLKind("Custom"), "good-doc")
	require.NoError(t, err)
	assert.Len(t, versions, 1, "apply must persist a version")
}

func TestHandleExport(t *testing.T) {
	vm := newTestVersionManager(t)

	_, code := captureStdout(t, func() int { return handleExport(nil, vm) })
	assert.Equal(t, 1, code, "kind is required")

	_, err := vm.CreateVersion(yamlmgmt.KindConfig, "sys-settings", mkDoc("Config", "sys-settings", "System settings"), "initial")
	require.NoError(t, err)

	outDir := filepath.Join(t.TempDir(), "exported")
	out, code := captureStdout(t, func() int { return handleExport([]string{"config", outDir}, vm) })
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "Exported sys-settings")

	exported, err := os.ReadFile(filepath.Join(outDir, "sys-settings.yaml"))
	require.NoError(t, err)
	assert.Contains(t, string(exported), "sys-settings")
}

func TestHandleImport(t *testing.T) {
	vm := newTestVersionManager(t)

	_, code := captureStdout(t, func() int { return handleImport(nil, vm) })
	assert.Equal(t, 1, code, "directory is required")

	_, code = captureStdout(t, func() int { return handleImport([]string{filepath.Join(t.TempDir(), "missing")}, vm) })
	assert.Equal(t, 1, code, "missing directory fails")

	empty := t.TempDir()
	out, code := captureStdout(t, func() int { return handleImport([]string{empty}, vm) })
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "0 succeeded, 0 failed")

	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "good.yaml"), goodYAML)
	out, code = captureStdout(t, func() int { return handleImport([]string{dir}, vm) })
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "Imported Custom/good-doc")
	versions, err := vm.ListVersions(yamlmgmt.YAMLKind("Custom"), "good-doc")
	require.NoError(t, err)
	assert.Len(t, versions, 1)

	writeFile(t, filepath.Join(dir, "broken.yaml"), "a: [unclosed")
	_, code = captureStdout(t, func() int { return handleImport([]string{dir}, vm) })
	assert.Equal(t, 1, code, "any failed import fails the run")
}
