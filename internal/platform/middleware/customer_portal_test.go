package middleware

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
)

// The gate must re-check customer_user.valid_id: a still-unexpired JWT
// must not keep a disabled (or deleted) customer in the portal.
func TestCustomerPortalGateRechecksCustomerValidity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	useFakeSessions(t, "live")
	jwtManager := auth.NewJWTManager("middleware-auth-suite-signing-key-0123456789", time.Hour)
	token, err := jwtManager.GenerateTokenWithLogin("live", 7, "cust@example.com", "cust@example.com", "Customer", false, 1)
	require.NoError(t, err)

	router := gin.New()
	router.Use(CustomerPortalGate(jwtManager))
	router.GET("/customer", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })

	do := func(t *testing.T) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		req, _ := http.NewRequest(http.MethodGet, "/customer", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		router.ServeHTTP(w, req)
		return w
	}

	t.Run("disabled customer is refused despite a valid JWT", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		defer database.ResetDB()
		database.SetDB(db)
		mock.ExpectQuery("SELECT 1 FROM customer_user").
			WithArgs("cust@example.com").WillReturnError(sql.ErrNoRows)

		w := do(t)
		assert.Equal(t, http.StatusForbidden, w.Code)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("valid customer passes", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		mock.MatchExpectationsInOrder(false)
		defer db.Close()
		defer database.ResetDB()
		database.SetDB(db)
		mock.ExpectQuery("SELECT 1 FROM customer_user").
			WithArgs("cust@example.com").
			WillReturnRows(sqlmock.NewRows([]string{"1"}).AddRow(1))
		mock.ExpectQuery("SELECT customer_id FROM customer_user").
			WithArgs("cust@example.com").
			WillReturnRows(sqlmock.NewRows([]string{"customer_id"}).AddRow("acme-co"))
		// Global config (5 keys) plus per-company overrides over the
		// global load again: each key probes sysconfig_modified then
		// sysconfig_default; no rows means built-in defaults apply.
		for range 20 {
			mock.ExpectQuery("SELECT effective_value").WillReturnError(sql.ErrNoRows)
		}

		w := do(t)
		assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestBypassCustomerCaptiveRedirect(t *testing.T) {
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "login page", path: "/customer/login", want: true},
		{name: "logout", path: "/customer/logout", want: true},
		{name: "customer api", path: "/customer/api/preferences/language", want: true},
		{name: "profile page", path: "/customer/profile", want: true},
		{name: "profile update", path: "/customer/profile/update", want: true},
		{name: "password form", path: "/customer/password/form", want: true},
		{name: "similar profile prefix", path: "/customer/profiled", want: false},
		{name: "similar api prefix", path: "/customer/apiary", want: false},
		{name: "dashboard remains captive", path: "/customer", want: false},
		{name: "tickets remain captive", path: "/customer/tickets", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := bypassCustomerCaptiveRedirect(tt.path); got != tt.want {
				t.Fatalf("bypassCustomerCaptiveRedirect(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}
