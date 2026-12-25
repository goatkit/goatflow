//go:build tinygo.wasm

// Package main implements the first-party Calendar & Appointments WASM plugin
// for GoatFlow, reusing the OTRS-compatible calendar tables across MySQL/MariaDB
// and PostgreSQL.
package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"sort"
	"strconv"
	"strings"
	"time"
	"unsafe"
)

const pluginVersion = "1.0.0"

func main() {}

var manifestJSON = `{
  "name": "calendar",
  "version": "` + pluginVersion + `",
  "description": "Agent calendars (day/week/month), ticket-linked appointments, reminders, recurring series, sharing, iCal export/subscription, and escalation sync",
  "author": "GoatFlow Team",
  "license": "Apache-2.0",
  "homepage": "https://goatflow.io",
  "icon": "fa-calendar-days",
  "menu_items": [
    {
      "id": "calendar-main",
      "label": "Calendar",
      "icon": "fa-calendar-days",
      "path": "/calendar",
      "location": "agent",
      "order": 40
    }
  ],
  "widgets": [
    {
      "id": "calendar_upcoming",
      "title": "Upcoming Appointments",
      "description": "Next scheduled appointments for your accessible calendars",
      "handler": "widget_upcoming",
      "location": "agent_home",
      "size": "medium",
      "refreshable": true
    }
  ],
  "jobs": [
    {
      "id": "calendar-reminders",
      "handler": "job_send_reminders",
      "schedule": "*/5 * * * *",
      "description": "Send due appointment reminder emails",
      "enabled": true,
      "timeout": "1m"
    },
    {
      "id": "calendar-escalation-sync",
      "handler": "job_sync_escalations",
      "schedule": "*/5 * * * *",
      "description": "Sync ticket escalations into calendar appointments",
      "enabled": true,
      "timeout": "2m"
    }
  ],
  "routes": [
    {"method": "GET", "path": "/calendar", "handler": "page_calendar", "middleware": ["auth", "agent"], "description": "Agent calendar day/week/month UI"},
    {"method": "GET", "path": "/api/plugins/calendar/options", "handler": "api_options", "middleware": ["auth", "agent"], "description": "Reference options for calendar modals"},
    {"method": "GET", "path": "/api/plugins/calendar/calendars", "handler": "api_list_calendars", "middleware": ["auth", "agent"], "description": "List accessible calendars"},
    {"method": "POST", "path": "/api/plugins/calendar/calendars", "handler": "api_create_calendar", "middleware": ["auth", "agent"], "description": "Create a calendar"},
    {"method": "PUT", "path": "/api/plugins/calendar/calendars/:id", "handler": "api_update_calendar", "middleware": ["auth", "agent"], "description": "Update a calendar"},
    {"method": "DELETE", "path": "/api/plugins/calendar/calendars/:id", "handler": "api_delete_calendar", "middleware": ["auth", "agent"], "description": "Delete a calendar"},
    {"method": "PUT", "path": "/api/plugins/calendar/calendars/:id/share", "handler": "api_share_calendar", "middleware": ["auth", "agent"], "description": "Update calendar sharing grants"},
    {"method": "POST", "path": "/api/plugins/calendar/calendars/:id/rotate-token", "handler": "api_rotate_token", "middleware": ["auth", "agent"], "description": "Rotate calendar iCal subscription token"},
    {"method": "PUT", "path": "/api/plugins/calendar/calendars/:id/escalation-rules", "handler": "api_set_escalation_rules", "middleware": ["auth", "agent"], "description": "Configure ticket escalation sync rules"},
    {"method": "POST", "path": "/api/plugins/calendar/calendars/:id/sync-escalations", "handler": "api_sync_escalations", "middleware": ["auth", "agent"], "description": "Sync ticket escalations into a calendar"},
    {"method": "GET", "path": "/api/plugins/calendar/appointments", "handler": "api_list_appointments", "middleware": ["auth", "agent"], "description": "List and expand appointments within a time range"},
    {"method": "POST", "path": "/api/plugins/calendar/appointments", "handler": "api_create_appointment", "middleware": ["auth", "agent"], "description": "Create an appointment"},
    {"method": "GET", "path": "/api/plugins/calendar/appointments/:id", "handler": "api_get_appointment", "middleware": ["auth", "agent"], "description": "Get an appointment by ID"},
    {"method": "PUT", "path": "/api/plugins/calendar/appointments/:id", "handler": "api_update_appointment", "middleware": ["auth", "agent"], "description": "Update an appointment"},
    {"method": "DELETE", "path": "/api/plugins/calendar/appointments/:id", "handler": "api_delete_appointment", "middleware": ["auth", "agent"], "description": "Delete an appointment"},
    {"method": "POST", "path": "/api/plugins/calendar/appointments/:id/exclude", "handler": "api_exclude_occurrence", "middleware": ["auth", "agent"], "description": "Exclude one occurrence date from a recurring series"},
    {"method": "GET", "path": "/api/plugins/calendar/tickets/:ticket_id/appointments", "handler": "api_ticket_appointments", "middleware": ["auth", "agent"], "description": "List appointments linked to a ticket"},
    {"method": "POST", "path": "/api/plugins/calendar/reminders/run", "handler": "api_run_reminders", "middleware": ["auth", "admin"], "description": "Trigger due appointment reminders"},
    {"method": "GET", "path": "/api/plugins/calendar/calendars/:id/export.ics", "handler": "api_export_calendar_ics", "middleware": ["auth", "agent"], "description": "Export calendar as RFC 5545 iCal"},
    {"method": "GET", "path": "/api/plugins/calendar/appointments/:id/export.ics", "handler": "api_export_appointment_ics", "middleware": ["auth", "agent"], "description": "Export appointment as RFC 5545 iCal"},
    {"method": "GET", "path": "/api/plugins/calendar/ical/:id/:token", "handler": "api_ical_subscription", "middleware": ["public"], "description": "Public token-authenticated iCal subscription feed"}
  ],
  "resources": {
    "memory_mb": 64,
    "call_timeout": "20s",
    "permissions": [
      {
        "type": "db",
        "access": "readwrite",
        "scope": ["calendar", "calendar_appointment", "calendar_appointment_ticket"]
      },
      {
        "type": "db",
        "access": "read",
        "scope": ["ticket", "ticket_state", "ticket_state_type", "queue", "groups", "group_user", "role_user", "roles", "group_role", "users", "user_preferences", "valid"]
      },
      {
        "type": "email"
      }
    ]
  },
  "error_codes": [
    {"code": "forbidden", "message": "Access denied", "http_status": 403},
    {"code": "not_found", "message": "Calendar or appointment not found", "http_status": 404},
    {"code": "bad_request", "message": "Invalid calendar payload", "http_status": 400},
    {"code": "db_error", "message": "Database error", "http_status": 500}
  ]
}`

//export gk_malloc
func gk_malloc(size uint32) uint32 {
	if size == 0 {
		size = 1
	}
	buf := make([]byte, size)
	return uint32(uintptr(unsafe.Pointer(&buf[0])))
}

//export gk_free
func gk_free(ptr uint32) {}

//export gk_register
func gk_register() uint64 {
	ptr := gk_malloc(uint32(len(manifestJSON)))
	dst := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), len(manifestJSON))
	copy(dst, manifestJSON)
	return (uint64(ptr) << 32) | uint64(len(manifestJSON))
}

//export gk_call
func gk_call(fnPtr, fnLen, argsPtr, argsLen uint32) uint64 {
	fn := readString(fnPtr, fnLen)
	argsRaw := readString(argsPtr, argsLen)

	var args map[string]any
	if strings.TrimSpace(argsRaw) != "" {
		_ = json.Unmarshal([]byte(argsRaw), &args)
	}
	if args == nil {
		args = map[string]any{}
	}

	var result string
	switch fn {
	case "__health_ping__":
		result = jsonString(map[string]any{"status": "ok", "plugin": "calendar", "version": pluginVersion})
	case "page_calendar":
		result = handlePageCalendar(args)
	case "widget_upcoming":
		result = handleWidgetUpcoming(args)
	case "api_options":
		result = handleAPIOptions(args)
	case "api_list_calendars":
		result = handleListCalendars(args)
	case "api_create_calendar":
		result = handleCreateCalendar(args)
	case "api_update_calendar":
		result = handleUpdateCalendar(args)
	case "api_delete_calendar":
		result = handleDeleteCalendar(args)
	case "api_share_calendar":
		result = handleShareCalendar(args)
	case "api_rotate_token":
		result = handleRotateToken(args)
	case "api_set_escalation_rules":
		result = handleSetEscalationRules(args)
	case "api_sync_escalations":
		result = handleSyncEscalationsAPI(args)
	case "api_list_appointments":
		result = handleListAppointments(args)
	case "api_create_appointment":
		result = handleCreateAppointment(args)
	case "api_get_appointment":
		result = handleGetAppointment(args)
	case "api_update_appointment":
		result = handleUpdateAppointment(args)
	case "api_delete_appointment":
		result = handleDeleteAppointment(args)
	case "api_exclude_occurrence":
		result = handleExcludeOccurrence(args)
	case "api_ticket_appointments":
		result = handleTicketAppointments(args)
	case "api_run_reminders":
		result = handleRunRemindersAPI(args)
	case "job_send_reminders":
		result = runRemindersJob()
	case "job_sync_escalations":
		result = runEscalationSyncJob()
	case "api_export_calendar_ics":
		result = handleExportCalendarICS(args)
	case "api_export_appointment_ics":
		result = handleExportAppointmentICS(args)
	case "api_ical_subscription":
		result = handleICalSubscription(args)
	default:
		result = errJSON(404, "unknown function: "+fn)
	}

	ptr := gk_malloc(uint32(len(result)))
	dst := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), len(result))
	copy(dst, result)
	return (uint64(ptr) << 32) | uint64(len(result))
}

func readString(ptr, length uint32) string {
	if ptr == 0 || length == 0 {
		return ""
	}
	return unsafe.String((*byte)(unsafe.Pointer(uintptr(ptr))), length)
}

//go:wasmimport gk host_call
func hostCall(fnPtr, fnLen, argsPtr, argsLen uint32) uint64

//go:wasmimport gk log
func hostLog(level, msgPtr, msgLen uint32)

const (
	levelInfo  = 1
	levelWarn  = 2
	levelError = 3
)

func writeLog(level uint32, message string) {
	if message == "" {
		return
	}
	ptr := gk_malloc(uint32(len(message)))
	copy(unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), len(message)), message)
	hostLog(level, ptr, uint32(len(message)))
}

func callHost(fn string, args any) ([]byte, error) {
	argsJSON, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	fnPtr := gk_malloc(uint32(len(fn)))
	copy(unsafe.Slice((*byte)(unsafe.Pointer(uintptr(fnPtr))), len(fn)), fn)

	argsPtr := gk_malloc(uint32(len(argsJSON)))
	copy(unsafe.Slice((*byte)(unsafe.Pointer(uintptr(argsPtr))), len(argsJSON)), argsJSON)

	res := hostCall(fnPtr, uint32(len(fn)), argsPtr, uint32(len(argsJSON)))
	if res == 0 {
		return nil, fmt.Errorf("host call %s failed", fn)
	}
	ptr := uint32(res >> 32)
	length := uint32(res & 0xFFFFFFFF)
	return []byte(readString(ptr, length)), nil
}

func dbQuery(query string, args ...any) ([]map[string]any, error) {
	if args == nil {
		args = []any{}
	}
	resp, err := callHost("db_query", map[string]any{"query": query, "args": args})
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	if err := json.Unmarshal(resp, &rows); err != nil {
		return nil, fmt.Errorf("decode db_query result: %w", err)
	}
	return rows, nil
}

