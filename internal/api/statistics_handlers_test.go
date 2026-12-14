package api

import "testing"

func TestStatsScopeCacheKey(t *testing.T) {
	t.Run("admin all queues", func(t *testing.T) {
		got := (statsScope{all: true, queueIDs: []int{1, 2}}).cacheKey()
		if got != "dashboard:stats:all" {
			t.Fatalf("cacheKey() = %q, want %q", got, "dashboard:stats:all")
		}
	})

	t.Run("empty queue scope", func(t *testing.T) {
		got := (statsScope{}).cacheKey()
		if got != "dashboard:stats:q:none" {
			t.Fatalf("cacheKey() = %q, want %q", got, "dashboard:stats:q:none")
		}
	})

	t.Run("deterministic sorted deduplicated queue scope", func(t *testing.T) {
		k1 := (statsScope{queueIDs: []int{9, 2, 9, 5, 2}}).cacheKey()
		k2 := (statsScope{queueIDs: []int{2, 5, 9}}).cacheKey()
		if k1 != "dashboard:stats:q:2,5,9" {
			t.Fatalf("cacheKey() = %q, want %q", k1, "dashboard:stats:q:2,5,9")
		}
		if k1 != k2 {
			t.Fatalf("cache keys not equal: %q vs %q", k1, k2)
		}
	})
}
