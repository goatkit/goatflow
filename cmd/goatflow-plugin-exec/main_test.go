//go:build linux

package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/goatkit/goatflow/internal/platform/landlock"
)

// The test binary doubles as the launcher (GOATFLOW_EXEC_TEST_LAUNCHER=1) and
// as the plugin it starts (first argument "probe").
const launcherEnv = "GOATFLOW_EXEC_TEST_LAUNCHER"

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "probe" {
		if err := probe(os.Args[2], os.Args[3:]); err != nil {
			fmt.Println(err)
			os.Exit(3)
		}
		os.Exit(0)
	}
	if os.Getenv(launcherEnv) == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

// sink keeps probe allocations reachable.
var sink [][]byte

func probe(mode string, args []string) error {
	switch mode {
	case "dial":
		c, err := net.DialTimeout("tcp", args[0], 2*time.Second)
		if err != nil {
			return err
		}
		return c.Close()
	case "listen-unix":
		l, err := net.Listen("unix", args[0])
		if err != nil {
			return err
		}
		return l.Close()
	case "alloc":
		mb, _ := strconv.Atoi(args[0])
		for range mb {
			b := make([]byte, 1<<20)
			for i := range b {
				b[i] = 1
			}
			sink = append(sink, b)
		}
		return nil
	case "runtime":
		fmt.Printf("GOMAXPROCS=%d GOMEMLIMIT=%d\n", runtime.GOMAXPROCS(0), debug.SetMemoryLimit(-1))
		return nil
	case "touch":
		return os.WriteFile(args[0], nil, 0o600)
	case "read":
		_, err := os.ReadFile(args[0])
		return err
	case "signal":
		pid, _ := strconv.Atoi(args[0])
		return syscall.Kill(pid, 0)
	case "list":
		_, err := os.ReadDir(args[0])
		return err
	}
	return errors.New("unknown probe " + mode)
}

// launch runs the launcher with flags, starting the probe with probeArgs.
func launch(t *testing.T, flags []string, probeArgs ...string) (string, error) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := append(append(flags, "--", self, "probe"), probeArgs...)
	cmd := exec.Command(self, args...)
	rawEnv := os.Environ()
	env := make([]string, 0, len(rawEnv)+1)
	var hasGoCoverDir bool
	for _, kv := range rawEnv {
		// Child probes execute under Landlock; redirect GOCOVERDIR into --write-dir
		// so Go's coverage runtime neither fails with EACCES nor warns on stderr.
		if strings.HasPrefix(kv, "GOCOVERDIR=") {
			hasGoCoverDir = true
			continue
		}
		env = append(env, kv)
	}
	if hasGoCoverDir {
		for i := 0; i+1 < len(flags); i++ {
			if flags[i] == "--write-dir" && filepath.IsAbs(flags[i+1]) {
				covDir := filepath.Join(flags[i+1], ".gocov")
				if mkErr := os.MkdirAll(covDir, 0o750); mkErr == nil {
					env = append(env, "GOCOVERDIR="+covDir)
				}
				break
			}
		}
	}
	cmd.Env = append(env, launcherEnv+"=1")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	return out.String(), err
}

func tcpListener(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return l.Addr().String()
}

// flags returns launcher flags with defaults for anything extra omits; the
// plugin may write only dir.
func flags(dir string, extra ...string) []string {
	return append([]string{"--memory-mb", "512", "--cpu-millis", "1000", "--write-dir", dir}, extra...)
}

func requireLandlock(t *testing.T, abi int) {
	t.Helper()
	if landlock.ABI() < abi {
		t.Skipf("kernel has Landlock ABI %d, this test needs %d", landlock.ABI(), abi)
	}
}

func TestDenyNetworkBlocksTCPButNotUnixSockets(t *testing.T) {
	addr := tcpListener(t)
	dir := t.TempDir()
	deny := flags(dir, "--deny-network")

	out, err := launch(t, deny, "dial", addr)
	if err == nil {
		t.Fatalf("TCP dial succeeded under --deny-network: %s", out)
	}
	if !strings.Contains(out, "operation not permitted") {
		t.Errorf("TCP dial failed for the wrong reason: %s", out)
	}

	sock := filepath.Join(dir, "p.sock")
	if out, err := launch(t, deny, "listen-unix", sock); err != nil {
		t.Errorf("unix socket refused under --deny-network: %v: %s", err, out)
	}
}

func TestNetworkAllowedWithoutDenyNetwork(t *testing.T) {
	addr := tcpListener(t)
	if out, err := launch(t, flags(t.TempDir()), "dial", addr); err != nil {
		t.Errorf("TCP dial failed without --deny-network: %v: %s", err, out)
	}
}

