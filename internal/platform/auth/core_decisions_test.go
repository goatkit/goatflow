package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/goatkit/goatflow/internal/platform/database"
	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
)

// --- JWT lifecycle decisions ---

func TestJWTAccessTokenRequiresSessionAndBindsClaims(t *testing.T) {
	m := NewJWTManager("test-secret-key-for-jwt-tests-32-chars!", time.Hour)
	_, err := m.GenerateTokenWithLogin("", 7, "alice", "alice@example.com", "Agent", true, 3)
	require.ErrorContains(t, err, "session id")

	tok, err := m.GenerateTokenWithLogin("sess-1", 7, "alice", "alice@example.com", "Agent", true, 3)
	require.NoError(t, err)
	claims, err := m.ValidateToken(tok)
	require.NoError(t, err)
	assert.Equal(t, uint(7), claims.UserID)
	assert.Equal(t, "sess-1", claims.SessionID)
	assert.Equal(t, TokenTypeAccess, claims.TokenType)
	assert.True(t, claims.IsAdmin)
	assert.Equal(t, uint(3), claims.TenantID)
}

func TestJWTAccessAndRefreshTokensAreNotInterchangeable(t *testing.T) {
	m := NewJWTManager("test-secret-key-for-jwt-tests-32-chars!", time.Hour)
	access, err := m.GenerateTokenWithLogin("sess-1", 7, "alice", "alice@example.com", "Agent", false, 0)
	require.NoError(t, err)
	refresh, err := m.GenerateRefreshToken(AccountKindAgent, 7, "alice", "sess-1")
	require.NoError(t, err)

	// A refresh token must never pass as an access token, and vice versa.
	_, err = m.ValidateToken(refresh)
	assert.ErrorIs(t, err, ErrInvalidToken)
	_, err = m.ValidateRefreshToken(access)
	assert.ErrorIs(t, err, ErrInvalidToken)

	rc, err := m.ValidateRefreshToken(refresh)
	require.NoError(t, err)
	assert.Equal(t, AccountKindAgent, rc.Kind)
	assert.Equal(t, "sess-1", rc.SessionID)
	assert.NotEmpty(t, rc.ID, "refresh tokens carry a random jti")

	// Two refresh tokens for the same login/session differ.
	refresh2, err := m.GenerateRefreshToken(AccountKindAgent, 7, "alice", "sess-1")
	require.NoError(t, err)
	assert.NotEqual(t, refresh, refresh2)
}

func TestJWTRefreshTokenValidationRejectsBadKindAndMissingSession(t *testing.T) {
	m := NewJWTManager("test-secret-key-for-jwt-tests-32-chars!", time.Hour)
	_, err := m.GenerateRefreshToken("bogus", 1, "alice", "sess-1")
	require.ErrorContains(t, err, "unknown account kind")
	_, err = m.GenerateRefreshToken(AccountKindCustomer, 1, "alice", "")
	require.ErrorContains(t, err, "session id")
}

func TestJWTExpiredAndForeignTokensRejected(t *testing.T) {
	m := NewJWTManager("test-secret-key-for-jwt-tests-32-chars!", time.Hour)
	// A negative explicit duration means "use the manager default", so an
	// already-expired token is minted with a negative default instead.
	shortLived := NewJWTManager("test-secret-key-for-jwt-tests-32-chars!", -time.Minute)
	expired, err := shortLived.GenerateTokenWithLogin("sess-1", 1, "alice", "a@x", "Agent", false, 0)
	require.NoError(t, err)
	_, err = m.ValidateToken(expired)
	assert.ErrorIs(t, err, ErrExpiredToken)

	other := NewJWTManager("a-different-secret-key-32-chars-long!!", time.Hour)
	foreign, err := other.GenerateTokenWithLogin("sess-1", 1, "alice", "a@x", "Agent", false, 0)
	require.NoError(t, err)
	_, err = m.ValidateToken(foreign)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrExpiredToken)

	_, err = m.ValidateToken("not-a-jwt")
	require.Error(t, err)
	_, err = m.ValidateToken("")
	require.Error(t, err)
}

