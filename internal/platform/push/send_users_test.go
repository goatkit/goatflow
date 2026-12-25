package push

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	webpush "github.com/SherClockHolmes/webpush-go"
)

func stubPushSend(t *testing.T, fn func(payload []byte, s *webpush.Subscription, opts *webpush.Options) (*http.Response, error)) {
	t.Helper()
	oldSend, oldSleep := pushSendFunc, pushSleep
	pushSendFunc, pushSleep = fn, func(time.Duration) {}
	t.Cleanup(func() { pushSendFunc, pushSleep = oldSend, oldSleep })
}

func okResp() *http.Response {
	return &http.Response{StatusCode: 201, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}
}

func subRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"endpoint", "p256dh", "auth"}).
		AddRow("https://push.example.com/sub/1", "k1", "a1").
		AddRow("https://push.example.com/sub/2", "k2", "a2")
}

func TestSendToUsersDisabledWithoutVAPIDKeys(t *testing.T) {
	db, _, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	// No DB query must be issued when keys are unconfigured.
	n, err := SendToUsers(context.Background(), db, []int{1}, "T", "B", "/dashboard", PushConfig{})
	if err != nil || n != 0 {
		t.Fatalf("disabled SendToUsers = (%d, %v), want (0, nil)", n, err)
	}
}

func TestSendToUsersDeliversToAllSubscriptions(t *testing.T) {
	t.Setenv("GOATFLOW_WEBHOOK_ALLOW_PRIVATE_TARGETS", "true")
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	mock.ExpectQuery(`SELECT endpoint.*user_id IN`).
		WithArgs(1, 2, "agent").
		WillReturnRows(subRows())

	var payloads [][]byte
	var endpoints []string
	stubPushSend(t, func(payload []byte, s *webpush.Subscription, opts *webpush.Options) (*http.Response, error) {
		payloads = append(payloads, append([]byte(nil), payload...))
		endpoints = append(endpoints, s.Endpoint)
		return okResp(), nil
	})
	n, err := SendToUsers(context.Background(), db, []int{1, 2}, "Reminder: Call", "Appointment: Call", "/dashboard",
		PushConfig{VAPIDPublicKey: "pub", VAPIDPrivateKey: "priv"})
	if err != nil || n != 2 {
		t.Fatalf("SendToUsers = (%d, %v), want (2, nil)", n, err)
	}
	if len(payloads) != 2 {
		t.Fatalf("payloads = %d, want 2", len(payloads))
	}
	var decoded map[string]string
	if err := json.Unmarshal(payloads[0], &decoded); err != nil || decoded["title"] != "Reminder: Call" || decoded["body"] != "Appointment: Call" || decoded["url"] != "/dashboard" {
		t.Fatalf("payload = %s decoded=%v err=%v", payloads[0], decoded, err)
	}
	if endpoints[0] != "https://push.example.com/sub/1" || endpoints[1] != "https://push.example.com/sub/2" {
		t.Fatalf("endpoints = %v", endpoints)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unfulfilled expectations: %v", err)
	}
}

func TestSendToUsersPrunesExpiredAndCountsOthers(t *testing.T) {
	t.Setenv("GOATFLOW_WEBHOOK_ALLOW_PRIVATE_TARGETS", "true")
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	mock.ExpectQuery(`SELECT endpoint.*user_id IN`).
		WithArgs(1, "agent").
		WillReturnRows(subRows())
	mock.ExpectExec("DELETE FROM gk_push_subscription").
		WithArgs("https://push.example.com/sub/1").
		WillReturnResult(sqlmock.NewResult(1, 1))

	stubPushSend(t, func(payload []byte, s *webpush.Subscription, opts *webpush.Options) (*http.Response, error) {
		if s.Endpoint == "https://push.example.com/sub/1" {
			return &http.Response{StatusCode: 410, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		return okResp(), nil
	})
	n, err := SendToUsers(context.Background(), db, []int{1}, "T", "B", "/dashboard",
		PushConfig{VAPIDPublicKey: "pub", VAPIDPrivateKey: "priv"})
	if err != nil || n != 1 {
		t.Fatalf("SendToUsers = (%d, %v), want (1, nil) after pruning expired sub", n, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unfulfilled expectations: %v", err)
	}
}

func TestSendToUsersNoSubscriptions(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	mock.ExpectQuery(`SELECT endpoint.*user_id IN`).
		WithArgs(9, "agent").
		WillReturnRows(sqlmock.NewRows([]string{"endpoint", "p256dh", "auth"}))
	n, err := SendToUsers(context.Background(), db, []int{9}, "T", "B", "/dashboard",
		PushConfig{VAPIDPublicKey: "pub", VAPIDPrivateKey: "priv"})
	if err != nil || n != 0 {
		t.Fatalf("SendToUsers = (%d, %v), want (0, nil)", n, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unfulfilled expectations: %v", err)
	}
}
