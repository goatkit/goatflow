package tracing

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/redis/go-redis/v9"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func setupTestRecorder(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	restore := UseProviderForTest(tp)
	t.Cleanup(func() {
		restore()
		_ = tp.Shutdown(context.Background())
	})
	return exporter
}

func TestInitNoopDefaults(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("OTEL_SDK_DISABLED", "")
	t.Setenv("OTEL_TRACES_EXPORTER", "")

	shutdown, err := Init(context.Background(), Options{DefaultServiceName: "goatflow-test"})
	require.NoError(t, err)
	assert.False(t, Enabled())
	assert.NoError(t, shutdown(context.Background()))
}

func TestInitDisabledGuards(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:4318")
	t.Setenv("OTEL_SDK_DISABLED", "true")
	shutdown, err := Init(context.Background(), Options{})
	require.NoError(t, err)
	assert.False(t, Enabled())
	_ = shutdown(context.Background())

	t.Setenv("OTEL_SDK_DISABLED", "")
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	shutdown, err = Init(context.Background(), Options{})
	require.NoError(t, err)
	assert.False(t, Enabled())
	_ = shutdown(context.Background())
}

func TestInitOTLPHTTPAndShutdown(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_TRACES_SAMPLER", "parentbased_traceidratio")
	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "0.25")
	t.Setenv("OTEL_SDK_DISABLED", "")
	t.Setenv("OTEL_TRACES_EXPORTER", "")

	shutdown, err := Init(context.Background(), Options{
		DefaultServiceName: "goatflow",
		Environment:        "production",
	})
	require.NoError(t, err)
	assert.True(t, Enabled())

	require.NoError(t, shutdown(context.Background()))
	assert.False(t, Enabled())
}

func TestParseSampler(t *testing.T) {
	cases := []struct {
		name string
		arg  string
		desc string
	}{
		{name: "", arg: "", desc: "parentbased_always_on"},
		{name: "always_on", arg: "", desc: "always_on"},
		{name: "always_off", arg: "", desc: "always_off"},
		{name: "parentbased_always_off", arg: "", desc: "parentbased_always_off"},
		{name: "traceidratio", arg: "0.5", desc: "traceidratio(0.5)"},
		{name: "parentbased_traceidratio", arg: "0.1", desc: "parentbased_traceidratio(0.1)"},
		{name: "traceidratio", arg: "2.0", desc: "parentbased_always_on"},
		{name: "parentbased_traceidratio", arg: "bad", desc: "parentbased_always_on"},
		{name: "unknown_sampler", arg: "", desc: "parentbased_always_on"},
	}
	for _, tc := range cases {
		sampler, resolved := parseSampler(tc.name, tc.arg)
		assert.NotNil(t, sampler)
		assert.Equal(t, tc.desc, resolved)
	}
}

func TestRedactEndpoint(t *testing.T) {
	assert.Equal(t, "https://collector.example.com:4318/v1/traces",
		redactEndpoint("https://user:secret@collector.example.com:4318/v1/traces?token=abc#frag"))
	assert.Equal(t, "http://otel-collector:4317", redactEndpoint("http://otel-collector:4317"))
}

func TestSummarizeSQL(t *testing.T) {
	cases := []struct {
		query     string
		wantOp    string
		wantTable string
		wantSpan  string
	}{
		{
			query:     "SELECT id, tn FROM ticket WHERE id = 'secret_val'",
			wantOp:    "SELECT",
			wantTable: "ticket",
			wantSpan:  "SELECT ticket",
		},
		{
			query:     "/* comment */ INSERT INTO `article` (a_body) VALUES ('hello')",
			wantOp:    "INSERT",
			wantTable: "article",
			wantSpan:  "INSERT article",
		},
		{
			query:     "UPDATE public.users SET valid_id = 1 WHERE pw = 'abc'",
			wantOp:    "UPDATE",
			wantTable: "users",
			wantSpan:  "UPDATE users",
		},
		{
			query:     "-- line comment\nDELETE FROM sessions WHERE session_id = ?",
			wantOp:    "DELETE",
			wantTable: "sessions",
			wantSpan:  "DELETE sessions",
		},
	}

	for _, tc := range cases {
		op, table, span := summarizeSQL(tc.query)
		assert.Equal(t, tc.wantOp, op)
		assert.Equal(t, tc.wantTable, table)
		assert.Equal(t, tc.wantSpan, span)
		assert.NotContains(t, span, "secret_val")
		assert.NotContains(t, span, "hello")
		assert.NotContains(t, span, "abc")
	}
}

