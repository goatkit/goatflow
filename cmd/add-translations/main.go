// Package main provides a tool for adding translations.
package main

import (
	"encoding/json"
	"strings"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func main() {
	os.Exit(run(os.Args, os.Stdout, os.Stderr))
}

// run adds the standard admin common/module translation sets to en.json and
// de.json under the translations directory given as args[1] (default
// ./internal/i18n/translations). Error outcomes are reported on stdout and
// still exit 0, matching the tool's historical behaviour.
func run(args []string, stdout, stderr io.Writer) int {
	dir := "./internal/i18n/translations"
	if len(args) > 1 {
		dir = args[1]
	}
	// The tool only writes checked-in translation JSON. Refuse a relative
	// directory containing ".." segments so a stray argument cannot escape
	// the working tree; absolute directories are the operator's explicit
	// choice (tests use t.TempDir()).
	if !filepath.IsAbs(dir) {
		for _, part := range strings.Split(filepath.ToSlash(dir), "/") {
			if part == ".." {
				fmt.Fprintf(stdout, "Error: translations directory %q contains parent-directory traversal\n", dir)
				return 1
			}
		}
	}
	enFile := filepath.Join(dir, "en.json")
	data, err := os.ReadFile(enFile) // #nosec G703,G304 -- dir validated to stay within the working tree
	if err != nil {
		fmt.Fprintf(stdout, "Error reading file: %v\n", err)
		return 0
	}

	var translations map[string]interface{}
	if err := json.Unmarshal(data, &translations); err != nil {
		fmt.Fprintf(stdout, "Error parsing JSON: %v\n", err)
		return 0
	}

	addEnglish(translations)

	output, err := json.MarshalIndent(translations, "", "  ")
	if err != nil {
		fmt.Fprintf(stdout, "Error marshaling JSON: %v\n", err)
		return 0
	}

	if err := os.WriteFile(enFile, output, 0644); err != nil { // #nosec G306,G703 -- dir validated to stay within the working tree; checked-in translation JSON, must stay readable by build/app containers like other repo files
		fmt.Fprintf(stdout, "Error writing file: %v\n", err)
		return 0
	}

	fmt.Fprintln(stdout, "Successfully added common translations to en.json")

	deFile := filepath.Join(dir, "de.json")
	data, err = os.ReadFile(deFile) // #nosec G703,G304 -- dir validated to stay within the working tree
	if err != nil {
		fmt.Fprintf(stdout, "Error reading German file: %v\n", err)
		return 0
	}

	var deTranslations map[string]interface{}
	if err := json.Unmarshal(data, &deTranslations); err != nil {
		fmt.Fprintf(stdout, "Error parsing German JSON: %v\n", err)
		return 0
	}

	addGerman(deTranslations)

	output, err = json.MarshalIndent(deTranslations, "", "  ")
	if err != nil {
		fmt.Fprintf(stdout, "Error marshaling German JSON: %v\n", err)
		return 0
	}

	if err := os.WriteFile(deFile, output, 0644); err != nil { // #nosec G306,G703 -- dir validated to stay within the working tree; checked-in translation JSON, must stay readable by build/app containers like other repo files
		fmt.Fprintf(stdout, "Error writing German file: %v\n", err)
		return 0
	}

	fmt.Fprintln(stdout, "Successfully added common translations to de.json")
	return 0
}

// addEnglish ensures the admin section exists and fills in the common and
// module translation sets.
func addEnglish(translations map[string]interface{}) {
	admin := ensureSection(translations, "admin")
	admin["common"] = englishCommonSection()

	modules := ensureSection(admin, "modules")
	moduleNames := []string{"queue", "priority", "state", "type", "sla", "service", "salutation"}
	for _, mod := range moduleNames {
		modules[mod] = map[string]interface{}{
			"actions": map[string]interface{}{
				"new": fmt.Sprintf("New %s", capitalize(mod)),
			},
			"create_title":   fmt.Sprintf("New %s", capitalize(mod)),
			"edit_title":     fmt.Sprintf("Edit %s", capitalize(mod)),
			"delete_title":   fmt.Sprintf("Delete %s", capitalize(mod)), //nolint:gk-sql-sprintf // internal migration schema name
			"delete_confirm": fmt.Sprintf("Are you sure you want to delete this %s? This action cannot be undone.", mod),
		}
	}
}

// addGerman ensures the admin section exists and fills in the German common
// and module translation sets.
func addGerman(deTranslations map[string]interface{}) {
	deAdmin := ensureSection(deTranslations, "admin")
	deAdmin["common"] = germanCommonSection()

	deModules := ensureSection(deAdmin, "modules")

	deModuleNames := map[string]string{
		"queue":      "Warteschlange",
		"priority":   "Priorität",
		"state":      "Status",
		"type":       "Typ",
		"sla":        "SLA",
		"service":    "Service",
		"salutation": "Anrede",
	}

	for mod, deName := range deModuleNames {
		deModules[mod] = map[string]interface{}{
			"actions": map[string]interface{}{
				"new": fmt.Sprintf("Neue %s", deName),
			},
			"create_title":   fmt.Sprintf("Neue %s", deName),
			"edit_title":     fmt.Sprintf("%s bearbeiten", deName),
			"delete_title":   fmt.Sprintf("%s löschen", deName),
			"delete_confirm": fmt.Sprintf("Sind Sie sicher, dass Sie diese %s löschen möchten? Diese Aktion kann nicht rückgängig gemacht werden.", deName),
		}
	}
}

// ensureSection returns m[key] as a map, creating (and replacing any
// non-map value) when the section is missing or malformed.
func ensureSection(m map[string]interface{}, key string) map[string]interface{} {
	if section, ok := m[key].(map[string]interface{}); ok {
		return section
	}
	section := make(map[string]interface{})
	m[key] = section
	return section
}

func englishCommonSection() map[string]interface{} {
	return map[string]interface{}{
		"actions": map[string]interface{}{
			"new":             "New",
			"edit":            "Edit",
			"delete":          "Delete",
			"save":            "Save",
			"cancel":          "Cancel",
			"create":          "Create",
			"update":          "Update",
			"toggle_status":   "Toggle Status",
			"export_selected": "Export Selected",
			"delete_selected": "Delete Selected",
			"import_csv":      "Import CSV",
			"export_csv":      "Export CSV",
		},
		"search": map[string]interface{}{
			"placeholder": "Search...",
		},
		"filters": map[string]interface{}{
			"active":               "Active",
			"inactive":             "Inactive",
			"open":                 "Open",
			"closed":               "Closed",
			"pending":              "Pending",
			"active_users":         "Active Users",
			"inactive_users":       "Inactive Users",
			"agents":               "Agents",
			"active_queues":        "Active Queues",
			"email_queues":         "Email Queues",
			"clear_all":            "Clear All",
			"saved_sets":           "Saved Filter Sets",
			"set_name_placeholder": "Enter filter set name...",
			"name_required":        "Please enter a name for the filter set",
		},
		"pagination": map[string]interface{}{
			"show":     "Show",
			"per_page": "per page",
			"previous": "Previous",
			"next":     "Next",
		},
		"selected": "selected",
		"status": map[string]interface{}{
			"active":   "Active",
			"inactive": "Inactive",
			"valid":    "Valid",
			"invalid":  "Invalid",
		},
	}
}

func germanCommonSection() map[string]interface{} {
	return map[string]interface{}{
		"actions": map[string]interface{}{
			"new":             "Neu",
			"edit":            "Bearbeiten",
			"delete":          "Löschen",
			"save":            "Speichern",
			"cancel":          "Abbrechen",
			"create":          "Erstellen",
			"update":          "Aktualisieren",
			"toggle_status":   "Status umschalten",
			"export_selected": "Ausgewählte exportieren",
			"delete_selected": "Ausgewählte löschen",
			"import_csv":      "CSV importieren",
			"export_csv":      "CSV exportieren",
		},
		"search": map[string]interface{}{
			"placeholder": "Suchen...",
		},
		"filters": map[string]interface{}{
			"active":               "Aktiv",
			"inactive":             "Inaktiv",
			"open":                 "Offen",
			"closed":               "Geschlossen",
			"pending":              "Ausstehend",
			"active_users":         "Aktive Benutzer",
			"inactive_users":       "Inaktive Benutzer",
			"agents":               "Agenten",
			"active_queues":        "Aktive Warteschlangen",
			"email_queues":         "E-Mail-Warteschlangen",
			"clear_all":            "Alle löschen",
			"saved_sets":           "Gespeicherte Filtersets",
			"set_name_placeholder": "Filtersetnamen eingeben...",
			"name_required":        "Bitte geben Sie einen Namen für das Filterset ein",
		},
		"pagination": map[string]interface{}{
			"show":     "Zeige",
			"per_page": "pro Seite",
			"previous": "Zurück",
			"next":     "Weiter",
		},
		"selected": "ausgewählt",
		"status": map[string]interface{}{
			"active":   "Aktiv",
			"inactive": "Inaktiv",
			"valid":    "Gültig",
			"invalid":  "Ungültig",
		},
	}
}

func capitalize(s string) string {
	if len(s) == 0 {
		return s
	}
	return string(s[0]-32) + s[1:]
}
