package api

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"math/big"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/audit"
	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/models"
	"github.com/goatkit/goatflow/internal/platform/sysconfig"
)

// sessionQueryer is the subset of *sql.DB and *sql.Tx used to delete sessions.
type sessionQueryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
	Exec(query string, args ...any) (sql.Result, error)
}

// killSessionsByKey deletes every session holding data_key=data_value,
// mirroring SessionSQLRepository.DeleteByUserID: collect session ids first,
// then delete each row.
func killSessionsByKey(q sessionQueryer, dataKey, dataValue string) error {
	rows, err := q.Query(database.ConvertPlaceholders(
		"SELECT session_id FROM sessions WHERE data_key = ? AND data_value = ?"), dataKey, dataValue)
	if err != nil {
		return err
	}
	var sessionIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		sessionIDs = append(sessionIDs, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, id := range sessionIDs {
		if _, err := q.Exec(database.ConvertPlaceholders("DELETE FROM sessions WHERE session_id = ?"), id); err != nil {
			return err
		}
	}
	return nil
}

// killUserSessions deletes all sessions of an agent, by numeric user id.
func killUserSessions(q sessionQueryer, userID int) error {
	return killSessionsByKey(q, models.SessionKeyUserID, strconv.Itoa(userID))
}

// killCustomerSessions deletes all sessions of a customer, keyed by login.
func killCustomerSessions(q sessionQueryer, login string) error {
	return killSessionsByKey(q, models.SessionKeyUserLogin, login)
}

// maxGeneratedPasswordAttempts bounds how many random passwords a reset tries
// before giving up on a policy (e.g. a PasswordRegExp) they cannot satisfy.
const maxGeneratedPasswordAttempts = 100

// HandleAdminUserResetPassword handles password reset for a user by admin.
func HandleAdminUserResetPassword(c *gin.Context) {
	userID := c.Param("id")
	id, err := strconv.Atoi(userID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid user ID",
		})
		return
	}

	var req struct {
		Password string `json:"password"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid request",
		})
		return
	}

	db, ok := adminUsersDB(c)
	if !ok {
		return
	}

	newPassword := req.Password
	if newPassword != "" {
		if !checkAdminSetPassword(c, db, newPassword, nil) {
			return
		}
	} else {
		// Generate one that satisfies the agent password policy.
		policy, err := sysconfig.LoadAgentPasswordPolicy(db)
		if err != nil {
			adminUsersFail(c, "Failed to load password policy", err)
			return
		}
		for range maxGeneratedPasswordAttempts {
			candidate, err := generateRandomPassword()
			if err != nil {
				adminUsersFail(c, "Failed to generate password", err)
				return
			}
			if policy.ValidatePassword(candidate) == nil {
				newPassword = candidate
				break
			}
		}
		if newPassword == "" {
			c.JSON(http.StatusBadRequest, gin.H{
				"success": false,
				"error":   "Could not generate a password matching the password policy; enter one",
			})
			return
		}
	}

	hashedPassword, err := auth.NewPasswordHasher().HashPassword(newPassword)
	if err != nil {
		c.JSON(passwordHashErrorStatus(err), gin.H{
			"success": false,
			"error":   "Failed to hash password: " + err.Error(),
		})
		return
	}

	tx, err := db.BeginTx(c.Request.Context(), nil)
	if err != nil {
		adminUsersFail(c, "Failed to begin password reset transaction", err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(database.ConvertPlaceholders(
		"UPDATE users SET pw = ?, change_time = CURRENT_TIMESTAMP WHERE id = ?"), hashedPassword, id)
	if err != nil {
		adminUsersFail(c, "Failed to update password", err)
		return
	}
	if n, err := res.RowsAffected(); err != nil {
		adminUsersFail(c, "Failed to update password", err)
		return
	} else if n == 0 {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"error":   "User not found",
		})
		return
	}
	// A reset must invalidate every live session of the account.
	if err := killUserSessions(tx, id); err != nil {
		adminUsersFail(c, "Failed to invalidate user sessions", err)
		return
	}
	if err := tx.Commit(); err != nil {
		adminUsersFail(c, "Failed to commit password reset", err)
		return
	}

	var login string
	_ = db.QueryRow(database.ConvertPlaceholders("SELECT login FROM users WHERE id = ?"), id).Scan(&login)
	audit.RecordRequest(c, audit.Event{
		Category:    audit.CategoryAdmin,
		Action:      "admin.user.password_reset",
		Outcome:     audit.OutcomeSuccess,
		TargetType:  "user",
		TargetID:    audit.ID(int64(id)),
		TargetLabel: login,
		Details:     map[string]any{"generated": req.Password == ""},
	})

	response := gin.H{
		"success": true,
		"message": "Password reset successfully",
	}

	// If password was generated, include it in response
	if req.Password == "" {
		response["generatedPassword"] = newPassword
	}

	c.JSON(http.StatusOK, response)
}

// generateRandomPassword returns a 16-character password from crypto/rand.
func generateRandomPassword() (string, error) {
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789!@#$%"
	limit := big.NewInt(int64(len(charset)))
	b := make([]byte, 16)
	for i := range b {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", err
		}
		b[i] = charset[n.Int64()]
	}
	return string(b), nil
}

// passwordHashErrorStatus maps an auth.PasswordHasher error to an HTTP status:
// a password the configured algorithm cannot hash is the caller's fault.
func passwordHashErrorStatus(err error) int {
	if errors.Is(err, auth.ErrPasswordTooLong) {
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}
