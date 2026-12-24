package deletion

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/organisation"
)

func insertCustomerCompany(t *testing.T, db *sql.DB, customerID int64, name string) {
	t.Helper()
	now := time.Now().Truncate(time.Second)
	_, err := db.Exec(database.ConvertPlaceholders(
		"INSERT INTO customer_company (customer_id, name, street, city, zip, country, valid_id, create_time, create_by, change_time, change_by) VALUES (?, ?, ?, ?, ?, ?, 1, ?, 1, ?, 1)"),
		strconv.FormatInt(customerID, 10), name, "1 Test Street", "Testville", "12345", "UK", now, now)
	if err != nil {
		t.Fatalf("insert customer_company: %v", err)
	}
}

func customerCompanyState(t *testing.T, db *sql.DB, customerID int64) (name string, validID int) {
	t.Helper()
	err := db.QueryRow(database.ConvertPlaceholders(
		"SELECT name, valid_id FROM customer_company WHERE customer_id = ?"),
		strconv.FormatInt(customerID, 10)).Scan(&name, &validID)
	if err != nil {
		t.Fatalf("read customer_company %d: %v", customerID, err)
	}
	return name, validID
}

func TestCustomerGroupSoftDeleteRestoreHardDelete(t *testing.T) {
	db := getTestDB(t)
	svc := NewServiceWithDB(db)
	const id = int64(994001)
	insertCustomerCompany(t, db, id, "Acme Test Co")
	t.Cleanup(func() {
		db.Exec(database.ConvertPlaceholders("DELETE FROM customer_company WHERE customer_id = ?"), strconv.FormatInt(id, 10))
		db.Exec(database.ConvertPlaceholders("DELETE FROM gk_recycle_bin WHERE entity_type = ? AND entity_id = ?"), EntityCustomerGroup, id)
		db.Exec(database.ConvertPlaceholders("DELETE FROM gk_deletion_log WHERE entity_type = ? AND entity_id = ?"), EntityCustomerGroup, id)
	})
	ctx := context.Background()

	if err := svc.SoftDelete(ctx, EntityCustomerGroup, id, 1, "test"); err != nil {
		t.Fatalf("SoftDelete customer_group: %v", err)
	}
	name, validID := customerCompanyState(t, db, id)
	if validID != 2 {
		t.Errorf("after soft delete valid_id = %d, want 2", validID)
	}
	if name != DefaultAnonymiseValue {
		t.Errorf("after soft delete name = %q, want anonymised %q", name, DefaultAnonymiseValue)
	}

	if err := svc.Restore(ctx, EntityCustomerGroup, id, 1); err != nil {
		t.Fatalf("Restore customer_group: %v", err)
	}
	if _, validID := customerCompanyState(t, db, id); validID != 1 {
		t.Errorf("after restore valid_id = %d, want 1", validID)
	}
	if entry, _ := svc.repo.GetRecycleBinEntry(EntityCustomerGroup, id, 0); entry != nil {
		t.Error("recycle bin entry should be gone after restore")
	}

	if err := svc.HardDelete(ctx, EntityCustomerGroup, id, 1, "test"); err != nil {
		t.Fatalf("HardDelete customer_group: %v", err)
	}
	var n int
	if err := db.QueryRow(database.ConvertPlaceholders(
		"SELECT COUNT(*) FROM customer_company WHERE customer_id = ?"), strconv.FormatInt(id, 10)).Scan(&n); err != nil || n != 0 {
		t.Errorf("customer_company row should be gone after hard delete (count=%d, err=%v)", n, err)
	}
}

func TestSoftDelete_RecycleBinFailureRollsBackAnonymisation(t *testing.T) {
	db := getTestDB(t)
	svc := NewServiceWithDB(db)
	const id = int64(994002)
	insertCustomerCompany(t, db, id, "Rollback Test Co")
	t.Cleanup(func() {
		db.Exec(database.ConvertPlaceholders("DELETE FROM customer_company WHERE customer_id = ?"), strconv.FormatInt(id, 10))
	})
	// deleted_by 999999 has no users row: the recycle-bin insert fails on
	// its FK, so the whole soft delete must roll back.
	if err := svc.SoftDelete(context.Background(), EntityCustomerGroup, id, 999999, "test"); err == nil {
		t.Fatal("SoftDelete with invalid deleted_by should fail")
	}
	name, validID := customerCompanyState(t, db, id)
	if validID != 1 || name != "Rollback Test Co" {
		t.Errorf("failed soft delete left entity modified: valid_id=%d name=%q", validID, name)
	}
}

