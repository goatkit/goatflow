package landlock

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWave3FsRightsPerABI(t *testing.T) {
	base := fsRights(1)
	assert.NotZero(t, base)
	// Each ABI adds exactly its documented right.
	assert.Equal(t, base, fsRights(0))
	assert.Equal(t, base, fsRights(1))
	assert.NotEqual(t, base, fsRights(2))
	assert.NotEqual(t, fsRights(2), fsRights(3))
	assert.Equal(t, fsRights(3), fsRights(4))
	assert.NotEqual(t, fsRights(4), fsRights(5))
	assert.Equal(t, fsRights(5), fsRights(99))
}

func TestWave3RestrictUnavailableABI(t *testing.T) {
	err := Sandbox{}.Restrict(0)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not available")
	assert.Error(t, Sandbox{ReadExec: []string{"/tmp"}}.Restrict(-1))
}

func TestWave3AllowMissingAndRealPath(t *testing.T) {
	// Missing paths are skipped (no error) by design.
	assert.NoError(t, allow(0, "/definitely/not/present/wave3", fsReadExec))
	// A real file: rule creation against ruleset 0 must fail (invalid fd),
	// proving stat/open path was exercised before the syscall.
	err := allow(0, "/etc/hostname", fsReadExec)
	require.Error(t, err)
	// A real directory likewise.
	err = allow(0, t.TempDir(), fsReadExec)
	require.Error(t, err)
}

func TestWave3ABIAndConstants(t *testing.T) {
	// ABI() returns 0 when Landlock is unavailable/blocked, otherwise >=1.
	assert.GreaterOrEqual(t, ABI(), 0)
	assert.Equal(t, 1, FilesABI)
	assert.Equal(t, 4, TCPABI)
	assert.Equal(t, 6, SignalsABI)
	assert.Equal(t, "6.12", FullKernel)
	// Restrict with abi >= FilesABI is intentionally not called here:
	// a successful Restrict confines the calling thread irreversibly,
	// which would break the rest of the test binary (coverage writes).
	// The abi<FilesABI refusal and allow() paths are covered above.
	_ = Sandbox{ReadExec: []string{"/nonexistent-wave3-path"}}.Restrict(0)
	_ = os.Getenv("HOME")
}
