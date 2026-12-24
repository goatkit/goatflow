package push

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

func fakeResp(status int, headers map[string]string) *http.Response {
	h := http.Header{}
	for k, v := range headers {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(""))}
}

func TestSendRetries500Then200(t *testing.T) {
	t.Setenv("GOATFLOW_WEBHOOK_ALLOW_PRIVATE_TARGETS", "true")
	oldSend, oldSleep := pushSendFunc, pushSleep
	defer func() { pushSendFunc, pushSleep = oldSend, oldSleep }()

	attempts := 0
	pushSendFunc = func([]byte, *webpush.Subscription, *webpush.Options) (*http.Response, error) {
		attempts++
		if attempts == 1 {
			return fakeResp(500, map[string]string{"Retry-After": "0"}), nil
		}
		return fakeResp(200, nil), nil
	}
	var slept []time.Duration
	pushSleep = func(d time.Duration) { slept = append(slept, d) }

	if err := Send(Subscription{Endpoint: "https://push.example.com/sub/1"}, []byte("{}"), "pub", "priv", "mailto:a@b.c"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if attempts != 2 {
		t.Errorf("attempts = %d, want 2", attempts)
	}
	if len(slept) != 1 || slept[0] != 0 {
		t.Errorf("sleeps = %v, want [0] (Retry-After honoured)", slept)
	}
}

func TestSendDoesNotRetry404(t *testing.T) {
	t.Setenv("GOATFLOW_WEBHOOK_ALLOW_PRIVATE_TARGETS", "true")
	oldSend, oldSleep := pushSendFunc, pushSleep
	defer func() { pushSendFunc, pushSleep = oldSend, oldSleep }()

	attempts := 0
	pushSendFunc = func([]byte, *webpush.Subscription, *webpush.Options) (*http.Response, error) {
		attempts++
		return fakeResp(410, nil), nil
	}
	pushSleep = func(time.Duration) { t.Error("pushSleep called for a final status") }

	err := Send(Subscription{Endpoint: "https://push.example.com/sub/1"}, []byte("{}"), "pub", "priv", "mailto:a@b.c")
	var expired *SubscriptionExpiredError
	if err == nil || !strings.Contains(err.Error(), "410") {
		t.Fatalf("err = %v, want expired 410", err)
	}
	_ = expired
	if attempts != 1 {
		t.Errorf("attempts = %d, want 1", attempts)
	}
}

func TestPushRetryDelayRetryAfter(t *testing.T) {
	resp := fakeResp(429, map[string]string{"Retry-After": "3"})
	if d := pushRetryDelay(resp, 0); d != 3*time.Second {
		t.Errorf("Retry-After delay = %v, want 3s", d)
	}
	if d := pushRetryDelay(fakeResp(500, nil), 1); d != time.Second {
		t.Errorf("backoff attempt 1 = %v, want 1s", d)
	}
}
