package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/repository"
)

func TestWave4GenerateSessionIDUniqueAndNonEmpty(t *testing.T) {
	s := &SessionService{}
	seen := map[string]bool{}
	for range 20 {
		id, err := s.generateSessionID()
		require.NoError(t, err)
		assert.NotEmpty(t, id)
		assert.False(t, seen[id], "session ids must be unique")
		seen[id] = true
	}
}

func TestWave4CustomerPreferencesSetIsIdempotent(t *testing.T) {
	require.NoError(t, database.InitTestDB())
	db, err := database.GetDB()
	require.NoError(t, err)
	svc := NewCustomerPreferencesService(db)
	user := "wave4-cust-" + time.Now().Format("150405.000000")
	defer func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM customer_preferences WHERE user_id = ?"), user)
	}()
	require.NoError(t, svc.SetPreference(user, "theme", "dark"))
	require.NoError(t, svc.SetPreference(user, "theme", "light"))
	var n int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT COUNT(*) FROM customer_preferences WHERE user_id = ? AND preferences_key = ?"), user, "theme").Scan(&n))
	assert.Equal(t, 1, n, "second set must replace, not duplicate")
	v, err := svc.GetPreference(user, "theme")
	require.NoError(t, err)
	assert.Equal(t, "light", v)
}

func TestWave4PermissionServiceMatrixAndRemoveAll(t *testing.T) {
	require.NoError(t, database.InitTestDB())
	db, err := database.GetDB()
	require.NoError(t, err)
	// Missing user -> error surfaces (not an empty matrix).
	_, err = NewPermissionService(db).GetUserPermissionMatrix(987654321)
	require.Error(t, err)
	assert.ErrorContains(t, err, "failed to get user")
	// RemoveAll on a user with no grants is a successful no-op.
	require.NoError(t, NewPermissionService(db).RemoveAllUserPermissions(987654321))
	_ = repository.NewPermissionRepository(db)
}
