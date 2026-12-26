package middleware

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
	_ "github.com/mattn/go-sqlite3"
)

// --- fakes --------------------------------------------------------------------

type zzQueueChecker struct {
	admin     bool
	adminErr  error
	access    map[uint]bool // queueID -> allowed
	accessErr error
	anyIDs    []uint
	anyErr    error
}

func (f *zzQueueChecker) IsAdmin(_ context.Context, _ uint) (bool, error) { return f.admin, f.adminErr }
func (f *zzQueueChecker) HasQueueAccess(_ context.Context, _ uint, q uint, _ string) (bool, error) {
	if f.accessErr != nil {
		return false, f.accessErr
	}
	return f.access[q], nil
}
func (f *zzQueueChecker) GetAccessibleQueueIDs(_ context.Context, _ uint, _ string) ([]uint, error) {
	return f.anyIDs, f.anyErr
}

type zzResolver struct {
	tickets []ResolvedTicket
	err     error
}

func (f *zzResolver) ResolveTickets(_ *sql.DB, _ string) ([]ResolvedTicket, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.tickets, nil
}

type zzVerifier struct {
	token *platformmodels.APIToken
	err   error
}

func (f *zzVerifier) VerifyToken(_ context.Context, _ string) (*platformmodels.APIToken, error) {
	return f.token, f.err
}
func (f *zzVerifier) UpdateLastUsed(_ context.Context, _ int64, _ string) error { return nil }

type zzJWTManager struct {
	claims *auth.Claims
	err    error
}

func (f *zzJWTManager) ValidateToken(_ string) (*auth.Claims, error) { return f.claims, f.err }

func zzSetDB(t *testing.T, db *sql.DB) {
	t.Helper()
	database.SetDB(db)
	t.Cleanup(database.ResetDB)
}

func zzSQLite(t *testing.T, ddl ...string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	for _, q := range ddl {
		_, err := db.Exec(database.ConvertPlaceholders(q))
		require.NoError(t, err, "ddl %s", q)
	}
	return db
}

func zzServe(router *gin.Engine, method, target string, headers map[string]string, body string) *httptest.ResponseRecorder {
	var bodyReader io.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, bodyReader)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func zzAuthRouter(mw gin.HandlerFunc, handler gin.HandlerFunc, setUser func(*gin.Context)) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		if setUser != nil {
			setUser(c)
		}
		c.Next()
	})
	router.Use(mw)
	router.GET("/x/:queue_id", handler)
	router.GET("/x", handler)
	// Single :id param: both ticket middlewares fall back to Param("id").
	router.GET("/ticket/:id", handler)
	return router
}

func zzOK(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) }

// --- Queue access --------------------------------------------------------------

func TestZZ_RequireQueueAccessDecisions(t *testing.T) {
	prevFactory := queueAccessCheckerFactory
	defer func() { queueAccessCheckerFactory = prevFactory }()

	db := zzSQLite(t, `CREATE TABLE dummy (id INTEGER)`)
	zzSetDB(t, db)
	queueAccessCheckerFactory = func(*sql.DB) QueueAccessChecker {
		return &zzQueueChecker{access: map[uint]bool{5: true}}
	}

	setUser := func(c *gin.Context) { c.Set("user_id", 9) }
	router := zzAuthRouter(RequireQueueAccess("ro"), zzOK, setUser)
	assert.Equal(t, http.StatusOK, zzServe(router, "GET", "/x/5", nil, "").Code)

	// Conflicting path vs query queue IDs.
	assert.Equal(t, http.StatusBadRequest, zzServe(router, "GET", "/x/5?queue_id=6", nil, "").Code)
	// Query agrees with path.
	assert.Equal(t, http.StatusOK, zzServe(router, "GET", "/x/5?queue_id=5", nil, "").Code)
	// Non-admin without permission.
	assert.Equal(t, http.StatusForbidden, zzServe(router, "GET", "/x/7", nil, "").Code)
	// JSON body queue_id is checked and restored for the handler.
	var seenBody string
	probe := zzAuthRouter(RequireQueueAccess("ro"), func(c *gin.Context) {
		var m map[string]any
		_ = json.NewDecoder(c.Request.Body).Decode(&m)
		seenBody = m["queue_id"].(string)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}, setUser)
	assert.Equal(t, http.StatusOK, zzServe(probe, "GET", "/x/5", map[string]string{"Content-Type": "application/json"}, `{"queue_id":"5"}`).Code)
	assert.Equal(t, "5", seenBody)
	assert.Equal(t, http.StatusBadRequest, zzServe(probe, "GET", "/x/5", map[string]string{"Content-Type": "application/json"}, `{"queue_id":6}`).Code)

	// Admin bypasses the permission map.
	queueAccessCheckerFactory = func(*sql.DB) QueueAccessChecker { return &zzQueueChecker{admin: true} }
	w := zzServe(router, "GET", "/x/7", nil, "")
	assert.Equal(t, http.StatusOK, w.Code)

	// Checker errors surface as 500, not as allow.
	queueAccessCheckerFactory = func(*sql.DB) QueueAccessChecker { return &zzQueueChecker{adminErr: errors.New("db down")} }
	assert.Equal(t, http.StatusInternalServerError, zzServe(router, "GET", "/x/5", nil, "").Code)
	queueAccessCheckerFactory = func(*sql.DB) QueueAccessChecker { return &zzQueueChecker{accessErr: errors.New("db down")} }
	assert.Equal(t, http.StatusInternalServerError, zzServe(router, "GET", "/x/5", nil, "").Code)

	// No factory: unavailable.
	queueAccessCheckerFactory = nil
	assert.Equal(t, http.StatusInternalServerError, zzServe(router, "GET", "/x/5", nil, "").Code)

	// Customer principal and malformed user id.
	custRouter := zzAuthRouter(RequireQueueAccess("ro"), zzOK, func(c *gin.Context) {
		c.Set("user_id", 9)
		c.Set("is_customer", true)
	})
	assert.Equal(t, http.StatusForbidden, zzServe(custRouter, "GET", "/x/5", nil, "").Code)
	badRouter := zzAuthRouter(RequireQueueAccess("ro"), zzOK, func(c *gin.Context) { c.Set("user_id", "not-a-number") })
	assert.Equal(t, http.StatusInternalServerError, zzServe(badRouter, "GET", "/x/5", nil, "").Code)
}

