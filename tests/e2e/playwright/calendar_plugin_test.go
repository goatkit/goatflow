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

	calRow := browser.Page.Locator("#calendarList .gk-cal-row").Filter(playwright.LocatorFilterOptions{HasText: calName}).First()
	require.NoError(t, calRow.WaitFor())

	// Popover menu stays hidden until the user asks for options.
	menuVisible, err := browser.Page.Locator("#calActionMenu").IsVisible()
	require.NoError(t, err)
	assert.False(t, menuVisible, "calendar options popover must stay hidden at rest")

	// Clicking the calendar name toggles visibility off and back on.
	rowCheck := calRow.Locator(".gk-cal-check")
	checked, err := rowCheck.IsChecked()
	require.NoError(t, err)
	assert.True(t, checked, "newly created calendar should be checked")
	require.NoError(t, calRow.Locator(".gk-cal-name").Click())
	checked, err = rowCheck.IsChecked()
	require.NoError(t, err)
	assert.False(t, checked, "clicking calendar name should toggle visibility off")
	require.NoError(t, calRow.Locator(".gk-cal-name").Click())
	checked, err = rowCheck.IsChecked()
	require.NoError(t, err)
	assert.True(t, checked, "clicking calendar name again should toggle visibility on")

	// Open on-demand popover menu via the row kebab button, then open unified Settings modal.
	require.NoError(t, calRow.Hover())
	require.NoError(t, calRow.Locator(".gk-cal-more-btn").Click())
	require.NoError(t, browser.Page.Locator("#calActionMenu").WaitFor())
	require.NoError(t, browser.Page.Locator("#calMenuSettings").Click())
	require.NoError(t, browser.Page.Locator("#calIcalSection").WaitFor())

	// Capture subscription URL & ID for unauthenticated feed test + cleanup.
	subURL, err := browser.Page.Locator("#calSubURL").InputValue()
	require.NoError(t, err)
	require.Contains(t, subURL, "/api/plugins/calendar/ical/")
	require.NoError(t, browser.Page.Locator("#calCancelBtn").Click())

	parts := strings.Split(strings.TrimSpace(subURL), "/")
	require.GreaterOrEqual(t, len(parts), 3)
	calID := parts[len(parts)-2]
	// Registered via defer after `defer browser.TearDown()` so LIFO cleans up while browser.Page is open.
	defer func() {
		_, _ = browser.Page.Evaluate(fmt.Sprintf(`fetch('/api/plugins/calendar/calendars/%s', {method:'DELETE', credentials:'same-origin'})`, calID))
	}()

	// Create recurring appointment today with recurrence-end date via UI modal.
	todayStr := time.Now().Format("2006-01-02")
	untilCreate := time.Now().AddDate(0, 0, 21).Format("2006-01-02")
	untilEdit := time.Now().AddDate(0, 0, 28).Format("2006-01-02")
	require.NoError(t, browser.Page.Locator("#btnNewAppt").Click())
	require.NoError(t, browser.Page.Locator("#apptTitle").Fill(apptTitle))
	require.NoError(t, browser.Page.Locator("#apptStart").Fill(todayStr+"T10:00"))
	require.NoError(t, browser.Page.Locator("#apptEnd").Fill(todayStr+"T11:00"))
	_, err = browser.Page.Locator("#apptRecur").SelectOption(playwright.SelectOptionValues{Values: &[]string{"Weekly"}})
	require.NoError(t, err)
	require.NoError(t, browser.Page.Locator("#apptRecurCount").Fill("3"))
	require.NoError(t, browser.Page.Locator("#apptRecurUntil").Fill(untilCreate))
	require.NoError(t, browser.Page.Locator("#apptForm button[type='submit']").Click())

	apptEntry := browser.Page.Locator("#calendarGrid").Filter(playwright.LocatorFilterOptions{HasText: apptTitle})
	require.NoError(t, apptEntry.WaitFor())

	// Reopen appointment to verify recur_until persisted on create, edit it, and verify persistence on update.
	require.NoError(t, browser.Page.Locator("#calendarGrid button", playwright.PageLocatorOptions{HasText: apptTitle}).First().Click())
	require.NoError(t, browser.Page.Locator("#apptModal").WaitFor())
	gotUntil, err := browser.Page.Locator("#apptRecurUntil").InputValue()
	require.NoError(t, err)
	assert.Equal(t, untilCreate, gotUntil, "recur_until should persist after create")
	require.NoError(t, browser.Page.Locator("#apptRecurUntil").Fill(untilEdit))
	require.NoError(t, browser.Page.Locator("#apptForm button[type='submit']").Click())
	require.NoError(t, apptEntry.WaitFor())
	require.NoError(t, browser.Page.Locator("#calendarGrid button", playwright.PageLocatorOptions{HasText: apptTitle}).First().Click())
	require.NoError(t, browser.Page.Locator("#apptModal").WaitFor())
	gotUntil, err = browser.Page.Locator("#apptRecurUntil").InputValue()
	require.NoError(t, err)
	assert.Equal(t, untilEdit, gotUntil, "recur_until should persist after edit")
	require.NoError(t, browser.Page.Locator("#apptModal button[onclick='closeApptModal()']").First().Click())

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
