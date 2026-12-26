package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
)

// Helpers prefixed cw1 to avoid clashing with other test files.

func cw1JSON(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), "body: %s", w.Body.String())
	return out
}

func cw1Form(t *testing.T, r *gin.Engine, method, path string, vals url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(vals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func cw1FormID(t *testing.T, r *gin.Engine, method, path string, vals url.Values) *httptest.ResponseRecorder {
	return cw1Form(t, r, method, path, vals)
}

// cw1LookupID returns the first valid id from a lookup table, failing hard.
func cw1LookupID(t *testing.T, table string, where string, args ...any) int {
	t.Helper()
	db := isolatedDB(t)
	var id int
	q := "SELECT id FROM " + table + " WHERE valid_id = 1"
	if where != "" {
		q += " AND " + where
	}
	q += " ORDER BY id LIMIT 1"
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(q), args...).Scan(&id))
	return id
}

func cw1Ticket(t *testing.T, stateID int) int {
	t.Helper()
	id, _ := coverTicketRow(t, isolatedDB(t), 1, stateID, "")
	return id
}

func cw1StateIDByPattern(t *testing.T, pattern string) int {
	t.Helper()
	db := isolatedDB(t)
	var id int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM ticket_state WHERE valid_id = 1 AND LOWER(name) LIKE LOWER(?) ORDER BY id LIMIT 1`), pattern).Scan(&id))
	return id
}

func cw1Count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(query), args...).Scan(&n))
	return n
}

// ---------- Preferences ----------

func TestCoverageWave1PreferencesUnauthenticated(t *testing.T) {
	r := adminFuncRouter(t, 0, func(r *gin.Engine) {
		r.GET("/p/language", HandleGetLanguage)
		r.POST("/p/language", HandleSetLanguage)
		r.GET("/p/timezone", HandleGetTimezone)
		r.POST("/p/timezone", HandleSetTimezone)
		r.GET("/p/reminders", HandleGetRemindersEnabled)
		r.POST("/p/reminders", HandleSetRemindersEnabled)
		r.GET("/p/notif", HandleGetNotificationPreferences)
		r.POST("/p/notif", HandleSetNotificationPreferences)
		r.GET("/p/session", HandleGetSessionTimeout)
		r.POST("/p/session", HandleSetSessionTimeout)
		r.GET("/p/profile", HandleGetProfile)
		r.PUT("/p/profile", HandleUpdateProfile)
		r.GET("/p/theme", HandleGetTheme)
		r.POST("/p/theme", HandleSetTheme)
		r.POST("/p/password", HandleAgentChangePassword)
	})
	for _, tc := range []struct {
		method, path, body string
	}{
		{"GET", "/p/language", ""}, {"POST", "/p/language", `{"value":"en"}`},
		{"GET", "/p/timezone", ""}, {"POST", "/p/timezone", `{"value":"UTC"}`},
		{"GET", "/p/reminders", ""}, {"POST", "/p/reminders", `{"enabled":true}`},
		{"GET", "/p/notif", ""}, {"POST", "/p/notif", `{"email":true,"push":false}`},
		{"GET", "/p/session", ""}, {"POST", "/p/session", `{"value":30}`},
		{"GET", "/p/profile", ""}, {"PUT", "/p/profile", `{"first_name":"A","last_name":"B"}`},
		{"GET", "/p/theme", ""}, {"POST", "/p/theme", `{"theme":"synthwave"}`},
		{"POST", "/p/password", `{"current_password":"x","new_password":"y","confirm_password":"y"}`},
	} {
		assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, r, tc.method, tc.path, tc.body).Code, tc.method+" "+tc.path)
	}
	// Password form redirects unauthenticated users to login.
	r2 := adminFuncRouter(t, 0, func(r *gin.Engine) { r.GET("/pw", HandleAgentPasswordForm) })
	w := adminFuncCall(t, r2, "GET", "/pw", "")
	assert.Equal(t, http.StatusFound, w.Code)
	assert.Contains(t, w.Header().Get("Location"), "/login")
}

func TestCoverageWave1PreferencesLanguageAndTimezone(t *testing.T) {
	id, _ := createIsolatedAgent(t, "cw1pref")
	r := adminFuncRouter(t, id, func(r *gin.Engine) {
		r.GET("/p/language", HandleGetLanguage)
		r.POST("/p/language", HandleSetLanguage)
		r.GET("/p/timezone", HandleGetTimezone)
		r.POST("/p/timezone", HandleSetTimezone)
		r.GET("/p/languages", HandleGetAvailableLanguages)
	})
	assert.Equal(t, http.StatusOK, adminFuncCall(t, r, "GET", "/p/languages", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/language", `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/language", `{"value":"nope_lang"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/timezone", `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/timezone", `{"value":"Not/AZone"}`).Code)

	w := adminFuncCall(t, r, "POST", "/p/language", `{"value":"de"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = adminFuncCall(t, r, "GET", "/p/language", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "de", cw1JSON(t, w)["value"])
	assert.NotEmpty(t, cw1JSON(t, w)["available"])

	w = adminFuncCall(t, r, "POST", "/p/timezone", `{"value":" Europe/London "}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "Europe/London", cw1JSON(t, w)["value"])
	w = adminFuncCall(t, r, "GET", "/p/timezone", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "Europe/London", cw1JSON(t, w)["value"])
	assert.NotEmpty(t, cw1JSON(t, w)["default"])

	// Clearing timezone persists empty.
	w = adminFuncCall(t, r, "POST", "/p/timezone", `{"value":""}`)
	require.Equal(t, http.StatusOK, w.Code)
	w = adminFuncCall(t, r, "GET", "/p/timezone", "")
	assert.Equal(t, "", cw1JSON(t, w)["value"])

	// Demo mode: language is session-only and does not report a DB save.
	rDemo := gin.New()
	rDemo.Use(func(c *gin.Context) { c.Set("user_id", uint(id)); c.Set("is_demo", true); c.Next() })
	rDemo.POST("/p/language", HandleSetLanguage)
	w = adminFuncCall(t, rDemo, "POST", "/p/language", `{"value":"fr"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, cw1JSON(t, w)["message"], "session")
}

func TestCoverageWave1PreferencesRemindersNotificationsSession(t *testing.T) {
	id, _ := createIsolatedAgent(t, "cw1rem")
	r := adminFuncRouter(t, id, func(r *gin.Engine) {
		r.GET("/p/reminders", HandleGetRemindersEnabled)
		r.POST("/p/reminders", HandleSetRemindersEnabled)
		r.GET("/p/notif", HandleGetNotificationPreferences)
		r.POST("/p/notif", HandleSetNotificationPreferences)
		r.GET("/p/session", HandleGetSessionTimeout)
		r.POST("/p/session", HandleSetSessionTimeout)
	})
	// Defaults: reminders off-ish, notifications default ON.
	w := adminFuncCall(t, r, "GET", "/p/notif", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, true, cw1JSON(t, w)["email"])
	assert.Equal(t, true, cw1JSON(t, w)["push"])

	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/reminders", `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/notif", `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/session", `{bad`).Code)

	w = adminFuncCall(t, r, "POST", "/p/reminders", `{"enabled":true}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = adminFuncCall(t, r, "GET", "/p/reminders", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, true, cw1JSON(t, w)["enabled"])
	w = adminFuncCall(t, r, "POST", "/p/reminders", `{"enabled":false}`)
	require.Equal(t, http.StatusOK, w.Code)
	w = adminFuncCall(t, r, "GET", "/p/reminders", "")
	assert.Equal(t, false, cw1JSON(t, w)["enabled"])

	w = adminFuncCall(t, r, "POST", "/p/notif", `{"email":false,"push":true}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = adminFuncCall(t, r, "GET", "/p/notif", "")
	assert.Equal(t, false, cw1JSON(t, w)["email"])
	assert.Equal(t, true, cw1JSON(t, w)["push"])

	w = adminFuncCall(t, r, "POST", "/p/session", `{"value":7200}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = adminFuncCall(t, r, "GET", "/p/session", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, float64(7200), cw1JSON(t, w)["value"])
}

func TestCoverageWave1PreferencesProfileAndTheme(t *testing.T) {
	id, _ := createIsolatedAgent(t, "cw1prof")
	r := adminFuncRouter(t, id, func(r *gin.Engine) {
		r.GET("/p/profile", HandleGetProfile)
		r.PUT("/p/profile", HandleUpdateProfile)
		r.GET("/p/themes", HandleGetAvailableThemes)
		r.POST("/p/prelogin-theme", HandleSetPreLoginTheme)
		r.GET("/p/theme", HandleGetTheme)
		r.POST("/p/theme", HandleSetTheme)
	})
	w := adminFuncCall(t, r, "GET", "/p/profile", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	prof := cw1JSON(t, w)["profile"].(map[string]any)
	assert.Equal(t, "Isolated", prof["first_name"])
	assert.Equal(t, "Agent", prof["last_name"])

	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/p/profile", `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/p/profile", `{"first_name":"","last_name":"B"}`).Code)
	w = adminFuncCall(t, r, "PUT", "/p/profile", `{"first_name":"Wave","last_name":"One","title":"Dr"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var fn, ln, title string
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(
		`SELECT first_name, last_name, title FROM users WHERE id = ?`), id).Scan(&fn, &ln, &title))
	assert.Equal(t, "Wave", fn)
	assert.Equal(t, "One", ln)
	assert.Equal(t, "Dr", title)

	// Theme discovery returns a non-empty list; pick a real theme id.
	w = adminFuncCall(t, r, "GET", "/p/themes", "")
	require.Equal(t, http.StatusOK, w.Code)
	avail := cw1JSON(t, w)["available"].([]any)
	require.NotEmpty(t, avail)
	themeID := avail[0].(map[string]any)["id"].(string)

	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/prelogin-theme", `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/prelogin-theme", `{"theme":"definitely-not-a-theme"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/prelogin-theme", `{"mode":"sepia"}`).Code)
	assert.Equal(t, http.StatusOK, adminFuncCall(t, r, "POST", "/p/prelogin-theme", `{"theme":"`+themeID+`","mode":"dark"}`).Code)

	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/theme", `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/theme", `{"theme":"definitely-not-a-theme"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/theme", `{"mode":"sepia"}`).Code)
	w = adminFuncCall(t, r, "POST", "/p/theme", `{"theme":"`+themeID+`","mode":"dark"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = adminFuncCall(t, r, "GET", "/p/theme", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, themeID, cw1JSON(t, w)["theme"])
	assert.Equal(t, "dark", cw1JSON(t, w)["mode"])
}

func TestCoverageWave1PreferencesChangePassword(t *testing.T) {
	id, _ := createIsolatedAgent(t, "cw1pw")
	db := isolatedDB(t)
	hash, err := auth.NewPasswordHasher().HashPassword("CurrentPass123!")
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`UPDATE users SET pw = ? WHERE id = ?`), hash, id)
	require.NoError(t, err)
	r := adminFuncRouter(t, id, func(r *gin.Engine) { r.POST("/p/password", HandleAgentChangePassword) })
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/password", `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/password", `{"current_password":"x","new_password":"","confirm_password":""}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/password", `{"current_password":"CurrentPass123!","new_password":"NewPass456!","confirm_password":"Different!"}`).Code)
	assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, r, "POST", "/p/password", `{"current_password":"wrong","new_password":"NewPass456!","confirm_password":"NewPass456!"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/p/password", `{"current_password":"CurrentPass123!","new_password":"CurrentPass123!","confirm_password":"CurrentPass123!"}`).Code)
	w := adminFuncCall(t, r, "POST", "/p/password", `{"current_password":"CurrentPass123!","new_password":"NewPass456!","confirm_password":"NewPass456!"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var stored string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT pw FROM users WHERE id = ?`), id).Scan(&stored))
	assert.NotEqual(t, hash, stored)
	assert.True(t, auth.NewPasswordHasher().VerifyPassword("NewPass456!", stored))
}

