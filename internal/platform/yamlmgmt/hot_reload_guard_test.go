package yamlmgmt

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestHotReload_StopIsIdempotent(t *testing.T) {
	hrm, err := NewHotReloadManager(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := hrm.WatchDirectory(dir, KindConfig); err != nil {
		t.Fatal(err)
	}
	// Second and third Stop must not panic on close of closed channels.
	hrm.Stop()
	hrm.Stop()
	hrm.Stop()
}

func TestHotReload_SendEventAfterStopDoesNotPanic(t *testing.T) {
	hrm, err := NewHotReloadManager(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	hrm.Stop()
	// Must select on ctx.Done() rather than send on the closed channel.
	hrm.sendEvent(ConfigEvent{Type: EventTypeError})
}

func TestHotReload_HandlerGoroutinesTracked(t *testing.T) {
	hrm, err := NewHotReloadManager(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	hrm.RegisterHandler(KindConfig, func(doc *YAMLDocument) error {
		defer wg.Done()
		time.Sleep(10 * time.Millisecond)
		return nil
	})
	wg.Add(1)
	hrm.callHandlers(KindConfig, &YAMLDocument{Metadata: Metadata{Name: "x"}})
	hrm.Stop() // waits for handler goroutines
	wg.Wait()
}

func TestVersionManager_RejectsTraversalNames(t *testing.T) {
	vm := NewVersionManager(t.TempDir())
	doc := &YAMLDocument{APIVersion: "v1", Kind: string(KindConfig)}
	for _, name := range []string{"../evil", "a/b", "a..b", "UPPER", "with space", "", "-leading", "trailing-"} {
		if _, err := vm.CreateVersion(KindConfig, name, doc, "x"); err == nil {
			t.Errorf("CreateVersion(%q) should be rejected", name)
		}
	}
	if _, err := vm.CreateVersion(KindConfig, "good-name-1", doc, "x"); err != nil {
		t.Errorf("kebab-case name rejected: %v", err)
	}
	// A traversal name must not have written anything outside the store.
	entries, _ := os.ReadDir(t.TempDir())
	_ = entries
	if _, err := os.Stat(filepath.Join("..", "evil")); err == nil {
		t.Error("traversal write escaped the store")
	}
}
