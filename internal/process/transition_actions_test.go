package process

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/customfields"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/repository"
)

// A non-empty Condition with no evaluable groups (malformed keys, non-map
// entries) must not silently disable the transition guard.
func TestEvaluateTransition_MalformedConditionFailsClosed(t *testing.T) {
	snap := &ticketSnapshot{
		Ticket: &models.Ticket{ID: 42},
		Fields: map[string][]string{"state": {"open"}},
	}
	tr := &Transition{
		EntityID: "T-malformed",
		Config: TransitionConfig{
			Condition: map[string]any{
				"bogus-group": map[string]any{"Type": "and"}, // neither Fields nor Match
			},
		},
	}
	hasCond, matched := evaluateTransition(tr, snap)
	assert.True(t, hasCond)
	assert.False(t, matched)
}

func TestEvaluateTransition_OperatorsAndLinking(t *testing.T) {
	snap := &ticketSnapshot{
		Ticket: &models.Ticket{ID: 42, TicketNumber: "202612210001", Title: "Urgent Server Outage"},
		Fields: map[string][]string{
			"title":                  {"Urgent Server Outage"},
			"priority":               {"4 high", "4"},
			"state":                  {"open", "4"},
			"queue":                  {"Postmaster", "1"},
			"dynamicfield_cost":      {"1250"},
			"dynamicfield_approved":  {"yes"},
			"customfield_region":     {"eu-west"},
		},
	}

	// Unconditional
	hasCond, matched := evaluateTransition(&Transition{EntityID: "T0"}, snap)
	assert.False(t, hasCond)
	assert.True(t, matched)

	// AND across multiple fields
	trAnd := &Transition{
		EntityID: "T1",
		Config: TransitionConfig{
			ConditionLinking: "and",
			Condition: map[string]any{
				"1": map[string]any{
					"Type": "and",
					"Fields": map[string]any{
						"Priority":              map[string]any{"Type": "In", "Match": "4 high, 5 very high"},
						"DynamicField_Approved": map[string]any{"Type": "String", "Match": "yes"},
						"DynamicField_Cost":     map[string]any{"Type": "NumericGT", "Match": "1000"},
						"Title":                 map[string]any{"Type": "Regexp", "Match": `(?i)outage`},
						"CustomField_region":    map[string]any{"Type": "Contains", "Match": "west"},
					},
				},
			},
		},
	}
	hasCond, matched = evaluateTransition(trAnd, snap)
	assert.True(t, hasCond)
	assert.True(t, matched)

	// OR across groups
	trOr := &Transition{
		EntityID: "T2",
		Config: TransitionConfig{
			ConditionLinking: "or",
			Condition: map[string]any{
				"1": map[string]any{
					"Type":   "and",
					"Fields": map[string]any{"State": map[string]any{"Type": "String", "Match": "closed"}},
				},
				"2": map[string]any{
					"Type":   "and",
					"Fields": map[string]any{"DynamicField_Missing": map[string]any{"Type": "Empty", "Match": ""}},
				},
			},
		},
	}
	hasCond, matched = evaluateTransition(trOr, snap)
	assert.True(t, hasCond)
	assert.True(t, matched)

	// XOR fails when both groups true
	trXor := &Transition{
		EntityID: "T3",
		Config: TransitionConfig{
			ConditionLinking: "xor",
			Condition: map[string]any{
				"1": map[string]any{
					"Type":   "and",
					"Fields": map[string]any{"State": map[string]any{"Type": "String", "Match": "open"}},
				},
				"2": map[string]any{
					"Type":   "and",
					"Fields": map[string]any{"DynamicField_Cost": map[string]any{"Type": "NumericLTE", "Match": "2000"}},
				},
			},
		},
	}
	hasCond, matched = evaluateTransition(trXor, snap)
	assert.True(t, hasCond)
	assert.False(t, matched)
}

