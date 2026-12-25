// Package main provides the GoatKit CLI tool for plugin development.
package main

import (
	"embed"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
)

//go:embed templates/*
var templateFS embed.FS

// pluginNamePattern restricts plugin names to a single safe path segment:
// the name becomes the directory plugins/<name>, so separators or ".." would
// let it escape the plugins directory.
var pluginNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func validPluginName(name string) bool {
	return pluginNamePattern.MatchString(name)
}

func main() {
	os.Exit(run(os.Args, os.Stdout, os.Stderr))
}

// run dispatches the gk command in args[1:] and returns the exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 {
		printUsage(stdout)
		return 1
	}

	switch args[1] {
	case "plugin":
		if len(args) < 3 {
			fmt.Fprintln(stdout, "Usage: gk plugin <command>")
			fmt.Fprintln(stdout, "Commands: init")
			return 1
		}
		switch args[2] {
		case "init":
			return pluginInit(args, stdout, stderr)
		default:
			fmt.Fprintf(stdout, "Unknown plugin command: %s\n", args[2])
			return 1
		}
	case "install":
		if len(args) < 3 {
			fmt.Fprintln(stdout, "Usage: gk install <plugin-name>[@version]")
			return 1
		}
		return marketplaceInstall(args[2], stdout, stderr)
	case "info":
		if len(args) < 3 {
			fmt.Fprintln(stdout, "Usage: gk info <plugin-name>")
			return 1
		}
		return marketplaceInfo(args[2], stdout, stderr)
	case "update":
		pluginName := ""
		if len(args) >= 3 {
			pluginName = args[2]
		}
		return marketplaceUpdate(pluginName, stdout, stderr)
	case "search":
		if len(args) < 3 {
			fmt.Fprintln(stdout, "Usage: gk search <query>")
			return 1
		}
		return marketplaceSearch(strings.Join(args[2:], " "), stdout, stderr)
	case "build":
		pluginDir := "."
		if len(args) >= 3 {
			pluginDir = args[2]
		}
		return marketplaceBuild(pluginDir, stdout, stderr)
	case "sign":
		if len(args) < 3 {
			fmt.Fprintln(stdout, "Usage: gk sign <file> [--key <hex-private-key>]")
			return 1
		}
		return marketplaceSign(args[2], args[3:], stdout, stderr)
	case "keys":
		if len(args) >= 3 && args[2] == "generate" {
			return marketplaceGenerateKeys(stdout, stderr)
		}
		fmt.Fprintln(stdout, "Usage: gk keys generate")
		return 1
	case "help", "-h", "--help":
		printUsage(stdout)
	case "version", "-v", "--version":
		fmt.Fprintln(stdout, "gk version 0.8.0")
	default:
		fmt.Fprintf(stdout, "Unknown command: %s\n", args[1])
		printUsage(stdout)
		return 1
	}
	return 0
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "GoatKit CLI - Plugin Development & Marketplace Tool")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Usage: gk <command> [arguments]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Development:")
	fmt.Fprintln(w, "  plugin init    Create a new plugin from template")
	fmt.Fprintln(w, "  build [dir]    Package a plugin into a distributable ZIP")
	fmt.Fprintln(w, "  sign <file>    Sign a plugin file with ed25519 (--key <hex> or GOATFLOW_SIGNING_KEY)")
	fmt.Fprintln(w, "  keys generate  Generate a new ed25519 key pair")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Marketplace:")
	fmt.Fprintln(w, "  install <name>[@version]  Install a plugin (newest compatible, or a listed version)")
	fmt.Fprintln(w, "  info <name>    Show a plugin's versions and GoatFlow compatibility")
	fmt.Fprintln(w, "  update [name]  Check for and apply compatible plugin updates")
	fmt.Fprintln(w, "  search <query> Search the marketplace for plugins")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Other:")
	fmt.Fprintln(w, "  help           Show this help message")
	fmt.Fprintln(w, "  version        Show version information")
}

func pluginInit(args []string, stdout, stderr io.Writer) int {
	var name, runtime string

	// Get plugin name
	if len(args) > 3 {
		name = args[3]
	} else {
		fmt.Fprint(stdout, "Plugin name: ")
		// Scanln reports "unexpected newline" on an empty line; the empty
		// name is rejected below, so the error carries no extra information.
		_, _ = fmt.Scanln(&name)
	}

	if name == "" {
		fmt.Fprintln(stdout, "Error: plugin name is required")
		return 1
	}

	// Sanitize name
	name = strings.ToLower(strings.ReplaceAll(name, " ", "-"))
	if !validPluginName(name) {
		fmt.Fprintf(stdout, "Error: invalid plugin name %q (use lowercase letters, digits, '-' and '_')\n", name)
		return 1
	}

	// Get runtime type
	if len(args) > 4 {
		runtime = args[4]
	} else {
		fmt.Fprint(stdout, "Runtime (wasm/grpc) [wasm]: ")
		// An empty line ("unexpected newline") selects the default below.
		_, _ = fmt.Scanln(&runtime)
		if runtime == "" {
			runtime = "wasm"
		}
	}

	switch runtime {
	case "wasm":
		return createWASMPlugin(name, stdout, stderr)
	case "grpc":
		return createGRPCPlugin(name, stdout, stderr)
	default:
		fmt.Fprintf(stdout, "Unknown runtime: %s (use 'wasm' or 'grpc')\n", runtime)
		return 1
	}
}

