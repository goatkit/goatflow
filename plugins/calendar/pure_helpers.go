package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// --- Models ---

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

// normalizeClientTimeInLoc parses a client-supplied time (datetime-local
// naive value or RFC 3339 with offset) into loc. Naive values are taken as
// loc wall times; offset-bearing values are converted, so the result always
// formats to the same instant.
func normalizeClientTimeInLoc(s string, loc *time.Location) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.In(loc), true
	}
	layouts := []string{
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04",
		"2006-01-02T15:04",
		"2006-01-02",
	}
	for _, l := range layouts {
		if t, err := time.ParseInLocation(l, s, loc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func formatDBTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05")
}

func formatWallTimeInLoc(t time.Time, loc *time.Location) string {
	return t.In(loc).Format("2006-01-02 15:04:05")
}

func formatRFC3339WallInLoc(t time.Time, loc *time.Location) string {
	return t.In(loc).Format("2006-01-02T15:04:05")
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

func appointmentFromRowInLoc(r map[string]any, access string, loc *time.Location) appointmentItem {
	id := asInt64(r["id"])
	var parentID *int64
	if p := asInt64(r["parent_id"]); p > 0 {
		parentID = &p
	}
	startStr := ""
	if st, ok := normalizeClientTimeInLoc(asString(r["start_time"]), loc); ok {
		startStr = formatRFC3339WallInLoc(st, loc)
	} else {
		startStr = asString(r["start_time"])
	}
	endStr := ""
	if et, ok := normalizeClientTimeInLoc(asString(r["end_time"]), loc); ok {
		endStr = formatRFC3339WallInLoc(et, loc)
	} else {
		endStr = asString(r["end_time"])
	}
	notifyStr := ""
	if nt, ok := normalizeClientTimeInLoc(asString(r["notify_time"]), loc); ok {
		notifyStr = formatRFC3339WallInLoc(nt, loc)
	}
	notifyBefore := 0
	tpl := asString(r["notify_template"])
	if strings.HasSuffix(tpl, "m") {
		notifyBefore = asInt(strings.TrimSuffix(tpl, "m"))
	} else if c := asInt(r["notify_custom_unit_count"]); c > 0 {
		notifyBefore = c
	}

	recurUntil := ""
	if ru, ok := normalizeClientTimeInLoc(asString(r["recur_until"]), loc); ok {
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

func expandAppointmentInLoc(item appointmentItem, winStart, winEnd time.Time, loc *time.Location) []appointmentItem {
	st, okS := normalizeClientTimeInLoc(item.StartTime, loc)
	et, okE := normalizeClientTimeInLoc(item.EndTime, loc)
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
		if ut, ok := normalizeClientTimeInLoc(item.RecurUntil, loc); ok {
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
			inst.StartTime = formatRFC3339WallInLoc(occStart, loc)
			inst.EndTime = formatRFC3339WallInLoc(occEnd, loc)
			inst.OccurrenceDate = dateKey
			inst.IsOccurrence = step > 0
			inst.ParentAppointmentID = item.ID
			out = append(out, inst)
		}
	}
	return out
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
