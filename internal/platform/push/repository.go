package push

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// ErrSubscriptionOwnedByOther is returned when an endpoint is already
// subscribed by a different user. The endpoint is globally unique, so a
// blind upsert would silently transfer the subscription (and its push
// notifications) to whoever subscribes second.
var ErrSubscriptionOwnedByOther = errors.New("push subscription endpoint already registered by another user")

// SaveSubscription stores or updates a push subscription. An endpoint
// already owned by another user is rejected instead of reassigned.
func SaveSubscription(ctx context.Context, db *sql.DB, userID int, userType, endpoint, p256dh, auth string) error {
	endpoint = strings.TrimSpace(endpoint)
	if err := ValidateEndpoint(endpoint); err != nil {
		return err
	}
	var ownerID int
	var ownerType string
	err := db.QueryRowContext(ctx, database.ConvertPlaceholders(
		`SELECT user_id, user_type FROM gk_push_subscription WHERE endpoint = ?`), endpoint).Scan(&ownerID, &ownerType)
	switch {
	case err == nil:
		if ownerID != userID || ownerType != userType {
			return ErrSubscriptionOwnedByOther
		}
		// Same owner refreshing keys: only touch the caller's own row.
		if _, err := db.ExecContext(ctx, database.ConvertPlaceholders(
			`UPDATE gk_push_subscription SET p256dh = ?, auth = ?, created_at = ? WHERE endpoint = ? AND user_id = ? AND user_type = ?`),
			p256dh, auth, time.Now().UTC(), endpoint, userID, userType); err != nil {
			return fmt.Errorf("save push subscription: %w", err)
		}
		return nil
	case errors.Is(err, sql.ErrNoRows):
		// No existing row: insert. A concurrent first subscription can
		// still race past the SELECT; re-check ownership on a unique
		// violation instead of transferring the row.
		_, err := db.ExecContext(ctx, database.ConvertPlaceholders(
			`INSERT INTO gk_push_subscription (user_id, user_type, endpoint, p256dh, auth, created_at) VALUES (?, ?, ?, ?, ?, ?)`),
			userID, userType, endpoint, p256dh, auth, time.Now().UTC())
		if err != nil {
			if reErr := db.QueryRowContext(ctx, database.ConvertPlaceholders(
				`SELECT user_id, user_type FROM gk_push_subscription WHERE endpoint = ?`), endpoint).Scan(&ownerID, &ownerType); reErr == nil {
				if ownerID != userID || ownerType != userType {
					return ErrSubscriptionOwnedByOther
				}
				if _, uErr := db.ExecContext(ctx, database.ConvertPlaceholders(
					`UPDATE gk_push_subscription SET p256dh = ?, auth = ?, created_at = ? WHERE endpoint = ? AND user_id = ? AND user_type = ?`),
					p256dh, auth, time.Now().UTC(), endpoint, userID, userType); uErr != nil {
					return fmt.Errorf("save push subscription: %w", uErr)
				}
				return nil
			}
			return fmt.Errorf("save push subscription: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("save push subscription: %w", err)
	}
}

// DeleteSubscriptionByEndpoint removes a push subscription by endpoint URL.
func DeleteSubscriptionByEndpoint(ctx context.Context, db *sql.DB, endpoint string) error {
	endpoint = strings.TrimSpace(endpoint)
	_, err := db.ExecContext(ctx, database.ConvertPlaceholders(`DELETE FROM gk_push_subscription WHERE endpoint = ?`), endpoint)
	if err != nil {
		return fmt.Errorf("delete push subscription: %w", err)
	}
	return nil
}

// DeleteUserSubscription removes the caller's own push subscription for an
// endpoint. A subscription owned by another user is left untouched.
func DeleteUserSubscription(ctx context.Context, db *sql.DB, userID int, userType, endpoint string) error {
	endpoint = strings.TrimSpace(endpoint)
	_, err := db.ExecContext(ctx, database.ConvertPlaceholders(
		`DELETE FROM gk_push_subscription WHERE endpoint = ? AND user_id = ? AND user_type = ?`),
		endpoint, userID, userType)
	if err != nil {
		return fmt.Errorf("delete push subscription: %w", err)
	}
	return nil
}

// GetSubscriptionsForUser returns all push subscriptions for a specific user.
func GetSubscriptionsForUser(ctx context.Context, db *sql.DB, userID int, userType string) ([]Subscription, error) {
	rows, err := db.QueryContext(ctx,
		database.ConvertPlaceholders(`SELECT endpoint, p256dh, auth FROM gk_push_subscription WHERE user_id = ? AND user_type = ?`),
		userID, userType)
	if err != nil {
		return nil, fmt.Errorf("get push subscriptions: %w", err)
	}
	defer rows.Close()

	var subs []Subscription
	for rows.Next() {
		var s Subscription
		if err := rows.Scan(&s.Endpoint, &s.P256dh, &s.Auth); err != nil {
			return nil, fmt.Errorf("scan push subscription: %w", err)
		}
		subs = append(subs, s)
	}
	return subs, rows.Err()
}

// GetSubscriptionsForUsers returns push subscriptions for multiple users.
func GetSubscriptionsForUsers(ctx context.Context, db *sql.DB, userIDs []int, userType string) ([]Subscription, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}

	placeholders := make([]string, len(userIDs))
	args := make([]any, 0, len(userIDs)+1)
	for i, id := range userIDs {
		placeholders[i] = "?"
		args = append(args, id)
	}
	args = append(args, userType)

	query := fmt.Sprintf(
		`SELECT endpoint, p256dh, auth FROM gk_push_subscription WHERE user_id IN (%s) AND user_type = ?`,
		strings.Join(placeholders, ",")) //nolint:gk-sql-sprintf // internal schema identifier; values bound via ?

	rows, err := db.QueryContext(ctx, database.ConvertPlaceholders(query), args...)
	if err != nil {
		return nil, fmt.Errorf("get push subscriptions for users: %w", err)
	}
	defer rows.Close()

	var subs []Subscription
	for rows.Next() {
		var s Subscription
		if err := rows.Scan(&s.Endpoint, &s.P256dh, &s.Auth); err != nil {
			return nil, fmt.Errorf("scan push subscription: %w", err)
		}
		subs = append(subs, s)
	}
	return subs, rows.Err()
}
