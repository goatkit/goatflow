package process

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/customfields"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/repository"
)

func createTestDynamicField(t *testing.T, suffix, name, fieldType string, cfg any) int {
	t.Helper()
	db := getProcessTestDB(t)
	cfgBytes, err := MarshalConfigYAML(cfg)
	require.NoError(t, err)
	now := time.Now().UTC()
	fullName := name + suffix

	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO dynamic_field (
			internal_field, name, label, field_order,
			field_type, object_type, config, valid_id,
			create_time, create_by, change_time, change_by
		) VALUES (0, ?, ?, 99, ?, 'Ticket', ?, 1, ?, 1, ?, 1)
	`), fullName, "Approval Code "+suffix, fieldType, cfgBytes, now, now)
	require.NoError(t, err)

	var id int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`
		SELECT id FROM dynamic_field WHERE name = ?
	`), fullName).Scan(&id))
	return id
}

func createTestCustomField(t *testing.T, suffix, name string) int64 {
	t.Helper()
	db := getProcessTestDB(t)
	cfRepo := customfields.NewRepositoryWithDB(db)
	minVal := float64(1)
	maxVal := float64(100000)
	cfgBytes, err := json.Marshal(customfields.FieldConfig{Min: &minVal, Max: &maxVal})
	require.NoError(t, err)
	raw := json.RawMessage(cfgBytes)

	id, err := cfRepo.CreateDef(&customfields.FieldDef{
		Name:       name + suffix,
		Label:      "Estimated Cost " + suffix,
		EntityType: customfields.EntityTicket,
		FieldType:  customfields.FieldInteger,
		OwnerType:  customfields.OwnerAdmin,
		Section:    "workflow",
		FieldOrder: 10,
		Required:   false,
		Config:     &raw,
		ValidID:    1,
	}, 1)
	require.NoError(t, err)
	return id
}

func dialogWorkflowYAML(suffix, dfName, cfName string) []byte {
	return []byte(fmt.Sprintf(`---
Activities:
  Activity-Triage-%s:
    EntityID: Activity-Triage-%s
    Name: Agent Triage
    Config:
      ActivityDialog:
        '1': ActivityDialog-Agent-%s
  Activity-Customer-%s:
    EntityID: Activity-Customer-%s
    Name: Customer Confirm
    Config:
      ActivityDialog:
        '1': ActivityDialog-Customer-%s
  Activity-Done-%s:
    EntityID: Activity-Done-%s
    Name: Done
    Config: {}
ActivityDialogs:
  ActivityDialog-Agent-%s:
    EntityID: ActivityDialog-Agent-%s
    Name: Triage Form
    Config:
      DescriptionShort: Complete triage
      SubmitAdviceText: Fill all mandatory fields before advancing.
      SubmitButtonText: Save & Send
      Interface:
        - AgentInterface
      FieldOrder:
        - Title
        - Priority
        - Article
        - DynamicField_%s
        - CustomField_%s
        - State
      Fields:
        Title:
          Display: '2'
          DescriptionShort: Summary Title
        Priority:
          Display: '2'
        Article:
          Display: '2'
          Config:
            IsVisibleForCustomer: 0
            CommunicationChannel: Internal
        DynamicField_%s:
          Display: '2'
        CustomField_%s:
          Display: '2'
        State:
          Display: '0'
          DefaultValue: open
  ActivityDialog-Customer-%s:
    EntityID: ActivityDialog-Customer-%s
    Name: Customer Reply Form
    Config:
      DescriptionShort: Confirm details
      SubmitButtonText: Confirm
      Interface:
        - CustomerInterface
      FieldOrder:
        - Queue
        - Article
        - DynamicField_%s
      Fields:
        Queue:
          Display: '1'
        Article:
          Display: '2'
        DynamicField_%s:
          Display: '1'
Transitions:
  Transition-ToCustomer-%s:
    EntityID: Transition-ToCustomer-%s
    Name: Send to Customer
    Config: {}
  Transition-Finish-%s:
    EntityID: Transition-Finish-%s
    Name: Finish
    Config: {}
Process:
  EntityID: Process-%s
  Name: Dialog Test Process %s
  StateEntityID: S1
  Config:
    Description: Workflow with agent & customer dialogs
    StartActivity: Activity-Triage-%s
    StartActivityDialog: ActivityDialog-Agent-%s
    Path:
      Activity-Triage-%s:
        Transition-ToCustomer-%s:
          ActivityEntityID: Activity-Customer-%s
      Activity-Customer-%s:
        Transition-Finish-%s:
          ActivityEntityID: Activity-Done-%s
`,
		suffix, suffix, suffix,
		suffix, suffix, suffix,
		suffix, suffix,
		suffix, suffix, dfName, cfName, dfName, cfName,
		suffix, suffix, dfName, dfName,
		suffix, suffix, suffix, suffix,
		suffix, suffix, suffix, suffix,
		suffix, suffix, suffix,
		suffix, suffix, suffix,
	))
}

func TestActivityDialogs_ValidationPersistenceAndCustomerInterface(t *testing.T) {
	db := getProcessTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	ticketRepo := repository.NewTicketRepository(db)
	cfRepo := customfields.NewRepositoryWithDB(db)

	suffix := fmt.Sprintf("dl%d", time.Now().UnixNano()%100000000)
	dfID := createTestDynamicField(t, suffix, "ProcCode", "Text", map[string]any{
		"MaxLength": 16,
		"RegExList": []map[string]string{
			{"Value": `^APR-[0-9]{3}$`, "ErrorMessage": "Must match APR-NNN"},
		},
	})
	cfID := createTestCustomField(t, suffix, "proc_cost_")
	ticketID := createTempTestTicket(t, db, suffix)

	dfName := "ProcCode" + suffix
	cfName := "proc_cost_" + suffix
	agentDialogID := "ActivityDialog-Agent-" + suffix
	custDialogID := "ActivityDialog-Customer-" + suffix

	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`), ticketID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article WHERE ticket_id = ?`), ticketID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM gk_custom_field_value WHERE field_id = ?`), cfID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM gk_custom_field_def WHERE id = ?`), cfID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field_value WHERE field_id = ? OR object_id = ?`), dfID, ticketID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field WHERE id = ?`), dfID)
		cleanupProcessTestEntities(t, db, suffix, ticketID)
	})

	_, err := svc.ImportYAML(ctx, dialogWorkflowYAML(suffix, dfName, cfName), ImportOptions{UserID: 1})
	require.NoError(t, err)

	status, err := svc.StartProcess(ctx, ticketID, "Process-"+suffix, 1)
	require.NoError(t, err)
	require.Len(t, status.AvailableDialogs, 1)
	assert.Equal(t, agentDialogID, status.AvailableDialogs[0].EntityID)

	// Customer interface must NOT see AgentInterface dialog.
	custStatus, err := svc.GetTicketProcessForInterface(ctx, ticketID, InterfaceCustomer)
	require.NoError(t, err)
	assert.Empty(t, custStatus.AvailableDialogs)

	// Customer cannot open agent dialog.
	_, err = svc.GetActivityDialog(ctx, ticketID, agentDialogID, InterfaceCustomer)
	assert.ErrorIs(t, err, ErrDialogForbidden)

	// Agent loads dialog spec cleanly in FieldOrder.
	spec, err := svc.GetActivityDialog(ctx, ticketID, agentDialogID, InterfaceAgent)
	require.NoError(t, err)
	assert.Equal(t, "Save & Send", spec.SubmitButtonText)
	assert.Equal(t, "Transition-ToCustomer-"+suffix, spec.AutoAdvanceTransitionID)
	require.Len(t, spec.Fields, 6)
	assert.Equal(t, "Title", spec.Fields[0].Key)
	assert.Equal(t, "DynamicField_"+dfName, spec.Fields[3].Key)
	assert.Equal(t, "CustomField_"+cfName, spec.Fields[4].Key)
	assert.True(t, spec.Fields[5].Hidden)

	// Submitting missing / invalid fields returns DialogValidationError without mutating DB.
	_, err = svc.SubmitActivityDialog(ctx, DialogSubmitRequest{
		TicketID:       ticketID,
		DialogEntityID: agentDialogID,
		Interface:      InterfaceAgent,
		Values: map[string]any{
			"Title":                  "",
			"DynamicField_" + dfName: "BAD",
			"CustomField_" + cfName:  "not-a-number",
		},
		ActorUserID: 1,
	})
	require.Error(t, err)
	var valErr *DialogValidationError
	require.ErrorAs(t, err, &valErr)
	assert.Contains(t, valErr.FieldErrors, "Title")
	assert.Contains(t, valErr.FieldErrors, "Article")
	assert.Contains(t, valErr.FieldErrors["DynamicField_"+dfName], "Must match APR-NNN")
	assert.Contains(t, valErr.FieldErrors, "CustomField_"+cfName)

	// Valid agent dialog submission updates ticket, article, OTRS DF, GoatKit CF, hidden State, and auto-steps.
	res, err := svc.SubmitActivityDialog(ctx, DialogSubmitRequest{
		TicketID:       ticketID,
		DialogEntityID: agentDialogID,
		Interface:      InterfaceAgent,
		Values: map[string]any{
			"Title":    "Approved Hardware Request " + suffix,
			"Priority": "3",
			"Article": map[string]any{
				"subject": "Triage Completed",
				"body":    "Approved by agent via dialog.",
			},
			"DynamicField_" + dfName: "APR-402",
			"CustomField_" + cfName:  "1500",
		},
		ActorUserID: 1,
	})
	require.NoError(t, err)
	assert.True(t, res.Stepped)
	assert.Greater(t, res.ArticleID, 0)
	assert.Equal(t, "Activity-Customer-"+suffix, res.Status.ActivityEntityID)

	updatedTicket, err := ticketRepo.GetByID(uint(ticketID))
	require.NoError(t, err)
	assert.Equal(t, "Approved Hardware Request "+suffix, updatedTicket.Title)

	cfVals, err := cfRepo.GetValues(customfields.EntityTicket, int64(ticketID), []string{cfName})
	require.NoError(t, err)
	assert.EqualValues(t, 1500, cfVals[cfName])

	// Now in Activity-Customer: customer interface sees the customer dialog and strips Queue!
	custSpec, err := svc.GetActivityDialog(ctx, ticketID, custDialogID, InterfaceCustomer)
	require.NoError(t, err)
	for _, f := range custSpec.Fields {
		assert.NotEqual(t, "Queue", f.Key, "customer dialog must never expose Queue")
	}

	// Customer attempting to inject Queue must be rejected with ErrDialogForbidden.
	_, err = svc.SubmitActivityDialog(ctx, DialogSubmitRequest{
		TicketID:       ticketID,
		DialogEntityID: custDialogID,
		Interface:      InterfaceCustomer,
		Values: map[string]any{
			"Queue":   "1",
			"Article": "Attempted queue spoof",
		},
		ActorUserID:   1,
		CustomerLogin: "cust@example.com",
		CustomerEmail: "cust@example.com",
	})
	assert.ErrorIs(t, err, ErrDialogForbidden)

	// Valid customer submission creates a customer-visible customer-sender article and finishes process.
	custRes, err := svc.SubmitActivityDialog(ctx, DialogSubmitRequest{
		TicketID:       ticketID,
		DialogEntityID: custDialogID,
		Interface:      InterfaceCustomer,
		Values: map[string]any{
			"Article":                "Customer confirmed delivery.",
			"DynamicField_" + dfName: "APR-402",
		},
		ActorUserID:   1,
		CustomerLogin: "cust@example.com",
		CustomerEmail: "cust@example.com",
	})
	require.NoError(t, err)
	assert.True(t, custRes.Stepped)
	assert.True(t, custRes.Status.IsComplete)
	assert.Equal(t, "Activity-Done-"+suffix, custRes.Status.ActivityEntityID)

	var senderTypeID, isVis int
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT article_sender_type_id, is_visible_for_customer FROM article WHERE id = ?
	`), custRes.ArticleID).Scan(&senderTypeID, &isVis))
	assert.Equal(t, 3, senderTypeID)
	assert.Equal(t, 1, isVis)

	// Verify ProcessDialogSubmit history entries exist.
	entries, err := ticketRepo.GetTicketHistoryEntries(uint(ticketID), 25)
	require.NoError(t, err)
	dialogSubmits := 0
	for _, e := range entries {
		if e.HistoryType == HistoryTypeDialogSubmit {
			dialogSubmits++
		}
	}
	assert.Equal(t, 2, dialogSubmits)
}
