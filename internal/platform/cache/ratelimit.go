package cache

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// rateLimitScript atomically refills and consumes one token from a single hash
// key (`tokens`, `ts`) so standalone Valkey and Cluster setups behave alike.
var rateLimitScript = redis.NewScript(`
local key = KEYS[1]
local limit = tonumber(ARGV[1])
local window_ms = tonumber(ARGV[2])
local now_ms = tonumber(ARGV[3])

local rate = limit / window_ms
local vals = redis.call("HMGET", key, "tokens", "ts")
local tokens = tonumber(vals[1])
local ts = tonumber(vals[2])

if tokens == nil or ts == nil then
	tokens = limit
	ts = now_ms
else
	local elapsed = math.max(0, now_ms - ts)
	tokens = math.min(limit, tokens + elapsed * rate)
end

local allowed = 0
local retry_ms = 0
if tokens >= 1 then
	tokens = tokens - 1
	allowed = 1
else
	retry_ms = math.ceil((1 - tokens) / rate)
end

local ttl_ms = math.max(window_ms * 2, 60000)
redis.call("HSET", key, "tokens", tostring(tokens), "ts", tostring(now_ms))
redis.call("PEXPIRE", key, ttl_ms)

return {allowed, math.floor(tokens), retry_ms}
`)

// TakeRateLimitToken consumes one token for key using a token bucket of limit
// requests per window backed by Valkey/Redis.
func (rc *RedisCache) TakeRateLimitToken(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, remaining int, retryAfter time.Duration, err error) {
	if limit <= 0 || window <= 0 {
		return true, 0, 0, nil
	}
	if rc == nil || (rc.isCluster && rc.cluster == nil) || (!rc.isCluster && rc.client == nil) {
		return false, 0, 0, fmt.Errorf("cache client is nil")
	}
	client := rc.getClient()

	windowMs := window.Milliseconds()
	if windowMs <= 0 {
		windowMs = 1
	}
	nowMs := time.Now().UnixMilli()
	fullKey := rc.keyPrefix + "ratelimit:" + key

	res, err := rateLimitScript.Run(ctx, client, []string{fullKey}, limit, windowMs, nowMs).Slice()
	if err != nil {
		return false, 0, 0, err
	}
	if len(res) < 3 {
		return false, 0, 0, fmt.Errorf("unexpected rate limit script result length %d", len(res))
	}

	allowedInt, err := parseRedisInt64(res[0])
	if err != nil {
		return false, 0, 0, err
	}
	remInt, err := parseRedisInt64(res[1])
	if err != nil {
		return false, 0, 0, err
	}
	retryMs, err := parseRedisInt64(res[2])
	if err != nil {
		return false, 0, 0, err
	}

	if allowedInt == 1 {
		return true, int(remInt), 0, nil
	}
	retrySec := (retryMs + 999) / 1000
	if retrySec < 1 {
		retrySec = 1
	}
	return false, 0, time.Duration(retrySec) * time.Second, nil
}

func parseRedisInt64(v any) (int64, error) {
	switch x := v.(type) {
	case int64:
		return x, nil
	case int:
		return int64(x), nil
	case string:
		return strconv.ParseInt(x, 10, 64)
	case []byte:
		return strconv.ParseInt(string(x), 10, 64)
	default:
		return 0, fmt.Errorf("unexpected numeric type %T", v)
	}
}
