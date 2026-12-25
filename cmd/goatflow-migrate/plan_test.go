package main

import (
	"strings"
	"testing"
)

func TestPlanFor(t *testing.T) {
	cases := []struct {
		name string
		mode tableMode
	}{
		{"users", modeMerge},
		{"group_user", modeReplace},
		{"ticket", modeData},
		{"sysconfig_modified", modeSysconfig},
		{"sessions", modeSkip},
		{"canned_response", modeGoatFlow},
	}
	for _, tc := range cases {
		p, ok := planFor(tc.name)
		if !ok || p.mode != tc.mode {
			t.Errorf("planFor(%q) = %+v, %v; want mode %d", tc.name, p, ok, tc.mode)
		}
	}
	if p, ok := planFor("no_such_table"); ok {
		t.Errorf("planFor(unknown) = %+v", p)
	}

	users, _ := planFor("users")
	if users.key != "id" || users.unique != "login" {
		t.Errorf("users plan = %+v", users)
	}
	sessions, _ := planFor("sessions")
	if sessions.reason == "" {
		t.Error("skip plan without a reason")
	}
}

func TestTableModeString(t *testing.T) {
	cases := []struct {
		mode tableMode
		want string
	}{
		{modeMerge, "merge"},
		{modeReplace, "replace"},
		{modeData, "import"},
		{modeSysconfig, "sysconfig"},
		{modeSkip, "skip"},
		{modeGoatFlow, "goatflow"},
	}
	for _, tc := range cases {
		if got := tc.mode.String(); got != tc.want {
			t.Errorf("tableMode(%d).String() = %q, want %q", tc.mode, got, tc.want)
		}
	}
}

func TestTablePlanImported(t *testing.T) {
	imported := []tableMode{modeMerge, modeReplace, modeData, modeSysconfig}
	notImported := []tableMode{modeSkip, modeGoatFlow}
	for _, m := range imported {
		if !(tablePlan{mode: m}).imported() {
			t.Errorf("mode %d reported as not imported", m)
		}
	}
	for _, m := range notImported {
		if (tablePlan{mode: m}).imported() {
			t.Errorf("mode %d reported as imported", m)
		}
	}
}

func TestImportOrderRespectsForeignKeys(t *testing.T) {
	// users never waits on its own references (every table references it and
	// it is seeded in every GoatFlow database); the rest follow foreign keys.
	plans := []tablePlan{data("users"), data("ticket"), data("article")}
	schema := targetSchema{
		"users":   {columns: []string{"id"}, refs: map[string]string{"seed_ref": "article"}},
		"article": {columns: []string{"id", "ticket_id"}, refs: map[string]string{"ticket_id": "ticket"}},
		"ticket":  {columns: []string{"id", "create_by"}, refs: map[string]string{"create_by": "users"}},
	}
	order, err := importOrder(plans, schema)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range order {
		names = append(names, p.name)
	}
	if strings.Join(names, ",") != "users,ticket,article" {
		t.Errorf("order = %v, want users, then ticket, then article", names)
	}

	// A cycle between two non-users tables cannot be ordered.
	cyclic := []tablePlan{data("a"), data("b")}
	cyclicSchema := targetSchema{
		"a": {refs: map[string]string{"b_id": "b"}},
		"b": {refs: map[string]string{"a_id": "a"}},
	}
	if _, err := importOrder(cyclic, cyclicSchema); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Errorf("cyclic importOrder = %v, want a cycle error", err)
	}

	// A self-reference does not block the table.
	selfRef := []tablePlan{data("x")}
	selfSchema := targetSchema{"x": {refs: map[string]string{"parent_id": "x"}}}
	if order, err := importOrder(selfRef, selfSchema); err != nil || len(order) != 1 {
		t.Errorf("self-referencing table: %v, %v", order, err)
	}
}
