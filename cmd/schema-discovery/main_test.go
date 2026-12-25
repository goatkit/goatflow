package main

import (
	"bytes"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/components/dynamic"
)

type fakeDiscovery struct {
	tables    []dynamic.TableInfo
	failFor   map[string]error
	getErr    error
	gotTables bool
}

func (f *fakeDiscovery) GetTables() ([]dynamic.TableInfo, error) {
	f.gotTables = true
	if f.getErr != nil {
		return nil, f.getErr
	}
	return f.tables, nil
}

func (f *fakeDiscovery) GenerateModuleConfig(name string) (*dynamic.ModuleConfig, error) {
	if err := f.failFor[name]; err != nil {
		return nil, err
	}
	cfg := &dynamic.ModuleConfig{}
	cfg.Module.Name = name
	cfg.Module.Table = name
	cfg.Module.Singular = name
	cfg.Module.Plural = name + "s"
	cfg.Module.RoutePrefix = "/admin/dynamic/" + name
	return cfg, nil
}

// openDBFunc returns a deps.openDB that hands back a sqlmock DB whose
// Ping succeeds (or fails when pingErr is set).
func openDBFunc(pingErr error) func(driver, dsn string) (*sql.DB, error) {
	return func(driver, dsn string) (*sql.DB, error) {
		if driver != "postgres" {
			return nil, errors.New("unexpected driver " + driver)
		}
		db, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
		if err != nil {
			return nil, err
		}
		if pingErr != nil {
			mock.ExpectPing().WillReturnError(pingErr)
		} else {
			mock.ExpectPing()
		}
		return db, nil
	}
}

func depsFor(fd *fakeDiscovery, pingErr error) discoveryDeps {
	return discoveryDeps{
		openDB:       openDBFunc(pingErr),
		newDiscovery: func(db *sql.DB) discoveryBackend { return fd },
	}
}

func TestParseFlagsDefaultsAndExplicit(t *testing.T) {
	t.Setenv("DB_DRIVER", "")
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_PGSQL_PASSWORD", "")
	t.Setenv("DB_MYSQL_PASSWORD", "")
	t.Setenv("DB_PASSWORD", "flat-pw")

	var stderr bytes.Buffer
	cfg, code := parseFlags(nil, &stderr)
	require.Equal(t, 0, code)
	assert.Equal(t, "localhost", cfg.host)
	assert.Equal(t, 5432, cfg.port)
	assert.Equal(t, "goatflow_user", cfg.user)
	assert.Equal(t, "flat-pw", cfg.password, "non-postgres default falls back to flat DB_PASSWORD")
	assert.Equal(t, "goatflow", cfg.database)
	assert.Equal(t, "modules/generated", cfg.output)
	assert.Empty(t, cfg.table)
	assert.False(t, cfg.verbose)

	cfg, code = parseFlags([]string{"-host", "db", "-port", "5433", "-password", "secret", "-table", "users", "-verbose"}, &stderr)
	require.Equal(t, 0, code)
	assert.Equal(t, "db", cfg.host)
	assert.Equal(t, 5433, cfg.port)
	assert.Equal(t, "secret", cfg.password)
	assert.Equal(t, "users", cfg.table)
	assert.True(t, cfg.verbose)

	_, code = parseFlags([]string{"-nope"}, &stderr)
	assert.Equal(t, 2, code)
	assert.Contains(t, stderr.String(), "nope")
}

func TestBuildConnStringRoundTripsSpecialPassword(t *testing.T) {
	dsn, err := buildConnString(schemaConfig{
		host: "db.example", port: 5433, user: "app user",
		password: "p@ss w0rd/:='", database: "my db",
	})
	require.NoError(t, err)
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	assert.Equal(t, "postgres", u.Scheme)
	assert.Equal(t, "app user", u.User.Username())
	pw, ok := u.User.Password()
	require.True(t, ok)
	assert.Equal(t, "p@ss w0rd/:='", pw)
	assert.Equal(t, "db.example:5433", u.Host)
	assert.Equal(t, "/my db", u.Path)
	assert.Equal(t, "disable", u.Query().Get("sslmode"))
}

func TestBuildConnStringValidatesHostAndPort(t *testing.T) {
	base := schemaConfig{host: "h", port: 5432, user: "u", database: "d"}
	for _, bad := range []schemaConfig{
		{host: "", port: 5432, user: "u", database: "d"},
		{host: "h", port: 0, user: "u", database: "d"},
		{host: "h", port: 65536, user: "u", database: "d"},
		{host: "h", port: -1, user: "u", database: "d"},
	} {
		_, err := buildConnString(bad)
		assert.Error(t, err, "%+v", bad)
		_ = base
	}
	// IPv6 host is bracketed via JoinHostPort.
	dsn, err := buildConnString(schemaConfig{host: "::1", port: 5432, user: "u", database: "d"})
	require.NoError(t, err)
	assert.Contains(t, dsn, "[::1]:5432")
}

