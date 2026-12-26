package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"
)

var fakeNow = time.Date(2026, 1, 15, 12, 0, 0, 0, testLoc)

type sentEmail struct {
	to, subject, body string
	html              bool
}

type sentPush struct {
	userIDs     []int64
	title, body string
	url         string
	delivered   int
}

type execCall struct {
	query string
	args  []any
}

// fakeHost is an in-memory calendarHost: just enough of the GoatFlow
// schema for the handler flows under test. Queries are dispatched on
// the SQL text the handlers issue; anything unrecognised fails the
// test so a handler change cannot silently pass against a stub.
type sentInApp struct {
	userIDs       []int64
	appointmentID int64
	title         string
	calendarName  string
	location      string
	startTime     string
	url           string
	delivered     int
}

type fakeHost struct {
	now          time.Time
	calendars    []map[string]any
	appointments []map[string]any
	links        []map[string]any
	permRows     map[int64][]map[string]any // userID -> group_user/group_role rows
	tickets      []map[string]any
	users        []map[string]any
	userEmails   map[int64]string  // userID -> UserEmail preference
	notifPrefs   map[string]string // "userID|preferences_key" -> "1"/"0"
	groups       []map[string]any
	queues       []map[string]any

	nextCalID  int64
	nextApptID int64
	emails     []sentEmail
	failEmail  map[string]bool
	pushCalls   []sentPush
	pushResult  int // delivered count returned by SendPushNotification
	pushErr     error
	inAppCalls  []sentInApp
	inAppResult int // delivered count returned by SendInAppReminder
	inAppErr    error
	execCalls  []execCall
}

func newFakeHost() *fakeHost {
	return &fakeHost{
		now:        fakeNow,
		permRows:   map[int64][]map[string]any{},
		userEmails: map[int64]string{},
		notifPrefs: map[string]string{},
		failEmail:  map[string]bool{},
		nextCalID:  100,
		nextApptID: 1000,
	}
}

func installFake(t *testing.T, f *fakeHost) {
	t.Helper()
	prevHost, prevLoc, prevEnsured := host, cachedServerLoc, notifySentColumnEnsured
	host, cachedServerLoc, notifySentColumnEnsured = f, nil, false
	t.Cleanup(func() {
		host, cachedServerLoc, notifySentColumnEnsured = prevHost, prevLoc, prevEnsured
	})
}

func (f *fakeHost) Now() time.Time     { return f.now }
func (f *fakeHost) Log(uint32, string) {}
func (f *fakeHost) SendEmail(to, subject, body string, html bool) error {
	if f.failEmail[to] {
		return errors.New("smtp unavailable")
	}
	f.emails = append(f.emails, sentEmail{to, subject, body, html})
	return nil
}

func (f *fakeHost) SendPushNotification(userIDs []int64, title, body, url string) (int, error) {
	if f.pushErr != nil {
		return 0, f.pushErr
	}
	f.pushCalls = append(f.pushCalls, sentPush{userIDs: append([]int64(nil), userIDs...), title: title, body: body, url: url, delivered: f.pushResult})
	return f.pushResult, nil
}

func (f *fakeHost) SendInAppReminder(userIDs []int64, appointmentID int64, title, calendarName, location, startTime, url string) (int, error) {
	if f.inAppErr != nil {
		return 0, f.inAppErr
	}
	f.inAppCalls = append(f.inAppCalls, sentInApp{
		userIDs:       append([]int64(nil), userIDs...),
		appointmentID: appointmentID,
		title:         title,
		calendarName:  calendarName,
		location:      location,
		startTime:     startTime,
		url:           url,
		delivered:     f.inAppResult,
	})
	return f.inAppResult, nil
}

// --- seed helpers (canonical stored forms) ---

