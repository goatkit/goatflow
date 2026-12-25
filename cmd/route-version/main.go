// Package main provides route version management.
package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/goatkit/goatflow/internal/platform/routing"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run dispatches the route-version command named in args[0] and returns the
// process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		printUsage(stdout)
		return 1
	}

	command := args[0]
	routesDir := "./routes"
	if envDir := os.Getenv("ROUTES_DIR"); envDir != "" {
		routesDir = envDir
	}

	// Initialize version manager
	vm := routing.NewRouteVersionManager(routesDir)

	switch command {
	case "list", "ls":
		listVersions(vm, stdout)

	case "show":
		if len(args) < 2 {
			fmt.Fprintln(stdout, "Error: version or hash required")
			fmt.Fprintln(stdout, "Usage: route-version show <version|hash>")
			return 1
		}
		return showVersion(vm, args[1], stdout)

	case "diff":
		if len(args) < 3 {
			fmt.Fprintln(stdout, "Error: two versions required")
			fmt.Fprintln(stdout, "Usage: route-version diff <from> <to>")
			return 1
		}
		return diffVersions(vm, args[1], args[2], stdout)

	case "commit", "create":
		message := "Manual version created"
		if len(args) > 1 {
			message = strings.Join(args[1:], " ")
		}
		return createVersion(vm, routesDir, message, stdout)

	case "rollback":
		if len(args) < 2 {
			fmt.Fprintln(stdout, "Error: version or hash required")
			fmt.Fprintln(stdout, "Usage: route-version rollback <version|hash>")
			return 1
		}
		return rollbackVersion(vm, args[1], os.Stdin, stdout)

	case "stats":
		showStats(vm, stdout)

	case "validate":
		return validateRoutes(routesDir, stdout)

	case "graph":
		showVersionGraph(vm, stdout)

	default:
		fmt.Fprintf(stdout, "Unknown command: %s\n", command)
		printUsage(stdout)
		return 1
	}
	return 0
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "🔄 GoatFlow Route Version Manager")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Usage: route-version <command> [options]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Commands:")
	fmt.Fprintln(w, "  list, ls              List all versions")
	fmt.Fprintln(w, "  show <version>        Show details of a specific version")
	fmt.Fprintln(w, "  diff <from> <to>      Show differences between versions")
	fmt.Fprintln(w, "  commit [message]      Create a new version with optional message")
	fmt.Fprintln(w, "  rollback <version>    Rollback to a specific version")
	fmt.Fprintln(w, "  stats                 Show version statistics")
	fmt.Fprintln(w, "  validate              Validate current route files")
	fmt.Fprintln(w, "  graph                 Show version history graph")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Environment Variables:")
	fmt.Fprintln(w, "  ROUTES_DIR            Directory containing route files (default: ./routes)")
}

func listVersions(vm *routing.RouteVersionManager, w io.Writer) {
	versions := vm.ListVersions()

	if len(versions) == 0 {
		fmt.Fprintln(w, "No versions found")
		return
	}

	fmt.Fprintf(w, "📚 Found %d versions\n\n", len(versions))

	tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	fmt.Fprintln(tw, "VERSION\tHASH\tAUTHOR\tDATE\tROUTES\tMESSAGE")
	fmt.Fprintln(tw, "-------\t----\t------\t----\t------\t-------")

	for _, v := range versions {
		date := v.Timestamp.Format("2006-01-02 15:04")
		routes := fmt.Sprintf("%d", v.Stats.TotalRoutes)
		message := v.Message
		if len(message) > 40 {
			message = message[:37] + "..."
		}

		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			v.Version, v.Hash[:8], v.Author, date, routes, message)
	}

	if err := tw.Flush(); err != nil {
		fmt.Fprintf(os.Stderr, "failed to write version list: %v\n", err)
	}
}

