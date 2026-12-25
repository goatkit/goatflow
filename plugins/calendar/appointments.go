package main

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

func appointmentFromRow(r map[string]any, access string) appointmentItem {
	return appointmentFromRowInLoc(r, access, serverLocation())
}

func expandAppointment(item appointmentItem, winStart, winEnd time.Time) []appointmentItem {
	return expandAppointmentInLoc(item, winStart, winEnd, serverLocation())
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

// validateExcludeDate normalises a client-supplied exclusion date to
// its YYYY-MM-DD key, rejecting short or impossible dates.
func validateExcludeDate(raw string) (string, string) {
	dateStr := strings.TrimSpace(raw)
	if len(dateStr) < 10 {
		return "", "valid YYYY-MM-DD date is required"
	}
	dateKey := dateStr[:10]
	if _, err := time.Parse("2006-01-02", dateKey); err != nil {
		return "", "invalid YYYY-MM-DD date"
	}
	return dateKey, ""
}

// mergeExcludedDate returns the sorted, de-duplicated exclusion CSV
// with dateKey added.
func mergeExcludedDate(existing, dateKey string) string {
	exSet := excludedDateSet(existing)
	exSet[dateKey] = true
	dates := make([]string, 0, len(exSet))
	for d := range exSet {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	return strings.Join(dates, ",")
}

func handleExcludeOccurrence(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	apptID := asInt64(args["id"])
	dateKey, dateErr := validateExcludeDate(asString(args["date"]))
	if dateErr != "" {
		return errJSON(400, dateErr)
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

	nowStr := formatWallTime(hostNow())
	if _, err := dbExec("UPDATE calendar_appointment SET recur_exclude = ?, change_time = ?, change_by = ? WHERE id = ?", mergeExcludedDate(asString(rows[0]["recur_exclude"]), dateKey), nowStr, userID, apptID); err != nil {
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
