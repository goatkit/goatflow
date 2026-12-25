// Package main provides configuration management utilities.
package main

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"gopkg.in/yaml.v3"

	"github.com/goatkit/goatflow/internal/platform/yamlmgmt"
)

func main() {
	if code := run(os.Args[1:], os.Getenv); code != 0 {
		os.Exit(code)
	}
}

// run dispatches one command and returns the process exit code, so tests
// can exercise dispatch and handlers without os.Exit terminating them.
func run(args []string, getenv func(string) string) int {
	if len(args) < 1 {
		printUsage()
		return 1
	}

	// Initialize managers
	versionMgr := yamlmgmt.NewVersionManager(resolveStorageDir(getenv))
	schemaRegistry := yamlmgmt.NewSchemaRegistry()
	linter := yamlmgmt.NewUniversalLinter()

	// Parse command
	command := args[0]

	switch command {
	case "list", "ls":
		return handleList(args[1:], versionMgr)

	case "show":
		return handleShow(args[1:], versionMgr)

	case "validate":
		return handleValidate(args[1:], schemaRegistry, linter)

	case "lint":
		return handleLint(args[1:], linter)

	case "version":
		return handleVersion(args[1:], versionMgr)

	case "rollback":
		return handleRollback(args[1:], versionMgr, os.Stdin)

	case "diff":
		return handleDiff(args[1:], versionMgr)

	case "apply":
		return handleApply(args[1:], versionMgr, schemaRegistry, linter)

	case "watch":
		return handleWatch(versionMgr, schemaRegistry)

	case "export":
		return handleExport(args[1:], versionMgr)

	case "import":
		return handleImport(args[1:], versionMgr)

	case "help", "--help", "-h":
		printUsage()
		return 0

	default:
		fmt.Printf("Unknown command: %s\n", command)
		printUsage()
		return 1
	}
}

// resolveStorageDir returns GOATFLOW_CONFIG_DIR, defaulting to ./config.
func resolveStorageDir(getenv func(string) string) string {
	if v := getenv("GOATFLOW_CONFIG_DIR"); v != "" {
		return v
	}
	return "./config"
}

func printUsage() {
	fmt.Println("🔧 GoatFlow Unified Configuration Manager")
	fmt.Println("======================================")
	fmt.Println("")
	fmt.Println("Manage all YAML configurations with version control, validation, and hot reload")
	fmt.Println("")
	fmt.Println("Usage: goatflow-config <command> [options]")
	fmt.Println("")
	fmt.Println("Commands:")
	fmt.Println("  list [kind]              List all configurations or specific kind")
	fmt.Println("  show <kind> <name>       Show a specific configuration")
	fmt.Println("  validate <file>          Validate a YAML file against schema")
	fmt.Println("  lint <file|dir>          Lint YAML files for best practices")
	fmt.Println("  version <subcommand>     Version management (list, show, create)")
	fmt.Println("  rollback <kind> <name>   Rollback to a previous version")
	fmt.Println("  diff <kind> <name>       Show differences between versions")
	fmt.Println("  apply <file>             Apply a configuration file")
	fmt.Println("  watch                    Watch for configuration changes")
	fmt.Println("  export <kind>            Export configurations to files")
	fmt.Println("  import <dir>             Import configurations from directory")
	fmt.Println("")
	fmt.Println("Kinds:")
	fmt.Println("  route      - API route definitions")
	fmt.Println("  config     - System configuration settings")
	fmt.Println("  dashboard  - Dashboard layouts and widgets")
	fmt.Println("  compose    - Docker compose configurations")
	fmt.Println("")
	fmt.Println("Examples:")
	fmt.Println("  goatflow-config list config")
	fmt.Println("  goatflow-config show route health-checks")
	fmt.Println("  goatflow-config validate ./config/new-settings.yaml")
	fmt.Println("  goatflow-config lint ./routes/")
	fmt.Println("  goatflow-config version list config SystemID")
	fmt.Println("  goatflow-config rollback config SystemID v2025.1.15-1430")
	fmt.Println("  goatflow-config apply ./config/production.yaml")
	fmt.Println("")
	fmt.Println("Environment Variables:")
	fmt.Println("  GOATFLOW_CONFIG_DIR    Base directory for configurations (default: ./config)")
}

