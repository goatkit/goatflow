// Package runner provides background task runner and lifecycle management.
package runner

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/robfig/cron/v3"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/goatkit/goatflow/internal/platform/tracing"
)

// DefaultStopTimeout bounds how long Start waits for running tasks after
// its context is cancelled when NewRunner gets no positive timeout.
const DefaultStopTimeout = 5 * time.Second

// Runner manages and executes scheduled background tasks.
type Runner struct {
	cron        *cron.Cron
	registry    *TaskRegistry
	logger      *slog.Logger
	stopTimeout time.Duration
}

// cronSlogLogger adapts *slog.Logger to cron.Logger.
type cronSlogLogger struct{ *slog.Logger }

func (l cronSlogLogger) Info(msg string, keysAndValues ...interface{}) {
	if l.Logger != nil {
		l.Logger.Info(msg, keysAndValues...)
	}
}

func (l cronSlogLogger) Error(err error, msg string, keysAndValues ...interface{}) {
	if l.Logger != nil {
		l.Logger.Error(msg, append([]interface{}{"error", err}, keysAndValues...)...)
	}
}

// NewRunner creates a new task runner. stopTimeout bounds how long Start
// waits for running tasks to return once they have been cancelled.
// Log lines go through the process-wide slog logger, so they follow
// LOG_FORMAT, LOG_LEVEL and LOG_OUTPUT.
//
// Jobs run under Recover (a panicking task must not take down the process)
// and SkipIfStillRunning (a long run must not overlap its next tick).
func NewRunner(registry *TaskRegistry, stopTimeout time.Duration) *Runner {
	if stopTimeout <= 0 {
		stopTimeout = DefaultStopTimeout
	}
	logger := slog.Default().With("component", "runner")
	return &Runner{
		cron: cron.New(
			cron.WithSeconds(),
			cron.WithChain(
				cron.Recover(cronSlogLogger{Logger: logger}),
				cron.SkipIfStillRunning(cronSlogLogger{Logger: logger}),
			),
		),
		registry:    registry,
		logger:      logger,
		stopTimeout: stopTimeout,
	}
}

// Start schedules every registered task and blocks until ctx is cancelled
// (the caller cancels it on SIGTERM/SIGINT). Cancellation stops new runs,
// cancels the context of every running task and waits up to the stop
// timeout for them to return. It returns nil after a clean stop and an
// error when tasks were still running at the deadline.
func (r *Runner) Start(ctx context.Context) error {
	r.logger.Info("starting task runner")

	// Tasks run under taskCtx, which ends with ctx: a stop signal reaches
	// every running task immediately instead of after its own timeout.
	taskCtx, cancelTasks := context.WithCancel(ctx)
	defer cancelTasks()

	for name, task := range r.registry.All() {
		r.logger.Info("registering task", "task", name, "schedule", task.Schedule())

		_, err := r.cron.AddFunc(task.Schedule(), func() {
			r.executeTask(taskCtx, task)
		})
		if err != nil {
			return fmt.Errorf("failed to schedule task %s: %w", name, err)
		}
	}

	r.cron.Start()
	r.logger.Info("task runner started")

	<-ctx.Done()
	r.logger.Info("stopping task runner", "reason", context.Cause(ctx), "stop_timeout", r.stopTimeout.String())
	cancelTasks()
	return r.stop()
}

// executeTask runs a single task with timeout and error handling.
func (r *Runner) executeTask(ctx context.Context, task Task) {
	if ctx.Err() != nil {
		return
	}
	taskCtx, cancel := context.WithTimeout(ctx, task.Timeout())
	defer cancel()

	if tracing.Enabled() {
		var span trace.Span
		taskCtx, span = tracing.Tracer("goatflow/runner").Start(
			taskCtx,
			"runner.task."+task.Name(),
			trace.WithSpanKind(trace.SpanKindInternal),
			trace.WithAttributes(attribute.String("goatflow.runner.task", task.Name())),
		)
		defer span.End()
	}

	r.logger.InfoContext(taskCtx, "executing task", "task", task.Name())

	start := time.Now()
	err := runTaskSafely(taskCtx, task)
	duration := time.Since(start)

	if tracing.Enabled() {
		if span := trace.SpanFromContext(taskCtx); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
	}

	if err != nil {
		r.logger.ErrorContext(taskCtx, "task failed", "task", task.Name(), "duration", duration.String(), "error", err)
	} else {
		r.logger.InfoContext(taskCtx, "task completed", "task", task.Name(), "duration", duration.String())
	}
}

// runTaskSafely runs a task, converting a panic into an error so a faulty
// task cannot crash the process (the cron Recover chain is a second net;
// this also protects direct executeTask callers).
func runTaskSafely(ctx context.Context, task Task) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("task %s panicked: %v", task.Name(), r)
		}
	}()
	return task.Run(ctx)
}

// stop prevents new runs and waits up to the stop timeout for running tasks.
func (r *Runner) stop() error {
	done := r.cron.Stop() // done closes when every running job has returned
	select {
	case <-done.Done():
		r.logger.Info("task runner stopped")
		return nil
	case <-time.After(r.stopTimeout):
		r.logger.Error("tasks still running at stop timeout; exiting without them", "stop_timeout", r.stopTimeout.String())
		return fmt.Errorf("runner: tasks still running after %s", r.stopTimeout)
	}
}
