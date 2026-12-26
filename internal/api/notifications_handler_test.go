package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/notifications"
	platformservice "github.com/goatkit/goatflow/internal/platform/service"
)

type stubHub struct {
	mu    sync.Mutex
	store map[int][]notifications.PendingReminder
}

func newStubHub() *stubHub {
	return &stubHub{store: make(map[int][]notifications.PendingReminder)}
}

func (s *stubHub) Dispatch(_ context.Context, recipients []int, reminder notifications.PendingReminder) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range recipients {
		if id <= 0 {
			continue
		}
		s.store[id] = append(s.store[id], reminder)
	}
	return nil
}

func (s *stubHub) Consume(userID int) []notifications.PendingReminder {
	if userID <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	reminders := s.store[userID]
	delete(s.store, userID)
	return reminders
}

func TestHandlePendingReminderFeedUnauthorized(t *testing.T) {
	gin.SetMode(gin.TestMode)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodGet, "/api/notifications/pending", nil)
	c.Request = req

	handlePendingReminderFeed(c)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("json parse failed: %v", err)
	}
	if success, _ := body["success"].(bool); success {
		t.Fatalf("expected success=false")
	}
}

func TestHandlePendingReminderFeedReturnsReminders(t *testing.T) {
	gin.SetMode(gin.TestMode)

	stub := newStubHub()
	pending := time.Date(2025, 10, 16, 18, 0, 0, 0, time.UTC)
	stub.store[5] = []notifications.PendingReminder{{
		TicketID:     77,
		TicketNumber: "202510161000077",
		Title:        "Follow-up",
		QueueID:      3,
		QueueName:    "Escalations",
		PendingUntil: pending,
		StateName:    "pending reminder",
	}}

	prev := notifications.SetHub(stub)
	defer notifications.SetHub(prev)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodGet, "/api/notifications/pending", nil)
	c.Request = req
	c.Set("user_id", uint(5))

	handlePendingReminderFeed(c)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("json parse failed: %v", err)
	}

	success, _ := body["success"].(bool)
	if !success {
		t.Fatalf("expected success=true")
	}
	data, ok := body["data"].(map[string]any)
	if !ok {
		t.Fatalf("expected data payload")
	}
	if enabled, _ := data["enabled"].(bool); !enabled {
		t.Fatalf("expected data.enabled=true, got %v", data["enabled"])
	}
	reminders, ok := data["reminders"].([]any)
	if !ok || len(reminders) != 1 {
		t.Fatalf("expected 1 reminder, got %v", data["reminders"])
	}
	reminder, _ := reminders[0].(map[string]any)
	if ticket, _ := reminder["ticket_id"].(float64); ticket != 77 {
		t.Fatalf("unexpected ticket id %v", ticket)
	}
	if pendingStr, _ := reminder["pending_until"].(string); pendingStr != pending.UTC().Format(time.RFC3339) {
		t.Fatalf("unexpected pending_until %s", pendingStr)
	}

	if kind, _ := reminder["kind"].(string); kind != notifications.ReminderKindTicket {
		t.Fatalf("expected kind=ticket, got %q", kind)
	}

	if consumed := stub.Consume(5); len(consumed) != 0 {
		t.Fatalf("expected hub to drain reminders")
	}
}

func TestHandlePendingReminderFeedIncludesCalendarReminders(t *testing.T) {
	gin.SetMode(gin.TestMode)

	stub := newStubHub()
	start := time.Date(2026, 12, 26, 13, 20, 0, 0, time.UTC)
	stub.store[5] = []notifications.PendingReminder{{
		Kind:          notifications.ReminderKindCalendar,
		AppointmentID: 42,
		Title:         "Fictus boxing day message",
		CalendarName:  "Fictus",
		Location:      "Studio",
		URL:           "/calendar",
		PendingUntil:  start,
	}}

	prev := notifications.SetHub(stub)
	defer notifications.SetHub(prev)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodGet, "/api/notifications/pending", nil)
	c.Request = req
	c.Set("user_id", uint(5))

	handlePendingReminderFeed(c)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var body struct {
		Success bool `json:"success"`
		Data    struct {
			Reminders []map[string]any `json:"reminders"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("json parse failed: %v", err)
	}
	if !body.Success || len(body.Data.Reminders) != 1 {
		t.Fatalf("unexpected payload: %+v", body)
	}
	rem := body.Data.Reminders[0]
	if rem["kind"] != notifications.ReminderKindCalendar || rem["appointment_id"] != float64(42) || rem["calendar_name"] != "Fictus" || rem["location"] != "Studio" || rem["url"] != "/calendar" {
		t.Fatalf("unexpected calendar reminder JSON: %+v", rem)
	}
}

func TestHandlePendingReminderFeedDisabledSignalsFalseAndDrainsHub(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "remoff")
	if err := platformservice.NewUserPreferencesService(db).SetRemindersEnabled(actorID, false); err != nil {
		t.Fatalf("SetRemindersEnabled(false): %v", err)
	}

	stub := newStubHub()
	stub.store[actorID] = []notifications.PendingReminder{{
		Kind:          notifications.ReminderKindCalendar,
		AppointmentID: 99,
		Title:         "Stale reminder",
		CalendarName:  "Fictus",
		PendingUntil:  time.Now().UTC(),
	}}
	prev := notifications.SetHub(stub)
	defer notifications.SetHub(prev)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/notifications/pending", nil)
	c.Set("user_id", uint(actorID))

	handlePendingReminderFeed(c)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var body struct {
		Success bool `json:"success"`
		Data    struct {
			Enabled   *bool            `json:"enabled"`
			Reminders []map[string]any `json:"reminders"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("json parse failed: %v", err)
	}
	if !body.Success || body.Data.Enabled == nil || *body.Data.Enabled {
		t.Fatalf("expected success=true and data.enabled=false, got %+v", body)
	}
	if len(body.Data.Reminders) != 0 {
		t.Fatalf("expected empty reminders while disabled, got %+v", body.Data.Reminders)
	}
	if remaining := stub.Consume(actorID); len(remaining) != 0 {
		t.Fatalf("expected disabled feed poll to drain stale hub entries, got %+v", remaining)
	}
}

func TestHandleSetRemindersEnabledFalseDrainsHub(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "remdrain")
	r := preferencesRouter(t, actorID)

	stub := newStubHub()
	stub.store[actorID] = []notifications.PendingReminder{{
		Kind:          notifications.ReminderKindCalendar,
		AppointmentID: 101,
		Title:         "Queued before disable",
		CalendarName:  "Fictus",
		PendingUntil:  time.Now().UTC(),
	}}
	prev := notifications.SetHub(stub)
	defer notifications.SetHub(prev)

	w := adminFuncCall(t, r, "POST", "/api/preferences/reminders", `{"enabled":false}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	enabled, err := platformservice.NewUserPreferencesService(db).GetRemindersEnabled(actorID)
	if err != nil || enabled {
		t.Fatalf("expected persisted RemindersEnabled=false, got enabled=%v err=%v", enabled, err)
	}
	if remaining := stub.Consume(actorID); len(remaining) != 0 {
		t.Fatalf("expected disabling in-app reminders to drain hub, got %+v", remaining)
	}
}
