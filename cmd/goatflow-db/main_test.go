package main

import (
	"bytes"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goatkit/goatflow/internal/platform/dbconfig"
)

func TestRunRequiresCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(nil, &stdout, &stderr); code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "GoatFlow Database Management Tool") {
		t.Errorf("usage not printed to stderr:\n%s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "Command is required") {
		t.Errorf("missing required-command message:\n%s", stderr.String())
	}
}

func TestRunFlagErrors(t *testing.T) {
	var stdout, stderr bytes.Buffer
	// Unknown flag: flag package prints the error and usage; exit 2.
	if code := run([]string{"-bogus"}, &stdout, &stderr); code != 2 {
		t.Errorf("unknown flag exit = %d, want 2 (stderr: %s)", code, stderr.String())
	}
	stderr.Reset()
	// -h prints usage and exits 0.
	if code := run([]string{"-h"}, &stdout, &stderr); code != 0 {
		t.Errorf("-h exit = %d, want 0", code)
	}
	if !strings.Contains(stderr.String(), "Usage:") {
		t.Errorf("-h did not print usage:\n%s", stderr.String())
	}
}

func TestRunUnknownCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-cmd=bogus", "-user=u", "-password=p", "-database=d"}, &stdout, &stderr)
	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Unknown command: bogus") {
		t.Errorf("stderr = %s", stderr.String())
	}
}

func TestRunMissingCredentials(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	t.Setenv("DB_DRIVER", "mysql")
	t.Setenv("DB_MYSQL_USER", "")
	t.Setenv("DB_USER", "")
	t.Setenv("DB_MYSQL_PASSWORD", "")
	t.Setenv("DB_PASSWORD", "")
	t.Setenv("DB_MYSQL_NAME", "")
	t.Setenv("DB_NAME", "")

	var stdout, stderr bytes.Buffer
	if code := run([]string{"-cmd=test-connection"}, &stdout, &stderr); code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Database username is required") {
		t.Errorf("stderr = %s", stderr.String())
	}
}

func TestResolveConfigPortDefaults(t *testing.T) {
	cases := []struct {
		dbType string
		want   string
	}{
		{"postgresql", "5432"},
		{"mysql", "3306"},
		{"mariadb", ""}, // not a known type: no default port
	}
	for _, tc := range cases {
		cfg, err := resolveConfig(tc.dbType, "h", "", "u", "p", "d", "disable")
		if err != nil {
			t.Fatalf("%s: %v", tc.dbType, err)
		}
		if cfg.Port != tc.want {
			t.Errorf("%s default port = %q, want %q", tc.dbType, cfg.Port, tc.want)
		}
	}

	// An explicit port wins.
	cfg, _ := resolveConfig("postgresql", "h", "6000", "u", "p", "d", "disable")
	if cfg.Port != "6000" {
		t.Errorf("explicit port = %q", cfg.Port)
	}
	if cfg.MaxOpenConns != 25 || cfg.MaxIdleConns != 5 {
		t.Errorf("pool settings = %+v", cfg)
	}
}

func TestResolveConfigEnvFallback(t *testing.T) {
	// MySQL driver: flat DB_* fallback is honored.
	t.Setenv("TEST_DB_DRIVER", "mysql")
	t.Setenv("DB_DRIVER", "mysql")
	t.Setenv("DB_MYSQL_USER", "")
	t.Setenv("DB_USER", "flatuser")
	t.Setenv("DB_PASSWORD", "flatpass")
	t.Setenv("DB_NAME", "flatname")
	cfg, err := resolveConfig("mysql", "h", "", "", "", "", "disable")
	if err != nil {
		t.Fatalf("mysql fallback: %v", err)
	}
	if cfg.Username != "flatuser" || cfg.Password != "flatpass" || cfg.Database != "flatname" {
		t.Errorf("mysql fallback = %+v", cfg)
	}

	// PostgreSQL driver: namespaced DB_PGSQL_* only; flat values must not leak.
	t.Setenv("TEST_DB_DRIVER", "postgresql")
	t.Setenv("DB_DRIVER", "postgresql")
	t.Setenv("DB_PGSQL_USER", "pguser")
	t.Setenv("DB_PGSQL_PASSWORD", "pgpass")
	t.Setenv("DB_PGSQL_NAME", "pgname")
	cfg, err = resolveConfig("postgresql", "h", "", "", "", "", "disable")
	if err != nil {
		t.Fatalf("postgres fallback: %v", err)
	}
	if cfg.Username != "pguser" || cfg.Password != "pgpass" || cfg.Database != "pgname" {
		t.Errorf("postgres fallback = %+v", cfg)
	}

	// Missing everything is an error, naming the env vars to use.
	t.Setenv("DB_PGSQL_USER", "")
	t.Setenv("DB_PGSQL_PASSWORD", "")
	t.Setenv("DB_PGSQL_NAME", "")
	_, err = resolveConfig("postgresql", "h", "", "", "", "", "disable")
	if err == nil || !strings.Contains(err.Error(), "DB_PGSQL_USER") {
		t.Errorf("expected username error, got %v", err)
	}
}

