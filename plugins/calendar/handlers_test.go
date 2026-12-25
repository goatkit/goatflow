package main

import (
	"encoding/json"
	"testing"
)

func agentArgs(userID int64, admin bool) map[string]any {
	return map[string]any{"_user_id": userID, "_is_admin": admin, "_user_role": "Agent"}
}

func TestCheckCalendarAccessMatrix(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	f.seedCalendar(11, "Shared", 1, 9, `{"shared_users":[{"user_id":5,"permission":"ro"}],"shared_groups":[{"group_id":2,"permission":"rw"}]}`)
	f.permRows[5] = []map[string]any{{"group_id": int64(1), "permission_key": "ro"}}
	f.permRows[6] = []map[string]any{{"group_id": int64(2), "permission_key": "ro"}}
	f.permRows[8] = []map[string]any{{"group_id": int64(1), "permission_key": "rw"}}
	installFake(t, f)

	cases := []struct {
		name       string
		cal, user  int64
		admin      bool
		wantAccess string
		wantStatus int
	}{
		{"admin always rw", 10, 99, true, "rw", 200},
		{"creator rw without group", 10, 7, false, "rw", 200},
		{"group ro", 10, 5, false, "ro", 200},
		{"group rw", 10, 8, false, "rw", 200},
		{"shared user ro", 11, 5, false, "ro", 200},
		{"shared group beats ro group grant", 11, 6, false, "rw", 200},
		{"stranger forbidden", 10, 42, false, "none", 403},
		{"missing calendar", 999, 1, true, "none", 404},
	}
	for _, tc := range cases {
		access, _, _, _, status := checkCalendarAccess(tc.cal, tc.user, tc.admin)
		if access != tc.wantAccess || status != tc.wantStatus {
			t.Errorf("%s: got access=%q status=%d, want %q/%d", tc.name, access, status, tc.wantAccess, tc.wantStatus)
		}
	}

	// Invalid calendars are hidden, not 403.
	f.calendars[0]["valid_id"] = int64(0)
	if _, _, _, _, status := checkCalendarAccess(10, 7, false); status != 404 {
		t.Errorf("invalid calendar: got status %d, want 404", status)
	}
}

func TestHandleListCalendarsFiltersByAccess(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Mine", 1, 7, "")
	f.seedCalendar(11, "Other", 1, 9, "")
	f.permRows[7] = []map[string]any{{"group_id": int64(1), "permission_key": "ro"}}
	installFake(t, f)

	got := decodeJSONMap(t, handleListCalendars(agentArgs(7, false)))
	cals, _ := got["calendars"].([]any)
	if len(cals) != 2 {
		t.Fatalf("creator+group member sees %d calendars, want 2", len(cals))
	}
	got = decodeJSONMap(t, handleListCalendars(agentArgs(42, false)))
	if len(got["calendars"].([]any)) != 0 {
		t.Fatalf("stranger sees calendars: %v", got["calendars"])
	}
	if r := decodeJSONMap(t, handleListCalendars(map[string]any{"_user_id": int64(1), "_user_role": "Customer"})); r["status"] != float64(403) {
		t.Fatalf("customer: got %v, want 403", r)
	}
}