func handleList(args []string, versionMgr *yamlmgmt.VersionManager) int {
	var kind yamlmgmt.YAMLKind

	if len(args) > 0 {
		kind = parseKind(args[0])
	}

	fmt.Printf("📋 Configuration List")
	if kind != "" {
		fmt.Printf(" (%s)", kind)
	}
	fmt.Println("\n" + strings.Repeat("=", 50))
	fmt.Println()

	kinds := []yamlmgmt.YAMLKind{
		yamlmgmt.KindRoute,
		yamlmgmt.KindConfig,
		yamlmgmt.KindDashboard,
		yamlmgmt.KindCompose,
	}

	if kind != "" {
		kinds = []yamlmgmt.YAMLKind{kind}
	}

	totalCount := 0
	for _, k := range kinds {
		documents, err := versionMgr.ListAll(k)
		if err != nil {
			continue
		}

		if len(documents) > 0 {
			fmt.Printf("📁 %s (%d):\n", k, len(documents))

			w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
			fmt.Fprintln(w, "  NAME\tVERSION\tMODIFIED\tDESCRIPTION")
			fmt.Fprintln(w, "  ----\t-------\t--------\t-----------")

			for _, doc := range documents {
				modified := "unknown"
				if !doc.Metadata.Modified.IsZero() {
					modified = doc.Metadata.Modified.Format("2006-01-02")
				}

				description := truncateWithEllipsis(doc.Metadata.Description, 40)

				fmt.Fprintf(w, "  %s\t%s\t%s\t%s\n",
					doc.Metadata.Name,
					doc.Metadata.Version,
					modified,
					description)
			}
			if err := w.Flush(); err != nil {
				fmt.Fprintf(os.Stderr, "Error writing output: %v\n", err)
				return 1
			}
			fmt.Println()

			totalCount += len(documents)
		}
	}

	fmt.Printf("Total: %d configurations\n", totalCount)
	return 0
}

func handleShow(args []string, versionMgr *yamlmgmt.VersionManager) int {
	if len(args) < 2 {
		fmt.Println("Error: kind and name required")
		fmt.Println("Usage: goatflow-config show <kind> <name>")
		return 1
	}

	kind := parseKind(args[0])
	name := args[1]

	doc, err := versionMgr.GetCurrent(kind, name)
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return 1
	}

	// Output as YAML
	data, err := yaml.Marshal(doc)
	if err != nil {
		fmt.Printf("Error marshaling document: %v\n", err)
		return 1
	}

	fmt.Println(string(data))
	return 0
}

func handleValidate(args []string, schemaRegistry *yamlmgmt.SchemaRegistry, linter *yamlmgmt.UniversalLinter) int {
	if len(args) < 1 {
		fmt.Println("Error: file path required")
		fmt.Println("Usage: goatflow-config validate <file>")
		return 1
	}

	filename := args[0]

	// Load file
	data, err := os.ReadFile(filename) // #nosec G304 G703 -- file named on the operator's own command line
	if err != nil {
		fmt.Printf("Error reading file: %v\n", err)
		return 1
	}

	doc, err := parseYAMLDocument(data)
	if err != nil {
		fmt.Printf("Error parsing YAML: %v\n", err)
		return 1
	}

	fmt.Printf("🔍 Validating: %s\n", filename)
	fmt.Println(strings.Repeat("-", 50))

	// Schema validation
	result, err := schemaRegistry.Validate(doc)
	if err != nil {
		fmt.Printf("Validation error: %v\n", err)
		return 1
	}

	if result.Valid {
		fmt.Println("✅ Schema validation: PASSED")
	} else {
		fmt.Println("❌ Schema validation: FAILED")
		for _, err := range result.Errors {
			fmt.Printf("  - %s: %s\n", err.Path, err.Message)
		}
	}

	// Linting
	issues, err := linter.Lint(doc)
	if err != nil {
		fmt.Printf("Linting error: %v\n", err)
		return 1
	}

	if len(issues) == 0 {
		fmt.Println("✅ Linting: No issues found")
	} else {
		fmt.Printf("⚠️  Linting: %d issues found\n", len(issues))
		for _, issue := range issues {
			icon := "ℹ️"
			if issue.Severity == "error" {
				icon = "❌"
			} else if issue.Severity == "warning" {
				icon = "⚠️"
			}
			fmt.Printf("  %s [%s] %s: %s\n", icon, issue.Rule, issue.Path, issue.Message)
		}
	}

	if !result.Valid || hasErrors(issues) {
		return 1
	}
	return 0
}

