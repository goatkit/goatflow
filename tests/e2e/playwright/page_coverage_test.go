//go:build e2e

package playwright

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/goatkit/goatflow/tests/e2e/helpers"
	"github.com/playwright-community/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

type pageSpec struct {
	Path            string
	AllowedStatuses []int
	ExpectFragment  bool
}

type routeGroupFile struct {
	Metadata struct {
		Enabled *bool `yaml:"enabled"`
	} `yaml:"metadata"`
	Spec struct {
		Prefix string `yaml:"prefix"`
		Routes []struct {
			Path       string `yaml:"path"`
			Method     string `yaml:"method"`
			RedirectTo string `yaml:"redirectTo"`
			Redirect2  string `yaml:"redirect_to"`
			Websocket  bool   `yaml:"websocket"`
		} `yaml:"routes"`
	} `yaml:"spec"`
}

var (
	publicPageSpecs = []pageSpec{
		{Path: "/login"},
		{Path: "/customer/login"},
		{Path: "/auth/customer"},
		{Path: "/forgot-password", AllowedStatuses: []int{200, 404}},
		{Path: "/customer/forgot-password", AllowedStatuses: []int{200, 404}},
		{Path: "/reset-password", AllowedStatuses: []int{200, 400, 404}},
		{Path: "/customer/reset-password", AllowedStatuses: []int{200, 400, 404}},
		{Path: "/customer/register", AllowedStatuses: []int{200, 404}},
		{Path: "/customer/register/complete", AllowedStatuses: []int{200, 400, 404}},
	}

	agentPageSpecs = []pageSpec{
		{Path: "/dashboard"},
		{Path: "/tickets"},
		{Path: "/tickets/new"},
		{Path: "/ticket/new"},
		{Path: "/ticket/new/email"},
		{Path: "/ticket/new/phone"},
		{Path: "/agent/tickets"},
		{Path: "/agent/queues"},
		{Path: "/agent/password"},
		{Path: "/profile"},
		{Path: "/settings/tokens"},
	}

	adminPageSpecs = []pageSpec{
		// routes/admin.yaml HTML pages
		{Path: "/admin"},
		{Path: "/admin/setup"},
		{Path: "/admin/setup/assistant"},
		{Path: "/admin/users"},
		{Path: "/admin/groups"},
		{Path: "/admin/queues"},
		{Path: "/admin/email-identities"},
		{Path: "/admin/email-queue"},
		{Path: "/admin/priorities"},
		{Path: "/admin/permissions"},
		{Path: "/admin/roles"},
		{Path: "/admin/states"},
		{Path: "/admin/types"},
		{Path: "/admin/services"},
		{Path: "/admin/sla"},
		{Path: "/admin/lookups"},
		{Path: "/admin/customer/companies"},
		{Path: "/admin/customer/companies/new"},
		{Path: "/admin/customer-users"},
		{Path: "/admin/customer-users/import"},
		{Path: "/admin/customer-user-services"},
		{Path: "/admin/reports"},
		{Path: "/admin/audit-log"},
		{Path: "/admin/dynamic-fields"},
		{Path: "/admin/dynamic-fields/new"},
		{Path: "/admin/dynamic-fields/screens"},
		{Path: "/admin/dynamic-fields/import"},
		{Path: "/admin/custom-fields"},
		{Path: "/admin/custom-fields/new"},
		{Path: "/admin/recycle-bin"},
		{Path: "/admin/templates"},
		{Path: "/admin/templates/new"},
		{Path: "/admin/queue-templates"},
		{Path: "/admin/templates/import"},
		{Path: "/admin/template-attachments"},
		{Path: "/admin/signatures"},
		{Path: "/admin/signatures/new"},
		{Path: "/admin/postmaster-filters"},
		{Path: "/admin/postmaster-filters/new"},
		{Path: "/admin/postmaster-decision-filter"},
		{Path: "/admin/notification-events"},
		{Path: "/admin/notification-events/new"},
		{Path: "/admin/acl"},
		{Path: "/admin/ticket-attribute-relations"},
		{Path: "/admin/ticket-attribute-relations/new"},
		{Path: "/admin/generic-agent"},
		{Path: "/admin/customer-groups"},
		{Path: "/admin/customer-user-groups"},
		{Path: "/admin/webhooks"},
		{Path: "/admin/webservices"},
		{Path: "/admin/webservices/new"},
		{Path: "/admin/sessions"},
		{Path: "/admin/system-maintenance"},
		{Path: "/admin/system-maintenance/new"},
		{Path: "/admin/plugins"},
		{Path: "/admin/plugins/logs"},
		{Path: "/admin/marketplace"},
		{Path: "/admin/plugin-uis"},
		{Path: "/admin/identity-providers"},
		{Path: "/admin/identity-providers/new"},
		{Path: "/admin/processes"},
		{Path: "/admin/processes/import"},
		{Path: "/admin/process-templates"},
		// routes/admin-dynamic-aliases.yaml dynamic admin module pages
		{Path: "/admin/mail-accounts"},
		{Path: "/admin/mail-accounts/new"},
		{Path: "/admin/communication-channels"},
		{Path: "/admin/communication-channels/new"},
		{Path: "/admin/package-repositories"},
		{Path: "/admin/package-repositories/new"},
		{Path: "/admin/auto-responses"},
		{Path: "/admin/auto-responses/new"},
		{Path: "/admin/auto-response-types"},
		{Path: "/admin/auto-response-types/new"},
		{Path: "/admin/follow-up-options"},
		{Path: "/admin/follow-up-options/new"},
		{Path: "/admin/link-states"},
		{Path: "/admin/link-states/new"},
		{Path: "/admin/link-types"},
		{Path: "/admin/link-types/new"},
		{Path: "/admin/queue-auto-responses"},
		{Path: "/admin/queue-auto-responses/new"},
		{Path: "/admin/article-colors"},
		{Path: "/admin/article-colors/new"},
	}

	customerPageSpecs = []pageSpec{
		{Path: "/customer"},
		{Path: "/customer/tickets"},
		{Path: "/customer/tickets/new"},
		{Path: "/customer/profile"},
		{Path: "/customer/company"},
		{Path: "/customer/company/users"},
		{Path: "/customer/password/form"},
	}

	nonFullPageRoutes = map[string]string{
		"/":                                   "redirect to /login or /dashboard",
		"/queues":                             "role-aware redirect to /agent/queues or /admin/queues",
		"/logout":                             "session logout redirect",
		"/customer/logout":                    "customer logout redirect",
		"/login/2fa":                          "requires active 2FA challenge session; tested in auth_2fa_test.go",
		"/customer/login/2fa":                 "requires active 2FA challenge session; redirects to /customer/login",
		"/admin/debug/ticket-number":          "JSON debug endpoint",
		"/admin/debug/config-sources":         "JSON debug endpoint",
		"/admin/password-policy":              "JSON configuration endpoint",
		"/admin/users/list":                   "JSON API endpoint",
		"/admin/customer-user-services/default": "JSON API endpoint",
	}
)

