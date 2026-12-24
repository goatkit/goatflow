package repository

import (
	"database/sql"
	"fmt"
	"log"
	"log/slog"
	"time"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
)

// UserRepository handles database operations for users.
type UserRepository struct {
	db *sql.DB
}

// NewUserRepository creates a new user repository.
func NewUserRepository(db *sql.DB) *UserRepository {
	return &UserRepository{db: db}
}

// GetByID retrieves a user by ID.
func (r *UserRepository) GetByID(id uint) (*models.User, error) {
	query := database.ConvertPlaceholders(`
		SELECT id, login, pw, title, first_name, last_name,
		       valid_id, create_time, create_by, change_time, change_by
		FROM users
		WHERE id = ?`)

	var user models.User
	var title sql.NullString
	var password sql.NullString
	err := r.db.QueryRow(query, id).Scan(
		&user.ID,
		&user.Login,
		&password,
		&title,
		&user.FirstName,
		&user.LastName,
		&user.ValidID,
		&user.CreateTime,
		&user.CreateBy,
		&user.ChangeTime,
		&user.ChangeBy,
	)

	if title.Valid {
		user.Title = title.String
	}
	if password.Valid {
		user.Password = password.String
	}

	// Set derived fields
	user.Email = user.Login // In OTRS, login can be email

	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("user not found")
	}

	// Note: IsActive is now a method based on ValidID

	// TODO: Load role from role_users table
	// For now, set a default role based on some logic
	user.Role = "Agent" // Default to Agent

	return &user, err
}

// GetByEmail retrieves a user by email.
func (r *UserRepository) GetByEmail(email string) (*models.User, error) {
	// OTRS schema doesn't have email in users table for agents
	// Agents use login only
	return nil, fmt.Errorf("email lookup not supported for agents")
}

// GetByLogin retrieves a user by login username.
func (r *UserRepository) GetByLogin(login string) (*models.User, error) {
	query := database.ConvertPlaceholders(`
		SELECT id, login, pw, title, first_name, last_name,
		       valid_id, create_time, create_by, change_time, change_by
		FROM users
		WHERE login = ? AND valid_id = 1`)

	var user models.User
	var title sql.NullString
	var password sql.NullString
	err := r.db.QueryRow(query, login).Scan(
		&user.ID,
		&user.Login,
		&password,
		&title,
		&user.FirstName,
		&user.LastName,
		&user.ValidID,
		&user.CreateTime,
		&user.CreateBy,
		&user.ChangeTime,
		&user.ChangeBy,
	)

	if title.Valid {
		user.Title = title.String
	}
	if password.Valid {
		user.Password = password.String
	}

	if err == sql.ErrNoRows {
		slog.Debug("GetByLogin: user not found")
		return nil, fmt.Errorf("user not found")
	}

	if err != nil {
		slog.Debug("GetByLogin: lookup failed", "err", err)
		return nil, err
	}

	// Note: IsActive is now a method based on ValidID
	user.Email = user.Login // In OTRS, login can be email

	// Load role based on group membership
	roleQuery := database.ConvertPlaceholders(`
		SELECT g.name 
		FROM group_user gu
		JOIN groups g ON gu.group_id = g.id
		WHERE gu.user_id = ? AND g.valid_id = 1
		ORDER BY 
			CASE g.name 
				WHEN 'admin' THEN 1
				WHEN 'users' THEN 2
				ELSE 3
			END
		LIMIT 1`)

	var groupName string
	err = r.db.QueryRow(roleQuery, user.ID).Scan(&groupName)
	if err == nil {
		// Map group name to role
		switch groupName {
		case "admin":
			user.Role = "Admin"
		case "users":
			user.Role = "Agent"
		default:
			user.Role = "Agent"
		}
	} else {
		// Default to Agent if no group found
		user.Role = "Agent"
	}

	return &user, nil
}

// Create creates a new user.
func (r *UserRepository) Create(user *models.User) error {
	// Truncate title to fit varchar(50) limit
	if len(user.Title) > 50 {
		user.Title = user.Title[:50]
	}

	id, err := database.GetAdapter().InsertWithReturning(r.db, database.ConvertPlaceholders(`
		INSERT INTO users (
			login, pw, title, first_name, last_name,
			valid_id, create_time, create_by, change_time, change_by
		) VALUES (
			?, ?, ?, ?, ?, ?, ?, ?, ?, ?
		) RETURNING id`),
		user.Login,
		user.Password,
		user.Title,
		user.FirstName,
		user.LastName,
		user.ValidID,
		user.CreateTime,
		user.CreateBy,
		user.ChangeTime,
		user.ChangeBy,
	)
	if err != nil {
		return err
	}
	user.ID = uint(id) // #nosec G115 -- users.id auto-increment key, never negative
	return nil
}

