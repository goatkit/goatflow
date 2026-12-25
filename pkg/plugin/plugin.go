// Package plugin defines the unified interface for GoatKit plugins.
//
// Plugins can be implemented as either:
//   - WASM modules (portable, sandboxed, via wazero)
//   - gRPC services (native, for I/O-heavy workloads, via go-plugin)
//
// The host doesn't care which runtime backs a plugin - both implement
// this interface and are managed uniformly by the plugin manager.
package plugin

import (
	"context"
	"encoding/json"
)

// Plugin is the unified interface for WASM and gRPC plugins.
// Both runtime implementations must satisfy this interface.
type Plugin interface {
	// GKRegister returns plugin metadata. Called once at load time.
	// This is how plugins self-describe their capabilities per the GoatKit spec.
	GKRegister() GKRegistration

	// Init is called after loading, before the plugin serves requests.
	// The HostAPI provides access to host services (db, cache, http, etc).
	Init(ctx context.Context, host HostAPI) error

	// Call invokes a plugin function by name with JSON-encoded arguments.
	// Returns JSON-encoded response or error.
	// This is the primary communication channel between host and plugin.
	Call(ctx context.Context, fn string, args json.RawMessage) (json.RawMessage, error)

	// Shutdown is called before unloading the plugin.
	// Plugins should clean up resources and finish pending work.
	Shutdown(ctx context.Context) error
}

// GKRegistration describes what a plugin provides to the host.
// This is returned by GKRegister() - the self-describing plugin protocol.
type GKRegistration struct {
	// Identity
	Name        string `json:"name"`           // unique identifier, e.g. "stats"
	Version     string `json:"version"`        // semver, e.g. "1.0.0"
	Description string `json:"description"`    // human-readable description
	Author      string `json:"author"`         // author or organization
	License     string `json:"license"`        // SPDX identifier, e.g. "Apache-2.0"
	Homepage    string `json:"homepage"`       // URL to plugin docs/repo
	Icon        string `json:"icon,omitempty"` // SVG icon content, FontAwesome class (e.g. "fa-book"), or bundled icon path

	// Capabilities - what the plugin exposes to the host
	Routes     []RouteSpec     `json:"routes,omitempty"`      // HTTP routes to register
	MenuItems  []MenuItemSpec  `json:"menu_items,omitempty"`  // navigation menu entries
	Widgets    []WidgetSpec    `json:"widgets,omitempty"`     // dashboard widgets
	Jobs       []JobSpec       `json:"jobs,omitempty"`        // scheduled/cron tasks
	Templates  []TemplateSpec  `json:"templates,omitempty"`   // template overrides/additions
	I18n       *I18nSpec       `json:"i18n,omitempty"`        // translations provided by plugin
	ErrorCodes []ErrorCodeSpec `json:"error_codes,omitempty"` // API error codes provided by plugin

	// EventAuthorizer names the plugin function the host calls before a
	// browser subscribes to GET /api/v1/plugins/{name}/events/{channel}.
	// The function receives {"channel": "<channel>"} plus the caller envelope
	// (_user_id, _user_role, _is_admin, ...) and returns {"allow": true} to
	// permit the subscription; anything else is refused with 403. Unset: any
	// authenticated agent may subscribe to every channel of the plugin.
	EventAuthorizer string `json:"event_authorizer,omitempty"`

	// Navigation control
	HideMenuItems []string `json:"hide_menu_items,omitempty"` // IDs of default menu items to hide (dashboard, tickets, queues, phone_ticket, email_ticket, admin)
	LandingPage   string   `json:"landing_page,omitempty"`    // URL path to redirect to after login (e.g. "/myplugin")

	// AppMode presents GoatFlow as this plugin's own application to the
	// agents in AppMode.Groups; see AppModeSpec. Unlike HideMenuItems and
	// LandingPage above, which apply to every agent, app mode is resolved
	// per user and never applies to platform administrators.
	AppMode *AppModeSpec `json:"app_mode,omitempty"`

	// Access control — groups the plugin needs, auto-created on load
	Groups []GroupSpec `json:"groups,omitempty"` // groups for RBAC (use "group:<name>" in route middleware)

	// Custom fields the plugin needs on GoatKit entities.
	// Field names are auto-prefixed with the plugin name to prevent collisions.
	CustomFields []CustomFieldSpec `json:"custom_fields,omitempty"`

	// UIs the plugin provides. Each UI is an independent application
	// with its own routes, branding, navigation, and auth.
	UIs []UISpec `json:"uis,omitempty"`

	// Cascade handlers for entity deletion.
	// Called when platform entities are soft/hard deleted.
	Cascades []CascadeSpec `json:"cascades,omitempty"`

	// MCP (Model Context Protocol) tools.
	// Plugins can optionally declare MCP tools with full input schemas.
	// When declared, these override auto-generated tools from routes.
	// Tool names are auto-prefixed with the plugin name.
	MCPTools []MCPToolSpec `json:"mcp_tools,omitempty"`

	// Setup tasks the plugin contributes to the host's Setup Assistant.
	// Each task becomes a mini-wizard entry in the admin setup catalog; running
	// one dispatches to the plugin handler named in SetupTaskSpec.Handler.
	SetupTasks []SetupTaskSpec `json:"setup_tasks,omitempty"`

	// Org context
	// SkipOrgInjection disables automatic _org_id injection into plugin call
	// params. Set to true for plugins that handle multi-org queries themselves.
	SkipOrgInjection bool `json:"skip_org_injection,omitempty"`

	// Requirements
	MinHostVersion string           `json:"min_host_version,omitempty"` // minimum GoatFlow version
	Permissions    []string         `json:"permissions,omitempty"`      // required host permissions (legacy, use ResourceRequest)
	Resources      *ResourceRequest `json:"resources,omitempty"`        // requested resource limits
}