func showVersion(vm *routing.RouteVersionManager, versionOrHash string, w io.Writer) int {
	v, err := vm.GetVersion(versionOrHash)
	if err != nil {
		fmt.Fprintf(w, "Error: %v\n", err)
		return 1
	}

	fmt.Fprintf(w, "📋 Version Details\n")
	fmt.Fprintf(w, "==================\n\n")
	fmt.Fprintf(w, "Version:    %s\n", v.Version)
	fmt.Fprintf(w, "Hash:       %s\n", v.Hash)
	fmt.Fprintf(w, "Author:     %s\n", v.Author)
	fmt.Fprintf(w, "Date:       %s\n", v.Timestamp.Format("2006-01-02 15:04:05"))
	fmt.Fprintf(w, "Message:    %s\n", v.Message)

	if v.ParentHash != "" {
		fmt.Fprintf(w, "Parent:     %s\n", v.ParentHash[:8])
	}

	fmt.Fprintf(w, "\n📊 Statistics\n")
	fmt.Fprintf(w, "-------------\n")
	fmt.Fprintf(w, "Total Routes:    %d\n", v.Stats.TotalRoutes)
	fmt.Fprintf(w, "Total Endpoints: %d\n", v.Stats.TotalEndpoints)
	fmt.Fprintf(w, "Enabled:         %d\n", v.Stats.EnabledRoutes)
	fmt.Fprintf(w, "Disabled:        %d\n", v.Stats.DisabledRoutes)

	fmt.Fprintf(w, "\n🔧 Methods:\n")
	for method, count := range v.Stats.MethodBreakdown {
		fmt.Fprintf(w, "  %s: %d\n", method, count)
	}

	fmt.Fprintf(w, "\n📁 Namespaces:\n")
	for ns, count := range v.Stats.NamespaceCount {
		fmt.Fprintf(w, "  %s: %d\n", ns, count)
	}

	fmt.Fprintf(w, "\n📝 Routes:\n")
	for name, route := range v.Routes {
		status := "✅"
		if !route.Metadata.Enabled {
			status = "⏸️"
		}
		fmt.Fprintf(w, "  %s %s (%s)\n", status, name, route.Metadata.Namespace)
	}
	return 0
}

func diffVersions(vm *routing.RouteVersionManager, from, to string, w io.Writer) int {
	diff, err := vm.DiffVersions(from, to)
	if err != nil {
		fmt.Fprintf(w, "Error: %v\n", err)
		return 1
	}

	fmt.Fprintf(w, "🔀 Version Diff\n")
	fmt.Fprintf(w, "===============\n\n")
	fmt.Fprintf(w, "From: %s\n", diff.FromVersion)
	fmt.Fprintf(w, "To:   %s\n\n", diff.ToVersion)

	if len(diff.Added) > 0 {
		fmt.Fprintf(w, "➕ Added (%d):\n", len(diff.Added))
		for _, name := range diff.Added {
			fmt.Fprintf(w, "   + %s\n", name)
		}
		fmt.Fprintln(w)
	}

	if len(diff.Modified) > 0 {
		fmt.Fprintf(w, "✏️  Modified (%d):\n", len(diff.Modified))
		for _, name := range diff.Modified {
			fmt.Fprintf(w, "   ~ %s\n", name)
			if changes, ok := diff.Changes[name]; ok && len(changes) > 0 {
				for _, change := range changes {
					fmt.Fprintf(w, "     - %s\n", change)
				}
			}
		}
		fmt.Fprintln(w)
	}

	if len(diff.Deleted) > 0 {
		fmt.Fprintf(w, "➖ Deleted (%d):\n", len(diff.Deleted))
		for _, name := range diff.Deleted {
			fmt.Fprintf(w, "   - %s\n", name)
		}
		fmt.Fprintln(w)
	}

	if len(diff.Added) == 0 && len(diff.Modified) == 0 && len(diff.Deleted) == 0 {
		fmt.Fprintln(w, "No changes between versions")
	}
	return 0
}

func createVersion(vm *routing.RouteVersionManager, routesDir, message string, w io.Writer) int {
	// Load current routes from filesystem
	routes, err := loadRoutesFromDir(routesDir)
	if err != nil {
		fmt.Fprintf(w, "Error loading routes: %v\n", err)
		return 1
	}

	// Create version
	v, err := vm.CreateVersion(routes, message)
	if err != nil {
		fmt.Fprintf(w, "Error creating version: %v\n", err)
		return 1
	}

	fmt.Fprintf(w, "✅ Version created successfully\n")
	fmt.Fprintf(w, "   Version: %s\n", v.Version)
	fmt.Fprintf(w, "   Hash:    %s\n", v.Hash[:8])
	fmt.Fprintf(w, "   Routes:  %d\n", v.Stats.TotalRoutes)
	fmt.Fprintf(w, "   Message: %s\n", v.Message)
	return 0
}