func TestWrapTransportPropagationAndPrivacy(t *testing.T) {
	exporter := setupTestRecorder(t)

	var seenTraceparent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenTraceparent = r.Header.Get("Traceparent")
		switch r.URL.Path {
		case "/err":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	client := &http.Client{Transport: WrapTransport(srv.Client().Transport)}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/api/items?token=supersecret", nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.NotEmpty(t, seenTraceparent)

	errReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/err", nil)
	require.NoError(t, err)
	errResp, err := client.Do(errReq)
	require.NoError(t, err)
	_ = errResp.Body.Close()

	spans := exporter.GetSpans()
	require.Len(t, spans, 2)
	assert.Equal(t, "HTTP GET", spans[0].Name)
	assert.Equal(t, codes.Unset, spans[0].Status.Code)
	for _, attr := range spans[0].Attributes {
		assert.NotContains(t, attr.Value.AsString(), "supersecret")
	}

	assert.Equal(t, "HTTP POST", spans[1].Name)
	assert.Equal(t, codes.Error, spans[1].Status.Code)
}

func TestWrapTransportDisabledFastPath(t *testing.T) {
	enabled.Store(false)
	var seenTraceparent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenTraceparent = r.Header.Get("Traceparent")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	client := &http.Client{Transport: WrapTransport(srv.Client().Transport)}
	resp, err := client.Get(srv.URL + "/ok")
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Empty(t, seenTraceparent)
}

func TestRedisHookFastPathAndSpans(t *testing.T) {
	hook := NewRedisHook()

	// Disabled fast-path does not emit spans.
	enabled.Store(false)
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer func() { _ = tp.Shutdown(context.Background()) }()

	cmd := redis.NewStringCmd(context.Background(), "get", "secret-key")
	err := hook.ProcessHook(func(ctx context.Context, c redis.Cmder) error {
		return redis.Nil
	})(context.Background(), cmd)
	assert.ErrorIs(t, err, redis.Nil)
	assert.Empty(t, exporter.GetSpans())

	// Enabled path records span but ignores redis.Nil as error.
	restore := UseProviderForTest(tp)
	defer restore()

	err = hook.ProcessHook(func(ctx context.Context, c redis.Cmder) error {
		return redis.Nil
	})(context.Background(), cmd)
	assert.ErrorIs(t, err, redis.Nil)

	// Real error sets span error status.
	pipeCmds := []redis.Cmder{redis.NewStringCmd(context.Background(), "set", "k", "secretval")}
	pipeErr := hook.ProcessPipelineHook(func(ctx context.Context, cmds []redis.Cmder) error {
		return errors.New("connection reset")
	})(context.Background(), pipeCmds)
	require.Error(t, pipeErr)

	spans := exporter.GetSpans()
	require.Len(t, spans, 2)
	assert.Equal(t, "valkey.get", spans[0].Name)
	assert.Equal(t, codes.Unset, spans[0].Status.Code)
	for _, attr := range spans[0].Attributes {
		assert.NotContains(t, attr.Value.AsString(), "secret-key")
	}

	assert.Equal(t, "valkey.pipeline", spans[1].Name)
	assert.Equal(t, codes.Error, spans[1].Status.Code)
}

// Minimal stub driver to test WrapDriver behavior cleanly without external DB.
type stubDriver struct {
	conn *stubConn
}

func (d *stubDriver) Open(string) (driver.Conn, error) { return d.conn, nil }

type stubConn struct {
	execErr       error
	queryErr      error
	checkedValues bool
	resetCalled   bool
	validCalled   bool
}

func (c *stubConn) Prepare(query string) (driver.Stmt, error) { return &stubStmt{}, nil }
func (c *stubConn) Close() error                              { return nil }
func (c *stubConn) Begin() (driver.Tx, error)                 { return &stubTx{}, nil }
func (c *stubConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return &stubTx{}, nil
}
func (c *stubConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	if c.execErr != nil {
		return nil, c.execErr
	}
	return driver.RowsAffected(1), nil
}
func (c *stubConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	if c.queryErr != nil {
		return nil, c.queryErr
	}
	return &stubRows{}, nil
}
func (c *stubConn) Ping(context.Context) error { return nil }
func (c *stubConn) CheckNamedValue(*driver.NamedValue) error {
	c.checkedValues = true
	return nil
}
func (c *stubConn) ResetSession(context.Context) error {
	c.resetCalled = true
	return nil
}
func (c *stubConn) IsValid() bool {
	c.validCalled = true
	return true
}

type stubStmt struct{}

func (s *stubStmt) Close() error                               { return nil }
func (s *stubStmt) NumInput() int                              { return 0 }
func (s *stubStmt) Exec([]driver.Value) (driver.Result, error) { return driver.RowsAffected(1), nil }
func (s *stubStmt) Query([]driver.Value) (driver.Rows, error)  { return &stubRows{}, nil }

type stubRows struct{}

func (r *stubRows) Columns() []string         { return []string{"id"} }
func (r *stubRows) Close() error              { return nil }
func (r *stubRows) Next([]driver.Value) error { return io.EOF }

type stubTx struct{}

func (t *stubTx) Commit() error   { return nil }
func (t *stubTx) Rollback() error { return nil }

func TestWrapDriverBenignAndRealErrors(t *testing.T) {
	exporter := setupTestRecorder(t)

	rawConn := &stubConn{queryErr: sql.ErrNoRows}
	wrapped := WrapDriver(&stubDriver{conn: rawConn}, "postgresql")
	conn, err := wrapped.Open("dsn")
	require.NoError(t, err)

	qc, ok := conn.(driver.QueryerContext)
	require.True(t, ok)
	_, err = qc.QueryContext(context.Background(), "SELECT id FROM ticket WHERE id = ?", nil)
	assert.ErrorIs(t, err, sql.ErrNoRows)

	rawConn.queryErr = driver.ErrSkip
	_, err = qc.QueryContext(context.Background(), "SELECT id FROM ticket", nil)
	assert.ErrorIs(t, err, driver.ErrSkip)

	rawConn.execErr = errors.New("deadlock")
	ec, ok := conn.(driver.ExecerContext)
	require.True(t, ok)
	_, err = ec.ExecContext(context.Background(), "UPDATE ticket SET title = ? WHERE id = ?", nil)
	require.Error(t, err)

	checker := conn.(driver.NamedValueChecker)
	require.NoError(t, checker.CheckNamedValue(&driver.NamedValue{Name: "p", Value: "v"}))
	assert.True(t, rawConn.checkedValues)

	resetter := conn.(driver.SessionResetter)
	require.NoError(t, resetter.ResetSession(context.Background()))
	assert.True(t, rawConn.resetCalled)

	validator := conn.(driver.Validator)
	assert.True(t, validator.IsValid())
	assert.True(t, rawConn.validCalled)

	spans := exporter.GetSpans()
	require.Len(t, spans, 3)
	assert.Equal(t, "SELECT ticket", spans[0].Name)
	assert.Equal(t, codes.Unset, spans[0].Status.Code, "sql.ErrNoRows must not mark span error")
	assert.Equal(t, codes.Unset, spans[1].Status.Code, "driver.ErrSkip must not mark span error")
	assert.Equal(t, "UPDATE ticket", spans[2].Name)
	assert.Equal(t, codes.Error, spans[2].Status.Code, "real SQL error should mark span error")

	assert.Contains(t, spans[0].Attributes, attribute.String("db.system", "postgresql"))
	assert.Equal(t, trace.SpanKindClient, spans[0].SpanKind)
}

func TestWrapDriverQuerySpanEndsOnRowsClose(t *testing.T) {
	exporter := setupTestRecorder(t)

	wrapped := WrapDriver(&stubDriver{conn: &stubConn{}}, "postgresql")
	conn, err := wrapped.Open("dsn")
	require.NoError(t, err)

	qc, ok := conn.(driver.QueryerContext)
	require.True(t, ok)
	rows, err := qc.QueryContext(context.Background(), "SELECT id FROM ticket", nil)
	require.NoError(t, err)
	require.NotNil(t, rows)

	// The span must stay open while rows are being iterated.
	assert.Empty(t, exporter.GetSpans(), "query span must not end before rows are iterated")
	assert.Equal(t, []string{"id"}, rows.Columns())
	var dest []driver.Value
	assert.ErrorIs(t, rows.Next(dest), io.EOF)
	assert.Empty(t, exporter.GetSpans(), "query span must not end on EOF before Close")

	require.NoError(t, rows.Close())
	spans := exporter.GetSpans()
	require.Len(t, spans, 1, "query span must end on Rows.Close")
	assert.Equal(t, "SELECT ticket", spans[0].Name)
}

func TestWrapDriverStmtQuerySpanEndsOnRowsClose(t *testing.T) {
	exporter := setupTestRecorder(t)

	wrapped := WrapDriver(&stubDriver{conn: &stubConn{}}, "postgresql")
	conn, err := wrapped.Open("dsn")
	require.NoError(t, err)

	// sql-converted: no placeholders in this query
	stmt, err := conn.Prepare("SELECT id FROM ticket")
	require.NoError(t, err)
	qc, ok := stmt.(driver.StmtQueryContext)
	require.True(t, ok)

	rows, err := qc.QueryContext(context.Background(), nil)
	require.NoError(t, err)
	assert.Empty(t, exporter.GetSpans(), "stmt query span must not end before rows are closed")
	require.NoError(t, rows.Close())
	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, "SELECT ticket", spans[0].Name)
}
