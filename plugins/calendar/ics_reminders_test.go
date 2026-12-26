package main

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

func decodeICS(t *testing.T, resp string) string {
	t.Helper()
	m := decodeJSONMap(t, resp)
	if m["_binary"] != true {
		t.Fatalf("expected _binary response, got %v", m)
	}
	data, err := base64.StdEncoding.DecodeString(asString(m["data"]))
	if err != nil {
		t.Fatalf("decode base64 ICS: %v", err)
	}
	return string(data)
}

func TestExportCalendarICSShape(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Team, A; B", 1, 7, "")
	f.seedAppointment(2000, 10, "2026-01-20 09:00:00", "2026-01-20 10:30:00")
	f.appointments[0]["title"] = "Review, Q1; planning"
	f.appointments[0]["description"] = "Line one\nLine two"
	f.appointments[0]["location"] = "Room 1, North"
	f.appointments[0]["notify_template"] = "15m"
	f.appointments[0]["notify_custom_unit_count"] = int64(15)
	f.appointments[0]["recurring"] = int64(1)
	f.appointments[0]["recur_type"] = "Weekly"
	f.appointments[0]["recur_interval"] = int64(2)
	f.appointments[0]["recur_count"] = int64(4)
	installFake(t, f)

	args := agentArgs(7, false)
	args["id"] = int64(10)
	ics := decodeICS(t, handleExportCalendarICS(args))

	for _, want := range []string{
		"BEGIN:VCALENDAR\r\n",
		"VERSION:2.0\r\n",
		"X-WR-CALNAME:Team\\, A\\; B\r\n",
		"UID:gf-appt-2000@goatflow\r\n",
		// Server zone is UTC+2; ICS times are UTC.
		"DTSTART:20260120T070000Z\r\n",
		"DTEND:20260120T083000Z\r\n",
		"SUMMARY:Review\\, Q1\\; planning\r\n",
		"DESCRIPTION:Line one\\nLine two\r\n",
		"LOCATION:Room 1\\, North\r\n",
		"RRULE:FREQ=WEEKLY;INTERVAL=2;COUNT=4\r\n",
		"BEGIN:VALARM\r\n",
		"TRIGGER:-PT15M\r\n",
		"END:VALARM\r\n",
		"END:VEVENT\r\n",
		"END:VCALENDAR\r\n",
	} {
		if !strings.Contains(ics, want) {
			t.Errorf("ICS missing %q\n---\n%s", want, ics)
		}
	}
	for _, bad := range []string{"DTSTART:20260120T090000Z", "SUMMARY:Review, Q1; planning", "Line one\nLine two\r"} {
		if strings.Contains(ics, bad) {
			t.Errorf("ICS contains unescaped/wrong %q", bad)
		}
	}
	// Folding: no physical line may exceed 75 octets.
	for _, line := range strings.Split(strings.TrimSuffix(ics, "\r\n"), "\r\n") {
		if len(line) > 75 {
			t.Errorf("physical line %d octets > 75: %q", len(line), line)
		}
	}
	stranger := agentArgs(42, false)
	stranger["id"] = int64(10)
	if r := decodeJSONMap(t, handleExportCalendarICS(stranger)); r["status"] != float64(403) {
		t.Fatalf("stranger export: got %v, want 403", r)
	}
}

func TestExportAllDayICS(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "C", 1, 7, "")
	f.seedAppointment(2000, 10, "2026-01-20 00:00:00", "2026-01-20 23:59:59")
	f.appointments[0]["all_day"] = int64(1)
	installFake(t, f)
	args := agentArgs(7, false)
	args["id"] = int64(2000)
	ics := decodeICS(t, handleExportAppointmentICS(args))
	if !strings.Contains(ics, "DTSTART;VALUE=DATE:20260120\r\n") {
		t.Fatalf("all-day DTSTART wrong:\n%s", ics)
	}
	// Same-day end is extended to the next day (exclusive DTEND).
	if !strings.Contains(ics, "DTEND;VALUE=DATE:20260121\r\n") {
		t.Fatalf("all-day DTEND wrong:\n%s", ics)
	}
	if !strings.Contains(ics, `attachment; filename="appointment-2000.ics"`) && !strings.Contains(decodeJSONMap(t, handleExportAppointmentICS(args))["content_disposition"].(string), "appointment-2000.ics") {
		t.Fatalf("expected attachment disposition for appointment export")
	}
}

