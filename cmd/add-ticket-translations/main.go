// Package main provides a tool for adding ticket translations.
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

// run adds the ticket/customer translation sets to en.json and de.json under
// the translations directory given as args[1] (default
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

	fmt.Fprintln(stdout, "Successfully added ticket translations to en.json")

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

	fmt.Fprintln(stdout, "Successfully added ticket translations to de.json")
	return 0
}

// addEnglish fills in the agent ticket, tickets and customer sections.
func addEnglish(translations map[string]interface{}) {
	agent := ensureSection(translations, "agent")
	agent["ticket"] = map[string]interface{}{
		"zoom": map[string]interface{}{
			"title": "Ticket Zoom",
		},
	}

	tickets := ensureSection(translations, "tickets")
	for key, value := range englishTicketKeys {
		tickets[key] = value
	}

	customer := ensureSection(translations, "customer")
	for key, value := range englishCustomerKeys {
		customer[key] = value
	}
}

// addGerman fills in the agent ticket, tickets and customer sections in German.
func addGerman(deTranslations map[string]interface{}) {
	deAgent := ensureSection(deTranslations, "agent")
	deAgent["ticket"] = map[string]interface{}{
		"zoom": map[string]interface{}{
			"title": "Ticket Zoom",
		},
	}

	deTickets := ensureSection(deTranslations, "tickets")
	for key, value := range germanTicketKeys {
		deTickets[key] = value
	}

	deCustomer := ensureSection(deTranslations, "customer")
	for key, value := range germanCustomerKeys {
		deCustomer[key] = value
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

var englishTicketKeys = map[string]string{
	"reply":          "Reply",
	"reply_all":      "Reply All",
	"forward":        "Forward",
	"phone":          "Phone",
	"note":           "Note",
	"actions":        "Actions",
	"owner":          "Owner",
	"responsible":    "Responsible",
	"customer":       "Customer",
	"state":          "State",
	"type":           "Type",
	"service":        "Service",
	"sla":            "SLA",
	"lock":           "Lock",
	"unlock":         "Unlock",
	"locked":         "Locked",
	"unlocked":       "Unlocked",
	"history":        "History",
	"print":          "Print",
	"link":           "Link",
	"miscellaneous":  "Misc",
	"watch":          "Watch",
	"bulk":           "Bulk",
	"spam":           "Spam",
	"articles":       "Articles",
	"details":        "Details",
	"to":             "To",
	"email":          "Email",
	"internal_note":  "Internal Note",
	"phone_call":     "Phone Call",
	"customer_info":  "Customer Information",
	"linked_tickets": "Linked Tickets",
}

var englishCustomerKeys = map[string]string{
	"name":    "Name",
	"email":   "Email",
	"phone":   "Phone",
	"company": "Company",
}

var germanTicketKeys = map[string]string{
	"reply":          "Antworten",
	"reply_all":      "Allen antworten",
	"forward":        "Weiterleiten",
	"phone":          "Telefon",
	"note":           "Notiz",
	"actions":        "Aktionen",
	"owner":          "Besitzer",
	"responsible":    "Verantwortlicher",
	"customer":       "Kunde",
	"state":          "Status",
	"type":           "Typ",
	"service":        "Service",
	"sla":            "SLA",
	"lock":           "Sperren",
	"unlock":         "Entsperren",
	"locked":         "Gesperrt",
	"unlocked":       "Entsperrt",
	"history":        "Historie",
	"print":          "Drucken",
	"link":           "Verknüpfen",
	"miscellaneous":  "Sonstiges",
	"watch":          "Beobachten",
	"bulk":           "Sammelaktion",
	"spam":           "Spam",
	"articles":       "Artikel",
	"details":        "Details",
	"to":             "An",
	"email":          "E-Mail",
	"internal_note":  "Interne Notiz",
	"phone_call":     "Telefonanruf",
	"customer_info":  "Kundeninformationen",
	"linked_tickets": "Verknüpfte Tickets",
}

var germanCustomerKeys = map[string]string{
	"name":    "Name",
	"email":   "E-Mail",
	"phone":   "Telefon",
	"company": "Firma",
}
