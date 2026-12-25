package service

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
	platformmodels "github.com/goatkit/goatflow/internal/platform/models"

	_ "github.com/mattn/go-sqlite3"
)

type fakeSessionStore struct {
	sessions map[string]*platformmodels.Session
	created  []string
}

func (f *fakeSessionStore) CreateSession(userID int, login, userType, remoteAddr, userAgent string) (string, error) {
	id := "sess-" + login
	f.sessions[id] = &platformmodels.Session{SessionID: id, UserID: userID, UserLogin: login, UserType: userType, RemoteAddr: remoteAddr, UserAgent: userAgent}
	f.created = append(f.created, id)
	return id, nil
}
func (f *fakeSessionStore) GetSession(id string) (*platformmodels.Session, error) {
	if s, ok := f.sessions[id]; ok {
		return s, nil
	}
	return nil, errors.New("session not found")
}

func newTokenTestDB(t *testing.T) *sql.DB {
	t.Helper()
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	stmts := []string{
		`CREATE TABLE users (id INTEGER PRIMARY KEY, login TEXT, first_name TEXT, last_name TEXT, valid_id INTEGER)`,
		`CREATE TABLE customer_user (id INTEGER PRIMARY KEY, login TEXT, email TEXT, first_name TEXT, last_name TEXT, valid_id INTEGER)`,
		`CREATE TABLE "groups" (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE group_user (group_id INTEGER, user_id INTEGER)`,
		`INSERT INTO "groups" (id, name) VALUES (1, 'admin')`,
		`INSERT INTO users (id, login, first_name, last_name, valid_id) VALUES (1, 'alice', 'Alice', 'A', 1), (2, 'bob', 'Bob', 'B', 2), (3, 'carol', 'Carol', 'C', 1)`,
		`INSERT INTO group_user (group_id, user_id) VALUES (1, 3)`,
		`INSERT INTO customer_user (id, login, email, first_name, last_name, valid_id) VALUES (9, 'cust@example.test', 'cust@example.test', 'Cust', 'Omer', 1)`,
	}
	for _, s := range stmts {
		// sql-converted: statements are static literals from the slice above
		_, err := db.Exec(database.ConvertPlaceholders(s))
		require.NoError(t, err, s)
	}
	return db
}

func TestIssueTokensCreatesSessionAndBoundTokens(t *testing.T) {
	db := newTokenTestDB(t)
	store := &fakeSessionStore{sessions: map[string]*platformmodels.Session{}}
	svc := NewAuthService(db, auth.NewJWTManager("lifecycle-test-signing-key-0123456789", time.Hour), nil, nil, store)
	sid, access, refresh, err := svc.IssueTokens(&platformmodels.User{ID: 3, Login: "carol", Role: "Agent"}, "203.0.113.1", "test-agent", 0)
	require.NoError(t, err)
	assert.Equal(t, "sess-carol", sid)
	assert.Len(t, store.created, 1)

	claims, err := svc.jwtManager.ValidateToken(access)
	require.NoError(t, err)
	assert.Equal(t, sid, claims.SessionID)
	assert.True(t, claims.IsAdmin, "admin-group member must carry the admin flag")
	rclaims, err := svc.jwtManager.ValidateRefreshToken(refresh)
	require.NoError(t, err)
	assert.Equal(t, sid, rclaims.SessionID)
	assert.Equal(t, auth.AccountKindAgent, rclaims.Kind)

	user, err := svc.ValidateToken(access)
	require.NoError(t, err)
	assert.Equal(t, uint(3), user.ID)
	_, err = svc.ValidateToken(refresh)
	require.Error(t, err, "refresh token must not validate as an access token")
}

func TestIssueTokensWithoutSessionStoreFailsClosed(t *testing.T) {
	svc := NewAuthService(nil, auth.NewJWTManager("lifecycle-test-signing-key-0123456789", time.Hour), nil, nil, nil)
	_, _, _, err := svc.IssueTokens(&platformmodels.User{ID: 1, Login: "x"}, "", "", 0)
	require.ErrorContains(t, err, "session store unavailable")
}

func TestRefreshAgentPromotesAdminAndRejectsInvalidAndKilled(t *testing.T) {
	db := newTokenTestDB(t)
	store := &fakeSessionStore{sessions: map[string]*platformmodels.Session{}}
	svc := NewAuthService(db, auth.NewJWTManager("lifecycle-test-signing-key-0123456789", time.Hour), nil, nil, store)
	_, _, refresh, err := svc.IssueTokens(&platformmodels.User{ID: 3, Login: "carol", Role: "Agent"}, "", "", 0)
	require.NoError(t, err)

	user, newAccess, newRefresh, err := svc.Refresh(context.Background(), refresh)
	require.NoError(t, err)
	assert.Equal(t, "Admin", user.Role, "refresh must re-derive admin membership from the DB")
	assert.NotEmpty(t, newAccess)
	assert.NotEmpty(t, newRefresh)
	assert.NotEqual(t, refresh, newRefresh)

	// Bob is invalid (valid_id=2): refresh rejected.
	_, _, bobRefresh, err := svc.IssueTokens(&platformmodels.User{ID: 2, Login: "bob", Role: "Agent"}, "", "", 0)
	require.NoError(t, err)
	_, _, _, err = svc.Refresh(context.Background(), bobRefresh)
	require.ErrorIs(t, err, ErrRefreshRejected)

	// Killing the session ends the refresh chain even though the token is unexpired.
	sid, _, refresh2, err := svc.IssueTokens(&platformmodels.User{ID: 1, Login: "alice", Role: "Agent"}, "", "", 0)
	require.NoError(t, err)
	delete(store.sessions, sid)
	_, _, _, err = svc.Refresh(context.Background(), refresh2)
	require.ErrorIs(t, err, ErrRefreshRejected)

	// Garbage and access tokens are rejected identically.
	_, _, _, err = svc.Refresh(context.Background(), "not-a-token")
	require.ErrorIs(t, err, ErrRefreshRejected)
	_, access, _, err := svc.IssueTokens(&platformmodels.User{ID: 1, Login: "alice", Role: "Agent"}, "", "", 0)
	require.NoError(t, err)
	_, _, _, err = svc.Refresh(context.Background(), access)
	require.ErrorIs(t, err, ErrRefreshRejected)
}

func TestRefreshCustomerUsesCustomerUserRow(t *testing.T) {
	db := newTokenTestDB(t)
	store := &fakeSessionStore{sessions: map[string]*platformmodels.Session{}}
	svc := NewAuthService(db, auth.NewJWTManager("lifecycle-test-signing-key-0123456789", time.Hour), nil, nil, store)
	_, _, refresh, err := svc.IssueTokens(&platformmodels.User{ID: 9, Login: "cust@example.test", Role: "Customer"}, "", "", 0)
	require.NoError(t, err)
	user, _, _, err := svc.Refresh(context.Background(), refresh)
	require.NoError(t, err)
	assert.Equal(t, "Customer", user.Role)
	assert.Equal(t, "cust@example.test", user.Email)
	assert.Equal(t, "Cust", user.FirstName)
}
