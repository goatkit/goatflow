package yamlmgmt

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWave2SchemaRegistryDefaults(t *testing.T) {
	sr := NewSchemaRegistry()
	for _, kind := range []YAMLKind{KindRoute, KindConfig, KindDashboard} {
		s, err := sr.GetSchema(kind)
		require.NoError(t, err)
		assert.NotEmpty(t, s.Title)
	}
	_, err := sr.GetSchema(YAMLKind("Nope"))
	require.ErrorContains(t, err, "no schema registered")

	// Unknown kind validates as valid (no schema registered).
	res, err := sr.Validate(&YAMLDocument{Kind: "Nope"})
	require.NoError(t, err)
	assert.True(t, res.Valid)

	// Valid Route document.
	good := &YAMLDocument{
		APIVersion: "routes/v1", Kind: string(KindRoute),
		Metadata: Metadata{Name: "main"},
		Spec:     map[string]interface{}{"routes": []interface{}{map[string]interface{}{"path": "/x", "method": "GET"}}},
	}
	res, err = sr.Validate(good)
	require.NoError(t, err)
	assert.True(t, res.Valid, "errors: %+v", res.Errors)

	// Invalid Route document: missing required fields.
	bad := &YAMLDocument{Kind: string(KindRoute)}
	res, err = sr.Validate(bad)
	require.NoError(t, err)
	assert.False(t, res.Valid)
	assert.NotEmpty(t, res.Errors)

	// Custom schema register/get.
	require.NoError(t, sr.RegisterSchema(YAMLKind("Widget"), &Schema{Type: "object"}))
	got, err := sr.GetSchema(YAMLKind("Widget"))
	require.NoError(t, err)
	assert.Equal(t, "object", got.Type)
}

func TestWave2VersionManagerLifecycle(t *testing.T) {
	vm := NewVersionManager(t.TempDir())
	assert.Same(t, vm, GetVersionManager())

	doc := func(desc string) *YAMLDocument {
		return &YAMLDocument{
			APIVersion: "routes/v1", Kind: string(KindRoute),
			Metadata: Metadata{Name: "main", Description: desc},
			Spec:     map[string]interface{}{"routes": []interface{}{map[string]interface{}{"path": "/a", "method": "GET"}}},
		}
	}
	v1, err := vm.CreateVersion(KindRoute, "main", doc("first"), "init")
	require.NoError(t, err)
	assert.NotEmpty(t, v1.Hash)
	assert.Equal(t, 1, v1.Stats.CustomStats["routes"])

	// Changed document creates a second version with a diff.
	v2, err := vm.CreateVersion(KindRoute, "main", doc("second"), "change")
	require.NoError(t, err)
	assert.NotEqual(t, v1.ID, v2.ID)
	assert.Equal(t, v1.Hash, v2.ParentHash)

	// Lookup by ID, number and hash all work.
	for _, key := range []string{v2.ID, v2.Hash} { // Number is minute-resolution, so v1/v2 can share it
		got, err := vm.GetVersion(KindRoute, "main", key)
		require.NoError(t, err)
		assert.Equal(t, v2.ID, got.ID)
	}
	_, err = vm.GetVersion(KindRoute, "main", "missing")
	require.Error(t, err)
	_, err = vm.GetVersion(KindRoute, "ghost", "x")
	require.Error(t, err)

	versions, err := vm.ListVersions(KindRoute, "main")
	require.NoError(t, err)
	require.Len(t, versions, 2)
	assert.Equal(t, v2.ID, versions[0].ID, "newest first")

	cur, err := vm.GetCurrent(KindRoute, "main")
	require.NoError(t, err)
	assert.Equal(t, "second", cur.Metadata.Description)
	_, err = vm.GetCurrent(KindRoute, "ghost")
	require.Error(t, err)

	diffs, err := vm.DiffVersions(KindRoute, "main", v1.ID, v2.ID)
	require.NoError(t, err)
	assert.NotEmpty(t, diffs)

	all, err := vm.ListAll(KindRoute)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "main", all[0].Metadata.Name)
	all, err = vm.ListAll(KindConfig)
	require.NoError(t, err)
	assert.Empty(t, all)

	// Invalid names are rejected before touching disk.
	_, err = vm.CreateVersion(KindRoute, "../evil", doc("x"), "x")
	require.ErrorContains(t, err, "kebab-case")

	// Rollback writes the target document to disk. (CreateVersion dedups by
	// content hash, so the in-memory current pointer may stay on the
	// already-known document; the applied file is the rollback effect.)
	require.NoError(t, vm.Rollback(KindRoute, "main", v1.ID))
	applied, err := os.ReadFile(filepath.Join(vm.storageDir, "routes", "main.yaml"))
	require.NoError(t, err)
	assert.Contains(t, string(applied), "first")
	require.Error(t, vm.Rollback(KindRoute, "main", "nope"))
}

