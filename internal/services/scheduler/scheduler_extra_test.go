package scheduler

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/robfig/cron/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/cache"
	"github.com/goatkit/goatflow/internal/platform/email/inbound/connector"
	"github.com/goatkit/goatflow/internal/platform/plugin"
	"github.com/goatkit/goatflow/internal/platform/push"
	"github.com/goatkit/goatflow/internal/platform/sysconfig"
	"github.com/goatkit/goatflow/internal/repository"
)

func TestAddJobValidationAndIdempotence(t *testing.T) {
	svc := NewService(nil, WithJobs([]*models.ScheduledJob{
		{Slug: "seed", Schedule: "* * * * *", Handler: "h"},
	}))

	require.Error(t, svc.AddJob(nil), "nil job is invalid")
	require.Error(t, svc.AddJob(&models.ScheduledJob{Schedule: "* * * * *"}), "slug required")
	require.Error(t, svc.AddJob(&models.ScheduledJob{Slug: "s"}), "schedule required")
	require.Error(t, svc.AddJob(&models.ScheduledJob{Slug: "s", Schedule: "not a cron"}), "bad schedule")

	// Valid add: handler defaults to the slug, entry registered once.
	require.NoError(t, svc.AddJob(&models.ScheduledJob{Slug: "dyn", Schedule: "* * * * *"}))
	svc.mu.RLock()
	entry, hasEntry := svc.entries["dyn"]
	job := svc.jobs["dyn"]
	svc.mu.RUnlock()
	require.True(t, hasEntry)
	assert.Equal(t, "dyn", job.Handler, "handler defaults to slug")
	assert.NotZero(t, entry)

	// Re-adding the same slug is a no-op, not a second cron entry.
	require.NoError(t, svc.AddJob(&models.ScheduledJob{Slug: "dyn", Schedule: "* * * * *"}))
	svc.mu.RLock()
	again := svc.entries["dyn"]
	svc.mu.RUnlock()
	assert.Equal(t, entry, again)
}

func TestAddJobRespectsCustomParser(t *testing.T) {
	// A minute-only parser accepts "5" but rejects full cron specs.
	minuteOnly := cron.NewParser(cron.Minute)
	svc := NewService(nil,
		WithJobs([]*models.ScheduledJob{{Slug: "seed", Schedule: "0", Handler: "h"}}),
		WithCronParser(minuteOnly))
	require.NoError(t, svc.AddJob(&models.ScheduledJob{Slug: "x", Schedule: "5"}))
	err := svc.AddJob(&models.ScheduledJob{Slug: "y", Schedule: "* * * * *"})
	require.Error(t, err, "full spec must be rejected by the minute-only parser")
}

