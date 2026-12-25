package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

func validEscalationField(f string) bool {
	switch f {
	case "escalation_time", "escalation_response_time", "escalation_update_time", "escalation_solution_time":
		return true
	default:
		return false
	}
}

// parseEscalationRules validates and normalises the escalation_rules
// payload. It returns the parsed rules and an error message (empty on
// success); an invalid escalation_field is a client error, while
// malformed entries are skipped.
func parseEscalationRules(args map[string]any, calID int64) ([]escalationRule, string) {
	var rules []escalationRule
	seenRuleIDs := map[string]bool{}
	rRaw, ok := args["escalation_rules"].([]any)
	if !ok {
		return rules, ""
	}
	for idx, item := range rRaw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		field := strings.TrimSpace(asString(m["escalation_field"]))
		if !validEscalationField(field) {
			return nil, "unsupported escalation_field: " + field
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
	return rules, ""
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

	rules, ruleErr := parseEscalationRules(args, calID)
	if ruleErr != "" {
		return errJSON(400, ruleErr)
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

// resolveSystemUserID returns the lowest valid user id as a fallback
// acting user for unattended jobs, instead of hardcoding user 1.
func resolveSystemUserID() int64 {
	rows, err := dbQuery("SELECT id FROM users WHERE valid_id = 1 ORDER BY id LIMIT 1")
	if err != nil || len(rows) == 0 || asInt64(rows[0]["id"]) <= 0 {
		return 0
	}
	return asInt64(rows[0]["id"])
}

// escalationTitle renders an escalation appointment title: the rule's
// template with {tn}/{title} substituted, or the default
// "[<label>] #<tn>: <title>" form. Truncated to 255 runes.
func escalationTitle(rule escalationRule, labelPrefix, tn, title string) string {
	if rule.TitleTemplate == "" {
		return truncateRune(fmt.Sprintf("[%s] #%s: %s", labelPrefix, tn, title), 255)
	}
	out := strings.ReplaceAll(rule.TitleTemplate, "{tn}", tn)
	out = strings.ReplaceAll(out, "{title}", title)
	return truncateRune(out, 255)
}

// escalationWindow converts a ticket escalation epoch into the
// appointment start/end in loc and the notify args (nil when the rule
// has no notify-before offset).
func escalationWindow(rule escalationRule, epoch int64, loc *time.Location) (time.Time, time.Time, any, any) {
	startT := time.Unix(epoch, 0).In(loc)
	endT := startT.Add(time.Duration(rule.DurationMinutes) * time.Minute)
	var notifyTimeArg, notifyTplArg any
	if rule.NotifyBeforeMinutes > 0 {
		notifyTimeArg = formatWallTimeInLoc(startT.Add(-time.Duration(rule.NotifyBeforeMinutes)*time.Minute), loc)
		notifyTplArg = fmt.Sprintf("%dm", rule.NotifyBeforeMinutes)
	}
	return startT, endT, notifyTimeArg, notifyTplArg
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
		if rule.DurationMinutes <= 0 {
			rule.DurationMinutes = 30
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
			startT, endT, notifyTimeArg, notifyTplArg := escalationWindow(rule, epoch, now.Location())
			tn := asString(tk["tn"])
			title := escalationTitle(rule, labelPrefix, tn, asString(tk["title"]))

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
