// Package main provides schema discovery utilities.
package main

import (
	"database/sql"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "github.com/lib/pq"
	"gopkg.in/yaml.v2"

	"github.com/goatkit/goatflow/internal/components/dynamic"
	"github.com/goatkit/goatflow/internal/platform/dbconfig"
)

// discoveryBackend is the subset of *dynamic.SchemaDiscovery the CLI
// drives, so tests can substitute a fake without a live database.
type discoveryBackend interface {
	GetTables() ([]dynamic.TableInfo, error)
	GenerateModuleConfig(tableName string) (*dynamic.ModuleConfig, error)
}

type schemaConfig struct {
	host     string
	port     int
	user     string
	password string
	database string
	output   string
	table    string
	verbose  bool
}

// discoveryDeps carries the side-effecting entry points runWithDeps
// needs, so the flow can be exercised without a real PostgreSQL server.
type discoveryDeps struct {
	openDB       func(driver, dsn string) (*sql.DB, error)
	newDiscovery func(db *sql.DB) discoveryBackend
}

func defaultDiscoveryDeps() discoveryDeps {
	return discoveryDeps{
		openDB:       sql.Open,
		newDiscovery: func(db *sql.DB) discoveryBackend { return dynamic.NewSchemaDiscovery(db) },
	}
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run parses flags, discovers schema from PostgreSQL, and writes one
// YAML module per table. Exit codes: 0 all modules generated, 1 usage,
// connection, discovery or per-table failures, 2 flag parse errors.
func run(args []string, stdout, stderr io.Writer) int {
	cfg, code := parseFlags(args, stderr)
	if code != 0 {
		return code
	}
	return runWithDeps(cfg, stdout, stderr, defaultDiscoveryDeps())
}

func parseFlags(args []string, stderr io.Writer) (schemaConfig, int) {
	var cfg schemaConfig
	fs := flag.NewFlagSet("schema-discovery", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&cfg.host, "host", "localhost", "Database host")
	fs.IntVar(&cfg.port, "port", 5432, "Database port")
	fs.StringVar(&cfg.user, "user", "goatflow_user", "Database user")
	// The default is resolved through dbconfig so it follows the active
	// driver (DB_PGSQL_PASSWORD for PostgreSQL), not a flat DB_PASSWORD.
	fs.StringVar(&cfg.password, "password", dbconfig.Env("PASSWORD"), "Database password")
	fs.StringVar(&cfg.database, "database", "goatflow", "Database name")
	fs.StringVar(&cfg.output, "output", "modules/generated", "Output directory for YAML files")
	fs.StringVar(&cfg.table, "table", "", "Specific table to generate (empty for all)")
	fs.BoolVar(&cfg.verbose, "verbose", false, "Verbose output")
	if err := fs.Parse(args); err != nil {
		return cfg, 2
	}
	return cfg, 0
}

// buildConnString renders a postgres:// URL instead of interpolating
// values into a lib/pq keyword/value DSN. The old fmt.Sprintf form
// broke (and could be split) whenever the password, user or database
// contained spaces or DSN metacharacters such as '@', '/' or ':'.
func buildConnString(cfg schemaConfig) (string, error) {
	if strings.TrimSpace(cfg.host) == "" {
		return "", fmt.Errorf("database host must not be empty")
	}
	if cfg.port < 1 || cfg.port > 65535 {
		return "", fmt.Errorf("database port %d out of range 1-65535", cfg.port)
	}
	u := &url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(cfg.user, cfg.password),
		Host:   net.JoinHostPort(cfg.host, fmt.Sprint(cfg.port)),
		Path:   "/" + cfg.database,
		RawQuery: url.Values{
			"sslmode": {"disable"},
		}.Encode(),
	}
	return u.String(), nil
}

