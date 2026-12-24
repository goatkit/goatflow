package sysconfig

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Reset must restore the cached EffectiveValue from sysconfig_default, not
// leave the last Set value behind once the override is dropped.
func TestResetRestoresCachedDefault(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	m := NewManager(db)
	m.settings["App.Name"] = &Setting{
		ID: 1, Name: "App.Name", EffectiveValue: "modified",
		UserModificationPossible: true,
	}
	m.overrides["App.Name"] = "modified"

	mock.ExpectQuery("SELECT effective_value FROM sysconfig_default").
		WithArgs("App.Name").
		WillReturnRows(sqlmock.NewRows([]string{"effective_value"}).AddRow("default-value"))
	mock.ExpectExec("DELETE FROM sysconfig_modified").
		WithArgs("App.Name").
		WillReturnResult(sqlmock.NewResult(0, 1))
	// Get after Reset falls through to the modified table, which is empty.
	mock.ExpectQuery("SELECT effective_value").
		WillReturnError(sql.ErrNoRows)

	require.NoError(t, m.Reset("App.Name", 7))
	val, err := m.Get("App.Name")
	require.NoError(t, err)
	assert.Equal(t, "default-value", val)
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- Fake driver for the concurrent-Set test: records the last DB write. ---

type fakeSysconfigStore struct {
	mu       sync.Mutex
	dbValue  string
	slowSeen chan struct{}
	slowOnce sync.Once
}

var fakeSysconfigCurrent *fakeSysconfigStore

func init() {
	sql.Register("sysconfig-fake-hunt5", &fakeSysconfigDriver{})
}

type fakeSysconfigDriver struct{}

func (d *fakeSysconfigDriver) Open(string) (driver.Conn, error) {
	return &fakeSysconfigConn{store: fakeSysconfigCurrent}, nil
}

type fakeSysconfigConn struct{ store *fakeSysconfigStore }

func (c *fakeSysconfigConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare not supported")
}
func (c *fakeSysconfigConn) Close() error { return nil }
func (c *fakeSysconfigConn) Begin() (driver.Tx, error) {
	return nil, errors.New("transactions not supported")
}

type fakeSysconfigResult struct{ lastID, affected int64 }

func (r fakeSysconfigResult) LastInsertId() (int64, error) { return r.lastID, nil }
func (r fakeSysconfigResult) RowsAffected() (int64, error) { return r.affected, nil }

func (c *fakeSysconfigConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	switch {
	case strings.Contains(query, "UPDATE sysconfig_modified"):
		value, _ := args[0].Value.(string)
		if value == "slow" {
			c.store.slowOnce.Do(func() { close(c.store.slowSeen) })
			// Slow DB write: without writeMu the fast Set writes and
			// refreshes first, then this write lands but the cache is
			// refreshed last with the stale value.
			time.Sleep(80 * time.Millisecond)
		}
		c.store.mu.Lock()
		c.store.dbValue = value
		c.store.mu.Unlock()
		return fakeSysconfigResult{affected: 1}, nil
	case strings.Contains(query, "INSERT INTO sysconfig_modified"):
		value, _ := args[2].Value.(string)
		c.store.mu.Lock()
		c.store.dbValue = value
		c.store.mu.Unlock()
		return fakeSysconfigResult{lastID: 1, affected: 1}, nil
	}
	return nil, errors.New("unexpected exec: " + query)
}

func (c *fakeSysconfigConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	return &fakeSysconfigRows{cols: []string{"effective_value"}}, nil
}

type fakeSysconfigRows struct{ cols []string }

func (r *fakeSysconfigRows) Columns() []string { return r.cols }
func (r *fakeSysconfigRows) Close() error      { return nil }
func (r *fakeSysconfigRows) Next([]driver.Value) error {
	return io.EOF
}

// Concurrent Sets must leave the cache and the DB holding the same value:
// the DB write and the cache refresh are serialized together.
func TestConcurrentSetsLeaveCacheMatchingDB(t *testing.T) {
	store := &fakeSysconfigStore{slowSeen: make(chan struct{})}
	fakeSysconfigCurrent = store

	db, err := sql.Open("sysconfig-fake-hunt5", "")
	require.NoError(t, err)
	defer db.Close()

	m := NewManager(db)
	m.settings["App.Name"] = &Setting{
		ID: 1, Name: "App.Name", EffectiveValue: "orig",
		UserModificationPossible: true,
	}

	errs := make(chan error, 2)
	go func() { errs <- m.Set("App.Name", "slow", 7) }()
	<-store.slowSeen // slow Set is inside its DB write (80ms)
	fastDone := make(chan error, 1)
	go func() { fastDone <- m.Set("App.Name", "fast", 7) }()
	// Without writeMu the fast Set completes immediately, before the slow
	// write lands, and the two then refresh the cache in write order.
	select {
	case err := <-fastDone:
		require.NoError(t, err)
		t.Fatal("fast Set completed while slow Set was still writing: Sets are not serialized")
	case <-time.After(30 * time.Millisecond):
		// Still blocked behind the slow Set, as serialization requires.
	}
	require.NoError(t, <-errs)
	require.NoError(t, <-fastDone)

	store.mu.Lock()
	dbValue := store.dbValue
	store.mu.Unlock()
	val, err := m.Get("App.Name")
	require.NoError(t, err)
	assert.Equal(t, dbValue, val, "cache must match the last DB write")
	assert.Equal(t, "fast", val)
}
