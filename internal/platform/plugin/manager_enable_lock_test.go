package plugin_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/goatkit/goatflow/internal/platform/plugin"
	"github.com/goatkit/goatflow/internal/platform/plugin/example"
)

// blockingSaveHost blocks inside the sysconfig UPDATE that persists the
// enabled state, so the test can observe whether m.mu is held across it.
type blockingSaveHost struct {
	mockHostAPI
	entered chan struct{}
	release chan struct{}
	once    bool
}

func (h *blockingSaveHost) DBExec(ctx context.Context, query string, args ...any) (int64, error) {
	if strings.Contains(query, "UPDATE sysconfig_modified") && !h.once {
		h.once = true
		close(h.entered)
		<-h.release
		return 1, nil
	}
	return h.mockHostAPI.DBExec(ctx, query, args...)
}

// IsEnabled must block until Enable's persist finishes and the flip lands:
// persist and flip are serialized under one lock, so no reader can observe
// a state that contradicts the in-flight persist.
func TestEnableHoldsLockAcrossPersistAndFlip(t *testing.T) {
	host := &blockingSaveHost{entered: make(chan struct{}), release: make(chan struct{})}
	mgr := plugin.NewManager(host)
	if err := mgr.Register(context.Background(), example.NewHelloPlugin()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	enableDone := make(chan error, 1)
	go func() { enableDone <- mgr.Enable("hello") }()
	<-host.entered // Enable is blocked inside savePluginEnabled.

	observed := make(chan bool, 1)
	go func() { observed <- mgr.IsEnabled("hello") }()
	select {
	case v := <-observed:
		t.Fatalf("IsEnabled returned %v while Enable's persist was still blocked", v)
	case <-time.After(200 * time.Millisecond):
		// Blocked on m.mu, as required.
	}
	close(host.release)
	if err := <-enableDone; err != nil {
		t.Fatalf("Enable: %v", err)
	}
	select {
	case v := <-observed:
		if !v {
			t.Fatal("IsEnabled = false after Enable completed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("IsEnabled did not return after Enable completed")
	}
}