func rollbackVersion(vm *routing.RouteVersionManager, versionOrHash string, stdin io.Reader, w io.Writer) int {
	// Confirm rollback
	fmt.Fprintf(w, "⚠️  Are you sure you want to rollback to version %s?\n", versionOrHash)
	fmt.Fprintf(w, "This will overwrite current route files.\n")
	fmt.Fprintf(w, "Type 'yes' to confirm: ")

	var confirm string
	if _, err := fmt.Fscanln(stdin, &confirm); err != nil {
		// No readable answer (EOF, empty line) is not a confirmation.
		confirm = ""
	}

	if confirm != "yes" {
		fmt.Fprintln(w, "Rollback cancelled")
		return 0
	}

	// Perform rollback
	if err := vm.Rollback(versionOrHash); err != nil {
		fmt.Fprintf(w, "Error during rollback: %v\n", err)
		return 1
	}

	fmt.Fprintf(w, "✅ Successfully rolled back to version %s\n", versionOrHash)
	fmt.Fprintln(w, "   Route files have been updated")
	fmt.Fprintln(w, "   Restart your services to apply changes")
	return 0
}

func showStats(vm *routing.RouteVersionManager, w io.Writer) {
	versions := vm.ListVersions()

	if len(versions) == 0 {
		fmt.Fprintln(w, "No versions found")
		return
	}

	fmt.Fprintln(w, "📊 Version Statistics")
	fmt.Fprintln(w, "====================")
	fmt.Fprintf(w, "\nTotal Versions: %d\n", len(versions))

	// Find version with most routes
	maxRoutes := 0
	var maxRoutesVersion *routing.RouteVersion

	// Find version with most changes
	authors := make(map[string]int)

	for _, v := range versions {
		if v.Stats.TotalRoutes > maxRoutes {
			maxRoutes = v.Stats.TotalRoutes
			maxRoutesVersion = v
		}
		authors[v.Author]++
	}

	if maxRoutesVersion != nil {
		fmt.Fprintf(w, "\nLargest Version:\n")
		fmt.Fprintf(w, "  Version: %s\n", maxRoutesVersion.Version)
		fmt.Fprintf(w, "  Routes:  %d\n", maxRoutesVersion.Stats.TotalRoutes)
		fmt.Fprintf(w, "  Date:    %s\n", maxRoutesVersion.Timestamp.Format("2006-01-02"))
	}

	fmt.Fprintf(w, "\nAuthors:\n")
	for author, count := range authors {
		fmt.Fprintf(w, "  %s: %d versions\n", author, count)
	}

	// Show version frequency
	if len(versions) > 1 {
		oldest := versions[len(versions)-1].Timestamp
		newest := versions[0].Timestamp
		duration := newest.Sub(oldest)

		fmt.Fprintf(w, "\nVersion History:\n")
		fmt.Fprintf(w, "  First Version: %s\n", oldest.Format("2006-01-02 15:04"))
		fmt.Fprintf(w, "  Latest Version: %s\n", newest.Format("2006-01-02 15:04"))
		fmt.Fprintf(w, "  Time Span: %s\n", formatDuration(duration))

		avgTime := duration / time.Duration(len(versions)-1)
		fmt.Fprintf(w, "  Avg Time Between Versions: %s\n", formatDuration(avgTime))
	}
}

func validateRoutes(routesDir string, w io.Writer) int {
	fmt.Fprintln(w, "🔍 Validating Route Files")
	fmt.Fprintln(w, "========================")

	errorCount := 0
	warningCount := 0
	validCount := 0

	err := filepath.Walk(routesDir, func(path string, info os.FileInfo, err error) error { // #nosec G703 -- routes dir is the operator's CLI flag
		if err != nil {
			return err
		}

		if !strings.HasSuffix(path, ".yaml") && !strings.HasSuffix(path, ".yml") {
			return nil
		}

		relPath, _ := filepath.Rel(routesDir, path)

		// Read and parse file
		data, err := os.ReadFile(path) // #nosec G304 G122 -- dev CLI reading the operator-named routes tree; no privilege boundary for a symlink swap
		if err != nil {
			fmt.Fprintf(w, "❌ %s: Failed to read file\n", relPath)
			errorCount++
			return nil //nolint:nilerr // continue walking on error
		}

		docs, err := routing.ParseYAMLDocuments[routing.RouteConfig](data)
		if err != nil {
			fmt.Fprintf(w, "❌ %s: Invalid YAML: %v\n", relPath, err)
			errorCount++
			return nil
		}

		// Validate every route group in the file
		for i := range docs {
			config := &docs[i]
			if config.Metadata.Name == "" {
				continue
			}
			label := fmt.Sprintf("%s (%s)", relPath, config.Metadata.Name)

			issues := validateRouteConfig(config)
			if len(issues) == 0 {
				fmt.Fprintf(w, "✅ %s: Valid\n", label)
				validCount++
			} else {
				for _, issue := range issues {
					if strings.HasPrefix(issue, "Warning") {
						fmt.Fprintf(w, "⚠️  %s: %s\n", label, issue)
						warningCount++
					} else {
						fmt.Fprintf(w, "❌ %s: %s\n", label, issue)
						errorCount++
					}
				}
			}
		}

		return nil
	})

	if err != nil {
		fmt.Fprintf(w, "Error walking directory: %v\n", err)
		return 1
	}

	fmt.Fprintf(w, "\n📊 Summary:\n")
	fmt.Fprintf(w, "   Valid:    %d route groups\n", validCount)
	fmt.Fprintf(w, "   Warnings: %d issues\n", warningCount)
	fmt.Fprintf(w, "   Errors:   %d issues\n", errorCount)

	if errorCount > 0 {
		return 1
	}
	return 0
}

