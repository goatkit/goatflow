package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/secureconfig"
)

// Gap tests for the webhook admin API: header keep-semantics on update,
// secret length validation, and 404s for missing webhooks/deliveries.

func TestWebhookUpdateHeaderKeepSemantics(t *testing.T) {
	db := webhookTestDB(t)
	r := webhookAdminRouter()
	name := uniqueWebhookName(t)

	// Create with two headers; both values are long enough for hints.
	code, env := doWebhookRequest(t, r, http.MethodPost, "/api/v1/webhooks", map[string]interface{}{
		"name":    name,
		"url":     "https://example.com/hook",
		"events":  []string{"ticket.created"},
		"headers": map[string]string{"X-Team": "support-team-value", "X-Api-Key": "key-value-0123456789"},
	})
	require.Equal(t, http.StatusCreated, code, env.Error)
	created := decodeWebhook(t, env.Data)
	deleteWebhookOnCleanup(t, db, created.ID)

	// Update keeping X-Team (null value) must retain its stored value and
	// drop X-Api-Key (omitted headers are removed).
	code, env = doWebhookRequest(t, r, http.MethodPut, fmt.Sprintf("/api/v1/webhooks/%d", created.ID), map[string]interface{}{
		"headers": map[string]*string{"X-Team": nil},
	})
	require.Equal(t, http.StatusOK, code, env.Error)
	assert.Equal(t, map[string]string{"X-Team": "••••••••alue"}, headerHintsOf(t, env.Data),
		"kept header hint only; X-Api-Key removed")

	// The stored header set really kept X-Team's value and dropped X-Api-Key.
	key, err := secureconfig.GetKey()
	require.NoError(t, err)
	var enc []byte
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT headers_encrypted FROM gk_webhook WHERE id = ?`), created.ID).Scan(&enc))
	require.NotEmpty(t, enc)
	plain, err := secureconfig.Decrypt(enc, key)
	require.NoError(t, err)
	var values map[string]string
	require.NoError(t, json.Unmarshal(plain, &values))
	assert.Equal(t, map[string]string{"X-Team": "support-team-value"}, values)

	// Keeping a header with no stored value is a validation error and the
	// stored headers are left alone.
	code, env = doWebhookRequest(t, r, http.MethodPut, fmt.Sprintf("/api/v1/webhooks/%d", created.ID), map[string]interface{}{
		"headers": map[string]*string{"X-Never-Stored": nil},
	})
	require.Equal(t, http.StatusBadRequest, code, env.Error)
	assert.Contains(t, env.Error, "no stored value to keep")

	// Omitted headers object: stored headers untouched.
	code, env = doWebhookRequest(t, r, http.MethodPut, fmt.Sprintf("/api/v1/webhooks/%d", created.ID), map[string]interface{}{
		"is_active": true,
	})
	require.Equal(t, http.StatusOK, code, env.Error)
	assert.Equal(t, map[string]string{"X-Team": "••••••••alue"}, headerHintsOf(t, env.Data))
}

func TestWebhookUpdateRejectsShortSecret(t *testing.T) {
	db := webhookTestDB(t)
	r := webhookAdminRouter()
	name := uniqueWebhookName(t)
	code, env := doWebhookRequest(t, r, http.MethodPost, "/api/v1/webhooks", map[string]interface{}{
		"name": name, "url": "https://example.com/hook", "events": []string{"ticket.created"},
	})
	require.Equal(t, http.StatusCreated, code, env.Error)
	created := decodeWebhook(t, env.Data)
	deleteWebhookOnCleanup(t, db, created.ID)

	code, env = doWebhookRequest(t, r, http.MethodPut, fmt.Sprintf("/api/v1/webhooks/%d", created.ID), map[string]interface{}{
		"secret": "short",
	})
	require.Equal(t, http.StatusBadRequest, code, env.Error)
	assert.Contains(t, env.Error, "secret must be between")

	// The webhook is unchanged: still no secret.
	code, env = doWebhookRequest(t, r, http.MethodGet, fmt.Sprintf("/api/v1/webhooks/%d", created.ID), nil)
	require.Equal(t, http.StatusOK, code, env.Error)
	assert.False(t, decodeWebhook(t, env.Data).HasSecret)
}

func TestWebhookNotFoundResponses(t *testing.T) {
	db := webhookTestDB(t)
	_ = db
	r := webhookAdminRouter()
	const missing = int64(999999999)

	code, env := doWebhookRequest(t, r, http.MethodDelete, fmt.Sprintf("/api/v1/webhooks/%d", missing), nil)
	require.Equal(t, http.StatusNotFound, code, env.Error)
	assert.False(t, env.Success)

	code, env = doWebhookRequest(t, r, http.MethodGet, fmt.Sprintf("/api/v1/webhook-deliveries/%d", missing), nil)
	require.Equal(t, http.StatusNotFound, code, env.Error)
	assert.False(t, env.Success)

	code, env = doWebhookRequest(t, r, http.MethodGet, fmt.Sprintf("/api/v1/webhooks/%d", missing), nil)
	require.Equal(t, http.StatusNotFound, code, env.Error)

	// Invalid id shapes are 400, not 500.
	code, _ = doWebhookRequest(t, r, http.MethodDelete, "/api/v1/webhooks/notanid", nil)
	require.Equal(t, http.StatusBadRequest, code)
	code, _ = doWebhookRequest(t, r, http.MethodDelete, "/api/v1/webhooks/0", nil)
	require.Equal(t, http.StatusBadRequest, code)

	// Unauthenticated callers are refused before anything else.
	rNoAuth := gin.New()
	rNoAuth.PUT("/api/v1/webhooks/:id", handleWebhookUpdate)
	code, env = doWebhookRequest(t, rNoAuth, http.MethodPut, "/api/v1/webhooks/1", map[string]interface{}{"is_active": true})
	require.Equal(t, http.StatusUnauthorized, code, env.Error)
}
