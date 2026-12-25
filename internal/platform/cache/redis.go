package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"

	"github.com/goatkit/goatflow/internal/platform/tracing"
)

// RedisCache implements a distributed caching layer using Redis.
type RedisCache struct {
	client      *redis.Client
	cluster     *redis.ClusterClient
	isCluster   bool
	defaultTTL  time.Duration
	keyPrefix   string
	metrics     *CacheMetrics
	compression bool
	maxRetries  int
}

// CacheMetrics tracks cache performance.
type CacheMetrics struct {
	hits    prometheus.Counter
	misses  prometheus.Counter
	errors  prometheus.Counter
	sets    prometheus.Counter
	deletes prometheus.Counter
	latency prometheus.Histogram
}

// CacheConfig defines cache configuration.
type CacheConfig struct {
	// Redis connection
	RedisAddr     []string
	RedisPassword string
	RedisDB       int

	// Cluster mode
	ClusterMode bool

	// Cache settings
	DefaultTTL  time.Duration
	KeyPrefix   string
	Compression bool
	MaxRetries  int

	// Pool settings
	PoolSize     int
	MinIdleConns int
	MaxConnAge   time.Duration

	// Timeouts
	DialTimeout  time.Duration
	ReadTimeout  time.Duration
	WriteTimeout time.Duration
}

// sharedCacheMetrics is created exactly once: promauto-style re-registration
// on every NewRedisCache would panic on the second call.
var (
	sharedMetricsOnce sync.Once
	sharedMetrics     *CacheMetrics
)

func sharedCacheMetrics() *CacheMetrics {
	sharedMetricsOnce.Do(func() {
		sharedMetrics = &CacheMetrics{
			hits: prometheus.NewCounter(prometheus.CounterOpts{
				Name: "cache_hits_total",
				Help: "Total number of cache hits",
			}),
			misses: prometheus.NewCounter(prometheus.CounterOpts{
				Name: "cache_misses_total",
				Help: "Total number of cache misses",
			}),
			errors: prometheus.NewCounter(prometheus.CounterOpts{
				Name: "cache_errors_total",
				Help: "Total number of cache errors",
			}),
			sets: prometheus.NewCounter(prometheus.CounterOpts{
				Name: "cache_sets_total",
				Help: "Total number of cache sets",
			}),
			deletes: prometheus.NewCounter(prometheus.CounterOpts{
				Name: "cache_deletes_total",
				Help: "Total number of cache deletes",
			}),
			latency: prometheus.NewHistogram(prometheus.HistogramOpts{
				Name:    "cache_operation_duration_seconds",
				Help:    "Cache operation latency",
				Buckets: prometheus.DefBuckets,
			}),
		}
		// Register once, explicitly, with the default registry.
		prometheus.DefaultRegisterer.MustRegister(
			sharedMetrics.hits, sharedMetrics.misses, sharedMetrics.errors,
			sharedMetrics.sets, sharedMetrics.deletes, sharedMetrics.latency,
		)
	})
	return sharedMetrics
}

// newStandaloneClient builds (but does not ping) a standalone client,
// wiring MaxRetries and MaxConnAge through.
func newStandaloneClient(config *CacheConfig) *redis.Client {
	client := redis.NewClient(&redis.Options{
		Addr:            config.RedisAddr[0],
		Password:        config.RedisPassword,
		DB:              config.RedisDB,
		DialTimeout:     config.DialTimeout,
		ReadTimeout:     config.ReadTimeout,
		WriteTimeout:    config.WriteTimeout,
		PoolSize:        config.PoolSize,
		MinIdleConns:    config.MinIdleConns,
		MaxRetries:      config.MaxRetries,
		ConnMaxLifetime: config.MaxConnAge,
	})
	client.AddHook(tracing.NewRedisHook())
	return client
}

// newClusterClient builds (but does not ping) a cluster client, wiring
// MaxRetries and MaxConnAge through.
func newClusterClient(config *CacheConfig) *redis.ClusterClient {
	client := redis.NewClusterClient(&redis.ClusterOptions{
		Addrs:           config.RedisAddr,
		Password:        config.RedisPassword,
		DialTimeout:     config.DialTimeout,
		ReadTimeout:     config.ReadTimeout,
		WriteTimeout:    config.WriteTimeout,
		PoolSize:        config.PoolSize,
		MinIdleConns:    config.MinIdleConns,
		MaxRetries:      config.MaxRetries,
		ConnMaxLifetime: config.MaxConnAge,
	})
	client.AddHook(tracing.NewRedisHook())
	return client
}

