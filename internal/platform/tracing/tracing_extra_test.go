package tracing

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

func setEnabled(t *testing.T, v bool) {
	t.Helper()
	prev := enabled.Load()
	enabled.Store(v)
	t.Cleanup(func() { enabled.Store(prev) })
}

func TestDBSystemFor(t *testing.T) {
	for in, want := range map[string]string{
		"postgres": "postgresql", "PGX": "postgresql", " pgx ": "postgresql",
		"mysql": "mysql", "MariaDB": "mysql", "sqlite3": "sqlite3", "": "",
	} {
		assert.Equal(t, want, dbSystemFor(in), in)
	}
}

func TestWrapDriverNilAndDefaultSystem(t *testing.T) {
	assert.Nil(t, WrapDriver(nil, "mysql"))
	// Empty dbSystem falls back to "sql" on the emitted span.
	exporter := setupTestRecorder(t)
	wrapped := WrapDriver(&stubDriver{conn: &stubConn{}}, "")
	conn, err := wrapped.Open("dsn")
	require.NoError(t, err)
	ec, ok := conn.(driver.ExecerContext)
	require.True(t, ok)
	_, err = ec.ExecContext(context.Background(), "INSERT INTO t VALUES (?)", nil)
	require.NoError(t, err)
	require.Len(t, exporter.GetSpans(), 1)
	assert.Equal(t, "INSERT t", exporter.GetSpans()[0].Name)
	assert.Contains(t, exporter.GetSpans()[0].Attributes, attribute.String("db.system", "sql"))
}

func TestSummarizeSQLWithAndDDL(t *testing.T) {
	cases := []struct{ query, op, table, span string }{
		{"WITH x AS (SELECT 1) SELECT id FROM ticket", "SELECT", "ticket", "SELECT ticket"},
		{"WITH x AS (SELECT 1) UPDATE ticket SET title = 's' WHERE id = 1", "UPDATE", "ticket", "UPDATE ticket"},
		{"CREATE TABLE IF NOT EXISTS queue (id INT)", "CREATE", "queue", "CREATE queue"},
		{"DROP TABLE sessions", "DROP", "sessions", "DROP sessions"},
		{"", "SQL", "", "db.query"},
		{"/* unterminated", "SQL", "", "db.query"},
		{"-- only a comment\n", "SQL", "", "db.query"},
		{"select id from Ticket", "SELECT", "Ticket", "SELECT Ticket"},
		{"INSERT INTO public.article (x) VALUES (1)", "INSERT", "article", "INSERT article"},
		{"INSERT article (x) VALUES (1)", "INSERT", "article", "INSERT article"},
		{"SELECT * FROM `weird-name`", "SELECT", "", "SELECT"},
		{"TRUNCATE TABLE cache_entries", "TRUNCATE", "cache_entries", "TRUNCATE cache_entries"},
		{"GRANT SELECT ON ticket TO x", "GRANT", "", "GRANT"},
	}
	for _, tc := range cases {
		op, table, span := summarizeSQL(tc.query)
		assert.Equal(t, tc.op, op, tc.query)
		assert.Equal(t, tc.table, table, tc.query)
		assert.Equal(t, tc.span, span, tc.query)
		assert.NotContains(t, span, "'s'")
	}
}

func TestStripLeadingSQLComments(t *testing.T) {
	assert.Equal(t, "SELECT 1", stripLeadingSQLComments("  /* a */ /* b */ SELECT 1"))
	assert.Equal(t, "SELECT 1", stripLeadingSQLComments("-- a\n-- b\nSELECT 1"))
	assert.Equal(t, "", stripLeadingSQLComments("-- no newline"))
	assert.Equal(t, "", stripLeadingSQLComments("/* no close"))
	assert.Equal(t, "SELECT 1 -- trailing", stripLeadingSQLComments("SELECT 1 -- trailing"))
}

func TestIsBenignDBError(t *testing.T) {
	assert.True(t, isBenignDBError(nil))
	assert.True(t, isBenignDBError(driver.ErrSkip))
	assert.True(t, isBenignDBError(sql.ErrNoRows))
	assert.True(t, isBenignDBError(io.EOF))
	assert.True(t, isBenignDBError(fmt.Errorf("wrap: %w", sql.ErrNoRows)))
	assert.False(t, isBenignDBError(errors.New("boom")))
}

