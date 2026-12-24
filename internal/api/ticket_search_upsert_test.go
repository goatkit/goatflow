package api

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Inserting the same search_profile entry twice must be idempotent via the
// unique (login, profile_name, profile_key, profile_value) key, not a
// duplicate-key error or a duplicate row.
func TestUpsertSavedSearchEntryIdempotent(t *testing.T) {
	if err := database.InitTestDB(); err != nil {
		t.Skip("Database not available, skipping integration test")
	}
	db, err := database.GetDB()
	require.NoError(t, err)

	// Ensure the unique index exists even on a test DB volume migrated
	// before 000038; tolerate it already being present.
	if database.IsMySQL() {
		_, _ = db.Exec(database.ConvertPlaceholders("ALTER TABLE search_profile ADD UNIQUE KEY uk_search_profile_entry (login, profile_name, profile_key, profile_value)"))
	} else {
		_, err := db.Exec(database.ConvertPlaceholders("CREATE UNIQUE INDEX IF NOT EXISTS uk_search_profile_entry ON search_profile (login, profile_name, profile_key, profile_value)"))
		require.NoError(t, err)
	}

	const login, name = "upsert-test-login", "upsert-test-profile"
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM search_profile WHERE login = ? AND profile_name = ?"), login, name)
	})
	_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM search_profile WHERE login = ? AND profile_name = ?"), login, name)

	for range 2 {
		tx, err := db.BeginTx(context.Background(), nil)
		require.NoError(t, err)
		require.NoError(t, upsertSavedSearchEntry(tx, login, name, "SCALAR", "Fulltext", "needle"))
		require.NoError(t, tx.Commit())
	}

	var n int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT COUNT(*) FROM search_profile WHERE login = ? AND profile_name = ? AND profile_key = ? AND profile_value = ?"),
		login, name, "Fulltext", "needle").Scan(&n))
	require.Equal(t, 1, n)
}