// ---------- Admin users ----------

func TestCoverageWave1AdminUsersCRUD(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw1uactor")
	grantAdminGroupMembership(t, actorID)
	db := isolatedDB(t)
	_, groupName := createIsolatedGroup(t, "cw1ugrp")
	login := fmt.Sprintf("cw1user_%d@example.test", time.Now().UnixNano())
	t.Cleanup(func() { cleanupAgentByLogin(t, login) })

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/admin/users", HandleAdminUserCreate)
		r.GET("/admin/users/:id", HandleAdminUserGet)
		r.GET("/admin/users/:id/groups", HandleAdminUserGroups)
		r.GET("/admin/password-policy", HandlePasswordPolicy)
	})
	assert.Equal(t, http.StatusOK, adminFuncCall(t, r, "GET", "/admin/password-policy", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/users", `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/users", `{"login":"x@example.test"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/users", `{"login":"`+login+`","first_name":"A","last_name":"B","valid_id":9}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/users", `{"login":"`+login+`","first_name":"A","last_name":"B","groups":["no-such-group-cw1"]}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/users", `{"login":"`+login+`","first_name":"A","last_name":"B","password":"StrongPass1!","confirm_password":"Other!"}`).Code)

	w := adminFuncCall(t, r, "POST", "/admin/users", `{"login":"`+login+`","first_name":"Wave","last_name":"One","valid_id":1,"groups":["`+groupName+`"]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	newID := int(cw1JSON(t, w)["user_id"].(float64))
	assert.Equal(t, 1, cw1Count(t, `SELECT COUNT(*) FROM users WHERE id = ? AND login = ?`, newID, login))
	assert.Equal(t, 1, cw1Count(t, `SELECT COUNT(*) FROM group_user WHERE user_id = ?`, newID))

	// Duplicate login is a conflict.
	assert.Equal(t, http.StatusConflict, adminFuncCall(t, r, "POST", "/admin/users", `{"login":"`+login+`","first_name":"Dup","last_name":"Licated"}`).Code)

	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/users/abc", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/users/99999999", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/users/abc/groups", "").Code)
	w = adminFuncCall(t, r, "GET", "/admin/users/"+strconv.Itoa(newID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	data := cw1JSON(t, w)["data"].(map[string]any)
	assert.Equal(t, login, data["login"])
	assert.Equal(t, "valid", data["valid_id_xlat"])
	w = adminFuncCall(t, r, "GET", "/admin/users/"+strconv.Itoa(newID)+"/groups", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), groupName)
	_ = db
}

func TestCoverageWave1AdminUsersUpdateStatusDelete(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw1u2actor")
	grantAdminGroupMembership(t, actorID)
	subjectID, _ := createIsolatedAgent(t, "cw1usubj")
	_, groupName := createIsolatedGroup(t, "cw1u2grp")
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.PUT("/admin/users/:id", HandleAdminUserUpdate)
		r.PUT("/admin/users/:id/status", HandleAdminUsersStatus)
		r.DELETE("/admin/users/:id", HandleAdminUserDelete)
		r.GET("/admin/users/:id", HandleAdminUserGet)
	})
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/admin/users/abc", `{"first_name":"X"}`).Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "PUT", "/admin/users/99999999", `{"first_name":"X"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/admin/users/"+strconv.Itoa(subjectID), `{"valid_id":7}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/admin/users/"+strconv.Itoa(subjectID), `{}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/admin/users/"+strconv.Itoa(subjectID), `{"groups":["no-such-group-cw1"]}`).Code)

	w := adminFuncCall(t, r, "PUT", "/admin/users/"+strconv.Itoa(subjectID), `{"first_name":"Renamed","groups":["`+groupName+`"]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var fn string
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(`SELECT first_name FROM users WHERE id = ?`), subjectID).Scan(&fn))
	assert.Equal(t, "Renamed", fn)
	assert.Equal(t, 1, cw1Count(t, `SELECT COUNT(*) FROM group_user WHERE user_id = ?`, subjectID))

	// Actor cannot disable themselves.
	assert.Equal(t, http.StatusForbidden, adminFuncCall(t, r, "PUT", "/admin/users/"+strconv.Itoa(actorID), `{"valid_id":2}`).Code)
	// Status toggle flips the subject, then flips back.
	w = adminFuncCall(t, r, "PUT", "/admin/users/"+strconv.Itoa(subjectID)+"/status", `{}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, float64(2), cw1JSON(t, w)["valid_id"])
	w = adminFuncCall(t, r, "PUT", "/admin/users/"+strconv.Itoa(subjectID)+"/status", `{}`)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, float64(1), cw1JSON(t, w)["valid_id"])
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/admin/users/"+strconv.Itoa(subjectID)+"/status", `{"valid_id":42}`).Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "PUT", "/admin/users/99999999/status", `{}`).Code)

	// Delete: bad id, then happy, then gone.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "DELETE", "/admin/users/abc", "").Code)
	// Delete subject via a second isolated user so subject cleanup stays intact.
	thirdID, _ := createIsolatedAgent(t, "cw1udel")
	w = adminFuncCall(t, r, "DELETE", "/admin/users/"+strconv.Itoa(thirdID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 1, cw1Count(t, `SELECT COUNT(*) FROM users WHERE id = ? AND valid_id = 2`, thirdID))
	w = adminFuncCall(t, r, "GET", "/admin/users/"+strconv.Itoa(thirdID), "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "invalid", cw1JSON(t, w)["data"].(map[string]any)["valid_id_xlat"])
}

// ---------- Roles ----------

func TestCoverageWave1RolesCRUD(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw1ract")
	grantAdminGroupMembership(t, actorID)
	name := fmt.Sprintf("cw1-role-%d", time.Now().UnixNano())
	db := isolatedDB(t)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM group_role WHERE role_id IN (SELECT id FROM roles WHERE name = ?)`), name)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM role_user WHERE role_id IN (SELECT id FROM roles WHERE name = ?)`), name)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM roles WHERE name = ?`), name)
	})
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/admin/roles", handleAdminRoleCreate)
		r.GET("/admin/roles/:id", handleAdminRoleGet)
		r.PUT("/admin/roles/:id", handleAdminRoleUpdate)
		r.DELETE("/admin/roles/:id", handleAdminRoleDelete)
		r.GET("/admin/roles/:id/users", handleAdminRoleUsers)
		r.GET("/admin/roles/:id/users/search", handleAdminRoleUsersSearch)
		r.POST("/admin/roles/:id/users", handleAdminRoleUserAdd)
		r.DELETE("/admin/roles/:id/users/:userId", handleAdminRoleUserRemove)
		r.PUT("/admin/roles/:id/permissions", handleAdminRolePermissionsUpdate)
	})
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/roles", `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/roles", `{"name":""}`).Code)
	w := adminFuncCall(t, r, "POST", "/admin/roles", `{"name":"`+name+`","description":"Wave role","valid_id":1}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	roleID := int(cw1JSON(t, w)["data"].(map[string]any)["id"].(float64))
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/roles", `{"name":"`+name+`"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/roles/abc", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/roles/99999999", "").Code)
	w = adminFuncCall(t, r, "GET", "/admin/roles/"+strconv.Itoa(roleID), "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, name, cw1JSON(t, w)["role"].(map[string]any)["Name"])

	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/admin/roles/abc", `{"name":"X"}`).Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "PUT", "/admin/roles/99999999", `{"name":"X"}`).Code)
	w = adminFuncCall(t, r, "PUT", "/admin/roles/"+strconv.Itoa(roleID), `{"name":"`+name+`","description":"Updated"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Users: search (no query), add, list, duplicate add, remove.
	w = adminFuncCall(t, r, "GET", "/admin/roles/"+strconv.Itoa(roleID)+"/users/search", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	memberID, _ := createIsolatedAgent(t, "cw1rmem")
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/roles/"+strconv.Itoa(roleID)+"/users", `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/roles/"+strconv.Itoa(roleID)+"/users", `{}`).Code)
	w = adminFuncCall(t, r, "POST", "/admin/roles/"+strconv.Itoa(roleID)+"/users", `{"user_id":`+strconv.Itoa(memberID)+`}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 1, cw1Count(t, `SELECT COUNT(*) FROM role_user WHERE role_id = ? AND user_id = ?`, roleID, memberID))
	assert.Equal(t, http.StatusOK, adminFuncCall(t, r, "POST", "/admin/roles/"+strconv.Itoa(roleID)+"/users", `{"user_id":`+strconv.Itoa(memberID)+`}`).Code)
	assert.Equal(t, 1, cw1Count(t, `SELECT COUNT(*) FROM role_user WHERE role_id = ? AND user_id = ?`, roleID, memberID))
	w = adminFuncCall(t, r, "GET", "/admin/roles/"+strconv.Itoa(roleID)+"/users?format=json", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), strconv.Itoa(memberID))
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "DELETE", "/admin/roles/abc/users/"+strconv.Itoa(memberID), "").Code)
	w = adminFuncCall(t, r, "DELETE", "/admin/roles/"+strconv.Itoa(roleID)+"/users/"+strconv.Itoa(memberID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0, cw1Count(t, `SELECT COUNT(*) FROM role_user WHERE role_id = ? AND user_id = ?`, roleID, memberID))
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", "/admin/roles/"+strconv.Itoa(roleID)+"/users/"+strconv.Itoa(memberID), "").Code)

	// Permissions update via form: assign a real group, then clear.
	_, groupName := createIsolatedGroup(t, "cw1rgrp")
	// Resolve group id by name.
	var groupID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM groups WHERE name = ?`), groupName).Scan(&groupID))
	w = cw1Form(t, r, "PUT", "/admin/roles/"+strconv.Itoa(roleID)+"/permissions", url.Values{
		"perm_"+strconv.Itoa(groupID)+"_ro": {"1"}, "perm_"+strconv.Itoa(groupID)+"_rw": {"1"},
	})
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	assert.Equal(t, 2, cw1Count(t, `SELECT COUNT(*) FROM group_role WHERE role_id = ? AND group_id = ?`, roleID, groupID))
	w = cw1Form(t, r, "PUT", "/admin/roles/"+strconv.Itoa(roleID)+"/permissions", url.Values{})
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, 0, cw1Count(t, `SELECT COUNT(*) FROM group_role WHERE role_id = ?`, roleID))

	// Delete role, then 404s.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "DELETE", "/admin/roles/abc", "").Code)
	w = adminFuncCall(t, r, "DELETE", "/admin/roles/"+strconv.Itoa(roleID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 1, cw1Count(t, `SELECT COUNT(*) FROM roles WHERE id = ? AND valid_id = 2`, roleID))
	w = adminFuncCall(t, r, "GET", "/admin/roles/"+strconv.Itoa(roleID), "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, false, cw1JSON(t, w)["role"].(map[string]any)["IsActive"])
}

// ---------- Setup assistant ----------

func TestCoverageWave1SetupCoreTasks(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw1sact")
	grantAdminGroupMembership(t, actorID)
	db := isolatedDB(t)
	groupName := fmt.Sprintf("cw1-setup-grp-%d", time.Now().UnixNano())
	queueName := fmt.Sprintf("cw1-setup-q-%d", time.Now().UnixNano())
	agentLogin := fmt.Sprintf("cw1-setup-agent-%d@example.test", time.Now().UnixNano())
	// cleanup*ByName register t.Cleanups (LIFO): group first => queue/agent deleted first.
	cleanupGroupByNameAtEnd(t, groupName)
	cleanupQueueByNameAtEnd(t, queueName)
	cleanupAgentByLogin(t, agentLogin)
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/admin/setup/tasks/setup-assistant/:task_id", handleAdminSetupTask)
		r.GET("/admin/setup/tasks/setup-assistant/:task_id", handleAdminSetupTask)
		r.GET("/admin/setup/customers/search/:query", handleAdminSetupCustomerSearch)
		r.GET("/admin/setup/customers/search", handleAdminSetupCustomerSearch)
		r.GET("/admin/setup/customers/:customer_id", handleAdminSetupCustomerConfig)
		r.POST("/admin/setup/wizard", handleAdminSetupWizardSubmit)
	})
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/setup/wizard", `{bad`).Code)
	assert.Equal(t, http.StatusNotFound, cw1Form(t, r, "POST", "/admin/setup/tasks/setup-assistant/no-such-task", url.Values{}).Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/setup/tasks/setup-assistant/no-such-task", "").Code)

	// Create group happy + duplicate (second create fails in service).
	w := cw1Form(t, r, "POST", "/admin/setup/tasks/setup-assistant/create_group", url.Values{"name": {groupName}, "comments": {"wave"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw1JSON(t, w)["success"])
	assert.Equal(t, 1, cw1Count(t, `SELECT COUNT(*) FROM groups WHERE name = ?`, groupName))
	w = cw1Form(t, r, "POST", "/admin/setup/tasks/setup-assistant/create_group", url.Values{"name": {groupName}})
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, false, cw1JSON(t, w)["success"])
	// Empty name fails.
	w = cw1Form(t, r, "POST", "/admin/setup/tasks/setup-assistant/create_group", url.Values{"name": {""}})
	assert.Equal(t, false, cw1JSON(t, w)["success"])

	var groupID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM groups WHERE name = ?`), groupName).Scan(&groupID))
	// Queue with bogus group fails; with real group succeeds.
	w = cw1Form(t, r, "POST", "/admin/setup/tasks/setup-assistant/create_queue", url.Values{"name": {queueName + "-bad"}, "group_id": {"99999999"}})
	assert.Equal(t, false, cw1JSON(t, w)["success"])
	w = cw1Form(t, r, "POST", "/admin/setup/tasks/setup-assistant/create_queue", url.Values{"name": {queueName}, "group_id": {strconv.Itoa(groupID)}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw1JSON(t, w)["success"])

	// Agent creation with the new group, then assign validations.
	w = cw1Form(t, r, "POST", "/admin/setup/tasks/setup-assistant/create_agent", url.Values{
		"login": {agentLogin}, "first_name": {"Setup"}, "last_name": {"Agent"}, "group_ids": {strconv.Itoa(groupID)},
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw1JSON(t, w)["success"])
	var agentID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM users WHERE login = ?`), agentLogin).Scan(&agentID))
	assert.Equal(t, http.StatusOK, cw1Form(t, r, "POST", "/admin/setup/tasks/setup-assistant/assign_agent_group", url.Values{}).Code)
	w = cw1Form(t, r, "POST", "/admin/setup/tasks/setup-assistant/assign_agent_group", url.Values{"agent_id": {strconv.Itoa(agentID)}})
	assert.Equal(t, "Select at least one team", cw1JSON(t, w)["error"])
	w = cw1Form(t, r, "POST", "/admin/setup/tasks/setup-assistant/assign_agent_group", url.Values{"agent_id": {strconv.Itoa(agentID)}, "group_ids": {strconv.Itoa(groupID)}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw1JSON(t, w)["success"])

	// assign_queue_group validations.
	w = cw1Form(t, r, "POST", "/admin/setup/tasks/setup-assistant/assign_queue_group", url.Values{"queue_id": {"0"}, "group_id": {"1"}})
	assert.Equal(t, "Select a queue", cw1JSON(t, w)["error"])
	w = cw1Form(t, r, "POST", "/admin/setup/tasks/setup-assistant/assign_queue_group", url.Values{"queue_id": {"1"}, "group_id": {"0"}})
	assert.Equal(t, "Select a team", cw1JSON(t, w)["error"])

	// Customer search: missing query 400, valid query 200 with data array.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/setup/customers/search", "").Code)
	w = adminFuncCall(t, r, "GET", "/admin/setup/customers/search/zzznomatch", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw1JSON(t, w)["success"])

	// Customer config: missing param handled by route shape (id present) -> 404 for unknown.
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/setup/customers/zzz-no-such-customer", "").Code)

	// Detach actor-stamped rows so isolated-agent/group cleanup cannot trip FKs.
	_, _ = db.Exec(database.ConvertPlaceholders(`UPDATE `+"`groups`"+` SET change_by = 1, create_by = 1 WHERE name = ?`), groupName)
	_, _ = db.Exec(database.ConvertPlaceholders(`UPDATE queue SET change_by = 1, create_by = 1 WHERE name = ?`), queueName)

	// Plugin (non-core) task GET echoes plugin/task without calling the plugin.
	r2 := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/admin/setup/tasks/:plugin/:task_id", handleAdminSetupTask)
	})
	w = adminFuncCall(t, r2, "GET", "/admin/setup/tasks/someplugin/do-thing", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "someplugin", cw1JSON(t, w)["plugin"])
	assert.Equal(t, "do-thing", cw1JSON(t, w)["task"])
}

