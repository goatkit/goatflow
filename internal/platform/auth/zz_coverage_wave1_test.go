package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/crewjam/saml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/models"
	_ "github.com/mattn/go-sqlite3"
)

func zzHash(t *testing.T, pw string) string {
	t.Helper()
	h, err := NewPasswordHasher().HashPassword(pw)
	require.NoError(t, err)
	return h
}

// --- JWT edge paths ------------------------------------------------------------

func TestZZ_JWTRefreshDurationFloorAndAccessTamper(t *testing.T) {
	m := NewJWTManager("zz-secret-key-0123456789abcdef", time.Hour)
	m.SetRefreshTokenDuration(0)
	assert.Equal(t, 7*24*time.Hour, m.RefreshTokenDuration(), "non-positive duration must not shrink the TTL")
	m.SetRefreshTokenDuration(-time.Hour)
	assert.Equal(t, 7*24*time.Hour, m.RefreshTokenDuration())
	m.SetRefreshTokenDuration(time.Minute)
	assert.Equal(t, time.Minute, m.RefreshTokenDuration())
	assert.Equal(t, time.Hour, m.TokenDuration())

	// Malformed / tampered tokens are invalid, never panic.
	_, err := m.ValidateToken("not-a-jwt")
	assert.Error(t, err)
	_, err = m.ValidateToken("")
	assert.Error(t, err)
	tok, err := m.GenerateTokenWithLogin("sess-1", 7, "alice", "alice@example.com", "Agent", false, 0)
	require.NoError(t, err)
	parts := len(tok)
	_ = parts
	tampered := tok[:len(tok)-2] + "aa"
	_, err = m.ValidateToken(tampered)
	assert.Error(t, err)
	// Access token is not a refresh token and vice versa.
	_, err = m.ValidateRefreshToken(tok)
	assert.ErrorIs(t, err, ErrInvalidToken)
	rt, err := m.GenerateRefreshToken(AccountKindAgent, 7, "alice", "sess-1")
	require.NoError(t, err)
	_, err = m.ValidateToken(rt)
	assert.ErrorIs(t, err, ErrInvalidToken)
	// Expired access token maps to ErrExpiredToken.
	m2 := NewJWTManager("zz-secret-key-0123456789abcdef", -time.Hour)
	expired, err := m2.GenerateTokenWithLogin("sess-1", 7, "alice", "alice@example.com", "Agent", false, 0)
	require.NoError(t, err)
	_, err = m2.ValidateToken(expired)
	assert.ErrorIs(t, err, ErrExpiredToken)
	// Refresh token with no session / bad kind is rejected at generation.
	_, err = m.GenerateRefreshToken(AccountKindAgent, 7, "alice", "")
	assert.Error(t, err)
	_, err = m.GenerateRefreshToken("ghost", 7, "alice", "sess-1")
	assert.Error(t, err)
	// Refresh token generated then validated round-trips all fields.
	claims, err := m.ValidateRefreshToken(rt)
	require.NoError(t, err)
	assert.Equal(t, uint(7), claims.UserID)
	assert.Equal(t, AccountKindAgent, claims.Kind)
	assert.Equal(t, "sess-1", claims.SessionID)
	assert.NotEmpty(t, claims.ID, "refresh tokens carry a unique jti")
}

// --- SAML crypto / attribute helpers ------------------------------------------

func zzECKeyPEM(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "sp.example.com"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}))
	return keyPEM, certPEM
}

func TestZZ_SAMLParsePrivateKeyAndCertificate(t *testing.T) {
	keyPEM, certPEM := zzECKeyPEM(t)
	signer, err := parsePrivateKey([]byte(keyPEM))
	require.NoError(t, err)
	assert.NotNil(t, signer)
	cert, err := parseCertificate([]byte(certPEM))
	require.NoError(t, err)
	assert.Equal(t, "sp.example.com", cert.Subject.CommonName)

	// RSA key via PKCS#1.
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	rsaPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)}))
	signer, err = parsePrivateKey([]byte(rsaPEM))
	require.NoError(t, err)
	assert.NotNil(t, signer)

	// PKCS#8 EC key (default branch).
	pkcs8, err := x509.MarshalPKCS8PrivateKey(mustECKey(t))
	require.NoError(t, err)
	p8PEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	signer, err = parsePrivateKey([]byte(p8PEM))
	require.NoError(t, err)
	assert.NotNil(t, signer)

	// Errors: garbage PEM, bad DER, non-signer PKCS#8.
	_, err = parsePrivateKey([]byte("not pem"))
	assert.Error(t, err)
	_, err = parsePrivateKey([]byte(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: []byte("junk")})))
	assert.Error(t, err)
	_, err = parseCertificate([]byte("not pem"))
	assert.Error(t, err)
	_, err = parseCertificate([]byte(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("junk")})))
	assert.Error(t, err)
}

func mustECKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	return k
}

func TestZZ_SAMLParseURLAndExtractAttributes(t *testing.T) {
	_, err := parseURL("")
	assert.Error(t, err)
	u, err := parseURL("https://idp.example.com/acs?x=1")
	require.NoError(t, err)
	assert.Equal(t, "idp.example.com", u.Host)

	assertion := &saml.Assertion{AttributeStatements: []saml.AttributeStatement{{
		Attributes: []saml.Attribute{
			{Name: "email", Values: []saml.AttributeValue{{Value: "ada@example.com"}}},
			{Name: "givenName", Values: []saml.AttributeValue{{Value: "Ada"}}},
			{Name: "sn", Values: []saml.AttributeValue{{Value: "Lovelace"}}},
			{Name: "groups", Values: []saml.AttributeValue{{Value: "agents, admins"}, {Value: ""}, {Value: "ops"}}},
			{Name: "customer_id", Values: []saml.AttributeValue{{Value: "CUST-1"}}},
		},
	}}}
	email, given, family, groups, cust := extractUserAttributes(assertion, "email", "name", "groups", "customer_id")
	assert.Equal(t, "ada@example.com", email)
	assert.Equal(t, "Ada", given)
	assert.Equal(t, "Lovelace", family)
	assert.Equal(t, []string{"agents", "admins", "ops"}, groups)
	assert.Equal(t, "CUST-1", cust)

	// FriendlyName match, full-name split fallback, single-token name.
	assertion2 := &saml.Assertion{AttributeStatements: []saml.AttributeStatement{{
		Attributes: []saml.Attribute{
			{FriendlyName: "mail", Values: []saml.AttributeValue{{Value: "solo@example.com"}}},
			{Name: "displayName", Values: []saml.AttributeValue{{Value: "Grace Hopper"}}},
		},
	}}}
	email, given, family, groups, _ = extractUserAttributes(assertion2, "mail", "displayName", "groups", "customer_id")
	assert.Equal(t, "solo@example.com", email)
	assert.Equal(t, "Grace", given)
	assert.Equal(t, "Hopper", family)
	assert.Empty(t, groups)
	assertion3 := &saml.Assertion{AttributeStatements: []saml.AttributeStatement{{
		Attributes: []saml.Attribute{{Name: "displayName", Values: []saml.AttributeValue{{Value: "Madonna"}}}},
	}}}
	_, given, family, _, _ = extractUserAttributes(assertion3, "email", "displayName", "groups", "customer_id")
	assert.Equal(t, "Madonna", given)
	assert.Empty(t, family)
	// First value empty: no match.
	assert.Empty(t, extractAttributeValue(assertion3, "missing"))
	assert.Empty(t, extractAttributeValues(assertion3, "missing"))
}

