package process

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

func TestWave4UpsertDynamicFieldTextInsertTrimReplaceBlank(t *testing.T) {
	db := newProcessSQLiteDB(t)
	r := NewRepository(db)
	ctx := context.Background()

	require.NoError(t, r.upsertDynamicFieldText(ctx, 11, 101, "  hello  "))
	var got string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT value_text FROM dynamic_field_value WHERE field_id = ? AND object_id = ?"), 11, 101).Scan(&got))
	assert.Equal(t, "hello", got)

	// Re-upsert replaces, never duplicates.
	require.NoError(t, r.upsertDynamicFieldText(ctx, 11, 101, "second"))
	var n int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT COUNT(*) FROM dynamic_field_value WHERE field_id = ? AND object_id = ?"), 11, 101).Scan(&n))
	assert.Equal(t, 1, n)
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT value_text FROM dynamic_field_value WHERE field_id = ? AND object_id = ?"), 11, 101).Scan(&got))
	assert.Equal(t, "second", got)

	// Blank (whitespace-only) deletes the stored value.
	require.NoError(t, r.upsertDynamicFieldText(ctx, 11, 101, "   "))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT COUNT(*) FROM dynamic_field_value WHERE field_id = ? AND object_id = ?"), 11, 101).Scan(&n))
	assert.Equal(t, 0, n)
}

func TestWave4DeleteProcessPreferenceWith(t *testing.T) {
	db := newProcessSQLiteDB(t)
	_, err := db.Exec(database.ConvertPlaceholders(`INSERT INTO pm_process_preferences (process_entity_id, preferences_key, preferences_value) VALUES (?, ?, ?)`), "P-1", "key", "v")
	require.NoError(t, err)
	require.NoError(t, deleteProcessPreferenceWith(context.Background(), db, "P-1", "key"))
	var n int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT COUNT(*) FROM pm_process_preferences WHERE process_entity_id = ?"), "P-1").Scan(&n))
	assert.Equal(t, 0, n, "trimmed key/entity must match stored row")
	// Deleting again is a no-op, not an error.
	require.NoError(t, deleteProcessPreferenceWith(context.Background(), db, "P-1", "key"))
}

func TestWave4EnsureStepSLADynamicFieldsWithCreatesFour(t *testing.T) {
	db := newProcessSQLiteDB(t)
	r := NewRepository(db)
	entered, deadline, notify, cal, err := r.ensureStepSLADynamicFieldsWith(context.Background(), db, 1)
	require.NoError(t, err)
	assert.NotZero(t, entered)
	assert.NotZero(t, deadline)
	assert.NotZero(t, notify)
	assert.NotZero(t, cal)
	// Idempotent: second call reuses the same field ids.
	entered2, deadline2, notify2, cal2, err := r.ensureStepSLADynamicFieldsWith(context.Background(), db, 1)
	require.NoError(t, err)
	assert.Equal(t, entered, entered2)
	assert.Equal(t, deadline, deadline2)
	assert.Equal(t, notify, notify2)
	assert.Equal(t, cal, cal2)
}