func TestCreateAppointmentValidationAndStorage(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	installFake(t, f)

	if r := decodeJSONMap(t, handleCreateAppointment(agentArgs(7, false))); r["status"] != float64(400) {
		t.Fatalf("missing calendar_id: %v", r)
	}
	args := agentArgs(7, false)
	args["calendar_id"] = int64(10)
	if r := decodeJSONMap(t, handleCreateAppointment(args)); r["status"] != float64(400) {
		t.Fatalf("missing title: %v", r)
	}
	args["title"] = "Review"
	if r := decodeJSONMap(t, handleCreateAppointment(args)); r["status"] != float64(400) {
		t.Fatalf("missing start_time: %v", r)
	}
	args["start_time"] = "2026-01-20T09:00"
	args["recur_type"] = "Yearly"
	if r := decodeJSONMap(t, handleCreateAppointment(args)); r["status"] != float64(400) {
		t.Fatalf("bad recur_type: %v", r)
	}
	args["recur_type"] = "Weekly"
	args["end_time"] = "2026-01-20T10:00"
	args["notify_before_minutes"] = 15
	args["recurring"] = true
	got := decodeJSONMap(t, handleCreateAppointment(args))
	appt, _ := got["appointment"].(map[string]any)
	if appt == nil {
		t.Fatalf("valid create failed: %v", got)
	}
	if appt["title"] != "Review" || appt["recur_type"] != "Weekly" || !appt["recurring"].(bool) {
		t.Fatalf("stored appointment wrong: %v", appt)
	}
	if len(f.appointments) != 1 {
		t.Fatalf("fake stored %d appointments", len(f.appointments))
	}
	stored := f.appointments[0]
	if stored["notify_time"] != "2026-01-20 08:45:00" || stored["notify_template"] != "15m" {
		t.Fatalf("notify args wrong: notify_time=%v template=%v", stored["notify_time"], stored["notify_template"])
	}
	if stored["end_time"] != "2026-01-20 10:00:00" {
		t.Fatalf("end_time=%v", stored["end_time"])
	}
}

func TestCreateAppointmentReadOnlyForbidden(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 9, "")
	f.permRows[5] = []map[string]any{{"group_id": int64(1), "permission_key": "ro"}}
	installFake(t, f)
	args := agentArgs(5, false)
	args["calendar_id"] = int64(10)
	args["title"] = "X"
	args["start_time"] = "2026-01-20T09:00"
	if r := decodeJSONMap(t, handleCreateAppointment(args)); r["status"] != float64(403) {
		t.Fatalf("ro create: got %v, want 403", r)
	}
	if len(f.appointments) != 0 {
		t.Fatalf("ro create inserted a row")
	}
}

func TestListAppointmentsExpandsRecurrenceThroughHandler(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	a := map[string]any{
		"id": int64(2000), "parent_id": nil, "calendar_id": int64(10), "unique_id": "gf-appt-2000",
		"title": "Weekly sync", "description": "", "location": "", "start_time": "2026-01-05 09:00:00",
		"end_time": "2026-01-05 10:00:00", "all_day": int64(0), "notify_time": nil, "notify_template": nil,
		"notify_sent": int64(0), "notify_custom_unit_count": int64(0), "team_id": "", "resource_id": "",
		"recurring": int64(1), "recur_type": "Weekly", "recur_count": int64(3), "recur_interval": int64(1),
		"recur_until": nil, "recur_exclude": "2026-01-12", "create_by": int64(7),
	}
	f.appointments = append(f.appointments, a)
	installFake(t, f)

	args := agentArgs(7, false)
	args["start"] = "2026-01-01 00:00:00"
	args["end"] = "2026-02-01 00:00:00"
	got := decodeJSONMap(t, handleListAppointments(args))
	items, _ := got["appointments"].([]any)
	if len(items) != 2 {
		t.Fatalf("got %d occurrences, want 2 (Jan 5 + Jan 19, Jan 12 excluded): %v", len(items), got)
	}
	first, second := items[0].(map[string]any), items[1].(map[string]any)
	if first["start_time"] != "2026-01-05T09:00:00" || first["is_occurrence"] == true {
		t.Fatalf("first occurrence wrong: %v", first)
	}
	if second["start_time"] != "2026-01-19T09:00:00" || second["is_occurrence"] != true {
		t.Fatalf("second occurrence wrong: %v", second)
	}
	if second["occurrence_date"] != "2026-01-19" || second["parent_appointment_id"] != float64(2000) {
		t.Fatalf("second occurrence metadata wrong: %v", second)
	}

	// A user with no access sees nothing, and calendar filter narrows.
	if got := decodeJSONMap(t, handleListAppointments(agentArgs(42, false))); len(got["appointments"].([]any)) != 0 {
		t.Fatalf("stranger got appointments: %v", got)
	}
	args["calendar_ids"] = "999"
	if got := decodeJSONMap(t, handleListAppointments(args)); len(got["appointments"].([]any)) != 0 {
		t.Fatalf("unrelated calendar filter leaked rows: %v", got)
	}
}

