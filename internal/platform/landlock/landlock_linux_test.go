//go:build linux

package landlock

import "testing"

// fsRights must cover exactly the rights each ABI defines (bits are
// contiguous from LANDLOCK_ACCESS_FS_EXECUTE=1<<0): ABI 1 tops out at
// MAKE_SYM (1<<12), ABI 2 adds REFER (1<<13), ABI 3 adds TRUNCATE (1<<14)
// and ABI 5 adds IOCTL_DEV (1<<15).
func TestFsRightsPerABI(t *testing.T) {
	want := map[int]uint64{
		1: 1<<13 - 1,
		2: 1<<14 - 1,
		3: 1<<15 - 1,
		4: 1<<15 - 1,
		5: 1<<16 - 1,
		6: 1<<16 - 1,
	}
	for abi, mask := range want {
		if got := fsRights(abi); got != mask {
			t.Errorf("fsRights(%d) = %#x, want %#x", abi, got, mask)
		}
	}
}
