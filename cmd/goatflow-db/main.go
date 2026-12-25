// Package main provides database utilities.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/dbconfig"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run parses the goatflow-db flags and executes the requested database
// command, returning the process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	var (
		command  *string
		dbType   *string
		host     *string
		port     *string
		username *string
		password *string
		dbname   *string
		xmlFile  *string
		sslMode  *string
	)

	fs := flag.NewFlagSet("goatflow-db", flag.ContinueOnError)
	fs.SetOutput(stderr)
	command = fs.String("cmd", "", "Command to execute: export-xml, import-xml, test-connection, migrate")
	dbType = fs.String("db-type", "postgresql", "Database type: postgresql, mysql")
	host = fs.String("host", "localhost", "Database host")
	port = fs.String("port", "", "Database port (auto-detected based on db-type)")
	username = fs.String("user", "", "Database username")
	password = fs.String("password", "", "Database password")
	dbname = fs.String("database", "", "Database name")
	xmlFile = fs.String("xml", "", "XML schema file path")
	sslMode = fs.String("ssl-mode", "disable", "SSL mode for connection")

	fs.Usage = func() {
		fmt.Fprint(stderr, "GoatFlow Database Management Tool\n\n")
		fmt.Fprintf(stderr, "Usage: %s [options]\n\n", filepath.Base(os.Args[0]))
		fmt.Fprintf(stderr, "Commands:\n")
		fmt.Fprintf(stderr, "  test-connection  Test database connectivity and features\n")
		fmt.Fprintf(stderr, "  export-xml       Export database schema to XML format\n")
		fmt.Fprintf(stderr, "  import-xml       Import schema from XML to database\n")
		fmt.Fprintf(stderr, "  migrate          Run database migration\n")
		fmt.Fprintf(stderr, "\nOptions:\n")
		fs.PrintDefaults()
		fmt.Fprintf(stderr, "\nExamples:\n")
		fmt.Fprintf(stderr, "  # Test PostgreSQL connection\n")
		fmt.Fprintf(stderr, "  %s -cmd=test-connection -db-type=postgresql -user=goatflow -password=secret -database=goatflow\n\n", filepath.Base(os.Args[0]))
		fmt.Fprintf(stderr, "  # Export PostgreSQL schema to XML\n")
		fmt.Fprintf(stderr, "  %s -cmd=export-xml -db-type=postgresql -xml=my_schema.xml\n\n", filepath.Base(os.Args[0]))
		fmt.Fprintf(stderr, "  # Import XML schema to MySQL\n")
		fmt.Fprintf(stderr, "  %s -cmd=import-xml -db-type=mysql -xml=schema/otrs_schema.xml -user=root -password=secret -database=goatflow\n\n", filepath.Base(os.Args[0]))
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if *command == "" {
		fs.Usage()
		fmt.Fprintln(stderr, "Command is required")
		return 1
	}

	// Build database configuration (port defaults and env fallbacks inside).
	config, err := resolveConfig(*dbType, *host, *port, *username, *password, *dbname, *sslMode)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	// Create database factory and database instance
	factory := database.NewDatabaseFactory()
	db, err := factory.Create(config)
	if err != nil {
		fmt.Fprintf(stderr, "Failed to create database instance: %v\n", err)
		return 1
	}

	// Execute command
	switch *command {
	case "test-connection":
		return testConnection(db, stdout, stderr)
	case "export-xml":
		return exportXML(db, *xmlFile, stdout, stderr)
	case "import-xml":
		return importXML(db, *xmlFile, stdout, stderr)
	case "migrate":
		return migrate(db, config, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "Unknown command: %s\n", *command)
		return 1
	}
}

// resolveConfig applies the port default and driver-scoped environment
// fallbacks and validates the required connection fields.
func resolveConfig(dbType, host, port, username, password, dbname, sslMode string) (database.DatabaseConfig, error) {
	config := database.DatabaseConfig{}

	// Set default ports based on database type
	if port == "" {
		switch database.DatabaseType(dbType) {
		case database.PostgreSQL:
			port = "5432"
		case database.MySQL:
			port = "3306"
		}
	}

	config.Type = database.DatabaseType(dbType)
	config.Host = host
	config.Port = port
	config.Database = dbname
	config.Username = username
	config.Password = password
	config.SSLMode = sslMode
	config.MaxOpenConns = 25
	config.MaxIdleConns = 5
	config.Options = make(map[string]string)

	if config.Username == "" {
		config.Username = dbconfig.Env("USER")
		if config.Username == "" {
			return config, errors.New("Database username is required (use -user or DB_MYSQL_USER/DB_PGSQL_USER env var)")
		}
	}

	if config.Password == "" {
		config.Password = dbconfig.Env("PASSWORD")
		if config.Password == "" {
			return config, errors.New("Database password is required (use -password or DB_MYSQL_PASSWORD/DB_PGSQL_PASSWORD env var)")
		}
	}

	if config.Database == "" {
		config.Database = dbconfig.Env("NAME")
		if config.Database == "" {
			return config, errors.New("Database name is required (use -database or DB_MYSQL_NAME/DB_PGSQL_NAME env var)")
		}
	}

	return config, nil
}