func TestICalSubscriptionTokenGate(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Subs", 1, 7, "")
	f.seedAppointment(2000, 10, "2026-01-20 09:00:00", "2026-01-20 10:00:00")
	installFake(t, f)

	bad := map[string]any{"id": int64(10), "token": "wrong-token"}
	if r := decodeJSONMap(t, handleICalSubscription(bad)); r["status"] != float64(404) {
		t.Fatalf("wrong token: got %v, want 404", r)
	}
	// Empty salt never matches, even with an empty token.
	f.calendars[0]["salt_string"] = ""
	if r := decodeJSONMap(t, handleICalSubscription(map[string]any{"id": int64(10), "token": ""})); r["status"] != float64(404) {
		t.Fatalf("empty token: got %v, want 404", r)
	}
	f.calendars[0]["salt_string"] = "salt-10"
	good := decodeJSONMap(t, handleICalSubscription(map[string]any{"id": int64(10), "token": "salt-10"}))
	if good["_binary"] != true || good["content_type"] != "text/calendar; charset=utf-8" {
		t.Fatalf("subscription response wrong: %v", good)
	}
	if _, hasDisp := good["content_disposition"]; hasDisp {
		t.Fatalf("subscription should not be an attachment: %v", good)
	}
	data, _ := base64.StdEncoding.DecodeString(asString(good["data"]))
	if !strings.Contains(string(data), "BEGIN:VEVENT") || !strings.Contains(string(data), "SUMMARY:Standup") {
		t.Fatalf("subscription feed missing event:\n%s", data)
	}
}

func TestRemindersJobSendsMarksAndRetries(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	f.seedUser(7, "creator@example.com")
	f.seedUser(2, "owner@example.com")
	// Due reminder: notify_time in the past (fakeNow = 2026-01-15 12:00 +02).
	f.seedAppointment(2000, 10, "2026-01-15 13:00:00", "2026-01-15 14:00:00")
	f.appointments[0]["notify_time"] = "2026-01-15 11:45:00"
	f.appointments[0]["notify_template"] = "15m"
	f.appointments[0]["notify_custom_unit_count"] = int64(15)
	f.appointments[0]["create_by"] = int64(7)
	f.appointments[0]["resource_id"] = "2"
	f.appointments[0]["title"] = "Call"
	// Future reminder: untouched.
	f.seedAppointment(2001, 10, "2026-01-16 09:00:00", "2026-01-16 10:00:00")
	f.appointments[1]["notify_time"] = "2026-01-16 08:45:00"
	f.appointments[1]["create_by"] = int64(7)
	installFake(t, f)

	got := decodeJSONMap(t, runRemindersJob())
	if got["processed"] != float64(1) || got["sent"] != float64(2) {
		t.Fatalf("reminders run: %v, want processed=1 sent=2", got)
	}
	if len(f.emails) != 2 {
		t.Fatalf("sent %d emails, want 2: %+v", len(f.emails), f.emails)
	}
	for _, e := range f.emails {
		if e.subject != "Reminder: Call (2026-01-15 13:00:00)" || !strings.Contains(e.body, "Calendar: Support") {
			t.Fatalf("bad reminder email: %+v", e)
		}
	}
	if f.appointments[0]["notify_sent"] != int64(1) {
		t.Fatalf("due appointment not marked sent")
	}
	// Second run: already-sent appointment is not re-sent.
	if got := decodeJSONMap(t, runRemindersJob()); got["sent"] != float64(0) || got["processed"] != float64(0) {
		t.Fatalf("second run re-sent: %v", got)
	}
}

