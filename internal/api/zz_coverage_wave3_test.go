package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/plugin"
	"github.com/goatkit/goatflow/internal/platform/plugin/example"
)

// Wave 3 coverage: deep passes on process, plugin, ticket-action,
// attribute-relation, standard-template, customer, roles and preferences
// handlers. Helpers prefixed cw3.

// ---------- shared helpers ----------

func cw3JSON(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), "body: %s", w.Body.String())
	return out
}

func cw3Form(t *testing.T, r *gin.Engine, method, path string, vals url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(vals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func cw3JSONCall(t *testing.T, r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// cw3StateByName returns the ticket_state id for a seeded state name.
func cw3StateByName(t *testing.T, name string) int {
	t.Helper()
	var id int
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM ticket_state WHERE name = ? ORDER BY id LIMIT 1`), name).Scan(&id))
	return id
}

func cw3Count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(query), args...).Scan(&n))
	return n
}

func cw3ProcessYAML(suffix, procID string) string {
	return fmt.Sprintf(`---
Activities:
  Activity-Start-%s:
    EntityID: Activity-Start-%s
    Name: Intake %s
  Activity-Done-%s:
    EntityID: Activity-Done-%s
    Name: Completed %s
Transitions:
  Transition-Finish-%s:
    EntityID: Transition-Finish-%s
    Name: Finish Workflow
Process:
  EntityID: %s
  Name: Wave3 Process %s
  StateEntityID: S1
  Config:
    StartActivity: Activity-Start-%s
    Path:
      Activity-Start-%s:
        Transition-Finish-%s:
          ActivityEntityID: Activity-Done-%s
`, suffix, suffix, suffix, suffix, suffix, suffix, suffix, suffix, procID, suffix, suffix, suffix, suffix, suffix)
}

func cw3DialogYAML(suffix, procID string) string {
	return fmt.Sprintf(`---
Activities:
  Activity-Start-%s:
    EntityID: Activity-Start-%s
    Name: Intake %s
    Config:
      ActivityDialog:
        '1': ActivityDialog-W3-%s
  Activity-Done-%s:
    EntityID: Activity-Done-%s
    Name: Completed %s
ActivityDialogs:
  ActivityDialog-W3-%s:
    EntityID: ActivityDialog-W3-%s
    Name: Wave3 Dialog
    Config:
      Interface:
        - AgentInterface
      FieldOrder:
        - Title
      Fields:
        Title:
          Display: '2'
Transitions:
  Transition-Finish-%s:
    EntityID: Transition-Finish-%s
    Name: Finish Workflow
Process:
  EntityID: %s
  Name: Wave3 Dialog Process %s
  StateEntityID: S1
  Config:
    StartActivity: Activity-Start-%s
    Path:
      Activity-Start-%s:
        Transition-Finish-%s:
          ActivityEntityID: Activity-Done-%s
`, suffix, suffix, suffix, suffix, suffix, suffix, suffix, suffix, suffix, suffix, suffix, procID, suffix, suffix, suffix, suffix, suffix)
}

func cw3CleanupProcess(t *testing.T, suffix, procID string) {
	t.Helper()
	db := isolatedDB(t)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process_template WHERE process_entity_id = ?`), procID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process_template WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process_preferences WHERE process_entity_id = ?`), procID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process WHERE entity_id = ?`), procID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_entity_sync WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_activity WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_activity_dialog WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_transition WHERE entity_id LIKE ?`), "%"+suffix+"%")
	})
}

func cw3ProcessRouter(t *testing.T, actorID int) *gin.Engine {
	t.Helper()
	return adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.DELETE("/admin/processes/:entity_id", handleAdminProcessDelete)
		r.POST("/admin/processes/import", handleAdminProcessImport)
		r.GET("/admin/processes/:entity_id/sla", handleAdminProcessSLAPage)
		r.POST("/admin/processes/:entity_id/sla", handleAdminProcessSLASave)
		r.POST("/admin/api/processes/templates", handleAdminProcessTemplateSave)
		r.DELETE("/admin/api/processes/templates/:entity_id", handleAdminProcessTemplateDelete)
		r.POST("/processes/import", HandleAPIImportProcess)
		r.DELETE("/processes/:entity_id", HandleAPIDeleteProcess)
		r.GET("/processes", HandleAPIListProcesses)
		r.GET("/processes/:entity_id", HandleAPIGetProcess)
		r.POST("/processes/pipelines", HandleAPICreatePipeline)
		r.GET("/processes/:entity_id/pipeline", HandleAPIGetProcessPipeline)
		r.GET("/processes/:entity_id/sla", HandleAPIGetProcessSLAs)
		r.PUT("/processes/:entity_id/sla", HandleAPIUpdateProcessSLAs)
		r.GET("/tickets/:id/process/pipeline", HandleAPIGetTicketPipelineProgress)
		r.POST("/tickets/:id/process/evaluate", HandleAPIEvaluateTicketProcess)
		r.POST("/tickets/:id/process/start", HandleAPIStartTicketProcess)
		r.POST("/tickets/:id/process/step", HandleAPIStepTicketProcess)
		r.POST("/agent/tickets/:id/process/evaluate", handleAgentTicketProcessEvaluate)
		r.GET("/agent/tickets/:id/process/dialogs/:dialog_id", handleAgentTicketProcessDialogGet)
		r.POST("/agent/tickets/:id/process/dialogs/:dialog_id", handleAgentTicketProcessDialogSubmit)
		r.POST("/agent/processes/templates/:entity_id/instantiate", handleAgentInstantiateProcessTemplate)
	})
}

func cw3Import(t *testing.T, r *gin.Engine, yamlBody string, extra map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	payload := map[string]any{"yaml": yamlBody}
	for k, v := range extra {
		payload[k] = v
	}
	b, err := json.Marshal(payload)
	require.NoError(t, err)
	return cw3JSONCall(t, r, http.MethodPost, "/processes/import", string(b))
}

// ---------- process handlers ----------

func TestCoverageWave3ProcessDeleteAndNotFound(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw3procdel")
	grantAdminGroupMembership(t, actorID)
	suffix := fmt.Sprintf("w3del%d", time.Now().UnixNano()%1000000000)
	procID := "Process-" + suffix
	cw3CleanupProcess(t, suffix, procID)
	r := cw3ProcessRouter(t, actorID)

	w := cw3Import(t, r, cw3ProcessYAML(suffix, procID), nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, 1, cw3Count(t, `SELECT COUNT(*) FROM pm_process WHERE entity_id = ?`, procID))

	// Admin delete succeeds and removes the definition row.
	w = cw3JSONCall(t, r, http.MethodDelete, "/admin/processes/"+procID, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw3JSON(t, w)["success"])
	assert.Equal(t, 0, cw3Count(t, `SELECT COUNT(*) FROM pm_process WHERE entity_id = ?`, procID))

	// Deleting again is a 404, on both the admin and API routes.
	w = cw3JSONCall(t, r, http.MethodDelete, "/admin/processes/"+procID, "")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodDelete, "/processes/"+procID, "")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// Get of an unknown process is a 404.
	w = cw3JSONCall(t, r, http.MethodGet, "/processes/Process-DoesNotExist-W3", "")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}

func TestCoverageWave3ProcessImportErrorsDryRunOverwrite(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw3procimp")
	suffix := fmt.Sprintf("w3imp%d", time.Now().UnixNano()%1000000000)
	procID := "Process-" + suffix
	cw3CleanupProcess(t, suffix, procID)
	r := cw3ProcessRouter(t, actorID)

	// Malformed JSON body.
	w := cw3JSONCall(t, r, http.MethodPost, "/processes/import", "{not-json")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Syntactically invalid YAML.
	w = cw3Import(t, r, "Processes: [unclosed", nil)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Dry run validates but persists nothing.
	w = cw3Import(t, r, cw3ProcessYAML(suffix, procID), map[string]any{"dry_run": true})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0, cw3Count(t, `SELECT COUNT(*) FROM pm_process WHERE entity_id = ?`, procID))

	// Real import persists; a second import without overwrite conflicts.
	w = cw3Import(t, r, cw3ProcessYAML(suffix, procID), nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, 1, cw3Count(t, `SELECT COUNT(*) FROM pm_process WHERE entity_id = ?`, procID))
	w = cw3Import(t, r, cw3ProcessYAML(suffix, procID), nil)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	// Overwrite import succeeds.
	w = cw3Import(t, r, cw3ProcessYAML(suffix, procID), map[string]any{"overwrite": true})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Form import without any payload is a JSON 400.
	w = cw3Form(t, r, http.MethodPost, "/admin/processes/import", url.Values{})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Form import with pasted YAML in dry-run mode for a fresh process
	// validates without persisting it.
	freshID := "Process-" + suffix + "-fresh"
	w = cw3Form(t, r, http.MethodPost, "/admin/processes/import", url.Values{
		"yaml_content": {cw3ProcessYAML(suffix, freshID)}, "dry_run": {"1"},
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), freshID)
	assert.Equal(t, 0, cw3Count(t, `SELECT COUNT(*) FROM pm_process WHERE entity_id = ?`, freshID))
}

func TestCoverageWave3ProcessListStateFilter(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw3proclist")
	suffix := fmt.Sprintf("w3lst%d", time.Now().UnixNano()%1000000000)
	procID := "Process-" + suffix
	cw3CleanupProcess(t, suffix, procID)
	r := cw3ProcessRouter(t, actorID)

	require.Equal(t, http.StatusOK, cw3Import(t, r, cw3ProcessYAML(suffix, procID), nil).Code)

	// Active filter (S1) includes the imported process.
	w := cw3JSONCall(t, r, http.MethodGet, "/processes?state=S1", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), procID)

	// Inactive filter (S2) excludes it and still returns an array.
	w = cw3JSONCall(t, r, http.MethodGet, "/processes?state=S2", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), procID)
	assert.Contains(t, w.Body.String(), `"data":[]`)

	// active_only=true behaves like the S1 filter.
	w = cw3JSONCall(t, r, http.MethodGet, "/processes?active_only=true", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), procID)
}

func TestCoverageWave3ProcessDialogGetSubmit(t *testing.T) {
	// Seeded admin actor: dialog submission stamps change_by on rows an
	// isolated agent's cleanup cannot detach.
	suffix := fmt.Sprintf("w3dlg%d", time.Now().UnixNano()%1000000000)
	procID := "Process-" + suffix
	dlgID := "ActivityDialog-W3-" + suffix
	cw3CleanupProcess(t, suffix, procID)
	r := cw3ProcessRouter(t, 1)

	require.Equal(t, http.StatusOK, cw3Import(t, r, cw3DialogYAML(suffix, procID), nil).Code)
	ticketID := cw2Ticket(t)

	// Dialog before the ticket is enrolled is a conflict (409).
	w := cw3JSONCall(t, r, http.MethodGet, fmt.Sprintf("/agent/tickets/%d/process/dialogs/%s", ticketID, dlgID), "")
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	// Start the process, then the dialog loads.
	w = cw3JSONCall(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/process/start", ticketID),
		`{"process_entity_id":"`+procID+`"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	w = cw3JSONCall(t, r, http.MethodGet, fmt.Sprintf("/agent/tickets/%d/process/dialogs/%s", ticketID, dlgID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), dlgID)

	// Unknown dialog id is a 404.
	w = cw3JSONCall(t, r, http.MethodGet, fmt.Sprintf("/agent/tickets/%d/process/dialogs/Nope", ticketID), "")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// Malformed JSON submit is a 400.
	w = cw3JSONCall(t, r, http.MethodPost, fmt.Sprintf("/agent/tickets/%d/process/dialogs/%s", ticketID, dlgID), "{bad")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Required Title left empty fails validation with 422.
	w = cw3JSONCall(t, r, http.MethodPost, fmt.Sprintf("/agent/tickets/%d/process/dialogs/%s", ticketID, dlgID),
		`{"values":{"Title":""}}`)
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())

	// Valid form-encoded submit succeeds.
	w = cw3Form(t, r, http.MethodPost, fmt.Sprintf("/agent/tickets/%d/process/dialogs/%s", ticketID, dlgID),
		url.Values{"Title": {"Wave3 Title"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw3JSON(t, w)["success"])
}

func TestCoverageWave3ProcessEvaluate(t *testing.T) {
	// Router runs as the seeded admin (id 1): process enrolment stamps
	// change_by on rows an isolated agent's cleanup cannot detach.
	suffix := fmt.Sprintf("w3ev%d", time.Now().UnixNano()%1000000000)
	procID := "Process-" + suffix
	cw3CleanupProcess(t, suffix, procID)
	r := cw3ProcessRouter(t, 1)

	require.Equal(t, http.StatusOK, cw3Import(t, r, cw3ProcessYAML(suffix, procID), nil).Code)
	ticketID := cw2Ticket(t)

	// Evaluating a ticket in no process is an error, not a crash.
	w := cw3JSONCall(t, r, http.MethodPost, fmt.Sprintf("/agent/tickets/%d/process/evaluate", ticketID), "")
	require.NotEqual(t, http.StatusOK, w.Code, w.Body.String())

	// Unknown ticket is a 404 on both evaluate routes.
	w = cw3JSONCall(t, r, http.MethodPost, "/agent/tickets/99999999/process/evaluate", "")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, "/tickets/99999999/process/evaluate", "")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// After enrolment, evaluation returns the current status.
	w = cw3JSONCall(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/process/start", ticketID),
		`{"process_entity_id":"`+procID+`"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/process/evaluate", ticketID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), procID)
	w = cw3JSONCall(t, r, http.MethodPost, fmt.Sprintf("/agent/tickets/%d/process/evaluate", ticketID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

func TestCoverageWave3ProcessSLASaveAndTemplateAdmin(t *testing.T) {
	setupTemplateRenderer(t)
	actorID, _ := createIsolatedAgent(t, "cw3procsla")
	grantAdminGroupMembership(t, actorID)
	suffix := fmt.Sprintf("w3sla%d", time.Now().UnixNano()%1000000000)
	procID := "Process-" + suffix
	stage1 := "Activity-Start-" + suffix
	tplID := "Template-W3-" + suffix
	cw3CleanupProcess(t, suffix, procID)
	r := cw3ProcessRouter(t, actorID)

	// Create the process via the pipeline API.
	w := cw3JSONCall(t, r, http.MethodPost, "/processes/pipelines", fmt.Sprintf(`{
		"entity_id": %q, "name": "W3 SLA Pipeline", "state_entity_id": "S1",
		"stages": [{"id": %q, "name": "Intake"}, {"id": "Activity-Done-%s", "name": "Done"}]
	}`, procID, stage1, suffix))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Malformed SLA JSON is a 400; unknown process is a 404.
	w = cw3JSONCall(t, r, http.MethodPost, "/admin/processes/"+procID+"/sla", "{bad")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, "/admin/processes/Process-Nope/sla", `{"steps":{}}`)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// Valid per-step SLA save persists and is visible via the API.
	w = cw3JSONCall(t, r, http.MethodPost, "/admin/processes/"+procID+"/sla",
		fmt.Sprintf(`{"steps":{%q:{"deadline_minutes":33,"notify_percent":50}}}`, stage1))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"deadline_minutes":33`)
	w = cw3JSONCall(t, r, http.MethodGet, "/processes/"+procID+"/sla", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"deadline_minutes":33`)

	// SLA page renders for a known process and 404s for an unknown one.
	w = cw3JSONCall(t, r, http.MethodGet, "/admin/processes/"+procID+"/sla", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodGet, "/admin/processes/Process-Nope/sla", "")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// Template save: bad JSON 400, unknown process 404, valid create 200.
	w = cw3JSONCall(t, r, http.MethodPost, "/admin/api/processes/templates", "{bad")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, "/admin/api/processes/templates", `{
		"entity_id":"`+tplID+`","process_entity_id":"Process-Nope","name":"Nope",
		"config":{"title":"T","queue_id":1}}`)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	w = cw3JSONCall(t, r, http.MethodPost, "/admin/api/processes/templates", `{
		"entity_id":"`+tplID+`","process_entity_id":"`+procID+`","name":"W3 Template",
		"config":{"title":"Setup {{employee}}","queue_id":1,"priority_id":3,"auto_start":true}}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), tplID)
	require.Equal(t, 1, cw3Count(t, `SELECT COUNT(*) FROM pm_process_template WHERE entity_id = ?`, tplID))

	// Delete of an unknown template is a 404; deleting the created one works.
	w = cw3JSONCall(t, r, http.MethodDelete, "/admin/api/processes/templates/Template-Nope", "")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodDelete, "/admin/api/processes/templates/"+tplID, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0, cw3Count(t, `SELECT COUNT(*) FROM pm_process_template WHERE entity_id = ?`, tplID))
}

