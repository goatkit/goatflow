package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/goatkit/goatflow/internal/platform/database"
	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
)

// DatabaseAuthProvider provides authentication against the database.
type DatabaseAuthProvider struct {
	userRepo UserLookup
	db       *sql.DB
}

// Statements that store an upgraded hash. The old hash is part of the WHERE
// clause so a password changed concurrently is never overwritten.
const (
	upgradeAgentHashSQL    = "UPDATE users SET pw = ?, change_time = CURRENT_TIMESTAMP WHERE id = ? AND pw = ?"
	upgradeCustomerHashSQL = "UPDATE customer_user SET pw = ?, change_time = CURRENT_TIMESTAMP WHERE id = ? AND pw = ?"
)

func NewDatabaseAuthProvider(db *sql.DB, userRepo UserLookup) *DatabaseAuthProvider {
	return &DatabaseAuthProvider{
		userRepo: userRepo,
		db:       db,
	}
}

// Authenticate authenticates a user against the database.
func (p *DatabaseAuthProvider) Authenticate(ctx context.Context, username, password string) (*platformmodels.User, error) {
	if p.userRepo == nil {
		return nil, ErrAuthBackendFailed
	}
	// Hash policy (PASSWORD_HASH_TYPE, MIGRATE_PASSWORD_HASHES) is read per
	// login, like every other path that builds a PasswordHasher.
	hasher := NewPasswordHasher()

	// Try to find user by login or email
	var user *platformmodels.User
	var err error
	isCustomer := false

	// In OTRS, agents use login (which can contain @), not separate email field
	// Always try GetByLogin first for agents
	user, err = p.userRepo.GetByLogin(username)

	// If agent lookup fails, try customer_user table
	if err != nil {
		user, err = p.authenticateCustomerUser(ctx, hasher, username, password)
		if err != nil {
			return nil, ErrUserNotFound
		}
		isCustomer = true
	}

	// Check if user is active (valid_id = 1 in OTRS)
	if !user.IsActive() {
		return nil, ErrUserDisabled
	}

	// Verify password: bcrypt, salted sha256 and OTRS sha2 are all accepted
	if !isCustomer {
		if !hasher.VerifyPassword(password, user.Password) {
			return nil, ErrInvalidCredentials
		}
		p.upgradeHash(ctx, hasher, upgradeAgentHashSQL, int64(user.ID), password, user.Password) // #nosec G115 -- user.ID is a users.id auto-increment key read from the DB, far below MaxInt64
	}

	// Clear password from user object before returning
	user.Password = ""

	return user, nil
}

// GetUser retrieves user details by username or email.
func (p *DatabaseAuthProvider) GetUser(ctx context.Context, identifier string) (*platformmodels.User, error) {
	if p.userRepo == nil {
		return nil, ErrAuthBackendFailed
	}
	var user *platformmodels.User
	var err error

	// Check if identifier looks like an email
	if strings.Contains(identifier, "@") {
		user, err = p.userRepo.GetByEmail(identifier)
	} else {
		user, err = p.userRepo.GetByLogin(identifier)
	}

	if err != nil {
		// Try the other method if the first fails
		if strings.Contains(identifier, "@") {
			return nil, ErrUserNotFound
		}
		user, err = p.userRepo.GetByEmail(identifier)
		if err != nil {
			return nil, ErrUserNotFound
		}
	}

	// Clear password before returning
	user.Password = ""

	return user, nil
}

// ValidateToken validates a session token (for future implementation).
func (p *DatabaseAuthProvider) ValidateToken(ctx context.Context, token string) (*platformmodels.User, error) {
	// TODO: Implement token validation when we add session management
	// For now, return not implemented
	return nil, ErrAuthBackendFailed
}

// Name returns the name of this auth provider.
func (p *DatabaseAuthProvider) Name() string {
	return "Database"
}

// Priority returns the priority of this provider.
func (p *DatabaseAuthProvider) Priority() int {
	return 10 // Default priority for database auth
}

// authenticateCustomerUser authenticates a customer user from the customer_user table.
func (p *DatabaseAuthProvider) authenticateCustomerUser(ctx context.Context, hasher *PasswordHasher, username, password string) (*platformmodels.User, error) {
	if p.db == nil {
		return nil, ErrUserNotFound
	}
	// Query customer_user table - allow login by username OR email
	var login, email, customerID, firstName, lastName, pw string
	var validID int
	var id int64

	query := `
		SELECT id, login, email, customer_id, first_name, last_name, pw, valid_id
		FROM customer_user
		WHERE login = ? OR email = ?
	`

	err := p.db.QueryRowContext(ctx, database.ConvertPlaceholders(query), username, username).Scan(
		&id, &login, &email, &customerID, &firstName, &lastName, &pw, &validID,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("customer user lookup failed: %w", err)
	}

	// Check if customer is active
	if validID != 1 {
		return nil, ErrUserDisabled
	}

	// Verify password
	if !hasher.VerifyPassword(password, pw) {
		return nil, ErrInvalidCredentials
	}
	p.upgradeHash(ctx, hasher, upgradeCustomerHashSQL, id, password, pw)

	// Convert to models.User format
	user := &platformmodels.User{
		ID:        uint(id), // #nosec G115 -- customer_user.id auto-increment key, never negative
		Login:     login,
		Email:     email,
		FirstName: firstName,
		LastName:  lastName,
		ValidID:   validID,
		Role:      "Customer", // Customer users have Customer role
		Password:  "",         // Clear password
	}

	return user, nil
}

// upgradeHash rewrites a just-verified password in the configured hash format
// when MIGRATE_PASSWORD_HASHES is enabled and the stored hash uses another
// format. Best effort: a failure is logged and never fails the login.
func (p *DatabaseAuthProvider) upgradeHash(ctx context.Context, hasher *PasswordHasher, stmt string, id int64, password, storedHash string) {
	newHash, migrate, err := hasher.MigratePasswordHash(password, storedHash)
	switch {
	case err != nil:
	case !migrate:
		return
	case p.db == nil:
		err = errors.New("no database")
	default:
		_, err = p.db.ExecContext(ctx, database.ConvertPlaceholders(stmt), newHash, id, storedHash)
	}
	if err != nil {
		log.Printf("auth: password hash upgrade failed (%s, id=%d): %v", stmt, id, err)
	}
}

// Register database provider factory.
func init() {
	_ = RegisterProvider("database", func(deps ProviderDependencies) (AuthProvider, error) {
		if deps.DB == nil {
			return nil, errors.New("db required for database auth provider")
		}
		userRepo := deps.UserRepo
		if userRepo == nil {
			userRepo = getUserRepo(deps.DB)
		}
		return NewDatabaseAuthProvider(deps.DB, userRepo), nil
	})
}
