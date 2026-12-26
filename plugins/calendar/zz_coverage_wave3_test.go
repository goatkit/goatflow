package main

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestWave3CalendarCreateShareRotate(t *testing.T) {
	f := newFakeHost()
	f.groups = []map[string]any{{"id": int64(2), "name": "users", "valid_id": int64(1)}}
	f.seedCalendar(10, "Mine", 1, 7, "")
	installFake(t, f)

	// Create: validation first.
	if r := decodeJSONMap(t, handleCreateCalendar(agentArgs(7, false))); r["status"] != float64(400) {
		t.Fatalf("create no name: %v", r)
	}
	args := agentArgs(7, false)
	args["name"] = "NewCal"
	args["color"] = "#112233"
	got := decodeJSONMap(t, handleCreateCalendar(args))
	cal, _ := got["calendar"].(map[string]any)
	if cal == nil || cal["name"] != "NewCal" || cal["color"] != "#112233" {
		t.Fatalf("create calendar: %v", got)
	}
	// Customer is rejected before any DB work.
	if r := decodeJSONMap(t, handleCreateCalendar(map[string]any{"_user_id": int64(1), "_user_role": "Customer", "name": "X"})); r["status"] != float64(403) {
		t.Fatalf("customer create: %v", r)
	}
	// Share: read-only caller is rejected, creator can share.
	share := agentArgs(7, false)
	share["id"] = int64(10)
	share["shared_users"] = []any{map[string]any{"user_id": int64(5), "permission": "ro"}}
	share["shared_groups"] = []any{map[string]any{"group_id": int64(2), "permission": "rw"}, map[string]any{"group_id": int64(0), "permission": "rw"}}
	got = decodeJSONMap(t, handleShareCalendar(share))
	if got["calendar"] == nil {
		t.Fatalf("share by creator: %v", got)
	}
	// User 5 now has ro via share; rotate needs rw.
	roRotate := agentArgs(5, false)
	roRotate["id"] = int64(10)
	if r := decodeJSONMap(t, handleRotateToken(roRotate)); r["status"] != float64(403) {
		t.Fatalf("ro rotate: %v, want 403", r)
	}
	before := asString(f.calendarByID(10)["salt_string"])
	rot := agentArgs(7, false)
	rot["id"] = int64(10)
	got = decodeJSONMap(t, handleRotateToken(rot))
	if got["calendar"] == nil {
		t.Fatalf("rotate by creator: %v", got)
	}
	if asString(f.calendarByID(10)["salt_string"]) == before || asString(f.calendarByID(10)["salt_string"]) == "" {
		t.Fatal("salt was not rotated")
	}
	// Rotate on a missing calendar is 404.
	miss := agentArgs(7, false)
	miss["id"] = int64(9999)
	if r := decodeJSONMap(t, handleRotateToken(miss)); r["status"] != float64(404) {
		t.Fatalf("rotate missing: %v", r)
	}
	// Update on a missing calendar is 404.
	upd := agentArgs(7, false)
	upd["id"] = int64(9999)
	upd["name"] = "X"
	if r := decodeJSONMap(t, handleUpdateCalendar(upd)); r["status"] != float64(404) {
		t.Fatalf("update missing: %v", r)
	}
	// Update with an empty name keeps the existing one.
	upd2 := agentArgs(7, false)
	upd2["id"] = int64(10)
	got = decodeJSONMap(t, handleUpdateCalendar(upd2))
	if got["calendar"] == nil || asString(got["calendar"].(map[string]any)["name"]) != "Mine" {
		t.Fatalf("empty-name update should keep name: %v", got)
	}
}

