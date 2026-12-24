package selfservice

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// TestKillSessionsMatchesEmailTypedLogin: a pending session recorded under
// the identifier as typed (the account's email) must still be killed by a
// password reset for that account, not only sessions under the login.
func TestKillSessionsMatchesEmailTypedLogin(t *testing.T) {
	if err := database.InitTestDB(); err != nil {
		t.Skip("Database not available, skipping integration test")
	}
	db, err := database.GetDB()
	if err != nil || db == nil {
		t.Skip("Database not available, skipping integration test")
	}

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	login := "resetagent" + suffix
	email := login + "@example.test"
	other := "other" + suffix

	insertSession := func(sessionID, userLogin, userType string) {
		t.Helper()
		_, err := db.Exec(database.ConvertPlaceholders(
			`INSERT INTO sessions (session_id, data_key, data_value, serialized) VALUES (?, 'UserLogin', ?, 0)`), sessionID, userLogin)
		require.NoError(t, err)
		_, err = db.Exec(database.ConvertPlaceholders(
			`INSERT INTO sessions (session_id, data_key, data_value, serialized) VALUES (?, 'UserType', ?, 0)`), sessionID, userType)
		require.NoError(t, err)
	}
	insertSession("email-typed-"+suffix, email, "User")   // login typed as email
	insertSession("canonical-"+suffix, login, "User")     // canonical login
	insertSession("unrelated-"+suffix, other, "User")     // must survive
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM sessions WHERE session_id LIKE ?`), "%-"+suffix)
	})

	s := &store{db: db}
	n, err := s.killSessions(context.Background(), &Account{Type: UserAgent, Login: login, Email: email})
	require.NoError(t, err)
	assert.Equal(t, 2, n)

	var count int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM sessions WHERE session_id = ?`), "unrelated-"+suffix).Scan(&count))
	assert.Equal(t, 2, count, "unrelated session (2 rows) survives")
}
