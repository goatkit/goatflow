package repository

import (
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
)

// GetByUserID assembles every session from a single query.
func TestSessionGetByUserIDSingleQuery(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectQuery("SELECT s.session_id").
		WithArgs(models.SessionKeyUserID, "42").
		WillReturnRows(sqlmock.NewRows([]string{"session_id", "data_key", "data_value"}).
			AddRow("s1", models.SessionKeyUserID, "42").
			AddRow("s1", models.SessionKeyUserLogin, "alice").
			AddRow("s2", models.SessionKeyUserID, "42").
			AddRow("s2", models.SessionKeyUserLogin, "bob"))

	sessions, err := NewSessionRepository(db).GetByUserID(42)
	require.NoError(t, err)
	require.Len(t, sessions, 2)
	assert.Equal(t, "s1", sessions[0].SessionID)
	assert.Equal(t, "alice", sessions[0].UserLogin)
	assert.Equal(t, 42, sessions[0].UserID)
	assert.Equal(t, "bob", sessions[1].UserLogin)
	require.NoError(t, mock.ExpectationsWereMet())
}

// List assembles every session from a single query.
func TestSessionListSingleQuery(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	now := time.Now().Format(time.RFC3339)
	mock.ExpectQuery("SELECT session_id, data_key, data_value FROM sessions").
		WillReturnRows(sqlmock.NewRows([]string{"session_id", "data_key", "data_value"}).
			AddRow("s1", models.SessionKeyUserID, "1").
			AddRow("s1", models.SessionKeyCreateTime, now))

	sessions, err := NewSessionRepository(db).List()
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	assert.Equal(t, 1, sessions[0].UserID)
	assert.False(t, sessions[0].CreateTime.IsZero())
	require.NoError(t, mock.ExpectationsWereMet())
}
