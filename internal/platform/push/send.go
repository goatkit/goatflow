package push

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/goatkit/goatflow/internal/platform/webhook"
)

// Subscription represents a Web Push subscription.
type Subscription struct {
	Endpoint string
	P256dh   string
	Auth     string
}

// ValidateEndpoint ensures a push subscription endpoint uses HTTPS and does
// not target a private, loopback, link-local, or internal host.
func ValidateEndpoint(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("push endpoint is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("invalid push endpoint URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("push endpoint must use https")
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("push endpoint missing host")
	}
	if err := webhook.CheckTargetHost(host); err != nil {
		return fmt.Errorf("blocked push endpoint host: %w", err)
	}
	return nil
}

// Send delivers a push notification to a single subscription.
func Send(sub Subscription, payload []byte, vapidPublicKey, vapidPrivateKey, vapidContact string) error {
	if err := ValidateEndpoint(sub.Endpoint); err != nil {
		return err
	}

	s := &webpush.Subscription{
		Endpoint: sub.Endpoint,
		Keys: webpush.Keys{
			P256dh: sub.P256dh,
			Auth:   sub.Auth,
		},
	}

	resp, err := webpush.SendNotification(payload, s, &webpush.Options{
		HTTPClient:      webhook.NewHTTPClient(10 * time.Second),
		Subscriber:      vapidContact,
		VAPIDPublicKey:  vapidPublicKey,
		VAPIDPrivateKey: vapidPrivateKey,
		TTL:             86400,
	})
	if err != nil {
		return fmt.Errorf("webpush send: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == 404 || resp.StatusCode == 410 {
		return &SubscriptionExpiredError{Endpoint: sub.Endpoint, StatusCode: resp.StatusCode}
	}

	if resp.StatusCode >= 400 {
		return fmt.Errorf("webpush returned HTTP %d for %s", resp.StatusCode, sub.Endpoint)
	}

	return nil
}

// SubscriptionExpiredError indicates a subscription endpoint is no longer valid.
type SubscriptionExpiredError struct {
	Endpoint   string
	StatusCode int
}

func (e *SubscriptionExpiredError) Error() string {
	return fmt.Sprintf("push subscription expired (HTTP %d): %s", e.StatusCode, e.Endpoint)
}
