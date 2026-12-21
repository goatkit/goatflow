//go:build e2e

package playwright

import (
	"fmt"
	"net/http"
	"regexp"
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

func TestProcessActivityDialogsPlaywright(t *testing.T) {
	custBrowser := helpers.NewBrowserHelper(t)
	require.NoError(t, custBrowser.Setup())
	defer custBrowser.TearDown()

	adminBrowser := helpers.NewBrowserHelper(t)
	require.NoError(t, adminBrowser.Setup())
	defer adminBrowser.TearDown()

	custAuth := helpers.NewAuthHelper(custBrowser)
	require.NoError(t, custAuth.LoginAsCustomer())

	adminAuth := helpers.NewAuthHelper(adminBrowser)
	require.NoError(t, adminAuth.LoginAsAdmin())

	sfx := fmt.Sprintf("%d", time.Now().UnixNano()%1000000000)
	procID := "Process-Dlg-" + sfx
	procName := "E2E Dialog Flow " + sfx
	actAgent := "Activity-Triage-" + sfx
	actCust := "Activity-Confirm-" + sfx
	actDone := "Activity-Done-" + sfx
	dlgAgent := "ActivityDialog-Triage-" + sfx
	dlgCust := "ActivityDialog-Confirm-" + sfx
	trToCust := "Transition-ToCust-" + sfx
	trFinish := "Transition-Finish-" + sfx
	dfName := "DlgE2E" + sfx
	cfName := "dlg_e2e_" + sfx

	// 1. Customer creates an owned ticket via /customer/tickets/new
	custPage := custBrowser.Page
	require.NoError(t, custBrowser.NavigateTo("/customer/tickets/new"))
	initialTitle := "Initial Dialog Request " + sfx
	require.NoError(t, custPage.Locator("#title").Fill(initialTitle))
	editor := custPage.Locator("#messageEditor .ProseMirror")
	require.NoError(t, editor.Click())
	require.NoError(t, editor.PressSequentially("Need approval and customer confirmation "+sfx))
	require.NoError(t, custPage.Locator("form[action='/customer/tickets/create'] button[type='submit']").Click())
	require.NoError(t, custPage.WaitForURL(regexp.MustCompile(`/customer/tickets/\d+$`)))

	urlParts := strings.Split(strings.TrimRight(custPage.URL(), "/"), "/")
	ticketID := urlParts[len(urlParts)-1]
	require.NotEmpty(t, ticketID)

	// 2. Admin creates temporary OTRS dynamic field and GoatKit custom field
	adminPage := adminBrowser.Page
	dfIDRaw, err := adminPage.Evaluate(fmt.Sprintf(`async () => {
		const body = new URLSearchParams({
			name: '%s',
			label: 'Approval Ref %s',
			field_type: 'Text',
			object_type: 'Ticket',
			field_order: '99',
			valid_id: '1',
			auto_config: '1'
		});
		const resp = await fetch('/admin/api/dynamic-fields', {
			method: 'POST',
			headers: { 'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' },
			body: body.toString(),
			credentials: 'same-origin'
		});
		const payload = await resp.json();
		if (!resp.ok) { throw new Error('create df failed: ' + resp.status + ' ' + JSON.stringify(payload)); }
		return String(payload.id || (payload.data && payload.data.id) || '');
	}`, dfName, sfx))
	require.NoError(t, err)
	dfID := fmt.Sprintf("%v", dfIDRaw)

	cfIDRaw, err := adminPage.Evaluate(fmt.Sprintf(`async () => {
		const resp = await fetch('/api/v1/custom-fields/definitions', {
			method: 'POST',
			headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
			body: JSON.stringify({
				name: '%s',
				label: 'Hours Estimate %s',
				entity_type: 'ticket',
				field_type: 'integer',
				section: 'workflow',
				field_order: 10
			}),
			credentials: 'same-origin'
		});
		const payload = await resp.json();
		if (!resp.ok) { throw new Error('create cf failed: ' + resp.status + ' ' + JSON.stringify(payload)); }
		return String(payload.id || (payload.data && payload.data.id) || '');
	}`, cfName, sfx))
	require.NoError(t, err)
	cfID := fmt.Sprintf("%v", cfIDRaw)

	// LIFO cleanup registered AFTER defer adminBrowser.TearDown()
	defer func() {
		_, _ = adminPage.Evaluate(fmt.Sprintf(`fetch('/admin/api/processes/%s', {method:'DELETE', credentials:'same-origin'})`, procID))
		if dfID != "" {
			_, _ = adminPage.Evaluate(fmt.Sprintf(`fetch('/admin/api/dynamic-fields/%s', {method:'DELETE', credentials:'same-origin'})`, dfID))
		}
		if cfID != "" {
			_, _ = adminPage.Evaluate(fmt.Sprintf(`fetch('/api/v1/custom-fields/definitions/%s', {method:'DELETE', credentials:'same-origin'})`, cfID))
		}
	}()

	otrsYAML := fmt.Sprintf(`---
Activities:
  %s:
    EntityID: %s
    Name: Agent Triage
    Config:
      ActivityDialog:
        '1': %s
  %s:
    EntityID: %s
    Name: Customer Confirm
    Config:
      ActivityDialog:
        '1': %s
  %s:
    EntityID: %s
    Name: Done
    Config: {}
ActivityDialogs:
  %s:
    EntityID: %s
    Name: Triage Dialog
    Config:
      DescriptionShort: Complete triage
      SubmitButtonText: Submit Triage
      Interface:
        - AgentInterface
      FieldOrder:
        - Title
        - Priority
        - DynamicField_%s
        - CustomField_%s
        - Article
      Fields:
        Title:
          Display: '2'
        Priority:
          Display: '2'
        DynamicField_%s:
          Display: '2'
        CustomField_%s:
          Display: '2'
        Article:
          Display: '2'
          Config:
            IsVisibleForCustomer: 1
            CommunicationChannel: Internal
  %s:
    EntityID: %s
    Name: Confirm Workflow
    Config:
      DescriptionShort: Confirm resolution
      SubmitButtonText: Confirm Complete
      Interface:
        - CustomerInterface
      FieldOrder:
        - Article
      Fields:
        Article:
          Display: '2'
Transitions:
  %s:
    EntityID: %s
    Name: Send to Customer
  %s:
    EntityID: %s
    Name: Complete
Process:
  EntityID: %s
  Name: %s
  StateEntityID: S1
  Config:
    StartActivity: %s
    Path:
      %s:
        %s:
          ActivityEntityID: %s
      %s:
        %s:
          ActivityEntityID: %s
`,
		actAgent, actAgent, dlgAgent,
		actCust, actCust, dlgCust,
		actDone, actDone,
		dlgAgent, dlgAgent, dfName, cfName, dfName, cfName,
		dlgCust, dlgCust,
		trToCust, trToCust, trFinish, trFinish,
		procID, procName, actAgent,
		actAgent, trToCust, actCust,
		actCust, trFinish, actDone,
	)

	// 3. Admin imports the workflow YAML
	_, err = adminPage.Goto(adminBrowser.Config.BaseURL+"/admin/processes/import", playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	require.NoError(t, err)
	require.NoError(t, adminPage.Locator("#yaml_content").Fill(otrsYAML))
	require.NoError(t, adminPage.Locator("#processImportForm button[type='submit']").Click())
	require.NoError(t, adminPage.Locator("#processImportSuccess").WaitFor())

	// 4. Admin opens ticket detail, starts process, opens Agent Triage dialog
	_, err = adminPage.Goto(adminBrowser.Config.BaseURL+"/ticket/"+ticketID, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	require.NoError(t, err)
	require.NoError(t, adminPage.Locator("#ticket-process-card").WaitFor())
	_, err = adminPage.Locator("#startProcessSelect").SelectOption(playwright.SelectOptionValues{Values: &[]string{procID}})
	require.NoError(t, err)
	require.NoError(t, adminPage.Locator("#startProcessBtn").Click())

	dlgBtn := adminPage.Locator(fmt.Sprintf(`button[data-dialog-id="%s"]`, dlgAgent))
	require.NoError(t, dlgBtn.WaitFor())
	require.NoError(t, dlgBtn.Click())
	require.NoError(t, adminPage.Locator("#processDialogModal").WaitFor())
	require.NoError(t, adminPage.Locator(fmt.Sprintf(`#processDialogFields [name="DynamicField_%s"]`, dfName)).WaitFor())

	// Trigger validation error by clearing required Title & entering non-integer decimal in integer CustomField
	require.NoError(t, adminPage.Locator(`#processDialogFields [name="Title"]`).Fill(""))
	require.NoError(t, adminPage.Locator(fmt.Sprintf(`#processDialogFields [name="CustomField_%s"]`, cfName)).Fill("3.5"))
	require.NoError(t, adminPage.Locator("#processDialogSubmitBtn").Click())
	require.NoError(t, adminPage.Locator("#processDialogError").WaitFor())
	require.NoError(t, adminPage.Locator(`#processDialogFields [data-field-key="Title"] .process-field-error`).WaitFor())
	require.NoError(t, adminPage.Locator(fmt.Sprintf(`#processDialogFields [data-field-key="CustomField_%s"] .process-field-error`, cfName)).WaitFor())

	// Fill valid dialog values and submit -> auto-advances to Customer Confirm
	updatedTitle := "Dialog Updated Ticket " + sfx
	require.NoError(t, adminPage.Locator(`#processDialogFields [name="Title"]`).Fill(updatedTitle))
	require.NoError(t, adminPage.Locator(fmt.Sprintf(`#processDialogFields [name="DynamicField_%s"]`, dfName)).Fill("REF-" + sfx))
	require.NoError(t, adminPage.Locator(fmt.Sprintf(`#processDialogFields [name="CustomField_%s"]`, cfName)).Fill("12"))
	require.NoError(t, adminPage.Locator(`#processDialogFields [name="Article_body"]`).Fill("Agent triage dialog submitted."))
	require.NoError(t, adminPage.Locator("#processDialogSubmitBtn").Click())

	actLoc := adminPage.Locator(`[data-testid="process-current-activity"]`)
	require.NoError(t, actLoc.Filter(playwright.LocatorFilterOptions{HasText: "Customer Confirm"}).WaitFor())
	bodyText, err := adminPage.Locator("body").TextContent()
	require.NoError(t, err)
	assert.Contains(t, bodyText, updatedTitle)

	// 5. Customer opens /customer/tickets/<id>, tests validation & submits CustomerInterface dialog
	_, err = custPage.Goto(custBrowser.Config.BaseURL+"/customer/tickets/"+ticketID, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	require.NoError(t, err)
	require.NoError(t, custPage.Locator("#customer-process-card").WaitFor())

	custDlgBtn := custPage.Locator(fmt.Sprintf(`button[data-customer-dialog-id="%s"]`, dlgCust))
	require.NoError(t, custDlgBtn.WaitFor())
	require.NoError(t, custDlgBtn.Click())
	require.NoError(t, custPage.Locator("#customerProcessDialogModal").WaitFor())
	require.NoError(t, custPage.Locator(`#custDialogFields [name="Article_body"]`).WaitFor())

	// Submitting empty customer dialog triggers inline validation error
	require.NoError(t, custPage.Locator("#custDialogSubmitBtn").Click())
	require.NoError(t, custPage.Locator("#custDialogError").WaitFor())

	// Fill required article body and submit -> advances process to Done and shows customer reply
	custReply := "Customer confirmed resolution via dialog " + sfx
	require.NoError(t, custPage.Locator(`#custDialogFields [name="Article_body"]`).Fill(custReply))
	require.NoError(t, custPage.Locator("#custDialogSubmitBtn").Click())

	require.NoError(t, custPage.GetByText(custReply).First().WaitFor())
	cnt, err := custPage.Locator("#customer-process-card").Count()
	require.NoError(t, err)
	assert.Equal(t, 0, cnt, "completed process at Done should have no remaining customer dialogs")
}

func TestProcessTransitionsActionsAndPipelinePlaywright(t *testing.T) {
	browser := helpers.NewBrowserHelper(t)
	require.NoError(t, browser.Setup())
	defer browser.TearDown()

	auth := helpers.NewAuthHelper(browser)
	require.NoError(t, auth.LoginAsAdmin())

	sfx := fmt.Sprintf("%d", time.Now().UnixNano()%1000000000)
	procID := "Process-Pipe-" + sfx
	procName := "E2E Pipeline " + sfx
	stage1 := "Activity-Review-" + sfx
	stage2 := "Activity-Fulfill-" + sfx
	stage3 := "Activity-Done-" + sfx
	trAuto := "Transition-AutoApprove-" + sfx
	approvedTitle := "Approved Pipeline Ticket " + sfx
	actionNoteBody := "Transition action executed " + sfx

	// Registered after browser.TearDown() so LIFO cleanup executes while browser.Page is still open.
	defer func() {
		_, _ = browser.Page.Evaluate(fmt.Sprintf(`async () => {
			await fetch('/admin/api/processes/%s', { method: 'DELETE', credentials: 'same-origin' }).catch(() => {});
		}`, procID))
	}()

	// 1. Create a 3-stage pipeline via /api/v1/processes/pipelines
	_, err := browser.Page.Evaluate(fmt.Sprintf(`async () => {
		const resp = await fetch('/api/v1/processes/pipelines', {
			method: 'POST',
			headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
			credentials: 'same-origin',
			body: JSON.stringify({
				entity_id: '%s',
				name: '%s',
				description: 'Playwright pipeline E2E',
				state_entity_id: 'S1',
				overwrite: true,
				stages: [
					{
						id: '%s',
						name: 'Review',
						transitions: [
							{
								id: '%s',
								name: 'Auto Approve',
								target_stage_id: '%s',
								condition: {
									linking: 'and',
									fields: {
										PriorityID: { type: 'String', match: '4' }
									}
								},
								actions: [
									{
										name: 'Stamp Approved Title',
										module: 'TicketTitleSet',
										config: { Title: '%s' }
									},
									{
										name: 'Add Approval Note',
										module: 'TicketArticleCreate',
										config: {
											Subject: 'Pipeline Auto-Approved',
											Body: '%s',
											SenderType: 'agent',
											IsVisibleForCustomer: '0'
										}
									}
								]
							}
						]
					},
					{ id: '%s', name: 'Fulfillment' },
					{ id: '%s', name: 'Done' }
				]
			})
		});
		if (!resp.ok) {
			throw new Error('create pipeline failed: ' + resp.status + ' ' + await resp.text());
		}
		return await resp.json();
	}`, procID, procName, stage1, trAuto, stage2, approvedTitle, actionNoteBody, stage2, stage3))
	require.NoError(t, err)

	// 2. Create a ticket with priority_id=3 (normal)
	createdTicketIDVal, err := browser.Page.Evaluate(fmt.Sprintf(`async () => {
		const resp = await fetch('/api/tickets', {
			method: 'POST',
			headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
			credentials: 'same-origin',
			body: JSON.stringify({
				subject: 'Pipeline E2E Ticket %s',
				title: 'Pipeline E2E Ticket %s',
				queue_id: '1',
				priority_id: '3',
				state_id: '1',
				body: 'Initial pipeline E2E ticket body',
				customer_email: 'pipe-e2e-%s@example.com',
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

	// 3. Open /ticket/:id and enroll the ticket into the pipeline
	_, err = browser.Page.Goto(browser.Config.BaseURL+"/ticket/"+ticketID, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	require.NoError(t, err)
	require.NoError(t, browser.Page.Locator("#ticket-process-card").WaitFor())
	_, err = browser.Page.Locator("#startProcessSelect").SelectOption(playwright.SelectOptionValues{Values: &[]string{procID}})
	require.NoError(t, err)
	require.NoError(t, browser.Page.Locator("#startProcessBtn").Click())

	// 4. Verify pipeline progress bar and disabled unmet conditional transition button
	progressLoc := browser.Page.Locator(`[data-testid="process-pipeline-progress"]`)
	require.NoError(t, progressLoc.WaitFor())

	s1Status, err := browser.Page.Locator(fmt.Sprintf(`[data-testid="pipeline-stage-%s"]`, stage1)).GetAttribute("data-stage-status")
	require.NoError(t, err)
	assert.Equal(t, "current", s1Status)
	s2Status, err := browser.Page.Locator(fmt.Sprintf(`[data-testid="pipeline-stage-%s"]`, stage2)).GetAttribute("data-stage-status")
	require.NoError(t, err)
	assert.Equal(t, "pending", s2Status)
	s3Status, err := browser.Page.Locator(fmt.Sprintf(`[data-testid="pipeline-stage-%s"]`, stage3)).GetAttribute("data-stage-status")
	require.NoError(t, err)
	assert.Equal(t, "pending", s3Status)

	trBtn := browser.Page.Locator(fmt.Sprintf(`button[data-transition-id="%s"]`, trAuto))
	require.NoError(t, trBtn.WaitFor())
	condMatched, err := trBtn.GetAttribute("data-condition-matched")
	require.NoError(t, err)
	assert.Equal(t, "false", condMatched)
	isDisabled, err := trBtn.IsDisabled()
	require.NoError(t, err)
	assert.True(t, isDisabled, "unmet conditional transition button should be disabled")

	// 5. Update priority_id to 4 and evaluate transitions -> advances to Fulfillment & runs actions
	evalRaw, err := browser.Page.Evaluate(fmt.Sprintf(`async () => {
		const upResp = await fetch('/api/v1/tickets/%s', {
			method: 'PUT',
			headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
			credentials: 'same-origin',
			body: JSON.stringify({ priority_id: 4 })
		});
		if (!upResp.ok) {
			throw new Error('update priority failed: ' + upResp.status + ' ' + await upResp.text());
		}
		const evalResp = await fetch('/agent/tickets/%s/process/evaluate', {
			method: 'POST',
			headers: { 'Accept': 'application/json' },
			credentials: 'same-origin'
		});
		if (!evalResp.ok) {
			throw new Error('evaluate process failed: ' + evalResp.status + ' ' + await evalResp.text());
		}
		return await evalResp.json();
	}`, ticketID, ticketID))
	require.NoError(t, err)
	evalMap, ok := evalRaw.(map[string]any)
	require.True(t, ok)
	evaluation, ok := evalMap["evaluation"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, true, evaluation["stepped"])
	assert.Equal(t, trAuto, evaluation["transition_entity_id"])

	// 6. Reload ticket detail and verify stage advancement, updated title, and action note
	_, err = browser.Page.Goto(browser.Config.BaseURL+"/ticket/"+ticketID, playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	require.NoError(t, err)
	require.NoError(t, browser.Page.Locator(`[data-testid="process-current-activity"]`).Filter(playwright.LocatorFilterOptions{HasText: "Fulfillment"}).WaitFor())

	s1Status, err = browser.Page.Locator(fmt.Sprintf(`[data-testid="pipeline-stage-%s"]`, stage1)).GetAttribute("data-stage-status")
	require.NoError(t, err)
	assert.Equal(t, "completed", s1Status)
	s2Status, err = browser.Page.Locator(fmt.Sprintf(`[data-testid="pipeline-stage-%s"]`, stage2)).GetAttribute("data-stage-status")
	require.NoError(t, err)
	assert.Equal(t, "current", s2Status)

	bodyText, err := browser.Page.Locator("body").TextContent()
	require.NoError(t, err)
	assert.Contains(t, bodyText, approvedTitle)
	assert.Contains(t, bodyText, actionNoteBody)

	// 7. Verify /admin/processes links to pipeline board and the board renders ticket in stage 2
	tracker := attachNavTracker(browser.Page)
	tracker.start()
	resp, err := browser.Page.Goto(browser.Config.BaseURL+"/admin/processes", playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	jsErrs, http5xx := tracker.stop()
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusOK, resp.Status())
	assert.Empty(t, jsErrs)
	assert.Empty(t, http5xx)

	pipeLink := browser.Page.Locator(fmt.Sprintf(`a[href="/admin/processes/%s/pipeline"]`, procID))
	require.NoError(t, pipeLink.WaitFor())

	tracker.start()
	resp, err = browser.Page.Goto(browser.Config.BaseURL+"/admin/processes/"+procID+"/pipeline", playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	jsErrs, http5xx = tracker.stop()
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusOK, resp.Status())
	assert.Empty(t, jsErrs, "JS errors on pipeline board: %v", jsErrs)
	assert.Empty(t, http5xx, "HTTP 5xx on pipeline board: %v", http5xx)

	boardTitle, err := browser.Page.Locator(`[data-testid="pipeline-board-title"]`).TextContent()
	require.NoError(t, err)
	assert.Contains(t, boardTitle, procName)
	require.NoError(t, browser.Page.Locator(fmt.Sprintf(`[data-testid="pipeline-stage-column-%s"] [data-testid="pipeline-ticket-%s"]`, stage2, ticketID)).WaitFor())
}

func TestProcessSLAsAndTemplatesPlaywright(t *testing.T) {
	browser := helpers.NewBrowserHelper(t)
	require.NoError(t, browser.Setup())
	defer browser.TearDown()

	auth := helpers.NewAuthHelper(browser)
	require.NoError(t, auth.LoginAsAdmin())

	sfx := fmt.Sprintf("%d", time.Now().UnixNano()%1000000000)
	procID := "Process-SLAE2E-" + sfx
	procName := "E2E SLA Pipeline " + sfx
	stage1 := "Activity-SLA-Review-" + sfx
	stage2 := "Activity-SLA-Done-" + sfx
	tplID := "Template-SLAE2E-" + sfx
	tplName := "Onboarding Template " + sfx

	// Registered after browser.TearDown() so LIFO cleanup executes while browser.Page is still open.
	defer func() {
		_, _ = browser.Page.Evaluate(fmt.Sprintf(`async () => {
			await fetch('/admin/api/process-templates/%s', { method: 'DELETE', credentials: 'same-origin' }).catch(() => {});
			await fetch('/admin/api/processes/%s', { method: 'DELETE', credentials: 'same-origin' }).catch(() => {});
		}`, tplID, procID))
	}()

	// 1. Create active 2-stage pipeline
	_, err := browser.Page.Evaluate(fmt.Sprintf(`async () => {
		const resp = await fetch('/api/v1/processes/pipelines', {
			method: 'POST',
			headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
			credentials: 'same-origin',
			body: JSON.stringify({
				entity_id: '%s',
				name: '%s',
				state_entity_id: 'S1',
				overwrite: true,
				stages: [
					{ id: '%s', name: 'Review' },
					{ id: '%s', name: 'Done' }
				]
			})
		});
		if (!resp.ok) {
			throw new Error('create pipeline failed: ' + resp.status + ' ' + await resp.text());
		}
		return await resp.json();
	}`, procID, procName, stage1, stage2))
	require.NoError(t, err)

	// 2. Configure step SLA via /admin/processes/<procID>/sla and verify reload persistence
	tracker := attachNavTracker(browser.Page)
	tracker.start()
	resp, err := browser.Page.Goto(browser.Config.BaseURL+"/admin/processes/"+procID+"/sla", playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	jsErrs, http5xx := tracker.stop()
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusOK, resp.Status())
	assert.Empty(t, jsErrs)
	assert.Empty(t, http5xx)

	require.NoError(t, browser.Page.Locator(fmt.Sprintf(`input[name="deadline_%s"]`, stage1)).Fill("30"))
	require.NoError(t, browser.Page.Locator(fmt.Sprintf(`input[name="notify_%s"]`, stage1)).Fill("80"))
	require.NoError(t, browser.Page.Locator("#saveProcessSLAsBtn").Click())
	require.NoError(t, browser.Page.Locator("#processSLASuccess").WaitFor())

	_, err = browser.Page.Goto(browser.Config.BaseURL+"/admin/processes/"+procID+"/sla", playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	require.NoError(t, err)
	deadlineVal, err := browser.Page.Locator(fmt.Sprintf(`input[name="deadline_%s"]`, stage1)).InputValue()
	require.NoError(t, err)
	assert.Equal(t, "30", deadlineVal)
	notifyVal, err := browser.Page.Locator(fmt.Sprintf(`input[name="notify_%s"]`, stage1)).InputValue()
	require.NoError(t, err)
	assert.Equal(t, "80", notifyVal)

	// 3. Create a process ticket template on /admin/process-templates
	tracker.start()
	resp, err = browser.Page.Goto(browser.Config.BaseURL+"/admin/process-templates", playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	jsErrs, http5xx = tracker.stop()
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusOK, resp.Status())
	assert.Empty(t, jsErrs)
	assert.Empty(t, http5xx)

	require.NoError(t, browser.Page.Locator("#tplName").Fill(tplName))
	require.NoError(t, browser.Page.Locator("#tplEntityID").Fill(tplID))
	_, err = browser.Page.Locator("#tplProcessID").SelectOption(playwright.SelectOptionValues{Values: &[]string{procID}})
	require.NoError(t, err)
	require.NoError(t, browser.Page.Locator("#tplTicketTitle").Fill("Onboard {{employee}}"))
	require.NoError(t, browser.Page.Locator("#tplTicketBody").Fill("Welcome {{employee}} to GoatFlow"))
	_, err = browser.Page.Locator("#tplQueueID").SelectOption(playwright.SelectOptionValues{Values: &[]string{"1"}})
	require.NoError(t, err)
	_, err = browser.Page.Locator("#tplPriorityID").SelectOption(playwright.SelectOptionValues{Values: &[]string{"4"}})
	require.NoError(t, err)
	require.NoError(t, browser.Page.Locator("#saveProcessTemplateBtn").Click())

	rowLoc := browser.Page.Locator(fmt.Sprintf(`tr[data-template-id="%s"]`, tplID))
	require.NoError(t, rowLoc.WaitFor())

	// 4. Launch template with variable substitution -> redirects to created ticket
	require.NoError(t, browser.Page.Locator(fmt.Sprintf(`[data-testid="launch-template-%s"]`, tplID)).Click())
	require.NoError(t, browser.Page.Locator(`#launchTemplateVarsContainer [data-var-name="employee"]`).Fill("Ada Lovelace"))
	require.NoError(t, browser.Page.Locator("#launchTemplateSubmitBtn").Click())
	require.NoError(t, browser.Page.WaitForURL(regexp.MustCompile(`/ticket/\d+$`)))

	// 5. Verify pre-filled ticket, auto-started workflow, and active Step SLA badge
	require.NoError(t, browser.Page.Locator(`[data-testid="process-current-activity"]`).Filter(playwright.LocatorFilterOptions{HasText: "Review"}).WaitFor())
	slaLoc := browser.Page.Locator(`[data-testid="process-step-sla"]`)
	require.NoError(t, slaLoc.WaitFor())
	slaText, err := slaLoc.TextContent()
	require.NoError(t, err)
	assert.Contains(t, slaText, "(30m)")

	bodyText, err := browser.Page.Locator("body").TextContent()
	require.NoError(t, err)
	assert.Contains(t, bodyText, "Onboard Ada Lovelace")
	assert.Contains(t, bodyText, "Welcome Ada Lovelace to GoatFlow")
}