func TestJWTRefreshDurationFloorAndDefaults(t *testing.T) {
	m := NewJWTManager("test-secret-key-for-jwt-tests-32-chars!", 30*time.Minute)
	assert.Equal(t, 30*time.Minute, m.TokenDuration())
	assert.Equal(t, 7*24*time.Hour, m.RefreshTokenDuration())
	m.SetRefreshTokenDuration(0)
	m.SetRefreshTokenDuration(-time.Hour)
	assert.Equal(t, 7*24*time.Hour, m.RefreshTokenDuration(), "non-positive TTL must not shrink the refresh window")
	m.SetRefreshTokenDuration(2 * time.Hour)
	assert.Equal(t, 2*time.Hour, m.RefreshTokenDuration())
}

func TestJWTKeyFuncRejectsNonHMACAlgorithms(t *testing.T) {
	m := NewJWTManager("test-secret-key-for-jwt-tests-32-chars!", time.Hour)
	// keyFunc is the algorithm gate: anything but HMAC (e.g. alg=none / RS256
	// confusion) must be refused before any signature check.
	_, err := m.keyFunc(&jwt.Token{Method: jwt.SigningMethodRS256})
	assert.ErrorIs(t, err, ErrInvalidToken)
	_, err = m.keyFunc(&jwt.Token{Method: jwt.SigningMethodHS256})
	require.NoError(t, err)
}

// --- Password hashing decisions ---

func TestConfiguredPasswordHashTypeFallback(t *testing.T) {
	t.Setenv(EnvPasswordHashType, "")
	assert.Equal(t, HashTypeBcrypt, ConfiguredPasswordHashType())
	t.Setenv(EnvPasswordHashType, " SHA256 ")
	assert.Equal(t, HashTypeSHA256, ConfiguredPasswordHashType())
	t.Setenv(EnvPasswordHashType, "md5")
	assert.Equal(t, HashTypeBcrypt, ConfiguredPasswordHashType(), "unknown algorithm must fall back to bcrypt, never weaker")
	t.Setenv(EnvPasswordHashType, "bcrypt")
	assert.Equal(t, HashTypeBcrypt, ConfiguredPasswordHashType())
}

func TestPasswordHasherCrossFormatVerification(t *testing.T) {
	// A hasher configured for sha256 must still verify bcrypt and salted
	// sha256$salt$hash rows: verification is format-driven, not config-driven.
	t.Setenv(EnvPasswordHashType, "sha256")
	h := NewPasswordHasher()
	assert.Equal(t, HashTypeSHA256, h.HashType())

	shaHash, err := h.HashPassword("hunter2")
	require.NoError(t, err)
	assert.True(t, h.VerifyPassword("hunter2", shaHash))
	assert.False(t, h.VerifyPassword("wrong", shaHash))

	b, err := bcrypt.GenerateFromPassword([]byte("hunter2"), bcrypt.MinCost)
	require.NoError(t, err)
	assert.True(t, h.VerifyPassword("hunter2", string(b)), "bcrypt rows verify regardless of configured type")
	assert.False(t, h.VerifyPassword("wrong", string(b)))

	// Salted legacy format: sha256$salt$hex(sha256(password+salt)).
	salted := "sha256$pepper$" + testSHA256Hex("hunter2pepper")
	assert.True(t, h.VerifyPassword("hunter2", salted))
	assert.False(t, h.VerifyPassword("hunter2", "sha256$pepper$"+testSHA256Hex("otherpepper")))
	assert.False(t, h.VerifyPassword("hunter2", "sha256$pepper"))
	assert.False(t, h.VerifyPassword("hunter2", ""))
}

func TestPasswordHasherMigrationOnlyWhenEnabledAndStale(t *testing.T) {
	// Migration disabled: never rehash.
	t.Setenv(EnvPasswordHashType, "bcrypt")
	t.Setenv(EnvMigratePasswordHashes, "false")
	h := NewPasswordHasher()
	shaHash := testSHA256Hex("pw")
	newHash, migrated, err := h.MigratePasswordHash("pw", shaHash)
	require.NoError(t, err)
	assert.False(t, migrated)
	assert.Empty(t, newHash)

	// Migration enabled: legacy sha256 row upgrades to bcrypt; a bcrypt row
	// already in the configured format is left alone.
	t.Setenv(EnvMigratePasswordHashes, "true")
	h = NewPasswordHasher()
	newHash, migrated, err = h.MigratePasswordHash("pw", shaHash)
	require.NoError(t, err)
	assert.True(t, migrated)
	assert.True(t, isBcryptHash(newHash))
	assert.True(t, h.VerifyPassword("pw", newHash))

	b, err := bcrypt.GenerateFromPassword([]byte("pw"), bcrypt.MinCost)
	require.NoError(t, err)
	newHash, migrated, err = h.MigratePasswordHash("pw", string(b))
	require.NoError(t, err)
	assert.False(t, migrated)
	assert.Empty(t, newHash)
}

func testSHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// --- Authenticator dispatch ---

type decisionProvider struct {
	name     string
	priority int
	user     *platformmodels.User
	err      error
	calls    int
}

func (f *decisionProvider) Authenticate(_ context.Context, _, _ string) (*platformmodels.User, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.user, nil
}
func (f *decisionProvider) GetUser(_ context.Context, _ string) (*platformmodels.User, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.user, nil
}
func (f *decisionProvider) ValidateToken(_ context.Context, _ string) (*platformmodels.User, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.user, nil
}
func (f *decisionProvider) Name() string  { return f.name }
func (f *decisionProvider) Priority() int { return f.priority }

func TestAuthenticatorFallsThroughOnUnknownUserAndReportsProvider(t *testing.T) {
	first := &decisionProvider{name: "db", priority: 2, err: ErrUserNotFound}
	second := &decisionProvider{name: "ldap", priority: 1, user: &platformmodels.User{Login: "alice"}}
	a := NewAuthenticator(first, second)
	user, provider, err := a.Authenticate(context.Background(), "alice", "pw")
	require.NoError(t, err)
	assert.Equal(t, "alice", user.Login)
	assert.Equal(t, "ldap", provider)
	assert.Equal(t, 1, first.calls)
}

func TestAuthenticatorSurfacesBackendErrorOverNotFound(t *testing.T) {
	a := NewAuthenticator(
		&decisionProvider{name: "db", priority: 1, err: ErrUserNotFound},
		&decisionProvider{name: "ldap", priority: 2, err: ErrAuthBackendFailed},
	)
	_, _, err := a.Authenticate(context.Background(), "alice", "pw")
	assert.ErrorIs(t, err, ErrAuthBackendFailed, "a backend outage must not masquerade as an unknown user")

	empty := NewAuthenticator()
	_, _, err = empty.Authenticate(context.Background(), "alice", "pw")
	assert.ErrorIs(t, err, ErrAuthBackendFailed)
	_, err = empty.GetUser(context.Background(), "alice")
	assert.ErrorIs(t, err, ErrAuthBackendFailed)
	_, err = empty.ValidateToken(context.Background(), "tok")
	assert.ErrorIs(t, err, ErrAuthBackendFailed)
}

func TestAuthenticatorPrimaryIsLowestPriorityNumber(t *testing.T) {
	low := &decisionProvider{name: "low", priority: 9, user: &platformmodels.User{Login: "low"}}
	high := &decisionProvider{name: "high", priority: 1, user: &platformmodels.User{Login: "high"}}
	a := NewAuthenticator(low, high)
	user, err := a.GetUser(context.Background(), "x")
	require.NoError(t, err)
	assert.Equal(t, "high", user.Login, "primary must be the lowest priority number, not first registered")

	a.AddProvider(&decisionProvider{name: "top", priority: 0, user: &platformmodels.User{Login: "top"}})
	user, err = a.GetUser(context.Background(), "x")
	require.NoError(t, err)
	assert.Equal(t, "top", user.Login, "AddProvider must promote a strictly lower priority")
	assert.Equal(t, []string{"low (priority: 9)", "high (priority: 1)", "top (priority: 0)"}, a.GetProviders())
}

func TestFailureReasonAndLoginMethod(t *testing.T) {
	assert.Equal(t, "unknown_user", FailureReason(ErrUserNotFound))
	assert.Equal(t, "bad_password", FailureReason(ErrInvalidCredentials))
	assert.Equal(t, "account_disabled", FailureReason(ErrUserDisabled))
	assert.Equal(t, "backend_error", FailureReason(ErrAuthBackendFailed))
	assert.Equal(t, "backend_error", FailureReason(errors.New("boom")))
	assert.Equal(t, "ldap", LoginMethod("LDAP"))
	assert.Equal(t, "password", LoginMethod("database"))
	assert.Equal(t, "password", LoginMethod(""))
}