func dbExec(query string, args ...any) (int64, error) {
	if args == nil {
		args = []any{}
	}
	resp, err := callHost("db_exec", map[string]any{"query": query, "args": args})
	if err != nil {
		return 0, err
	}
	var out struct {
		Affected int64 `json:"affected"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return 0, fmt.Errorf("decode db_exec result: %w", err)
	}
	return out.Affected, nil
}

func sendEmail(to, subject, body string, htmlMode bool) error {
	_, err := callHost("send_email", map[string]any{
		"to":      to,
		"subject": subject,
		"body":    body,
		"html":    htmlMode,
	})
	return err
}

func hostNow() time.Time {
	resp, err := callHost("time_now", map[string]any{})
	if err == nil {
		var out struct {
			Now string `json:"now"`
		}
		if json.Unmarshal(resp, &out) == nil && out.Now != "" {
			if t, ok := parseTimestamp(out.Now); ok {
				return t
			}
		}
	}
	return time.Now()
}

// --- Models & JSON Helpers ---

type shareGrant struct {
	UserID     int64  `json:"user_id"`
	Permission string `json:"permission"` // ro | rw
}

type groupShareGrant struct {
	GroupID    int64  `json:"group_id"`
	Permission string `json:"permission"` // ro | rw
}

type escalationRule struct {
	ID                  string  `json:"id"`
	EscalationField     string  `json:"escalation_field"` // escalation_time | escalation_response_time | escalation_update_time | escalation_solution_time
	TitleTemplate       string  `json:"title_template,omitempty"`
	QueueIDs            []int64 `json:"queue_ids,omitempty"`
	DurationMinutes     int     `json:"duration_minutes,omitempty"`
	NotifyBeforeMinutes int     `json:"notify_before_minutes,omitempty"`
}

type calendarMeta struct {
	SharedUsers     []shareGrant      `json:"shared_users,omitempty"`
	SharedGroups    []groupShareGrant `json:"shared_groups,omitempty"`
	EscalationRules []escalationRule  `json:"escalation_rules,omitempty"`
}

type calendarRecord struct {
	ID              int64             `json:"id"`
	GroupID         int64             `json:"group_id"`
	GroupName       string            `json:"group_name,omitempty"`
	Name            string            `json:"name"`
	Color           string            `json:"color"`
	SaltString      string            `json:"salt_string"`
	ValidID         int64             `json:"valid_id"`
	CreateBy        int64             `json:"create_by"`
	Access          string            `json:"access"` // ro | rw
	SharedUsers     []shareGrant      `json:"shared_users"`
	SharedGroups    []groupShareGrant `json:"shared_groups"`
	EscalationRules []escalationRule  `json:"escalation_rules"`
	SubscribePath   string            `json:"subscribe_path"`
}

type appointmentItem struct {
	ID                  int64   `json:"id"`
	ParentID            *int64  `json:"parent_id,omitempty"`
	ParentAppointmentID int64   `json:"parent_appointment_id,omitempty"`
	CalendarID          int64   `json:"calendar_id"`
	CalendarName        string  `json:"calendar_name,omitempty"`
	CalendarColor       string  `json:"calendar_color,omitempty"`
	UniqueID            string  `json:"unique_id"`
	Title               string  `json:"title"`
	Description         string  `json:"description"`
	Location            string  `json:"location"`
	StartTime           string  `json:"start_time"`
	EndTime             string  `json:"end_time"`
	AllDay              bool    `json:"all_day"`
	NotifyTime          string  `json:"notify_time,omitempty"`
	NotifyBeforeMinutes int     `json:"notify_before_minutes"`
	NotifySent          bool    `json:"notify_sent"`
	Recurring           bool    `json:"recurring"`
	RecurType           string  `json:"recur_type,omitempty"`
	RecurInterval       int     `json:"recur_interval,omitempty"`
	RecurCount          int     `json:"recur_count,omitempty"`
	RecurUntil          string  `json:"recur_until,omitempty"`
	RecurExclude        string  `json:"recur_exclude,omitempty"`
	TicketID            int64   `json:"ticket_id,omitempty"`
	TicketNumber        string  `json:"ticket_number,omitempty"`
	TicketTitle         string  `json:"ticket_title,omitempty"`
	RuleID              string  `json:"rule_id,omitempty"`
	OccurrenceDate      string  `json:"occurrence_date,omitempty"`
	IsOccurrence        bool    `json:"is_occurrence,omitempty"`
	TeamIDs             []int64 `json:"team_ids,omitempty"`
	ResourceIDs         []int64 `json:"resource_ids,omitempty"`
	CanEdit             bool    `json:"can_edit"`
}

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func errJSON(status int, msg string) string {
	return jsonString(map[string]any{"error": msg, "status": status})
}

func callerFromArgs(args map[string]any) (userID int64, isAdmin bool, role string) {
	userID = asInt64(args["_user_id"])
	isAdmin = asBool(args["_is_admin"])
	role = asString(args["_user_role"])
	return userID, isAdmin, role
}

func asString(v any) string {
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case float64:
		if float64(int64(t)) == t {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(t, 10)
	case int:
		return strconv.Itoa(t)
	case bool:
		if t {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprint(t)
	}
}

func asInt64(v any) int64 {
	if v == nil {
		return 0
	}
	switch t := v.(type) {
	case float64:
		return int64(t)
	case int64:
		return t
	case int:
		return int64(t)
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		if err == nil {
			return n
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err == nil {
			return int64(f)
		}
		return 0
	case bool:
		if t {
			return 1
		}
		return 0
	default:
		return 0
	}
}

func asInt(v any) int {
	return int(asInt64(v))
}

func asBool(v any) bool {
	if v == nil {
		return false
	}
	switch t := v.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case int64:
		return t != 0
	case int:
		return t != 0
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		return s == "true" || s == "1" || s == "yes" || s == "on"
	default:
		return false
	}
}

func asInt64Slice(v any) []int64 {
	if v == nil {
		return nil
	}
	rawSlice, ok := v.([]any)
	if !ok {
		if str, ok2 := v.(string); ok2 && strings.TrimSpace(str) != "" {
			parts := strings.Split(str, ",")
			var out []int64
			for _, p := range parts {
				if n := asInt64(p); n > 0 {
					out = append(out, n)
				}
			}
			return out
		}
		return nil
	}
	var out []int64
	for _, item := range rawSlice {
		if n := asInt64(item); n > 0 {
			out = append(out, n)
		}
	}
	return out
}

func joinInt64CSV(ids []int64) string {
	if len(ids) == 0 {
		return ""
	}
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		if id > 0 {
			parts = append(parts, strconv.FormatInt(id, 10))
		}
	}
	return strings.Join(parts, ",")
}

var cachedServerLoc *time.Location

// serverLocation returns the host's local zone, resolved once from the
// host time_now call (the guest has no timezone data). All stored
// datetimes are server-zone wall times; naive client values are
// interpreted in this zone and offset-bearing values are converted
// into it before storage.
func serverLocation() *time.Location {
	if cachedServerLoc != nil {
		return cachedServerLoc
	}
	cachedServerLoc = time.UTC
	resp, err := callHost("time_now", map[string]any{})
	if err == nil {
		var out struct {
			Now string `json:"now"`
		}
		if json.Unmarshal(resp, &out) == nil && out.Now != "" {
			if t, err := time.Parse(time.RFC3339Nano, out.Now); err == nil && t.Location() != nil {
				cachedServerLoc = t.Location()
			}
		}
	}
	return cachedServerLoc
}

// normalizeClientTime parses a client-supplied time (datetime-local
// naive value or RFC 3339 with offset) into the server zone. Naive
// values are taken as server-zone wall times; offset-bearing values
// are converted, so the result always formats to the same instant.
func normalizeClientTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.In(serverLocation()), true
	}
	layouts := []string{
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04",
		"2006-01-02T15:04",
		"2006-01-02",
	}
	for _, l := range layouts {
		if t, err := time.ParseInLocation(l, s, serverLocation()); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func parseTimestamp(s string) (time.Time, bool) {
	// Stored datetimes are server-zone wall times; inputs are
	// normalized into the server zone (see normalizeClientTime).
	return normalizeClientTime(s)
}

func formatDBTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05")
}

func formatWallTime(t time.Time) string {
	return t.In(serverLocation()).Format("2006-01-02 15:04:05")
}

func formatRFC3339Wall(t time.Time) string {
	return t.In(serverLocation()).Format("2006-01-02T15:04:05")
}

var notifySentColumnEnsured bool

// ensureNotifySentColumn adds the dedicated reminder-sent marker column
// (notify_custom is an OTRS notification-template field and must not be
// reused as a sent flag). Idempotent: a duplicate-column error is
// expected on repeat calls / existing deployments.
func ensureNotifySentColumn() {
	if notifySentColumnEnsured {
		return
	}
	notifySentColumnEnsured = true
	_, _ = dbExec("ALTER TABLE calendar_appointment ADD COLUMN notify_sent SMALLINT NOT NULL DEFAULT 0")
}

func constTimeEqual(a, b string) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	var diff byte
	for i := 0; i < len(a); i++ {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

func validColor(c string) string {
	c = strings.TrimSpace(c)
	if len(c) == 7 && c[0] == '#' {
		for i := 1; i < 7; i++ {
			ch := c[i]
			if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
				return "#3b82f6"
			}
		}
		return c
	}
	return "#3b82f6"
}

func parseCalendarMeta(raw string) (calendarMeta, map[string]any) {
	var meta calendarMeta
	rawMap := map[string]any{}
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return meta, rawMap
	}
	_ = json.Unmarshal([]byte(raw), &meta)
	_ = json.Unmarshal([]byte(raw), &rawMap)
	return meta, rawMap
}

func encodeCalendarMeta(rawMap map[string]any, meta calendarMeta) string {
	if rawMap == nil {
		rawMap = map[string]any{}
	}
	if len(meta.SharedUsers) > 0 {
		rawMap["shared_users"] = meta.SharedUsers
	} else {
		delete(rawMap, "shared_users")
	}
	if len(meta.SharedGroups) > 0 {
		rawMap["shared_groups"] = meta.SharedGroups
	} else {
		delete(rawMap, "shared_groups")
	}
	if len(meta.EscalationRules) > 0 {
		rawMap["escalation_rules"] = meta.EscalationRules
	} else {
		delete(rawMap, "escalation_rules")
	}
	b, _ := json.Marshal(rawMap)
	return string(b)
}

func maxAccess(a, b string) string {
	rank := func(s string) int {
		switch s {
		case "rw":
			return 2
		case "ro":
			return 1
		default:
			return 0
		}
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

func loadUserGroupPerms(userID int64) (map[int64]string, error) {
	perms := map[int64]string{}
	if userID <= 0 {
		return perms, nil
	}
	rows, err := dbQuery(`
		SELECT group_id, permission_key FROM group_user WHERE user_id = ?
		UNION ALL
		SELECT gr.group_id, gr.permission_key
		FROM group_role gr
		JOIN role_user ru ON ru.role_id = gr.role_id
		WHERE ru.user_id = ?
	`, userID, userID)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		gid := asInt64(r["group_id"])
		pk := strings.ToLower(strings.TrimSpace(asString(r["permission_key"])))
		if gid <= 0 {
			continue
		}
		if pk == "rw" {
			perms[gid] = "rw"
		} else if pk == "ro" && perms[gid] != "rw" {
			perms[gid] = "ro"
		}
	}
	return perms, nil
}

func loadCalendarRow(calID int64) (map[string]any, error) {
	rows, err := dbQuery(`
		SELECT c.id, c.group_id, g.name AS group_name, c.name, c.salt_string, c.color,
		       c.ticket_appointments, c.valid_id, c.create_by
		FROM calendar c
		LEFT JOIN groups g ON g.id = c.group_id
		WHERE c.id = ?
	`, calID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0], nil
}

func resolveCalendarAccess(row map[string]any, userID int64, isAdmin bool, groupPerms map[int64]string) (string, calendarRecord) {
	id := asInt64(row["id"])
	groupID := asInt64(row["group_id"])
	createBy := asInt64(row["create_by"])
	salt := asString(row["salt_string"])
	meta, _ := parseCalendarMeta(asString(row["ticket_appointments"]))

	access := "none"
	if isAdmin || (userID > 0 && createBy == userID) {
		access = "rw"
	} else if groupPerms != nil {
		if p, ok := groupPerms[groupID]; ok {
			access = maxAccess(access, p)
		}
		for _, su := range meta.SharedUsers {
			if su.UserID == userID {
				access = maxAccess(access, su.Permission)
			}
		}
		for _, sg := range meta.SharedGroups {
			if _, member := groupPerms[sg.GroupID]; member {
				access = maxAccess(access, sg.Permission)
			}
		}
	}

	su := meta.SharedUsers
	if su == nil {
		su = []shareGrant{}
	}
	sg := meta.SharedGroups
	if sg == nil {
		sg = []groupShareGrant{}
	}
	er := meta.EscalationRules
	if er == nil {
		er = []escalationRule{}
	}

	rec := calendarRecord{
		ID:              id,
		GroupID:         groupID,
		GroupName:       asString(row["group_name"]),
		Name:            asString(row["name"]),
		Color:           asString(row["color"]),
		SaltString:      salt,
		ValidID:         asInt64(row["valid_id"]),
		CreateBy:        createBy,
		Access:          access,
		SharedUsers:     su,
		SharedGroups:    sg,
		EscalationRules: er,
		SubscribePath:   fmt.Sprintf("/api/plugins/calendar/ical/%d/%s", id, salt),
	}
	return access, rec
}

func checkCalendarAccess(calID, userID int64, isAdmin bool) (string, calendarRecord, string, map[string]any, int) {
	row, err := loadCalendarRow(calID)
	if err != nil {
		return "none", calendarRecord{}, "", nil, 500
	}
	if row == nil || asInt64(row["valid_id"]) != 1 {
		return "none", calendarRecord{}, "", nil, 404
	}
	var perms map[int64]string
	if !isAdmin {
		perms, err = loadUserGroupPerms(userID)
		if err != nil {
			return "none", calendarRecord{}, "", nil, 500
		}
	}
	access, rec := resolveCalendarAccess(row, userID, isAdmin, perms)
	if access == "none" {
		return "none", rec, "", nil, 403
	}
	_, rawMap := parseCalendarMeta(asString(row["ticket_appointments"]))
	return access, rec, asString(row["ticket_appointments"]), rawMap, 200
}

// --- Calendar API Handlers ---

func handleAPIOptions(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	groups, err := dbQuery("SELECT id, name FROM groups WHERE valid_id = 1 ORDER BY name")
	if err != nil {
		return errJSON(500, err.Error())
	}
	// Resolve the caller's groups once for a non-admin: queues, users and
	// tickets below are all scoped to them. (Previously the user list was
	// returned unfiltered, leaking every agent's login and names.)
	var perms map[int64]string
	if !isAdmin {
		perms, err = loadUserGroupPerms(userID)
		if err != nil {
			return errJSON(500, err.Error())
		}
	}
	var users []map[string]any
	if isAdmin {
		users, err = dbQuery("SELECT id, login, first_name, last_name FROM users WHERE valid_id = 1 ORDER BY login")
	} else if len(perms) > 0 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(perms)), ",")
		var groupArgs []any
		for gid := range perms {
			groupArgs = append(groupArgs, gid)
		}
		users, err = dbQuery(`SELECT u.id, u.login, u.first_name, u.last_name
			FROM users u JOIN group_user gu ON gu.user_id = u.id
			WHERE u.valid_id = 1 AND gu.group_id IN (`+ph+`)
			GROUP BY u.id, u.login, u.first_name, u.last_name ORDER BY u.login`, groupArgs...)
	} else {
		users = []map[string]any{}
	}
	if err != nil {
		return errJSON(500, err.Error())
	}
	queues, err := dbQuery("SELECT id, name, group_id FROM queue WHERE valid_id = 1 ORDER BY name")
	if err != nil {
		return errJSON(500, err.Error())
	}
	// Filter by visible queues inside SQL, before LIMIT: applying the
	// limit first starved agents whose queues hold no recent tickets.
	var visibleGroupIDs []any
	if !isAdmin {
		var visibleQueues []map[string]any
		for _, q := range queues {
			gid := asInt64(q["group_id"])
			if perms[gid] != "" {
				visibleQueues = append(visibleQueues, q)
				visibleGroupIDs = append(visibleGroupIDs, gid)
			}
		}
		queues = visibleQueues
	}
	ticketQuery := `
		SELECT t.id, t.tn, t.title, t.queue_id
		FROM ticket t
		JOIN ticket_state ts ON ts.id = t.ticket_state_id
		JOIN ticket_state_type tst ON tst.id = ts.type_id
		JOIN queue q ON q.id = t.queue_id
		WHERE tst.name IN ('new', 'open', 'pending reminder', 'pending auto')
	`
	var ticketArgs []any
	if !isAdmin {
		if len(visibleGroupIDs) == 0 {
			return jsonString(map[string]any{
				"groups":  nonNilRows(groups),
				"users":   nonNilRows(users),
				"queues":  nonNilRows(queues),
				"tickets": []map[string]any{},
			})
		}
		ph := strings.TrimSuffix(strings.Repeat("?,", len(visibleGroupIDs)), ",")
		ticketQuery += " AND q.group_id IN (" + ph + ")"
		ticketArgs = visibleGroupIDs
	}
	ticketQuery += " ORDER BY t.id DESC LIMIT 100"
	tickets, err := dbQuery(ticketQuery, ticketArgs...)
	if err != nil {
		return errJSON(500, err.Error())
	}
	return jsonString(map[string]any{
		"groups":  nonNilRows(groups),
		"users":   nonNilRows(users),
		"queues":  nonNilRows(queues),
		"tickets": nonNilRows(tickets),
	})
}

func nonNilRows(r []map[string]any) []map[string]any {
	if r == nil {
		return []map[string]any{}
	}
	return r
}

func handleListCalendars(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	rows, err := dbQuery(`
		SELECT c.id, c.group_id, g.name AS group_name, c.name, c.salt_string, c.color,
		       c.ticket_appointments, c.valid_id, c.create_by
		FROM calendar c
		LEFT JOIN groups g ON g.id = c.group_id
		WHERE c.valid_id = 1
		ORDER BY c.name
	`)
	if err != nil {
		return errJSON(500, err.Error())
	}
	var perms map[int64]string
	if !isAdmin {
		perms, err = loadUserGroupPerms(userID)
		if err != nil {
			return errJSON(500, err.Error())
		}
	}
	out := make([]calendarRecord, 0, len(rows))
	for _, r := range rows {
		access, rec := resolveCalendarAccess(r, userID, isAdmin, perms)
		if access != "none" {
			out = append(out, rec)
		}
	}
	return jsonString(map[string]any{"calendars": out})
}

func defaultGroupID() (int64, error) {
	rows, err := dbQuery("SELECT id FROM groups WHERE name = 'users' AND valid_id = 1 LIMIT 1")
	if err == nil && len(rows) > 0 {
		return asInt64(rows[0]["id"]), nil
	}
	rows, err = dbQuery("SELECT id FROM groups WHERE valid_id = 1 ORDER BY id LIMIT 1")
	if err != nil || len(rows) == 0 {
		return 0, fmt.Errorf("no valid group available")
	}
	return asInt64(rows[0]["id"]), nil
}

func handleCreateCalendar(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	name := strings.TrimSpace(asString(args["name"]))
	if name == "" {
		return errJSON(400, "calendar name is required")
	}
	groupID := asInt64(args["group_id"])
	if groupID <= 0 {
		gid, err := defaultGroupID()
		if err != nil {
			return errJSON(400, "valid group_id is required")
		}
		groupID = gid
	} else if !isAdmin {
		perms, err := loadUserGroupPerms(userID)
		if err != nil {
			return errJSON(500, err.Error())
		}
		if perms[groupID] == "" {
			return errJSON(403, "cannot assign calendar to a group you do not belong to")
		}
	}

	color := validColor(asString(args["color"]))
	salt := generateSaltToken(name + ":" + strconv.FormatInt(userID, 10))
	nowStr := formatWallTime(hostNow())
	meta := calendarMeta{}
	metaJSON := encodeCalendarMeta(nil, meta)

	_, err := dbExec(`
		INSERT INTO calendar (group_id, name, salt_string, color, ticket_appointments, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?, ?)
	`, groupID, name, salt, color, metaJSON, nowStr, userID, nowStr, userID)
	if err != nil {
		return errJSON(400, "could not create calendar: "+err.Error())
	}
	rows, err := dbQuery("SELECT id FROM calendar WHERE salt_string = ? ORDER BY id DESC LIMIT 1", salt)
	if err != nil || len(rows) == 0 {
		return errJSON(500, "created calendar could not be loaded")
	}
	_, rec, _, _, status := checkCalendarAccess(asInt64(rows[0]["id"]), userID, true)
	if status != 200 {
		return errJSON(status, "created calendar inaccessible")
	}
	return jsonString(map[string]any{"calendar": rec})
}

func handleUpdateCalendar(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	calID := asInt64(args["id"])
	access, rec, _, _, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "calendar access denied")
	}
	if access != "rw" {
		return errJSON(403, "write permission required")
	}
	name := strings.TrimSpace(asString(args["name"]))
	if name == "" {
		name = rec.Name
	}
	color := rec.Color
	if c := strings.TrimSpace(asString(args["color"])); c != "" {
		color = validColor(c)
	}
	groupID := rec.GroupID
	if gid := asInt64(args["group_id"]); gid > 0 {
		if !isAdmin {
			perms, err := loadUserGroupPerms(userID)
			if err != nil {
				return errJSON(500, err.Error())
			}
			if perms[gid] == "" {
				return errJSON(403, "cannot assign calendar to a group you do not belong to")
			}
		}
		groupID = gid
	}
	nowStr := formatWallTime(hostNow())
	if _, err := dbExec(`
		UPDATE calendar SET name = ?, color = ?, group_id = ?, change_time = ?, change_by = ? WHERE id = ?
	`, name, color, groupID, nowStr, userID, calID); err != nil {
		return errJSON(400, "update failed: "+err.Error())
	}
	_, updated, _, _, _ := checkCalendarAccess(calID, userID, isAdmin)
	return jsonString(map[string]any{"calendar": updated})
}

func handleDeleteCalendar(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	calID := asInt64(args["id"])
	access, _, _, _, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "calendar access denied")
	}
	if access != "rw" {
		return errJSON(403, "write permission required")
	}
	// Null parent_id on ALL children of this calendar's appointments
	// first (they may live in other calendars); selecting IDs first
	// avoids MySQL error 1093 on self-referencing UPDATEs.
	apptRows, err := dbQuery("SELECT id FROM calendar_appointment WHERE calendar_id = ?", calID)
	if err != nil {
		return errJSON(500, "delete calendar failed: "+err.Error())
	}
	if len(apptRows) > 0 {
		ids := make([]any, 0, len(apptRows))
		for _, r := range apptRows {
			ids = append(ids, asInt64(r["id"]))
		}
		ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		if _, err := dbExec("UPDATE calendar_appointment SET parent_id = NULL WHERE parent_id IN ("+ph+")", ids...); err != nil {
			return errJSON(500, "delete calendar failed: "+err.Error())
		}
	}
	if _, err := dbExec("DELETE FROM calendar_appointment_ticket WHERE calendar_id = ?", calID); err != nil {
		return errJSON(500, "delete calendar failed: "+err.Error())
	}
	if _, err := dbExec("DELETE FROM calendar_appointment WHERE calendar_id = ?", calID); err != nil {
		return errJSON(500, "delete calendar failed: "+err.Error())
	}
	if _, err := dbExec("DELETE FROM calendar WHERE id = ?", calID); err != nil {
		return errJSON(500, "delete calendar failed: "+err.Error())
	}
	return jsonString(map[string]any{"deleted": true, "id": calID})
}

func handleShareCalendar(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	calID := asInt64(args["id"])
	access, rec, _, rawMap, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "calendar access denied")
	}
	if access != "rw" {
		return errJSON(403, "write permission required")
	}

	meta := calendarMeta{
		EscalationRules: rec.EscalationRules,
	}
	if suRaw, ok := args["shared_users"].([]any); ok {
		for _, item := range suRaw {
			if m, ok := item.(map[string]any); ok {
				uid := asInt64(m["user_id"])
				perm := strings.ToLower(strings.TrimSpace(asString(m["permission"])))
				if uid > 0 && (perm == "ro" || perm == "rw") {
					meta.SharedUsers = append(meta.SharedUsers, shareGrant{UserID: uid, Permission: perm})
				}
			}
		}
	}
	if sgRaw, ok := args["shared_groups"].([]any); ok {
		for _, item := range sgRaw {
			if m, ok := item.(map[string]any); ok {
				gid := asInt64(m["group_id"])
				perm := strings.ToLower(strings.TrimSpace(asString(m["permission"])))
				if gid > 0 && (perm == "ro" || perm == "rw") {
					meta.SharedGroups = append(meta.SharedGroups, groupShareGrant{GroupID: gid, Permission: perm})
				}
			}
		}
	}

	encoded := encodeCalendarMeta(rawMap, meta)
	nowStr := formatWallTime(hostNow())
	if _, err := dbExec("UPDATE calendar SET ticket_appointments = ?, change_time = ?, change_by = ? WHERE id = ?", encoded, nowStr, userID, calID); err != nil {
		return errJSON(500, err.Error())
	}
	_, updated, _, _, _ := checkCalendarAccess(calID, userID, isAdmin)
	return jsonString(map[string]any{"calendar": updated})
}

func handleRotateToken(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	calID := asInt64(args["id"])
	access, rec, _, _, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "calendar access denied")
	}
	if access != "rw" {
		return errJSON(403, "write permission required")
	}
	newSalt := generateSaltToken(rec.Name + ":rotate:" + strconv.FormatInt(calID, 10))
	nowStr := formatWallTime(hostNow())
	if _, err := dbExec("UPDATE calendar SET salt_string = ?, change_time = ?, change_by = ? WHERE id = ?", newSalt, nowStr, userID, calID); err != nil {
		return errJSON(500, err.Error())
	}
	_, updated, _, _, _ := checkCalendarAccess(calID, userID, isAdmin)
	return jsonString(map[string]any{"calendar": updated})
}

func validEscalationField(f string) bool {
	switch f {
	case "escalation_time", "escalation_response_time", "escalation_update_time", "escalation_solution_time":
		return true
	default:
		return false
	}
}

func handleSetEscalationRules(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	calID := asInt64(args["id"])
	access, rec, _, rawMap, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "calendar access denied")
	}
	if access != "rw" {
		return errJSON(403, "write permission required")
	}

	var rules []escalationRule
	seenRuleIDs := map[string]bool{}
	if rRaw, ok := args["escalation_rules"].([]any); ok {
		for idx, item := range rRaw {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			field := strings.TrimSpace(asString(m["escalation_field"]))
			if !validEscalationField(field) {
				return errJSON(400, "unsupported escalation_field: "+field)
			}
			id := strings.TrimSpace(asString(m["id"]))
			if id == "" {
				id = fmt.Sprintf("rule-%d-%d", calID, idx+1)
			}
			id = uniqueRuleID(id, seenRuleIDs)
			dur := asInt(m["duration_minutes"])
			if dur <= 0 {
				dur = 30
			}
			notifyBefore := asInt(m["notify_before_minutes"])
			if notifyBefore < 0 {
				notifyBefore = 0
			}
			rules = append(rules, escalationRule{
				ID:                  id,
				EscalationField:     field,
				TitleTemplate:       strings.TrimSpace(asString(m["title_template"])),
				QueueIDs:            asInt64Slice(m["queue_ids"]),
				DurationMinutes:     dur,
				NotifyBeforeMinutes: notifyBefore,
			})
		}
	}

	meta := calendarMeta{
		SharedUsers:     rec.SharedUsers,
		SharedGroups:    rec.SharedGroups,
		EscalationRules: rules,
	}
	encoded := encodeCalendarMeta(rawMap, meta)
	nowStr := formatWallTime(hostNow())
	if _, err := dbExec("UPDATE calendar SET ticket_appointments = ?, change_time = ?, change_by = ? WHERE id = ?", encoded, nowStr, userID, calID); err != nil {
		return errJSON(500, err.Error())
	}
	_, updated, _, _, _ := checkCalendarAccess(calID, userID, isAdmin)
	return jsonString(map[string]any{"calendar": updated})
}

// --- Appointment & Recurrence Logic ---

func appointmentFromRow(r map[string]any, access string) appointmentItem {
	id := asInt64(r["id"])
	var parentID *int64
	if p := asInt64(r["parent_id"]); p > 0 {
		parentID = &p
	}
	startStr := ""
	if st, ok := parseTimestamp(asString(r["start_time"])); ok {
		startStr = formatRFC3339Wall(st)
	} else {
		startStr = asString(r["start_time"])
	}
	endStr := ""
	if et, ok := parseTimestamp(asString(r["end_time"])); ok {
		endStr = formatRFC3339Wall(et)
	} else {
		endStr = asString(r["end_time"])
	}
	notifyStr := ""
	if nt, ok := parseTimestamp(asString(r["notify_time"])); ok {
		notifyStr = formatRFC3339Wall(nt)
	}
	notifyBefore := 0
	tpl := asString(r["notify_template"])
	if strings.HasSuffix(tpl, "m") {
		notifyBefore = asInt(strings.TrimSuffix(tpl, "m"))
	} else if c := asInt(r["notify_custom_unit_count"]); c > 0 {
		notifyBefore = c
	}

	recurUntil := ""
	if ru, ok := parseTimestamp(asString(r["recur_until"])); ok {
		recurUntil = ru.Format("2006-01-02")
	}

	recurInterval := asInt(r["recur_interval"])
	if asBool(r["recurring"]) && recurInterval <= 0 {
		recurInterval = 1
	}

	return appointmentItem{
		ID:                  id,
		ParentID:            parentID,
		ParentAppointmentID: id,
		CalendarID:          asInt64(r["calendar_id"]),
		CalendarName:        asString(r["calendar_name"]),
		CalendarColor:       asString(r["calendar_color"]),
		UniqueID:            asString(r["unique_id"]),
		Title:               asString(r["title"]),
		Description:         asString(r["description"]),
		Location:            asString(r["location"]),
		StartTime:           startStr,
		EndTime:             endStr,
		AllDay:              asBool(r["all_day"]),
		NotifyTime:          notifyStr,
		NotifyBeforeMinutes: notifyBefore,
		NotifySent:          notifySentFromRow(r),
		Recurring:           asBool(r["recurring"]),
		RecurType:           asString(r["recur_type"]),
		RecurInterval:       recurInterval,
		RecurCount:          asInt(r["recur_count"]),
		RecurUntil:          recurUntil,
		RecurExclude:        asString(r["recur_exclude"]),
		TicketID:            asInt64(r["linked_ticket_id"]),
		TicketNumber:        asString(r["ticket_number"]),
		TicketTitle:         asString(r["ticket_title"]),
		RuleID:              asString(r["ticket_appointment_rule_id"]),
		TeamIDs:             asInt64Slice(asString(r["team_id"])),
		ResourceIDs:         asInt64Slice(asString(r["resource_id"])),
		CanEdit:             access == "rw",
	}
}

// notifySentFromRow reads the dedicated notify_sent marker, falling
// back to the legacy notify_custom == "sent" encoding only when the
// column has not been added yet (key absent from the row).
func notifySentFromRow(r map[string]any) bool {
	if v, ok := r["notify_sent"]; ok {
		return asBool(v)
	}
	return strings.EqualFold(strings.TrimSpace(asString(r["notify_custom"])), "sent")
}

func excludedDateSet(csv string) map[string]bool {
	out := map[string]bool{}
	for _, p := range strings.Split(csv, ",") {
		p = strings.TrimSpace(p)
		if len(p) >= 10 {
			out[p[:10]] = true
		}
	}
	return out
}

func addRecurrenceStep(base time.Time, recurType string, interval int, step int) time.Time {
	switch strings.ToLower(strings.TrimSpace(recurType)) {
	case "daily":
		return base.AddDate(0, 0, step*interval)
	case "weekly":
		return base.AddDate(0, 0, step*interval*7)
	case "monthly":
		// Clamp end-of-month cleanly instead of overflowing to the next month.
		targetMonthZero := int(base.Month()) - 1 + step*interval
		year := base.Year() + targetMonthZero/12
		month := time.Month(targetMonthZero%12 + 1)
		day := base.Day()
		lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, base.Location()).Day()
		if day > lastDay {
			day = lastDay
		}
		return time.Date(year, month, day, base.Hour(), base.Minute(), base.Second(), 0, base.Location())
	default:
		return base
	}
}

func expandAppointment(item appointmentItem, winStart, winEnd time.Time) []appointmentItem {
	st, okS := parseTimestamp(item.StartTime)
	et, okE := parseTimestamp(item.EndTime)
	if !okS {
		return nil
	}
	if !okE || et.Before(st) {
		et = st.Add(time.Hour)
	}
	dur := et.Sub(st)

	if !item.Recurring || item.RecurType == "" {
		if !et.After(winStart) && !st.Equal(winStart) {
			return nil
		}
		if !st.Before(winEnd) && !st.Equal(winEnd) {
			return nil
		}
		item.OccurrenceDate = st.Format("2006-01-02")
		return []appointmentItem{item}
	}

	interval := item.RecurInterval
	if interval <= 0 {
		interval = 1
	}
	excluded := excludedDateSet(item.RecurExclude)

	var untilTime time.Time
	hasUntil := false
	if item.RecurUntil != "" {
		if ut, ok := parseTimestamp(item.RecurUntil); ok {
			untilTime = time.Date(ut.Year(), ut.Month(), ut.Day(), 23, 59, 59, 0, st.Location())
			hasUntil = true
		}
	}

	maxCount := item.RecurCount
	const hardCap = 366
	var out []appointmentItem
	for step := 0; step < hardCap; step++ {
		if maxCount > 0 && step >= maxCount {
			break
		}
		occStart := addRecurrenceStep(st, item.RecurType, interval, step)
		if hasUntil && occStart.After(untilTime) {
			break
		}
		if occStart.After(winEnd) {
			break
		}
		occEnd := occStart.Add(dur)
		dateKey := occStart.Format("2006-01-02")
		if occEnd.After(winStart) && !excluded[dateKey] {
			inst := item
			inst.StartTime = formatRFC3339Wall(occStart)
			inst.EndTime = formatRFC3339Wall(occEnd)
			inst.OccurrenceDate = dateKey
			inst.IsOccurrence = step > 0
			inst.ParentAppointmentID = item.ID
			out = append(out, inst)
		}
	}
	return out
}

func baseAppointmentSelect() string {
	ensureNotifySentColumn()
	return `
		SELECT a.id, a.parent_id, a.calendar_id, c.name AS calendar_name, c.color AS calendar_color,
		       a.unique_id, a.title, a.description, a.location, a.start_time, a.end_time, a.all_day,
		       a.notify_time, a.notify_template, a.notify_custom, a.notify_sent, a.notify_custom_unit_count,
		       a.team_id, a.resource_id, a.recurring, a.recur_type, a.recur_count, a.recur_interval,
		       a.recur_until, a.recur_exclude, a.ticket_appointment_rule_id,
		       cat.ticket_id AS linked_ticket_id, t.tn AS ticket_number, t.title AS ticket_title
		FROM calendar_appointment a
		JOIN calendar c ON c.id = a.calendar_id
		LEFT JOIN calendar_appointment_ticket cat ON cat.appointment_id = a.id
		LEFT JOIN ticket t ON t.id = cat.ticket_id
	`
}

func handleListAppointments(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}

	calRows, err := dbQuery(`
		SELECT c.id, c.group_id, g.name AS group_name, c.name, c.salt_string, c.color,
		       c.ticket_appointments, c.valid_id, c.create_by
		FROM calendar c
		LEFT JOIN groups g ON g.id = c.group_id
		WHERE c.valid_id = 1
	`)
	if err != nil {
		return errJSON(500, err.Error())
	}
	var perms map[int64]string
	if !isAdmin {
		perms, err = loadUserGroupPerms(userID)
		if err != nil {
			return errJSON(500, err.Error())
		}
	}

	filterIDs := map[int64]bool{}
	for _, cid := range asInt64Slice(args["calendar_ids"]) {
		filterIDs[cid] = true
	}

	accessByCal := map[int64]string{}
	var allowedIDs []any
	for _, cr := range calRows {
		access, rec := resolveCalendarAccess(cr, userID, isAdmin, perms)
		if access == "none" {
			continue
		}
		if len(filterIDs) > 0 && !filterIDs[rec.ID] {
			continue
		}
		accessByCal[rec.ID] = access
		allowedIDs = append(allowedIDs, rec.ID)
	}
	if len(allowedIDs) == 0 {
		return jsonString(map[string]any{"appointments": []appointmentItem{}})
	}

	now := hostNow()
	winStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, 0, -7)
	winEnd := winStart.AddDate(0, 0, 56)
	if s, ok := parseTimestamp(asString(args["start"])); ok {
		winStart = s
	}
	if e, ok := parseTimestamp(asString(args["end"])); ok && e.After(winStart) {
		winEnd = e
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(allowedIDs)), ",")
	q := baseAppointmentSelect() + " WHERE a.calendar_id IN (" + placeholders + ") ORDER BY a.start_time ASC"
	rows, err := dbQuery(q, allowedIDs...)
	if err != nil {
		return errJSON(500, err.Error())
	}

	items := make([]appointmentItem, 0, len(rows))
	for _, r := range rows {
		calID := asInt64(r["calendar_id"])
		base := appointmentFromRow(r, accessByCal[calID])
		expanded := expandAppointment(base, winStart, winEnd)
		items = append(items, expanded...)
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].StartTime < items[j].StartTime
	})
	return jsonString(map[string]any{"appointments": items})
}

func validateRecurrence(recur bool, rType string, interval int) (bool, string, int, string) {
	if !recur || strings.TrimSpace(rType) == "" {
		return false, "", 0, ""
	}
	rt := ""
	switch strings.ToLower(strings.TrimSpace(rType)) {
	case "daily":
		rt = "Daily"
	case "weekly":
		rt = "Weekly"
	case "monthly":
		rt = "Monthly"
	default:
		return false, "", 0, "recur_type must be Daily, Weekly, or Monthly"
	}
	if interval <= 0 {
		interval = 1
	}
	return true, rt, interval, ""
}

func syncManualTicketLink(calID, apptID, ticketID int64) error {
	if _, err := dbExec("DELETE FROM calendar_appointment_ticket WHERE appointment_id = ?", apptID); err != nil {
		return err
	}
	if ticketID <= 0 {
		return nil
	}
	ruleID := fmt.Sprintf("manual-%d", apptID)
	_, err := dbExec(`
		INSERT INTO calendar_appointment_ticket (calendar_id, ticket_id, rule_id, appointment_id)
		VALUES (?, ?, ?, ?)
	`, calID, ticketID, ruleID, apptID)
	return err
}

func handleCreateAppointment(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	calID := asInt64(args["calendar_id"])
	if calID <= 0 {
		return errJSON(400, "calendar_id is required")
	}
	access, _, _, _, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "calendar not found or inaccessible")
	}
	if access != "rw" {
		return errJSON(403, "write permission required on this calendar")
	}

	title := strings.TrimSpace(asString(args["title"]))
	if title == "" {
		return errJSON(400, "title is required")
	}
	startT, okS := normalizeClientTime(asString(args["start_time"]))
	if !okS {
		return errJSON(400, "valid start_time is required")
	}
	endT, okE := normalizeClientTime(asString(args["end_time"]))
	if !okE || !endT.After(startT) {
		endT = startT.Add(time.Hour)
	}
	allDay := 0
	if asBool(args["all_day"]) {
		allDay = 1
	}

	recur, rType, rInterval, recErr := validateRecurrence(
		asBool(args["recurring"]) || strings.TrimSpace(asString(args["recur_type"])) != "",
		asString(args["recur_type"]),
		asInt(args["recur_interval"]),
	)
	if recErr != "" {
		return errJSON(400, recErr)
	}
	recurFlag := 0
	if recur {
		recurFlag = 1
	}
	rCount := asInt(args["recur_count"])
	var recurCountArg any
	if rCount > 0 {
		recurCountArg = rCount
	}
	var recurUntilArg any
	if ut, ok := normalizeClientTime(asString(args["recur_until"])); ok {
		recurUntilArg = formatWallTime(time.Date(ut.Year(), ut.Month(), ut.Day(), 23, 59, 59, 0, ut.Location()))
	}

	notifyBefore := asInt(args["notify_before_minutes"])
	var notifyTimeArg, notifyTplArg any
	if notifyBefore > 0 {
		notifyTimeArg = formatWallTime(startT.Add(-time.Duration(notifyBefore) * time.Minute))
		notifyTplArg = fmt.Sprintf("%dm", notifyBefore)
	}

	uniqueID := "gf-appt-" + generateSaltToken(title)
	nowStr := formatWallTime(hostNow())
	_, err := dbExec(`
		INSERT INTO calendar_appointment (
			calendar_id, unique_id, title, description, location,
			start_time, end_time, all_day,
			notify_time, notify_template, notify_custom_unit_count,
			team_id, resource_id,
			recurring, recur_type, recur_count, recur_interval, recur_until, recur_exclude,
			create_time, create_by, change_time, change_by
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, calID, uniqueID, title, asString(args["description"]), asString(args["location"]),
		formatWallTime(startT), formatWallTime(endT), allDay,
		notifyTimeArg, notifyTplArg, notifyBefore,
		joinInt64CSV(asInt64Slice(args["team_ids"])), joinInt64CSV(asInt64Slice(args["resource_ids"])),
		recurFlag, nullableStr(rType), recurCountArg, nullableInt(rInterval), recurUntilArg, asString(args["recur_exclude"]),
		nowStr, userID, nowStr, userID)
	if err != nil {
		return errJSON(500, "create appointment failed: "+err.Error())
	}

	rows, err := dbQuery("SELECT id FROM calendar_appointment WHERE unique_id = ? ORDER BY id DESC LIMIT 1", uniqueID)
	if err != nil || len(rows) == 0 {
		return errJSON(500, "failed to resolve created appointment")
	}
	apptID := asInt64(rows[0]["id"])
	if ticketID := asInt64(args["ticket_id"]); ticketID > 0 {
		if err := syncManualTicketLink(calID, apptID, ticketID); err != nil {
			return errJSON(400, "failed to link ticket: "+err.Error())
		}
	}

	loaded, err := dbQuery(baseAppointmentSelect()+" WHERE a.id = ?", apptID)
	if err != nil || len(loaded) == 0 {
		return errJSON(500, "failed to load created appointment")
	}
	return jsonString(map[string]any{"appointment": appointmentFromRow(loaded[0], access)})
}

func nullableStr(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullableInt(n int) any {
	if n <= 0 {
		return nil
	}
	return n
}

func handleGetAppointment(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	apptID := asInt64(args["id"])
	rows, err := dbQuery(baseAppointmentSelect()+" WHERE a.id = ?", apptID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if len(rows) == 0 {
		return errJSON(404, "appointment not found")
	}
	calID := asInt64(rows[0]["calendar_id"])
	access, _, _, _, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "access denied")
	}
	return jsonString(map[string]any{"appointment": appointmentFromRow(rows[0], access)})
}

func handleUpdateAppointment(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	apptID := asInt64(args["id"])
	rows, err := dbQuery(baseAppointmentSelect()+" WHERE a.id = ?", apptID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if len(rows) == 0 {
		return errJSON(404, "appointment not found")
	}
	existing := appointmentFromRow(rows[0], "rw")
	access, _, _, _, status := checkCalendarAccess(existing.CalendarID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "access denied")
	}
	if access != "rw" {
		return errJSON(403, "write permission required")
	}

	title := strings.TrimSpace(asString(args["title"]))
	if title == "" {
		title = existing.Title
	}
	desc := existing.Description
	if _, ok := args["description"]; ok {
		desc = asString(args["description"])
	}
	loc := existing.Location
	if _, ok := args["location"]; ok {
		loc = asString(args["location"])
	}
	startT, _ := normalizeClientTime(existing.StartTime)
	if s, ok := normalizeClientTime(asString(args["start_time"])); ok {
		startT = s
	}
	endT, _ := normalizeClientTime(existing.EndTime)
	if e, ok := normalizeClientTime(asString(args["end_time"])); ok {
		endT = e
	}
	if !endT.After(startT) {
		endT = startT.Add(time.Hour)
	}
	allDay := 0
	if _, ok := args["all_day"]; ok {
		if asBool(args["all_day"]) {
			allDay = 1
		}
	} else if existing.AllDay {
		allDay = 1
	}

	wantRecur := existing.Recurring
	rType := existing.RecurType
	rInterval := existing.RecurInterval
	if _, ok := args["recurring"]; ok {
		wantRecur = asBool(args["recurring"])
	}
	if rt, ok := args["recur_type"]; ok {
		rType = asString(rt)
		if strings.TrimSpace(rType) != "" {
			wantRecur = true
		}
	}
	if ri, ok := args["recur_interval"]; ok {
		rInterval = asInt(ri)
	}
	recur, normType, normInterval, recErr := validateRecurrence(wantRecur, rType, rInterval)
	if recErr != "" {
		return errJSON(400, recErr)
	}
	recurFlag := 0
	if recur {
		recurFlag = 1
	}

	rCount := existing.RecurCount
	if _, ok := args["recur_count"]; ok {
		rCount = asInt(args["recur_count"])
	}
	var recurCountArg any
	if recur && rCount > 0 {
		recurCountArg = rCount
	}
	rUntil := existing.RecurUntil
	if _, ok := args["recur_until"]; ok {
		rUntil = asString(args["recur_until"])
	}
	var recurUntilArg any
	if recur && rUntil != "" {
		if ut, ok := normalizeClientTime(rUntil); ok {
			recurUntilArg = formatWallTime(time.Date(ut.Year(), ut.Month(), ut.Day(), 23, 59, 59, 0, ut.Location()))
		}
	}
	rExclude := existing.RecurExclude
	if _, ok := args["recur_exclude"]; ok {
		rExclude = asString(args["recur_exclude"])
	}

	notifyBefore := existing.NotifyBeforeMinutes
	if _, ok := args["notify_before_minutes"]; ok {
		notifyBefore = asInt(args["notify_before_minutes"])
	}
	var notifyTimeArg, notifyTplArg any
	// Rescheduling or changing the reminder invalidates a previous
	// delivery; clear the dedicated marker, never notify_custom.
	notifySent := notifySentFromRow(rows[0])
	if _, ok := args["notify_before_minutes"]; ok || asString(args["start_time"]) != "" || notifyBefore <= 0 {
		notifySent = false
	}
	if notifyBefore > 0 {
		notifyTimeArg = formatWallTime(startT.Add(-time.Duration(notifyBefore) * time.Minute))
		notifyTplArg = fmt.Sprintf("%dm", notifyBefore)
	}

	ensureNotifySentColumn()
	nowStr := formatWallTime(hostNow())
	_, err = dbExec(`
		UPDATE calendar_appointment
		SET title = ?, description = ?, location = ?,
		    start_time = ?, end_time = ?, all_day = ?,
		    notify_time = ?, notify_template = ?, notify_sent = ?, notify_custom_unit_count = ?,
		    recurring = ?, recur_type = ?, recur_count = ?, recur_interval = ?, recur_until = ?, recur_exclude = ?,
		    change_time = ?, change_by = ?
		WHERE id = ?
	`, title, desc, loc,
		formatWallTime(startT), formatWallTime(endT), allDay,
		notifyTimeArg, notifyTplArg, boolToInt(notifySent), notifyBefore,
		recurFlag, nullableStr(normType), recurCountArg, nullableInt(normInterval), recurUntilArg, rExclude,
		nowStr, userID, apptID)
	if err != nil {
		return errJSON(500, err.Error())
	}

	if _, hasTicket := args["ticket_id"]; hasTicket {
		if err := syncManualTicketLink(existing.CalendarID, apptID, asInt64(args["ticket_id"])); err != nil {
			return errJSON(400, "ticket link update failed: "+err.Error())
		}
	}

	reloaded, err := dbQuery(baseAppointmentSelect()+" WHERE a.id = ?", apptID)
	if err != nil || len(reloaded) == 0 {
		return errJSON(500, "failed to reload appointment")
	}
	return jsonString(map[string]any{"appointment": appointmentFromRow(reloaded[0], access)})
}

func handleDeleteAppointment(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	apptID := asInt64(args["id"])
	rows, err := dbQuery("SELECT id, calendar_id FROM calendar_appointment WHERE id = ?", apptID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if len(rows) == 0 {
		return errJSON(404, "appointment not found")
	}
	calID := asInt64(rows[0]["calendar_id"])
	access, _, _, _, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "access denied")
	}
	if access != "rw" {
		return errJSON(403, "write permission required")
	}
	_, _ = dbExec("DELETE FROM calendar_appointment_ticket WHERE appointment_id = ?", apptID)
	_, _ = dbExec("UPDATE calendar_appointment SET parent_id = NULL WHERE parent_id = ?", apptID)
	if _, err := dbExec("DELETE FROM calendar_appointment WHERE id = ?", apptID); err != nil {
		return errJSON(500, err.Error())
	}
	return jsonString(map[string]any{"deleted": true, "id": apptID})
}