func TestGetUpdateDeleteAppointmentAccess(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 9, `{"shared_users":[{"user_id":5,"permission":"ro"}]}`)
	f.seedAppointment(2000, 10, "2026-01-20 09:00:00", "2026-01-20 10:00:00")
	installFake(t, f)

	args := agentArgs(5, false)
	args["id"] = int64(2000)
	if got := decodeJSONMap(t, handleGetAppointment(args)); got["appointment"] == nil {
		t.Fatalf("ro user cannot read: %v", got)
	}
	args["title"] = "Renamed"
	if r := decodeJSONMap(t, handleUpdateAppointment(args)); r["status"] != float64(403) {
		t.Fatalf("ro update: got %v, want 403", r)
	}
	delArgs := agentArgs(5, false)
	delArgs["id"] = int64(2000)
	if r := decodeJSONMap(t, handleDeleteAppointment(delArgs)); r["status"] != float64(403) {
		t.Fatalf("ro delete: got %v, want 403", r)
	}
	strangerArgs := agentArgs(42, false)
	strangerArgs["id"] = int64(2000)
	if r := decodeJSONMap(t, handleGetAppointment(strangerArgs)); r["status"] != float64(403) {
		t.Fatalf("stranger get: got %v, want 403", r)
	}
	if r := decodeJSONMap(t, handleGetAppointment(agentArgs(9, false))); r["status"] != float64(404) && r["appointment"] == nil {
		t.Fatalf("owner get unexpectedly failed: %v", r)
	}
	args["id"] = int64(9999)
	if r := decodeJSONMap(t, handleGetAppointment(agentArgs(9, false))); r["status"] != float64(404) {
		t.Fatalf("missing appointment: got %v, want 404", r)
	}
}

func TestUpdateAppointmentClearsNotifySentOnReschedule(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	f.seedAppointment(2000, 10, "2026-01-20 09:00:00", "2026-01-20 10:00:00")
	f.appointments[0]["notify_sent"] = int64(1)
	f.appointments[0]["notify_template"] = "15m"
	f.appointments[0]["notify_custom_unit_count"] = int64(15)
	installFake(t, f)

	args := agentArgs(7, false)
	args["id"] = int64(2000)
	args["start_time"] = "2026-01-21T11:00"
	args["end_time"] = "2026-01-21T12:00"
	got := decodeJSONMap(t, handleUpdateAppointment(args))
	if got["appointment"] == nil {
		t.Fatalf("update failed: %v", got)
	}
	if f.appointments[0]["notify_sent"] != int64(0) {
		t.Fatalf("reschedule did not clear notify_sent: %v", f.appointments[0])
	}
	if f.appointments[0]["start_time"] != "2026-01-21 11:00:00" {
		t.Fatalf("start_time not updated: %v", f.appointments[0])
	}
}

func TestExcludeOccurrenceMergesAndValidates(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	f.seedAppointment(2000, 10, "2026-01-05 09:00:00", "2026-01-05 10:00:00")
	f.appointments[0]["recur_exclude"] = "2026-01-12"
	installFake(t, f)

	for _, bad := range []string{"", "2026-1-2", "not-a-date", "2026-02-30"} {
		args := agentArgs(7, false)
		args["id"] = int64(2000)
		args["date"] = bad
		if r := decodeJSONMap(t, handleExcludeOccurrence(args)); r["status"] != float64(400) {
			t.Fatalf("date %q: got %v, want 400", bad, r)
		}
	}
	args := agentArgs(7, false)
	args["id"] = int64(2000)
	args["date"] = "2026-01-05"
	if got := decodeJSONMap(t, handleExcludeOccurrence(args)); got["appointment"] == nil {
		t.Fatalf("exclude failed: %v", got)
	}
	if f.appointments[0]["recur_exclude"] != "2026-01-05,2026-01-12" {
		t.Fatalf("recur_exclude=%q, want sorted merged set", f.appointments[0]["recur_exclude"])
	}
	// Duplicate exclude is idempotent.
	if got := decodeJSONMap(t, handleExcludeOccurrence(args)); got["appointment"] == nil {
		t.Fatalf("repeat exclude failed: %v", got)
	}
	if f.appointments[0]["recur_exclude"] != "2026-01-05,2026-01-12" {
		t.Fatalf("duplicate exclude changed set: %q", f.appointments[0]["recur_exclude"])
	}
}

