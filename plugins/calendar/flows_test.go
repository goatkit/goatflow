package main

import (
	"strings"
	"testing"
	"time"
)

func TestAPIOptionsScopesNonAdmin(t *testing.T) {
	f := newFakeHost()
	f.groups = []map[string]any{
		{"id": int64(1), "name": "users", "valid_id": int64(1)},
		{"id": int64(2), "name": "support", "valid_id": int64(1)},
	}
	f.users = []map[string]any{
		{"id": int64(5), "login": "agent@example.com", "first_name": "A", "last_name": "B", "valid_id": int64(1)},
		{"id": int64(9), "login": "other@example.com", "first_name": "O", "last_name": "B", "valid_id": int64(1)},
	}
	f.queues = []map[string]any{
		{"id": int64(3), "name": "Support", "group_id": int64(2), "valid_id": int64(1)},
		{"id": int64(4), "name": "Sales", "group_id": int64(1), "valid_id": int64(1)},
	}
	f.seedTicket(601, 3, nil)
	f.seedTicket(602, 4, nil)
	f.permRows[5] = []map[string]any{{"group_id": int64(2), "permission_key": "rw"}}
	installFake(t, f)

	got := decodeJSONMap(t, handleAPIOptions(agentArgs(5, false)))
	if len(got["groups"].([]any)) != 2 {
		t.Fatalf("groups not returned: %v", got)
	}
	users := got["users"].([]any)
	if len(users) != 1 || users[0].(map[string]any)["login"] != "agent@example.com" {
		t.Fatalf("users leaked beyond caller's groups: %v", users)
	}
	queues := got["queues"].([]any)
	if len(queues) != 1 || queues[0].(map[string]any)["name"] != "Support" {
		t.Fatalf("queues not scoped: %v", queues)
	}
	tickets := got["tickets"].([]any)
	if len(tickets) != 1 || tickets[0].(map[string]any)["id"] != float64(601) {
		t.Fatalf("tickets not scoped: %v", tickets)
	}

	admin := decodeJSONMap(t, handleAPIOptions(agentArgs(1, true)))
	if len(admin["users"].([]any)) != 2 || len(admin["tickets"].([]any)) != 2 {
		t.Fatalf("admin should see everything: %v", admin)
	}
	if r := decodeJSONMap(t, handleAPIOptions(map[string]any{"_user_id": int64(1), "_user_role": "Customer"})); r["status"] != float64(403) {
		t.Fatalf("customer options: got %v, want 403", r)
	}
}

func TestUpdateAndDeleteCalendar(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Old", 1, 7, "")
	f.seedCalendar(11, "Keep", 1, 7, "")
	f.seedAppointment(2000, 10, "2026-01-20 09:00:00", "2026-01-20 10:00:00")
	f.seedAppointment(2001, 10, "2026-01-21 09:00:00", "2026-01-21 10:00:00")
	f.links = append(f.links, map[string]any{"calendar_id": int64(10), "ticket_id": int64(1), "rule_id": "manual-2000", "appointment_id": int64(2000)})
	installFake(t, f)

	args := agentArgs(7, false)
	args["id"] = int64(10)
	args["name"] = "Renamed"
	args["color"] = "not-a-color"
	got := decodeJSONMap(t, handleUpdateCalendar(args))
	if got["calendar"] == nil {
		t.Fatalf("update calendar failed: %v", got)
	}
	if f.calendarByID(10)["name"] != "Renamed" || f.calendarByID(10)["color"] != "#3b82f6" {
		t.Fatalf("update not applied / invalid color not defaulted: %v", f.calendarByID(10))
	}

	strangerDel := agentArgs(42, false)
	strangerDel["id"] = int64(10)
	if r := decodeJSONMap(t, handleDeleteCalendar(strangerDel)); r["status"] != float64(403) {
		t.Fatalf("stranger delete calendar: got %v, want 403", r)
	}
	del := agentArgs(7, false)
	del["id"] = int64(10)
	if got := decodeJSONMap(t, handleDeleteCalendar(del)); got["deleted"] != true {
		t.Fatalf("delete calendar failed: %v", got)
	}
	if f.calendarByID(10) != nil || len(f.appointments) != 0 || len(f.links) != 0 {
		t.Fatalf("delete left rows: calendars=%d appts=%d links=%d", len(f.calendars), len(f.appointments), len(f.links))
	}
	if f.calendarByID(11) == nil {
		t.Fatalf("delete removed unrelated calendar")
	}
}