func TestRemindersJobKeepsFailedDeliveryRetryable(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	f.seedUser(7, "creator@example.com")
	f.seedAppointment(2000, 10, "2026-01-15 13:00:00", "2026-01-15 14:00:00")
	f.appointments[0]["notify_time"] = "2026-01-15 11:45:00"
	f.appointments[0]["create_by"] = int64(7)
	f.failEmail["creator@example.com"] = true
	installFake(t, f)

	if got := decodeJSONMap(t, runRemindersJob()); got["sent"] != float64(0) {
		t.Fatalf("failed delivery counted as sent: %v", got)
	}
	if f.appointments[0]["notify_sent"] != int64(0) {
		t.Fatalf("failed delivery marked sent")
	}
	delete(f.failEmail, "creator@example.com")
	if got := decodeJSONMap(t, runRemindersJob()); got["sent"] != float64(1) {
		t.Fatalf("retry after failure did not send: %v", got)
	}
	if r := decodeJSONMap(t, handleRunRemindersAPI(map[string]any{})); r["status"] != float64(403) {
		t.Fatalf("non-admin reminders API: got %v, want 403", r)
	}
}

// Regression: most agents' logins are not email addresses (e.g. "nigel");
// their address lives in the UserEmail preference. Resolving recipients
// from users.login alone sent no reminder and left notify_sent unset
// forever, even though the scheduler ran the job on time.
func TestRemindersJobResolvesUserEmailPreference(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	f.seedUser(7, "nigel")
	f.seedUserEmail(7, "nigel@gotrs.demo.example")
	f.seedAppointment(2000, 10, "2026-01-15 13:00:00", "2026-01-15 14:00:00")
	f.appointments[0]["notify_time"] = "2026-01-15 11:45:00"
	f.appointments[0]["create_by"] = int64(7)
	f.appointments[0]["title"] = "Merry Xmas!"
	installFake(t, f)

	got := decodeJSONMap(t, runRemindersJob())
	if got["processed"] != float64(1) || got["sent"] != float64(1) {
		t.Fatalf("reminders run: %v, want processed=1 sent=1", got)
	}
	if len(f.emails) != 1 || f.emails[0].to != "nigel@gotrs.demo.example" {
		t.Fatalf("reminder not sent to UserEmail preference address: %+v", f.emails)
	}
	if f.appointments[0]["notify_sent"] != int64(1) {
		t.Fatalf("due appointment not marked sent")
	}
}

// Push-only delivery (no email addresses resolvable) still marks the
// reminder sent, with the email subject/body as the push payload.
func TestRemindersJobPushOnlyMarksSent(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	f.seedUser(7, "nigel") // login is not an email: no email channel
	f.seedAppointment(2000, 10, "2026-01-15 13:00:00", "2026-01-15 14:00:00")
	f.appointments[0]["notify_time"] = "2026-01-15 11:45:00"
	f.appointments[0]["create_by"] = int64(7)
	f.appointments[0]["title"] = "Call"
	f.pushResult = 2
	installFake(t, f)

	got := decodeJSONMap(t, runRemindersJob())
	if got["processed"] != float64(1) || got["sent"] != float64(2) {
		t.Fatalf("push-only run: %v, want processed=1 sent=2", got)
	}
	if len(f.emails) != 0 || len(f.pushCalls) != 1 {
		t.Fatalf("emails=%d pushCalls=%d, want 0 emails and 1 push", len(f.emails), len(f.pushCalls))
	}
	if len(f.pushCalls[0].userIDs) != 1 || f.pushCalls[0].userIDs[0] != 7 {
		t.Fatalf("push recipients = %v, want [7]", f.pushCalls[0].userIDs)
	}
	if f.pushCalls[0].title != "Reminder: Call (2026-01-15 13:00:00)" || !strings.Contains(f.pushCalls[0].body, "Calendar: Support") {
		t.Fatalf("push payload mismatch: %+v", f.pushCalls[0])
	}
	if f.appointments[0]["notify_sent"] != int64(1) {
		t.Fatalf("push-only delivery did not mark sent")
	}
}