func TestZZ_RequireAnyQueueAccessDecisions(t *testing.T) {
	prev := queueAccessCheckerFactory
	defer func() { queueAccessCheckerFactory = prev }()
	zzSetDB(t, zzSQLite(t, `CREATE TABLE dummy (id INTEGER)`))
	queueAccessCheckerFactory = func(*sql.DB) QueueAccessChecker {
		return &zzQueueChecker{anyIDs: []uint{2, 3}}
	}
	router := zzAuthRouter(RequireAnyQueueAccess("ro"), zzOK, func(c *gin.Context) { c.Set("user_id", 1) })
	assert.Equal(t, http.StatusOK, zzServe(router, "GET", "/x", nil, "").Code)

	queueAccessCheckerFactory = func(*sql.DB) QueueAccessChecker { return &zzQueueChecker{anyIDs: nil} }
	assert.Equal(t, http.StatusForbidden, zzServe(router, "GET", "/x", nil, "").Code)
	queueAccessCheckerFactory = func(*sql.DB) QueueAccessChecker { return &zzQueueChecker{admin: true} }
	assert.Equal(t, http.StatusOK, zzServe(router, "GET", "/x", nil, "").Code)
	queueAccessCheckerFactory = func(*sql.DB) QueueAccessChecker { return &zzQueueChecker{anyErr: errors.New("boom")} }
	assert.Equal(t, http.StatusInternalServerError, zzServe(router, "GET", "/x", nil, "").Code)

	// Customer may pass RequireCustomerOrAnyQueueAccess without any queue grant.
	queueAccessCheckerFactory = func(*sql.DB) QueueAccessChecker { return &zzQueueChecker{anyIDs: []uint{2}} }
	custRouter := zzAuthRouter(RequireCustomerOrAnyQueueAccess("ro"), zzOK, func(c *gin.Context) {
		c.Set("user_id", 4)
		c.Set("is_customer", true)
	})
	assert.Equal(t, http.StatusOK, zzServe(custRouter, "GET", "/x", nil, "").Code)
	// Agent with no queues is still denied by the wrapper.
	queueAccessCheckerFactory = func(*sql.DB) QueueAccessChecker { return &zzQueueChecker{anyIDs: nil} }
	agentRouter := zzAuthRouter(RequireCustomerOrAnyQueueAccess("ro"), zzOK, func(c *gin.Context) { c.Set("user_id", 4) })
	assert.Equal(t, http.StatusForbidden, zzServe(agentRouter, "GET", "/x", nil, "").Code)
}

func TestZZ_RequireQueueAccessFromTicket(t *testing.T) {
	prevQ, prevR := queueAccessCheckerFactory, ticketQueueResolverFactory
	defer func() { queueAccessCheckerFactory, ticketQueueResolverFactory = prevQ, prevR }()
	zzSetDB(t, zzSQLite(t, `CREATE TABLE dummy (id INTEGER)`))
	ticketQueueResolverFactory = func() TicketQueueResolver {
		return &zzResolver{tickets: []ResolvedTicket{{ID: 42, QueueID: 5}}}
	}
	queueAccessCheckerFactory = func(*sql.DB) QueueAccessChecker {
		return &zzQueueChecker{access: map[uint]bool{5: true}}
	}
	router := zzAuthRouter(RequireQueueAccessFromTicket("ro"), func(c *gin.Context) {
		assert.EqualValues(t, 42, c.GetUint64("ticket_id"))
		assert.EqualValues(t, 5, c.GetUint("queue_id"))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}, func(c *gin.Context) { c.Set("user_id", 1) })
	assert.Equal(t, http.StatusOK, zzServe(router, "GET", "/ticket/42", nil, "").Code)

	// Ticket resolved to a queue the user cannot read.
	queueAccessCheckerFactory = func(*sql.DB) QueueAccessChecker { return &zzQueueChecker{} }
	assert.Equal(t, http.StatusForbidden, zzServe(router, "GET", "/ticket/42", nil, "").Code)
	// Resolver reports no ticket.
	ticketQueueResolverFactory = func() TicketQueueResolver { return &zzResolver{err: sql.ErrNoRows} }
	assert.Equal(t, http.StatusNotFound, zzServe(router, "GET", "/ticket/42", nil, "").Code)
	ticketQueueResolverFactory = func() TicketQueueResolver { return &zzResolver{err: errors.New("boom")} }
	assert.Equal(t, http.StatusInternalServerError, zzServe(router, "GET", "/ticket/42", nil, "").Code)
	ticketQueueResolverFactory = nil
	assert.Equal(t, http.StatusInternalServerError, zzServe(router, "GET", "/ticket/42", nil, "").Code)
}