func handleExcludeOccurrence(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	apptID := asInt64(args["id"])
	dateStr := strings.TrimSpace(asString(args["date"]))
	if len(dateStr) < 10 {
		return errJSON(400, "valid YYYY-MM-DD date is required")
	}
	dateKey := dateStr[:10]
	if _, err := time.Parse("2006-01-02", dateKey); err != nil {
		return errJSON(400, "invalid YYYY-MM-DD date")
	}

	rows, err := dbQuery(baseAppointmentSelect()+" WHERE a.id = ?", apptID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if len(rows) == 0 {
		return errJSON(404, "appointment not found")
	}
	calID := asInt64(rows[0]["calendar_id"])
	access, _, _, _, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "access denied")
	}
	if access != "rw" {
		return errJSON(403, "write permission required")
	}

	exSet := excludedDateSet(asString(rows[0]["recur_exclude"]))
	exSet[dateKey] = true
	var dates []string
	for d := range exSet {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	nowStr := formatWallTime(hostNow())
	if _, err := dbExec("UPDATE calendar_appointment SET recur_exclude = ?, change_time = ?, change_by = ? WHERE id = ?", strings.Join(dates, ","), nowStr, userID, apptID); err != nil {
		return errJSON(500, err.Error())
	}
	reloaded, err := dbQuery(baseAppointmentSelect()+" WHERE a.id = ?", apptID)
	if err != nil || len(reloaded) == 0 {
		return errJSON(404, "appointment not found")
	}
	return jsonString(map[string]any{"appointment": appointmentFromRow(reloaded[0], access)})
}

