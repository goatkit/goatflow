package main

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestConversions(t *testing.T) {
	if asString(nil) != "" || asString(float64(42)) != "42" || asString(float64(1.5)) != "1.5" || asString(int64(7)) != "7" {
		t.Fatal("asString mismatch")
	}
	for _, c := range []struct {
		in   any
		want int64
	}{{float64(42.9), 42}, {" 42 ", 42}, {"abc", 0}, {nil, 0}, {true, 0}, {[]any{}, 0}} {
		if got := asInt64(c.in); got != c.want {
			t.Errorf("asInt64(%#v) = %d, want %d", c.in, got, c.want)
		}
	}
	for _, c := range []struct {
		in   any
		want bool
	}{{"yes", true}, {"ON", true}, {"1", true}, {"no", false}, {float64(0.5), true}, {0, false}, {nil, false}} {
		in, want := c.in, c.want
		if got := asBool(in); got != want {
			t.Errorf("asBool(%#v) = %v, want %v", in, got, want)
		}
	}
}

func TestLookupCIAndAsMap(t *testing.T) {
	m := map[string]any{"Name": "exact", "name": "lower"}
	if v, ok := lookupCI(m, "name"); !ok || v != "lower" {
		t.Fatalf("exact key must win: %v %v", v, ok)
	}
	// Only one casing present: case-insensitive fallback must find it.
	if v, ok := lookupCI(map[string]any{"Name": "exact"}, "NAME"); !ok || v != "exact" {
		t.Fatalf("case-insensitive lookup: %v %v", v, ok)
	}
	if _, ok := lookupCI(m, "missing"); ok {
		t.Fatal("missing key reported present")
	}
	if asMap(nil) == nil || len(asMap(nil)) != 0 || len(asMap("x")) != 0 {
		t.Fatal("asMap must return empty non-nil map for non-maps")
	}
}

func TestOrderedIDList(t *testing.T) {
	if got := orderedIDList(map[string]any{"2": "B", "10": "C", "1": "A"}); !reflect.DeepEqual(got, []string{"A", "B", "C"}) {
		t.Fatalf("numeric position order: %v", got)
	}
	if got := orderedIDList([]any{" A ", "", float64(2)}); !reflect.DeepEqual(got, []string{"A", "2"}) {
		t.Fatalf("slice: %v", got)
	}
	if got := orderedIDList([]string{"x", " "}); !reflect.DeepEqual(got, []string{"x"}) {
		t.Fatalf("string slice: %v", got)
	}
	if got := orderedIDList(" solo "); !reflect.DeepEqual(got, []string{"solo"}) {
		t.Fatalf("single string: %v", got)
	}
	if orderedIDList(nil) != nil || orderedIDList(42) != nil || orderedIDList(map[string]any{}) != nil {
		t.Fatal("empty inputs must be nil")
	}
}

func TestRequireAdminAndNormalizeEntityID(t *testing.T) {
	if uid, ok := requireAdmin(map[string]any{}); ok || uid != 0 {
		t.Fatalf("anonymous must be refused: %d %v", uid, ok)
	}
	if uid, ok := requireAdmin(map[string]any{"_user_id": float64(5), "_user_role": " Admin "}); !ok || uid != 5 {
		t.Fatalf("role admin: %d %v", uid, ok)
	}
	if _, ok := requireAdmin(map[string]any{"_user_id": float64(5), "_is_admin": true}); !ok {
		t.Fatal("_is_admin true must pass")
	}
	if _, ok := requireAdmin(map[string]any{"_user_id": float64(5), "_user_role": "agent"}); ok {
		t.Fatal("agent must not pass")
	}
	gen := func(p string) string { return p + "-gen" }
	errs := map[string]string{}
	if got := normalizeEntityIDWith("  Proc.1_x ", "Process", errs, gen); got != "Proc.1_x" || len(errs) != 0 {
		t.Fatalf("valid id: %q %v", got, errs)
	}
	if got := normalizeEntityIDWith("", "Process", errs, gen); got != "Process-gen" {
		t.Fatalf("empty id must generate: %q", got)
	}
	errs = map[string]string{}
	if got := normalizeEntityIDWith("bad id!", "Process", errs, gen); got != "bad id!" || errs["entity_id"] == "" {
		t.Fatalf("illegal chars must error: %q %v", got, errs)
	}
	errs = map[string]string{}
	if got := normalizeEntityIDWith(strings.Repeat("a", 51), "Process", errs, gen); len(got) != 51 || errs["entity_id"] == "" {
		t.Fatalf("overlong id must error: %v", errs)
	}
}