func TestZZ_RequireTicketReadOrCustomerOwner(t *testing.T) {
	db := zzSQLite(t, `CREATE TABLE ticket (id INTEGER PRIMARY KEY, customer_user_id TEXT)`)
	zzSetDB(t, db)
	_, err := db.Exec(database.ConvertPlaceholders(`INSERT INTO ticket VALUES (10, 'owner@example.com'), (11, 'other@example.com'), (12, NULL)`))
	require.NoError(t, err)
	router := zzAuthRouter(RequireTicketReadOrCustomerOwner(), zzOK, func(c *gin.Context) {
		c.Set("user_id", 3)
		c.Set("is_customer", true)
		c.Set("customer_login", "owner@example.com")
	})
	assert.Equal(t, http.StatusOK, zzServe(router, "GET", "/ticket/10", nil, "").Code)
	assert.Equal(t, http.StatusNotFound, zzServe(router, "GET", "/ticket/11", nil, "").Code, "foreign ticket existence must not leak")
	assert.Equal(t, http.StatusNotFound, zzServe(router, "GET", "/ticket/12", nil, "").Code)
	assert.Equal(t, http.StatusNotFound, zzServe(router, "GET", "/ticket/99", nil, "").Code)
	assert.Equal(t, http.StatusBadRequest, zzServe(router, "GET", "/ticket/abc", nil, "").Code)
}

// --- Admin group / admin audit --------------------------------------------------

func TestZZ_RequireAdminGroup(t *testing.T) {
	db := zzSQLite(t, `CREATE TABLE groups (id INTEGER PRIMARY KEY, name TEXT, valid_id INTEGER)`,
		`CREATE TABLE group_user (user_id INTEGER, group_id INTEGER)`,
		`INSERT INTO groups VALUES (1, 'admin', 1), (2, 'users', 1)`,
		`INSERT INTO group_user VALUES (7, 1), (8, 2)`)
	zzSetDB(t, db)
	router := zzAuthRouter(RequireAdminGroup(), zzOK, func(c *gin.Context) { c.Set("user_id", 7) })
	assert.Equal(t, http.StatusOK, zzServe(router, "GET", "/x", nil, "").Code)
	router2 := zzAuthRouter(RequireAdminGroup(), zzOK, func(c *gin.Context) { c.Set("user_id", 8) })
	assert.Equal(t, http.StatusForbidden, zzServe(router2, "GET", "/x", nil, "").Code)
}

func TestZZ_AdminAuditHelpers(t *testing.T) {
	assert.Equal(t, "denied", OutcomeForStatus(http.StatusForbidden))
	assert.Equal(t, "denied", OutcomeForStatus(http.StatusUnauthorized))
	assert.Equal(t, "success", OutcomeForStatus(http.StatusOK))
	assert.Equal(t, "failure", OutcomeForStatus(http.StatusInternalServerError))
	assert.True(t, isWriteMethod(http.MethodPost))
	assert.True(t, isWriteMethod(http.MethodDelete))
	assert.False(t, isWriteMethod(http.MethodGet))

	// Unauthenticated AuditAdminDenied records nothing and does not panic.
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/admin/x", nil)
	AuditAdminDenied(c)

	// GET AuditAdminWrite passes through untouched.
	router := gin.New()
	router.Use(AuditAdminWrite)
	router.GET("/admin/x", zzOK)
	assert.Equal(t, http.StatusOK, zzServe(router, "GET", "/admin/x", nil, "").Code)
}

// --- API tokens -----------------------------------------------------------------

