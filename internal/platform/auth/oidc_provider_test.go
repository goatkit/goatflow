package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/goatkit/goatflow/internal/platform/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// recordingUserRepo wraps mockUserRepo and records SyncGroups calls.
type recordingUserRepo struct {
	*mockUserRepo
	mu        sync.Mutex
	syncCalls [][]string
}

func (r *recordingUserRepo) SyncGroups(userID uint, groupNames []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	recorded := append([]string(nil), groupNames...)
	r.syncCalls = append(r.syncCalls, recorded)
	return nil
}

func (r *recordingUserRepo) lastSync() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.syncCalls) == 0 {
		return nil
	}
	return r.syncCalls[len(r.syncCalls)-1]
}

func TestVerifiedEmailClaim(t *testing.T) {
	t.Parallel()

	_, err := verifiedEmailClaim(map[string]interface{}{"email": "a@example.com", "email_verified": false}, "email")
	assert.Error(t, err, "unverified email must be rejected")

	_, err = verifiedEmailClaim(map[string]interface{}{"email": "a@example.com"}, "email")
	assert.Error(t, err, "missing email_verified must be rejected")

	_, err = verifiedEmailClaim(map[string]interface{}{"email_verified": true}, "email")
	assert.Error(t, err, "missing email must be rejected")

	email, err := verifiedEmailClaim(map[string]interface{}{"email": "a@example.com", "email_verified": true}, "email")
	require.NoError(t, err)
	assert.Equal(t, "a@example.com", email)
}

func TestCheckIDTokenNonce(t *testing.T) {
	t.Parallel()
	assert.NoError(t, checkIDTokenNonce("abc", "abc"))
	assert.Error(t, checkIDTokenNonce("abc", "different"), "mismatched nonce must be rejected")
	assert.Error(t, checkIDTokenNonce("abc", ""), "missing id_token nonce must be rejected")
	assert.Error(t, checkIDTokenNonce("", "abc"), "no stored nonce must fail closed")
}

func TestFilterClaimGroups(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"users"}, filterClaimGroups([]string{"users", "admin"}, nil),
		"admin claim must be dropped without an allow-list")
	assert.Equal(t, []string{"admin"}, filterClaimGroups([]string{"admin"}, []string{"admin"}),
		"allow-listed admin may be granted")
	assert.Empty(t, filterClaimGroups([]string{"admin"}, nil), "admin alone grants nothing by default")
	assert.Equal(t, []string{"support"}, filterClaimGroups([]string{" support ", "support", ""}, nil))
}

func TestOidcLookupOrProvisionUser_GroupSyncDropsAdmin(t *testing.T) {
	repo := &recordingUserRepo{mockUserRepo: &mockUserRepo{users: map[string]*models.User{
		"a@example.com": {ID: 42, Login: "a@example.com", Email: "a@example.com"},
	}}}
	provider := NewOidcProvider(&OidcConfig{AutoProvision: true}, ProviderDependencies{UserRepo: repo})

	_, err := provider.lookupOrProvisionUser(context.Background(), "a@example.com", "A", "B", "", []string{"users", "admin"})
	require.NoError(t, err)
	assert.Equal(t, []string{"users"}, repo.lastSync(), "sync must carry only non-privileged groups")

	_, err = provider.lookupOrProvisionUser(context.Background(), "a@example.com", "A", "B", "", []string{"admin"})
	require.NoError(t, err)
	assert.Empty(t, repo.lastSync(), "admin-only claim must sync an empty set, revoking prior memberships")
}

func TestOidcLookupOrProvisionUser_AllowListedAdminGranted(t *testing.T) {
	repo := &recordingUserRepo{mockUserRepo: &mockUserRepo{users: map[string]*models.User{
		"a@example.com": {ID: 42, Login: "a@example.com", Email: "a@example.com"},
	}}}
	provider := NewOidcProvider(&OidcConfig{AutoProvision: true, PrivilegedGroupAllowList: []string{"admin"}},
		ProviderDependencies{UserRepo: repo})

	_, err := provider.lookupOrProvisionUser(context.Background(), "a@example.com", "A", "B", "", []string{"admin"})
	require.NoError(t, err)
	assert.Equal(t, []string{"admin"}, repo.lastSync())
}