// --- Static provider ---

func TestStaticProviderSpecParsingAndCaseInsensitivity(t *testing.T) {
	p := NewStaticAuthProvider([]string{
		" Alice : secret : Agent", // malformed (spaces in fields still parse by split)
		"bob:plain:Admin",
		"too:few",
		"",
		"carol:  :Customer", // empty password field is still a spec
	})
	// "too:few" has only 2 fields and must be dropped.
	_, err := p.Authenticate(context.Background(), "TOO", "few")
	assert.ErrorIs(t, err, ErrUserNotFound)
	u, err := p.Authenticate(context.Background(), "BOB", "plain")
	require.NoError(t, err)
	assert.Equal(t, "bob", u.Login)
	assert.Equal(t, "Admin", u.Role)
	_, err = p.Authenticate(context.Background(), "bob", "wrong")
	assert.ErrorIs(t, err, ErrInvalidCredentials)
	_, err = p.GetUser(context.Background(), "NoSuch")
	assert.ErrorIs(t, err, ErrUserNotFound)
	_, err = p.ValidateToken(context.Background(), "anything")
	assert.ErrorIs(t, err, ErrAuthBackendFailed, "static provider issues no tokens")
	assert.Equal(t, "Static", p.Name())
	assert.Equal(t, 1, p.Priority())
}

func TestStaticProviderAcceptsStoredBcryptHash(t *testing.T) {
	b, err := bcrypt.GenerateFromPassword([]byte("s3cret"), bcrypt.MinCost)
	require.NoError(t, err)
	p := NewStaticAuthProvider([]string{"dave:" + string(b) + ":Agent"})
	_, err = p.Authenticate(context.Background(), "dave", "s3cret")
	require.NoError(t, err)
	_, err = p.Authenticate(context.Background(), "dave", "nope")
	assert.ErrorIs(t, err, ErrInvalidCredentials)
}

// --- TOTP pending sessions ---

func newTOTPMgr(t *testing.T) *TOTPSessionManager {
	t.Helper()
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	database.SetDB(db)
	t.Cleanup(database.ResetDB)
	return NewTOTPSessionManager([]byte("01234567890123456789012345678901"))
}

func TestTOTPAgentSessionLifecycle(t *testing.T) {
	m := newTOTPMgr(t)
	tok, err := m.CreateAgentSession(42, "nigel", "198.51.100.10", "test-agent")
	require.NoError(t, err)
	require.NotEmpty(t, tok)
	assert.Equal(t, 1, m.Stats()["active_sessions"])

	s := m.ValidateAndGetSession(tok, "198.51.100.10", "test-agent")
	require.NotNil(t, s)
	assert.Equal(t, 42, s.UserID)
	assert.False(t, s.IsCustomer)
	assert.Equal(t, MaxTOTPAttempts, s.MaxAttempts)
	assert.WithinDuration(t, time.Now().Add(TOTPSessionTTL), s.ExpiresAt, 10*time.Second)
	assert.Equal(t, MaxTOTPAttempts, m.GetRemainingAttempts(tok))

	// HMAC: signature binds the exact data string.
	sig := m.GenerateHMAC("sess-data")
	assert.True(t, m.VerifyHMAC("sess-data", sig))
	assert.False(t, m.VerifyHMAC("other-data", sig))
	assert.False(t, m.VerifyHMAC("sess-data", "deadbeef"))

	m.InvalidateSession(tok)
	assert.Nil(t, m.ValidateAndGetSession(tok, "198.51.100.10", "test-agent"))
	assert.Equal(t, 0, m.GetRemainingAttempts(tok), "unknown session has no remaining attempts")
}

func TestTOTPSessionIPBindingInvalidatesOnChange(t *testing.T) {
	m := newTOTPMgr(t)
	tok, err := m.CreateAgentSession(1, "alice", "198.51.100.10", "agent")
	require.NoError(t, err)
	assert.Nil(t, m.ValidateAndGetSession(tok, "198.51.100.99", "agent"),
		"IP change during the 2FA window must reject and invalidate")
	assert.Nil(t, m.ValidateAndGetSession(tok, "198.51.100.10", "agent"),
		"the hijack attempt must have invalidated the session, not just refused once")
}

