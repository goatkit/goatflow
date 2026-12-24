package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"log"
	"time"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// systemUserLogin is the login of the dedicated system user used as
// create_by/change_by for customer-originated writes. Customers are rows in
// customer_user, not users, so their actions cannot be attributed to a
// customer_user id (article and ticket_history carry FKs to users). The
// system user is a real users row, so history shows a distinct actor rather
// than the admin (id 1).
const systemUserLogin = "system"

// resolveCustomerSystemUserID returns the id of the dedicated system user,
// creating the row on first use. Falls back to the lowest valid user id, then
// 1 (only when the users table is effectively empty).
func resolveCustomerSystemUserID(ctx context.Context, db *sql.DB) int {
	if db == nil {
		return 1
	}
	var id int
	err := db.QueryRowContext(ctx, database.ConvertPlaceholders(
		`SELECT id FROM users WHERE login = ? AND valid_id = 1 ORDER BY id LIMIT 1`), systemUserLogin).Scan(&id)
	if err == nil && id > 0 {
		return id
	}
	if !errors.Is(err, sql.ErrNoRows) {
		log.Printf("resolveCustomerSystemUserID: lookup failed: %v", err)
	}

	// First use: create the system row. create_by/change_by point at user 1
	// (bootstrap only — this is a seed row, not an attribution of customer
	// actions to the admin). The password is a random, unusable secret: the
	// account must never authenticate.
	var pw [16]byte
	if _, randErr := rand.Read(pw[:]); randErr != nil {
		log.Printf("resolveCustomerSystemUserID: random password failed: %v", randErr)
		return fallbackUserID(ctx, db)
	}
	now := time.Now().UTC()
	if _, insErr := db.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO users (login, pw, first_name, last_name, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, ?, 'System', 'User', 1, ?, 1, ?, 1)`), systemUserLogin, hex.EncodeToString(pw[:]), now, now); insErr != nil {
		// Concurrent creation (unique login) or other failure: re-select.
		if id2 := queryUserID(ctx, db, `SELECT id FROM users WHERE login = ? AND valid_id = 1 ORDER BY id LIMIT 1`, systemUserLogin); id2 > 0 {
			return id2
		}
		log.Printf("resolveCustomerSystemUserID: create failed: %v", insErr)
		return fallbackUserID(ctx, db)
	}
	if id2 := queryUserID(ctx, db, `SELECT id FROM users WHERE login = ? AND valid_id = 1 ORDER BY id LIMIT 1`, systemUserLogin); id2 > 0 {
		return id2
	}
	return fallbackUserID(ctx, db)
}

func queryUserID(ctx context.Context, db *sql.DB, query string, args ...any) int {
	var id int
	if err := db.QueryRowContext(ctx, database.ConvertPlaceholders(query), args...).Scan(&id); err == nil && id > 0 {
		return id
	}
	return 0
}

func fallbackUserID(ctx context.Context, db *sql.DB) int {
	if id := queryUserID(ctx, db, `SELECT id FROM users WHERE valid_id = 1 ORDER BY id LIMIT 1`); id > 0 {
		return id
	}
	return 1
}
