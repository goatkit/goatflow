package webhook

import (
	"context"
	"database/sql"
	"regexp"
	"strings"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

var webhookCols = []string{"id", "name", "url", "secret_encrypted", "secret_hint", "events", "header_hints",
	"headers_encrypted", "retry_count", "timeout_seconds", "valid_id", "create_time", "create_by", "change_time", "change_by"}

func webhookRow(id int64, validID int) *sqlmock.Rows {
	now := time.Now().UTC()
	return sqlmock.NewRows(webhookCols).AddRow(id, "hook", "https://example.com/hook", nil, nil,
		`["ticket.created"]`, nil, nil, 3, 10, validID, now, 1, now, 1)
}

func deliveryCols() []string {
	return []string{"id", "webhook_id", "event_type", "payload", "status", "attempts", "status_code",
		"response_body", "error_message", "duration_ms", "next_attempt_time", "delivered_time", "create_time", "change_time"}
}

func newWebhookMockRepo(t *testing.T) (*Repository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewRepository(db), mock
}

func expectInsert(mock sqlmock.Sqlmock, id int64) {
	switch database.GetAdapter().(type) {
	case *database.PostgreSQLAdapter:
		mock.ExpectQuery(regexp.QuoteMeta("INSERT INTO")).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(id))
	default:
		mock.ExpectExec(regexp.QuoteMeta("INSERT INTO")).WillReturnResult(sqlmock.NewResult(id, 1))
	}
}

func TestWebhookCreateDuplicateNameRejected(t *testing.T) {
	repo, mock := newWebhookMockRepo(t)
	mock.ExpectQuery(`SELECT id FROM gk_webhook WHERE name`).WillReturnRows(
		sqlmock.NewRows([]string{"id"}).AddRow(9))
	_, err := repo.Create(context.Background(), &Webhook{Name: "hook", URL: "https://example.com/hook"}, "", 1)
	require.ErrorIs(t, err, ErrDuplicateName)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWebhookCreateAndGet(t *testing.T) {
	repo, mock := newWebhookMockRepo(t)
	mock.ExpectQuery(`SELECT id FROM gk_webhook WHERE name`).WillReturnError(sql.ErrNoRows)
	expectInsert(mock, 42)
	mock.ExpectQuery(`FROM gk_webhook WHERE id`).WillReturnRows(webhookRow(42, validActive))
	got, err := repo.Create(context.Background(),
		&Webhook{Name: "hook", URL: "https://example.com/hook", Events: []string{"ticket.created"}, RetryCount: 3, TimeoutSeconds: 10, IsActive: true}, "", 1)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, int64(42), got.ID)
	assert.True(t, got.IsActive)
	assert.False(t, got.HasSecret)
	assert.Equal(t, []string{"ticket.created"}, got.Events)
	require.NoError(t, mock.ExpectationsWereMet())

	repo2, mock2 := newWebhookMockRepo(t)
	mock2.ExpectQuery(`FROM gk_webhook WHERE id`).WillReturnError(sql.ErrNoRows)
	_, err = repo2.Get(context.Background(), 404)
	require.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, mock2.ExpectationsWereMet())
}

