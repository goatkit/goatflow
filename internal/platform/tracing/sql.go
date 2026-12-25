package tracing

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

var (
	sqlDriversMu sync.Mutex
	sqlDrivers   = make(map[string]string)
)

// OpenSQL opens a *sql.DB using driverName, wrapping the underlying driver with
// OpenTelemetry spans when tracing is enabled. When tracing is disabled, it
// delegates straight to sql.Open with zero overhead.
func OpenSQL(driverName, dsn string) (*sql.DB, error) {
	if !Enabled() {
		return sql.Open(driverName, dsn)
	}

	tracedName, err := ensureTracedDriver(driverName, dsn)
	if err != nil {
		return nil, err
	}
	return sql.Open(tracedName, dsn)
}

func ensureTracedDriver(driverName, dsn string) (string, error) {
	sqlDriversMu.Lock()
	defer sqlDriversMu.Unlock()

	if existing, ok := sqlDrivers[driverName]; ok {
		return existing, nil
	}

	probe, err := sql.Open(driverName, dsn)
	if err != nil {
		return "", err
	}
	baseDriver := probe.Driver()
	_ = probe.Close()

	tracedName := driverName + "-otel"
	sql.Register(tracedName, WrapDriver(baseDriver, dbSystemFor(driverName)))
	sqlDrivers[driverName] = tracedName
	return tracedName, nil
}

func dbSystemFor(driverName string) string {
	switch strings.ToLower(strings.TrimSpace(driverName)) {
	case "postgres", "pgx":
		return "postgresql"
	case "mysql", "mariadb":
		return "mysql"
	default:
		return driverName
	}
}

// WrapDriver wraps base so database queries, prepared statements, pings, and
// transactions emit OpenTelemetry client spans without exposing SQL literals or
// parameter values.
func WrapDriver(base driver.Driver, dbSystem string) driver.Driver {
	if base == nil {
		return nil
	}
	if dbSystem == "" {
		dbSystem = "sql"
	}
	d := otelDriver{base: base, dbSystem: dbSystem}
	if dc, ok := base.(driver.DriverContext); ok {
		return &otelDriverContext{otelDriver: d, ctxBase: dc}
	}
	return &d
}

type otelDriver struct {
	base     driver.Driver
	dbSystem string
}

func (d *otelDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return &otelConn{base: c, dbSystem: d.dbSystem}, nil
}

type otelDriverContext struct {
	otelDriver
	ctxBase driver.DriverContext
}

func (d *otelDriverContext) OpenConnector(name string) (driver.Connector, error) {
	conn, err := d.ctxBase.OpenConnector(name)
	if err != nil {
		return nil, err
	}
	return &otelConnector{base: conn, driver: d, dbSystem: d.dbSystem}, nil
}

type otelConnector struct {
	base     driver.Connector
	driver   driver.Driver
	dbSystem string
}

func (c *otelConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.base.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &otelConn{base: conn, dbSystem: c.dbSystem}, nil
}

func (c *otelConnector) Driver() driver.Driver {
	return c.driver
}

type otelConn struct {
	base     driver.Conn
	dbSystem string
}

func (c *otelConn) Prepare(query string) (driver.Stmt, error) {
	// sql-converted: driver-level passthrough; callers pass ConvertPlaceholders output
	st, err := c.base.Prepare(query)
	if err != nil {
		return nil, err
	}
	return &otelStmt{base: st, query: query, dbSystem: c.dbSystem}, nil
}

func (c *otelConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	var (
		st  driver.Stmt
		err error
	)
	if pc, ok := c.base.(driver.ConnPrepareContext); ok {
		// sql-converted: driver-level passthrough; callers pass ConvertPlaceholders output
		st, err = pc.PrepareContext(ctx, query)
	} else {
		// sql-converted: driver-level passthrough; callers pass ConvertPlaceholders output
		st, err = c.base.Prepare(query)
	}
	if err != nil {
		return nil, err
	}
	return &otelStmt{base: st, query: query, dbSystem: c.dbSystem}, nil
}

func (c *otelConn) Close() error {
	return c.base.Close()
}

//nolint:staticcheck // driver.Conn interface requires Begin.
func (c *otelConn) Begin() (driver.Tx, error) {
	//nolint:staticcheck // Fallback when base does not implement ConnBeginTx.
	tx, err := c.base.Begin()
	if err != nil {
		return nil, err
	}
	return &otelTx{base: tx}, nil
}

func (c *otelConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	bt, ok := c.base.(driver.ConnBeginTx)
	if !ok {
		//nolint:staticcheck // Required fallback when base omits ConnBeginTx.
		tx, err := c.base.Begin()
		if err != nil {
			return nil, err
		}
		return &otelTx{base: tx}, nil
	}
	if !Enabled() {
		tx, err := bt.BeginTx(ctx, opts)
		if err != nil {
			return nil, err
		}
		return &otelTx{base: tx}, nil
	}

	_, span := Tracer("goatflow/db").Start(ctx, "db.tx",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("db.system", c.dbSystem)),
	)
	defer span.End()

	tx, err := bt.BeginTx(ctx, opts)
	if err != nil {
		recordDBError(span, err)
		return nil, err
	}
	return &otelTx{base: tx, dbSystem: c.dbSystem}, nil
}

