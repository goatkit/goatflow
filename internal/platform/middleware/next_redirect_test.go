package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestSafeNextPath(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"/ui/calendar/", "/ui/calendar/"},
		{"/ui/calendar/?view=month", "/ui/calendar/?view=month"},
		{"/dashboard", "/dashboard"},
		{"", ""},
		{"https://evil.example/x", ""},
		{"//evil.example/x", ""},
		{"/\\evil.example", ""},
		{"javascript:alert(1)", ""},
		{"relative/path", ""},
		{"/ok\x01bad", ""},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, SafeNextPath(tc.in), "SafeNextPath(%q)", tc.in)
	}
}

func TestLoginRedirectURL(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name   string
		target string
		accept string
		want   string
	}{
		{"agent page keeps next", "/ui/calendar/", "text/html", "/login?next=%2Fui%2Fcalendar%2F"},
		{"customer page uses customer login", "/customer/tickets", "text/html", "/customer/login?next=%2Fcustomer%2Ftickets"},
		{"login itself has no next", "/login", "text/html", "/login"},
		{"requested URL embedding an absolute URL is rejected whole", "/ui/x?next=https://evil.example", "text/html", "/login"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(w)
			ctx.Request = httptest.NewRequest(http.MethodGet, tc.target, nil)
			ctx.Request.Header.Set("Accept", tc.accept)
			assert.Equal(t, tc.want, LoginRedirectURL(ctx))
		})
	}
}

func TestLoginRedirectURLUsesContextLoginPath(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/ui/gate_ui/", nil)
	ctx.Set(LoginPathContextKey, "/customer/login")
	assert.Equal(t, "/customer/login?next=%2Fui%2Fgate_ui%2F", LoginRedirectURL(ctx))
}

func TestNextFromRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mk := func(body string) *gin.Context {
		w := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(w)
		ctx.Request = httptest.NewRequest(http.MethodPost, "/api/auth/2fa/verify?next=/from-query", strings.NewReader(body))
		ctx.Request.Header.Set("Content-Type", "application/json")
		return ctx
	}
	assert.Equal(t, "/from-json", NextFromRequest(mk(`{"code":"123456","next":"/from-json"}`), "/from-json"))
	assert.Equal(t, "/from-query", NextFromRequest(mk(`{"code":"123456"}`), ""))
	assert.Equal(t, "", NextFromRequest(mk(`{"code":"123456","next":"https://evil.example"}`), "https://evil.example"))
}

func TestIsHTMLPageRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mk := func(target, accept string, hx bool) *gin.Context {
		w := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(w)
		ctx.Request = httptest.NewRequest(http.MethodGet, target, nil)
		ctx.Request.Header.Set("Accept", accept)
		if hx {
			ctx.Request.Header.Set("HX-Request", "true")
		}
		return ctx
	}
	assert.True(t, IsHTMLPageRequest(mk("/ui/calendar/", "text/html", false)))
	assert.False(t, IsHTMLPageRequest(mk("/ui/calendar/", "text/html", true)), "HTMX fragments are not page loads")
	assert.False(t, IsHTMLPageRequest(mk("/api/v1/tickets", "text/html", false)), "API paths never redirect")
	assert.False(t, IsHTMLPageRequest(mk("/ui/calendar/", "application/json", false)))
}