// fakeDiscoveryServer serves an OIDC discovery document whose
// authorization endpoint is unique per request (counter-based).
func fakeDiscoveryServer(t *testing.T) *httptest.Server {
	t.Helper()
	var hits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		n := hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 srv.URL,
			"authorization_endpoint": srv.URL + "/authorize/" + itoa(n),
			"token_endpoint":         srv.URL + "/token",
			"jwks_uri":               srv.URL + "/jwks",
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func itoa(n int32) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func TestOidcStartAuthFlow_StoresNonceAndSendsIt(t *testing.T) {
	srv := fakeDiscoveryServer(t)
	stateStore := NewMemoryStateStore()
	require.NoError(t, stateStore.StoreState("state-1", StateData{ProviderID: 1, CodeVerifier: "v"}))
	provider := NewOidcProvider(&OidcConfig{DiscoveryURL: srv.URL, ClientID: "c", RedirectURL: "https://sp.example.test/cb"},
		ProviderDependencies{StateStore: stateStore, OIDCClient: http.DefaultClient})

	authURL, err := provider.StartAuthFlow(context.Background(), "state-1", "verifier")
	require.NoError(t, err)

	parsed, err := url.Parse(authURL)
	require.NoError(t, err)
	sentNonce := parsed.Query().Get("nonce")
	assert.NotEmpty(t, sentNonce, "authorization request must carry a nonce")
	stored, ok := stateStore.GetState("state-1")
	require.True(t, ok, "state entry must survive StartAuthFlow")
	assert.Equal(t, sentNonce, stored.Nonce, "stored nonce must match the one sent")
	assert.Equal(t, "v", stored.CodeVerifier, "existing state data must be preserved")
}

func TestOidcConcurrentStartAuthFlowsUseOwnProviders(t *testing.T) {
	srv := fakeDiscoveryServer(t)
	provider := NewOidcProvider(&OidcConfig{DiscoveryURL: srv.URL, ClientID: "c", RedirectURL: "https://sp.example.test/cb"},
		ProviderDependencies{StateStore: NewMemoryStateStore(), OIDCClient: http.DefaultClient})

	const flows = 16
	var wg sync.WaitGroup
	urls := make([]string, flows)
	errs := make([]error, flows)
	for i := range flows {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			urls[i], errs[i] = provider.StartAuthFlow(context.Background(), "state", "verifier")
		}(i)
	}
	wg.Wait()

	seen := make(map[string]bool, flows)
	for i, authURL := range urls {
		require.NoError(t, errs[i], "flow %d", i)
		parsed, err := url.Parse(authURL)
		require.NoError(t, err)
		assert.False(t, seen[parsed.Path], "flow %d reused another flow's authorization endpoint %s", i, parsed.Path)
		seen[parsed.Path] = true
		assert.NotEmpty(t, parsed.Query().Get("nonce"))
	}
	assert.Len(t, seen, flows, "every flow must use the provider discovered for itself")
}

