package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/customfields"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/process"
)

func TestAPIProcessLifecycle(t *testing.T) {
	f := newAuthzFixture(t)
	suffix := fmt.Sprintf("API%d", time.Now().UnixNano()%1000000000)
	procID := "Process-" + suffix
	startActID := "Activity-Start-" + suffix
	doneActID := "Activity-Done-" + suffix
	transID := "Transition-Finish-" + suffix

	t.Cleanup(func() {
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_history WHERE ticket_id = ?`), f.ticketID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field_value WHERE object_id = ?`), f.ticketID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process WHERE entity_id = ?`), procID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_entity_sync WHERE entity_id LIKE ?`), "%"+suffix)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_activity WHERE entity_id LIKE ?`), "%"+suffix)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_transition WHERE entity_id LIKE ?`), "%"+suffix)
	})

	yamlBody := fmt.Sprintf(`---
Activities:
  %s:
    EntityID: %s
    Name: Intake %s
  %s:
    EntityID: %s
    Name: Completed %s
Transitions:
  %s:
    EntityID: %s
    Name: Finish Workflow
Process:
  EntityID: %s
  Name: API Test Process %s
  StateEntityID: S1
  Config:
    StartActivity: %s
    Path:
      %s:
        %s:
          ActivityEntityID: %s
`, startActID, startActID, suffix, doneActID, doneActID, suffix, transID, transID, procID, suffix, startActID, startActID, transID, doneActID)

	adminTok := testSessionToken(t, 1, "root@localhost", "root@localhost", "Admin", true, 0)
	sendAs := func(tok, method, target string, body []byte, contentType string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, bytes.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		return w
	}

	// Non-admin agent cannot import a process.
	importPayload, err := json.Marshal(map[string]any{"yaml": yamlBody})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/processes/import", bytes.NewReader(importPayload))
	req.Header.Set("Content-Type", "application/json")
	f.agent.apply(req)
	wDenied := httptest.NewRecorder()
	f.router.ServeHTTP(wDenied, req)
	assert.Equal(t, http.StatusForbidden, wDenied.Code)

	// Admin imports the OTRS YAML export.
	wImport := sendAs(adminTok, http.MethodPost, "/api/v1/processes/import", importPayload, "application/json")
	require.Equal(t, http.StatusOK, wImport.Code, wImport.Body.String())

	// List endpoint includes imported process.
	wList := sendAs(adminTok, http.MethodGet, "/api/v1/processes?active_only=true", nil, "")
	require.Equal(t, http.StatusOK, wList.Code)
	assert.Contains(t, wList.Body.String(), procID)

	// Get endpoint loads full definition graph.
	wGet := sendAs(adminTok, http.MethodGet, "/api/v1/processes/"+procID, nil, "")
	require.Equal(t, http.StatusOK, wGet.Code)
	assert.Contains(t, wGet.Body.String(), startActID)

	// Start process on existing ticket via API v1.
	startPayload, err := json.Marshal(map[string]any{"process_entity_id": procID})
	require.NoError(t, err)
	wStart := sendAs(adminTok, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/process/start", f.ticketID), startPayload, "application/json")
	require.Equal(t, http.StatusOK, wStart.Code, wStart.Body.String())

	var statusResp struct {
		Success bool                         `json:"success"`
		Data    *process.TicketProcessStatus `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wStart.Body.Bytes(), &statusResp))
	require.True(t, statusResp.Success)
	require.NotNil(t, statusResp.Data)
	assert.Equal(t, startActID, statusResp.Data.ActivityEntityID)
	require.Len(t, statusResp.Data.AvailableTransitions, 1)
	assert.Equal(t, transID, statusResp.Data.AvailableTransitions[0].TransitionEntityID)

	// Step process via API v1.
	stepPayload, err := json.Marshal(map[string]any{"transition_entity_id": transID})
	require.NoError(t, err)
	wStep := sendAs(adminTok, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/process/step", f.ticketID), stepPayload, "application/json")
	require.Equal(t, http.StatusOK, wStep.Code, wStep.Body.String())
	require.NoError(t, json.Unmarshal(wStep.Body.Bytes(), &statusResp))
	assert.Equal(t, doneActID, statusResp.Data.ActivityEntityID)
	assert.True(t, statusResp.Data.IsComplete)

	// Get ticket process status.
	wTicketGet := sendAs(adminTok, http.MethodGet, fmt.Sprintf("/api/v1/tickets/%d/process", f.ticketID), nil, "")
	require.Equal(t, http.StatusOK, wTicketGet.Code)
	assert.Contains(t, wTicketGet.Body.String(), doneActID)

	// Delete process definition.
	wDel := sendAs(adminTok, http.MethodDelete, "/api/v1/processes/"+procID, nil, "")
	require.Equal(t, http.StatusOK, wDel.Code, wDel.Body.String())

	// Form submission on /admin/processes/import also validates and creates/updates.
	formValues := url.Values{
		"yaml_content": {yamlBody},
		"dry_run":      {"1"},
	}
	formReq := httptest.NewRequest(http.MethodPost, "/admin/processes/import", strings.NewReader(formValues.Encode()))
	formReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	formReq.Header.Set("Authorization", "Bearer "+adminTok)
	formReq.Header.Set("Accept", "application/json")
	wForm := httptest.NewRecorder()
	f.router.ServeHTTP(wForm, formReq)
	require.Equal(t, http.StatusOK, wForm.Code, wForm.Body.String())
	assert.Contains(t, wForm.Body.String(), procID)
}

func TestAPIProcessDialogLifecycle(t *testing.T) {
	f := newAuthzFixture(t)
	suffix := fmt.Sprintf("dlg%d", time.Now().UnixNano()%100000000)
	procID := "Process-" + suffix
	startActID := "Activity-Triage-" + suffix
	custActID := "Activity-Customer-" + suffix
	doneActID := "Activity-Done-" + suffix
	agentDlgID := "ActivityDialog-Agent-" + suffix
	custDlgID := "ActivityDialog-Cust-" + suffix
	trToCust := "Transition-ToCust-" + suffix
	trFinish := "Transition-Finish-" + suffix
	dfName := "DlgDF" + suffix
	cfName := "dlg_cf_" + suffix

	// Create temporary dynamic field & custom field
	_, err := f.db.Exec(database.ConvertPlaceholders(`
		INSERT INTO dynamic_field (
			internal_field, name, label, field_order, field_type, object_type, config, valid_id,
			create_time, create_by, change_time, change_by
		) VALUES (0, ?, ?, 99, 'Text', 'Ticket', ?, 1, NOW(), 1, NOW(), 1)
	`), dfName, "Code "+suffix, []byte("MaxLength: 20\n"))
	require.NoError(t, err)
	var dfID int
	require.NoError(t, f.db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM dynamic_field WHERE name = ?`), dfName).Scan(&dfID))

	cfRepo := customfields.NewRepositoryWithDB(f.db)
	cfID, err := cfRepo.CreateDef(&customfields.FieldDef{
		Name:       cfName,
		Label:      "Hours " + suffix,
		EntityType: customfields.EntityTicket,
		FieldType:  customfields.FieldInteger,
		OwnerType:  customfields.OwnerAdmin,
		Section:    "workflow",
		FieldOrder: 10,
		ValidID:    1,
	}, 1)
	require.NoError(t, err)

	// Create customer-owned ticket for customer portal dialog test.
	ownerCustLogin := "dlg-cust-" + suffix + "@example.com"
	otherCustLogin := "dlg-other-" + suffix + "@example.com"
	ownerCustID := custAttInsertCustomer(t, f.db, ownerCustLogin)
	otherCustID := custAttInsertCustomer(t, f.db, otherCustLogin)
	custTicketID := custAttInsertTicket(t, f.db, "DLG"+suffix, ownerCustLogin)

	t.Cleanup(func() {
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`), custTicketID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM article WHERE ticket_id = ?`), custTicketID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_history WHERE ticket_id = ?`), custTicketID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field_value WHERE field_id = ? OR object_id = ?`), dfID, custTicketID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field WHERE id = ?`), dfID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM gk_custom_field_value WHERE field_id = ?`), cfID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM gk_custom_field_def WHERE id = ?`), cfID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket WHERE id = ?`), custTicketID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process WHERE entity_id = ?`), procID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_entity_sync WHERE entity_id LIKE ?`), "%"+suffix)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_activity WHERE entity_id LIKE ?`), "%"+suffix)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_activity_dialog WHERE entity_id LIKE ?`), "%"+suffix)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_transition WHERE entity_id LIKE ?`), "%"+suffix)
	})

	yamlBody := fmt.Sprintf(`---