// GroupSpec defines a group that a plugin requires for access control.
// Groups are auto-created in the GoatFlow groups table when the plugin loads.
// Routes can reference them via middleware: ["auth", "group:myplugin-users"].
type GroupSpec struct {
	Name        string `json:"name"`        // group name, e.g. "myplugin-users"
	Description string `json:"description"` // human-readable description for admin UI
}

// AppModeSpec turns GoatFlow into the plugin's application for the agents
// who belong to any of Groups: after login they land on LandingPage, the
// listed default menu items are hidden, other plugins' agent menu entries
// can be hidden too, and the standard shell carries the plugin's name, logo
// and favicon. Navigation is hidden, not blocked — the helpdesk pages stay
// reachable by URL (ticket and attachment links from the app keep working).
//
// Platform administrators are never in app mode: they keep the full
// helpdesk and the Administration menu, whatever groups they hold. Empty
// Groups means every non-admin agent. The "admin" menu item is ignored in
// HideMenuItems. An administrator can switch app mode off for a plugin
// (Plugin::<name>::AppMode) without disabling the plugin; when several
// enabled plugins declare app mode for the same agent, the first by plugin
// name wins.
type AppModeSpec struct {
	Groups          []string        `json:"groups,omitempty"`            // agent groups the app applies to; empty = every non-admin agent
	LandingPage     string          `json:"landing_page,omitempty"`      // post-login target, e.g. "/ui/myplugin_app/"
	HideMenuItems   []string        `json:"hide_menu_items,omitempty"`   // dashboard, tickets, queues, phone_ticket, email_ticket
	HidePluginMenus bool            `json:"hide_plugin_menus,omitempty"` // hide other plugins' agent menu entries
	Branding        *UIBrandingSpec `json:"branding,omitempty"`          // app name, logo and favicon for the shell
}

// RouteSpec defines an HTTP route the plugin wants to handle.
//
// Middleware options:
//   - "auth"                         — session, JWT or API token authentication required
//   - "admin"                        — auth + admin role required
//   - "agent"                        — auth + agent caller (customers refused)
//   - "customer"                     — auth + customer caller (agents refused)
//   - "group:<name>"                 — auth + agent group membership required
//   - "plugin:<plugin>:<agentGroup>" — auth + per-org plugin access (customers) or agent group
//   - "webhook"                      — no auth, HMAC signature verification, request logging
//   - (empty)                        — no middleware: the route is public
//
// Any other entry keeps the route from being registered.
type RouteSpec struct {
	Method      string   `json:"method"`                // GET, POST, PUT, DELETE, etc.
	Path        string   `json:"path"`                  // URL path, e.g. "/admin/stats"
	Handler     string   `json:"handler"`               // plugin function to call
	Middleware  []string `json:"middleware,omitempty"`  // middleware chain
	Description string   `json:"description,omitempty"` // for documentation
}

// MCPToolSpec defines an MCP tool that a plugin provides.
// When declared, these provide richer schemas than auto-generated route tools.
// The tool name is auto-prefixed with the plugin name to prevent collisions.
type MCPToolSpec struct {
	Name        string         `json:"name"`                   // tool name (auto-prefixed with plugin name)
	Description string         `json:"description"`            // LLM-friendly description
	Handler     string         `json:"handler"`                // plugin function to call
	InputSchema map[string]any `json:"input_schema,omitempty"` // JSON Schema for parameters
}