func TestZZ_APITokenMiddleware(t *testing.T) {
	prev := tokenVerifier
	defer func() { tokenVerifier = prev }()

	router := func() *gin.Engine {
		gin.SetMode(gin.TestMode)
		r := gin.New()
		r.Use(APITokenAuthMiddleware())
		r.GET("/api/x", zzOK)
		return r
	}

	tokenVerifier = nil
	assert.Equal(t, http.StatusServiceUnavailable, zzServe(router(), "GET", "/api/x", map[string]string{"Authorization": "Bearer gf_abc"}, "").Code)
	assert.Equal(t, http.StatusUnauthorized, zzServe(router(), "GET", "/api/x", nil, "").Code)
	assert.Equal(t, http.StatusUnauthorized, zzServe(router(), "GET", "/api/x", map[string]string{"Authorization": "Bearer jwt-token"}, "").Code)

	tokenVerifier = &zzVerifier{err: errors.New("token expired")}
	assert.Equal(t, http.StatusUnauthorized, zzServe(router(), "GET", "/api/x", map[string]string{"Authorization": "Bearer gf_exp"}, "").Code)
	tokenVerifier = &zzVerifier{err: errors.New("token revoked")}
	assert.Equal(t, http.StatusUnauthorized, zzServe(router(), "GET", "/api/x", map[string]string{"Authorization": "Bearer gf_rev"}, "").Code)

	agent := &platformmodels.APIToken{ID: 1, UserID: 11, UserType: platformmodels.APITokenUserAgent, Scopes: []string{"tickets:read"}}
	tokenVerifier = &zzVerifier{token: agent}
	w := zzServe(router(), "GET", "/api/x", map[string]string{"Authorization": "Bearer gf_agent"}, "")
	assert.Equal(t, http.StatusOK, w.Code)

	// Customer token without a login falls back to the DB lookup (no DB -> no login, still passes).
	cust := &platformmodels.APIToken{ID: 2, UserID: 5, UserType: platformmodels.APITokenUserCustomer}
	tokenVerifier = &zzVerifier{token: cust}
	assert.Equal(t, http.StatusOK, zzServe(router(), "GET", "/api/x", map[string]string{"Authorization": "Bearer gf_cust"}, "").Code)

	// UnifiedAuthMiddleware: no token, API token, and JWT paths.
	jm := &zzJWTManager{claims: &auth.Claims{UserID: 9, Email: "a@example.com", Login: "a", Role: "Agent", SessionID: "live"}}
	tokenVerifier = &zzVerifier{token: agent}
	useFakeSessions(t, "live")
	uni := gin.New()
	uni.Use(UnifiedAuthMiddleware(jm))
	uni.GET("/api/x", zzOK)
	assert.Equal(t, http.StatusUnauthorized, zzServe(uni, "GET", "/api/x", nil, "").Code)
	assert.Equal(t, http.StatusOK, zzServe(uni, "GET", "/api/x", map[string]string{"Authorization": "Bearer gf_agent"}, "").Code)
	assert.Equal(t, http.StatusOK, zzServe(uni, "GET", "/api/x", map[string]string{"Authorization": "Bearer jwt-1"}, "").Code)
	bad := &zzJWTManager{err: errors.New("bad sig")}
	uni2 := gin.New()
	uni2.Use(UnifiedAuthMiddleware(bad))
	uni2.GET("/api/x", zzOK)
	assert.Equal(t, http.StatusUnauthorized, zzServe(uni2, "GET", "/api/x", map[string]string{"Authorization": "Bearer jwt-1"}, "").Code)
}

func TestZZ_RequireScopeAndExtractToken(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// No api_token in context: passes through.
	r := gin.New()
	r.Use(RequireScope("tickets:read"))
	r.GET("/x", zzOK)
	assert.Equal(t, http.StatusOK, zzServe(r, "GET", "/x", nil, "").Code)

	withToken := func(tok any, role string) *gin.Engine {
		e := gin.New()
		e.Use(func(c *gin.Context) {
			c.Set("api_token", tok)
			if role != "" {
				c.Set("user_role", role)
			}
			c.Next()
		})
		e.Use(RequireScope("tickets:read"))
		e.GET("/x", zzOK)
		return e
	}
	assert.Equal(t, http.StatusOK, zzServe(withToken(&platformmodels.APIToken{UserType: platformmodels.APITokenUserAgent, Scopes: []string{"tickets:read"}}, "Agent"), "GET", "/x", nil, "").Code)
	assert.Equal(t, http.StatusForbidden, zzServe(withToken(&platformmodels.APIToken{UserType: platformmodels.APITokenUserAgent, Scopes: []string{"other"}}, "Agent"), "GET", "/x", nil, "").Code)
	assert.Equal(t, http.StatusInternalServerError, zzServe(withToken("not-a-token", "Agent"), "GET", "/x", nil, "").Code)

	// ExtractToken precedence.
	probe := func(req *http.Request) string {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = req
		return ExtractToken(c)
	}
	withHeader := func(path, k, v string) *http.Request {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set(k, v)
		return req
	}
	assert.Equal(t, "tok1", probe(withHeader("/", "Authorization", "Bearer tok1")))
	assert.Equal(t, "gf_raw", probe(withHeader("/", "Authorization", "gf_raw")))
	assert.Empty(t, probe(httptest.NewRequest("GET", "/?token=qs", nil)), "query token rejected on plain GET")
	ws := httptest.NewRequest("GET", "/ws?token=ws-tok", nil)
	ws.Header.Set("Upgrade", "websocket")
	ws.Header.Set("Connection", "keep-alive, Upgrade")
	assert.Equal(t, "ws-tok", probe(ws))
	assert.Equal(t, "sse-tok", probe(httptest.NewRequest("GET", "/api/v1/sse?token=sse-tok", nil)))
	assert.Empty(t, probe(httptest.NewRequest("GET", "/api/v1/other?token=nope", nil)))
	assert.True(t, isAllowedSSEPath("/api/v1/plugins/my/events/stream"))
	assert.False(t, isAllowedSSEPath("/api/v1/plugins/my/only"))
	assert.Equal(t, "cookie-tok", probe(withHeader("/", "Cookie", "auth_token=cookie-tok")))
	assert.Equal(t, "cust-tok", probe(withHeader("/customer/home", "Cookie", "customer_auth_token=cust-tok; auth_token=agent-tok")))
	assert.False(t, allowsQueryToken(nil))
}

// --- Auth / session middleware ---------------------------------------------------

