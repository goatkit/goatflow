package main

import (
	"strings"
	"testing"
	"time"
)

func TestParseEscalationRulesDefaultsAndDedupe(t *testing.T) {
	args := map[string]any{"escalation_rules": []any{
		map[string]any{"escalation_field": "escalation_time"},
		map[string]any{"escalation_field": "escalation_time", "id": "dup", "duration_minutes": int64(45), "notify_before_minutes": int64(-5)},
		map[string]any{"escalation_field": "escalation_update_time", "id": "dup", "queue_ids": []any{int64(3), "4"}},
		"not-an-object",
	}}
	rules, errMsg := parseEscalationRules(args, 10)
	if errMsg != "" || len(rules) != 3 {
		t.Fatalf("got %d rules err=%q, want 3", len(rules), errMsg)
	}
	if rules[0].ID != "rule-10-1" || rules[0].DurationMinutes != 30 || rules[0].NotifyBeforeMinutes != 0 {
		t.Fatalf("defaults wrong: %+v", rules[0])
	}
	if rules[1].ID != "dup" || rules[2].ID != "dup-2" {
		t.Fatalf("dedupe wrong: %q, %q", rules[1].ID, rules[2].ID)
	}
	if rules[1].NotifyBeforeMinutes != 0 || rules[2].DurationMinutes != 30 {
		t.Fatalf("clamping wrong: %+v %+v", rules[1], rules[2])
	}
	if len(rules[2].QueueIDs) != 2 || rules[2].QueueIDs[1] != 4 {
		t.Fatalf("queue_ids wrong: %v", rules[2].QueueIDs)
	}
	if _, errMsg := parseEscalationRules(map[string]any{"escalation_rules": []any{
		map[string]any{"escalation_field": "escalation_foo"},
	}}, 1); errMsg == "" {
		t.Fatalf("invalid field accepted")
	}
	if rules, errMsg := parseEscalationRules(map[string]any{}, 1); errMsg != "" || len(rules) != 0 {
		t.Fatalf("missing key: rules=%v err=%q", rules, errMsg)
	}
}

func TestParseShareGrantsDropsInvalid(t *testing.T) {
	users, groups := parseShareGrants(map[string]any{
		"shared_users": []any{
			map[string]any{"user_id": int64(5), "permission": " RO "},
			map[string]any{"user_id": int64(0), "permission": "rw"},
			map[string]any{"user_id": int64(6), "permission": "admin"},
			42,
		},
		"shared_groups": []any{
			map[string]any{"group_id": int64(2), "permission": "rw"},
			map[string]any{"group_id": int64(-1), "permission": "rw"},
		},
	})
	if len(users) != 1 || users[0] != (shareGrant{UserID: 5, Permission: "ro"}) {
		t.Fatalf("users wrong: %+v", users)
	}
	if len(groups) != 1 || groups[0] != (groupShareGrant{GroupID: 2, Permission: "rw"}) {
		t.Fatalf("groups wrong: %+v", groups)
	}
}

func TestValidateAndMergeExcludedDate(t *testing.T) {
	if _, err := validateExcludeDate("2026-01-05"); err != "" {
		t.Fatalf("valid date rejected: %q", err)
	}
	if _, err := validateExcludeDate("2026-01-05T09:00"); err != "" {
		t.Fatalf("datetime form should reduce to date: %q", err)
	}
	for _, bad := range []string{"", "2026-1-5", "2026-13-01", "2026-02-30", "not-a-date-"} {
		if _, err := validateExcludeDate(bad); err == "" {
			t.Fatalf("bad date %q accepted", bad)
		}
	}
	if got := mergeExcludedDate("2026-01-12, 2026-01-05", "2026-01-05"); got != "2026-01-05,2026-01-12" {
		t.Fatalf("merge dedupe/sort wrong: %q", got)
	}
	if got := mergeExcludedDate("", "2026-01-05"); got != "2026-01-05" {
		t.Fatalf("merge empty wrong: %q", got)
	}
}