func TestTransitionsActionsAndPipelines_DBLifecycle(t *testing.T) {
	db := getProcessTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	ticketRepo := repository.NewTicketRepository(db)
	cfRepo := customfields.NewRepositoryWithDB(db)

	suffix := fmt.Sprintf("pl%d", time.Now().UnixNano()%100000000)
	dfName := "PipeDF" + suffix
	cfName := "pipe_cf_" + suffix
	dfID := createTestDynamicField(t, suffix, "PipeDF", "Text", map[string]any{"MaxLength": 40})
	cfID := createTestCustomField(t, suffix, "pipe_cf_")
	ticketID := createTempTestTicket(t, db, suffix)
	procID := "Process-Pipe-" + suffix

	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`), ticketID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article WHERE ticket_id = ?`), ticketID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM gk_custom_field_value WHERE field_id = ?`), cfID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM gk_custom_field_def WHERE id = ?`), cfID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field_value WHERE field_id = ? OR object_id = ?`), dfID, ticketID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field WHERE id = ?`), dfID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process_preferences WHERE process_entity_id = ?`), procID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process WHERE entity_id = ?`), procID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_entity_sync WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_activity WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_transition WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_transition_action WHERE entity_id LIKE ?`), "%"+suffix+"%")
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_history WHERE ticket_id = ?`), ticketID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket WHERE id = ?`), ticketID)
	})

	// Create 3-stage pipeline with conditional Fast-Track branch + automated TransitionActions
	res, err := svc.CreatePipeline(ctx, PipelineCreateRequest{
		EntityID:      procID,
		Name:          "Order Fulfillment " + suffix,
		Description:   "Multi-stage fulfillment pipeline",
		StateEntityID: StateActive,
		Stages: []PipelineStageInput{
			{
				ID:   "Stage-Intake-" + suffix,
				Name: "Intake",
				Transitions: []PipelineTransitionInput{
					{
						ID:            "Tr-Expedite-" + suffix,
						Name:          "Expedite Order",
						TargetStageID: "Stage-Fulfill-" + suffix,
						Condition: &PipelineConditionInput{
							Linking: "and",
							Fields: map[string]PipelineFieldMatch{
								"Priority": {Type: "String", Match: "4"},
							},
						},
						Actions: []PipelineActionInput{
							{
								Name:   "Set State Open",
								Module: "Kernel::System::ProcessManagement::TransitionAction::TicketStateSet",
								Config: map[string]any{"State": "open"},
							},
							{
								Name:   "Set Approval Ref",
								Module: "Kernel::System::ProcessManagement::TransitionAction::DynamicFieldSet",
								Config: map[string]any{dfName: "EXP-<OTRS_TICKET_TicketNumber>"},
							},
							{
								Name:   "Set Estimate Hours",
								Module: "Kernel::System::ProcessManagement::TransitionAction::CustomFieldSet",
								Config: map[string]any{cfName: "42"},
							},
							{
								Name:   "Add Audit Note",
								Module: "Kernel::System::ProcessManagement::TransitionAction::TicketArticleCreate",
								Config: map[string]any{
									"Subject": "Expedited",
									"Body":    "Order <OTRS_TICKET_TicketNumber> auto-expedited via pipeline action.",
								},
							},
						},
					},
					{
						ID:            "Tr-Standard-" + suffix,
						Name:          "Standard Route",
						TargetStageID: "Stage-Fulfill-" + suffix,
					},
				},
			},
			{
				ID:   "Stage-Fulfill-" + suffix,
				Name: "Fulfillment",
				// Omit explicit transitions -> auto-wires sequential transition to Done
			},
			{
				ID:   "Stage-Done-" + suffix,
				Name: "Done",
			},
		},
	}, 1)
	require.NoError(t, err)
	assert.True(t, res.Created)
	assert.Equal(t, 3, res.Activities)
	assert.Equal(t, 3, res.Transitions)
	assert.Equal(t, 4, res.TransitionActions)

	// Start pipeline on ticket (initial priority != 4).
	status, err := svc.StartProcess(ctx, ticketID, procID, 1)
	require.NoError(t, err)
	require.NotNil(t, status.Pipeline)
	assert.Equal(t, 3, status.Pipeline.TotalStages)
	assert.Equal(t, 1, status.Pipeline.CurrentStageIndex)
	assert.Equal(t, "current", status.Pipeline.Stages[0].Status)
	assert.Equal(t, "pending", status.Pipeline.Stages[1].Status)

	// Conditional transition shows Matched=false and cannot be manually forced.
	var expediteTr AvailableTransition
	for _, tr := range status.AvailableTransitions {
		if tr.TransitionEntityID == "Tr-Expedite-"+suffix {
			expediteTr = tr
		}
	}
	assert.True(t, expediteTr.HasConditions)
	assert.False(t, expediteTr.Matched)
	assert.Equal(t, 4, expediteTr.ActionCount)

	_, err = svc.StepProcess(ctx, ticketID, "Tr-Expedite-"+suffix, 1)
	assert.ErrorIs(t, err, ErrTransitionConditionNotMet)

	// EvaluateAndAdvance with unmet conditions does not step.
	evalRes, err := svc.EvaluateAndAdvance(ctx, ticketID, 1)
	require.NoError(t, err)
	assert.False(t, evalRes.Stepped)

	// Update ticket priority to 4 and evaluate -> should automatically advance and execute all 4 TransitionActions!
	require.NoError(t, ticketRepo.UpdatePriority(uint(ticketID), 4, 1))
	evalRes, err = svc.EvaluateAndAdvance(ctx, ticketID, 1)
	require.NoError(t, err)
	assert.True(t, evalRes.Stepped)
	assert.Equal(t, "Tr-Expedite-"+suffix, evalRes.TransitionEntityID)
	assert.Len(t, evalRes.ExecutedActions, 4)
	assert.Equal(t, "Stage-Fulfill-"+suffix, evalRes.Status.ActivityEntityID)
	require.NotNil(t, evalRes.Status.Pipeline)
	assert.Equal(t, "completed", evalRes.Status.Pipeline.Stages[0].Status)
	assert.Equal(t, "current", evalRes.Status.Pipeline.Stages[1].Status)
	assert.Equal(t, 33, evalRes.Status.Pipeline.PercentComplete)

	// Check DynamicFieldSet & CustomFieldSet mutations persisted.
	dfRows, _, _, _ := func() (string, int, int, error) {
		var val string
		qErr := db.QueryRowContext(ctx, database.ConvertPlaceholders(`
			SELECT dfv.value_text FROM dynamic_field_value dfv
			INNER JOIN dynamic_field df ON df.id = dfv.field_id
			WHERE df.name = ? AND dfv.object_id = ?
		`), dfName, ticketID).Scan(&val)
		return val, 0, 0, qErr
	}()
	assert.Contains(t, dfRows, "EXP-")

	cfVals, err := cfRepo.GetValues(customfields.EntityTicket, int64(ticketID), []string{cfName})
	require.NoError(t, err)
	assert.EqualValues(t, 42, cfVals[cfName])

	// Check ProcessTransitionAction history recorded.
	entries, err := ticketRepo.GetTicketHistoryEntries(uint(ticketID), 30)
	require.NoError(t, err)
	actionHistory := 0
	for _, e := range entries {
		if e.HistoryType == HistoryTypeTransitionAction {
			actionHistory++
		}
	}
	assert.Equal(t, 4, actionHistory)

	// Check pipeline board shows ticket in stage 2 (Fulfillment).
	board, err := svc.GetProcessPipelineBoard(ctx, procID)
	require.NoError(t, err)
	assert.Equal(t, 1, board.TotalTickets)
	assert.Equal(t, 0, board.CompletedTickets)
	assert.Equal(t, 1, board.Stages[1].TicketCount)
	assert.Equal(t, ticketID, board.Stages[1].Tickets[0].TicketID)

	// Advance final auto-wired transition to Done -> 100% completion.
	require.Len(t, evalRes.Status.AvailableTransitions, 1)
	finalStatus, err := svc.StepProcess(ctx, ticketID, evalRes.Status.AvailableTransitions[0].TransitionEntityID, 1)
	require.NoError(t, err)
	assert.True(t, finalStatus.IsComplete)
	assert.Equal(t, 100, finalStatus.Pipeline.PercentComplete)

	board, err = svc.GetProcessPipelineBoard(ctx, procID)
	require.NoError(t, err)
	assert.Equal(t, 1, board.CompletedTickets)
	assert.Equal(t, 100, board.CompletionPercent)
}
