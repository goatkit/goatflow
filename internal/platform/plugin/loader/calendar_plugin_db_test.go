package loader_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/lookups"
	"github.com/goatkit/goatflow/internal/platform/plugin"
	"github.com/goatkit/goatflow/internal/platform/plugin/loader"
)

type capturedEmail struct {
	To      string
	Subject string
	Body    string
	HTML    bool
}

type calendarTestHostAPI struct {
	*plugin.ProdHostAPI
	mu     sync.Mutex
	emails []capturedEmail
}

func (h *calendarTestHostAPI) SendEmail(_ context.Context, to, subject, body string, html bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.emails = append(h.emails, capturedEmail{To: to, Subject: subject, Body: body, HTML: html})
	return nil
}
func (h *calendarTestHostAPI) SendPushNotification(_ context.Context, _ []int64, _, _, _ string) (int, error) {
	return 0, nil
}

func (h *calendarTestHostAPI) popEmails() []capturedEmail {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := append([]capturedEmail(nil), h.emails...)
	h.emails = nil
	return out
}

type calendarEnv struct {
	t    *testing.T
	ctx  context.Context
	mgr  *plugin.Manager
	host *calendarTestHostAPI
}

func loadCalendarPlugin(t *testing.T) *calendarEnv {
	t.Helper()
	if err := database.InitTestDB(); err != nil {
		t.Skipf("test database not available: %v", err)
	}
	db, err := database.GetDB()
	require.NoError(t, err)

	_, filename, _, _ := runtime.Caller(0)
	wasmPath := filepath.Join(filepath.Dir(filename), "..", "..", "..", "..", "plugins", "calendar", "calendar.wasm")

	prod := plugin.NewProdHostAPI(plugin.WithDB("default", db))
	spy := &calendarTestHostAPI{ProdHostAPI: prod}
	mgr := plugin.NewManager(spy)
	prod.PluginManager = mgr
	ctx := context.Background()
	l := loader.NewLoader(t.TempDir(), mgr, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, l.LoadWASMFromPath(ctx, wasmPath))
	t.Cleanup(func() { _ = mgr.Unregister(ctx, "calendar") })
	return &calendarEnv{t: t, ctx: ctx, mgr: mgr, host: spy}
}

func (e *calendarEnv) callMap(fn string, args map[string]any) map[string]any {
	e.t.Helper()
	raw, err := json.Marshal(args)
	require.NoError(e.t, err)
	out, err := e.mgr.Call(e.ctx, "calendar", fn, raw)
	require.NoError(e.t, err)
	var parsed map[string]any
	require.NoError(e.t, json.Unmarshal(out, &parsed), string(out))
	return parsed
}

