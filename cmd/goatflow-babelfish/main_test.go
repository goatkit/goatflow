package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGetLanguageName(t *testing.T) {
	if got := getLanguageName("en"); got != "English" {
		t.Errorf("getLanguageName(en) = %q, want English", got)
	}
	if got := getLanguageName("de"); got != "German" {
		t.Errorf("getLanguageName(de) = %q, want German", got)
	}
	if got := getLanguageName("zz"); got != "zz" {
		t.Errorf("getLanguageName(zz) = %q, want code fallback zz", got)
	}
}

func TestSetNestedValue(t *testing.T) {
	m := map[string]interface{}{}
	setNestedValue(m, "admin.common.save", "Save")

	admin, ok := m["admin"].(map[string]interface{})
	if !ok {
		t.Fatalf("admin not a nested map: %#v", m["admin"])
	}
	common, ok := admin["common"].(map[string]interface{})
	if !ok {
		t.Fatalf("common not a nested map: %#v", admin["common"])
	}
	if common["save"] != "Save" {
		t.Errorf("save = %v, want Save", common["save"])
	}

	// Second write reuses the existing intermediate maps and overwrites the leaf.
	setNestedValue(m, "admin.common.save", "Save Changed")
	setNestedValue(m, "admin.other.key", "V")
	if common["save"] != "Save Changed" {
		t.Errorf("save = %v, want Save Changed", common["save"])
	}
	if _, ok := admin["other"].(map[string]interface{}); !ok {
		t.Errorf("other not created as map: %#v", admin["other"])
	}
}

func TestExportToCSV(t *testing.T) {
	m := map[string]interface{}{
		"top":    "Top Value",
		"num":    42, // non-string, non-map: must be skipped
		"nested": map[string]interface{}{"inner": "Inner Value"},
	}

	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	if err := exportToCSV(m, "admin", w); err != nil {
		t.Fatalf("exportToCSV: %v", err)
	}
	w.Flush()

	records, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatalf("reading CSV: %v", err)
	}

	got := map[string]string{}
	for _, rec := range records {
		got[rec[0]] = rec[1]
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 rows (numeric value skipped), got %d: %v", len(got), got)
	}
	if got["admin.top"] != "Top Value" {
		t.Errorf("admin.top = %q", got["admin.top"])
	}
	if got["admin.nested.inner"] != "Inner Value" {
		t.Errorf("admin.nested.inner = %q", got["admin.nested.inner"])
	}
}

func TestExportToCSVNoPrefix(t *testing.T) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	if err := exportToCSV(map[string]interface{}{"solo": "One"}, "", w); err != nil {
		t.Fatal(err)
	}
	w.Flush()
	recs, _ := csv.NewReader(&buf).ReadAll()
	if len(recs) != 1 || recs[0][0] != "solo" || recs[0][1] != "One" {
		t.Errorf("unexpected rows: %v", recs)
	}
}

func TestRunCoverageCSV(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"babelfish", "-action=coverage", "-format=csv", "-q"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, stderr.String())
	}

	recs, err := csv.NewReader(strings.NewReader(stdout.String())).ReadAll()
	if err != nil {
		t.Fatalf("coverage CSV does not parse: %v\n%s", err, stdout.String())
	}
	if len(recs) < 2 {
		t.Fatalf("expected header + rows, got %v", recs)
	}
	header := recs[0]
	if len(header) != 6 || header[0] != "Language" || header[5] != "Coverage %" {
		t.Fatalf("unexpected header: %v", header)
	}

	foundEN := false
	for _, rec := range recs[1:] {
		if len(rec) != 6 {
			t.Fatalf("row with %d fields: %v", len(rec), rec)
		}
		if rec[1] == "en" {
			foundEN = true
			if rec[3] != rec[2] {
				t.Errorf("en translated (%s) != total (%s)", rec[3], rec[2])
			}
			if rec[5] != "100.0" {
				t.Errorf("en coverage = %s, want 100.0", rec[5])
			}
			if rec[0] != "English" {
				t.Errorf("en language name = %q", rec[0])
			}
		}
	}
	if !foundEN {
		t.Error("no en row in coverage CSV")
	}
}

func TestRunCoverageTextAndArt(t *testing.T) {
	var withArt bytes.Buffer
	if code := run([]string{"babelfish", "-action=coverage"}, &withArt, io.Discard); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(withArt.String(), "GoatFlow-BABELFISH") {
		t.Error("ASCII art missing from default coverage output")
	}
	if !strings.Contains(withArt.String(), "Translation Coverage Report") {
		t.Error("coverage report header missing")
	}

	var quiet bytes.Buffer
	if code := run([]string{"babelfish", "-action=coverage", "-q"}, &quiet, io.Discard); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(quiet.String(), "GoatFlow-BABELFISH") {
		t.Error("ASCII art leaked into quiet mode")
	}
}

