package deletion

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/organisation"
)

// With no org context the lookup must only match unscoped entries, so a
// multi-org entry is invisible rather than restorable.
func TestGetRecycleBinEntryWithoutOrgOnlyMatchesUnscoped(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectQuery(".*org_id IS NULL.*").
		WithArgs("queue", int64(5)).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "entity_type", "entity_id", "entity_name", "deleted_by", "deleted_at", "expires_at", "org_id",
		}).AddRow(1, "queue", int64(5), nil, 1, time.Now(), nil, nil))

	repo := NewRepositoryWithDB(db)
	entry, err := repo.GetRecycleBinEntry("queue", 5, 0)
	require.NoError(t, err)
	require.NotNil(t, entry)
	assert.Nil(t, entry.OrgID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestRestoreWithoutOrgContextRefusesMultiOrgEntry(t *testing.T) {
	db := getTestDB(t)
	svc := NewServiceWithDB(db)
	const id = int64(994004)
	insertCustomerCompany(t, db, id, "No Org Restore Co")
	t.Cleanup(func() {
		db.Exec(database.ConvertPlaceholders("DELETE FROM customer_company WHERE customer_id = ?"), strconv.FormatInt(id, 10))
		db.Exec(database.ConvertPlaceholders("DELETE FROM gk_recycle_bin WHERE entity_type = ? AND entity_id = ?"), EntityCustomerGroup, id)
		db.Exec(database.ConvertPlaceholders("DELETE FROM gk_deletion_log WHERE entity_type = ? AND entity_id = ?"), EntityCustomerGroup, id)
	})
	org2 := int64(2)
	if _, err := svc.repo.AddToRecycleBin(&RecycleBinEntry{
		EntityType: EntityCustomerGroup, EntityID: id, DeletedBy: 1,
		DeletedAt: time.Now(), OrgID: &org2,
	}); err != nil {
		t.Fatalf("seed recycle bin entry: %v", err)
	}
	if err := svc.Restore(context.Background(), EntityCustomerGroup, id, 1); err == nil {
		t.Fatal("restore without org context of an org-scoped entry should be refused")
	}
	var n int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT COUNT(*) FROM gk_recycle_bin WHERE entity_type = ? AND entity_id = ?"), EntityCustomerGroup, id).Scan(&n))
	assert.Equal(t, 1, n, "refused restore must leave the entry in place")
}

func TestConcurrentRestoreOnlyOneWins(t *testing.T) {
	db := getTestDB(t)
	svc := NewServiceWithDB(db)
	const id = int64(994005)
	insertCustomerCompany(t, db, id, "Concurrent Restore Co")
	t.Cleanup(func() {
		db.Exec(database.ConvertPlaceholders("DELETE FROM customer_company WHERE customer_id = ?"), strconv.FormatInt(id, 10))
		db.Exec(database.ConvertPlaceholders("DELETE FROM gk_recycle_bin WHERE entity_type = ? AND entity_id = ?"), EntityCustomerGroup, id)
		db.Exec(database.ConvertPlaceholders("DELETE FROM gk_deletion_log WHERE entity_type = ? AND entity_id = ?"), EntityCustomerGroup, id)
	})
	org2 := int64(2)
	if _, err := svc.repo.AddToRecycleBin(&RecycleBinEntry{
		EntityType: EntityCustomerGroup, EntityID: id, DeletedBy: 1,
		DeletedAt: time.Now(), OrgID: &org2,
	}); err != nil {
		t.Fatalf("seed recycle bin entry: %v", err)
	}

	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = svc.Restore(organisation.WithOrgID(context.Background(), 2), EntityCustomerGroup, id, 1)
		}(i)
	}
	wg.Wait()
	successes := 0
	for _, err := range errs {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent restores: %d succeeded, want exactly 1 (errs=%v)", successes, errs)
	}
}
