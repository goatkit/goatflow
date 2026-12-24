package api

import "testing"

// An empty middleware list must default to auth; only an explicit
// `public` entry registers the route unauthenticated.
func TestPluginRouteMiddlewareEmptyDefaultsToAuth(t *testing.T) {
	chain, err := pluginRouteMiddleware("p", nil, true)
	if err != nil {
		t.Fatalf("pluginRouteMiddleware(nil): %v", err)
	}
	if len(chain) != 1 {
		t.Fatalf("empty middleware: got %d handlers, want 1 (auth)", len(chain))
	}

	chain, err = pluginRouteMiddleware("p", []string{}, true)
	if err != nil {
		t.Fatalf("pluginRouteMiddleware(empty): %v", err)
	}
	if len(chain) != 1 {
		t.Fatalf("empty middleware: got %d handlers, want 1 (auth)", len(chain))
	}

	chain, err = pluginRouteMiddleware("p", []string{"public"}, true)
	if err != nil {
		t.Fatalf("pluginRouteMiddleware(public): %v", err)
	}
	if len(chain) != 0 {
		t.Fatalf("public: got %d handlers, want 0", len(chain))
	}

	if _, err := pluginRouteMiddleware("p", []string{"public", "auth"}, true); err == nil {
		t.Fatal("public combined with other middleware must be an error")
	}
}
