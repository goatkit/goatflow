package shared

import (
	"database/sql"

	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/convert"
	"github.com/goatkit/goatflow/internal/platform/database"
)

// UserContext represents user information for templates.
type UserContext struct {
	ID              int    `json:"id"`
	Login           string `json:"login"`
	FirstName       string `json:"first_name"`
	LastName        string `json:"last_name"`
	Email           string `json:"email"`
	IsInAdminGroup  bool   `json:"is_in_admin_group"`
	GroupIDs        []int  `json:"group_ids"`
	RoleIDs         []int  `json:"role_ids"`
	CustomerCompany string `json:"customer_company"`
}

// GetUserMapForTemplate builds a user context map for template rendering.
func GetUserMapForTemplate(c *gin.Context) map[string]interface{} {
	userMap := make(map[string]interface{})

	// Identity comes only from the auth middleware's context value. A
	// client-supplied user_id cookie (or Authorization header) must never
	// identify the user.
	userID := GetUserIDFromCtx(c, 0)

	if userID > 0 {
		db, err := database.GetDB()
		if err == nil && db != nil {
			var login, firstName, lastName, email sql.NullString
			var isAdmin bool

			// Agent email lives in user_preferences (UserEmail); membership in group_user.
			err := db.QueryRow(database.ConvertPlaceholders(`
				SELECT u.login, u.first_name, u.last_name,
				       (SELECT up.preferences_value FROM user_preferences up
				        WHERE up.user_id = u.id AND up.preferences_key = 'UserEmail' LIMIT 1),
				       EXISTS(SELECT 1 FROM group_user gu
				              JOIN `+"`groups`"+` g ON gu.group_id = g.id
				              WHERE gu.user_id = u.id AND g.name = 'admin') as is_admin
				FROM users u
				WHERE u.id = ?
			`), userID).Scan(&login, &firstName, &lastName, &email, &isAdmin)

			if err == nil {
				userMap["ID"] = userID
				if login.Valid {
					userMap["Login"] = login.String
				}
				if firstName.Valid {
					userMap["FirstName"] = firstName.String
				}
				if lastName.Valid {
					userMap["LastName"] = lastName.String
				}
				if email.Valid {
					userMap["Email"] = email.String
				}
				userMap["IsInAdminGroup"] = isAdmin
			}
		}
	}

	// Set defaults if not found
	if _, exists := userMap["ID"]; !exists {
		userMap["ID"] = 0
		userMap["Login"] = ""
		userMap["IsInAdminGroup"] = false
	}

	return userMap
}

// GetUserID extracts the authenticated user ID from the gin context set by
// auth middleware. It never reads client-supplied cookies or headers.
func GetUserID(c *gin.Context) int {
	if c == nil {
		return 0
	}
	return GetUserIDFromCtx(c, 0)
}

// IsAuthenticated checks if user is authenticated.
func IsAuthenticated(c *gin.Context) bool {
	return GetUserID(c) > 0
}

// IsAdmin checks if current user is admin.
func IsAdmin(c *gin.Context) bool {
	userMap := GetUserMapForTemplate(c)
	if isAdmin, ok := userMap["IsInAdminGroup"].(bool); ok {
		return isAdmin
	}
	return false
}

// GetUserIDFromCtx extracts the authenticated user's ID from gin context.
// Handles multiple types since different auth middleware may set different types.
// Returns the fallback value if user_id is not found or cannot be converted.
func GetUserIDFromCtx(c *gin.Context, fallback int) int {
	v, ok := c.Get("user_id")
	if !ok {
		return fallback
	}
	return convert.ToInt(v, fallback)
}

// GetUserIDFromCtxUint is like GetUserIDFromCtx but returns uint.
func GetUserIDFromCtxUint(c *gin.Context, fallback uint) uint {
	v, ok := c.Get("user_id")
	if !ok {
		return fallback
	}
	return convert.ToUint(v, fallback)
}

// ToInt delegates to convert.ToInt for backward compatibility.
func ToInt(v interface{}, fallback int) int {
	return convert.ToInt(v, fallback)
}

// ToUint delegates to convert.ToUint for backward compatibility.
func ToUint(v interface{}, fallback uint) uint {
	return convert.ToUint(v, fallback)
}

// ToString delegates to convert.ToString for backward compatibility.
func ToString(v interface{}, fallback string) string {
	return convert.ToString(v, fallback)
}
