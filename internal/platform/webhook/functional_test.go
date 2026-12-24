package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSignMatchesIndependentHMAC(t *testing.T) {
	body := []byte(`{"event":"ticket.created"}`)
	got := Sign("s3cr3t", body)
	mac := hmac.New(sha256.New, []byte("s3cr3t"))
	mac.Write(body)
	require.Equal(t, "sha256="+hex.EncodeToString(mac.Sum(nil)), got)
	assert.NotEqual(t, got, Sign("other", body))
	assert.NotEqual(t, got, Sign("s3cr3t", []byte(`{"event":"x"}`)))
	assert.Equal(t, got, Sign("s3cr3t", body), "signing must be deterministic")
}

func TestBackoffDoublesAndCaps(t *testing.T) {
	assert.Equal(t, 30*time.Second, backoff(0))
	assert.Equal(t, 30*time.Second, backoff(1))
	assert.Equal(t, time.Minute, backoff(2))
	assert.Equal(t, 2*time.Minute, backoff(3))
	assert.Equal(t, 4*time.Minute, backoff(4))
	assert.Equal(t, time.Hour, backoff(20), "backoff must cap at one hour")
}

func TestNormalizeRejectsBadConfigsAndAppliesDefaults(t *testing.T) {
	known := func(e string) bool { return e == "ticket.created" || e == "ticket.updated" }
	base := func() *Webhook {
		return &Webhook{Name: " hook ", URL: " https://example.com/hook ", Events: []string{"ticket.created"}, TimeoutSeconds: 10}
	}
	w := base()
	require.NoError(t, w.Normalize(known))
	assert.Equal(t, "hook", w.Name)
	assert.Equal(t, "https://example.com/hook", w.URL)

	bad := []struct {
		name string
		mut  func(*Webhook)
		want string
	}{
		{"empty name", func(w *Webhook) { w.Name = "  " }, "name is required"},
		{"bad scheme", func(w *Webhook) { w.URL = "ftp://example.com" }, "absolute http"},
		{"relative url", func(w *Webhook) { w.URL = "/hook" }, "absolute http"},
		{"no events", func(w *Webhook) { w.Events = nil }, "at least one event"},
		{"unknown event", func(w *Webhook) { w.Events = []string{"nope"} }, `unknown event "nope"`},
		{"retry too high", func(w *Webhook) { w.RetryCount = 99 }, "retry_count"},
		{"retry negative", func(w *Webhook) { w.RetryCount = -1 }, "retry_count"},
		{"timeout zero", func(w *Webhook) { w.TimeoutSeconds = 0 }, "timeout_seconds"},
		{"timeout too high", func(w *Webhook) { w.TimeoutSeconds = 61 }, "timeout_seconds"},
		{"reserved header", func(w *Webhook) { w.Headers = map[string]string{"X-Webhook-Signature": "x"} }, "set by GoatFlow"},
		{"header with CRLF", func(w *Webhook) { w.Headers = map[string]string{"X-Custom": "a\r\nB: evil"} }, "control character"},
		{"loopback url", func(w *Webhook) { w.URL = "http://127.0.0.1/hook" }, "loopback"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(AllowPrivateTargetsEnv, "")
			w := base()
			tc.mut(w)
			err := w.Normalize(known)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}

	// Duplicate events are deduplicated, order preserved.
	w = base()
	w.Events = []string{"ticket.created", "ticket.created", "ticket.updated"}
	require.NoError(t, w.Normalize(known))
	assert.Equal(t, []string{"ticket.created", "ticket.updated"}, w.Events)

	// Opt-in env allows internal targets again.
	t.Setenv(AllowPrivateTargetsEnv, "true")
	w = base()
	w.URL = "http://127.0.0.1:8080/hook"
	require.NoError(t, w.Normalize(known))
	assert.True(t, AllowPrivateTargets())
	t.Setenv(AllowPrivateTargetsEnv, "banana")
	assert.False(t, AllowPrivateTargets())
}

func TestCheckTargetHostSSRF(t *testing.T) {
	t.Setenv(AllowPrivateTargetsEnv, "")
	for _, h := range []string{"127.0.0.1", "10.1.2.3", "192.168.1.1", "169.254.169.254", "localhost", "api.localhost", "[::1]"} {
		host := strings.Trim(h, "[]")
		require.Error(t, CheckTargetHost(host), host)
	}
	assert.NoError(t, CheckTargetHost("example.com"))
	assert.NoError(t, CheckTargetHost("203.0.113.5"))
	assert.NoError(t, CheckTargetHost("8.8.8.8"))
	t.Setenv(AllowPrivateTargetsEnv, "1")
	assert.NoError(t, CheckTargetHost("127.0.0.1"))
}

func TestValidateSecretBounds(t *testing.T) {
	assert.NoError(t, ValidateSecret(""))
	assert.Error(t, ValidateSecret("short"))
	assert.NoError(t, ValidateSecret(strings.Repeat("x", 16)))
	assert.NoError(t, ValidateSecret(strings.Repeat("x", 512)))
	assert.Error(t, ValidateSecret(strings.Repeat("x", 513)))
}

func TestSecretAndHeaderEncryptionRoundTrip(t *testing.T) {
	enc, hint, err := encryptSecret("my-signing-secret-123")
	require.NoError(t, err)
	assert.NotContains(t, string(enc), "my-signing-secret", "stored form must be ciphertext")
	assert.NotContains(t, hint.(string), "my-signing-secret")
	got, err := decryptSecret(enc)
	require.NoError(t, err)
	assert.Equal(t, "my-signing-secret-123", got)
	_, err = decryptSecret([]byte("garbage"))
	assert.Error(t, err)
	// Empty secret round-trips as nil.
	enc2, _, err := encryptSecret("")
	require.NoError(t, err)
	assert.Nil(t, enc2)

	encH, hints, err := encryptHeaders(map[string]string{"X-Team": "blue"})
	require.NoError(t, err)
	assert.NotContains(t, string(encH.([]byte)), "blue")
	assert.Contains(t, fmtSprint(hints), "X-Team")
	back, err := decryptHeaders(encH.([]byte))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"X-Team": "blue"}, back)
	empty, err := decryptHeaders(nil)
	require.NoError(t, err)
	assert.Empty(t, empty)
	assert.Equal(t, "", headerHint("short"), "values under 12 chars show no hint at all")
	assert.Equal(t, "wxyz", headerHint("abcdefghwxyz"), "hint is exactly the last four characters")
}

