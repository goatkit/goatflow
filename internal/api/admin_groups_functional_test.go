package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional tests for group JSON handlers and the per-user permission
// matrix: lookup shapes, 400/404 behaviour, and group_user state after
// a permission update.

func groupsRouter(t *testing.T, actorID int) *gin.Engine {
	t.Helper()
	return adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/admin/api/groups", handleGetGroups)
		r.GET("/admin/api/groups/:id", handleGetGroupAPI)
		r.GET("/admin/groups/:id", handleGetGroup)
		r.GET("/admin/api/users/:userId/permissions", handleGetUserPermissionMatrix)
		r.POST("/admin/api/users/:userId/permissions", handleUpdateUserPermissions)
	})
}

func TestHandleGetGroupsAndGroupAPI(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "grpactor")
	r := groupsRouter(t, actorID)
	groupID, name := createIsolatedGroup(t, "covgrp")

	w := adminFuncCall(t, r, "GET", "/admin/api/groups", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	groups, ok := adminFuncJSON(t, w)["groups"].([]any)
	require.True(t, ok, "groups must be an array")
	found := false
	for _, g := range groups {
		row := g.(map[string]any)
		if row["name"] == name {
			found = true
			assert.Equal(t, float64(groupID), row["id"])
			assert.Equal(t, float64(1), row["valid_id"])
		}
	}
	assert.True(t, found, "isolated group must be listed")

	w = adminFuncCall(t, r, "GET", fmt.Sprintf("/admin/api/groups/%d", groupID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, name, adminFuncJSON(t, w)["data"].(map[string]any)["name"])

	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/api/groups/999999999", "").Code)

	// handleGetGroup (legacy shape) returns role/members.
	w = adminFuncCall(t, r, "GET", fmt.Sprintf("/admin/groups/%d", groupID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	resp := adminFuncJSON(t, w)
	assert.Equal(t, name, resp["role"].(map[string]any)["Name"])
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/groups/abc", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/groups/999999999", "").Code)
	_ = db
}

func TestUserPermissionMatrixAndUpdate(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "permactor")
	targetID, _ := createIsolatedAgent(t, "perm-target")
	groupID, groupName := createIsolatedGroup(t, "permgrp")
	r := groupsRouter(t, actorID)

	// Matrix for a real user is 200 with user + groups; bad id is 400;
	// unknown user is a 500 from the service (no row) — pin only the
	// observable contract that no matrix is fabricated.
	w := adminFuncCall(t, r, "GET", fmt.Sprintf("/admin/api/users/%d/permissions", targetID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, adminFuncJSON(t, w)["success"])
	assert.Contains(t, adminFuncJSON(t, w)["data"].(map[string]any), "Groups")
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/api/users/xyz/permissions", "").Code)

	// Grant rw on the isolated group via a form-encoded update.
	postPerms := func(values url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost,
			fmt.Sprintf("/admin/api/users/%d/permissions", targetID), strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	w = postPerms(url.Values{fmt.Sprintf("perm_%d_rw", groupID): {"1"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, adminFuncJSON(t, w)["success"])

	var perms []string
	var permsCount int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM group_user WHERE user_id = ? AND group_id = ?`), targetID, groupID).
		Scan(&permsCount))
	assert.GreaterOrEqual(t, permsCount, 1)
	var hasRW bool
	rows, err := db.Query(database.ConvertPlaceholders(
		`SELECT permission_key FROM group_user WHERE user_id = ? AND group_id = ?`), targetID, groupID)
	require.NoError(t, err)
	for rows.Next() {
		var k string
		require.NoError(t, rows.Scan(&k))
		perms = append(perms, k)
		if k == "rw" {
			hasRW = true
		}
	}
	rows.Close()
	assert.True(t, hasRW, "rw grant must be stored, got %v", perms)

	// Re-submitting with only ro replaces that group's matrix: rw goes.
	w = postPerms(url.Values{fmt.Sprintf("perm_%d_ro", groupID): {"1"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	rows, err = db.Query(database.ConvertPlaceholders(
		`SELECT permission_key FROM group_user WHERE user_id = ? AND group_id = ?`), targetID, groupID)
	require.NoError(t, err)
	perms = nil
	for rows.Next() {
		var k string
		require.NoError(t, rows.Scan(&k))
		perms = append(perms, k)
	}
	rows.Close()
	assert.Equal(t, []string{"ro"}, perms, "matrix update must replace, not accumulate")
	_ = groupName
}