// Email failure + push success still marks sent; push error does not
// block email, and both failing leaves notify_sent unset for retry.
func TestRemindersJobPushAndEmailFailureSemantics(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	f.seedUser(7, "creator@example.com")
	f.seedAppointment(2000, 10, "2026-01-15 13:00:00", "2026-01-15 14:00:00")
	f.appointments[0]["notify_time"] = "2026-01-15 11:45:00"
	f.appointments[0]["create_by"] = int64(7)
	f.failEmail["creator@example.com"] = true
	f.pushResult = 1
	installFake(t, f)

	if got := decodeJSONMap(t, runRemindersJob()); got["sent"] != float64(1) {
		t.Fatalf("email-fail/push-ok run: %v, want sent=1", got)
	}
	if f.appointments[0]["notify_sent"] != int64(1) {
		t.Fatalf("push success did not mark sent despite email failure")
	}

	// Both channels failing: stays retryable.
	f2 := newFakeHost()
	f2.seedCalendar(10, "Support", 1, 7, "")
	f2.seedUser(7, "creator@example.com")
	f2.seedAppointment(2000, 10, "2026-01-15 13:00:00", "2026-01-15 14:00:00")
	f2.appointments[0]["notify_time"] = "2026-01-15 11:45:00"
	f2.appointments[0]["create_by"] = int64(7)
	f2.failEmail["creator@example.com"] = true
	f2.pushErr = errors.New("push host unavailable")
	installFake(t, f2)
	if got := decodeJSONMap(t, runRemindersJob()); got["sent"] != float64(0) {
		t.Fatalf("both-fail run: %v, want sent=0", got)
	}
	if f2.appointments[0]["notify_sent"] != int64(0) {
		t.Fatalf("both-fail run marked sent")
	}
	// Push error alone must not block email.
	f2.pushErr = nil
	if got := decodeJSONMap(t, runRemindersJob()); got["sent"] != float64(0) {
		t.Fatalf("email still failing: %v", got)
	}
	delete(f2.failEmail, "creator@example.com")
	f2.pushErr = errors.New("push host unavailable")
	if got := decodeJSONMap(t, runRemindersJob()); got["sent"] != float64(1) || len(f2.emails) != 1 {
		t.Fatalf("push error blocked email: %v emails=%d", got, len(f2.emails))
	}
}

func seedDueReminder(t *testing.T, f *fakeHost) {
	t.Helper()
	f.seedCalendar(10, "Support", 1, 7, "")
	f.seedUser(7, "creator@example.com")
	f.seedAppointment(2000, 10, "2026-01-15 13:00:00", "2026-01-15 14:00:00")
	f.appointments[0]["notify_time"] = "2026-01-15 11:45:00"
	f.appointments[0]["create_by"] = int64(7)
	f.appointments[0]["title"] = "Call"
}

func TestRemindersJobDefaultsBothChannelsOn(t *testing.T) {
	f := newFakeHost()
	seedDueReminder(t, f)
	f.pushResult = 1
	installFake(t, f)
	if got := decodeJSONMap(t, runRemindersJob()); got["sent"] != float64(2) {
		t.Fatalf("defaults run: %v, want sent=2 (email+push)", got)
	}
	if len(f.emails) != 1 || len(f.pushCalls) != 1 {
		t.Fatalf("defaults: emails=%d pushCalls=%d, want 1 each", len(f.emails), len(f.pushCalls))
	}
}

func TestRemindersJobEmailOffPushStillFires(t *testing.T) {
	f := newFakeHost()
	seedDueReminder(t, f)
	f.seedNotificationPref(7, "NotificationEmail", "0")
	f.pushResult = 1
	installFake(t, f)
	if got := decodeJSONMap(t, runRemindersJob()); got["sent"] != float64(1) {
		t.Fatalf("email-off run: %v, want sent=1 (push only)", got)
	}
	if len(f.emails) != 0 || len(f.pushCalls) != 1 {
		t.Fatalf("email-off: emails=%d pushCalls=%d, want 0 emails, 1 push", len(f.emails), len(f.pushCalls))
	}
	if f.appointments[0]["notify_sent"] != int64(1) {
		t.Fatalf("email-off push delivery did not mark sent")
	}
}

func TestRemindersJobPushOffEmailStillFires(t *testing.T) {
	f := newFakeHost()
	seedDueReminder(t, f)
	f.seedNotificationPref(7, "NotificationPush", "0")
	f.pushResult = 1
	installFake(t, f)
	if got := decodeJSONMap(t, runRemindersJob()); got["sent"] != float64(1) {
		t.Fatalf("push-off run: %v, want sent=1 (email only)", got)
	}
	if len(f.emails) != 1 || len(f.pushCalls) != 0 {
		t.Fatalf("push-off: emails=%d pushCalls=%d, want 1 email, 0 push", len(f.emails), len(f.pushCalls))
	}
	if f.appointments[0]["notify_sent"] != int64(1) {
		t.Fatalf("push-off email delivery did not mark sent")
	}
}

