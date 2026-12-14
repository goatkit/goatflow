# GoatFlow Calendar & Appointments Plugin

First-party open-source TinyGo WASM plugin providing agent calendars, ticket-linked appointments, reminders, recurring series, team/user sharing, RFC 5545 iCal export and subscription feeds, and automatic ticket escalation synchronization.

## Capabilities

- **Agent Calendar Views (`/calendar`):** Interactive Day, Week, and Month views inside GoatFlow's agent shell, plus an **Upcoming Appointments** dashboard widget (`calendar_upcoming`).
- **Ticket-Linked Appointments & Reminders:** Link appointments directly to tickets (`calendar_appointment_ticket`), inspect upcoming/past appointments per ticket, and trigger email reminders via the `calendar-reminders` scheduled job (`*/5 * * * *`).
- **Recurring Events:** Supports `Daily`, `Weekly`, and `Monthly` recurrences (`recur_interval`, `recur_count`, `recur_until`) and single-occurrence exclusions (`recur_exclude`).
- **Team & Agent Sharing:** Calendar access inherits owning group permissions (`calendar.group_id`) plus explicit per-user and per-group `ro` / `rw` grants stored on the calendar.
- **iCal Export & Subscription (`.ics`):** RFC 5545 export for individual appointments or full calendars, plus token-authenticated subscription feeds (`/api/plugins/calendar/ical/:id/:token`) with one-click token rotation.
- **Ticket Escalation Sync:** Configurable escalation rules per calendar (`escalation_time`, `escalation_response_time`, `escalation_update_time`, `escalation_solution_time`) synced on demand and via `calendar-escalation-sync` (`*/5 * * * *`).

## Building

```bash
./plugins/calendar/build.sh
# or build all bundled WASM plugins from the repository root:
make plugin-build-wasm
```
