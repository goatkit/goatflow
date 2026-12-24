package dbconfig

import "testing"

// A PostgreSQL deployment must not fall back to the flat DB_* variables:
// a flat DB_HOST naming a MySQL host would silently retarget it.
func TestEnvPostgresIgnoresLegacyFlatFallback(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "postgres")
	t.Setenv("DB_PGSQL_HOST", "")
	t.Setenv("DB_HOST", "mysql-host")

	if got := Env("HOST"); got != "" {
		t.Fatalf("Env(HOST) = %q, want empty for postgres without DB_PGSQL_HOST", got)
	}
	if got := EnvDefault("HOST", "fallback"); got != "fallback" {
		t.Fatalf("EnvDefault(HOST) = %q, want fallback", got)
	}
}

func TestEnvPostgresUsesNamespacedVar(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "postgresql")
	t.Setenv("DB_PGSQL_HOST", "pg-host")
	t.Setenv("DB_HOST", "mysql-host")
	if got := Env("HOST"); got != "pg-host" {
		t.Fatalf("Env(HOST) = %q, want pg-host", got)
	}
}

// MySQL keeps the legacy flat fallback for test targets and scripts.
func TestEnvMySQLKeepsLegacyFlatFallback(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "mysql")
	t.Setenv("DB_MYSQL_HOST", "")
	t.Setenv("DB_HOST", "mysql-host")
	if got := Env("HOST"); got != "mysql-host" {
		t.Fatalf("Env(HOST) = %q, want mysql-host", got)
	}
}