func TestOidcCustomerLookupFirst(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")

	newProvider := func(db *sql.DB, autoProvision bool) *oidcProvider {
		return NewOidcProvider(&OidcConfig{UserTable: "customer", AutoProvision: autoProvision},
			ProviderDependencies{DB: db, UserRepo: &mockUserRepo{users: map[string]*models.User{}}})
	}

	t.Run("existing customer logs in with auto-provision off", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		mock.ExpectQuery("SELECT customer_user_login FROM service_customer_user").
			WithArgs("cust@example.com").WillReturnRows(sqlmock.NewRows([]string{"customer_user_login"}).AddRow("cust@example.com"))
		provider := newProvider(db, false)
		user, err := provider.lookupOrProvisionUser(context.Background(), "cust@example.com", "Cust", "Omer", "", nil)
		require.NoError(t, err)
		assert.Equal(t, "Customer", user.Role)
		require.NoError(t, mock.ExpectationsWereMet(), "no insert must happen for an existing customer")
	})

	t.Run("unknown customer with auto-provision off is refused", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		mock.ExpectQuery("SELECT customer_user_login FROM service_customer_user").
			WithArgs("new@example.com").WillReturnError(sql.ErrNoRows)
		provider := newProvider(db, false)
		_, err = provider.lookupOrProvisionUser(context.Background(), "new@example.com", "New", "User", "", nil)
		require.Error(t, err)
		require.NoError(t, mock.ExpectationsWereMet(), "no insert must happen when auto-provision is off")
	})

	t.Run("unknown customer with auto-provision on is inserted once", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		mock.ExpectQuery("SELECT customer_user_login FROM service_customer_user").
			WithArgs("new@example.com").WillReturnError(sql.ErrNoRows)
		mock.ExpectExec("INSERT INTO service_customer_user").
			WithArgs("new@example.com", sqlmock.AnyArg(), 1).WillReturnResult(sqlmock.NewResult(0, 1))
		provider := newProvider(db, true)
		user, err := provider.lookupOrProvisionUser(context.Background(), "new@example.com", "New", "User", "", nil)
		require.NoError(t, err)
		assert.Equal(t, "new@example.com", user.Login)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// TestPKCEGeneration verifies that PKCE code verifier and challenge are generated correctly
func TestPKCEGeneration(t *testing.T) {
	t.Parallel()
	// Generate code verifier
	codeVerifier := oauth2.GenerateVerifier()
	assert.NotEmpty(t, codeVerifier, "code verifier should not be empty")
	assert.GreaterOrEqual(t, len(codeVerifier), 43, "code verifier should be at least 43 characters")

	// Generate S256 challenge from verifier
	codeChallenge := oauth2.S256ChallengeFromVerifier(codeVerifier)
	assert.NotEmpty(t, codeChallenge, "code challenge should not be empty")
	assert.Len(t, codeChallenge, 43, "S256 challenge should be exactly 43 characters (base64url-encoded SHA256)")
}

// TestPKCEChallengeConsistency verifies that generating the same verifier produces the same challenge
func TestPKCEChallengeConsistency(t *testing.T) {
	t.Parallel()
	codeVerifier := oauth2.GenerateVerifier()

	// Generate challenge twice
	challenge1 := oauth2.S256ChallengeFromVerifier(codeVerifier)
	challenge2 := oauth2.S256ChallengeFromVerifier(codeVerifier)

	assert.Equal(t, challenge1, challenge2, "same verifier should produce same challenge")
}

// TestPKCEMultipleVerifiers verifies that different verifiers produce different challenges
func TestPKCEMultipleVerifiers(t *testing.T) {
	t.Parallel()
	verifier1 := oauth2.GenerateVerifier()
	verifier2 := oauth2.GenerateVerifier()

	challenge1 := oauth2.S256ChallengeFromVerifier(verifier1)
	challenge2 := oauth2.S256ChallengeFromVerifier(verifier2)

	assert.NotEqual(t, verifier1, verifier2, "different calls should produce different verifiers")
	assert.NotEqual(t, challenge1, challenge2, "different verifiers should produce different challenges")
}

// TestOidcProvider_Name verifies the provider name
func TestOidcProvider_Name(t *testing.T) {
	t.Parallel()
	stateStore := NewMemoryStateStore()
	provider := NewOidcProvider(&OidcConfig{
		DiscoveryURL: "https://example.com/.well-known/openid-configuration",
		ClientID:     "test-client",
		ClientSecret: "test-secret",
		Scopes:       "openid email profile",
	}, ProviderDependencies{
		StateStore: stateStore,
		UserRepo:   &mockUserRepo{users: make(map[string]*models.User)},
	})

	assert.Equal(t, "oidc", provider.Name())
}

// TestOidcProvider_Priority verifies the provider priority
func TestOidcProvider_Priority(t *testing.T) {
	t.Parallel()
	stateStore := NewMemoryStateStore()
	provider := NewOidcProvider(&OidcConfig{
		DiscoveryURL: "https://example.com/.well-known/openid-configuration",
		ClientID:     "test-client",
		ClientSecret: "test-secret",
		Scopes:       "openid email profile",
	}, ProviderDependencies{
		StateStore: stateStore,
		UserRepo:   &mockUserRepo{users: make(map[string]*models.User)},
	})

	assert.Equal(t, 3, provider.Priority())
}

// TestOidcProvider_AuthenticateReturnsError verifies that password authentication returns error
func TestOidcProvider_AuthenticateReturnsError(t *testing.T) {
	t.Parallel()
	stateStore := NewMemoryStateStore()
	provider := NewOidcProvider(&OidcConfig{
		DiscoveryURL: "https://example.com/.well-known/openid-configuration",
		ClientID:     "test-client",
		ClientSecret: "test-secret",
		Scopes:       "openid email profile",
	}, ProviderDependencies{
		StateStore: stateStore,
		UserRepo:   &mockUserRepo{users: make(map[string]*models.User)},
	})

	_, err := provider.Authenticate(nil, "user", "pass")
	assert.Error(t, err)
	assert.Equal(t, ErrAuthBackendFailed, err)
}
