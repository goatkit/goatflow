package push

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/notifications"
)

func TestPushRetryDelayCapsRetryAfterAndHandlesFormats(t *testing.T) {
	// Huge Retry-After seconds must be capped at maxPushRetryDelay (never stall worker or overflow).
	assert.Equal(t, maxPushRetryDelay, pushRetryDelay(fakeResp(429, map[string]string{"Retry-After": "86400"}), 0))
	assert.Equal(t, maxPushRetryDelay, pushRetryDelay(fakeResp(429, map[string]string{"Retry-After": "999999999999"}), 0))

	// Far-future HTTP date must be capped at maxPushRetryDelay.
	future := time.Now().UTC().Add(24 * time.Hour).Format(http.TimeFormat)
	assert.Equal(t, maxPushRetryDelay, pushRetryDelay(fakeResp(429, map[string]string{"Retry-After": future}), 0))

	// Past HTTP date yields 0 delay.
	past := time.Now().UTC().Add(-10 * time.Minute).Format(http.TimeFormat)
	assert.Equal(t, time.Duration(0), pushRetryDelay(fakeResp(429, map[string]string{"Retry-After": past}), 0))

	// Unparseable or negative Retry-After falls back to exponential backoff, capped at maxPushRetryDelay.
	assert.Equal(t, 500*time.Millisecond, pushRetryDelay(fakeResp(503, map[string]string{"Retry-After": "garbage"}), 0))
	assert.Equal(t, 500*time.Millisecond, pushRetryDelay(fakeResp(503, map[string]string{"Retry-After": "-5"}), 0))
	assert.Equal(t, maxPushRetryDelay, pushRetryDelay(nil, 10))
}

func TestSendRejectsRedirectsAndNonRetryableErrors(t *testing.T) {
	t.Setenv("GOATFLOW_WEBHOOK_ALLOW_PRIVATE_TARGETS", "true")

	// 3xx redirect must fail (never silently report delivery success) and must not retry.
	t.Run("302 redirect fails without retry", func(t *testing.T) {
		attempts := 0
		stubPushSend(t, func([]byte, *webpush.Subscription, *webpush.Options) (*http.Response, error) {
			attempts++
			return fakeResp(http.StatusFound, map[string]string{"Location": "https://other.example.com/"}), nil
		})
		err := Send(Subscription{Endpoint: "https://push.example.com/sub/redir"}, []byte("{}"), "pub", "priv", "mailto:a@b.c")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "302")
		assert.Equal(t, 1, attempts)
	})

	// 400 Bad Request is final (no retries).
	t.Run("400 fails without retry", func(t *testing.T) {
		attempts := 0
		stubPushSend(t, func([]byte, *webpush.Subscription, *webpush.Options) (*http.Response, error) {
			attempts++
			return fakeResp(http.StatusBadRequest, nil), nil
		})
		err := Send(Subscription{Endpoint: "https://push.example.com/sub/400"}, []byte("{}"), "pub", "priv", "mailto:a@b.c")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "400")
		assert.Equal(t, 1, attempts)
	})

	// 429 exhausts all pushMaxAttempts retries and returns an error.
	t.Run("429 exhausts retries", func(t *testing.T) {
		attempts := 0
		stubPushSend(t, func([]byte, *webpush.Subscription, *webpush.Options) (*http.Response, error) {
			attempts++
			return fakeResp(http.StatusTooManyRequests, map[string]string{"Retry-After": "0"}), nil
		})
		err := Send(Subscription{Endpoint: "https://push.example.com/sub/429"}, []byte("{}"), "pub", "priv", "mailto:a@b.c")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "429")
		assert.Equal(t, pushMaxAttempts, attempts)
	})

	// Transport error propagates immediately without retry.
	t.Run("transport error", func(t *testing.T) {
		attempts := 0
		stubPushSend(t, func([]byte, *webpush.Subscription, *webpush.Options) (*http.Response, error) {
			attempts++
			return nil, errors.New("dial timeout")
		})
		err := Send(Subscription{Endpoint: "https://push.example.com/sub/net"}, []byte("{}"), "pub", "priv", "mailto:a@b.c")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "dial timeout")
		assert.Equal(t, 1, attempts)
	})

	// Leading/trailing whitespace on endpoint is trimmed before sending.
	t.Run("trims endpoint whitespace before send", func(t *testing.T) {
		var sentEndpoint string
		stubPushSend(t, func(_ []byte, s *webpush.Subscription, _ *webpush.Options) (*http.Response, error) {
			sentEndpoint = s.Endpoint
			return okResp(), nil
		})
		err := Send(Subscription{Endpoint: "  https://push.example.com/sub/trimmed  "}, []byte("{}"), "pub", "priv", "mailto:a@b.c")
		require.NoError(t, err)
		assert.Equal(t, "https://push.example.com/sub/trimmed", sentEndpoint)
	})

	// Invalid endpoints fail before calling pushSendFunc.
	for _, bad := range []string{"", "http://push.example.com/sub", "https:///nohost"} {
		stubPushSend(t, func([]byte, *webpush.Subscription, *webpush.Options) (*http.Response, error) {
			t.Fatalf("pushSendFunc must not be called for invalid endpoint %q", bad)
			return nil, nil
		})
		require.Error(t, Send(Subscription{Endpoint: bad}, []byte("{}"), "pub", "priv", "mailto:a@b.c"))
	}
}