func TestCoverageWave3ProcessTemplateInstantiatePermission(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw3procinst")
	grantAdminGroupMembership(t, actorID)
	suffix := fmt.Sprintf("w3ins%d", time.Now().UnixNano()%1000000000)
	procID := "Process-" + suffix
	tplID := "Template-W3-" + suffix
	cw3CleanupProcess(t, suffix, procID)
	r := cw3ProcessRouter(t, actorID)

	require.Equal(t, http.StatusOK, cw3Import(t, r, cw3ProcessYAML(suffix, procID), nil).Code)
	w := cw3JSONCall(t, r, http.MethodPost, "/admin/api/processes/templates", `{
		"entity_id":"`+tplID+`","process_entity_id":"`+procID+`","name":"W3 Instantiate",
		"config":{"title":"Hi {{employee}}","queue_id":1,"priority_id":3,"auto_start":true}}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Unknown template is a 404.
	w = cw3JSONCall(t, r, http.MethodPost, "/agent/processes/templates/Template-Nope/instantiate", "")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// An agent with no queue access is refused (403) — fail closed.
	plainID, _ := createIsolatedAgent(t, "cw3procinstplain")
	rPlain := cw3ProcessRouter(t, plainID)
	w = cw3JSONCall(t, rPlain, http.MethodPost, "/agent/processes/templates/"+tplID+"/instantiate",
		`{"variables":{"employee":"Ada"}}`)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())

	// The admin (user 1, via the seeded admin) instantiates: a ticket is
	// created and the redirect points at it.
	rAdmin := cw3ProcessRouter(t, 1)
	w = cw3JSONCall(t, rAdmin, http.MethodPost, "/agent/processes/templates/"+tplID+"/instantiate",
		`{"variables":{"employee":"Ada"}}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	resp := cw3JSON(t, w)
	assert.Equal(t, true, resp["success"])
	assert.Contains(t, resp["redirect_url"], "/ticket/")
	ticketID := strings.TrimPrefix(resp["redirect_url"].(string), "/ticket/")
	cw3CleanupCreatedTicket(t, ticketID)
}

func cw3CleanupCreatedTicket(t *testing.T, idStr string) {
	t.Helper()
	var id int
	if _, err := fmt.Sscanf(idStr, "%d", &id); err != nil || id <= 0 {
		return
	}
	db := isolatedDB(t)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`), id)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article WHERE ticket_id = ?`), id)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_history WHERE ticket_id = ?`), id)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field_value WHERE object_id = ?`), id)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket WHERE id = ?`), id)
	})
}

func TestCoverageWave3ProcessPipelineBoardAndProgress(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw3procpipe")
	grantAdminGroupMembership(t, actorID)
	suffix := fmt.Sprintf("w3pip%d", time.Now().UnixNano()%1000000000)
	procID := "Process-" + suffix
	stage1 := "Activity-Start-" + suffix
	cw3CleanupProcess(t, suffix, procID)
	r := cw3ProcessRouter(t, actorID)

	// Bad pipeline payloads are 400s.
	w := cw3JSONCall(t, r, http.MethodPost, "/processes/pipelines", "{bad")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, "/processes/pipelines",
		fmt.Sprintf(`{"entity_id":%q,"name":"One Stage","stages":[{"id":%q,"name":"Only"}]}`, procID, stage1))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = cw3JSONCall(t, r, http.MethodPost, "/processes/pipelines", fmt.Sprintf(`{
		"entity_id": %q, "name": "W3 Pipeline", "state_entity_id": "S1",
		"stages": [{"id": %q, "name": "Intake"}, {"id": "Activity-Done-%s", "name": "Done"}]
	}`, procID, stage1, suffix))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Unknown process pipeline is a 404.
	w = cw3JSONCall(t, r, http.MethodGet, "/processes/Process-Nope/pipeline", "")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// Progress for a ticket with no process: enrolled=false.
	ticketID := cw2Ticket(t)
	w = cw3JSONCall(t, r, http.MethodGet, fmt.Sprintf("/tickets/%d/process/pipeline", ticketID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, false, cw3JSON(t, w)["enrolled"])

	// Start, then the board shows one ticket and progress is enrolled.
	w = cw3JSONCall(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/process/start", ticketID),
		`{"process_entity_id":"`+procID+`"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodGet, "/processes/"+procID+"/pipeline", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"total_tickets":1`)
	w = cw3JSONCall(t, r, http.MethodGet, fmt.Sprintf("/tickets/%d/process/pipeline", ticketID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw3JSON(t, w)["enrolled"])

	// Unknown ticket progress is a 404.
	w = cw3JSONCall(t, r, http.MethodGet, "/tickets/99999999/process/pipeline", "")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}

// ---------- plugin handlers ----------

func cw3PluginRouter(t *testing.T) (*gin.Engine, *plugin.Manager) {
	t.Helper()
	prevMgr, prevDir := pluginManager, pluginDir
	t.Cleanup(func() {
		pluginManager, pluginDir = prevMgr, prevDir
	})
	db := getTestDB(t)
	host := plugin.NewProdHostAPI(plugin.WithDB("default", db))
	mgr := plugin.NewManager(host)
	SetPluginManager(mgr)
	hello := example.NewHelloPlugin()
	require.NoError(t, mgr.Register(context.Background(), hello))
	mgr.Enable("hello")
	r := gin.New()
	r.Use(gin.Recovery())
	api := r.Group("/api/v1")
	RegisterPluginAPIRoutes(api)
	return r, mgr
}

func TestCoverageWave3PluginWidget(t *testing.T) {
	r, _ := cw3PluginRouter(t)
	addAuthHeader := func(req *http.Request) {
		req.Header.Set("Authorization", "Bearer "+testSessionToken(t, 1, "admin@test.com", "admin@test.com", "Admin", true, 0))
	}

	// Unknown plugin and unknown widget are 404s.
	for _, path := range []string{
		"/api/v1/plugins/nope/widgets/hello-widget",
		"/api/v1/plugins/hello/widgets/nope",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		addAuthHeader(req)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusNotFound, w.Code, path+": "+w.Body.String())
	}

	// The hello widget renders HTML.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/plugins/hello/widgets/hello-widget", nil)
	addAuthHeader(req)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Header().Get("Content-Type"), "text/html")

	// wrap=true adds the card chrome.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/plugins/hello/widgets/hello-widget?wrap=true", nil)
	addAuthHeader(req)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "gk-card-header")

	// Widget list for the default location includes the hello widget.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/plugins/widgets", nil)
	addAuthHeader(req)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "hello-widget")
}

func TestCoverageWave3PluginNilManagerAndEnableDisable(t *testing.T) {
	prevMgr := pluginManager
	t.Cleanup(func() { pluginManager = prevMgr })
	pluginManager = nil

	r := gin.New()
	r.Use(gin.Recovery())
	r.GET("/api/v1/plugins", HandlePluginList)
	r.GET("/api/v1/plugins/:name/widgets/:id", HandlePluginWidget)
	r.POST("/api/v1/plugins/:name/enable", HandlePluginEnable)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/plugins", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []any{}, cw3JSON(t, w)["plugins"])

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/plugins/hello/widgets/x", nil))
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/plugins/hello/enable", nil))
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())

	// With a manager, enabling an already-enabled plugin stays 200 and
	// disabling twice reports success then a disabled state in the manager.
	_, mgr := cw3PluginRouter(t)
	require.True(t, mgr.IsEnabled("hello"))
	r2 := gin.New()
	r2.Use(gin.Recovery())
	r2.POST("/plugins/:name/enable", HandlePluginEnable)
	r2.POST("/plugins/:name/disable", HandlePluginDisable)
	r2.POST("/plugins/:name/reset-crashloop", HandlePluginResetCrashLoop)

	w = httptest.NewRecorder()
	r2.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/plugins/hello/enable", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "enabled", cw3JSON(t, w)["status"])

	w = httptest.NewRecorder()
	r2.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/plugins/hello/disable", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "disabled", cw3JSON(t, w)["status"])
	assert.False(t, mgr.IsEnabled("hello"))

	w = httptest.NewRecorder()
	r2.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/plugins/nope/enable", nil))
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	w = httptest.NewRecorder()
	r2.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/plugins/nope/disable", nil))
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}

func TestCoverageWave3PluginUploadInvalidZipAndSignature(t *testing.T) {
	dir := t.TempDir()
	SetPluginDir(dir)
	prevDir := dir
	t.Cleanup(func() { pluginDir = prevDir })
	_, mgr := cw3PluginRouter(t)
	_ = mgr

	r := gin.New()
	r.Use(gin.Recovery())
	r.POST("/api/v1/plugins/upload", HandlePluginUpload)

	upload := func(filename, content string, sig *string) *httptest.ResponseRecorder {
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		fw, err := w.CreateFormFile("plugin", filename)
		require.NoError(t, err)
		_, err = fw.Write([]byte(content))
		require.NoError(t, err)
		if sig != nil {
			sw, err := w.CreateFormFile("signature", filename+".sig")
			require.NoError(t, err)
			_, err = sw.Write([]byte(*sig))
			require.NoError(t, err)
		}
		require.NoError(t, w.Close())
		req := httptest.NewRequest(http.MethodPost, "/api/v1/plugins/upload", &b)
		req.Header.Set("Content-Type", w.FormDataContentType())
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// A .zip that is not a valid plugin package is rejected.
	w := upload("bad.zip", "this is not a zip archive", nil)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "Invalid plugin package")

	// A .wasm with a signature file lands with its .sig alongside.
	sig := "deadbeef"
	w = upload("signed.wasm", "\x00asm fake", &sig)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "signed", cw3JSON(t, w)["name"])
	data, err := os.ReadFile(filepath.Join(dir, "signed.wasm"))
	require.NoError(t, err)
	assert.Equal(t, "\x00asm fake", string(data))
	sigData, err := os.ReadFile(filepath.Join(dir, "signed.wasm.sig"))
	require.NoError(t, err)
	assert.Equal(t, "deadbeef", string(sigData))
}

// ---------- ticket actions ----------

func TestCoverageWave3CloseTicket(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw3close")
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/tickets/:id/close", handleCloseTicket)
	})
	stateID := cw2LookupID(t, "ticket_state")
	ticketID := cw2Ticket(t)
	closedID := cw3StateByName(t, "closed successful")

	// Bad JSON, missing required notes, non-closed state, unknown number.
	w := cw3JSONCall(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/close", ticketID), "{bad")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/close", ticketID), `{"state_id":`+fmt.Sprint(closedID)+`}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/close", ticketID),
		`{"state_id":`+fmt.Sprint(stateID)+`,"notes":"n"}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "closed state")
	w = cw3JSONCall(t, r, http.MethodPost, "/tickets/NOPE999/close",
		`{"notes":"x"}`)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// Successful close with notes and time units moves the state and
	// writes a close article plus a time-accounting entry.
	articlesBefore := cw3Count(t, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, ticketID)
	w = cw3JSONCall(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/close", ticketID),
		`{"notes":"Resolved by wave3","time_units":30}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	resp := cw3JSON(t, w)
	assert.Equal(t, true, resp["success"])
	assert.Equal(t, float64(closedID), resp["stateId"])
	assert.Equal(t, closedID, cw3Count(t, `SELECT ticket_state_id FROM ticket WHERE id = ?`, ticketID))
	assert.Equal(t, articlesBefore+1, cw3Count(t, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, ticketID))
	assert.Equal(t, 1, cw3Count(t, `SELECT COUNT(*) FROM time_accounting WHERE ticket_id = ? AND time_unit = 30`, ticketID))
}