func TestZZ_AuthMiddlewareRequireAuth(t *testing.T) {
	useFakeSessions(t, "live")
	mgr := auth.NewJWTManager("middleware-auth-suite-signing-key-0123456789", time.Hour)
	mw := NewAuthMiddleware(mgr)
	router := func() *gin.Engine {
		r := gin.New()
		r.Use(mw.RequireAuth())
		r.GET("/x", zzOK)
		return r
	}
	assert.Equal(t, http.StatusUnauthorized, zzServe(router(), "GET", "/x", nil, "").Code)
	assert.Equal(t, http.StatusUnauthorized, zzServe(router(), "GET", "/x", map[string]string{"Authorization": "Bearer garbage"}, "").Code)

	tok, err := mgr.GenerateTokenWithLogin("dead", 1, "u", "u@example.com", "Agent", false, 1)
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnauthorized, zzServe(router(), "GET", "/x", map[string]string{"Authorization": "Bearer " + tok}, "").Code, "killed session revokes token")

	tok, err = mgr.GenerateTokenWithLogin("live", 1, "u", "u@example.com", "Agent", false, 1)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, zzServe(router(), "GET", "/x", map[string]string{"Authorization": "Bearer " + tok}, "").Code)

	// HTML request without token redirects to login instead of JSON 401.
	assert.Equal(t, http.StatusFound, zzServe(router(), "GET", "/x", map[string]string{"Accept": "text/html"}, "").Code)

	// Role / permission gates.
	roleRouter := gin.New()
	roleRouter.Use(func(c *gin.Context) { c.Set("user_role", "Agent"); c.Next() })
	roleRouter.Use(mw.RequireRole("Admin"))
	roleRouter.GET("/x", zzOK)
	assert.Equal(t, http.StatusForbidden, zzServe(roleRouter, "GET", "/x", nil, "").Code)
	roleRouter2 := gin.New()
	roleRouter2.Use(func(c *gin.Context) { c.Set("user_role", "Admin"); c.Next() })
	roleRouter2.Use(mw.RequireRole("Admin", "Agent"))
	roleRouter2.GET("/x", zzOK)
	assert.Equal(t, http.StatusOK, zzServe(roleRouter2, "GET", "/x", nil, "").Code)

	permRouter := gin.New()
	permRouter.Use(func(c *gin.Context) { c.Set("user_role", "Customer"); c.Next() })
	permRouter.Use(mw.RequirePermission(auth.PermissionAdminAccess))
	permRouter.GET("/x", zzOK)
	assert.Equal(t, http.StatusForbidden, zzServe(permRouter, "GET", "/x", nil, "").Code)
	assert.True(t, mw.IsAuthenticated(zzCtxWith("user_id", 1)))
	assert.False(t, mw.IsAuthenticated(zzCtx()))
	id, ok := mw.GetUserID(zzCtxWith("user_id", 3))
	assert.True(t, ok)
	assert.Equal(t, uint(3), id)
	_, ok = mw.GetUserID(zzCtx())
	assert.False(t, ok)
	role, ok := mw.GetUserRole(zzCtxWith("user_role", "Agent"))
	assert.True(t, ok)
	assert.Equal(t, "Agent", role)
	assert.True(t, mw.CanAccessTicket(zzCtxWithKV(map[string]any{"user_role": "Admin", "user_id": 1}), 99))
}

func zzCtx() *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/x", nil)
	return c
}

func zzCtxWith(k string, v any) *gin.Context {
	c := zzCtx()
	c.Set(k, v)
	return c
}

func zzCtxWithKV(m map[string]any) *gin.Context {
	c := zzCtx()
	for k, v := range m {
		c.Set(k, v)
	}
	return c
}

