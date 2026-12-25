//go:build integration
// +build integration

package acl

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
)

// aclFixtureName is the ACL inserted by TestACLIntegration: it blocks the
// "closed successful" state (3) when the current state is "new" (1).
const aclFixtureName = "TestACL-BlockClosedWhenNew"

// insertACLFixture seeds the ACL the test asserts on, so the test does not
// depend on whatever rows a previous run left in the shared test database.
// The fixture is removed when the test finishes.
func insertACLFixture(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(database.ConvertPlaceholders(`DELETE FROM acl WHERE name = ?`), aclFixtureName)
	if err != nil {
		t.Fatalf("Failed to clear stale %s fixture: %v", aclFixtureName, err)
	}
	now := time.Now().UTC()
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO acl (name, comments, description, valid_id, stop_after_match,
			config_match, config_change, create_time, create_by, change_time, change_by)
		VALUES (?, '', '', 1, 0, ?, ?, ?, 1, ?, 1)`),
		aclFixtureName,
		[]byte(`{"Properties":{"Ticket":{"StateID":["1"]}}}`),
		[]byte(`{"PossibleNot":{"Ticket":{"State":["3"]}}}`),
		now, now)
	if err != nil {
		t.Fatalf("Failed to insert %s fixture: %v", aclFixtureName, err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM acl WHERE name = ?`), aclFixtureName)
	})
}

// TestACLIntegration tests ACL loading and evaluation against a real database.
// Run with: go test -tags=integration -v ./internal/services/acl/...
func TestACLIntegration(t *testing.T) {
	// Use the same test-database entry point as every other integration
	// test: TEST_DB_* (falling back to DB_*) via database.InitTestDB.
	// The previous hardcoded root:changeme@localhost:3306/otrs DSN hit the
	// dev MariaDB instead of the migrated test database (otrs_test on
	// 3308), whose schema the test-stack init applies.
	var db *sql.DB
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		var err error
		db, err = sql.Open("mysql", dsn)
		if err != nil {
			t.Fatalf("Failed to open TEST_DATABASE_URL: %v", err)
		}
		defer db.Close()
	} else {
		if err := database.InitTestDB(); err != nil {
			t.Fatalf("Failed to initialize test database: %v", err)
		}
		var err error
		db, err = database.GetDB()
		if err != nil {
			t.Fatalf("Failed to get test database: %v", err)
		}
	}
	if err := db.Ping(); err != nil {
		t.Fatalf("Cannot connect to test database: %v", err)
	}

	insertACLFixture(t, db)

	svc := NewService(db)
	ctx := context.Background()

	// Refresh cache to load ACLs
	if err := svc.RefreshCache(ctx); err != nil {
		t.Fatalf("Failed to refresh ACL cache: %v", err)
	}

	t.Run("ACLs loaded from database", func(t *testing.T) {
		acls, err := svc.getACLs(ctx)
		if err != nil {
			t.Fatalf("Failed to get ACLs: %v", err)
		}
		if len(acls) == 0 {
			t.Fatal("Expected at least one ACL to be loaded")
		}
		t.Logf("Loaded %d ACL(s)", len(acls))
		for _, acl := range acls {
			t.Logf("  - %s (ID: %d, StopAfterMatch: %v)", acl.Name, acl.ID, acl.StopAfterMatch)
		}
	})

	t.Run("FilterOptions with matching context", func(t *testing.T) {
		// Test with state 1 (new) - should block state 3 (closed successful)
		aclCtx := &models.ACLContext{
			UserID:  1,
			StateID: 1, // new
		}

		// All states
		options := map[int]string{
			1: "new",
			2: "open",
			3: "closed successful",
			4: "closed unsuccessful",
			5: "pending reminder",
		}

		filtered, err := svc.FilterOptions(ctx, aclCtx, "Ticket", "State", options)
		if err != nil {
			t.Fatalf("FilterOptions failed: %v", err)
		}

		t.Logf("Original options: %v", options)
		t.Logf("Filtered options: %v", filtered)

		// State 3 should be removed by TestACL-BlockClosedWhenNew
		if _, exists := filtered[3]; exists {
			t.Error("Expected state 3 (closed successful) to be filtered out when current state is new")
		}

		// Other states should still be present
		if _, exists := filtered[1]; !exists {
			t.Error("State 1 (new) should still be present")
		}
		if _, exists := filtered[2]; !exists {
			t.Error("State 2 (open) should still be present")
		}
	})

	t.Run("FilterOptions with non-matching context", func(t *testing.T) {
		// Test with state 2 (open) - ACL should not match, no filtering
		aclCtx := &models.ACLContext{
			UserID:  1,
			StateID: 2, // open - doesn't match ACL condition
		}

		options := map[int]string{
			1: "new",
			2: "open",
			3: "closed successful",
			4: "closed unsuccessful",
		}

		filtered, err := svc.FilterOptions(ctx, aclCtx, "Ticket", "State", options)
		if err != nil {
			t.Fatalf("FilterOptions failed: %v", err)
		}

		t.Logf("Original options: %v", options)
		t.Logf("Filtered options: %v", filtered)

		// All states should be present since ACL doesn't match
		if len(filtered) != len(options) {
			t.Errorf("Expected all %d options to be present, got %d", len(options), len(filtered))
		}
	})
}
