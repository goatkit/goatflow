// Package lambda provides JavaScript execution capabilities for dynamic modules
package lambda

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/dop251/goja"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// ExecutionContext provides safe access to data and operations for lambda functions.
type ExecutionContext struct {
	Item map[string]interface{} `json:"item"`
	DB   *SafeDBInterface       `json:"db"`
}

// Caps on a single lambda query result, so one query cannot exhaust memory
// by returning an unbounded result set.
const (
	MaxLambdaQueryRows  = 1000
	MaxLambdaQueryBytes = 1 << 20 // 1 MiB of estimated value payload
)

// defaultLambdaQueryTimeout bounds a query when the caller's context has
// no earlier deadline.
const defaultLambdaQueryTimeout = 5 * time.Second

// SafeDBInterface provides read-only database access for lambda functions.
type SafeDBInterface struct {
	db     database.IDatabase
	sqlErr error
}

// SQLError returns the first query a lambda issued that the database layer
// rejects ($N placeholders, stacked statements). Such a query is a module
// configuration bug, not a data problem, so callers should fail the request.
func (db *SafeDBInterface) SQLError() error {
	return db.sqlErr
}

// checkPortableSQL runs the database layer's query validation without letting
// its panic escape, recording the first rejection.
func (db *SafeDBInterface) checkPortableSQL(query string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("invalid lambda SQL: %v", r)
			if db.sqlErr == nil {
				db.sqlErr = err
			}
		}
	}()
	database.ConvertPlaceholders(query)
	return nil
}

// SafeRow provides access to query results.
type SafeRow struct {
	data map[string]interface{}
}

// SafeRows provides access to multiple query results.
type SafeRows struct {
	rows []map[string]interface{}
}

// Engine manages JavaScript lambda execution with security constraints.
type Engine struct {
	runtime *goja.Runtime
	ctx     context.Context
}

// LambdaConfig holds configuration for lambda execution.
type LambdaConfig struct {
	TimeoutMs     int64 `yaml:"timeout_ms" json:"timeout_ms"`
	MemoryLimitMB int64 `yaml:"memory_limit_mb" json:"memory_limit_mb"`
}

// DefaultLambdaConfig returns safe default configuration.
func DefaultLambdaConfig() LambdaConfig {
	return LambdaConfig{
		TimeoutMs:     5000, // 5 second timeout
		MemoryLimitMB: 32,   // 32MB memory limit
	}
}

// NewEngine creates a new JavaScript execution engine.
func NewEngine(ctx context.Context) (*Engine, error) {
	runtime := goja.New()
	return &Engine{
		runtime: runtime,
		ctx:     ctx,
	}, nil
}

// Close properly disposes of the JavaScript runtime.
func (e *Engine) Close() {
	// Goja runtime doesn't need explicit disposal
	e.runtime = nil
}

// ExecuteLambda executes a JavaScript lambda function with the given context.
func (e *Engine) ExecuteLambda(code string, execCtx ExecutionContext, config LambdaConfig) (string, error) {
	// Create fresh runtime for each execution to ensure isolation
	runtime := goja.New()

	// Set execution timeout
	timeoutCtx, cancel := context.WithTimeout(e.ctx, time.Duration(config.TimeoutMs)*time.Millisecond)
	defer cancel()

	// Inject safe global objects, bound to the execution timeout so a
	// query cannot outlive the lambda itself.
	if err := e.injectGlobals(runtime, execCtx, timeoutCtx); err != nil {
		return "", fmt.Errorf("lambda setup error: %w", err)
	}

	// Wrap the code in a function to ensure return value
	wrappedCode := fmt.Sprintf(`
		(function() {
			try {
				%s
			} catch (error) {
				return 'Error: ' + error.message;
			}
		})()
	`, code)

	// Execute with timeout using goroutine
	type result struct {
		value goja.Value
		error error
	}
	resultCh := make(chan result, 1)

	go func() {
		defer func() {
			// A panic here would bypass gin's recovery (different goroutine) and
			// take the whole server down; turn it into an execution error.
			if r := recover(); r != nil {
				resultCh <- result{error: fmt.Errorf("lambda panicked: %v", r)}
			}
		}()
		val, err := runtime.RunString(wrappedCode)
		resultCh <- result{value: val, error: err}
	}()

	select {
	case <-timeoutCtx.Done():
		runtime.Interrupt("execution timeout")
		return "", fmt.Errorf("lambda execution timeout after %dms", config.TimeoutMs)
	case res := <-resultCh:
		if res.error != nil {
			return "", fmt.Errorf("lambda execution error: %w", res.error)
		}
		return res.value.String(), nil
	}
}

