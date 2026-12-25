package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional tests for the remaining customer portal routes: the auth gate,
// language and session-timeout preferences, profile updates, the ticket list
// scoping and the customer close-ticket flow.

// zzCustomerPortalRouter wires the portal handlers behind a fake customer
// session (username/role set by middleware).
func zzCustomerPortalRouter(t *testing.T, login string, demo bool, routes func(r *gin.Engine)) *gin.Engine {
	t.Helper()
	setupTemplateRenderer(t)
	gin.SetMode(gin.TestMode)
	db := isolatedDB(t)
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(func(c *gin.Context) {
		c.Set("username", login)
		c.Set("user_role", "Customer")
		if demo {
			c.Set("is_demo", true)
		}
		c.Next()
	})
	_ = db
	routes(r)
	return r
}

// zzUnauthPortalRouter wires the same handlers without any customer session.
func zzUnauthPortalRouter(t *testing.T, routes func(r *gin.Engine)) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := isolatedDB(t)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Next() })
	_ = db
	routes(r)
	return r
}

func TestCustomerPortalPreferencesAuthGate(t *testing.T) {
	routes := func(r *gin.Engine) {
		r.GET("/customer/language", handleCustomerGetLanguage(isolatedDB(t)))
		r.GET("/customer/session-timeout", handleCustomerGetSessionTimeout(isolatedDB(t)))
		r.POST("/customer/profile", handleCustomerUpdateProfile(isolatedDB(t)))
	}

	// Browser navigation: redirect to the login page.
	r := zzUnauthPortalRouter(t, routes)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/customer/language", nil)
	req.Header.Set("Accept", "text/html")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusFound, w.Code)
	assert.Equal(t, "/customer/login", w.Header().Get("Location"))

	// JSON client: 401 instead of a redirect.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/customer/session-timeout", nil)
	req.Header.Set("Accept", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusUnauthorized, w.Code)

	// POST without a session must not write anything.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/customer/profile",
		strings.NewReader(`{"first_name":"Sneaky","last_name":"Update"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestCustomerLanguagePreferenceFlow(t *testing.T) {
	db := isolatedDB(t)
	_, login := zzCreateCustomer(t, "zzcustlang", "unused")

	r := zzCustomerPortalRouter(t, login, false, func(r *gin.Engine) {
		r.GET("/customer/language", handleCustomerGetLanguage(db))
		r.POST("/customer/language", handleCustomerSetLanguage(db))
	})

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/customer/language", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// Unsupported language is rejected and nothing is persisted.
	w := post(`{"value":"klingon"}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Equal(t, 0, countRows(t, db,
		`SELECT COUNT(*) FROM customer_preferences WHERE user_id = ? AND preferences_key = 'Language'`, login))

	// Supported language persists and sets the cookie.
	w = post(`{"value":"de"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	ck := findCookie(w.Result().Cookies(), "lang")
	require.NotNil(t, ck)
	assert.Equal(t, "de", ck.Value)
	var saved string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT preferences_value FROM customer_preferences WHERE user_id = ? AND preferences_key = 'Language'`),
		login).Scan(&saved))
	assert.Equal(t, "de", saved)

	// GET reflects the saved language and lists the available ones.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/customer/language", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"value":"de"`)
	assert.Contains(t, w.Body.String(), `"available"`)

	// Empty value resets to the system default: the row is removed.
	w = post(`{"value":""}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0, countRows(t, db,
		`SELECT COUNT(*) FROM customer_preferences WHERE user_id = ? AND preferences_key = 'Language'`, login))
}

func TestCustomerLanguageDemoModeIsSessionOnly(t *testing.T) {
	db := isolatedDB(t)
	_, login := zzCreateCustomer(t, "zzcustdemo", "unused")

	r := zzCustomerPortalRouter(t, login, true, func(r *gin.Engine) {
		r.POST("/customer/language", handleCustomerSetLanguage(db))
	})

	req := httptest.NewRequest(http.MethodPost, "/customer/language", strings.NewReader(`{"value":"de"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	ck := findCookie(w.Result().Cookies(), "lang")
	require.NotNil(t, ck)
	assert.Equal(t, "de", ck.Value)
	assert.Equal(t, 0, countRows(t, db,
		`SELECT COUNT(*) FROM customer_preferences WHERE user_id = ? AND preferences_key = 'Language'`, login),
		"demo mode must not persist the language")
}

func TestCustomerSessionTimeoutPreferenceFlow(t *testing.T) {
	db := isolatedDB(t)
	_, login := zzCreateCustomer(t, "zzcusttimeout", "unused")

	r := zzCustomerPortalRouter(t, login, false, func(r *gin.Engine) {
		r.GET("/customer/session-timeout", handleCustomerGetSessionTimeout(db))
		r.POST("/customer/session-timeout", handleCustomerSetSessionTimeout(db))
	})

	// Default: 0 means "system default".
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/customer/session-timeout", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"value":0`)

	// Malformed body is a validation error.
	req := httptest.NewRequest(http.MethodPost, "/customer/session-timeout", strings.NewReader(`{"value":"abc"}`))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// A valid timeout persists (clamped to the allowed range) and is read back.
	req = httptest.NewRequest(http.MethodPost, "/customer/session-timeout", strings.NewReader(`{"value":3600}`))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var saved int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT preferences_value FROM customer_preferences WHERE user_id = ? AND preferences_key = 'SessionTimeout'`),
		login).Scan(&saved))
	assert.Equal(t, 3600, saved)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/customer/session-timeout", nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"value":3600`)
}