func TestZZ_SessionMiddleware(t *testing.T) {
	rbac := auth.NewRBAC()
	// RequireRole (session.go)
	r := gin.New()
	r.Use(RequireRole("Admin"))
	r.GET("/x", zzOK)
	assert.Equal(t, http.StatusForbidden, zzServe(r, "GET", "/x", nil, "").Code)
	r2 := gin.New()
	r2.Use(func(c *gin.Context) { c.Set("user_role", "Admin"); c.Next() })
	r2.Use(RequireRole("Admin"))
	r2.GET("/x", zzOK)
	assert.Equal(t, http.StatusOK, zzServe(r2, "GET", "/x", nil, "").Code)
	r3 := gin.New()
	r3.Use(func(c *gin.Context) { c.Set("user_role", 42); c.Next() })
	r3.Use(RequireRole("Admin"))
	r3.GET("/x", zzOK)
	assert.Equal(t, http.StatusForbidden, zzServe(r3, "GET", "/x", nil, "").Code)

	// GetCurrentUser
	id, email, role, ok := GetCurrentUser(zzCtxWithKV(map[string]any{"user_id": 5, "user_email": "e@x", "user_role": "Agent"}))
	assert.True(t, ok)
	assert.Equal(t, uint(5), id)
	assert.Equal(t, "e@x", email)
	assert.Equal(t, "Agent", role)
	_, _, _, ok = GetCurrentUser(zzCtxWith("user_id", 5))
	assert.False(t, ok)

	// RequirePermission: API path -> 403 JSON; HTML -> redirect.
	apiR := gin.New()
	apiR.Use(RequirePermission(rbac, auth.PermissionAdminAccess))
	apiR.GET("/api/x", zzOK)
	assert.Equal(t, http.StatusForbidden, zzServe(apiR, "GET", "/api/x", nil, "").Code)
	htmlR := gin.New()
	htmlR.Use(RequirePermission(rbac, auth.PermissionAdminAccess))
	htmlR.GET("/x", zzOK)
	assert.Equal(t, http.StatusSeeOther, zzServe(htmlR, "GET", "/x", nil, "").Code)
	adminR := gin.New()
	adminR.Use(func(c *gin.Context) { c.Set("user_role", "Admin"); c.Next() })
	adminR.Use(RequirePermission(rbac, auth.PermissionAdminAccess))
	adminR.GET("/api/x", zzOK)
	assert.Equal(t, http.StatusOK, zzServe(adminR, "GET", "/api/x", nil, "").Code)

	// RequireAnyPermission / admin / agent conveniences.
	anyR := gin.New()
	anyR.Use(func(c *gin.Context) { c.Set("user_role", "Agent"); c.Next() })
	anyR.Use(RequireAnyPermission(rbac, auth.PermissionAdminAccess, auth.PermissionTicketRead))
	anyR.GET("/api/x", zzOK)
	assert.Equal(t, http.StatusOK, zzServe(anyR, "GET", "/api/x", nil, "").Code)
	agentR := gin.New()
	agentR.Use(func(c *gin.Context) { c.Set("user_role", "Agent"); c.Next() })
	agentR.Use(RequireAgentAccess(rbac))
	agentR.GET("/api/x", zzOK)
	assert.Equal(t, http.StatusOK, zzServe(agentR, "GET", "/api/x", nil, "").Code)
	custR := gin.New()
	custR.Use(func(c *gin.Context) { c.Set("user_role", "Customer"); c.Next() })
	custR.Use(RequireAgentAccess(rbac))
	custR.GET("/api/x", zzOK)
	assert.Equal(t, http.StatusForbidden, zzServe(custR, "GET", "/api/x", nil, "").Code)

	// RequireTicketAccess: unauthenticated API 401; no id passes; admin passes.
	ta := gin.New()
	ta.Use(RequireTicketAccess(rbac))
	ta.GET("/api/tickets/:id", zzOK)
	assert.Equal(t, http.StatusUnauthorized, zzServe(ta, "GET", "/api/tickets/1", nil, "").Code)
	ta2 := gin.New()
	ta2.Use(func(c *gin.Context) {
		c.Set("user_id", 1)
		c.Set("user_email", "a@x")
		c.Set("user_role", "Admin")
		c.Next()
	})
	ta2.Use(RequireTicketAccess(rbac))
	ta2.GET("/api/tickets/:id", zzOK)
	assert.Equal(t, http.StatusOK, zzServe(ta2, "GET", "/api/tickets/1", nil, "").Code)
}

func TestZZ_PrincipalGates(t *testing.T) {
	assert.Equal(t, "/agent/dashboard", SafeNextPath("/agent/dashboard"))
	assert.Empty(t, SafeNextPath("https://evil.example"))
	assert.Empty(t, SafeNextPath("//evil.example"))
	assert.Empty(t, SafeNextPath(`/\evil`))
	assert.Empty(t, SafeNextPath("relative"))
	assert.Empty(t, SafeNextPath(""))

	agent := gin.New()
	agent.Use(RequireAgent())
	agent.GET("/x", zzOK)
	assert.Equal(t, http.StatusUnauthorized, zzServe(agent, "GET", "/x", nil, "").Code)
	agentAuth := gin.New()
	agentAuth.Use(func(c *gin.Context) { c.Set("user_id", 1); c.Set("user_role", "Agent"); c.Next() })
	agentAuth.Use(RequireAgent())
	agentAuth.GET("/x", zzOK)
	assert.Equal(t, http.StatusOK, zzServe(agentAuth, "GET", "/x", nil, "").Code)
	agentCust2 := gin.New()
	agentCust2.Use(func(c *gin.Context) { c.Set("user_id", 1); c.Set("user_role", "Customer"); c.Next() })
	agentCust2.Use(RequireAgent())
	agentCust2.GET("/x", zzOK)
	assert.Equal(t, http.StatusForbidden, zzServe(agentCust2, "GET", "/x", nil, "").Code)
	cust := gin.New()
	cust.Use(func(c *gin.Context) { c.Set("user_id", 1); c.Set("user_role", "Customer"); c.Next() })
	cust.Use(RequireCustomer())
	cust.GET("/x", zzOK)
	assert.Equal(t, http.StatusOK, zzServe(cust, "GET", "/x", nil, "").Code)

	// LoginRedirectURL preserves next for API-style requests.
	c := zzCtx()
	c.Request.URL.Path = "/agent/tickets"
	assert.Equal(t, "/login?next=%2Fagent%2Ftickets", LoginRedirectURL(c))
	loginCtx := zzCtx()
	loginCtx.Request.URL.Path = "/login"
	assert.Equal(t, "/login", LoginRedirectURL(loginCtx))
}

