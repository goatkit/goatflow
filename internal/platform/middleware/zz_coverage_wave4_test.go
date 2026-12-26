package middleware

import (
	"database/sql"
	"testing"
)

func TestWave4DependencyFactorySetters(t *testing.T) {
	SetSessionServiceFactory(nil)
	SetMaintenanceCheckerFactory(nil)
	SetQueueAccessCheckerFactory(nil)
	SetTicketQueueResolverFactory(nil)
	SetCaptivePluginLandingResolver(nil)
	SetRateLimitBackend(nil)
	if GlobalRateLimiter() == nil {
		t.Error("GlobalRateLimiter nil")
	}
	if NewMaintenanceChecker(nil) != nil {
		t.Error("maintenance checker should be nil without factory")
	}
	if NewQueueAccessChecker(nil) != nil {
		t.Error("queue access checker should be nil without factory")
	}
	// Factories are invoked when set.
	SetMaintenanceCheckerFactory(func(db *sql.DB) MaintenanceChecker { return nil })
	SetQueueAccessCheckerFactory(func(db *sql.DB) QueueAccessChecker { return nil })
	_ = NewMaintenanceChecker(nil)
	_ = NewQueueAccessChecker(nil)
	SetMaintenanceCheckerFactory(nil)
	SetQueueAccessCheckerFactory(nil)
}
