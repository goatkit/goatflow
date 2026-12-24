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

// TestCustomerLoginWritesCustomerPreferences: HandleAuthLogin must persist
// the pre-login language for a customer in customer_preferences (keyed by
// login), not in the id-keyed user_preferences of an unrelated agent who
// happens to share the customer's numeric id.
func TestCustomerLoginWritesCustomerPreferences(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := getTestDB(t)
	sfx := fmt.Sprintf("%d", time.Now().UnixNano())
	password := "CustPref-" + sfx
	hash, err := auth.NewPasswordHasher().HashPassword(password)
	require.NoError(t, err)

	customerLogin := "custpref_" + sfx
	customerID, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO customer_user (login, email, customer_id, pw, first_name, last_name, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, ?, 'Cust', 'Pref', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`),
		customerLogin, customerLogin+"@example.test", customerLogin, hash)
	require.NoError(t, err)
	// An agent with the same numeric id: the bug wrote the customer's
	// language into this agent's preferences.
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO users (id, login, pw, first_name, last_name, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, ?, 'x', 'Agent', 'Overlap', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`),
		customerID, "agentpref_"+sfx)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM customer_preferences WHERE user_id = ?`), customerLogin)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM user_preferences WHERE user_id = ?`), customerID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM customer_user WHERE id = ?`), customerID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM users WHERE id = ?`), customerID)
	})

	r := gin.New()
	r.POST("/login", HandleAuthLogin)
	body, err := json.Marshal(map[string]string{"login": customerLogin, "password": password})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "goatflow_lang", Value: "de"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var lang string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT preferences_value FROM customer_preferences WHERE user_id = ? AND preferences_key = 'Language'`),
		customerLogin).Scan(&lang))
	assert.Equal(t, "de", lang)

	var n int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM user_preferences WHERE user_id = ? AND preferences_key = 'Language'`), customerID).Scan(&n))
	assert.Zero(t, n, "customer language must not land in the overlapping agent's preferences")
}