func TestMemoryLimitStopsOverAllocation(t *testing.T) {
	limit := []string{"--memory-mb", "128", "--cpu-millis", "1000", "--write-dir", t.TempDir()}
	if out, err := launch(t, limit, "alloc", "16"); err != nil {
		t.Fatalf("allocating 16 MiB under a 128 MiB limit failed: %v: %s", err, out)
	}
	out, err := launch(t, limit, "alloc", "256")
	if err == nil {
		t.Fatalf("allocating 256 MiB under a 128 MiB limit succeeded: %s", out)
	}
	if !strings.Contains(out, "out of memory") {
		t.Errorf("over-allocation failed for the wrong reason: %s", out)
	}
}

func TestGoRuntimeLimitsFollowFlags(t *testing.T) {
	t.Setenv("GOMAXPROCS", "")
	t.Setenv("GOMEMLIMIT", "")
	_ = os.Unsetenv("GOMAXPROCS") // t.Setenv restores them afterwards
	_ = os.Unsetenv("GOMEMLIMIT")
	out, err := launch(t, []string{"--memory-mb", "200", "--cpu-millis", "1500", "--write-dir", t.TempDir()}, "runtime")
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := fmt.Sprintf("GOMAXPROCS=2 GOMEMLIMIT=%d", 180<<20)
	if strings.TrimSpace(out) != want {
		t.Errorf("plugin runtime = %q, want %q", strings.TrimSpace(out), want)
	}
}

func TestRefusesToStartPluginWithoutLimits(t *testing.T) {
	for name, flags := range map[string][]string{
		"no memory":    {"--cpu-millis", "1000", "--write-dir", "/tmp", "--deny-network"},
		"no cpu":       {"--memory-mb", "512", "--write-dir", "/tmp"},
		"no write dir": {"--memory-mb", "512", "--cpu-millis", "1000"},
		"relative dir": {"--memory-mb", "512", "--cpu-millis", "1000", "--write-dir", "tmp"},
		"bad flag":     {"--memory-mb", "512", "--cpu-millis", "1000", "--write-dir", "/tmp", "--allow-everything"},
	} {
		t.Run(name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "started")
			out, err := launch(t, flags, "touch", marker)
			if err == nil {
				t.Fatalf("launcher succeeded: %s", out)
			}
			if !strings.Contains(out, "goatflow-plugin-exec:") {
				t.Errorf("no launcher error on stderr: %s", out)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Error("plugin ran although its limits were not applied")
			}
		})
	}
}

func TestSandboxConfinesFilesToWriteDir(t *testing.T) {
	requireLandlock(t, landlock.FilesABI)
	dir, elsewhere := t.TempDir(), t.TempDir()
	secret := filepath.Join(elsewhere, "secret")
	if err := os.WriteFile(secret, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := launch(t, flags(dir), "touch", filepath.Join(dir, "ok")); err != nil {
		t.Errorf("writing the write dir failed: %v: %s", err, out)
	}
	for name, probeArgs := range map[string][]string{
		"write elsewhere": {"touch", filepath.Join(elsewhere, "new")},
		"read elsewhere":  {"read", secret},
	} {
		out, err := launch(t, flags(dir), probeArgs...)
		if err == nil || !strings.Contains(out, "permission denied") {
			t.Errorf("%s: want permission denied, got %v: %s", name, err, out)
		}
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "new")); err == nil {
		t.Error("the plugin created a file outside its write dir")
	}
}

// The launcher's parent stands in for goats: same user, outside the sandbox.
func TestSandboxClosesOtherProcesses(t *testing.T) {
	requireLandlock(t, landlock.FilesABI)
	parent := strconv.Itoa(os.Getpid())
	for name, probeArgs := range map[string][]string{
		"parent's environment":  {"read", "/proc/" + parent + "/environ"},
		"parent's command line": {"read", "/proc/" + parent + "/cmdline"},
		"process list":          {"list", "/proc"},
	} {
		out, err := launch(t, flags(t.TempDir()), probeArgs...)
		if err == nil || !strings.Contains(out, "permission denied") {
			t.Errorf("%s: want permission denied, got %v: %s", name, err, out)
		}
	}

	requireLandlock(t, landlock.SignalsABI)
	out, err := launch(t, flags(t.TempDir()), "signal", parent)
	if err == nil || !strings.Contains(out, "operation not permitted") {
		t.Errorf("signalling the parent: want operation not permitted, got %v: %s", err, out)
	}
}