func TestCreateAppointmentLinksTicketAndDeleteCleansUp(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	f.seedTicket(601, 3, nil)
	installFake(t, f)

	args := agentArgs(7, false)
	args["calendar_id"] = int64(10)
	args["title"] = "Linked"
	args["start_time"] = "2026-01-20T09:00"
	args["end_time"] = "2026-01-20T10:00"
	args["ticket_id"] = int64(601)
	got := decodeJSONMap(t, handleCreateAppointment(args))
	appt, _ := got["appointment"].(map[string]any)
	if appt == nil || appt["ticket_id"] != float64(601) || appt["ticket_number"] != "601" {
		t.Fatalf("ticket link not reflected: %v", got)
	}
	if len(f.links) != 1 || f.links[0]["rule_id"] != "manual-"+asString(appt["id"]) {
		t.Fatalf("manual link wrong: %v", f.links)
	}

	del := agentArgs(7, false)
	del["id"] = int64(appt["id"].(float64))
	if got := decodeJSONMap(t, handleDeleteAppointment(del)); got["deleted"] != true {
		t.Fatalf("delete appointment failed: %v", got)
	}
	if len(f.appointments) != 0 || len(f.links) != 0 {
		t.Fatalf("delete left rows: appts=%d links=%d", len(f.appointments), len(f.links))
	}
}

func TestTicketAppointmentsRequiresQueueAccess(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	f.queues = []map[string]any{{"id": int64(3), "name": "Support", "group_id": int64(2), "valid_id": int64(1)}}
	f.seedTicket(601, 3, nil)
	f.seedAppointment(2000, 10, "2026-01-20 09:00:00", "2026-01-20 10:00:00")
	f.links = append(f.links, map[string]any{"calendar_id": int64(10), "ticket_id": int64(601), "rule_id": "manual-2000", "appointment_id": int64(2000)})
	f.permRows[5] = []map[string]any{{"group_id": int64(2), "permission_key": "ro"}}
	installFake(t, f)

	// User 5 is in the ticket's queue group but has no calendar access:
	// the appointment is filtered out rather than leaked.
	args := agentArgs(5, false)
	args["ticket_id"] = int64(601)
	got := decodeJSONMap(t, handleTicketAppointments(args))
	if got["ticket_id"] != float64(601) || len(got["appointments"].([]any)) != 0 {
		t.Fatalf("calendar-less user got appointments: %v", got)
	}
	// User 42 is not in the queue group at all.
	queueLess := agentArgs(42, false)
	queueLess["ticket_id"] = int64(601)
	if r := decodeJSONMap(t, handleTicketAppointments(queueLess)); r["status"] != float64(403) {
		t.Fatalf("queue-less user: got %v, want 403", r)
	}
	if r := decodeJSONMap(t, handleTicketAppointments(agentArgs(7, false))); r["status"] != float64(400) {
		t.Fatalf("missing ticket_id: got %v, want 400", r)
	}
	if r := decodeJSONMap(t, handleTicketAppointments(agentArgs(7, false))); r["status"] != float64(400) {
		t.Fatalf("missing ticket_id again: %v", r)
	}
	adminArgs := agentArgs(1, true)
	adminArgs["ticket_id"] = int64(601)
	if got := decodeJSONMap(t, handleTicketAppointments(adminArgs)); len(got["appointments"].([]any)) != 1 {
		t.Fatalf("admin ticket appointments: %v", got)
	}
}

