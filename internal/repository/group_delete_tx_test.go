package repository

import (
	"errors"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

// Delete runs both DELETEs in one transaction: a failure of the group
// delete rolls back the membership delete.
func TestGroupDeleteRollsBackOnSecondDeleteFailure(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM group_user").
		WithArgs(uint(5)).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec("DELETE FROM groups").
		WithArgs(uint(5)).
		WillReturnError(errors.New("boom"))
	mock.ExpectRollback()

	repo := NewGroupRepository(db)
	require.Error(t, repo.Delete(5))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGroupDeleteCommitsBothDeletes(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM group_user").
		WithArgs(uint(5)).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec("DELETE FROM groups").
		WithArgs(uint(5)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	repo := NewGroupRepository(db)
	require.NoError(t, repo.Delete(5))
	require.NoError(t, mock.ExpectationsWereMet())
}
