//go:build linux

package main

import (
	"strings"
	"testing"
)

// run() must reject bad arguments and an unknown plugin binary before it
// applies any limit to this process.
func TestRunRejectsBadInputBeforeApplyingLimits(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no flags", nil, "--memory-mb"},
		{"missing cpu", []string{"--memory-mb", "512", "--write-dir", "/tmp"}, "--cpu-millis"},
		{"unknown binary", []string{"--memory-mb", "512", "--cpu-millis", "1000", "--write-dir", "/tmp", "--", "goatflow-plugin-exec-no-such-binary"}, "plugin binary:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := run(tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("run(%q) = %v, want error containing %q", tc.args, err, tc.want)
			}
		})
	}
}
