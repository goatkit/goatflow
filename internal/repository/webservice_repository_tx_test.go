package repository

import (
	"context"
	"errors"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
)

// Update must roll back the config change when the history insert fails
// instead of swallowing the history error.
func TestWebserviceUpdateHistoryFailureRollsBack(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectBegin()
	mock.ExpectExec("UPDATE gi_webservice_config").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), 9).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("SELECT EXISTS").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectExec("INSERT INTO gi_webservice_config_history").
		WillReturnError(errors.New("history boom"))
	mock.ExpectRollback()

	repo := NewWebserviceRepository(db)
	ws := &models.WebserviceConfig{ID: 9, Name: "ws", ValidID: 1, Config: &models.WebserviceConfigData{}}
	require.ErrorContains(t, repo.Update(context.Background(), ws, 1), "history boom")
	require.NoError(t, mock.ExpectationsWereMet())
}

// Delete runs both DELETEs in one transaction.
func TestWebserviceDeleteRollsBackOnSecondDeleteFailure(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM gi_webservice_config_history").
		WithArgs(9).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("DELETE FROM gi_webservice_config").
		WithArgs(9).
		WillReturnError(errors.New("boom"))
	mock.ExpectRollback()

	repo := NewWebserviceRepository(db)
	require.Error(t, repo.Delete(context.Background(), 9))
	require.NoError(t, mock.ExpectationsWereMet())
}