Activities:
  %s:
    EntityID: %s
    Name: Agent Step
    Config:
      ActivityDialog:
        '1': %s
  %s:
    EntityID: %s
    Name: Customer Step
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
    Name: Agent Dialog
    Config:
      Interface:
        - AgentInterface
      FieldOrder:
        - Title
        - DynamicField_%s
        - CustomField_%s
        - Article
      Fields:
        Title:
          Display: '2'
        DynamicField_%s:
          Display: '2'
        CustomField_%s:
          Display: '2'
        Article:
          Display: '2'
  %s:
    EntityID: %s
    Name: Customer Dialog
    Config:
      Interface:
        - CustomerInterface
      FieldOrder:
        - Article
        - DynamicField_%s
      Fields:
        Article:
          Display: '2'
        DynamicField_%s:
          Display: '1'
Transitions:
  %s:
    EntityID: %s
    Name: To Customer
  %s:
    EntityID: %s
    Name: Finish
Process:
  EntityID: %s
  Name: Dialog API Workflow %s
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
		startActID, startActID, agentDlgID,
		custActID, custActID, custDlgID,
		doneActID, doneActID,
		agentDlgID, agentDlgID, dfName, cfName, dfName, cfName,
		custDlgID, custDlgID, dfName, dfName,
		trToCust, trToCust, trFinish, trFinish,
		procID, suffix, startActID,
		startActID, trToCust, custActID,
		custActID, trFinish, doneActID,
	)

	adminTok := testSessionToken(t, 1, "root@localhost", "root@localhost", "Admin", true, 0)
	ownerTok := testSessionToken(t, uint(ownerCustID), ownerCustLogin, ownerCustLogin, "Customer", false, 0)
	otherTok := testSessionToken(t, uint(otherCustID), otherCustLogin, otherCustLogin, "Customer", false, 0)

	sendTok := func(tok, method, target string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, mErr := json.Marshal(body)
			require.NoError(t, mErr)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, target, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		return w
	}

	// 1. Import & start process on customer-owned ticket.
	wImp := sendTok(adminTok, http.MethodPost, "/api/v1/processes/import", map[string]any{"yaml": yamlBody})
	require.Equal(t, http.StatusOK, wImp.Code, wImp.Body.String())

	wStart := sendTok(adminTok, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/process/start", custTicketID), map[string]any{"process_entity_id": procID})
	require.Equal(t, http.StatusOK, wStart.Code, wStart.Body.String())

	// 2. Agent fetches dialog spec via API v1.
	wGetDlg := sendTok(adminTok, http.MethodGet, fmt.Sprintf("/api/v1/tickets/%d/process/dialogs/%s", custTicketID, agentDlgID), nil)
	require.Equal(t, http.StatusOK, wGetDlg.Code, wGetDlg.Body.String())
	assert.Contains(t, wGetDlg.Body.String(), "DynamicField_"+dfName)
	assert.Contains(t, wGetDlg.Body.String(), "CustomField_"+cfName)

	// 3. Invalid submission fails with 422 and field_errors.
	wInvalid := sendTok(adminTok, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/process/dialogs/%s", custTicketID, agentDlgID), map[string]any{
		"values": map[string]any{
			"Title":                  "",
			"CustomField_" + cfName:  "bad-int",
		},
	})
	require.Equal(t, http.StatusUnprocessableEntity, wInvalid.Code, wInvalid.Body.String())
	assert.Contains(t, wInvalid.Body.String(), "field_errors")

	// 4. Valid agent submission advances to Customer Step.
	wValid := sendTok(adminTok, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/process/dialogs/%s", custTicketID, agentDlgID), map[string]any{
		"values": map[string]any{
			"Title":                  "Updated Via Dialog",
			"DynamicField_" + dfName: "OK-1",
			"CustomField_" + cfName:  "8",
			"Article":                map[string]any{"subject": "Triage", "body": "Ready for customer"},
		},
	})
	require.Equal(t, http.StatusOK, wValid.Code, wValid.Body.String())
	assert.Contains(t, wValid.Body.String(), custActID)

	// 5. Non-owner customer is denied (403).
	wOther := sendTok(otherTok, http.MethodGet, fmt.Sprintf("/customer/tickets/%d/process/dialogs/%s", custTicketID, custDlgID), nil)
	assert.Equal(t, http.StatusForbidden, wOther.Code)

	// 6. Owning customer cannot open agent-only dialog (403/404).
	wCustAgent := sendTok(ownerTok, http.MethodGet, fmt.Sprintf("/customer/tickets/%d/process/dialogs/%s", custTicketID, agentDlgID), nil)
	assert.Equal(t, http.StatusNotFound, wCustAgent.Code)

	// 7. Owning customer opens and submits CustomerInterface dialog -> reaches Done.
	wCustGet := sendTok(ownerTok, http.MethodGet, fmt.Sprintf("/customer/tickets/%d/process/dialogs/%s", custTicketID, custDlgID), nil)
	require.Equal(t, http.StatusOK, wCustGet.Code, wCustGet.Body.String())

	wCustPost := sendTok(ownerTok, http.MethodPost, fmt.Sprintf("/customer/tickets/%d/process/dialogs/%s", custTicketID, custDlgID), map[string]any{
		"values": map[string]any{
			"Article": "Looks good, please close.",
		},
	})
	require.Equal(t, http.StatusOK, wCustPost.Code, wCustPost.Body.String())
	assert.Contains(t, wCustPost.Body.String(), doneActID)
}