// injectGlobals provides safe access to data and utilities in the JavaScript context.
func (e *Engine) injectGlobals(runtime *goja.Runtime, execCtx ExecutionContext, queryCtx context.Context) error {
	// Set item data directly as JavaScript object
	if err := runtime.Set("item", execCtx.Item); err != nil {
		return err
	}

	// Create database interface object
	dbObj := runtime.NewObject()

	// Add queryRow method
	if err := dbObj.Set("queryRow", func(call goja.FunctionCall) goja.Value {
		return e.handleQueryRow(runtime, call, execCtx.DB, queryCtx)
	}); err != nil {
		return err
	}

	// Add query method
	if err := dbObj.Set("query", func(call goja.FunctionCall) goja.Value {
		return e.handleQuery(runtime, call, execCtx.DB, queryCtx)
	}); err != nil {
		return err
	}

	if err := runtime.Set("db", dbObj); err != nil {
		return err
	}

	// Inject safe utility functions
	return e.injectUtilities(runtime)
}

// injectUtilities provides safe utility functions.
func (e *Engine) injectUtilities(runtime *goja.Runtime) error {
	// Add formatDate utility
	return runtime.Set("formatDate", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) < 1 {
			return runtime.ToValue("")
		}

		dateStr := call.Arguments[0].String()
		if dateStr == "" || dateStr == "null" {
			return runtime.ToValue("-")
		}

		// Try to parse and format the date
		if parsedTime, err := time.Parse(time.RFC3339, dateStr); err == nil {
			formatted := parsedTime.Format("Jan 2, 2006 3:04 PM")
			return runtime.ToValue(formatted)
		}

		// Return original if parsing fails
		return runtime.ToValue(dateStr)
	})
}

// jsArgs converts JS arguments preserving Go types via Export(): numbers
// stay numeric, booleans stay boolean, null stays nil — stringifying them
// (the old behaviour) broke typed comparisons in SQL.
func jsArgs(call goja.FunctionCall) []interface{} {
	args := make([]interface{}, len(call.Arguments)-1)
	for i := 1; i < len(call.Arguments); i++ {
		args[i-1] = call.Arguments[i].Export()
	}
	return args
}

// handleQueryRow executes a single-row query safely.
func (e *Engine) handleQueryRow(runtime *goja.Runtime, call goja.FunctionCall, db *SafeDBInterface, queryCtx context.Context) goja.Value {
	if len(call.Arguments) < 1 {
		return runtime.ToValue("Error: queryRow requires at least 1 argument")
	}
	if db == nil || db.db == nil {
		return runtime.ToValue("Error: no database available")
	}
	query := call.Arguments[0].String()
	if !isReadOnlyQuery(query) {
		return runtime.ToValue("Error: Only SELECT queries are allowed")
	}
	if queryCtx == nil {
		queryCtx = context.Background()
	}
	// sql-converted: SafeDBInterface.QueryRowContext converts ? -> $N
	result, err := db.QueryRowContext(queryCtx, query, jsArgs(call)...)
	if err != nil {
		if db.SQLError() != nil {
			panic(runtime.NewGoError(err))
		}
		return runtime.ToValue(fmt.Sprintf("Error: %v", err))
	}
	if len(result.data) == 0 {
		return runtime.ToValue("")
	}
	// For single values, return the value directly, preserving its type.
	if len(result.data) == 1 {
		for _, value := range result.data {
			return runtime.ToValue(value)
		}
	}
	// For multiple columns, return as object.
	return runtime.ToValue(result.data)
}