func TestRemindersJobBothChannelsOffMarksSentWithoutDelivery(t *testing.T) {
	f := newFakeHost()
	seedDueReminder(t, f)
	f.seedNotificationPref(7, "NotificationEmail", "0")
	f.seedNotificationPref(7, "NotificationPush", "0")
	f.seedNotificationPref(7, "RemindersEnabled", "0")
	f.pushResult = 1
	f.inAppResult = 1
	installFake(t, f)
	if got := decodeJSONMap(t, runRemindersJob()); got["processed"] != float64(1) || got["sent"] != float64(0) {
		t.Fatalf("all-off run: %v, want processed=1 sent=0", got)
	}
	if len(f.emails) != 0 || len(f.pushCalls) != 0 || len(f.inAppCalls) != 0 {
		t.Fatalf("all-off: emails=%d pushCalls=%d inAppCalls=%d, want no delivery attempts", len(f.emails), len(f.pushCalls), len(f.inAppCalls))
	}
	if f.appointments[0]["notify_sent"] != int64(1) {
		t.Fatalf("all-off appointment left retryable forever")
	}
	if got := decodeJSONMap(t, runRemindersJob()); got["processed"] != float64(0) {
		t.Fatalf("all-off appointment retried: %v", got)
	}
}

func TestRemindersJobInAppOnlyWhenEmailAndPushOff(t *testing.T) {
	f := newFakeHost()
	seedDueReminder(t, f)
	f.seedNotificationPref(7, "NotificationEmail", "0")
	f.seedNotificationPref(7, "NotificationPush", "0")
	f.pushResult = 1
	f.inAppResult = 1
	installFake(t, f)
	if got := decodeJSONMap(t, runRemindersJob()); got["sent"] != float64(1) {
		t.Fatalf("in-app-only run: %v, want sent=1", got)
	}
	if len(f.emails) != 0 || len(f.pushCalls) != 0 || len(f.inAppCalls) != 1 {
		t.Fatalf("in-app-only: emails=%d pushCalls=%d inAppCalls=%d, want 0/0/1", len(f.emails), len(f.pushCalls), len(f.inAppCalls))
	}
	if f.appointments[0]["notify_sent"] != int64(1) {
		t.Fatalf("in-app-only delivery did not mark sent")
	}
}

func TestRemindersJobInAppOffPushStillFires(t *testing.T) {
	f := newFakeHost()
	seedDueReminder(t, f)
	f.seedNotificationPref(7, "NotificationEmail", "0")
	f.seedNotificationPref(7, "RemindersEnabled", "0")
	f.pushResult = 1
	f.inAppResult = 1
	installFake(t, f)
	if got := decodeJSONMap(t, runRemindersJob()); got["sent"] != float64(1) {
		t.Fatalf("in-app-off run: %v, want sent=1 (push only)", got)
	}
	if len(f.emails) != 0 || len(f.pushCalls) != 1 || len(f.inAppCalls) != 0 {
		t.Fatalf("in-app-off: emails=%d pushCalls=%d inAppCalls=%d, want 0/1/0", len(f.emails), len(f.pushCalls), len(f.inAppCalls))
	}
	if f.appointments[0]["notify_sent"] != int64(1) {
		t.Fatalf("in-app-off push delivery did not mark sent")
	}
}

func TestRemindersJobPerRecipientPrefs(t *testing.T) {
	f := newFakeHost()
	seedDueReminder(t, f)
	f.seedUser(2, "owner@example.com")
	f.appointments[0]["resource_id"] = "2"
	f.seedNotificationPref(7, "NotificationEmail", "0") // creator: push only
	f.seedNotificationPref(7, "RemindersEnabled", "0")
	f.seedNotificationPref(2, "NotificationPush", "0") // resource: email + in-app
	f.pushResult = 1
	f.inAppResult = 1
	installFake(t, f)
	if got := decodeJSONMap(t, runRemindersJob()); got["sent"] != float64(3) {
		t.Fatalf("per-recipient run: %v, want sent=3", got)
	}
	if len(f.emails) != 1 || f.emails[0].to != "owner@example.com" {
		t.Fatalf("per-recipient emails: %+v, want only owner@example.com", f.emails)
	}
	if len(f.pushCalls) != 1 || len(f.pushCalls[0].userIDs) != 1 || f.pushCalls[0].userIDs[0] != 7 {
		t.Fatalf("per-recipient push: %+v, want only user 7", f.pushCalls)
	}
	if len(f.inAppCalls) != 1 || len(f.inAppCalls[0].userIDs) != 1 || f.inAppCalls[0].userIDs[0] != 2 {
		t.Fatalf("per-recipient in-app: %+v, want only user 2", f.inAppCalls)
	}
}