func TestCoverageWave3UpdateTicketStatus(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw3status")
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/tickets/:id/status", handleUpdateTicketStatus)
	})
	openID := cw3StateByName(t, "open")
	pendingID := cw3StateByName(t, "pending reminder")
	ticketID := cw2Ticket(t)

	// Missing status, unknown status, bad ticket id.
	w := cw3Form(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/status", ticketID), url.Values{})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3Form(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/status", ticketID), url.Values{"status": {"banana"}})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3Form(t, r, http.MethodPost, "/tickets/abc/status", url.Values{"status": {"open"}})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Pending states need a valid pending_until.
	w = cw3Form(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/status", ticketID),
		url.Values{"status": {fmt.Sprint(pendingID)}})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "pending_until is required")
	w = cw3Form(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/status", ticketID),
		url.Values{"status": {fmt.Sprint(pendingID)}, "pending_until": {"not-a-date"}})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// A plain state change persists.
	w = cw3Form(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/status", ticketID),
		url.Values{"status": {fmt.Sprint(openID)}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, openID, cw3Count(t, `SELECT ticket_state_id FROM ticket WHERE id = ?`, ticketID))
}

func TestCoverageWave3AgentNoteStateChangeAndValidation(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw3note")
	db := isolatedDB(t)
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/tickets/:id/note", handleAgentTicketNote(db))
	})
	newID := cw3StateByName(t, "new")
	openID := cw3StateByName(t, "open")
	pendingID := cw3StateByName(t, "pending reminder")
	ticketID := cw2Ticket(t)

	// Empty body, bad JSON, unknown ticket.
	w := cw3Form(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/note", ticketID), url.Values{"body": {"  "}})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/note", ticketID), "{bad")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3Form(t, r, http.MethodPost, "/tickets/99999999/note", url.Values{"body": {"hi"}})
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// Non-numeric next state, and pending state without a pending time.
	w = cw3Form(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/note", ticketID),
		url.Values{"body": {"hi"}, "next_state_id": {"abc"}})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3Form(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/note", ticketID),
		url.Values{"body": {"hi"}, "next_state_id": {fmt.Sprint(pendingID)}})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Note with a state change and time units: article, state and time
	// accounting all land.
	w = cw3Form(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/note", ticketID), url.Values{
		"body": {"Investigating"}, "next_state_id": {fmt.Sprint(openID)}, "time_units": {"15"},
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.NotEmpty(t, cw3JSON(t, w)["article_id"])
	assert.Equal(t, openID, cw3Count(t, `SELECT ticket_state_id FROM ticket WHERE id = ?`, ticketID))
	assert.Equal(t, 1, cw3Count(t, `SELECT COUNT(*) FROM time_accounting WHERE ticket_id = ? AND time_unit = 15`, ticketID))
	_ = newID

	// Customer-visible note on a customer-owned ticket succeeds.
	custLogin, _ := coverCustomerUser(t, db, "cw3note")
	custTicketID := cw2TicketWithCustomer(t, custLogin)
	articlesBefore := cw3Count(t, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, custTicketID)
	w = cw3Form(t, r, http.MethodPost, fmt.Sprintf("/tickets/%d/note", custTicketID), url.Values{
		"body": {"Hello customer"}, "is_visible_for_customer": {"1"},
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, articlesBefore+1, cw3Count(t, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, custTicketID))
}

func cw2TicketWithCustomer(t *testing.T, customerLogin string) int {
	t.Helper()
	id, _ := coverTicketRow(t, isolatedDB(t), 1, cw2LookupID(t, "ticket_state"), customerLogin)
	return id
}

// ---------- customer routes ----------

func cw3CustomerRouter(t *testing.T, login string, routes func(r *gin.Engine)) *gin.Engine {
	t.Helper()
	setupTemplateRenderer(t)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(func(c *gin.Context) {
		c.Set("username", login)
		c.Set("user_role", "Customer")
		c.Next()
	})
	routes(r)
	return r
}

func TestCoverageWave3CustomerCreateTicket(t *testing.T) {
	db := isolatedDB(t)
	_, login := zzCreateCustomer(t, "cw3cust", "unused")
	r := cw3CustomerRouter(t, login, func(r *gin.Engine) {
		r.POST("/customer/tickets", handleCustomerCreateTicket(db))
	})

	// Missing title/message, bad priority, bad service.
	w := cw3Form(t, r, http.MethodPost, "/customer/tickets", url.Values{"message": {"hello"}})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3Form(t, r, http.MethodPost, "/customer/tickets", url.Values{
		"title": {"Hi"}, "message": {"hello"}, "priority_id": {"abc"},
	})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3Form(t, r, http.MethodPost, "/customer/tickets", url.Values{
		"title": {"Hi"}, "message": {"hello"}, "service_id": {"abc"},
	})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Successful creation redirects to the new ticket and persists it.
	before := cw3Count(t, `SELECT COUNT(*) FROM ticket WHERE customer_user_id = ?`, login)
	w = cw3Form(t, r, http.MethodPost, "/customer/tickets", url.Values{
		"title": {"Wave3 question"}, "message": {"Please help"}, "priority_id": {"3"},
	})
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	loc := w.Header().Get("Location")
	require.Contains(t, loc, "/customer/tickets/")
	var newID int
	_, err := fmt.Sscanf(strings.TrimPrefix(loc, "/customer/tickets/"), "%d", &newID)
	require.NoError(t, err)
	require.Greater(t, newID, 0)
	assert.Equal(t, before+1, cw3Count(t, `SELECT COUNT(*) FROM ticket WHERE customer_user_id = ?`, login))
	assert.Equal(t, 1, cw3Count(t, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, newID))
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`), newID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article WHERE ticket_id = ?`), newID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket WHERE id = ?`), newID)
	})
}

func TestCoverageWave3CustomerReplyOwnership(t *testing.T) {
	db := isolatedDB(t)
	_, login := zzCreateCustomer(t, "cw3reply", "unused")
	_, otherLogin := zzCreateCustomer(t, "cw3reply2", "unused")
	ownID := cw2TicketWithCustomer(t, login)
	otherID := cw2TicketWithCustomer(t, otherLogin)
	r := cw3CustomerRouter(t, login, func(r *gin.Engine) {
		r.POST("/customer/tickets/:id/reply", handleCustomerTicketReply(db))
	})

	// Another customer's ticket is a 403, even with a valid message.
	w := cw3Form(t, r, http.MethodPost, fmt.Sprintf("/customer/tickets/%d/reply", otherID),
		url.Values{"message": {"not mine"}})
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())

	// Empty message on an owned ticket is a 400.
	w = cw3Form(t, r, http.MethodPost, fmt.Sprintf("/customer/tickets/%d/reply", ownID), url.Values{})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// A real reply adds an article and redirects back.
	before := cw3Count(t, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, ownID)
	w = cw3Form(t, r, http.MethodPost, fmt.Sprintf("/customer/tickets/%d/reply", ownID),
		url.Values{"message": {"Thanks, following up"}})
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	assert.Equal(t, fmt.Sprintf("/customer/tickets/%d", ownID), w.Header().Get("Location"))
	assert.Equal(t, before+1, cw3Count(t, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, ownID))
}

func TestCoverageWave3CustomerPasswordFormRenders(t *testing.T) {
	db := isolatedDB(t)
	_, login := zzCreateCustomer(t, "cw3pwform", "unused")
	r := cw3CustomerRouter(t, login, func(r *gin.Engine) {
		r.GET("/customer/password", handleCustomerPasswordForm(db))
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/customer/password", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Unauthenticated browser navigation redirects to the login page.
	r2 := gin.New()
	r2.Use(gin.Recovery())
	r2.GET("/customer/password", handleCustomerPasswordForm(db))
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/customer/password", nil)
	req.Header.Set("Accept", "text/html")
	r2.ServeHTTP(w, req)
	require.Equal(t, http.StatusFound, w.Code)
	assert.Equal(t, "/customer/login", w.Header().Get("Location"))
}

// ---------- preferences ----------

func cw3PrefRouter(t *testing.T, actorID int) *gin.Engine {
	t.Helper()
	return adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/prefs/timeout", HandleGetSessionTimeout)
		r.POST("/prefs/timeout", HandleSetSessionTimeout)
		r.GET("/prefs/language", HandleGetLanguage)
		r.POST("/prefs/language", HandleSetLanguage)
		r.GET("/prefs/timezone", HandleGetTimezone)
		r.POST("/prefs/timezone", HandleSetTimezone)
		r.GET("/prefs/reminders", HandleGetRemindersEnabled)
		r.POST("/prefs/reminders", HandleSetRemindersEnabled)
		r.GET("/prefs/notifications", HandleGetNotificationPreferences)
		r.POST("/prefs/notifications", HandleSetNotificationPreferences)
		r.GET("/prefs/profile", HandleGetProfile)
		r.POST("/prefs/profile", HandleUpdateProfile)
		r.GET("/prefs/theme", HandleGetTheme)
		r.POST("/prefs/theme", HandleSetTheme)
		r.GET("/prefs/themes", HandleGetAvailableThemes)
		r.POST("/prefs/pre-login-language", HandleSetPreLoginLanguage)
		r.POST("/prefs/pre-login-theme", HandleSetPreLoginTheme)
	})
}

func TestCoverageWave3PreferencesRoundTrips(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw3prefs")
	r := cw3PrefRouter(t, actorID)

	// Session timeout: set then get returns the stored value (3600s is the
	// service minimum, so use a value above it).
	w := cw3JSONCall(t, r, http.MethodPost, "/prefs/timeout", `{"value":7200}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodGet, "/prefs/timeout", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, float64(7200), cw3JSON(t, w)["value"])
	w = cw3JSONCall(t, r, http.MethodPost, "/prefs/timeout", "{bad")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Language: unsupported rejected, supported persists and shows on GET.
	w = cw3JSONCall(t, r, http.MethodPost, "/prefs/language", `{"value":"klingon"}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, "/prefs/language", `{"value":"de"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodGet, "/prefs/language", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "de", cw3JSON(t, w)["value"])

	// Timezone: invalid name is a 400, a real zone persists.
	w = cw3JSONCall(t, r, http.MethodPost, "/prefs/timezone", `{"value":"Mars/Olympus"}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, "/prefs/timezone", `{"value":"Europe/London"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodGet, "/prefs/timezone", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "Europe/London", cw3JSON(t, w)["value"])

	// Reminders: disable then enable round-trips.
	w = cw3JSONCall(t, r, http.MethodPost, "/prefs/reminders", `{"enabled":false}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodGet, "/prefs/reminders", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, false, cw3JSON(t, w)["enabled"])
	w = cw3JSONCall(t, r, http.MethodPost, "/prefs/reminders", `{"enabled":true}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Notifications default ON when unset for a fresh user, then persist off.
	freshID, _ := createIsolatedAgent(t, "cw3prefsfresh")
	rFresh := cw3PrefRouter(t, freshID)
	w = cw3JSONCall(t, rFresh, http.MethodGet, "/prefs/notifications", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw3JSON(t, w)["email"])
	assert.Equal(t, true, cw3JSON(t, w)["push"])
	w = cw3JSONCall(t, rFresh, http.MethodPost, "/prefs/notifications", `{"email":false,"push":true}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = cw3JSONCall(t, rFresh, http.MethodGet, "/prefs/notifications", "")
	assert.Equal(t, false, cw3JSON(t, w)["email"])
	assert.Equal(t, true, cw3JSON(t, w)["push"])
}

func TestCoverageWave3PreferencesProfileAndTheme(t *testing.T) {
	actorID, login := createIsolatedAgent(t, "cw3prefprof")
	r := cw3PrefRouter(t, actorID)

	w := cw3JSONCall(t, r, http.MethodGet, "/prefs/profile", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	prof := cw3JSON(t, w)["profile"].(map[string]any)
	assert.Equal(t, login, prof["login"])

	// Missing first/last name is a 400; a valid update persists.
	w = cw3JSONCall(t, r, http.MethodPost, "/prefs/profile", `{"first_name":"Only"}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, "/prefs/profile",
		`{"first_name":"Wave","last_name":"Three","title":"Dr"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodGet, "/prefs/profile", "")
	prof = cw3JSON(t, w)["profile"].(map[string]any)
	assert.Equal(t, "Wave", prof["first_name"])
	assert.Equal(t, "Three", prof["last_name"])
	assert.Equal(t, "Dr", prof["title"])

	// Theme: pick a real theme from the available list, set it, read it back.
	w = cw3JSONCall(t, r, http.MethodGet, "/prefs/themes", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	avail := cw3JSON(t, w)["available"].([]any)
	require.NotEmpty(t, avail)
	themeID := avail[0].(map[string]any)["id"].(string)
	w = cw3JSONCall(t, r, http.MethodPost, "/prefs/theme", `{"theme":"`+themeID+`","mode":"dark"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodGet, "/prefs/theme", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, themeID, cw3JSON(t, w)["theme"])
	assert.Equal(t, "dark", cw3JSON(t, w)["mode"])

	// Pre-login endpoints validate without auth.
	w = cw3JSONCall(t, r, http.MethodPost, "/prefs/pre-login-language", `{"value":"klingon"}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, "/prefs/pre-login-language", `{"value":"de"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, "/prefs/pre-login-theme", `{"theme":"nope-theme","mode":"dark"}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, "/prefs/pre-login-theme", `{"mode":"blue"}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, "/prefs/pre-login-theme", `{"theme":"`+themeID+`","mode":"light"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

func TestCoverageWave3PreferencesUnauthenticated(t *testing.T) {
	r := cw3PrefRouter(t, 0)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/prefs/timeout", ""},
		{http.MethodPost, "/prefs/timeout", `{"value":1}`},
		{http.MethodGet, "/prefs/language", ""},
		{http.MethodGet, "/prefs/timezone", ""},
		{http.MethodGet, "/prefs/reminders", ""},
		{http.MethodGet, "/prefs/notifications", ""},
		{http.MethodGet, "/prefs/profile", ""},
		{http.MethodGet, "/prefs/theme", ""},
	} {
		w := cw3JSONCall(t, r, tc.method, tc.path, tc.body)
		require.Equal(t, http.StatusUnauthorized, w.Code, tc.method+" "+tc.path+": "+w.Body.String())
	}
}

// ---------- admin roles ----------

func TestCoverageWave3SaveRolePermissions(t *testing.T) {
	db := isolatedDB(t)
	roleID, ok := createTestRole(t, fmt.Sprintf("cw3-role-%d", time.Now().UnixNano()))
	require.True(t, ok)
	require.Greater(t, roleID, 0)

	// Wildcard grants every key on every valid group.
	require.NoError(t, saveRolePermissions(db, roleID, []string{"*"}, 1))
	var groupCount, rowCount int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM groups WHERE valid_id = 1`)).Scan(&groupCount))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM group_role WHERE role_id = ?`), roleID).Scan(&rowCount))
	require.Equal(t, 7*groupCount, rowCount)
	var keys int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(DISTINCT permission_key) FROM group_role WHERE role_id = ?`), roleID).Scan(&keys))
	assert.Equal(t, 7, keys)

	// A mapped subset replaces the wildcard rows.
	require.NoError(t, saveRolePermissions(db, roleID, []string{"view_tickets", "create_tickets"}, 1))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM group_role WHERE role_id = ?`), roleID).Scan(&rowCount))
	assert.Equal(t, 2*groupCount, rowCount)
	var distinct int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM group_role WHERE role_id = ? AND permission_key IN ('ro','create')`), roleID).Scan(&distinct))
	assert.Equal(t, 2*groupCount, distinct)

	// Unknown permission names map to no keys: the save is a no-op and
	// leaves the previously saved rows untouched. Empty lists likewise.
	require.NoError(t, saveRolePermissions(db, roleID, []string{"teleport_tickets"}, 1))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM group_role WHERE role_id = ?`), roleID).Scan(&rowCount))
	assert.Equal(t, 2*groupCount, rowCount)
	require.NoError(t, saveRolePermissions(db, roleID, nil, 1))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM group_role WHERE role_id = ?`), roleID).Scan(&rowCount))
	assert.Equal(t, 2*groupCount, rowCount)
}

