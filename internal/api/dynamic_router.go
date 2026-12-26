package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"sync"

	"github.com/flosch/pongo2/v6"
	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/middleware"
	"github.com/goatkit/goatflow/internal/platform/pluginui"
	"github.com/goatkit/goatflow/internal/platform/routing"
)

// Backwards compatibility stubs for htmx_routes.go and routes_watcher.go
func useDynamicSubEngine() bool          { return false }
func mountDynamicEngine(_ *gin.Engine)   {}
func rebuildDynamicEngine(_ interface{}) { RebuildDynamicEngine() }

var (
	dynEngine   *gin.Engine
	dynMu       sync.RWMutex
	dynRouteDir string
)

// tryRenderPluginTemplate renders a plugin response's "template" (e.g.
// "pages/calendar/index.pongo2") through the shared template renderer.
// Returns false — falling through to html/JSON handling — when the template
// is missing, not under pages/, contains "..", or no renderer is available.
func tryRenderPluginTemplate(c *gin.Context, response map[string]any) bool {
	tmpl, ok := response["template"].(string)
	if !ok ||
		!strings.HasPrefix(tmpl, "pages/") ||
		!strings.HasSuffix(tmpl, ".pongo2") ||
		strings.Contains(tmpl, "..") ||
		strings.ContainsAny(tmpl, "\\\x00") ||
		path.Clean(tmpl) != tmpl {
		return false
	}
	renderer := getPongo2Renderer()
	if renderer == nil {
		return false
	}
	ts := renderer.TemplateSet()
	if ts == nil {
		return false
	}
	if _, err := ts.FromFile(tmpl); err != nil {
		return false
	}
	title, _ := response["title"].(string)
	activePage := "plugin"
	if ap, ok := response["active_page"].(string); ok {
		activePage = ap
	}
	renderer.HTML(c, http.StatusOK, tmpl, pongo2.Context{
		"PluginTitle": title,
		"ActivePage":  activePage,
		"User":        getUserMapForTemplate(c),
	})
	return true
}

// MountDynamicEngine installs a unified dynamic engine that serves both YAML routes
// and plugin routes. The engine is atomically swappable — rebuilt when YAML files
// change or plugins are loaded/reloaded. Static API routes registered directly on
// the main engine take priority (Gin matches those first, NoRoute catches the rest).
func MountDynamicEngine(r *gin.Engine, routesDir string) {
	dynRouteDir = routesDir
	RebuildDynamicEngine()

	r.NoRoute(func(c *gin.Context) {
		dynMu.RLock()
		eng := dynEngine
		dynMu.RUnlock()

		if eng != nil {
			eng.HandleContext(c)
			if c.Writer.Written() {
				return
			}
		}
		if pluginManager != nil && pluginManager.EnsureAllLoaded(c.Request.Context()) > 0 {
			dynMu.RLock()
			eng = dynEngine
			dynMu.RUnlock()
			if eng != nil {
				eng.HandleContext(c)
				if c.Writer.Written() {
					return
				}
			}
		}
		sendErrorResponse(c, http.StatusNotFound, "Page not found")
	})
}

