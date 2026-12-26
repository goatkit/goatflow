package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Plugin pages are HTML documents guarded by SessionOrJWTAuth: an
// unauthenticated browser load must be redirected to the login page with
// the requested URL preserved as ?next=, not answered with a JSON 401.
func TestSessionOrJWTAuthRedirectsHTMLToLogin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/ui/calendar/", SessionOrJWTAuth(), func(c *gin.Context) {
		c.String(http.StatusOK, "calendar page")
	})

	req := httptest.NewRequest(http.MethodGet, "/ui/calendar/", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/login?next=%2Fui%2Fcalendar%2F", w.Header().Get("Location"))
}

func TestSessionOrJWTAuthJSONForAPICallers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/ui/calendar/", SessionOrJWTAuth(), func(c *gin.Context) {
		c.String(http.StatusOK, "calendar page")
	})

	req := httptest.NewRequest(http.MethodGet, "/ui/calendar/", nil)
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, w.Body.String(), "Authentication required")
}

func TestSessionOrJWTAuthInvalidTokenRedirectsAndClearsCookies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	getTestDB(t)
	// Initialise the global JWT manager the same way other tests do.
	_ = testSessionToken(t, 1, "admin@test.com", "admin@test.com", "Admin", true, 0)

	r := gin.New()
	r.GET("/ui/calendar/", SessionOrJWTAuth(), func(c *gin.Context) {
		c.String(http.StatusOK, "calendar page")
	})

	req := httptest.NewRequest(http.MethodGet, "/ui/calendar/", nil)
	req.Header.Set("Accept", "text/html")
	req.AddCookie(&http.Cookie{Name: "auth_token", Value: "not-a-real-token"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/login?next=%2Fui%2Fcalendar%2F", w.Header().Get("Location"))
	cleared := false
	for _, ck := range w.Result().Cookies() {
		if ck.Name == "auth_token" && ck.Value == "" && ck.MaxAge < 0 {
			cleared = true
		}
	}
	assert.True(t, cleared, "invalid token cookie should be expired, got %v", w.Result().Cookies())
}

func TestLoginPagePreservesNext(t *testing.T) {
	r := setupLanguageSelectorTestRouter(t)

	req := httptest.NewRequest(http.MethodGet, "/login?next=/ui/calendar/", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `name="next" value="/ui/calendar/"`)

	// External targets are never echoed into the form. Assert on the hidden
	// input element itself: the page JS legitimately contains the string
	// input[name="next"] in a querySelector.
	req = httptest.NewRequest(http.MethodGet, "/login?next=https://evil.example/x", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.NotContains(t, w.Body.String(), `<input type="hidden" name="next"`)
}
