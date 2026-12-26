package webhook

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func wave2Repo(t *testing.T) (*Repository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "mysql")
	return NewRepository(db), mock
}

// wave2WebhookRow returns a row in webhookColumns order:
// id, name, url, secret_encrypted, secret_hint, events, header_hints,
// headers_encrypted, retry_count, timeout_seconds, valid_id, create_time,
// create_by, change_time, change_by.
func wave2WebhookRow(url string, secretEnc, secretHint, headersEnc, headerHints any) *sqlmock.Rows {
	return sqlmock.NewRows([]string{"id", "name", "url", "secret_encrypted", "secret_hint", "events", "header_hints", "headers_encrypted", "retry_count", "timeout_seconds", "valid_id", "create_time", "create_by", "change_time", "change_by"}).
		AddRow(int64(1), "hook", url, secretEnc, secretHint, `["ticket.created"]`, headerHints, headersEnc, 3, 10, 1, time.Now(), 1, time.Now(), 1)
}

func wave2DeliveryRow(id int64, status string, attempts int, code any, response, errMsg any, duration any, next, delivered any) *sqlmock.Rows {
	return sqlmock.NewRows([]string{"id", "webhook_id", "event_type", "payload", "status", "attempts", "status_code", "response_body", "error_message", "duration_ms", "next_attempt_time", "delivered_time", "create_time", "change_time"}).
		AddRow(id, int64(1), TestEvent, `{"event":"webhook.test"}`, status, attempts, code, response, errMsg, duration, next, delivered, time.Now(), time.Now())
}

func TestWave2DispatcherPureAndEnqueue(t *testing.T) {
	repo, mock := wave2Repo(t)
	d := NewDispatcher(repo)
	assert.NotNil(t, d)
	assert.NotNil(t, d.breaker(1))

	body, err := marshalEnvelope("ticket.created", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), map[string]string{"id": "1"})
	require.NoError(t, err)
	assert.Contains(t, body, `"event":"ticket.created"`)
	_, err = marshalEnvelope("x", time.Now(), make(chan int))
	require.Error(t, err)

	hooks := []*Webhook{
		{ID: 1, Name: "a", IsActive: true, Events: []string{"ticket.created"}},
		{ID: 2, Name: "b", IsActive: false, Events: []string{"ticket.created"}},
		{ID: 3, Name: "c", IsActive: true, Events: []string{"other"}},
	}
	mock.ExpectExec("INSERT INTO gk_webhook_delivery").
		WithArgs(int64(1), "ticket.created", sqlmock.AnyArg(), StatusPending, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(10, 1))
	n, err := d.Enqueue(context.Background(), nil, hooks, "ticket.created", time.Now(), map[string]string{"k": "v"})
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.NoError(t, mock.ExpectationsWereMet())

	n, err = d.Enqueue(context.Background(), nil, hooks, "nobody.listens", time.Now(), nil)
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