// SetupTaskSpec declares a task the plugin contributes to the host's Setup
// Assistant task catalog. Tasks are mini-wizards for common admin operations
// (onboard a customer, create a queue + assign groups, configure an SLA, …).
// When the admin runs a plugin task, the host invokes the named Handler via
// Manager.Call(pluginName, handler, args); the handler returns a JSON object
// whose shape the Setup Assistant renders (e.g. {"html": "..."} or
// {"form": [...], "submit_handler": "..."}).
type SetupTaskSpec struct {
	ID          string `json:"id"`                    // unique within the plugin; the catalog key is "<plugin>:<id>"
	Title       string `json:"title"`                 // human-readable task name
	Description string `json:"description,omitempty"` // one-line explanation shown in the catalog
	Icon        string `json:"icon,omitempty"`        // SVG content, FontAwesome class, or bundled icon path
	Handler     string `json:"handler"`               // plugin function invoked by Manager.Call
	Category    string `json:"category"`              // grouping in the catalog, e.g. "customers", "tickets", "sla"
}

// MenuItemSpec defines a navigation menu entry.
type MenuItemSpec struct {
	ID       string         `json:"id"`                 // unique identifier
	Label    string         `json:"label"`              // display text or i18n key (e.g. "<namespace>.menu.x" from the plugin's I18nSpec)
	Icon     string         `json:"icon,omitempty"`     // icon name or SVG
	Path     string         `json:"path"`               // URL path when clicked
	Location string         `json:"location"`           // where to insert: "agent" (top nav), "admin" (admin dashboard card), "customer" (portal nav), "profile" (agent Profile page, Connected accounts)
	Parent   string         `json:"parent,omitempty"`   // parent menu ID for submenus
	Order    int            `json:"order,omitempty"`    // sort order within location (ascending; ties by plugin name, then ID)
	Children []MenuItemSpec `json:"children,omitempty"` // nested menu items
}

// WidgetSpec defines a dashboard widget.
type WidgetSpec struct {
	ID          string `json:"id"`                    // unique identifier
	Title       string `json:"title"`                 // display title (can be i18n key)
	Description string `json:"description,omitempty"` // widget description
	Handler     string `json:"handler"`               // plugin function that returns widget HTML
	Location    string `json:"location"`              // dashboard location: "agent_home", "admin_home"
	Size        string `json:"size,omitempty"`        // "small", "medium", "large", "full"
	Order       int    `json:"order,omitempty"`       // sort order within location
	Refreshable bool   `json:"refreshable,omitempty"` // can be refreshed via AJAX
	RefreshSec  int    `json:"refresh_sec,omitempty"` // auto-refresh interval
}

// JobSpec defines a scheduled/cron task.
type JobSpec struct {
	ID          string `json:"id"`                    // unique identifier
	Handler     string `json:"handler"`               // plugin function to call
	Schedule    string `json:"schedule"`              // cron expression, e.g. "0 * * * *"
	Description string `json:"description,omitempty"` // human-readable description
	Enabled     bool   `json:"enabled"`               // whether job runs by default
	Timeout     string `json:"timeout,omitempty"`     // max execution time, e.g. "5m"
}

// TemplateSpec defines a template the plugin provides.
type TemplateSpec struct {
	Name     string `json:"name"`               // template name, e.g. "stats/dashboard.html"
	Path     string `json:"path"`               // path within plugin package
	Override bool   `json:"override,omitempty"` // if true, overrides host template of same name
}

// I18nSpec defines internationalization resources provided by the plugin.
type I18nSpec struct {
	// Namespace prefix for plugin translations (e.g., "stats" -> "stats.dashboard.title")
	Namespace string `json:"namespace,omitempty"`
	// Languages supported by this plugin
	Languages []string `json:"languages,omitempty"`
	// Inline translations (language -> key -> value)
	// For small plugins, translations can be embedded in the manifest
	Translations map[string]map[string]string `json:"translations,omitempty"`
}

// ErrorCodeSpec defines an API error code provided by the plugin.
// The plugin name is automatically prefixed to the code by the host
// (e.g., code "export_failed" in plugin "stats" becomes "stats:export_failed").
type ErrorCodeSpec struct {
	Code       string `json:"code"`        // error code without prefix, e.g. "export_failed"
	Message    string `json:"message"`     // default English message
	HTTPStatus int    `json:"http_status"` // suggested HTTP status code
}