func handleLint(args []string, linter *yamlmgmt.UniversalLinter) int {
	if len(args) < 1 {
		fmt.Println("Error: file or directory required")
		fmt.Println("Usage: goatflow-config lint <file|dir>")
		return 1
	}

	files, err := collectLintFiles(args[0])
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return 1
	}

	fmt.Printf("🔍 Linting %d files\n", len(files))
	fmt.Println(strings.Repeat("=", 50))

	totalIssues := 0
	errorCount := 0
	warningCount := 0
	infoCount := 0

	for _, file := range files {
		// Load and parse file
		data, err := os.ReadFile(file) // #nosec G304 G703 -- file named on, or found under a directory named on, the operator's command line
		if err != nil {
			fmt.Printf("❌ %s: Failed to read file\n", file)
			continue
		}

		doc, err := parseYAMLDocument(data)
		if err != nil {
			fmt.Printf("❌ %s: Invalid YAML\n", file)
			errorCount++
			continue
		}

		// Lint
		issues, err := linter.Lint(doc)
		if err != nil {
			fmt.Printf("❌ %s: Linting error: %v\n", file, err)
			continue
		}

		if len(issues) > 0 {
			fmt.Printf("\n📄 %s (%d issues):\n", file, len(issues))
			for _, issue := range issues {
				icon := "ℹ️"
				switch issue.Severity {
				case "error":
					icon = "❌"
					errorCount++
				case "warning":
					icon = "⚠️"
					warningCount++
				default:
					infoCount++
				}
				fmt.Printf("  %s [%s] %s\n", icon, issue.Rule, issue.Message)
			}
			totalIssues += len(issues)
		} else {
			fmt.Printf("✅ %s: No issues\n", file)
		}
	}

	fmt.Println("\n" + strings.Repeat("=", 50))
	fmt.Printf("📊 Summary:\n")
	fmt.Printf("  Files scanned: %d\n", len(files))
	fmt.Printf("  Total issues:  %d\n", totalIssues)
	fmt.Printf("  Errors:        %d\n", errorCount)
	fmt.Printf("  Warnings:      %d\n", warningCount)
	fmt.Printf("  Info:          %d\n", infoCount)

	if errorCount > 0 {
		return 1
	}
	return 0
}

