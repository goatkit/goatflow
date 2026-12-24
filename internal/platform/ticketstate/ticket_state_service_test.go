package ticketstate

import (
	"context"
	"database/sql"
	"testing"

	"github.com/goatkit/goatflow/internal/platform/database"
	_ "github.com/mattn/go-sqlite3"
)

func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	for _, q := range []string{
		`CREATE TABLE ticket_state_type (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE ticket_state (
			id INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			type_id INTEGER NOT NULL,
			valid_id INTEGER NOT NULL DEFAULT 1)`,
	} {
		if _, err := db.Exec(database.ConvertPlaceholders(q)); err != nil {
			t.Fatalf("exec ddl: %v", err)
		}
	}
	if _, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO ticket_state_type (id, name) VALUES
			(1, 'new'), (2, 'open'), (3, 'pending reminder'), (4, 'pending auto')`)); err != nil {
		t.Fatalf("seed types: %v", err)
	}
	if _, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO ticket_state (id, name, type_id, valid_id) VALUES
			(1, 'new', 1, 1),
			(2, 'open', 2, 1),
			(3, 'Pending custom', 3, 1),
			(4, 'Auto close+', 4, 1),
			(5, 'removed', 2, 0)`)); err != nil {
		t.Fatalf("seed states: %v", err)
	}
	return db
}

func TestStateIsPending(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()

	cases := []struct {
		stateID int64
		want    bool
	}{
		{1, false}, // type 'new'
		{2, false}, // type 'open'
		{3, true},  // state "Pending custom", type 'pending reminder'
		{4, true},  // state "Auto close+", type 'pending auto'
	}
	for _, tc := range cases {
		got, err := StateIsPending(ctx, db, tc.stateID)
		if err != nil {
			t.Fatalf("state %d: %v", tc.stateID, err)
		}
		if got != tc.want {
			t.Errorf("state %d: got %v want %v", tc.stateID, got, tc.want)
		}
	}

	for _, missing := range []int64{99, 5} { // unknown id, invalid state
		if _, err := StateIsPending(ctx, db, missing); err == nil {
			t.Errorf("state %d: expected error", missing)
		}
	}
}

func TestChangeTicketStatusNoOpSucceeds(t *testing.T) {
	db := newTestDB(t)
	// sqlite rows-affected semantics differ from MySQL, but the
	// existence check must be the gate: re-applying the same state
	// succeeds, and a missing ticket still errors.
	if _, err := db.Exec(database.ConvertPlaceholders(`
		CREATE TABLE ticket (id INTEGER PRIMARY KEY, ticket_state_id INTEGER NOT NULL,
			until_time INTEGER NOT NULL DEFAULT 0, change_time TEXT, change_by INTEGER NOT NULL)
	`)); err != nil {
		t.Fatalf("create ticket: %v", err)
	}
	if _, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO ticket (id, ticket_state_id, until_time, change_by) VALUES (1, 2, 0, 1)
	`)); err != nil {
		t.Fatalf("seed ticket: %v", err)
	}
	ctx := context.Background()
	if err := ChangeTicketStatus(ctx, db, 1, 2, 1, 0); err != nil {
		t.Errorf("re-applying same state: %v", err)
	}
	if err := ChangeTicketStatus(ctx, db, 999, 2, 1, 0); err == nil {
		t.Error("missing ticket: expected error")
	}
}
