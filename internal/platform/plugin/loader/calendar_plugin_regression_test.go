package loader_test

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/notifications"
	"github.com/goatkit/goatflow/internal/platform/lookups"
)

// Regression tests for the calendar plugin audit findings. These skip
// when no test database is available (same pattern as
// calendar_plugin_db_test.go).

type calendarRegEnv struct {
	env      *calendarEnv
	db       *sql.DB
	sfx      string
	ts       string
	ownerID  int64
	otherID  int64
	calID    int64
	calGrp   int64
	otherGrp int64
	queueID  int64
	ticketID int64
	ticketTN string
}

func seedCalendarReg(t *testing.T) *calendarRegEnv {
	t.Helper()
	e := loadCalendarPlugin(t)
	db, err := database.GetDB()
	require.NoError(t, err)
	adapter := database.GetAdapter()
	ctx := context.Background()
	now := time.Now()
	ts := now.Format("2006-01-02 15:04:05")
	sfx := fmt.Sprintf("%d", now.UnixNano())

	mkGroup := func(name string) int64 {
		id, err := adapter.InsertWithReturning(db, database.ConvertPlaceholders(`
			INSERT INTO `+"`groups`"+` (name, comments, valid_id, create_time, change_time, create_by, change_by)
			VALUES (?, 'cal reg test', 1, ?, ?, 1, 1) RETURNING id`), name, ts, ts)
		require.NoError(t, err)
		return id
	}
	mkUser := func(login string) int64 {
		id, err := adapter.InsertWithReturning(db, database.ConvertPlaceholders(`
			INSERT INTO users (login, pw, first_name, last_name, valid_id, create_time, create_by, change_time, change_by)
			VALUES (?, 'x', 'Reg', 'Agent', 1, ?, 1, ?, 1) RETURNING id`), login, ts, ts)
		require.NoError(t, err)
		return id
	}
	mkQueue := func(name string, grpID int64) int64 {
		var followUpID int
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT follow_up_id FROM queue ORDER BY id LIMIT 1")).Scan(&followUpID))
		id, err := adapter.InsertWithReturning(db, database.ConvertPlaceholders(`
			INSERT INTO queue (name, group_id, system_address_id, salutation_id, signature_id,
				follow_up_id, follow_up_lock, valid_id, create_time, change_time, create_by, change_by)
			VALUES (?, ?, 1, 1, 1, ?, 0, 1, ?, ?, 1, 1) RETURNING id`), name, grpID, followUpID, ts, ts)
		require.NoError(t, err)
		return id
	}
	addMember := func(userID, grpID int64, perm string) {
		_, err := db.Exec(database.ConvertPlaceholders(`
			INSERT INTO group_user (user_id, group_id, permission_key, create_time, change_time, create_by, change_by)
			VALUES (?, ?, ?, ?, ?, 1, 1)`), userID, grpID, perm, ts, ts)
		require.NoError(t, err)
	}

	calGrp := mkGroup("cal_reg_owner_" + sfx)
	otherGrp := mkGroup("cal_reg_other_" + sfx)
	ownerID := mkUser("cal.reg.owner." + sfx + "@example.com")
	otherID := mkUser("cal.reg.other." + sfx + "@example.com")
	addMember(ownerID, calGrp, "rw")
	queueID := mkQueue("cal_reg_q_"+sfx, calGrp)

	stateNew, err := lookups.ID(ctx, db, lookups.StateLookup, lookups.StateNew)
	require.NoError(t, err)
	lockUnlock, err := lookups.ID(ctx, db, lookups.LockType, lookups.LockUnlock)
	require.NoError(t, err)
	var priorityID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT id FROM ticket_priority WHERE valid_id = 1 ORDER BY id LIMIT 1")).Scan(&priorityID))

	ticketTN := "calreg" + sfx[len(sfx)-6:]
	ticketID, err := adapter.InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO ticket (tn, title, queue_id, ticket_lock_id, user_id, responsible_user_id,
			ticket_priority_id, ticket_state_id, timeout, until_time, escalation_time,
			escalation_update_time, escalation_response_time, escalation_solution_time,
			archive_flag, create_time, create_by, change_time, change_by)
		VALUES (?, 'Reg Ticket', ?, ?, ?, ?, ?, ?, 0, 0, ?, 0, 0, ?, 0, ?, ?, ?, ?) RETURNING id`),
		ticketTN, queueID, lockUnlock, ownerID, ownerID, priorityID, stateNew,
		now.Add(3*time.Hour).Unix(), now.Add(3*time.Hour).Unix(), ts, ownerID, ts, ownerID)
	require.NoError(t, err)

	created := e.callMap("api_create_calendar", map[string]any{
		"_user_id": ownerID, "_is_admin": false, "_user_role": "Agent",
		"name": "Reg Calendar " + sfx, "group_id": calGrp, "color": "#10b981",
	})
	calMap, ok := created["calendar"].(map[string]any)
	require.True(t, ok, "create calendar failed: %v", created)
	calID := int64(calMap["id"].(float64))

	r := &calendarRegEnv{env: e, db: db, sfx: sfx, ts: ts, ownerID: ownerID, otherID: otherID,
		calID: calID, calGrp: calGrp, otherGrp: otherGrp, queueID: queueID, ticketID: ticketID, ticketTN: ticketTN}
	t.Cleanup(func() {
		_, _ = e.mgr.Call(ctx, "calendar", "api_delete_calendar", []byte(fmt.Sprintf(`{"_user_id":1,"_is_admin":true,"_user_role":"Admin","id":%d}`, calID)))
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM calendar_appointment_ticket WHERE ticket_id = ?"), ticketID)
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM ticket WHERE id = ?"), ticketID)
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM user_preferences WHERE user_id IN (?, ?)"), ownerID, otherID)
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM group_user WHERE user_id IN (?, ?)"), ownerID, otherID)
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM queue WHERE id = ?"), queueID)
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM `groups` WHERE id IN (?, ?)"), calGrp, otherGrp)
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM users WHERE id IN (?, ?)"), ownerID, otherID)
	})
	return r
}

func (r *calendarRegEnv) args(userID int64, extra map[string]any) map[string]any {
	m := map[string]any{"_user_id": userID, "_is_admin": false, "_user_role": "Agent"}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func (r *calendarRegEnv) mkAppointment(userID int64, extra map[string]any) map[string]any {
	m := r.args(userID, map[string]any{
		"calendar_id": r.calID,
		"title":       "Reg Appt " + r.sfx,
		"start_time":  time.Now().Add(time.Hour).Format("2006-01-02 15:04:05"),
		"end_time":    time.Now().Add(2 * time.Hour).Format("2006-01-02 15:04:05"),
	})
	for k, v := range extra {
		m[k] = v
	}
	res := r.env.callMap("api_create_appointment", m)
	require.Nil(r.t(), res["error"], "create appointment failed: %v", res)
	return res["appointment"].(map[string]any)
}

func (r *calendarRegEnv) t() *testing.T { return r.env.t }

func TestCalendarRegression_TimezoneNormalization(t *testing.T) {
	r := seedCalendarReg(t)
	// Offset-bearing input: 10:00 at +02:00 must be stored as the
	// server-zone wall time for the same instant, and the ICS feed
	// must emit the true UTC instant.
	appt := r.mkAppointment(r.ownerID, map[string]any{
		"title":      "TZ Check",
		"start_time": "2031-03-01T10:00:00+02:00",
		"end_time":   "2031-03-01T11:00:00+02:00",
	})
	instant, err := time.Parse(time.RFC3339, "2031-03-01T10:00:00+02:00")
	require.NoError(t, err)
	wantWall := instant.In(time.Now().Location()).Format("2006-01-02T15:04:05")
	require.Equal(t, wantWall, appt["start_time"])
	require.NotEqual(t, "2031-03-01T10:00:00", appt["start_time"])
	apptID := int64(appt["id"].(float64))

	export := r.env.callMap("api_export_appointment_ics", r.args(r.ownerID, map[string]any{"id": apptID}))
	raw, err := base64.StdEncoding.DecodeString(export["data"].(string))
	require.NoError(t, err)
	require.Contains(t, string(raw), "DTSTART:"+instant.UTC().Format("20060102T150405Z"))
}

func TestCalendarRegression_ReminderZeroRecipientsNotMarked(t *testing.T) {
	r := seedCalendarReg(t)
	// Creator with a non-email login still receives the in-app #reminder-deck
	// reminder and is marked notify_sent=1 (never via notify_custom).
	appt := r.mkAppointment(r.ownerID, map[string]any{
		"title":                 "In-App Only",
		"start_time":            time.Now().Add(5 * time.Minute).Format("2006-01-02 15:04:05"),
		"end_time":              time.Now().Add(45 * time.Minute).Format("2006-01-02 15:04:05"),
		"notify_before_minutes": 15,
	})
	// Force the creator to a login without '@' via SQL.
	_, err := r.db.Exec(database.ConvertPlaceholders("UPDATE users SET login = ? WHERE id = ?"), "norecipient-"+r.sfx, r.ownerID)
	require.NoError(t, err)
	apptID := int64(appt["id"].(float64))

	hub := notifications.GetHub()
	_ = hub.Consume(int(r.ownerID))
	r.env.host.popEmails()
	r.env.callMap("api_run_reminders", map[string]any{"_is_admin": true})

	inApp := hub.Consume(int(r.ownerID))
	var foundInApp bool
	for _, rem := range inApp {
		if rem.Kind == notifications.ReminderKindCalendar && rem.AppointmentID == apptID {
			foundInApp = true
			require.Equal(t, "In-App Only", rem.Title)
			require.Equal(t, "/calendar", rem.URL)
		}
	}
	require.True(t, foundInApp, "creator without email must still receive in-app calendar reminder")

	var sent sql.NullInt64
	var notifyCustom sql.NullString
	require.NoError(t, r.db.QueryRow(database.ConvertPlaceholders(
		"SELECT notify_sent, notify_custom FROM calendar_appointment WHERE id = ?"), apptID).Scan(&sent, &notifyCustom))
	require.True(t, sent.Valid && sent.Int64 == 1, "in-app delivered appointment must be marked notify_sent=1")
	require.NotEqual(t, "sent", notifyCustom.String, "notify_custom must not be used as a sent flag")
}

func TestCalendarRegression_ReminderInAppRespectsRemindersEnabled(t *testing.T) {
	r := seedCalendarReg(t)
	// Disable in-app reminders for owner; keep email off too so only push (none)
	// or nothing fires — in-app hub must NOT receive the appointment.
	for _, kv := range [][2]string{
		{"RemindersEnabled", "0"},
		{"NotificationEmail", "0"},
		{"NotificationPush", "0"},
	} {
		_, err := r.db.Exec(database.ConvertPlaceholders(
			"INSERT INTO user_preferences (user_id, preferences_key, preferences_value) VALUES (?, ?, ?)"),
			r.ownerID, kv[0], kv[1])
		require.NoError(t, err)
	}
	appt := r.mkAppointment(r.ownerID, map[string]any{
		"title":                 "Suppressed In-App",
		"start_time":            time.Now().Add(5 * time.Minute).Format("2006-01-02 15:04:05"),
		"end_time":              time.Now().Add(45 * time.Minute).Format("2006-01-02 15:04:05"),
		"notify_before_minutes": 15,
	})
	apptID := int64(appt["id"].(float64))

	hub := notifications.GetHub()
	_ = hub.Consume(int(r.ownerID))
	r.env.host.popEmails()
	r.env.callMap("api_run_reminders", map[string]any{"_is_admin": true})

	for _, rem := range hub.Consume(int(r.ownerID)) {
		if rem.Kind == notifications.ReminderKindCalendar && rem.AppointmentID == apptID {
			t.Fatalf("disabled RemindersEnabled must not dispatch in-app calendar reminder: %+v", rem)
		}
	}
	var sent sql.NullInt64
	require.NoError(t, r.db.QueryRow(database.ConvertPlaceholders(
		"SELECT notify_sent FROM calendar_appointment WHERE id = ?"), apptID).Scan(&sent))
	require.True(t, sent.Valid && sent.Int64 == 1, "all-channels-disabled appointment must be marked notify_sent=1")
}

func TestCalendarRegression_DeleteCalendarCrossCalendarChildren(t *testing.T) {
	r := seedCalendarReg(t)
	appt := r.mkAppointment(r.ownerID, nil)
	parentID := int64(appt["id"].(float64))

	// Child appointment in a different calendar pointing at the parent.
	adapter := database.GetAdapter()
	childID, err := adapter.InsertWithReturning(r.db, database.ConvertPlaceholders(`
		INSERT INTO calendar_appointment (parent_id, calendar_id, unique_id, title, start_time, end_time,
			notify_custom_unit_count, recurring, create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, 'child', ?, ?, 0, 0, ?, ?, ?, ?) RETURNING id`),
		parentID, r.calID, "child-"+r.sfx, time.Now().Format("2006-01-02 15:04:05"),
		time.Now().Add(time.Hour).Format("2006-01-02 15:04:05"), r.ts, r.ownerID, r.ts, r.ownerID)
	require.NoError(t, err)
	// Move child to its own calendar so the same-calendar nulling
	// (old behaviour) cannot save it.
	otherCal := r.env.callMap("api_create_calendar", r.args(r.ownerID, map[string]any{
		"name": "Child Cal " + r.sfx, "group_id": r.calGrp, "color": "#f59e0b",
	}))
	otherCalID := int64(otherCal["calendar"].(map[string]any)["id"].(float64))
	t.Cleanup(func() {
		_, _ = r.db.Exec(database.ConvertPlaceholders("DELETE FROM calendar_appointment WHERE id = ?"), childID)
		_, _ = r.db.Exec(database.ConvertPlaceholders("DELETE FROM calendar WHERE id = ?"), otherCalID)
	})
	_, err = r.db.Exec(database.ConvertPlaceholders("UPDATE calendar_appointment SET calendar_id = ? WHERE id = ?"), otherCalID, childID)
	require.NoError(t, err)

	res := r.env.callMap("api_delete_calendar", r.args(r.ownerID, map[string]any{"id": r.calID}))
	require.Equal(t, true, res["deleted"], "delete failed: %v", res)

	var parent sql.NullInt64
	require.NoError(t, r.db.QueryRow(database.ConvertPlaceholders(
		"SELECT parent_id FROM calendar_appointment WHERE id = ?"), childID).Scan(&parent))
	require.False(t, parent.Valid, "cross-calendar child parent_id must be nulled")
}

func TestCalendarRegression_TicketAppointmentsQueueVisibility(t *testing.T) {
	r := seedCalendarReg(t)
	appt := r.mkAppointment(r.ownerID, map[string]any{"ticket_id": r.ticketID})
	_ = appt
	// Share the calendar rw with the outsider, but the outsider is
	// not in the ticket queue's group.
	share := r.env.callMap("api_share_calendar", r.args(r.ownerID, map[string]any{
		"id": r.calID, "shared_users": []map[string]any{{"user_id": r.otherID, "permission": "rw"}},
	}))
	require.Nil(t, share["error"])

	res := r.env.callMap("api_ticket_appointments", r.args(r.otherID, map[string]any{"ticket_id": r.ticketID}))
	require.Equal(t, float64(403), res["status"], "queue-invisible caller must be denied: %v", res)

	ok := r.env.callMap("api_ticket_appointments", r.args(r.ownerID, map[string]any{"ticket_id": r.ticketID}))
	require.Len(t, ok["appointments"].([]any), 1)
}

func TestCalendarRegression_APIOptionsFiltersBeforeLimit(t *testing.T) {
	r := seedCalendarReg(t)
	// Visible queue (owner's group) gets one older ticket; a hidden
	// queue gets 101 newer tickets. LIMIT 100 must apply after the
	// visibility filter, or the visible ticket disappears.
	adapter := database.GetAdapter()
	stateNew, err := lookups.ID(context.Background(), r.db, lookups.StateLookup, lookups.StateNew)
	require.NoError(t, err)
	lockUnlock, err := lookups.ID(context.Background(), r.db, lookups.LockType, lookups.LockUnlock)
	require.NoError(t, err)
	var priorityID int
	require.NoError(t, r.db.QueryRow(database.ConvertPlaceholders("SELECT id FROM ticket_priority WHERE valid_id = 1 ORDER BY id LIMIT 1")).Scan(&priorityID))
	hiddenGrp, err := adapter.InsertWithReturning(r.db, database.ConvertPlaceholders(`
		INSERT INTO `+"`groups`"+` (name, comments, valid_id, create_time, change_time, create_by, change_by)
		VALUES (?, 'cal reg hidden', 1, ?, ?, 1, 1) RETURNING id`), "cal_reg_hidden_"+r.sfx, r.ts, r.ts)
	require.NoError(t, err)
	var followUpID int
	require.NoError(t, r.db.QueryRow(database.ConvertPlaceholders("SELECT follow_up_id FROM queue ORDER BY id LIMIT 1")).Scan(&followUpID))
	hiddenQueue, err := adapter.InsertWithReturning(r.db, database.ConvertPlaceholders(`
		INSERT INTO queue (name, group_id, system_address_id, salutation_id, signature_id,
			follow_up_id, follow_up_lock, valid_id, create_time, change_time, create_by, change_by)
		VALUES (?, ?, 1, 1, 1, ?, 0, 1, ?, ?, 1, 1) RETURNING id`), "cal_reg_hidden_q_"+r.sfx, hiddenGrp, followUpID, r.ts, r.ts)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = r.db.Exec(database.ConvertPlaceholders("DELETE FROM ticket WHERE tn LIKE ?"), "reghid-"+r.sfx+"%")
		_, _ = r.db.Exec(database.ConvertPlaceholders("DELETE FROM queue WHERE id = ?"), hiddenQueue)
		_, _ = r.db.Exec(database.ConvertPlaceholders("DELETE FROM `groups` WHERE id = ?"), hiddenGrp)
	})
	ins := func(tn string, queueID, owner int64) {
		_, err := r.db.Exec(database.ConvertPlaceholders(`
			INSERT INTO ticket (tn, title, queue_id, ticket_lock_id, user_id, responsible_user_id,
				ticket_priority_id, ticket_state_id, timeout, until_time, escalation_time,
				escalation_update_time, escalation_response_time, escalation_solution_time,
				archive_flag, create_time, create_by, change_time, change_by)
			VALUES (?, 'Reg Opt Ticket', ?, ?, ?, ?, ?, ?, 0, 0, 0, 0, 0, 0, 0, ?, 1, ?, 1)`),
			tn, queueID, lockUnlock, owner, owner, priorityID, stateNew, r.ts, r.ts)
		require.NoError(t, err)
	}
	ins("regvis-"+r.sfx, r.queueID, r.ownerID)
	for i := range 101 {
		ins(fmt.Sprintf("reghid-%s-%03d", r.sfx, i), hiddenQueue, r.ownerID)
	}

	res := r.env.callMap("api_options", r.args(r.ownerID, nil))
	found := false
	for _, tk := range res["tickets"].([]any) {
		if tk.(map[string]any)["tn"] == "regvis-"+r.sfx {
			found = true
		}
	}
	require.True(t, found, "visible queue ticket must survive LIMIT 100: %v", res["tickets"])
}

func TestCalendarRegression_RuleIDDedupeAndRuneSafety(t *testing.T) {
	r := seedCalendarReg(t)
	dup := strings.Repeat("é", 40)
	res := r.env.callMap("api_set_escalation_rules", r.args(r.ownerID, map[string]any{
		"id": r.calID,
		"escalation_rules": []map[string]any{
			{"id": dup, "escalation_field": "escalation_time", "queue_ids": []int64{r.queueID}},
			{"id": dup, "escalation_field": "escalation_solution_time", "queue_ids": []int64{r.queueID}},
		},
	}))
	require.Nil(t, res["error"], "set rules failed: %v", res)
	rules := res["calendar"].(map[string]any)["escalation_rules"].([]any)
	require.Len(t, rules, 2)
	seen := map[string]bool{}
	for _, rule := range rules {
		id := rule.(map[string]any)["id"].(string)
		require.False(t, seen[id], "duplicate rule id %q", id)
		seen[id] = true
		require.LessOrEqual(t, len([]rune(id)), 32)
		require.True(t, utf8.ValidString(id), "rule id %q is invalid UTF-8", id)
	}
}

func TestCalendarRegression_UpdateCalendarGroupCheck(t *testing.T) {
	r := seedCalendarReg(t)
	res := r.env.callMap("api_update_calendar", r.args(r.ownerID, map[string]any{
		"id": r.calID, "group_id": r.otherGrp, "name": "Moved",
	}))
	require.Equal(t, float64(403), res["status"], "moving to a foreign group must be denied: %v", res)
}

func TestCalendarRegression_ExcludeOccurrenceMissing(t *testing.T) {
	r := seedCalendarReg(t)
	res := r.env.callMap("api_exclude_occurrence", r.args(r.ownerID, map[string]any{
		"id": 999999999, "date": "2031-01-02",
	}))
	require.Equal(t, float64(404), res["status"])
}

func TestCalendarRegression_EscalationSyncRefreshesResourceAndActingUser(t *testing.T) {
	r := seedCalendarReg(t)
	res := r.env.callMap("api_set_escalation_rules", r.args(r.ownerID, map[string]any{
		"id": r.calID,
		"escalation_rules": []map[string]any{{
			"id": "reg-sync", "escalation_field": "escalation_solution_time",
			"queue_ids": []int64{r.queueID}, "duration_minutes": 30,
		}},
	}))
	require.Nil(t, res["error"], "set rules failed: %v", res)

	// Job path: acting user must be the calendar creator, not user 1.
	jobRes := r.env.callMap("job_sync_escalations", map[string]any{})
	require.Nil(t, jobRes["error"], "job failed: %v", jobRes)
	var createBy, resourceID string
	require.NoError(t, r.db.QueryRow(database.ConvertPlaceholders(
		"SELECT create_by, resource_id FROM calendar_appointment WHERE ticket_appointment_rule_id = ?"), "reg-sync").Scan(&createBy, &resourceID))
	require.Equal(t, fmt.Sprintf("%d", r.ownerID), createBy)
	require.Contains(t, resourceID, fmt.Sprintf("%d", r.ownerID))

	// Reassign the ticket owner; re-sync must refresh resource_id.
	_, err := r.db.Exec(database.ConvertPlaceholders("UPDATE ticket SET user_id = ? WHERE id = ?"), r.otherID, r.ticketID)
	require.NoError(t, err)
	syncRes := r.env.callMap("api_sync_escalations", r.args(r.ownerID, map[string]any{"id": r.calID}))
	require.Nil(t, syncRes["error"], "sync failed: %v", syncRes)
	require.NoError(t, r.db.QueryRow(database.ConvertPlaceholders(
		"SELECT resource_id FROM calendar_appointment WHERE ticket_appointment_rule_id = ?"), "reg-sync").Scan(&resourceID))
	require.Contains(t, resourceID, fmt.Sprintf("%d", r.otherID))
	require.NotContains(t, resourceID, fmt.Sprintf("%d", r.ownerID))
}

func TestCalendarRegression_ICSFoldingUTF8(t *testing.T) {
	r := seedCalendarReg(t)
	appt := r.mkAppointment(r.ownerID, map[string]any{"title": "Réunion " + strings.Repeat("é", 80)})
	apptID := int64(appt["id"].(float64))
	export := r.env.callMap("api_export_appointment_ics", r.args(r.ownerID, map[string]any{"id": apptID}))
	raw, err := base64.StdEncoding.DecodeString(export["data"].(string))
	require.NoError(t, err)
	for _, line := range strings.Split(string(raw), "\r\n") {
		require.LessOrEqual(t, len(line), 75, "ICS line exceeds 75 octets: %q", line)
		require.True(t, utf8.ValidString(line), "ICS line is invalid UTF-8: %q", line)
	}
	require.Contains(t, strings.ReplaceAll(string(raw), "\r\n ", ""), strings.Repeat("é", 80))
}