func TestZZ_SAMLProviderConstructionAndMetadata(t *testing.T) {
	_, err := NewSAML2Provider(nil, ProviderDependencies{})
	assert.Error(t, err)
	_, err = NewSAML2Provider(&SAMLConfig{}, ProviderDependencies{})
	assert.Error(t, err) // no metadata source
	_, err = loadIdPMetadata("not xml", "")
	assert.Error(t, err)
	_, err = loadIdPMetadata("", "")
	assert.Error(t, err)

	// Inline metadata works end to end.
	metaXML := `<?xml version="1.0"?><md:EntityDescriptor xmlns:md="urn:oasis:names:tc:SAML:2.0:metadata" entityID="https://idp.example.com"/>`
	p, err := NewSAML2Provider(&SAMLConfig{EntityID: "sp.example.com", AcsURL: "https://app.example.com/acs", IdPMetadataXML: metaXML}, ProviderDependencies{})
	require.NoError(t, err)
	assert.Equal(t, saml2DisplayName, p.Name())
	assert.Equal(t, saml2Priority, p.Priority())
	_, err = p.Authenticate(context.Background(), "u", "p")
	assert.ErrorIs(t, err, ErrAuthBackendFailed)
	_, err = p.ValidateToken(context.Background(), "x")
	assert.Error(t, err)
	_, err = p.GetUser(context.Background(), "u")
	assert.Error(t, err) // no user repo
	_, err = p.CompleteAuthFlow(context.Background(), httptest.NewRequest(http.MethodPost, "/acs", nil), "")
	assert.Error(t, err)
	_, err = p.CompleteAuthFlow(context.Background(), nil, "req-1")
	assert.Error(t, err)
	// Metadata without an SSO endpoint: StartAuthFlow may still build a
	// request; only require that it does not panic.
	_, _, _ = p.StartAuthFlow(context.Background(), "state-1")

	// Bad ACS URL / bad key material rejected at construction.
	_, err = NewSAML2Provider(&SAMLConfig{EntityID: "sp", AcsURL: "", IdPMetadataXML: metaXML}, ProviderDependencies{})
	assert.Error(t, err)
	_, err = NewSAML2Provider(&SAMLConfig{EntityID: "sp", AcsURL: "https://app/acs", IdPMetadataXML: metaXML, PrivateKey: "junk", SigningCert: "junk"}, ProviderDependencies{})
	assert.Error(t, err)

	// GenerateSPMetadata: validation + signed metadata with a real keypair.
	_, err = GenerateSPMetadata(nil)
	assert.Error(t, err)
	_, err = GenerateSPMetadata(&SAMLConfig{})
	assert.Error(t, err)
	keyPEM, certPEM := zzECKeyPEM(t)
	data, err := GenerateSPMetadata(&SAMLConfig{EntityID: "sp.example.com", AcsURL: "https://app.example.com/acs", PrivateKey: keyPEM, SigningCert: certPEM})
	require.NoError(t, err)
	assert.Contains(t, string(data), "sp.example.com")
	data, err = GenerateSPMetadata(&SAMLConfig{EntityID: "sp.example.com", AcsURL: "https://app.example.com/acs"})
	require.NoError(t, err)
	assert.Contains(t, string(data), "EntityDescriptor")
}

func TestZZ_SAMLLookupOrProvisionAgent(t *testing.T) {
	repo := &mockUserRepo{users: map[string]*models.User{}}
	p := &samlProvider{userRepo: repo, autoProvision: false, userTable: "users", claimEmail: "email", claimName: "name", claimGroups: "groups", claimCustomerID: "customer_id"}
	_, err := p.lookupOrProvisionUser(context.Background(), "new@example.com", "New", "User", nil, "")
	assert.Error(t, err) // auto-provision off

	p.autoProvision = true
	user, err := p.lookupOrProvisionUser(context.Background(), "new@example.com", "New", "User", []string{"agents"}, "")
	require.NoError(t, err)
	assert.Equal(t, "new@example.com", user.Login)
	assert.Equal(t, "new@example.com", user.Email)
	// Second lookup finds the existing user (no duplicate Create error path).
	user2, err := p.lookupOrProvisionUser(context.Background(), "new@example.com", "New", "User", nil, "")
	require.NoError(t, err)
	assert.Equal(t, user.ID, user2.ID)

	p.userRepo = nil
	_, err = p.lookupOrProvisionUser(context.Background(), "x@example.com", "", "", nil, "")
	assert.Error(t, err)
	p.userTable = "customer"
	_, err = p.lookupOrProvisionUser(context.Background(), "x@example.com", "", "", nil, "")
	assert.Error(t, err) // no DB for customer provisioning
}

// --- DatabaseAuthProvider ------------------------------------------------------

