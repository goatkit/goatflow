package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/audit"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/services/adapter"
)

// Admin Users CRUD Handlers

// HandleAdminUsersList handles GET /admin/users (JSON API).
func HandleAdminUsersList(c *gin.Context) {
	db, err := adapter.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database connection failed"})
		return
	}

	rows, err := db.Query(database.ConvertPlaceholders(`
		SELECT id, login, first_name, last_name, valid_id
		FROM users 
		WHERE valid_id = 1
		ORDER BY login
	`))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch users"})
		return
	}
	defer rows.Close()

	var users []gin.H
	for rows.Next() {
		var user struct {
			ID        int    `json:"id"`
			Login     string `json:"login"`
			FirstName string `json:"first_name"`
			LastName  string `json:"last_name"`
			ValidID   int    `json:"valid_id"`
		}
		if err := rows.Scan(&user.ID, &user.Login, &user.FirstName, &user.LastName, &user.ValidID); err != nil {
			continue
		}
		users = append(users, gin.H{
			"id":         user.ID,
			"login":      user.Login,
			"first_name": user.FirstName,
			"last_name":  user.LastName,
			"valid_id":   user.ValidID,
		})
	}
	if err := rows.Err(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Error iterating users"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"success": true, "users": users})
}

// HandleAdminGroupsUsers handles GET /admin/groups/:id/users.
func HandleAdminGroupsUsers(c *gin.Context) {
	groupID := c.Param("id")
	id, err := strconv.Atoi(groupID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid group ID"})
		return
	}

	db, err := adapter.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database connection failed"})
		return
	}

	rows, err := db.Query(database.ConvertPlaceholders(`
		SELECT DISTINCT u.id, u.login, u.first_name, u.last_name, u.login as email
		FROM users u
		JOIN group_user gu ON u.id = gu.user_id
		WHERE gu.group_id = ? AND u.valid_id = 1
		ORDER BY u.login
	`), id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch users"})
		return
	}
	defer rows.Close()

	var users []gin.H
	for rows.Next() {
		var user struct {
			ID        int    `json:"id"`
			Login     string `json:"login"`
			FirstName string `json:"first_name"`
			LastName  string `json:"last_name"`
			Email     string `json:"email"`
		}
		if err := rows.Scan(&user.ID, &user.Login, &user.FirstName, &user.LastName, &user.Email); err != nil {
			continue
		}
		users = append(users, gin.H{
			"id":         user.ID,
			"login":      user.Login,
			"first_name": user.FirstName,
			"last_name":  user.LastName,
			"email":      user.Email,
		})
	}
	if err := rows.Err(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Error iterating users"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"success": true, "users": users})
}

// HandleAdminGroupsAddUser handles POST /admin/groups/:id/users.
//
//nolint:dupl // Similar boilerplate to queue_api_handlers.HandleAPIQueueStatus but different logic
func HandleAdminGroupsAddUser(c *gin.Context) {
	groupID := c.Param("id")
	id, err := strconv.Atoi(groupID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid group ID"})
		return
	}

	var req struct {
		UserID int `json:"user_id" form:"user_id"`
	}

	if err := c.ShouldBind(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	db, err := adapter.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database connection failed"})
		return
	}

	if req.UserID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "user_id is required"})
		return
	}
	actorID, ok := auditUserID(c)
	if !ok {
		return
	}

	// group_user has no unique key, so INSERT IGNORE would add a duplicate row on
	// every call; only grant 'rw' when the user has no 'rw' row in this group yet.
	var existing int
	err = db.QueryRow(database.ConvertPlaceholders(`
		SELECT COUNT(*) FROM group_user WHERE user_id = ? AND group_id = ? AND permission_key = 'rw'
	`), req.UserID, id).Scan(&existing)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to add user to group"})
		return
	}
	if existing == 0 {
		_, err = db.Exec(database.ConvertPlaceholders(`
			INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by)
			VALUES (?, ?, 'rw', CURRENT_TIMESTAMP, ?, CURRENT_TIMESTAMP, ?)
		`), req.UserID, id, actorID, actorID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to add user to group"})
			return
		}
	}

	recordAdminAccessEvent(c, "admin.group.members.add", "group", audit.ID(int64(id)),
		groupNameForAudit(db, uint(id)),
		map[string]any{"user_id": req.UserID, "login": agentLoginForAudit(db, uint(req.UserID)), "already_member": existing > 0})

	c.JSON(http.StatusOK, gin.H{"success": true, "message": "User added to group"})
}

// HandleAdminGroupsRemoveUser handles DELETE /admin/groups/:id/users/:userId.
func HandleAdminGroupsRemoveUser(c *gin.Context) {
	groupID := c.Param("id")
	userID := c.Param("userId")

	gid, err := strconv.Atoi(groupID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid group ID"})
		return
	}

	uid, err := strconv.Atoi(userID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user ID"})
		return
	}

	dbService, err := adapter.GetDatabase()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database connection failed"})
		return
	}
	db := dbService.GetDB()

	// Removing the last valid admin from the admin group, or removing the
	// acting admin, would lock everyone out.
	var groupName string
	if err := db.QueryRow(database.ConvertPlaceholders("SELECT name FROM `groups` WHERE id = ?"), gid).Scan(&groupName); err == nil &&
		strings.EqualFold(groupName, "admin") {
		if uid == GetUserIDFromCtx(c, 0) {
			c.JSON(http.StatusForbidden, gin.H{"error": "You cannot remove yourself from the admin group"})
			return
		}
		var otherAdmins int
		if err := db.QueryRow(database.ConvertPlaceholders(`
			SELECT COUNT(*) FROM users u
			JOIN group_user gu ON gu.user_id = u.id AND gu.permission_key = 'rw'
			JOIN `+"`groups`"+` g ON g.id = gu.group_id
			WHERE u.valid_id = 1 AND LOWER(g.name) = 'admin' AND u.id <> ?`), uid).Scan(&otherAdmins); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to check admin count"})
			return
		}
		var targetIsAdmin bool
		_ = db.QueryRow(database.ConvertPlaceholders(`
			SELECT EXISTS(SELECT 1 FROM users u
			JOIN group_user gu ON gu.user_id = u.id AND gu.permission_key = 'rw'
			JOIN `+"`groups`"+` g ON g.id = gu.group_id
			WHERE u.id = ? AND u.valid_id = 1 AND LOWER(g.name) = 'admin')`), uid).Scan(&targetIsAdmin)
		if targetIsAdmin && otherAdmins == 0 {
			c.JSON(http.StatusConflict, gin.H{"error": "Cannot remove the last admin from the admin group"})
			return
		}
	}

	// Remove user from group
	_, err = db.Exec(database.ConvertPlaceholders("DELETE FROM group_user WHERE user_id = ? AND group_id = ?"), uid, gid)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to remove user from group"})
		return
	}

	recordAdminAccessEvent(c, "admin.group.members.remove", "group", audit.ID(int64(gid)),
		groupNameForAudit(db, uint(gid)),
		map[string]any{"user_id": uid, "login": agentLoginForAudit(db, uint(uid))})

	c.JSON(http.StatusOK, gin.H{"success": true, "message": "User removed from group"})
}
