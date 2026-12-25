package template

import (
	"database/sql"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"

	"github.com/flosch/pongo2/v6"
	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/config"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/i18n"
	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
)

var (
	getLanguageFn      func(*gin.Context) string
	getUserIDFromCtxFn func(*gin.Context, uint) uint
)

// SetContextHelpers injects product-side context helper functions.
func SetContextHelpers(getLanguage func(*gin.Context) string, getUserID func(*gin.Context, uint) uint) {
	getLanguageFn = getLanguage
	getUserIDFromCtxFn = getUserID
}

// MaintenanceChecker checks for active system maintenance.
// Product code injects a concrete *repository.SystemMaintenanceRepository via SetMaintenanceCheckerFactory.
type MaintenanceChecker interface {
	IsActive() (*platformmodels.SystemMaintenance, error)
	IsComing(withinMinutes int) (*platformmodels.SystemMaintenance, error)
}

var maintenanceCheckerFactory func(*sql.DB) MaintenanceChecker

// SetMaintenanceCheckerFactory injects a factory from product code.
func SetMaintenanceCheckerFactory(f func(*sql.DB) MaintenanceChecker) { maintenanceCheckerFactory = f }

// Pongo2Renderer is a custom Gin renderer using Pongo2.
type Pongo2Renderer struct {
	Debug       bool
	TemplateDir string
	mu          sync.RWMutex
	cache       map[string]*pongo2.Template
}

// NewPongo2Renderer creates a new Pongo2 renderer.
func NewPongo2Renderer(templateDir string, debug bool) *Pongo2Renderer {
	return &Pongo2Renderer{
		Debug:       debug,
		TemplateDir: templateDir,
		cache:       make(map[string]*pongo2.Template),
	}
}

// Instance returns a Pongo2 template instance, using cache if not in debug mode.
func (r *Pongo2Renderer) Instance(name string, data interface{}) *pongo2.Template {
	var tmpl *pongo2.Template
	var err error
	// no shadowing warnings

	// Resolve the template under TemplateDir only: absolute names and
	// ".." traversal must not escape the template root.
	fullPath, err := r.resolveTemplatePath(name)
	if err != nil {
		fmt.Printf("DEBUG Instance Error: %v\n", err)
		tmpl, _ = pongo2.FromString("Template error")
		return tmpl
	}
	fmt.Printf("DEBUG Instance: Loading template from %s\n", fullPath)

	if r.Debug {
		// Always load from disk in debug mode
		tmpl, err = pongo2.FromFile(fullPath)
		if err != nil {
			fmt.Printf("DEBUG Instance Error: %v\n", err)
		}
	} else {
		// Use cache in production
		r.mu.RLock()
		tmpl = r.cache[name]
		r.mu.RUnlock()

		if tmpl == nil {
			t, e := pongo2.FromFile(fullPath)
			if e == nil {
				r.mu.Lock()
				r.cache[name] = t
				r.mu.Unlock()
				tmpl = t
			} else {
				err = e
			}
		}
	}

	if err != nil {
		// Return a template that will show the error
		tmpl, _ = pongo2.FromString("Template error")
	}

	return tmpl
}

// resolveTemplatePath joins name onto TemplateDir and rejects anything
// that is absolute or escapes the root via "..".
func (r *Pongo2Renderer) resolveTemplatePath(name string) (string, error) {
	if filepath.IsAbs(name) {
		return "", fmt.Errorf("template name must be relative: %q", name)
	}
	for _, part := range strings.Split(filepath.ToSlash(name), "/") {
		if part == ".." {
			return "", fmt.Errorf("template name contains ..: %q", name)
		}
	}
	root, err := filepath.Abs(r.TemplateDir)
	if err != nil {
		return "", err
	}
	full := filepath.Join(root, filepath.Clean("/"+filepath.FromSlash(name)))
	rel, err := filepath.Rel(root, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("template name escapes template dir: %q", name)
	}
	// Lexical checks miss symlinks inside the root pointing outside it.
	// Resolve both ends when they exist and re-check containment against
	// the real paths; a missing target keeps the lexical result so the
	// load fails normally with a file-not-found error.
	if realRoot, err := filepath.EvalSymlinks(root); err == nil {
		if real, err := filepath.EvalSymlinks(full); err == nil {
			rel, err := filepath.Rel(realRoot, real)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return "", fmt.Errorf("template name escapes template dir via symlink: %q", name)
			}
			return real, nil
		}
	}
	return full, nil
}

