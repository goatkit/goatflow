package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fixtureTemplate = `{{ t("common.save") }}
{{ t('common.edit', "Edit") }}
{{ t("admin.modules." ~ moduleName) }}
@queue_index
<div @click="open()">x</div>
`

func writeFixture(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "a.pongo2")
	if err := os.WriteFile(path, []byte(fixtureTemplate), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExtractKeysFromFile(t *testing.T) {
	dir := t.TempDir()
	path := writeFixture(t, dir)

	keys, err := extractKeysFromFile(path, false)
	if err != nil {
		t.Fatal(err)
	}

	byKey := map[string]*TranslationKey{}
	for _, k := range keys {
		byKey[k.Key] = k
	}

	// @click must be filtered; every other pattern hit must be present.
	if len(keys) != 4 {
		t.Fatalf("expected 4 keys, got %d: %v", len(keys), keys)
	}
	if _, ok := byKey["click"]; ok {
		t.Error("@click should be skipped")
	}

	save := byKey["common.save"]
	if save == nil || save.Line != 1 || save.File != path || save.Default != "" {
		t.Errorf("common.save = %+v", save)
	}

	edit := byKey["common.edit"]
	if edit == nil || edit.Line != 2 || edit.Default != "Edit" {
		t.Errorf("common.edit = %+v", edit)
	}

	dyn := byKey["admin.modules.[module]"]
	if dyn == nil || dyn.Line != 3 {
		t.Errorf("dynamic key missing or misattributed: %v", byKey)
	}

	q := byKey["queue_index"]
	if q == nil || q.Line != 4 {
		t.Errorf("@queue_index = %+v", q)
	}
}

func TestExtractKeysFromFileModuleMode(t *testing.T) {
	dir := t.TempDir()
	path := writeFixture(t, dir)

	keys, err := extractKeysFromFile(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0].Key != "admin.modules.[module]" {
		t.Errorf("module mode keys = %v", keys)
	}
}

func TestExtractKeysFromFileMissing(t *testing.T) {
	if _, err := extractKeysFromFile(filepath.Join(t.TempDir(), "nope.pongo2"), false); err == nil {
		t.Error("expected error for missing file")
	}
}

func TestExtractDynamicKeyBase(t *testing.T) {
	if got := extractDynamicKeyBase("admin.modules."); got != "admin.modules.[module]" {
		t.Errorf("got %q", got)
	}
	if got := extractDynamicKeyBase("plain"); got != "plain" {
		t.Errorf("got %q", got)
	}
}

func TestExtractDefault(t *testing.T) {
	if got := extractDefault([]string{"full", "key", `"Edit"`}); got != "Edit" {
		t.Errorf("got %q", got)
	}
	if got := extractDefault([]string{"full", "key"}); got != "" {
		t.Errorf("got %q", got)
	}
	if got := extractDefault([]string{"full", "key", ""}); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestGroupKeysByPrefix(t *testing.T) {
	keys := map[string]*TranslationKey{
		"common.save":      {Key: "common.save"},
		"tickets.reply":    {Key: "tickets.reply"},
		"solo":             {Key: "solo"},
		"admin.modules.xx": {Key: "admin.modules.xx"},
	}
	grouped := groupKeysByPrefix(keys)

	if len(grouped) != 4 {
		t.Fatalf("groups = %v", grouped)
	}
	if _, ok := grouped["root"]["solo"]; !ok {
		t.Error("dotless key should group under root")
	}
	if _, ok := grouped["common"]["common.save"]; !ok {
		t.Error("common.save missing from common group")
	}
	if len(grouped["admin"]) != 1 {
		t.Errorf("admin group = %v", grouped["admin"])
	}
}

func TestSetNestedValuePreservesExisting(t *testing.T) {
	m := TranslationMap{"existing": "keep"}
	setNestedValue(m, "existing", "clobber")
	if m["existing"] != "keep" {
		t.Errorf("existing leaf overwritten: %v", m["existing"])
	}

	setNestedValue(m, "a.b.c", "v")
	a, _ := m["a"].(TranslationMap)
	b, _ := a["b"].(TranslationMap)
	if b["c"] != "v" {
		t.Errorf("nested set failed: %#v", m)
	}

	// Intermediate conflict: a scalar in the path stops the walk unchanged.
	c := TranslationMap{"s": "str"}
	setNestedValue(c, "s.x.y", "v")
	if c["s"] != "str" {
		t.Errorf("conflict path mutated %v", c["s"])
	}
}

func TestGetTranslationValue(t *testing.T) {
	if got := getTranslationValue(&TranslationKey{Key: "common.save", Default: "Save"}, "en"); got != "Save" {
		t.Errorf("en default = %q", got)
	}
	if got := getTranslationValue(&TranslationKey{Key: "common.save"}, "de"); got != "[DE] Save" {
		t.Errorf("de generated = %q", got)
	}
	if got := getTranslationValue(&TranslationKey{Key: "common.save"}, "fr"); got != "Save" {
		t.Errorf("fr generated = %q", got)
	}
	if got := getTranslationValue(&TranslationKey{Key: "admin.filters.toggle_status"}, "de"); got != "[DE] Toggle Status" {
		t.Errorf("snake_case de = %q", got)
	}
	// Defaults are English-only.
	if got := getTranslationValue(&TranslationKey{Key: "common.edit", Default: "Edit"}, "de"); got != "[DE] Edit" {
		t.Errorf("de with default = %q", got)
	}
}

func TestBuildTranslationMap(t *testing.T) {
	existing := TranslationMap{"keep": "yes", "conflict": "old"}
	grouped := map[string]map[string]*TranslationKey{
		"root": {
			"keep":     {Key: "keep"},
			"conflict": {Key: "conflict"},
			"new.one":  {Key: "new.one"},
		},
	}

	got := buildTranslationMap(grouped, existing, "en")
	if got["keep"] != "yes" || got["conflict"] != "old" {
		t.Errorf("existing values not preserved: %v", got)
	}
	inner, _ := got["new"].(TranslationMap)
	if inner == nil || inner["one"] != "One" {
		t.Errorf("new key not added: %#v", got["new"])
	}
}

func TestCountKeys(t *testing.T) {
	m := TranslationMap{
		"a":     "1",
		"nest":  TranslationMap{"b": "2", "deep": map[string]interface{}{"c": "3"}},
		"skip":  42,
		"empty": TranslationMap{},
	}
	if got := countKeys(m); got != 3 {
		t.Errorf("countKeys = %d, want 3", got)
	}
}

func TestFindTemplateFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.pongo2", "b.html", "c.txt", "sub/d.pongo2"} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	files, err := findTemplateFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 {
		t.Errorf("expected 3 template files, got %v", files)
	}

	if _, err := findTemplateFiles(filepath.Join(dir, "missing")); err == nil {
		t.Error("expected error for missing directory")
	}
}