func discoverStaticPageRoutes(t *testing.T) map[string]bool {
	t.Helper()
	files, err := filepath.Glob("../../../routes/*.yaml")
	require.NoError(t, err)
	require.NotEmpty(t, files, "expected YAML route files under ../../../routes")

	pages := map[string]bool{}
	for _, fn := range files {
		data, err := os.ReadFile(fn) //nolint:gosec // test fixture glob
		require.NoError(t, err)
		dec := yaml.NewDecoder(strings.NewReader(string(data)))
		for {
			var doc routeGroupFile
			err := dec.Decode(&doc)
			if err == io.EOF {
				break
			}
			require.NoError(t, err, "decode %s", fn)
			if doc.Metadata.Enabled != nil && !*doc.Metadata.Enabled {
				continue
			}
			prefix := strings.TrimRight(doc.Spec.Prefix, "/")
			for _, r := range doc.Spec.Routes {
				if strings.ToUpper(r.Method) != "GET" {
					continue
				}
				if r.RedirectTo != "" || r.Redirect2 != "" || r.Websocket {
					continue
				}
				full := prefix + r.Path
				if r.Path == "/" {
					if prefix == "" {
						full = "/"
					} else {
						full = prefix
					}
				}
				full = strings.TrimRight(full, "/")
				if full == "" {
					full = "/"
				}
				if isSkippedNonPageRoute(full) {
					continue
				}
				pages[full] = true
			}
		}
	}
	return pages
}

func isSkippedNonPageRoute(path string) bool {
	for _, pfx := range []string{
		"/api/", "/customer/api/", "/static", "/assets", "/uploads",
		"/swagger", "/health", "/metrics", "/robots", "/favicon",
		"/manifest", "/sw.js", "/sw-config", "/.well-known",
	} {
		if strings.HasPrefix(path, pfx) || path == strings.TrimSuffix(pfx, "/") {
			return true
		}
	}
	if strings.Contains(path, "/api/") ||
		strings.HasSuffix(path, "/export") ||
		strings.HasSuffix(path, "/meta") ||
		strings.Contains(path, "/attachments") ||
		strings.Contains(path, ":") {
		return true
	}
	return false
}