// NewRedisCache creates a new Redis cache instance.
func NewRedisCache(config *CacheConfig) (*RedisCache, error) {
	if config == nil {
		return nil, errors.New("cache config is nil")
	}
	if len(config.RedisAddr) == 0 {
		return nil, errors.New("cache config has no Redis address")
	}
	cache := &RedisCache{
		defaultTTL:  config.DefaultTTL,
		keyPrefix:   config.KeyPrefix,
		compression: config.Compression,
		maxRetries:  config.MaxRetries,
		isCluster:   config.ClusterMode,
		metrics:     sharedCacheMetrics(),
	}

	if config.ClusterMode {
		cache.cluster = newClusterClient(config)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := cache.cluster.Ping(ctx).Err(); err != nil {
			_ = cache.cluster.Close()
			return nil, fmt.Errorf("failed to connect to Redis cluster: %w", err)
		}
	} else {
		cache.client = newStandaloneClient(config)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := cache.client.Ping(ctx).Err(); err != nil {
			_ = cache.client.Close()
			return nil, fmt.Errorf("failed to connect to Redis: %w", err)
		}
	}
	return cache, nil
}

// getClient returns the appropriate Redis client, or nil when unconfigured.
// The typed-pointer checks matter: a nil *redis.Client wrapped in a
// Cmdable interface would otherwise look non-nil.
func (rc *RedisCache) getClient() redis.Cmdable {
	if rc == nil {
		return nil
	}
	if rc.isCluster {
		if rc.cluster != nil {
			return rc.cluster
		}
		return nil
	}
	if rc.client != nil {
		return rc.client
	}
	return nil
}

// requireClient returns the client or an error when there is none, and
// guarantees metrics are initialised for callers that record them.
func (rc *RedisCache) requireClient() (redis.Cmdable, error) {
	if rc == nil {
		return nil, errors.New("cache client is nil")
	}
	client := rc.getClient()
	if client == nil {
		return nil, errors.New("cache client is nil")
	}
	if rc.metrics == nil {
		rc.metrics = sharedCacheMetrics()
	}
	return client, nil
}

// startTimer returns a stop function recording latency; it is a no-op when
// metrics are unavailable (e.g. a zero-value RedisCache).
func (rc *RedisCache) startTimer() func() {
	if rc == nil || rc.metrics == nil || rc.metrics.latency == nil {
		return func() {}
	}
	timer := prometheus.NewTimer(rc.metrics.latency)
	return func() { timer.ObserveDuration() }
}

// Get retrieves a value from Redis.
func (rc *RedisCache) Get(ctx context.Context, key string) (interface{}, error) {
	defer rc.startTimer()()
	if rc == nil {
		return nil, errors.New("cache client is nil")
	}
	fullKey := rc.keyPrefix + key
	client, err := rc.requireClient()
	if err != nil {
		return nil, err
	}

	val, err := client.Get(ctx, fullKey).Bytes()
	if err != nil {
		if err == redis.Nil {
			rc.metrics.misses.Inc()
			return nil, nil //nolint:nilnil
		}
		rc.metrics.errors.Inc()
		return nil, err
	}

	rc.metrics.hits.Inc()

	// Decompress if needed
	if rc.compression {
		val = decompress(val)
	}

	return val, nil
}

// Set stores a value in Redis.
func (rc *RedisCache) Set(ctx context.Context, key string, value interface{}, ttl time.Duration) error {
	defer rc.startTimer()()
	if rc == nil {
		return errors.New("cache client is nil")
	}
	fullKey := rc.keyPrefix + key
	client, err := rc.requireClient()
	if err != nil {
		return err
	}

	// Serialize value
	data, err := json.Marshal(value)
	if err != nil {
		rc.metrics.errors.Inc()
		return err
	}

	// Compress if needed
	if rc.compression {
		data = compress(data)
	}

	// Use default TTL if not specified
	if ttl == 0 {
		ttl = rc.defaultTTL
	}

	err = client.Set(ctx, fullKey, data, ttl).Err()
	if err != nil {
		rc.metrics.errors.Inc()
		return err
	}

	rc.metrics.sets.Inc()
	return nil
}

