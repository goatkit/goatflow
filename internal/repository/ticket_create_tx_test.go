package repository

import (
	"context"
	"errors"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/ticketnumber"
)

type seqTicketGen struct {
	values []string
	i      int
}

func (g *seqTicketGen) Name() string      { return "Random" }
func (g *seqTicketGen) IsDateBased() bool { return false }
func (g *seqTicketGen) Next(context.Context, ticketnumber.CounterStore) (string, error) {
	v := g.values[g.i]
	g.i++
	return v, nil
}

type noopCounterStore struct{}

func (noopCounterStore) Add(context.Context, bool, int64) (int64, error) { return 1, nil }

// A random TN collision on PostgreSQL aborts the transaction; CreateTx must
// roll back to a savepoint and retry instead of failing on the aborted tx.
func TestCreateTxRetriesAfterUniqueCollisionViaSavepoint(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "postgres")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectBegin()
	mock.ExpectExec("SAVEPOINT ticket_create_retry").
		WillReturnResult(sqlmock.NewResult(0, 0))
	// The insert goes through the cached DB adapter (PostgreSQL uses
	// QueryRow/RETURNING, MySQL uses Exec); the savepoint behaviour under
	// test is the same either way.
	if _, isMySQL := database.GetAdapter().(*database.MySQLAdapter); isMySQL {
		mock.ExpectExec("INSERT INTO ticket").
			WillReturnError(errors.New(`duplicate key value violates unique constraint "uq_ticket_tn"`))
	} else {
		mock.ExpectQuery("INSERT INTO ticket").
			WillReturnError(errors.New(`duplicate key value violates unique constraint "uq_ticket_tn"`))
	}
	mock.ExpectExec("ROLLBACK TO SAVEPOINT ticket_create_retry").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("SAVEPOINT ticket_create_retry").
		WillReturnResult(sqlmock.NewResult(0, 0))
	if _, isMySQL := database.GetAdapter().(*database.MySQLAdapter); isMySQL {
		mock.ExpectExec("INSERT INTO ticket").
			WillReturnResult(sqlmock.NewResult(42, 1))
	} else {
		mock.ExpectQuery("INSERT INTO ticket").
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(42))
	}
	mock.ExpectExec("RELEASE SAVEPOINT ticket_create_retry").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()

	r := &TicketRepository{db: db, generator: &seqTicketGen{values: []string{"111", "222"}}, store: noopCounterStore{}}
	tx, err := db.Begin()
	require.NoError(t, err)
	ticket := &models.Ticket{Title: "retry me"}
	require.NoError(t, r.CreateTx(context.Background(), tx, ticket))
	assert.Equal(t, "222", ticket.TicketNumber)
	assert.Equal(t, 42, ticket.ID)
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}
