package api

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/process"
	"github.com/goatkit/goatflow/internal/services"
)

func TestRespondProcessErrorDoesNotLeakInternals(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	respondProcessError(c, fmt.Errorf("%w: secret table scan at /srv/db/internal.sql", process.ErrTicketNotFound))
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.NotContains(t, w.Body.String(), "secret")
	assert.NotContains(t, w.Body.String(), "internal.sql")
	assert.Contains(t, w.Body.String(), `"error":"not found"`)

	// Validation errors keep their field_errors for the UI, but the
	// top-level message stays generic.
	w2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(w2)
	respondProcessError(c2, &process.DialogValidationError{FieldErrors: map[string]string{"Title": "required"}})
	assert.Equal(t, http.StatusUnprocessableEntity, w2.Code)
	assert.Contains(t, w2.Body.String(), "field_errors")
	assert.Contains(t, w2.Body.String(), `"error":"validation failed"`)
}

func TestReadProcessImportPayloadRejectsOversized(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// JSON branch previously skipped the 2 MiB limit.
	payload, err := json.Marshal(map[string]any{"yaml": strings.Repeat("x", maxProcessImportBytes+1)})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/processes/import", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	_, _, err = readProcessImportPayloadFromRequest(c)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "2 MiB")

	// Pasting the YAML in a form field must be limited too.
	form := url.Values{"yaml_content": {strings.Repeat("y", maxProcessImportBytes+1)}}
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/processes/import", strings.NewReader(form.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(w2)
	c2.Request = req2
	_, _, err = readProcessImportPayloadFromRequest(c2)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "2 MiB")

	// Payloads at the limit still pass through.
	ok, err := json.Marshal(map[string]any{"yaml": strings.Repeat("z", maxProcessImportBytes)})
	require.NoError(t, err)
	req3 := httptest.NewRequest(http.MethodPost, "/api/v1/processes/import", bytes.NewReader(ok))
	req3.Header.Set("Content-Type", "application/json")
	w3 := httptest.NewRecorder()
	c3, _ := gin.CreateTestContext(w3)
	c3.Request = req3
	raw, _, err := readProcessImportPayloadFromRequest(c3)
	require.NoError(t, err)
	assert.Len(t, raw, maxProcessImportBytes)
}

// failingConnector returns a DB whose every connection fails, simulating a
// DB outage during the queue-permission check.
type failingConnector struct{}

func (failingConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, errors.New("connection refused")
}
func (failingConnector) Driver() driver.Driver { return failingDriver{} }

type failingDriver struct{}

func (failingDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("connection refused")
}

func TestCheckTemplateInstantiatePermissionFailClosed(t *testing.T) {
	ctx := context.Background()

	// A DB error must surface as an error (handler maps it to 500), never
	// as "allowed".
	badDB := sql.OpenDB(failingConnector{})
	t.Cleanup(func() { _ = badDB.Close() })
	allowed, err := checkTemplateInstantiatePermission(ctx, services.NewPermissionService(badDB), 1, 1)
	require.Error(t, err)
	assert.False(t, allowed)

	allowed, err = checkTemplateInstantiatePermission(ctx, nil, 1, 1)
	require.Error(t, err)
	assert.False(t, allowed)

	db, err := database.GetDB()
	require.NoError(t, err)

	// Admin (user 1) may create in queue 1.
	allowed, err = checkTemplateInstantiatePermission(ctx, services.NewPermissionService(db), 1, 1)
	require.NoError(t, err)
	assert.True(t, allowed)

	// A freshly created user with no group memberships may not.
	userID, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO users (login, pw, first_name, last_name, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 'x', 'NoPerm', 'Agent', 1, NOW(), 1, NOW(), 1) RETURNING id`), "noperm-"+time.Now().Format("150405.000"))
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM users WHERE id = ?`), userID) })
	allowed, err = checkTemplateInstantiatePermission(ctx, services.NewPermissionService(db), int(userID), 1)
	require.NoError(t, err)
	assert.False(t, allowed)
}