func (f *fakeHost) seedCalendar(id int64, name string, groupID, createBy int64, meta string) {
	if id >= f.nextCalID {
		f.nextCalID = id + 1
	}
	f.calendars = append(f.calendars, map[string]any{
		"id": id, "group_id": groupID, "group_name": "", "name": name,
		"salt_string": fmt.Sprintf("salt-%d", id), "color": "#3b82f6",
		"ticket_appointments": meta, "valid_id": int64(1), "create_by": createBy,
	})
}

func (f *fakeHost) seedAppointment(id int64, calID int64, start, end string) {
	if id >= f.nextApptID {
		f.nextApptID = id + 1
	}
	f.appointments = append(f.appointments, map[string]any{
		"id": id, "parent_id": nil, "calendar_id": calID, "unique_id": fmt.Sprintf("gf-appt-%d", id),
		"title": "Standup", "description": "", "location": "", "start_time": start, "end_time": end,
		"all_day": int64(0), "notify_time": nil, "notify_template": nil, "notify_custom": nil,
		"notify_sent": int64(0), "notify_custom_unit_count": int64(0), "team_id": "",
		"resource_id": "", "recurring": int64(0), "recur_type": nil, "recur_count": nil,
		"recur_interval": nil, "recur_until": nil, "recur_exclude": "", "create_by": int64(1),
	})
}

func (f *fakeHost) seedUser(id int64, login string) {
	f.users = append(f.users, map[string]any{"id": id, "login": login, "first_name": "First", "last_name": "Last", "valid_id": int64(1)})
}

// seedUserEmail records the user's UserEmail preference, the address the
// reminder job resolves when the login is not itself an email address.
func (f *fakeHost) seedUserEmail(id int64, email string) {
	f.userEmails[id] = email
}

// seedNotificationPref records a NotificationEmail/NotificationPush/RemindersEnabled
// preference ("1"/"0") for the user, as the profile settings save it.
func (f *fakeHost) seedNotificationPref(id int64, key, value string) {
	f.notifPrefs[fmt.Sprintf("%d|%s", id, key)] = value
}

func (f *fakeHost) seedTicket(id int64, queueID int64, esc map[string]int64) {
	row := map[string]any{
		"id": id, "tn": fmt.Sprintf("%d", id), "title": fmt.Sprintf("Ticket %d", id),
		"user_id": int64(2), "queue_id": queueID, "ticket_state_id": int64(1),
		"escalation_time": int64(0), "escalation_response_time": int64(0),
		"escalation_update_time": int64(0), "escalation_solution_time": int64(0),
	}
	for k, v := range esc {
		row[k] = v
	}
	f.tickets = append(f.tickets, row)
}

func (f *fakeHost) calendarByID(id int64) map[string]any {
	for _, c := range f.calendars {
		if asInt64(c["id"]) == id {
			return c
		}
	}
	return nil
}

func (f *fakeHost) apptByID(id int64) map[string]any {
	for _, a := range f.appointments {
		if asInt64(a["id"]) == id {
			return a
		}
	}
	return nil
}

func (f *fakeHost) calRow(c map[string]any) map[string]any {
	row := copyRow(c)
	for _, g := range f.groups {
		if asInt64(g["id"]) == asInt64(c["group_id"]) {
			row["group_name"] = asString(g["name"])
		}
	}
	return row
}

func (f *fakeHost) apptRow(a map[string]any) map[string]any {
	row := copyRow(a)
	if c := f.calendarByID(asInt64(a["calendar_id"])); c != nil {
		row["calendar_name"] = asString(c["name"])
		row["calendar_color"] = asString(c["color"])
	}
	for _, l := range f.links {
		if asInt64(l["appointment_id"]) == asInt64(a["id"]) {
			row["linked_ticket_id"] = asInt64(l["ticket_id"])
			row["ticket_appointment_rule_id"] = asString(l["rule_id"])
			for _, tk := range f.tickets {
				if asInt64(tk["id"]) == asInt64(l["ticket_id"]) {
					row["ticket_number"] = asString(tk["tn"])
					row["ticket_title"] = asString(tk["title"])
				}
			}
			break
		}
	}
	return row
}