func (c *otelConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	ec, ok := c.base.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	if !Enabled() {
		return ec.ExecContext(ctx, query, args)
	}

	ctx, span := startSQLSpan(ctx, c.dbSystem, query)
	defer span.End()

	res, err := ec.ExecContext(ctx, query, args)
	if err != nil {
		recordDBError(span, err)
	}
	return res, err
}

func (c *otelConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qc, ok := c.base.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	if !Enabled() {
		return qc.QueryContext(ctx, query, args)
	}

	ctx, span := startSQLSpan(ctx, c.dbSystem, query)

	rows, err := qc.QueryContext(ctx, query, args)
	if err != nil {
		recordDBError(span, err)
		span.End()
		return nil, err
	}
	return &otelRows{base: rows, span: span}, nil
}

func (c *otelConn) Ping(ctx context.Context) error {
	p, ok := c.base.(driver.Pinger)
	if !ok {
		return nil
	}
	if !Enabled() {
		return p.Ping(ctx)
	}

	ctx, span := Tracer("goatflow/db").Start(ctx, "db.ping",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("db.system", c.dbSystem)),
	)
	defer span.End()

	err := p.Ping(ctx)
	if err != nil {
		recordDBError(span, err)
	}
	return err
}

func (c *otelConn) CheckNamedValue(nv *driver.NamedValue) error {
	if checker, ok := c.base.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

func (c *otelConn) ResetSession(ctx context.Context) error {
	if resetter, ok := c.base.(driver.SessionResetter); ok {
		return resetter.ResetSession(ctx)
	}
	return nil
}

func (c *otelConn) IsValid() bool {
	if validator, ok := c.base.(driver.Validator); ok {
		return validator.IsValid()
	}
	return true
}

type otelStmt struct {
	base     driver.Stmt
	query    string
	dbSystem string
}

func (s *otelStmt) Close() error  { return s.base.Close() }
func (s *otelStmt) NumInput() int { return s.base.NumInput() }

//nolint:staticcheck // driver.Stmt interface requires Exec.
func (s *otelStmt) Exec(args []driver.Value) (driver.Result, error) {
	//nolint:staticcheck // Legacy driver fallback.
	return s.base.Exec(args)
}

//nolint:staticcheck // driver.Stmt interface requires Query.
func (s *otelStmt) Query(args []driver.Value) (driver.Rows, error) {
	//nolint:staticcheck // Legacy driver fallback.
	return s.base.Query(args)
}

func (s *otelStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	if !Enabled() {
		if ec, ok := s.base.(driver.StmtExecContext); ok {
			return ec.ExecContext(ctx, args)
		}
		return execStmtLegacy(s.base, args)
	}

	ctx, span := startSQLSpan(ctx, s.dbSystem, s.query)
	defer span.End()

	var (
		res driver.Result
		err error
	)
	if ec, ok := s.base.(driver.StmtExecContext); ok {
		res, err = ec.ExecContext(ctx, args)
	} else {
		res, err = execStmtLegacy(s.base, args)
	}
	if err != nil {
		recordDBError(span, err)
	}
	return res, err
}

func (s *otelStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	if !Enabled() {
		if qc, ok := s.base.(driver.StmtQueryContext); ok {
			return qc.QueryContext(ctx, args)
		}
		return queryStmtLegacy(s.base, args)
	}

	ctx, span := startSQLSpan(ctx, s.dbSystem, s.query)

	var (
		rows driver.Rows
		err  error
	)
	if qc, ok := s.base.(driver.StmtQueryContext); ok {
		rows, err = qc.QueryContext(ctx, args)
	} else {
		rows, err = queryStmtLegacy(s.base, args)
	}
	if err != nil {
		recordDBError(span, err)
		span.End()
		return nil, err
	}
	return &otelRows{base: rows, span: span}, nil
}

// otelRows ends the query span when the caller closes the rows, so the
// span covers iteration (Next/Scan) rather than only the initial fetch.
type otelRows struct {
	base driver.Rows
	span trace.Span
	once sync.Once
}

func (r *otelRows) Columns() []string { return r.base.Columns() }

func (r *otelRows) Close() error {
	err := r.base.Close()
	r.once.Do(func() { r.span.End() })
	return err
}

func (r *otelRows) Next(dest []driver.Value) error { return r.base.Next(dest) }

func execStmtLegacy(st driver.Stmt, args []driver.NamedValue) (driver.Result, error) {
	vals := namedToValues(args)
	//nolint:staticcheck // Required when underlying statement does not implement StmtExecContext.
	return st.Exec(vals)
}

func queryStmtLegacy(st driver.Stmt, args []driver.NamedValue) (driver.Rows, error) {
	vals := namedToValues(args)
	//nolint:staticcheck // Required when underlying statement does not implement StmtQueryContext.
	return st.Query(vals)
}

func namedToValues(args []driver.NamedValue) []driver.Value {
	vals := make([]driver.Value, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	return vals
}

type otelTx struct {
	base     driver.Tx
	dbSystem string
}

func (t *otelTx) Commit() error {
	return t.base.Commit()
}

func (t *otelTx) Rollback() error {
	return t.base.Rollback()
}

func startSQLSpan(ctx context.Context, dbSystem, query string) (context.Context, trace.Span) {
	op, table, spanName := summarizeSQL(query)
	attrs := []attribute.KeyValue{
		attribute.String("db.system", dbSystem),
		attribute.String("db.operation.name", op),
	}
	if table != "" {
		attrs = append(attrs, attribute.String("db.collection.name", table))
	}
	return Tracer("goatflow/db").Start(ctx, spanName,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attrs...),
	)
}

func recordDBError(span trace.Span, err error) {
	if isBenignDBError(err) {
		return
	}
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}

func isBenignDBError(err error) bool {
	return err == nil ||
		errors.Is(err, driver.ErrSkip) ||
		errors.Is(err, sql.ErrNoRows) ||
		errors.Is(err, io.EOF)
}

// summarizeSQL derives a safe operation verb and primary table identifier
// without exposing SQL literals, parameters, or full query text.
func summarizeSQL(query string) (op, table, spanName string) {
	cleaned := stripLeadingSQLComments(query)
	tokens := tokenizeSQLHeader(cleaned, 16)
	if len(tokens) == 0 {
		return "SQL", "", "db.query"
	}

	op = strings.ToUpper(tokens[0])
	switch op {
	case "SELECT":
		table = findKeywordTarget(tokens, 1, "FROM")
	case "INSERT":
		table = findKeywordTarget(tokens, 1, "INTO")
		if table == "" && len(tokens) > 1 {
			table = cleanTableIdent(tokens[1])
		}
	case "UPDATE":
		if len(tokens) > 1 {
			table = cleanTableIdent(tokens[1])
		}
	case "DELETE":
		table = findKeywordTarget(tokens, 1, "FROM")
	case "WITH":
		// The main statement verb is the last DML verb at paren depth 0;
		// verbs inside CTE subqueries (depth > 0) do not describe it.
		depth := 0
		mainVerb := -1
		for i := 1; i < len(tokens); i++ {
			switch tokens[i] {
			case "(":
				depth++
			case ")":
				if depth > 0 {
					depth--
				}
			default:
				if depth == 0 {
					switch strings.ToUpper(tokens[i]) {
					case "SELECT", "INSERT", "UPDATE", "DELETE":
						mainVerb = i
					}
				}
			}
		}
		if mainVerb >= 0 {
			op = strings.ToUpper(tokens[mainVerb])
			table = findKeywordTarget(tokens, mainVerb+1, "FROM")
			if op == "UPDATE" && mainVerb+1 < len(tokens) {
				table = cleanTableIdent(tokens[mainVerb+1])
			}
		}
	case "CREATE", "ALTER", "DROP", "TRUNCATE":
		table = findKeywordTarget(tokens, 1, "TABLE")
	}

	if table != "" {
		spanName = fmt.Sprintf("%s %s", op, table)
	} else {
		spanName = op
	}
	return op, table, spanName
}

func stripLeadingSQLComments(s string) string {
	for {
		s = strings.TrimSpace(s)
		switch {
		case strings.HasPrefix(s, "--"):
			if idx := strings.IndexByte(s, '\n'); idx >= 0 {
				s = s[idx+1:]
			} else {
				return ""
			}
		case strings.HasPrefix(s, "/*"):
			if idx := strings.Index(s, "*/"); idx >= 0 {
				s = s[idx+2:]
			} else {
				return ""
			}
		default:
			return s
		}
	}
}

func tokenizeSQLHeader(s string, maxTokens int) []string {
	var tokens []string
	var cur strings.Builder
	for i := 0; i < len(s) && len(tokens) < maxTokens; i++ {
		ch := s[i]
		switch ch {
		case ' ', '\t', '\r', '\n', '(', ')', ',', ';':
			if cur.Len() > 0 {
				tokens = append(tokens, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteByte(ch)
		}
	}
	if cur.Len() > 0 && len(tokens) < maxTokens {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

func findKeywordTarget(tokens []string, start int, keyword string) string {
	for i := start; i < len(tokens)-1; i++ {
		if strings.EqualFold(tokens[i], keyword) {
			// Skip "IF NOT EXISTS" between TABLE and the table name.
			j := i + 1
			for j < len(tokens) && (strings.EqualFold(tokens[j], "IF") ||
				strings.EqualFold(tokens[j], "NOT") ||
				strings.EqualFold(tokens[j], "EXISTS")) {
				j++
			}
			if j < len(tokens) {
				if next := cleanTableIdent(tokens[j]); next != "" && !strings.EqualFold(next, "SELECT") {
					return next
				}
			}
		}
	}
	return ""
}

func cleanTableIdent(tok string) string {
	tok = strings.Trim(tok, "`\"[];,()")
	if tok == "" {
		return ""
	}
	if idx := strings.LastIndexByte(tok, '.'); idx >= 0 && idx+1 < len(tok) {
		tok = tok[idx+1:]
	}
	tok = strings.Trim(tok, "`\"[]")
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return ""
		}
	}
	return tok
}
