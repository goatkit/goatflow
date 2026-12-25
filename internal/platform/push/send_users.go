package push

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
)

// SendToUsers delivers a push notification to every push subscription
// owned by the given agent user IDs. Expired subscriptions (404/410 from
// the push service) are pruned. Individual send failures are logged and
// do not stop delivery to the remaining subscriptions, nor do they make
// the call fail: the return value is the number of subscriptions the
// payload was successfully delivered to. When VAPID keys are not
// configured push is disabled and SendToUsers returns (0, nil), so
// callers (e.g. calendar reminders) fall back to email alone.
func SendToUsers(ctx context.Context, db *sql.DB, userIDs []int, title, body, url string, cfg PushConfig) (int, error) {
	if len(userIDs) == 0 || cfg.VAPIDPublicKey == "" || cfg.VAPIDPrivateKey == "" {
		return 0, nil
	}
	subs, err := GetSubscriptionsForUsers(ctx, db, userIDs, "agent")
	if err != nil {
		return 0, err
	}
	if len(subs) == 0 {
		return 0, nil
	}
	payload, err := json.Marshal(map[string]string{
		"title": title,
		"body":  body,
		"url":   url,
		"tag":   "goatflow-notification",
	})
	if err != nil {
		return 0, err
	}
	delivered := 0
	for _, sub := range subs {
		if err := Send(sub, payload, cfg.VAPIDPublicKey, cfg.VAPIDPrivateKey, cfg.VAPIDContact); err != nil {
			var expired *SubscriptionExpiredError
			if errors.As(err, &expired) {
				if delErr := DeleteSubscriptionByEndpoint(ctx, db, sub.Endpoint); delErr != nil {
					log.Printf("push: failed to remove stale subscription %s: %v", sub.Endpoint, delErr)
				}
				continue
			}
			log.Printf("push: failed to send to %s: %v", sub.Endpoint, err)
			continue
		}
		delivered++
	}
	return delivered, nil
}
