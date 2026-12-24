package repository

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

func setupAPITokenDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:apitokentest?mode=memory&cache=shared")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	// sql-converted: static DDL literal
	_, err = db.Exec(database.ConvertPlaceholders(`CREATE TABLE user_api_tokens ( id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, user_type TEXT NOT NULL,
		name TEXT, prefix TEXT, token_hash TEXT, scopes TEXT, expires_at DATETIME, last_used_at DATETIME,
		last_used_ip TEXT, rate_limit INTEGER, created_at DATETIME, created_by INTEGER, revoked_at DATETIME, revoked_by INTEGER)`))
	require.NoError(t, err)
	// sql-converted: static DDL literal
	_, err = db.Exec(database.ConvertPlaceholders(`CREATE TABLE users (id INTEGER PRIMARY KEY, valid_id INTEGER)`))
	require.NoError(t, err)
	// sql-converted: static DDL literal
	_, err = db.Exec(database.ConvertPlaceholders(`CREATE TABLE customer_user (id INTEGER PRIMARY KEY, valid_id INTEGER)`))
	require.NoError(t, err)
	return db
}

func mkToken(userID int, typ models.APITokenUserType, name, prefix string) *models.APIToken {
	return &models.APIToken{UserID: userID, UserType: typ, Name: name, Prefix: prefix,
		TokenHash: "hash-" + prefix, Scopes: []string{"read", "write"}, RateLimit: 60,
		CreatedAt: time.Now().UTC(), CreatedBy: sql.NullInt64{Int64: 1, Valid: true}}
}

func TestAPITokenRepositoryLifecycle(t *testing.T) {
	ctx := context.Background()
	repo := NewAPITokenRepository(setupAPITokenDB(t))

	id, err := repo.Create(ctx, mkToken(7, models.APITokenUserAgent, "cli", "gf_aaa"))
	require.NoError(t, err)
	require.NotZero(t, id)

	got, err := repo.GetByID(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "cli", got.Name)
	assert.Equal(t, []string{"read", "write"}, got.Scopes, "scopes must round-trip through JSON column")
	assert.Equal(t, 60, got.RateLimit)

	// GetByPrefix finds only active tokens; UpdateLastUsed persists.
	byPrefix, err := repo.GetByPrefix(ctx, "gf_aaa")
	require.NoError(t, err)
	require.Len(t, byPrefix, 1)
	require.NoError(t, repo.UpdateLastUsed(ctx, id, "10.0.0.9"))
	got, err = repo.GetByID(ctx, id)
	require.NoError(t, err)
	require.True(t, got.LastUsedAt.Valid)
	assert.Equal(t, "10.0.0.9", got.LastUsedIP.String)

	// Revoke is a soft delete: row remains, prefix lookup hides it, double-revoke errors.
	require.NoError(t, repo.Revoke(ctx, id, 42))
	got, err = repo.GetByID(ctx, id)
	require.NoError(t, err)
	require.True(t, got.RevokedAt.Valid)
	assert.Equal(t, int64(42), got.RevokedBy.Int64)
	byPrefix, err = repo.GetByPrefix(ctx, "gf_aaa")
	require.NoError(t, err)
	assert.Empty(t, byPrefix)
	assert.Error(t, repo.Revoke(ctx, id, 42), "second revoke must fail")

	// ListAll respects includeRevoked; ListByUser scopes by owner+type.
	_, err = repo.Create(ctx, mkToken(7, models.APITokenUserAgent, "second", "gf_bbb"))
	require.NoError(t, err)
	_, err = repo.Create(ctx, mkToken(7, models.APITokenUserCustomer, "cust", "gf_ccc"))
	require.NoError(t, err)
	active, err := repo.ListAll(ctx, false)
	require.NoError(t, err)
	assert.Len(t, active, 2)
	all, err := repo.ListAll(ctx, true)
	require.NoError(t, err)
	assert.Len(t, all, 3)
	agentTokens, err := repo.ListByUser(ctx, 7, models.APITokenUserAgent)
	require.NoError(t, err)
	assert.Len(t, agentTokens, 2)
	custTokens, err := repo.ListByUser(ctx, 7, models.APITokenUserCustomer)
	require.NoError(t, err)
	assert.Len(t, custTokens, 1)

	missing, err := repo.GetByID(ctx, 99999)
	require.NoError(t, err)
	assert.Nil(t, missing, "missing token must return nil token (not a phantom row)")
}

func TestAPITokenOwnerIsValid(t *testing.T) {
	ctx := context.Background()
	db := setupAPITokenDB(t)
	repo := NewAPITokenRepository(db)
	// sql-converted: static seed literal
	_, err := db.Exec(database.ConvertPlaceholders(`INSERT INTO users VALUES (1,1),(2,0)`))
	require.NoError(t, err)
	// sql-converted: static seed literal
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO customer_user VALUES (5,1)`))
	require.NoError(t, err)

	valid, err := repo.OwnerIsValid(ctx, 1, models.APITokenUserAgent)
	require.NoError(t, err)
	assert.True(t, valid)
	valid, err = repo.OwnerIsValid(ctx, 2, models.APITokenUserAgent)
	require.NoError(t, err)
	assert.False(t, valid, "valid_id=0 owner must be rejected")
	valid, err = repo.OwnerIsValid(ctx, 99, models.APITokenUserAgent)
	require.NoError(t, err)
	assert.False(t, valid, "missing owner must be rejected")
	valid, err = repo.OwnerIsValid(ctx, 5, models.APITokenUserCustomer)
	require.NoError(t, err)
	assert.True(t, valid)
	// Same id in the wrong table must not leak validity across user types.
	valid, err = repo.OwnerIsValid(ctx, 1, models.APITokenUserCustomer)
	require.NoError(t, err)
	assert.False(t, valid)
	_, err = repo.OwnerIsValid(ctx, 1, "bogus")
	assert.Error(t, err)
}