func TestParseSamplerEdges(t *testing.T) {
	for _, tc := range []struct{ name, arg, want string }{
		{"parentbased_always_on", "", "parentbased_always_on"},
		{"traceidratio", "0", "traceidratio(0)"},
		{"traceidratio", "1", "traceidratio(1)"},
		{"traceidratio", "-0.1", "parentbased_always_on"},
		{"traceidratio", "", "parentbased_always_on"},
		{"parentbased_traceidratio", "2", "parentbased_always_on"},
		{" ALWAYs_On ", "", "always_on"},
	} {
		_, desc := parseSampler(tc.name, tc.arg)
		assert.Equal(t, tc.want, desc, tc.name)
	}
}

func TestRedactEndpointInvalidAndPathOnly(t *testing.T) {
	assert.Equal(t, "<invalid>", redactEndpoint("http://[::1"))
	assert.Equal(t, "/v1/traces", redactEndpoint("/v1/traces?token=x"))
	assert.Equal(t, "", redactEndpoint(""))
}

func TestFirstNonEmptyEnvAndTruthy(t *testing.T) {
	t.Setenv("TRACING_TEST_A", "  ")
	t.Setenv("TRACING_TEST_B", " value ")
	assert.Equal(t, "value", firstNonEmptyEnv("TRACING_TEST_A", "TRACING_TEST_B"))
	assert.Equal(t, "", firstNonEmptyEnv("TRACING_TEST_A"))
	for _, v := range []string{"true", "1", "yes", "ON", " True "} {
		t.Setenv("TRACING_TEST_T", v)
		assert.True(t, isTruthyEnv("TRACING_TEST_T"), v)
	}
	for _, v := range []string{"false", "0", "no", "off", ""} {
		t.Setenv("TRACING_TEST_T", v)
		assert.False(t, isTruthyEnv("TRACING_TEST_T"), v)
	}
}

func TestNewExporterProtocols(t *testing.T) {
	ctx := context.Background()
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_INSECURE", "")
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "")
	exp, proto, err := newExporter(ctx, "grpc", "http://127.0.0.1:4317")
	require.NoError(t, err)
	assert.Equal(t, "grpc", proto)
	require.NotNil(t, exp)
	assert.NoError(t, exp.Shutdown(ctx))

	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_INSECURE", "true")
	exp, proto, err = newExporter(ctx, "bogus-protocol", "http://127.0.0.1:4318")
	require.NoError(t, err)
	assert.Equal(t, "http/protobuf", proto, "unknown protocol falls back, still enabled")
	assert.NoError(t, exp.Shutdown(ctx))
}

func TestInitCaseInsensitiveDisableAndBadProtocol(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:4318")
	t.Setenv("OTEL_SDK_DISABLED", "TRUE")
	shutdown, err := Init(context.Background(), Options{})
	require.NoError(t, err)
	assert.False(t, Enabled())
	require.NoError(t, shutdown(context.Background()))

	t.Setenv("OTEL_SDK_DISABLED", "")
	t.Setenv("OTEL_TRACES_EXPORTER", "NONE")
	shutdown, err = Init(context.Background(), Options{})
	require.NoError(t, err)
	assert.False(t, Enabled())
	require.NoError(t, shutdown(context.Background()))

	t.Setenv("OTEL_TRACES_EXPORTER", "")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "weird")
	shutdown, err = Init(context.Background(), Options{DefaultServiceName: "svc"})
	require.NoError(t, err)
	assert.True(t, Enabled(), "unknown protocol must fall back, not disable tracing")
	require.NoError(t, shutdown(context.Background()))
	assert.False(t, Enabled())
}

// --- Driver paths not covered by stubConn (which implements everything) ---

type bareConn struct{} // implements only driver.Conn

func (bareConn) Prepare(string) (driver.Stmt, error) { return &stubStmt{}, nil }
func (bareConn) Close() error                        { return nil }
func (bareConn) Begin() (driver.Tx, error)           { return &stubTx{}, nil }

type bareDriver struct{ conn driver.Conn }

func (d bareDriver) Open(string) (driver.Conn, error) { return d.conn, nil }

