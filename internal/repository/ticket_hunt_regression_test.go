package repository

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	_ "github.com/mattn/go-sqlite3"
)

// isUniqueTNError must recognise driver-specific duplicate-key messages
// regardless of case (MySQL 1062, SQLite UNIQUE, PostgreSQL 23505).
func TestIsUniqueTNError_DriverVariants(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"mysql 1062", errors.New("Error 1062: Duplicate entry '202612250001' for key 'ticket.tn'"), true},
		{"sqlite uppercase UNIQUE", errors.New("UNIQUE constraint failed: ticket.tn"), true},
		{"postgres 23505", errors.New(`pq: duplicate key value violates unique constraint "ticket_tn_key"`), true},
		{"postgres sqlstate", errors.New("23505: duplicate key value violates unique constraint"), true},
		{"unique tn lowercase", errors.New("unique constraint failed on tn"), true},
		{"unrelated unique column", errors.New("UNIQUE constraint failed: ticket.title"), false},
		{"duplicate other key", errors.New("Error 1062: Duplicate entry 'x' for key 'ticket.title'"), true}, // 1062 alone is a unique violation
		{"plain error", errors.New("connection refused"), false},
		{"nil", nil, false},
		{"err no rows", sql.ErrNoRows, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, isUniqueTNError(tc.err))
		})
	}
}

func huntTicketDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file::memory:?cache=shared")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(database.ConvertPlaceholders(`
		CREATE TABLE ticket (
			id INTEGER PRIMARY KEY, tn TEXT UNIQUE, title TEXT, queue_id INTEGER,
			ticket_lock_id INTEGER, type_id INTEGER, service_id INTEGER, sla_id INTEGER,
			user_id INTEGER, responsible_user_id INTEGER, customer_id TEXT, customer_user_id TEXT,
			ticket_state_id INTEGER, ticket_priority_id INTEGER, until_time INTEGER,
			escalation_time INTEGER, escalation_update_time INTEGER, escalation_response_time INTEGER,
			escalation_solution_time INTEGER, archive_flag INTEGER,
			create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`))
	require.NoError(t, err)
	return db
}

func TestTicketGetters_WrapErrNoRows(t *testing.T) {
	db := huntTicketDB(t)
	repo := NewTicketRepository(db)
	ctx := context.Background()
	_ = ctx

	_, err := repo.GetByID(999)
	require.Error(t, err)
	assert.ErrorIs(t, err, sql.ErrNoRows, "GetByID must wrap sql.ErrNoRows, not replace it")

	_, err = repo.GetByTN("no-such-tn")
	require.Error(t, err)
	assert.ErrorIs(t, err, sql.ErrNoRows, "GetByTN must wrap sql.ErrNoRows")

	_, err = repo.GetByTicketNumber("no-such-tn")
	require.Error(t, err)
	assert.ErrorIs(t, err, sql.ErrNoRows, "GetByTicketNumber must wrap sql.ErrNoRows")
}

// A duplicate-key insert inside a transaction must roll back to a savepoint
// so the re-select can find the concurrently-created row and the caller's
// transaction stays usable.
func TestHistoryTypeIDWith_DuplicateInsertRollsBackToSavepoint(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT id FROM ticket_history_type").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectExec("SAVEPOINT history_type_insert").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("INSERT INTO ticket_history_type").
		WillReturnError(errors.New("UNIQUE constraint failed: ticket_history_type.name"))
	mock.ExpectExec("ROLLBACK TO SAVEPOINT history_type_insert").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT id FROM ticket_history_type").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(42))
	mock.ExpectExec("RELEASE SAVEPOINT history_type_insert").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()

	tx, err := db.Begin()
	require.NoError(t, err)
	id, err := historyTypeIDWith(context.Background(), tx, "RaceType")
	require.NoError(t, err)
	assert.Equal(t, 42, id)
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}
