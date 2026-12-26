package main

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

func handleRunRemindersAPI(args map[string]any) string {
	if !asBool(args["_is_admin"]) {
		return errJSON(403, "admin access required")
	}
	return runRemindersJob()
}

// reminderRecipientsFor collects the distinct user IDs a reminder
// should go to: the appointment creator, the linked ticket owner,
// and every resource/team member recorded on the appointment.
func reminderRecipientsFor(r map[string]any) map[int64]bool {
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
	return recipientIDs
}

// buildReminderEmail renders the plain-text reminder for a due
// appointment row. Start times are re-formatted as server-zone wall
// times when parseable.
func buildReminderEmail(r map[string]any, loc *time.Location) (string, string) {
	title := asString(r["title"])
	calName := asString(r["calendar_name"])
	startStr := asString(r["start_time"])
	if st, ok := normalizeClientTimeInLoc(startStr, loc); ok {
		startStr = formatWallTimeInLoc(st, loc)
	}
	locStr := asString(r["location"])
	tn := asString(r["ticket_number"])

	safeTitle := sanitizeReminderHeader(title)
	subject := fmt.Sprintf("Reminder: %s (%s)", safeTitle, startStr)
	var body strings.Builder
	body.WriteString(fmt.Sprintf("Appointment: %s\n", title))
	body.WriteString(fmt.Sprintf("Calendar: %s\n", calName))
	body.WriteString(fmt.Sprintf("Starts: %s\n", startStr))
	if locStr != "" {
		body.WriteString(fmt.Sprintf("Location: %s\n", locStr))
	}
	if tn != "" {
		body.WriteString(fmt.Sprintf("Linked Ticket: #%s\n", tn))
	}
	return subject, body.String()
}