func TestOtelConnBareFallbacks(t *testing.T) {
	setEnabled(t, true)
	wrapped := WrapDriver(bareDriver{conn: bareConn{}}, "mysql")
	conn, err := wrapped.Open("dsn")
	require.NoError(t, err)

	// No ExecerContext/QueryerContext/Pinger on the base: ErrSkip / nil.
	_, err = conn.(driver.ExecerContext).ExecContext(context.Background(), "DELETE FROM t", nil)
	assert.ErrorIs(t, err, driver.ErrSkip)
	_, err = conn.(driver.QueryerContext).QueryContext(context.Background(), "SELECT 1", nil)
	assert.ErrorIs(t, err, driver.ErrSkip)
	assert.NoError(t, conn.(driver.Pinger).Ping(context.Background()), "Ping without Pinger is a no-op, not an error")
	assert.ErrorIs(t, conn.(driver.NamedValueChecker).CheckNamedValue(&driver.NamedValue{}), driver.ErrSkip)
	assert.NoError(t, conn.(driver.SessionResetter).ResetSession(context.Background()))
	assert.True(t, conn.(driver.Validator).IsValid())
	tx, err := conn.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	require.NoError(t, conn.Close())
}

func TestOtelConnPrepareContextFallbackAndLegacyStmt(t *testing.T) {
	setEnabled(t, true)
	exporter := setupTestRecorder(t)
	wrapped := WrapDriver(bareDriver{conn: bareConn{}}, "mysql")
	conn, err := wrapped.Open("dsn")
	require.NoError(t, err)
	// bareConn has no ConnPrepareContext: falls back to Prepare.
	// sql-schema: fake driver probe against a stub connection; sql-converted: fake driver probe, no real SQL executes
	stmt, err := conn.(driver.ConnPrepareContext).PrepareContext(context.Background(), "INSERT INTO t VALUES (?)")
	require.NoError(t, err)
	assert.Equal(t, 0, stmt.NumInput())
	// stubStmt has no StmtExecContext/StmtQueryContext: legacy paths.
	res, err := stmt.(driver.StmtExecContext).ExecContext(context.Background(), nil)
	require.NoError(t, err)
	ra, _ := res.RowsAffected()
	assert.Equal(t, int64(1), ra)
	rows, err := stmt.(driver.StmtQueryContext).QueryContext(context.Background(), nil)
	require.NoError(t, err)
	require.NoError(t, rows.Close())
	assert.Len(t, exporter.GetSpans(), 2, "exec and query both emit spans on the enabled legacy path")
	// Legacy (non-context) Exec/Query delegate directly.
	_, err = stmt.Exec(nil)
	require.NoError(t, err)
	_, err = stmt.Query(nil)
	require.NoError(t, err)
	require.NoError(t, stmt.Close())
}

func TestOtelConnBeginTxPaths(t *testing.T) {
	exporter := setupTestRecorder(t)
	wrapped := WrapDriver(&stubDriver{conn: &stubConn{}}, "postgresql")
	conn, err := wrapped.Open("dsn")
	require.NoError(t, err)
	tx, err := conn.(driver.ConnBeginTx).BeginTx(context.Background(), driver.TxOptions{})
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.Len(t, exporter.GetSpans(), 1)
	assert.Equal(t, "db.tx", exporter.GetSpans()[0].Name)

	// Disabled: BeginTx delegates without a span.
	setEnabled(t, false)
	_, err = conn.(driver.ConnBeginTx).BeginTx(context.Background(), driver.TxOptions{})
	require.NoError(t, err)
	assert.Len(t, exporter.GetSpans(), 1)
}

type ctxDriver struct{ conn driver.Conn }

func (d ctxDriver) Open(string) (driver.Conn, error) { return d.conn, nil }
func (d ctxDriver) OpenConnector(string) (driver.Connector, error) {
	return &ctxConnector{conn: d.conn, drv: d}, nil
}

type ctxConnector struct {
	conn driver.Conn
	drv  ctxDriver
}

func (c *ctxConnector) Connect(context.Context) (driver.Conn, error) { return c.conn, nil }
func (c *ctxConnector) Driver() driver.Driver                        { return c.drv }

