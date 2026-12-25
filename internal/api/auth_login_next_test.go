package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
)

// TestHandleAuthLoginHonorsNext: a ?next= carried through the login form
// (JSON `next` here) returns the user to the requested page after login;
// external targets fall back to the landing page.
func TestHandleAuthLoginHonorsNext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := getTestDB(t)
	sfx := fmt.Sprintf("%d", time.Now().UnixNano())
	password := "NextLogin-" + sfx
	hash, err := auth.NewPasswordHasher().HashPassword(password)
	require.NoError(t, err)

	customerLogin := "nextlogin_" + sfx
	_, err = database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO customer_user (login, email, customer_id, pw, first_name, last_name, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, ?, 'Next', 'Login', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`),
		customerLogin, customerLogin+"@example.test", customerLogin, hash)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM customer_user WHERE login = ?`), customerLogin)
	})

	login := func(next string) map[string]any {
		r := gin.New()
		r.POST("/login", HandleAuthLogin)
		payload := map[string]string{"login": customerLogin, "password": password}
		if next != "" {
			payload["next"] = next
		}
		body, err := json.Marshal(payload)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		return resp
	}

	assert.Equal(t, "/ui/calendar/", login("/ui/calendar/")["redirect"])
	assert.Equal(t, "/customer", login("https://evil.example/x")["redirect"])
	assert.Equal(t, "/customer", login("")["redirect"])
}