func TestRunCoverageJSON(t *testing.T) {
	var stdout bytes.Buffer
	if code := run([]string{"babelfish", "-action=coverage", "-format=json", "-q"}, &stdout, io.Discard); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var coverages []struct {
		Language string  `json:"Language"`
		Code     string  `json:"Code"`
		Coverage float64 `json:"Coverage"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &coverages); err != nil {
		t.Fatalf("coverage JSON does not parse: %v", err)
	}
	if len(coverages) == 0 {
		t.Fatal("empty coverage JSON")
	}
}

func TestRunMissingRequiresLang(t *testing.T) {
	var stderr bytes.Buffer
	code := run([]string{"babelfish", "-action=missing", "-q"}, io.Discard, &stderr)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Language code required for missing action") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestRunMissingTextTruncation(t *testing.T) {
	var stdout bytes.Buffer
	// zz is not a real language, so every base key is missing: far more than
	// the 20-key text cap.
	if code := run([]string{"babelfish", "-action=missing", "-lang=zz", "-q"}, &stdout, io.Discard); code != 0 {
		t.Fatalf("exit %d", code)
	}
	out := stdout.String()
	if !strings.Contains(out, "Missing Translations for zz (zz)") {
		t.Error("missing header not found")
	}
	if !strings.Contains(out, "Use -v flag to see all missing keys") {
		t.Error("truncation hint not found for large missing set")
	}
	if strings.Contains(out, "... and ") == false {
		t.Error("expected '... and N more' line")
	}
}

func TestRunMissingCSV(t *testing.T) {
	var stdout bytes.Buffer
	if code := run([]string{"babelfish", "-action=missing", "-lang=zz", "-format=csv", "-q"}, &stdout, io.Discard); code != 0 {
		t.Fatalf("exit %d", code)
	}
	recs, err := csv.NewReader(strings.NewReader(stdout.String())).ReadAll()
	if err != nil {
		t.Fatalf("missing CSV does not parse: %v", err)
	}
	if recs[0][0] != "Key" || recs[0][1] != "English Value" {
		t.Errorf("unexpected header %v", recs[0])
	}
	if len(recs) < 2 {
		t.Error("expected missing rows for unsupported language")
	}
}

func TestRunValidateLanguage(t *testing.T) {
	var stdout bytes.Buffer
	if code := run([]string{"babelfish", "-action=validate", "-lang=zz", "-q"}, &stdout, io.Discard); code != 0 {
		t.Fatalf("exit %d", code)
	}
	out := stdout.String()
	for _, want := range []string{
		"Validation Report for zz (zz)",
		"Coverage: 0.0%",
		"Extra Keys: 0",
		"Issues found:",
		"Use -v flag for detailed list",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q", want)
		}
	}
}

func TestRunValidateAll(t *testing.T) {
	var stdout bytes.Buffer
	if code := run([]string{"babelfish", "-action=validate", "-q"}, &stdout, io.Discard); code != 0 {
		t.Fatalf("exit %d", code)
	}
	out := stdout.String()
	if !strings.Contains(out, "Validating All Languages") {
		t.Error("validate-all header missing")
	}
	if strings.Count(out, "Validation Report for ") < 2 {
		t.Error("expected a report per supported language")
	}
}

func TestRunExport(t *testing.T) {
	dir := t.TempDir()

	csvPath := filepath.Join(dir, "en.csv")
	var stdout bytes.Buffer
	code := run([]string{"babelfish", "-action=export", "-lang=en", "-file=" + csvPath, "-format=csv", "-q"}, &stdout, io.Discard)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	data, err := os.ReadFile(csvPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), "key,value") {
		t.Errorf("CSV export missing header: %.60q", data)
	}
	if len(data) < 100 {
		t.Error("CSV export suspiciously small")
	}
	if !strings.Contains(stdout.String(), "Exported en translations to "+csvPath+" (CSV format)") {
		t.Errorf("stdout = %q", stdout.String())
	}

	jsonPath := filepath.Join(dir, "en.json")
	if code := run([]string{"babelfish", "-action=export", "-lang=en", "-file=" + jsonPath, "-q"}, &stdout, io.Discard); code != 0 {
		t.Fatalf("json export exit %d", code)
	}
	var exported map[string]interface{}
	data, err = os.ReadFile(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &exported); err != nil {
		t.Fatalf("JSON export does not parse: %v", err)
	}
	if len(exported) == 0 {
		t.Error("JSON export empty")
	}
}

func TestRunExportUnknownLang(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "zz.json")
	var stderr bytes.Buffer
	code := run([]string{"babelfish", "-action=export", "-lang=zz", "-file=" + target, "-q"}, io.Discard, &stderr)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Language zz not found") {
		t.Errorf("stderr = %q", stderr.String())
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Error("export wrote a file for an unknown language")
	}
}

func TestRunExportRequiresArgs(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"babelfish", "-action=export", "-q"}, io.Discard, &stderr); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Language code and file path required for export") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestRunImportCSV(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "internal", "i18n", "translations"), 0750); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)

	in := filepath.Join(root, "in.csv")
	if err := os.WriteFile(in, []byte("key,value\nadmin.common.actions.new,New\nplain,Val\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	code := run([]string{"babelfish", "-action=import", "-lang=en", "-file=" + in, "-format=csv", "-q"}, &stdout, io.Discard)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}

	data, err := os.ReadFile(filepath.Join(root, "internal", "i18n", "translations", "en.json"))
	if err != nil {
		t.Fatalf("import did not write en.json: %v", err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	admin, _ := m["admin"].(map[string]interface{})
	common, _ := admin["common"].(map[string]interface{})
	actions, _ := common["actions"].(map[string]interface{})
	if actions["new"] != "New" {
		t.Errorf("nested import value = %v", actions["new"])
	}
	if m["plain"] != "Val" {
		t.Errorf("flat import value = %v", m["plain"])
	}
	if !strings.Contains(stdout.String(), "Imported translations from "+in+" to internal/i18n/translations/en.json") {
		t.Errorf("stdout = %q", stdout.String())
	}
}

func TestRunImportJSON(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "internal", "i18n", "translations"), 0750); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)

	in := filepath.Join(root, "in.json")
	if err := os.WriteFile(in, []byte(`{"a":{"b":"v"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	if code := run([]string{"babelfish", "-action=import", "-lang=de", "-file=" + in, "-q"}, &stdout, io.Discard); code != 0 {
		t.Fatalf("exit %d", code)
	}
	data, err := os.ReadFile(filepath.Join(root, "internal", "i18n", "translations", "de.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"b": "v"`) {
		t.Errorf("imported JSON = %s", data)
	}
}

func TestRunImportRejectsPathTraversalLang(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(deep, 0750); err != nil {
		t.Fatal(err)
	}
	t.Chdir(deep)

	in := filepath.Join(deep, "in.json")
	if err := os.WriteFile(in, []byte(`{"x":"y"}`), 0600); err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer
	code := run([]string{"babelfish", "-action=import", "-lang=../../../../evil", "-file=" + in, "-q"}, io.Discard, &stderr)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Unsupported language code") {
		t.Errorf("stderr = %q", stderr.String())
	}
	// No evil.json (or anything escaped) may appear anywhere under root.
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Name() == "evil.json" {
			t.Errorf("traversal write escaped: %s", path)
		}
		return nil
	})
}

func TestRunImportErrors(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)

	// Missing file.
	var stderr bytes.Buffer
	if code := run([]string{"babelfish", "-action=import", "-lang=en", "-file=" + filepath.Join(root, "nope.json"), "-q"}, io.Discard, &stderr); code != 1 {
		t.Errorf("missing file exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Error opening file") {
		t.Errorf("stderr = %q", stderr.String())
	}

	// Malformed CSV (inconsistent field counts).
	bad := filepath.Join(root, "bad.csv")
	if err := os.WriteFile(bad, []byte("key,value\na,b,c\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := run([]string{"babelfish", "-action=import", "-lang=en", "-file=" + bad, "-format=csv", "-q"}, io.Discard, &stderr); code != 1 {
		t.Errorf("bad CSV exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Error reading CSV") {
		t.Errorf("stderr = %q", stderr.String())
	}

	// Malformed JSON.
	badJSON := filepath.Join(root, "bad.json")
	if err := os.WriteFile(badJSON, []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := run([]string{"babelfish", "-action=import", "-lang=en", "-file=" + badJSON, "-q"}, io.Discard, &stderr); code != 1 {
		t.Errorf("bad JSON exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Error decoding JSON") {
		t.Errorf("stderr = %q", stderr.String())
	}

	// Missing required flags.
	stderr.Reset()
	if code := run([]string{"babelfish", "-action=import", "-q"}, io.Discard, &stderr); code != 1 {
		t.Errorf("missing flags exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Language code and file path required for import") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestRunHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"babelfish", "-help"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stdout.String(), "GoatFlow-BABELFISH") {
		t.Error("help should print ASCII art by default")
	}
	if !strings.Contains(stderr.String(), "Usage: goatflow-babelfish [options]") {
		t.Error("help usage missing")
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"babelfish", "-help", "-q"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(stdout.String(), "GoatFlow-BABELFISH") {
		t.Error("quiet help should skip ASCII art")
	}
}

func TestRunUnknownAction(t *testing.T) {
	var stderr bytes.Buffer
	code := run([]string{"babelfish", "-action=bogus", "-q"}, io.Discard, &stderr)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Unknown action: bogus") {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestRunBadFlag(t *testing.T) {
	var stderr bytes.Buffer
	code := run([]string{"babelfish", "-bogus"}, io.Discard, &stderr)
	if code != 2 {
		t.Errorf("exit %d, want 2 (flag parse error)", code)
	}
}