func TestZZ_TenantAndRequestIDAndHeaders(t *testing.T) {
	t.Setenv("GOATFLOW_CUSTOMER_HOSTMAP", "acme.example=3, other.example=7")
	assert.Equal(t, uint(3), ResolveTenantFromHost("acme.example"))
	assert.Equal(t, uint(3), ResolveTenantFromHost("acme.example:8080"))
	assert.Equal(t, uint(7), ResolveTenantFromHost("OTHER.example"))
	assert.Equal(t, uint(0), ResolveTenantFromHost("unknown.example"))
	assert.Equal(t, uint(0), ResolveTenantFromHost(""))

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(RequestID())
	r.Use(SecurityHeaders())
	r.GET("/x", zzOK)
	w := zzServe(r, "GET", "/x", map[string]string{"X-Request-ID": "given-id"}, "")
	assert.Equal(t, "given-id", w.Header().Get("X-Request-ID"))
	assert.Equal(t, "DENY", w.Header().Get("X-Frame-Options"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.Contains(t, w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'")
	w = zzServe(r, "GET", "/x", nil, "")
	assert.NotEmpty(t, w.Header().Get("X-Request-ID"))

	tr := gin.New()
	tr.Use(Tracing())
	tr.GET("/x", zzOK)
	assert.Equal(t, http.StatusOK, zzServe(tr, "GET", "/x", nil, "").Code)
}

// --- Database health / maintenance / dependencies -------------------------------

func TestZZ_DatabaseHealthCheck(t *testing.T) {
	// A closed DB pings fail: API gets JSON 503, HTML gets the error page, static bypasses.
	closedDB := zzSQLite(t, `CREATE TABLE dummy (id INTEGER)`)
	require.NoError(t, closedDB.Close())
	zzSetDB(t, closedDB)
	r := gin.New()
	r.Use(DatabaseHealthCheck())
	r.GET("/api/x", zzOK)
	r.GET("/x", zzOK)
	r.GET("/static/app.css", zzOK)
	r.GET("/health", zzOK)
	assert.Equal(t, http.StatusServiceUnavailable, zzServe(r, "GET", "/api/x", nil, "").Code)
	w := zzServe(r, "GET", "/x", nil, "")
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Contains(t, w.Body.String(), "Database Connection Error")
	assert.Equal(t, http.StatusOK, zzServe(r, "GET", "/static/app.css", nil, "").Code)
	assert.Equal(t, http.StatusOK, zzServe(r, "GET", "/health", nil, "").Code)

	// Live sqlite DB pings fine.
	zzSetDB(t, zzSQLite(t, `CREATE TABLE dummy (id INTEGER)`))
	assert.Equal(t, http.StatusOK, zzServe(r, "GET", "/x", nil, "").Code)
}

func TestZZ_MaintenanceAndDependencyFactories(t *testing.T) {
	prevM, prevQ := maintenanceCheckerFactory, queueAccessCheckerFactory
	defer func() { maintenanceCheckerFactory, queueAccessCheckerFactory = prevM, prevQ }()
	maintenanceCheckerFactory = nil
	queueAccessCheckerFactory = nil
	assert.Nil(t, NewMaintenanceChecker(nil))
	assert.Nil(t, NewQueueAccessChecker(nil))
	SetMaintenanceCheckerFactory(func(*sql.DB) MaintenanceChecker {
		return zzMaintenance{active: &platformmodels.SystemMaintenance{NotifyMessage: new("down for upgrades")}}
	})
	SetQueueAccessCheckerFactory(func(*sql.DB) QueueAccessChecker { return &zzQueueChecker{admin: true} })
	assert.NotNil(t, NewMaintenanceChecker(nil))
	assert.NotNil(t, NewQueueAccessChecker(nil))

	gin.SetMode(gin.TestMode)
	sawActive := false
	r := gin.New()
	r.Use(MaintenanceNotification(nil))
	r.GET("/x", func(c *gin.Context) {
		if _, ok := c.Get("MaintenanceActive"); ok {
			sawActive = true
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	assert.Equal(t, http.StatusOK, zzServe(r, "GET", "/x", nil, "").Code)
	assert.True(t, sawActive, "active maintenance must be exposed to handlers")

	// Nil factory: maintenance middleware passes through without setting it.
	maintenanceCheckerFactory = nil
	sawActive = false
	assert.Equal(t, http.StatusOK, zzServe(r, "GET", "/x", nil, "").Code)
	assert.False(t, sawActive)
}

type zzMaintenance struct {
	active *platformmodels.SystemMaintenance
	coming *platformmodels.SystemMaintenance
}

func (f zzMaintenance) IsActive() (*platformmodels.SystemMaintenance, error) { return f.active, nil }
func (f zzMaintenance) IsComing(int) (*platformmodels.SystemMaintenance, error) {
	return f.coming, nil
}

// --- Rate limiting ---------------------------------------------------------------

func TestZZ_RateLimiterBasicsAndConfig(t *testing.T) {
	rl := NewRateLimiter()
	assert.True(t, rl.Allow("k", 2))
	assert.True(t, rl.Allow("k", 2))
	assert.False(t, rl.Allow("k", 2))
	assert.Equal(t, 0, rl.Remaining("k"))
	assert.True(t, rl.AllowPer("k2", 1, time.Minute))
	assert.False(t, rl.AllowPer("k2", 1, time.Minute))
	ok, remaining, _ := rl.Take("k3", 2, time.Minute)
	assert.True(t, ok)
	assert.Equal(t, 1, remaining)

	t.Setenv("RATE_LIMIT_ENABLED", "bogus")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "-5")
	cfg, enBad, rpmBad, _, _ := parseAPIRateLimitConfig()
	assert.True(t, enBad)
	assert.True(t, rpmBad)
	assert.True(t, cfg.Enabled)
	assert.Equal(t, DefaultAPIRateLimitPerMinute, cfg.RequestsPerMinute)

	t.Setenv("RATE_LIMIT_ENABLED", "off")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "42")
	cfg, _, _, _, _ = parseAPIRateLimitConfig()
	assert.False(t, cfg.Enabled)
	assert.Equal(t, 42, cfg.RequestsPerMinute)

	assert.True(t, IsAPIPath("/api/v1/x"))
	assert.False(t, IsAPIPath("/agent"))
	ValidateAPIRateLimitConfig() // must not panic on valid env
}

func TestZZ_AllowSessionAndRefreshRateLimits(t *testing.T) {
	ResetSessionAPIRateLimiter()
	t.Setenv("RATE_LIMIT_ENABLED", "true")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "1")
	newCtx := func() *gin.Context {
		nc := zzCtx()
		nc.Request = httptest.NewRequest("GET", "/api/x", nil)
		nc.Set("user_id", 55)
		return nc
	}
	c := newCtx()
	assert.True(t, AllowSessionAPIRequest(c))
	assert.Equal(t, "1", c.Writer.Header().Get("X-RateLimit-Limit"))
	c2 := newCtx()
	assert.False(t, AllowSessionAPIRequest(c2), "second request in the window must be rejected")
	assert.Equal(t, http.StatusTooManyRequests, c2.Writer.Status())
	assert.NotEmpty(t, c2.Writer.Header().Get("Retry-After"))

	// Disabled: always allowed.
	ResetSessionAPIRateLimiter()
	t.Setenv("RATE_LIMIT_ENABLED", "false")
	c3 := zzCtx()
	c3.Request = httptest.NewRequest("GET", "/api/x", nil)
	assert.True(t, AllowSessionAPIRequest(c3))
	assert.True(t, AllowRefreshTokenRequest(c2))
	assert.True(t, AllowSessionAPIRequest(nil))
	assert.True(t, AllowRefreshTokenRequest(nil))
}

func TestZZ_APITokenRateLimitViaMiddleware(t *testing.T) {
	prev := tokenVerifier
	defer func() { tokenVerifier = prev }()
	// Unique token ID isolates the global apiTokenRateLimiter bucket.
	tokenVerifier = &zzVerifier{token: &platformmodels.APIToken{ID: 987654, UserID: 1, UserType: platformmodels.APITokenUserAgent, RateLimit: 1}}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(APITokenAuthMiddleware())
	r.GET("/api/x", zzOK)
	assert.Equal(t, http.StatusOK, zzServe(r, "GET", "/api/x", map[string]string{"Authorization": "Bearer gf_rl"}, "").Code)
	assert.Equal(t, http.StatusTooManyRequests, zzServe(r, "GET", "/api/x", map[string]string{"Authorization": "Bearer gf_rl"}, "").Code)
}

// --- i18n / demo -----------------------------------------------------------------

func TestZZ_I18nMiddleware(t *testing.T) {
	m := NewI18nMiddleware()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(m.Handle())
	r.GET("/x", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"lang": c.GetString(LanguageContextKey)})
	})
	var body map[string]any
	decode := func(w *httptest.ResponseRecorder) string {
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return body["lang"].(string)
	}
	assert.Equal(t, "de", decode(zzServe(r, "GET", "/x?lang=de", nil, "")))
	assert.Equal(t, "en", decode(zzServe(r, "GET", "/x?lang=xx", nil, "")))
	assert.Equal(t, "fr", decode(zzServe(r, "GET", "/x", map[string]string{"Accept-Language": "fr-FR,fr;q=0.9,en;q=0.8"}, "")))
	assert.Equal(t, "en", decode(zzServe(r, "GET", "/x", map[string]string{"Accept-Language": "zz"}, "")))
	assert.Equal(t, "es", decode(zzServe(r, "GET", "/x", map[string]string{"Cookie": "goatflow_lang=es"}, "")))

	c := zzCtx()
	assert.Equal(t, "en", GetLanguage(c))
	c.Set(LanguageContextKey, "de")
	assert.Equal(t, "de", GetLanguage(c))
	assert.Equal(t, "de", m.parseAcceptLanguage("de-DE;q=0.9"))
	assert.Empty(t, m.parseAcceptLanguage(""))
	assert.True(t, m.isSupported("ja"))
	assert.False(t, m.isSupported("xx"))
	// Translation helpers must return non-empty strings for known keys.
	assert.NotEmpty(t, T(c, "common.welcome"))
	_ = TranslateError(c, "common.error")
	_ = TranslateSuccess(c, "common.success")
	_ = TranslateValidation(c, "common.validation")
	w := zzServe(r, "GET", "/x", nil, "")
	_ = w
}

func TestZZ_DemoModeDisabledPassthrough(t *testing.T) {
	// No demo-mode config loaded in this harness: both middlewares pass through.
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(DemoMode())
	r.Use(DemoGuard())
	r.GET("/x", func(c *gin.Context) {
		_, set := c.Get("is_demo")
		c.JSON(http.StatusOK, gin.H{"demo": set})
	})
	w := zzServe(r, "GET", "/x", nil, "")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.NotContains(t, w.Body.String(), `"demo":true`)
}
