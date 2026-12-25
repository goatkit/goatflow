package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeJSON(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func readJSON(t *testing.T, path string) map[string]interface{} {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return m
}

func setupDir(t *testing.T, en, de string) string {
	t.Helper()
	dir := t.TempDir()
	if en != "" {
		writeJSON(t, filepath.Join(dir, "en.json"), en)
	}
	if de != "" {
		writeJSON(t, filepath.Join(dir, "de.json"), de)
	}
	return dir
}

func TestRunHappyPath(t *testing.T) {
	dir := setupDir(t, `{"keep":"me"}`, `{}`)

	var stdout bytes.Buffer
	code := run([]string{"add-translations", dir}, &stdout, nil)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stdout.String(), "Successfully added common translations to en.json") {
		t.Errorf("stdout = %q", stdout.String())
	}
	if !strings.Contains(stdout.String(), "Successfully added common translations to de.json") {
		t.Errorf("stdout = %q", stdout.String())
	}

	en := readJSON(t, filepath.Join(dir, "en.json"))
	if en["keep"] != "me" {
		t.Error("existing en key lost")
	}
	admin, _ := en["admin"].(map[string]interface{})
	common, _ := admin["common"].(map[string]interface{})
	actions, _ := common["actions"].(map[string]interface{})
	if actions["new"] != "New" || actions["toggle_status"] != "Toggle Status" {
		t.Errorf("en common actions = %#v", common["actions"])
	}
	if common["selected"] != "selected" {
		t.Errorf("en selected = %v", common["selected"])
	}
	modules, _ := admin["modules"].(map[string]interface{})
	queue, _ := modules["queue"].(map[string]interface{})
	qActions, _ := queue["actions"].(map[string]interface{})
	if qActions["new"] != "New Queue" {
		t.Errorf("queue actions = %#v", queue["actions"])
	}
	if queue["delete_confirm"] != "Are you sure you want to delete this queue? This action cannot be undone." {
		t.Errorf("queue delete_confirm = %v", queue["delete_confirm"])
	}
	sla, _ := modules["sla"].(map[string]interface{})
	if sla["delete_title"] != "Delete Sla" {
		t.Errorf("sla delete_title = %v", sla["delete_title"])
	}

	de := readJSON(t, filepath.Join(dir, "de.json"))
	deAdmin, _ := de["admin"].(map[string]interface{})
	deCommon, _ := deAdmin["common"].(map[string]interface{})
	deActions, _ := deCommon["actions"].(map[string]interface{})
	if deActions["new"] != "Neu" || deActions["delete"] != "Löschen" {
		t.Errorf("de common actions = %#v", deCommon["actions"])
	}
	deModules, _ := deAdmin["modules"].(map[string]interface{})
	priority, _ := deModules["priority"].(map[string]interface{})
	if priority["edit_title"] != "Priorität bearbeiten" {
		t.Errorf("priority edit_title = %v", priority["edit_title"])
	}
	if priority["delete_confirm"] != "Sind Sie sicher, dass Sie diese Priorität löschen möchten? Diese Aktion kann nicht rückgängig gemacht werden." {
		t.Errorf("priority delete_confirm = %v", priority["delete_confirm"])
	}
}

func TestRunDefaultDir(t *testing.T) {
	root := t.TempDir()
	inner := filepath.Join(root, "internal", "i18n", "translations")
	if err := os.MkdirAll(inner, 0750); err != nil {
		t.Fatal(err)
	}
	writeJSON(t, filepath.Join(inner, "en.json"), `{}`)
	writeJSON(t, filepath.Join(inner, "de.json"), `{}`)
	t.Chdir(root)

	var stdout bytes.Buffer
	if code := run([]string{"add-translations"}, &stdout, nil); code != 0 {
		t.Fatalf("exit %d", code)
	}
	en := readJSON(t, filepath.Join(inner, "en.json"))
	admin, _ := en["admin"].(map[string]interface{})
	if admin == nil {
		t.Fatal("default dir run did not update en.json")
	}
}

func TestRunMissingEnFile(t *testing.T) {
	dir := setupDir(t, "", "{}")
	var stdout bytes.Buffer
	code := run([]string{"add-translations", dir}, &stdout, nil)
	if code != 0 {
		t.Errorf("historical behaviour: errors exit 0, got %d", code)
	}
	if !strings.Contains(stdout.String(), "Error reading file:") {
		t.Errorf("stdout = %q", stdout.String())
	}
	// German pass must not run when English failed.
	if strings.Contains(stdout.String(), "de.json") {
		t.Errorf("unexpected German processing: %q", stdout.String())
	}
}

func TestRunBadEnJSON(t *testing.T) {
	dir := setupDir(t, `{oops}`, "")
	var stdout bytes.Buffer
	if code := run([]string{"add-translations", dir}, &stdout, nil); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stdout.String(), "Error parsing JSON:") {
		t.Errorf("stdout = %q", stdout.String())
	}
}

func TestRunMissingDeFile(t *testing.T) {
	dir := setupDir(t, `{}`, "")
	var stdout bytes.Buffer
	if code := run([]string{"add-translations", dir}, &stdout, nil); code != 0 {
		t.Fatalf("exit %d", code)
	}
	out := stdout.String()
	if !strings.Contains(out, "Successfully added common translations to en.json") {
		t.Errorf("en pass should complete: %q", out)
	}
	if !strings.Contains(out, "Error reading German file:") {
		t.Errorf("stdout = %q", out)
	}
}

func TestRunMalformedAdminSectionRepaired(t *testing.T) {
	// Historically a non-map admin section panicked on the type assertion;
	// it must now be replaced by a usable map.
	dir := setupDir(t, `{"admin":"oops"}`, `{"admin":42}`)
	var stdout bytes.Buffer
	if code := run([]string{"add-translations", dir}, &stdout, nil); code != 0 {
		t.Fatalf("exit %d", code)
	}
	en := readJSON(t, filepath.Join(dir, "en.json"))
	admin, ok := en["admin"].(map[string]interface{})
	if !ok {
		t.Fatalf("admin not repaired: %#v", en["admin"])
	}
	if _, ok := admin["common"].(map[string]interface{}); !ok {
		t.Error("common section missing after repair")
	}
}

func TestCapitalize(t *testing.T) {
	if got := capitalize("queue"); got != "Queue" {
		t.Errorf("got %q", got)
	}
	if got := capitalize(""); got != "" {
		t.Errorf("got %q", got)
	}
	if got := capitalize("sla"); got != "Sla" {
		t.Errorf("got %q", got)
	}
}