// ---------- Plugins (nil manager + gates) ----------

func TestCoverageWave1PluginNilManagerAndGates(t *testing.T) {
	prev := GetPluginManager()
	SetPluginManager(nil)
	t.Cleanup(func() { SetPluginManager(prev) })

	r := adminFuncRouter(t, 1, func(r *gin.Engine) {
		r.GET("/plugins", HandlePluginList)
		r.GET("/plugins/health", HandlePluginHealth)
		r.POST("/plugins/:name/enable", HandlePluginEnable)
		r.POST("/plugins/:name/disable", HandlePluginDisable)
		r.POST("/plugins/:name/reset-crashloop", HandlePluginResetCrashLoop)
		r.POST("/plugins/:name/call/:fn", HandlePluginCall)
		r.GET("/plugins/widgets", HandlePluginWidgetList)
		r.DELETE("/plugins/:name", HandlePluginUninstall)
		r.GET("/plugins/logs/:name", HandlePluginLogs)
		r.POST("/plugins/clear-logs/:name", HandleClearPluginLogs)
	})
	w := adminFuncCall(t, r, "GET", "/plugins", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, []any{}, cw1JSON(t, w)["plugins"])
	w = adminFuncCall(t, r, "GET", "/plugins/health", "")
	assert.Equal(t, map[string]any{}, cw1JSON(t, w)["plugins"])
	assert.Equal(t, http.StatusServiceUnavailable, adminFuncCall(t, r, "POST", "/plugins/x/enable", "").Code)
	assert.Equal(t, http.StatusServiceUnavailable, adminFuncCall(t, r, "POST", "/plugins/x/disable", "").Code)
	assert.Equal(t, http.StatusServiceUnavailable, adminFuncCall(t, r, "POST", "/plugins/x/reset-crashloop", "").Code)
	assert.Equal(t, http.StatusServiceUnavailable, adminFuncCall(t, r, "POST", "/plugins/x/call/fn", `{}`).Code)
	assert.Equal(t, http.StatusServiceUnavailable, adminFuncCall(t, r, "GET", "/plugins/widgets", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", "/plugins/bad/name", "").Code)
	// Uninstall of a name with no manager returns 503 (after name validation).
	assert.Equal(t, http.StatusServiceUnavailable, adminFuncCall(t, r, "DELETE", "/plugins/someplugin", "").Code)

	// RequireAdmin gate.
	gate := gin.New()
	gate.Use(func(c *gin.Context) { c.Next() })
	gate.GET("/admin-only", RequireAdmin(), func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	assert.Equal(t, http.StatusForbidden, func() int {
		rec := httptest.NewRecorder(); gate.ServeHTTP(rec, httptest.NewRequest("GET", "/admin-only", nil)); return rec.Code
	}())
	adminGate := gin.New()
	adminGate.Use(func(c *gin.Context) { c.Set("user_role", "Admin"); c.Next() })
	adminGate.GET("/admin-only", RequireAdmin(), func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	assert.Equal(t, http.StatusOK, func() int {
		rec := httptest.NewRecorder(); adminGate.ServeHTTP(rec, httptest.NewRequest("GET", "/admin-only", nil)); return rec.Code
	}())

	// RequireGroup: no identity -> 403; member -> 200; non-member -> 403.
	agentID, _ := createIsolatedAgent(t, "cw1pagent")
	groupID, groupName := createIsolatedGroup(t, "cw1pgrp")
	_, err := isolatedDB(t).Exec(database.ConvertPlaceholders(
		`INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by)
		 VALUES (?, ?, 'rw', CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), agentID, groupID)
	require.NoError(t, err)
	mkGate := func(set func(*gin.Context)) *gin.Engine {
		g := gin.New()
		g.Use(func(c *gin.Context) { if set != nil { set(c) }; c.Next() })
		g.GET("/gated", RequireGroup(groupName), func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
		return g
	}
	probe := func(g *gin.Engine) int { rec := httptest.NewRecorder(); g.ServeHTTP(rec, httptest.NewRequest("GET", "/gated", nil)); return rec.Code }
	assert.Equal(t, http.StatusForbidden, probe(mkGate(nil)))
	assert.Equal(t, http.StatusOK, probe(mkGate(func(c *gin.Context) { c.Set("user_id", uint(agentID)) })))
	assert.Equal(t, http.StatusForbidden, probe(mkGate(func(c *gin.Context) { c.Set("user_id", uint(99999999)) })))

	// Webhook signature helpers: valid HMAC passes, wrong fails.
	body := []byte(`{"hello":"world"}`)
	// Compute expected HMAC via the handler's own secret convention: use a
	// tampered signature (must fail) and empty inputs.
	assert.False(t, verifyHMACSignature(body, "deadbeef", "secret"))
	assert.False(t, verifyHMACSignature(body, "", "secret"))
	assert.False(t, verifyStripeSignature(body, "v1=abc", "secret"))
}

// ---------- Ticket actions (handle* form/JSON handlers) ----------

func TestCoverageWave1TicketActionsAssignCloseReopen(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw1tact")
	grantAdminGroupMembership(t, actorID)
	stateID := cw1LookupID(t, "ticket_state", "")
	closedID := cw1StateIDByPattern(t, "%closed%")
	openID := cw1StateIDByPattern(t, "%open%")
	targetID, _ := createIsolatedAgent(t, "cw1ttgt")
	ticketID := cw1Ticket(t, stateID)
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/tickets/:id/assign", handleAssignTicket)
		r.POST("/tickets/:id/close", handleCloseTicket)
		r.POST("/tickets/:id/reopen", handleReopenTicket)
		r.GET("/tickets/:id/agents", handleGetAvailableAgents)
	})
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/tickets/%d/assign", ticketID), url.Values{}).Code)
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/tickets/%d/assign", ticketID), url.Values{"user_id": {"abc"}}).Code)
	assert.Equal(t, http.StatusNotFound, cw1Form(t, r, "POST", "/tickets/99999999/assign", url.Values{"user_id": {strconv.Itoa(targetID)}}).Code)
	w := cw1Form(t, r, "POST", fmt.Sprintf("/tickets/%d/assign", ticketID), url.Values{"user_id": {strconv.Itoa(targetID)}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var owner int
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(`SELECT user_id FROM ticket WHERE id = ?`), ticketID).Scan(&owner))
	assert.Equal(t, targetID, owner)

	// Close: bad JSON, non-closed state, then happy path with default state.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", fmt.Sprintf("/tickets/%d/close", ticketID), `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", fmt.Sprintf("/tickets/%d/close", ticketID),
		fmt.Sprintf(`{"state_id":%d,"notes":"nope"}`, stateID)).Code)
	w = adminFuncCall(t, r, "POST", fmt.Sprintf("/tickets/%d/close", ticketID), `{"notes":"Done here"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var st int
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(`SELECT ticket_state_id FROM ticket WHERE id = ?`), ticketID).Scan(&st))
	assert.Equal(t, closedID, st)
	assert.Equal(t, 1, cw1Count(t, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, ticketID))

	// Reopen: bad JSON, closed state rejected, happy path.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", fmt.Sprintf("/tickets/%d/reopen", ticketID), `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", fmt.Sprintf("/tickets/%d/reopen", ticketID),
		fmt.Sprintf(`{"state_id":%d}`, closedID)).Code)
	w = adminFuncCall(t, r, "POST", fmt.Sprintf("/tickets/%d/reopen", ticketID), fmt.Sprintf(`{"state_id":%d,"reason":"customer called back"}`, openID))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(`SELECT ticket_state_id FROM ticket WHERE id = ?`), ticketID).Scan(&st))
	assert.Equal(t, openID, st)
	_ = closedID
}

func TestCoverageWave1TicketActionsPriorityQueueStatusReply(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw1t2act")
	grantAdminGroupMembership(t, actorID)
	stateID := cw1LookupID(t, "ticket_state", "")
	priorityID := cw1LookupID(t, "ticket_priority", "")
	_, queueName := createIsolatedQueue(t, "cw1t2q")
	var queueID int
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(`SELECT id FROM queue WHERE name = ?`), queueName).Scan(&queueID))
	ticketID := cw1Ticket(t, stateID)
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/tickets/:id/priority", handleUpdateTicketPriority)
		r.POST("/tickets/:id/queue", handleUpdateTicketQueue)
		r.POST("/tickets/:id/status", handleUpdateTicketStatus)
		r.POST("/tickets/:id/reply", handleTicketReply)
		r.DELETE("/tickets/:id", handleDeleteTicket)
	})
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/tickets/%d/priority", ticketID), url.Values{}).Code)
	assert.Equal(t, http.StatusNotFound, cw1Form(t, r, "POST", fmt.Sprintf("/tickets/%d/priority", ticketID), url.Values{"priority": {"999999"}}).Code)
	w := cw1Form(t, r, "POST", fmt.Sprintf("/tickets/%d/priority", ticketID), url.Values{"priority": {strconv.Itoa(priorityID)}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var prio int
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(`SELECT ticket_priority_id FROM ticket WHERE id = ?`), ticketID).Scan(&prio))
	assert.Equal(t, priorityID, prio)

	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/tickets/%d/queue", ticketID), url.Values{}).Code)
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/tickets/%d/queue", ticketID), url.Values{"queue_id": {"xyz"}}).Code)
	w = cw1Form(t, r, "POST", fmt.Sprintf("/tickets/%d/queue", ticketID), url.Values{"queue_id": {strconv.Itoa(queueID)}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var qid int
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(`SELECT queue_id FROM ticket WHERE id = ?`), ticketID).Scan(&qid))
	assert.Equal(t, queueID, qid)

	// Status: missing status, unknown status, then a valid state name.
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/tickets/%d/status", ticketID), url.Values{}).Code)
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/tickets/%d/status", ticketID), url.Values{"status": {"no-such-state"}}).Code)
	var stateName string
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(`SELECT name FROM ticket_state WHERE id = ?`), stateID).Scan(&stateName))
	w = cw1Form(t, r, "POST", fmt.Sprintf("/tickets/%d/status", ticketID), url.Values{"status": {stateName}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Reply: empty text, bad ticket id, unknown ticket, happy path.
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/tickets/%d/reply", ticketID), url.Values{}).Code)
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", "/tickets/abc/reply", url.Values{"reply": {"hi"}}).Code)
	assert.Equal(t, http.StatusNotFound, cw1Form(t, r, "POST", "/tickets/99999999/reply", url.Values{"reply": {"hi"}}).Code)
	before := cw1Count(t, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, ticketID)
	w = cw1Form(t, r, "POST", fmt.Sprintf("/tickets/%d/reply", ticketID), url.Values{"reply": {"Thanks for reaching out"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, before+1, cw1Count(t, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, ticketID))
}

// ---------- Agent ticket actions (db-bound handlers) ----------

func TestCoverageWave1AgentTicketActions(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw1aact")
	grantAdminGroupMembership(t, actorID)
	db := isolatedDB(t)
	stateID := cw1LookupID(t, "ticket_state", "")
	priorityID := cw1LookupID(t, "ticket_priority", "")
	_, queueName := createIsolatedQueue(t, "cw1aq")
	var queueID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM queue WHERE name = ?`), queueName).Scan(&queueID))
	assigneeID, _ := createIsolatedAgent(t, "cw1aassignee")
	ticketID := cw1Ticket(t, stateID)
	targetID := cw1Ticket(t, stateID)

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/agent/tickets/:id/assign", handleAgentTicketAssign(db))
		r.POST("/agent/tickets/:id/priority", handleAgentTicketPriority(db))
		r.POST("/agent/tickets/:id/queue", handleAgentTicketQueue(db))
		r.POST("/agent/tickets/:id/status", handleAgentTicketStatus(db))
		r.POST("/agent/tickets/:id/note", handleAgentTicketNote(db))
		r.POST("/agent/tickets/:id/reply", handleAgentTicketReply(db))
		r.POST("/agent/tickets/:id/merge", handleAgentTicketMerge(db))
	})
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/assign", ticketID), url.Values{}).Code)
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/assign", ticketID), url.Values{"user_id": {"zzz"}}).Code)
	w := cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/assign", ticketID), url.Values{"user_id": {strconv.Itoa(assigneeID)}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var owner int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT responsible_user_id FROM ticket WHERE id = ?`), ticketID).Scan(&owner))
	assert.Equal(t, assigneeID, owner)
	assert.Equal(t, http.StatusNotFound, cw1Form(t, r, "POST", "/agent/tickets/99999999/assign", url.Values{"user_id": {strconv.Itoa(assigneeID)}}).Code)

	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/priority", ticketID), url.Values{}).Code)
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/priority", ticketID), url.Values{"priority_id": {"999999"}}).Code)
	w = cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/priority", ticketID), url.Values{"priority_id": {strconv.Itoa(priorityID)}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/queue", ticketID), url.Values{"queue_id": {"zzz"}}).Code)
	w = cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/queue", ticketID), url.Values{"queue_id": {strconv.Itoa(queueID)}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var qid int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT queue_id FROM ticket WHERE id = ?`), ticketID).Scan(&qid))
	assert.Equal(t, queueID, qid)

	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/status", ticketID), url.Values{}).Code)
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/status", ticketID), url.Values{"status_id": {"999999"}}).Code)
	var stateName string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT name FROM ticket_state WHERE id = ?`), stateID).Scan(&stateName))
	w = cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/status", ticketID), url.Values{"status_id": {strconv.Itoa(stateID)}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Note: empty, JSON bad, unknown ticket, happy form note.
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/note", ticketID), url.Values{}).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/note", ticketID), `{bad`).Code)
	assert.Equal(t, http.StatusNotFound, cw1Form(t, r, "POST", "/agent/tickets/99999999/note", url.Values{"body": {"x"}}).Code)
	before := cw1Count(t, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, ticketID)
	w = cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/note", ticketID), url.Values{"body": {"Internal note from wave 1"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, before+1, cw1Count(t, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, ticketID))

	// Reply: missing recipient, bad email, unknown ticket, happy path.
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/reply", ticketID), url.Values{"body": {"hi"}}).Code)
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/reply", ticketID), url.Values{"to": {"no-at"}, "body": {"hi"}}).Code)
	assert.Equal(t, http.StatusNotFound, cw1Form(t, r, "POST", "/agent/tickets/99999999/reply", url.Values{"to": {"a@example.test"}, "body": {"hi"}}).Code)
	w = cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/reply", ticketID), url.Values{"to": {"customer@example.test"}, "subject": {"Re: issue"}, "body": {"Hello, thanks"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Detach actor-stamped rows so isolated-agent cleanup cannot trip FKs.
	t.Cleanup(func() {
		for _, tbl := range []string{"article", "article_data_mime", "ticket", "ticket_history", "time_accounting"} {
			_, _ = db.Exec(database.ConvertPlaceholders("UPDATE "+tbl+" SET change_by = 1 WHERE change_by = ?"), actorID)
			_, _ = db.Exec(database.ConvertPlaceholders("UPDATE "+tbl+" SET create_by = 1 WHERE create_by = ?"), actorID)
		}
	})

	// Merge: missing target, unknown target, then merge into target.
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/merge", ticketID), url.Values{}).Code)
	var targetTN string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT tn FROM ticket WHERE id = ?`), targetID).Scan(&targetTN))
	assert.Equal(t, http.StatusNotFound, cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/merge", ticketID), url.Values{"target_tn": {"NOPE-999999"}}).Code)
	w = cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/merge", ticketID), url.Values{"target_tn": {targetTN}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// ---------- Process handlers ----------

func TestCoverageWave1ProcessLifecycleAndTemplates(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw1pact")
	grantAdminGroupMembership(t, actorID)
	db := isolatedDB(t)
	suffix := fmt.Sprintf("cw1p%d", time.Now().UnixNano()%1e12)
	procID := "Process-" + suffix
	startAct := "Activity-Start-" + suffix
	doneAct := "Activity-Done-" + suffix
	transID := "Transition-Finish-" + suffix
	stateID := cw1LookupID(t, "ticket_state", "")
	ticketID := cw1Ticket(t, stateID)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process_template WHERE entity_id LIKE ?`), "%"+suffix)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process WHERE entity_id = ?`), procID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_entity_sync WHERE entity_id LIKE ?`), "%"+suffix)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_activity WHERE entity_id LIKE ?`), "%"+suffix)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_transition WHERE entity_id LIKE ?`), "%"+suffix)
	})
	yamlBody := fmt.Sprintf(`---