func TestRemindersJobPrefChangeTakesEffectNextRun(t *testing.T) {
	f := newFakeHost()
	seedDueReminder(t, f)
	// Email off, push failing: nothing delivered, stays retryable.
	f.seedNotificationPref(7, "NotificationEmail", "0")
	f.pushErr = errors.New("push host unavailable")
	installFake(t, f)
	if got := decodeJSONMap(t, runRemindersJob()); got["sent"] != float64(0) {
		t.Fatalf("first run: %v, want sent=0", got)
	}
	if f.appointments[0]["notify_sent"] != int64(0) {
		t.Fatalf("first run marked sent despite no delivery")
	}
	// User flips email on and push off: next run must use new values.
	f.seedNotificationPref(7, "NotificationEmail", "1")
	f.seedNotificationPref(7, "NotificationPush", "0")
	if got := decodeJSONMap(t, runRemindersJob()); got["sent"] != float64(1) || len(f.emails) != 1 {
		t.Fatalf("second run after pref change: %v emails=%d, want sent=1 email", got, len(f.emails))
	}
	if f.appointments[0]["notify_sent"] != int64(1) {
		t.Fatalf("second run did not mark sent")
	}
}

func TestEscalationSyncCreatesUpdatesAndRemoves(t *testing.T) {
	f := newFakeHost()
	epoch := time.Date(2026, 1, 20, 9, 0, 0, 0, time.UTC).Unix()
	epoch2 := time.Date(2026, 1, 21, 9, 0, 0, 0, time.UTC).Unix()
	f.seedCalendar(10, "Esc", 1, 7, `{"escalation_rules":[{"id":"r1","escalation_field":"escalation_time","title_template":"[{tn}] {title}","duration_minutes":30,"notify_before_minutes":15}]}`)
	f.seedTicket(501, 3, map[string]int64{"escalation_time": epoch})
	f.seedTicket(502, 3, map[string]int64{"escalation_time": epoch2})
	f.seedTicket(503, 99, map[string]int64{"escalation_time": epoch}) // other queue: still in scope (no queue filter on rule)
	f.seedTicket(504, 3, map[string]int64{})                          // no escalation: ignored
	installFake(t, f)

	_, rec, _, _, _ := checkCalendarAccess(10, 7, false)
	upserted, removed, err := syncCalendarEscalations(rec, 7)
	if err != nil || upserted != 3 || removed != 0 {
		t.Fatalf("first sync: upserted=%d removed=%d err=%v, want 3/0", upserted, removed, err)
	}
	if len(f.links) != 3 {
		t.Fatalf("created %d links, want 3", len(f.links))
	}
	var created map[string]any
	for _, a := range f.appointments {
		if asInt64(a["unique_id"]) == 0 && asString(a["unique_id"]) == "gf-esc-10-501-r1" {
			created = a
		}
	}
	if created == nil {
		t.Fatalf("escalation appointment for ticket 501 missing: %v", f.appointments)
	}
	if created["title"] != "[501] Ticket 501" || created["start_time"] != "2026-01-20 11:00:00" || created["end_time"] != "2026-01-20 11:30:00" {
		t.Fatalf("escalation appointment wrong (start should be epoch in server zone): %v", created)
	}
	if created["notify_time"] != "2026-01-20 10:45:00" || created["resource_id"] != "2" {
		t.Fatalf("escalation notify/resource wrong: %v", created)
	}

	// Second sync updates in place, no duplicates.
	upserted, removed, err = syncCalendarEscalations(rec, 7)
	if err != nil || upserted != 3 || removed != 0 || len(f.appointments) != 3 || len(f.links) != 3 {
		t.Fatalf("second sync: upserted=%d removed=%d err=%v appts=%d links=%d", upserted, removed, err, len(f.appointments), len(f.links))
	}

	// Ticket 501's escalation clears: its appointment+link are removed.
	for _, tk := range f.tickets {
		if asInt64(tk["id"]) == 501 {
			tk["escalation_time"] = int64(0)
		}
	}
	upserted, removed, err = syncCalendarEscalations(rec, 7)
	if err != nil || upserted != 2 || removed != 1 {
		t.Fatalf("cleanup sync: upserted=%d removed=%d err=%v, want 2/1", upserted, removed, err)
	}
	if len(f.appointments) != 2 || len(f.links) != 2 {
		t.Fatalf("after removal: appts=%d links=%d, want 2/2", len(f.appointments), len(f.links))
	}
}

