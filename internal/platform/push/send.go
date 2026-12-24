package push

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/goatkit/goatflow/internal/platform/webhook"
)

const pushMaxAttempts = 3

// Test seams: the real sender signs and encrypts via webpush; tests stub
// these to drive status-code retries without a live push service.
var pushSendFunc = webpush.SendNotification
var pushSleep = time.Sleep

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

// pushRetryDelay returns how long to wait before the next attempt: the
// server's Retry-After when present (seconds, or an HTTP date), otherwise
// exponential backoff capped at 10s.
func pushRetryDelay(resp *http.Response, attempt int) time.Duration {
	if resp != nil {
		if v := strings.TrimSpace(resp.Header.Get("Retry-After")); v != "" {
			if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
				return time.Duration(secs) * time.Second
			}
			if when, err := http.ParseTime(v); err == nil {
				if d := time.Until(when); d > 0 {
					return d
				}
				return 0
			}
		}
	}
	d := 500 * time.Millisecond << attempt
	if d > 10*time.Second {
		d = 10 * time.Second
	}
	return d
}

// Send delivers a push notification to a single subscription, retrying
// transient 429/5xx responses (up to pushMaxAttempts) with backoff that
// honours Retry-After. 404/410 and other 4xx are final.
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
	opts := &webpush.Options{
		HTTPClient:      webhook.NewHTTPClient(10 * time.Second),
		Subscriber:      vapidContact,
		VAPIDPublicKey:  vapidPublicKey,
		VAPIDPrivateKey: vapidPrivateKey,
		TTL:             86400,
	}

	var lastErr error
	for attempt := range pushMaxAttempts {
		resp, err := pushSendFunc(payload, s, opts)
		if err != nil {
			return fmt.Errorf("webpush send: %w", err)
		}
		if resp.StatusCode == 404 || resp.StatusCode == 410 {
			_ = resp.Body.Close()
			return &SubscriptionExpiredError{Endpoint: sub.Endpoint, StatusCode: resp.StatusCode}
		}
		if resp.StatusCode >= 400 {
			retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
			delay := pushRetryDelay(resp, attempt)
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if !retryable {
				return fmt.Errorf("webpush returned HTTP %d for %s", resp.StatusCode, sub.Endpoint)
			}
			lastErr = fmt.Errorf("webpush returned HTTP %d for %s", resp.StatusCode, sub.Endpoint)
			if attempt+1 < pushMaxAttempts {
				pushSleep(delay)
				continue
			}
			return lastErr
		}
		_ = resp.Body.Close()
		return nil
	}
	return lastErr
}

// SubscriptionExpiredError indicates a subscription endpoint is no longer valid.
type SubscriptionExpiredError struct {
	Endpoint   string
	StatusCode int
}

func (e *SubscriptionExpiredError) Error() string {
	return fmt.Sprintf("push subscription expired (HTTP %d): %s", e.StatusCode, e.Endpoint)
}
