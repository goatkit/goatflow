// Package packaging provides ZIP-based plugin packaging and extraction.
package packaging

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	pkgplugin "github.com/goatkit/goatflow/pkg/plugin"
)

const (
	// Security limits for ZIP extraction
	MaxFileSize     = 100 << 20 // 100 MB per file
	MaxTotalSize    = 500 << 20 // 500 MB total extraction
	MaxFileCount    = 1000      // Maximum number of files in archive
	maxManifestSize = 1 << 20   // 1 MB max plugin.yaml
)

var validPluginNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

func validatePluginName(name string) error {
	if name == "" {
		return fmt.Errorf("manifest missing required 'name' field")
	}
	if strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) || filepath.Base(name) != name || !validPluginNameRe.MatchString(name) {
		return fmt.Errorf("invalid plugin name %q", name)
	}
	return nil
}

func validateSubpath(baseDir, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) {
		return "", fmt.Errorf("invalid plugin relative path %q", rel)
	}
	clean := filepath.Clean(rel)
	if clean == "." || strings.HasPrefix(clean, "..") || strings.Contains(clean, "..") {
		return "", fmt.Errorf("plugin path traversal %q", rel)
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	target := filepath.Join(absBase, clean)
	relOut, err := filepath.Rel(absBase, target)
	if err != nil || relOut == "." || strings.HasPrefix(relOut, "..") || filepath.IsAbs(relOut) {
		return "", fmt.Errorf("plugin path %q escapes plugin directory", rel)
	}
	return target, nil
}

// PluginPackage represents a packaged plugin (ZIP file).
type PluginPackage struct {
	Manifest    pkgplugin.PluginManifest
	RuntimeType string            // "wasm", "grpc", or "template"
	BinaryPath  string            // Path to binary/wasm file (empty for template plugins)
	Assets      map[string]string // asset name -> path within package
}

// PackagePlugin creates a ZIP package from a plugin directory.
// The directory should contain:
//   - plugin.yaml (required)
//   - *.wasm file (required for wasm runtime)
//   - binary (required for grpc runtime)
//   - assets/ directory (optional)
//   - i18n/ directory (optional)
func PackagePlugin(pluginDir, outputPath string) error {
	// Read manifest
	manifestPath := filepath.Join(pluginDir, "plugin.yaml")
	manifestData, err := os.ReadFile(manifestPath) // #nosec G304 -- pluginDir is the gk CLI operator's own source dir argument
	if err != nil {
		return fmt.Errorf("failed to read plugin.yaml: %w", err)
	}

	var manifest pkgplugin.PluginManifest
	if err := yaml.Unmarshal(manifestData, &manifest); err != nil {
		return fmt.Errorf("invalid plugin.yaml: %w", err)
	}

	if manifest.Name == "" {
		return fmt.Errorf("plugin.yaml missing required 'name' field")
	}

	// Create output file
	outFile, err := os.Create(outputPath) // #nosec G304 -- outputPath is the gk CLI operator's chosen output file
	if err != nil {
		return fmt.Errorf("failed to create output file: %w", err)
	}
	defer outFile.Close()

	zipWriter := zip.NewWriter(outFile)
	defer zipWriter.Close()

	// Walk the plugin directory and add files
	err = filepath.Walk(pluginDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Skip directories
		if info.IsDir() {
			return nil
		}

		// Get relative path
		relPath, err := filepath.Rel(pluginDir, path)
		if err != nil {
			return err
		}

		// Skip hidden files and build artifacts
		if strings.HasPrefix(filepath.Base(relPath), ".") {
			return nil
		}
		if strings.Contains(relPath, "node_modules") || strings.Contains(relPath, "target") {
			return nil
		}

		// Add file to ZIP
		return addFileToZip(zipWriter, path, relPath)
	})

	if err != nil {
		return fmt.Errorf("failed to package plugin: %w", err)
	}

	return nil
}