// TestPlaywrightPageInventoryMatchesRoutes guarantees every static GET page
// route defined under routes/*.yaml is covered by Playwright page tests (or
// explicitly listed in nonFullPageRoutes).
func TestPlaywrightPageInventoryMatchesRoutes(t *testing.T) {
	discovered := discoverStaticPageRoutes(t)
	manifest := map[string]bool{}
	for _, list := range [][]pageSpec{publicPageSpecs, agentPageSpecs, adminPageSpecs, customerPageSpecs} {
		for _, spec := range list {
			assert.False(t, manifest[spec.Path], "duplicate manifest entry %s", spec.Path)
			manifest[spec.Path] = true
		}
	}
	for path := range nonFullPageRoutes {
		assert.False(t, manifest[path], "route %s listed in both page specs and nonFullPageRoutes", path)
		manifest[path] = true
	}

	var missing, extra []string
	for path := range discovered {
		if !manifest[path] {
			missing = append(missing, path)
		}
	}
	for path := range manifest {
		if !discovered[path] {
			extra = append(extra, path)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)

	assert.Empty(t, missing, "static GET routes missing Playwright coverage: %v", missing)
	assert.Empty(t, extra, "stale Playwright coverage manifest routes not found in routes/*.yaml: %v", extra)
	t.Logf("Verified 100%% coverage manifest across %d static routes (%d public, %d agent, %d admin, %d customer, %d redirect/JSON exceptions)",
		len(discovered), len(publicPageSpecs), len(agentPageSpecs), len(adminPageSpecs), len(customerPageSpecs), len(nonFullPageRoutes))
}

type navTracker struct {
	mu       sync.Mutex
	jsErrs   []string
	http5xx  []string
	active   bool
}

func attachNavTracker(page playwright.Page) *navTracker {
	tr := &navTracker{}
	page.OnPageError(func(err error) {
		tr.mu.Lock()
		defer tr.mu.Unlock()
		if tr.active && err != nil {
			tr.jsErrs = append(tr.jsErrs, err.Error())
		}
	})
	page.OnResponse(func(resp playwright.Response) {
		if resp.Status() >= 500 {
			tr.mu.Lock()
			defer tr.mu.Unlock()
			if tr.active {
				tr.http5xx = append(tr.http5xx, fmt.Sprintf("%d %s", resp.Status(), resp.URL()))
			}
		}
	})
	return tr
}

func (tr *navTracker) start() {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.jsErrs = nil
	tr.http5xx = nil
	tr.active = true
}

func (tr *navTracker) stop() ([]string, []string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.active = false
	return tr.jsErrs, tr.http5xx
}

func assertPageRenders(t *testing.T, page playwright.Page, tracker *navTracker, baseURL string, spec pageSpec, expectAuth bool) {
	t.Helper()
	tracker.start()
	resp, err := page.Goto(baseURL+spec.Path, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateDomcontentloaded,
	})
	jsErrs, http5xx := tracker.stop()
	require.NoError(t, err, "navigating to %s", spec.Path)
	require.NotNil(t, resp, "nil response for %s", spec.Path)

	allowed := spec.AllowedStatuses
	if len(allowed) == 0 {
		allowed = []int{200}
	}
	assert.Contains(t, allowed, resp.Status(), "unexpected HTTP status for %s", spec.Path)
	assert.Empty(t, jsErrs, "uncaught JS errors on %s: %v", spec.Path, jsErrs)
	assert.Empty(t, http5xx, "HTTP 5xx responses while loading %s: %v", spec.Path, http5xx)

	if expectAuth {
		curURL := page.URL()
		assert.NotContains(t, curURL, "/login", "authenticated page %s bounced to login (%s)", spec.Path, curURL)
	}

	content, err := page.Content()
	require.NoError(t, err, "reading content for %s", spec.Path)
	assert.NotEmpty(t, strings.TrimSpace(content), "empty body on %s", spec.Path)

	textToCheck := content
	if !spec.ExpectFragment {
		assert.True(t, strings.Contains(strings.ToLower(content), "<body"), "expected full HTML document on %s", spec.Path)
		bodyText, bodyErr := page.Locator("body").InnerText()
		require.NoError(t, bodyErr, "reading visible body text for %s", spec.Path)
		assert.NotEmpty(t, strings.TrimSpace(bodyText), "empty visible body text on %s", spec.Path)
		textToCheck = bodyText
	} else if bodyLoc := page.Locator("body"); bodyLoc != nil {
		if n, countErr := bodyLoc.Count(); countErr == nil && n > 0 {
			if bodyText, bodyErr := bodyLoc.InnerText(); bodyErr == nil && strings.TrimSpace(bodyText) != "" {
				textToCheck = bodyText
			}
		}
	}

	for _, bad := range []string{"Guru Meditation", "runtime error:", "Internal Server Error"} {
		assert.False(t, strings.Contains(textToCheck, bad), "error banner %q rendered on %s", bad, spec.Path)
	}
}