func TestEscalationSyncQueueFilterAndBadField(t *testing.T) {
	f := newFakeHost()
	epoch := time.Date(2026, 1, 20, 9, 0, 0, 0, time.UTC).Unix()
	f.seedCalendar(10, "Esc", 1, 7, `{"escalation_rules":[{"id":"q","escalation_field":"escalation_response_time","queue_ids":[3],"duration_minutes":60},{"id":"bad","escalation_field":"id","duration_minutes":30}]}`)
	f.seedTicket(601, 3, map[string]int64{"escalation_response_time": epoch})
	f.seedTicket(602, 4, map[string]int64{"escalation_response_time": epoch})
	installFake(t, f)

	_, rec, _, _, _ := checkCalendarAccess(10, 7, false)
	upserted, _, err := syncCalendarEscalations(rec, 7)
	if err != nil || upserted != 1 {
		t.Fatalf("queue-filtered sync: upserted=%d err=%v, want 1", upserted, err)
	}
	if len(f.appointments) != 1 || asString(f.appointments[0]["title"]) != "[Response SLA] #601: Ticket 601" {
		t.Fatalf("wrong escalation appointment: %v", f.appointments)
	}
}

func TestRemindersJobDispatchesInAppAndCalendarPushURL(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(1, "Fictus", 1, 2, "{}")
	f.seedAppointment(42, 1, "2026-01-15 12:15:00", "2026-01-15 12:45:00")
	f.appointments[0]["title"] = "Boxing Day Sync"
	f.appointments[0]["create_by"] = int64(2)
	f.appointments[0]["location"] = "Room A"
	f.appointments[0]["notify_time"] = "2026-01-15 12:00:00"
	f.appointments[0]["notify_template"] = "15m"
	f.appointments[0]["notify_custom_unit_count"] = int64(15)
	// No email and no VAPID subscriptions: in-app delivery alone must still deliver and mark sent.
	f.pushResult = 0
	f.inAppResult = 1
	installFake(t, f)

	got := decodeJSONMap(t, runRemindersJob())
	if asInt(got["processed"]) != 1 || asInt(got["sent"]) != 1 {
		t.Fatalf("reminders run = %v, want processed=1 sent=1", got)
	}
	if len(f.pushCalls) != 1 || f.pushCalls[0].url != "/calendar" {
		t.Fatalf("pushCalls = %+v, want 1 call with url=/calendar", f.pushCalls)
	}
	if len(f.inAppCalls) != 1 {
		t.Fatalf("inAppCalls = %+v, want 1 call", f.inAppCalls)
	}
	ic := f.inAppCalls[0]
	if ic.appointmentID != 42 || ic.title != "Boxing Day Sync" || ic.calendarName != "Fictus" || ic.location != "Room A" || ic.url != "/calendar" {
		t.Fatalf("unexpected in-app call: %+v", ic)
	}
	if asInt(f.appointments[0]["notify_sent"]) != 1 {
		t.Fatalf("notify_sent = %v, want 1", f.appointments[0]["notify_sent"])
	}
}

func TestBuildReminderEmailSanitizesCRLFInSubject(t *testing.T) {
	subject, body := buildReminderEmail(map[string]any{
		"title":         "Urgent\r\nBcc: attacker@example.com\nLine3",
		"calendar_name": "Support",
		"start_time":    "2026-01-20 09:00:00",
	}, testLoc)
	if strings.ContainsAny(subject, "\r\n") {
		t.Fatalf("subject contains CR/LF header injection: %q", subject)
	}
	if !strings.Contains(subject, "Urgent") || !strings.Contains(subject, "2026-01-20 09:00:00") {
		t.Fatalf("unexpected sanitized subject: %q", subject)
	}
	if !strings.Contains(body, "Calendar: Support") {
		t.Fatalf("unexpected body: %q", body)
	}
}