func TestWave3AppointmentGetUpdateDeleteAndList(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	f.seedAppointment(2000, 10, "2026-01-16 09:00:00", "2026-01-16 10:00:00")
	f.seedAppointment(2001, 10, "2026-01-20 09:00:00", "2026-01-20 10:00:00")
	installFake(t, f)

	// Get: missing id, stranger, and owner.
	if r := decodeJSONMap(t, handleGetAppointment(agentArgs(7, false))); r["status"] != float64(404) {
		t.Fatalf("get no id: %v", r)
	}
	g := agentArgs(42, false)
	g["id"] = int64(2000)
	if r := decodeJSONMap(t, handleGetAppointment(g)); r["status"] != float64(403) {
		t.Fatalf("get stranger: %v", r)
	}
	g = agentArgs(7, false)
	g["id"] = int64(2000)
	got := decodeJSONMap(t, handleGetAppointment(g))
	if got["appointment"] == nil {
		t.Fatalf("get owner: %v", got)
	}
	// List with an explicit window and with a calendar filter.
	l := agentArgs(7, false)
	l["start"] = "2026-01-15T00:00"
	l["end"] = "2026-01-17T00:00"
	got = decodeJSONMap(t, handleListAppointments(l))
	if len(got["appointments"].([]any)) != 1 {
		t.Fatalf("windowed list: %v", got)
	}
	l2 := agentArgs(7, false)
	l2["calendar_ids"] = []any{int64(9999)}
	if got := decodeJSONMap(t, handleListAppointments(l2)); len(got["appointments"].([]any)) != 0 {
		t.Fatalf("filtered-out list: %v", got)
	}
	// Update: stranger forbidden, owner can retitle.
	u := agentArgs(42, false)
	u["id"] = int64(2000)
	u["title"] = "Hijack"
	if r := decodeJSONMap(t, handleUpdateAppointment(u)); r["status"] != float64(403) {
		t.Fatalf("update stranger: %v", r)
	}
	u = agentArgs(7, false)
	u["id"] = int64(2000)
	u["title"] = "Retitled"
	got = decodeJSONMap(t, handleUpdateAppointment(u))
	if got["appointment"] == nil || asString(got["appointment"].(map[string]any)["title"]) != "Retitled" {
		t.Fatalf("update owner: %v", got)
	}
	// Delete missing id is 400; delete by owner works.
	if r := decodeJSONMap(t, handleDeleteAppointment(agentArgs(7, false))); r["status"] != float64(404) {
		t.Fatalf("delete no id: %v", r)
	}
	d := agentArgs(7, false)
	d["id"] = int64(2001)
	if got := decodeJSONMap(t, handleDeleteAppointment(d)); got["deleted"] != true {
		t.Fatalf("delete owner: %v", got)
	}
	if f.apptByID(2001) != nil {
		t.Fatal("appointment not deleted")
	}
}

func TestWave3EscalationRulesAndRemindersAPI(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Esc", 1, 7, "")
	installFake(t, f)

	// Bad field is rejected.
	args := agentArgs(7, false)
	args["id"] = int64(10)
	args["escalation_rules"] = []any{map[string]any{"escalation_field": "bogus_field", "duration_minutes": 30}}
	if r := decodeJSONMap(t, handleSetEscalationRules(args)); r["status"] != float64(400) {
		t.Fatalf("bad escalation field: %v", r)
	}
	// Valid rules persist.
	args["escalation_rules"] = []any{map[string]any{"escalation_field": "escalation_time", "duration_minutes": 30}}
	got := decodeJSONMap(t, handleSetEscalationRules(args))
	if got["calendar"] == nil {
		t.Fatalf("set escalation rules: %v", got)
	}
	// Stranger cannot set rules.
	s := agentArgs(42, false)
	s["id"] = int64(10)
	s["escalation_rules"] = []any{}
	if r := decodeJSONMap(t, handleSetEscalationRules(s)); r["status"] != float64(403) {
		t.Fatalf("stranger escalation rules: %v", r)
	}
	// Reminders API is admin-only.
	if r := decodeJSONMap(t, handleRunRemindersAPI(agentArgs(7, false))); r["status"] != float64(403) {
		t.Fatalf("non-admin reminders: %v", r)
	}
	got = decodeJSONMap(t, handleRunRemindersAPI(agentArgs(1, true)))
	if _, ok := got["processed"]; !ok {
		t.Fatalf("admin reminders response shape: %v", got)
	}
}

