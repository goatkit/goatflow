package middleware

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestDenyPrincipalHonorsLoginPathContextAndCustomerFEOnly(t *testing.T) {
	html := map[string]string{"Accept": "text/html"}

	// Agent hitting a customer_app plugin UI at /ui/portal/ must be sent to
	// /customer/login (stamped via LoginPathContextKey), not /login.
	w := serve(t, RequireCustomer(), func(c *gin.Context) {
		c.Set(LoginPathContextKey, "/customer/login")
		seedCtx(c, 1, "Agent", nil)
	}, http.MethodGet, "/ui/portal/", html)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/customer/login", w.Header().Get("Location"))

	// Unauthenticated browser hitting a customer_app plugin UI at /ui/portal/.
	w = serve(t, RequireCustomer(), func(c *gin.Context) {
		c.Set(LoginPathContextKey, "/customer/login")
	}, http.MethodGet, "/ui/portal/", html)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/customer/login", w.Header().Get("Location"))

	// Spoofed/external LoginPathContextKey must be ignored, falling back safely.
	w = serve(t, RequireAgent(), func(c *gin.Context) {
		c.Set(LoginPathContextKey, "https://evil.example/login")
	}, http.MethodGet, "/ui/agent_app/", html)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/login", w.Header().Get("Location"))

	// CustomerFEOnly redirects even non-/customer paths to /customer/login.
	t.Setenv("CUSTOMER_FE_ONLY", "true")
	w = serve(t, RequireAgent(), nil, http.MethodGet, "/dashboard", html)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/customer/login", w.Header().Get("Location"))
}

func TestLoginRedirectURLNoSelfLoopOnLoginQueryAndStrictContextValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name     string
		target   string
		ctxPath  string
		custOnly string
		wantLoc  string
	}{
		{
			name:    "login with query string does not self-nest next",
			target:  "/login?error=expired",
			wantLoc: "/login",
		},
		{
			name:    "customer login with query string does not self-nest next",
			target:  "/customer/login?error=invalid",
			wantLoc: "/customer/login",
		},
		{
			name:    "spoofed context login path is ignored",
			target:  "/ui/app/",
			ctxPath: "https://evil.example/phish",
			wantLoc: "/login?next=%2Fui%2Fapp%2F",
		},
		{
			name:     "CustomerFEOnly redirects to customer login preserving next",
			target:   "/ui/portal/home",
			custOnly: "true",
			wantLoc:  "/customer/login?next=%2Fui%2Fportal%2Fhome",
		},
		{
			name:     "explicit /login context path wins over CustomerFEOnly",
			target:   "/ui/agent_app/",
			ctxPath:  "/login",
			custOnly: "true",
			wantLoc:  "/login?next=%2Fui%2Fagent_app%2F",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.custOnly != "" {
				t.Setenv("CUSTOMER_FE_ONLY", tc.custOnly)
			}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodGet, tc.target, nil)
			if tc.ctxPath != "" {
				c.Set(LoginPathContextKey, tc.ctxPath)
			}
			assert.Equal(t, tc.wantLoc, LoginRedirectURL(c))
		})
	}
}

func TestNextFromRequestStrictPrecedenceNoFallthrough(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// Unsafe form value must NOT fall through to a safe query value.
	form := url.Values{"next": {"//evil.example/x"}}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/auth/login?next=/dashboard", strings.NewReader(form.Encode()))
	c.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	assert.Equal(t, "", NextFromRequest(c, "/from-json"))

	// Safe form value wins over JSON and query.
	form = url.Values{"next": {"/from-form"}}
	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/auth/login?next=/from-query", strings.NewReader(form.Encode()))
	c.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	assert.Equal(t, "/from-form", NextFromRequest(c, "/from-json"))

	// Unsafe JSON value must NOT fall through to a safe query value.
	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/auth/login?next=/from-query", strings.NewReader(`{"next":"https://evil.example"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	assert.Equal(t, "", NextFromRequest(c, "https://evil.example"))
}
