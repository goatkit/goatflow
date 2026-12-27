package main

import (
	"fmt"
	"strings"
	"time"
)

const pluginVersion = "1.0.0"

const (
	levelInfo  = 1
	levelWarn  = 2
	levelError = 3
)

// calendarHost is the host API surface the calendar handlers depend on.
// The WASM build binds it to the TinyGo host_call imports (see wasmHost
// in main.go); host tests bind it to an in-memory fake. All handlers
// reach the host only through the package-level delegates below, which
// use the current host binding.
type calendarHost interface {
	Query(query string, args ...any) ([]map[string]any, error)
	Exec(query string, args ...any) (int64, error)
	SendEmail(to, subject, body string, htmlMode bool) error
	SendPushNotification(userIDs []int64, title, body, url string) (int, error)
	SendInAppReminder(userIDs []int64, appointmentID int64, title, calendarName, location, startTime, url string) (int, error)
	Now() time.Time
	Log(level uint32, message string)
}

// host is the active host binding. Set by main.go's init on WASM and by
// tests before exercising handlers.
var host calendarHost

func writeLog(level uint32, message string) {
	if message == "" || host == nil {
		return
	}
	host.Log(level, message)
}

func dbQuery(query string, args ...any) ([]map[string]any, error) {
	if host == nil {
		return nil, fmt.Errorf("calendar host not bound")
	}
	if args == nil {
		args = []any{}
	}
	// sql-converted: forwarded verbatim to the host, which owns driver-specific placeholder conversion
	return host.Query(query, args...)
}

func dbExec(query string, args ...any) (int64, error) {
	if host == nil {
		return 0, fmt.Errorf("calendar host not bound")
	}
	if args == nil {
		args = []any{}
	}
	// sql-converted: forwarded verbatim to the host, which owns driver-specific placeholder conversion
	return host.Exec(query, args...)
}

func sendEmail(to, subject, body string, htmlMode bool) error {
	if host == nil {
		return fmt.Errorf("calendar host not bound")
	}
	return host.SendEmail(to, subject, body, htmlMode)
}

func sendPushNotification(userIDs []int64, title, body, url string) (int, error) {
	if host == nil {
		return 0, fmt.Errorf("calendar host not bound")
	}
	return host.SendPushNotification(userIDs, title, body, url)
}

func sendInAppReminder(userIDs []int64, appointmentID int64, title, calendarName, location, startTime, url string) (int, error) {
	if host == nil {
		return 0, fmt.Errorf("calendar host not bound")
	}
	return host.SendInAppReminder(userIDs, appointmentID, title, calendarName, location, startTime, url)
}

func hostNow() time.Time {
	if host == nil {
		return time.Now()
	}
	return host.Now()
}

// --- Models & JSON Helpers ---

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
	if host != nil {
		if t := host.Now(); t.Location() != nil {
			cachedServerLoc = t.Location()
		}
	}
	return cachedServerLoc
}

// normalizeClientTime parses a client-supplied time (datetime-local
// naive value or RFC 3339 with offset) into the server zone. Naive
// values are taken as server-zone wall times; offset-bearing values
// are converted, so the result always formats to the same instant.
func normalizeClientTime(s string) (time.Time, bool) {
	return normalizeClientTimeInLoc(s, serverLocation())
}

func parseTimestamp(s string) (time.Time, bool) {
	// Stored datetimes are server-zone wall times; inputs are
	// normalized into the server zone (see normalizeClientTime).
	return normalizeClientTime(s)
}

func formatWallTime(t time.Time) string {
	return formatWallTimeInLoc(t, serverLocation())
}

func formatRFC3339Wall(t time.Time) string {
	return formatRFC3339WallInLoc(t, serverLocation())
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
	if _, err := dbExec("ALTER TABLE calendar_appointment ADD COLUMN notify_sent SMALLINT NOT NULL DEFAULT 0"); err != nil && !isDuplicateColumnError(err) {
		// Transient failure (lock, connection): leave the flag clear so the
		// next call retries instead of silently skipping the migration
		// until restart.
		return
	}
	notifySentColumnEnsured = true
}

// isDuplicateColumnError reports whether err is the expected "column
// already exists" outcome of an idempotent ALTER on MySQL (1060),
// PostgreSQL (42701), or SQLite.
func isDuplicateColumnError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "Duplicate column name") ||
		strings.Contains(msg, "duplicate column") ||
		strings.Contains(msg, "42701")
}