func TestWebhookListActiveFilter(t *testing.T) {
	repo, mock := newWebhookMockRepo(t)
	active := true
	mock.ExpectQuery(`FROM gk_webhook.*WHERE valid_id`).WillReturnRows(webhookRow(1, validActive))
	rows, err := repo.List(context.Background(), &active)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.True(t, rows[0].IsActive)

	mock.ExpectQuery(`FROM gk_webhook ORDER BY name`).WillReturnRows(
		sqlmock.NewRows(webhookCols).AddRow(2, "off", "https://example.com", nil, nil, `[]`, nil, nil, 0, 10, validInactive, time.Now().UTC(), 1, time.Now().UTC(), 1))
	rows, err = repo.List(context.Background(), nil)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.False(t, rows[0].IsActive)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWebhookDeleteNotFoundVsDeleted(t *testing.T) {
	repo, mock := newWebhookMockRepo(t)
	mock.ExpectExec(`DELETE FROM gk_webhook WHERE id`).WillReturnResult(sqlmock.NewResult(0, 0))
	require.ErrorIs(t, repo.Delete(context.Background(), 404), ErrNotFound)
	mock.ExpectExec(`DELETE FROM gk_webhook WHERE id`).WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.Delete(context.Background(), 1))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetDeliveryParsing(t *testing.T) {
	repo, mock := newWebhookMockRepo(t)
	now := time.Now().UTC()
	mock.ExpectQuery(`FROM gk_webhook_delivery WHERE id`).WillReturnRows(sqlmock.NewRows(deliveryCols()).AddRow(
		5, 1, "ticket.created", `{"id":1}`, StatusDelivered, 1, 200, "ok", nil, 12, nil, now, now, now))
	d, err := repo.GetDelivery(context.Background(), 5)
	require.NoError(t, err)
	assert.True(t, d.Success)
	assert.Equal(t, 200, *d.StatusCode)
	assert.Equal(t, "ok", d.Response)
	assert.NotNil(t, d.DeliveredAt)
	assert.Nil(t, d.NextAttemptAt, "next attempt only surfaces for pending deliveries")

	mock.ExpectQuery(`FROM gk_webhook_delivery WHERE id`).WillReturnError(sql.ErrNoRows)
	_, err = repo.GetDelivery(context.Background(), 404)
	require.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestListDeliveriesStripsBodies(t *testing.T) {
	repo, mock := newWebhookMockRepo(t)
	now := time.Now().UTC()
	mock.ExpectQuery(`FROM gk_webhook_delivery WHERE webhook_id`).WillReturnRows(
		sqlmock.NewRows(deliveryCols()).AddRow(2, 1, "ticket.created", `{"secret":1}`, StatusFailed, 1, 500, "big body", "HTTP 500", 3, nil, nil, now, now))
	rows, err := repo.ListDeliveries(context.Background(), 1, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Empty(t, rows[0].Payload, "list must not leak payloads")
	assert.Empty(t, rows[0].Response, "list must not leak response bodies")
	assert.Equal(t, "HTTP 500", rows[0].Error)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestDueWebhooksAndDueArgs(t *testing.T) {
	ts := time.Unix(1700000000, 0).UTC()
	args := dueArgs(ts)
	require.Len(t, args, 4)
	assert.Equal(t, StatusPending, args[0])
	assert.Equal(t, StatusDelivering, args[2])
	assert.Equal(t, ts.Add(-staleDeliveringAfter), args[3])

	repo, mock := newWebhookMockRepo(t)
	mock.ExpectQuery(`FROM gk_webhook_delivery`).WillReturnRows(
		sqlmock.NewRows([]string{"webhook_id", "oldest"}).AddRow(int64(7), int64(3)).AddRow(int64(8), int64(5)))
	ids, err := repo.dueWebhooks(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []int64{7, 8}, ids)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestEnqueueOnlyActiveSubscribers(t *testing.T) {
	repo, mock := newWebhookMockRepo(t)
	d := &Dispatcher{repo: repo}
	hooks := []*Webhook{
		{ID: 1, IsActive: true, Events: []string{"ticket.created"}},
		{ID: 2, IsActive: false, Events: []string{"ticket.created"}},
		{ID: 3, IsActive: true, Events: []string{"ticket.updated"}},
	}
	expectInsert(mock, 11)
	expectInsert(mock, 12)
	// Only hook 1 subscribes and is active: exactly one delivery.
	n, err := d.Enqueue(context.Background(), nil, hooks, "ticket.created", time.Now(), map[string]string{"id": "1"})
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	// Second event matches hook 3 only.
	n, err = d.Enqueue(context.Background(), nil, hooks, "ticket.updated", time.Now(), map[string]string{"id": "2"})
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestTruncateUTF8AndNULSafety(t *testing.T) {
	assert.Equal(t, "abc", truncate("abc", 10))
	assert.Equal(t, "ab", truncate("a\x00b", 10), "NUL bytes must be stripped")
	assert.Equal(t, "abcd", truncate("abcdefgh", 4))
	// Cutting inside a 2-byte rune backs off to a rune boundary.
	got := truncate("abGrüße", 5)
	assert.Equal(t, "abGr", got)
	assert.NotContains(t, got, "\uFFFD")
	// Invalid UTF-8 is replaced, never passed through.
	assert.NotContains(t, truncate("a\xff\xfe b", 20), "\xff")
	_ = strings.TrimSpace
}