func TestPrintExtractedKeys(t *testing.T) {
	grouped := groupKeysByPrefix(map[string]*TranslationKey{
		"common.save": {Key: "common.save", File: "/x/y/a.pongo2", Line: 1},
		"solo":        {Key: "solo", File: "/x/y/a.pongo2", Line: 2, Default: "Solo"},
	})
	var buf bytes.Buffer
	printExtractedKeys(grouped, &buf)
	out := buf.String()
	for _, want := range []string{
		"\n=== common ===",
		"  common.save [a.pongo2:1]",
		"\n=== root ===",
		"  solo (default: Solo) [a.pongo2:2]",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n%s", want, out)
		}
	}
}

func TestRunDryRun(t *testing.T) {
	dir := t.TempDir()
	tmpl := filepath.Join(dir, "templates")
	if err := os.MkdirAll(tmpl, 0750); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, tmpl)
	if err := os.WriteFile(filepath.Join(tmpl, "b.html"), []byte("<p>{{ t(\"tickets.reply\") }}</p>\n"), 0600); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(dir, "out")
	var stdout bytes.Buffer
	code := run([]string{"xlat-extract", "-templates", tmpl, "-output", outDir, "-dry-run", "-verbose"}, &stdout, os.Stderr)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	out := stdout.String()
	for _, want := range []string{
		"Found 2 template files",
		"Extracted 5 unique translation keys",
		"=== common ===",
		"common.edit (default: Edit) [a.pongo2:2]",
		"tickets.reply [b.html:1]",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run output missing %q\n%s", want, out)
		}
	}
	if _, err := os.Stat(outDir); !os.IsNotExist(err) {
		t.Error("dry-run created output directory")
	}
}

func TestRunGenerate(t *testing.T) {
	dir := t.TempDir()
	tmpl := filepath.Join(dir, "templates")
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(tmpl, 0750); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, tmpl)

	// Pre-existing file must be merged, not clobbered.
	if err := os.MkdirAll(outDir, 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "en.json"), []byte(`{"keep":"yes"}`), 0600); err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	code := run([]string{"xlat-extract", "-templates", tmpl, "-output", outDir, "-languages", "en,de"}, &stdout, os.Stderr)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "Successfully extracted 4 translation keys for 2 languages") {
		t.Errorf("stdout = %q", stdout.String())
	}

	enData, err := os.ReadFile(filepath.Join(outDir, "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var en TranslationMap
	if err := json.Unmarshal(enData, &en); err != nil {
		t.Fatal(err)
	}
	if en["keep"] != "yes" {
		t.Errorf("existing en value lost: %v", en)
	}
	common, _ := en["common"].(map[string]interface{})
	if common["save"] != "Save" || common["edit"] != "Edit" {
		t.Errorf("en common = %#v", en["common"])
	}
	admin, _ := en["admin"].(map[string]interface{})
	mods, _ := admin["modules"].(map[string]interface{})
	if mods["[module]"] != "[Module]" {
		t.Errorf("en dynamic key = %#v", admin["modules"])
	}
	if en["queue_index"] != "Queue Index" {
		t.Errorf("en queue_index = %v", en["queue_index"])
	}

	deData, err := os.ReadFile(filepath.Join(outDir, "de.json"))
	if err != nil {
		t.Fatal(err)
	}
	var de TranslationMap
	if err := json.Unmarshal(deData, &de); err != nil {
		t.Fatal(err)
	}
	deCommon, _ := de["common"].(map[string]interface{})
	if deCommon["save"] != "[DE] Save" {
		t.Errorf("de common.save = %v", deCommon["save"])
	}
}

func TestRunGenerateVerbose(t *testing.T) {
	dir := t.TempDir()
	tmpl := filepath.Join(dir, "templates")
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(tmpl, 0750); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, tmpl)

	var stdout bytes.Buffer
	if code := run([]string{"xlat-extract", "-templates", tmpl, "-output", outDir, "-languages", "en", "-verbose"}, &stdout, os.Stderr); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stdout.String(), "Wrote "+filepath.Join(outDir, "en.json")+" with 4 keys") {
		t.Errorf("verbose output = %q", stdout.String())
	}
}

func TestRunBadTemplatesDir(t *testing.T) {
	var stderr bytes.Buffer
	code := run([]string{"xlat-extract", "-templates", filepath.Join(t.TempDir(), "missing")}, io.Discard, &stderr)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Error finding template files") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestRunBadFlag(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"xlat-extract", "-bogus"}, io.Discard, &stderr); code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
}
