package shared

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWave2ParseDuration(t *testing.T) {
	d, err := parseDuration("7d")
	require.NoError(t, err)
	assert.Equal(t, 7*24*time.Hour, d)
	d, err = parseDuration(" 4h ")
	require.NoError(t, err)
	assert.Equal(t, 4*time.Hour, d)
	_, err = parseDuration("bogus")
	require.Error(t, err)
	_, err = parseDuration("")
	require.Error(t, err)
}

func TestWave2SessionConfigDefaultsAndClamps(t *testing.T) {
	// No config registered in tests: system defaults apply.
	assert.Positive(t, GetSystemSessionMaxTime())
	assert.GreaterOrEqual(t, GetSystemSessionIdleTime(), 0)
	assert.LessOrEqual(t, GetSystemSessionIdleTime(), GetSystemSessionMaxTime())
	assert.Equal(t, GetSystemSessionMaxTime(), ResolveSessionTimeout(0))
	assert.Equal(t, GetSystemSessionMaxTime(), ResolveSessionTimeout(-5))
	assert.Equal(t, GetSystemSessionMaxTime(), ResolveSessionTimeout(1<<30))
	assert.Positive(t, ResolveSessionTimeout(3600))
	assert.LessOrEqual(t, ResolveSessionTimeout(3600), GetSystemSessionMaxTime())
}

func TestWave2TicketStateHelpers(t *testing.T) {
	now := GetEffectivePendingTime(0)
	assert.WithinDuration(t, time.Now().UTC().Add(DefaultPendingDuration), now, time.Minute)
	assert.Equal(t, int64(123456), GetEffectivePendingTimeUnix(123456))
	assert.Equal(t, 123456, EnsurePendingTime(123456))
	assert.Positive(t, EnsurePendingTime(0))
	assert.Equal(t, "", buildTicketStateSlug("  "))
	assert.Equal(t, "open_new", buildTicketStateSlug("Open New"))
	keys := ticketStateLookupKeys("Open")
	assert.Contains(t, keys, "open")
	assert.Contains(t, keys, "new")
}

func TestWave2LoadTicketStatesForForm(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	mock.ExpectQuery("SELECT ts.id").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "type_id", "type_name"}).
			AddRow(1, "new", 1, "New").AddRow(2, "closed", 2, "Closed"))
	states, lookup, err := LoadTicketStatesForForm(db)
	require.NoError(t, err)
	require.Len(t, states, 2)
	assert.Equal(t, "new", states[0]["Slug"])
	assert.Contains(t, lookup, "new")
	assert.Contains(t, lookup, "closed")
	assert.NoError(t, mock.ExpectationsWereMet())

	_, _, err = LoadTicketStatesForForm(nil)
	require.Error(t, err)

	mock.ExpectQuery("SELECT ts.id").WillReturnError(errors.New("db down"))
	_, _, err = LoadTicketStatesForForm(db)
	require.Error(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2SendToastResponseVariants(t *testing.T) {
	gin.SetMode(gin.TestMode)
	run := func(req *http.Request, fn func(*gin.Context)) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = req
		fn(c)
		return w
	}
	mk := func(header string, val string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/x", nil)
		if header != "" {
			r.Header.Set(header, val)
		}
		return r
	}

	// HTMX success: HTML toast with escaped message.
	w := run(mk("HX-Request", "true"), func(c *gin.Context) { SendToastResponse(c, true, "<b>done</b>", "/next") })
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "&lt;b&gt;done&lt;/b&gt;")
	assert.NotContains(t, w.Body.String(), "<b>done</b>")

	// HTMX failure: error partial, 400.
	w = run(mk("HX-Request", "true"), func(c *gin.Context) { SendToastResponse(c, false, "bad", "") })
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "bad")

	// JSON success with redirect.
	w = run(mk("Accept", "application/json"), func(c *gin.Context) { SendToastResponse(c, true, "ok", "/there") })
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"redirect":"/there"`)

	// JSON failure.
	w = run(mk("Accept", "application/json"), func(c *gin.Context) { SendToastResponse(c, false, "nope", "") })
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Plain form success: redirect with ?success=1 (via a real engine so the
	// Location header is written by the handler, not a test-context quirk).
	engine := gin.New()
	engine.POST("/toast", func(c *gin.Context) {
		target := c.Query("target")
		SendToastResponse(c, true, "ok", target)
	})
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/toast?target=/back", nil))
	assert.Equal(t, http.StatusFound, w.Code)
	assert.Equal(t, "/back?success=1", w.Header().Get("Location"))
	w = httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/toast?target=/back%3Fx%3D1", nil))
	assert.Equal(t, "/back?x=1&success=1", w.Header().Get("Location"))

	// Plain failure without redirect: JSON body.
	w = run(mk("", ""), func(c *gin.Context) { SendToastResponse(c, false, "no", "") })
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"success":false`)

	// SendToastError non-HTMX.
	w = run(mk("", ""), func(c *gin.Context) { SendToastError(c, http.StatusTeapot, "teapot") })
	assert.Equal(t, http.StatusTeapot, w.Code)
	assert.Contains(t, w.Body.String(), "teapot")
}

func TestWave2UserContextUnauthenticated(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)

	assert.Equal(t, 0, GetUserID(c))
	assert.Equal(t, 0, GetUserIDFromCtx(c, 0))
	assert.Equal(t, 7, GetUserIDFromCtx(c, 7))
	assert.False(t, IsAuthenticated(c))
	assert.False(t, IsAdmin(c))
	assert.Equal(t, 0, GetUserID(nil))

	m := GetUserMapForTemplate(c)
	assert.Equal(t, 0, m["ID"])
	assert.Equal(t, "", m["Login"])
	assert.Equal(t, false, m["IsInAdminGroup"])

	c.Set("user_id", "42")
	assert.Equal(t, 42, GetUserID(c))
	assert.Equal(t, uint(42), GetUserIDFromCtxUint(c, 1))
	c.Set("user_id", 99)
	assert.Equal(t, 99, GetUserID(c))
	c.Set("user_id", "not-a-number")
	assert.Equal(t, 3, GetUserIDFromCtx(c, 3))
}
