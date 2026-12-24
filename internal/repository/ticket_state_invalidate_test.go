package repository

import (
	"context"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/lookups"
)

// Updating a ticket state must invalidate the lookup cache so a rename is
// visible to the next lookups.ID/Name call instead of serving stale rows.
func TestTicketStateUpdateInvalidatesLookupCache(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	ctx := context.Background()

	// Prime the cache for ticket_state.
	mock.ExpectQuery("SELECT id, name FROM ticket_state").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(1, "new"))
	id, err := lookups.ID(ctx, db, lookups.StateLookup, "new")
	require.NoError(t, err)
	require.Equal(t, 1, id)

	// Rename via the repository.
	mock.ExpectExec("UPDATE ticket_state").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, NewTicketStateRepository(db).Update(&models.TicketState{
		ID: 1, Name: "renamed", TypeID: 1, ValidID: 1,
		ChangeTime: time.Now(), ChangeBy: 1,
	}))

	// The next lookup must re-query and see the new name.
	mock.ExpectQuery("SELECT id, name FROM ticket_state").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(1, "renamed"))
	name, err := lookups.Name(ctx, db, lookups.StateLookup, 1)
	require.NoError(t, err)
	require.Equal(t, "renamed", name)
	require.NoError(t, mock.ExpectationsWereMet())
}
