package api

import (
	"bytes"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional tests for canned-response share, copy, export and import:
// scope authz (global requires admin), copy ownership, and CSV round-trip
// through the production YAML routes.

func TestCannedResponseShareCopyExportImport(t *testing.T) {
	db := getTestDB(t)
	sfx := strconv.FormatInt(time.Now().UnixNano(), 36)
	me := insertCannedTestAgent(t, db, "cr-share-"+sfx)
	other := insertCannedTestAgent(t, db, "cr-share-other-"+sfx)
	r := cannedRoutesEngine(t)
	meTok := cannedToken(t, uint(me), "Agent", false)
	grantAdminGroupMembership(t, 1)
	adminTok := cannedToken(t, 1, "Admin", true)

	mineName := "CR share " + sfx
	mineID := insertCannedResponse(t, db, mineName, "General", "personal", me, 3)
	foreignID := insertCannedResponse(t, db, "CR foreign "+sfx, "General", "personal", other, 0)

	// Non-admin agent cannot share globally; invalid scope is 400.
	status, _ := cannedRequest(t, r, http.MethodPost, fmt.Sprintf("/api/canned-responses/%d/share", mineID), meTok,
		map[string]any{"scope": "global"})
	assert.Equal(t, http.StatusForbidden, status)
	status, _ = cannedRequest(t, r, http.MethodPost, fmt.Sprintf("/api/canned-responses/%d/share", mineID), meTok,
		map[string]any{"scope": "everywhere"})
	assert.Equal(t, http.StatusBadRequest, status)

	// Sharing as personal/team persists the new scope.
	status, body := cannedRequest(t, r, http.MethodPost, fmt.Sprintf("/api/canned-responses/%d/share", mineID), meTok,
		map[string]any{"scope": "team", "team_id": 7})
	require.Equal(t, http.StatusOK, status, "%v", body)
	var scope string
	var teamID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT scope, team_id FROM canned_response WHERE id = ?`), mineID).Scan(&scope, &teamID))
	assert.Equal(t, "team", scope)
	assert.Equal(t, 7, teamID)

	// Another agent cannot share my response.
	status, _ = cannedRequest(t, r, http.MethodPost, fmt.Sprintf("/api/canned-responses/%d/share", mineID),
		cannedToken(t, uint(other), "Agent", false), map[string]any{"scope": "personal"})
	assert.Equal(t, http.StatusForbidden, status)

	// Admin may share globally.
	status, adminBody := cannedRequest(t, r, http.MethodPost, fmt.Sprintf("/api/canned-responses/%d/share", mineID), adminTok,
		map[string]any{"scope": "global"})
	require.Equal(t, http.StatusOK, status, "%v", adminBody)
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT scope FROM canned_response WHERE id = ?`), mineID).Scan(&scope))
	assert.Equal(t, "global", scope)
	// Restore to personal via admin: a global response is admin-modify-only.
	status, _ = cannedRequest(t, r, http.MethodPost, fmt.Sprintf("/api/canned-responses/%d/share", mineID), adminTok,
		map[string]any{"scope": "personal"})
	require.Equal(t, http.StatusOK, status)

	// Copy creates a personal duplicate owned by the caller.
	status, body = cannedRequest(t, r, http.MethodPost, fmt.Sprintf("/api/canned-responses/%d/copy", mineID), meTok, map[string]any{})
	require.Equal(t, http.StatusCreated, status, "%v", body)
	copyID := int(body["response"].(map[string]any)["id"].(float64))
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM canned_response WHERE id = ?`), copyID)
	})
	var owner int
	var copyName, copyScope string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT owner_id, name, scope FROM canned_response WHERE id = ?`), copyID).Scan(&owner, &copyName, &copyScope))
	assert.Equal(t, me, owner)
	assert.Equal(t, mineName+" (Copy)", copyName)
	assert.Equal(t, "personal", copyScope)

	// JSON export includes my responses with a count.
	status, body = cannedRequest(t, r, http.MethodGet, "/api/canned-responses/export", meTok, nil)
	require.Equal(t, http.StatusOK, status, "%v", body)
	assert.GreaterOrEqual(t, int(body["count"].(float64)), 2)

	// CSV export has the expected header and the imported row.
	req := httptest.NewRequest(http.MethodGet, "/api/canned-responses/export?format=csv", nil)
	req.Header.Set("Authorization", "Bearer "+meTok)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "text/csv")
	assert.Contains(t, w.Body.String(), "Name,Category,Content,Tags,Scope")
	assert.Contains(t, w.Body.String(), mineName)

	// Import: one new row is created, a duplicate name is skipped, and a
	// malformed row (too few columns) is skipped.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "import.csv")
	require.NoError(t, err)
	fmt.Fprintf(fw, "Name,Category,Content,Tags\nCR imported %s,General,Imported body,alpha\n%s,General,Dup,beta\n,General,No name,gamma\n", sfx, mineName)
	require.NoError(t, mw.Close())
	req = httptest.NewRequest(http.MethodPost, "/api/canned-responses/import", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+meTok)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"imported_count":1`)
	assert.Contains(t, w.Body.String(), `"skipped_count":2`)
	var cnt int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM canned_response WHERE name = ? AND owner_id = ?`), "CR imported "+sfx, me).Scan(&cnt))
	assert.Equal(t, 1, cnt)
	_ = foreignID
}
