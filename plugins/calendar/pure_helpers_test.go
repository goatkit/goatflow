package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var testLoc = time.FixedZone("TEST+2", 2*3600)

func TestAsStringAsInt64AsBool(t *testing.T) {
	if asString(nil) != "" || asString("x") != "x" || asString(float64(42)) != "42" ||
		asString(float64(1.5)) != "1.5" || asString(int64(-3)) != "-3" || asString(true) != "true" {
		t.Fatal("asString mismatch")
	}
	for _, c := range []struct {
		in   any
		want int64
	}{
		{nil, 0}, {float64(42.9), 42}, {int64(7), 7}, {int(-2), -2},
		{" 42 ", 42}, {"42.9", 42}, {"-12", -12}, {"abc", 0}, {"", 0}, {true, 1}, {false, 0}, {[]any{1}, 0},
	} {
		if got := asInt64(c.in); got != c.want {
			t.Errorf("asInt64(%#v) = %d, want %d", c.in, got, c.want)
		}
	}
	for _, c := range []struct {
		in   any
		want bool
	}{
		{nil, false}, {true, true}, {float64(0), false}, {float64(2), true},
		{"TRUE", true}, {" yes ", true}, {"on", true}, {"1", true}, {"0", false}, {"false", false}, {"maybe", false}, {[]any{}, false},
	} {
		in, want := c.in, c.want
		if got := asBool(in); got != want {
			t.Errorf("asBool(%#v) = %v, want %v", in, got, want)
		}
	}
}

func TestAsInt64SliceAndJoinCSV(t *testing.T) {
	if got := asInt64Slice("3, 5,0,-2,abc,7"); len(got) != 3 || got[0] != 3 || got[1] != 5 || got[2] != 7 {
		t.Fatalf("csv slice: %v", got)
	}
	if got := asInt64Slice([]any{float64(1), float64(0), "4", "x"}); len(got) != 2 || got[1] != 4 {
		t.Fatalf("array slice: %v", got)
	}
	if asInt64Slice(nil) != nil || asInt64Slice("  ") != nil || asInt64Slice(42) != nil {
		t.Fatal("empty/non-list slice must be nil")
	}
	if joinInt64CSV(nil) != "" || joinInt64CSV([]int64{0, -1}) != "" || joinInt64CSV([]int64{1, 0, 2}) != "1,2" {
		t.Fatal("joinInt64CSV mismatch")
	}
}

func TestNormalizeClientTimeInLoc(t *testing.T) {
	// Offset-bearing value converts to the server zone (same instant).
	got, ok := normalizeClientTimeInLoc("2026-01-01T10:00:00Z", testLoc)
	if !ok || got.Format("2006-01-02 15:04:05") != "2026-01-01 12:00:00" {
		t.Fatalf("offset conversion: %v ok=%v", got, ok)
	}
	// Naive values are wall times in loc.
	for in, want := range map[string]string{
		"2026-01-01 10:00:00": "2026-01-01 10:00:00",
		"2026-01-01T10:00":    "2026-01-01 10:00:00",
		"2026-01-01":          "2026-01-01 00:00:00",
	} {
		if got, ok := normalizeClientTimeInLoc(in, testLoc); !ok || got.Format("2006-01-02 15:04:05") != want || got.Location() != testLoc {
			t.Fatalf("naive %q: %v ok=%v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "  ", "not-a-date", "2026-13-01", "2026-01-01 25:00"} {
		if _, ok := normalizeClientTimeInLoc(bad, testLoc); ok {
			t.Fatalf("accepted bad input %q", bad)
		}
	}
	if formatDBTime(time.Date(2026, 1, 1, 12, 0, 0, 0, testLoc)) != "2026-01-01 10:00:00" {
		t.Fatal("formatDBTime must render UTC")
	}
	if formatWallTimeInLoc(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC), testLoc) != "2026-01-01 14:00:00" {
		t.Fatal("formatWallTimeInLoc")
	}
	if formatRFC3339WallInLoc(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC), testLoc) != "2026-01-01T14:00:00" {
		t.Fatal("formatRFC3339WallInLoc")
	}
}

