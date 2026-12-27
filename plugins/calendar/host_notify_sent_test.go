package main

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// alterStubHost is a minimal calendarHost whose Exec fails the first
// `failures` ALTER attempts with a transient error, then succeeds.
type alterStubHost struct {
	failures int
	execCalls int
}

func (h *alterStubHost) Query(string, ...any) ([]map[string]any, error) {
	return nil, fmt.Errorf("unexpected Query")
}
func (h *alterStubHost) Exec(string, ...any) (int64, error) {
	h.execCalls++
	if h.failures > 0 {
		h.failures--
		return 0, errors.New("Error 1205 (HY000): Lock wait timeout exceeded; try restarting transaction")
	}
	return 0, nil
}
func (h *alterStubHost) SendEmail(string, string, string, bool) error { return nil }
func (h *alterStubHost) SendPushNotification([]int64, string, string, string) (int, error) {
	return 0, nil
}
func (h *alterStubHost) SendInAppReminder([]int64, int64, string, string, string, string, string) (int, error) {
	return 0, nil
}
func (h *alterStubHost) Now() time.Time     { return time.Now() }
func (h *alterStubHost) Log(uint32, string) {}

func TestEnsureNotifySentColumnRetriesAfterTransientFailure(t *testing.T) {
	prevHost, prevEnsured := host, notifySentColumnEnsured
	defer func() { host, notifySentColumnEnsured = prevHost, prevEnsured }()

	stub := &alterStubHost{failures: 1}
	host, notifySentColumnEnsured = stub, false

	ensureNotifySentColumn()
	if notifySentColumnEnsured {
		t.Fatal("transient ALTER failure must not mark the column ensured")
	}
	if stub.execCalls != 1 {
		t.Fatalf("expected 1 Exec attempt, got %d", stub.execCalls)
	}

	ensureNotifySentColumn()
	if !notifySentColumnEnsured {
		t.Fatal("successful ALTER must mark the column ensured")
	}
	if stub.execCalls != 2 {
		t.Fatalf("expected retry Exec attempt, got %d calls", stub.execCalls)
	}

	ensureNotifySentColumn()
	if stub.execCalls != 2 {
		t.Fatalf("ensured column must not re-run ALTER, got %d calls", stub.execCalls)
	}
}

func TestEnsureNotifySentColumnDuplicateColumnIsSuccess(t *testing.T) {
	prevHost, prevEnsured := host, notifySentColumnEnsured
	defer func() { host, notifySentColumnEnsured = prevHost, prevEnsured }()

	stub := &alterStubHost{}
	host, notifySentColumnEnsured = stub, false

	// Simulate an already-existing column via a stub that reports the
	// driver duplicate-column error on every attempt.
	host = &duplicateColumnStub{}
	ensureNotifySentColumn()
	if !notifySentColumnEnsured {
		t.Fatal("duplicate-column error must be treated as ensured")
	}
}

type duplicateColumnStub struct{ alterStubHost }

func (s *duplicateColumnStub) Exec(string, ...any) (int64, error) {
	return 0, errors.New("Error 1060 (42S21): Duplicate column name 'notify_sent'")
}

func TestIsDuplicateColumnError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("Error 1060 (42S21): Duplicate column name 'notify_sent'"), true},
		{errors.New("ERROR: duplicate column name \"notify_sent\" (SQLSTATE 42701)"), true},
		{errors.New("duplicate column name: notify_sent"), true},
		{errors.New("Error 1205: Lock wait timeout exceeded"), false},
		{errors.New("connection refused"), false},
	} {
		if got := isDuplicateColumnError(tc.err); got != tc.want {
			t.Errorf("isDuplicateColumnError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}