func TestWave2RepositoryGetListHeaderValues(t *testing.T) {
	repo, mock := wave2Repo(t)
	ctx := context.Background()

	mock.ExpectQuery("FROM gk_webhook WHERE id = \\?").WithArgs(int64(1)).
		WillReturnRows(wave2WebhookRow("https://example.com/hook", nil, "", nil, nil))
	w, err := repo.Get(ctx, 1)
	require.NoError(t, err)
	assert.Equal(t, "hook", w.Name)
	assert.True(t, w.IsActive)
	assert.Equal(t, []string{"ticket.created"}, w.Events)

	mock.ExpectQuery("FROM gk_webhook WHERE id = \\?").WithArgs(int64(99)).
		WillReturnError(sql.ErrNoRows)
	_, err = repo.Get(ctx, 99)
	assert.ErrorIs(t, err, ErrNotFound)

	encHeaders, hints, err := encryptHeaders(map[string]string{"X-Trace": "abc"})
	require.NoError(t, err)
	mock.ExpectQuery("FROM gk_webhook WHERE id = \\?").WithArgs(int64(1)).
		WillReturnRows(wave2WebhookRow("https://example.com/hook", nil, "", encHeaders, hints))
	headers, err := repo.HeaderValues(ctx, 1)
	require.NoError(t, err)
	assert.Equal(t, "abc", headers["X-Trace"])

	active := true
	mock.ExpectQuery("FROM gk_webhook WHERE valid_id = \\?").WithArgs(1).
		WillReturnRows(wave2WebhookRow("https://example.com/hook", nil, "", nil, nil))
	list, err := repo.List(ctx, &active)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2RepositoryUpdateDeletePrune(t *testing.T) {
	repo, mock := wave2Repo(t)
	ctx := context.Background()
	w := &Webhook{ID: 1, Name: "hook", URL: "https://example.com/hook", Events: []string{"ticket.created"}, RetryCount: 2, TimeoutSeconds: 10, IsActive: true}

	mock.ExpectQuery("SELECT id FROM gk_webhook WHERE name = \\?").WithArgs("hook", int64(1)).
		WillReturnError(sql.ErrNoRows)
	mock.ExpectExec("UPDATE gk_webhook SET name = \\?").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("FROM gk_webhook WHERE id = \\?").WithArgs(int64(1)).
		WillReturnRows(wave2WebhookRow("https://example.com/hook", nil, "", nil, nil))
	updated, err := repo.Update(ctx, w, SecretChange{}, 7)
	require.NoError(t, err)
	assert.Equal(t, "hook", updated.Name)

	mock.ExpectQuery("SELECT id FROM gk_webhook WHERE name = \\?").WithArgs("hook", int64(1)).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(2)))
	_, err = repo.Update(ctx, w, SecretChange{}, 7)
	assert.ErrorIs(t, err, ErrDuplicateName)

	mock.ExpectExec("DELETE FROM gk_webhook WHERE id = \\?").WithArgs(int64(5)).WillReturnResult(sqlmock.NewResult(0, 0))
	assert.ErrorIs(t, repo.Delete(ctx, 5), ErrNotFound)
	mock.ExpectExec("DELETE FROM gk_webhook WHERE id = \\?").WithArgs(int64(5)).WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.Delete(ctx, 5))

	mock.ExpectQuery("SELECT id FROM gk_webhook_delivery").WillReturnRows(
		sqlmock.NewRows([]string{"id"}).AddRow(int64(1)).AddRow(int64(2)))
	mock.ExpectExec("DELETE FROM gk_webhook_delivery WHERE id IN").WithArgs(int64(1), int64(2)).
		WillReturnResult(sqlmock.NewResult(0, 2))
	n, err := repo.PruneDeliveries(ctx, time.Now())
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2RepositoryCursorAndAttemptHelpers(t *testing.T) {
	repo, mock := wave2Repo(t)
	ctx := context.Background()

	mock.ExpectQuery("SELECT last_id FROM gk_webhook_event_cursor").WithArgs("tickets").
		WillReturnRows(sqlmock.NewRows([]string{"last_id"}).AddRow(int64(42)))
	last, err := repo.Cursor(ctx, "tickets", func(context.Context) (int64, error) { return 0, nil })
	require.NoError(t, err)
	assert.Equal(t, int64(42), last)

	mock.ExpectQuery("SELECT last_id FROM gk_webhook_event_cursor").WithArgs("fresh").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectExec("INSERT INTO gk_webhook_event_cursor").WithArgs("fresh", int64(7), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	last, err = repo.Cursor(ctx, "fresh", func(context.Context) (int64, error) { return 7, nil })
	require.NoError(t, err)
	assert.Equal(t, int64(7), last)

	db, m2, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	m2.ExpectBegin()
	tx, err := db.Begin()
	require.NoError(t, err)
	m2.ExpectExec("UPDATE gk_webhook_event_cursor").WillReturnResult(sqlmock.NewResult(0, 1))
	moved, err := NewRepository(db).AdvanceCursor(ctx, tx, "tickets", 42, 43)
	require.NoError(t, err)
	assert.True(t, moved)
	m2.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, m2.ExpectationsWereMet())

	mock.ExpectExec("UPDATE gk_webhook_delivery SET status = \\?").WithArgs(StatusDelivered, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), int64(9)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	code := 200
	require.NoError(t, repo.recordAttempt(ctx, 9, attemptResult{status: StatusDelivered, statusCode: &code, durationMS: 12}))

	mock.ExpectExec("UPDATE gk_webhook_delivery SET status = \\?").WithArgs(StatusFailed, sqlmock.AnyArg(), nil, sqlmock.AnyArg(), int64(9)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.failDelivery(ctx, 9, "boom"))

	mock.ExpectExec("UPDATE gk_webhook_delivery SET status = \\?").WithArgs(StatusPending, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), int64(9)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.releaseDelivery(ctx, 9, "retry later"))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2DispatcherTestAndRedeliverViaHTTP(t *testing.T) {
	t.Setenv(AllowPrivateTargetsEnv, "true")
	repo, mock := wave2Repo(t)
	d := NewDispatcher(repo)

	var gotSig, gotEvent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get(SignatureHeader)
		gotEvent = r.Header.Get(EventHeader)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	secretEnc, hint, err := encryptSecret("s3cr3t")
	require.NoError(t, err)
	mock.ExpectQuery("FROM gk_webhook WHERE id = \\?").WithArgs(int64(1)).
		WillReturnRows(wave2WebhookRow(srv.URL+"/hook", secretEnc, hint, nil, nil))
	mock.ExpectExec("INSERT INTO gk_webhook_delivery").WillReturnResult(sqlmock.NewResult(55, 1))
	mock.ExpectQuery("FROM gk_webhook_delivery WHERE id = \\?").WithArgs(int64(55)).
		WillReturnRows(wave2DeliveryRow(55, StatusDelivering, 0, nil, nil, nil, nil, nil, nil))
	mock.ExpectQuery("FROM gk_webhook WHERE id = \\?").WithArgs(int64(1)).
		WillReturnRows(wave2WebhookRow(srv.URL+"/hook", secretEnc, hint, nil, nil))
	mock.ExpectExec("UPDATE gk_webhook_delivery SET status = \\?").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("FROM gk_webhook_delivery WHERE id = \\?").WithArgs(int64(55)).
		WillReturnRows(wave2DeliveryRow(55, StatusDelivered, 1, 202, "ok", nil, 3, nil, time.Now()))
	del, err := d.Test(context.Background(), 1)
	require.NoError(t, err)
	assert.Equal(t, StatusDelivered, del.Status)
	assert.Equal(t, TestEvent, gotEvent)
	assert.True(t, strings.HasPrefix(gotSig, "sha256="))

	mock.ExpectQuery("FROM gk_webhook_delivery WHERE id = \\?").WithArgs(int64(404)).
		WillReturnError(sql.ErrNoRows)
	_, err = d.Redeliver(context.Background(), 404)
	assert.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2DispatcherProcessDueNoDue(t *testing.T) {
	repo, mock := wave2Repo(t)
	d := NewDispatcher(repo)
	mock.ExpectQuery("SELECT webhook_id").WillReturnRows(sqlmock.NewRows([]string{"webhook_id", "oldest"}))
	n, err := d.ProcessDue(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2TruncateAndDueArgs(t *testing.T) {
	assert.Equal(t, "abc", truncate("abc", 5))
	assert.Equal(t, "ab", truncate("abc", 2))
	assert.NotContains(t, truncate("a\x00b", 10), "\x00")
	args := dueArgs(time.Now())
	require.Len(t, args, 4)
	assert.Equal(t, StatusPending, args[0])
	assert.Equal(t, StatusDelivering, args[2])
}
