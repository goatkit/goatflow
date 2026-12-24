package tasks

import (
	"context"
	"fmt"
	"log"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/repository"
	"github.com/goatkit/goatflow/internal/service"
)

// TestSessionCleanupUsesConfiguredMaxAge: with no config loaded the system
// max is the 16h default, so a 24h-old but recently-active session must be
// removed. The old hardcoded 7-day max kept it.
func TestSessionCleanupUsesConfiguredMaxAge(t *testing.T) {
	if err := database.InitTestDB(); err != nil {
		t.Skip("Database not available, skipping integration test")
	}
	db, err := database.GetDB()
	if err != nil || db == nil {
		t.Skip("Database not available, skipping integration test")
	}

	sessionID := fmt.Sprintf("cleanup-max-%d", time.Now().UnixNano())
	insert := func(key, value string) {
		t.Helper()
		_, err := db.Exec(database.ConvertPlaceholders(
			`INSERT INTO sessions (session_id, data_key, data_value, serialized) VALUES (?, ?, ?, 0)`), sessionID, key, value)
		require.NoError(t, err)
	}
	insert("CreateTime", time.Now().Add(-24*time.Hour).Format(time.RFC3339))
	insert("LastRequest", time.Now().Format(time.RFC3339))
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM sessions WHERE session_id = ?`), sessionID)
	})

	task := &SessionCleanupTask{
		sessionSvc: service.NewSessionService(repository.NewSessionRepository(db)),
		logger:     log.New(log.Writer(), "[TEST] ", log.LstdFlags),
	}
	require.NoError(t, task.Run(context.Background()))

	var count int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM sessions WHERE session_id = ?`), sessionID).Scan(&count))
	assert.Zero(t, count, "session past the configured max age must be cleaned up")
}