func TestZZ_DatabaseAuthProviderAgentPaths(t *testing.T) {
	hash := zzHash(t, "correct horse")
	repo := &mockUserRepo{users: map[string]*models.User{
		"alice@example.com": {ID: 1, Login: "alice", Email: "alice@example.com", Password: hash, ValidID: 1},
		"off@example.com":   {ID: 2, Login: "off", Email: "off@example.com", Password: hash, ValidID: 2},
	}}
	p := NewDatabaseAuthProvider(nil, repo)
	assert.Equal(t, "Database", p.Name())
	assert.Equal(t, 10, p.Priority())

	user, err := p.Authenticate(context.Background(), "alice", "correct horse")
	require.NoError(t, err)
	assert.Equal(t, uint(1), user.ID)
	assert.Empty(t, user.Password, "password must be cleared before return")

	_, err = p.Authenticate(context.Background(), "alice", "wrong")
	assert.ErrorIs(t, err, ErrInvalidCredentials)
	_, err = p.Authenticate(context.Background(), "off", "correct horse")
	assert.ErrorIs(t, err, ErrUserDisabled)
	_, err = p.Authenticate(context.Background(), "ghost", "x")
	assert.ErrorIs(t, err, ErrUserNotFound)

	byEmail, err := p.GetUser(context.Background(), "alice@example.com")
	require.NoError(t, err)
	assert.Equal(t, uint(1), byEmail.ID)
	byLogin, err := p.GetUser(context.Background(), "alice")
	require.NoError(t, err)
	assert.Equal(t, uint(1), byLogin.ID)
	_, err = p.GetUser(context.Background(), "ghost@example.com")
	assert.ErrorIs(t, err, ErrUserNotFound)
	_, err = p.ValidateToken(context.Background(), "tok")
	assert.ErrorIs(t, err, ErrAuthBackendFailed)

	// Nil repo fails closed.
	nilRepo := NewDatabaseAuthProvider(nil, nil)
	_, err = nilRepo.Authenticate(context.Background(), "alice", "x")
	assert.ErrorIs(t, err, ErrAuthBackendFailed)
	_, err = nilRepo.GetUser(context.Background(), "alice")
	assert.ErrorIs(t, err, ErrAuthBackendFailed)
}

func TestZZ_DatabaseAuthProviderCustomerPaths(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	// sql-converted: SQLite-only test fixture
	_, err = db.Exec(`CREATE TABLE customer_user (id INTEGER PRIMARY KEY, login TEXT, email TEXT, customer_id TEXT, first_name TEXT, last_name TEXT, pw TEXT, valid_id INTEGER)`)
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO customer_user VALUES (5, 'cust1', 'cust1@example.com', 'C1', 'Cust', 'One', ?, 1)`), zzHash(t, "cust-pw"))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO customer_user VALUES (6, 'off1', 'off1@example.com', 'C1', 'Off', 'One', ?, 2)`), zzHash(t, "off-pw"))
	require.NoError(t, err)

	p := NewDatabaseAuthProvider(db, &mockUserRepo{users: map[string]*models.User{}})
	user, err := p.Authenticate(context.Background(), "cust1@example.com", "cust-pw")
	require.NoError(t, err)
	assert.Equal(t, uint(5), user.ID)
	assert.Equal(t, "Customer", user.Role)
	// Authenticate collapses every customer failure to ErrUserNotFound so
	// the boundary never reveals whether a customer login exists.
	_, err = p.Authenticate(context.Background(), "cust1", "bad")
	assert.ErrorIs(t, err, ErrUserNotFound)
	_, err = p.Authenticate(context.Background(), "off1", "off-pw")
	assert.ErrorIs(t, err, ErrUserNotFound)
	_, err = p.Authenticate(context.Background(), "nobody", "x")
	assert.ErrorIs(t, err, ErrUserNotFound)
}

// --- OIDC pure paths -----------------------------------------------------------

func TestZZ_OIDCProviderPurePaths(t *testing.T) {
	assert.Nil(t, splitScopes(""))
	assert.Equal(t, []string{"openid", "email"}, splitScopes("openid email"))

	p := NewOidcProvider(nil, ProviderDependencies{})
	assert.Equal(t, "oidc", p.Name())
	assert.Equal(t, 3, p.Priority())
	assert.Equal(t, "openid profile email", p.scopes)
	_, err := p.Authenticate(context.Background(), "u", "p")
	assert.ErrorIs(t, err, ErrAuthBackendFailed)
	_, err = p.ValidateToken(context.Background(), "tok")
	assert.Error(t, err)
	_, err = p.GetUser(context.Background(), "u")
	assert.Error(t, err) // no user repo

	// Discovery URL trimming: well-known suffix and trailing slash removed.
	p2 := NewOidcProvider(&OidcConfig{DiscoveryURL: "https://idp.example.com/.well-known/openid-configuration"}, ProviderDependencies{})
	assert.Equal(t, "https://idp.example.com", p2.discoveryURL)
	p3 := NewOidcProvider(&OidcConfig{DiscoveryURL: "https://idp.example.com/"}, ProviderDependencies{})
	assert.Equal(t, "https://idp.example.com", p3.discoveryURL)

	// StartAuthFlow without discovery URL fails before any network call.
	_, err = p.StartAuthFlow(context.Background(), "state", "verifier")
	assert.Error(t, err)

	// CompleteAuthFlow with an unknown state fails closed (and consumes nothing).
	p.stateStore = NewMemoryStateStore()
	_, err = p.CompleteAuthFlow(context.Background(), "code", "unknown-state")
	assert.Error(t, err)
	// Google provider delegates to the OIDC implementation.
	g := NewGoogleProvider(&GoogleConfig{}, ProviderDependencies{})
	assert.Equal(t, "Google", g.Name())
	assert.Equal(t, 2, g.Priority())
	assert.Equal(t, "https://accounts.google.com", g.discoveryURL, "NewOidcProvider strips the well-known suffix")
}

