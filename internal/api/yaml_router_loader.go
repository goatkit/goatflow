package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gopkg.in/yaml.v3"

	"github.com/goatkit/goatflow/internal/platform/middleware"
	"github.com/goatkit/goatflow/internal/platform/routing"
)

// routeYAML structures reflect our route group schema.
// Exported types are used by the MCP tool generator for dynamic API discovery.
type routeGroupSpec struct {
	Prefix     string      `yaml:"prefix"`
	Middleware []string    `yaml:"middleware"`
	Routes     []routeSpec `yaml:"routes"`
}

// RouteDoc represents a parsed YAML route group document.
type RouteDoc = topRouteDoc

type topRouteDoc struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Metadata   struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
		Namespace   string `yaml:"namespace"`
		Enabled     bool   `yaml:"enabled"`
	} `yaml:"metadata"`
	Spec routeGroupSpec `yaml:"spec"`
}

// RouteSpec represents a single route definition from YAML.
type RouteSpec = routeSpec

type routeSpec struct {
	Path           string   `yaml:"path"`
	Method         string   `yaml:"method"`
	HandlerName    string   `yaml:"handler"`
	Template       string   `yaml:"template"`
	Middleware     []string `yaml:"middleware"`
	Description    string   `yaml:"description"`
	RedirectTo     string   `yaml:"redirectTo"`
	Status         int      `yaml:"status"`
	Websocket      bool     `yaml:"websocket"`
	MCP            *bool    `yaml:"mcp"`             // nil = include in MCP, false = exclude
	MCPDescription string   `yaml:"mcp_description"` // override description for MCP tools
}

// CombineRoutePath joins a route group prefix with a route path.
func CombineRoutePath(prefix, route string) string {
	return combineRoutePath(prefix, route)
}

func combineRoutePath(prefix, route string) string {
	prefix = strings.TrimSpace(prefix)
	route = strings.TrimSpace(route)

	if prefix == "/" {
		prefix = ""
	}
	if prefix != "" {
		if !strings.HasPrefix(prefix, "/") {
			prefix = "/" + prefix
		}
		prefix = strings.TrimSuffix(prefix, "/")
	}

	route = strings.TrimPrefix(route, "/")

	if route == "" {
		if prefix == "" {
			return "/"
		}
		return prefix
	}

	if prefix == "" {
		return "/" + route
	}

	return prefix + "/" + route
}

// BuildRoutesManifest constructs the manifest JSON without registering routes (for tooling).
func BuildRoutesManifest() ([]byte, error) {
	docs, err := loadYAMLRouteGroups("./routes")
	if err != nil {
		return nil, err
	}
	type manifestRoute struct {
		Group      string   `json:"group"`
		Method     string   `json:"method"`
		Path       string   `json:"path"`
		Handler    string   `json:"handler,omitempty"`
		RedirectTo string   `json:"redirectTo,omitempty"`
		Status     int      `json:"status,omitempty"`
		Websocket  bool     `json:"websocket,omitempty"`
		Middleware []string `json:"middleware,omitempty"`
	}
	var manifest []manifestRoute
	for _, doc := range docs {
		prefix := doc.Spec.Prefix
		for _, rt := range doc.Spec.Routes {
			if rt.Path == "" || rt.Method == "" {
				continue
			}
			fullPath := combineRoutePath(prefix, rt.Path)
			mr := manifestRoute{
				Group:      doc.Metadata.Name,
				Method:     strings.ToUpper(rt.Method),
				Path:       fullPath,
				Middleware: append(doc.Spec.Middleware, rt.Middleware...),
			}
			if rt.RedirectTo != "" {
				mr.RedirectTo = rt.RedirectTo
				if rt.Status != 0 {
					mr.Status = rt.Status
				}
			}
			if rt.Websocket {
				mr.Websocket = true
			}
			if rt.HandlerName != "" {
				mr.Handler = rt.HandlerName
			}
			manifest = append(manifest, mr)
		}
	}
	out := struct {
		GeneratedAt time.Time   `json:"generatedAt"`
		Routes      interface{} `json:"routes"`
	}{GeneratedAt: time.Now().UTC(), Routes: manifest}
	return json.MarshalIndent(out, "", "  ")
}

// LoadYAMLRouteGroups scans the routes directory and returns parsed groups.
// Exported for use by the MCP tool generator initialization in mcp_handler.go.
func LoadYAMLRouteGroups(dir string) ([]RouteDoc, error) {
	return loadYAMLRouteGroups(dir)
}

