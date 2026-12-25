package main

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goatkit/goatflow/internal/platform/plugin/signing"
)

func TestRunDispatch(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want int
		// stdout fragments that must appear
		contains []string
	}{
		{"no args", []string{"gk"}, 1, []string{"Usage: gk"}},
		{"help", []string{"gk", "help"}, 0, []string{"GoatKit CLI"}},
		{"-h", []string{"gk", "-h"}, 0, []string{"GoatKit CLI"}},
		{"version", []string{"gk", "version"}, 0, []string{"gk version 0.8.0"}},
		{"--version", []string{"gk", "--version"}, 0, []string{"gk version 0.8.0"}},
		{"unknown", []string{"gk", "bogus"}, 1, []string{"Unknown command: bogus"}},
		{"plugin no sub", []string{"gk", "plugin"}, 1, []string{"Usage: gk plugin"}},
		{"plugin unknown sub", []string{"gk", "plugin", "bogus"}, 1, []string{"Unknown plugin command: bogus"}},
		{"keys no generate", []string{"gk", "keys"}, 1, []string{"Usage: gk keys generate"}},
		{"install no name", []string{"gk", "install"}, 1, []string{"Usage: gk install"}},
		{"info no name", []string{"gk", "info"}, 1, []string{"Usage: gk info"}},
		{"search no query", []string{"gk", "search"}, 1, []string{"Usage: gk search"}},
		{"sign no file", []string{"gk", "sign"}, 1, []string{"Usage: gk sign"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tc.args, &stdout, &stderr)
			if code != tc.want {
				t.Errorf("exit = %d, want %d (stderr: %s)", code, tc.want, stderr.String())
			}
			for _, frag := range tc.contains {
				if !strings.Contains(stdout.String(), frag) {
					t.Errorf("stdout missing %q:\n%s", frag, stdout.String())
				}
			}
		})
	}
}

func TestParsePluginRef(t *testing.T) {
	cases := []struct {
		ref      string
		wantName string
		wantVer  string
	}{
		{"demo", "demo", ""},
		{"demo@1.2.3", "demo", "1.2.3"},
		{"demo@v1.2.3", "demo", "1.2.3"},
		{"demo@", "demo", ""},
	}
	for _, tc := range cases {
		name, ver := parsePluginRef(tc.ref)
		if name != tc.wantName || ver != tc.wantVer {
			t.Errorf("parsePluginRef(%q) = (%q, %q), want (%q, %q)", tc.ref, name, ver, tc.wantName, tc.wantVer)
		}
	}
}

func TestToTitle(t *testing.T) {
	if got := toTitle("my-cool-plugin"); got != "MyCoolPlugin" {
		t.Errorf("toTitle = %q", got)
	}
	if got := toTitle("solo"); got != "Solo" {
		t.Errorf("toTitle = %q", got)
	}
}

func TestPluginInitWASM(t *testing.T) {
	t.Chdir(t.TempDir())
	var stdout, stderr bytes.Buffer
	code := run([]string{"gk", "plugin", "init", "my-plugin", "wasm"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr.String())
	}
	dir := filepath.Join("plugins", "my-plugin")
	for _, f := range []string{"main.go", "build.sh", "README.md"} {
		data, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if !strings.Contains(string(data), "my-plugin") {
			t.Errorf("%s does not mention the plugin name", f)
		}
	}
	info, err := os.Stat(filepath.Join(dir, "build.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0100 == 0 {
		t.Errorf("build.sh not executable: %v", info.Mode())
	}
	if !strings.Contains(stdout.String(), "Created WASM plugin") {
		t.Errorf("stdout = %s", stdout.String())
	}
}

func TestPluginInitGRPC(t *testing.T) {
	t.Chdir(t.TempDir())
	var stdout, stderr bytes.Buffer
	code := run([]string{"gk", "plugin", "init", "grpc-thing", "grpc"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr.String())
	}
	mainGo, err := os.ReadFile(filepath.Join("plugins", "grpc-thing", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mainGo), "gRPC plugin") {
		t.Errorf("grpc template not used:\n%s", mainGo)
	}
}

func TestPluginInitErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"invalid name", []string{"gk", "plugin", "init", "../escape", "wasm"}, "invalid plugin name"},
		{"unknown runtime", []string{"gk", "plugin", "init", "ok-name", "ruby"}, "Unknown runtime: ruby"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(tc.args, &stdout, &stderr); code != 1 {
				t.Errorf("exit = %d, want 1", code)
			}
			if !strings.Contains(stdout.String(), tc.want) {
				t.Errorf("stdout missing %q:\n%s", tc.want, stdout.String())
			}
		})
	}
	// Nothing was created for the rejected names.
	if _, err := os.Stat("plugins"); !os.IsNotExist(err) {
		t.Errorf("plugins dir created for invalid input: %v", err)
	}
}