func TestSaveSubscriptionTrimsWhitespaceBeforeOwnershipCheck(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	// User 2 submits User 1's endpoint padded with whitespace; the lookup MUST
	// query the trimmed canonical URL and reject with ErrSubscriptionOwnedByOther.
	mock.ExpectQuery("SELECT user_id, user_type FROM gk_push_subscription").
		WithArgs("https://push.example.com/sub1").
		WillReturnRows(sqlmock.NewRows([]string{"user_id", "user_type"}).AddRow(1, "agent"))

	err = SaveSubscription(context.Background(), db, 2, "agent", "  https://push.example.com/sub1 \t", "p", "a")
	require.ErrorIs(t, err, ErrSubscriptionOwnedByOther)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSaveSubscriptionConcurrentInsertRaceRechecksOwner(t *testing.T) {
	t.Run("raced insert owned by other user is rejected", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()

		mock.ExpectQuery("SELECT user_id, user_type FROM gk_push_subscription").
			WithArgs("https://push.example.com/race1").
			WillReturnError(sql.ErrNoRows)
		mock.ExpectExec("INSERT INTO gk_push_subscription").
			WillReturnError(errors.New("duplicate key"))
		mock.ExpectQuery("SELECT user_id, user_type FROM gk_push_subscription").
			WithArgs("https://push.example.com/race1").
			WillReturnRows(sqlmock.NewRows([]string{"user_id", "user_type"}).AddRow(99, "agent"))

		err = SaveSubscription(context.Background(), db, 2, "agent", "https://push.example.com/race1", "p", "a")
		require.ErrorIs(t, err, ErrSubscriptionOwnedByOther)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("raced insert owned by same user updates keys", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()

		mock.ExpectQuery("SELECT user_id, user_type FROM gk_push_subscription").
			WithArgs("https://push.example.com/race2").
			WillReturnError(sql.ErrNoRows)
		mock.ExpectExec("INSERT INTO gk_push_subscription").
			WillReturnError(errors.New("duplicate key"))
		mock.ExpectQuery("SELECT user_id, user_type FROM gk_push_subscription").
			WithArgs("https://push.example.com/race2").
			WillReturnRows(sqlmock.NewRows([]string{"user_id", "user_type"}).AddRow(2, "agent"))
		mock.ExpectExec("UPDATE gk_push_subscription").
			WithArgs("p2", "a2", sqlmock.AnyArg(), "https://push.example.com/race2", 2, "agent").
			WillReturnResult(sqlmock.NewResult(0, 1))

		require.NoError(t, SaveSubscription(context.Background(), db, 2, "agent", "https://push.example.com/race2", "p2", "a2"))
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestDeleteUserSubscriptionScopesToOwnerAndTrimsEndpoint(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectExec("DELETE FROM gk_push_subscription WHERE endpoint = .* AND user_id = .* AND user_type =").
		WithArgs("https://push.example.com/sub1", 7, "agent").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, DeleteUserSubscription(context.Background(), db, 7, "agent", " https://push.example.com/sub1 "))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSendToUsersContinuesPastNonExpiredErrorAndPropagatesDBError(t *testing.T) {
	t.Setenv("GOATFLOW_WEBHOOK_ALLOW_PRIVATE_TARGETS", "true")

	t.Run("non-expired failure does not stop remaining deliveries", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()

		mock.ExpectQuery(`SELECT endpoint.*user_id IN`).
			WithArgs(1, "agent").
			WillReturnRows(subRows())

		stubPushSend(t, func(_ []byte, s *webpush.Subscription, _ *webpush.Options) (*http.Response, error) {
			if s.Endpoint == "https://push.example.com/sub/1" {
				return &http.Response{StatusCode: 400, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("bad"))}, nil
			}
			return okResp(), nil
		})
		n, err := SendToUsers(context.Background(), db, []int{1}, "T", "B", "/x", PushConfig{VAPIDPublicKey: "pub", VAPIDPrivateKey: "priv"})
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("DB query error propagates", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()

		mock.ExpectQuery(`SELECT endpoint.*user_id IN`).
			WillReturnError(errors.New("db down"))
		n, err := SendToUsers(context.Background(), db, []int{1}, "T", "B", "/x", PushConfig{VAPIDPublicKey: "pub", VAPIDPrivateKey: "priv"})
		require.Error(t, err)
		assert.Equal(t, 0, n)
	})
}

func TestDispatchPushReminderLifecycle(t *testing.T) {
	t.Setenv("GOATFLOW_WEBHOOK_ALLOW_PRIVATE_TARGETS", "true")
	rem := notifications.PendingReminder{
		TicketNumber: "20260001",
		Title:        "Follow up",
		QueueName:    "Support",
	}

	// Disabled without VAPID keys: touches neither DB nor pushSendFunc.
	t.Run("disabled without VAPID keys", func(t *testing.T) {
		db, _, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		DispatchPushReminder(context.Background(), db, []int{1}, rem, PushConfig{})
	})

	// Delivers reminder payload and prunes 404/410 expired subscriptions.
	t.Run("delivers and prunes expired", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()

		mock.ExpectQuery(`SELECT endpoint.*user_id IN`).
			WithArgs(5, "agent").
			WillReturnRows(subRows())
		mock.ExpectExec("DELETE FROM gk_push_subscription").
			WithArgs("https://push.example.com/sub/1").
			WillReturnResult(sqlmock.NewResult(0, 1))

		var deliveredPayload string
		stubPushSend(t, func(payload []byte, s *webpush.Subscription, _ *webpush.Options) (*http.Response, error) {
			if s.Endpoint == "https://push.example.com/sub/1" {
				return fakeResp(http.StatusNotFound, nil), nil
			}
			deliveredPayload = string(payload)
			return okResp(), nil
		})
		DispatchPushReminder(context.Background(), db, []int{5}, rem, PushConfig{
			VAPIDPublicKey:  "pub",
			VAPIDPrivateKey: "priv",
			VAPIDContact:    "mailto:ops@example.com",
		})
		assert.Contains(t, deliveredPayload, `"url":"/tickets/20260001"`)
		assert.Contains(t, deliveredPayload, `"tag":"reminder-20260001"`)
		assert.Contains(t, deliveredPayload, "Follow up (Support)")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