func TestTOTPSessionFailedAttemptsLockOut(t *testing.T) {
	m := newTOTPMgr(t)
	tok, err := m.CreateCustomerSession("cust@example.com", "198.51.100.10", "agent")
	require.NoError(t, err)
	s := m.ValidateAndGetSession(tok, "198.51.100.10", "agent")
	require.NotNil(t, s)
	assert.True(t, s.IsCustomer)
	assert.Equal(t, "cust@example.com", s.UserLogin)
	kind, id, login := s.AuditActor()
	assert.Equal(t, "customer", kind)
	assert.Equal(t, int64(0), id)
	assert.Equal(t, "cust@example.com", login)

	for want := MaxTOTPAttempts - 1; want > 0; want-- {
		assert.Equal(t, want, m.RecordFailedAttempt(tok))
	}
	assert.Equal(t, 0, m.RecordFailedAttempt(tok), "reaching MaxAttempts must invalidate")
	assert.Nil(t, m.ValidateAndGetSession(tok, "198.51.100.10", "agent"))
}

func TestTOTPSessionExpiryInvalidates(t *testing.T) {
	m := newTOTPMgr(t)
	tok, err := m.CreateAgentSession(1, "alice", "198.51.100.10", "agent")
	require.NoError(t, err)
	// Move expiry into the past through the stored session.
	m.mu.Lock()
	m.sessions[tok].ExpiresAt = time.Now().Add(-time.Minute)
	m.mu.Unlock()
	assert.Nil(t, m.ValidateAndGetSession(tok, "198.51.100.10", "agent"))
	assert.Nil(t, m.ValidateAndGetSession(tok, "198.51.100.10", "agent"), "expired session must stay invalidated")
}

func TestTOTPSessionUnknownTokenAndUserAgentSimilarity(t *testing.T) {
	m := newTOTPMgr(t)
	assert.Nil(t, m.ValidateAndGetSession("no-such-token", "1.2.3.4", "agent"))
	assert.Equal(t, 0, m.GetRemainingAttempts("no-such-token"))
	assert.True(t, isSimilarUserAgent("Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/120.0", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/121.0"), "minor version drift past the 50-char browser/OS prefix is similar")
	assert.False(t, isSimilarUserAgent("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36"))
	assert.False(t, isSimilarUserAgent("Mozilla/5.0 (Windows)", "curl/8.0"))
	assert.True(t, isSimilarUserAgent("short", "short"))
	assert.False(t, isSimilarUserAgent("short", "other"))
	// A UA change alone (same IP) is logged, not enforced.
	tok, err := m.CreateAgentSession(1, "alice", "198.51.100.10", "Mozilla/5.0 (X11; Linux x86_64) Chrome/120")
	require.NoError(t, err)
	assert.NotNil(t, m.ValidateAndGetSession(tok, "198.51.100.10", "curl/8.0"))
}

// --- RBAC ---

func TestRBACRoleMatrix(t *testing.T) {
	r := NewRBAC()
	assert.True(t, r.HasPermission("Admin", PermissionEntityHardDelete))
	assert.True(t, r.HasPermission("Agent", PermissionTicketAssign))
	assert.False(t, r.HasPermission("Agent", PermissionUserCreate), "agents must not create users")
	assert.False(t, r.HasPermission("Agent", PermissionEntityHardDelete))
	assert.True(t, r.HasPermission("Customer", PermissionOwnTicketRead))
	assert.False(t, r.HasPermission("Customer", PermissionTicketRead), "customers have own-ticket permissions only")
	assert.False(t, r.HasPermission("Superuser", PermissionTicketRead), "unknown roles get nothing")
	assert.True(t, r.CanAccessTicket("Agent", 1, 2))
	assert.True(t, r.CanAccessTicket("Customer", 5, 5))
	assert.False(t, r.CanAccessTicket("Customer", 5, 6))
	assert.False(t, r.CanAccessTicket("Guest", 5, 5))
	assert.True(t, r.CanModifyUser("Admin", "Customer"))
	assert.False(t, r.CanModifyUser("Agent", "Customer"))
	assert.False(t, r.CanAssignTicket("Customer"))
	assert.True(t, r.CanCloseTicket("Agent"))
	assert.False(t, r.CanViewReports("Customer"))
	assert.Len(t, r.GetRolePermissions("Customer"), 2)
	assert.Empty(t, r.GetRolePermissions("Nobody"))
}