func TestPipelineBoardQueueVisibility(t *testing.T) {
	f := newAuthzFixture(t)
	suffix := fmt.Sprintf("qv%d", time.Now().UnixNano()%100000000)
	procID := "Process-QueueVis-" + suffix

	t.Cleanup(func() {
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process WHERE entity_id = ?`), procID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_entity_sync WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_activity WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_transition WHERE entity_id LIKE ?`), "%"+suffix+"%")
	})

	adminTok := testSessionToken(t, 1, "root@localhost", "root@localhost", "Admin", true, 0)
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

	wCreate := send(adminTok, http.MethodPost, "/api/v1/processes/pipelines", map[string]any{
		"entity_id":       procID,
		"name":            "Queue Visibility Pipeline " + suffix,
		"state_entity_id": "S1",
		"stages": []map[string]any{
			{"id": "Stage-1-" + suffix, "name": "Intake"},
			{"id": "Stage-2-" + suffix, "name": "Done"},
		},
	})
	require.Equal(t, http.StatusOK, wCreate.Code, wCreate.Body.String())

	wStart := send(adminTok, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/process/start", f.ticketID), map[string]any{"process_entity_id": procID})
	require.Equal(t, http.StatusOK, wStart.Code, wStart.Body.String())

	// Admin sees the enrolled ticket on the board.
	wAdmin := send(adminTok, http.MethodGet, "/api/v1/processes/"+procID+"/pipeline", nil)
	require.Equal(t, http.StatusOK, wAdmin.Code, wAdmin.Body.String())
	assert.Contains(t, wAdmin.Body.String(), `"total_tickets":1`)

	// The fixture agent belongs to no group and has no queue access: the
	// board must not leak the ticket (queue 1) to it.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/processes/"+procID+"/pipeline", nil)
	req.Header.Set("Accept", "application/json")
	f.agent.apply(req)
	wAgent := httptest.NewRecorder()
	f.router.ServeHTTP(wAgent, req)
	require.Equal(t, http.StatusOK, wAgent.Code, wAgent.Body.String())
	assert.Contains(t, wAgent.Body.String(), `"total_tickets":0`)
	assert.NotContains(t, wAgent.Body.String(), fmt.Sprintf(`"ticket_id":%d`, f.ticketID))
}