func TestMarketplaceBuild(t *testing.T) {
	t.Chdir(t.TempDir())
	pluginDir := filepath.Join("src", "demo")
	if err := os.MkdirAll(pluginDir, 0750); err != nil {
		t.Fatal(err)
	}
	manifest := "name: demo\nversion: 1.2.3\nruntime: wasm\ndescription: demo plugin\n"
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "main.go"), []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if code := run([]string{"gk", "build", pluginDir}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Built dist/demo-1.2.3.zip") {
		t.Errorf("stdout = %s", stdout.String())
	}

	zr, err := zip.OpenReader(filepath.Join("dist", "demo-1.2.3.zip"))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer zr.Close()
	found := false
	for _, f := range zr.File {
		if f.Name == "plugin.yaml" || strings.HasSuffix(f.Name, "plugin.yaml") {
			found = true
		}
	}
	if !found {
		t.Error("zip does not contain plugin.yaml")
	}
}

func TestMarketplaceBuildErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll("empty", 0750); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"gk", "build", "empty"}, &stdout, &stderr); code != 1 {
		t.Errorf("missing manifest exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Error reading plugin.yaml") {
		t.Errorf("stderr = %s", stderr.String())
	}

	if err := os.WriteFile(filepath.Join("empty", "plugin.yaml"), []byte("name: [unclosed"), 0644); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := run([]string{"gk", "build", "empty"}, &stdout, &stderr); code != 1 {
		t.Errorf("bad manifest exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Error parsing plugin.yaml") {
		t.Errorf("stderr = %s", stderr.String())
	}
}

func TestMarketplaceSign(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GOATFLOW_SIGNING_KEY", "")

	pub, priv, err := signing.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join("payload.bin")
	if err := os.WriteFile(payload, []byte("plugin bytes"), 0644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if code := run([]string{"gk", "sign", payload, "--key", hex.EncodeToString(priv)}, &stdout, &stderr); code != 0 {
		t.Fatalf("sign exit = %d (stderr: %s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Signed "+payload) {
		t.Errorf("stdout = %s", stdout.String())
	}
	if err := signing.VerifyBinary(payload, payload+".sig", []ed25519.PublicKey{pub}); err != nil {
		t.Errorf("signature does not verify: %v", err)
	}

	// --key-file works the same way.
	keyFile := filepath.Join("key.hex")
	if err := os.WriteFile(keyFile, []byte(hex.EncodeToString(priv)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	os.Remove(payload + ".sig")
	stdout.Reset()
	if code := run([]string{"gk", "sign", payload, "--key-file", keyFile}, &stdout, &stderr); code != 0 {
		t.Fatalf("sign --key-file exit = %d (stderr: %s)", code, stderr.String())
	}
	if err := signing.VerifyBinary(payload, payload+".sig", []ed25519.PublicKey{pub}); err != nil {
		t.Errorf("key-file signature does not verify: %v", err)
	}

	// Missing key is rejected.
	os.Remove(payload + ".sig")
	stderr.Reset()
	if code := run([]string{"gk", "sign", payload}, &stdout, &stderr); code != 1 {
		t.Errorf("no-key exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "no signing key provided") {
		t.Errorf("stderr = %s", stderr.String())
	}

	// Bad hex is rejected.
	stderr.Reset()
	if code := run([]string{"gk", "sign", payload, "--key", "zzzz"}, &stdout, &stderr); code != 1 {
		t.Errorf("bad-hex exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Error decoding key") {
		t.Errorf("stderr = %s", stderr.String())
	}
}

func TestMarketplaceGenerateKeys(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"gk", "keys", "generate"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr.String())
	}
	out := stdout.String()
	privLine, found := strings.CutPrefix(out, "Private key: ")
	if !found {
		t.Fatalf("output missing private key line:\n%s", out)
	}
	privHex, _, _ := strings.Cut(privLine, "\n")
	privBytes, err := hex.DecodeString(strings.TrimSpace(privHex))
	if err != nil || len(privBytes) != ed25519.PrivateKeySize {
		t.Errorf("private key hex invalid: %q (%v)", privHex, err)
	}
	_, pubLine, found := strings.Cut(out, "Public key:  ")
	if !found {
		t.Fatalf("output missing public key line:\n%s", out)
	}
	pubHex, _, _ := strings.Cut(pubLine, "\n")
	pubBytes, err := hex.DecodeString(strings.TrimSpace(pubHex))
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		t.Errorf("public key hex invalid: %q (%v)", pubHex, err)
	}
	if !strings.Contains(out, "GOATFLOW_TRUSTED_KEYS") {
		t.Errorf("output missing trusted-keys hint:\n%s", out)
	}
}

// fakeMarketplace serves an index with the given plugins JSON.
func fakeMarketplace(t *testing.T, pluginsJSON string) *httptest.Server {
	t.Helper()
	index := map[string]any{
		"version":    1,
		"updated_at": "2026-01-01T00:00:00Z",
		"plugins":    json.RawMessage(pluginsJSON),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(index)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GOATFLOW_MARKETPLACE_URL", srv.URL)
	t.Setenv("GOATFLOW_PLUGINS_DIR", t.TempDir())
	return srv
}

const demoPluginJSON = `[
  {
    "name": "demo-plugin",
    "description": "A demo plugin",
    "author": "acme",
    "licence": "MIT",
    "repo": "acme/demo",
    "category": "utility",
    "tags": ["demo"],
    "latest_version": "1.0.0",
    "runtime": "wasm"
  }
]`

func TestMarketplaceInfo(t *testing.T) {
	fakeMarketplace(t, demoPluginJSON)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"gk", "info", "demo-plugin"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"demo-plugin", "acme", "MIT", "wasm", "not installed", "v1.0.0", "compatible"} {
		if !strings.Contains(out, want) {
			t.Errorf("info output missing %q:\n%s", want, out)
		}
	}

	// Unknown plugin fails.
	stderr.Reset()
	if code := run([]string{"gk", "info", "nope"}, &stdout, &stderr); code != 1 {
		t.Errorf("unknown info exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "not found") {
		t.Errorf("stderr = %s", stderr.String())
	}
}

func TestMarketplaceSearch(t *testing.T) {
	fakeMarketplace(t, demoPluginJSON)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"gk", "search", "demo"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "demo-plugin") || !strings.Contains(out, "1.0.0") {
		t.Errorf("search output unexpected:\n%s", out)
	}

	stdout.Reset()
	run([]string{"gk", "search", "zzz-nothing"}, &stdout, &stderr)
	if !strings.Contains(stdout.String(), "No plugins found") {
		t.Errorf("empty search output:\n%s", stdout.String())
	}
}

func TestMarketplaceInstallUnknown(t *testing.T) {
	fakeMarketplace(t, demoPluginJSON)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"gk", "install", "ghost"}, &stdout, &stderr); code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "not found") {
		t.Errorf("stderr = %s", stderr.String())
	}
}

func TestMarketplaceUpdateNoInstalls(t *testing.T) {
	fakeMarketplace(t, demoPluginJSON)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"gk", "update"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d (stderr: %s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "All plugins are up to date") {
		t.Errorf("stdout = %s", stdout.String())
	}

	// Named update of a plugin with no install also reports up to date.
	stdout.Reset()
	if code := run([]string{"gk", "update", "demo-plugin"}, &stdout, &stderr); code != 0 {
		t.Fatalf("named update exit = %d", code)
	}
	if !strings.Contains(stdout.String(), "All plugins are up to date") {
		t.Errorf("stdout = %s", stdout.String())
	}
}

func TestValidPluginName(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"my-plugin", true},
		{"plugin_2", true},
		{"9lives", true},
		{"", false},
		{"..", false},
		{"../escape", false},
		{"a/b", false},
		{`a\b`, false},
		{"-leading", false},
		{".hidden", false},
		{"Upper", false},
	}
	for _, tc := range tests {
		if got := validPluginName(tc.name); got != tc.want {
			t.Errorf("validPluginName(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}
