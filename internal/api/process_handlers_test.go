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