func TestRunWithDepsGeneratesFilesAndSkipsSystemTables(t *testing.T) {
	out := t.TempDir()
	fd := &fakeDiscovery{tables: []dynamic.TableInfo{{Name: "users"}, {Name: "pg_stat"}, {Name: "schema_migrations"}}}
	var stdout, stderr bytes.Buffer
	cfg := schemaConfig{host: "db", port: 5432, user: "u", database: "d", output: out, verbose: true}
	assert.Equal(t, 0, runWithDeps(cfg, &stdout, &stderr, depsFor(fd, nil)))

	data, err := os.ReadFile(filepath.Join(out, "users.yaml"))
	require.NoError(t, err)
	assert.Contains(t, string(data), "name: users")
	assert.Contains(t, string(data), "table: users")
	_, err = os.Stat(filepath.Join(out, "pg_stat.yaml"))
	assert.True(t, os.IsNotExist(err), "system tables must not be generated")

	assert.Contains(t, stdout.String(), "Schema Discovery Complete!")
	assert.Contains(t, stdout.String(), "Success: 1 modules generated")
	assert.Contains(t, stdout.String(), "Failed:  0 modules failed")
	assert.Contains(t, stdout.String(), "Skipped: 2 system tables")
	assert.Contains(t, stderr.String(), "Connected to database u@db:5432/d")
}

func TestRunWithDepsSingleTableSkipsDiscovery(t *testing.T) {
	out := t.TempDir()
	fd := &fakeDiscovery{getErr: errors.New("GetTables must not be called")}
	var stdout, stderr bytes.Buffer
	cfg := schemaConfig{host: "db", port: 5432, user: "u", database: "d", output: out, table: "users"}
	assert.Equal(t, 0, runWithDeps(cfg, &stdout, &stderr, depsFor(fd, nil)))
	assert.False(t, fd.gotTables)
	_, err := os.Stat(filepath.Join(out, "users.yaml"))
	require.NoError(t, err)
}

func TestRunWithDepsPartialFailureExits1(t *testing.T) {
	out := t.TempDir()
	fd := &fakeDiscovery{
		tables:  []dynamic.TableInfo{{Name: "good"}, {Name: "bad"}},
		failFor: map[string]error{"bad": errors.New("no columns")},
	}
	var stdout, stderr bytes.Buffer
	cfg := schemaConfig{host: "db", port: 5432, user: "u", database: "d", output: out}
	assert.Equal(t, 1, runWithDeps(cfg, &stdout, &stderr, depsFor(fd, nil)))
	assert.Contains(t, stdout.String(), "Success: 1 modules generated")
	assert.Contains(t, stdout.String(), "Failed:  1 modules failed")
	assert.Contains(t, stderr.String(), "Failed to generate module for bad")
	_, err := os.Stat(filepath.Join(out, "good.yaml"))
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(out, "bad.yaml"))
	assert.True(t, os.IsNotExist(err))
}

func TestRunWithDepsTraversalTableNameCannotEscapeOutput(t *testing.T) {
	parent := t.TempDir()
	out := filepath.Join(parent, "generated")
	fd := &fakeDiscovery{tables: []dynamic.TableInfo{{Name: "../escape"}, {Name: "users"}}}
	var stdout, stderr bytes.Buffer
	cfg := schemaConfig{host: "db", port: 5432, user: "u", database: "d", output: out}
	assert.Equal(t, 1, runWithDeps(cfg, &stdout, &stderr, depsFor(fd, nil)))
	_, err := os.Stat(filepath.Join(parent, "escape.yaml"))
	assert.True(t, os.IsNotExist(err), "traversal name must not write outside the output dir")
	assert.Contains(t, stderr.String(), "Unsafe table name")
	// The well-formed table still generated.
	_, err = os.Stat(filepath.Join(out, "users.yaml"))
	require.NoError(t, err)
}

func TestRunWithDepsConnectionAndDiscoveryErrors(t *testing.T) {
	cfg := schemaConfig{host: "db", port: 5432, user: "u", database: "d", output: t.TempDir()}

	var stdout, stderr bytes.Buffer
	badOpen := discoveryDeps{
		openDB:       func(driver, dsn string) (*sql.DB, error) { return nil, errors.New("refused") },
		newDiscovery: func(db *sql.DB) discoveryBackend { return &fakeDiscovery{} },
	}
	assert.Equal(t, 1, runWithDeps(cfg, &stdout, &stderr, badOpen))
	assert.Contains(t, stderr.String(), "Failed to connect to database")

	stdout.Reset()
	stderr.Reset()
	assert.Equal(t, 1, runWithDeps(cfg, &stdout, &stderr, depsFor(&fakeDiscovery{}, errors.New("ping failed"))))
	assert.Contains(t, stderr.String(), "Failed to ping database")

	stdout.Reset()
	stderr.Reset()
	assert.Equal(t, 1, runWithDeps(cfg, &stdout, &stderr, depsFor(&fakeDiscovery{getErr: errors.New("no tables")}, nil)))
	assert.Contains(t, stderr.String(), "Failed to get tables")
}

func TestRunBadFlagAndBadPort(t *testing.T) {
	var stdout, stderr bytes.Buffer
	assert.Equal(t, 2, run([]string{"-bogus"}, &stdout, &stderr))
	assert.Equal(t, 1, run([]string{"-port", "0"}, &stdout, &stderr))
	assert.Contains(t, stderr.String(), "out of range")
}

func TestOutputFilenameRejectsTraversal(t *testing.T) {
	for _, name := range []string{"", ".", "..", "../x", "a/b", `a\b`, "a\x00b"} {
		_, err := outputFilename("/out", name)
		assert.Error(t, err, "name %q", name)
	}
	got, err := outputFilename("/out", "users")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join("/out", "users.yaml"), got)
}

func TestShouldSkipTable(t *testing.T) {
	for _, name := range []string{"pg_authid", "sql_x", "information_schema", "schema_migrations"} {
		assert.True(t, shouldSkipTable(name), name)
	}
	for _, name := range []string{"users", "tickets", "pgx", "schema_migrations2", ""} {
		assert.False(t, shouldSkipTable(name), name)
	}
	assert.True(t, strings.HasPrefix("pg_stat", "pg_"))
}