func TestCoverageWave3RolePermissionsUpdateAndSearch(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw3role")
	grantAdminGroupMembership(t, actorID)
	db := isolatedDB(t)
	roleID, ok := createTestRole(t, fmt.Sprintf("cw3-role-upd-%d", time.Now().UnixNano()))
	require.True(t, ok)
	searchAgentID, searchLogin := createIsolatedAgent(t, "cw3rolesearch")
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/admin/roles/:id/permissions", handleAdminRolePermissionsUpdate)
		r.GET("/admin/roles/:id/users/search", handleAdminRoleUsersSearch)
	})

	// Invalid role id on both handlers.
	w := cw3Form(t, r, http.MethodPost, "/admin/roles/abc/permissions", url.Values{})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodGet, "/admin/roles/abc/users/search?q=ab", "")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Form save: only perm_<group>_<key> = "1" entries are written.
	var groupID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM groups WHERE valid_id = 1 ORDER BY id LIMIT 1`)).Scan(&groupID))
	w = cw3Form(t, r, http.MethodPost, fmt.Sprintf("/admin/roles/%d/permissions", roleID), url.Values{
		"perm_" + fmt.Sprint(groupID) + "_ro": {"1"},
		"perm_" + fmt.Sprint(groupID) + "_rw": {"0"},
		"unrelated":                           {"1"},
	})
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	assert.Equal(t, 1, cw3Count(t, `SELECT COUNT(*) FROM group_role WHERE role_id = ? AND group_id = ? AND permission_key = 'ro' AND permission_value = 1`, roleID, groupID))
	assert.Equal(t, 0, cw3Count(t, `SELECT COUNT(*) FROM group_role WHERE role_id = ? AND permission_key = 'rw'`, roleID))

	// HTMX save returns JSON and a redirect header.
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/roles/%d/permissions", roleID),
		strings.NewReader(url.Values{"perm_" + fmt.Sprint(groupID) + "_create": {"1"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, true, cw3JSON(t, rec)["success"])
	assert.Contains(t, rec.Header().Get("HX-Trigger"), "rolePermissionsUpdated")

	// Search: short query prompts; a real query finds the isolated agent
	// and excludes it once it is a member of the role.
	w = cw3JSONCall(t, r, http.MethodGet, fmt.Sprintf("/admin/roles/%d/users/search?q=a", roleID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "at least 2 characters")

	w = cw3JSONCall(t, r, http.MethodGet, fmt.Sprintf("/admin/roles/%d/users/search?q=%s", roleID, searchLogin), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), searchLogin)

	_, err := db.Exec(database.ConvertPlaceholders(
		`INSERT INTO role_user (role_id, user_id, create_time, create_by, change_time, change_by)
		 VALUES (?, ?, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), roleID, searchAgentID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM role_user WHERE role_id = ? AND user_id = ?`), roleID, searchAgentID)
	})
	w = cw3JSONCall(t, r, http.MethodGet, fmt.Sprintf("/admin/roles/%d/users/search?q=%s", roleID, searchLogin), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), searchLogin)
}

// ---------- standard templates ----------

func cw3TemplateYAML(name, text string) string {
	return fmt.Sprintf("version: \"1.0\"\ntemplates:\n  - name: %s\n    text: %s\n    valid: true\n", name, text)
}

func TestCoverageWave3StandardTemplateImportFunction(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw3tmpl")
	db := isolatedDB(t)
	name := fmt.Sprintf("cw3-tmpl-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM queue_standard_template WHERE standard_template_id IN (SELECT id FROM standard_template WHERE name = ?)`), name)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM standard_template WHERE name = ?`), name)
	})

	// Invalid YAML reports an error and imports nothing.
	imported, skipped, errs := ImportTemplates([]byte("templates: [unclosed"), false, actorID)
	assert.Equal(t, 0, imported)
	assert.NotEmpty(t, errs)

	// Empty-name entries are skipped.
	imported, skipped, errs = ImportTemplates([]byte("version: \"1.0\"\ntemplates:\n  - name: ''\n    text: x\n    valid: true\n"), false, actorID)
	assert.Equal(t, 0, imported)
	assert.Equal(t, 1, skipped)

	// A valid import persists the template with its queue assignment.
	yamlBody := fmt.Sprintf("version: \"1.0\"\ntemplates:\n  - name: %s\n    text: Hello from wave3\n    valid: true\n    queues:\n      - Postmaster\n", name)
	imported, skipped, errs = ImportTemplates([]byte(yamlBody), false, actorID)
	require.Empty(t, errs, errs)
	assert.Equal(t, 1, imported)
	assert.Equal(t, 0, skipped)
	var tmplID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM standard_template WHERE name = ?`), name).Scan(&tmplID))
	assert.Equal(t, 1, cw3Count(t, `SELECT COUNT(*) FROM queue_standard_template WHERE standard_template_id = ?`, tmplID))

	// Without overwrite the duplicate is skipped; with overwrite it updates.
	imported, skipped, _ = ImportTemplates([]byte(yamlBody), false, actorID)
	assert.Equal(t, 0, imported)
	assert.Equal(t, 1, skipped)
	imported, _, _ = ImportTemplates([]byte(strings.Replace(yamlBody, "Hello from wave3", "Updated text", 1)), true, actorID)
	assert.Equal(t, 1, imported)
	var text string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT text FROM standard_template WHERE id = ?`), tmplID).Scan(&text))
	assert.Equal(t, "Updated text", text)
}

func TestCoverageWave3StandardTemplateImportExportHandlers(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw3tmplhttp")
	db := isolatedDB(t)
	name := fmt.Sprintf("cw3-http-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM standard_template WHERE name = ?`), name)
	})
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/admin/templates/import", handleImportStandardTemplates)
		r.GET("/admin/templates/:id/export", handleExportStandardTemplate)
		r.GET("/admin/templates/export-all", handleExportAllStandardTemplates)
		r.DELETE("/admin/templates/:id", handleDeleteStandardTemplate)
		r.POST("/admin/templates", handleCreateStandardTemplate)
	})

	// No file, and an empty file, are distinct 400s.
	w := cw3JSONCall(t, r, http.MethodPost, "/admin/templates/import", "")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "No file uploaded")

	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	fw, err := mw.CreateFormFile("file", "empty.yaml")
	require.NoError(t, err)
	require.NoError(t, mw.Close())
	req := httptest.NewRequest(http.MethodPost, "/admin/templates/import", &b)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "empty")

	// A valid YAML upload imports one template (JSON response).
	b.Reset()
	mw = multipart.NewWriter(&b)
	fw, err = mw.CreateFormFile("file", "templates.yaml")
	require.NoError(t, err)
	_, err = fw.Write([]byte(cw3TemplateYAML(name, "Imported via HTTP")))
	require.NoError(t, err)
	require.NoError(t, mw.Close())
	req = httptest.NewRequest(http.MethodPost, "/admin/templates/import", &b)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	resp := cw3JSON(t, rec)
	assert.Equal(t, float64(1), resp["imported"])
	assert.Equal(t, true, resp["success"])

	var tmplID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM standard_template WHERE name = ?`), name).Scan(&tmplID))

	// Export: bad id 400, unknown 404, real template downloads YAML.
	w = cw3JSONCall(t, r, http.MethodGet, "/admin/templates/abc/export", "")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodGet, "/admin/templates/99999999/export", "")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodGet, fmt.Sprintf("/admin/templates/%d/export", tmplID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Header().Get("Content-Disposition"), "template_")
	assert.Contains(t, w.Body.String(), name)

	// Export-all returns a YAML document with a download disposition.
	w = cw3JSONCall(t, r, http.MethodGet, "/admin/templates/export-all", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Header().Get("Content-Disposition"), "templates_export_")

	// Delete: unknown is a 404, the imported template deletes cleanly.
	w = cw3JSONCall(t, r, http.MethodDelete, "/admin/templates/99999999", "")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodDelete, fmt.Sprintf("/admin/templates/%d", tmplID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0, cw3Count(t, `SELECT COUNT(*) FROM standard_template WHERE id = ?`, tmplID))
}

// ---------- attribute relations ----------

func TestCoverageWave3AttributeRelationsUpdateFileAndErrors(t *testing.T) {
	db := isolatedDB(t)
	r := attrRelationsRouter(t)
	suffix := time.Now().UnixNano()
	id := insertAttrRelation(t, fmt.Sprintf("cw3_rel_%d.csv", suffix), "Queue", "State",
		"Queue;State\nMigrations;Open\n", 1)

	// Non-numeric id is a 400 before any lookup.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/ticket-attribute-relations/abc",
		strings.NewReader("")))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// A .txt upload is rejected on extension.
	body, ct := multipartForm(t, nil, uploadFile{
		field: "file", name: "notes.txt", contentType: "text/plain", content: []byte("Queue;State\n"),
	})
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/ticket-attribute-relations/%d", id), body)
	req.Header.Set("Content-Type", ct)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "CSV or Excel")

	// A valid CSV replaces filename, attributes and data.
	body, ct = multipartForm(t, nil, uploadFile{
		field: "file", name: fmt.Sprintf("cw3_rel_new_%d.csv", suffix), contentType: "text/csv",
		content: []byte("Queue;Priority\nMigrations;3 - high\n"),
	})
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/ticket-attribute-relations/%d", id), body)
	req.Header.Set("Content-Type", ct)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, adminFuncJSON(t, w)["success"])
	var attr1, attr2 string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT attribute_1, attribute_2 FROM acl_ticket_attribute_relations WHERE id = ?`), id).Scan(&attr1, &attr2))
	assert.Equal(t, "Queue", attr1)
	assert.Equal(t, "Priority", attr2)

	// dynamic_field_config_update=1 on non-dynamic attributes is a no-op
	// reported as "No changes needed".
	body, ct = multipartForm(t, map[string]string{"dynamic_field_config_update": "1"})
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/ticket-attribute-relations/%d", id), body)
	req.Header.Set("Content-Type", ct)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "No changes needed", adminFuncJSON(t, w)["message"])
}