func TestReminderRecipientsAndEmail(t *testing.T) {
	row := map[string]any{
		"create_by": int64(7), "ticket_owner_id": int64(2), "resource_id": "2,3,7",
		"title": "Call", "calendar_name": "Support", "start_time": "2026-01-15 13:00:00",
		"location": "Room", "ticket_number": "42",
	}
	ids := reminderRecipientsFor(row)
	if len(ids) != 3 || !ids[7] || !ids[2] || !ids[3] {
		t.Fatalf("recipients wrong: %v", ids)
	}
	subject, body := buildReminderEmail(row, testLoc)
	if subject != "Reminder: Call (2026-01-15 13:00:00)" {
		t.Fatalf("subject wrong: %q", subject)
	}
	for _, want := range []string{"Appointment: Call", "Calendar: Support", "Starts: 2026-01-15 13:00:00", "Location: Room", "Linked Ticket: #42"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body missing %q:\n%s", want, body)
		}
	}
	// Missing optional fields are omitted, not rendered empty.
	_, body = buildReminderEmail(map[string]any{"title": "X", "start_time": "2026-01-15T09:00:00"}, testLoc)
	if strings.Contains(body, "Location") || strings.Contains(body, "Linked Ticket") {
		t.Fatalf("optional lines rendered without values:\n%s", body)
	}
}

func TestRenderWidgetHTMLEscapesAndCaps(t *testing.T) {
	items := make([]appointmentItem, 0, 7)
	for i := range 7 {
		items = append(items, appointmentItem{
			ID: int64(i + 1), Title: "<b>Title</b>", StartTime: "2026-01-15T09:00:00",
			CalendarColor: "javascript:x", TicketID: 42, TicketNumber: `1"><script>`,
		})
	}
	htmlOut := renderWidgetHTML(items)
	if strings.Count(htmlOut, "flex items-center justify-between") != 5 {
		t.Fatalf("widget should cap at 5 rows:\n%s", htmlOut)
	}
	for _, bad := range []string{"<b>Title</b>", "javascript:x", `<script>`} {
		if strings.Contains(htmlOut, bad) {
			t.Fatalf("unescaped value %q in widget HTML", bad)
		}
	}
	if !strings.Contains(htmlOut, "/ticket/42") || !strings.Contains(htmlOut, "2026-01-15 09:00:00") {
		t.Fatalf("widget missing ticket link or wall time:\n%s", htmlOut)
	}
	if !strings.Contains(renderWidgetHTML(nil), "No upcoming appointments") {
		t.Fatalf("empty widget missing empty state")
	}
}

func TestSubscriptionAuthorized(t *testing.T) {
	row := map[string]any{"valid_id": int64(1), "salt_string": "abc123"}
	if !subscriptionAuthorized(row, "abc123") || subscriptionAuthorized(row, "abc124") ||
		subscriptionAuthorized(row, "") || subscriptionAuthorized(nil, "abc123") {
		t.Fatalf("token gate wrong")
	}
	row["valid_id"] = int64(0)
	if subscriptionAuthorized(row, "abc123") {
		t.Fatalf("invalid calendar authorised")
	}
	row["valid_id"] = int64(1)
	row["salt_string"] = ""
	if subscriptionAuthorized(row, "") {
		t.Fatalf("empty salt authorised")
	}
}

func TestEscalationTitleAndWindow(t *testing.T) {
	rule := escalationRule{TitleTemplate: "Esc {tn} / {title}", DurationMinutes: 45, NotifyBeforeMinutes: 15}
	if got := escalationTitle(rule, "Escalation", "501", "Login broken"); got != "Esc 501 / Login broken" {
		t.Fatalf("template title wrong: %q", got)
	}
	plain := escalationRule{DurationMinutes: 30}
	if got := escalationTitle(plain, "Response SLA", "7", "X"); got != "[Response SLA] #7: X" {
		t.Fatalf("default title wrong: %q", got)
	}
	if got := escalationTitle(plain, "Escalation", strings.Repeat("a", 300), "t"); len([]rune(got)) > 255 {
		t.Fatalf("title not truncated: %d runes", len([]rune(got)))
	}
	epoch := time.Date(2026, 1, 20, 9, 0, 0, 0, time.UTC).Unix()
	start, end, notifyTime, notifyTpl := escalationWindow(rule, epoch, testLoc)
	if start.Format("2006-01-02 15:04:05") != "2026-01-20 11:00:00" ||
		end.Format("2006-01-02 15:04:05") != "2026-01-20 11:45:00" ||
		notifyTime != "2026-01-20 10:45:00" || notifyTpl != "15m" {
		t.Fatalf("window wrong: start=%v end=%v notify=%v tpl=%v", start, end, notifyTime, notifyTpl)
	}
	_, _, nt, tpl := escalationWindow(escalationRule{DurationMinutes: 30}, epoch, testLoc)
	if nt != nil || tpl != nil {
		t.Fatalf("no-notify rule produced notify args: %v %v", nt, tpl)
	}
}
