package auth

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/crewjam/saml"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/ldap"
	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
)

func TestWave3JWTManagerRoundTripAndRejections(t *testing.T) {
	m := NewJWTManager("wave3-secret-0123456789abcdef", time.Hour)
	assert.Equal(t, time.Hour, m.TokenDuration())
	assert.Equal(t, 7*24*time.Hour, m.RefreshTokenDuration())
	m.SetRefreshTokenDuration(0) // no-op for non-positive
	assert.Equal(t, 7*24*time.Hour, m.RefreshTokenDuration())
	m.SetRefreshTokenDuration(2 * time.Hour)
	assert.Equal(t, 2*time.Hour, m.RefreshTokenDuration())

	tok, err := m.GenerateTokenWithLogin("sess-1", 42, "alice", "a@x", "Agent", true, 7)
	require.NoError(t, err)
	claims, err := m.ValidateToken(tok)
	require.NoError(t, err)
	assert.Equal(t, uint(42), claims.UserID)
	assert.Equal(t, "sess-1", claims.SessionID)
	assert.Equal(t, "alice", claims.Login)
	assert.True(t, claims.IsAdmin)

	// Zero duration falls back to manager default.
	tok2, err := m.GenerateTokenWithDuration("s2", 1, "bob", "b@x", "Agent", false, 0, 0)
	require.NoError(t, err)
	_, err = m.ValidateToken(tok2)
	require.NoError(t, err)

	_, err = m.GenerateTokenWithDuration("", 1, "bob", "b@x", "Agent", false, 0, time.Hour)
	require.Error(t, err)
	_, err = m.ValidateToken("not-a-token")
	require.Error(t, err)
	_, err = m.ValidateToken("")
	require.Error(t, err)
	// Expired access token (negative durations fall back to the default, so
	// craft the expired claims directly).
	expiredClaims := Claims{UserID: 1, Login: "x", SessionID: "s3", TokenType: TokenTypeAccess,
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Hour)), IssuedAt: jwt.NewNumericDate(time.Now()), NotBefore: jwt.NewNumericDate(time.Now()), Issuer: "goatflow", Subject: "x"}}
	expired, err := jwt.NewWithClaims(jwt.SigningMethodHS256, expiredClaims).SignedString([]byte("wave3-secret-0123456789abcdef"))
	require.NoError(t, err)
	_, err = m.ValidateToken(expired)
	require.ErrorIs(t, err, ErrExpiredToken)
	// Wrong secret.
	other := NewJWTManager("different-secret-0123456789abcde", time.Hour)
	_, err = other.ValidateToken(tok)
	require.Error(t, err)
}

func TestWave3RefreshTokens(t *testing.T) {
	m := NewJWTManager("wave3-secret-0123456789abcdef", time.Hour)
	_, err := m.GenerateRefreshToken("bogus", 1, "alice", "sess")
	require.Error(t, err)
	_, err = m.GenerateRefreshToken(AccountKindAgent, 1, "alice", "")
	require.Error(t, err)
	rt, err := m.GenerateRefreshToken(AccountKindAgent, 9, "alice", "sess-9")
	require.NoError(t, err)
	rc, err := m.ValidateRefreshToken(rt)
	require.NoError(t, err)
	assert.Equal(t, uint(9), rc.UserID)
	assert.Equal(t, AccountKindAgent, rc.Kind)
	assert.Equal(t, "sess-9", rc.SessionID)
	// Access token is not a refresh token and vice versa.
	access, _ := m.GenerateTokenWithLogin("sess-9", 9, "alice", "a@x", "Agent", false, 0)
	_, err = m.ValidateRefreshToken(access)
	require.Error(t, err)
	_, err = m.ValidateToken(rt)
	require.Error(t, err)
	// Distinct jti: two tokens differ.
	rt2, err := m.GenerateRefreshToken(AccountKindCustomer, 9, "alice", "sess-9")
	require.NoError(t, err)
	assert.NotEqual(t, rt, rt2)
	_, err = m.ValidateRefreshToken("garbage")
	require.Error(t, err)
}

