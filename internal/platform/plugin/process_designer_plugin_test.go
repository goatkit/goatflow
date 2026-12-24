package plugin_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/plugin"
	"github.com/goatkit/goatflow/internal/platform/plugin/loader"
)

// loadProcessDesignerPlugin loads the built process-designer.wasm through the
// real loader/manager stack. When withDB is true it requires a test database
// (skipping otherwise, mirroring internal/process tests); when false it uses
// a DB-less ProdHostAPI, which is enough for handlers that refuse before any
// DB access (requireAdmin).
func loadProcessDesignerPlugin(t *testing.T, withDB bool) *plugin.Manager {
	t.Helper()
	_, filename, _, _ := runtime.Caller(0)
	wasmPath := filepath.Join(filepath.Dir(filename), "..", "..", "..", "plugins", "process-designer", "process-designer.wasm")

	var prod *plugin.ProdHostAPI
	if withDB {
		if err := database.InitTestDB(); err != nil {
			t.Skipf("test database not available: %v", err)
		}
		db, err := database.GetDB()
		require.NoError(t, err)
		// Enable persists the switch via savePluginSwitch, which requires
		// the sysconfig_default seed row (production seeds it at Register
		// via seedPluginSwitch). Insert the same full row; tolerate an
		// existing row from a previous run.
		_, _ = db.Exec(database.ConvertPlaceholders(`
			INSERT INTO sysconfig_default
			(name, description, navigation, is_invisible, is_readonly, is_required, is_valid,
			 has_configlevel, user_modification_possible, user_modification_active,
			 xml_content_raw, xml_content_parsed, xml_filename, effective_value,
			 is_dirty, exclusive_lock_guid, create_by, change_by, create_time, change_time)
			VALUES (?, ?, ?, 1, 0, 0, 1, 0, 1, 0, '', '', '', ?, 0, '', 1, 1, NOW(), NOW())`),
			"Plugin::process-designer::Enabled", "Plugin enabled state", "0")
		prod = plugin.NewProdHostAPI(plugin.WithDB("default", db))
	} else {
		// DB-less, but with a minimal in-memory sysconfig so Enable can
		// persist the switch (Enable returns the persistence error).
		db, err := sql.Open("sqlite3", ":memory:")
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		_, err = db.Exec(database.ConvertPlaceholders(`CREATE TABLE sysconfig_default (id INTEGER PRIMARY KEY, name TEXT, is_valid INTEGER, effective_value TEXT)`))
		require.NoError(t, err)
		_, err = db.Exec(database.ConvertPlaceholders(`CREATE TABLE sysconfig_modified (sysconfig_default_id INTEGER, name TEXT, user_id INTEGER, effective_value TEXT, is_valid INTEGER, user_modification_active INTEGER, is_dirty INTEGER, reset_to_default INTEGER, create_by INTEGER, change_by INTEGER, create_time TEXT, change_time TEXT)`))
		require.NoError(t, err)
		_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO sysconfig_default (id, name, is_valid, effective_value) VALUES (1, 'Plugin::process-designer::Enabled', 1, '0')`))
		require.NoError(t, err)
		prod = plugin.NewProdHostAPI(plugin.WithDB("default", db))
	}
	mgr := plugin.NewManager(prod)
	prod.PluginManager = mgr
	ctx := context.Background()
	l := loader.NewLoader(t.TempDir(), mgr, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, l.LoadWASMFromPath(ctx, wasmPath))
	// The enabled switch defaults off when the (DB-backed) switch lookup
	// fails, e.g. for the DB-less host above; enable in-memory explicitly.
	require.NoError(t, mgr.Enable("process-designer"))
	t.Cleanup(func() { _ = mgr.Unregister(ctx, "process-designer") })
	return mgr
}

func callProcessDesigner(t *testing.T, mgr *plugin.Manager, fn string, args map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	out, err := mgr.Call(context.Background(), "process-designer", fn, raw)
	require.NoError(t, err)
	var parsed map[string]any
	require.NoError(t, json.Unmarshal(out, &parsed), string(out))
	return parsed
}

// TestProcessDesignerRequireAdminRefusesMissingUserID is a regression test
// for requireAdmin defaulting a missing/non-positive _user_id to uid 1:
// an admin-flagged call with no user identity must be refused (403) before
// any DB access, not silently attributed to user 1.
func TestProcessDesignerRequireAdminRefusesMissingUserID(t *testing.T) {
	mgr := loadProcessDesignerPlugin(t, false)

	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"missing _user_id", map[string]any{"_is_admin": true, "_user_role": "admin"}},
		{"zero _user_id", map[string]any{"_user_id": 0, "_is_admin": true, "_user_role": "admin"}},
		{"negative _user_id", map[string]any{"_user_id": -3, "_is_admin": true, "_user_role": "admin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := callProcessDesigner(t, mgr, "api_list_processes", tc.args)
			assert.EqualValues(t, 403, got["status"], "expected refusal without a user identity, got %v", got)
		})
	}

	// A real admin identity must pass the gate (it then fails later on the
	// absent DB, i.e. not with 403), and a non-admin identity must still
	// be refused even with a valid uid.
	admin := callProcessDesigner(t, mgr, "api_list_processes", map[string]any{
		"_user_id": 7, "_is_admin": true, "_user_role": "admin",
	})
	assert.NotEqualValues(t, 403, admin["status"], "valid admin must not be refused at the gate: %v", admin)

	nonAdmin := callProcessDesigner(t, mgr, "api_list_processes", map[string]any{
		"_user_id": 7, "_is_admin": false, "_user_role": "agent",
	})
	assert.EqualValues(t, 403, nonAdmin["status"])
}

// TestProcessDesignerHostNowWireContract pins the host side of the
// time_now contract: DispatchHostCall returns {"now": "<RFC3339Nano>"}.
// The plugin's hostNow parses exactly that field; a shape change here
// would silently drop it back to the guest clock.
func TestProcessDesignerHostNowWireContract(t *testing.T) {
	host := plugin.NewProdHostAPI()
	raw, err := plugin.DispatchHostCall(context.Background(), host, "time_now", json.RawMessage(`{}`))
	require.NoError(t, err)
	var out struct {
		Now string `json:"now"`
	}
	require.NoError(t, json.Unmarshal(raw, &out))
	require.NotEmpty(t, out.Now)
	parsed, err := time.Parse(time.RFC3339Nano, out.Now)
	require.NoError(t, err, "host time_now 'now' field must be RFC3339Nano: %q", out.Now)
	assert.WithinDuration(t, time.Now(), parsed, 10*time.Second)
}

// TestProcessDesignerHostNowDrivesGeneratedIDs verifies end to end that the
// plugin uses the host-provided time: saving an activity without an
// entity_id generates one from hostNow() (hex UnixMilli + sequence) and
// stamps create_time from the same source. Both must be near the host
// clock, not some stale/fake guest clock.
func TestProcessDesignerHostNowDrivesGeneratedIDs(t *testing.T) {
	mgr := loadProcessDesignerPlugin(t, true)
	db, err := database.GetDB()
	require.NoError(t, err)

	before := time.Now()
	res := callProcessDesigner(t, mgr, "api_save_activity", map[string]any{
		"_user_id":   1,
		"_is_admin":  true,
		"_user_role": "admin",
		"name":       "HostNow Probe Activity",
	})
	after := time.Now()
	require.Equal(t, true, res["success"], res)

	entityID, _ := res["entity_id"].(string)
	require.True(t, strings.HasPrefix(entityID, "Activity-"), "unexpected generated entity_id %q", entityID)
	rest := strings.TrimPrefix(entityID, "Activity-")
	// rest is <hex UnixMilli><decimal idSeq>; find the split whose hex
	// value is a plausible UnixMilli near the host clock.
	var parsedMillis int64 = -1
	for seqLen := 1; seqLen <= 4 && seqLen < len(rest); seqLen++ {
		ms, err := strconv.ParseInt(rest[:len(rest)-seqLen], 16, 64)
		if err != nil {
			continue
		}
		if ms >= before.Add(-30*time.Second).UnixMilli() && ms <= after.Add(30*time.Second).UnixMilli() {
			parsedMillis = ms
			break
		}
	}
	assert.NotEqualValues(t, -1, parsedMillis, "generated entity_id %q carries no host-clock timestamp", entityID)

	rows, err := db.Query(database.ConvertPlaceholders(`SELECT create_time FROM pm_activity WHERE entity_id = ?`), entityID)
	require.NoError(t, err)
	defer rows.Close()
	require.True(t, rows.Next(), "saved activity %q not found", entityID)
	var createTime string
	require.NoError(t, rows.Scan(&createTime))
	// hostNow writes RFC3339 (e.g. "2026-12-24T19:07:37Z"); tolerate the
	// legacy space-separated layout too.
	stamp, err := time.Parse(time.RFC3339, createTime)
	if err != nil {
		stamp, err = time.Parse("2006-01-02 15:04:05", createTime)
	}
	require.NoError(t, err, "create_time %q", createTime)
	assert.WithinDuration(t, time.Now(), stamp, 120*time.Second)
}
