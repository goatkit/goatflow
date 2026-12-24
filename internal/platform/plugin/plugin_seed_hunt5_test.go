package plugin

import (
	"context"
	"strings"
	"sync"
	"testing"
)

// seedRecordingHost reports no sysconfig rows until a seed insert happens,
// then reports the seeded row's id — the state savePluginSwitch faces for a
// plugin whose switch was never seeded.
type seedRecordingHost struct {
	*mockInnerHostAPI
	mu          sync.Mutex
	seeded      bool
	seedValues  []any // last arg of each INSERT INTO sysconfig_default
	modifiedVal any   // last value written to sysconfig_modified
}

func (h *seedRecordingHost) DBQuery(_ context.Context, query string, _ ...any) ([]map[string]any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seeded && strings.Contains(query, "SELECT id FROM sysconfig_default") {
		return []map[string]any{{"id": int64(1)}}, nil
	}
	return nil, nil
}

func (h *seedRecordingHost) DBExec(_ context.Context, query string, args ...any) (int64, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case strings.Contains(query, "INSERT INTO sysconfig_default"):
		h.seeded = true
		h.seedValues = append(h.seedValues, args[len(args)-1])
	case strings.Contains(query, "UPDATE sysconfig_modified"):
		h.modifiedVal = args[0]
	case strings.Contains(query, "INSERT INTO sysconfig_modified"):
		h.modifiedVal = args[2]
	}
	return 0, nil
}

// Seeding a missing switch while disabling must seed the default (enabled),
// not the desired value: otherwise a failed sysconfig_modified write still
// leaves the default carrying the requested state.
func TestSavePluginSwitchSeedsDefaultNotDesiredValue(t *testing.T) {
	host := &seedRecordingHost{mockInnerHostAPI: &mockInnerHostAPI{}}
	m := NewManager(host)
	if err := m.savePluginSwitch(context.Background(), pluginConfigKey("hello"), false); err != nil {
		t.Fatalf("savePluginSwitch: %v", err)
	}
	if len(host.seedValues) != 1 {
		t.Fatalf("seed inserts = %v, want exactly one", host.seedValues)
	}
	if host.seedValues[0] != "1" {
		t.Errorf("seeded sysconfig_default effective_value = %v, want default \"1\" (not desired \"0\")", host.seedValues[0])
	}
	if host.modifiedVal != "0" {
		t.Errorf("sysconfig_modified value = %v, want desired \"0\"", host.modifiedVal)
	}
}