// Render renders a Pongo2 template.
func (r *Pongo2Renderer) Render(c *gin.Context, code int, name string, data interface{}) (err error) {
	// Get language from context
	lang := ""
	if getLanguageFn != nil {
		lang = getLanguageFn(c)
	}
	i18nInstance := i18n.GetInstance()

	// Debug: Log the detected language
	fmt.Printf("DEBUG: Detected language: %s\n", lang)

	// Convert data to pongo2.Context. Handler data goes in first so the
	// reserved security keys set below cannot be overridden by it.
	ctx := make(pongo2.Context)
	switch v := data.(type) {
	case pongo2.Context:
		for key, value := range v {
			ctx[key] = value
		}
	case gin.H:
		for key, value := range v {
			ctx[key] = value
		}
	case map[string]interface{}:
		for key, value := range v {
			ctx[key] = value
		}
	default:
		ctx["Data"] = data
	}

	// Add i18n function that captures the language
	ctx["t"] = func(key string, args ...interface{}) string {
		v := i18nInstance.T(lang, key, args...)
		if v != key {
			return v
		}
		// English fallback
		enVal := i18nInstance.T("en", key, args...)
		if enVal != key {
			return enVal
		}
		// Humanize
		last := key
		if strings.Contains(key, ".") {
			parts := strings.Split(key, ".")
			last = parts[len(parts)-1]
		}
		last = strings.ReplaceAll(last, "_", " ")
		if len(last) > 0 {
			last = strings.ToUpper(last[:1]) + last[1:]
		}
		return last
	}

	// Add language helpers
	ctx["getLang"] = func() string {
		return lang
	}
	ctx["getDirection"] = func() string {
		return string(i18n.GetDirection(lang))
	}
	ctx["isRTL"] = func() bool {
		return i18n.IsRTL(lang)
	}

	// Add language info to context
	ctx["Lang"] = lang
	ctx["Direction"] = string(i18n.GetDirection(lang))
	ctx["IsRTL"] = i18n.IsRTL(lang)

	// Auto-inject User and IsInAdminGroup from context for consistent nav bar
	// isInAdminGroup is set by JWT middleware from claims.IsAdmin
	isAdmin := false
	if flag, exists := c.Get("isInAdminGroup"); exists {
		if b, ok := flag.(bool); ok {
			isAdmin = b
		}
	}
	ctx["IsInAdminGroup"] = isAdmin

	// Only auto-inject User if it's not a customer context
	// For customers, the Customer object (with proper initials) is set by handlers
	isCustomer := false
	if flag, exists := c.Get("is_customer"); exists {
		if b, ok := flag.(bool); ok {
			isCustomer = b
		}
	}

	// Identity comes from the request context, never from handler data:
	// a handler-supplied User must not override the authenticated user.
	if !isCustomer {
		if user := r.getUserFromContext(c); user != nil {
			user.IsInAdminGroup = isAdmin
			ctx["User"] = user
		} else {
			delete(ctx, "User")
		}
	}

	// Check for active/upcoming maintenance and add to context
	r.addMaintenanceContext(ctx)

	// Get template
	tmpl := r.Instance(name, data)

	// Set response headers
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Status(code)

	// Execute template. pongo2 can panic on some inputs (e.g. division by
	// zero); convert it to an error so HTML can answer 500 instead of
	// crashing the request goroutine.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("template %s render panic: %v", name, r)
		}
	}()
	err = tmpl.ExecuteWriter(ctx, c.Writer)
	return err
}

// HTML renders an HTML template.
func (r *Pongo2Renderer) HTML(c *gin.Context, code int, name string, data interface{}) {
	if err := r.Render(c, code, name, data); err != nil {
		c.String(http.StatusInternalServerError, "Template error: %v", err)
	}
}

func (r *Pongo2Renderer) getUserFromContext(c *gin.Context) *platformmodels.User {
	// Try direct user object first
	userInterface, exists := c.Get("user")
	if exists {
		if user, ok := userInterface.(*platformmodels.User); ok {
			return user
		}
		if user, ok := userInterface.(platformmodels.User); ok {
			return &user
		}
	}

	// Fall back to building user from individual context values
	if _, hasID := c.Get("user_id"); !hasID {
		return nil
	}

	userID := uint(0)
	if getUserIDFromCtxFn != nil {
		userID = getUserIDFromCtxFn(c, 0)
	}
	if userID == 0 {
		return nil
	}

	user := &platformmodels.User{ID: userID}

	// Set role
	if role, ok := c.Get("user_role"); ok {
		if r, ok := role.(string); ok {
			user.Role = r
		}
	}

	// Set email
	if email, ok := c.Get("user_email"); ok {
		if e, ok := email.(string); ok {
			user.Email = e
			user.Login = e
		}
	}

	// Set name
	if name, ok := c.Get("user_name"); ok {
		if n, ok := name.(string); ok {
			parts := strings.SplitN(n, " ", 2)
			if len(parts) > 0 {
				user.FirstName = parts[0]
			}
			if len(parts) > 1 {
				user.LastName = parts[1]
			}
		}
	}

	return user
}

// addMaintenanceContext checks for active/upcoming maintenance and adds to template context.
func (r *Pongo2Renderer) addMaintenanceContext(ctx pongo2.Context) {
	db, err := database.GetDB()
	if err != nil {
		fmt.Printf("DEBUG addMaintenanceContext: GetDB error: %v\n", err)
		return
	}

	if maintenanceCheckerFactory == nil {
		return
	}
	repo := maintenanceCheckerFactory(db)

	// Check active maintenance
	active, err := repo.IsActive()
	fmt.Printf("DEBUG addMaintenanceContext: IsActive returned active=%v, err=%v\n", active != nil, err)
	if err == nil && active != nil {
		// Use default message from config if not set in record
		if active.NotifyMessage == nil || *active.NotifyMessage == "" {
			if cfg := config.Get(); cfg != nil && cfg.Maintenance.DefaultNotifyMessage != "" {
				defaultMsg := cfg.Maintenance.DefaultNotifyMessage
				active.NotifyMessage = &defaultMsg
			}
		}
		ctx["MaintenanceActive"] = active
		fmt.Printf("DEBUG addMaintenanceContext: Set MaintenanceActive in context\n")
	}

	// Check upcoming - get minutes from config
	upcomingMinutes := 30 // Fallback if config not set
	if cfg := config.Get(); cfg != nil && cfg.Maintenance.TimeNotifyUpcomingMinutes != 0 {
		upcomingMinutes = cfg.Maintenance.TimeNotifyUpcomingMinutes
	}
	if coming, err := repo.IsComing(upcomingMinutes); err == nil && coming != nil {
		ctx["MaintenanceComing"] = coming
	}
}