func handleTicketAppointments(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	ticketID := asInt64(args["ticket_id"])
	if ticketID <= 0 {
		return errJSON(400, "valid ticket_id is required")
	}

	// Calendar access alone is not enough: the caller must also be
	// able to see the ticket's queue (mirror handleAPIOptions).
	ticketRows, err := dbQuery("SELECT t.queue_id, q.group_id FROM ticket t JOIN queue q ON q.id = t.queue_id WHERE t.id = ?", ticketID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if len(ticketRows) == 0 {
		return errJSON(404, "ticket not found")
	}
	if !isAdmin {
		perms, err := loadUserGroupPerms(userID)
		if err != nil {
			return errJSON(500, err.Error())
		}
		if perms[asInt64(ticketRows[0]["group_id"])] == "" {
			return errJSON(403, "ticket access denied")
		}
	}

	rows, err := dbQuery(baseAppointmentSelect()+" WHERE cat.ticket_id = ? ORDER BY a.start_time ASC", ticketID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	var perms map[int64]string
	if !isAdmin {
		perms, _ = loadUserGroupPerms(userID)
	}
	out := make([]appointmentItem, 0, len(rows))
	for _, r := range rows {
		calID := asInt64(r["calendar_id"])
		calRow, _ := loadCalendarRow(calID)
		if calRow == nil {
			continue
		}
		access, _ := resolveCalendarAccess(calRow, userID, isAdmin, perms)
		if access == "none" {
			continue
		}
		out = append(out, appointmentFromRow(r, access))
	}
	return jsonString(map[string]any{"ticket_id": ticketID, "appointments": out})
}

// --- Reminders & Escalation Sync ---

func handleRunRemindersAPI(args map[string]any) string {
	if !asBool(args["_is_admin"]) {
		return errJSON(403, "admin access required")
	}
	return runRemindersJob()
}

func runRemindersJob() string {
	ensureNotifySentColumn()
	// notify_time is stored as a server-zone wall time, so comparing
	// against the server wall clock is sound.
	nowStr := formatWallTime(hostNow())
	rows, err := dbQuery(`
		SELECT a.id, a.calendar_id, a.title, a.location, a.start_time, a.end_time,
		       a.create_by, a.resource_id, c.name AS calendar_name,
		       cat.ticket_id, t.tn AS ticket_number, t.user_id AS ticket_owner_id
		FROM calendar_appointment a
		JOIN calendar c ON c.id = a.calendar_id
		LEFT JOIN calendar_appointment_ticket cat ON cat.appointment_id = a.id
		LEFT JOIN ticket t ON t.id = cat.ticket_id
		WHERE c.valid_id = 1
		  AND a.notify_time IS NOT NULL
		  AND a.notify_time <= ?
		  AND (a.notify_sent IS NULL OR a.notify_sent = 0)
	`, nowStr)
	if err != nil {
		return jsonString(map[string]any{"sent": 0, "error": err.Error()})
	}

	sentCount := 0
	for _, r := range rows {
		apptID := asInt64(r["id"])
		recipientIDs := map[int64]bool{}
		if cid := asInt64(r["create_by"]); cid > 0 {
			recipientIDs[cid] = true
		}
		if oid := asInt64(r["ticket_owner_id"]); oid > 0 {
			recipientIDs[oid] = true
		}
		for _, rid := range asInt64Slice(asString(r["resource_id"])) {
			recipientIDs[rid] = true
		}

		emails := lookupUserEmails(recipientIDs)
		title := asString(r["title"])
		calName := asString(r["calendar_name"])
		startStr := asString(r["start_time"])
		if st, ok := parseTimestamp(startStr); ok {
			startStr = formatWallTime(st)
		}
		loc := asString(r["location"])
		tn := asString(r["ticket_number"])

		subject := fmt.Sprintf("Reminder: %s (%s)", title, startStr)
		var body strings.Builder
		body.WriteString(fmt.Sprintf("Appointment: %s\n", title))
		body.WriteString(fmt.Sprintf("Calendar: %s\n", calName))
		body.WriteString(fmt.Sprintf("Starts: %s\n", startStr))
		if loc != "" {
			body.WriteString(fmt.Sprintf("Location: %s\n", loc))
		}
		if tn != "" {
			body.WriteString(fmt.Sprintf("Linked Ticket: #%s\n", tn))
		}

		delivered := 0
		for _, email := range emails {
			if err := sendEmail(email, subject, body.String(), false); err != nil {
				writeLog(levelWarn, fmt.Sprintf("reminder email to %s failed: %v", email, err))
				continue
			}
			delivered++
		}
		// Mark sent only when at least one email actually went out;
		// zero recipients / all failures stay eligible next run.
		if delivered > 0 {
			if _, err := dbExec("UPDATE calendar_appointment SET notify_sent = 1 WHERE id = ?", apptID); err != nil {
				writeLog(levelWarn, fmt.Sprintf("mark reminder sent for appointment %d failed: %v", apptID, err))
			}
			sentCount += delivered
		}
	}
	return jsonString(map[string]any{"processed": len(rows), "sent": sentCount})
}

func lookupUserEmails(idSet map[int64]bool) []string {
	if len(idSet) == 0 {
		return nil
	}
	ids := make([]any, 0, len(idSet))
	for id := range idSet {
		if id > 0 {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	rows, err := dbQuery("SELECT id, login FROM users WHERE valid_id = 1 AND id IN ("+ph+")", ids...)
	if err != nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, r := range rows {
		email := strings.TrimSpace(asString(r["login"]))
		if email != "" && strings.Contains(email, "@") && !seen[email] {
			seen[email] = true
			out = append(out, email)
		}
	}
	return out
}

func handleSyncEscalationsAPI(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	calID := asInt64(args["id"])
	access, rec, _, _, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "calendar access denied")
	}
	if access != "rw" {
		return errJSON(403, "write permission required")
	}
	upserted, removed, err := syncCalendarEscalations(rec, userID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	return jsonString(map[string]any{"calendar_id": calID, "upserted": upserted, "removed": removed})
}

func runEscalationSyncJob() string {
	rows, err := dbQuery(`
		SELECT c.id, c.group_id, g.name AS group_name, c.name, c.salt_string, c.color,
		       c.ticket_appointments, c.valid_id, c.create_by
		FROM calendar c
		LEFT JOIN groups g ON g.id = c.group_id
		WHERE c.valid_id = 1
	`)
	if err != nil {
		return jsonString(map[string]any{"error": err.Error()})
	}
	totalUpserted, totalRemoved := 0, 0
	for _, r := range rows {
		actingUserID := asInt64(r["create_by"])
		if actingUserID <= 0 {
			actingUserID = resolveSystemUserID()
		}
		_, rec := resolveCalendarAccess(r, actingUserID, true, nil)
		if len(rec.EscalationRules) == 0 {
			continue
		}
		u, rem, syncErr := syncCalendarEscalations(rec, actingUserID)
		if syncErr != nil {
			writeLog(levelWarn, fmt.Sprintf("escalation sync for calendar %d failed: %v", rec.ID, syncErr))
			continue
		}
		totalUpserted += u
		totalRemoved += rem
	}
	return jsonString(map[string]any{"upserted": totalUpserted, "removed": totalRemoved})
}

func escalationColumn(field string) (string, string, bool) {
	switch field {
	case "escalation_time":
		return "t.escalation_time", "Escalation", true
	case "escalation_response_time":
		return "t.escalation_response_time", "Response SLA", true
	case "escalation_update_time":
		return "t.escalation_update_time", "Update SLA", true
	case "escalation_solution_time":
		return "t.escalation_solution_time", "Solution SLA", true
	default:
		return "", "", false
	}
}

// resolveSystemUserID returns the lowest valid user id as a fallback
// acting user for unattended jobs, instead of hardcoding user 1.
func resolveSystemUserID() int64 {
	rows, err := dbQuery("SELECT id FROM users WHERE valid_id = 1 ORDER BY id LIMIT 1")
	if err != nil || len(rows) == 0 || asInt64(rows[0]["id"]) <= 0 {
		return 0
	}
	return asInt64(rows[0]["id"])
}

func syncCalendarEscalations(rec calendarRecord, actingUserID int64) (int, int, error) {
	ensureNotifySentColumn()
	if actingUserID <= 0 {
		actingUserID = rec.CreateBy
	}
	if actingUserID <= 0 {
		actingUserID = resolveSystemUserID()
	}
	now := hostNow()
	nowStr := formatWallTime(now)
	upserted, removed := 0, 0

	for _, rule := range rec.EscalationRules {
		_, labelPrefix, ok := escalationColumn(rule.EscalationField)
		if !ok {
			continue
		}
		dur := rule.DurationMinutes
		if dur <= 0 {
			dur = 30
		}

		q := `
			SELECT t.id, t.tn, t.title, t.user_id,
			       t.escalation_time, t.escalation_response_time,
			       t.escalation_update_time, t.escalation_solution_time
			FROM ticket t
			JOIN ticket_state ts ON ts.id = t.ticket_state_id
			JOIN ticket_state_type tst ON tst.id = ts.type_id
			WHERE tst.name IN ('new', 'open', 'pending reminder', 'pending auto')
			  AND (t.escalation_time > 0 OR t.escalation_response_time > 0 OR t.escalation_update_time > 0 OR t.escalation_solution_time > 0)
		`
		var qArgs []any
		if len(rule.QueueIDs) > 0 {
			ph := strings.TrimSuffix(strings.Repeat("?,", len(rule.QueueIDs)), ",")
			q += " AND t.queue_id IN (" + ph + ")"
			for _, qid := range rule.QueueIDs {
				qArgs = append(qArgs, qid)
			}
		}
		tickets, err := dbQuery(q, qArgs...)
		if err != nil {
			return upserted, removed, err
		}

		activeTicketIDs := map[int64]bool{}
		for _, tk := range tickets {
			ticketID := asInt64(tk["id"])
			epoch := asInt64(tk[rule.EscalationField])
			if ticketID <= 0 || epoch <= 0 {
				continue
			}
			activeTicketIDs[ticketID] = true
			startT := time.Unix(epoch, 0).In(now.Location())
			endT := startT.Add(time.Duration(dur) * time.Minute)
			var notifyTimeArg, notifyTplArg any
			if rule.NotifyBeforeMinutes > 0 {
				notifyTimeArg = formatWallTime(startT.Add(-time.Duration(rule.NotifyBeforeMinutes) * time.Minute))
				notifyTplArg = fmt.Sprintf("%dm", rule.NotifyBeforeMinutes)
			}

			tn := asString(tk["tn"])
			tTitle := asString(tk["title"])
			title := rule.TitleTemplate
			if title == "" {
				title = fmt.Sprintf("[%s] #%s: %s", labelPrefix, tn, tTitle)
			} else {
				title = strings.ReplaceAll(title, "{tn}", tn)
				title = strings.ReplaceAll(title, "{title}", tTitle)
			}
			title = truncateRune(title, 255)

			existing, err := dbQuery(`
				SELECT appointment_id FROM calendar_appointment_ticket
				WHERE calendar_id = ? AND ticket_id = ? AND rule_id = ?
				LIMIT 1
			`, rec.ID, ticketID, rule.ID)
			if err != nil {
				return upserted, removed, err
			}

			ownerID := asInt64(tk["user_id"])
			resourceCSV := ""
			if ownerID > 0 {
				resourceCSV = strconv.FormatInt(ownerID, 10)
			}
			if len(existing) > 0 {
				apptID := asInt64(existing[0]["appointment_id"])
				// Refresh resource_id with the current ticket owner so
				// reminders do not go to a stale owner.
				_, err = dbExec(`
					UPDATE calendar_appointment
					SET title = ?, start_time = ?, end_time = ?,
					    notify_time = ?, notify_template = ?, notify_custom_unit_count = ?,
					    resource_id = ?, notify_sent = 0,
					    change_time = ?, change_by = ?
					WHERE id = ?
				`, title, formatWallTime(startT), formatWallTime(endT),
					notifyTimeArg, notifyTplArg, rule.NotifyBeforeMinutes,
					resourceCSV, nowStr, actingUserID, apptID)
				if err != nil {
					return upserted, removed, err
				}
				upserted++
				continue
			}

			uniqueID := fmt.Sprintf("gf-esc-%d-%d-%s", rec.ID, ticketID, rule.ID)
			_, err = dbExec(`
				INSERT INTO calendar_appointment (
					calendar_id, unique_id, title, description, location,
					start_time, end_time, all_day,
					notify_time, notify_template, notify_custom_unit_count,
					resource_id, recurring, ticket_appointment_rule_id,
					create_time, create_by, change_time, change_by
				) VALUES (?, ?, ?, ?, '', ?, ?, 0, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?)
			`, rec.ID, uniqueID, title, fmt.Sprintf("Auto-synced from ticket #%s (%s)", tn, rule.EscalationField),
				formatWallTime(startT), formatWallTime(endT),
				notifyTimeArg, notifyTplArg, rule.NotifyBeforeMinutes,
				resourceCSV, rule.ID, nowStr, actingUserID, nowStr, actingUserID)
			if err != nil {
				return upserted, removed, err
			}
			aRows, err := dbQuery("SELECT id FROM calendar_appointment WHERE unique_id = ? ORDER BY id DESC LIMIT 1", uniqueID)
			if err != nil || len(aRows) == 0 {
				return upserted, removed, fmt.Errorf("failed to resolve created escalation appointment")
			}
			apptID := asInt64(aRows[0]["id"])
			_, err = dbExec(`
				INSERT INTO calendar_appointment_ticket (calendar_id, ticket_id, rule_id, appointment_id)
				VALUES (?, ?, ?, ?)
			`, rec.ID, ticketID, rule.ID, apptID)
			if err != nil {
				return upserted, removed, err
			}
			upserted++
		}

		existingLinks, err := dbQuery(`
			SELECT ticket_id, appointment_id FROM calendar_appointment_ticket
			WHERE calendar_id = ? AND rule_id = ?
		`, rec.ID, rule.ID)
		if err != nil {
			return upserted, removed, err
		}
		for _, link := range existingLinks {
			tid := asInt64(link["ticket_id"])
			aid := asInt64(link["appointment_id"])
			if !activeTicketIDs[tid] {
				_, _ = dbExec("DELETE FROM calendar_appointment_ticket WHERE appointment_id = ?", aid)
				_, _ = dbExec("UPDATE calendar_appointment SET parent_id = NULL WHERE parent_id = ?", aid)
				_, _ = dbExec("DELETE FROM calendar_appointment WHERE id = ?", aid)
				removed++
			}
		}
	}
	return upserted, removed, nil
}

// --- RFC 5545 iCal Export & Subscription ---

func writeICSLine(b *strings.Builder, line string) {
	// Fold at 75 octets per RFC 5545 §3.1, on rune boundaries.
	b.WriteString(foldICSLine(line))
	b.WriteString("\r\n")
}

func buildICSFeed(calName string, items []appointmentItem) string {
	var b strings.Builder
	writeICSLine(&b, "BEGIN:VCALENDAR")
	writeICSLine(&b, "VERSION:2.0")
	writeICSLine(&b, "PRODID:-//GoatFlow//Calendar Plugin "+pluginVersion+"//EN")
	writeICSLine(&b, "CALSCALE:GREGORIAN")
	writeICSLine(&b, "METHOD:PUBLISH")
	if calName != "" {
		writeICSLine(&b, "X-WR-CALNAME:"+icsEscape(calName))
	}

	dtStamp := hostNow().UTC().Format("20060102T150405Z")
	for _, it := range items {
		st, okS := parseTimestamp(it.StartTime)
		if !okS {
			continue
		}
		et, okE := parseTimestamp(it.EndTime)
		if !okE || !et.After(st) {
			et = st.Add(time.Hour)
		}

		writeICSLine(&b, "BEGIN:VEVENT")
		writeICSLine(&b, "UID:"+icsEscape(it.UniqueID)+"@goatflow")
		writeICSLine(&b, "DTSTAMP:"+dtStamp)
		if it.AllDay {
			writeICSLine(&b, "DTSTART;VALUE=DATE:"+st.Format("20060102"))
			endDay := et
			if endDay.Format("20060102") == st.Format("20060102") {
				endDay = st.AddDate(0, 0, 1)
			}
			writeICSLine(&b, "DTEND;VALUE=DATE:"+endDay.Format("20060102"))
		} else {
			writeICSLine(&b, "DTSTART:"+st.UTC().Format("20060102T150405Z"))
			writeICSLine(&b, "DTEND:"+et.UTC().Format("20060102T150405Z"))
		}
		writeICSLine(&b, "SUMMARY:"+icsEscape(it.Title))
		if it.Description != "" {
			writeICSLine(&b, "DESCRIPTION:"+icsEscape(it.Description))
		}
		if it.Location != "" {
			writeICSLine(&b, "LOCATION:"+icsEscape(it.Location))
		}
		if it.TicketID > 0 {
			writeICSLine(&b, "X-GOATFLOW-TICKET-ID:"+strconv.FormatInt(it.TicketID, 10))
		}
		if it.TicketNumber != "" {
			writeICSLine(&b, "X-GOATFLOW-TICKET-NUMBER:"+icsEscape(it.TicketNumber))
		}
		if it.Recurring && it.RecurType != "" {
			rrule := "FREQ=" + strings.ToUpper(it.RecurType)
			if it.RecurInterval > 1 {
				rrule += ";INTERVAL=" + strconv.Itoa(it.RecurInterval)
			}
			if it.RecurCount > 0 {
				rrule += ";COUNT=" + strconv.Itoa(it.RecurCount)
			} else if it.RecurUntil != "" {
				if ut, ok := parseTimestamp(it.RecurUntil); ok {
					rrule += ";UNTIL=" + time.Date(ut.Year(), ut.Month(), ut.Day(), 23, 59, 59, 0, st.Location()).UTC().Format("20060102T150405Z")
				}
			}
			writeICSLine(&b, "RRULE:"+rrule)
		}
		if it.RecurExclude != "" {
			var exDates []string
			for d := range excludedDateSet(it.RecurExclude) {
				if dt, err := time.Parse("2006-01-02", d); err == nil {
					if it.AllDay {
						exDates = append(exDates, dt.Format("20060102"))
					} else {
						combined := time.Date(dt.Year(), dt.Month(), dt.Day(), st.Hour(), st.Minute(), st.Second(), 0, st.Location()).UTC()
						exDates = append(exDates, combined.Format("20060102T150405Z"))
					}
				}
			}
			sort.Strings(exDates)
			if len(exDates) > 0 {
				if it.AllDay {
					writeICSLine(&b, "EXDATE;VALUE=DATE:"+strings.Join(exDates, ","))
				} else {
					writeICSLine(&b, "EXDATE:"+strings.Join(exDates, ","))
				}
			}
		}
		if it.NotifyBeforeMinutes > 0 {
			writeICSLine(&b, "BEGIN:VALARM")
			writeICSLine(&b, "ACTION:DISPLAY")
			writeICSLine(&b, "DESCRIPTION:Reminder: "+icsEscape(it.Title))
			writeICSLine(&b, fmt.Sprintf("TRIGGER:-PT%dM", it.NotifyBeforeMinutes))
			writeICSLine(&b, "END:VALARM")
		}
		writeICSLine(&b, "END:VEVENT")
	}
	writeICSLine(&b, "END:VCALENDAR")
	return b.String()
}

func icsBinaryResponse(filename string, icsData string, asAttachment bool) string {
	resp := map[string]any{
		"_binary":      true,
		"content_type": "text/calendar; charset=utf-8",
		"data":         base64.StdEncoding.EncodeToString([]byte(icsData)),
	}
	if asAttachment && filename != "" {
		resp["content_disposition"] = fmt.Sprintf(`attachment; filename="%s"`, strings.ReplaceAll(filename, `"`, ""))
	}
	return jsonString(resp)
}

func handleExportCalendarICS(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	calID := asInt64(args["id"])
	access, rec, _, _, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "calendar access denied")
	}
	rows, err := dbQuery(baseAppointmentSelect()+" WHERE a.calendar_id = ? ORDER BY a.start_time ASC", calID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	items := make([]appointmentItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, appointmentFromRow(r, access))
	}
	return icsBinaryResponse(fmt.Sprintf("calendar-%d.ics", calID), buildICSFeed(rec.Name, items), true)
}

func handleExportAppointmentICS(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	apptID := asInt64(args["id"])
	rows, err := dbQuery(baseAppointmentSelect()+" WHERE a.id = ?", apptID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if len(rows) == 0 {
		return errJSON(404, "appointment not found")
	}
	calID := asInt64(rows[0]["calendar_id"])
	access, _, _, _, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "access denied")
	}
	it := appointmentFromRow(rows[0], access)
	return icsBinaryResponse(fmt.Sprintf("appointment-%d.ics", apptID), buildICSFeed(it.CalendarName, []appointmentItem{it}), true)
}

