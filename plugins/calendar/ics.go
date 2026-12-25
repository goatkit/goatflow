package main

import (
	"encoding/base64"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

func writeICSLine(b *strings.Builder, line string) {
	// Fold at 75 octets per RFC 5545 §3.1, on rune boundaries.
	b.WriteString(foldICSLine(line))
	b.WriteString("\r\n")
}

func buildICSFeed(calName string, items []appointmentItem) string {
	var b strings.Builder
	writeICSLine(&b, "BEGIN:VCALENDAR")
	writeICSLine(&b, "VERSION:2.0")
	writeICSLine(&b, "PRODID:-//GoatFlow//Calendar Plugin "+pluginVersion+"//EN")
	writeICSLine(&b, "CALSCALE:GREGORIAN")
	writeICSLine(&b, "METHOD:PUBLISH")
	if calName != "" {
		writeICSLine(&b, "X-WR-CALNAME:"+icsEscape(calName))
	}

	dtStamp := hostNow().UTC().Format("20060102T150405Z")
	for _, it := range items {
		st, okS := parseTimestamp(it.StartTime)
		if !okS {
			continue
		}
		et, okE := parseTimestamp(it.EndTime)
		if !okE || !et.After(st) {
			et = st.Add(time.Hour)
		}

		writeICSLine(&b, "BEGIN:VEVENT")
		writeICSLine(&b, "UID:"+icsEscape(it.UniqueID)+"@goatflow")
		writeICSLine(&b, "DTSTAMP:"+dtStamp)
		if it.AllDay {
			writeICSLine(&b, "DTSTART;VALUE=DATE:"+st.Format("20060102"))
			endDay := et
			if endDay.Format("20060102") == st.Format("20060102") {
				endDay = st.AddDate(0, 0, 1)
			}
			writeICSLine(&b, "DTEND;VALUE=DATE:"+endDay.Format("20060102"))
		} else {
			writeICSLine(&b, "DTSTART:"+st.UTC().Format("20060102T150405Z"))
			writeICSLine(&b, "DTEND:"+et.UTC().Format("20060102T150405Z"))
		}
		writeICSLine(&b, "SUMMARY:"+icsEscape(it.Title))
		if it.Description != "" {
			writeICSLine(&b, "DESCRIPTION:"+icsEscape(it.Description))
		}
		if it.Location != "" {
			writeICSLine(&b, "LOCATION:"+icsEscape(it.Location))
		}
		if it.TicketID > 0 {
			writeICSLine(&b, "X-GOATFLOW-TICKET-ID:"+strconv.FormatInt(it.TicketID, 10))
		}
		if it.TicketNumber != "" {
			writeICSLine(&b, "X-GOATFLOW-TICKET-NUMBER:"+icsEscape(it.TicketNumber))
		}
		if it.Recurring && it.RecurType != "" {
			rrule := "FREQ=" + strings.ToUpper(it.RecurType)
			if it.RecurInterval > 1 {
				rrule += ";INTERVAL=" + strconv.Itoa(it.RecurInterval)
			}
			if it.RecurCount > 0 {
				rrule += ";COUNT=" + strconv.Itoa(it.RecurCount)
			} else if it.RecurUntil != "" {
				if ut, ok := parseTimestamp(it.RecurUntil); ok {
					rrule += ";UNTIL=" + time.Date(ut.Year(), ut.Month(), ut.Day(), 23, 59, 59, 0, st.Location()).UTC().Format("20060102T150405Z")
				}
			}
			writeICSLine(&b, "RRULE:"+rrule)
		}
		if it.RecurExclude != "" {
			var exDates []string
			for d := range excludedDateSet(it.RecurExclude) {
				if dt, err := time.Parse("2006-01-02", d); err == nil {
					if it.AllDay {
						exDates = append(exDates, dt.Format("20060102"))
					} else {
						combined := time.Date(dt.Year(), dt.Month(), dt.Day(), st.Hour(), st.Minute(), st.Second(), 0, st.Location()).UTC()
						exDates = append(exDates, combined.Format("20060102T150405Z"))
					}
				}
			}
			sort.Strings(exDates)
			if len(exDates) > 0 {
				if it.AllDay {
					writeICSLine(&b, "EXDATE;VALUE=DATE:"+strings.Join(exDates, ","))
				} else {
					writeICSLine(&b, "EXDATE:"+strings.Join(exDates, ","))
				}
			}
		}
		if it.NotifyBeforeMinutes > 0 {
			writeICSLine(&b, "BEGIN:VALARM")
			writeICSLine(&b, "ACTION:DISPLAY")
			writeICSLine(&b, "DESCRIPTION:Reminder: "+icsEscape(it.Title))
			writeICSLine(&b, fmt.Sprintf("TRIGGER:-PT%dM", it.NotifyBeforeMinutes))
			writeICSLine(&b, "END:VALARM")
		}
		writeICSLine(&b, "END:VEVENT")
	}
	writeICSLine(&b, "END:VCALENDAR")
	return b.String()
}

func icsBinaryResponse(filename string, icsData string, asAttachment bool) string {
	resp := map[string]any{
		"_binary":      true,
		"content_type": "text/calendar; charset=utf-8",
		"data":         base64.StdEncoding.EncodeToString([]byte(icsData)),
	}
	if asAttachment && filename != "" {
		resp["content_disposition"] = fmt.Sprintf(`attachment; filename="%s"`, strings.ReplaceAll(filename, `"`, ""))
	}
	return jsonString(resp)
}

func handleExportCalendarICS(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	calID := asInt64(args["id"])
	access, rec, _, _, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "calendar access denied")
	}
	rows, err := dbQuery(baseAppointmentSelect()+" WHERE a.calendar_id = ? ORDER BY a.start_time ASC", calID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	items := make([]appointmentItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, appointmentFromRow(r, access))
	}
	return icsBinaryResponse(fmt.Sprintf("calendar-%d.ics", calID), buildICSFeed(rec.Name, items), true)
}

func handleExportAppointmentICS(args map[string]any) string {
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
	it := appointmentFromRow(rows[0], access)
	return icsBinaryResponse(fmt.Sprintf("appointment-%d.ics", apptID), buildICSFeed(it.CalendarName, []appointmentItem{it}), true)
}

// subscriptionAuthorized reports whether the calendar row exists, is
// valid, and the presented token matches its salt (constant-time).
func subscriptionAuthorized(row map[string]any, token string) bool {
	return row != nil && asInt64(row["valid_id"]) == 1 && constTimeEqual(asString(row["salt_string"]), token)
}

func handleICalSubscription(args map[string]any) string {
	calID := asInt64(args["id"])
	token := strings.TrimSpace(asString(args["token"]))
	if calID <= 0 || token == "" {
		return errJSON(404, "calendar not found")
	}
	row, err := loadCalendarRow(calID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	if !subscriptionAuthorized(row, token) {
		return errJSON(404, "calendar not found")
	}
	rows, err := dbQuery(baseAppointmentSelect()+" WHERE a.calendar_id = ? ORDER BY a.start_time ASC", calID)
	if err != nil {
		return errJSON(500, err.Error())
	}
	items := make([]appointmentItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, appointmentFromRow(r, "ro"))
	}
	return icsBinaryResponse("", buildICSFeed(asString(row["name"]), items), false)
}

// --- Widget & Agent Calendar Page UI ---