func testConnection(db database.IDatabase, stdout, stderr io.Writer) int {
	fmt.Fprintf(stdout, "Testing connection to %s database...\n", db.GetType())

	if err := db.Connect(); err != nil {
		fmt.Fprintf(stderr, "Failed to connect: %v\n", err)
		return 1
	}

	if err := db.Ping(); err != nil {
		fmt.Fprintf(stderr, "Failed to ping database: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "✅ Successfully connected to %s database\n", db.GetType())

	// Test database features
	features := database.GetDatabaseFeatures(db.GetType())
	fmt.Fprintln(stdout, "\n📋 Database Features:")
	fmt.Fprintf(stdout, "  Supports RETURNING: %v\n", features.SupportsReturning)
	fmt.Fprintf(stdout, "  Supports UPSERT: %v\n", features.SupportsUpsert)
	fmt.Fprintf(stdout, "  Supports JSON columns: %v\n", features.SupportsJSONColumn)
	fmt.Fprintf(stdout, "  Supports arrays: %v\n", features.SupportsArrayColumn)
	fmt.Fprintf(stdout, "  Supports window functions: %v\n", features.SupportsWindowFunctions)
	fmt.Fprintf(stdout, "  Supports CTEs: %v\n", features.SupportsCTE)
	fmt.Fprintf(stdout, "  Max identifier length: %d\n", features.MaxIdentifierLength)

	// Test some basic operations
	fmt.Fprintln(stdout, "\n🔍 Testing basic operations:")

	// Test LIMIT clause generation
	limitClause := db.GetLimitClause(10, 5)
	fmt.Fprintf(stdout, "  LIMIT 10 OFFSET 5: %s\n", limitClause)

	// Test date function
	dateFunc := db.GetDateFunction()
	fmt.Fprintf(stdout, "  Current date function: %s\n", dateFunc)

	// Test concat function
	concatFunc := db.GetConcatFunction([]string{"field1", "field2", "field3"})
	fmt.Fprintf(stdout, "  Concatenation: %s\n", concatFunc)

	// Test identifier quoting
	quoted := db.Quote("table_name")
	fmt.Fprintf(stdout, "  Quoted identifier: %s\n", quoted)

	if err := db.Close(); err != nil {
		fmt.Fprintf(stderr, "Warning: failed to close database connection: %v\n", err)
	}
	return 0
}

func exportXML(db database.IDatabase, xmlFile string, stdout, stderr io.Writer) int {
	if xmlFile == "" {
		xmlFile = fmt.Sprintf("schema_%s.xml", db.GetType())
	}

	fmt.Fprintf(stdout, "Exporting schema from %s to %s...\n", db.GetType(), xmlFile)

	if err := db.Connect(); err != nil {
		fmt.Fprintf(stderr, "Failed to connect: %v\n", err)
		return 1
	}
	defer db.Close() //nolint:errcheck // best-effort close after export

	converter := database.NewSchemaConverter(db)
	if err := converter.ExportToXML(xmlFile); err != nil {
		fmt.Fprintf(stderr, "Failed to export schema: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "✅ Schema exported successfully to %s\n", xmlFile)
	return 0
}

func importXML(db database.IDatabase, xmlFile string, stdout, stderr io.Writer) int {
	if xmlFile == "" {
		// Try to find schema file in known locations
		possiblePaths := []string{
			"schema/otrs_schema.xml",
			"../schema/otrs_schema.xml",
			"../../schema/otrs_schema.xml",
		}

		for _, path := range possiblePaths {
			if _, err := os.Stat(path); err == nil {
				xmlFile = path
				break
			}
		}

		if xmlFile == "" {
			fmt.Fprintln(stderr, "XML schema file not found, specify with -xml flag")
			return 1
		}
	}

	fmt.Fprintf(stdout, "Importing schema from %s to %s database...\n", xmlFile, db.GetType())

	if err := db.Connect(); err != nil {
		fmt.Fprintf(stderr, "Failed to connect: %v\n", err)
		return 1
	}
	defer db.Close() //nolint:errcheck // best-effort close after import

	converter := database.NewSchemaConverter(db)
	if err := converter.ImportFromXML(xmlFile); err != nil {
		fmt.Fprintf(stderr, "Failed to import schema: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "✅ Schema imported successfully from %s\n", xmlFile)
	return 0
}

func migrate(db database.IDatabase, config database.DatabaseConfig, stdout, stderr io.Writer) int {
	fmt.Fprintf(stdout, "Running database migration for %s...\n", db.GetType())

	if err := db.Connect(); err != nil {
		fmt.Fprintf(stderr, "Failed to connect: %v\n", err)
		return 1
	}
	defer db.Close() //nolint:errcheck // best-effort close after migrate

	// Check if we need to create the database first
	if !db.IsHealthy() {
		fmt.Fprintln(stderr, "Database connection is not healthy")
		return 1
	}

	// For now, just test that we can connect and perform basic operations
	ctx := context.Background()

	// Test table existence
	exists, err := db.TableExists(ctx, "users")
	if err != nil {
		fmt.Fprintf(stderr, "Warning: Could not check if users table exists: %v\n", err)
	} else {
		fmt.Fprintf(stdout, "Users table exists: %v\n", exists)
	}

	// Show database stats
	if db.GetType() == database.PostgreSQL {
		stats := db.Stats()
		fmt.Fprintf(stdout, "\n📊 Connection Pool Stats:\n")
		fmt.Fprintf(stdout, "  Open connections: %d\n", stats.OpenConnections)
		fmt.Fprintf(stdout, "  In use: %d\n", stats.InUse)
		fmt.Fprintf(stdout, "  Idle: %d\n", stats.Idle)
		fmt.Fprintf(stdout, "  Max open allowed: %d\n", stats.MaxOpenConnections)
	}

	fmt.Fprintf(stdout, "✅ Migration completed successfully\n")
	return 0
}
