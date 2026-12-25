package service

import (
	"context"
	"errors"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/repository"
	"github.com/goatkit/goatflow/internal/ticketnumber"
)

type fakeNumberGenerator struct{}

func (fakeNumberGenerator) Name() string      { return "Test" }
func (fakeNumberGenerator) IsDateBased() bool { return false }
func (fakeNumberGenerator) Next(context.Context, ticketnumber.CounterStore) (string, error) {
	return "100001", nil
}

type fakeCounterStore struct{}

func (fakeCounterStore) Add(context.Context, bool, int64) (int64, error) { return 1, nil }

func setFakeNumberGenerator(t *testing.T) {
	t.Helper()
	repository.SetTicketNumberGenerator(fakeNumberGenerator{}, fakeCounterStore{})
	t.Cleanup(func() { repository.SetTicketNumberGenerator(nil, nil) })
}

// expectTicketCreateFlow sets up the pre-transaction reads for a Create
// with an explicit state ID.
func expectTicketCreateFlow(mock sqlmock.Sqlmock, queueID, stateID int) {
	mock.ExpectQuery("SELECT EXISTS").
		WithArgs(queueID).
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	// Priority (default 3) and user (7) existence/validity checks.
	mock.ExpectQuery("SELECT valid_id FROM ticket_priority").
		WithArgs(3).
		WillReturnRows(sqlmock.NewRows([]string{"valid_id"}).AddRow(1))
	mock.ExpectQuery("SELECT valid_id FROM users").
		WithArgs(7).
		WillReturnRows(sqlmock.NewRows([]string{"valid_id"}).AddRow(1))
	mock.ExpectQuery("SELECT id, name, type_id, valid_id").
		WithArgs(stateID).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "type_id", "valid_id", "create_time", "create_by", "change_time", "change_by"}).
			AddRow(stateID, "new", 1, 1, time.Now(), 1, time.Now(), 1))
	mock.ExpectQuery("SELECT id, name FROM ticket_state_type").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(1, "new"))
}

// A successful Create commits ticket, history and article in one transaction.
func TestTicketServiceCreateCommitsTicketHistoryAndArticle(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	setFakeNumberGenerator(t)
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	expectTicketCreateFlow(mock, 1, 1)
	mock.ExpectBegin()
	mock.ExpectExec("SAVEPOINT ticket_create_retry").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("INSERT INTO ticket").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(99, 1))
	mock.ExpectExec("RELEASE SAVEPOINT ticket_create_retry").
		WillReturnResult(sqlmock.NewResult(0, 0))
	// History: resolve history type, then ticket type, then insert.
	mock.ExpectQuery("SELECT id FROM ticket_history_type").
		WithArgs("NewTicket").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectQuery("SELECT type_id FROM ticket").
		WithArgs(99).
		WillReturnRows(sqlmock.NewRows([]string{"type_id"}).AddRow(nil))
	mock.ExpectQuery("SELECT id FROM ticket_type").
		WithArgs("Unclassified").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	mock.ExpectExec("INSERT INTO ticket_history").
		WillReturnResult(sqlmock.NewResult(0, 1))
	// Initial article.
	mock.ExpectExec("INSERT INTO article").
		WillReturnResult(sqlmock.NewResult(5, 1))
	mock.ExpectExec("INSERT INTO article_data_mime").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE ticket").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	svc := NewTicketService(repository.NewTicketRepository(db),
		WithArticleRepository(repository.NewArticleRepository(db)))
	ticket, err := svc.Create(context.Background(), CreateTicketInput{
		Title: "Help", QueueID: 1, StateID: 1, UserID: 7, Body: "hello",
	})
	require.NoError(t, err)
	assert.Equal(t, 99, ticket.ID)
	require.NoError(t, mock.ExpectationsWereMet())
}

// If the initial article fails, the whole Create rolls back.
func TestTicketServiceCreateRollsBackOnArticleFailure(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	setFakeNumberGenerator(t)
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	expectTicketCreateFlow(mock, 1, 1)
	mock.ExpectBegin()
	mock.ExpectExec("SAVEPOINT ticket_create_retry").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("INSERT INTO ticket").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(99, 1))
	mock.ExpectExec("RELEASE SAVEPOINT ticket_create_retry").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT id FROM ticket_history_type").
		WithArgs("NewTicket").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectQuery("SELECT type_id FROM ticket").
		WithArgs(99).
		WillReturnRows(sqlmock.NewRows([]string{"type_id"}).AddRow(nil))
	mock.ExpectQuery("SELECT id FROM ticket_type").
		WithArgs("Unclassified").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	mock.ExpectExec("INSERT INTO ticket_history").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO article").
		WillReturnResult(sqlmock.NewResult(5, 1))
	mock.ExpectExec("INSERT INTO article_data_mime").
		WillReturnError(errors.New("mime boom"))
	mock.ExpectRollback()

	svc := NewTicketService(repository.NewTicketRepository(db),
		WithArticleRepository(repository.NewArticleRepository(db)))
	_, err = svc.Create(context.Background(), CreateTicketInput{
		Title: "Help", QueueID: 1, StateID: 1, UserID: 7, Body: "hello",
	})
	require.ErrorContains(t, err, "mime boom")
	require.NoError(t, mock.ExpectationsWereMet())
}
