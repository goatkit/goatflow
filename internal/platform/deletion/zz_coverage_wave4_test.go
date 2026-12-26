package deletion

import (
	"context"
	"testing"

	"github.com/goatkit/goatflow/internal/platform/database"
)

func TestWave4DeletionConstructorsAndNilDB(t *testing.T) {
	repo := NewRepositoryWithDB(nil)
	if repo == nil || repo.errNoDB() == nil {
		t.Error("nil-db repository should report not initialized")
	}
	var nilRepo *Repository
	if nilRepo.errNoDB() == nil {
		t.Error("nil repository should report not initialized")
	}
	if _, err := repo.AddToRecycleBin(&RecycleBinEntry{EntityType: "ticket", EntityID: 1}); err == nil {
		t.Error("expected error adding with nil db")
	}
	svc := NewServiceWithDB(nil)
	if svc == nil || svc.repo == nil || svc.defaultRetention != 60 {
		t.Errorf("NewServiceWithDB = %+v", svc)
	}
	// Global constructors use the test DB when available.
	if err := database.InitTestDB(); err == nil {
		r, err := NewRepository()
		if err != nil || r == nil {
			t.Errorf("NewRepository: %v", err)
		}
		s, err := NewService()
		if err != nil || s == nil {
			t.Errorf("NewService: %v", err)
		}
	}
	SetPreDispatchHook(func(ctx context.Context, entityType string) {})
	SetPreDispatchHook(nil)
	// Hard-deleting an unknown entity type is an error, not a silent success.
	if err := svc.HardDelete(context.Background(), "unknown_entity", 1, 1, "x"); err == nil {
		t.Error("expected error for unknown entity hard delete")
	}
}