func handleVersion(args []string, versionMgr *yamlmgmt.VersionManager) int {
	if len(args) < 1 {
		fmt.Println("Error: subcommand required")
		fmt.Println("Usage: goatflow-config version <list|show|create> [options]")
		return 1
	}

	subcommand := args[0]

	switch subcommand {
	case "list", "ls":
		if len(args) < 3 {
			fmt.Println("Error: kind and name required")
			fmt.Println("Usage: goatflow-config version list <kind> <name>")
			return 1
		}

		kind := parseKind(args[1])
		name := args[2]

		versions, err := versionMgr.ListVersions(kind, name)
		if err != nil {
			fmt.Printf("Error: %v\n", err)
			return 1
		}

		fmt.Printf("📚 Version History: %s/%s\n", kind, name)
		fmt.Println(strings.Repeat("=", 50))

		if len(versions) == 0 {
			fmt.Println("No versions found")
		} else {
			w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
			fmt.Fprintln(w, "VERSION\tHASH\tAUTHOR\tDATE\tMESSAGE")
			fmt.Fprintln(w, "-------\t----\t------\t----\t-------")

			for _, v := range versions {
				message := truncateWithEllipsis(v.Message, 30)

				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
					v.Number,
					v.Hash[:8],
					v.Author,
					v.Timestamp.Format("2006-01-02 15:04"),
					message)
			}
			if err := w.Flush(); err != nil {
				fmt.Fprintf(os.Stderr, "Error writing output: %v\n", err)
				return 1
			}
		}

	case "show":
		if len(args) < 4 {
			fmt.Println("Error: kind, name, and version required")
			fmt.Println("Usage: goatflow-config version show <kind> <name> <version>")
			return 1
		}

		kind := parseKind(args[1])
		name := args[2]
		versionID := args[3]

		version, err := versionMgr.GetVersion(kind, name, versionID)
		if err != nil {
			fmt.Printf("Error: %v\n", err)
			return 1
		}

		// Display version details
		fmt.Printf("📋 Version Details\n")
		fmt.Println(strings.Repeat("=", 50))
		fmt.Printf("Version:    %s\n", version.Number)
		fmt.Printf("Hash:       %s\n", version.Hash)
		fmt.Printf("Author:     %s\n", version.Author)
		fmt.Printf("Timestamp:  %s\n", version.Timestamp.Format("2006-01-02 15:04:05"))
		fmt.Printf("Message:    %s\n", version.Message)

		if version.ParentHash != "" {
			fmt.Printf("Parent:     %s\n", version.ParentHash[:8])
		}

		if version.Stats != nil {
			fmt.Printf("\nStatistics:\n")
			fmt.Printf("  Total fields: %d\n", version.Stats.TotalFields)
			if len(version.Stats.CustomStats) > 0 {
				for key, value := range version.Stats.CustomStats {
					title := cases.Title(language.English)
					fmt.Printf("  %s: %d\n", title.String(key), value)
				}
			}
		}

		if len(version.Changes) > 0 {
			fmt.Printf("\nChanges:\n")
			for _, change := range version.Changes {
				fmt.Printf("  %s %s: %s\n", change.Type, change.Path, change.Description)
			}
		}

	default:
		fmt.Printf("Unknown version subcommand: %s\n", subcommand)
		return 1
	}
	return 0
}

func handleRollback(args []string, versionMgr *yamlmgmt.VersionManager, input io.Reader) int {
	if len(args) < 3 {
		fmt.Println("Error: kind, name, and version required")
		fmt.Println("Usage: goatflow-config rollback <kind> <name> <version>")
		return 1
	}

	kind := parseKind(args[0])
	name := args[1]
	versionID := args[2]

	fmt.Printf("⚠️  Rolling back %s/%s to version %s\n", kind, name, versionID)
	fmt.Printf("Are you sure? (yes/no): ")

	if !rollbackConfirmed(input) {
		fmt.Println("Rollback cancelled")
		return 0
	}

	if err := versionMgr.Rollback(kind, name, versionID); err != nil {
		fmt.Printf("❌ Rollback failed: %v\n", err)
		return 1
	}

	fmt.Println("✅ Rollback successful")
	return 0
}