func TestAPIProcessTransitionsActionsAndPipeline(t *testing.T) {
	f := newAuthzFixture(t)
	suffix := fmt.Sprintf("pp%d", time.Now().UnixNano()%100000000)
	procID := "Process-APIPipe-" + suffix

	t.Cleanup(func() {
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`), f.ticketID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM article WHERE ticket_id = ?`), f.ticketID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_history WHERE ticket_id = ?`), f.ticketID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field_value WHERE object_id = ?`), f.ticketID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process_preferences WHERE process_entity_id = ?`), procID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process WHERE entity_id = ?`), procID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_entity_sync WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_activity WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_transition WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_transition_action WHERE entity_id LIKE ?`), "%"+suffix+"%")
	})

	adminTok := testSessionToken(t, 1, "root@localhost", "root@localhost", "Admin", true, 0)
	sendJSON := func(method, target string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, err := json.Marshal(body)
			require.NoError(t, err)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, target, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer "+adminTok)
		req.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		return w
	}

	pipePayload := process.PipelineCreateRequest{
		EntityID: procID,
		Name:     "API Pipeline " + suffix,
		Stages: []process.PipelineStageInput{
			{
				ID:   "Stage-1-" + suffix,
				Name: "Intake",
				Transitions: []process.PipelineTransitionInput{
					{
						ID:            "Tr-Cond-" + suffix,
						Name:          "High Priority Fast-Track",
						TargetStageID: "Stage-2-" + suffix,
						Condition: &process.PipelineConditionInput{
							Linking: "and",
							Fields: map[string]process.PipelineFieldMatch{
								"Priority": {Type: "String", Match: "4"},
							},
						},
						Actions: []process.PipelineActionInput{
							{
								Name:   "Set Title",
								Module: "TicketTitleSet",
								Config: map[string]any{"Title": "Escalated Pipeline Ticket " + suffix},
							},
						},
					},
				},
			},
			{
				ID:   "Stage-2-" + suffix,
				Name: "Escalated",
			},
			{
				ID:   "Stage-3-" + suffix,
				Name: "Done",
			},
		},
	}

	// Create pipeline via API.
	wCreate := sendJSON(http.MethodPost, "/api/v1/processes/pipelines", pipePayload)
	require.Equal(t, http.StatusOK, wCreate.Code, wCreate.Body.String())

	// Start pipeline on fixture ticket (priority is not 4).
	_, err := f.db.Exec(database.ConvertPlaceholders(`UPDATE ticket SET ticket_priority_id = 3 WHERE id = ?`), f.ticketID)
	require.NoError(t, err)
	wStart := sendJSON(http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/process/start", f.ticketID), map[string]any{"process_entity_id": procID})
	require.Equal(t, http.StatusOK, wStart.Code, wStart.Body.String())

	// Manual step on unmet condition returns 409 Conflict.
	wBlocked := sendJSON(http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/process/step", f.ticketID), map[string]any{"transition_entity_id": "Tr-Cond-" + suffix})
	assert.Equal(t, http.StatusConflict, wBlocked.Code)

	// Set priority to 4 and evaluate -> advances and executes TicketTitleSet action.
	_, err = f.db.Exec(database.ConvertPlaceholders(`UPDATE ticket SET ticket_priority_id = 4 WHERE id = ?`), f.ticketID)
	require.NoError(t, err)
	wEval := sendJSON(http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/process/evaluate", f.ticketID), nil)
	require.Equal(t, http.StatusOK, wEval.Code, wEval.Body.String())
	assert.Contains(t, wEval.Body.String(), "Stage-2-"+suffix)

	var updatedTitle string
	require.NoError(t, f.db.QueryRow(database.ConvertPlaceholders(`SELECT title FROM ticket WHERE id = ?`), f.ticketID).Scan(&updatedTitle))
	assert.Equal(t, "Escalated Pipeline Ticket "+suffix, updatedTitle)

	// Ticket pipeline progress endpoint reports stage completion.
	wProg := sendJSON(http.MethodGet, fmt.Sprintf("/api/v1/tickets/%d/process/pipeline", f.ticketID), nil)
	require.Equal(t, http.StatusOK, wProg.Code, wProg.Body.String())
	assert.Contains(t, wProg.Body.String(), `"percent_complete":33`)

	// Process pipeline board groups ticket into Stage-2.
	wBoard := sendJSON(http.MethodGet, "/api/v1/processes/"+procID+"/pipeline", nil)
	require.Equal(t, http.StatusOK, wBoard.Code, wBoard.Body.String())
	assert.Contains(t, wBoard.Body.String(), `"total_tickets":1`)
}

func TestAPIProcessSLAsAndTemplates(t *testing.T) {
	f := newAuthzFixture(t)
	suffix := fmt.Sprintf("st%d", time.Now().UnixNano()%100000000)

	var tmplTableCount int
	if err := f.db.QueryRow(database.ConvertPlaceholders(`
		SELECT COUNT(*) FROM information_schema.tables WHERE table_name = 'pm_process_template'
	`)).Scan(&tmplTableCount); err != nil || tmplTableCount == 0 {
		t.Skipf("pm_process_template table not found (count=%d, err=%v)", tmplTableCount, err)
	}

	adminTok := testSessionToken(t, 1, "root@localhost", "root@localhost", "Admin", true, 0)
	sendJSON := func(method, path string, payload any) *httptest.ResponseRecorder {
		var bodyReader *bytes.Reader
		if payload != nil {
			b, err := json.Marshal(payload)
			require.NoError(t, err)
			bodyReader = bytes.NewReader(b)
		} else {
			bodyReader = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, bodyReader)
		req.Header.Set("Authorization", "Bearer "+adminTok)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		return w
	}

	procID := "Process-APISLA-" + suffix
	stage1 := "Activity-APISLA-1-" + suffix
	stage2 := "Activity-APISLA-2-" + suffix
	tplID := "Template-API-" + suffix
	var createdTicketID int

	t.Cleanup(func() {
		if createdTicketID > 0 {
			_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field_value WHERE object_id = ?`), createdTicketID)
			_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_history WHERE ticket_id = ?`), createdTicketID)
			_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`), createdTicketID)
			_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM article WHERE ticket_id = ?`), createdTicketID)
			_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket WHERE id = ?`), createdTicketID)
		}
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process_template WHERE entity_id = ?`), tplID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process_preferences WHERE process_entity_id = ?`), procID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process WHERE entity_id = ?`), procID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_entity_sync WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_activity WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_transition WHERE entity_id LIKE ?`), "%"+suffix+"%")
	})

	wPipe := sendJSON(http.MethodPost, "/api/v1/processes/pipelines", map[string]any{
		"entity_id":       procID,
		"name":            "API SLA Pipeline " + suffix,
		"state_entity_id": "S1",
		"stages": []map[string]any{
			{
				"id":   stage1,
				"name": "Review",
				"sla": map[string]any{
					"deadline_minutes": 15,
					"notify_percent":   50,
				},
			},
			{"id": stage2, "name": "Done"},
		},
	})
	require.Equal(t, http.StatusOK, wPipe.Code, wPipe.Body.String())

	// Get and update per-step SLAs.
	wGetSLA := sendJSON(http.MethodGet, "/api/v1/processes/"+procID+"/sla", nil)
	require.Equal(t, http.StatusOK, wGetSLA.Code, wGetSLA.Body.String())
	assert.Contains(t, wGetSLA.Body.String(), `"deadline_minutes":15`)

	wPutSLA := sendJSON(http.MethodPut, "/api/v1/processes/"+procID+"/sla", map[string]any{
		"steps": map[string]any{
			stage1: map[string]any{
				"deadline_minutes": 40,
				"notify_percent":   75,
			},
		},
	})
	require.Equal(t, http.StatusOK, wPutSLA.Code, wPutSLA.Body.String())
	assert.Contains(t, wPutSLA.Body.String(), `"deadline_minutes":40`)

	// Create, list, get, update, instantiate, and delete process template.
	wCreateTpl := sendJSON(http.MethodPost, "/api/v1/process-templates", map[string]any{
		"entity_id":         tplID,
		"process_entity_id": procID,
		"name":              "Onboarding " + suffix,
		"description":       "API template",
		"config": map[string]any{
			"title":       "Setup {{employee}}",
			"body":        "Prepare workstation for {{employee}}.",
			"queue_id":    1,
			"priority_id": 4,
			"auto_start":  true,
		},
	})
	require.Equal(t, http.StatusOK, wCreateTpl.Code, wCreateTpl.Body.String())
	assert.Contains(t, wCreateTpl.Body.String(), `"placeholders":["employee"]`)

	wListTpl := sendJSON(http.MethodGet, "/api/v1/process-templates?process_entity_id="+procID, nil)
	require.Equal(t, http.StatusOK, wListTpl.Code, wListTpl.Body.String())
	assert.Contains(t, wListTpl.Body.String(), tplID)

	wGetTpl := sendJSON(http.MethodGet, "/api/v1/process-templates/"+tplID, nil)
	require.Equal(t, http.StatusOK, wGetTpl.Code, wGetTpl.Body.String())

	wUpdTpl := sendJSON(http.MethodPut, "/api/v1/process-templates/"+tplID, map[string]any{
		"process_entity_id": procID,
		"name":              "Onboarding " + suffix,
		"description":       "Updated API template",
		"config": map[string]any{
			"title":       "Setup {{employee}}",
			"body":        "Prepare workstation for {{employee}}.",
			"queue_id":    1,
			"priority_id": 4,
			"auto_start":  true,
		},
	})
	require.Equal(t, http.StatusOK, wUpdTpl.Code, wUpdTpl.Body.String())
	assert.Contains(t, wUpdTpl.Body.String(), "Updated API template")

	wInst := sendJSON(http.MethodPost, "/api/v1/process-templates/"+tplID+"/instantiate", map[string]any{
		"variables": map[string]string{"employee": "Alan Turing"},
	})
	require.Equal(t, http.StatusOK, wInst.Code, wInst.Body.String())

	var instResp struct {
		Success bool                              `json:"success"`
		Data    process.InstantiateTemplateResult `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wInst.Body.Bytes(), &instResp))
	createdTicketID = instResp.Data.TicketID
	assert.Greater(t, createdTicketID, 0)
	assert.Equal(t, "Setup Alan Turing", instResp.Data.Title)
	require.NotNil(t, instResp.Data.ProcessStatus)
	assert.Equal(t, procID, instResp.Data.ProcessStatus.ProcessEntityID)
	require.NotNil(t, instResp.Data.ProcessStatus.StepSLA)
	assert.Equal(t, 40, instResp.Data.ProcessStatus.StepSLA.DeadlineMinutes)

	wDelTpl := sendJSON(http.MethodDelete, "/api/v1/process-templates/"+tplID, nil)
	require.Equal(t, http.StatusOK, wDelTpl.Code, wDelTpl.Body.String())
}