func TestWave3PasswordHasher(t *testing.T) {
	t.Setenv(EnvPasswordHashType, "")
	t.Setenv(EnvMigratePasswordHashes, "")
	h := NewPasswordHasher()
	assert.Equal(t, HashTypeBcrypt, h.HashType())
	hash, err := h.HashPassword("correct horse")
	require.NoError(t, err)
	assert.True(t, h.VerifyPassword("correct horse", hash))
	assert.False(t, h.VerifyPassword("wrong", hash))
	// 72-byte bcrypt limit.
	_, err = h.HashPassword(strings.Repeat("x", 73))
	require.ErrorIs(t, err, ErrPasswordTooLong)

	// SHA256 mode: unsalted hex, verified regardless of configured type.
	t.Setenv(EnvPasswordHashType, "sha256")
	t.Setenv(EnvMigratePasswordHashes, "true")
	h2 := NewPasswordHasher()
	assert.Equal(t, HashTypeSHA256, h2.HashType())
	sum := sha256.Sum256([]byte("pw"))
	hexHash := hex.EncodeToString(sum[:])
	assert.True(t, h2.VerifyPassword("pw", hexHash))
	assert.False(t, h2.VerifyPassword("no", hexHash))
	// Salter sha256$salt$hash format.
	salted := "sha256$salt$" + func() string { s := sha256.Sum256([]byte("pw" + "salt")); return hex.EncodeToString(s[:]) }()
	assert.True(t, h2.VerifyPassword("pw", salted))
	assert.False(t, h2.VerifyPassword("bad", salted))
	// Migration: bcrypt hash under sha256 config migrates; same-type does not.
	migrated, ok, err := h2.MigratePasswordHash("pw", hexHash)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Empty(t, migrated)
	migrated, ok, err = h2.MigratePasswordHash("correct horse", hash)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.NotEmpty(t, migrated)
	// Migration disabled.
	t.Setenv(EnvMigratePasswordHashes, "false")
	h3 := NewPasswordHasher()
	_, ok, err = h3.MigratePasswordHash("correct horse", hash)
	require.NoError(t, err)
	assert.False(t, ok)
	// Unknown type falls back to bcrypt.
	t.Setenv(EnvPasswordHashType, "argon2")
	assert.Equal(t, HashTypeBcrypt, ConfiguredPasswordHashType())
}

func TestWave3OTRSHashVerification(t *testing.T) {
	h := &PasswordHasher{hashType: HashTypeBcrypt}
	assert.False(t, h.VerifyPassword("pw", ""))
	assert.False(t, h.VerifyPassword("pw", "not-a-hash"))
	// SHA-512 (128 hex) and SHA-1 (40 hex).
	s512 := sha512Hex("pw")
	assert.True(t, h.VerifyPassword("pw", s512))
	assert.False(t, h.VerifyPassword("no", s512))
	assert.True(t, h.VerifyPassword("pw", sha1Hex("pw")))
	// md5-crypt $1$ and $apr1$ generated by md5Crypt itself. // sql-ok: md5-crypt $1$ salt fixture
	assert.True(t, h.VerifyPassword("pw", md5Crypt("pw", "$1$salt1234$placeholder", "$1$"))) // sql-ok: md5-crypt $1$ salt fixture
	assert.False(t, h.VerifyPassword("no", md5Crypt("pw", "$1$salt1234$placeholder", "$1$"))) // sql-ok: md5-crypt $1$ salt fixture
	assert.True(t, h.VerifyPassword("pw", md5Crypt("pw", "$apr1$salty$placeholder", "$apr1$")))
	// OTRS bcrypt conversion rejects malformed.
	_, ok := otrsBcryptToStandard("BCRYPT:notacost:salt:hash")
	assert.False(t, ok)
	_, ok = otrsBcryptToStandard("BCRYPT:4:short:hash")
	assert.False(t, ok)
	assert.True(t, isLowerHex("abcdef0123456789"))
	assert.False(t, isLowerHex("ABCDEF"))
	assert.False(t, isLowerHex("xyz"))
	assert.True(t, isBcryptHash("$2b$10$abc"))
	assert.False(t, isBcryptHash("$1$abc"))
	assert.True(t, constantTimeEqual("a", "a"))
	assert.False(t, constantTimeEqual("a", "b"))
	assert.False(t, constantTimeEqual("a", "ab"))
}

func sha512Hex(s string) string {
	sum := sha512.Sum512([]byte(s))
	return hex.EncodeToString(sum[:])
}