func handleDiff(args []string, versionMgr *yamlmgmt.VersionManager) int {
	if len(args) < 2 {
		fmt.Println("Error: kind and name required")
		fmt.Println("Usage: goatflow-config diff <kind> <name> [from] [to]")
		return 1
	}

	kind := parseKind(args[0])
	name := args[1]

	// Get versions to compare
	versions, err := versionMgr.ListVersions(kind, name)
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return 1
	}

	if len(versions) < 2 {
		fmt.Println("Not enough versions to compare")
		return 1
	}

	fromID, toID := selectDiffVersions(versions, args[2:])

	changes, err := versionMgr.DiffVersions(kind, name, fromID, toID)
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return 1
	}

	fmt.Printf("🔀 Configuration Diff\n")
	fmt.Println(strings.Repeat("=", 50))
	fmt.Printf("From: %s\n", fromID)
	fmt.Printf("To:   %s\n\n", toID)

	if len(changes) == 0 {
		fmt.Println("No changes")
	} else {
		for _, change := range changes {
			icon := "~"
			if change.Type == yamlmgmt.ChangeTypeAdd {
				icon = "+"
			} else if change.Type == yamlmgmt.ChangeTypeDelete {
				icon = "-"
			}

			fmt.Printf("%s %s: %s\n", icon, change.Path, change.Description)
			if change.OldValue != nil || change.NewValue != nil {
				if change.OldValue != nil {
					fmt.Printf("  Old: %v\n", change.OldValue)
				}
				if change.NewValue != nil {
					fmt.Printf("  New: %v\n", change.NewValue)
				}
			}
		}
	}
	return 0
}

func handleApply(args []string, versionMgr *yamlmgmt.VersionManager, schemaRegistry *yamlmgmt.SchemaRegistry, linter *yamlmgmt.UniversalLinter) int {
	if len(args) < 1 {
		fmt.Println("Error: file path required")
		fmt.Println("Usage: goatflow-config apply <file>")
		return 1
	}

	filename := args[0]

	// Load file
	data, err := os.ReadFile(filename) // #nosec G304 G703 -- file named on the operator's own command line
	if err != nil {
		fmt.Printf("Error reading file: %v\n", err)
		return 1
	}

	doc, err := parseYAMLDocument(data)
	if err != nil {
		fmt.Printf("Error parsing YAML: %v\n", err)
		return 1
	}

	// Validate
	result, err := schemaRegistry.Validate(doc)
	if err != nil || result == nil || !result.Valid {
		fmt.Println("❌ Validation failed")
		if err != nil {
			fmt.Printf("Error: %v\n", err)
		}
		if result != nil {
			for _, e := range result.Errors {
				fmt.Printf("  - %s: %s\n", e.Path, e.Message)
			}
		}
		return 1
	}

	// Lint
	issues, err := linter.Lint(doc)
	if err != nil {
		fmt.Printf("Linting error: %v\n", err)
		return 1
	}

	if hasErrors(issues) {
		fmt.Println("❌ Linting errors found")
		for _, issue := range issues {
			if issue.Severity == "error" {
				fmt.Printf("  - [%s] %s\n", issue.Rule, issue.Message)
			}
		}
		return 1
	}

	// Create version
	kind := yamlmgmt.YAMLKind(doc.Kind)
	name := doc.Metadata.Name
	message := fmt.Sprintf("Applied from %s", filepath.Base(filename))

	version, err := versionMgr.CreateVersion(kind, name, doc, message)
	if err != nil {
		fmt.Printf("❌ Failed to apply: %v\n", err)
		return 1
	}

	fmt.Printf("✅ Configuration applied successfully\n")
	fmt.Printf("  Kind:    %s\n", kind)
	fmt.Printf("  Name:    %s\n", name)
	fmt.Printf("  Version: %s\n", version.Number)
	fmt.Printf("  Hash:    %s\n", version.Hash[:8])
	return 0
}

