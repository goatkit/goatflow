package notifications

import (
	"context"
	"sync"
	"time"
)

const (
	ReminderKindTicket   = "ticket"
	ReminderKindCalendar = "calendar"
)

type PendingReminder struct {
	Kind          string
	TicketID      int
	TicketNumber  string
	AppointmentID int64
	CalendarName  string
	Location      string
	URL           string
	Title         string
	QueueID       int
	QueueName     string
	PendingUntil  time.Time
	StateName     string
}

func sameReminder(a, b PendingReminder) bool {
	ak := a.Kind
	if ak == "" {
		ak = ReminderKindTicket
	}
	bk := b.Kind
	if bk == "" {
		bk = ReminderKindTicket
	}
	if ak != bk {
		return false
	}
	if ak == ReminderKindCalendar {
		return a.AppointmentID > 0 && a.AppointmentID == b.AppointmentID
	}
	return a.TicketID == b.TicketID
}

type Hub interface {
	Dispatch(ctx context.Context, recipients []int, reminder PendingReminder) error
	Consume(userID int) []PendingReminder
}

type memoryHub struct {
	mu        sync.Mutex
	reminders map[int][]PendingReminder
}

func NewMemoryHub() Hub {
	return &memoryHub{reminders: make(map[int][]PendingReminder)}
}

func (m *memoryHub) Dispatch(_ context.Context, recipients []int, reminder PendingReminder) error {
	if len(recipients) == 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, uid := range recipients {
		if uid <= 0 {
			continue
		}
		list := m.reminders[uid]
		replaced := false
		for i := range list {
			if sameReminder(list[i], reminder) {
				list[i] = reminder
				replaced = true
				break
			}
		}
		if !replaced {
			list = append(list, reminder)
		}
		m.reminders[uid] = list
	}
	return nil
}

func (m *memoryHub) Consume(userID int) []PendingReminder {
	if userID <= 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.reminders[userID]
	if len(list) == 0 {
		delete(m.reminders, userID)
		return nil
	}
	// Return a shallow copy to avoid external mutation.
	out := make([]PendingReminder, len(list))
	copy(out, list)
	delete(m.reminders, userID)
	return out
}
