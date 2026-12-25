package main

import (
	"strconv"
	"strings"
	"testing"
)

func TestParseRequiresLimitsAndWriteDir(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string // empty means success
	}{
		{name: "no flags", args: nil, want: "--memory-mb must be a positive number of MiB"},
		{name: "zero memory", args: []string{"--memory-mb", "0", "--cpu-millis", "1000", "--write-dir", "/tmp"}, want: "--memory-mb must be a positive number of MiB"},
		{name: "negative memory", args: []string{"--memory-mb", "-5", "--cpu-millis", "1000", "--write-dir", "/tmp"}, want: "--memory-mb must be a positive number of MiB"},
		{name: "zero cpu", args: []string{"--memory-mb", "512", "--cpu-millis", "0", "--write-dir", "/tmp"}, want: "--cpu-millis must be a positive number of millicores"},
		{name: "negative cpu", args: []string{"--memory-mb", "512", "--cpu-millis", "-1", "--write-dir", "/tmp"}, want: "--cpu-millis must be a positive number of millicores"},
		{name: "relative write dir", args: []string{"--memory-mb", "512", "--cpu-millis", "1000", "--write-dir", "tmp", "--", "plugin"}, want: "--write-dir must be an absolute path"},
		{name: "no plugin binary", args: []string{"--memory-mb", "512", "--cpu-millis", "1000", "--write-dir", "/tmp"}, want: "no plugin binary given"},
		{name: "unknown flag", args: []string{"--memory-mb", "512", "--cpu-millis", "1000", "--write-dir", "/tmp", "--allow-everything"}, want: "flag provided but not defined"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := parse(tc.args)
			if err == nil {
				t.Fatalf("parse(%q) succeeded, want error %q", tc.args, tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("parse(%q) error = %q, want it to contain %q", tc.args, err, tc.want)
			}
		})
	}

	l, argv, err := parse([]string{"--memory-mb", "512", "--cpu-millis", "1500", "--deny-network", "--write-dir", "/app/tmp", "--", "plugin", "-arg"})
	if err != nil {
		t.Fatal(err)
	}
	if l.memoryMB != 512 || l.cpuMillis != 1500 || !l.denyNetwork || l.writeDir != "/app/tmp" {
		t.Errorf("limits = %+v", l)
	}
	if len(argv) != 2 || argv[0] != "plugin" || argv[1] != "-arg" {
		t.Errorf("argv = %v", argv)
	}
}

func TestChildEnvSetsRuntimeLimits(t *testing.T) {
	env := childEnv(nil, limits{memoryMB: 200, cpuMillis: 1500})
	if !hasEnv(env, "GOMEMLIMIT=180MiB") || !hasEnv(env, "GOMAXPROCS=2") {
		t.Errorf("childEnv = %v, want GOMEMLIMIT=180MiB GOMAXPROCS=2", env)
	}
	// Sub-core CPU still gets one P; whole cores round up.
	for millis, procs := range map[int]int{1: 1, 999: 1, 1000: 1, 1001: 2} {
		env := childEnv(nil, limits{memoryMB: 100, cpuMillis: millis})
		if !hasEnv(env, "GOMAXPROCS="+strconv.Itoa(procs)) {
			t.Errorf("cpu-millis %d: GOMAXPROCS = %v, want %d", millis, env, procs)
		}
	}
}

func TestChildEnvKeepsExistingValues(t *testing.T) {
	env := childEnv([]string{"FOO=bar", "GOMEMLIMIT=999MiB"}, limits{memoryMB: 100, cpuMillis: 1000})
	if !hasEnv(env, "FOO=bar") {
		t.Errorf("existing env dropped: %v", env)
	}
	// An env-set limit wins over the flag-derived one.
	if !hasEnv(env, "GOMEMLIMIT=999MiB") {
		t.Errorf("GOMEMLIMIT was overwritten: %v", env)
	}
	if strings.Count(strings.Join(env, "\n"), "GOMEMLIMIT=") != 1 {
		t.Errorf("GOMEMLIMIT duplicated: %v", env)
	}
	if !hasEnv(env, "GOMAXPROCS=1") {
		t.Errorf("GOMAXPROCS missing: %v", env)
	}
}

func hasEnv(env []string, kv string) bool {
	for _, e := range env {
		if e == kv {
			return true
		}
	}
	return false
}