// HostAPI is the interface plugins use to access host services.
// Passed to Plugin.Init() - plugins store this for later use.
type HostAPI interface {
	// Database
	DBQuery(ctx context.Context, query string, args ...any) ([]map[string]any, error)
	DBExec(ctx context.Context, query string, args ...any) (int64, error)

	// Cache
	CacheGet(ctx context.Context, key string) ([]byte, bool, error)
	CacheSet(ctx context.Context, key string, value []byte, ttlSeconds int) error
	CacheDelete(ctx context.Context, key string) error

	// HTTP (outbound)
	HTTPRequest(ctx context.Context, method, url string, headers map[string]string, body []byte) (int, []byte, error)

	// Email
	SendEmail(ctx context.Context, to, subject, body string, html bool) error

	// Push
	// SendPushNotification delivers a Web Push notification to every
	// push subscription owned by the given agent user IDs. It returns
	// the number of subscriptions the payload was delivered to. When
	// VAPID keys are unconfigured push is disabled and it returns
	// (0, nil), so callers can fall back to another channel. Expired
	// subscriptions are pruned; individual send failures do not fail
	// the call.
	SendPushNotification(ctx context.Context, userIDs []int64, title, body, url string) (int, error)

	// Logging
	Log(ctx context.Context, level, message string, fields map[string]any)

	// Config
	ConfigGet(ctx context.Context, key string) (string, error)

	// i18n
	Translate(ctx context.Context, key string, args ...any) string

	// Plugin-to-plugin calls
	// Allows one plugin to call functions in another plugin
	CallPlugin(ctx context.Context, pluginName, fn string, args json.RawMessage) (json.RawMessage, error)

	// SSE (Server-Sent Events)
	// Publishes an event to a named channel for connected browser clients.
	// channel scopes the event stream (e.g. "status", "progress");
	// eventType is the SSE event name (e.g. "device-table"); data is the payload (typically HTML).
	PublishEvent(ctx context.Context, channel string, eventType string, data string) error

	// Entity Deletion
	// EntitySoftDelete soft-deletes an entity (recycle bin + PII anonymisation).
	EntitySoftDelete(ctx context.Context, entityType string, entityID int64, reason string) error
	// EntityRestore restores a soft-deleted entity from the recycle bin.
	EntityRestore(ctx context.Context, entityType string, entityID int64) error
	// EntityHardDelete permanently removes an entity and all linked data.
	EntityHardDelete(ctx context.Context, entityType string, entityID int64, reason string) error
	// RecycleBinList lists soft-deleted entities in the recycle bin.
	RecycleBinList(ctx context.Context, entityType string) (json.RawMessage, error)

	// Secure Config
	// SecureConfigGet retrieves a decrypted secret value for this plugin.
	SecureConfigGet(ctx context.Context, key string) (string, error)
	// SecureConfigSet stores an encrypted secret value for this plugin.
	SecureConfigSet(ctx context.Context, key string, value string) error

	// Organisation
	// OrgID returns the active organisation ID for the current request.
	// Returns 0 if no organisation context (single-org mode).
	OrgID(ctx context.Context) int64

	// Custom Fields
	// Get retrieves custom field values for an entity. Plugin prefix is auto-stripped.
	// Pass nil for fields to get all fields; pass specific names to filter.
	CustomFieldsGet(ctx context.Context, entityType string, objectID int64, fields []string) (map[string]any, error)

	// Set stores custom field values for an entity. Plugin prefix is auto-stripped.
	// Validates types and constraints before storing.
	CustomFieldsSet(ctx context.Context, entityType string, objectID int64, values map[string]any) error

	// Query finds entities by custom field values. Returns matching object IDs.
	CustomFieldsQuery(ctx context.Context, entityType string, filters []CustomFieldFilter) ([]int64, error)

	// File Storage
	// StoreFile stores a file under the plugin's namespace.
	// Key is a logical path (e.g. "backups/job-123.backup"). Plugin prefix is auto-added.
	// Metadata is optional key-value pairs stored alongside the file (content-type, description, etc.).
	StoreFile(ctx context.Context, key string, data []byte, metadata map[string]string) error
	// GetFile retrieves a file by key. Returns the data and metadata, or error if not found.
	GetFile(ctx context.Context, key string) ([]byte, map[string]string, error)
	// DeleteFile removes a file by key.
	DeleteFile(ctx context.Context, key string) error
	// ListFiles lists files under a prefix (e.g. "backups/"). Returns keys and metadata.
	ListFiles(ctx context.Context, prefix string) ([]FileInfo, error)
	// GenerateThumbnail generates a thumbnail from image data using libvips.
	// Takes raw image bytes + content type + max dimensions (bounding box, aspect ratio preserved).
	// Returns thumbnail bytes and output content type (always image/jpeg or image/png).
	// For non-image types, returns a placeholder icon based on content type.
	GenerateThumbnail(ctx context.Context, data []byte, contentType string, maxWidth, maxHeight int) (thumbData []byte, thumbContentType string, err error)

	// Article Attachments
	// CreateArticleAttachment attaches a file to an article's thread (visible
	// in the ticket page and customer portal). createdBy is the acting user id
	// (FK to users.id); filename/contentType are metadata; content is the raw
	// file bytes (base64 over the RPC transport). Returns the attachment row id.
	CreateArticleAttachment(ctx context.Context, articleID, createdBy int64, filename, contentType string, content []byte) (int64, error)
	// ListArticleAttachments returns metadata for every attachment on an
	// article. Content is not included (download via the platform endpoint).
	ListArticleAttachments(ctx context.Context, articleID int64) ([]ArticleAttachment, error)
	// ReadArticleAttachment returns one attachment's metadata and raw content
	// bytes (base64 over the RPC transport). URL may be empty: the caller
	// serves its own route. The platform's agent attachment endpoints are
	// gated by helpdesk queue access; this call is not, so plugins enforce
	// their own caller-level authorisation before serving the bytes.
	ReadArticleAttachment(ctx context.Context, articleID, fileID int64) (ArticleAttachment, []byte, error)
	// DeleteArticleAttachment removes one attachment from an article.
	DeleteArticleAttachment(ctx context.Context, articleID, attachmentID int64) error

	// Articles
	// CreateArticle creates an article (note/transcript/deliverable) on a ticket
	// with the platform's OTRS invariants (article + article_data_mime rows,
	// utf8mb3-safe body, agent sender, internal channel). visibleToCustomer sets
	// is_visible_for_customer. Returns the new article id. Replaces plugins
	// hand-writing article rows via raw SQL.
	CreateArticle(ctx context.Context, ticketID, createdBy int64, subject, body string, visibleToCustomer bool) (int64, error)

	// Ticket States
	// ChangeTicketStatus changes a ticket's state with core semantics:
	// pending-type states require untilTime > 0 (unix seconds); non-pending
	// states clear until_time. Replaces plugins hand-writing ticket UPDATEs.
	ChangeTicketStatus(ctx context.Context, ticketID, stateID, userID int64, untilTime int64) error
	// ListTicketStates returns all valid ticket states with type info, for
	// board/config UIs. Ordered by state id.
	ListTicketStates(ctx context.Context) ([]TicketStateInfo, error)
	// ListTicketViews returns the ticket-view URL templates declared by
	// enabled plugins' enabled UIs. Each URL contains a {ticket_id}
	// placeholder for the numeric ticket id. Nil when none declared.
	ListTicketViews(ctx context.Context) ([]TicketViewInfo, error)

	// Rendering
	// RenderMarkdownToPdf renders a markdown document to PDF bytes using the
	// platform's headless-Chromium sidecar (Browserless). The plugin supplies raw
	// markdown; the host handles conversion and printing. Returns application/pdf bytes.
	RenderMarkdownToPdf(ctx context.Context, markdown string, options PdfRenderOptions) ([]byte, error)
}