// loadYAMLRouteGroups scans the routes directory and returns parsed groups.
func loadYAMLRouteGroups(dir string) ([]topRouteDoc, error) {
	resolved, err := resolveRoutesDir(dir)
	if err != nil {
		return nil, err
	}
	var docs []topRouteDoc
	entries := []string{}
	_ = filepath.WalkDir(resolved, func(path string, d fs.DirEntry, err error) error { //nolint:errcheck // Best effort directory walk
		if err != nil {
			return nil //nolint:nilerr // continue walking on error
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".yaml") && !strings.HasSuffix(d.Name(), ".yml") {
			return nil
		}
		entries = append(entries, path)
		return nil
	})
	sort.Strings(entries)
	for _, p := range entries {
		b, err := os.ReadFile(p) // #nosec G304 -- p is a .yaml file found by WalkDir under the resolved routes directory
		if err != nil {
			log.Printf("route loader read error %s: %v", p, err)
			continue
		}
		dec := yaml.NewDecoder(bytes.NewReader(b))
		docIndex := 0
		for {
			var doc topRouteDoc
			if err := dec.Decode(&doc); err != nil {
				if err == io.EOF {
					break
				}
				log.Printf("route yaml parse error %s doc %d: %v", p, docIndex, err)
				break
			}
			// Skip entirely empty documents
			if doc.APIVersion == "" && doc.Kind == "" && doc.Metadata.Name == "" && len(doc.Spec.Routes) == 0 {
				docIndex++
				continue
			}
			if !doc.Metadata.Enabled {
				docIndex++
				continue
			}
			if doc.Kind != "RouteGroup" {
				docIndex++
				continue
			}
			docs = append(docs, doc)
			docIndex++
		}
	}
	return docs, nil
}

// registerYAMLRoutes registers YAML routes onto a throwaway engine and writes
// generated/routes-manifest.json. Only GenerateRoutesManifest calls it; the
// engine is never served, so no auth middleware is attached (the server wires
// auth through routing.LoadYAMLRoutes*). The manifest records each route's
// middleware tokens as declared in YAML.
func registerYAMLRoutes(r *gin.Engine) error {
	docs, err := loadYAMLRouteGroups("./routes")
	if err != nil {
		return fmt.Errorf("yaml route load: %w", err)
	}
	// Ensure core legacy handlers are present (idempotent)
	ensureCoreHandlers()
	// Seed handlers that only RegisterExistingHandlers registers into a
	// registry instance (e.g. HandleCustomerInfoPanel), mirroring
	// routing.LoadYAMLRoutesFromGlobalMap, so manifest generation sees
	// the same handler set the server does.
	if reg := routing.NewHandlerRegistry(); reg != nil {
		routing.RegisterExistingHandlers(reg)
		for name, h := range reg.GetAllHandlers() {
			routing.GlobalHandlerMap[name] = h
		}
	}

	type manifestRoute struct {
		Group      string   `json:"group"`
		Method     string   `json:"method"`
		Path       string   `json:"path"`
		Handler    string   `json:"handler,omitempty"`
		RedirectTo string   `json:"redirectTo,omitempty"`
		Status     int      `json:"status,omitempty"`
		Websocket  bool     `json:"websocket,omitempty"`
		Middleware []string `json:"middleware,omitempty"`
	}
	var manifest []manifestRoute
	var unmapped []string

	for _, doc := range docs {
		prefix := doc.Spec.Prefix
		base := r.Group(prefix)

		for _, rt := range doc.Spec.Routes {
			if rt.Path == "" || rt.Method == "" {
				continue
			}
			method := strings.ToUpper(rt.Method)
			fullPath := combineRoutePath(prefix, rt.Path)

			cleanRoutePath := strings.TrimPrefix(rt.Path, "/")
			if rt.RedirectTo != "" {
				status := rt.Status
				if status == 0 {
					status = http.StatusFound
				}
				h := func(target string, code int) gin.HandlerFunc {
					return func(c *gin.Context) { c.Redirect(code, target) }
				}(rt.RedirectTo, status)
				// Skip if already registered elsewhere (legacy/manual) to avoid Gin panic
				if routeAlreadyRegistered(r, method, fullPath) {
					log.Printf("duplicate route detected, skipping registration: %s %s (redirect)", method, fullPath)
				} else {
					registerOneWithChain(base, method, cleanRoutePath, h)
				}
				manifest = append(manifest, manifestRoute{
					Group:      doc.Metadata.Name,
					Method:     method,
					Path:       fullPath,
					RedirectTo: rt.RedirectTo,
					Status:     status,
					Middleware: append(doc.Spec.Middleware, rt.Middleware...),
				})
				continue
			}
			if rt.Websocket {
				if h, ok := GetHandler(rt.HandlerName); ok {
					if routeAlreadyRegistered(r, method, fullPath) {
						log.Printf("duplicate route detected, skipping registration: %s %s (websocket)", method, fullPath)
					} else {
						registerOneWithChain(base, method, cleanRoutePath, h)
					}
					manifest = append(manifest, manifestRoute{
						Group:      doc.Metadata.Name,
						Method:     method,
						Path:       fullPath,
						Handler:    rt.HandlerName,
						Websocket:  true,
						Middleware: append(doc.Spec.Middleware, rt.Middleware...),
					})
				} else if rt.HandlerName != "" {
					unmapped = append(unmapped, fmt.Sprintf("%s (%s %s)", rt.HandlerName, method, fullPath))
				}
				continue
			}
			if h, ok := GetHandler(rt.HandlerName); ok {
				if routeAlreadyRegistered(r, method, fullPath) {
					log.Printf("duplicate route detected, skipping registration: %s %s", method, fullPath)
				} else {
					registerOneWithChain(base, method, cleanRoutePath, h)
				}
				manifest = append(manifest, manifestRoute{
					Group:      doc.Metadata.Name,
					Method:     method,
					Path:       fullPath,
					Handler:    rt.HandlerName,
					Middleware: append(doc.Spec.Middleware, rt.Middleware...),
				})
			} else if rt.HandlerName != "" {
				unmapped = append(unmapped, fmt.Sprintf("%s (%s %s)", rt.HandlerName, method, fullPath))
			}
		}
	}

	if len(unmapped) > 0 {
		// Fail generation rather than silently dropping routes whose
		// handler is unmapped: the manifest would otherwise claim
		// coverage it does not have.
		return fmt.Errorf("unmapped route handlers: %s", strings.Join(unmapped, ", "))
	}

	// Write manifest
	if len(manifest) > 0 {
		log.Printf("writing routes manifest with %d entries", len(manifest))
		if err := os.MkdirAll("generated", 0o750); err != nil {
			log.Printf("failed to create generated dir: %v", err)
		}
		mf := struct {
			GeneratedAt time.Time       `json:"generatedAt"`
			Routes      []manifestRoute `json:"routes"`
		}{GeneratedAt: time.Now().UTC(), Routes: manifest}
		if b, err := json.MarshalIndent(mf, "", "  "); err == nil {
			if err := os.WriteFile("generated/routes-manifest.json", b, 0o644); err != nil { // #nosec G306 -- non-secret dev artifact read by host-side make/scripts that may run as another UID
				log.Printf("failed writing routes manifest: %v", err)
			}
		} else {
			log.Printf("failed to marshal routes manifest: %v", err)
		}
	} else {
		log.Printf("no routes captured for manifest (len=0) - not writing file")
	}
	return nil
}