// RebuildDynamicEngine rebuilds the unified dynamic engine with current YAML + plugin routes.
// Safe to call from any goroutine.
func RebuildDynamicEngine() {
	eng := gin.New()
	middleware.ConfigureTrustedProxies(eng)
	eng.Use(gin.Recovery())
	// HandleContext (NoRoute -> this engine) resets the gin.Context keys the
	// main engine's middleware set, so language detection runs again here;
	// without it YAML and plugin routes never see the user's language.
	eng.Use(middleware.NewI18nMiddleware().Handle())

	// 1. YAML routes
	if dynRouteDir != "" {
		resolver := NewRoutingHandlerResolver()
		routing.SetGlobalRegistry(resolver.Registry())
		if err := routing.LoadYAMLRoutes(eng, dynRouteDir, resolver); err != nil {
			// Do not swap in a partially built engine: keep serving the
			// previous one rather than unguarded or missing routes.
			log.Printf("⚠️  Dynamic engine: failed to load YAML routes, keeping previous engine: %v", err)
			return
		}
		log.Println("✅ YAML routes loaded")
	}

	// 2. Plugin UI routes
	if pluginManager != nil {
		if db, err := database.GetDB(); err == nil && db != nil {
			repo := pluginui.NewRepositoryWithDB(db)
			if err := pluginui.RegisterUIRoutes(eng, repo, pluginManager, getPongo2Renderer(), pluginUIAuth(), slog.Default()); err != nil {
				log.Printf("⚠️  Dynamic engine: failed to load plugin UI routes: %v", err)
			}
		}
	}

	// 3. Plugin routes
	if pluginManager != nil {
		routes := pluginManager.Routes()
		for _, route := range routes {
			pluginName := route.PluginName
			handlerName := route.RouteSpec.Handler

			mwChain, err := pluginRouteMiddleware(pluginName, route.RouteSpec.Middleware, true)
			if err != nil {
				log.Printf("ERROR dynamic_router: not registering plugin route %s %s (%s.%s): %v",
					route.RouteSpec.Method, route.RouteSpec.Path, pluginName, handlerName, err)
				continue
			}

			_handler := func(c *gin.Context) {
				args := buildPluginArgs(c, pluginName)
				if c.IsAborted() {
					return
				}
				result, err := pluginManager.Call(c.Request.Context(), pluginName, handlerName, args)
				if err != nil {
					writePluginCallError(c, err, http.StatusInternalServerError)
					return
				}
				var response map[string]any
				if err := json.Unmarshal(result, &response); err == nil {
					if errMsg, ok := response["error"].(string); ok && errMsg != "" {
						code := http.StatusInternalServerError
						if s, ok := response["status"].(float64); ok {
							if c := int(s); c >= 400 && c <= 599 {
								code = c
							}
						}
						payload := gin.H{"error": errMsg}
						if fe, ok := response["field_errors"]; ok && fe != nil {
							payload["field_errors"] = fe
						}
						c.JSON(code, payload)
						return
					}
					if redirect, ok := response["redirect"].(string); ok && redirect != "" {
						code := http.StatusSeeOther
						if s, ok := response["status"].(float64); ok {
							code = int(s)
						}
						c.Redirect(code, redirect)
						return
					}
					if isBinary, ok := response["_binary"].(bool); ok && isBinary {
						if contentType, ok := response["content_type"].(string); ok {
							if dataB64, ok := response["data"].(string); ok {
								if decoded, err := base64.StdEncoding.DecodeString(dataB64); err == nil {
									// Optional plugin-controlled disposition (e.g. "attachment;
									// filename=…"); absent means the browser's default (inline).
									if disp, ok := response["content_disposition"].(string); ok && disp != "" {
										c.Header("Content-Disposition", disp)
									}
									c.Header("X-Content-Type-Options", "nosniff")
									c.Data(http.StatusOK, contentType, decoded)
									return
								}
							}
						}
					}
					if tryRenderPluginTemplate(c, response) {
						return
					}
					if html, ok := response["html"].(string); ok {
						if raw, ok := response["raw"].(bool); ok && raw {
							c.Header("Content-Type", "text/html; charset=utf-8")
							c.String(http.StatusOK, html)
							return
						}
						renderer := getPongo2Renderer()
						if renderer != nil {
							title, _ := response["title"].(string)
							activePage := "plugin"
							if ap, ok := response["active_page"].(string); ok {
								activePage = ap
							}
							renderer.HTML(c, http.StatusOK, "pages/plugin_wrapper.pongo2", pongo2.Context{
								"PluginHTML":  html,
								"PluginTitle": title,
								"ActivePage":  activePage,
								"User":        getUserMapForTemplate(c),
							})
							return
						}
						c.Header("Content-Type", "text/html; charset=utf-8")
						c.String(http.StatusOK, html)
						return
					}
				}

				c.Data(http.StatusOK, "application/json", result)
			}

			handlers := append(mwChain, _handler)

			path := route.RouteSpec.Path
			func() {
				defer func() {
					if r := recover(); r != nil {
						log.Printf("⚠️  Route collision for %s %s — skipping (plugin may be duplicated): %v", route.RouteSpec.Method, path, r)
						return
					}
				}()
				switch route.RouteSpec.Method {
				case "GET":
					eng.GET(path, handlers...)
				case "POST":
					eng.POST(path, handlers...)
				case "PUT":
					eng.PUT(path, handlers...)
				case "DELETE":
					eng.DELETE(path, handlers...)
				case "PATCH":
					eng.PATCH(path, handlers...)
				default:
					eng.GET(path, handlers...)
				}
			}()

			log.Printf("🔌 Registered plugin route: %s %s -> %s.%s",
				route.RouteSpec.Method, path, pluginName, handlerName)
		}

		if len(routes) > 0 {
			log.Printf("🔌 %d plugin route(s) registered", len(routes))
		}
	}

	dynMu.Lock()
	dynEngine = eng
	dynMu.Unlock()

	log.Println("🔄 Dynamic engine rebuilt")
}

