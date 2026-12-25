package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("not JSON: %q: %v", s, err)
	}
	return m
}

func TestHandleHelloDefaultAndNamed(t *testing.T) {
	for in, want := range map[string]string{
		"":               "Hello from WASM, World!",
		`{"name":"Ada"}`: "Hello from WASM, Ada!",
		`{"name":""}`:    "Hello from WASM, World!",
		`{"name":42}`:    "Hello from WASM, World!",
		`{"other":"x"}`:  "Hello from WASM, World!",
		`{broken`:        "Hello from WASM, World!",
		`[]`:             "Hello from WASM, World!",
	} {
		got := decode(t, handleHello(in))
		if got["message"] != want || got["runtime"] != "tinygo-wasm" {
			t.Errorf("handleHello(%q) = %v, want message %q", in, got, want)
		}
	}
	// Non-ASCII names survive verbatim.
	if got := decode(t, handleHello(`{"name":"Jürgen"}`)); got["message"] != "Hello from WASM, Jürgen!" {
		t.Fatalf("unicode name: %v", got)
	}
}

func TestHandleWidgetAndHealth(t *testing.T) {
	w := decode(t, handleWidget())
	html, _ := w["html"].(string)
	if !strings.Contains(html, `class="hello-wasm-widget"`) || !strings.Contains(html, "Hello from WASM!") {
		t.Fatalf("widget html: %q", html)
	}
	h := decode(t, handleHealthPing())
	if h["status"] != "ok" || h["runtime"] != "tinygo-wasm" || h["version"] != "1.0.0" {
		t.Fatalf("health: %v", h)
	}
}
