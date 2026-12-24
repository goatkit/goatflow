package service

import (
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GetUserPermissionMatrix must fetch all grants with one query, not one
// per group.
func TestGetUserPermissionMatrixSingleGrantQuery(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	now := time.Now()
	mock.ExpectQuery("SELECT id, login, pw, title, first_name, last_name").
		WithArgs(uint(7)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "login", "pw", "title", "first_name", "last_name", "valid_id", "create_time", "create_by", "change_time", "change_by"}).
			AddRow(7, "ada", "hash", nil, "Ada", "L", 1, now, 1, now, 1))
	mock.ExpectQuery("SELECT id, name, comments, valid_id").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "comments", "valid_id", "create_time", "create_by", "change_time", "change_by"}).
			AddRow(1, "admin", nil, 1, now, 1, now, 1).
			AddRow(2, "users", nil, 1, now, 1, now, 1))
	mock.ExpectQuery("SELECT group_id, permission_key").
		WithArgs(uint(7)).
		WillReturnRows(sqlmock.NewRows([]string{"group_id", "permission_key"}).
			AddRow(2, "rw").AddRow(2, "ro"))

	matrix, err := NewPermissionService(db).GetUserPermissionMatrix(7)
	require.NoError(t, err)
	require.Len(t, matrix.Groups, 2)
	assert.False(t, matrix.Groups[0].Permissions["rw"], "admin group has no grants")
	assert.True(t, matrix.Groups[1].Permissions["rw"])
	assert.True(t, matrix.Groups[1].Permissions["ro"])
	assert.False(t, matrix.Groups[1].Permissions["owner"])
	require.NoError(t, mock.ExpectationsWereMet())
}

// GetGroupPermissionMatrix must fetch all grants with one query, not one
// per user.
func TestGetGroupPermissionMatrixSingleGrantQuery(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	now := time.Now()
	mock.ExpectQuery("SELECT id, name, comments, valid_id").
		WithArgs(uint(2)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "comments", "valid_id", "create_time", "create_by", "change_time", "change_by"}).
			AddRow(2, "users", nil, 1, now, 1, now, 1))
	mock.ExpectQuery("SELECT id, login, pw, title, first_name, last_name").
		WillReturnRows(sqlmock.NewRows([]string{"id", "login", "pw", "title", "first_name", "last_name", "valid_id", "create_time", "create_by", "change_time", "change_by"}).
			AddRow(1, "root", "hash", nil, "Root", "R", 1, now, 1, now, 1).
			AddRow(7, "ada", "hash", nil, "Ada", "L", 1, now, 1, now, 1).
			AddRow(8, "bob", "hash", nil, "Bob", "B", 1, now, 1, now, 1))
	mock.ExpectQuery("SELECT user_id, permission_key").
		WithArgs(uint(2)).
		WillReturnRows(sqlmock.NewRows([]string{"user_id", "permission_key"}).
			AddRow(7, "rw"))

	matrix, err := NewPermissionService(db).GetGroupPermissionMatrix(2)
	require.NoError(t, err)
	// Root (id 1) is always shown; only Ada has a grant; Bob is filtered out.
	require.Len(t, matrix.Users, 2)
	assert.Equal(t, uint(1), matrix.Users[0].User.ID)
	assert.Equal(t, uint(7), matrix.Users[1].User.ID)
	assert.True(t, matrix.Users[1].Permissions["rw"])
	require.NoError(t, mock.ExpectationsWereMet())
}