func TestStepConditionUnmetReturnsFreshStatus(t *testing.T) {
	f := newAuthzFixture(t)
	suffix := fmt.Sprintf("su%d", time.Now().UnixNano()%100000000)
	procID := "Process-StepUnmet-" + suffix

	t.Cleanup(func() {
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process WHERE entity_id = ?`), procID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_entity_sync WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_activity WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_transition WHERE entity_id LIKE ?`), "%"+suffix+"%")
	})

	adminTok := testSessionToken(t, 1, "root@localhost", "root@localhost", "Admin", true, 0)
	send := func(method, target string, body any) *httptest.ResponseRecorder {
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
		req.Header.Set("Authorization", "Bearer "+adminTok)
		req.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		return w
	}

	wCreate := send(http.MethodPost, "/api/v1/processes/pipelines", map[string]any{
		"entity_id":       procID,
		"name":            "Step Unmet Pipeline " + suffix,
		"state_entity_id": "S1",
		"stages": []map[string]any{
			{
				"id":   "Stage-1-" + suffix,
				"name": "Intake",
				"transitions": []map[string]any{
					{
						"id":              "Tr-Cond-" + suffix,
						"name":            "High Priority Fast-Track",
						"target_stage_id": "Stage-2-" + suffix,
						"condition": map[string]any{
							"linking": "and",
							"fields":  map[string]any{"Priority": map[string]any{"type": "String", "match": "4"}},
						},
					},
				},
			},
			{"id": "Stage-2-" + suffix, "name": "Done"},
		},
	})
	require.Equal(t, http.StatusOK, wCreate.Code, wCreate.Body.String())

	// Fixture ticket priority is 3, so the condition is unmet.
	wStart := send(http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/process/start", f.ticketID), map[string]any{"process_entity_id": procID})
	require.Equal(t, http.StatusOK, wStart.Code, wStart.Body.String())

	wStep := send(http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/process/step", f.ticketID), map[string]any{"transition_entity_id": "Tr-Cond-" + suffix})
	require.Equal(t, http.StatusConflict, wStep.Code, wStep.Body.String())
	// The error response must carry the fresh status so the client can
	// keep condition-unmet buttons disabled.
	assert.Contains(t, wStep.Body.String(), `"available_transitions"`)
	assert.Contains(t, wStep.Body.String(), `"has_conditions":true`)
	assert.Contains(t, wStep.Body.String(), `"matched":false`)
}

func TestCustomerDialogTransitionGate(t *testing.T) {
	f := newAuthzFixture(t)
	suffix := fmt.Sprintf("cg%d", time.Now().UnixNano()%100000000)
	procID := "Process-CustGate-" + suffix
	startActID := "Activity-CustGateStart-" + suffix
	custActID := "Activity-CustGateCust-" + suffix
	doneActID := "Activity-CustGateDone-" + suffix
	custDlgID := "ActivityDialog-CustGate-" + suffix
	trToCust := "Transition-CustGateToCust-" + suffix
	trFinish := "Transition-CustGateFinish-" + suffix
	trFast := "Transition-CustGateFast-" + suffix

	ownerCustLogin := "custgate-" + suffix + "@example.com"
	ownerCustID := custAttInsertCustomer(t, f.db, ownerCustLogin)
	custTicketID := custAttInsertTicket(t, f.db, "CG"+suffix, ownerCustLogin)

	t.Cleanup(func() {
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`), custTicketID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM article WHERE ticket_id = ?`), custTicketID)
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_history WHERE ticket_id = ?`), custTicketID)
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
    Name: Start
  %s:
    EntityID: %s
    Name: Customer Step
    Config:
      ActivityDialog:
        '1': %s
  %s:
    EntityID: %s
    Name: Done
ActivityDialogs:
  %s:
    EntityID: %s
    Name: Customer Reply
    Config:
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
    Name: To Customer
  %s:
    EntityID: %s
    Name: Finish
  %s:
    EntityID: %s
    Name: Fast Track
    Config:
      ConditionLinking: and
      Condition:
        '1':
          Type: and
          Fields:
            Priority:
              Type: String
              Match: '4'
Process:
  EntityID: %s
  Name: Customer Gate Workflow %s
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
        %s:
          ActivityEntityID: %s
`,
		startActID, startActID,
		custActID, custActID, custDlgID,
		doneActID, doneActID,
		custDlgID, custDlgID,
		trToCust, trToCust,
		trFinish, trFinish,
		trFast, trFast,
		procID, suffix, startActID,
		startActID, trToCust, custActID,
		custActID, trFinish, doneActID,
		trFast, doneActID,
	)

	adminTok := testSessionToken(t, 1, "root@localhost", "root@localhost", "Admin", true, 0)
	ownerTok := testSessionToken(t, uint(ownerCustID), ownerCustLogin, ownerCustLogin, "Customer", false, 0)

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

	require.Equal(t, http.StatusOK, sendTok(adminTok, http.MethodPost, "/api/v1/processes/import", map[string]any{"yaml": yamlBody}).Code)
	require.Equal(t, http.StatusOK, sendTok(adminTok, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/process/start", custTicketID), map[string]any{"process_entity_id": procID}).Code)
	require.Equal(t, http.StatusOK, sendTok(adminTok, http.MethodPost, fmt.Sprintf("/api/v1/tickets/%d/process/step", custTicketID), map[string]any{"transition_entity_id": trToCust}).Code)

	// The customer dialog must not expose the condition-gated transition.
	wGet := sendTok(ownerTok, http.MethodGet, fmt.Sprintf("/customer/tickets/%d/process/dialogs/%s", custTicketID, custDlgID), nil)
	require.Equal(t, http.StatusOK, wGet.Code, wGet.Body.String())
	assert.Contains(t, wGet.Body.String(), trFinish)
	assert.NotContains(t, wGet.Body.String(), trFast)

	// A client-supplied condition-gated transition ID is rejected outright
	// (400), not evaluated server-side (which would return 409).
	wBad := sendTok(ownerTok, http.MethodPost, fmt.Sprintf("/customer/tickets/%d/process/dialogs/%s", custTicketID, custDlgID), map[string]any{
		"values":               map[string]any{"Article": "please fast-track"},
		"transition_entity_id": trFast,
	})
	assert.Equal(t, http.StatusBadRequest, wBad.Code, wBad.Body.String())

	// The unconditional transition still works.
	wOK := sendTok(ownerTok, http.MethodPost, fmt.Sprintf("/customer/tickets/%d/process/dialogs/%s", custTicketID, custDlgID), map[string]any{
		"values":               map[string]any{"Article": "confirmed"},
		"transition_entity_id": trFinish,
	})
	require.Equal(t, http.StatusOK, wOK.Code, wOK.Body.String())
	assert.Contains(t, wOK.Body.String(), doneActID)

	// Customer submissions must be attributed to the dedicated system user,
	// not the admin (id 1): the history row written by the submit carries
	// create_by = system user id.
	sysID := resolveCustomerSystemUserID(context.Background(), f.db)
	require.NotEqual(t, 1, sysID)
	var createBy int
	require.NoError(t, f.db.QueryRow(database.ConvertPlaceholders(
		`SELECT create_by FROM ticket_history WHERE ticket_id = ? ORDER BY id DESC LIMIT 1`), custTicketID).Scan(&createBy))
	assert.Equal(t, sysID, createBy)
}

// The system-user resolver is idempotent: repeated calls return the same id,
// and the created row is a distinct, non-admin user.
func TestResolveCustomerSystemUserID_Idempotent(t *testing.T) {
	f := newAuthzFixture(t)
	t.Cleanup(func() {
		_, _ = f.db.Exec(database.ConvertPlaceholders(`DELETE FROM users WHERE login = ?`), systemUserLogin)
	})
	first := resolveCustomerSystemUserID(context.Background(), f.db)
	require.NotEqual(t, 1, first)
	second := resolveCustomerSystemUserID(context.Background(), f.db)
	assert.Equal(t, first, second)
	var login, firstName string
	require.NoError(t, f.db.QueryRow(database.ConvertPlaceholders(
		`SELECT login, first_name FROM users WHERE id = ?`), first).Scan(&login, &firstName))
	assert.Equal(t, systemUserLogin, login)
	assert.Equal(t, "System", firstName)
}
