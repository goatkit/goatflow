package data

import (
	"context"
	"database/sql"
	"testing"

	"github.com/goatkit/goatflow/internal/platform/database"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func wave3DB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	for _, q := range []string{
		`CREATE TABLE ticket_state_type (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE ticket_state (id INTEGER PRIMARY KEY, name TEXT NOT NULL, valid_id INTEGER NOT NULL, type_id INTEGER NOT NULL)`,
		`CREATE TABLE ticket_priority (id INTEGER PRIMARY KEY, name TEXT NOT NULL, valid_id INTEGER NOT NULL)`,
		`CREATE TABLE queue (id INTEGER PRIMARY KEY, name TEXT NOT NULL, valid_id INTEGER NOT NULL)`,
		`CREATE TABLE ticket_type (id INTEGER PRIMARY KEY, name TEXT NOT NULL, valid_id INTEGER NOT NULL)`,
	} {
		_, err := db.Exec(database.ConvertPlaceholders(q))
		require.NoError(t, err)
	}
	return db
}

func wave3Exec(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	_, err := db.Exec(database.ConvertPlaceholders(q))
	require.NoError(t, err)
}

func TestWave3AllLookupsValidOnlyAndOrder(t *testing.T) {
	db := wave3DB(t)
	wave3Exec(t, db, `INSERT INTO ticket_state_type (id, name) VALUES (1, 'new'), (2, 'closed'), (3, 'open')`)
	wave3Exec(t, db, `INSERT INTO ticket_state (id, name, valid_id, type_id) VALUES (1, 'closed', 1, 2), (2, 'new', 1, 1), (3, 'pending', 1, 3), (4, 'gone', 2, 2)`)
	states, err := NewLookupsRepository(db).GetTicketStates(context.Background())
	require.NoError(t, err)
	require.Len(t, states, 3)
	// Workflow order: new first, then open/pending types, closed last.
	assert.Equal(t, "new", states[0].Name)
	assert.Equal(t, "closed", states[2].Name)
	for _, s := range states {
		assert.Equal(t, 1, s.ValidID)
	}

	wave3Exec(t, db, `INSERT INTO ticket_priority (id, name, valid_id) VALUES (1, '3 normal', 1), (2, '1 very high', 1), (3, '2 high', 1), (4, '9 bogus', 1), (5, '4 low', 2)`)
	prios, err := NewLookupsRepository(db).GetTicketPriorities(context.Background())
	require.NoError(t, err)
	require.Len(t, prios, 4)
	assert.Equal(t, "1 very high", prios[0].Name)
	assert.Equal(t, "2 high", prios[1].Name)
	assert.Equal(t, "3 normal", prios[2].Name)
	assert.Equal(t, "9 bogus", prios[3].Name)

	wave3Exec(t, db, `INSERT INTO queue (id, name, valid_id) VALUES (1, 'Zeta', 1), (2, 'Alpha', 1), (3, 'Hidden', 2)`)
	queues, err := NewLookupsRepository(db).GetQueues(context.Background())
	require.NoError(t, err)
	require.Len(t, queues, 2)
	assert.Equal(t, "Alpha", queues[0].Name)

	wave3Exec(t, db, `INSERT INTO ticket_type (id, name, valid_id) VALUES (1, 'Incident', 1), (2, 'Question', 1), (3, 'Old', 0)`)
	types, err := NewLookupsRepository(db).GetTicketTypes(context.Background())
	require.NoError(t, err)
	require.Len(t, types, 2)
	assert.Equal(t, "Incident", types[0].Name)
}

func TestWave3LookupsEmptyTables(t *testing.T) {
	db := wave3DB(t)
	r := NewLookupsRepository(db)
	for _, tc := range []struct {
		name string
		fn   func() ([]LookupItem, error)
	}{
		{"states", func() ([]LookupItem, error) { return r.GetTicketStates(context.Background()) }},
		{"priorities", func() ([]LookupItem, error) { return r.GetTicketPriorities(context.Background()) }},
		{"queues", func() ([]LookupItem, error) { return r.GetQueues(context.Background()) }},
		{"types", func() ([]LookupItem, error) { return r.GetTicketTypes(context.Background()) }},
	} {
		got, err := tc.fn()
		require.NoError(t, err, tc.name)
		assert.Empty(t, got, tc.name)
	}
}

func TestWave3LookupsNilDBErrors(t *testing.T) {
	r := NewLookupsRepository(nil)
	_, err := r.GetTicketStates(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ticket states")
	_, err = r.GetTicketPriorities(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ticket priorities")
	_, err = r.GetQueues(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "queues")
	_, err = r.GetTicketTypes(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ticket types")
	// Nil repository receiver is guarded only via nil db above; constructor
	// must preserve the db handle.
	assert.NotNil(t, NewLookupsRepository(nil))
}