func resolveRoutesDir(initial string) (string, error) {
	candidates := []string{initial}
	if env := os.Getenv("GOATFLOW_ROUTES_DIR"); env != "" {
		candidates = append([]string{env}, candidates...)
	}
	if wd, err := os.Getwd(); err == nil {
		dir := wd
		for i := 0; i < 6; i++ {
			candidates = append(candidates, filepath.Join(dir, "routes"))
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	seen := map[string]struct{}{}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		path := filepath.Clean(c)
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		if st, err := os.Stat(path); err == nil && st.IsDir() { // #nosec G703 -- candidates come from GOATFLOW_ROUTES_DIR, the caller, or the working directory, not request input
			return path, nil
		}
	}
	return "", fmt.Errorf("routes directory not found (checked %q)", initial)
}

// routeAlreadyRegistered checks the engine for an existing method+path.
func routeAlreadyRegistered(r *gin.Engine, method, fullPath string) bool {
	// Gin stores registered routes in Engine.Routes()
	// Paths are absolute (including group prefixes). Method is uppercased.
	for _, info := range r.Routes() {
		if strings.EqualFold(info.Method, method) && info.Path == fullPath {
			return true
		}
	}
	return false
}

// GenerateRoutesManifest creates a temporary gin engine, registers YAML routes and ensures
// the manifest file exists. Used by tooling (make routes-generate) without starting full server.
func GenerateRoutesManifest() error {
	r := gin.New()
	middleware.ConfigureTrustedProxies(r)
	// minimal middleware similar to gin.Default without logger/recovery spam for tooling
	r.Use(gin.Recovery())
	if err := os.MkdirAll("generated", 0o750); err != nil {
		log.Printf("failed to pre-create generated dir: %v", err)
	} else {
		if fi, err := os.Stat("generated"); err == nil && fi.IsDir() {
			log.Printf("generated dir ready for manifest output")
		}
	}
	if err := registerYAMLRoutes(r); err != nil {
		return err
	}
	if _, err := os.Stat("generated/routes-manifest.json"); err != nil {
		return err
	}
	return nil
}

// helper with possible extra middleware chain.
func registerOneWithChain(g *gin.RouterGroup, method, path string, handlers ...gin.HandlerFunc) {
	switch method {
	case "GET":
		g.GET(path, handlers...)
	case "POST":
		g.POST(path, handlers...)
	case "PUT":
		g.PUT(path, handlers...)
	case "DELETE":
		g.DELETE(path, handlers...)
	case "PATCH":
		g.PATCH(path, handlers...)
	default:
		log.Printf("unsupported method %s for %s", method, path)
	}
}