func showVersionGraph(vm *routing.RouteVersionManager, w io.Writer) {
	versions := vm.ListVersions()

	if len(versions) == 0 {
		fmt.Fprintln(w, "No versions found")
		return
	}

	fmt.Fprintln(w, "📈 Version History Graph")
	fmt.Fprintln(w, "=======================")
	fmt.Fprintln(w)

	// Create simple ASCII graph
	for i := len(versions) - 1; i >= 0; i-- {
		v := versions[i]

		// Format line
		date := v.Timestamp.Format("2006-01-02")
		msg := v.Message
		if len(msg) > 40 {
			msg = msg[:37] + "..."
		}

		marker := "●"
		if i == 0 {
			marker = "◉" // Current version
		}

		fmt.Fprintf(w, "%s─%s─[%s] %s (%d routes) - %s\n",
			marker, "─", v.Hash[:8], date, v.Stats.TotalRoutes, msg)

		if i > 0 {
			fmt.Fprintln(w, "│")
		}
	}
}

// Helper functions

func loadRoutesFromDir(dir string) (map[string]*routing.RouteConfig, error) {
	routes := make(map[string]*routing.RouteConfig)

	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error { // #nosec G703 -- dir is the operator's routes dir CLI flag
		if err != nil {
			return err
		}

		if !strings.HasSuffix(path, ".yaml") && !strings.HasSuffix(path, ".yml") {
			return nil
		}

		data, err := os.ReadFile(path) // #nosec G304 G122 -- dev CLI reading the operator-named routes tree; no privilege boundary for a symlink swap
		if err != nil {
			return err
		}

		docs, err := routing.ParseYAMLDocuments[routing.RouteConfig](data)
		if err != nil {
			return fmt.Errorf("parsing %s: %w", path, err)
		}

		// A file may hold several route groups; key by group name
		for i := range docs {
			config := &docs[i]
			if config.Metadata.Name == "" {
				continue
			}
			routes[config.Metadata.Name] = config
		}

		return nil
	})

	return routes, err
}

func validateRouteConfig(config *routing.RouteConfig) []string {
	issues := []string{}

	// Check required fields
	if config.APIVersion == "" {
		issues = append(issues, "Missing apiVersion")
	}

	if config.Kind != "Route" && config.Kind != "RouteGroup" {
		issues = append(issues, fmt.Sprintf("Invalid kind: %s", config.Kind))
	}

	if config.Metadata.Name == "" {
		issues = append(issues, "Missing metadata.name")
	}

	if len(config.Spec.Routes) == 0 {
		issues = append(issues, "Warning: No routes defined")
	}

	// Validate routes
	for i, route := range config.Spec.Routes {
		if route.Path == "" {
			issues = append(issues, fmt.Sprintf("Route %d: missing path", i))
		}

		if route.Method == nil && len(route.Handlers) == 0 {
			issues = append(issues, fmt.Sprintf("Route %d: missing method", i))
		}

		if route.Handler == "" && len(route.Handlers) == 0 {
			issues = append(issues, fmt.Sprintf("Route %d: no handler defined", i))
		}
	}

	return issues
}

func formatDuration(d time.Duration) string {
	days := int(d.Hours() / 24)
	hours := int(d.Hours()) % 24

	if days > 0 {
		return fmt.Sprintf("%d days, %d hours", days, hours)
	}
	if hours > 0 {
		return fmt.Sprintf("%d hours", hours)
	}
	return fmt.Sprintf("%d minutes", int(d.Minutes()))
}