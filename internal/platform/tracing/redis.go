package tracing

import (
	"context"
	"errors"
	"net"

	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

type redisHook struct{}

// NewRedisHook returns a go-redis hook that emits OpenTelemetry client spans
// for Valkey commands and pipelines without recording keys or arguments.
func NewRedisHook() redis.Hook {
	return &redisHook{}
}

func (h *redisHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

func (h *redisHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if !Enabled() {
			return next(ctx, cmd)
		}

		op := cmd.Name()
		if op == "" {
			op = "cmd"
		}
		ctx, span := Tracer("goatflow/valkey").Start(ctx, "valkey."+op,
			trace.WithSpanKind(trace.SpanKindClient),
			trace.WithAttributes(
				attribute.String("db.system", "valkey"),
				attribute.String("db.operation.name", op),
			),
		)
		defer span.End()

		err := next(ctx, cmd)
		if err != nil && !errors.Is(err, redis.Nil) {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		return err
	}
}

func (h *redisHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if !Enabled() {
			return next(ctx, cmds)
		}

		ctx, span := Tracer("goatflow/valkey").Start(ctx, "valkey.pipeline",
			trace.WithSpanKind(trace.SpanKindClient),
			trace.WithAttributes(
				attribute.String("db.system", "valkey"),
				attribute.String("db.operation.name", "pipeline"),
				attribute.Int("valkey.pipeline.length", len(cmds)),
			),
		)
		defer span.End()

		err := next(ctx, cmds)
		if err != nil && !errors.Is(err, redis.Nil) {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		return err
	}
}
