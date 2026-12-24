package scheduler

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/goatkit/goatflow/internal/models"
)

func TestScheduleJobsRegistersEntries(t *testing.T) {
	job := &models.ScheduledJob{Slug: "test", Handler: "noop", Schedule: "* * * * *"}
	cronEngine := cron.New(cron.WithLocation(time.UTC))
	svc := NewService(nil,
		WithJobs([]*models.ScheduledJob{job}),
		WithCron(cronEngine),
	)
	t.Cleanup(func() { cronEngine.Stop() })

	svc.RegisterHandler("noop", func(ctx context.Context, j *models.ScheduledJob) error { return nil })
	svc.scheduleAllJobs()

	if _, ok := svc.entries["test"]; !ok {
		t.Fatalf("expected entry for job slug test")
	}
}

func TestExecuteJobSuccessUpdatesState(t *testing.T) {
	job := &models.ScheduledJob{Slug: "run", Handler: "test", Schedule: "* * * * *"}
	cronEngine := cron.New(cron.WithLocation(time.UTC))
	svc := NewService(nil,
		WithJobs([]*models.ScheduledJob{job}),
		WithCron(cronEngine),
	)
	t.Cleanup(func() { cronEngine.Stop() })

	var ran int32
	svc.RegisterHandler("test", func(ctx context.Context, j *models.ScheduledJob) error {
		atomic.AddInt32(&ran, 1)
		return nil
	})

	svc.scheduleAllJobs()
	entry, ok := svc.entries["run"]
	if !ok {
		t.Fatalf("missing entry for job")
	}

	svc.executeJob("run", entry)

	if atomic.LoadInt32(&ran) != 1 {
		t.Fatalf("expected handler to run once")
	}
	state := svc.jobSnapshot("run")
	if state == nil {
		t.Fatalf("expected job state")
	}
	if state.LastStatus != statusSuccess {
		t.Fatalf("expected status success, got %s", state.LastStatus)
	}
	if state.LastRunAt == nil {
		t.Fatalf("expected last run timestamp")
	}
	if state.ErrorMessage != nil {
		t.Fatalf("unexpected error message: %s", *state.ErrorMessage)
	}
}

func TestExecuteJobMissingHandlerMarksFailure(t *testing.T) {
	job := &models.ScheduledJob{Slug: "missing", Handler: "unknown", Schedule: "* * * * *"}
	cronEngine := cron.New(cron.WithLocation(time.UTC))
	svc := NewService(nil,
		WithJobs([]*models.ScheduledJob{job}),
		WithCron(cronEngine),
	)
	t.Cleanup(func() { cronEngine.Stop() })

	svc.scheduleAllJobs()
	entry, ok := svc.entries["missing"]
	if !ok {
		t.Fatalf("missing entry for job")
	}

	svc.executeJob("missing", entry)
	state := svc.jobSnapshot("missing")
	if state == nil {
		t.Fatalf("expected job state")
	}
	if state.LastStatus != statusFailed {
		t.Fatalf("expected failed status, got %s", state.LastStatus)
	}
	if state.ErrorMessage == nil {
		t.Fatalf("expected error message for missing handler")
	}
}

// Regression: concurrent executeJob calls for the same slug must run the
// handler once. A slow handler (timeout > half the interval) previously
// overlapped with the next tick.
func TestExecuteJobDoesNotOverlapSameSlug(t *testing.T) {
	job := &models.ScheduledJob{Slug: "slow", Handler: "slow", Schedule: "@every 1s"}
	cronEngine := cron.New(cron.WithLocation(time.UTC))
	svc := NewService(nil, WithJobs([]*models.ScheduledJob{job}), WithCron(cronEngine))
	t.Cleanup(func() { cronEngine.Stop() })

	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	var ran int32
	svc.RegisterHandler("slow", func(ctx context.Context, j *models.ScheduledJob) error {
		enteredOnce.Do(func() { close(entered) })
		<-release
		atomic.AddInt32(&ran, 1)
		return nil
	})
	svc.scheduleAllJobs()

	done := make(chan struct{})
	go func() { svc.executeJob("slow", 0); close(done) }()
	<-entered

	// Second firing while the first is still blocked must be dropped.
	svc.executeJob("slow", 0)
	if n := atomic.LoadInt32(&ran); n != 0 {
		t.Fatalf("second run completed while first was in flight: ran=%d", n)
	}
	close(release)
	<-done
	if n := atomic.LoadInt32(&ran); n != 1 {
		t.Fatalf("expected handler to run exactly once, ran=%d", n)
	}

	// After the first run finishes, the slug is runnable again.
	svc.executeJob("slow", 0)
	if n := atomic.LoadInt32(&ran); n != 2 {
		t.Fatalf("expected slug runnable after completion, ran=%d", n)
	}
}

func TestWithLocationOverridesDefault(t *testing.T) {
	loc, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Fatalf("expected to load test location: %v", err)
	}
	svc := NewService(nil, WithLocation(loc))
	now := svc.now()
	if now.Location() != loc {
		t.Fatalf("expected location %s, got %s", loc, now.Location())
	}
}
