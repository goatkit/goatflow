//go:build tinygo.wasm

// Package main implements the first-party Calendar & Appointments WASM plugin
// for GoatFlow, reusing the OTRS-compatible calendar tables across MySQL/MariaDB
// and PostgreSQL.
package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unsafe"
)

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
      },
      {
        "type": "push"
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

// wasmHost binds the calendarHost seam to the TinyGo host_call imports.
type wasmHost struct{}

func init() { host = wasmHost{} }

func (wasmHost) Query(query string, args ...any) ([]map[string]any, error) {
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

func (wasmHost) Exec(query string, args ...any) (int64, error) {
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

func (wasmHost) SendEmail(to, subject, body string, htmlMode bool) error {
	_, err := callHost("send_email", map[string]any{
		"to":      to,
		"subject": subject,
		"body":    body,
		"html":    htmlMode,
	})
	return err
}

func (wasmHost) SendPushNotification(userIDs []int64, title, body, url string) (int, error) {
	resp, err := callHost("send_push_notification", map[string]any{
		"user_ids": userIDs,
		"title":    title,
		"body":     body,
		"url":      url,
	})
	if err != nil {
		return 0, err
	}
	var out struct {
		Delivered int `json:"delivered"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return 0, fmt.Errorf("decode send_push_notification result: %w", err)
	}
	return out.Delivered, nil
}

func (wasmHost) SendInAppReminder(userIDs []int64, appointmentID int64, title, calendarName, location, startTime, url string) (int, error) {
	resp, err := callHost("dispatch_in_app_reminder", map[string]any{
		"user_ids":       userIDs,
		"appointment_id": appointmentID,
		"title":          title,
		"calendar_name":  calendarName,
		"location":       location,
		"start_time":     startTime,
		"url":            url,
	})
	if err != nil {
		return 0, err
	}
	var out struct {
		Delivered int `json:"delivered"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return 0, fmt.Errorf("decode dispatch_in_app_reminder result: %w", err)
	}
	return out.Delivered, nil
}

func (wasmHost) Now() time.Time {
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

func (wasmHost) Log(level uint32, message string) {
	if message == "" {
		return
	}
	ptr := gk_malloc(uint32(len(message)))
	copy(unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), len(message)), message)
	hostLog(level, ptr, uint32(len(message)))
}