// ExtractPlugin extracts a plugin package to the target directory.
// Returns the package info including manifest and detected runtime type.
func ExtractPlugin(packagePath, targetDir string) (*PluginPackage, error) {
	reader, err := zip.OpenReader(packagePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open package: %w", err)
	}
	defer reader.Close()

	pkg := &PluginPackage{
		Assets: make(map[string]string),
	}

	// Security counters to prevent zip bombs
	var totalSize int64
	var fileCount int

	// First pass: find and validate manifest (plugin.yaml)
	var manifestFile *zip.File
	for _, f := range reader.File {
		if f.Name == "plugin.yaml" || filepath.Base(f.Name) == "plugin.yaml" {
			manifestFile = f
			break
		}
	}

	if manifestFile == nil {
		return nil, fmt.Errorf("package missing plugin.yaml")
	}

	// Read manifest with size limit
	rc, err := manifestFile.Open()
	if err != nil {
		return nil, fmt.Errorf("failed to read manifest: %w", err)
	}
	manifestData, err := io.ReadAll(io.LimitReader(rc, maxManifestSize+1))
	_ = rc.Close()
	if err != nil {
		return nil, fmt.Errorf("failed to read manifest: %w", err)
	}
	if len(manifestData) > maxManifestSize {
		return nil, fmt.Errorf("plugin.yaml exceeds maximum size (%d bytes)", maxManifestSize)
	}

	if err := yaml.Unmarshal(manifestData, &pkg.Manifest); err != nil {
		return nil, fmt.Errorf("invalid plugin.yaml: %w", err)
	}

	if err := validatePluginName(pkg.Manifest.Name); err != nil {
		return nil, err
	}

	// Determine runtime type
	runtime := strings.ToLower(pkg.Manifest.Runtime)
	switch runtime {
	case "wasm":
		pkg.RuntimeType = "wasm"
	case "grpc":
		pkg.RuntimeType = "grpc"
	case "template", "":
		pkg.RuntimeType = "template"
	default:
		return nil, fmt.Errorf("unsupported runtime type: %s", pkg.Manifest.Runtime)
	}

	// Extract into a temp sibling directory and rename into place only on
	// full success, so a bad archive never poisons (or truncates) the live
	// plugin directory: on any error the staging dir is removed and the
	// previous install, if any, is untouched.
	absTarget, err := filepath.Abs(targetDir)
	if err != nil {
		return nil, fmt.Errorf("resolve target directory: %w", err)
	}
	if err := os.MkdirAll(absTarget, 0o750); err != nil {
		return nil, fmt.Errorf("failed to create target directory: %w", err)
	}
	finalDir := filepath.Join(absTarget, pkg.Manifest.Name)
	pluginDir := finalDir
	relDir, err := filepath.Rel(absTarget, pluginDir)
	if err != nil || relDir == "." || strings.HasPrefix(relDir, "..") || filepath.IsAbs(relDir) {
		return nil, fmt.Errorf("plugin directory %q escapes target directory", pkg.Manifest.Name)
	}
	stagingDir, err := os.MkdirTemp(absTarget, ".extract-"+pkg.Manifest.Name+"-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create staging directory: %w", err)
	}
	// After a successful rename stagingDir no longer exists, so this
	// only cleans up failed extractions.
	defer os.RemoveAll(stagingDir)
	// Extraction writes under stagingDir; swap it into finalDir at the end.
	pluginDir = stagingDir

	// Extract all files with security checks
	for _, f := range reader.File {
		if f.FileInfo().IsDir() {
			continue
		}

		// Security: Check file count limit
		fileCount++
		if fileCount > MaxFileCount {
			return nil, fmt.Errorf("archive contains too many files (max %d)", MaxFileCount)
		}

		// Security: Check for symlinks
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("archive contains symbolic links, which are not allowed")
		}

		// Security: Check individual file size
		if f.UncompressedSize64 > MaxFileSize {
			return nil, fmt.Errorf("file %s too large: %d bytes (max %d)", f.Name, f.UncompressedSize64, MaxFileSize)
		}

		// Security: Check total extraction size
		totalSize += int64(f.UncompressedSize64)
		if totalSize > MaxTotalSize {
			return nil, fmt.Errorf("archive too large when extracted: %d bytes (max %d)", totalSize, MaxTotalSize)
		}

		// Security: prevent path traversal
		cleanName := filepath.Clean(f.Name)
		if strings.HasPrefix(cleanName, "..") || strings.Contains(cleanName, "..") {
			return nil, fmt.Errorf("archive contains path traversal: %s", f.Name)
		}

		destPath := filepath.Join(pluginDir, cleanName)

		// Additional security: ensure destination is within plugin directory
		if !strings.HasPrefix(destPath, pluginDir+string(os.PathSeparator)) {
			return nil, fmt.Errorf("path traversal detected: %s resolves outside plugin directory", f.Name)
		}

		// Create parent directories
		if err := os.MkdirAll(filepath.Dir(destPath), 0o750); err != nil {
			return nil, fmt.Errorf("failed to create directory: %w", err)
		}

		// Extract file with size limit
		if err := extractZipFileWithLimits(f, destPath); err != nil {
			return nil, fmt.Errorf("failed to extract %s: %w", f.Name, err)
		}

		// Track WASM file
		if strings.HasSuffix(cleanName, ".wasm") {
			pkg.BinaryPath = destPath
		}

		// Track assets
		if strings.HasPrefix(cleanName, "assets/") {
			assetName := strings.TrimPrefix(cleanName, "assets/")
			pkg.Assets[assetName] = destPath
		}
	}

	// Post-extraction: handle runtime-specific setup
	switch pkg.RuntimeType {
	case "wasm":
		// If no .wasm found during extraction, try manifest's wasm field or name-based default
		if pkg.BinaryPath == "" {
			wasmFile := pkg.Manifest.WASMFile
			if wasmFile == "" {
				wasmFile = pkg.Manifest.Name + ".wasm"
			}
			candidate, err := validateSubpath(pluginDir, wasmFile)
			if err != nil {
				return nil, err
			}
			if _, err := os.Stat(candidate); err == nil {
				pkg.BinaryPath = candidate
			}
		}
	case "grpc":
		binaryName := pkg.Manifest.Binary
		if binaryName == "" {
			binaryName = pkg.Manifest.Name
		}
		binaryPath, err := validateSubpath(pluginDir, binaryName)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(binaryPath); err == nil {
			// Make binary executable
			if err := os.Chmod(binaryPath, 0o750); err != nil { // #nosec G302 -- plugin binary must be executable by the host process; no world access
				return nil, fmt.Errorf("failed to make plugin binary executable: %w", err)
			}
			pkg.BinaryPath = binaryPath
		}
	}

	// Swap the fully extracted staging dir into place. The previous
	// install (if any) is moved aside first and restored if the rename
	// fails, so finalDir is never left half-written.
	if _, err := os.Stat(finalDir); err == nil {
		backup, err := os.MkdirTemp(absTarget, ".extract-backup-*")
		if err != nil {
			return nil, fmt.Errorf("failed to create backup directory: %w", err)
		}
		if err := os.Remove(backup); err != nil {
			return nil, fmt.Errorf("failed to prepare backup directory: %w", err)
		}
		if err := os.Rename(finalDir, backup); err != nil {
			return nil, fmt.Errorf("failed to move previous plugin aside: %w", err)
		}
		if err := os.Rename(stagingDir, finalDir); err != nil {
			_ = os.Rename(backup, finalDir)
			return nil, fmt.Errorf("failed to install extracted plugin: %w", err)
		}
		_ = os.RemoveAll(backup)
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("stat plugin directory: %w", err)
	} else if err := os.Rename(stagingDir, finalDir); err != nil {
		return nil, fmt.Errorf("failed to install extracted plugin: %w", err)
	}

	// Paths were recorded under stagingDir; rebase them onto finalDir.
	rebase := func(p string) string {
		if rel, err := filepath.Rel(stagingDir, p); err == nil {
			return filepath.Join(finalDir, rel)
		}
		return p
	}
	if pkg.BinaryPath != "" {
		pkg.BinaryPath = rebase(pkg.BinaryPath)
	}
	for k, v := range pkg.Assets {
		pkg.Assets[k] = rebase(v)
	}

	return pkg, nil
}