func runWithDeps(cfg schemaConfig, stdout, stderr io.Writer, deps discoveryDeps) int {
	dsn, err := buildConnString(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "Failed to build database connection: %v\n", err)
		return 1
	}

	db, err := deps.openDB("postgres", dsn)
	if err != nil {
		fmt.Fprintf(stderr, "Failed to connect to database: %v\n", err)
		return 1
	}
	defer func() { _ = db.Close() }()

	if err := db.Ping(); err != nil {
		fmt.Fprintf(stderr, "Failed to ping database: %v\n", err)
		return 1
	}

	if cfg.verbose {
		fmt.Fprintf(stderr, "Connected to database %s@%s:%d/%s\n", cfg.user, cfg.host, cfg.port, cfg.database)
	}

	if err := os.MkdirAll(cfg.output, 0o750); err != nil {
		fmt.Fprintf(stderr, "Failed to create output directory: %v\n", err)
		return 1
	}

	discovery := deps.newDiscovery(db)

	var tables []dynamic.TableInfo
	if cfg.table != "" {
		tables = []dynamic.TableInfo{{Name: cfg.table}}
	} else {
		tables, err = discovery.GetTables()
		if err != nil {
			fmt.Fprintf(stderr, "Failed to get tables: %v\n", err)
			return 1
		}
	}

	fmt.Fprintf(stderr, "Processing %d tables...\n", len(tables))

	successCount, failCount, skippedCount := processTables(cfg, discovery, tables, stderr)

	fmt.Fprintln(stdout, "\n"+strings.Repeat("=", 50))
	fmt.Fprintf(stdout, "Schema Discovery Complete!\n")
	fmt.Fprintf(stdout, "  Success: %d modules generated\n", successCount)
	fmt.Fprintf(stdout, "  Failed:  %d modules failed\n", failCount)
	fmt.Fprintf(stdout, "  Skipped: %d system tables\n", skippedCount)
	fmt.Fprintf(stdout, "  Output:  %s/\n", cfg.output)
	fmt.Fprintln(stdout, strings.Repeat("=", 50))

	if failCount > 0 {
		return 1
	}
	return 0
}

// processTables generates and writes one YAML file per table, returning
// success/failure/skipped counts. System tables are skipped; a table
// whose name is not a safe single filename component fails rather than
// writing outside the output directory.
func processTables(cfg schemaConfig, discovery discoveryBackend, tables []dynamic.TableInfo, stderr io.Writer) (success, failed, skipped int) {
	for _, table := range tables {
		if shouldSkipTable(table.Name) {
			if cfg.verbose {
				fmt.Fprintf(stderr, "Skipping system table: %s\n", table.Name)
			}
			skipped++
			continue
		}

		fmt.Fprintf(stderr, "Processing table: %s\n", table.Name)

		filename, err := outputFilename(cfg.output, table.Name)
		if err != nil {
			fmt.Fprintf(stderr, "  ❌ Unsafe table name %q: %v\n", table.Name, err)
			failed++
			continue
		}

		module, err := discovery.GenerateModuleConfig(table.Name)
		if err != nil {
			fmt.Fprintf(stderr, "  ❌ Failed to generate module for %s: %v\n", table.Name, err)
			failed++
			continue
		}

		yamlContent, err := yaml.Marshal(module)
		if err != nil {
			fmt.Fprintf(stderr, "  ❌ Failed to generate YAML for %s: %v\n", table.Name, err)
			failed++
			continue
		}

		if err := os.WriteFile(filename, yamlContent, 0o644); err != nil { // #nosec G306 -- generated module YAML lands in the repo and is loaded by the app container like other checked-in modules
			fmt.Fprintf(stderr, "  ❌ Failed to write file for %s: %v\n", table.Name, err)
			failed++
			continue
		}

		fmt.Fprintf(stderr, "  ✅ Generated: %s\n", filename)
		success++
	}
	return success, failed, skipped
}

// outputFilename joins the output directory with "<table>.yaml", refusing
// names that could escape it (separators, ".", ".." or empty). Table
// names come from the database or the -table flag, so this is a
// path-traversal guard, not just cosmetics.
func outputFilename(outputDir, tableName string) (string, error) {
	if tableName == "" || tableName == "." || tableName == ".." ||
		strings.ContainsAny(tableName, "/\\\x00") {
		return "", fmt.Errorf("table name %q is not a plain filename component", tableName)
	}
	return filepath.Join(outputDir, tableName+".yaml"), nil
}

// shouldSkipTable determines if a table should be skipped.
func shouldSkipTable(tableName string) bool {
	// Skip PostgreSQL system tables
	if strings.HasPrefix(tableName, "pg_") ||
		strings.HasPrefix(tableName, "sql_") ||
		tableName == "information_schema" ||
		tableName == "schema_migrations" {
		return true
	}
	return false
}