func createWASMPlugin(name string, stdout, stderr io.Writer) int {
	dir := filepath.Join("plugins", name)
	if err := os.MkdirAll(dir, 0750); err != nil { // #nosec G703 -- name checked by validPluginName, dir stays under plugins/
		fmt.Fprintf(stderr, "Error creating directory: %v\n", err)
		return 1
	}

	data := map[string]string{
		"Name":        name,
		"NameTitle":   toTitle(name),
		"NameSnake":   strings.ReplaceAll(name, "-", "_"),
		"Description": "A GoatKit WASM plugin",
	}

	// Create main.go
	if err := writeTemplate(filepath.Join(dir, "main.go"), "templates/wasm_main.go.tmpl", data, stderr); err != nil {
		return 1
	}

	// Create build.sh
	if err := writeTemplate(filepath.Join(dir, "build.sh"), "templates/wasm_build.sh.tmpl", data, stderr); err != nil {
		return 1
	}
	if err := os.Chmod(filepath.Join(dir, "build.sh"), 0750); err != nil { // #nosec G302 G703 -- build script must be executable; name checked by validPluginName
		fmt.Fprintf(stderr, "Error making build.sh executable: %v\n", err)
		return 1
	}

	// Create README.md
	if err := writeTemplate(filepath.Join(dir, "README.md"), "templates/wasm_readme.md.tmpl", data, stderr); err != nil {
		return 1
	}

	fmt.Fprintf(stdout, "✅ Created WASM plugin: %s/\n", dir)
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "Next steps:")
	fmt.Fprintf(stdout, "  cd %s\n", dir)
	fmt.Fprintln(stdout, "  ./build.sh")
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "The .wasm file will be built in place - ready for the plugin loader.")
	return 0
}

func createGRPCPlugin(name string, stdout, stderr io.Writer) int {
	dir := filepath.Join("plugins", name)
	if err := os.MkdirAll(dir, 0750); err != nil { // #nosec G703 -- name checked by validPluginName, dir stays under plugins/
		fmt.Fprintf(stderr, "Error creating directory: %v\n", err)
		return 1
	}

	data := map[string]string{
		"Name":        name,
		"NameTitle":   toTitle(name),
		"NameSnake":   strings.ReplaceAll(name, "-", "_"),
		"Description": "A GoatKit gRPC plugin",
	}

	// Create main.go
	if err := writeTemplate(filepath.Join(dir, "main.go"), "templates/grpc_main.go.tmpl", data, stderr); err != nil {
		return 1
	}

	// Create build.sh
	if err := writeTemplate(filepath.Join(dir, "build.sh"), "templates/grpc_build.sh.tmpl", data, stderr); err != nil {
		return 1
	}
	if err := os.Chmod(filepath.Join(dir, "build.sh"), 0750); err != nil { // #nosec G302 G703 -- build script must be executable; name checked by validPluginName
		fmt.Fprintf(stderr, "Error making build.sh executable: %v\n", err)
		return 1
	}

	// Create README.md
	if err := writeTemplate(filepath.Join(dir, "README.md"), "templates/grpc_readme.md.tmpl", data, stderr); err != nil {
		return 1
	}

	fmt.Fprintf(stdout, "✅ Created gRPC plugin: %s/\n", dir)
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "Next steps:")
	fmt.Fprintf(stdout, "  cd %s\n", dir)
	fmt.Fprintln(stdout, "  go build -o plugin")
	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "Configure GoatFlow to load the binary from this directory.")
	return 0
}

func writeTemplate(path, tmplPath string, data any, stderr io.Writer) error {
	content, err := templateFS.ReadFile(tmplPath)
	if err != nil {
		fmt.Fprintf(stderr, "Error reading template %s: %v\n", tmplPath, err)
		return err
	}

	tmpl, err := template.New(filepath.Base(tmplPath)).Parse(string(content))
	if err != nil {
		fmt.Fprintf(stderr, "Error parsing template %s: %v\n", tmplPath, err)
		return err
	}

	f, err := os.Create(path) // #nosec G304 G703 -- path is plugins/<validated name>/<fixed file name>
	if err != nil {
		fmt.Fprintf(stderr, "Error creating file %s: %v\n", path, err)
		return err
	}
	defer f.Close()

	if err := tmpl.Execute(f, data); err != nil {
		fmt.Fprintf(stderr, "Error executing template %s: %v\n", tmplPath, err)
		return err
	}
	return nil
}

func toTitle(s string) string {
	words := strings.Split(s, "-")
	for i, w := range words {
		if len(w) > 0 {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, "")
}