// ValidatePackage checks if a ZIP file is a valid plugin package.
func ValidatePackage(packagePath string) (*pkgplugin.PluginManifest, error) {
	reader, err := zip.OpenReader(packagePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open package: %w", err)
	}
	defer reader.Close()

	var hasManifest bool
	var manifest pkgplugin.PluginManifest

	// Track what files are present for runtime validation
	var hasWasm bool
	fileNames := make([]string, 0)

	for _, f := range reader.File {
		name := filepath.Base(f.Name)
		fileNames = append(fileNames, f.Name)

		if name == "plugin.yaml" {
			hasManifest = true
			rc, err := f.Open()
			if err != nil {
				return nil, fmt.Errorf("failed to read manifest: %w", err)
			}
			data, err := io.ReadAll(io.LimitReader(rc, maxManifestSize+1))
			_ = rc.Close()
			if err != nil {
				return nil, fmt.Errorf("failed to read manifest: %w", err)
			}
			if len(data) > maxManifestSize {
				return nil, fmt.Errorf("plugin.yaml exceeds maximum size (%d bytes)", maxManifestSize)
			}
			if err := yaml.Unmarshal(data, &manifest); err != nil {
				return nil, fmt.Errorf("invalid plugin.yaml: %w", err)
			}
		}

		if strings.HasSuffix(name, ".wasm") {
			hasWasm = true
		}
	}

	if !hasManifest {
		return nil, fmt.Errorf("package missing plugin.yaml")
	}

	if err := validatePluginName(manifest.Name); err != nil {
		return nil, err
	}

	// Only require .wasm when runtime is wasm
	runtime := strings.ToLower(manifest.Runtime)
	if runtime == "wasm" && !hasWasm {
		return nil, fmt.Errorf("package missing .wasm file (required for wasm runtime)")
	}

	return &manifest, nil
}