// sanitizeReminderHeader strips CR/LF bytes so an appointment title
// cannot inject extra email headers into the reminder subject.
func sanitizeReminderHeader(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

// sortedRecipientIDs flattens a recipient ID set into a stable order
// for the push host call.
func sortedRecipientIDs(recipients map[int64]bool) []int64 {
	ids := make([]int64, 0, len(recipients))
	for id := range recipients {
		if id > 0 {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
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

	// Deduplicate joined rows by appointment ID so an appointment linked
	// to multiple tickets is notified once with the union of recipients.
	type groupedReminder struct {
		row        map[string]any
		recipients map[int64]bool
	}
	var grouped []*groupedReminder
	byApptID := map[int64]*groupedReminder{}
	for _, r := range rows {
		apptID := asInt64(r["id"])
		g, ok := byApptID[apptID]
		if !ok {
			g = &groupedReminder{row: r, recipients: map[int64]bool{}}
			byApptID[apptID] = g
			grouped = append(grouped, g)
		}
		for uid := range reminderRecipientsFor(r) {
			g.recipients[uid] = true
		}
	}

	sentCount := 0
	for _, g := range grouped {
		r := g.row
		apptID := asInt64(r["id"])
		recipients := g.recipients
		prefs := lookupNotificationPrefs(recipients)
		subject, body := buildReminderEmail(r, serverLocation())

		// No recipient has any enabled channel: there is nothing to
		// send, so mark sent instead of retrying forever. An enabled
		// channel that fails to deliver stays retryable below.
		anyEnabled := false
		for id := range recipients {
			if p := prefs[id]; p.email || p.push || p.inApp {
				anyEnabled = true
				break
			}
		}
		if !anyEnabled {
			if _, err := dbExec("UPDATE calendar_appointment SET notify_sent = 1 WHERE id = ?", apptID); err != nil {
				writeLog(levelWarn, fmt.Sprintf("mark reminder sent for appointment %d failed: %v", apptID, err))
			}
			continue
		}

		delivered := 0
		emailByUser := lookupUserEmails(recipients)
		for _, id := range sortedRecipientIDs(recipients) {
			if !prefs[id].email {
				continue
			}
			if email := emailByUser[id]; email != "" {
				if err := sendEmail(email, subject, body, false); err != nil {
					writeLog(levelWarn, fmt.Sprintf("reminder email to %s failed: %v", email, err))
					continue
				}
				delivered++
			}
		}
		// Browser push is an additional channel: a push failure must
		// not block email delivery, and vice versa. Mark sent only
		// when at least one channel actually delivered, so zero
		// recipients / all failures stay eligible next run.
		var pushIDs []int64
		for _, id := range sortedRecipientIDs(recipients) {
			if prefs[id].push {
				pushIDs = append(pushIDs, id)
			}
		}
		if len(pushIDs) > 0 {
			if pushDelivered, err := sendPushNotification(pushIDs, subject, body, "/calendar"); err != nil {
				writeLog(levelWarn, fmt.Sprintf("reminder push for appointment %d failed: %v", apptID, err))
			} else {
				delivered += pushDelivered
			}
		}
		// In-app corner reminder deck (#reminder-deck): works in open tabs
		// without VAPID or SMTP, gated per recipient by RemindersEnabled.
		var inAppIDs []int64
		for _, id := range sortedRecipientIDs(recipients) {
			if prefs[id].inApp {
				inAppIDs = append(inAppIDs, id)
			}
		}
		if len(inAppIDs) > 0 {
			startRFC := ""
			if st, ok := normalizeClientTimeInLoc(asString(r["start_time"]), serverLocation()); ok {
				startRFC = st.UTC().Format(time.RFC3339)
			}
			if inAppDelivered, err := sendInAppReminder(
				inAppIDs,
				apptID,
				asString(r["title"]),
				asString(r["calendar_name"]),
				asString(r["location"]),
				startRFC,
				"/calendar",
			); err != nil {
				writeLog(levelWarn, fmt.Sprintf("in-app reminder for appointment %d failed: %v", apptID, err))
			} else {
				delivered += inAppDelivered
			}
		}
		if delivered > 0 {
			if _, err := dbExec("UPDATE calendar_appointment SET notify_sent = 1 WHERE id = ?", apptID); err != nil {
				writeLog(levelWarn, fmt.Sprintf("mark reminder sent for appointment %d failed: %v", apptID, err))
			}
			sentCount += delivered
		}
	}
	return jsonString(map[string]any{"processed": len(grouped), "sent": sentCount})
}

// notificationPrefs holds one recipient's NotificationEmail,
// NotificationPush, and RemindersEnabled (in-app) switches. All three
// default to enabled when unset, so existing behaviour is preserved
// until a user opts out.
type notificationPrefs struct {
	email bool
	push  bool
	inApp bool
}

// lookupNotificationPrefs resolves each recipient's channel switches
// from user_preferences ("1"/"0" under NotificationEmail,
// NotificationPush, and RemindersEnabled). Unset (or unrecognised)
// values mean enabled.
func lookupNotificationPrefs(idSet map[int64]bool) map[int64]notificationPrefs {
	out := map[int64]notificationPrefs{}
	for id := range idSet {
		if id > 0 {
			out[id] = notificationPrefs{email: true, push: true, inApp: true}
		}
	}
	if len(out) == 0 {
		return out
	}
	ids := make([]any, 0, len(out))
	for id := range out {
		ids = append(ids, id)
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	rows, err := dbQuery(
		"SELECT user_id, preferences_key, preferences_value FROM user_preferences WHERE preferences_key IN (?, ?, ?) AND user_id IN ("+ph+")",
		append([]any{"NotificationEmail", "NotificationPush", "RemindersEnabled"}, ids...)...,
	)
	if err != nil {
		return out
	}
	for _, r := range rows {
		p := out[asInt64(r["user_id"])]
		if strings.TrimSpace(asString(r["preferences_value"])) == "0" {
			switch asString(r["preferences_key"]) {
			case "NotificationEmail":
				p.email = false
			case "NotificationPush":
				p.push = false
			case "RemindersEnabled":
				p.inApp = false
			default:
				continue
			}
			out[asInt64(r["user_id"])] = p
		}
	}
	return out
}

// lookupUserEmails resolves each valid user's email address, keyed by
// user ID so callers can apply per-user preferences. The address lives
// in the UserEmail user preference; users.login is only a fallback
// when it is itself an email address (most logins, e.g. "nigel", are not).
// Resolving from login alone silently dropped every reminder for such
// users: zero recipients, notify_sent left unset, no email ever sent.
func lookupUserEmails(idSet map[int64]bool) map[int64]string {
	out := map[int64]string{}
	if len(idSet) == 0 {
		return out
	}
	ids := make([]any, 0, len(idSet))
	for id := range idSet {
		if id > 0 {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return out
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	rows, err := dbQuery("SELECT id, login FROM users WHERE valid_id = 1 AND id IN ("+ph+")", ids...)
	if err != nil {
		return out
	}
	prefByID := map[int64]string{}
	if prefRows, err := dbQuery("SELECT user_id, preferences_value FROM user_preferences WHERE preferences_key = ? AND user_id IN ("+ph+")", append([]any{"UserEmail"}, ids...)...); err == nil {
		for _, r := range prefRows {
			if v := strings.TrimSpace(asString(r["preferences_value"])); v != "" {
				prefByID[asInt64(r["user_id"])] = v
			}
		}
	}
	for _, r := range rows {
		email := prefByID[asInt64(r["id"])]
		if email == "" {
			email = strings.TrimSpace(asString(r["login"]))
		}
		if email != "" && strings.Contains(email, "@") {
			out[asInt64(r["id"])] = email
		}
	}
	return out
}
