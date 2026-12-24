package service

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// OnboardCustomer must roll back the company insert when a portal-user
// insert fails: no partial state, and no success result published.
func TestOnboardCustomerRollsBackOnUserFailure(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO customer_company").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO customer_user").
		WillReturnError(errors.New("duplicate login"))
	mock.ExpectRollback()

	svc := NewSetupAssistantService(db, nil)
	res := svc.OnboardCustomer(context.Background(), OnboardCustomerRequest{
		CustomerID: "ACME", Name: "Acme",
		Users: []CustomerUserInput{{Login: "ada", Email: "ada@example.com"}},
	})
	assert.False(t, res.Success)
	assert.Contains(t, res.Error, "ada")
	assert.Empty(t, res.UsersCreated, "rolled-back users must not be reported")
	assert.Empty(t, res.CustomerID)
	require.NoError(t, mock.ExpectationsWereMet())
}

// CreateAgent commits the user and its group grants in one transaction.
func TestCreateAgentCommitsInOneTransaction(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO users").
		WillReturnResult(sqlmock.NewResult(12, 1))
	mock.ExpectQuery("SELECT valid_id FROM groups").
		WithArgs(3).
		WillReturnRows(sqlmock.NewRows([]string{"valid_id"}).AddRow(1))
	mock.ExpectExec("INSERT INTO group_user").
		WithArgs(12, 3, 3, 3, 12).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	svc := NewSetupAssistantService(db, nil)
	id, err := svc.CreateAgent(context.Background(), "ada", "Ada", "L", "", []int{3}, 3)
	require.NoError(t, err)
	assert.Equal(t, 12, id)
	require.NoError(t, mock.ExpectationsWereMet())
}

// A group-assignment failure rolls the newly created user back.
func TestCreateAgentRollsBackOnGroupFailure(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO users").
		WillReturnResult(sqlmock.NewResult(12, 1))
	mock.ExpectQuery("SELECT valid_id FROM groups").
		WithArgs(3).
		WillReturnRows(sqlmock.NewRows([]string{"valid_id"}).AddRow(1))
	mock.ExpectExec("INSERT INTO group_user").
		WillReturnError(errors.New("no such group"))
	mock.ExpectRollback()

	svc := NewSetupAssistantService(db, nil)
	_, err = svc.CreateAgent(context.Background(), "ada", "Ada", "L", "", []int{3}, 3)
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// AssignAgentToGroups distinguishes a missing agent (ErrNoRows) from a
// query failure, and uses one idempotent INSERT ... SELECT per group.
func TestAssignAgentToGroupsMissingAgent(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT 1 FROM users").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectRollback()

	svc := NewSetupAssistantService(db, nil)
	require.ErrorContains(t, svc.AssignAgentToGroups(context.Background(), 99, []int{1}, 1), "agent not found")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAssignAgentToGroupsCommits(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT 1 FROM users").
		WithArgs(7).
		WillReturnRows(sqlmock.NewRows([]string{"one"}).AddRow(1))
	mock.ExpectQuery("SELECT valid_id FROM groups").
		WithArgs(2).
		WillReturnRows(sqlmock.NewRows([]string{"valid_id"}).AddRow(1))
	mock.ExpectExec("INSERT INTO group_user").
		WithArgs(7, 1, 1, 2, 7).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	svc := NewSetupAssistantService(db, nil)
	require.NoError(t, svc.AssignAgentToGroups(context.Background(), 7, []int{2}, 1))
	require.NoError(t, mock.ExpectationsWereMet())
}

// A disabled group must error and roll back, not silently insert nothing.
func TestAssignAgentToGroupsDisabledGroupRollsBack(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT 1 FROM users").
		WithArgs(7).
		WillReturnRows(sqlmock.NewRows([]string{"one"}).AddRow(1))
	mock.ExpectQuery("SELECT valid_id FROM groups").
		WithArgs(2).
		WillReturnRows(sqlmock.NewRows([]string{"valid_id"}).AddRow(2))
	mock.ExpectRollback()

	svc := NewSetupAssistantService(db, nil)
	err = svc.AssignAgentToGroups(context.Background(), 7, []int{2}, 1)
	require.ErrorIs(t, err, ErrInvalidGroup)
	require.NoError(t, mock.ExpectationsWereMet())
}

// A nonexistent group must error and roll the created agent back.
func TestCreateAgentNonexistentGroupRollsBack(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO users").
		WillReturnResult(sqlmock.NewResult(12, 1))
	mock.ExpectQuery("SELECT valid_id FROM groups").
		WithArgs(99).
		WillReturnError(sql.ErrNoRows)
	mock.ExpectRollback()

	svc := NewSetupAssistantService(db, nil)
	_, err = svc.CreateAgent(context.Background(), "ada", "Ada", "L", "", []int{99}, 3)
	require.ErrorIs(t, err, ErrInvalidGroup)
	require.NoError(t, mock.ExpectationsWereMet())
}
