package service

import (
	"context"
	"database/sql"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
)

func setupAPITokenServiceDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:svctokentest?mode=memory&cache=shared")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(database.ConvertPlaceholders(`CREATE TABLE user_api_tokens (
		id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, user_type TEXT NOT NULL,
		name TEXT, prefix TEXT, token_hash TEXT, scopes TEXT, expires_at DATETIME, last_used_at DATETIME,
		last_used_ip TEXT, rate_limit INTEGER, created_at DATETIME, created_by INTEGER, revoked_at DATETIME, revoked_by INTEGER)`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`CREATE TABLE users (id INTEGER PRIMARY KEY, valid_id INTEGER)`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`CREATE TABLE customer_user (id INTEGER PRIMARY KEY, valid_id INTEGER)`))
	require.NoError(t, err)
	return db
}

func TestAPITokenServiceGenerateVerifyRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := setupAPITokenServiceDB(t)
	_, err := db.Exec(database.ConvertPlaceholders(`INSERT INTO users VALUES (7,1)`))
	require.NoError(t, err)
	svc := NewAPITokenService(db)

	resp, err := svc.GenerateToken(ctx, &models.APITokenCreateRequest{Name: "cli", Scopes: []string{"tickets:read"}, ExpiresIn: "30d"}, 7, models.APITokenUserAgent, 7)
	require.NoError(t, err)
	require.NotEmpty(t, resp.Token)
	assert.Contains(t, resp.Token, "gf_")

	// The raw token verifies and resolves to the owning user; the hash alone is never returned.
	verified, err := svc.VerifyToken(ctx, resp.Token)
	require.NoError(t, err)
	assert.Equal(t, 7, verified.UserID)
	assert.Equal(t, "cli", verified.Name)
	assert.Equal(t, resp.ID, verified.ID)

	// Wrong token / malformed / unknown prefix all rejected.
	_, err = svc.VerifyToken(ctx, resp.Token+"x")
	assert.Error(t, err)
	_, err = svc.VerifyToken(ctx, "not-a-token")
	assert.Error(t, err)
	_, err = svc.VerifyToken(ctx, "gf_deadbeef_"+"0")
	assert.Error(t, err)

	// List reflects active state; UpdateLastUsed persists through the service.
	items, err := svc.ListUserTokens(ctx, 7, models.APITokenUserAgent)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.True(t, items[0].IsActive)
	require.NoError(t, svc.UpdateLastUsed(ctx, resp.ID, "192.0.2.1"))

	// Ownership enforcement: another user cannot revoke, owner can; revoked token stops verifying.
	assert.Error(t, svc.RevokeToken(ctx, resp.ID, 8, models.APITokenUserAgent, 8))
	require.NoError(t, svc.RevokeToken(ctx, resp.ID, 7, models.APITokenUserAgent, 7))
	_, err = svc.VerifyToken(ctx, resp.Token)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "token not found", "revoked tokens are hidden by prefix lookup, indistinguishable from unknown")
}

func TestAPITokenServiceOwnerDisabledAndValidation(t *testing.T) {
	ctx := context.Background()
	db := setupAPITokenServiceDB(t)
	_, err := db.Exec(database.ConvertPlaceholders(`INSERT INTO users VALUES (9,1)`))
	require.NoError(t, err)
	svc := NewAPITokenService(db)

	resp, err := svc.GenerateToken(ctx, &models.APITokenCreateRequest{Name: "cli", Scopes: []string{"tickets:read"}, ExpiresIn: "never"}, 9, models.APITokenUserAgent, 9)
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`UPDATE users SET valid_id=0 WHERE id=9`))
	require.NoError(t, err)
	_, err = svc.VerifyToken(ctx, resp.Token)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "owner disabled", "disabling the account must kill live tokens")

	// Scope rules: unknown scope rejected; customers cannot take admin scopes; agents can.
	_, err = svc.GenerateToken(ctx, &models.APITokenCreateRequest{Name: "x", Scopes: []string{"bogus:scope"}}, 9, models.APITokenUserAgent, 9)
	assert.Error(t, err)
	_, err = svc.GenerateToken(ctx, &models.APITokenCreateRequest{Name: "x", Scopes: []string{"admin:*"}}, 9, models.APITokenUserCustomer, 9)
	assert.Error(t, err)
	_, err = svc.GenerateToken(ctx, &models.APITokenCreateRequest{Name: "x", Scopes: []string{"admin:*"}, ExpiresIn: "1y"}, 9, models.APITokenUserAgent, 9)
	require.NoError(t, err)

	// Expiration formats: bad unit / zero rejected, month approximated.
	for _, bad := range []string{"30w", "0d", "-5d", "abc"} {
		_, err := svc.GenerateToken(ctx, &models.APITokenCreateRequest{Name: "x", ExpiresIn: bad}, 9, models.APITokenUserAgent, 9)
		assert.Error(t, err, bad)
	}
	d, err := parseExpiration("2m")
	require.NoError(t, err)
	assert.Equal(t, 60*24*time.Hour, d) // 2 * 30 days
}