func handleWatch(versionMgr *yamlmgmt.VersionManager, schemaRegistry *yamlmgmt.SchemaRegistry) int {
	hotReload, err := yamlmgmt.NewHotReloadManager(versionMgr, schemaRegistry)
	if err != nil {
		fmt.Printf("Error creating hot reload manager: %v\n", err)
		return 1
	}

	// Watch directories
	watchDirs := []struct {
		dir  string
		kind yamlmgmt.YAMLKind
	}{
		{"./routes", yamlmgmt.KindRoute},
		{"./config", yamlmgmt.KindConfig},
		{"./dashboards", yamlmgmt.KindDashboard},
	}
	for _, wd := range watchDirs {
		if err := hotReload.WatchDirectory(wd.dir, wd.kind); err != nil {
			fmt.Printf("Error: %v\n", err)
			return 1
		}
	}

	fmt.Println("👁️  Watching for configuration changes...")
	fmt.Println("Press Ctrl+C to stop")
	fmt.Println()

	// Listen for events
	for event := range hotReload.Events() {
		timestamp := event.Timestamp.Format("15:04:05")

		icon := "📝"
		switch event.Type {
		case yamlmgmt.EventTypeCreated:
			icon = "✨"
		case yamlmgmt.EventTypeModified:
			icon = "📝"
		case yamlmgmt.EventTypeDeleted:
			icon = "🗑️"
		case yamlmgmt.EventTypeError:
			icon = "❌"
		case yamlmgmt.EventTypeReloaded:
			icon = "🔄"
		}

		fmt.Printf("[%s] %s %s/%s", timestamp, icon, event.Kind, event.Name)

		if event.Version != nil {
			fmt.Printf(" (v%s)", event.Version.Hash[:8])
		}

		if event.Error != "" {
			fmt.Printf(" - Error: %s", event.Error)
		}

		fmt.Println()
	}
	return 0
}

func handleExport(args []string, versionMgr *yamlmgmt.VersionManager) int {
	if len(args) < 1 {
		fmt.Println("Error: kind required")
		fmt.Println("Usage: goatflow-config export <kind> [output-dir]")
		return 1
	}

	kind := parseKind(args[0])
	outputDir := "./export"
	if len(args) > 1 {
		outputDir = args[1]
	}

	// Create output directory
	if err := os.MkdirAll(outputDir, 0750); err != nil { // #nosec G703 -- output dir named on the operator's own command line
		fmt.Printf("Error creating %s: %v\n", outputDir, err)
		return 1
	}

	// Get all documents
	documents, err := versionMgr.ListAll(kind)
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return 1
	}

	fmt.Printf("📤 Exporting %d %s configurations to %s\n", len(documents), kind, outputDir)

	for _, doc := range documents {
		filename, err := exportFilename(outputDir, doc.Metadata.Name)
		if err != nil {
			fmt.Printf("❌ Skipping %q: %v\n", doc.Metadata.Name, err)
			continue
		}

		data, err := yaml.Marshal(doc)
		if err != nil {
			fmt.Printf("❌ Failed to marshal %s: %v\n", doc.Metadata.Name, err)
			continue
		}

		if err := os.WriteFile(filename, data, 0600); err != nil { // #nosec G703 -- exportFilename keeps the file directly inside outputDir
			fmt.Printf("❌ Failed to write %s: %v\n", filename, err)
			continue
		}

		fmt.Printf("✅ Exported %s\n", doc.Metadata.Name)
	}

	fmt.Printf("\nExport complete: %d files written to %s\n", len(documents), outputDir)
	return 0
}

// exportFilename returns the export path for a document name, rejecting
// names that would place the file outside outputDir.
func exportFilename(outputDir, name string) (string, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return "", fmt.Errorf("invalid document name %q", name)
	}
	return filepath.Join(outputDir, name+".yaml"), nil
}

// walkYAMLFiles calls visit with the path, content and read error of every
// .yaml/.yml file under dir. Files are read through an os.Root, so a symlink
// or a path swapped during the walk cannot pull in a file outside dir.
func walkYAMLFiles(dir string, visit func(path string, data []byte, err error)) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	return fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			if rel == "." {
				return err
			}
			return nil //nolint:nilerr // continue walking past unreadable entries
		}
		if d.IsDir() || (!strings.HasSuffix(rel, ".yaml") && !strings.HasSuffix(rel, ".yml")) {
			return nil
		}
		local := filepath.FromSlash(rel)
		data, err := root.ReadFile(local)
		visit(filepath.Join(dir, local), data, err)
		return nil
	})
}

