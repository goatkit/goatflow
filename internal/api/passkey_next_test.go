package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTakePasskeyNext(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("returns validated next and clears the cookie", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/auth/passkey/finish", nil)
		c.Request.AddCookie(&http.Cookie{Name: "passkey_next", Value: "/calendar"})

		assert.Equal(t, "/calendar", takePasskeyNext(c))

		// The cookie must be cleared so a later login cannot replay it.
		cleared := false
		for _, ck := range w.Result().Cookies() {
			if ck.Name == "passkey_next" {
				cleared = ck.MaxAge < 0 || ck.Expires.IsZero()
				assert.Empty(t, ck.Value)
			}
		}
		require.True(t, cleared, "passkey_next cookie was not cleared")
	})

	t.Run("rejects external next and clears the cookie", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/auth/passkey/finish", nil)
		c.Request.AddCookie(&http.Cookie{Name: "passkey_next", Value: "https://evil.example/x"})

		assert.Equal(t, "", takePasskeyNext(c))
	})

	t.Run("no cookie returns empty", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/auth/passkey/finish", nil)
		assert.Equal(t, "", takePasskeyNext(c))
	})
}