func copyRow(r map[string]any) map[string]any {
	out := make(map[string]any, len(r))
	for k, v := range r {
		out[k] = v
	}
	return out
}

func intInArgs(v int64, args []any) bool {
	for _, a := range args {
		if asInt64(a) == v {
			return true
		}
	}
	return false
}

func (f *fakeHost) Query(query string, args ...any) ([]map[string]any, error) {
	q := strings.Join(strings.Fields(query), " ")
	switch {
	case strings.Contains(q, "SELECT group_id, permission_key FROM group_user"):
		return f.permRows[asInt64(args[0])], nil
	case strings.Contains(q, "SELECT c.id, c.group_id, g.name AS group_name"):
		if strings.Contains(q, "WHERE c.id = ?") {
			c := f.calendarByID(asInt64(args[0]))
			if c == nil {
				return nil, nil
			}
			return []map[string]any{f.calRow(c)}, nil
		}
		var out []map[string]any
		for _, c := range f.calendars {
			if asInt64(c["valid_id"]) == 1 {
				out = append(out, f.calRow(c))
			}
		}
		sort.Slice(out, func(i, j int) bool { return asString(out[i]["name"]) < asString(out[j]["name"]) })
		return out, nil
	case strings.HasPrefix(q, "SELECT a.id, a.parent_id"):
		return f.queryAppointmentSelect(q, args), nil
	case strings.Contains(q, "SELECT id FROM calendar_appointment WHERE unique_id = ?"):
		for _, a := range f.appointments {
			if asString(a["unique_id"]) == asString(args[0]) {
				return []map[string]any{{"id": a["id"]}}, nil
			}
		}
		return nil, nil
	case strings.Contains(q, "SELECT id FROM calendar WHERE salt_string = ?"):
		for _, c := range f.calendars {
			if asString(c["salt_string"]) == asString(args[0]) {
				return []map[string]any{{"id": c["id"]}}, nil
			}
		}
		return nil, nil
	case strings.Contains(q, "SELECT id FROM calendar_appointment WHERE calendar_id = ?"):
		var out []map[string]any
		for _, a := range f.appointments {
			if asInt64(a["calendar_id"]) == asInt64(args[0]) {
				out = append(out, map[string]any{"id": a["id"]})
			}
		}
		return out, nil
	case strings.Contains(q, "SELECT id, calendar_id FROM calendar_appointment WHERE id = ?"):
		a := f.apptByID(asInt64(args[0]))
		if a == nil {
			return nil, nil
		}
		return []map[string]any{{"id": a["id"], "calendar_id": a["calendar_id"]}}, nil
	case strings.Contains(q, "SELECT appointment_id FROM calendar_appointment_ticket"):
		var out []map[string]any
		for _, l := range f.links {
			if asInt64(l["calendar_id"]) == asInt64(args[0]) && asInt64(l["ticket_id"]) == asInt64(args[1]) && asString(l["rule_id"]) == asString(args[2]) {
				out = append(out, map[string]any{"appointment_id": l["appointment_id"]})
			}
		}
		return out, nil
	case strings.Contains(q, "SELECT ticket_id, appointment_id FROM calendar_appointment_ticket"):
		var out []map[string]any
		for _, l := range f.links {
			if asInt64(l["calendar_id"]) == asInt64(args[0]) && asString(l["rule_id"]) == asString(args[1]) {
				out = append(out, map[string]any{"ticket_id": l["ticket_id"], "appointment_id": l["appointment_id"]})
			}
		}
		return out, nil
	case strings.Contains(q, "SELECT t.queue_id, q.group_id FROM ticket t JOIN queue q"):
		for _, tk := range f.tickets {
			if asInt64(tk["id"]) == asInt64(args[0]) {
				gid := int64(0)
				for _, qu := range f.queues {
					if asInt64(qu["id"]) == asInt64(tk["queue_id"]) {
						gid = asInt64(qu["group_id"])
					}
				}
				return []map[string]any{{"queue_id": tk["queue_id"], "group_id": gid}}, nil
			}
		}
		return nil, nil
	case strings.Contains(q, "SELECT t.id, t.tn, t.title, t.user_id"):
		var out []map[string]any
		for _, tk := range f.tickets {
			if strings.Contains(q, "t.queue_id IN") && !intInArgs(asInt64(tk["queue_id"]), args) {
				continue
			}
			out = append(out, copyRow(tk))
		}
		return out, nil
	case strings.Contains(q, "preferences_key IN (?, ?, ?)"):
		var out []map[string]any
		keys := []string{asString(args[0]), asString(args[1]), asString(args[2])}
		for _, u := range f.users {
			if intInArgs(asInt64(u["id"]), args) && asInt64(u["valid_id"]) == 1 {
				for _, k := range keys {
					if v, ok := f.notifPrefs[fmt.Sprintf("%d|%s", asInt64(u["id"]), k)]; ok {
						out = append(out, map[string]any{"user_id": u["id"], "preferences_key": k, "preferences_value": v})
					}
				}
			}
		}
		return out, nil
	case strings.Contains(q, "SELECT user_id, preferences_value FROM user_preferences"):
		var out []map[string]any
		for _, u := range f.users {
			if intInArgs(asInt64(u["id"]), args) && asInt64(u["valid_id"]) == 1 {
				if email, ok := f.userEmails[asInt64(u["id"])]; ok {
					out = append(out, map[string]any{"user_id": u["id"], "preferences_value": email})
				}
			}
		}
		return out, nil
	case strings.Contains(q, "SELECT id, login FROM users"):
		var out []map[string]any
		for _, u := range f.users {
			if intInArgs(asInt64(u["id"]), args) && asInt64(u["valid_id"]) == 1 {
				out = append(out, map[string]any{"id": u["id"], "login": u["login"]})
			}
		}
		return out, nil
	case strings.Contains(q, "SELECT id FROM users WHERE valid_id = 1 ORDER BY id"):
		var out []map[string]any
		for _, u := range f.users {
			if asInt64(u["valid_id"]) == 1 {
				out = append(out, map[string]any{"id": u["id"]})
			}
		}
		sort.Slice(out, func(i, j int) bool { return asInt64(out[i]["id"]) < asInt64(out[j]["id"]) })
		if len(out) > 0 {
			out = out[:1]
		}
		return out, nil
	case strings.Contains(q, "SELECT id, name FROM groups WHERE valid_id = 1 ORDER BY name"):
		var out []map[string]any
		for _, g := range f.groups {
			if asInt64(g["valid_id"]) == 1 {
				out = append(out, map[string]any{"id": g["id"], "name": g["name"]})
			}
		}
		return out, nil
	case strings.Contains(q, "SELECT id FROM groups WHERE valid_id = 1 ORDER BY id"):
		var best int64
		for _, g := range f.groups {
			if asInt64(g["valid_id"]) == 1 && (best == 0 || asInt64(g["id"]) < best) {
				best = asInt64(g["id"])
			}
		}
		if best == 0 {
			return nil, nil
		}
		return []map[string]any{{"id": best}}, nil
	case strings.Contains(q, "SELECT id FROM groups WHERE name = 'users'"):
		for _, g := range f.groups {
			if asString(g["name"]) == "users" && asInt64(g["valid_id"]) == 1 {
				return []map[string]any{{"id": g["id"]}}, nil
			}
		}
		return nil, nil
	case strings.Contains(q, "login, u.first_name, u.last_name FROM users") || strings.Contains(q, "SELECT id, login, first_name, last_name FROM users"):
		var out []map[string]any
		for _, u := range f.users {
			if asInt64(u["valid_id"]) != 1 {
				continue
			}
			if strings.Contains(q, "gu.group_id IN") && !intInArgs(asInt64(u["id"]), args) && !f.userInGroups(asInt64(u["id"]), args) {
				continue
			}
			out = append(out, map[string]any{"id": u["id"], "login": u["login"], "first_name": u["first_name"], "last_name": u["last_name"]})
		}
		return out, nil
	case strings.Contains(q, "SELECT id, name, group_id FROM queue"):
		var out []map[string]any
		for _, qu := range f.queues {
			if asInt64(qu["valid_id"]) == 1 {
				out = append(out, map[string]any{"id": qu["id"], "name": qu["name"], "group_id": qu["group_id"]})
			}
		}
		return out, nil
	case strings.Contains(q, "SELECT t.id, t.tn, t.title, t.queue_id"):
		var out []map[string]any
		for _, tk := range f.tickets {
			if strings.Contains(q, "q.group_id IN") && !intInArgs(asInt64(tk["queue_id"]), args) && !f.queueInGroups(asInt64(tk["queue_id"]), args) {
				continue
			}
			out = append(out, map[string]any{"id": tk["id"], "tn": tk["tn"], "title": tk["title"], "queue_id": tk["queue_id"]})
		}
		return out, nil
	case strings.Contains(q, "SELECT a.id, a.calendar_id, a.title"):
		return f.queryReminders(asString(args[0])), nil
	}
	return nil, fmt.Errorf("fakeHost: unhandled query: %s", q)
}