// post must deliver 2xx with signature + event headers, treat 5xx/429 as
// failures with the status recorded, and transport errors as failures.
func TestPostSuccessFailureAndTransportError(t *testing.T) {
	type seen struct{ sig, event, body, ua, custom string }
	var got seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = seen{sig: r.Header.Get(SignatureHeader), event: r.Header.Get(EventHeader), body: string(b), ua: r.Header.Get("User-Agent"), custom: r.Header.Get("X-Custom")}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("accepted"))
	}))
	defer srv.Close()

	d := &Dispatcher{client: srv.Client()}
	hook := &Webhook{ID: 5, URL: srv.URL, TimeoutSeconds: 5, Headers: map[string]string{"X-Custom": "yes"}}
	del := &Delivery{ID: 9, Event: "ticket.created", Payload: `{"id":1}`}
	res := d.post(context.Background(), hook, "secret-123", del, false)
	require.Equal(t, StatusDelivered, res.status)
	require.NotNil(t, res.statusCode)
	assert.Equal(t, 201, *res.statusCode)
	assert.Equal(t, "accepted", res.response)
	assert.Equal(t, Sign("secret-123", []byte(`{"id":1}`)), got.sig)
	assert.Equal(t, "ticket.created", got.event)
	assert.Equal(t, UserAgent, got.ua)
	assert.Equal(t, "yes", got.custom)

	// 500 and 429 are failures carrying the status code.
	for _, code := range []int{500, 429} {
		bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) }))
		res := d.post(context.Background(), &Webhook{ID: 6, URL: bad.URL, TimeoutSeconds: 5}, "s", del, false)
		require.Equal(t, StatusFailed, res.status, "code %d", code)
		assert.Equal(t, code, *res.statusCode)
		assert.Contains(t, res.errMsg, "HTTP "+strconv.Itoa(code))
		bad.Close()
	}

	// Connection refused (server closed) is a failure, not a panic.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	res = d.post(context.Background(), &Webhook{ID: 7, URL: deadURL, TimeoutSeconds: 5}, "s", del, false)
	assert.Equal(t, StatusFailed, res.status)
	assert.NotEmpty(t, res.errMsg)
	assert.Nil(t, res.statusCode)

	// A malformed URL fails before any request.
	res = d.post(context.Background(), &Webhook{ID: 8, URL: "://nope", TimeoutSeconds: 5}, "s", del, false)
	assert.Equal(t, StatusFailed, res.status)
}

func TestPostSSRFErrorIsPermanent(t *testing.T) {
	// A client whose dialer refuses internal addresses surfaces a
	// BlockedTargetError; post must flag it permanent so it is not retried.
	d := &Dispatcher{client: newHTTPClient(fakeResolver{"internal.example": {mustAddr("10.0.0.9")}})}
	res := d.post(context.Background(), &Webhook{ID: 1, URL: "http://internal.example/hook", TimeoutSeconds: 5}, "s", &Delivery{ID: 1, Payload: "{}"}, false)
	assert.Equal(t, StatusFailed, res.status)
	assert.True(t, res.permanent, "SSRF block must be permanent: %v", res)
}

func fmtSprint(v interface{}) string {
	switch s := v.(type) {
	case string:
		return s
	default:
		return ""
	}
}

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

func TestMarshalEnvelopeAndTruncate(t *testing.T) {
	s, err := marshalEnvelope("ticket.created", time.Unix(1700000000, 0).UTC(), map[string]string{"id": "1"})
	require.NoError(t, err)
	assert.Contains(t, s, `"event":"ticket.created"`)
	assert.Contains(t, s, `"data":{"id":"1"}`)
	_, err = marshalEnvelope("x", time.Now(), func() {})
	require.Error(t, err, "unmarshalable data must error")
	assert.Equal(t, "abc", truncate("abc", 10))
	assert.Equal(t, "abcd", truncate("abcdefgh", 4))
	assert.True(t, errors.Is(ErrNotFound, ErrNotFound))
	assert.Equal(t, "not found", ErrNotFound.Error())
}
