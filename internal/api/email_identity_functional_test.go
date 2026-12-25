package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional tests for the email-identity JSON API (system addresses,
// salutations, signatures): status codes, response shapes, validation and
// DB state after each request. Rows created through the handlers are
// deleted again by cleanupByName / explicit cleanups.

func emailIdentityRouter(t *testing.T, actorID int) *gin.Engine {
	t.Helper()
	return adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/api/v1/system-addresses", HandleListSystemAddressesAPI)
		r.POST("/api/v1/system-addresses", HandleCreateSystemAddressAPI)
		r.PUT("/api/v1/system-addresses/:id", HandleUpdateSystemAddressAPI)
		r.GET("/api/v1/salutations", HandleListSalutationsAPI)
		r.POST("/api/v1/salutations", HandleCreateSalutationAPI)
		r.PUT("/api/v1/salutations/:id", HandleUpdateSalutationAPI)
		r.GET("/api/v1/signatures", HandleListSignaturesAPI)
		r.POST("/api/v1/signatures", HandleCreateSignatureAPI)
		r.PUT("/api/v1/signatures/:id", HandleUpdateSignatureAPI)
	})
}

func TestEmailIdentitySystemAddressCRUD(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "emailidactor")
	r := emailIdentityRouter(t, actorID)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	email := fmt.Sprintf("cov-%s@example.test", suffix)

	w := adminFuncCall(t, r, "POST", "/api/v1/system-addresses",
		fmt.Sprintf(`{"email":%q,"display_name":"Cov %s","queue_id":1,"valid_id":99}`, email, suffix))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	created := adminFuncJSON(t, w)["data"].(map[string]any)
	id, _ := created["id"].(float64)
	require.NotZero(t, id)
	assert.Equal(t, email, created["email"])
	assert.Equal(t, "Cov "+suffix, created["display_name"])
	assert.Equal(t, float64(1), created["valid_id"], "valid_id must be sanitized to 1")
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM system_address WHERE id = ?`), int(id))
	})

	var dbEmail, dbName string
	var dbQueue, dbValid int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT value0, value1, queue_id, valid_id FROM system_address WHERE id = ?`), int(id)).
		Scan(&dbEmail, &dbName, &dbQueue, &dbValid))
	assert.Equal(t, email, dbEmail)
	assert.Equal(t, "Cov "+suffix, dbName)
	assert.Equal(t, 1, dbQueue)
	assert.Equal(t, 1, dbValid)

	// List round-trips the created row.
	w = adminFuncCall(t, r, "GET", "/api/v1/system-addresses", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	found := false
	for _, item := range adminFuncJSON(t, w)["data"].([]any) {
		if row, ok := item.(map[string]any); ok && row["email"] == email {
			found = true
			assert.Equal(t, int(id), int(row["id"].(float64)))
		}
	}
	assert.True(t, found, "created address must appear in list")

	// Update persists and is reflected in the response.
	w = adminFuncCall(t, r, "PUT", fmt.Sprintf("/api/v1/system-addresses/%d", int(id)),
		`{"email":"`+email+`","display_name":"Renamed","queue_id":1,"valid_id":2}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "Renamed", adminFuncJSON(t, w)["data"].(map[string]any)["display_name"])
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT value1, valid_id FROM system_address WHERE id = ?`), int(id)).Scan(&dbName, &dbValid))
	assert.Equal(t, "Renamed", dbName)
	assert.Equal(t, 2, dbValid)

	// Validation: each required field, bad id, malformed JSON.
	for _, body := range []string{
		`{"display_name":"X","queue_id":1}`,
		`{"email":"` + email + `","queue_id":1}`,
		`{"email":"` + email + `","display_name":"X","queue_id":0}`,
		`{"email":"   ","display_name":"X","queue_id":1}`,
		`{not json`,
	} {
		assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/api/v1/system-addresses", body).Code, body)
	}
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/api/v1/system-addresses/abc",
		`{"email":"`+email+`","display_name":"X","queue_id":1}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/api/v1/system-addresses/0",
		`{"email":"`+email+`","display_name":"X","queue_id":1}`).Code)

	// Regression: updating a non-existent address must be 404, not a
	// fabricated 200 success.
	w = adminFuncCall(t, r, "PUT", "/api/v1/system-addresses/999999999",
		`{"email":"ghost@example.test","display_name":"Ghost","queue_id":1}`)
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	var ghostCount int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM system_address WHERE value0 = 'ghost@example.test'`)).Scan(&ghostCount))
	assert.Equal(t, 0, ghostCount)
}

func TestEmailIdentitySalutationAndSignatureCRUD(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "emailidactor2")
	r := emailIdentityRouter(t, actorID)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())

	// Salutation create: content_type normalized, valid_id sanitized.
	w := adminFuncCall(t, r, "POST", "/api/v1/salutations",
		fmt.Sprintf(`{"name":"CovSal%s","text":"Dear Customer","content_type":"TEXT/HTML","valid_id":7}`, suffix))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	sal := adminFuncJSON(t, w)["data"].(map[string]any)
	salID := int(sal["id"].(float64))
	require.NotZero(t, salID)
	assert.Equal(t, "text/html", sal["content_type"])
	assert.Equal(t, float64(1), sal["valid_id"])
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM salutation WHERE id = ?`), salID)
	})

	var dbText string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT text FROM salutation WHERE id = ?`), salID).Scan(&dbText))
	assert.Equal(t, "Dear Customer", dbText)

	// Update persists.
	w = adminFuncCall(t, r, "PUT", fmt.Sprintf("/api/v1/salutations/%d", salID),
		`{"name":"CovSal%s","text":"Hello there","content_type":"bogus"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "text/plain", adminFuncJSON(t, w)["data"].(map[string]any)["content_type"],
		"unknown content_type must fall back to text/plain")
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT text FROM salutation WHERE id = ?`), salID).Scan(&dbText))
	assert.Equal(t, "Hello there", dbText)

	// Regression: updating a non-existent salutation is 404.
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "PUT", "/api/v1/salutations/999999999",
		`{"name":"Ghost","text":"Hi"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/api/v1/salutations/nope",
		`{"name":"Ghost","text":"Hi"}`).Code)

	// Validation on create.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/api/v1/salutations",
		`{"text":"Hi"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/api/v1/salutations",
		`{"name":"OnlyName"}`).Code)

	// Signature create + list + update-missing regression.
	w = adminFuncCall(t, r, "POST", "/api/v1/signatures",
		fmt.Sprintf(`{"name":"CovSig%s","text":"Kind regards"}`, suffix))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	sigID := int(adminFuncJSON(t, w)["data"].(map[string]any)["id"].(float64))
	require.NotZero(t, sigID)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM signature WHERE id = ?`), sigID)
	})
	w = adminFuncCall(t, r, "GET", "/api/v1/signatures", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	found := false
	for _, item := range adminFuncJSON(t, w)["data"].([]any) {
		if row, ok := item.(map[string]any); ok && row["name"] == "CovSig"+suffix {
			found = true
		}
	}
	assert.True(t, found, "created signature must appear in list")
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "PUT", "/api/v1/signatures/999999999",
		`{"name":"Ghost","text":"Hi"}`).Code)
}