func (f *fakeHost) userInGroups(userID int64, groupArgs []any) bool {
	for _, row := range f.permRows[userID] {
		if intInArgs(asInt64(row["group_id"]), groupArgs) {
			return true
		}
	}
	return false
}

func (f *fakeHost) queueInGroups(queueID int64, groupArgs []any) bool {
	for _, qu := range f.queues {
		if asInt64(qu["id"]) == queueID && intInArgs(asInt64(qu["group_id"]), groupArgs) {
			return true
		}
	}
	return false
}

func (f *fakeHost) queryAppointmentSelect(q string, args []any) []map[string]any {
	var out []map[string]any
	match := func(a map[string]any) bool {
		switch {
		case strings.Contains(q, "WHERE a.id = ?"):
			return asInt64(a["id"]) == asInt64(args[0])
		case strings.Contains(q, "WHERE a.calendar_id IN"):
			return intInArgs(asInt64(a["calendar_id"]), args)
		case strings.Contains(q, "WHERE a.calendar_id = ?"):
			return asInt64(a["calendar_id"]) == asInt64(args[0])
		case strings.Contains(q, "WHERE cat.ticket_id = ?"):
			for _, l := range f.links {
				if asInt64(l["appointment_id"]) == asInt64(a["id"]) && asInt64(l["ticket_id"]) == asInt64(args[0]) {
					return true
				}
			}
			return false
		default:
			return true
		}
	}
	for _, a := range f.appointments {
		if match(a) {
			out = append(out, f.apptRow(a))
		}
	}
	sort.Slice(out, func(i, j int) bool { return asString(out[i]["start_time"]) < asString(out[j]["start_time"]) })
	return out
}

