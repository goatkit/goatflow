//go:build e2e

package playwright

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/goatkit/goatflow/tests/e2e/helpers"
	"github.com/playwright-community/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCalendarPluginPlaywright(t *testing.T) {
	browser := helpers.NewBrowserHelper(t)
	require.NoError(t, browser.Setup())
	defer browser.TearDown()

	auth := helpers.NewAuthHelper(browser)
	require.NoError(t, auth.LoginAsAdmin())

	tracker := attachNavTracker(browser.Page)
	tracker.start()
	resp, err := browser.Page.Goto(browser.Config.BaseURL+"/calendar", playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	jsErrs, http5xx := tracker.stop()
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusOK, resp.Status())
	assert.Empty(t, jsErrs, "uncaught JS errors on /calendar: %v", jsErrs)
	assert.Empty(t, http5xx, "HTTP 5xx on /calendar: %v", http5xx)

	// Calendar top navigation link is visible in the agent header.
	navLink := browser.Page.Locator("a[href='/calendar']").First()
	require.NoError(t, navLink.WaitFor())

	sfx := fmt.Sprintf("%d", time.Now().UnixNano())
	calName := "Playwright Cal " + sfx[len(sfx)-6:]
	apptTitle := "Release Sync " + sfx[len(sfx)-6:]

	// Create calendar via UI modal.
	tracker.start()
	require.NoError(t, browser.Page.Locator("#btnNewCalendar").Click())
	require.NoError(t, browser.Page.Locator("#calName").Fill(calName))
	require.NoError(t, browser.Page.Locator("#calendarForm button[type='submit']").Click())

	calRow := browser.Page.Locator("#calendarList").Filter(playwright.LocatorFilterOptions{HasText: calName})
	require.NoError(t, calRow.WaitFor())
	selHdr := browser.Page.Locator("#selCalTitle").Filter(playwright.LocatorFilterOptions{HasText: calName})
	require.NoError(t, selHdr.WaitFor())

	// Capture subscription URL & ID for unauthenticated feed test + cleanup.
	subURL, err := browser.Page.Locator("#selCalSubURL").InputValue()
	require.NoError(t, err)
	require.Contains(t, subURL, "/api/plugins/calendar/ical/")

	parts := strings.Split(strings.TrimSpace(subURL), "/")
	require.GreaterOrEqual(t, len(parts), 3)
	calID := parts[len(parts)-2]
	// Registered via defer after `defer browser.TearDown()` so LIFO cleans up while browser.Page is open.
	defer func() {
		_, _ = browser.Page.Evaluate(fmt.Sprintf(`fetch('/api/plugins/calendar/calendars/%s', {method:'DELETE', credentials:'same-origin'})`, calID))
	}()

	// Create recurring appointment today via UI modal.
	todayStr := time.Now().Format("2006-01-02")
	require.NoError(t, browser.Page.Locator("#btnNewAppt").Click())
	require.NoError(t, browser.Page.Locator("#apptTitle").Fill(apptTitle))
	require.NoError(t, browser.Page.Locator("#apptStart").Fill(todayStr+"T10:00"))
	require.NoError(t, browser.Page.Locator("#apptEnd").Fill(todayStr+"T11:00"))
	_, err = browser.Page.Locator("#apptRecur").SelectOption(playwright.SelectOptionValues{Values: &[]string{"Weekly"}})
	require.NoError(t, err)
	require.NoError(t, browser.Page.Locator("#apptRecurCount").Fill("3"))
	require.NoError(t, browser.Page.Locator("#apptForm button[type='submit']").Click())

	apptEntry := browser.Page.Locator("#calendarGrid").Filter(playwright.LocatorFilterOptions{HasText: apptTitle})
	require.NoError(t, apptEntry.WaitFor())

	// Switch Month -> Week -> Day views cleanly and confirm appointment remains rendered.
	for _, view := range []string{"week", "day", "month"} {
		require.NoError(t, browser.Page.Locator(fmt.Sprintf(".cal-view-btn[data-view='%s']", view)).Click())
		require.NoError(t, apptEntry.WaitFor())
	}

	jsErrs, http5xx = tracker.stop()
	assert.Empty(t, jsErrs, "uncaught JS errors during calendar interactions: %v", jsErrs)
	assert.Empty(t, http5xx, "HTTP 5xx during calendar interactions: %v", http5xx)

	// Public iCal subscription URL responds without auth cookies and includes the event + RRULE.
	httpRes, err := http.Get(subURL) //nolint:gosec,noctx // E2E probe against local test server
	require.NoError(t, err)
	defer httpRes.Body.Close()
	assert.Equal(t, http.StatusOK, httpRes.StatusCode)
	assert.Contains(t, httpRes.Header.Get("Content-Type"), "text/calendar")
	bodyBytes, err := io.ReadAll(httpRes.Body)
	require.NoError(t, err)
	body := string(bodyBytes)
	assert.Contains(t, body, "BEGIN:VCALENDAR")
	assert.Contains(t, body, "SUMMARY:"+apptTitle)
	assert.Contains(t, body, "RRULE:FREQ=WEEKLY")
}