func TestCustomerUpdateProfileFlow(t *testing.T) {
	db := isolatedDB(t)
	_, login := zzCreateCustomer(t, "zzcustprof", "unused")

	r := zzCustomerPortalRouter(t, login, false, func(r *gin.Engine) {
		r.POST("/customer/profile", handleCustomerUpdateProfile(db))
	})

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/customer/profile", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// Missing names: refused, nothing changes.
	w := post(`{"first_name":"","last_name":""}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	var first string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT first_name FROM customer_user WHERE login = ?`), login).Scan(&first))
	assert.Equal(t, "Cust", first)

	// Valid update lands in the row.
	w = post(`{"first_name":"Noreen","last_name":"Updated","title":"Dr","phone":"123","mobile":"456"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var firstName, lastName, title string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT first_name, last_name, title FROM customer_user WHERE login = ?`), login).
		Scan(&firstName, &lastName, &title))
	assert.Equal(t, "Noreen", firstName)
	assert.Equal(t, "Updated", lastName)
	assert.Equal(t, "Dr", title)
}

func TestCustomerTicketListScoping(t *testing.T) {
	db := isolatedDB(t)
	loginA := fmt.Sprintf("zza_%d@example.test", time.Now().UnixNano())
	loginB := fmt.Sprintf("zzb_%d@example.test", time.Now().UnixNano())
	custAttInsertCustomer(t, db, loginA)
	custAttInsertCustomer(t, db, loginB)
	tnA := fmt.Sprintf("ZZA%d", time.Now().UnixNano()%1e12)
	tnB := fmt.Sprintf("ZZB%d", time.Now().UnixNano()%1e12)
	custAttInsertTicket(t, db, tnA, loginA)
	custAttInsertTicket(t, db, tnB, loginB)

	render := func(login, query string) string {
		r := zzCustomerPortalRouter(t, login, false, func(r *gin.Engine) {
			r.GET("/customer/tickets", handleCustomerTickets(db))
		})
		req := httptest.NewRequest(http.MethodGet, "/customer/tickets"+query, nil)
		req.Header.Set("Accept", "text/html")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		return w.Body.String()
	}

	bodyA := render(loginA, "")
	assert.Contains(t, bodyA, tnA)
	assert.NotContains(t, bodyA, tnB, "customer must not see another customer's tickets")

	// Search filters within the customer's own tickets only.
	bodySearch := render(loginA, "?search="+strings.ToLower(tnA))
	assert.Contains(t, bodySearch, tnA)
	assert.NotContains(t, bodySearch, tnB)

	// A sort column outside the allowlist falls back to the default and still
	// renders (no SQL injection via the sort parameter).
	bodyEvil := render(loginA, "?sort=tn;DROP+TABLE+tickets--")
	assert.Contains(t, bodyEvil, tnA)
}

func TestCustomerCloseTicketFlows(t *testing.T) {
	db := isolatedDB(t)
	login := fmt.Sprintf("zzclose_%d@example.test", time.Now().UnixNano())
	otherLogin := fmt.Sprintf("zzcloseother_%d@example.test", time.Now().UnixNano())
	custAttInsertCustomer(t, db, login)
	custAttInsertCustomer(t, db, otherLogin)
	tn := fmt.Sprintf("ZZC%d", time.Now().UnixNano()%1e12)
	ticketID := custAttInsertTicket(t, db, tn, login)
	openStateID := covLookupID(t, db, "ticket_state", "open")
	closedStateID := covLookupID(t, db, "ticket_state", "closed successful")
	// Start from a known open state.
	_, err := db.Exec(database.ConvertPlaceholders(`UPDATE ticket SET ticket_state_id = ? WHERE id = ?`), openStateID, ticketID)
	require.NoError(t, err)

	closeTicket := func(asLogin string) *httptest.ResponseRecorder {
		rr := zzCustomerPortalRouter(t, asLogin, false, func(r *gin.Engine) {
			r.POST("/customer/tickets/:id/close", handleCustomerCloseTicket(db))
		})
		req := httptest.NewRequest(http.MethodPost, "/customer/tickets/"+fmt.Sprint(ticketID)+"/close", nil)
		w := httptest.NewRecorder()
		rr.ServeHTTP(w, req)
		return w
	}

	// Another customer's ticket: refused, state untouched.
	w := closeTicket(otherLogin)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Equal(t, openStateID, covTicketField(t, db, ticketID, "ticket_state_id"))

	// Owner closes an open ticket: redirect, state closed, note added.
	w = closeTicket(login)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	assert.Equal(t, "/customer/tickets", w.Header().Get("Location"))
	assert.Equal(t, closedStateID, covTicketField(t, db, ticketID, "ticket_state_id"))
	assert.Equal(t, 1, countRows(t, db,
		`SELECT COUNT(*) FROM article a JOIN article_data_mime m ON m.article_id = a.id
		  WHERE a.ticket_id = ? AND m.a_subject = 'Ticket closed by customer'`, ticketID))

	// Closing again: already closed.
	w = closeTicket(login)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "already closed")
}

func TestCustomerNewTicketAndDashboardRender(t *testing.T) {
	db := isolatedDB(t)
	_, login := zzCreateCustomer(t, "zzcustpages", "unused")

	r := zzCustomerPortalRouter(t, login, false, func(r *gin.Engine) {
		r.GET("/customer/tickets/new", handleCustomerNewTicket(db))
		r.GET("/customer/dashboard", handleCustomerDashboard(db))
	})

	for _, path := range []string{"/customer/tickets/new", "/customer/dashboard"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept", "text/html")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, path+": "+w.Body.String())
		assert.NotContains(t, w.Body.String(), "{{", path+" must be fully rendered")
	}
}