func TestConstTimeEqualAndValidColor(t *testing.T) {
	if !constTimeEqual("abc", "abc") || constTimeEqual("abc", "abd") || constTimeEqual("abc", "ab") || constTimeEqual("", "") {
		t.Fatal("constTimeEqual mismatch")
	}
	for in, want := range map[string]string{
		"#3b82f6": "#3b82f6", " #ABCDEF ": "#ABCDEF", "#12345g": "#3b82f6",
		"red": "#3b82f6", "#123": "#3b82f6", "": "#3b82f6", "#3b82f60": "#3b82f6",
	} {
		if got := validColor(in); got != want {
			t.Errorf("validColor(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCalendarMetaRoundTrip(t *testing.T) {
	meta, raw := parseCalendarMeta(`{"shared_users":[{"user_id":5,"permission":"rw"}],"custom_key":42}`)
	if len(meta.SharedUsers) != 1 || meta.SharedUsers[0].UserID != 5 || raw["custom_key"] != float64(42) {
		t.Fatalf("parse: %+v %v", meta, raw)
	}
	// Unknown keys survive re-encode; setting a grant replaces the key.
	enc := encodeCalendarMeta(raw, calendarMeta{SharedUsers: []shareGrant{{UserID: 9, Permission: "ro"}}})
	var back map[string]any
	if err := json.Unmarshal([]byte(enc), &back); err != nil {
		t.Fatal(err)
	}
	if back["custom_key"] != float64(42) {
		t.Fatalf("custom key lost: %s", enc)
	}
	users, _ := back["shared_users"].([]any)
	if len(users) != 1 {
		t.Fatalf("shared_users not replaced: %s", enc)
	}
	// Clearing grants removes the keys entirely.
	if enc := encodeCalendarMeta(raw, calendarMeta{}); strings.Contains(enc, "shared_users") {
		t.Fatalf("empty grants should drop keys: %s", enc)
	}
	if _, raw2 := parseCalendarMeta("not json"); len(raw2) != 0 {
		t.Fatalf("malformed meta must yield empty map, got %v", raw2)
	}
	if _, raw3 := parseCalendarMeta(""); len(raw3) != 0 {
		t.Fatalf("empty meta: %v", raw3)
	}
}

func TestMaxAccess(t *testing.T) {
	for _, c := range [][3]string{
		{"ro", "rw", "rw"}, {"rw", "ro", "rw"}, {"ro", "ro", "ro"},
		{"", "ro", "ro"}, {"", "", ""}, {"bogus", "ro", "ro"}, {"rw", "", "rw"},
	} {
		if got := maxAccess(c[0], c[1]); got != c[2] {
			t.Errorf("maxAccess(%q,%q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestAppointmentFromRowInLoc(t *testing.T) {
	row := map[string]any{
		"id": float64(7), "parent_id": float64(3), "calendar_id": float64(2),
		"calendar_name": "Team", "unique_id": "u1", "title": "Standup",
		"start_time": "2026-01-05 09:00:00", "end_time": "2026-01-05 09:30:00",
		"notify_template": "30m", "recurring": true, "recur_type": "Daily",
		"recur_until": "2026-01-31", "team_id": "1,2", "linked_ticket_id": float64(11),
		"notify_sent": float64(1),
	}
	it := appointmentFromRowInLoc(row, "rw", testLoc)
	if it.StartTime != "2026-01-05T09:00:00" || it.EndTime != "2026-01-05T09:30:00" || it.ParentID == nil || *it.ParentID != 3 {
		t.Fatalf("times/parent: %+v", it)
	}
	if it.NotifyBeforeMinutes != 30 || it.RecurInterval != 1 || it.RecurUntil != "2026-01-31" || !it.CanEdit || !it.NotifySent {
		t.Fatalf("fields: %+v", it)
	}
	if len(it.TeamIDs) != 2 || it.TicketID != 11 {
		t.Fatalf("ids: %+v", it)
	}
	// Unit-count fallback when template is not "<n>m"; unparseable times pass through.
	row2 := map[string]any{"id": float64(1), "start_time": "garbage", "end_time": "", "notify_custom_unit_count": float64(15)}
	it2 := appointmentFromRowInLoc(row2, "ro", testLoc)
	if it2.NotifyBeforeMinutes != 15 || it2.StartTime != "garbage" || it2.CanEdit {
		t.Fatalf("fallback row: %+v", it2)
	}
	if notifySentFromRow(map[string]any{"notify_custom": " SENT "}) != true ||
		notifySentFromRow(map[string]any{"notify_sent": float64(0), "notify_custom": "sent"}) != false {
		t.Fatal("notifySentFromRow precedence wrong")
	}
}

func TestExcludedDateSet(t *testing.T) {
	got := excludedDateSet("2026-01-05, short, 2026-01-06T10:00, 2026-01-07 ")
	if len(got) != 3 || !got["2026-01-05"] || !got["2026-01-06"] || !got["2026-01-07"] {
		t.Fatalf("excluded: %v", got)
	}
	if len(excludedDateSet("")) != 0 {
		t.Fatal("empty csv must give empty set")
	}
}

func TestAddRecurrenceStep(t *testing.T) {
	base := time.Date(2026, 1, 31, 9, 30, 0, 0, testLoc)
	if got := addRecurrenceStep(base, "daily", 2, 3); got.Day() != 6 || got.Month() != time.February {
		t.Fatalf("daily x2 step3: %v", got)
	}
	if got := addRecurrenceStep(base, "WEEKLY", 1, 2); got.Day() != 14 || got.Month() != time.February {
		t.Fatalf("weekly: %v", got)
	}
	// Monthly clamps to the last day of short months, including leap years.
	if got := addRecurrenceStep(base, "monthly", 1, 1); got != time.Date(2026, 2, 28, 9, 30, 0, 0, testLoc) {
		t.Fatalf("Jan31 -> Feb: %v", got)
	}
	if got := addRecurrenceStep(time.Date(2024, 1, 31, 0, 0, 0, 0, testLoc), "monthly", 1, 1); got.Day() != 29 {
		t.Fatalf("leap Feb: %v", got)
	}
	if got := addRecurrenceStep(base, "monthly", 1, 13); got.Month() != time.February || got.Year() != 2027 {
		t.Fatalf("monthly across years: %v", got)
	}
	if got := addRecurrenceStep(base, "yearly", 1, 1); !got.Equal(base) {
		t.Fatalf("unknown type must return base: %v", got)
	}
}

func expandWindow() (time.Time, time.Time) {
	return time.Date(2026, 1, 1, 0, 0, 0, 0, testLoc), time.Date(2026, 2, 1, 0, 0, 0, 0, testLoc)
}

func TestExpandAppointmentNonRecurring(t *testing.T) {
	ws, we := expandWindow()
	in := appointmentItem{ID: 1, StartTime: "2026-01-10T10:00:00", EndTime: "2026-01-10T11:00:00"}
	got := expandAppointmentInLoc(in, ws, we, testLoc)
	if len(got) != 1 || got[0].OccurrenceDate != "2026-01-10" || got[0].IsOccurrence {
		t.Fatalf("in-window: %+v", got)
	}
	// Before window, at/after window end, unparseable start: no occurrences.
	for _, it := range []appointmentItem{
		{StartTime: "2025-12-31T10:00:00", EndTime: "2025-12-31T11:00:00"},
		{StartTime: "2026-02-01T10:00:00", EndTime: "2026-02-01T11:00:00"},
		{StartTime: "bogus", EndTime: "2026-01-10T11:00:00"},
	} {
		if got := expandAppointmentInLoc(it, ws, we, testLoc); len(got) != 0 {
			t.Fatalf("expected no occurrences for %+v, got %+v", it, got)
		}
	}
	// Missing end defaults to one hour.
	got = expandAppointmentInLoc(appointmentItem{StartTime: "2026-01-10T10:00:00"}, ws, we, testLoc)
	if len(got) != 1 {
		t.Fatalf("default duration: %+v", got)
	}
}

func TestExpandAppointmentRecurring(t *testing.T) {
	ws, we := expandWindow()
	base := appointmentItem{ID: 9, StartTime: "2026-01-05T09:00:00", EndTime: "2026-01-05T10:00:00",
		Recurring: true, RecurType: "Daily", RecurInterval: 2, RecurCount: 3}
	got := expandAppointmentInLoc(base, ws, we, testLoc)
	if len(got) != 3 || got[1].StartTime != "2026-01-07T09:00:00" || !got[1].IsOccurrence || got[0].IsOccurrence {
		t.Fatalf("daily count: %+v", got)
	}
	if got[2].ParentAppointmentID != 9 {
		t.Fatalf("parent id not propagated: %+v", got[2])
	}
	// Exclusions drop occurrences without extending the count.
	base.RecurExclude = "2026-01-07"
	if got := expandAppointmentInLoc(base, ws, we, testLoc); len(got) != 2 {
		t.Fatalf("exclusion: %+v", got)
	}
	// Until is inclusive of the whole day.
	base.RecurCount = 0
	base.RecurExclude = ""
	base.RecurUntil = "2026-01-07"
	if got := expandAppointmentInLoc(base, ws, we, testLoc); len(got) != 2 {
		t.Fatalf("until: %+v", got)
	}
	// Window end truncates.
	if got := expandAppointmentInLoc(appointmentItem{StartTime: "2026-01-29T09:00:00", EndTime: "2026-01-29T10:00:00",
		Recurring: true, RecurType: "Daily"}, ws, we, testLoc); len(got) != 3 {
		t.Fatalf("window truncation: %+v", got)
	}
	// Monthly series clamps Jan 31 -> Feb 28.
	got = expandAppointmentInLoc(appointmentItem{StartTime: "2026-01-31T09:00:00", EndTime: "2026-01-31T10:00:00",
		Recurring: true, RecurType: "Monthly", RecurCount: 2},
		time.Date(2026, 1, 1, 0, 0, 0, 0, testLoc), time.Date(2026, 4, 1, 0, 0, 0, 0, testLoc), testLoc)
	if len(got) != 2 || got[1].StartTime != "2026-02-28T09:00:00" {
		t.Fatalf("monthly clamp: %+v", got)
	}
}

func TestValidateRecurrenceAndEscalationColumn(t *testing.T) {
	if ok, rt, iv, err := validateRecurrence(true, " weekly ", 0); !ok || rt != "Weekly" || iv != 1 || err != "" {
		t.Fatalf("weekly normalize: %v %q %d %q", ok, rt, iv, err)
	}
	if ok, _, _, err := validateRecurrence(true, "Hourly", 1); ok || err == "" {
		t.Fatalf("bad type must error: %v %q", ok, err)
	}
	if ok, rt, iv, _ := validateRecurrence(false, "Daily", 5); ok || rt != "" || iv != 0 {
		t.Fatalf("non-recurring: %v %q %d", ok, rt, iv)
	}
	if col, label, ok := escalationColumn("escalation_solution_time"); !ok || col != "t.escalation_solution_time" || label != "Solution SLA" {
		t.Fatalf("escalation column: %q %q %v", col, label, ok)
	}
	if _, _, ok := escalationColumn("escalation_bogus"); ok {
		t.Fatal("unknown escalation field must be rejected")
	}
	if nullableStr(" x ") != " x " || nullableStr("  ") != nil || nullableInt(0) != nil || nullableInt(5) != 5 || boolToInt(true) != 1 || boolToInt(false) != 0 {
		t.Fatal("nullable helpers mismatch")
	}
}
