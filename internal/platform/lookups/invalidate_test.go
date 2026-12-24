package lookups_test

import (
	"context"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/lookups"
)

// A cached lookup table must be re-queried after Invalidate, so a rename
// or delete performed by a write path is visible immediately.
func TestInvalidateForcesReload(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	ctx := context.Background()

	mock.ExpectQuery("SELECT id, name FROM ticket_state_type").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(1, "new"))
	id, err := lookups.ID(ctx, db, lookups.StateType, "new")
	require.NoError(t, err)
	require.Equal(t, 1, id)

	// Second lookup is served from the cache: no query expected.
	id, err = lookups.ID(ctx, db, lookups.StateType, "new")
	require.NoError(t, err)
	require.Equal(t, 1, id)

	lookups.Invalidate(db)

	// After invalidation the renamed row is fetched again.
	mock.ExpectQuery("SELECT id, name FROM ticket_state_type").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(1, "renamed"))
	name, err := lookups.Name(ctx, db, lookups.StateType, 1)
	require.NoError(t, err)
	require.Equal(t, "renamed", name)
	require.NoError(t, mock.ExpectationsWereMet())
}
