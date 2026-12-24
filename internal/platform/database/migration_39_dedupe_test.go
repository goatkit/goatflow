package database

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Migration 000039 must keep the FIRST duplicate group_user row, matching
// the MySQL migration (ROW_NUMBER() ORDER BY insertion, deleting rn > 1).
// The previous PostgreSQL form kept the last row (a.ctid < b.ctid).
func TestMigration39DedupeKeepsFirstRow(t *testing.T) {
	db := migrateTestDB(t)
	if !IsPostgreSQL() {
		t.Skip("migration 000039 PostgreSQL dedupe test needs a PostgreSQL test DB")
	}
	const (
		userID  = 990039001
		groupID = 990039002
	)
	cleanup := func() {
		_, _ = db.Exec(ConvertPlaceholders("DELETE FROM group_user WHERE user_id = ?"), userID)
		// Restore the unique index in case the test failed before running
		// the migration.
		_, _ = db.Exec(ConvertPlaceholders("CREATE UNIQUE INDEX IF NOT EXISTS uk_group_user_user_group_perm ON group_user (user_id, group_id, permission_key)"))
	}
	t.Cleanup(cleanup)

	_, err := db.Exec(ConvertPlaceholders("DROP INDEX IF EXISTS uk_group_user_user_group_perm"))
	require.NoError(t, err)

	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	for i := range 3 {
		// create_by marks insertion order: 1 is the first row.
		_, err = db.Exec(ConvertPlaceholders(
			"INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by) VALUES (?, ?, 'rw', ?, ?, ?, ?)"),
			userID, groupID, base.Add(time.Duration(i)*time.Minute), i+1, base, i+1)
		require.NoError(t, err)
	}

	content, err := os.ReadFile(filepath.Join("..", "..", "..", "migrations", "postgres", "000039_group_user_unique.up.sql"))
	require.NoError(t, err)
	_, err = db.Exec(ConvertPlaceholders(string(content)))
	require.NoError(t, err)

	var rows int
	var keptBy int
	require.NoError(t, db.QueryRow(ConvertPlaceholders(
		"SELECT COUNT(*), MIN(create_by) FROM group_user WHERE user_id = ? AND group_id = ? AND permission_key = 'rw'"),
		userID, groupID).Scan(&rows, &keptBy))
	require.Equal(t, 1, rows, "dedupe must leave exactly one row")
	require.Equal(t, 1, keptBy, "dedupe must keep the first row (create_by=1), not the last")
}