func TestDriverContextOpenConnector(t *testing.T) {
	setEnabled(t, true)
	wrapped := WrapDriver(ctxDriver{conn: &stubConn{}}, "postgresql")
	dc, ok := wrapped.(driver.DriverContext)
	require.True(t, ok, "DriverContext base must yield a DriverContext wrapper")
	connector, err := dc.OpenConnector("dsn")
	require.NoError(t, err)
	assert.Equal(t, wrapped, connector.Driver())
	conn, err := connector.Connect(context.Background())
	require.NoError(t, err)
	require.NoError(t, conn.Close())
}

func TestOtelRowsDoubleCloseEndsSpanOnce(t *testing.T) {
	exporter := setupTestRecorder(t)
	wrapped := WrapDriver(&stubDriver{conn: &stubConn{}}, "postgresql")
	conn, err := wrapped.Open("dsn")
	require.NoError(t, err)
	rows, err := conn.(driver.QueryerContext).QueryContext(context.Background(), "SELECT id FROM ticket", nil)
	require.NoError(t, err)
	require.NoError(t, rows.Close())
	require.NoError(t, rows.Close())
	assert.Len(t, exporter.GetSpans(), 1, "second Close must not end (or re-emit) the span")
}

func TestRedisDialHookPassthrough(t *testing.T) {
	hook := NewRedisHook()
	var gotAddr string
	next := func(ctx context.Context, network, addr string) (net.Conn, error) {
		gotAddr = addr
		return nil, errors.New("dial refused")
	}
	_, err := hook.DialHook(next)(context.Background(), "tcp", "valkey:6379")
	assert.EqualError(t, err, "dial refused")
	assert.Equal(t, "valkey:6379", gotAddr)
}

func TestWrapTransportBaseErrorAndNilBase(t *testing.T) {
	exporter := setupTestRecorder(t)
	type errTransport struct{}
	// Use a transport that always fails: span must be marked error.
	_ = errTransport{}
	failing := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("connection reset")
	})
	client := &http.Client{Transport: WrapTransport(failing)}
	_, err := client.Get("http://example.test/x?secret=1")
	require.ErrorContains(t, err, "connection reset")
	require.Len(t, exporter.GetSpans(), 1)
	assert.Equal(t, codes.Error, exporter.GetSpans()[0].Status.Code)
	for _, a := range exporter.GetSpans()[0].Attributes {
		assert.NotContains(t, a.Value.AsString(), "secret=1")
	}

	// Nil base falls back to http.DefaultTransport (disabled fast path here).
	setEnabled(t, false)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	defer srv.Close()
	resp, err := http.Get(srv.URL) // sanity: server works
	require.NoError(t, err)
	_ = resp.Body.Close()
	// WrapTransport(nil) must not panic and must delegate.
	resp, err = (&http.Client{Transport: WrapTransport(nil)}).Get(srv.URL)
	require.NoError(t, err)
	assert.Equal(t, http.StatusTeapot, resp.StatusCode)
	_ = resp.Body.Close()
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

var otelFakeOnce sync.Once

type otelFakeDriver struct{}

func (otelFakeDriver) Open(string) (driver.Conn, error) { return bareConn{}, nil }

func TestOpenSQLDisabledAndEnabled(t *testing.T) {
	otelFakeOnce.Do(func() {
		sql.Register("otel_fake_driver", otelFakeDriver{})
	})
	setEnabled(t, false)
	db, err := OpenSQL("otel_fake_driver", "dsn")
	require.NoError(t, err)
	_, isTraced := db.Driver().(*otelDriver)
	assert.False(t, isTraced, "disabled OpenSQL must use the raw driver")
	require.NoError(t, db.Close())

	setEnabled(t, true)
	db, err = OpenSQL("otel_fake_driver", "dsn")
	require.NoError(t, err)
	_, isTraced = db.Driver().(*otelDriver)
	assert.True(t, isTraced, "enabled OpenSQL must wrap the driver")
	// Second call reuses the registered traced driver.
	db2, err := OpenSQL("otel_fake_driver", "dsn")
	require.NoError(t, err)
	_, isTraced = db2.Driver().(*otelDriver)
	assert.True(t, isTraced)
	require.NoError(t, db.Close())
	require.NoError(t, db2.Close())
}