func handleImport(args []string, versionMgr *yamlmgmt.VersionManager) int {
	if len(args) < 1 {
		fmt.Println("Error: directory required")
		fmt.Println("Usage: goatflow-config import <dir>")
		return 1
	}

	importDir := args[0]

	fmt.Printf("📥 Importing configurations from %s\n", importDir)

	imported := 0
	failed := 0

	walkErr := walkYAMLFiles(importDir, func(path string, data []byte, err error) {
		if err != nil {
			fmt.Printf("❌ Failed to read %s: %v\n", path, err)
			failed++
			return
		}

		doc, err := parseYAMLDocument(data)
		if err != nil {
			fmt.Printf("❌ Failed to parse %s: %v\n", path, err)
			failed++
			return
		}

		// Create version
		kind := yamlmgmt.YAMLKind(doc.Kind)
		name := doc.Metadata.Name
		message := fmt.Sprintf("Imported from %s", filepath.Base(path))

		if _, err := versionMgr.CreateVersion(kind, name, doc, message); err != nil {
			fmt.Printf("❌ Failed to import %s: %v\n", name, err)
			failed++
		} else {
			fmt.Printf("✅ Imported %s/%s\n", kind, name)
			imported++
		}
	})
	if walkErr != nil {
		fmt.Printf("❌ Failed to read %s: %v\n", importDir, walkErr)
		return 1
	}

	fmt.Printf("\nImport complete: %d succeeded, %d failed\n", imported, failed)

	if failed > 0 {
		return 1
	}
	return 0
}

// Helper functions

func parseKind(s string) yamlmgmt.YAMLKind {
	switch strings.ToLower(s) {
	case "route", "routes":
		return yamlmgmt.KindRoute
	case "config", "configuration":
		return yamlmgmt.KindConfig
	case "dashboard", "dashboards":
		return yamlmgmt.KindDashboard
	case "compose", "docker-compose":
		return yamlmgmt.KindCompose
	default:
		return yamlmgmt.YAMLKind(s)
	}
}

func hasErrors(issues []yamlmgmt.LintIssue) bool {
	for _, issue := range issues {
		if issue.Severity == "error" {
			return true
		}
	}
	return false
}

// parseYAMLDocument decodes YAML bytes into a YAMLDocument.
func parseYAMLDocument(data []byte) (*yamlmgmt.YAMLDocument, error) {
	var doc yamlmgmt.YAMLDocument
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	return &doc, nil
}

// truncateWithEllipsis shortens s to at most max bytes, replacing the
// last three bytes with "..." when truncated (40 -> [:37]+"...", 30 -> [:27]+"...").
func truncateWithEllipsis(s string, max int) string {
	if len(s) > max {
		return s[:max-3] + "..."
	}
	return s
}

// collectLintFiles resolves a lint target to the files to scan: the path
// itself for a file, or every .yaml/.yml file under it for a directory.
// Unreadable entries during the walk are skipped, as before.
func collectLintFiles(path string) ([]string, error) {
	info, err := os.Stat(path) // #nosec G703 -- path named on the operator's own command line
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return []string{path}, nil
	}
	var files []string
	walkErr := filepath.Walk(path, func(p string, i os.FileInfo, err error) error { // #nosec G703 -- directory named on the operator's own command line
		if err != nil {
			return nil //nolint:nilerr // continue walking on error
		}
		if !i.IsDir() && (strings.HasSuffix(p, ".yaml") || strings.HasSuffix(p, ".yml")) {
			files = append(files, p)
		}
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	return files, nil
}

// rollbackConfirmed reads one line from input and reports whether it is
// exactly "yes" (case-sensitive). Empty or unreadable input cancels.
func rollbackConfirmed(input io.Reader) bool {
	var confirm string
	_, _ = fmt.Fscanln(input, &confirm)
	return confirm == "yes"
}

// selectDiffVersions picks the (from, to) version IDs for a diff: the
// explicit pair when given, otherwise the two newest versions (newest
// first in versions, so from=versions[1], to=versions[0]).
func selectDiffVersions(versions []*yamlmgmt.Version, explicit []string) (string, string) {
	if len(explicit) >= 2 {
		return explicit[0], explicit[1]
	}
	return versions[1].ID, versions[0].ID
}