// handleQuery executes a multi-row query safely.
func (e *Engine) handleQuery(runtime *goja.Runtime, call goja.FunctionCall, db *SafeDBInterface, queryCtx context.Context) goja.Value {
	if len(call.Arguments) < 1 {
		return runtime.ToValue("Error: query requires at least 1 argument")
	}
	if db == nil || db.db == nil {
		return runtime.ToValue("Error: no database available")
	}
	query := call.Arguments[0].String()
	if !isReadOnlyQuery(query) {
		return runtime.ToValue("Error: Only SELECT queries are allowed")
	}
	if queryCtx == nil {
		queryCtx = context.Background()
	}
	// sql-converted: SafeDBInterface.QueryContext converts ? -> $N
	result, err := db.QueryContext(queryCtx, query, jsArgs(call)...)
	if err != nil {
		if db.SQLError() != nil {
			panic(runtime.NewGoError(err))
		}
		return runtime.ToValue(fmt.Sprintf("Error: %v", err))
	}
	// Convert results to JavaScript array.
	return runtime.ToValue(result.rows)
}

// QueryRow executes a query that returns a single row inside a read-only transaction.
func (db *SafeDBInterface) QueryRow(query string, args ...interface{}) (*SafeRow, error) {
	// sql-converted: QueryRowContext converts ? -> $N
	return db.QueryRowContext(context.Background(), query, args...)
}

// QueryRowContext executes a query that returns a single row inside a
// read-only transaction, bound to ctx (capped at defaultLambdaQueryTimeout).
// All returned columns are scanned, not just the first.
func (db *SafeDBInterface) QueryRowContext(ctx context.Context, query string, args ...interface{}) (*SafeRow, error) {
	if db == nil || db.db == nil {
		return nil, fmt.Errorf("no database available")
	}
	if !isReadOnlyQuery(query) {
		return nil, fmt.Errorf("only SELECT queries are allowed")
	}
	if err := db.checkPortableSQL(query); err != nil {
		return nil, err
	}
	query = database.ConvertPlaceholders(query)
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, defaultLambdaQueryTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	tx, err := db.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := &SafeRow{data: make(map[string]interface{})}
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return result, nil // no rows: empty result, as before
	}
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	values := make([]interface{}, len(columns))
	valuePtrs := make([]interface{}, len(columns))
	for i := range values {
		valuePtrs[i] = &values[i]
	}
	if err := rows.Scan(valuePtrs...); err != nil {
		return nil, err
	}
	for i, col := range columns {
		result.data[col] = textValue(values[i])
	}
	return result, rows.Err()
}

// Query executes a query that returns multiple rows inside a read-only transaction.
func (db *SafeDBInterface) Query(query string, args ...interface{}) (*SafeRows, error) {
	// sql-converted: QueryContext converts ? -> $N
	return db.QueryContext(context.Background(), query, args...)
}

// QueryContext executes a query inside a read-only transaction, bound to
// ctx (capped at defaultLambdaQueryTimeout). Results are capped at
// MaxLambdaQueryRows rows / MaxLambdaQueryBytes estimated payload; hitting
// a cap is an error, not silent truncation.
func (db *SafeDBInterface) QueryContext(ctx context.Context, query string, args ...interface{}) (*SafeRows, error) {
	if db == nil || db.db == nil {
		return nil, fmt.Errorf("no database available")
	}
	if !isReadOnlyQuery(query) {
		return nil, fmt.Errorf("only SELECT queries are allowed")
	}
	if err := db.checkPortableSQL(query); err != nil {
		return nil, err
	}
	query = database.ConvertPlaceholders(query)
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, defaultLambdaQueryTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	tx, err := db.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := &SafeRows{rows: make([]map[string]interface{}, 0)}
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}

	var totalBytes int64
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(result.rows) >= MaxLambdaQueryRows {
			return nil, fmt.Errorf("lambda query result exceeds %d row limit", MaxLambdaQueryRows)
		}
		values := make([]interface{}, len(columns))
		valuePtrs := make([]interface{}, len(columns))
		for i := range values {
			valuePtrs[i] = &values[i]
		}
		if err := rows.Scan(valuePtrs...); err != nil {
			return nil, err
		}
		rowData := make(map[string]interface{}, len(columns))
		for i, col := range columns {
			rowData[col] = textValue(values[i])
			totalBytes += estimatedSize(values[i])
		}
		if totalBytes > MaxLambdaQueryBytes {
			return nil, fmt.Errorf("lambda query result exceeds %d byte limit", MaxLambdaQueryBytes)
		}
		result.rows = append(result.rows, rowData)
	}
	return result, rows.Err()
}