// Update updates a user.
func (r *UserRepository) Update(user *models.User) error {
	// Truncate title to fit varchar(50) limit
	if len(user.Title) > 50 {
		user.Title = user.Title[:50]
	}

	query := database.ConvertPlaceholders(`
		UPDATE users SET
			login = ?,
			pw = ?,
			title = ?,
			first_name = ?,
			last_name = ?,
			valid_id = ?,
			change_time = ?,
			change_by = ?
		WHERE id = ?`)

	result, err := r.db.Exec(
		query,
		user.ID,
		user.Login,
		user.Password,
		user.Title,
		user.FirstName,
		user.LastName,
		user.ValidID,
		user.ChangeTime,
		user.ChangeBy,
	)

	if err != nil {
		return err
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}

	if rowsAffected == 0 {
		return fmt.Errorf("user not found")
	}

	return nil
}

// UpdateProfile updates only the profile display fields for a user (first_name, last_name, title).
// This is safe for self-service profile editing.
func (r *UserRepository) UpdateProfile(id uint, firstName, lastName, title string, changeBy uint, changeTime time.Time) error {
	// Truncate title to fit varchar(50) limit
	if len(title) > 50 {
		title = title[:50]
	}

	query := database.ConvertPlaceholders(`
		UPDATE users SET
			first_name = ?,
			last_name = ?,
			title = ?,
			change_time = ?,
			change_by = ?
		WHERE id = ?`)

	result, err := r.db.Exec(query, firstName, lastName, title, changeTime, changeBy, id)
	if err != nil {
		return err
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}

	if rowsAffected == 0 {
		return fmt.Errorf("user not found")
	}

	return nil
}

// SetValidID updates only the validity status metadata for a user.
func (r *UserRepository) SetValidID(id uint, validID int, changeBy uint, changeTime time.Time) error {
	query := database.ConvertPlaceholders(`
		UPDATE users SET
			valid_id = ?,
			change_time = ?,
			change_by = ?
		WHERE id = ?`)

	result, err := r.db.Exec(query, validID, changeTime, changeBy, id)
	if err != nil {
		return err
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}

	if rowsAffected == 0 {
		return fmt.Errorf("user not found")
	}

	return nil
}