func TestRunUnreachableDatabase(t *testing.T) {
	// Port 1 refuses connections quickly for either driver.
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"-cmd=test-connection", "-db-type=postgresql",
		"-host=127.0.0.1", "-port=1", "-user=u", "-password=p", "-database=d",
	}, &stdout, &stderr)
	if code != 1 {
		t.Errorf("exit = %d, want 1 (stdout: %s)", code, stdout.String())
	}
	if !strings.Contains(stderr.String(), "Failed to connect") {
		t.Errorf("stderr = %s", stderr.String())
	}
}

func TestRunBadType(t *testing.T) {
	// An unsupported db-type gets no default port; the factory rejects it.
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"-cmd=test-connection", "-db-type=oracle",
		"-user=u", "-password=p", "-database=d",
	}, &stdout, &stderr)
	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Failed to create database instance") {
		t.Errorf("stderr = %s", stderr.String())
	}
}

// testDBArgs builds goatflow-db flags pointing at the suite's test database.
// It skips unless GOATFLOW_TEST_DB_READY=1, matching the storage-tool tests.
func testDBArgs(t *testing.T) []string {
	t.Helper()
	if os.Getenv("GOATFLOW_TEST_DB_READY") != "1" {
		t.Skip("needs the test database (GOATFLOW_TEST_DB_READY=1)")
	}
	if os.Getenv("TEST_DB_HOST") == "" {
		t.Skip("test database environment not configured")
	}
	dbType := "mysql"
	if dbconfig.IsPostgres() {
		dbType = "postgresql"
	}
	return []string{
		"-db-type=" + dbType,
		"-host=" + os.Getenv("TEST_DB_HOST"),
		"-port=" + os.Getenv("TEST_DB_PORT"),
		"-user=" + os.Getenv("TEST_DB_USER"),
		"-password=" + os.Getenv("TEST_DB_PASSWORD"),
		"-database=" + os.Getenv("TEST_DB_NAME"),
	}
}

func TestRunTestConnectionLiveDB(t *testing.T) {
	args := append(testDBArgs(t), "-cmd=test-connection")
	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "Successfully connected") {
		t.Errorf("output missing success:\n%s", out)
	}
	for _, want := range []string{"Supports RETURNING", "LIMIT 10 OFFSET 5", "Quoted identifier"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestRunMigrateLiveDB(t *testing.T) {
	args := append(testDBArgs(t), "-cmd=migrate")
	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Migration completed successfully") {
		t.Errorf("output = %s", stdout.String())
	}
}

func TestRunExportXMLLiveDB(t *testing.T) {
	if !dbconfig.IsPostgres() {
		t.Skip("schema export is only implemented for PostgreSQL")
	}
	dir := t.TempDir()
	xmlPath := filepath.Join(dir, "schema.xml")
	args := append(testDBArgs(t), "-cmd=export-xml", "-xml="+xmlPath)
	var stdout, stderr bytes.Buffer
	if code := run(args, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr.String())
	}
	data, err := os.ReadFile(xmlPath)
	if err != nil {
		t.Fatal(err)
	}
	var payload any
	if err := xml.Unmarshal(data, &payload); err != nil {
		t.Errorf("exported file is not well-formed XML: %v\n%s", err, truncate(string(data), 200))
	}
	if len(data) == 0 {
		t.Error("exported XML is empty")
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}