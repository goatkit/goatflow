package customfields

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// TestSetValuesWith_RollsBackWithTransaction proves writes through a *sql.Tx
// are invisible after rollback, while visible through the same tx before it.
func TestSetValuesWith_RollsBackWithTransaction(t *testing.T) {
	db := getTestDB(t)
	repo := NewRepositoryWithDB(db)
	prefix := fmt.Sprintf("querier_%d_", time.Now().UnixNano()%100000)
	t.Cleanup(func() { cleanupTestFields(t, db, prefix) })

	cfg := json.RawMessage(`{}`)
	id, err := repo.CreateDef(&FieldDef{
		Name:       prefix + "note",
		Label:      "Note",
		EntityType: EntityTicket,
		FieldType:  FieldText,
		OwnerType:  OwnerAdmin,
		Section:    "workflow",
		FieldOrder: 10,
		ValidID:    1,
		Config:     &cfg,
	}, 1)
	if err != nil {
		t.Fatalf("CreateDef: %v", err)
	}
	_ = id

	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	if err := repo.SetValuesWith(ctx, tx, EntityTicket, 424242, map[string]any{prefix + "note": "in-tx"}); err != nil {
		t.Fatalf("SetValuesWith: %v", err)
	}
	vals, err := repo.GetValuesWith(ctx, tx, EntityTicket, 424242, []string{prefix + "note"})
	if err != nil {
		t.Fatalf("GetValuesWith via tx: %v", err)
	}
	if vals[prefix+"note"] != "in-tx" {
		t.Fatalf("expected in-tx value through tx, got %v", vals)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	vals, err = repo.GetValues(EntityTicket, 424242, []string{prefix + "note"})
	if err != nil {
		t.Fatalf("GetValues after rollback: %v", err)
	}
	if _, ok := vals[prefix+"note"]; ok {
		t.Fatalf("value survived rollback: %v", vals)
	}
}
