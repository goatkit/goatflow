//go:build e2e

package playwright

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/goatkit/goatflow/tests/e2e/helpers"
	"github.com/playwright-community/playwright-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProcessDesignerPluginPlaywright(t *testing.T) {
	browser := helpers.NewBrowserHelper(t)
	require.NoError(t, browser.Setup())
	defer browser.TearDown()

	auth := helpers.NewAuthHelper(browser)
	require.NoError(t, auth.LoginAsAdmin())

	sfx := fmt.Sprintf("pde%d", time.Now().UnixNano()%100000000)
	dlgID := "ActivityDialog-E2E-" + sfx
	act1ID := "Activity-E2E-1-" + sfx
	act2ID := "Activity-E2E-2-" + sfx
	trID := "Transition-E2E-" + sfx
	actnID := "TransitionAction-E2E-" + sfx
	procID := "Process-E2E-" + sfx

	// LIFO cleanup after browser.TearDown() executes while browser.Page is open.
	defer func() {
		_, _ = browser.Page.Evaluate(fmt.Sprintf(`async () => {
			await fetch('/api/plugins/process-designer/processes/%s', { method: 'DELETE', credentials: 'same-origin' }).catch(() => {});
			await fetch('/api/plugins/process-designer/activities/%s', { method: 'DELETE', credentials: 'same-origin' }).catch(() => {});
			await fetch('/api/plugins/process-designer/activities/%s', { method: 'DELETE', credentials: 'same-origin' }).catch(() => {});
			await fetch('/api/plugins/process-designer/transitions/%s', { method: 'DELETE', credentials: 'same-origin' }).catch(() => {});
			await fetch('/api/plugins/process-designer/transition-actions/%s', { method: 'DELETE', credentials: 'same-origin' }).catch(() => {});
			await fetch('/api/plugins/process-designer/dialogs/%s', { method: 'DELETE', credentials: 'same-origin' }).catch(() => {});
		}`, procID, act1ID, act2ID, trID, actnID, dlgID))
	}()

	// 1. Verify /admin dashboard exposes the Process Designer plugin link.
	tracker := attachNavTracker(browser.Page)
	tracker.start()
	resp, err := browser.Page.Goto(browser.Config.BaseURL+"/admin", playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	jsErrs, http5xx := tracker.stop()
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusOK, resp.Status())
	assert.Empty(t, jsErrs)
	assert.Empty(t, http5xx)
	require.NoError(t, browser.Page.Locator("a[href='/admin/process-designer']").First().WaitFor())

	// 2. Navigate to /admin/process-designer.
	tracker.start()
	resp, err = browser.Page.Goto(browser.Config.BaseURL+"/admin/process-designer", playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	jsErrs, http5xx = tracker.stop()
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusOK, resp.Status())
	assert.Empty(t, jsErrs, "JS errors on /admin/process-designer: %v", jsErrs)
	assert.Empty(t, http5xx, "HTTP 5xx on /admin/process-designer: %v", http5xx)
	require.NoError(t, browser.Page.Locator(`[data-testid="process-designer-root"]`).WaitFor())

	// 3. Test form validation error on invalid regex in Transitions tab.
	require.NoError(t, browser.Page.Locator(`[data-testid="designer-tab-transitions"]`).Click())
	require.NoError(t, browser.Page.Locator("#pdTrEntityID").Fill(trID))
	require.NoError(t, browser.Page.Locator("#pdTrName").Fill("Auto Approve "+sfx))
	require.NoError(t, browser.Page.Locator("#pdAddCondRowBtn").Click())
	require.NoError(t, browser.Page.Locator("#pdTrConditionsBox .pd-cond-field").First().Fill("Title"))
	_, err = browser.Page.Locator("#pdTrConditionsBox .pd-cond-type").First().SelectOption(playwright.SelectOptionValues{Values: &[]string{"Regexp"}})
	require.NoError(t, err)
	require.NoError(t, browser.Page.Locator("#pdTrConditionsBox .pd-cond-match").First().Fill("[unclosed"))
	require.NoError(t, browser.Page.Locator(`[data-testid="pd-save-transition-btn"]`).Click())
	require.NoError(t, browser.Page.Locator(`[data-testid="transition-form-error"]`).WaitFor())
	errText, err := browser.Page.Locator(`[data-testid="transition-form-error"]`).TextContent()
	require.NoError(t, err)
	assert.Contains(t, errText, "Invalid regular expression")

	// Fix condition to valid PriorityID == 4 and save.
	require.NoError(t, browser.Page.Locator("#pdTrConditionsBox .pd-cond-field").First().Fill("PriorityID"))
	_, err = browser.Page.Locator("#pdTrConditionsBox .pd-cond-type").First().SelectOption(playwright.SelectOptionValues{Values: &[]string{"String"}})
	require.NoError(t, err)
	require.NoError(t, browser.Page.Locator("#pdTrConditionsBox .pd-cond-match").First().Fill("4"))
	require.NoError(t, browser.Page.Locator(`[data-testid="pd-save-transition-btn"]`).Click())
	require.NoError(t, browser.Page.Locator(fmt.Sprintf(`[data-testid="pd-transition-row-%s"]`, trID)).WaitFor())

	// 4. Create Activity Dialog.
	require.NoError(t, browser.Page.Locator(`[data-testid="designer-tab-dialogs"]`).Click())
	require.NoError(t, browser.Page.Locator("#pdDlgEntityID").Fill(dlgID))
	require.NoError(t, browser.Page.Locator("#pdDlgName").Fill("Intake Form "+sfx))
	require.NoError(t, browser.Page.Locator("#pdAddDialogFieldBtn").Click())
	require.NoError(t, browser.Page.Locator("#pdDlgFieldsBox .pd-df-key").First().Fill("Title"))
	require.NoError(t, browser.Page.Locator(`[data-testid="pd-save-dialog-btn"]`).Click())
	require.NoError(t, browser.Page.Locator(fmt.Sprintf(`[data-testid="pd-dialog-row-%s"]`, dlgID)).WaitFor())

	// 5. Create Transition Action.
	require.NoError(t, browser.Page.Locator(`[data-testid="designer-tab-actions"]`).Click())
	require.NoError(t, browser.Page.Locator("#pdActnEntityID").Fill(actnID))
	require.NoError(t, browser.Page.Locator("#pdActnName").Fill("Stamp Approved "+sfx))
	_, err = browser.Page.Locator("#pdActnModule").SelectOption(playwright.SelectOptionValues{Values: &[]string{"TicketTitleSet"}})
	require.NoError(t, err)
	require.NoError(t, browser.Page.Locator("#pdAddParamRowBtn").Click())
	require.NoError(t, browser.Page.Locator("#pdActnParamsBox .pd-param-key").First().Fill("Title"))
	require.NoError(t, browser.Page.Locator("#pdActnParamsBox .pd-param-val").First().Fill("Approved "+sfx))
	require.NoError(t, browser.Page.Locator(`[data-testid="pd-save-action-btn"]`).Click())
	require.NoError(t, browser.Page.Locator(fmt.Sprintf(`[data-testid="pd-action-row-%s"]`, actnID)).WaitFor())

	// 6. Create two Activities (Intake with dialog & 30m SLA, Resolved terminal).
	require.NoError(t, browser.Page.Locator(`[data-testid="designer-tab-activities"]`).Click())
	require.NoError(t, browser.Page.Locator("#pdActEntityID").Fill(act1ID))
	require.NoError(t, browser.Page.Locator("#pdActName").Fill("Review"))
	require.NoError(t, browser.Page.Locator(fmt.Sprintf(`#pdActDialogsBox input[value="%s"]`, dlgID)).Check())
	require.NoError(t, browser.Page.Locator("#pdActSLADeadline").Fill("30"))
	require.NoError(t, browser.Page.Locator(`[data-testid="pd-save-activity-btn"]`).Click())
	require.NoError(t, browser.Page.Locator(fmt.Sprintf(`[data-testid="pd-activity-row-%s"]`, act1ID)).WaitFor())

	require.NoError(t, browser.Page.Locator("#pdActEntityID").Fill(act2ID))
	require.NoError(t, browser.Page.Locator("#pdActName").Fill("Resolved"))
	require.NoError(t, browser.Page.Locator(`[data-testid="pd-save-activity-btn"]`).Click())
	require.NoError(t, browser.Page.Locator(fmt.Sprintf(`[data-testid="pd-activity-row-%s"]`, act2ID)).WaitFor())

	// 7. Create Process wiring Review -> Resolved.
	require.NoError(t, browser.Page.Locator(`[data-testid="designer-tab-processes"]`).Click())
	require.NoError(t, browser.Page.Locator("#pdProcEntityID").Fill(procID))
	require.NoError(t, browser.Page.Locator("#pdProcName").Fill("Designer Flow "+sfx))
	_, err = browser.Page.Locator("#pdProcStartAct").SelectOption(playwright.SelectOptionValues{Values: &[]string{act1ID}})
	require.NoError(t, err)
	require.NoError(t, browser.Page.Locator("#pdAddPathRowBtn").Click())
	_, err = browser.Page.Locator("#pdPathRows .pd-path-from").First().SelectOption(playwright.SelectOptionValues{Values: &[]string{act1ID}})
	require.NoError(t, err)
	_, err = browser.Page.Locator("#pdPathRows .pd-path-tr").First().SelectOption(playwright.SelectOptionValues{Values: &[]string{trID}})
	require.NoError(t, err)
	_, err = browser.Page.Locator("#pdPathRows .pd-path-to").First().SelectOption(playwright.SelectOptionValues{Values: &[]string{act2ID}})
	require.NoError(t, err)
	_, err = browser.Page.Locator("#pdPathRows .pd-path-actions").First().SelectOption(playwright.SelectOptionValues{Values: &[]string{actnID}})
	require.NoError(t, err)
	require.NoError(t, browser.Page.Locator(`[data-testid="pd-save-process-btn"]`).Click())
	require.NoError(t, browser.Page.Locator(fmt.Sprintf(`[data-testid="pd-process-row-%s"]`, procID)).WaitFor())

	// 8. Switch to Diagram tab, verify SVG nodes & edges render, and inspect node metadata.
	require.NoError(t, browser.Page.Locator(`[data-testid="designer-tab-diagram"]`).Click())
	_, err = browser.Page.Locator(`[data-testid="diagram-process-select"]`).SelectOption(playwright.SelectOptionValues{Values: &[]string{procID}})
	require.NoError(t, err)

	node1 := browser.Page.Locator(fmt.Sprintf(`[data-testid="diagram-node-%s"]`, act1ID))
	node2 := browser.Page.Locator(fmt.Sprintf(`[data-testid="diagram-node-%s"]`, act2ID))
	edge := browser.Page.Locator(fmt.Sprintf(`[data-testid="diagram-edge-%s"]`, trID))
	require.NoError(t, node1.WaitFor())
	require.NoError(t, node2.WaitFor())
	require.NoError(t, edge.WaitFor())

	node1Text, err := node1.TextContent()
	require.NoError(t, err)
	assert.Contains(t, node1Text, "START")
	assert.Contains(t, node1Text, "Review")
	node2Text, err := node2.TextContent()
	require.NoError(t, err)
	assert.Contains(t, node2Text, "END")
	assert.Contains(t, node2Text, "Resolved")

	require.NoError(t, node1.Click())
	inspText, err := browser.Page.Locator(`[data-testid="diagram-inspector"]`).TextContent()
	require.NoError(t, err)
	assert.Contains(t, inspText, "Review")
	assert.Contains(t, inspText, "30 min")
}