func TestCoverageWave3AttributeRelationsServiceAutoCreate(t *testing.T) {
	db := isolatedDB(t)
	r := attrRelationsRouter(t)
	suffix := time.Now().UnixNano()
	svcName := fmt.Sprintf("cw3-svc-%d", suffix)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM service WHERE name = ?`), svcName)
	})
	id := insertAttrRelation(t, fmt.Sprintf("cw3_svc_%d.csv", suffix), "Service", "State",
		fmt.Sprintf("Service;State\n%s;Open\n", svcName), 1)

	// Asking the update to add missing values creates the service row.
	body, ct := multipartForm(t, map[string]string{"dynamic_field_config_update": "1"})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/ticket-attribute-relations/%d", id), body)
	req.Header.Set("Content-Type", ct)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 1, cw3Count(t, `SELECT COUNT(*) FROM service WHERE name = ?`, svcName))

	// A second run is idempotent: no duplicate service row.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/ticket-attribute-relations/%d", id), body)
	req.Header.Set("Content-Type", ct)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 1, cw3Count(t, `SELECT COUNT(*) FROM service WHERE name = ?`, svcName))
}

func TestCoverageWave3AttributeRelationsCreateErrors(t *testing.T) {
	r := attrRelationsRouter(t)
	suffix := time.Now().UnixNano()

	// .txt upload rejected.
	body, ct := multipartForm(t, nil, uploadFile{
		field: "file", name: "bad.txt", contentType: "text/plain", content: []byte("x"),
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/ticket-attribute-relations", body)
	req.Header.Set("Content-Type", ct)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Empty CSV is a 400.
	body, ct = multipartForm(t, nil, uploadFile{
		field: "file", name: fmt.Sprintf("cw3_empty_%d.csv", suffix), contentType: "text/csv", content: []byte(""),
	})
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/ticket-attribute-relations", body)
	req.Header.Set("Content-Type", ct)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Header-only CSV has no data rows.
	body, ct = multipartForm(t, nil, uploadFile{
		field: "file", name: fmt.Sprintf("cw3_hdr_%d.csv", suffix), contentType: "text/csv",
		content: []byte("Queue;State\n"),
	})
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/ticket-attribute-relations", body)
	req.Header.Set("Content-Type", ct)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "no data rows")
}

// ---------- wave 3 batch 2: page renders, template API, menu items ----------

func TestCoverageWave3ProcessHTMLPages(t *testing.T) {
	setupTemplateRenderer(t)
	actorID, _ := createIsolatedAgent(t, "cw3procpage")
	suffix := fmt.Sprintf("w3pg%d", time.Now().UnixNano()%1000000000)
	procID := "Process-" + suffix
	cw3CleanupProcess(t, suffix, procID)
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/admin/processes", handleAdminProcesses)
		r.GET("/admin/processes/templates", handleAdminProcessTemplatesPage)
		r.POST("/admin/processes/import", handleAdminProcessImport)
	})

	// Processes list page renders even with no processes of its own.
	w := cw3JSONCall(t, r, http.MethodGet, "/admin/processes", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Templates page renders the lookup-driven form.
	w = cw3JSONCall(t, r, http.MethodGet, "/admin/processes/templates", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Non-JSON form import renders the result page on success.
	w = cw3Form(t, r, http.MethodPost, "/admin/processes/import", url.Values{
		"yaml_content": {cw3ProcessYAML(suffix, procID)},
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), procID)

	// Non-JSON form import of invalid YAML re-renders with the error.
	w = cw3Form(t, r, http.MethodPost, "/admin/processes/import", url.Values{
		"yaml_content": {"Processes: [unclosed"},
	})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
}

func TestCoverageWave3ProcessTemplateAPI(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw3tplapi")
	suffix := fmt.Sprintf("w3tap%d", time.Now().UnixNano()%1000000000)
	procID := "Process-" + suffix
	tplID := "Template-W3-" + suffix
	cw3CleanupProcess(t, suffix, procID)
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/processes/import", HandleAPIImportProcess)
		r.GET("/processes/templates", HandleAPIListProcessTemplates)
		r.POST("/processes/templates", HandleAPICreateProcessTemplate)
		r.GET("/processes/templates/:entity_id", HandleAPIGetProcessTemplate)
		r.PUT("/processes/templates/:entity_id", HandleAPIUpdateProcessTemplate)
		r.DELETE("/processes/templates/:entity_id", HandleAPIDeleteProcessTemplate)
	})

	require.Equal(t, http.StatusOK, cw3Import(t, r, cw3ProcessYAML(suffix, procID), nil).Code)

	// Create with bad JSON and for an unknown process.
	w := cw3JSONCall(t, r, http.MethodPost, "/processes/templates", "{bad")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = cw3JSONCall(t, r, http.MethodPost, "/processes/templates", `{
		"entity_id":"`+tplID+`","process_entity_id":"Process-Nope","name":"Nope",
		"config":{"title":"T","queue_id":1}}`)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// Create, list, get.
	w = cw3JSONCall(t, r, http.MethodPost, "/processes/templates", `{
		"entity_id":"`+tplID+`","process_entity_id":"`+procID+`","name":"API Template",
		"config":{"title":"Hi {{employee}}","queue_id":1,"priority_id":3}}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"placeholders":["employee"]`)

	w = cw3JSONCall(t, r, http.MethodGet, "/processes/templates?process_entity_id="+procID, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), tplID)
	w = cw3JSONCall(t, r, http.MethodGet, "/processes/templates/"+tplID, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "API Template")
	w = cw3JSONCall(t, r, http.MethodGet, "/processes/templates/Template-Nope", "")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// Update via PUT persists the new description.
	w = cw3JSONCall(t, r, http.MethodPut, "/processes/templates/"+tplID, `{
		"process_entity_id":"`+procID+`","name":"API Template","description":"Updated",
		"config":{"title":"Hi {{employee}}","queue_id":1,"priority_id":3}}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "Updated")

	// Delete removes it; a second delete is a 404.
	w = cw3JSONCall(t, r, http.MethodDelete, "/processes/templates/"+tplID, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0, cw3Count(t, `SELECT COUNT(*) FROM pm_process_template WHERE entity_id = ?`, tplID))
	w = cw3JSONCall(t, r, http.MethodDelete, "/processes/templates/"+tplID, "")
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}

func TestCoverageWave3PluginMenuItems(t *testing.T) {
	_, mgr := cw3PluginRouter(t)
	items := GetPluginMenuItems("admin")
	found := false
	for _, it := range items {
		if it.ID == "hello-menu" {
			found = true
			assert.Equal(t, "Hello Plugin", it.Label)
		}
	}
	assert.True(t, found, "hello plugin menu item must be listed")
	assert.Empty(t, GetPluginMenuItems("no-such-location"))
	_ = mgr
}

func TestCoverageWave3CustomerDashboardAndNewTicketRender(t *testing.T) {
	db := isolatedDB(t)
	_, login := zzCreateCustomer(t, "cw3custpage", "unused")
	r := cw3CustomerRouter(t, login, func(r *gin.Engine) {
		r.GET("/customer/dashboard", handleCustomerDashboard(db))
		r.GET("/customer/tickets/new", handleCustomerNewTicket(db))
	})
	for _, path := range []string{"/customer/dashboard", "/customer/tickets/new"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, w.Code, path+": "+w.Body.String())
	}
}