type dupReminderHost struct {
	*fakeHost
}

func (d *dupReminderHost) Query(query string, args ...any) ([]map[string]any, error) {
	rows, err := d.fakeHost.Query(query, args...) // sql-converted: in-memory fakeHost wrapper for WASM plugin test
	if err != nil {
		return nil, err
	}
	q := strings.Join(strings.Fields(query), " ")
	if strings.Contains(q, "SELECT a.id, a.calendar_id, a.title") && len(rows) == 1 {
		// Simulate an appointment joined to two ticket links with different ticket owners.
		first := copyRow(rows[0])
		first["ticket_owner_id"] = int64(2)
		second := copyRow(rows[0])
		second["ticket_owner_id"] = int64(3)
		return []map[string]any{first, second}, nil
	}
	return rows, nil
}

func TestRemindersJobDeduplicatesMultiTicketAppointment(t *testing.T) {
	f := newFakeHost()
	f.seedCalendar(10, "Support", 1, 7, "")
	f.seedUser(7, "creator@example.com")
	f.seedUser(2, "owner1@example.com")
	f.seedUser(3, "owner2@example.com")
	f.seedAppointment(2000, 10, "2026-01-15 13:00:00", "2026-01-15 14:00:00")
	f.appointments[0]["notify_time"] = "2026-01-15 11:45:00"
	f.appointments[0]["create_by"] = int64(7)
	f.appointments[0]["title"] = "Multi-Ticket Call"
	f.pushResult = 1
	f.inAppResult = 1

	prevHost, prevLoc, prevEnsured := host, cachedServerLoc, notifySentColumnEnsured
	host, cachedServerLoc, notifySentColumnEnsured = &dupReminderHost{fakeHost: f}, nil, false
	t.Cleanup(func() {
		host, cachedServerLoc, notifySentColumnEnsured = prevHost, prevLoc, prevEnsured
	})

	got := decodeJSONMap(t, runRemindersJob())
	if got["processed"] != float64(1) {
		t.Fatalf("processed = %v, want 1 deduplicated appointment", got["processed"])
	}
	if len(f.emails) != 3 {
		t.Fatalf("sent %d emails, want 3 (one each for creator + 2 ticket owners, no duplicates): %+v", len(f.emails), f.emails)
	}
	if len(f.pushCalls) != 1 || len(f.pushCalls[0].userIDs) != 3 {
		t.Fatalf("pushCalls = %+v, want 1 call with 3 unique userIDs", f.pushCalls)
	}
	if len(f.inAppCalls) != 1 || len(f.inAppCalls[0].userIDs) != 3 {
		t.Fatalf("inAppCalls = %+v, want 1 call with 3 unique userIDs", f.inAppCalls)
	}
	if asInt(f.appointments[0]["notify_sent"]) != 1 {
		t.Fatalf("notify_sent = %v, want 1", f.appointments[0]["notify_sent"])
	}
}

func TestRemindersJobNotificationPrefTrimsWhitespace(t *testing.T) {
	f := newFakeHost()
	seedDueReminder(t, f)
	f.seedNotificationPref(7, "NotificationEmail", " 0 ")
	f.seedNotificationPref(7, "NotificationPush", " 0 ")
	f.seedNotificationPref(7, "RemindersEnabled", " 0 ")
	f.pushResult = 1
	f.inAppResult = 1
	installFake(t, f)

	got := decodeJSONMap(t, runRemindersJob())
	if got["processed"] != float64(1) || got["sent"] != float64(0) {
		t.Fatalf("trimmed-0 prefs run: %v, want processed=1 sent=0", got)
	}
	if len(f.emails) != 0 || len(f.pushCalls) != 0 || len(f.inAppCalls) != 0 {
		t.Fatalf("expected zero deliveries when all prefs are whitespace-padded 0")
	}
	if asInt(f.appointments[0]["notify_sent"]) != 1 {
		t.Fatalf("notify_sent = %v, want 1", f.appointments[0]["notify_sent"])
	}
}
