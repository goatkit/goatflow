package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupDir(t *testing.T, en, de string) string {
	t.Helper()
	dir := t.TempDir()
	if en != "" {
		if err := os.WriteFile(filepath.Join(dir, "en.json"), []byte(en), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if de != "" {
		if err := os.WriteFile(filepath.Join(dir, "de.json"), []byte(de), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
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

func TestRunHappyPath(t *testing.T) {
	dir := setupDir(t, `{"keep":"me"}`, `{"keep":"behalt"}`)

	var stdout bytes.Buffer
	code := run([]string{"add-ticket-translations", dir}, &stdout, nil)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stdout.String(), "Successfully added ticket translations to en.json") {
		t.Errorf("stdout = %q", stdout.String())
	}
	if !strings.Contains(stdout.String(), "Successfully added ticket translations to de.json") {
		t.Errorf("stdout = %q", stdout.String())
	}

	en := readJSON(t, filepath.Join(dir, "en.json"))
	if en["keep"] != "me" {
		t.Error("existing en key lost")
	}
	agent, _ := en["agent"].(map[string]interface{})
	ticket, _ := agent["ticket"].(map[string]interface{})
	zoom, _ := ticket["zoom"].(map[string]interface{})
	if zoom["title"] != "Ticket Zoom" {
		t.Errorf("zoom title = %v", zoom["title"])
	}
	tickets, _ := en["tickets"].(map[string]interface{})
	if tickets["reply"] != "Reply" || tickets["linked_tickets"] != "Linked Tickets" || tickets["miscellaneous"] != "Misc" {
		t.Errorf("en tickets = %#v", en["tickets"])
	}
	customer, _ := en["customer"].(map[string]interface{})
	if customer["company"] != "Company" || customer["email"] != "Email" {
		t.Errorf("en customer = %#v", en["customer"])
	}

	de := readJSON(t, filepath.Join(dir, "de.json"))
	if de["keep"] != "behalt" {
		t.Error("existing de key lost")
	}
	deTickets, _ := de["tickets"].(map[string]interface{})
	if deTickets["reply"] != "Antworten" || deTickets["email"] != "E-Mail" {
		t.Errorf("de tickets = %#v", de["tickets"])
	}
	deCustomer, _ := de["customer"].(map[string]interface{})
	if deCustomer["company"] != "Firma" || deCustomer["phone"] != "Telefon" {
		t.Errorf("de customer = %#v", de["customer"])
	}
	deAgent, _ := de["agent"].(map[string]interface{})
	deTicket, _ := deAgent["ticket"].(map[string]interface{})
	deZoom, _ := deTicket["zoom"].(map[string]interface{})
	if deZoom["title"] != "Ticket Zoom" {
		t.Errorf("de zoom title = %v (kept English historically)", deZoom["title"])
	}
}

func TestRunMissingEnFile(t *testing.T) {
	dir := setupDir(t, "", "{}")
	var stdout bytes.Buffer
	code := run([]string{"add-ticket-translations", dir}, &stdout, nil)
	if code != 0 {
		t.Errorf("historical behaviour: errors exit 0, got %d", code)
	}
	if !strings.Contains(stdout.String(), "Error reading file:") {
		t.Errorf("stdout = %q", stdout.String())
	}
	if strings.Contains(stdout.String(), "German") {
		t.Errorf("German pass should not run: %q", stdout.String())
	}
}

func TestRunBadEnJSON(t *testing.T) {
	dir := setupDir(t, `nope`, "")
	var stdout bytes.Buffer
	if code := run([]string{"add-ticket-translations", dir}, &stdout, nil); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stdout.String(), "Error parsing JSON:") {
		t.Errorf("stdout = %q", stdout.String())
	}
}

func TestRunMissingDeFile(t *testing.T) {
	dir := setupDir(t, `{}`, "")
	var stdout bytes.Buffer
	if code := run([]string{"add-ticket-translations", dir}, &stdout, nil); code != 0 {
		t.Fatalf("exit %d", code)
	}
	out := stdout.String()
	if !strings.Contains(out, "Successfully added ticket translations to en.json") {
		t.Errorf("en pass should complete: %q", out)
	}
	if !strings.Contains(out, "Error reading German file:") {
		t.Errorf("stdout = %q", out)
	}
}

func TestRunMalformedSectionsRepaired(t *testing.T) {
	// Non-map agent/tickets/customer sections historically panicked on the
	// type assertion; they must now be replaced.
	dir := setupDir(t, `{"agent":"x","tickets":7,"customer":true}`, `{"agent":[],"tickets":{},"customer":"y"}`)
	var stdout bytes.Buffer
	if code := run([]string{"add-ticket-translations", dir}, &stdout, nil); code != 0 {
		t.Fatalf("exit %d", code)
	}
	en := readJSON(t, filepath.Join(dir, "en.json"))
	tickets, ok := en["tickets"].(map[string]interface{})
	if !ok || tickets["reply"] != "Reply" {
		t.Fatalf("en tickets not repaired: %#v", en["tickets"])
	}
	de := readJSON(t, filepath.Join(dir, "de.json"))
	agent, ok := de["agent"].(map[string]interface{})
	if !ok {
		t.Fatalf("de agent not repaired: %#v", de["agent"])
	}
	if _, ok := agent["ticket"].(map[string]interface{}); !ok {
		t.Error("de agent.ticket missing after repair")
	}
}
