package repository

import (
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ListWithGroups must use one LEFT JOIN query, not one query per user.
func TestUserListWithGroupsSingleQuery(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	now := time.Now()
	mock.ExpectQuery("SELECT u.id").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "login", "pw", "title", "first_name", "last_name",
			"valid_id", "create_time", "create_by", "change_time", "change_by", "name",
		}).
			AddRow(1, "alice", "hash", nil, "Alice", "A", 1, now, 1, now, 1, "admin").
			AddRow(1, "alice", "hash", nil, "Alice", "A", 1, now, 1, now, 1, "users").
			AddRow(2, "bob", "hash", nil, "Bob", "B", 1, now, 1, now, 1, nil))

	users, err := NewUserRepository(db).ListWithGroups()
	require.NoError(t, err)
	require.Len(t, users, 2)
	assert.Equal(t, []string{"admin", "users"}, users[0].Groups)
	assert.Empty(t, users[1].Groups)
	require.NoError(t, mock.ExpectationsWereMet())
}