// Delete removes a value from Redis.
func (rc *RedisCache) Delete(ctx context.Context, key string) error {
	defer rc.startTimer()()
	if rc == nil {
		return errors.New("cache client is nil")
	}
	fullKey := rc.keyPrefix + key
	client, err := rc.requireClient()
	if err != nil {
		return err
	}

	err = client.Del(ctx, fullKey).Err()
	if err != nil {
		rc.metrics.errors.Inc()
		return err
	}

	rc.metrics.deletes.Inc()
	return nil
}

// Clear removes all keys matching a pattern.
func (rc *RedisCache) Clear(ctx context.Context, pattern string) error {
	defer rc.startTimer()()
	if rc == nil {
		return errors.New("cache client is nil")
	}
	fullPattern := rc.keyPrefix + pattern
	client, err := rc.requireClient()
	if err != nil {
		return err
	}

	// Use SCAN to find keys (safe for production). The cursor must be carried
	// across iterations: a single SCAN page returns at most `count` keys, and
	// breaking on a zero initial cursor left every key past the first page
	// undeleted.
	var keys []string

	scanNode := func(ctx context.Context, node *redis.Client) error {
		var cursor uint64
		for {
			batch, next, err := node.Scan(ctx, cursor, fullPattern, 100).Result()
			if err != nil {
				return err
			}
			keys = append(keys, batch...)
			cursor = next
			if cursor == 0 {
				return nil
			}
		}
	}

	if rc.isCluster {
		// For cluster, scan every master node.
		if err := rc.cluster.ForEachMaster(ctx, scanNode); err != nil {
			rc.metrics.errors.Inc()
			return err
		}
	} else if err := scanNode(ctx, rc.client); err != nil {
		rc.metrics.errors.Inc()
		return err
	}

	// Delete keys in batches
	if len(keys) > 0 {
		pipe := client.Pipeline()
		for _, key := range keys {
			pipe.Del(ctx, key)
		}
		_, err := pipe.Exec(ctx)
		if err != nil {
			rc.metrics.errors.Inc()
			return err
		}
	}

	rc.metrics.deletes.Add(float64(len(keys)))
	return nil
}

// GetMulti retrieves multiple values from Redis.
func (rc *RedisCache) GetMulti(ctx context.Context, keys []string) (map[string]interface{}, error) {
	defer rc.startTimer()()
	if rc == nil {
		return nil, errors.New("cache client is nil")
	}
	result := make(map[string]interface{})
	if len(keys) == 0 {
		return result, nil
	}

	client, err := rc.requireClient()
	if err != nil {
		return result, err
	}
	pipe := client.Pipeline()

	// Add all GET commands to pipeline
	fullKeys := make([]string, len(keys))
	for i, key := range keys {
		fullKeys[i] = rc.keyPrefix + key
		pipe.Get(ctx, fullKeys[i])
	}

	// Execute pipeline
	cmds, err := pipe.Exec(ctx)
	if err != nil && err != redis.Nil {
		rc.metrics.errors.Inc()
		return result, err
	}

	// Process results
	for i, cmd := range cmds {
		if i >= len(keys) {
			break
		}

		stringCmd := cmd.(*redis.StringCmd)
		val, err := stringCmd.Bytes()
		if err == nil {
			// Decompress if needed
			if rc.compression {
				val = decompress(val)
			}
			result[keys[i]] = val
			rc.metrics.hits.Inc()
		} else if err == redis.Nil {
			rc.metrics.misses.Inc()
		} else {
			rc.metrics.errors.Inc()
		}
	}

	return result, nil
}

// SetMulti stores multiple values in Redis.
func (rc *RedisCache) SetMulti(ctx context.Context, items map[string]interface{}, ttl time.Duration) error {
	defer rc.startTimer()()
	if rc == nil {
		return errors.New("cache client is nil")
	}
	if len(items) == 0 {
		return nil
	}

	client, err := rc.requireClient()
	if err != nil {
		return err
	}
	pipe := client.Pipeline()

	// Use default TTL if not specified
	if ttl == 0 {
		ttl = rc.defaultTTL
	}

	// Add all SET commands to pipeline
	for key, value := range items {
		fullKey := rc.keyPrefix + key

		// Serialize value
		data, err := json.Marshal(value)
		if err != nil {
			rc.metrics.errors.Inc()
			return err
		}

		// Compress if needed
		if rc.compression {
			data = compress(data)
		}

		pipe.Set(ctx, fullKey, data, ttl)
	}

	// Execute pipeline
	_, err = pipe.Exec(ctx)
	if err != nil {
		rc.metrics.errors.Inc()
		return err
	}

	rc.metrics.sets.Add(float64(len(items)))
	return nil
}