func TestSyncEscalationsAPIAndJob(t *testing.T) {
	f := newFakeHost()
	epoch := int64(1769000000)
	f.seedCalendar(10, "Esc", 1, 7, `{"escalation_rules":[{"id":"r1","escalation_field":"escalation_time","duration_minutes":30}]}`)
	f.seedCalendar(11, "Plain", 1, 7, "")
	f.seedTicket(601, 3, map[string]int64{"escalation_time": epoch})
	f.seedUser(1, "admin@example.com")
	installFake(t, f)

	args := agentArgs(7, false)
	args["id"] = int64(10)
	got := decodeJSONMap(t, handleSyncEscalationsAPI(args))
	if got["upserted"] != float64(1) || got["removed"] != float64(0) {
		t.Fatalf("sync API: %v, want upserted=1", got)
	}
	// Job sweeps every calendar with rules and reports the total.
	got = decodeJSONMap(t, runEscalationSyncJob())
	if got["upserted"] != float64(1) {
		t.Fatalf("sync job (update in place): %v", got)
	}
	strangerSync := agentArgs(42, false)
	strangerSync["id"] = int64(10)
	if r := decodeJSONMap(t, handleSyncEscalationsAPI(strangerSync)); r["status"] != float64(403) {
		t.Fatalf("stranger sync API: got %v, want 403", r)
	}
}

func TestWidgetUpcomingEndToEnd(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	f.seedAppointment(2000, 10, "2026-01-16 09:00:00", "2026-01-16 10:00:00")
	f.seedAppointment(2001, 10, "2026-01-20 09:00:00", "2026-01-20 10:00:00")
	installFake(t, f)

	got := decodeJSONMap(t, handleWidgetUpcoming(agentArgs(7, false)))
	htmlOut, _ := got["html"].(string)
	if !strings.Contains(htmlOut, "Standup") || strings.Count(htmlOut, "flex items-center justify-between") != 2 {
		t.Fatalf("widget missing appointments:\n%s", htmlOut)
	}
	if got := decodeJSONMap(t, handleWidgetUpcoming(agentArgs(42, false))); !strings.Contains(asString(got["html"]), "No upcoming appointments") {
		t.Fatalf("stranger widget should show empty state: %v", got)
	}
	if got := decodeJSONMap(t, handleWidgetUpcoming(map[string]any{"_user_id": int64(1), "_user_role": "Customer"})); !strings.Contains(asString(got["html"]), "Sign in as an agent") {
		t.Fatalf("customer widget wrong: %v", got)
	}
}

func TestHandlePageCalendar(t *testing.T) {
	got := decodeJSONMap(t, handlePageCalendar(nil))
	if got["title"] != "Calendar" || got["active_page"] != "calendar" || got["template"] != "pages/calendar/index.pongo2" {
		t.Fatalf("page payload wrong: %v", got)
	}
	if _, ok := got["html"]; ok {
		t.Fatalf("page payload should return a template, not inline html: %v", got)
	}
}

func TestDefaultGroupFallbackAndResolveSystemUser(t *testing.T) {
	f := newFakeHost()
	f.groups = []map[string]any{
		{"id": int64(3), "name": "support", "valid_id": int64(1)},
		{"id": int64(2), "name": "users", "valid_id": int64(0)}, // invalid: must be skipped
	}
	installFake(t, f)
	if gid, err := defaultGroupID(); err != nil || gid != 3 {
		t.Fatalf("defaultGroupID: gid=%d err=%v, want 3", gid, err)
	}
	f.groups = nil
	if _, err := defaultGroupID(); err == nil {
		t.Fatalf("defaultGroupID with no valid groups should error")
	}
	f.users = []map[string]any{
		{"id": int64(9), "login": "b@example.com", "valid_id": int64(1)},
		{"id": int64(4), "login": "a@example.com", "valid_id": int64(1)},
		{"id": int64(1), "login": "disabled@example.com", "valid_id": int64(0)},
	}
	if id := resolveSystemUserID(); id != 4 {
		t.Fatalf("resolveSystemUserID=%d, want lowest valid user 4", id)
	}
}

func TestFormatRFC3339WallWrapper(t *testing.T) {
	f := newFakeHost()
	installFake(t, f)
	if got := formatRFC3339Wall(time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)); got != "2026-01-15T14:00:00" {
		t.Fatalf("formatRFC3339Wall=%q, want server-zone wall time", got)
	}
}
