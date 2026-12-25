//go:build linux

package grpc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goatkit/goatflow/internal/platform/plugin"
)

func TestPluginCommandFailsWhenWriteDirCannotBeCreated(t *testing.T) {
	// A regular file as pluginTmpBase's parent makes MkdirAll fail.
	f, err := os.CreateTemp(t.TempDir(), "blocker")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	old := pluginTmpBase
	pluginTmpBase = filepath.Join(f.Name(), "sub")
	defer func() { pluginTmpBase = old }()

	if _, err := pluginTmpDir("plug"); err == nil {
		t.Fatal("pluginTmpDir: expected MkdirAll error, got nil")
	}
	_, _, err = pluginCommand("/bin/true", "plug", plugin.ResourcePolicy{})
	if err == nil || !strings.Contains(err.Error(), "create plugin write dir") {
		t.Fatalf("pluginCommand err = %v, want write-dir creation failure", err)
	}
}