// Exists checks if a key exists in Redis.
func (rc *RedisCache) Exists(ctx context.Context, key string) (bool, error) {
	defer rc.startTimer()()
	if rc == nil {
		return false, errors.New("cache client is nil")
	}
	fullKey := rc.keyPrefix + key
	client, err := rc.requireClient()
	if err != nil {
		return false, err
	}

	exists, err := client.Exists(ctx, fullKey).Result()
	if err != nil {
		rc.metrics.errors.Inc()
		return false, err
	}

	return exists > 0, nil
}

// TTL returns the TTL of a key.
func (rc *RedisCache) TTL(ctx context.Context, key string) (time.Duration, error) {
	if rc == nil {
		return 0, errors.New("cache client is nil")
	}
	fullKey := rc.keyPrefix + key
	client, err := rc.requireClient()
	if err != nil {
		return 0, err
	}

	ttl, err := client.TTL(ctx, fullKey).Result()
	if err != nil {
		rc.metrics.errors.Inc()
		return 0, err
	}

	return ttl, nil
}

// Expire sets a new TTL for a key.
func (rc *RedisCache) Expire(ctx context.Context, key string, ttl time.Duration) error {
	if rc == nil {
		return errors.New("cache client is nil")
	}
	fullKey := rc.keyPrefix + key
	client, err := rc.requireClient()
	if err != nil {
		return err
	}

	err = client.Expire(ctx, fullKey, ttl).Err()
	if err != nil {
		rc.metrics.errors.Inc()
		return err
	}

	return nil
}

// GetObject retrieves and unmarshals a value from cache.
func (rc *RedisCache) GetObject(ctx context.Context, key string, dest interface{}) error {
	val, err := rc.Get(ctx, key)
	if err != nil {
		return err
	}
	if val == nil {
		return nil
	}

	// Unmarshal JSON data
	data, ok := val.([]byte)
	if !ok {
		return fmt.Errorf("cached value is not []byte")
	}

	return json.Unmarshal(data, dest)
}

// SetObject marshals and stores a value in cache.
func (rc *RedisCache) SetObject(ctx context.Context, key string, value interface{}, ttl time.Duration) error {
	return rc.Set(ctx, key, value, ttl)
}

// Invalidate removes cache entries matching pattern.
func (rc *RedisCache) Invalidate(ctx context.Context, pattern string) error {
	return rc.Clear(ctx, pattern)
}

// Info returns cache information.
func (rc *RedisCache) Info(ctx context.Context) (map[string]interface{}, error) {
	if rc == nil {
		return nil, errors.New("cache client is nil")
	}
	client, err := rc.requireClient()
	if err != nil {
		return nil, err
	}

	info := make(map[string]interface{})

	// Get basic info from Redis
	if rc.isCluster {
		// For cluster mode, get info from first node
		err := rc.cluster.ForEachMaster(ctx, func(ctx context.Context, client *redis.Client) error {
			result, err := client.Info(ctx).Result()
			if err == nil {
				info["redis_info"] = result
			}
			return err
		})
		if err != nil {
			return nil, err
		}
	} else {
		result, err := client.Info(ctx).Result()
		if err != nil {
			return nil, err
		}
		info["redis_info"] = result
	}

	info["key_prefix"] = rc.keyPrefix
	info["default_ttl"] = rc.defaultTTL.String()
	info["compression"] = rc.compression

	return info, nil
}

// Pipeline executes a batch of operations.
func (rc *RedisCache) Pipeline(ctx context.Context, fn func(pipe redis.Pipeliner) error) error {
	if rc == nil {
		return errors.New("cache client is nil")
	}
	client, err := rc.requireClient()
	if err != nil {
		return err
	}
	pipe := client.Pipeline()

	if err := fn(pipe); err != nil {
		return err
	}

	_, err = pipe.Exec(ctx)
	return err
}

// Close closes the Redis connection.
func (rc *RedisCache) Close() error {
	if rc == nil {
		return errors.New("cache client is nil")
	}
	if rc.isCluster {
		if rc.cluster == nil {
			return errors.New("cache client is nil")
		}
		return rc.cluster.Close()
	}
	if rc.client == nil {
		return errors.New("cache client is nil")
	}
	return rc.client.Close()
}
