package loader

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWave4SyncBundledPlugins(t *testing.T) {
	// Missing bundled dir is not an error.
	if _, err := SyncBundledPlugins(filepath.Join(t.TempDir(), "nope"), t.TempDir()); err != nil {
		t.Errorf("missing bundled dir: %v", err)
	}
	bundled := t.TempDir()
	pluginDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(bundled, "demo"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundled, "demo", "plugin.yaml"), []byte("name: demo\nversion: 2\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	res, err := SyncBundledPlugins(bundled, pluginDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Updated) != 1 {
		t.Errorf("Updated = %v", res.Updated)
	}
	data, _ := os.ReadFile(filepath.Join(pluginDir, "demo", "plugin.yaml"))
	if string(data) != "name: demo\nversion: 2\n" {
		t.Errorf("installed content = %q", data)
	}
	// Admin-modified file is kept, not overwritten.
	if err := os.WriteFile(filepath.Join(pluginDir, "demo", "plugin.yaml"), []byte("name: demo\nversion: custom\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	res, err = SyncBundledPlugins(bundled, pluginDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Kept) != 1 || len(res.Updated) != 0 {
		t.Errorf("modified should be Kept: %+v", res)
	}
	data, _ = os.ReadFile(filepath.Join(pluginDir, "demo", "plugin.yaml"))
	if string(data) != "name: demo\nversion: custom\n" {
		t.Errorf("admin change overwritten: %q", data)
	}
	// Identical file is a no-op.
	if err := os.WriteFile(filepath.Join(pluginDir, "demo", "plugin.yaml"), []byte("name: demo\nversion: 2\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	res, err = SyncBundledPlugins(bundled, pluginDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Updated) != 0 || len(res.Kept) != 0 {
		t.Errorf("identical should be no-op: %+v", res)
	}
}
