package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

func sigRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/agent/api/signatures/queue/:queue_id", handleGetQueueSignature)
	return r
}

func sigGet(t *testing.T, r *gin.Engine, url string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url, nil))
	out := map[string]any{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
	return w.Code, out
}

func TestGetQueueSignature(t *testing.T) {
	db := getTestDB(t)
	r := sigRouter()

	name := fmt.Sprintf("sig_%d", time.Now().UnixNano())
	var sigID int64
	var err error
	sigID, err = database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO signature (name, text, content_type, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 'Regards, <CURRENT_UserFullname>', 'text/plain', 1, NOW(), 1, NOW(), 1) RETURNING id`), name)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM signature WHERE id = ?"), sigID)
	})

	// Queue whose assigned signature is inactive: success with null data,
	// not an error. (signature_id is NOT NULL, so use an inactive row.)
	inactiveName := fmt.Sprintf("sig_inactive_%d", time.Now().UnixNano())
	var inactiveID int64
	inactiveID, err = database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO signature (name, text, content_type, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 'inactive', 'text/plain', 2, NOW(), 1, NOW(), 1) RETURNING id`), inactiveName)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM signature WHERE id = ?"), inactiveID)
	})
	qNoSig, _ := createIsolatedQueue(t, "sig_nosig")
	_, err := db.Exec(database.ConvertPlaceholders("UPDATE queue SET signature_id = ? WHERE id = ?"), inactiveID, qNoSig)
	require.NoError(t, err)
	code, body := sigGet(t, r, fmt.Sprintf("/agent/api/signatures/queue/%d", qNoSig))
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, true, body["success"])
	assert.Nil(t, body["data"])

	// Queue with the signature assigned returns it.
	q, _ := createIsolatedQueue(t, "sig_with")
	_, err = db.Exec(database.ConvertPlaceholders("UPDATE queue SET signature_id = ? WHERE id = ?"), sigID, q)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("UPDATE queue SET signature_id = 1 WHERE id = ?"), q)
	})
	code, body = sigGet(t, r, fmt.Sprintf("/agent/api/signatures/queue/%d", q))
	require.Equal(t, http.StatusOK, code, body)
	data, _ := body["data"].(map[string]any)
	require.NotNil(t, data)
	assert.Equal(t, name, data["name"])
	assert.Equal(t, "text/plain", data["content_type"])
	// No ticket context: template variables are left untouched.
	assert.Equal(t, "Regards, <CURRENT_UserFullname>", data["text"])

	// Non-numeric queue id is a client error.
	code, body = sigGet(t, r, "/agent/api/signatures/queue/abc")
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, false, body["success"])
}
