package repository

import (
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// SyncGroups is authoritative: it deletes every existing membership
// before inserting the desired set, in one transaction. A claim set
// without "admin" therefore revokes a previously granted admin
// membership, and an empty set clears all memberships.
func TestUserRepositorySyncGroupsIsAuthoritative(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")

	t.Run("deletes then inserts only the desired groups", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		mock.ExpectBegin()
		mock.ExpectExec("DELETE FROM group_user").WithArgs(42).WillReturnResult(sqlmock.NewResult(0, 2))
		mock.ExpectExec("INSERT INTO group_user").WithArgs(42, "users", 42).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		repo := NewUserRepository(db)
		require.NoError(t, repo.SyncGroups(42, []string{"users"}))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("empty set clears all memberships", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		mock.ExpectBegin()
		mock.ExpectExec("DELETE FROM group_user").WithArgs(42).WillReturnResult(sqlmock.NewResult(0, 2))
		mock.ExpectCommit()

		repo := NewUserRepository(db)
		require.NoError(t, repo.SyncGroups(42, nil))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("duplicate and empty names are inserted once", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		mock.ExpectBegin()
		mock.ExpectExec("DELETE FROM group_user").WithArgs(7).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("INSERT INTO group_user").WithArgs(7, "support", 7).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		repo := NewUserRepository(db)
		require.NoError(t, repo.SyncGroups(7, []string{"support", "support", ""}))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("delete failure rolls back", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		mock.ExpectBegin()
		mock.ExpectExec("DELETE FROM group_user").WithArgs(42).WillReturnError(assert.AnError)
		mock.ExpectRollback()

		repo := NewUserRepository(db)
		require.Error(t, repo.SyncGroups(42, []string{"users"}))
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestUserRepositoryAddUserToGroupDoesNotDuplicate(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	mock.ExpectExec("INSERT INTO group_user").WithArgs(42, "admin", 42).WillReturnResult(sqlmock.NewResult(0, 1))

	repo := NewUserRepository(db)
	require.NoError(t, repo.AddUserToGroup(42, "admin"))
	require.NoError(t, mock.ExpectationsWereMet())
}