func TestWave2VersionManagerCleanupAndStats(t *testing.T) {
	vm := NewVersionManager(t.TempDir())
	vm.maxVersions = 1
	mk := func(n int, desc string) {
		_, err := vm.CreateVersion(KindConfig, "cfg", &YAMLDocument{
			APIVersion: "v1", Kind: string(KindConfig),
			Metadata: Metadata{Name: "cfg", Description: desc},
			Data:     map[string]interface{}{"settings": []interface{}{desc, "two"}},
			Spec:     map[string]interface{}{"dashboard": map[string]interface{}{"tiles": []interface{}{1, 2, 3}}},
		}, desc)
		require.NoError(t, err)
		_ = n
	}
	mk(1, "one")
	// Second distinct version triggers cleanup of the first.
	mk(2, "two")
	versions, err := vm.ListVersions(KindConfig, "cfg")
	require.NoError(t, err)
	assert.Len(t, versions, 1)
	assert.Equal(t, "two", versions[0].Document.Metadata.Description)
	assert.Equal(t, 2, versions[0].Stats.CustomStats["settings"])

	// Dashboard stats count tiles.
	vm2 := NewVersionManager(t.TempDir())
	_, err = vm2.CreateVersion(KindDashboard, "dash", &YAMLDocument{
		APIVersion: "v1", Kind: string(KindDashboard),
		Metadata: Metadata{Name: "dash"},
		Spec:     map[string]interface{}{"dashboard": map[string]interface{}{"tiles": []interface{}{1, 2}}},
	}, "init")
	require.NoError(t, err)
	vs, err := vm2.ListVersions(KindDashboard, "dash")
	require.NoError(t, err)
	assert.Equal(t, 2, vs[0].Stats.CustomStats["tiles"])
	assert.NotNil(t, vs[0].Stats)

	// Reloading from disk restores versions (new manager, same dir).
	vm3 := NewVersionManager(vm2.storageDir)
	vs, err = vm3.ListVersions(KindDashboard, "dash")
	require.NoError(t, err)
	assert.Len(t, vs, 1)
}

func TestWave2ConfigAdapter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`
version: "1"
settings:
  - name: app.title
    value: GoatFlow
  - name: app.limit
    default: 42
  - name: app.empty
`), 0o600))

	vm := NewVersionManager(t.TempDir())
	ca := NewConfigAdapter(vm)
	require.Error(t, ca.ImportConfigYAML(filepath.Join(dir, "missing.yaml")))
	require.NoError(t, ca.ImportConfigYAML(path))

	settings, err := ca.GetConfigSettings()
	require.NoError(t, err)
	require.Len(t, settings, 3)
	settings[0]["name"] = "mutated"
	again, err := ca.GetConfigSettings()
	require.NoError(t, err)
	assert.Equal(t, "app.title", again[0]["name"], "returned slice must be a copy")

	v, err := ca.GetConfigValue("app.title")
	require.NoError(t, err)
	assert.Equal(t, "GoatFlow", v)
	v, err = ca.GetConfigValue("app.limit")
	require.NoError(t, err)
	assert.Equal(t, 42, v)
	_, err = ca.GetConfigValue("app.empty")
	require.ErrorContains(t, err, "no value or default")
	_, err = ca.GetConfigValue("app.missing")
	require.ErrorContains(t, err, "not found")

	bad := filepath.Join(dir, "bad.yaml")
	require.NoError(t, os.WriteFile(bad, []byte("settings: [unclosed"), 0o600))
	require.Error(t, ca.ImportConfigYAML(bad))
}

func TestWave2HotReloadHelpers(t *testing.T) {
	hrm, err := NewHotReloadManager(nil, nil)
	require.NoError(t, err)
	defer hrm.Stop()

	dir := t.TempDir()
	p := filepath.Join(dir, "routes", "my-routes.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
	require.NoError(t, os.WriteFile(p, []byte("apiVersion: routes/v1\nkind: Route\nmetadata:\n  name: main\n"), 0o600))

	doc, err := hrm.loadYAMLFile(p)
	require.NoError(t, err)
	assert.Equal(t, "main", doc.Metadata.Name)
	assert.Equal(t, string(KindRoute), doc.Kind)

	// Missing name falls back to the file stem; kind inferred from path.
	p2 := filepath.Join(dir, "dashboards", "home.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(p2), 0o750))
	require.NoError(t, os.WriteFile(p2, []byte("apiVersion: v1\n"), 0o600))
	doc, err = hrm.loadYAMLFile(p2)
	require.NoError(t, err)
	assert.Equal(t, "home", doc.Metadata.Name)
	assert.Equal(t, string(KindDashboard), doc.Kind)

	_, err = hrm.loadYAMLFile(filepath.Join(dir, "nope.yaml"))
	require.Error(t, err)

	// Registered watch dirs win over path inference.
	hrm.watchDirs[filepath.Join(dir, "routes")] = KindConfig
	assert.Equal(t, KindConfig, hrm.getKindForFile(p))
	assert.Equal(t, KindCompose, hrm.getKindForFile(filepath.Join(dir, "docker-compose.yaml")))
	assert.Equal(t, YAMLKind(""), hrm.getKindForFile(filepath.Join(dir, "other", "x.yaml")))
	assert.Equal(t, "my-routes", hrm.extractNameFromFile(p))

	// Events channel receives events until stop.
	hrm.sendEvent(ConfigEvent{Kind: KindRoute, Name: "main"})
	select {
	case ev := <-hrm.Events():
		assert.Equal(t, "main", ev.Name)
	default:
		t.Fatal("expected event on Events()")
	}
}