func handleICalSubscription(args map[string]any) string {
	calID := asInt64(args["id"])
	token := strings.TrimSpace(asString(args["token"]))
	if calID <= 0 || token == "" {
		return errJSON(404, "calendar not found")
	}
	row, err := loadCalendarRow(calID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if row == nil || asInt64(row["valid_id"]) != 1 || !constTimeEqual(asString(row["salt_string"]), token) {
		return errJSON(404, "calendar not found")
	}
	rows, err := dbQuery(baseAppointmentSelect()+" WHERE a.calendar_id = ? ORDER BY a.start_time ASC", calID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	items := make([]appointmentItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, appointmentFromRow(r, "ro"))
	}
	return icsBinaryResponse("", buildICSFeed(asString(row["name"]), items), false)
}

// --- Widget & Agent Calendar Page UI ---

func handleWidgetUpcoming(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return jsonString(map[string]any{"html": `<p class="text-sm" style="color: var(--gk-text-muted);">Sign in as an agent to view appointments.</p>`})
	}
	now := hostNow()
	end := now.AddDate(0, 0, 14)
	raw := handleListAppointments(map[string]any{
		"_user_id":   userID,
		"_is_admin":  isAdmin,
		"_user_role": role,
		"start":      formatWallTime(now),
		"end":        formatWallTime(end),
	})
	var parsed struct {
		Appointments []appointmentItem `json:"appointments"`
	}
	_ = json.Unmarshal([]byte(raw), &parsed)
	if len(parsed.Appointments) == 0 {
		return jsonString(map[string]any{
			"html": `<div class="space-y-3"><p class="text-sm" style="color: var(--gk-text-muted);">No upcoming appointments in the next 14 days.</p><a href="/calendar" class="gk-link-neon text-sm">Open Calendar &rarr;</a></div>`,
		})
	}
	var b strings.Builder
	b.WriteString(`<div class="space-y-2">`)
	limit := len(parsed.Appointments)
	if limit > 5 {
		limit = 5
	}
	for i := 0; i < limit; i++ {
		ap := parsed.Appointments[i]
		b.WriteString(`<div class="flex items-center justify-between p-2 rounded" style="background: var(--gk-bg-surface); border-left: 3px solid ` + html.EscapeString(validColor(ap.CalendarColor)) + `;">`)
		b.WriteString(`<div class="min-w-0 pr-2"><div class="text-sm font-medium truncate" style="color: var(--gk-text-primary);">` + html.EscapeString(ap.Title) + `</div>`)
		b.WriteString(`<div class="text-xs" style="color: var(--gk-text-muted);">` + html.EscapeString(strings.ReplaceAll(ap.StartTime, "T", " ")) + `</div></div>`)
		if ap.TicketID > 0 {
			b.WriteString(fmt.Sprintf(`<a href="/ticket/%d" class="gk-badge gk-badge-accent text-xs">#%s</a>`, ap.TicketID, html.EscapeString(ap.TicketNumber)))
		}
		b.WriteString(`</div>`)
	}
	b.WriteString(`<div class="pt-2 text-right"><a href="/calendar" class="gk-link-neon text-xs">Open Full Calendar &rarr;</a></div></div>`)
	return jsonString(map[string]any{"html": b.String()})
}