// PdfRenderOptions controls PDF page layout for RenderMarkdownToPdf.
type PdfRenderOptions struct {
	PageSize string  // e.g. "A4" (default) or "Letter"
	MarginMM float64 // page margin in millimetres; default 15
	Title    string  // document title; shown in the PDF header when set

	// Branding (Epic E5 "Branded templates", first consumer goatcoach):
	// optional practice/coach identity applied to the printed document.
	// Zero values render exactly as before.
	BrandName    string // practice/coach name; shown in the running header
	BrandColor   string // "#RRGGBB" accent for headings/table headers; anything else ignored
	BrandLogoURL string // inline data:image/(png|jpeg|gif|webp);base64 URI for a header logo; anything else (https too) ignored
}

// ArticleAttachment describes a file attached to an article. ID addresses the
// attachment within its article (always pair it with ArticleID): the OTRS
// ArticleStorageFS backend numbers attachments per article. URL is the
// same-origin download path built by the host; append "/view" for the inline
// viewer or "/thumbnail" for a preview image. Plugins must not build it.
type ArticleAttachment struct {
	ID          int64  `json:"id"`
	ArticleID   int64  `json:"article_id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	URL         string `json:"url"`
}

// TicketStateInfo describes a valid ticket state with its type.
type TicketStateInfo struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Color    string `json:"color,omitempty"`
	TypeID   int64  `json:"type_id"`
	TypeName string `json:"type_name"`
}

// TicketViewInfo is a plugin-provided ticket view with its URL template.
// URL contains the literal {ticket_id} placeholder.
type TicketViewInfo struct {
	PluginName string `json:"plugin_name"`
	UIID       string `json:"ui_id"`
	Label      string `json:"label"`
	URL        string `json:"url"`
}

// FileInfo describes a stored file.
type FileInfo struct {
	Key         string            `json:"key"`
	Size        int64             `json:"size"`
	ContentType string            `json:"content_type,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	ModifiedAt  string            `json:"modified_at,omitempty"`
}

// CustomFieldSpec declares a custom field a plugin needs on a GoatKit entity.
// The platform creates, stores, validates, indexes, and renders these fields.
type CustomFieldSpec struct {
	Name        string          `json:"name"`              // machine name (auto-prefixed with plugin name)
	Label       string          `json:"label"`             // display label (can be i18n key)
	EntityType  string          `json:"entity_type"`       // "contact", "agent", "organisation", etc.
	FieldType   string          `json:"field_type"`        // "text", "select", "point", etc.
	Section     string          `json:"section,omitempty"` // UI section grouping (default: "custom")
	Order       int             `json:"order,omitempty"`   // sort within section
	Required    bool            `json:"required,omitempty"`
	Description string          `json:"description,omitempty"` // help text below input
	Placeholder string          `json:"placeholder,omitempty"`
	Config      json.RawMessage `json:"config,omitempty"` // type-specific config (options, regex, etc.)
}

