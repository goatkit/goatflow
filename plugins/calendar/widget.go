package main

import (
	"encoding/json"
	"fmt"
	"html"
	"strings"
)

func handleWidgetUpcoming(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return jsonString(map[string]any{"html": `<p class="text-sm" style="color: var(--gk-text-muted);">Sign in as an agent to view appointments.</p>`})
	}
	now := hostNow()
	end := now.AddDate(0, 0, 14)
	raw := handleListAppointments(map[string]any{
		"_user_id":   userID,
		"_is_admin":  isAdmin,
		"_user_role": role,
		"start":      formatWallTime(now),
		"end":        formatWallTime(end),
	})
	var parsed struct {
		Appointments []appointmentItem `json:"appointments"`
	}
	_ = json.Unmarshal([]byte(raw), &parsed)
	return jsonString(map[string]any{"html": renderWidgetHTML(parsed.Appointments)})
}

// renderWidgetHTML renders the (already access-filtered) upcoming
// appointments, capped at five rows, with all interpolated values
// HTML-escaped.
func renderWidgetHTML(items []appointmentItem) string {
	if len(items) == 0 {
		return `<div class="space-y-3"><p class="text-sm" style="color: var(--gk-text-muted);">No upcoming appointments in the next 14 days.</p><a href="/calendar" class="gk-link-neon text-sm">Open Calendar &rarr;</a></div>`
	}
	var b strings.Builder
	b.WriteString(`<div class="space-y-2">`)
	limit := len(items)
	if limit > 5 {
		limit = 5
	}
	for i := range limit {
		ap := items[i]
		b.WriteString(`<div class="flex items-center justify-between p-2 rounded" style="background: var(--gk-bg-surface); border-left: 3px solid ` + html.EscapeString(validColor(ap.CalendarColor)) + `;">`)
		b.WriteString(`<div class="min-w-0 pr-2"><div class="text-sm font-medium truncate" style="color: var(--gk-text-primary);">` + html.EscapeString(ap.Title) + `</div>`)
		b.WriteString(`<div class="text-xs" style="color: var(--gk-text-muted);">` + html.EscapeString(strings.ReplaceAll(ap.StartTime, "T", " ")) + `</div></div>`)
		if ap.TicketID > 0 {
			b.WriteString(fmt.Sprintf(`<a href="/ticket/%d" class="gk-badge gk-badge-accent text-xs">#%s</a>`, ap.TicketID, html.EscapeString(ap.TicketNumber)))
		}
		b.WriteString(`</div>`)
	}
	b.WriteString(`<div class="pt-2 text-right"><a href="/calendar" class="gk-link-neon text-xs">Open Full Calendar &rarr;</a></div></div>`)
	return b.String()
}
