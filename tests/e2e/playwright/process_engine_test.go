//go:build e2e

package playwright

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/goatkit/goatflow/tests/e2e/helpers"
	"github.com/playwright-community/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProcessEnginePlaywright(t *testing.T) {
	browser := helpers.NewBrowserHelper(t)
	require.NoError(t, browser.Setup())
	defer browser.TearDown()

	auth := helpers.NewAuthHelper(browser)
	require.NoError(t, auth.LoginAsAdmin())

	sfx := fmt.Sprintf("E2E%d", time.Now().UnixNano()%1000000000)
	procID := "Process-" + sfx
	procName := "E2E Triage " + sfx
	actTriage := "Activity-Triage-" + sfx
	actApproval := "Activity-Approval-" + sfx
	actDone := "Activity-Done-" + sfx
	trApprove := "Transition-Approve-" + sfx
	trFastTrack := "Transition-FastTrack-" + sfx
	trComplete := "Transition-Complete-" + sfx

	// LIFO cleanup runs while browser.Page is still open.
	defer func() {
		_, _ = browser.Page.Evaluate(fmt.Sprintf(`fetch('/admin/api/processes/%s', {method:'DELETE', credentials:'same-origin'})`, procID))
	}()

	otrsYAML := fmt.Sprintf(`---
Activities:
  %s:
    EntityID: %s
    Name: Triage
    Config: {}
  %s:
    EntityID: %s
    Name: Approval
    Config: {}
  %s:
    EntityID: %s
    Name: Done
    Config: {}
Transitions:
  %s:
    EntityID: %s
    Name: Approve
    Config: {}
  %s:
    EntityID: %s
    Name: Fast-Track
    Config: {}
  %s:
    EntityID: %s
    Name: Complete
    Config: {}
Process:
  EntityID: %s
  Name: %s
  StateEntityID: S1
  Layout:
    %s:
      Left: '100'
      Top: '120'
  Config:
    Description: Playwright E2E process workflow
    StartActivity: %s
    Path:
      %s:
        %s:
          ActivityEntityID: %s
        %s:
          ActivityEntityID: %s
      %s:
        %s:
          ActivityEntityID: %s
`,
		actTriage, actTriage,
		actApproval, actApproval,
		actDone, actDone,
		trApprove, trApprove,
		trFastTrack, trFastTrack,
		trComplete, trComplete,
		procID, procName,
		actTriage,
		actTriage,
		actTriage, trApprove, actApproval,
		trFastTrack, actDone,
		actApproval, trComplete, actDone,
	)

	// 1. Navigate to /admin/processes/import and import the OTRS YAML workflow.
	tracker := attachNavTracker(browser.Page)
	tracker.start()
	resp, err := browser.Page.Goto(browser.Config.BaseURL+"/admin/processes/import", playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	jsErrs, http5xx := tracker.stop()
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusOK, resp.Status())
	assert.Empty(t, jsErrs, "JS errors on /admin/processes/import: %v", jsErrs)
	assert.Empty(t, http5xx, "HTTP 5xx on /admin/processes/import: %v", http5xx)

	require.NoError(t, browser.Page.Locator("#yaml_content").Fill(otrsYAML))
	require.NoError(t, browser.Page.Locator("#processImportForm button[type='submit']").Click())
	require.NoError(t, browser.Page.Locator("#processImportSuccess").WaitFor())

	// 2. Verify imported process renders in /admin/processes.
	tracker.start()
	resp, err = browser.Page.Goto(browser.Config.BaseURL+"/admin/processes", playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	jsErrs, http5xx = tracker.stop()
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusOK, resp.Status())
	assert.Empty(t, jsErrs, "JS errors on /admin/processes: %v", jsErrs)
	assert.Empty(t, http5xx, "HTTP 5xx on /admin/processes: %v", http5xx)
	require.NoError(t, browser.Page.Locator(fmt.Sprintf(`tr[data-process-id="%s"]`, procID)).WaitFor())

	// 3. Create an existing ticket via API to enroll into the process.
	createdTicketIDVal, err := browser.Page.Evaluate(fmt.Sprintf(`async () => {
		const resp = await fetch('/api/tickets', {
			method: 'POST',
			headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
			body: JSON.stringify({
				subject: 'Process E2E Ticket %s',
				title: 'Process E2E Ticket %s',
				queue_id: '1',
				priority_id: '3',
				state_id: '1',
				body: 'Playwright process test body',
				customer_email: 'process-e2e-%s@example.com',
				type_id: '1'
			})
		});
		if (!resp.ok) {
			throw new Error('create ticket failed: ' + resp.status + ' ' + await resp.text());
		}
		const payload = await resp.json();
		const data = (payload && payload.data) ? payload.data : payload;
		return String(data.id);
	}`, sfx, sfx, sfx))
	require.NoError(t, err)
	ticketID := fmt.Sprintf("%v", createdTicketIDVal)
	require.NotEmpty(t, ticketID)

	// 4. Open ticket detail and start the imported process.
	tracker.start()
	resp, err = browser.Page.Goto(browser.Config.BaseURL+"/ticket/"+ticketID, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	jsErrs, http5xx = tracker.stop()
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusOK, resp.Status())
	assert.Empty(t, jsErrs, "JS errors on /ticket/%s: %v", ticketID, jsErrs)
	assert.Empty(t, http5xx, "HTTP 5xx on /ticket/%s: %v", ticketID, http5xx)

	require.NoError(t, browser.Page.Locator("#ticket-process-card").WaitFor())
	_, err = browser.Page.Locator("#startProcessSelect").SelectOption(playwright.SelectOptionValues{Values: &[]string{procID}})
	require.NoError(t, err)

	// Starting reloads the page and moves ticket to Triage with Approve + Fast-Track buttons.
	require.NoError(t, browser.Page.Locator("#startProcessBtn").Click())
	activityLoc := browser.Page.Locator(`[data-testid="process-current-activity"]`)
	require.NoError(t, activityLoc.WaitFor())
	actText, err := activityLoc.TextContent()
	require.NoError(t, err)
	assert.Equal(t, "Triage", strings.TrimSpace(actText))

	approveBtn := browser.Page.Locator(fmt.Sprintf(`button[data-transition-id="%s"]`, trApprove))
	fastTrackBtn := browser.Page.Locator(fmt.Sprintf(`button[data-transition-id="%s"]`, trFastTrack))
	require.NoError(t, approveBtn.WaitFor())
	require.NoError(t, fastTrackBtn.WaitFor())

	// 5. Step via Approve -> Approval.
	require.NoError(t, approveBtn.Click())
	completeBtn := browser.Page.Locator(fmt.Sprintf(`button[data-transition-id="%s"]`, trComplete))
	require.NoError(t, completeBtn.WaitFor())
	actText, err = activityLoc.TextContent()
	require.NoError(t, err)
	assert.Equal(t, "Approval", strings.TrimSpace(actText))

	// 6. Step via Complete -> Done (completed).
	require.NoError(t, completeBtn.Click())
	require.NoError(t, browser.Page.Locator(`[data-testid="process-complete-badge"]`).WaitFor())
	actText, err = activityLoc.TextContent()
	require.NoError(t, err)
	assert.Equal(t, "Done", strings.TrimSpace(actText))

	// 7. Verify History tab shows ProcessStart and ProcessStep entries.
	require.NoError(t, browser.Page.Locator(`.tab-link[data-target="tab-history"]`).Click())
	historyFragment := browser.Page.Locator("#ticket-history-fragment")
	require.NoError(t, historyFragment.WaitFor())
	histText, err := historyFragment.TextContent()
	require.NoError(t, err)
	assert.Contains(t, histText, "ProcessStart")
	assert.Contains(t, histText, "ProcessStep")
}
