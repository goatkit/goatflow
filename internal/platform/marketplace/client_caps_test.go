package marketplace

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

func TestFetchIndex_OversizedRejected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Valid JSON padded past the cap: must be rejected before parsing.
		w.Write([]byte(`{"version":1,"plugins":[]}`))
		w.Write(make([]byte, maxIndexBytes))
	}))
	defer server.Close()

	client := NewClient(t.TempDir())
	client.indexURL = server.URL
	if _, err := client.FetchIndex(); err == nil {
		t.Fatal("oversized index should be rejected")
	}
	if client.index != nil {
		t.Error("oversized index must not be cached")
	}
}

func TestFetchIndex_ConcurrentSafe(t *testing.T) {
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(Index{Version: 1, Plugins: []PluginEntry{{Name: "p"}}})
	}))
	defer server.Close()

	client := NewClient(t.TempDir())
	client.indexURL = server.URL

	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			idx, err := client.FetchIndex()
			if err != nil {
				errs <- err
				return
			}
			if len(idx.Plugins) != 1 {
				errs <- fmt.Errorf("unexpected index: %+v", idx)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Errorf("expected exactly one index fetch, got %d", hits.Load())
	}
}

func TestFetchIndex_ExpiredRefetches(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(Index{Version: 1})
	}))
	defer server.Close()

	client := NewClient(t.TempDir())
	client.indexURL = server.URL
	if _, err := client.FetchIndex(); err != nil {
		t.Fatal(err)
	}
	// Age the cache past the TTL.
	client.indexMu.Lock()
	client.indexFetched = client.indexFetched.Add(-indexCacheTTL - 1)
	client.indexMu.Unlock()
	if _, err := client.FetchIndex(); err != nil {
		t.Fatal(err)
	}
}
