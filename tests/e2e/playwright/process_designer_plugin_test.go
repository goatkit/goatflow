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

func TestProcessDesignerVisualCanvasPlaywright(t *testing.T) {
	browser := helpers.NewBrowserHelper(t)
	require.NoError(t, browser.Setup())
	defer browser.TearDown()

	auth := helpers.NewAuthHelper(browser)
	require.NoError(t, auth.LoginAsAdmin())

	sfx := fmt.Sprintf("pdv%d", time.Now().UnixNano()%100000000)
	act1ID := "Activity-Vis-Start-" + sfx
	act2ID := "Activity-Vis-Triage-" + sfx
	act3ID := "Activity-Vis-Done-" + sfx
	tr1ID := "Transition-Vis-1-" + sfx
	tr2ID := "Transition-Vis-2-" + sfx
	procID := "Process-Vis-" + sfx

	defer func() {
		_, _ = browser.Page.Evaluate(fmt.Sprintf(`async () => {
			await fetch('/api/plugins/process-designer/processes/%s', { method: 'DELETE', credentials: 'same-origin' }).catch(() => {});
			await fetch('/api/plugins/process-designer/activities/%s', { method: 'DELETE', credentials: 'same-origin' }).catch(() => {});
			await fetch('/api/plugins/process-designer/activities/%s', { method: 'DELETE', credentials: 'same-origin' }).catch(() => {});
			await fetch('/api/plugins/process-designer/activities/%s', { method: 'DELETE', credentials: 'same-origin' }).catch(() => {});
			await fetch('/api/plugins/process-designer/transitions/%s', { method: 'DELETE', credentials: 'same-origin' }).catch(() => {});
			await fetch('/api/plugins/process-designer/transitions/%s', { method: 'DELETE', credentials: 'same-origin' }).catch(() => {});
		}`, procID, act1ID, act2ID, act3ID, tr1ID, tr2ID))
	}()

	// Navigate first so same-origin session cookies apply to seeded API calls.
	tracker := attachNavTracker(browser.Page)
	tracker.start()
	resp, err := browser.Page.Goto(browser.Config.BaseURL+"/admin/process-designer", playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	jsErrs, http5xx := tracker.stop()
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusOK, resp.Status())
	assert.Empty(t, jsErrs)
	assert.Empty(t, http5xx)
	require.NoError(t, browser.Page.Locator(`[data-testid="process-designer-root"]`).WaitFor())

	// Seed 3 activities, 2 transitions, and initial 2-node process.
	seedRes, err := browser.Page.Evaluate(fmt.Sprintf(`async () => {
		const post = async (u, body) => {
			const r = await fetch(u, {
				method: 'POST',
				headers: {'Content-Type': 'application/json', 'Accept': 'application/json'},
				credentials: 'same-origin',
				body: JSON.stringify(body)
			});
			const d = await r.json();
			if (!r.ok || !d.success) throw new Error(u + ': ' + JSON.stringify(d));
			return d;
		};
		await post('/api/plugins/process-designer/activities', {entity_id: '%s', name: 'Start %s'});
		await post('/api/plugins/process-designer/activities', {entity_id: '%s', name: 'Triage %s'});
		await post('/api/plugins/process-designer/activities', {entity_id: '%s', name: 'Done %s'});
		await post('/api/plugins/process-designer/transitions', {entity_id: '%s', name: 'To Triage'});
		await post('/api/plugins/process-designer/transitions', {entity_id: '%s', name: 'To Done'});
		await post('/api/plugins/process-designer/processes', {
			entity_id: '%s',
			name: 'Visual Flow %s',
			state_entity_id: 'S1',
			start_activity: '%s',
			paths: [{from_activity: '%s', transition_entity_id: '%s', to_activity: '%s'}],
			layout: {
				'%s': {Left: 80, Top: 100},
				'%s': {Left: 380, Top: 100}
			}
		});
		return true;
	}`, act1ID, sfx, act2ID, sfx, act3ID, sfx, tr1ID, tr2ID, procID, sfx, act1ID, act1ID, tr1ID, act2ID, act1ID, act2ID))
	require.NoError(t, err)
	require.Equal(t, true, seedRes)

	// Reload onto the Visual Designer tab with the seeded process selected.
	tracker.start()
	resp, err = browser.Page.Goto(fmt.Sprintf("%s/admin/process-designer?tab=diagram&process=%s", browser.Config.BaseURL, procID), playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	jsErrs, http5xx = tracker.stop()
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusOK, resp.Status())
	assert.Empty(t, jsErrs)
	assert.Empty(t, http5xx)

	node1 := browser.Page.Locator(fmt.Sprintf(`[data-testid="diagram-node-%s"]`, act1ID))
	node2 := browser.Page.Locator(fmt.Sprintf(`[data-testid="diagram-node-%s"]`, act2ID))
	node3 := browser.Page.Locator(fmt.Sprintf(`[data-testid="diagram-node-%s"]`, act3ID))
	svg := browser.Page.Locator(`[data-testid="process-diagram-svg"]`)
	require.NoError(t, node1.WaitFor())
	require.NoError(t, node2.WaitFor())

	// 1. Drag Start node down and right with the mouse, verify dirty badge + undo/redo.
	n1Rect := node1.Locator("rect.pd-node-card")
	origX, err := n1Rect.GetAttribute("x")
	require.NoError(t, err)
	origY, err := n1Rect.GetAttribute("y")
	require.NoError(t, err)

	box1, err := node1.BoundingBox()
	require.NoError(t, err)
	require.NotNil(t, box1)
	require.NoError(t, browser.Page.Mouse().Move(box1.X+box1.Width/2, box1.Y+box1.Height/2))
	require.NoError(t, browser.Page.Mouse().Down())
	require.NoError(t, browser.Page.Mouse().Move(box1.X+box1.Width/2+80, box1.Y+box1.Height/2+120, playwright.MouseMoveOptions{Steps: playwright.Int(6)}))
	require.NoError(t, browser.Page.Mouse().Up())

	require.NoError(t, browser.Page.Locator(`[data-testid="diagram-dirty-badge"]`).WaitFor())
	movedX, err := n1Rect.GetAttribute("x")
	require.NoError(t, err)
	movedY, err := n1Rect.GetAttribute("y")
	require.NoError(t, err)
	assert.NotEqual(t, origY, movedY, "dragging node should change SVG y coordinate")

	// Undo restores original coordinate; Redo reapplies dragged coordinate.
	require.NoError(t, browser.Page.Locator(`[data-testid="diagram-undo-btn"]`).Click())
	undoneY, err := n1Rect.GetAttribute("y")
	require.NoError(t, err)
	assert.Equal(t, origY, undoneY)

	require.NoError(t, browser.Page.Locator(`[data-testid="diagram-redo-btn"]`).Click())
	redoneX, err := n1Rect.GetAttribute("x")
	require.NoError(t, err)
	redoneY, err := n1Rect.GetAttribute("y")
	require.NoError(t, err)
	assert.Equal(t, movedX, redoneX)
	assert.Equal(t, movedY, redoneY)
	_ = origX

	// 2. Drag Done activity from the Activity Palette onto the SVG canvas.
	paletteCard := browser.Page.Locator(fmt.Sprintf(`[data-testid="palette-activity-%s"]`, act3ID))
	require.NoError(t, paletteCard.WaitFor())
	svgBox, err := svg.BoundingBox()
	require.NoError(t, err)
	require.NotNil(t, svgBox)
	require.NoError(t, paletteCard.DragTo(svg, playwright.LocatorDragToOptions{
		TargetPosition: &playwright.Position{
			X: svgBox.Width * 0.78,
			Y: svgBox.Height * 0.45,
		},
	}))
	require.NoError(t, node3.WaitFor())

	// 3. Drag from Triage's connect handle to Done node to wire transition.
	handle2 := browser.Page.Locator(fmt.Sprintf(`[data-testid="diagram-connect-handle-%s"]`, act2ID))
	hBox, err := handle2.BoundingBox()
	require.NoError(t, err)
	box3, err := node3.BoundingBox()
	require.NoError(t, err)
	require.NoError(t, browser.Page.Mouse().Move(hBox.X+hBox.Width/2, hBox.Y+hBox.Height/2))
	require.NoError(t, browser.Page.Mouse().Down())
	require.NoError(t, browser.Page.Mouse().Move(box3.X+box3.Width/2, box3.Y+box3.Height/2, playwright.MouseMoveOptions{Steps: playwright.Int(8)}))
	require.NoError(t, browser.Page.Mouse().Up())

	require.NoError(t, browser.Page.Locator(`[data-testid="diagram-connect-panel"]`).WaitFor())
	_, err = browser.Page.Locator(`[data-testid="diagram-connect-transition"]`).SelectOption(playwright.SelectOptionValues{Values: &[]string{tr2ID}})
	require.NoError(t, err)
	require.NoError(t, browser.Page.Locator(`[data-testid="diagram-connect-confirm"]`).Click())

	edge2 := browser.Page.Locator(fmt.Sprintf(`[data-testid="diagram-edge-%s"]`, tr2ID))
	require.NoError(t, edge2.WaitFor())

	// 4. Save canvas, reload page, and confirm dragged position + 3 nodes + 2 edges persist.
	require.NoError(t, browser.Page.Locator(`[data-testid="diagram-save-btn"]`).Click())
	require.NoError(t, browser.Page.Locator(`[data-testid="diagram-dirty-badge"]`).WaitFor(playwright.LocatorWaitForOptions{
		State: playwright.WaitForSelectorStateHidden,
	}))

	tracker.start()
	resp, err = browser.Page.Goto(fmt.Sprintf("%s/admin/process-designer?tab=diagram&process=%s", browser.Config.BaseURL, procID), playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	jsErrs, http5xx = tracker.stop()
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusOK, resp.Status())
	assert.Empty(t, jsErrs)
	assert.Empty(t, http5xx)

	require.NoError(t, node1.WaitFor())
	require.NoError(t, node3.WaitFor())
	require.NoError(t, edge2.WaitFor())
	persistedX, err := node1.Locator("rect.pd-node-card").GetAttribute("x")
	require.NoError(t, err)
	persistedY, err := node1.Locator("rect.pd-node-card").GetAttribute("y")
	require.NoError(t, err)
	assert.Equal(t, redoneX, persistedX)
	assert.Equal(t, redoneY, persistedY)

	// 5. Remove the edge via inspector and save again.
	require.NoError(t, edge2.Click())
	require.NoError(t, browser.Page.Locator(`[data-testid="inspector-remove-edge-btn"]`).Click())
	require.NoError(t, edge2.WaitFor(playwright.LocatorWaitForOptions{
		State: playwright.WaitForSelectorStateDetached,
	}))
	require.NoError(t, browser.Page.Locator(`[data-testid="diagram-save-btn"]`).Click())
	require.NoError(t, browser.Page.Locator(`[data-testid="diagram-dirty-badge"]`).WaitFor(playwright.LocatorWaitForOptions{
		State: playwright.WaitForSelectorStateHidden,
	}))

	_, err = browser.Page.Goto(fmt.Sprintf("%s/admin/process-designer?tab=diagram&process=%s", browser.Config.BaseURL, procID), playwright.PageGotoOptions{
		WaitUntil: playwright.WaitUntilStateNetworkidle,
	})
	require.NoError(t, err)
	require.NoError(t, node1.WaitFor())
	cnt, err := browser.Page.Locator(fmt.Sprintf(`[data-testid="diagram-edge-%s"]`, tr2ID)).Count()
	require.NoError(t, err)
	assert.Equal(t, 0, cnt, "removed edge should stay deleted after saving canvas")
}