func addFileToZip(w *zip.Writer, srcPath, zipPath string) error {
	file, err := os.Open(srcPath) // #nosec G304 -- srcPath comes from walking the operator's plugin source dir
	if err != nil {
		return err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return err
	}

	header, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	header.Name = zipPath
	header.Method = zip.Deflate

	writer, err := w.CreateHeader(header)
	if err != nil {
		return err
	}

	_, err = io.Copy(writer, file)
	return err
}

func extractZipFile(f *zip.File, destPath string) error {
	return extractZipFileWithLimits(f, destPath)
}

func extractZipFileWithLimits(f *zip.File, destPath string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	// Unlink any existing file at destPath before opening. Without this,
	// O_TRUNC on a recently-executed binary returns ETXTBSY ("text file
	// busy") on overlay2 even after the exec'd subprocess has exited —
	// the filesystem appears to keep the text segment pinned to the
	// original inode long after the process is gone. Removing unlinks
	// the old inode so OpenFile creates a fresh one, sidestepping the
	// quirk. Safe for first-time installs (ENOENT is ignored); safe for
	// regular files (directories are filtered out by the caller).
	if err := os.Remove(destPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove existing %s: %w", destPath, err)
	}

	// Never trust archive permission bits: drop setuid/setgid/sticky and any
	// world access, keeping owner/group read+exec (plugin binaries).
	mode := f.Mode().Perm() & 0o750
	outFile, err := os.OpenFile(destPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode) // #nosec G304 -- destPath is containment-checked against pluginDir by the caller
	if err != nil {
		return err
	}
	defer outFile.Close()

	// Use LimitReader to prevent files from expanding beyond their declared size
	limitedReader := io.LimitReader(rc, MaxFileSize)

	written, err := io.Copy(outFile, limitedReader)
	if err != nil {
		return err
	}

	// Verify that the extracted size matches the expected size
	if f.UncompressedSize64 > MaxFileSize || written != int64(f.UncompressedSize64) {
		return fmt.Errorf("extracted size mismatch for %s: expected %d, got %d",
			f.Name, f.UncompressedSize64, written)
	}

	return nil
}