Activities:
  %s:
    EntityID: %s
    Name: Intake %s
  %s:
    EntityID: %s
    Name: Completed %s
Transitions:
  %s:
    EntityID: %s
    Name: Finish Workflow
Process:
  EntityID: %s
  Name: Wave Process %s
  StateEntityID: S1
  Config:
    StartActivity: %s
    Path:
      %s:
        %s:
          ActivityEntityID: %s
`, startAct, startAct, suffix, doneAct, doneAct, suffix, transID, transID, procID, suffix, startAct, startAct, transID, doneAct)

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/api/v1/processes", HandleAPIListProcesses)
		r.GET("/api/v1/processes/:entity_id", HandleAPIGetProcess)
		r.POST("/api/v1/processes/import", HandleAPIImportProcess)
		r.DELETE("/api/v1/processes/:entity_id", HandleAPIDeleteProcess)
		r.GET("/api/v1/tickets/:id/process", HandleAPIGetTicketProcess)
		r.POST("/api/v1/tickets/:id/process/start", HandleAPIStartTicketProcess)
		r.POST("/api/v1/tickets/:id/process/step", HandleAPIStepTicketProcess)
		r.POST("/api/v1/tickets/:id/process/evaluate", HandleAPIEvaluateTicketProcess)
		r.GET("/api/v1/tickets/:id/process/pipeline", HandleAPIGetTicketPipelineProgress)
		r.GET("/api/v1/tickets/:id/process/dialogs/:dialog_id", HandleAPIGetTicketProcessDialog)
		r.POST("/api/v1/processes/pipelines", HandleAPICreatePipeline)
		r.GET("/api/v1/processes/:entity_id/pipeline", HandleAPIGetProcessPipeline)
		r.GET("/api/v1/processes/:entity_id/sla", HandleAPIGetProcessSLAs)
		r.PUT("/api/v1/processes/:entity_id/sla", HandleAPIUpdateProcessSLAs)
		r.GET("/api/v1/processes/templates", HandleAPIListProcessTemplates)
		r.POST("/api/v1/processes/templates", HandleAPICreateProcessTemplate)
		r.GET("/api/v1/processes/templates/:entity_id", HandleAPIGetProcessTemplate)
		r.PUT("/api/v1/processes/templates/:entity_id", HandleAPIUpdateProcessTemplate)
		r.DELETE("/api/v1/processes/templates/:entity_id", HandleAPIDeleteProcessTemplate)
		r.POST("/api/v1/processes/templates/:entity_id/instantiate", HandleAPIInstantiateProcessTemplate)
		r.POST("/agent/tickets/:id/process/start", handleAgentTicketProcessStart)
		r.POST("/agent/tickets/:id/process/step", handleAgentTicketProcessStep)
	})

	// Missing process / ticket 404s and validation errors before import.
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/api/v1/processes/"+procID, "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/api/v1/tickets/99999999/process", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", fmt.Sprintf("/api/v1/tickets/%d/process/start", ticketID), `{}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", fmt.Sprintf("/api/v1/tickets/%d/process/step", ticketID), `{}`).Code)
	w := adminFuncCall(t, r, "GET", "/api/v1/processes?active_only=true", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, true, cw1JSON(t, w)["success"])
	// Unenrolled ticket reports enrolled:false.
	w = adminFuncCall(t, r, "GET", fmt.Sprintf("/api/v1/tickets/%d/process", ticketID), "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, false, cw1JSON(t, w)["enrolled"])

	// Import happy path; bad payload rejected.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/api/v1/processes/import", `{"yaml":"not yaml: ["}`).Code)
	payload, err := json.Marshal(map[string]any{"yaml": yamlBody})
	require.NoError(t, err)
	w = adminFuncCall(t, r, "POST", "/api/v1/processes/import", string(payload))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = adminFuncCall(t, r, "GET", "/api/v1/processes/"+procID, "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), startAct)
	w = adminFuncCall(t, r, "GET", "/api/v1/processes?state=S1", "")
	require.Equal(t, http.StatusOK, w.Code)

	// Start, duplicate start (409), step, then step again (409/conflict).
	startPayload, _ := json.Marshal(map[string]any{"process_entity_id": procID})
	w = adminFuncCall(t, r, "POST", fmt.Sprintf("/api/v1/tickets/%d/process/start", ticketID), string(startPayload))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), startAct)
	assert.Equal(t, http.StatusConflict, adminFuncCall(t, r, "POST", fmt.Sprintf("/api/v1/tickets/%d/process/start", ticketID), string(startPayload)).Code)
	stepPayload, _ := json.Marshal(map[string]any{"transition_entity_id": transID})
	w = adminFuncCall(t, r, "POST", fmt.Sprintf("/api/v1/tickets/%d/process/step", ticketID), string(stepPayload))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), doneAct)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", fmt.Sprintf("/api/v1/tickets/%d/process/step", ticketID), string(stepPayload)).Code)

	w = adminFuncCall(t, r, "GET", fmt.Sprintf("/api/v1/tickets/%d/process", ticketID), "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, true, cw1JSON(t, w)["enrolled"])
	w = adminFuncCall(t, r, "POST", fmt.Sprintf("/api/v1/tickets/%d/process/evaluate", ticketID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = adminFuncCall(t, r, "GET", fmt.Sprintf("/api/v1/tickets/%d/process/pipeline", ticketID), "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, true, cw1JSON(t, w)["enrolled"])
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", fmt.Sprintf("/api/v1/tickets/%d/process/dialogs/nope", ticketID), "").Code)

	// SLA: unknown process 404, list, update, re-list shows the value.
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/api/v1/processes/Nope/sla", "").Code)
	w = adminFuncCall(t, r, "GET", "/api/v1/processes/"+procID+"/sla", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	slaPayload, _ := json.Marshal(map[string]any{"steps": map[string]any{
		startAct: map[string]any{"deadline_minutes": 120, "notify_percent": 80},
	}})
	w = adminFuncCall(t, r, "PUT", "/api/v1/processes/"+procID+"/sla", string(slaPayload))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/api/v1/processes/"+procID+"/sla", `{bad`).Code)

	// Pipeline board for the imported process.
	w = adminFuncCall(t, r, "GET", "/api/v1/processes/"+procID+"/pipeline", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, procID, cw1JSON(t, w)["data"].(map[string]any)["process_entity_id"])

	// CreatePipeline: too few stages 400, valid 2-stage pipeline.
	pipeID := "Pipeline-" + suffix
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/api/v1/processes/pipelines",
		fmt.Sprintf(`{"entity_id":%q,"name":"Pipe","stages":[{"name":"Only"}]}`, pipeID)).Code)
	w = adminFuncCall(t, r, "POST", "/api/v1/processes/pipelines",
		fmt.Sprintf(`{"entity_id":%q,"name":"Wave Pipeline","stages":[{"name":"First"},{"name":"Second"}]}`, pipeID))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, pipeID, cw1JSON(t, w)["data"].(map[string]any)["process_entity_id"])
	// Duplicate without overwrite is a conflict.
	assert.Equal(t, http.StatusConflict, adminFuncCall(t, r, "POST", "/api/v1/processes/pipelines",
		fmt.Sprintf(`{"entity_id":%q,"name":"Wave Pipeline","stages":[{"name":"First"},{"name":"Second"}]}`, pipeID)).Code)

	// Templates: unknown process rejected, create/get/list/update/delete.
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "POST", "/api/v1/processes/templates",
		`{"process_entity_id":"Nope","name":"T","config":{"title":"x"}}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/api/v1/processes/templates", `{bad`).Code)
	tmplEntity := "Template-" + suffix
	w = adminFuncCall(t, r, "POST", "/api/v1/processes/templates",
		fmt.Sprintf(`{"entity_id":%q,"process_entity_id":%q,"name":"Wave Template","config":{"title":"Wave ticket","queue_id":1}}`, tmplEntity, procID))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = adminFuncCall(t, r, "GET", "/api/v1/processes/templates/"+tmplEntity, "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "Wave Template", cw1JSON(t, w)["data"].(map[string]any)["name"])
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/api/v1/processes/templates/Nope", "").Code)
	w = adminFuncCall(t, r, "GET", "/api/v1/processes/templates?process_entity_id="+procID, "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), tmplEntity)
	w = adminFuncCall(t, r, "PUT", "/api/v1/processes/templates/"+tmplEntity,
		fmt.Sprintf(`{"process_entity_id":%q,"name":"Wave Template Updated","config":{"title":"Wave ticket"}}`, procID))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "POST", "/api/v1/processes/templates/Nope/instantiate", `{}`).Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", "/api/v1/processes/templates/Nope", "").Code)
	w = adminFuncCall(t, r, "DELETE", "/api/v1/processes/templates/"+tmplEntity, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/api/v1/processes/templates/"+tmplEntity, "").Code)

	// Agent start/step on a second ticket (form binding).
	ticket2 := cw1Ticket(t, stateID)
	w = cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/process/start", ticket2), url.Values{"process_entity_id": {procID}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, http.StatusBadRequest, cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/process/step", ticket2), url.Values{}).Code)
	w = cw1Form(t, r, "POST", fmt.Sprintf("/agent/tickets/%d/process/step", ticket2), url.Values{"transition_entity_id": {transID}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Detach actor-stamped rows so isolated-agent cleanup cannot trip FKs.
	t.Cleanup(func() {
		for _, tbl := range []string{"dynamic_field", "pm_process", "pm_activity", "pm_transition", "pm_process_template", "pm_entity_sync", "ticket", "article", "ticket_history", "user_preferences"} {
			_, _ = db.Exec(database.ConvertPlaceholders("UPDATE "+tbl+" SET change_by = 1 WHERE change_by = ?"), actorID)
			_, _ = db.Exec(database.ConvertPlaceholders("UPDATE "+tbl+" SET create_by = 1 WHERE create_by = ?"), actorID)
		}
	})

	// Delete process; second delete 404.
	w = adminFuncCall(t, r, "DELETE", "/api/v1/processes/"+procID, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", "/api/v1/processes/"+procID, "").Code)
}