func TestCalendarPlugin_Workflows(t *testing.T) {
	e := loadCalendarPlugin(t)
	db, err := database.GetDB()
	require.NoError(t, err)
	adapter := database.GetAdapter()
	ctx := context.Background()
	now := time.Now()
	ts := now.Format("2006-01-02 15:04:05")
	sfx := fmt.Sprintf("%d", now.UnixNano())

	cleanup := func(id int, queries ...string) {
		t.Cleanup(func() {
			for _, q := range queries {
				if _, qErr := db.Exec(database.ConvertPlaceholders(q), id); qErr != nil {
					t.Errorf("cleanup %d (%s): %v", id, q, qErr)
				}
			}
		})
	}

	// 1. Verify manifest capabilities registered cleanly.
	p, ok := e.mgr.Get("calendar")
	require.True(t, ok)
	reg := p.GKRegister()
	assert.Equal(t, "calendar", reg.Name)
	assert.NotEmpty(t, reg.MenuItems)
	assert.Equal(t, "agent", reg.MenuItems[0].Location)
	assert.Equal(t, "/calendar", reg.MenuItems[0].Path)
	assert.Len(t, reg.Widgets, 1)
	assert.Len(t, reg.Jobs, 2)

	// Seed two groups, one queue, three agents, and one open ticket with escalation time.
	grpOwnerID, err := adapter.InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO `+"`groups`"+` (name, comments, valid_id, create_time, change_time, create_by, change_by)
		VALUES (?, 'cal test', 1, ?, ?, 1, 1) RETURNING id`), "cal_owner_"+sfx, ts, ts)
	require.NoError(t, err)
	cleanup(int(grpOwnerID), "DELETE FROM group_user WHERE group_id = ?", "DELETE FROM `groups` WHERE id = ?")

	grpSharedID, err := adapter.InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO `+"`groups`"+` (name, comments, valid_id, create_time, change_time, create_by, change_by)
		VALUES (?, 'cal shared test', 1, ?, ?, 1, 1) RETURNING id`), "cal_shared_"+sfx, ts, ts)
	require.NoError(t, err)
	cleanup(int(grpSharedID), "DELETE FROM group_user WHERE group_id = ?", "DELETE FROM `groups` WHERE id = ?")

	var followUpID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT follow_up_id FROM queue ORDER BY id LIMIT 1")).Scan(&followUpID))
	queueID, err := adapter.InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO queue (name, group_id, system_address_id, salutation_id, signature_id,
			follow_up_id, follow_up_lock, valid_id, create_time, change_time, create_by, change_by)
		VALUES (?, ?, 1, 1, 1, ?, 0, 1, ?, ?, 1, 1) RETURNING id`), "cal_q_"+sfx, grpOwnerID, followUpID, ts, ts)
	require.NoError(t, err)
	cleanup(int(queueID), "DELETE FROM ticket WHERE queue_id = ?", "DELETE FROM queue WHERE id = ?")

	newUser := func(login string) int64 {
		id, uErr := adapter.InsertWithReturning(db, database.ConvertPlaceholders(`
			INSERT INTO users (login, pw, first_name, last_name, valid_id, create_time, create_by, change_time, change_by)
			VALUES (?, 'x', 'Cal', 'Agent', 1, ?, 1, ?, 1) RETURNING id`), login, ts, ts)
		require.NoError(t, uErr)
		cleanup(int(id), "DELETE FROM group_user WHERE user_id = ?", "DELETE FROM users WHERE id = ?")
		return id
	}
	ownerAgentID := newUser("cal.owner." + sfx + "@example.com")
	outsiderAgentID := newUser("cal.outsider." + sfx + "@example.com")
	groupMemberAgentID := newUser("cal.member." + sfx + "@example.com")

	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO group_user (user_id, group_id, permission_key, create_time, change_time, create_by, change_by) VALUES (?, ?, 'rw', ?, ?, 1, 1)`), ownerAgentID, grpOwnerID, ts, ts)
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO group_user (user_id, group_id, permission_key, create_time, change_time, create_by, change_by) VALUES (?, ?, 'ro', ?, ?, 1, 1)`), groupMemberAgentID, grpSharedID, ts, ts)
	require.NoError(t, err)

	stateNew, err := lookups.ID(ctx, db, lookups.StateLookup, lookups.StateNew)
	require.NoError(t, err)
	stateClosed, err := lookups.ID(ctx, db, lookups.StateLookup, lookups.StateClosedSuccessful)
	require.NoError(t, err)
	lockUnlock, err := lookups.ID(ctx, db, lookups.LockType, lookups.LockUnlock)
	require.NoError(t, err)
	var priorityID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT id FROM ticket_priority WHERE valid_id = 1 ORDER BY id LIMIT 1")).Scan(&priorityID))

	escEpoch := now.Add(3 * time.Hour).Unix()
	ticketTN := "cal" + sfx[len(sfx)-6:]
	ticketID, err := adapter.InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO ticket (tn, title, queue_id, ticket_lock_id, user_id, responsible_user_id,
			ticket_priority_id, ticket_state_id, timeout, until_time, escalation_time,
			escalation_update_time, escalation_response_time, escalation_solution_time,
			archive_flag, create_time, create_by, change_time, change_by)
		VALUES (?, 'Escalating SLA Ticket', ?, ?, ?, ?, ?, ?, 0, 0, ?, 0, 0, ?, 0, ?, 1, ?, 1) RETURNING id`),
		ticketTN, queueID, lockUnlock, ownerAgentID, ownerAgentID, priorityID, stateNew, escEpoch, escEpoch, ts, ts)
	require.NoError(t, err)
	cleanup(int(ticketID), "DELETE FROM calendar_appointment_ticket WHERE ticket_id = ?", "DELETE FROM ticket WHERE id = ?")

	// 2. Calendar CRUD + sharing + access enforcement.
	createdCal := e.callMap("api_create_calendar", map[string]any{
		"_user_id":   ownerAgentID,
		"_is_admin":  false,
		"_user_role": "Agent",
		"name":       "Team Calendar " + sfx,
		"group_id":   grpOwnerID,
		"color":      "#10b981",
	})
	calMap, ok := createdCal["calendar"].(map[string]any)
	require.True(t, ok, "unexpected create response: %v", createdCal)
	calID := int64(calMap["id"].(float64))
	initialSalt := calMap["salt_string"].(string)
	require.NotEmpty(t, initialSalt)
	t.Cleanup(func() {
		_, _ = e.mgr.Call(ctx, "calendar", "api_delete_calendar", []byte(fmt.Sprintf(`{"_user_id":1,"_is_admin":true,"_user_role":"Admin","id":%d}`, calID)))
	})

	// Outsider cannot see or write to unshared calendar.
	outsiderList := e.callMap("api_list_calendars", map[string]any{"_user_id": outsiderAgentID, "_is_admin": false, "_user_role": "Agent"})
	for _, c := range outsiderList["calendars"].([]any) {
		assert.NotEqual(t, float64(calID), c.(map[string]any)["id"])
	}
	deniedAppt := e.callMap("api_create_appointment", map[string]any{
		"_user_id": outsiderAgentID, "_is_admin": false, "_user_role": "Agent",
		"calendar_id": calID, "title": "Unauthorized", "start_time": now.Add(time.Hour).Format("2006-01-02 15:04:05"),
	})
	assert.Equal(t, float64(403), deniedAppt["status"])

	// Share ro with outsiderAgentID and ro with grpSharedID.
	sharedResp := e.callMap("api_share_calendar", map[string]any{
		"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent",
		"id":            calID,
		"shared_users":  []map[string]any{{"user_id": outsiderAgentID, "permission": "ro"}},
		"shared_groups": []map[string]any{{"group_id": grpSharedID, "permission": "ro"}},
	})
	require.Nil(t, sharedResp["error"])

	// Both outsiderAgentID and groupMemberAgentID can list, still blocked on write.
	foundOutsider, foundMember := false, false
	for _, c := range e.callMap("api_list_calendars", map[string]any{"_user_id": outsiderAgentID, "_is_admin": false, "_user_role": "Agent"})["calendars"].([]any) {
		if c.(map[string]any)["id"] == float64(calID) {
			assert.Equal(t, "ro", c.(map[string]any)["access"])
			foundOutsider = true
		}
	}
	for _, c := range e.callMap("api_list_calendars", map[string]any{"_user_id": groupMemberAgentID, "_is_admin": false, "_user_role": "Agent"})["calendars"].([]any) {
		if c.(map[string]any)["id"] == float64(calID) {
			assert.Equal(t, "ro", c.(map[string]any)["access"])
			foundMember = true
		}
	}
	assert.True(t, foundOutsider)
	assert.True(t, foundMember)

	roDenied := e.callMap("api_create_appointment", map[string]any{
		"_user_id": outsiderAgentID, "_is_admin": false, "_user_role": "Agent",
		"calendar_id": calID, "title": "RO Write Blocked", "start_time": now.Add(time.Hour).Format("2006-01-02 15:04:05"),
	})
	assert.Equal(t, float64(403), roDenied["status"])

	// Upgrade outsiderAgentID to rw -> can create appointment.
	_ = e.callMap("api_share_calendar", map[string]any{
		"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent",
		"id":           calID,
		"shared_users": []map[string]any{{"user_id": outsiderAgentID, "permission": "rw"}},
	})

	// 3. Ticket-linked appointment with due reminder & idempotent job delivery.
	dueStart := now.Add(5 * time.Minute)
	dueApptRes := e.callMap("api_create_appointment", map[string]any{
		"_user_id": outsiderAgentID, "_is_admin": false, "_user_role": "Agent",
		"calendar_id":           calID,
		"title":                 "Customer Bridge Call",
		"description":           "Discuss P1 incident",
		"location":              "Zoom",
		"start_time":            dueStart.Format("2006-01-02 15:04:05"),
		"end_time":              dueStart.Add(45 * time.Minute).Format("2006-01-02 15:04:05"),
		"ticket_id":             ticketID,
		"notify_before_minutes": 15,
	})
	require.Nil(t, dueApptRes["error"])
	dueAppt := dueApptRes["appointment"].(map[string]any)
	dueApptID := int64(dueAppt["id"].(float64))
	assert.Equal(t, float64(ticketID), dueAppt["ticket_id"])
	assert.Equal(t, ticketTN, dueAppt["ticket_number"])

	// Ticket appointments lookup shows the linked appointment.
	tkAppts := e.callMap("api_ticket_appointments", map[string]any{
		"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent",
		"ticket_id": ticketID,
	})
	require.Len(t, tkAppts["appointments"].([]any), 1)

	// Run reminders once -> sends to creator + ticket owner; running again sends 0.
	e.host.popEmails()
	remRes1 := e.callMap("api_run_reminders", map[string]any{"_is_admin": true})
	assert.GreaterOrEqual(t, int(remRes1["sent"].(float64)), 1)
	emails := e.host.popEmails()
	var matchedEmail *capturedEmail
	for i := range emails {
		if strings.Contains(emails[i].Subject, "Customer Bridge Call") {
			matchedEmail = &emails[i]
			break
		}
	}
	require.NotNil(t, matchedEmail, "expected reminder email for Customer Bridge Call, got: %+v", emails)
	assert.Contains(t, matchedEmail.Body, ticketTN)

	remRes2 := e.callMap("api_run_reminders", map[string]any{"_is_admin": true})
	assert.Equal(t, float64(0), remRes2["sent"])

	// 4. Recurring events (Daily interval=2 count=4) + occurrence exclusion.
	seriesStart := time.Date(now.Year(), now.Month(), now.Day(), 10, 0, 0, 0, now.Location()).AddDate(0, 0, 1)
	recRes := e.callMap("api_create_appointment", map[string]any{
		"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent",
		"calendar_id":    calID,
		"title":          "Triage Standup",
		"start_time":     seriesStart.Format("2006-01-02 15:04:05"),
		"end_time":       seriesStart.Add(30 * time.Minute).Format("2006-01-02 15:04:05"),
		"recurring":      true,
		"recur_type":     "Daily",
		"recur_interval": 2,
		"recur_count":    4,
	})
	require.Nil(t, recRes["error"])
	recApptID := int64(recRes["appointment"].(map[string]any)["id"].(float64))

	rangeList := e.callMap("api_list_appointments", map[string]any{
		"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent",
		"calendar_ids": fmt.Sprintf("%d", calID),
		"start":        seriesStart.Add(-24 * time.Hour).Format("2006-01-02 15:04:05"),
		"end":          seriesStart.AddDate(0, 0, 10).Format("2006-01-02 15:04:05"),
	})
	standups := 0
	for _, item := range rangeList["appointments"].([]any) {
		if item.(map[string]any)["title"] == "Triage Standup" {
			standups++
		}
	}
	assert.Equal(t, 4, standups)

	// Exclude the second occurrence (+2 days).
	exclDate := seriesStart.AddDate(0, 0, 2).Format("2006-01-02")
	_ = e.callMap("api_exclude_occurrence", map[string]any{
		"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent",
		"id": recApptID, "date": exclDate,
	})
	rangeAfterExcl := e.callMap("api_list_appointments", map[string]any{
		"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent",
		"calendar_ids": fmt.Sprintf("%d", calID),
		"start":        seriesStart.Add(-24 * time.Hour).Format("2006-01-02 15:04:05"),
		"end":          seriesStart.AddDate(0, 0, 10).Format("2006-01-02 15:04:05"),
	})
	standupsAfter := 0
	for _, item := range rangeAfterExcl["appointments"].([]any) {
		m := item.(map[string]any)
		if m["title"] == "Triage Standup" {
			assert.NotEqual(t, exclDate, m["occurrence_date"])
			standupsAfter++
		}
	}
	assert.Equal(t, 3, standupsAfter)

	// 5. RFC 5545 iCal export, public subscription, and token rotation.
	exportSingle := e.callMap("api_export_appointment_ics", map[string]any{
		"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent", "id": dueApptID,
	})
	assert.Equal(t, true, exportSingle["_binary"])
	assert.Equal(t, "text/calendar; charset=utf-8", exportSingle["content_type"])
	singleICS, err := base64.StdEncoding.DecodeString(exportSingle["data"].(string))
	require.NoError(t, err)
	assert.Contains(t, string(singleICS), "BEGIN:VCALENDAR")
	assert.Contains(t, string(singleICS), "SUMMARY:Customer Bridge Call")
	assert.Contains(t, string(singleICS), "X-GOATFLOW-TICKET-NUMBER:"+ticketTN)
	assert.Contains(t, string(singleICS), "TRIGGER:-PT15M")

	// Public subscription succeeds with initial token and rejects wrong token.
	subOK := e.callMap("api_ical_subscription", map[string]any{"id": calID, "token": initialSalt})
	assert.Equal(t, true, subOK["_binary"])
	calICS, err := base64.StdEncoding.DecodeString(subOK["data"].(string))
	require.NoError(t, err)
	assert.Contains(t, string(calICS), "RRULE:FREQ=DAILY;INTERVAL=2;COUNT=4")
	assert.Contains(t, string(calICS), "EXDATE:")

	subBad := e.callMap("api_ical_subscription", map[string]any{"id": calID, "token": "wrong-token"})
	assert.Equal(t, float64(404), subBad["status"])

	// Rotate token -> old token stops working, new token succeeds.
	rotRes := e.callMap("api_rotate_token", map[string]any{"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent", "id": calID})
	newSalt := rotRes["calendar"].(map[string]any)["salt_string"].(string)
	assert.NotEqual(t, initialSalt, newSalt)
	assert.Equal(t, float64(404), e.callMap("api_ical_subscription", map[string]any{"id": calID, "token": initialSalt})["status"])
	assert.Equal(t, true, e.callMap("api_ical_subscription", map[string]any{"id": calID, "token": newSalt})["_binary"])

	// 6. Escalation sync: create rule -> sync creates appointment -> ticket closes -> re-sync removes it.
	rulesRes := e.callMap("api_set_escalation_rules", map[string]any{
		"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent",
		"id": calID,
		"escalation_rules": []map[string]any{{
			"id":                    "sol-sla",
			"escalation_field":      "escalation_solution_time",
			"queue_ids":             []int64{queueID},
			"duration_minutes":      30,
			"notify_before_minutes": 10,
		}},
	})
	require.Nil(t, rulesRes["error"])

	sync1 := e.callMap("api_sync_escalations", map[string]any{
		"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent", "id": calID,
	})
	assert.Equal(t, float64(1), sync1["upserted"])

	tkAfterSync := e.callMap("api_ticket_appointments", map[string]any{
		"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent", "ticket_id": ticketID,
	})
	require.Len(t, tkAfterSync["appointments"].([]any), 2)

	// Close ticket -> re-sync deletes the synced escalation appointment cleanly.
	_, err = db.Exec(database.ConvertPlaceholders("UPDATE ticket SET ticket_state_id = ? WHERE id = ?"), stateClosed, ticketID)
	require.NoError(t, err)
	sync2 := e.callMap("api_sync_escalations", map[string]any{
		"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent", "id": calID,
	})
	assert.Equal(t, float64(1), sync2["removed"])

	tkAfterClose := e.callMap("api_ticket_appointments", map[string]any{
		"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent", "ticket_id": ticketID,
	})
	require.Len(t, tkAfterClose["appointments"].([]any), 1)

	// 7. Page UI & Upcoming widget render non-empty HTML.
	pageRes := e.callMap("page_calendar", map[string]any{"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent"})
	assert.Equal(t, "Calendar", pageRes["title"])
	assert.Equal(t, "pages/calendar/index.pongo2", pageRes["template"])
	assert.NotContains(t, pageRes, "html")

	widgetRes := e.callMap("widget_upcoming", map[string]any{"_user_id": ownerAgentID, "_is_admin": false, "_user_role": "Agent"})
	assert.Contains(t, widgetRes["html"], "Customer Bridge Call")
}
