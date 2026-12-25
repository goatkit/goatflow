package main

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/goatkit/goatflow/internal/platform/marketplace"
	"github.com/goatkit/goatflow/internal/platform/plugin/packaging"
	"github.com/goatkit/goatflow/internal/platform/plugin/signing"
	"github.com/goatkit/goatflow/internal/platform/version"
	"github.com/goatkit/goatflow/pkg/plugin"
)

func getPluginsDir() string {
	dir := os.Getenv("GOATFLOW_PLUGINS_DIR")
	if dir == "" {
		dir = "plugins"
	}
	return dir
}

// parsePluginRef splits "name@1.2.3" into name and version ("" when absent).
func parsePluginRef(ref string) (name, ver string) {
	name, ver, _ = strings.Cut(ref, "@")
	return name, strings.TrimPrefix(ver, "v")
}

func marketplaceInstall(ref string, stdout, stderr io.Writer) int {
	name, want := parsePluginRef(ref)
	client := marketplace.NewClient(getPluginsDir())

	fmt.Fprintln(stdout, "Fetching marketplace index...")
	entry, err := client.FindPlugin(name)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	var target marketplace.VersionEntry
	if want != "" {
		target, err = entry.ResolveVersion(want)
	} else {
		target, err = entry.ResolveInstall()
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "Found: %s v%s by %s (%s)\n", entry.Name, target.Version, entry.Author, entry.Licence)
	fmt.Fprintf(stdout, "  Runtime: %s\n", entry.Runtime)
	if entry.Verified {
		fmt.Fprintln(stdout, "  Verified: ✓ (signed)")
	}
	if target.MinHostVersion != "" {
		fmt.Fprintf(stdout, "  Requires GoatFlow >= %s\n", target.MinHostVersion)
	}
	if want == "" && marketplace.CompareVersions(target.Version, entry.LatestVersion) != 0 {
		fmt.Fprintf(stdout, "  (v%s is the newest this GoatFlow %s can run; latest is v%s)\n", target.Version, version.Short(), entry.LatestVersion)
	}

	installed, _ := client.ListInstalled()

	// Check if already installed. An explicit name@version replaces any
	// installed version; a bare name leaves an existing install to 'gk update'.
	for _, inst := range installed {
		if inst.Name != name {
			continue
		}
		if marketplace.CompareVersions(inst.Version, target.Version) == 0 {
			fmt.Fprintf(stdout, "\n  Already installed at v%s.\n", inst.Version)
			return 0
		}
		if want == "" {
			fmt.Fprintf(stdout, "\n  Already installed at v%s (marketplace offers v%s)\n", inst.Version, target.Version)
			fmt.Fprintln(stdout, "  Use 'gk update' to upgrade, or 'gk install name@version' for a specific version.")
			return 0
		}
	}

	deps, err := client.PlanDependencies(entry)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if len(deps) > 0 {
		fmt.Fprintln(stdout, "\n  Also installing the plugins it needs:")
		for _, d := range deps {
			fmt.Fprintf(stdout, "    %s v%s (needed by %s)\n", d.Entry.Name, d.Version.Version, d.RequiredBy)
		}
	}

	// Install: dependencies first, then the plugin; each is downloaded,
	// verified and extracted.
	done, err := client.InstallDependencies(deps)
	for _, d := range done {
		fmt.Fprintf(stdout, "Installed %s v%s to %s/%s/\n", d.Entry.Name, d.Version.Version, getPluginsDir(), d.Entry.Name)
	}
	if err != nil {
		fmt.Fprintf(stderr, "Install failed: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "\nInstalling %s v%s...\n", entry.Name, target.Version)
	if _, err := client.Install(entry, target.Version); err != nil {
		fmt.Fprintf(stderr, "Install failed: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Installed %s v%s to %s/%s/\n", entry.Name, target.Version, getPluginsDir(), entry.Name)
	fmt.Fprintln(stdout, "Restart GoatFlow to activate.")
	return 0
}

func marketplaceUpdate(name string, stdout, stderr io.Writer) int {
	client := marketplace.NewClient(getPluginsDir())

	fmt.Fprintln(stdout, "Checking for updates...")
	updates, err := client.CheckUpdates()
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	if name != "" {
		// Filter to specific plugin.
		var filtered []marketplace.UpdateAvailable
		for _, u := range updates {
			if u.Name == name {
				filtered = append(filtered, u)
			}
		}
		updates = filtered
	}

	if len(updates) == 0 {
		fmt.Fprintln(stdout, "All plugins are up to date.")
		if name != "" {
			explainNoUpdate(client, name, stdout)
		}
		return 0
	}

	for _, u := range updates {
		fmt.Fprintf(stdout, "  Updating %s: %s → %s...\n", u.Name, u.CurrentVersion, u.LatestVersion)
		entry, err := client.FindPlugin(u.Name)
		if err != nil {
			fmt.Fprintf(stderr, "    Error: %v\n", err)
			continue
		}
		deps, err := client.PlanDependencies(entry)
		if err != nil {
			fmt.Fprintf(stderr, "    Update failed: %v\n", err)
			continue
		}
		done, err := client.InstallDependencies(deps)
		for _, d := range done {
			fmt.Fprintf(stdout, "    Installed %s v%s (needed by %s)\n", d.Entry.Name, d.Version.Version, d.RequiredBy)
		}
		if err != nil {
			fmt.Fprintf(stderr, "    Update failed: %v\n", err)
			continue
		}
		if _, err := client.Update(entry, u.LatestVersion); err != nil {
			fmt.Fprintf(stderr, "    Update failed: %v\n", err)
			continue
		}
		fmt.Fprintf(stdout, "    Updated to v%s\n", u.LatestVersion)
	}
	fmt.Fprintln(stdout, "\nRestart GoatFlow to activate updates.")
	return 0
}

// explainNoUpdate prints why an installed plugin has no update, e.g. when
// newer releases need a newer GoatFlow.
func explainNoUpdate(client *marketplace.Client, name string, stdout io.Writer) {
	entry, err := client.FindPlugin(name)
	if err != nil {
		return
	}
	installed, _ := client.ListInstalled()
	for _, inst := range installed {
		if inst.Name != name {
			continue
		}
		if _, err := entry.ResolveUpdate(inst.Version); err != nil && !errors.Is(err, marketplace.ErrNoUpdate) {
			fmt.Fprintf(stdout, "  Newer release not installable: %v\n", err)
		}
	}
}

func marketplaceInfo(name string, stdout, stderr io.Writer) int {
	client := marketplace.NewClient(getPluginsDir())
	entry, err := client.FindPlugin(name)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "%s — %s\n", entry.Name, entry.Description)
	fmt.Fprintf(stdout, "  Author:  %s (%s)\n", entry.Author, entry.Licence)
	fmt.Fprintf(stdout, "  Repo:    %s\n", entry.Repo)
	fmt.Fprintf(stdout, "  Runtime: %s\n", entry.Runtime)
	installedVer := "not installed"
	installed, _ := client.ListInstalled()
	for _, inst := range installed {
		if inst.Name == entry.Name {
			installedVer = "v" + inst.Version
		}
	}
	fmt.Fprintf(stdout, "  Installed: %s\n", installedVer)

	fmt.Fprintf(stdout, "\n  Versions (this GoatFlow is %s):\n", version.Short())
	for _, v := range entry.AllVersions() {
		req := "any GoatFlow"
		if v.MinHostVersion != "" {
			req = "GoatFlow >= " + v.MinHostVersion
		}
		mark := "✓ compatible"
		if !v.Compatible() {
			mark = "✗ needs newer GoatFlow"
		}
		fmt.Fprintf(stdout, "    v%-12s %-22s %s\n", v.Version, req, mark)
	}
	if target, err := entry.ResolveInstall(); err == nil {
		fmt.Fprintf(stdout, "\n  'gk install %s' installs v%s\n", entry.Name, target.Version)
	} else {
		fmt.Fprintf(stdout, "\n  Not installable: %v\n", err)
	}
	return 0
}

func marketplaceSearch(query string, stdout, stderr io.Writer) int {
	client := marketplace.NewClient(getPluginsDir())

	results, err := client.Search(query)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	if len(results) == 0 {
		fmt.Fprintf(stdout, "No plugins found for %q\n", query)
		return 0
	}

	fmt.Fprintf(stdout, "Results for %q:\n\n", query)
	fmt.Fprintf(stdout, "  %-15s %-35s %-10s %-12s %s\n", "NAME", "DESCRIPTION", "VERSION", "AUTHOR", "LICENCE")
	for _, p := range results {
		desc := p.Description
		if len(desc) > 33 {
			desc = desc[:30] + "..."
		}
		fmt.Fprintf(stdout, "  %-15s %-35s %-10s %-12s %s\n", p.Name, desc, p.LatestVersion, p.Author, p.Licence)
	}
	return 0
}

func marketplaceBuild(pluginDir string, stdout, stderr io.Writer) int {
	manifestPath := filepath.Join(pluginDir, "plugin.yaml")
	manifestData, err := os.ReadFile(manifestPath) // #nosec G304 G703 -- plugin dir given on the developer's own command line
	if err != nil {
		fmt.Fprintf(stderr, "Error reading plugin.yaml: %v\n", err)
		return 1
	}

	var manifest plugin.PluginManifest
	if err := yaml.Unmarshal(manifestData, &manifest); err != nil {
		fmt.Fprintf(stderr, "Error parsing plugin.yaml: %v\n", err)
		return 1
	}

	if err := os.MkdirAll("dist", 0750); err != nil {
		fmt.Fprintf(stderr, "Error creating dist/: %v\n", err)
		return 1
	}

	outputPath := filepath.Join("dist", manifest.Name+"-"+manifest.Version+".zip")
	if err := packaging.PackagePlugin(pluginDir, outputPath); err != nil {
		fmt.Fprintf(stderr, "Error building plugin: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "Built %s\n", outputPath)
	return 0
}

func marketplaceSign(filePath string, args []string, stdout, stderr io.Writer) int {
	keyHex := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "--key" && i+1 < len(args) {
			keyHex = args[i+1]
			i++
		} else if args[i] == "--key-file" && i+1 < len(args) {
			data, err := os.ReadFile(args[i+1]) // #nosec G304 G703 -- --key-file path given on the developer's own command line
			if err != nil {
				fmt.Fprintf(stderr, "Error reading key file: %v\n", err)
				return 1
			}
			keyHex = strings.TrimSpace(string(data))
			i++
		}
	}

	if keyHex == "" {
		keyHex = os.Getenv("GOATFLOW_SIGNING_KEY")
	}
	if keyHex == "" {
		fmt.Fprintln(stderr, "Error: no signing key provided. Use --key <hex>, --key-file <path>, or set GOATFLOW_SIGNING_KEY.")
		return 1
	}

	keyBytes, err := hex.DecodeString(keyHex)
	if err != nil {
		fmt.Fprintf(stderr, "Error decoding key: %v\n", err)
		return 1
	}

	privateKey := ed25519.PrivateKey(keyBytes)
	sigPath := filePath + ".sig"
	if err := signing.SignBinary(filePath, sigPath, privateKey); err != nil {
		fmt.Fprintf(stderr, "Error signing: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "Signed %s → %s\n", filePath, sigPath)
	return 0
}

func marketplaceGenerateKeys(stdout, stderr io.Writer) int {
	pub, priv, err := signing.GenerateKeyPair()
	if err != nil {
		fmt.Fprintf(stderr, "Error generating key pair: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "Private key: %s\n", hex.EncodeToString(priv))
	fmt.Fprintf(stdout, "Public key:  %s\n", hex.EncodeToString(pub))
	fmt.Fprintln(stdout, "\nStore the private key securely. Share the public key with users for verification.")
	fmt.Fprintln(stdout, "Configure the public key in GoatFlow via GOATFLOW_TRUSTED_KEYS=<hex>")
	return 0
}
