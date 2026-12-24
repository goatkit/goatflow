package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// TestAgentDialogGET_EnforcesPermission proves the agent GET handlers pass
// the authenticated user to dialog access checks: without the required
// permission key the GET is 403 (matching submit), with it the dialog loads.
func TestAgentDialogGET_EnforcesPermission(t *testing.T) {
	f := newAuthzFixture(t)
	suffix := fmt.Sprintf("dlgget%d", time.Now().UnixNano()%1000000000)
	procID := "Process-" + suffix
	startActID := "Activity-Start-" + suffix
	doneActID := "Activity-Done-" + suffix
	transID := "Transition-Finish-" + suffix
	dlgID := "ActivityDialog-Perm-" + suffix
	permKey := fmt.Sprintf("p%d", time.Now().UnixNano()%100000000)

	agentLogin := "dlgget-agent-" + suffix
	agentID, err := database.GetAdapter().InsertWithReturning(f.db, database.ConvertPlaceholders(`
		INSERT INTO users (login, pw, first_name, last_name, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 'x', 'Dlg', 'Agent', 1, NOW(), 1, NOW(), 1) RETURNING id`), agentLogin)
	require.NoError(t, err)
	var adminGroupID int
	require.NoError(t, f.db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM groups WHERE name = 'admin' AND valid_id = 1`)).Scan(&adminGroupID))
	_, err = f.db.Exec(database.ConvertPlaceholders(`INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by) VALUES (?, ?, 'rw', NOW(), 1, NOW(), 1)`), agentID, adminGroupID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM group_user WHERE user_id = ?`), agentID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM users WHERE id = ?`), agentID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_history WHERE ticket_id = ?`), f.ticketID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field_value WHERE object_id = ?`), f.ticketID)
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
    Name: Intake %s
    Config:
      ActivityDialog:
        '1': %s
  %s:
    EntityID: %s
    Name: Completed %s
Transitions:
  %s:
    EntityID: %s
    Name: Finish
ActivityDialogs:
  %s:
    EntityID: %s
    Name: Perm Dialog
    Config:
      Interface:
        - AgentInterface
      Permission: %s
      FieldOrder:
        - Title
      Fields:
        Title:
          Display: '2'
Process:
  EntityID: %s
  Name: Dialog GET Perm %s
  StateEntityID: S1
  Config:
    StartActivity: %s
    Path:
      %s:
        %s:
          ActivityEntityID: %s
`, startActID, startActID, suffix, dlgID, doneActID, doneActID, suffix, transID, transID, dlgID, dlgID, permKey, procID, suffix, startActID, startActID, transID, doneActID)

	adminTok := testSessionToken(t, 1, "root@localhost", "root@localhost", "Admin", true, 0)
	agentTok := testSessionToken(t, uint(agentID), agentLogin, agentLogin, "Agent", false, 0)

	send := func(tok, method, target string, body any) *httptest.ResponseRecorder {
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

	wImp := send(adminTok, http.MethodPost, "/api/v1/processes/import", map[string]any{"yaml": yamlBody})
	require.Equal(t, http.StatusOK, wImp.Code, wImp.Body.String())
	wStart := send(adminTok, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/process/start", f.ticketID), map[string]any{"process_entity_id": procID})
	require.Equal(t, http.StatusOK, wStart.Code, wStart.Body.String())

	// Agent without the permission key: GET must be 403, matching submit.
	wDenied := send(agentTok, http.MethodGet, fmt.Sprintf("/api/v1/tickets/%d/process/dialogs/%s", f.ticketID, dlgID), nil)
	assert.Equal(t, http.StatusForbidden, wDenied.Code, wDenied.Body.String())

	// Grant the permission key: the same GET loads the dialog.
	_, err = f.db.Exec(database.ConvertPlaceholders(`INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by) VALUES (?, 1, ?, NOW(), 1, NOW(), 1)`), agentID, permKey)
	require.NoError(t, err)
	wOK := send(agentTok, http.MethodGet, fmt.Sprintf("/api/v1/tickets/%d/process/dialogs/%s", f.ticketID, dlgID), nil)
	require.Equal(t, http.StatusOK, wOK.Code, wOK.Body.String())
	assert.Contains(t, wOK.Body.String(), dlgID)
}