// estimatedSize is a cheap payload estimate for the byte cap.
func estimatedSize(v interface{}) int64 {
	switch t := v.(type) {
	case nil:
		return 0
	case []byte:
		return int64(len(t))
	case string:
		return int64(len(t))
	default:
		return int64(len(fmt.Sprintf("%v", v)))
	}
}

// textValue turns driver byte slices into strings: MySQL returns VARCHAR/TEXT
// as []byte when scanning into interface{}, which would reach JavaScript as a
// number array instead of the text PostgreSQL yields.
func textValue(v interface{}) interface{} {
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	return v
}

// NewSafeDBInterface creates a new safe database interface.
func NewSafeDBInterface(db database.IDatabase) *SafeDBInterface {
	return &SafeDBInterface{db: db}
}

var readOnlyDangerousKeywords = []string{
	"INSERT", "UPDATE", "DELETE", "DROP", "ALTER", "CREATE",
	"TRUNCATE", "REPLACE", "MERGE", "CALL", "EXEC", "EXECUTE",
	"WITH", "INTO", "PRAGMA", "VACUUM", "ATTACH", "DETACH",
	"GRANT", "REVOKE", "COPY", "REINDEX",
}

// isReadOnlyQuery validates that a query is safe (read-only). Comments and
// string literals are stripped and all whitespace collapsed to a single
// space before scanning, so `SELECT/**/INTO` or `SELECT\tINTO` cannot
// smuggle a keyword past the check.
func isReadOnlyQuery(query string) bool {
	norm := normalizeSQLForCheck(query)
	if norm == "" {
		return false
	}
	fields := strings.Fields(norm)
	if len(fields) == 0 || !strings.EqualFold(fields[0], "SELECT") {
		return false
	}
	padded := " " + strings.ToUpper(norm) + " "
	for _, kw := range readOnlyDangerousKeywords {
		if strings.Contains(padded, " "+kw+" ") {
			return false
		}
	}
	return true
}

// normalizeSQLForCheck upper-cases nothing (caller does), collapses every
// run of whitespace to one space, replaces SQL comments with a space, and
// replaces string/identifier literals with a placeholder so keywords inside
// them are neither false positives nor hiding places.
func normalizeSQLForCheck(query string) string {
	var b strings.Builder
	pendingSpace := false
	flushSpace := func() {
		if pendingSpace && b.Len() > 0 {
			b.WriteByte(' ')
		}
		pendingSpace = false
	}
	runes := []rune(query)
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		// Line comment: -- ... \n
		if c == '-' && i+1 < len(runes) && runes[i+1] == '-' {
			for i < len(runes) && runes[i] != '\n' {
				i++
			}
			pendingSpace = true
			continue
		}
		// Block comment: /* ... */
		if c == '/' && i+1 < len(runes) && runes[i+1] == '*' {
			i += 2
			for i+1 < len(runes) && !(runes[i] == '*' && runes[i+1] == '/') {
				i++
			}
			i++ // skip closing '/'
			pendingSpace = true
			continue
		}
		// String literal '...' ('' is an escaped quote) -> placeholder.
		if c == '\'' {
			i++
			for i < len(runes) {
				if runes[i] == '\'' {
					if i+1 < len(runes) && runes[i+1] == '\'' {
						i += 2
						continue
					}
					break
				}
				i++
			}
			flushSpace()
			b.WriteString("'?'")
			pendingSpace = true
			continue
		}
		// Quoted identifier "..." or `...` -> placeholder.
		if c == '"' || c == '`' {
			quote := c
			i++
			for i < len(runes) && runes[i] != quote {
				i++
			}
			flushSpace()
			b.WriteString("`?`")
			pendingSpace = true
			continue
		}
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f' {
			pendingSpace = true
			continue
		}
		flushSpace()
		b.WriteRune(c)
	}
	return strings.TrimSpace(b.String())
}