func TestRunStartsCronAndExecutesStartupJobs(t *testing.T) {
	var mu sync.Mutex
	ran := make(chan string, 4)
	svc := NewService(nil, WithJobs([]*models.ScheduledJob{
		{Slug: "startup", Schedule: "@every 1h", Handler: "startup", RunOnStartup: true},
		{Slug: "later", Schedule: "@every 1h", Handler: "later"},
	}))
	svc.RegisterHandler("startup", func(_ context.Context, job *models.ScheduledJob) error {
		mu.Lock()
		ran <- job.Slug
		mu.Unlock()
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(ctx) }()

	select {
	case slug := <-ran:
		assert.Equal(t, "startup", slug, "RunOnStartup job executes immediately")
	case <-time.After(5 * time.Second):
		t.Fatal("startup job did not run")
	}

	cancel()
	require.NoError(t, <-done, "Run returns nil on context cancellation")
}

func TestExecuteJobPanicIsRecordedAsFailure(t *testing.T) {
	svc := NewService(nil, WithJobs([]*models.ScheduledJob{
		{Slug: "panicky", Schedule: "* * * * *", Handler: "panicky"},
	}))
	svc.RegisterHandler("panicky", func(context.Context, *models.ScheduledJob) error {
		panic("boom")
	})

	svc.executeJob("panicky", 0)

	job := svc.jobSnapshot("panicky")
	require.NotNil(t, job)
	assert.Equal(t, statusFailed, job.LastStatus)
	require.NotNil(t, job.ErrorMessage)
	assert.Contains(t, *job.ErrorMessage, "panic")
	assert.Contains(t, *job.ErrorMessage, "boom")
}

func TestRegisterHandlerNilRemovesAndEmptyNameIgnored(t *testing.T) {
	svc := NewService(nil, WithJobs([]*models.ScheduledJob{
		{Slug: "j", Schedule: "* * * * *", Handler: "h"},
	}))
	svc.RegisterHandler("", func(context.Context, *models.ScheduledJob) error { return nil })
	svc.RegisterHandler("h", func(context.Context, *models.ScheduledJob) error { return nil })
	require.NotNil(t, svc.getHandler("h"))
	svc.RegisterHandler("h", nil)
	assert.Nil(t, svc.getHandler("h"), "nil handler removes the registration")
	assert.Nil(t, svc.getHandler(""), "empty name never resolves")
}

// --- PluginAdapter -------------------------------------------------------

func TestPluginAdapterTranslatesJobsAndHandlers(t *testing.T) {
	svc := NewService(nil, WithJobs([]*models.ScheduledJob{
		{Slug: "seed", Schedule: "* * * * *", Handler: "seed"},
	}))
	adapter := NewPluginAdapter(svc)

	require.NoError(t, adapter.AddJob(nil), "nil platform job is a no-op")
	require.Error(t, adapter.AddJob(&plugin.PlatformScheduledJob{}), "empty slug fails")

	var got *plugin.PlatformScheduledJob
	adapter.RegisterHandler("plugin.job", func(_ context.Context, job *plugin.PlatformScheduledJob) error {
		got = job
		return nil
	})
	require.NoError(t, adapter.AddJob(&plugin.PlatformScheduledJob{
		Slug: "plugin.job", Handler: "plugin.job", Name: "P", Schedule: "* * * * *", TimeoutSeconds: 30,
	}))

	svc.executeJob("plugin.job", 0)
	require.NotNil(t, got, "platform handler must receive the translated job")
	assert.Equal(t, "plugin.job", got.Slug)
	assert.Equal(t, "P", got.Name)
	assert.Equal(t, "* * * * *", got.Schedule)
	assert.Equal(t, 30, got.TimeoutSeconds)

	// Removing the handler stops execution.
	adapter.RegisterHandler("plugin.job", nil)
	got = nil
	svc.executeJob("plugin.job", 0)
	assert.Nil(t, got)
}

// --- Handler units -------------------------------------------------------

func TestBoolToStatusAndKey(t *testing.T) {
	assert.Equal(t, "ok", boolToStatus(true))
	assert.Equal(t, "error", boolToStatus(false))
	assert.Equal(t, "mail_poll_status:17", (&Service{}).valkeyStatusKey(17))
}

func TestNextPollETA(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	assert.True(t, nextPollETA(connector.Account{PollInterval: 0}, now).IsZero(),
		"no interval means no ETA")
	assert.True(t, nextPollETA(connector.Account{PollInterval: -5}, now).IsZero())
	assert.Equal(t, now.Add(90*time.Second), nextPollETA(connector.Account{PollInterval: 90 * time.Second}, now))
}

func TestTransitionsFromConfig(t *testing.T) {
	assert.Empty(t, transitionsFromConfig(nil))
	assert.Empty(t, transitionsFromConfig(map[string]any{"other": 1}))

	cfg := map[string]any{"transitions": map[string]any{
		" pending auto close+ ": " closed successful ",
		"ignored":               42,
		"":                      "dropped",
	}}
	got := transitionsFromConfig(cfg)
	assert.Equal(t, map[string]string{"pending auto close+": "closed successful"}, got,
		"keys and values are trimmed, non-strings and blank keys dropped")

	got = transitionsFromConfig(map[string]any{"transitions": map[string]string{
		"pending auto close-": "closed unsuccessful",
	}})
	assert.Equal(t, map[string]string{"pending auto close-": "closed unsuccessful"}, got)
}

func TestIntFromConfigTypes(t *testing.T) {
	assert.Equal(t, 5, intFromConfig(nil, "k", 5))
	assert.Equal(t, 5, intFromConfig(map[string]any{}, "k", 5))
	assert.Equal(t, 7, intFromConfig(map[string]any{"k": 7}, "k", 5))
	assert.Equal(t, 7, intFromConfig(map[string]any{"k": int32(7)}, "k", 5))
	assert.Equal(t, 7, intFromConfig(map[string]any{"k": int64(7)}, "k", 5))
	assert.Equal(t, 7, intFromConfig(map[string]any{"k": float64(7)}, "k", 5))
	assert.Equal(t, 7, intFromConfig(map[string]any{"k": " 7 "}, "k", 5))
	assert.Equal(t, 5, intFromConfig(map[string]any{"k": "abc"}, "k", 5), "unparseable string keeps default")
}

func TestHousekeepingIsPlaceholder(t *testing.T) {
	var buf bytes.Buffer
	svc := NewService(nil,
		WithJobs([]*models.ScheduledJob{{Slug: "seed", Schedule: "* * * * *", Handler: "h"}}),
		WithLogger(log.New(&buf, "", 0)))
	require.NoError(t, svc.handleHousekeeping(context.Background(), &models.ScheduledJob{}))
	assert.Contains(t, buf.String(), "housekeeping")
}

func TestDBBackedHandlersFailWithoutDatabase(t *testing.T) {
	svc := NewService(nil, WithJobs([]*models.ScheduledJob{
		{Slug: "seed", Schedule: "* * * * *", Handler: "h"},
	}))
	job := &models.ScheduledJob{Slug: "seed"}
	ctx := context.Background()
	assert.ErrorIs(t, svc.handleGenericAgentExecute(ctx, job), errSchedulerNoDatabase)
	assert.ErrorIs(t, svc.handleEscalationIndex(ctx, job), errSchedulerNoDatabase)
	assert.ErrorIs(t, svc.handleEscalationCheck(ctx, job), errSchedulerNoDatabase)
	assert.ErrorIs(t, svc.handleMetricsTicketActivity(ctx, job), errSchedulerNoDatabase)
	assert.ErrorIs(t, svc.handleAuditPurge(ctx, job), errSchedulerNoDatabase)
}

// --- Auto-close config plumbing ------------------------------------------

type capturingTicketRepo struct {
	transitions map[string]string
	systemUser  int
	called      bool
}

func (c *capturingTicketRepo) AutoClosePendingTickets(_ context.Context, _ time.Time, transitions map[string]string, systemUserID int) (*repository.AutoCloseResult, error) {
	c.called = true
	c.transitions = transitions
	c.systemUser = systemUserID
	return nil, nil //nolint:nilnil
}

func (c *capturingTicketRepo) FindDuePendingReminders(context.Context, time.Time, int) ([]*models.PendingReminder, error) {
	return nil, nil //nolint:nilnil
}

func TestHandleAutoCloseUsesJobConfig(t *testing.T) {
	repo := &capturingTicketRepo{}
	svc := NewService(nil,
		WithJobs([]*models.ScheduledJob{{Slug: "seed", Schedule: "* * * * *", Handler: "h"}}),
		WithTicketAutoCloser(repo))

	job := &models.ScheduledJob{Config: map[string]any{
		"transitions":    map[string]any{"pending auto close+": "closed successful"},
		"system_user_id": float64(42),
	}}
	require.NoError(t, svc.handleAutoClose(context.Background(), job))
	require.True(t, repo.called)
	assert.Equal(t, map[string]string{"pending auto close+": "closed successful"}, repo.transitions)
	assert.Equal(t, 42, repo.systemUser)

	// Without config the OTRS defaults apply.
	repo2 := &capturingTicketRepo{}
	svc2 := NewService(nil,
		WithJobs([]*models.ScheduledJob{{Slug: "seed", Schedule: "* * * * *", Handler: "h"}}),
		WithTicketAutoCloser(repo2))
	require.NoError(t, svc2.handleAutoClose(context.Background(), &models.ScheduledJob{}))
	assert.Equal(t, map[string]string{
		"pending auto close+": "closed successful",
		"pending auto close-": "closed unsuccessful",
	}, repo2.transitions)
	assert.Equal(t, 1, repo2.systemUser)
}

func TestHandleAutoCloseWithoutRepoIsNoOp(t *testing.T) {
	svc := NewService(nil, WithJobs([]*models.ScheduledJob{
		{Slug: "seed", Schedule: "* * * * *", Handler: "h"},
	}))
	// db == nil leaves ticketRepo nil.
	assert.Nil(t, svc.ticketRepo)
	require.NoError(t, svc.handleAutoClose(context.Background(), &models.ScheduledJob{}))
}

// --- Push config ----------------------------------------------------------

func TestTicketActivityMetricsShape(t *testing.T) {
	db := lockTestDB(t)
	metrics := calculateTicketActivityMetrics(db)
	for _, key := range []string{
		"closed_day", "closed_week", "closed_month",
		"created_day", "created_week", "created_month", "open",
	} {
		val, ok := metrics[key]
		require.True(t, ok, "metric %s must be present", key)
		assert.GreaterOrEqual(t, val, 0, "metric %s must be non-negative", key)
	}
}

func TestHandleMetricsTicketActivityWithDB(t *testing.T) {
	db := lockTestDB(t)
	svc := NewService(db, WithJobs([]*models.ScheduledJob{
		{Slug: "seed", Schedule: "* * * * *", Handler: "h"},
	}))
	// No valkey injected: the handler computes and logs, caching is skipped.
	require.NoError(t, svc.handleMetricsTicketActivity(context.Background(), &models.ScheduledJob{}))
}

func TestHandleAuditPurgeWithDB(t *testing.T) {
	db := lockTestDB(t)
	// Keep the shared test DB's audit history: retention 0 means "keep forever".
	require.NoError(t, sysconfig.SaveAuditSettings(db, sysconfig.AuditSettings{RetentionDays: 0}, 1))
	t.Cleanup(func() { _ = sysconfig.SaveAuditSettings(db, sysconfig.DefaultAuditSettings(), 1) })

	svc := NewService(db, WithJobs([]*models.ScheduledJob{
		{Slug: "seed", Schedule: "* * * * *", Handler: "h"},
	}))
	var buf bytes.Buffer
	svc.logger = log.New(&buf, "", 0)
	require.NoError(t, svc.handleAuditPurge(context.Background(), &models.ScheduledJob{}))
}

// newTestValkey connects to the compose test stack's Valkey, skipping when
// no server is reachable.
func newTestValkey(t *testing.T) *cache.RedisCache {
	t.Helper()
	for _, addr := range []string{"goatflow-valkey-test:6379", "127.0.0.1:6379"} {
		conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
		if err != nil {
			continue
		}
		_ = conn.Close()
		rc, err := cache.NewRedisCache(&cache.CacheConfig{
			RedisAddr:    []string{addr},
			KeyPrefix:    fmt.Sprintf("sched-ut:%d:", time.Now().UnixNano()),
			DefaultTTL:   time.Minute,
			DialTimeout:  2 * time.Second,
			ReadTimeout:  2 * time.Second,
			WriteTimeout: 2 * time.Second,
		})
		if err != nil {
			t.Skipf("valkey client init failed at %s: %v", addr, err)
		}
		t.Cleanup(func() { _ = rc.Close() })
		return rc
	}
	t.Skip("no valkey reachable")
	t.FailNow()
	return nil
}

func TestEmailPollWritesStatusToValkey(t *testing.T) {
	rc := newTestValkey(t)
	repo := &stubEmailRepository{
		accounts: []*models.EmailAccount{
			{ID: 11, Login: "agent", Host: "mail.example", AccountType: "POP3", PasswordEncrypted: "pw"},
		},
	}
	svc := NewService(nil,
		WithEmailAccountLister(repo),
		WithConnectorFactory(&recordingFactory{fetcher: &recordingFetcher{}}),
		WithEmailHandler(&stubConnectorHandler{}),
		WithCache(rc),
	)
	require.NoError(t, svc.handleEmailPoll(context.Background(), &models.ScheduledJob{}))

	var status map[string]any
	require.NoError(t, rc.GetObject(context.Background(), "mail_poll_status:11", &status))
	assert.Equal(t, float64(11), status["account_id"])
	assert.Equal(t, "ok", status["last_status"])
	assert.Equal(t, "", status["last_error"])
}

func TestHandleGenericAgentExecuteWithDB(t *testing.T) {
	db := lockTestDB(t)
	svc := NewService(db, WithJobs([]*models.ScheduledJob{
		{Slug: "seed", Schedule: "* * * * *", Handler: "h"},
	}))
	// No generic agent jobs are due in the shared test DB: the run succeeds.
	require.NoError(t, svc.handleGenericAgentExecute(context.Background(), &models.ScheduledJob{}))
}

func TestPendingReminderWithPushConfigSkipsWhenKeysMissing(t *testing.T) {
	hub := &stubReminderHub{}
	svc := NewService(nil,
		WithJobs([]*models.ScheduledJob{{Slug: "seed", Schedule: "* * * * *", Handler: "h"}}),
		WithTicketAutoCloser(&stubTicketRepository{reminders: []*models.PendingReminder{{
			TicketID: 1, TicketNumber: "T-1", ResponsibleUserID: new(7),
		}}}),
		WithReminderHub(hub),
		WithPushConfig(push.PushConfig{VAPIDPublicKey: "pub"}), // no private key: dispatch must be skipped
	)
	require.NoError(t, svc.handlePendingReminder(context.Background(), &models.ScheduledJob{}))
	hub.mu.Lock()
	assert.Len(t, hub.dispatched, 1)
	hub.mu.Unlock()
}