func sha1Hex(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

type wave3Provider struct {
	name     string
	priority int
	user     *platformmodels.User
	err      error
}

func (f *wave3Provider) Authenticate(context.Context, string, string) (*platformmodels.User, error) {
	return f.user, f.err
}
func (f *wave3Provider) GetUser(context.Context, string) (*platformmodels.User, error) {
	return f.user, f.err
}
func (f *wave3Provider) ValidateToken(context.Context, string) (*platformmodels.User, error) {
	return f.user, f.err
}
func (f *wave3Provider) Name() string  { return f.name }
func (f *wave3Provider) Priority() int { return f.priority }

func TestWave3AuthenticatorPriorityAndFallback(t *testing.T) {
	ctx := context.Background()
	u := &platformmodels.User{Login: "alice"}
	auth := NewAuthenticator(
		&wave3Provider{name: "low", priority: 9, err: ErrUserNotFound},
		&wave3Provider{name: "high", priority: 1, user: u},
	)
	assert.Equal(t, []string{"low (priority: 9)", "high (priority: 1)"}, auth.GetProviders())
	got, prov, err := auth.Authenticate(ctx, "alice", "pw")
	require.NoError(t, err)
	assert.Equal(t, "high", prov)
	assert.Equal(t, u, got)
	gu, err := auth.GetUser(ctx, "alice")
	require.NoError(t, err)
	assert.Equal(t, u, gu)
	_, err = auth.ValidateToken(ctx, "tok")
	require.NoError(t, err)

	empty := NewAuthenticator()
	_, _, err = empty.Authenticate(ctx, "x", "y")
	require.ErrorIs(t, err, ErrAuthBackendFailed)
	_, err = empty.GetUser(ctx, "x")
	require.ErrorIs(t, err, ErrAuthBackendFailed)
	_, err = empty.ValidateToken(ctx, "t")
	require.ErrorIs(t, err, ErrAuthBackendFailed)

	// Backend error short-circuits in lastErr; all-not-found -> ErrUserNotFound.
	backend := NewAuthenticator(&wave3Provider{name: "b", priority: 1, err: errors.New("boom")})
	_, _, err = backend.Authenticate(ctx, "x", "y")
	require.ErrorContains(t, err, "boom")
	none := NewAuthenticator(&wave3Provider{name: "n", priority: 1, err: ErrUserNotFound})
	_, _, err = none.Authenticate(ctx, "x", "y")
	require.ErrorIs(t, err, ErrUserNotFound)
	// AddProvider re-picks primary when lower priority number arrives.
	none.AddProvider(&wave3Provider{name: "better", priority: 0, user: u})
	gu, err = none.GetUser(ctx, "alice")
	require.NoError(t, err)
	assert.Equal(t, u, gu)

	assert.Equal(t, "unknown_user", FailureReason(ErrUserNotFound))
	assert.Equal(t, "bad_password", FailureReason(ErrInvalidCredentials))
	assert.Equal(t, "account_disabled", FailureReason(ErrUserDisabled))
	assert.Equal(t, "backend_error", FailureReason(errors.New("x")))
	assert.Equal(t, "ldap", LoginMethod("LDAP"))
	assert.Equal(t, "password", LoginMethod("database"))
}

func TestWave3StaticProvider(t *testing.T) {
	p := NewStaticAuthProvider([]string{"", "bad", "alice:secret:Agent", "bob:hash:Customer", "carol:pw:Agent:extra"})
	ctx := context.Background()
	u, err := p.Authenticate(ctx, "ALICE", "secret")
	require.NoError(t, err)
	assert.Equal(t, "alice", u.Login)
	_, err = p.Authenticate(ctx, "alice", "wrong")
	require.ErrorIs(t, err, ErrInvalidCredentials)
	_, err = p.Authenticate(ctx, "ghost", "x")
	require.ErrorIs(t, err, ErrUserNotFound)
	_, err = p.Authenticate(ctx, "bob", "nope")
	require.ErrorIs(t, err, ErrInvalidCredentials)
	gu, err := p.GetUser(ctx, "Bob")
	require.NoError(t, err)
	assert.Equal(t, "bob", gu.Login)
	_, err = p.GetUser(ctx, "ghost")
	require.ErrorIs(t, err, ErrUserNotFound)
	_, err = p.ValidateToken(ctx, "x")
	require.ErrorIs(t, err, ErrAuthBackendFailed)
	assert.Equal(t, "Static", p.Name())
	assert.Equal(t, 1, p.Priority())
	var nilP *StaticAuthProvider
	_, err = nilP.Authenticate(ctx, "a", "b")
	require.ErrorIs(t, err, ErrAuthBackendFailed)
	// Hashed stored password verifies.
	h := NewPasswordHasher()
	hashed, _ := h.HashPassword("topsecret")
	p2 := NewStaticAuthProvider([]string{"dave:" + hashed + ":Agent"})
	_, err = p2.Authenticate(ctx, "dave", "topsecret")
	require.NoError(t, err)
}

func TestWave3Registry(t *testing.T) {
	require.Error(t, RegisterProvider("", func(ProviderDependencies) (AuthProvider, error) { return nil, nil }))
	require.Error(t, RegisterProvider("wave3-dup", nil))
	require.Error(t, RegisterProvider("database", func(ProviderDependencies) (AuthProvider, error) { return nil, nil }))
	_, err := CreateProvider("definitely-not-a-provider-xyz", ProviderDependencies{})
	require.ErrorContains(t, err, "unknown auth provider")
	assert.Contains(t, ListProviders(), "database")
	// Static factory with no env configured errors.
	t.Setenv("GOATFLOW_STATIC_USERS", "")
	_, err = CreateProvider("static", ProviderDependencies{})
	require.Error(t, err)
	t.Setenv("GOATFLOW_STATIC_USERS", "justone")
	_, err = CreateProvider("static", ProviderDependencies{})
	require.ErrorContains(t, err, "no valid static users")
	t.Setenv("GOATFLOW_STATIC_USERS", "eve:pw:Agent")
	prov, err := CreateProvider("static", ProviderDependencies{})
	require.NoError(t, err)
	assert.Equal(t, "Static", prov.Name())
}

func TestWave3LoginRateLimiter(t *testing.T) {
	rl := NewLoginRateLimiter(2, 300, time.Second, 10*time.Second)
	blocked, _ := rl.IsBlocked("1.2.3.4", "alice")
	assert.False(t, blocked)
	rl.RecordFailure("1.2.3.4", " Alice ")
	blocked, _ = rl.IsBlocked("1.2.3.4", "alice")
	assert.False(t, blocked)
	rl.RecordFailure("1.2.3.4", "alice")
	blocked, d := rl.IsBlocked("1.2.3.4", "alice")
	assert.True(t, blocked)
	assert.Greater(t, d, time.Duration(0))
	stats := rl.Stats()
	assert.Equal(t, 1, stats["tracked_keys"])
	assert.Equal(t, 1, stats["blocked_count"])
	rl.RecordSuccess("1.2.3.4", "alice")
	blocked, _ = rl.IsBlocked("1.2.3.4", "alice")
	assert.False(t, blocked)
	// Backoff grows and caps.
	assert.Equal(t, time.Second, rl.calculateBackoff(1))
	assert.Equal(t, time.Second, rl.calculateBackoff(2))
	assert.Equal(t, 2*time.Second, rl.calculateBackoff(3))
	assert.Equal(t, 10*time.Second, rl.calculateBackoff(100))
	// Separate keys are independent.
	rl.RecordFailure("9.9.9.9", "bob")
	blocked, _ = rl.IsBlocked("9.9.9.9", "bob")
	assert.False(t, blocked)
	_ = os.Getenv
}

func TestWave3LDAPPureHelpers(t *testing.T) {
	// agentNames: split DisplayName, fall back to username, truncate.
	f, l := agentNames(&ldap.User{Username: "jdoe", DisplayName: "John Doe"})
	assert.Equal(t, "John", f)
	assert.Equal(t, "Doe", l)
	f, l = agentNames(&ldap.User{Username: "jdoe", DisplayName: "Madonna"})
	assert.Equal(t, "Madonna", f)
	assert.Empty(t, l)
	f, _ = agentNames(&ldap.User{Username: "jdoe"})
	assert.Equal(t, "jdoe", f)
	f, l = agentNames(&ldap.User{Username: "x", FirstName: "A", LastName: "B"})
	assert.Equal(t, "A", f)
	assert.Equal(t, "B", l)
	assert.Equal(t, "héllo", truncateRunes("héllo wörld", 5))
	assert.Equal(t, "short", truncateRunes("short", 10))
	assert.Equal(t, "", truncateRunes("", 3))
	// Provider construction guards.
	_, err := NewLDAPAuthProvider(nil, nil, nil)
	require.Error(t, err)
	p := &LDAPAuthProvider{}
	assert.Equal(t, "LDAP", p.Name())
	assert.Equal(t, 5, p.Priority())
	_, err = p.ValidateToken(context.Background(), "x")
	require.ErrorIs(t, err, ErrAuthBackendFailed)
	_ = LDAPStartupCheck
}

func TestWave3OIDCPureHelpers(t *testing.T) {
	assert.Nil(t, splitScopes(""))
	assert.Equal(t, []string{"openid", "email"}, splitScopes("openid email"))
	groups := filterClaimGroups([]string{"Admin", "dev", " dev ", "", "ops", "OPS"}, nil)
	assert.Equal(t, []string{"dev", "ops"}, groups)
	groups = filterClaimGroups([]string{"admin", "dev"}, []string{" ADMIN "})
	assert.Equal(t, []string{"admin", "dev"}, groups)
	assert.True(t, isPrivilegedGroup("ADMIN"))
	assert.False(t, isPrivilegedGroup("admins"))
	require.NoError(t, checkIDTokenNonce("abc", "abc"))
	require.Error(t, checkIDTokenNonce("", "abc"))
	require.Error(t, checkIDTokenNonce("abc", ""))
	require.Error(t, checkIDTokenNonce("abc", "abd"))
	email, err := verifiedEmailClaim(map[string]interface{}{"email": "a@x", "email_verified": true}, "email")
	require.NoError(t, err)
	assert.Equal(t, "a@x", email)
	_, err = verifiedEmailClaim(map[string]interface{}{}, "email")
	require.Error(t, err)
	_, err = verifiedEmailClaim(map[string]interface{}{"email": "a@x", "email_verified": false}, "email")
	require.Error(t, err)
	p := NewOidcProvider(nil, ProviderDependencies{})
	assert.Equal(t, "openid profile email", p.scopes)
	assert.Equal(t, "oidc", p.Name())
	assert.Equal(t, 3, p.Priority())
	_, err = p.Authenticate(context.Background(), "u", "p")
	require.ErrorIs(t, err, ErrAuthBackendFailed)
	_, err = p.GetUser(context.Background(), "x")
	require.ErrorContains(t, err, "user repository not available")
	_, err = p.ValidateToken(context.Background(), "t")
	require.ErrorContains(t, err, "not implemented")
	_, err = p.StartAuthFlow(context.Background(), "state", "verifier")
	require.ErrorContains(t, err, "discovery URL required")
	// Google provider wraps OIDC.
	gp := NewGoogleProvider(&GoogleConfig{ClientID: "id"}, ProviderDependencies{})
	assert.Equal(t, "Google", gp.Name())
	assert.Equal(t, 2, gp.Priority())
	_, err = gp.Authenticate(context.Background(), "u", "p")
	require.ErrorIs(t, err, ErrAuthBackendFailed)
}

func TestWave3SAMLHelpers(t *testing.T) {
	_, err := loadIdPMetadata("", "")
	require.ErrorContains(t, err, "IdP metadata")
	_, err = loadIdPMetadata("<not xml", "")
	require.Error(t, err)
	_, err = GenerateSPMetadata(nil)
	require.Error(t, err)
	_, err = GenerateSPMetadata(&SAMLConfig{})
	require.ErrorContains(t, err, "SP entity ID")
	_, err = GenerateSPMetadata(&SAMLConfig{EntityID: "sp", AcsURL: ""})
	require.ErrorContains(t, err, "parse ACS URL")
	data, err := GenerateSPMetadata(&SAMLConfig{EntityID: "sp", AcsURL: "https://example.com/acs"})
	require.NoError(t, err)
	assert.Contains(t, string(data), "sp")
	_, err = parseURL("")
	require.Error(t, err)
	u, err := parseURL("https://example.com/x")
	require.NoError(t, err)
	assert.Equal(t, "example.com", u.Host)
	_, ok := otrsBcryptToStandard("BCRYPT:10:" + strings.Repeat("a", 16) + ":" + strings.Repeat("b", 31))
	assert.True(t, ok)
	// Attribute extraction from a constructed assertion.
	assertion := &saml.Assertion{AttributeStatements: []saml.AttributeStatement{{
		Attributes: []saml.Attribute{
			{Name: "email", Values: []saml.AttributeValue{{Value: "sam@x"}}},
			{Name: "name", Values: []saml.AttributeValue{{Value: "Sam Sample"}}},
			{Name: "groups", Values: []saml.AttributeValue{{Value: "dev, ops"}, {Value: "qa"}}},
			{Name: "customer_id", Values: []saml.AttributeValue{{Value: "cust-1"}}},
		},
	}}}
	email, first, last, groups, cid := extractUserAttributes(assertion, "email", "name", "groups", "customer_id")
	assert.Equal(t, "sam@x", email)
	assert.Equal(t, "Sam", first)
	assert.Equal(t, "Sample", last)
	assert.Equal(t, []string{"dev", "ops", "qa"}, groups)
	assert.Equal(t, "cust-1", cid)
	assert.Equal(t, "sam@x", extractAttributeValue(assertion, "EMAIL"))
	assert.Empty(t, extractAttributeValue(assertion, "missing"))
	assert.Empty(t, extractAttributeValues(assertion, "missing"))
	// NewSAML2Provider guards.
	_, err = NewSAML2Provider(nil, ProviderDependencies{})
	require.ErrorContains(t, err, "saml config required")
	_, err = NewSAML2Provider(&SAMLConfig{}, ProviderDependencies{})
	require.ErrorContains(t, err, "IdP metadata")
}

func TestWave3TOTPSessionManager(t *testing.T) {
	m := NewTOTPSessionManager([]byte("test-secret-32-bytes-long-0123456789"))
	tok, err := m.CreateAgentSession(42, "alice", "1.2.3.4", "UA/1")
	require.NoError(t, err)
	assert.NotEmpty(t, tok)
	sess := m.ValidateAndGetSession(tok, "1.2.3.4", "UA/1")
	require.NotNil(t, sess)
	assert.Equal(t, 42, sess.UserID)
	// IP binding rejects and invalidates.
	assert.Nil(t, m.ValidateAndGetSession(tok, "9.9.9.9", "UA/1"))
	// Unknown token.
	assert.Nil(t, m.ValidateAndGetSession("nope", "1.2.3.4", "UA"))
	// Customer session + AuditActor.
	ctok, err := m.CreateCustomerSession("cust@x", "1.1.1.1", "UA")
	require.NoError(t, err)
	csess := m.ValidateAndGetSession(ctok, "1.1.1.1", "UA")
	require.NotNil(t, csess)
	assert.True(t, csess.IsCustomer)
	typ, id, login := csess.AuditActor()
	assert.Equal(t, "customer", typ)
	assert.Equal(t, int64(0), id)
	assert.Equal(t, "cust@x", login)
	// Failed attempts count down.
	assert.Equal(t, 4, m.RecordFailedAttempt(ctok))
	assert.Equal(t, 4, m.GetRemainingAttempts(ctok))
	m.RecordFailedAttempt(ctok)
	m.RecordFailedAttempt(ctok)
	m.RecordFailedAttempt(ctok)
	assert.Equal(t, 0, m.RecordFailedAttempt(ctok))
	assert.Equal(t, 0, m.GetRemainingAttempts(ctok))
	// HMAC round trip.
	sig := m.GenerateHMAC("payload")
	assert.True(t, m.VerifyHMAC("payload", sig))
	assert.False(t, m.VerifyHMAC("other", sig))
	assert.False(t, m.VerifyHMAC("payload", "deadbeef"))
	// Invalidate + stats + cleanup of expired.
	tok2, _ := m.CreateAgentSession(1, "bob", "", "")
	assert.Equal(t, 1, m.Stats()["active_sessions"])
	m.InvalidateSession(tok2)
	assert.Nil(t, m.ValidateAndGetSession(tok2, "", ""))
	assert.Equal(t, 0, m.GetRemainingAttempts("missing"))
	assert.True(t, isSimilarUserAgent("Mozilla/5.0 (X11)", "Mozilla/5.0 (X11)"))
	assert.False(t, isSimilarUserAgent("A", "B"))
	long := strings.Repeat("x", 60)
	assert.True(t, isSimilarUserAgent(long, long[:50]+"yyyyyyyyyy"))
	assert.False(t, isSimilarUserAgent(long, strings.Repeat("y", 60)))
	// Expired session is rejected (manipulate via Validate after backdating through cleanup path).
	tok3, _ := m.CreateAgentSession(2, "exp", "", "")
	m.mu.Lock()
	m.sessions[tok3].ExpiresAt = time.Now().Add(-time.Minute)
	m.mu.Unlock()
	assert.Nil(t, m.ValidateAndGetSession(tok3, "", ""))
}