// FieldOp represents an atomic operation on a custom field value.
// Pass a FieldOp as a value in CustomFieldsSet to perform an atomic update
// instead of the default overwrite behaviour.
//
// Supported operations:
//   - "increment": Atomically add Value to a numeric field (integer/decimal).
//     Optional Floor/Ceiling enforce bounds; the update is rejected if breached.
//   - "append": Add Value (string) to a multi_select field without overwriting.
//   - "remove": Remove Value (string) from a multi_select field.
//   - "cas": Compare-and-swap — set to Value only if current value equals Expect.
//   - "toggle": Flip a boolean field (no Value needed).
type FieldOp struct {
	Op      string   `json:"op"`                // Operation name.
	Value   any      `json:"value,omitempty"`   // Operand value.
	Expect  any      `json:"expect,omitempty"`  // Expected current value (cas only).
	Floor   *float64 `json:"floor,omitempty"`   // Minimum bound after increment.
	Ceiling *float64 `json:"ceiling,omitempty"` // Maximum bound after increment.
}

// CustomFieldFilter is a query filter used by CustomFieldsQuery.
type CustomFieldFilter struct {
	Field    string `json:"field"`            // field name (plugin prefix stripped)
	Operator string `json:"operator"`         // eq, neq, gt, lt, gte, lte, like, in, between, near
	Value    any    `json:"value"`            // comparison value
	Value2   any    `json:"value2,omitempty"` // second value for between (upper bound) and near (radius km)
}

// UISpec declares an independent UI that a plugin provides.
// Each UI gets its own routes, shell, branding, auth, and optional PWA support.
type UISpec struct {
	ID          string          `json:"id"`   // unique within plugin (auto-prefixed)
	Name        string          `json:"name"` // display name
	Description string          `json:"description,omitempty"`
	Type        string          `json:"type"`                 // admin_page, agent_app, customer_app, public_page, kiosk
	Icon        string          `json:"icon,omitempty"`       // FontAwesome class or SVG
	Shell       string          `json:"shell,omitempty"`      // none, minimal, standard (defaults per type)
	Routes      []UIRouteSpec   `json:"routes"`               // routes relative to /ui/{plugin}_{id}/
	Nav         *UINavSpec      `json:"nav,omitempty"`        // navigation for minimal/standard shells
	Branding    *UIBrandingSpec `json:"branding,omitempty"`   // per-UI branding overrides
	Auth        *UIAuthSpec     `json:"auth,omitempty"`       // auth configuration
	PWA         *UIPWASpec      `json:"pwa,omitempty"`        // PWA manifest configuration
	DataScope   string          `json:"data_scope,omitempty"` // self, org, all (for customer UIs)
	RateLimit   int             `json:"rate_limit,omitempty"` // requests/min per client IP for public (auth none) UIs (0 = 60)

	// TicketView declares that this UI can render a ticket as its primary
	// view (e.g. a coaching ticket page). The host exposes the resolved
	// URL template via HostAPI.ListTicketViews so other plugin UIs can
	// deep-link into it.
	TicketView *UITicketViewSpec `json:"ticket_view,omitempty"`
}

// UIRouteSpec defines a route within a plugin UI.
type UIRouteSpec struct {
	Path    string `json:"path"`             // relative path, e.g. "/", "/items/:id"
	Method  string `json:"method,omitempty"` // GET, POST, etc. (default: GET)
	Handler string `json:"handler"`          // plugin function name
}

// UITicketViewSpec declares that a UI can render a single ticket as its
// primary view. Path is a route of the UI (leading slash optional — the
// host normalizes the join); Param is the query parameter that receives
// the numeric ticket id.
type UITicketViewSpec struct {
	Path  string `json:"path"`  // e.g. "/ticket"
	Param string `json:"param"` // e.g. "ticket_id"
	Label string `json:"label,omitempty"`
}

// UINavSpec defines navigation for a plugin UI shell.
type UINavSpec struct {
	Position string      `json:"position"` // bottom, top, side
	Items    []UINavItem `json:"items"`
}

// UINavItem is a navigation entry in a plugin UI.
type UINavItem struct {
	Label string `json:"label"`           // display text (can be i18n key)
	Icon  string `json:"icon"`            // FontAwesome class
	Path  string `json:"path"`            // relative path within this UI, or an absolute "/ui/..." path into another plugin's UI (shown only when that UI and its plugin are enabled)
	Badge string `json:"badge,omitempty"` // plugin function returning badge count
	Order int    `json:"order,omitempty"`
}