func TestCalendarCreateShareRotateAndRules(t *testing.T) {
	f := newFakeHost()
	f.groups = append(f.groups, map[string]any{"id": int64(1), "name": "users", "valid_id": int64(1)})
	installFake(t, f)

	args := agentArgs(7, false)
	args["name"] = "  On-call  "
	got := decodeJSONMap(t, handleCreateCalendar(args))
	cal, _ := got["calendar"].(map[string]any)
	if cal == nil {
		t.Fatalf("create calendar failed: %v", got)
	}
	if cal["name"] != "On-call" || cal["group_id"] != float64(1) || cal["salt_string"] == "" {
		t.Fatalf("created calendar wrong: %v", cal)
	}
	id := int64(cal["id"].(float64))

	// Share with a user; access flips for that user.
	sargs := agentArgs(7, false)
	sargs["id"] = id
	sargs["shared_users"] = []any{map[string]any{"user_id": int64(5), "permission": "ro"}, map[string]any{"user_id": int64(0), "permission": "rw"}, map[string]any{"user_id": int64(6), "permission": "bogus"}}
	if got := decodeJSONMap(t, handleShareCalendar(sargs)); got["calendar"] == nil {
		t.Fatalf("share failed: %v", got)
	}
	if access, _, _, _, _ := checkCalendarAccess(id, 5, false); access != "ro" {
		t.Fatalf("shared user access=%q, want ro", access)
	}
	if access, _, _, _, _ := checkCalendarAccess(id, 6, false); access != "none" {
		t.Fatalf("bogus-permission user access=%q, want none", access)
	}

	// Invalid escalation field is rejected and stores nothing.
	rargs := agentArgs(7, false)
	rargs["id"] = id
	rargs["escalation_rules"] = []any{map[string]any{"escalation_field": "title", "duration_minutes": int64(30)}}
	if r := decodeJSONMap(t, handleSetEscalationRules(rargs)); r["status"] != float64(400) {
		t.Fatalf("bad escalation field: got %v, want 400", r)
	}
	rargs["escalation_rules"] = []any{map[string]any{"escalation_field": "escalation_time", "duration_minutes": int64(45)}}
	if got := decodeJSONMap(t, handleSetEscalationRules(rargs)); got["calendar"] == nil {
		t.Fatalf("set rules failed: %v", got)
	}
	_, rec, _, _, _ := checkCalendarAccess(id, 7, false)
	if len(rec.EscalationRules) != 1 || rec.EscalationRules[0].DurationMinutes != 45 || rec.EscalationRules[0].ID == "" {
		t.Fatalf("stored rules wrong: %+v", rec.EscalationRules)
	}

	// Rotate invalidates the old subscription token.
	targs := agentArgs(7, false)
	targs["id"] = id
	oldSalt := f.calendarByID(id)["salt_string"]
	if got := decodeJSONMap(t, handleRotateToken(targs)); got["calendar"] == nil {
		t.Fatalf("rotate failed: %v", got)
	}
	if f.calendarByID(id)["salt_string"] == oldSalt {
		t.Fatalf("rotate kept old salt")
	}
}

func TestJSONResponseDecodes(t *testing.T) {
	// Guard: errJSON shape used by every handler above.
	var m map[string]any
	if err := json.Unmarshal([]byte(errJSON(403, "nope")), &m); err != nil || m["status"] != float64(403) || m["error"] != "nope" {
		t.Fatalf("errJSON shape wrong: %v %v", m, err)
	}
}