// pluginUIAuth is the API layer's auth and call envelope for plugin UI routes.
func pluginUIAuth() pluginui.UIAuth {
	return pluginui.UIAuth{Authenticate: SessionOrJWTAuth(), RequireGroup: RequireGroup, Envelope: setPluginEnvelope}
}

// pluginRouteMiddleware turns a plugin RouteSpec middleware list into the gin
// handlers that guard the route. Recognised entries:
//
//	auth                        authenticated caller (session, JWT or API token)
//	admin                       auth + admin
//	agent                       auth + agent principal (customers refused)
//	customer                    auth + customer principal (agents refused)
//	group:<name>                auth + agent member of the group (admins bypass)
//	plugin:<plugin>:<agentGroup> auth + per-org plugin access / agent group
//	webhook                     rate limit + request signature, no session
//
// Any other entry is an error, so a typo or an unsupported name never leaves
// a route without the gate its author asked for. With authenticate=false
// (MCP tool calls, whose caller is already authenticated) the session/JWT
// step is omitted and webhook routes are refused: they authenticate by
// request signature, which a tool call does not carry.
func pluginRouteMiddleware(pluginName string, specs []string, authenticate bool) ([]gin.HandlerFunc, error) {
	// An empty middleware list defaults to `auth`: only an explicit
	// single `public` entry makes a route unauthenticated.
	if len(specs) == 0 {
		specs = []string{"auth"}
	}
	if len(specs) == 1 && specs[0] == "public" {
		return nil, nil
	}
	var pre, authz []gin.HandlerFunc
	needsAuth := false
	for _, mw := range specs {
		switch {
		case mw == "auth":
			needsAuth = true
		case mw == "admin":
			needsAuth = true
			authz = append(authz, RequireAdmin())
		case mw == "agent":
			needsAuth = true
			authz = append(authz, middleware.RequireAgent())
		case mw == "customer":
			needsAuth = true
			authz = append(authz, middleware.RequireCustomer())
		case strings.HasPrefix(mw, "group:"):
			groupName := strings.TrimPrefix(mw, "group:")
			if groupName == "" {
				return nil, fmt.Errorf("malformed middleware %q: expected group:<name>", mw)
			}
			needsAuth = true
			authz = append(authz, RequireGroup(groupName))
		case strings.HasPrefix(mw, "plugin:"):
			// "plugin:<pluginName>:<agentGroup>": the agent group tells the
			// middleware which group a support agent must belong to
			// (customers go through gk_org_plugin_access instead).
			parts := strings.SplitN(strings.TrimPrefix(mw, "plugin:"), ":", 2)
			if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
				return nil, fmt.Errorf("malformed middleware %q: expected plugin:<pluginName>:<agentGroup>", mw)
			}
			needsAuth = true
			authz = append(authz, RequirePluginAccess(parts[0], parts[1]))
		case mw == "webhook":
			if !authenticate {
				return nil, fmt.Errorf("webhook routes are authenticated by request signature and cannot be called this way")
			}
			pre = append(pre, WebhookRateLimit(pluginName), WebhookAuth(pluginName))
		default:
			if mw == "public" {
				return nil, fmt.Errorf("public must be the only middleware entry")
			}
			return nil, fmt.Errorf("unknown middleware %q", mw)
		}
	}
	chain := pre
	if needsAuth && authenticate {
		chain = append(chain, SessionOrJWTAuth())
	}
	return append(chain, authz...), nil
}
