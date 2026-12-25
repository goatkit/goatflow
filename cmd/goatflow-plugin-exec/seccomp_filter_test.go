//go:build linux && (amd64 || arm64)

package main

import (
	"encoding/binary"
	"testing"

	"golang.org/x/sys/unix"
)

// runFilter interprets the seccomp BPF program of networkFilter against one
// synthetic seccomp_data sample and returns the verdict action.
func runFilter(f []unix.SockFilter, nr, arch, arg0 uint32) uint32 {
	data := make([]byte, 64)
	binary.LittleEndian.PutUint32(data[offNr:], nr)
	binary.LittleEndian.PutUint32(data[offArch:], arch)
	binary.LittleEndian.PutUint32(data[offArg0:], arg0)

	var a uint32
	for pc := 0; pc < len(f); {
		ins := &f[pc]
		k := uint32(ins.K)
		switch ins.Code {
		case bpfLoad:
			a = binary.LittleEndian.Uint32(data[k:])
		case bpfJEq:
			if a == k {
				pc += 1 + int(ins.Jt)
			} else {
				pc += 1 + int(ins.Jf)
			}
			continue
		case bpfJGE:
			if a >= k {
				pc += 1 + int(ins.Jt)
			} else {
				pc += 1 + int(ins.Jf)
			}
			continue
		case bpfRet:
			return k
		}
		pc++
	}
	return unix.SECCOMP_RET_ALLOW
}

func TestNetworkFilterDecisions(t *testing.T) {
	f := networkFilter()
	allow := uint32(unix.SECCOMP_RET_ALLOW)
	deny := uint32(unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM))
	kill := uint32(unix.SECCOMP_RET_KILL_PROCESS)

	cases := []struct {
		name           string
		nr, arch, arg0 uint32
		want           uint32
	}{
		{"unix socket allowed", unix.SYS_SOCKET, auditArch, unix.AF_UNIX, allow},
		{"inet socket denied", unix.SYS_SOCKET, auditArch, unix.AF_INET, deny},
		{"inet6 socket denied", unix.SYS_SOCKET, auditArch, unix.AF_INET6, deny},
		{"io_uring_setup denied", unix.SYS_IO_URING_SETUP, auditArch, 0, deny},
		{"unrelated syscall allowed", unix.SYS_OPENAT, auditArch, 0, allow},
		{"foreign architecture killed", unix.SYS_OPENAT, auditArch + 1, 0, kill},
		{"foreign arch unix socket killed", unix.SYS_SOCKET, auditArch + 1, unix.AF_UNIX, kill},
	}
	if denyX32 {
		cases = append(cases, struct {
			name           string
			nr, arch, arg0 uint32
			want           uint32
		}{"x32 syscall denied", 0x40000000, auditArch, 0, deny})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := runFilter(f, tc.nr, tc.arch, tc.arg0); got != tc.want {
				t.Errorf("verdict = %#x, want %#x", got, tc.want)
			}
		})
	}
}

func TestLowerPriorityRaisesNiceByTen(t *testing.T) {
	before, err := unix.Getpriority(unix.PRIO_PROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = unix.Setpriority(unix.PRIO_PROCESS, 0, before)
	})
	if err := lowerPriority(); err != nil {
		t.Fatal(err)
	}
	after, err := unix.Getpriority(unix.PRIO_PROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	// The raw syscall value is 20 - nice; raising nice by 10 lowers it by 10,
	// capped at 19 (nice 1).
	wantNice := 20 - before + 10
	if wantNice > 19 {
		wantNice = 19
	}
	if after != wantNice {
		t.Errorf("nice raw value = %d, want %d (nice %d -> %d)", after, wantNice, 20-before, 20-wantNice)
	}
}