// UIBrandingSpec holds per-UI branding overrides.
type UIBrandingSpec struct {
	AppName string `json:"app_name,omitempty"`
	Logo    string `json:"logo,omitempty"`    // URL or base64 data URI
	Icon    string `json:"icon,omitempty"`    // FontAwesome class (e.g. "fa-bullseye") shown with AppName when there is no Logo; keeps the theme's colours
	Favicon string `json:"favicon,omitempty"` // URL or base64 data URI
	Color   string `json:"color,omitempty"`   // primary brand colour (hex)
}

// UIAuthSpec holds per-UI auth configuration.
//
// Method "session" (default for admin_page, agent_app, customer_app) and
// "token" authenticate the caller by session cookie, Bearer JWT or API token;
// admin_page/agent_app UIs then admit agents only, customer_app UIs customers
// only. "none" (default for public_page, kiosk) leaves the UI public. Groups
// are agent groups the caller must all belong to (admins bypass). A UI with
// any other method is not registered.
type UIAuthSpec struct {
	Method string   `json:"method,omitempty"` // session, token, none
	Groups []string `json:"groups,omitempty"` // required agent groups (all of them)
}

// UIPWASpec holds PWA manifest configuration for a plugin UI.
type UIPWASpec struct {
	Enabled     bool     `json:"enabled"`
	StartURL    string   `json:"start_url,omitempty"` // defaults to UI root
	Display     string   `json:"display,omitempty"`   // standalone, fullscreen, minimal-ui
	ThemeColor  string   `json:"theme_color,omitempty"`
	CacheRoutes []string `json:"cache_routes,omitempty"` // routes to pre-cache for offline
}

// CascadeSpec declares a plugin's cascade handler for entity deletion.
type CascadeSpec struct {
	EntityType   string `json:"entity_type"`              // ticket, contact, agent, organisation, etc.
	OnSoftDelete string `json:"on_soft_delete,omitempty"` // plugin function for soft delete
	OnHardDelete string `json:"on_hard_delete,omitempty"` // plugin function for hard delete
}

// ResourceRequest describes what a plugin asks for from the platform.
// These are requests/defaults — the platform may grant less via ResourcePolicy.
type ResourceRequest struct {
	// Process limits. MemoryMB caps a WASM plugin's linear memory and a gRPC
	// plugin's heap; CPUMillis caps a gRPC plugin's CPU (1000 = one core).
	MemoryMB        int    `json:"memory_mb,omitempty" yaml:"memory_mb,omitempty"`               // Requested memory limit in MB
	CPUMillis       int    `json:"cpu_millis,omitempty" yaml:"cpu_millis,omitempty"`             // Requested CPU limit in millicores (gRPC plugins)
	CallTimeout     string `json:"call_timeout,omitempty" yaml:"call_timeout,omitempty"`         // Per-call deadline, e.g. "30s"
	InitTimeout     string `json:"init_timeout,omitempty" yaml:"init_timeout,omitempty"`         // Init must complete within, e.g. "10s"
	ShutdownTimeout string `json:"shutdown_timeout,omitempty" yaml:"shutdown_timeout,omitempty"` // Shutdown grace period, e.g. "5s"

	// HostAPI permissions requested
	Permissions []Permission `json:"permissions,omitempty" yaml:"permissions,omitempty"`

	// Requested file storage quota. The platform may grant less via ResourcePolicy.
	MaxFileStorageBytes int64 `json:"max_file_storage_bytes,omitempty" yaml:"max_file_storage_bytes,omitempty"`

	// Largest response body HTTPRequest returns, in MB (0 = DefaultHTTPResponseMB).
	MaxHTTPResponseMB int `json:"max_http_response_mb,omitempty" yaml:"max_http_response_mb,omitempty"`
}

// Permission declares a specific capability a plugin requests.
//
// Plugins declare permissions in ResourceRequest. Until an admin stores a
// ResourcePolicy for the plugin, the host grants the declared permissions
// (except entity "hard_delete", which only an admin policy can grant).
type Permission struct {
	// Type is the permission category:
	//   db, cache, http, email, config, plugin_call,
	//   file    (StoreFile/DeleteFile = write, GetFile/ListFiles = read),
	//   article (CreateArticle and attachment create/delete = write, ListArticleAttachments = read),
	//   ticket  (ChangeTicketStatus = write, ListTicketStates/ListTicketViews = read),
	//   entity  (EntitySoftDelete/EntityRestore = write, RecycleBinList = read,
	//            EntityHardDelete = "hard_delete"),
	//   network (a gRPC plugin process may open its own network connections;
	//            without it the process can use only the host API. Access and
	//            scope are ignored).
	Type string `json:"type" yaml:"type"`

	// Access level: "read", "write" or "readwrite". "readwrite" grants read
	// and write. Type "entity" also knows "hard_delete", which must be granted
	// on its own: "readwrite" does not include it.
	Access string `json:"access,omitempty" yaml:"access,omitempty"`

	// Scope constrains the permission. Meaning depends on type:
	//   db:     table allowlist, e.g. ["fictus_*", "ticket"]
	//   http:   URL patterns, e.g. ["*.tenor.com", "api.giphy.com"]
	//   cache:  key prefix (auto-namespaced if empty)
	//   plugin_call: plugin names allowed to call, e.g. ["stats"]
	//   entity: entity types, e.g. ["ticket"]
	// An empty scope allows everything the type and access cover.
	Scope []string `json:"scope,omitempty" yaml:"scope,omitempty"`
}

