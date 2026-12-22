//go:build e2e

package helpers

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/goatkit/goatflow/tests/e2e/config"
	"github.com/playwright-community/playwright-go"
)

// BrowserHelper provides browser setup and teardown for tests
type BrowserHelper struct {
	Playwright *playwright.Playwright
	Browser    playwright.Browser
	Context    playwright.BrowserContext
	Page       playwright.Page
	Config     *config.TestConfig
	t          *testing.T
}

// stringPtr returns a pointer to the given string value.
func stringPtr(s string) *string { return &s }

// NewBrowserHelper creates a new browser helper instance. It fails the test
// immediately when the backend under test (BASE_URL) is unreachable.
func NewBrowserHelper(t *testing.T) *BrowserHelper {
	t.Helper()
	cfg := config.GetConfig()
	cfg.RequireReachable(t)
	return &BrowserHelper{
		Config: cfg,
		t:      t,
	}
}

// Setup initializes the browser and creates a new page
func (b *BrowserHelper) Setup() error {
	// Initialize Playwright
	var pw *playwright.Playwright
	var err error
	if os.Getenv("PLAYWRIGHT_PREINSTALLED") != "1" {
		if err = playwright.Install(); err != nil {
			return fmt.Errorf("could not install playwright browsers: %w", err)
		}
	}
	// First attempt
	pw, err = playwright.Run()
	if err != nil {
		// Fallback: attempt install driver explicitly then retry
		_ = playwright.Install()
		pw, err = playwright.Run()
		if err != nil {
			return fmt.Errorf("could not start playwright after retry (ensure driver version matches image): %w", err)
		}
	}
	b.Playwright = pw

	// Launch browser
	browser, err := pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{
		Headless: playwright.Bool(b.Config.Headless),
		SlowMo:   playwright.Float(float64(b.Config.SlowMo)),
	})
	if err != nil {
		return fmt.Errorf("could not launch browser: %w", err)
	}
	b.Browser = browser

	// Create context with viewport and other settings. Video is recorded only
	// when VIDEOS=true (Config.Videos).
	contextOpts := playwright.BrowserNewContextOptions{
		Viewport: &playwright.Size{
			Width:  1280,
			Height: 720,
		},
	}
	if b.Config.Videos {
		contextOpts.RecordVideo = &playwright.RecordVideo{
			Dir: stringPtr("./test-results/videos"),
		}
	}
	context, err := browser.NewContext(contextOpts)
	if err != nil {
		return fmt.Errorf("could not create context: %w", err)
	}
	b.Context = context

	// Create page
	page, err := context.NewPage()
	if err != nil {
		return fmt.Errorf("could not create page: %w", err)
	}
	b.Page = page

	// Coachmarks (onboarding tips) show a full-viewport backdrop
	// (#gk-coachmark-backdrop) that intercepts clicks. Every tip registered on
	// a page is recorded as dismissed in localStorage before GoatCoach.init()
	// runs, which is the state a user reaches by dismissing them.
	err = page.AddInitScript(playwright.Script{
		Content: playwright.String(`
			(function() {
				var coach;
				Object.defineProperty(window, 'GoatCoach', {
					configurable: true,
					get: function() { return coach; },
					set: function(value) {
						coach = value;
						if (!value || typeof value.register !== 'function') { return; }
						var register = value.register;
						value.register = function(tip) {
							var state = JSON.parse(localStorage.getItem('gk_coachmarks') || '{}');
							state[tip.id] = { dismissed: true, at: 0 };
							localStorage.setItem('gk_coachmarks', JSON.stringify(state));
							return register.call(value, tip);
						};
					}
				});
			})();
		`),
	})
	if err != nil {
		return fmt.Errorf("could not add init script: %w", err)
	}

	// Set default timeout
	page.SetDefaultTimeout(float64(b.Config.Timeout.Milliseconds()))

	return nil
}

// TearDown closes the browser and cleans up resources
func (b *BrowserHelper) TearDown() {
	// Take screenshot on failure
	if b.t.Failed() && b.Config.Screenshots && b.Page != nil {
		screenshotPath := fmt.Sprintf("./test-results/screenshots/%s_%d.png",
			b.t.Name(), time.Now().Unix())
		if _, err := b.Page.Screenshot(playwright.PageScreenshotOptions{
			Path: playwright.String(screenshotPath),
		}); err != nil {
			b.t.Logf("failure screenshot not saved: %v", err)
		}
	}

	// Close resources
	if b.Page != nil {
		if err := b.Page.Close(); err != nil {
			b.t.Logf("closing page: %v", err)
		}
	}
	if b.Context != nil {
		if err := b.Context.Close(); err != nil {
			b.t.Logf("closing browser context: %v", err)
		}
	}
	if b.Browser != nil {
		if err := b.Browser.Close(); err != nil {
			b.t.Logf("closing browser: %v", err)
		}
	}
	if b.Playwright != nil {
		if err := b.Playwright.Stop(); err != nil {
			b.t.Logf("stopping playwright: %v", err)
		}
	}
}

// NavigateTo navigates to a path relative to the base URL
func (b *BrowserHelper) NavigateTo(path string) error {
	url := b.Config.BaseURL + path
	_, err := b.Page.Goto(url)
	if err != nil && strings.Contains(err.Error(), "ERR_TOO_MANY_REDIRECTS") {
		return fmt.Errorf("redirect loop navigating to %s (check BASE_URL port / login redirect configuration): %w", url, err)
	}
	return err
}

// WaitForHTMX waits for HTMX requests to complete
func (b *BrowserHelper) WaitForHTMX() error {
	// Wait for htmx:afterRequest event or network idle
	return b.Page.WaitForLoadState(playwright.PageWaitForLoadStateOptions{
		State: playwright.LoadStateNetworkidle,
	})
}

// WaitForLoad waits for the main page load event.
func (b *BrowserHelper) WaitForLoad() error {
	return b.Page.WaitForLoadState(playwright.PageWaitForLoadStateOptions{
		State: playwright.LoadStateLoad,
	})
}
