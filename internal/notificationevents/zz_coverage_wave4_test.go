package notificationevents

import (
	"testing"
	"time"
)

func TestWave4TicketField(t *testing.T) {
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	changed := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	td := &ticketData{id: 42, tn: "2026120001", title: "T", queue: "Support", queueID: 3, state: "open", stateID: 4, stateType: "open", priority: "3 normal", priorityID: 3, typeName: "Incident", typeID: 1, lock: "unlocked", lockID: 1, service: "Svc", sla: "Gold", ownerID: 9, responsibleID: 8, customerID: "cust", customerUserID: "u1", created: created, changed: changed}
	cases := map[string]string{
		"TicketID": "42", "TicketNumber": "2026120001", "Title": "T", "Queue": "Support", "QueueID": "3",
		"State": "open", "StateID": "4", "StateType": "open", "Priority": "3 normal", "PriorityID": "3",
		"Type": "Incident", "TypeID": "1", "Lock": "unlocked", "LockID": "1", "Service": "Svc", "SLA": "Gold",
		"OwnerID": "9", "ResponsibleID": "8", "CustomerID": "cust", "CustomerUserID": "u1",
		"Created": "2026-01-02 03:04:05", "Changed": "2026-02-03 04:05:06",
	}
	for k, want := range cases {
		got, ok := ticketField(td, k)
		if !ok || got != want {
			t.Errorf("ticketField %s = %q,%v want %q", k, got, ok, want)
		}
	}
	if _, ok := ticketField(td, "Nope"); ok {
		t.Error("unknown ticket field")
	}
}

func TestWave4PersonAndArticleField(t *testing.T) {
	if _, ok := personField(nil, "UserLogin"); ok {
		t.Error("nil person")
	}
	p := &person{login: "jane", firstName: "Jane", lastName: "Doe", email: "j@example.com", title: "Dr", customerID: "c1", phone: "123", language: "en"}
	if got, ok := personField(p, "UserFullname"); !ok || got != "Jane Doe" {
		t.Errorf("fullname = %q,%v", got, ok)
	}
	if got, _ := personField(p, "UserEmail"); got != "j@example.com" {
		t.Errorf("email = %q", got)
	}
	if _, ok := personField(p, "UserCustomerID"); !ok {
		t.Error("customer id")
	}
	if _, ok := personField(p, "Bogus"); ok {
		t.Error("unknown person field")
	}
	a := &articleData{subject: "Subj", from: "a@x", to: "b@x", cc: "c@x", body: "line1\r\nline2\nline3"}
	if got, _, ok := articleField(a, p, "SUBJECT", 2); !ok || got != "Subj" {
		t.Errorf("subject = %q,%v", got, ok)
	}
	if got, _, _ := articleField(a, p, "BODY", 2); got != "line1\nline2" {
		t.Errorf("BODY limit = %q", got)
	}
	if got, _, _ := articleField(a, p, "EMAIL", 1); got != "> line1" {
		t.Errorf("EMAIL quote = %q", got)
	}
	if got, _, _ := articleField(a, p, "REALNAME", 0); got != "Jane Doe" {
		t.Errorf("REALNAME = %q", got)
	}
	if got, _, _ := articleField(a, p, "UserLogin", 0); got != "jane" {
		t.Errorf("User* via article = %q", got)
	}
	if _, _, ok := articleField(nil, nil, "SUBJECT", 0); ok {
		t.Error("nil article subject")
	}
	if _, _, ok := articleField(a, p, "Bogus", 0); ok {
		t.Error("unknown article field")
	}
	if got := firstLines("a\nb\nc", 0); got != "a\nb\nc" {
		t.Errorf("firstLines 0 = %q", got)
	}
	if got := firstLines("a\nb\nc", 5); got != "a\nb\nc" {
		t.Errorf("firstLines 5 = %q", got)
	}
}
