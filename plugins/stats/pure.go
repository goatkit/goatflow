package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// --- Request context ---

// callArgs are the host-supplied args: query parameters at the top level plus
// the caller envelope (_user_id, _is_admin, _lang).
type callArgs struct {
	Range   any  `json:"range"`
	Limit   any  `json:"limit"`
	UserID  any  `json:"_user_id"`
	IsAdmin bool `json:"_is_admin"`
}

func parseCallArgs(argsJSON string) callArgs {
	var a callArgs
	_ = json.Unmarshal([]byte(argsJSON), &a) // #nosec G104 -- malformed args yield the zero-value callArgs; callers validate
	return a
}

// scope is whose tickets a call may count.
type scope struct {
	admin  bool
	userID int
}

func (a callArgs) scope() scope {
	return scope{admin: a.IsAdmin, userID: toInt(a.UserID)}
}

// agentQueueFilter restricts t.queue_id to valid queues of valid groups the
// user holds rw on directly or through a valid role. Both ? are the user id.
const agentQueueFilter = `
		  AND t.queue_id IN (
			SELECT aq.id FROM queue aq
			JOIN ` + "`groups`" + ` ag ON ag.id = aq.group_id
			WHERE aq.valid_id = 1 AND ag.valid_id = 1
			  AND aq.group_id IN (
				SELECT gu.group_id FROM group_user gu
				WHERE gu.user_id = ? AND gu.permission_key = 'rw'
				UNION
				SELECT gr.group_id FROM role_user ru
				JOIN roles r ON r.id = ru.role_id
				JOIN group_role gr ON gr.role_id = ru.role_id
				WHERE ru.user_id = ? AND r.valid_id = 1
				  AND gr.permission_key = 'rw' AND gr.permission_value = 1
			  )
		  )`

// queueFilter returns the WHERE fragment (starting with AND, on alias t) and
// its args. Admins see every queue; an unidentified caller sees nothing.
func (s scope) queueFilter() (string, []any) {
	if s.admin {
		return "", nil
	}
	if s.userID <= 0 {
		return " AND 1=0", nil
	}
	return agentQueueFilter, []any{s.userID, s.userID}
}

// parseRecentLimit returns the validated limit for recent-activity (1..50,
// default 10).
func parseRecentLimit(a callArgs) (int, error) {
	limit := 10
	if a.Limit != nil {
		limit = toInt(a.Limit)
		if limit < 1 || limit > 50 {
			return 0, &requestError{code: "invalid_limit", status: 400, message: "limit must be between 1 and 50"}
		}
	}
	return limit, nil
}

// --- Time ---

const sqlTimestamp = "2006-01-02 15:04:05"

// wall formats t as the wall-clock literal the ticket tables store.
func wall(t time.Time) string {
	return t.Format(sqlTimestamp)
}

func startOfDay(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

// dateRange is a "last N days" window; days == 0 means all time.
type dateRange struct {
	name string
	days int
}

type requestError struct {
	code    string
	status  int
	message string
}

func (e *requestError) Error() string { return e.message }

func parseRange(v any, allowed map[string]int, def string) (dateRange, error) {
	s, _ := v.(string)
	if s == "" {
		s = def
	}
	days, ok := allowed[s]
	if !ok {
		return dateRange{}, &requestError{code: "invalid_range", status: 400, message: "invalid range " + strconv.Quote(s)}
	}
	return dateRange{name: s, days: days}, nil
}

var statRanges = map[string]int{"all": 0, "7d": 7, "30d": 30, "90d": 90, "365d": 365}

// filter returns " AND col >= ?" and its arg, or nothing for all time.
func (r dateRange) filter(col string, now time.Time) (string, []any) {
	if r.days == 0 {
		return "", nil
	}
	return " AND " + col + " >= ?", []any{wall(now.AddDate(0, 0, -r.days))}
}

// --- Conversions ---

// toInt converts various types to int (mirrors internal/convert.ToInt)
// WASM plugins can't import internal packages, so we replicate the logic here.
func toInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case string:
		// MariaDB returns SUM/aggregates as strings
		if i, err := strconv.Atoi(n); err == nil {
			return i
		}
		if f, err := strconv.ParseFloat(n, 64); err == nil {
			return int(f)
		}
		return 0
	default:
		return 0
	}
}

// toFloat converts numeric values, including DECIMAL sums returned as strings.
func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case string:
		f, _ := strconv.ParseFloat(n, 64)
		return f
	default:
		return 0
	}
}

func toStr(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;")

func esc(v any) string {
	return htmlEscaper.Replace(toStr(v))
}

func personName(v any) string {
	return strings.TrimSpace(toStr(v))
}

func hours(minutes float64) string {
	return fmt.Sprintf("%.1f", minutes/60)
}

// slaRate is the integer percent of tickets within SLA (met out of total).
// A zero total yields 0 rather than dividing by zero.
func slaRate(total, breached int) int {
	if total <= 0 {
		return 0
	}
	return (total - breached) * 100 / total
}