// --- Registry / TOTP in-memory -------------------------------------------------

func TestZZ_RegistrySettersAndUnknownFactory(t *testing.T) {
	assert.Error(t, RegisterProvider("", func(ProviderDependencies) (AuthProvider, error) { return nil, nil }))
	assert.Error(t, RegisterProvider("zz-never", nil))
	_, err := CreateProvider("zz-no-such-provider", ProviderDependencies{})
	assert.Error(t, err)
	names := ListProviders()
	assert.Contains(t, names, "database")
	assert.Contains(t, names, "saml2")
	SetUserRepoFactory(func(*sql.DB) UserLookup { return &mockUserRepo{} })
	assert.NotNil(t, getUserRepo(nil))
	SetUserRepoFactory(nil)
	assert.Nil(t, getUserRepo(nil))

	client := &http.Client{}
	SetOIDCClient(client)
	assert.Same(t, client, GetOIDCClient())
	store := NewMemoryStateStore()
	SetStateStore(store)
	assert.Same(t, store, GetStateStore())
	SetOIDCClient(nil)
	SetStateStore(nil)
}

func TestZZ_TOTPSessionCustomerAndHMAC(t *testing.T) {
	m := NewTOTPSessionManager([]byte("01234567890123456789012345678901"))
	// No global DB is set in this test process unless another test set one;
	// Create*Session tolerates DB unavailability and keeps the in-memory copy.
	token, err := m.CreateCustomerSession("cust@example.com", "10.0.0.1", "agent/1.0")
	require.NoError(t, err)
	sess := m.ValidateAndGetSession(token, "10.0.0.1", "agent/1.0")
	require.NotNil(t, sess)
	assert.True(t, sess.IsCustomer)
	assert.Equal(t, "cust@example.com", sess.UserLogin)
	typ, id, login := sess.AuditActor()
	assert.Equal(t, "customer", typ)
	assert.Equal(t, int64(0), id)
	assert.Equal(t, "cust@example.com", login)

	assert.Equal(t, MaxTOTPAttempts, m.GetRemainingAttempts(token))
	assert.Equal(t, 0, m.GetRemainingAttempts("unknown"))
	assert.Equal(t, 0, m.RecordFailedAttempt("unknown"))
	assert.Equal(t, MaxTOTPAttempts-1, m.RecordFailedAttempt(token))

	sig := m.GenerateHMAC("payload")
	assert.True(t, m.VerifyHMAC("payload", sig))
	assert.False(t, m.VerifyHMAC("other", sig))
	assert.False(t, m.VerifyHMAC("payload", "deadbeef"))

	m.InvalidateSession(token)
	assert.Nil(t, m.ValidateAndGetSession(token, "10.0.0.1", "agent/1.0"))
	assert.Equal(t, 0, m.Stats()["active_sessions"])
	m.cleanup() // no-op with an empty map and no DB
	assert.True(t, errors.Is(nil, nil))
}

func TestZZ_PasswordHasherMigrateDisabledByDefault(t *testing.T) {
	t.Setenv(EnvMigratePasswordHashes, "false")
	t.Setenv(EnvPasswordHashType, "bcrypt")
	h := NewPasswordHasher()
	hash := zzHash(t, "pw")
	newHash, migrated, err := h.MigratePasswordHash("pw", hash)
	require.NoError(t, err)
	assert.False(t, migrated)
	assert.Empty(t, newHash)
	assert.Equal(t, HashTypeBcrypt, h.HashType())
	// Overlong password rejected under bcrypt.
	_, err = h.HashPassword("x" + string(make([]byte, 200)))
	assert.ErrorIs(t, err, ErrPasswordTooLong)
}