// ListWithGroups retrieves all users with their associated groups in a
// single query (LEFT JOIN), instead of one group query per user.
func (r *UserRepository) ListWithGroups() ([]*models.User, error) {
	query := database.ConvertPlaceholders(`
		SELECT u.id, u.login, u.pw, u.title, u.first_name, u.last_name,
		       u.valid_id, u.create_time, u.create_by, u.change_time, u.change_by,
		       g.name
		FROM users u
		LEFT JOIN group_user gu ON gu.user_id = u.id
		LEFT JOIN groups g ON g.id = gu.group_id AND g.valid_id = 1
		ORDER BY u.last_name, u.first_name, g.name`)

	rows, err := r.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byID := make(map[uint]*models.User)
	var order []*models.User
	for rows.Next() {
		var user models.User
		var title sql.NullString
		var password sql.NullString
		var groupName sql.NullString
		if err := rows.Scan(
			&user.ID, &user.Login, &password, &title, &user.FirstName, &user.LastName,
			&user.ValidID, &user.CreateTime, &user.CreateBy, &user.ChangeTime, &user.ChangeBy,
			&groupName,
		); err != nil {
			return nil, err
		}
		existing, ok := byID[user.ID]
		if !ok {
			if title.Valid {
				user.Title = title.String
			}
			if password.Valid {
				user.Password = password.String
			}
			user.Role = "Agent"
			user.Email = user.Login
			existing = &user
			byID[user.ID] = existing
			order = append(order, existing)
		}
		if groupName.Valid && groupName.String != "" {
			existing.Groups = append(existing.Groups, groupName.String)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return order, nil
}

// CreateTx is Create on a caller-owned transaction.
func (r *UserRepository) CreateTx(tx *sql.Tx, user *models.User) error {
	if len(user.Title) > 50 {
		user.Title = user.Title[:50]
	}
	id, err := database.GetAdapter().InsertWithReturningTx(tx, database.ConvertPlaceholders(`
		INSERT INTO users (
			login, pw, title, first_name, last_name,
			valid_id, create_time, create_by, change_time, change_by
		) VALUES (
			?, ?, ?, ?, ?, ?, ?, ?, ?, ?
		) RETURNING id`),
		user.Login,
		user.Password,
		user.Title,
		user.FirstName,
		user.LastName,
		user.ValidID,
		user.CreateTime,
		user.CreateBy,
		user.ChangeTime,
		user.ChangeBy,
	)
	if err != nil {
		return err
	}
	user.ID = uint(id) // #nosec G115 -- users.id auto-increment key, never negative
	return nil
}

// GetUserGroups retrieves the group names for a specific user.
func (r *UserRepository) GetUserGroups(userID uint) ([]string, error) {
	query := database.ConvertPlaceholders(`
		SELECT g.name 
		FROM groups g
		INNER JOIN group_user gu ON g.id = gu.group_id
		WHERE gu.user_id = ? AND g.valid_id = 1
		ORDER BY g.name`)

	rows, err := r.db.Query(query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var groups []string
	for rows.Next() {
		var groupName string
		err := rows.Scan(&groupName)
		if err != nil {
			return nil, err
		}
		groups = append(groups, groupName)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return groups, nil
}

// AddUserToGroup adds a user to an existing group by name. Uses INSERT ... SELECT so it only inserts when the group exists and is active (valid_id=1). Groups not found locally are silently skipped, and an existing membership is not duplicated (group_user has no unique key).
func (r *UserRepository) AddUserToGroup(userID uint, groupName string) error {
	_, err := addUserToGroup(r.db, userID, groupName)
	return err
}

// addUserToGroup inserts one membership on the given handle (*sql.DB or *sql.Tx).
func addUserToGroup(db interface {
	Exec(query string, args ...interface{}) (sql.Result, error)
}, userID uint, groupName string) (sql.Result, error) {
	query := database.ConvertPlaceholders(
		`INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by)
		 SELECT ?, g.id, 'rw', NOW(), 1, NOW(), 1
		 FROM groups g
		 WHERE g.name = ? AND g.valid_id = 1
		   AND NOT EXISTS (SELECT 1 FROM group_user gu WHERE gu.user_id = ? AND gu.group_id = g.id)`,
	)
	return db.Exec(query, int(userID), groupName, int(userID))
}

// SyncGroups makes the user's group memberships exactly groupNames:
// memberships absent from the list are deleted, listed groups (that
// exist and are active) are inserted. An empty list clears all
// memberships. This is the authoritative sync IdP flows rely on, so a
// group removed at the IdP (including "admin") is revoked locally.
func (r *UserRepository) SyncGroups(userID uint, groupNames []string) error {
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(database.ConvertPlaceholders(`DELETE FROM group_user WHERE user_id = ?`), int(userID)); err != nil {
		return fmt.Errorf("clear group memberships for user %d: %w", userID, err)
	}
	seen := make(map[string]bool, len(groupNames))
	for _, name := range groupNames {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if _, err := addUserToGroup(tx, userID, name); err != nil {
			// Unknown/inactive groups are skipped by the INSERT ... SELECT;
			// a real failure is logged but does not abort the sync, matching
			// the previous per-group behaviour.
			log.Printf("WARN: failed to add user %d to group %s: %v", userID, name, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit group sync for user %d: %w", userID, err)
	}
	return nil
}

// List retrieves all users (both active and inactive).
func (r *UserRepository) List() ([]*models.User, error) {
	query := database.ConvertPlaceholders(`
		SELECT id, login, pw, title, first_name, last_name,
		       valid_id, create_time, create_by, change_time, change_by
		FROM users
		ORDER BY last_name, first_name`)

	rows, err := r.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []*models.User
	for rows.Next() {
		var user models.User
		var title sql.NullString
		var password sql.NullString
		err := rows.Scan(
			&user.ID,
			&user.Login,
			&password,
			&title,
			&user.FirstName,
			&user.LastName,
			&user.ValidID,
			&user.CreateTime,
			&user.CreateBy,
			&user.ChangeTime,
			&user.ChangeBy,
		)
		if err != nil {
			return nil, err
		}

		// Handle nullable fields
		if title.Valid {
			user.Title = title.String
		}
		if password.Valid {
			user.Password = password.String
		}

		// Set derived fields
		// IsActive is now a method based on ValidID
		user.Role = "Agent"     // Default to Agent
		user.Email = user.Login // In OTRS, login can be email

		users = append(users, &user)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return users, nil
}

// Delete deletes a user by ID.
func (r *UserRepository) Delete(id uint) error {
	query := database.ConvertPlaceholders(`DELETE FROM users WHERE id = ?`)
	result, err := r.db.Exec(query, id)
	if err != nil {
		return err
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}

	if rowsAffected == 0 {
		return fmt.Errorf("user not found")
	}

	return nil
}
