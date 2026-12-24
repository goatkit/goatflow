package data

import (
	"context"
	"database/sql"
	"testing"

	"github.com/goatkit/goatflow/internal/platform/database"
	_ "github.com/mattn/go-sqlite3"
)

func TestGetTicketStatesExcludesInvalidStates(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE ticket_state_type (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE ticket_state (id INTEGER PRIMARY KEY, name TEXT NOT NULL, valid_id INTEGER NOT NULL, type_id INTEGER NOT NULL)`,
	} {
		if _, err := db.Exec(database.ConvertPlaceholders(q)); err != nil {
			t.Fatalf("exec ddl: %v", err)
		}
	}
	if _, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO ticket_state_type (id, name) VALUES (1, 'new'), (2, 'closed')
	`)); err != nil {
		t.Fatalf("seed types: %v", err)
	}
	if _, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO ticket_state (id, name, valid_id, type_id) VALUES
			(1, 'new', 1, 1), (2, 'closed', 1, 2), (3, 'removed', 0, 2)
	`)); err != nil {
		t.Fatalf("seed states: %v", err)
	}

	states, err := NewLookupsRepository(db).GetTicketStates(context.Background())
	if err != nil {
		t.Fatalf("GetTicketStates: %v", err)
	}
	for _, s := range states {
		if s.ValidID != 1 {
			t.Errorf("returned invalid state %+v", s)
		}
	}
	if len(states) != 2 {
		t.Fatalf("got %d states, want 2 (invalid state excluded)", len(states))
	}
}
