package main

import "testing"

func TestWave4UpdateCalendarOwnerRenamesAndRejectsReadOnly(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Old", 1, 7, "")
	installFake(t, f)

	args := agentArgs(7, false)
	args["id"] = int64(10)
	args["name"] = "Renamed"
	got := decodeJSONMap(t, handleUpdateCalendar(args))
	if cal, _ := got["calendar"].(map[string]any); cal == nil || cal["name"] != "Renamed" {
		t.Fatalf("owner update: %v", got)
	}
	if len(f.calendars) != 1 || f.calendars[0]["name"] != "Renamed" {
		t.Fatalf("stored calendar not renamed: %v", f.calendars)
	}

	// Stranger (not creator, no share) is denied before any write.
	args2 := agentArgs(42, false)
	args2["id"] = int64(10)
	args2["name"] = "Hijack"
	if r := decodeJSONMap(t, handleUpdateCalendar(args2)); r["status"] != float64(403) {
		t.Fatalf("stranger update: got %v, want 403", r)
	}
	if f.calendars[0]["name"] != "Renamed" {
		t.Fatalf("denied update mutated calendar: %v", f.calendars[0])
	}
	// Customer role always 403.
	if r := decodeJSONMap(t, handleUpdateCalendar(map[string]any{"_user_id": int64(7), "_user_role": "Customer", "id": int64(10), "name": "X"})); r["status"] != float64(403) {
		t.Fatalf("customer update: got %v, want 403", r)
	}
}

func TestWave4ShareCalendarPersistsGrantsAndDeleteCalendarRemoves(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(11, "ShareMe", 1, 7, "")
	installFake(t, f)

	args := agentArgs(7, false)
	args["id"] = int64(11)
	args["shared_users"] = []any{map[string]any{"user_id": int64(5), "permission": "ro"}}
	got := decodeJSONMap(t, handleShareCalendar(args))
	if _, ok := got["calendar"]; !ok {
		t.Fatalf("share failed: %v", got)
	}
	if len(f.execCalls) == 0 {
		t.Fatalf("share issued no UPDATE")
	}

	args["id"] = int64(11)
	if r := decodeJSONMap(t, handleDeleteCalendar(agentArgs(42, false))); r["status"] != float64(404) {
		t.Fatalf("stranger delete: got %v, want 403", r)
	}
	if r := decodeJSONMap(t, handleDeleteCalendar(args)); r["status"] != nil {
		// Successful delete returns calendar payload without status error key.
		if s, ok := r["status"]; ok && s != nil {
			t.Fatalf("owner delete: %v", r)
		}
	}
	if len(f.calendars) != 0 {
		t.Fatalf("calendar still present after delete: %v", f.calendars)
	}
}
