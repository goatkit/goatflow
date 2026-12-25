package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeManifest(t *testing.T, path string, routes ...route) {
	t.Helper()
	b, err := json.Marshal(manifest{Routes: routes})
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := os.WriteFile(path, b, 0644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}

func TestKeyAndLoad(t *testing.T) {
	if got := key(route{Method: "GET", Path: "/a"}); got != "GET|/a" {
		t.Errorf("key = %q", got)
	}

	dir := t.TempDir()
	p := filepath.Join(dir, "m.json")
	writeManifest(t, p,
		route{Method: "GET", Path: "/a"},
		route{Method: "POST", Path: "/a"},
	)
	got, err := load(p)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("loaded %d routes, want 2", len(got))
	}
	if got["GET|/a"].Method != "GET" || got["POST|/a"].Path != "/a" {
		t.Errorf("unexpected load result: %v", got)
	}

	if _, err := load(filepath.Join(dir, "missing.json")); err == nil {
		t.Error("load of missing file should fail")
	}
	if err := os.WriteFile(p, []byte("{not json"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := load(p); err == nil {
		t.Error("load of invalid JSON should fail")
	}
}

func TestSameSet(t *testing.T) {
	cases := []struct {
		a, b []string
		want bool
	}{
		{[]string{"a", "b"}, []string{"b", "a"}, true},
		{[]string{"a", "a"}, []string{"a", "a"}, true},
		{[]string{"a", "a"}, []string{"a"}, false},      // length differs
		{[]string{"a", "b"}, []string{"a", "c"}, false}, // membership differs
		{nil, nil, true},
		{[]string{"auth"}, []string{"admin"}, false},
	}
	for _, tc := range cases {
		if got := sameSet(tc.a, tc.b); got != tc.want {
			t.Errorf("sameSet(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestDiffRoutes(t *testing.T) {
	base := map[string]route{
		"GET|/keep":   {Method: "GET", Path: "/keep", Handler: "h1"},
		"GET|/mod":    {Method: "GET", Path: "/mod", Handler: "old"},
		"GET|/gone":   {Method: "GET", Path: "/gone"},
		"GET|/mw":     {Method: "GET", Path: "/mw", Middleware: []string{"a", "b"}},
		"GET|/samemw": {Method: "GET", Path: "/samemw", Middleware: []string{"a", "b"}},
	}
	cur := map[string]route{
		"GET|/keep":   {Method: "GET", Path: "/keep", Handler: "h1"},
		"GET|/mod":    {Method: "GET", Path: "/mod", Handler: "new"},
		"GET|/new":    {Method: "GET", Path: "/new"},
		"GET|/mw":     {Method: "GET", Path: "/mw", Middleware: []string{"b", "a"}}, // same set, reordered
		"GET|/samemw": {Method: "GET", Path: "/samemw", Middleware: []string{"a", "c"}},
		"POST|/zzz":   {Method: "POST", Path: "/zzz"},
	}

	d := diffRoutes(base, cur)

	if len(d.Added) != 2 {
		t.Fatalf("added = %v, want 2", d.Added)
	}
	// sorted by method then path: GET|/new before POST|/zzz
	if d.Added[0].Path != "/new" || d.Added[1].Path != "/zzz" {
		t.Errorf("added not sorted: %v", d.Added)
	}
	if len(d.Removed) != 1 || d.Removed[0].Path != "/gone" {
		t.Errorf("removed = %v, want [/gone]", d.Removed)
	}
	if len(d.Changed) != 2 {
		t.Fatalf("changed = %v, want 2 (/mod handler, /samemw middleware)", d.Changed)
	}
	byPath := map[string]map[string][2]interface{}{}
	for _, c := range d.Changed {
		changes, ok := c["changes"].(map[string][2]interface{})
		if !ok {
			t.Fatalf("changed entry %v has unexpected changes type %T", c, c["changes"])
		}
		byPath[c["path"].(string)] = changes
	}
	mod, ok := byPath["/mod"]
	if !ok {
		t.Fatalf("/mod handler change missing from %v", d.Changed)
	}
	if got := mod["handler"]; got[0] != "old" || got[1] != "new" {
		t.Errorf("/mod handler change = %v, want [old new]", got)
	}
	mw, ok := byPath["/samemw"]
	if !ok {
		t.Fatalf("/samemw middleware change missing from %v", d.Changed)
	}
	if _, ok := mw["middleware"]; !ok {
		t.Errorf("/samemw changes lack middleware: %v", mw)
	}
	if _, ok := mod["middleware"]; ok {
		t.Errorf("/mod should only report handler change: %v", mod)
	}
}

func TestDiffRoutesNoChanges(t *testing.T) {
	m := map[string]route{"GET|/a": {Method: "GET", Path: "/a"}}
	d := diffRoutes(m, m)
	if len(d.Added)+len(d.Removed)+len(d.Changed) != 0 {
		t.Errorf("expected empty diff, got %+v", d)
	}
}

func TestRunEndToEnd(t *testing.T) {
	dir := t.TempDir()
	basePath := filepath.Join(dir, "baseline.json")
	curPath := filepath.Join(dir, "current.json")
	writeManifest(t, basePath, route{Method: "GET", Path: "/old"}, route{Method: "GET", Path: "/same"})
	writeManifest(t, curPath, route{Method: "GET", Path: "/same"}, route{Method: "GET", Path: "/new"})

	var stdout bytes.Buffer
	code := run([]string{"routes-diff", basePath, curPath}, &stdout)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}

	var out diffResult
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, stdout.String())
	}
	if len(out.Added) != 1 || out.Added[0].Path != "/new" {
		t.Errorf("added = %v", out.Added)
	}
	if len(out.Removed) != 1 || out.Removed[0].Path != "/old" {
		t.Errorf("removed = %v", out.Removed)
	}
	if len(out.Changed) != 0 {
		t.Errorf("changed = %v, want none", out.Changed)
	}
}

func TestRunMissingFile(t *testing.T) {
	dir := t.TempDir()
	var stdout bytes.Buffer
	if code := run([]string{"routes-diff", filepath.Join(dir, "nope.json"), filepath.Join(dir, "nope2.json")}, &stdout); code != 1 {
		t.Errorf("missing baseline exit = %d, want 1", code)
	}
}