func TestStripYAMLComment(t *testing.T) {
	cases := map[string]string{
		"key: value # comment": "key: value ",
		"key: a#b":             "key: a#b",
		"# whole line":         "",
		"q: '# not comment'":   "q: '# not comment'",
		`q: "a # b"`:           `q: "a # b"`,
		"key: value":           "key: value",
	}
	for in, want := range cases {
		if got := stripYAMLComment(in); got != want {
			t.Errorf("stripYAMLComment(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseYAMLScalar(t *testing.T) {
	cases := []struct {
		in   string
		want any
	}{
		{"", nil}, {"null", nil}, {"~", nil}, {"true", true}, {"False", false},
		{"42", int64(42)}, {"-7", int64(-7)}, {"1.5", float64(1.5)},
		{"'it''s'", "it's"}, {`"a\nb"`, "a\nb"},
		{"plain", "plain"}, {"2026-01-01", "2026-01-01"},
	}
	for _, c := range cases {
		if got := parseYAMLScalar(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("parseYAMLScalar(%q) = %#v, want %#v", c.in, got, c.want)
		}
	}
	if got := parseYAMLScalar("[1, 2]"); !reflect.DeepEqual(got, []any{float64(1), float64(2)}) {
		t.Fatalf("flow seq: %#v", got)
	}
	if got := parseYAMLScalar("{}"); len(got.(map[string]any)) != 0 {
		t.Fatalf("empty flow map: %#v", got)
	}
	if got := parseYAMLScalar("[not json"); got != "[not json" {
		t.Fatalf("malformed flow must fall back to string: %#v", got)
	}
}

func TestDecodeConfigMap(t *testing.T) {
	if got := decodeConfigMap(`{"a": 1, "b": "x"}`); got["a"] != float64(1) || got["b"] != "x" {
		t.Fatalf("JSON config: %v", got)
	}
	for _, empty := range []string{"", "{}", "null", "~", "# only a comment"} {
		if got := decodeConfigMap(empty); len(got) != 0 {
			t.Fatalf("empty config %q: %v", empty, got)
		}
	}
	got := decodeConfigMap("name: Process One\ncount: 3\nactive: true\nratio: 1.5\nnothing: ~\nempty:\n")
	if got["name"] != "Process One" || got["count"] != int64(3) || got["active"] != true || got["ratio"] != float64(1.5) || got["nothing"] != nil || got["empty"] != nil {
		t.Fatalf("scalar map: %#v", got)
	}
	nested := decodeConfigMap("outer:\n  inner: x\n  num: 2\nsibling: yes\n")
	outer, ok := nested["outer"].(map[string]any)
	if !ok || outer["inner"] != "x" || outer["num"] != int64(2) {
		t.Fatalf("nested: %#v", nested)
	}
	// "yes" is not a YAML bool in this parser (only true/false are).
	if nested["sibling"] != "yes" {
		t.Fatalf("yes must stay a string: %#v", nested["sibling"])
	}
	seq := decodeConfigMap("items:\n- a\n- b\n- 3\n")
	if !reflect.DeepEqual(seq["items"], []any{"a", "b", int64(3)}) {
		t.Fatalf("scalar seq: %#v", seq["items"])
	}
	steps := decodeConfigMap("steps:\n  - from: A\n    to: B\n  - from: C\n    to: D\n")
	want := []any{
		map[string]any{"from": "A", "to": "B"},
		map[string]any{"from": "C", "to": "D"},
	}
	if !reflect.DeepEqual(steps["steps"], want) {
		t.Fatalf("seq of maps: %#v", steps["steps"])
	}
	// A top-level sequence is not a config map.
	if got := decodeConfigMap("- a\n- b\n"); len(got) != 0 {
		t.Fatalf("top-level seq must give empty map: %v", got)
	}
}

func TestEncodeCanonicalYAMLAndRoundTrip(t *testing.T) {
	enc := encodeCanonicalYAML(map[string]any{"b": int64(2), "a": "x", "flag": true, "none": nil})
	if !strings.HasPrefix(enc, "---\n") {
		t.Fatalf("missing document marker: %q", enc)
	}
	lines := strings.Split(strings.TrimRight(enc, "\n"), "\n")
	if lines[1] != "a: x" || lines[2] != "b: 2" || lines[3] != "flag: true" || lines[4] != "none: null" {
		t.Fatalf("sorted canonical form: %q", enc)
	}
	// Strings that would re-parse as other types must be quoted.
	for _, s := range []string{"true", "42", "1.5", "null", "yes", "a: b", "-lead", "has #tag", ""} {
		q := formatYAMLScalar(s)
		if q == s && s != "" {
			t.Errorf("formatYAMLScalar(%q) must quote", s)
		}
	}
	if got := formatYAMLScalar("plain"); got != "plain" {
		t.Fatalf("plain scalar: %q", got)
	}
	if got := formatYAMLScalar("it's"); got != "it's" {
		t.Fatalf("apostrophe scalar: %q", got)
	}
	// Full round-trip through decode.
	src := map[string]any{
		"name":  "Workflow",
		"count": int64(3),
		"steps": []any{
			map[string]any{"from": "A", "to": "B"},
			map[string]any{"from": "B", "to": "C"},
		},
		"tags": []any{"x", "y"},
	}
	back := decodeConfigMap(encodeCanonicalYAML(src))
	if !reflect.DeepEqual(back, src) {
		t.Fatalf("round-trip mismatch:\nencoded:\n%s\ndecoded: %#v\nwant:    %#v", encodeCanonicalYAML(src), back, src)
	}
	// Empty containers survive.
	back = decodeConfigMap(encodeCanonicalYAML(map[string]any{"e": map[string]any{}, "l": []any{}}))
	if len(back["e"].(map[string]any)) != 0 || len(back["l"].([]any)) != 0 {
		t.Fatalf("empty containers: %#v", back)
	}
}

func TestStateLabelAndParseCoordInt(t *testing.T) {
	for in, want := range map[string]string{"S1": "Active", "S2": "Inactive", "S3": "FadeAway", "": "Unknown", " X1 ": " X1 ", "s1": "s1"} {
		if got := stateLabel(in); got != want {
			t.Errorf("stateLabel(%q) = %q, want %q", in, got, want)
		}
	}
	cases := []struct {
		in   any
		want int
		ok   bool
	}{
		{float64(10.5), 11, true}, {float64(-10.5), -11, true}, {float64(10.4), 10, true},
		{int(3), 3, true}, {int64(-2), -2, true}, {" 42 ", 42, true}, {"4.2", 0, false},
		{"x", 0, false}, {nil, 0, false}, {true, 0, false},
	}
	for _, c := range cases {
		if got, ok := parseCoordInt(c.in); got != c.want || ok != c.ok {
			t.Errorf("parseCoordInt(%#v) = %d,%v want %d,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func fakeExists(known map[string]bool) entityExistsFunc {
	return func(table, id string) (bool, error) {
		return known[table+"/"+id], nil
	}
}

func TestValidateAndBuildPaths(t *testing.T) {
	known := map[string]bool{
		"pm_activity/A": true, "pm_activity/B": true,
		"pm_transition/T1": true, "pm_transition_action/act1": true,
	}
	errs := map[string]string{}
	pm, involved, errStr := validateAndBuildPathsWith([]any{
		map[string]any{"from_activity": "A", "transition_entity_id": "T1", "to_activity": "B", "transition_actions": []any{"act1"}},
	}, errs, fakeExists(known))
	if errStr != "" || len(errs) != 0 {
		t.Fatalf("valid path: err=%q errs=%v", errStr, errs)
	}
	step, _ := pm["A"].(map[string]any)["T1"].(map[string]any)
	if step["ActivityEntityID"] != "B" || !reflect.DeepEqual(step["TransitionAction"], []string{"act1"}) {
		t.Fatalf("built path: %#v", pm)
	}
	if !involved["A"] || !involved["B"] {
		t.Fatalf("involved: %v", involved)
	}
	// Unknown activity + duplicate edge.
	errs = map[string]string{}
	_, _, _ = validateAndBuildPathsWith([]any{
		map[string]any{"from_activity": "A", "transition_entity_id": "T1", "to_activity": "ZZ"},
		map[string]any{"from_activity": "A", "transition_entity_id": "T1", "to_activity": "B"},
	}, errs, fakeExists(known))
	if errs["paths[0].to_activity"] == "" || errs["paths[1].transition_entity_id"] == "" {
		t.Fatalf("expected unknown + duplicate errors: %v", errs)
	}
	// Missing fields.
	errs = map[string]string{}
	validateAndBuildPathsWith([]any{map[string]any{}}, errs, fakeExists(known))
	if errs["paths[0].from_activity"] == "" || errs["paths[0].transition_entity_id"] == "" || errs["paths[0].to_activity"] == "" {
		t.Fatalf("missing-field errors: %v", errs)
	}
	// Existence checker error aborts with the error string.
	boom := func(string, string) (bool, error) { return false, errors.New("db down") }
	pm, involved, errStr = validateAndBuildPathsWith([]any{
		map[string]any{"from_activity": "A", "transition_entity_id": "T1", "to_activity": "B"},
	}, map[string]string{}, boom)
	if errStr != "db down" || pm != nil || involved != nil {
		t.Fatalf("checker error: %q %v %v", errStr, pm, involved)
	}
}

func TestParseAndValidateLayout(t *testing.T) {
	known := map[string]bool{"pm_activity/A": true, "pm_activity/B": true}
	if _, present, _ := parseAndValidateLayoutWith(nil, map[string]string{}, fakeExists(known)); present {
		t.Fatal("nil layout must not be present")
	}
	errs := map[string]string{}
	out, present, errStr := parseAndValidateLayoutWith(map[string]any{
		"A": map[string]any{"Left": float64(10.4), "Top": int64(20)},
		"B": map[string]any{"x": "30", "y": 40},
	}, errs, fakeExists(known))
	if !present || errStr != "" || len(errs) != 0 {
		t.Fatalf("valid layout: present=%v err=%q errs=%v", present, errStr, errs)
	}
	if out["A"].(map[string]any)["Left"] != 10 || out["B"].(map[string]any)["Top"] != 40 {
		t.Fatalf("normalised layout: %#v", out)
	}
	errs = map[string]string{}
	_, _, _ = parseAndValidateLayoutWith(map[string]any{
		"A":  map[string]any{"Left": -1, "Top": 0},
		"B":  map[string]any{"Left": 20001, "Top": 0},
		"ZZ": map[string]any{"Left": 0, "Top": 0},
		"C":  map[string]any{"Left": "x"},
	}, errs, fakeExists(map[string]bool{"pm_activity/A": true, "pm_activity/B": true, "pm_activity/C": true}))
	if errs["layout.A"] == "" || errs["layout.B"] == "" || errs["layout.ZZ"] == "" || errs["layout.C"] == "" {
		t.Fatalf("layout errors: %v", errs)
	}
	errs = map[string]string{}
	if _, present, _ := parseAndValidateLayoutWith("nope", errs, fakeExists(known)); !present || errs["layout"] == "" {
		t.Fatalf("non-object layout: %v %v", present, errs)
	}
}

func TestSeedMissingLayout(t *testing.T) {
	layout := map[string]any{"B": map[string]any{"Left": 1, "Top": 2}}
	seedMissingLayout(layout, map[string]bool{"A": true, "B": true, "C": true})
	if layout["B"].(map[string]any)["Left"] != 1 {
		t.Fatal("existing layout must be preserved")
	}
	// Sorted order: A gets slot 0, C slot 2.
	if layout["A"].(map[string]any)["Left"] != 120 || layout["C"].(map[string]any)["Left"] != 640 ||
		layout["C"].(map[string]any)["Top"] != 140 {
		t.Fatalf("seeded layout: %#v", layout)
	}
}