// ResourcePolicy is the platform-enforced limits for a plugin.
// Set by admin, stored in sysconfig. Overrides ResourceRequest.
type ResourcePolicy struct {
	// Plugin name this policy applies to
	PluginName string `json:"plugin_name"`

	// Status: "pending_review", "approved", "restricted", "blocked"
	Status string `json:"status"`

	// Process limits (overrides plugin request)
	MemoryMB        int    `json:"memory_mb,omitempty"`
	CPUMillis       int    `json:"cpu_millis,omitempty"`
	CallTimeout     string `json:"call_timeout,omitempty"`
	InitTimeout     string `json:"init_timeout,omitempty"`
	ShutdownTimeout string `json:"shutdown_timeout,omitempty"`

	// Granted permissions (may be subset of requested)
	Permissions []Permission `json:"permissions,omitempty"`

	// Rate limits
	MaxCallsPerSecond  int `json:"max_calls_per_second,omitempty"` // 0 = unlimited
	MaxDBQueriesPerMin int `json:"max_db_queries_per_min,omitempty"`
	MaxHTTPReqPerMin   int `json:"max_http_req_per_min,omitempty"`

	// File storage limits
	MaxFileStorageBytes int64 `json:"max_file_storage_bytes,omitempty"` // 0 = default (500MB)

	// Host HTTP requests
	MaxHTTPResponseMB int `json:"max_http_response_mb,omitempty"` // 0 = DefaultHTTPResponseMB
	// AllowedInternalHosts are hosts an administrator lets the plugin reach
	// although they resolve to internal addresses (localhost, private
	// networks). They are added to the http scope as exact hosts; the plugin
	// still needs the http permission, and cloud metadata stays refused.
	AllowedInternalHosts []string `json:"allowed_internal_hosts,omitempty"`
}

// Default process limits for a plugin without a stored policy or a request.
const (
	DefaultMemoryMB  = 512
	DefaultCPUMillis = 1000
	// DefaultHTTPResponseMB is the response size cap for HTTPRequest.
	DefaultHTTPResponseMB = 32
)

// PermissionNetwork is the permission type that lets a gRPC plugin process
// open network connections itself.
const PermissionNetwork = "network"

// DefaultResourcePolicy returns a restrictive default policy for new plugins.
// Plugins start with minimal access until an admin reviews them.
func DefaultResourcePolicy(pluginName string) ResourcePolicy {
	return ResourcePolicy{
		PluginName:      pluginName,
		Status:          "pending_review",
		MemoryMB:        DefaultMemoryMB,
		CPUMillis:       DefaultCPUMillis,
		CallTimeout:     "30s",
		InitTimeout:     "10s",
		ShutdownTimeout: "5s",
		Permissions: []Permission{
			{Type: "db", Access: "read"},
			{Type: "cache", Access: "readwrite"},
			{Type: "file", Access: "readwrite"},
		},
		MaxCallsPerSecond:  100,
		MaxDBQueriesPerMin: 600,
		MaxHTTPReqPerMin:   60,
	}
}

// LaunchLimits are the limits fixed when a plugin is started: changing them
// needs the plugin reloaded.
type LaunchLimits struct {
	MemoryMB  int  // 0 = DefaultMemoryMB
	CPUMillis int  // 0 = DefaultCPUMillis
	Network   bool // gRPC: the process may open its own network connections
}

// Launch returns the policy's start-time limits, with defaults filled in.
func (p ResourcePolicy) Launch() LaunchLimits {
	l := LaunchLimits{MemoryMB: p.MemoryMB, CPUMillis: p.CPUMillis}
	if l.MemoryMB <= 0 {
		l.MemoryMB = DefaultMemoryMB
	}
	if l.CPUMillis <= 0 {
		l.CPUMillis = DefaultCPUMillis
	}
	for _, perm := range p.Permissions {
		if perm.Type == PermissionNetwork {
			l.Network = true
			break
		}
	}
	return l
}