func (f *fakeHost) queryReminders(nowStr string) []map[string]any {
	var out []map[string]any
	for _, a := range f.appointments {
		nt := asString(a["notify_time"])
		if nt == "" || nt > nowStr || asInt64(a["notify_sent"]) == 1 {
			continue
		}
		row := f.apptRow(a)
		row["calendar_name"] = row["calendar_name"]
		row["create_by"] = a["create_by"]
		row["resource_id"] = a["resource_id"]
		out = append(out, row)
	}
	return out
}

func (f *fakeHost) Exec(query string, args ...any) (int64, error) {
	f.execCalls = append(f.execCalls, execCall{query, args})
	q := strings.Join(strings.Fields(query), " ")
	switch {
	case strings.HasPrefix(q, "ALTER TABLE"):
		return 0, nil
	case strings.HasPrefix(q, "INSERT INTO calendar_appointment_ticket"):
		f.links = append(f.links, map[string]any{
			"calendar_id": asInt64(args[0]), "ticket_id": asInt64(args[1]),
			"rule_id": asString(args[2]), "appointment_id": asInt64(args[3]),
		})
		return 1, nil
	case strings.HasPrefix(q, "DELETE FROM calendar_appointment_ticket WHERE calendar_id = ?"):
		f.links = filterLinks(f.links, func(l map[string]any) bool { return asInt64(l["calendar_id"]) != asInt64(args[0]) })
		return 1, nil
	case strings.HasPrefix(q, "DELETE FROM calendar_appointment_ticket WHERE appointment_id = ?"):
		f.links = filterLinks(f.links, func(l map[string]any) bool { return asInt64(l["appointment_id"]) != asInt64(args[0]) })
		return 1, nil
	case strings.HasPrefix(q, "INSERT INTO calendar_appointment") && strings.Contains(q, "team_id"):
		id := f.nextApptID
		f.nextApptID++
		f.appointments = append(f.appointments, map[string]any{
			"id": id, "parent_id": nil, "calendar_id": asInt64(args[0]), "unique_id": asString(args[1]),
			"title": asString(args[2]), "description": asString(args[3]), "location": asString(args[4]),
			"start_time": asString(args[5]), "end_time": asString(args[6]), "all_day": args[7],
			"notify_time": args[8], "notify_template": args[9], "notify_custom": nil,
			"notify_sent": int64(0), "notify_custom_unit_count": args[10],
			"team_id": asString(args[11]), "resource_id": asString(args[12]),
			"recurring": args[13], "recur_type": args[14], "recur_count": args[15],
			"recur_interval": args[16], "recur_until": args[17], "recur_exclude": asString(args[18]),
			"create_by": asInt64(args[20]),
		})
		return 1, nil
	case strings.HasPrefix(q, "INSERT INTO calendar_appointment"):
		id := f.nextApptID
		f.nextApptID++
		f.appointments = append(f.appointments, map[string]any{
			"id": id, "parent_id": nil, "calendar_id": asInt64(args[0]), "unique_id": asString(args[1]),
			"title": asString(args[2]), "description": asString(args[3]), "location": "",
			"start_time": asString(args[4]), "end_time": asString(args[5]), "all_day": int64(0),
			"notify_time": args[6], "notify_template": args[7], "notify_custom": nil,
			"notify_sent": int64(0), "notify_custom_unit_count": args[8],
			"team_id": "", "resource_id": asString(args[9]),
			"recurring": args[12], "recur_type": nil, "recur_count": nil,
			"recur_interval": nil, "recur_until": nil, "recur_exclude": "",
			"ticket_appointment_rule_id": asString(args[10]), "create_by": asInt64(args[12]),
		})
		return 1, nil
	case strings.HasPrefix(q, "INSERT INTO calendar "):
		id := f.nextCalID
		f.nextCalID++
		f.calendars = append(f.calendars, map[string]any{
			"id": id, "group_id": asInt64(args[0]), "name": asString(args[1]),
			"salt_string": asString(args[2]), "color": asString(args[3]),
			"ticket_appointments": asString(args[4]), "valid_id": int64(1), "create_by": asInt64(args[6]),
		})
		return 1, nil
	case strings.HasPrefix(q, "UPDATE calendar SET name = ?"):
		if c := f.calendarByID(asInt64(args[5])); c != nil {
			c["name"], c["color"], c["group_id"] = asString(args[0]), asString(args[1]), asInt64(args[2])
		}
		return 1, nil
	case strings.HasPrefix(q, "UPDATE calendar SET ticket_appointments = ?"):
		if c := f.calendarByID(asInt64(args[3])); c != nil {
			c["ticket_appointments"] = asString(args[0])
		}
		return 1, nil
	case strings.HasPrefix(q, "UPDATE calendar SET salt_string = ?"):
		if c := f.calendarByID(asInt64(args[3])); c != nil {
			c["salt_string"] = asString(args[0])
		}
		return 1, nil
	case strings.HasPrefix(q, "UPDATE calendar_appointment SET parent_id = NULL WHERE parent_id IN"):
		for _, a := range f.appointments {
			if intInArgs(asInt64(a["id"]), args) {
				// no-op: parent_id tracked only on children below
			}
		}
		for _, a := range f.appointments {
			if a["parent_id"] != nil && intInArgs(asInt64(a["parent_id"]), args) {
				a["parent_id"] = nil
			}
		}
		return 1, nil
	case strings.HasPrefix(q, "UPDATE calendar_appointment SET parent_id = NULL WHERE parent_id = ?"):
		for _, a := range f.appointments {
			if a["parent_id"] != nil && asInt64(a["parent_id"]) == asInt64(args[0]) {
				a["parent_id"] = nil
			}
		}
		return 1, nil
	case strings.HasPrefix(q, "DELETE FROM calendar_appointment WHERE calendar_id = ?"):
		var kept []map[string]any
		for _, a := range f.appointments {
			if asInt64(a["calendar_id"]) != asInt64(args[0]) {
				kept = append(kept, a)
			}
		}
		f.appointments = kept
		return 1, nil
	case strings.HasPrefix(q, "DELETE FROM calendar_appointment WHERE id = ?"):
		var kept []map[string]any
		for _, a := range f.appointments {
			if asInt64(a["id"]) != asInt64(args[0]) {
				kept = append(kept, a)
			}
		}
		f.appointments = kept
		return 1, nil
	case strings.HasPrefix(q, "DELETE FROM calendar WHERE id = ?"):
		var kept []map[string]any
		for _, c := range f.calendars {
			if asInt64(c["id"]) != asInt64(args[0]) {
				kept = append(kept, c)
			}
		}
		f.calendars = kept
		return 1, nil
	case strings.HasPrefix(q, "UPDATE calendar_appointment SET title = ?, description = ?, location = ?"):
		if a := f.apptByID(asInt64(args[18])); a != nil {
			a["title"], a["description"], a["location"] = asString(args[0]), asString(args[1]), asString(args[2])
			a["start_time"], a["end_time"], a["all_day"] = asString(args[3]), asString(args[4]), args[5]
			a["notify_time"], a["notify_template"], a["notify_sent"], a["notify_custom_unit_count"] = args[6], args[7], asInt64(args[8]), args[9]
			a["recurring"], a["recur_type"], a["recur_count"], a["recur_interval"], a["recur_until"], a["recur_exclude"] = args[10], args[11], args[12], args[13], args[14], asString(args[15])
		}
		return 1, nil
	case strings.HasPrefix(q, "UPDATE calendar_appointment SET title = ?, start_time = ?"):
		if a := f.apptByID(asInt64(args[9])); a != nil {
			a["title"], a["start_time"], a["end_time"] = asString(args[0]), asString(args[1]), asString(args[2])
			a["notify_time"], a["notify_template"], a["notify_custom_unit_count"], a["resource_id"], a["notify_sent"] = args[3], args[4], args[5], asString(args[6]), int64(0)
		}
		return 1, nil
	case strings.HasPrefix(q, "UPDATE calendar_appointment SET recur_exclude = ?"):
		if a := f.apptByID(asInt64(args[3])); a != nil {
			a["recur_exclude"] = asString(args[0])
		}
		return 1, nil
	case strings.HasPrefix(q, "UPDATE calendar_appointment SET notify_sent = 1"):
		if a := f.apptByID(asInt64(args[0])); a != nil {
			a["notify_sent"] = int64(1)
		}
		return 1, nil
	}
	return 0, fmt.Errorf("fakeHost: unhandled exec: %s", q)
}

func filterLinks(in []map[string]any, keep func(map[string]any) bool) []map[string]any {
	var out []map[string]any
	for _, l := range in {
		if keep(l) {
			out = append(out, l)
		}
	}
	return out
}

// decodeJSONMap parses a handler JSON response for assertions.
func decodeJSONMap(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("handler returned non-JSON %q: %v", s, err)
	}
	return m
}