func TestWave3ICSExportAndSubscription(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	f.seedAppointment(2000, 10, "2026-01-16 09:00:00", "2026-01-16 10:00:00")
	installFake(t, f)

	// Calendar export by owner is a binary payload.
	args := agentArgs(7, false)
	args["id"] = int64(10)
	got := decodeJSONMap(t, handleExportCalendarICS(args))
	raw, err := base64.StdEncoding.DecodeString(asString(got["data"]))
	if err != nil || !strings.Contains(string(raw), "BEGIN:VCALENDAR") || !strings.Contains(string(raw), "Standup") {
		t.Fatalf("calendar ICS export: err=%v body=%q", err, string(raw))
	}
	// Appointment export: missing appointment 404, stranger 403.
	if r := decodeJSONMap(t, handleExportAppointmentICS(agentArgs(7, false))); r["status"] != float64(404) {
		t.Fatalf("appointment ICS no id: %v", r)
	}
	a := agentArgs(7, false)
	a["id"] = int64(9999)
	if r := decodeJSONMap(t, handleExportAppointmentICS(a)); r["status"] != float64(404) {
		t.Fatalf("appointment ICS missing: %v", r)
	}
	a = agentArgs(42, false)
	a["id"] = int64(2000)
	if r := decodeJSONMap(t, handleExportAppointmentICS(a)); r["status"] != float64(403) {
		t.Fatalf("appointment ICS stranger: %v", r)
	}
	// Subscription: bad token 404, good salt works without auth.
	if r := decodeJSONMap(t, handleICalSubscription(map[string]any{"id": int64(10), "token": "wrong"})); r["status"] != float64(404) {
		t.Fatalf("subscription wrong token: %v", r)
	}
	if r := decodeJSONMap(t, handleICalSubscription(map[string]any{"id": int64(10)})); r["status"] != float64(404) {
		t.Fatalf("subscription no token: %v", r)
	}
	got = decodeJSONMap(t, handleICalSubscription(map[string]any{"id": int64(10), "token": "salt-10"}))
	raw, err = base64.StdEncoding.DecodeString(asString(got["data"]))
	if err != nil || !strings.Contains(string(raw), "BEGIN:VCALENDAR") {
		t.Fatalf("subscription ICS: err=%v body=%q", err, string(raw))
	}
}

func TestWave3PureHelpersRemaining(t *testing.T) {
	// validColor defaults, nullable helpers, bool/int conversions.
	if validColor("#a1B2c3") != "#a1B2c3" || validColor("red") != "#3b82f6" || validColor("") != "#3b82f6" {
		t.Fatal("validColor defaults")
	}
	if nullableStr("") != nil || nullableStr("x") != "x" {
		t.Fatal("nullableStr")
	}
	if nullableInt(0) != nil || nullableInt(5) != 5 {
		t.Fatal("nullableInt")
	}
	if boolToInt(true) != 1 || boolToInt(false) != 0 {
		t.Fatal("boolToInt")
	}
	if !asBool("true") || !asBool(1) || !asBool(true) || asBool("false") || asBool(0) {
		t.Fatal("asBool")
	}
	if asInt("42") != 42 || asInt(7) != 7 || asInt("x") != 0 {
		t.Fatal("asInt")
	}
	if asInt64("42") != 42 || asInt64(3.9) != 3 || asInt64(nil) != 0 {
		t.Fatal("asInt64")
	}
	if joinInt64CSV(nil) != "" || joinInt64CSV([]int64{1, 2}) != "1,2" {
		t.Fatal("joinInt64CSV")
	}
	if !strings.Contains(errJSON(404, "nope"), `"status":404`) {
		t.Fatal("errJSON")
	}
	uid, admin, role := callerFromArgs(map[string]any{"_user_id": int64(9), "_is_admin": true, "_user_role": "Agent"})
	if uid != 9 || !admin || role != "Agent" {
		t.Fatalf("callerFromArgs: %d %v %s", uid, admin, role)
	}
	// parseCalendarMeta / encodeCalendarMeta round-trip.
	meta, raw := parseCalendarMeta(`{"shared_users":[{"user_id":5,"permission":"ro"}],"escalation_rules":[]}`)
	_ = meta
	_ = raw
	enc := encodeCalendarMeta(map[string]any{"keep": "me"}, calendarMeta{})
	if !strings.Contains(enc, `"keep":"me"`) {
		t.Fatalf("encodeCalendarMeta lost raw keys: %s", enc)
	}
	// Time helpers.
	loc := time.FixedZone("T", 7200)
	if _, ok := normalizeClientTimeInLoc("2026-01-16T09:00", loc); !ok {
		t.Fatal("normalizeClientTimeInLoc parse")
	}
	if _, ok := normalizeClientTimeInLoc("garbage", loc); ok {
		t.Fatal("normalizeClientTimeInLoc garbage")
	}
	if formatDBTime(time.Date(2026, 1, 16, 9, 0, 0, 0, time.UTC)) != "2026-01-16 09:00:00" {
		t.Fatal("formatDBTime")
	}
	if !constTimeEqual("abc", "abc") || constTimeEqual("abc", "abd") {
		t.Fatal("constTimeEqual")
	}
	if maxAccess("ro", "rw") != "rw" || maxAccess("none", "ro") != "ro" {
		t.Fatal("maxAccess")
	}
}