func handlePageCalendar(args map[string]any) string {
	return jsonString(map[string]any{
		"title":       "Calendar",
		"active_page": "calendar",
		"html":        calendarPageHTML,
	})
}

const calendarPageHTML = `
<div id="gkCalendarApp" class="container mx-auto px-4 py-6 min-h-screen">
  <header class="mb-6 flex flex-wrap items-center justify-between gap-4">
    <div>
      <h1 class="text-3xl font-bold gk-heading"><span class="gk-text-gradient">Calendar &amp; Appointments</span></h1>
      <p class="mt-1 text-sm" style="color: var(--gk-text-muted);">Schedule ticket appointments, recurring events, reminders, team calendars, escalation sync, and iCal feeds.</p>
    </div>
    <div class="flex flex-wrap items-center gap-2">
      <button type="button" id="btnNewCalendar" class="gk-btn-secondary">+ New Calendar</button>
      <button type="button" id="btnNewAppt" class="gk-btn-neon">+ New Appointment</button>
    </div>
  </header>

  <div class="grid grid-cols-1 lg:grid-cols-12 gap-6">
    <!-- Sidebar: Calendars & Actions -->
    <aside class="lg:col-span-3 space-y-4">
      <div class="gk-card-glow rounded-lg p-4">
        <div class="flex items-center justify-between mb-3">
          <h2 class="text-sm font-semibold uppercase tracking-wider" style="color: var(--gk-text-secondary);">Calendars</h2>
          <button type="button" id="btnRefreshCal" class="text-xs gk-link-neon">Refresh</button>
        </div>
        <div id="calendarList" class="space-y-2 text-sm">
          <p style="color: var(--gk-text-muted);">Loading calendars...</p>
        </div>
      </div>

      <div id="selectedCalCard" class="hidden gk-card-glow rounded-lg p-4 space-y-3 text-sm">
        <h3 id="selCalTitle" class="font-semibold" style="color: var(--gk-text-primary);"></h3>
        <div class="flex flex-wrap gap-2">
          <a id="selCalExport" href="#" class="gk-btn-secondary text-xs py-1 px-2">Export .ics</a>
          <button type="button" id="selCalShare" class="gk-btn-secondary text-xs py-1 px-2">Share &amp; Rules</button>
          <button type="button" id="selCalSync" class="gk-btn-secondary text-xs py-1 px-2">Sync Escalations</button>
        </div>
        <div>
          <label class="block text-xs mb-1" style="color: var(--gk-text-muted);">iCal Subscription URL</label>
          <div class="flex gap-1">
            <input id="selCalSubURL" type="text" readonly class="gk-input-neon w-full text-xs py-1 px-2" />
            <button type="button" id="selCalCopySub" class="gk-btn-secondary text-xs py-1 px-2">Copy</button>
          </div>
          <button type="button" id="selCalRotate" class="mt-1 text-xs underline" style="color: var(--gk-warning);">Rotate subscription token</button>
        </div>
      </div>
    </aside>

    <!-- Main Calendar Area -->
    <section class="lg:col-span-9">
      <div class="gk-card-glow rounded-lg overflow-hidden">
        <!-- Toolbar -->
        <div class="p-4 border-b flex flex-wrap items-center justify-between gap-3" style="border-color: var(--gk-border-default);">
          <div class="flex items-center gap-2">
            <button type="button" id="btnPrev" class="gk-btn-secondary text-xs py-1.5 px-3">&larr;</button>
            <button type="button" id="btnToday" class="gk-btn-secondary text-xs py-1.5 px-3">Today</button>
            <button type="button" id="btnNext" class="gk-btn-secondary text-xs py-1.5 px-3">&rarr;</button>
            <h2 id="rangeTitle" class="ml-2 text-lg font-semibold" style="color: var(--gk-text-primary);"></h2>
          </div>
          <div class="inline-flex rounded-md overflow-hidden border" style="border-color: var(--gk-border-default);" role="group" aria-label="Calendar view">
            <button type="button" data-view="day" class="cal-view-btn px-3 py-1.5 text-xs font-medium">Day</button>
            <button type="button" data-view="week" class="cal-view-btn px-3 py-1.5 text-xs font-medium">Week</button>
            <button type="button" data-view="month" class="cal-view-btn px-3 py-1.5 text-xs font-medium">Month</button>
          </div>
        </div>

        <!-- Grid container -->
        <div id="calendarGrid" class="p-4 overflow-x-auto"></div>
      </div>
    </section>
  </div>
</div>

<!-- Calendar Create / Edit Modal -->
<div id="calendarModal" class="hidden fixed inset-0 z-50 flex items-center justify-center p-4" style="background: rgba(0,0,0,0.65);">
  <div class="gk-card-glow rounded-lg w-full max-w-lg p-6 space-y-4">
    <div class="flex items-center justify-between">
      <h3 id="calModalHeading" class="text-lg font-semibold" style="color: var(--gk-text-primary);">New Calendar</h3>
      <button type="button" onclick="closeCalModal()" class="text-sm" style="color: var(--gk-text-muted);">&times;</button>
    </div>
    <form id="calendarForm" class="space-y-4">
      <input type="hidden" id="calId" />
      <div>
        <label for="calName" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Calendar Name</label>
        <input id="calName" type="text" required class="gk-input-neon w-full" placeholder="Support On-Call" />
      </div>
      <div class="grid grid-cols-2 gap-4">
        <div>
          <label for="calGroup" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Owning Team / Group</label>
          <select id="calGroup" class="gk-select-neon w-full"></select>
        </div>
        <div>
          <label for="calColor" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Color</label>
          <input id="calColor" type="color" value="#3b82f6" class="h-10 w-full rounded cursor-pointer" style="background: var(--gk-bg-surface); border: 1px solid var(--gk-border-default);" />
        </div>
      </div>
      <div id="calShareFields" class="hidden space-y-3 pt-2 border-t" style="border-color: var(--gk-border-default);">
        <div>
          <label class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Share with Agent (User ID : ro|rw, comma separated e.g. 2:rw,3:ro)</label>
          <input id="calShareUsers" type="text" class="gk-input-neon w-full text-xs" placeholder="2:rw, 3:ro" />
        </div>
        <div>
          <label class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Share with Group (Group ID : ro|rw, comma separated e.g. 1:ro)</label>
          <input id="calShareGroups" type="text" class="gk-input-neon w-full text-xs" placeholder="1:ro" />
        </div>
        <div>
          <label class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Ticket Escalation Sync Rule Field</label>
          <select id="calEscField" class="gk-select-neon w-full text-xs">
            <option value="">Disabled</option>
            <option value="escalation_time">Any Escalation Time</option>
            <option value="escalation_response_time">First Response Escalation</option>
            <option value="escalation_update_time">Update Escalation</option>
            <option value="escalation_solution_time">Solution Escalation</option>
          </select>
        </div>
      </div>
      <div id="calErr" class="hidden text-xs p-2 rounded" style="color: var(--gk-error); background: rgba(239,68,68,0.1);"></div>
      <div class="flex justify-end gap-2 pt-2">
        <button type="button" onclick="closeCalModal()" class="gk-btn-secondary">Cancel</button>
        <button type="submit" class="gk-btn-neon">Save Calendar</button>
      </div>
    </form>
  </div>
</div>

<!-- Appointment Create / Edit Modal -->
<div id="apptModal" class="hidden fixed inset-0 z-50 flex items-center justify-center p-4" style="background: rgba(0,0,0,0.65);">
  <div class="gk-card-glow rounded-lg w-full max-w-xl p-6 space-y-4 max-h-[90vh] overflow-y-auto">
    <div class="flex items-center justify-between">
      <h3 id="apptModalHeading" class="text-lg font-semibold" style="color: var(--gk-text-primary);">New Appointment</h3>
      <button type="button" onclick="closeApptModal()" class="text-sm" style="color: var(--gk-text-muted);">&times;</button>
    </div>
    <form id="apptForm" class="space-y-4">
      <input type="hidden" id="apptId" />
      <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div>
          <label for="apptCalendar" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Calendar</label>
          <select id="apptCalendar" required class="gk-select-neon w-full"></select>
        </div>
        <div>
          <label for="apptTitle" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Title</label>
          <input id="apptTitle" type="text" required class="gk-input-neon w-full" placeholder="Customer review call" />
        </div>
      </div>
      <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div>
          <label for="apptStart" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Start</label>
          <input id="apptStart" type="datetime-local" required class="gk-input-neon w-full" />
        </div>
        <div>
          <label for="apptEnd" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">End</label>
          <input id="apptEnd" type="datetime-local" required class="gk-input-neon w-full" />
        </div>
      </div>
      <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div>
          <label for="apptTicket" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Linked Ticket (optional)</label>
          <select id="apptTicket" class="gk-select-neon w-full"><option value="">None</option></select>
        </div>
        <div>
          <label for="apptNotify" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Reminder</label>
          <select id="apptNotify" class="gk-select-neon w-full">
            <option value="0">None</option>
            <option value="15">15 minutes before</option>
            <option value="30">30 minutes before</option>
            <option value="60">1 hour before</option>
            <option value="1440">1 day before</option>
          </select>
        </div>
      </div>
      <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div>
          <label for="apptLocation" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Location</label>
          <input id="apptLocation" type="text" class="gk-input-neon w-full" placeholder="Bridge / Meeting Room" />
        </div>
        <div class="flex items-center pt-5">
          <input id="apptAllDay" type="checkbox" class="h-4 w-4 rounded" style="accent-color: var(--gk-primary);" />
          <label for="apptAllDay" class="ml-2 text-xs font-medium" style="color: var(--gk-text-secondary);">All day</label>
        </div>
      </div>
      <div class="grid grid-cols-3 gap-3 pt-2 border-t" style="border-color: var(--gk-border-default);">
        <div>
          <label for="apptRecur" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Recurrence</label>
          <select id="apptRecur" class="gk-select-neon w-full text-xs">
            <option value="">Does not repeat</option>
            <option value="Daily">Daily</option>
            <option value="Weekly">Weekly</option>
            <option value="Monthly">Monthly</option>
          </select>
        </div>
        <div>
          <label for="apptRecurInterval" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Every N</label>
          <input id="apptRecurInterval" type="number" min="1" value="1" class="gk-input-neon w-full text-xs" />
        </div>
        <div>
          <label for="apptRecurCount" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Occurrences</label>
          <input id="apptRecurCount" type="number" min="0" value="0" class="gk-input-neon w-full text-xs" placeholder="0 = open" />
        </div>
      </div>
      <div>
        <label for="apptDesc" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Description</label>
        <textarea id="apptDesc" rows="2" class="gk-input-neon w-full"></textarea>
      </div>
      <div id="apptErr" class="hidden text-xs p-2 rounded" style="color: var(--gk-error); background: rgba(239,68,68,0.1);"></div>
      <div class="flex flex-wrap justify-between items-center gap-2 pt-2">
        <div class="flex gap-2">
          <button type="button" id="btnDeleteAppt" class="hidden gk-btn-secondary text-xs" style="color: var(--gk-error);">Delete</button>
          <a id="btnExportAppt" href="#" class="hidden gk-btn-secondary text-xs">Download .ics</a>
        </div>
        <div class="flex gap-2 ml-auto">
          <button type="button" onclick="closeApptModal()" class="gk-btn-secondary">Cancel</button>
          <button type="submit" class="gk-btn-neon">Save Appointment</button>
        </div>
      </div>
    </form>
  </div>
</div>

<script>
(function() {
  const state = {
    view: 'month',
    cursor: new Date(),
    calendars: [],
    selectedCalIDs: new Set(),
    activeCalID: 0,
    appointments: [],
    options: { groups: [], users: [], queues: [], tickets: [] }
  };

  function pad(n) { return String(n).padStart(2, '0'); }
  function ymd(d) { return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()); }
  function toLocalInput(iso) {
    if (!iso) return '';
    return iso.replace(' ', 'T').slice(0, 16);
  }
  async function api(url, opts) {
    const res = await fetch(url, Object.assign({ headers: { 'Content-Type': 'application/json' }, credentials: 'same-origin' }, opts || {}));
    const data = await res.json().catch(() => ({}));
    if (!res.ok || data.error) throw new Error(data.error || res.statusText);
    return data;
  }

  function viewRange() {
    const d = new Date(state.cursor.getFullYear(), state.cursor.getMonth(), state.cursor.getDate());
    if (state.view === 'day') {
      const start = new Date(d);
      const end = new Date(d); end.setDate(end.getDate() + 1);
      return { start, end, label: d.toLocaleDateString(undefined, { weekday: 'long', year: 'numeric', month: 'long', day: 'numeric' }) };
    }
    if (state.view === 'week') {
      const day = d.getDay();
      const diff = (day === 0 ? -6 : 1 - day);
      const start = new Date(d); start.setDate(d.getDate() + diff);
      const end = new Date(start); end.setDate(start.getDate() + 7);
      const endDisp = new Date(end); endDisp.setDate(end.getDate() - 1);
      return { start, end, label: ymd(start) + ' \u2013 ' + ymd(endDisp) };
    }
    const first = new Date(d.getFullYear(), d.getMonth(), 1);
    const offset = first.getDay() === 0 ? 6 : first.getDay() - 1;
    const start = new Date(first); start.setDate(first.getDate() - offset);
    const end = new Date(start); end.setDate(start.getDate() + 42);
    return { start, end, label: d.toLocaleDateString(undefined, { year: 'numeric', month: 'long' }) };
  }

  function renderViewButtons() {
    document.querySelectorAll('.cal-view-btn').forEach(btn => {
      const active = btn.dataset.view === state.view;
      btn.style.background = active ? 'var(--gk-primary)' : 'var(--gk-bg-surface)';
      btn.style.color = active ? '#ffffff' : 'var(--gk-text-secondary)';
    });
  }

  function renderCalendarSidebar() {
    const list = document.getElementById('calendarList');
    if (!state.calendars.length) {
      list.innerHTML = '<p class="text-xs" style="color: var(--gk-text-muted);">No calendars yet. Create one to start scheduling.</p>';
      document.getElementById('selectedCalCard').classList.add('hidden');
      return;
    }
    list.innerHTML = '';
    state.calendars.forEach(cal => {
      const row = document.createElement('div');
      row.className = 'flex items-center justify-between gap-2 p-2 rounded cursor-pointer';
      row.style.background = state.activeCalID === cal.id ? 'var(--gk-bg-surface)' : 'transparent';

      const left = document.createElement('label');
      left.className = 'flex items-center gap-2 cursor-pointer flex-1 min-w-0';
      const cb = document.createElement('input');
      cb.type = 'checkbox';
      cb.checked = state.selectedCalIDs.has(cal.id);
      cb.style.accentColor = cal.color || '#3b82f6';
      cb.addEventListener('change', () => {
        if (cb.checked) state.selectedCalIDs.add(cal.id); else state.selectedCalIDs.delete(cal.id);
        loadAppointments();
      });
      const dot = document.createElement('span');
      dot.className = 'w-2.5 h-2.5 rounded-full flex-shrink-0';
      dot.style.background = cal.color || '#3b82f6';
      const name = document.createElement('span');
      name.className = 'truncate font-medium';
      name.style.color = 'var(--gk-text-primary)';
      name.textContent = cal.name;
      left.append(cb, dot, name);

      const badge = document.createElement('span');
      badge.className = 'text-[10px] px-1.5 py-0.5 rounded';
      badge.style.background = 'var(--gk-bg-tertiary)';
      badge.style.color = 'var(--gk-text-muted)';
      badge.textContent = cal.access.toUpperCase();

      row.append(left, badge);
      row.addEventListener('click', (e) => {
        if (e.target === cb) return;
        selectCalendar(cal);
      });
      list.appendChild(row);
    });
    const active = state.calendars.find(c => c.id === state.activeCalID) || state.calendars[0];
    if (active) selectCalendar(active);
  }

  function selectCalendar(cal) {
    state.activeCalID = cal.id;
    const card = document.getElementById('selectedCalCard');
    card.classList.remove('hidden');
    document.getElementById('selCalTitle').textContent = cal.name + ' (' + cal.access.toUpperCase() + ')';
    document.getElementById('selCalExport').href = '/api/plugins/calendar/calendars/' + cal.id + '/export.ics';
    document.getElementById('selCalSubURL').value = window.location.origin + cal.subscribe_path;
    document.getElementById('selCalShare').disabled = cal.access !== 'rw';
    document.getElementById('selCalSync').disabled = cal.access !== 'rw';
    document.getElementById('selCalRotate').style.display = cal.access === 'rw' ? 'inline-block' : 'none';
  }

  function apptPill(ap) {
    const el = document.createElement('button');
    el.type = 'button';
    el.className = 'w-full text-left text-xs px-2 py-1 rounded truncate block transition-opacity hover:opacity-85';
    el.style.background = 'var(--gk-bg-surface)';
    el.style.borderLeft = '3px solid ' + (ap.calendar_color || '#3b82f6');
    el.style.color = 'var(--gk-text-primary)';
    const prefix = ap.all_day ? 'All day' : (ap.start_time || '').slice(11, 16);
    const ticketTag = ap.ticket_number ? ' [#' + ap.ticket_number + ']' : '';
    const recurTag = ap.recurring ? ' \u21bb' : '';
    el.textContent = prefix + ' ' + ap.title + ticketTag + recurTag;
    el.addEventListener('click', (e) => { e.stopPropagation(); openEditAppt(ap); });
    return el;
  }

  function renderGrid() {
    renderViewButtons();
    const { start, end, label } = viewRange();
    document.getElementById('rangeTitle').textContent = label;
    const grid = document.getElementById('calendarGrid');
    grid.innerHTML = '';

    if (state.view === 'month') {
      const header = document.createElement('div');
      header.className = 'grid grid-cols-7 gap-px mb-1 text-center text-xs font-medium';
      header.style.color = 'var(--gk-text-muted)';
      ['Mon','Tue','Wed','Thu','Fri','Sat','Sun'].forEach(dn => {
        const c = document.createElement('div'); c.className = 'py-1'; c.textContent = dn; header.appendChild(c);
      });
      grid.appendChild(header);

      const cells = document.createElement('div');
      cells.className = 'grid grid-cols-7 gap-1';
      for (let i = 0; i < 42; i++) {
        const d = new Date(start); d.setDate(start.getDate() + i);
        const key = ymd(d);
        const cell = document.createElement('div');
        cell.className = 'min-h-[96px] p-1.5 rounded border flex flex-col gap-1';
        cell.style.borderColor = 'var(--gk-border-default)';
        cell.style.background = d.getMonth() === state.cursor.getMonth() ? 'transparent' : 'rgba(128,128,128,0.06)';
        const dayNum = document.createElement('div');
        dayNum.className = 'text-xs font-semibold flex justify-between';
        dayNum.style.color = key === ymd(new Date()) ? 'var(--gk-primary)' : 'var(--gk-text-secondary)';
        dayNum.textContent = d.getDate();
        cell.appendChild(dayNum);

        state.appointments.filter(a => (a.occurrence_date || (a.start_time || '').slice(0, 10)) === key).forEach(a => {
          cell.appendChild(apptPill(a));
        });
        cell.addEventListener('click', () => openNewApptOnDate(key));
        cells.appendChild(cell);
      }
      grid.appendChild(cells);
      return;
    }

    if (state.view === 'week') {
      const cols = document.createElement('div');
      cols.className = 'grid grid-cols-1 md:grid-cols-7 gap-2';
      for (let i = 0; i < 7; i++) {
        const d = new Date(start); d.setDate(start.getDate() + i);
        const key = ymd(d);
        const col = document.createElement('div');
        col.className = 'min-h-[260px] p-2 rounded border space-y-2';
        col.style.borderColor = 'var(--gk-border-default)';
        const hdr = document.createElement('div');
        hdr.className = 'text-xs font-semibold pb-1 border-b';
        hdr.style.borderColor = 'var(--gk-border-default)';
        hdr.style.color = key === ymd(new Date()) ? 'var(--gk-primary)' : 'var(--gk-text-primary)';
        hdr.textContent = d.toLocaleDateString(undefined, { weekday: 'short', month: 'short', day: 'numeric' });
        col.appendChild(hdr);
        state.appointments.filter(a => (a.occurrence_date || (a.start_time || '').slice(0, 10)) === key).forEach(a => {
          col.appendChild(apptPill(a));
        });
        col.addEventListener('click', () => openNewApptOnDate(key));
        cols.appendChild(col);
      }
      grid.appendChild(cols);
      return;
    }

    // Day view
    const dayKey = ymd(start);
    const list = document.createElement('div');
    list.className = 'space-y-2';
    const dayItems = state.appointments.filter(a => (a.occurrence_date || (a.start_time || '').slice(0, 10)) === dayKey);
    if (!dayItems.length) {
      list.innerHTML = '<div class="p-8 text-center text-sm" style="color: var(--gk-text-muted);">No appointments scheduled for ' + dayKey + '. Click "+ New Appointment" to schedule one.</div>';
    } else {
      dayItems.forEach(ap => {
        const card = document.createElement('div');
        card.className = 'p-3 rounded border flex flex-wrap items-center justify-between gap-3 cursor-pointer';
        card.style.borderColor = 'var(--gk-border-default)';
        card.style.borderLeft = '4px solid ' + (ap.calendar_color || '#3b82f6');
        const info = document.createElement('div');
        info.innerHTML = '<div class="font-semibold text-sm" style="color: var(--gk-text-primary);">' + escapeHTML(ap.title) + '</div>' +
          '<div class="text-xs" style="color: var(--gk-text-muted);">' + escapeHTML(ap.start_time.replace('T', ' ')) + ' \u2013 ' + escapeHTML(ap.end_time.replace('T', ' ')) + (ap.location ? ' · ' + escapeHTML(ap.location) : '') + '</div>';
        const links = document.createElement('div');
        links.className = 'flex items-center gap-2';
        if (ap.ticket_id > 0) {
          const tk = document.createElement('a');
          tk.href = '/ticket/' + ap.ticket_id;
          tk.className = 'gk-badge gk-badge-accent text-xs';
          tk.textContent = '#' + ap.ticket_number;
          tk.addEventListener('click', e => e.stopPropagation());
          links.appendChild(tk);
        }
        card.append(info, links);
        card.addEventListener('click', () => openEditAppt(ap));
        list.appendChild(card);
      });
    }
    grid.appendChild(list);
  }

  function escapeHTML(s) {
    const d = document.createElement('div');
    d.textContent = s || '';
    return d.innerHTML;
  }

  async function loadOptions() {
    const opt = await api('/api/plugins/calendar/options');
    state.options = opt;
    const grpSel = document.getElementById('calGroup');
    grpSel.innerHTML = '';
    (opt.groups || []).forEach(g => {
      const o = document.createElement('option'); o.value = g.id; o.textContent = g.name; grpSel.appendChild(o);
    });
    const tSel = document.getElementById('apptTicket');
    tSel.innerHTML = '<option value="">None</option>';
    (opt.tickets || []).forEach(t => {
      const o = document.createElement('option'); o.value = t.id; o.textContent = '#' + t.tn + ' \u2014 ' + t.title; tSel.appendChild(o);
    });
  }

  async function loadCalendars() {
    const data = await api('/api/plugins/calendar/calendars');
    state.calendars = data.calendars || [];
    if (state.selectedCalIDs.size === 0) {
      state.calendars.forEach(c => state.selectedCalIDs.add(c.id));
    }
    const calSel = document.getElementById('apptCalendar');
    calSel.innerHTML = '';
    state.calendars.filter(c => c.access === 'rw').forEach(c => {
      const o = document.createElement('option'); o.value = c.id; o.textContent = c.name; calSel.appendChild(o);
    });
    renderCalendarSidebar();
    await loadAppointments();
  }

  async function loadAppointments() {
    const { start, end } = viewRange();
    const ids = Array.from(state.selectedCalIDs).join(',');
    if (!ids) {
      state.appointments = [];
      renderGrid();
      return;
    }
    const qs = new URLSearchParams({ start: ymd(start) + ' 00:00:00', end: ymd(end) + ' 00:00:00', calendar_ids: ids });
    const data = await api('/api/plugins/calendar/appointments?' + qs.toString());
    state.appointments = data.appointments || [];
    renderGrid();
  }

  function openNewCalendar() {
    document.getElementById('calId').value = '';
    document.getElementById('calModalHeading').textContent = 'New Calendar';
    document.getElementById('calName').value = '';
    document.getElementById('calColor').value = '#3b82f6';
    document.getElementById('calShareFields').classList.add('hidden');
    document.getElementById('calErr').classList.add('hidden');
    document.getElementById('calendarModal').classList.remove('hidden');
  }

  function openEditCalendar(cal) {
    document.getElementById('calId').value = cal.id;
    document.getElementById('calModalHeading').textContent = 'Calendar Settings & Sharing';
    document.getElementById('calName').value = cal.name;
    document.getElementById('calGroup').value = cal.group_id;
    document.getElementById('calColor').value = cal.color || '#3b82f6';
    document.getElementById('calShareFields').classList.remove('hidden');
    document.getElementById('calShareUsers').value = (cal.shared_users || []).map(x => x.user_id + ':' + x.permission).join(', ');
    document.getElementById('calShareGroups').value = (cal.shared_groups || []).map(x => x.group_id + ':' + x.permission).join(', ');
    document.getElementById('calEscField').value = (cal.escalation_rules && cal.escalation_rules[0]) ? cal.escalation_rules[0].escalation_field : '';
    document.getElementById('calErr').classList.add('hidden');
    document.getElementById('calendarModal').classList.remove('hidden');
  }
  window.closeCalModal = () => document.getElementById('calendarModal').classList.add('hidden');

  function openNewApptOnDate(dateKey) {
    document.getElementById('apptId').value = '';
    document.getElementById('apptModalHeading').textContent = 'New Appointment';
    if (state.activeCalID) {
      const calEl = document.getElementById('apptCalendar');
      if (calEl && calEl.querySelector('option[value="' + state.activeCalID + '"]')) {
        calEl.value = String(state.activeCalID);
      }
    }
    document.getElementById('apptTitle').value = '';
    document.getElementById('apptStart').value = dateKey + 'T09:00';
    document.getElementById('apptEnd').value = dateKey + 'T10:00';
    document.getElementById('apptTicket').value = '';
    document.getElementById('apptNotify').value = '15';
    document.getElementById('apptLocation').value = '';
    document.getElementById('apptAllDay').checked = false;
    document.getElementById('apptRecur').value = '';
    document.getElementById('apptRecurInterval').value = '1';
    document.getElementById('apptRecurCount').value = '0';
    document.getElementById('apptDesc').value = '';
    document.getElementById('btnDeleteAppt').classList.add('hidden');
    document.getElementById('btnExportAppt').classList.add('hidden');
    document.getElementById('apptErr').classList.add('hidden');
    document.getElementById('apptModal').classList.remove('hidden');
  }

  function openEditAppt(ap) {
    document.getElementById('apptId').value = ap.parent_appointment_id || ap.id;
    document.getElementById('apptModalHeading').textContent = 'Edit Appointment';
    document.getElementById('apptCalendar').value = ap.calendar_id;
    document.getElementById('apptTitle').value = ap.title;
    document.getElementById('apptStart').value = toLocalInput(ap.start_time);
    document.getElementById('apptEnd').value = toLocalInput(ap.end_time);
    document.getElementById('apptTicket').value = ap.ticket_id ? String(ap.ticket_id) : '';
    document.getElementById('apptNotify').value = String(ap.notify_before_minutes || 0);
    document.getElementById('apptLocation').value = ap.location || '';
    document.getElementById('apptAllDay').checked = !!ap.all_day;
    document.getElementById('apptRecur').value = ap.recur_type || '';
    document.getElementById('apptRecurInterval').value = ap.recur_interval || 1;
    document.getElementById('apptRecurCount').value = ap.recur_count || 0;
    document.getElementById('apptDesc').value = ap.description || '';
    const delBtn = document.getElementById('btnDeleteAppt');
    delBtn.classList.toggle('hidden', !ap.can_edit);
    const expBtn = document.getElementById('btnExportAppt');
    expBtn.href = '/api/plugins/calendar/appointments/' + (ap.parent_appointment_id || ap.id) + '/export.ics';
    expBtn.classList.remove('hidden');
    document.getElementById('apptErr').classList.add('hidden');
    document.getElementById('apptModal').classList.remove('hidden');
  }
  window.closeApptModal = () => document.getElementById('apptModal').classList.add('hidden');

  function parseSharePairs(str, keyName) {
    return (str || '').split(',').map(s => s.trim()).filter(Boolean).map(p => {
      const parts = p.split(':');
      if (parts.length !== 2) return null;
      const id = parseInt(parts[0].trim(), 10);
      const perm = parts[1].trim().toLowerCase();
      if (!id || (perm !== 'ro' && perm !== 'rw')) return null;
      return { [keyName]: id, permission: perm };
    }).filter(Boolean);
  }

  document.getElementById('calendarForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const id = document.getElementById('calId').value;
    const body = {
      name: document.getElementById('calName').value,
      group_id: parseInt(document.getElementById('calGroup').value, 10),
      color: document.getElementById('calColor').value
    };
    try {
      if (!id) {
        const res = await api('/api/plugins/calendar/calendars', { method: 'POST', body: JSON.stringify(body) });
        if (res.calendar) {
          state.selectedCalIDs.add(res.calendar.id);
          state.activeCalID = res.calendar.id;
        }
      } else {
        await api('/api/plugins/calendar/calendars/' + id, { method: 'PUT', body: JSON.stringify(body) });
        await api('/api/plugins/calendar/calendars/' + id + '/share', {
          method: 'PUT',
          body: JSON.stringify({
            shared_users: parseSharePairs(document.getElementById('calShareUsers').value, 'user_id'),
            shared_groups: parseSharePairs(document.getElementById('calShareGroups').value, 'group_id')
          })
        });
        const escField = document.getElementById('calEscField').value;
        const rules = escField ? [{ id: 'default-esc', escalation_field: escField, duration_minutes: 30, notify_before_minutes: 15 }] : [];
        await api('/api/plugins/calendar/calendars/' + id + '/escalation-rules', {
          method: 'PUT',
          body: JSON.stringify({ escalation_rules: rules })
        });
      }
      closeCalModal();
      await loadCalendars();
    } catch (err) {
      const el = document.getElementById('calErr'); el.textContent = err.message; el.classList.remove('hidden');
    }
  });

  document.getElementById('apptForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const id = document.getElementById('apptId').value;
    const body = {
      calendar_id: parseInt(document.getElementById('apptCalendar').value, 10),
      title: document.getElementById('apptTitle').value,
      start_time: document.getElementById('apptStart').value,
      end_time: document.getElementById('apptEnd').value,
      all_day: document.getElementById('apptAllDay').checked,
      location: document.getElementById('apptLocation').value,
      description: document.getElementById('apptDesc').value,
      ticket_id: parseInt(document.getElementById('apptTicket').value || '0', 10),
      notify_before_minutes: parseInt(document.getElementById('apptNotify').value || '0', 10),
      recurring: !!document.getElementById('apptRecur').value,
      recur_type: document.getElementById('apptRecur').value,
      recur_interval: parseInt(document.getElementById('apptRecurInterval').value || '1', 10),
      recur_count: parseInt(document.getElementById('apptRecurCount').value || '0', 10)
    };
    try {
      if (!id) {
        await api('/api/plugins/calendar/appointments', { method: 'POST', body: JSON.stringify(body) });
      } else {
        await api('/api/plugins/calendar/appointments/' + id, { method: 'PUT', body: JSON.stringify(body) });
      }
      closeApptModal();
      await loadAppointments();
    } catch (err) {
      const el = document.getElementById('apptErr'); el.textContent = err.message; el.classList.remove('hidden');
    }
  });

  document.getElementById('btnDeleteAppt').addEventListener('click', async () => {
    const id = document.getElementById('apptId').value;
    if (!id) return;
    await api('/api/plugins/calendar/appointments/' + id, { method: 'DELETE' });
    closeApptModal();
    await loadAppointments();
  });

  document.getElementById('btnNewCalendar').addEventListener('click', openNewCalendar);
  document.getElementById('btnNewAppt').addEventListener('click', () => openNewApptOnDate(ymd(state.cursor)));
  document.getElementById('btnRefreshCal').addEventListener('click', loadCalendars);
  document.getElementById('selCalShare').addEventListener('click', () => {
    const cal = state.calendars.find(c => c.id === state.activeCalID);
    if (cal) openEditCalendar(cal);
  });
  document.getElementById('selCalSync').addEventListener('click', async () => {
    if (!state.activeCalID) return;
    await api('/api/plugins/calendar/calendars/' + state.activeCalID + '/sync-escalations', { method: 'POST', body: '{}' });
    await loadAppointments();
  });
  document.getElementById('selCalCopySub').addEventListener('click', () => {
    const inp = document.getElementById('selCalSubURL');
    inp.select();
    navigator.clipboard?.writeText(inp.value).catch(() => {});
  });
  document.getElementById('selCalRotate').addEventListener('click', async () => {
    if (!state.activeCalID) return;
    await api('/api/plugins/calendar/calendars/' + state.activeCalID + '/rotate-token', { method: 'POST', body: '{}' });
    await loadCalendars();
  });

  document.getElementById('btnToday').addEventListener('click', () => { state.cursor = new Date(); loadAppointments(); });
  document.getElementById('btnPrev').addEventListener('click', () => {
    if (state.view === 'day') state.cursor.setDate(state.cursor.getDate() - 1);
    else if (state.view === 'week') state.cursor.setDate(state.cursor.getDate() - 7);
    else state.cursor.setMonth(state.cursor.getMonth() - 1);
    loadAppointments();
  });
  document.getElementById('btnNext').addEventListener('click', () => {
    if (state.view === 'day') state.cursor.setDate(state.cursor.getDate() + 1);
    else if (state.view === 'week') state.cursor.setDate(state.cursor.getDate() + 7);
    else state.cursor.setMonth(state.cursor.getMonth() + 1);
    loadAppointments();
  });
  document.querySelectorAll('.cal-view-btn').forEach(btn => {
    btn.addEventListener('click', () => { state.view = btn.dataset.view; loadAppointments(); });
  });

  (async function init() {
    await loadOptions();
    await loadCalendars();
  })();
})();
</script>
`