func TestRestore_RefusesOtherOrganisation(t *testing.T) {
	db := getTestDB(t)
	svc := NewServiceWithDB(db)
	const id = int64(994003)
	insertCustomerCompany(t, db, id, "Org Scope Co")
	t.Cleanup(func() {
		db.Exec(database.ConvertPlaceholders("DELETE FROM customer_company WHERE customer_id = ?"), strconv.FormatInt(id, 10))
		db.Exec(database.ConvertPlaceholders("DELETE FROM gk_recycle_bin WHERE entity_type = ? AND entity_id = ?"), EntityCustomerGroup, id)
		db.Exec(database.ConvertPlaceholders("DELETE FROM gk_deletion_log WHERE entity_type = ? AND entity_id = ?"), EntityCustomerGroup, id)
	})
	org2 := int64(2)
	entry := &RecycleBinEntry{
		EntityType: EntityCustomerGroup, EntityID: id, DeletedBy: 1,
		DeletedAt: time.Now(), OrgID: &org2,
	}
	if _, err := svc.repo.AddToRecycleBin(entry); err != nil {
		t.Fatalf("seed recycle bin entry: %v", err)
	}

	// Org 1 must not see or restore org 2's entry.
	if err := svc.Restore(organisation.WithOrgID(context.Background(), 1), EntityCustomerGroup, id, 1); err == nil {
		t.Fatal("org 1 restore of org 2 entry should be refused")
	}
	if got, _ := svc.repo.GetRecycleBinEntry(EntityCustomerGroup, id, 1); got != nil {
		t.Error("org 1 lookup should not return org 2's entry")
	}
	// Org 2 can restore it.
	if err := svc.Restore(organisation.WithOrgID(context.Background(), 2), EntityCustomerGroup, id, 1); err != nil {
		t.Fatalf("org 2 restore: %v", err)
	}
}

func firstLookupID(t *testing.T, db *sql.DB, table string) int64 {
	t.Helper()
	var id int64
	err := db.QueryRow(database.ConvertPlaceholders("SELECT id FROM " + table + " LIMIT 1")).Scan(&id)
	if err != nil {
		t.Skipf("no seed row in %s: %v", table, err)
	}
	return id
}

func TestQueueHardDeleteWithTicket(t *testing.T) {
	db := getTestDB(t)
	svc := NewServiceWithDB(db)
	SetArticleContentDeleter(func(ctx context.Context, db *sql.DB, tx *sql.Tx, articleID int64) error { return nil })
	t.Cleanup(func() { SetArticleContentDeleter(nil) })

	now := time.Now().Truncate(time.Second)
	queueName := fmt.Sprintf("deletion-test-queue-%d", time.Now().UnixNano())
	_, err := db.Exec(database.ConvertPlaceholders(
		"INSERT INTO queue (name, group_id, system_address_id, salutation_id, signature_id, follow_up_id, follow_up_lock, valid_id, create_time, create_by, change_time, change_by) VALUES (?, ?, ?, ?, ?, ?, 0, 1, ?, 1, ?, 1)"),
		queueName, firstLookupID(t, db, "groups"), firstLookupID(t, db, "system_address"),
		firstLookupID(t, db, "salutation"), firstLookupID(t, db, "signature"), firstLookupID(t, db, "follow_up_possible"), now, now)
	if err != nil {
		t.Fatalf("insert queue: %v", err)
	}
	var queueID int64
	if err := db.QueryRow(database.ConvertPlaceholders("SELECT id FROM queue WHERE name = ?"), queueName).Scan(&queueID); err != nil {
		t.Fatalf("read queue id: %v", err)
	}
	t.Cleanup(func() {
		db.Exec(database.ConvertPlaceholders("DELETE FROM queue WHERE id = ?"), queueID)
		db.Exec(database.ConvertPlaceholders("DELETE FROM gk_deletion_log WHERE entity_type = ? AND entity_id = ?"), EntityQueue, queueID)
	})

	tn := fmt.Sprintf("DELTST-%d", time.Now().UnixNano())
	_, err = db.Exec(database.ConvertPlaceholders(
		"INSERT INTO ticket (tn, title, queue_id, ticket_lock_id, user_id, responsible_user_id, ticket_priority_id, ticket_state_id, timeout, until_time, escalation_time, escalation_update_time, escalation_response_time, escalation_solution_time, create_time, create_by, change_time, change_by) VALUES (?, 'test', ?, ?, 1, 1, ?, ?, 0, 0, 0, 0, 0, 0, ?, 1, ?, 1)"),
		tn, queueID, firstLookupID(t, db, "ticket_lock_type"), firstLookupID(t, db, "ticket_priority"),
		firstLookupID(t, db, "ticket_state"), now, now)
	if err != nil {
		t.Fatalf("insert ticket: %v", err)
	}

	if err := svc.HardDelete(context.Background(), EntityQueue, queueID, 1, "test"); err != nil {
		t.Fatalf("HardDelete queue with ticket: %v", err)
	}
	var count int
	if err := db.QueryRow(database.ConvertPlaceholders("SELECT COUNT(*) FROM queue WHERE id = ?"), queueID).Scan(&count); err != nil || count != 0 {
		t.Errorf("queue should be gone (count=%d, err=%v)", count, err)
	}
	if err := db.QueryRow(database.ConvertPlaceholders("SELECT COUNT(*) FROM ticket WHERE tn = ?"), tn).Scan(&count); err != nil || count != 0 {
		t.Errorf("ticket should be gone with its queue (count=%d, err=%v)", count, err)
	}
}

func TestRunCascades_HandlerPanicDoesNotEscape(t *testing.T) {
	RegisterPluginCascade(EntityQueue, "test-panicking", func(ctx context.Context, entityType string, entityID int64) error {
		panic("boom")
	}, nil)
	t.Cleanup(func() { UnregisterPluginCascades("test-panicking") })
	svc := NewServiceWithDB(getTestDB(t))
	// Must return normally despite the panicking handler.
	svc.runCascades(context.Background(), EntityQueue, 1, "soft")
}