func firstMatchingHref(t *testing.T, page playwright.Page, selector string) string {
	t.Helper()
	loc := page.Locator(selector)
	n, err := loc.Count()
	if err != nil || n == 0 {
		return ""
	}
	href, err := loc.First().GetAttribute("href")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(href)
}

func TestAllAgentAdminAndCustomerPagesRender(t *testing.T) {
	t.Run("PublicAndAuthPages", func(t *testing.T) {
		browser := helpers.NewBrowserHelper(t)
		require.NoError(t, browser.Setup())
		defer browser.TearDown()
		tracker := attachNavTracker(browser.Page)

		for _, spec := range publicPageSpecs {
			assertPageRenders(t, browser.Page, tracker, browser.Config.BaseURL, spec, false)
		}
		// Unauthenticated /login/2fa and /customer/login/2fa should redirect cleanly without 5xx.
		for _, p := range []string{"/login/2fa", "/customer/login/2fa"} {
			assertPageRenders(t, browser.Page, tracker, browser.Config.BaseURL, pageSpec{Path: p, AllowedStatuses: []int{200}}, false)
		}
	})

	t.Run("AgentAndAdminPages", func(t *testing.T) {
		browser := helpers.NewBrowserHelper(t)
		require.NoError(t, browser.Setup())
		defer browser.TearDown()
		auth := helpers.NewAuthHelper(browser)
		require.NoError(t, auth.LoginAsAdmin())
		tracker := attachNavTracker(browser.Page)

		for _, spec := range agentPageSpecs {
			assertPageRenders(t, browser.Page, tracker, browser.Config.BaseURL, spec, true)
		}

		// Dynamic queue detail page (seeded Support queue ID 5).
		assertPageRenders(t, browser.Page, tracker, browser.Config.BaseURL, pageSpec{Path: "/queues/5"}, true)

		// Discover an existing ticket detail link from /tickets and render it.
		assertPageRenders(t, browser.Page, tracker, browser.Config.BaseURL, pageSpec{Path: "/tickets"}, true)
		if href := firstMatchingHref(t, browser.Page, "a[href^='/ticket/']:not([href^='/ticket/new'])"); href != "" {
			assertPageRenders(t, browser.Page, tracker, browser.Config.BaseURL, pageSpec{Path: href}, true)
		} else {
			t.Logf("No dynamic /ticket/:id link found on /tickets; skipping detail probe")
		}

		for _, spec := range adminPageSpecs {
			assertPageRenders(t, browser.Page, tracker, browser.Config.BaseURL, spec, true)
		}

		// Verify admin JSON endpoints also answer 200 without 5xx.
		for _, p := range []string{
			"/admin/debug/ticket-number",
			"/admin/debug/config-sources",
			"/admin/password-policy",
			"/admin/users/list",
			"/admin/customer-user-services/default",
		} {
			assertPageRenders(t, browser.Page, tracker, browser.Config.BaseURL, pageSpec{Path: p, ExpectFragment: true}, true)
		}
	})

	t.Run("CustomerPortalPages", func(t *testing.T) {
		browser := helpers.NewBrowserHelper(t)
		require.NoError(t, browser.Setup())
		defer browser.TearDown()
		auth := helpers.NewAuthHelper(browser)
		require.NoError(t, auth.LoginAsCustomer())
		tracker := attachNavTracker(browser.Page)

		for _, spec := range customerPageSpecs {
			assertPageRenders(t, browser.Page, tracker, browser.Config.BaseURL, spec, true)
		}

		// Discover a customer ticket detail link from /customer/tickets if present.
		assertPageRenders(t, browser.Page, tracker, browser.Config.BaseURL, pageSpec{Path: "/customer/tickets"}, true)
		if href := firstMatchingHref(t, browser.Page, "a[href^='/customer/tickets/']:not([href='/customer/tickets/new'])"); href != "" {
			assertPageRenders(t, browser.Page, tracker, browser.Config.BaseURL, pageSpec{Path: href}, true)
		} else {
			t.Logf("No dynamic /customer/tickets/:id link found for seeded customer")
		}
	})
}
