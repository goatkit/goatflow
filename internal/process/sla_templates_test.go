package process

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/customfields"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/repository"
	"github.com/goatkit/goatflow/internal/services/escalation"
	"github.com/goatkit/goatflow/internal/ticketnumber"
)

func getProcessTemplateTestDB(t *testing.T) *repository.TicketRepository {
	t.Helper()
	db := getProcessTestDB(t)
	var count int
	err := db.QueryRow(database.ConvertPlaceholders(`
		SELECT COUNT(*) FROM information_schema.tables WHERE table_name = 'pm_process_template'
	`)).Scan(&count)
	if err != nil || count == 0 {
		t.Skipf("pm_process_template table not found (count=%d, err=%v)", count, err)
	}
	return repository.NewTicketRepository(db)
}

func TestExtractAndInterpolateTemplateVars(t *testing.T) {
	cfg := ProcessTemplateConfig{
		Title: "Onboard {{ employee }} in {{region}}",
		Body:  "Manager: {{manager}}, Employee: {{employee}}",
		DynamicFields: map[string]string{
			"Dept": "{{department}}",
		},
		CustomFields: map[string]any{
			"location": "{{office}}",
			"seats":    4,
		},
	}
	placeholders := extractTemplatePlaceholders(cfg)
	assert.Equal(t, []string{"department", "employee", "manager", "office", "region"}, placeholders)

	rendered := interpolateTemplateVars(cfg.Title, map[string]string{
		"employee": "Ada Lovelace",
		"region":   "EMEA",
	})
	assert.Equal(t, "Onboard Ada Lovelace in EMEA", rendered)
}

func TestProcessStepSLAAndEscalationLifecycle(t *testing.T) {
	db := getProcessTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	sfx := fmt.Sprintf("%d", time.Now().UnixNano()%1000000000)
	procID := "Process-SLA-" + sfx
	stage1 := "Activity-SLA-1-" + sfx
	stage2 := "Activity-SLA-2-" + sfx

	t.Cleanup(func() {
		_ = svc.DeleteProcess(ctx, procID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_entity_sync WHERE entity_id LIKE ?`), "%"+sfx+"%")
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_activity WHERE entity_id LIKE ?`), "%"+sfx+"%")
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_transition WHERE entity_id LIKE ?`), "%"+sfx+"%")
	})

	_, err := svc.CreatePipeline(ctx, PipelineCreateRequest{
		EntityID:      procID,
		Name:          "Step SLA Pipeline " + sfx,
		StateEntityID: StateActive,
		Stages: []PipelineStageInput{
			{
				ID:   stage1,
				Name: "Review",
				SLA: &StepSLAConfig{
					DeadlineMinutes: 20,
					NotifyPercent:   50,
				},
			},
			{
				ID:   stage2,
				Name: "Done",
			},
		},
	}, 1)
	require.NoError(t, err)

	if genName, _ := repository.TicketNumberGeneratorInfo(); genName == "" {
		gen, gErr := ticketnumber.Resolve("DateChecksum", "10", nil)
		require.NoError(t, gErr)
		repository.SetTicketNumberGenerator(gen, ticketnumber.NewDBStore(db, "10"))
	}

	now := time.Now().UTC()
	ownerID := 1
	typeID := 1
	ticketRepo := repository.NewTicketRepository(db)
	tkt := &models.Ticket{
		Title:             "Step SLA Test " + sfx,
		QueueID:           1,
		TypeID:            &typeID,
		TicketLockID:      1,
		TicketStateID:     1,
		TicketPriorityID:  3,
		UserID:            &ownerID,
		ResponsibleUserID: &ownerID,
		CreateBy:          1,
		ChangeBy:          1,
		CreateTime:        now,
		ChangeTime:        now,
	}
	require.NoError(t, ticketRepo.Create(tkt))
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field_value WHERE object_id = ?`), tkt.ID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_history WHERE ticket_id = ?`), tkt.ID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`), tkt.ID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article WHERE ticket_id = ?`), tkt.ID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket WHERE id = ?`), tkt.ID)
	})

	status, err := svc.StartProcess(ctx, tkt.ID, procID, 1)
	require.NoError(t, err)
	require.NotNil(t, status.StepSLA)
	require.NotNil(t, status.StepSLA.DeadlineAt)
	require.NotNil(t, status.StepSLA.NotifyAt)
	assert.Equal(t, 20, status.StepSLA.DeadlineMinutes)
	assert.False(t, status.StepSLA.Breached)

	var escTime int64
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`
		SELECT escalation_time FROM ticket WHERE id = ?
	`), tkt.ID).Scan(&escTime))
	assert.Equal(t, status.StepSLA.DeadlineAt.Unix(), escTime)

	// Update step SLA dynamically and verify live enrolled ticket index updates.
	updatedSteps, err := svc.SetProcessStepSLAs(ctx, procID, map[string]StepSLAConfig{
		stage1: {
			DeadlineMinutes: 45,
			NotifyPercent:   80,
		},
	}, 1)
	require.NoError(t, err)
	require.Len(t, updatedSteps, 2)
	assert.Equal(t, 45, updatedSteps[0].SLA.DeadlineMinutes)

	refreshed, err := svc.GetTicketProcess(ctx, tkt.ID)
	require.NoError(t, err)
	require.NotNil(t, refreshed.StepSLA)
	assert.Equal(t, 45, refreshed.StepSLA.DeadlineMinutes)
	assert.Greater(t, refreshed.StepSLA.DeadlineAt.Unix(), escTime)

	// Simulate an overdue step deadline during business hours (Mon 10:00 UTC) and check escalation events.
	monMorning := time.Date(2026, 1, 12, 10, 0, 0, 0, time.UTC)
	require.NoError(t, svc.Repository().SetTicketStepSLAFields(
		ctx,
		tkt.ID,
		monMorning.Add(-30*time.Minute).Unix(),
		monMorning.Add(-5*time.Minute).Unix(),
		monMorning.Add(-15*time.Minute).Unix(),
		"",
		1,
	))
	escSvc := escalation.NewService(db, escalation.WithClock(func() time.Time { return monMorning }))
	require.NoError(t, escSvc.TicketEscalationIndexBuild(ctx, tkt.ID, 1))
	events, err := escSvc.CheckEscalations(ctx, 0)
	require.NoError(t, err)
	var stepStarted bool
	for _, ev := range events {
		if ev.TicketID == tkt.ID && ev.Name == "EscalationStepTimeStart" {
			stepStarted = true
		}
	}
	assert.True(t, stepStarted, "expected EscalationStepTimeStart event for overdue step deadline")

	// Advance to terminal Done stage -> clears escalation_time and writes EscalationStepTimeStop.
	status, err = svc.StepProcess(ctx, tkt.ID, refreshed.AvailableTransitions[0].TransitionEntityID, 1)
	require.NoError(t, err)
	assert.True(t, status.IsComplete)
	assert.Nil(t, status.StepSLA)

	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`
		SELECT escalation_time FROM ticket WHERE id = ?
	`), tkt.ID).Scan(&escTime))
	assert.Equal(t, int64(0), escTime)

	var stopCount int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`
		SELECT COUNT(*) FROM ticket_history th
		JOIN ticket_history_type tht ON tht.id = th.history_type_id
		WHERE th.ticket_id = ? AND tht.name = 'EscalationStepTimeStop'
	`), tkt.ID).Scan(&stopCount))
	assert.GreaterOrEqual(t, stopCount, 1)
}

func TestProcessTemplates_CRUDAndInstantiate(t *testing.T) {
	_ = getProcessTemplateTestDB(t)
	db := getProcessTestDB(t)
	ctx := context.Background()
	svc := NewService(db)

	sfx := fmt.Sprintf("st%d", time.Now().UnixNano()%100000000)
	procID := "Process-Tpl-" + sfx
	stage1 := "Activity-Tpl-1-" + sfx
	stage2 := "Activity-Tpl-2-" + sfx
	tplID := "Template-E2E-" + sfx
	dfName := "TplDF" + sfx
	cfName := "tpl_cf_" + sfx

	// Create temporary dynamic field & custom field using shared test helpers.
	dfID := createTestDynamicField(t, sfx, "TplDF", "Text", map[string]any{"MaxLength": 40})
	cfID := createTestCustomField(t, sfx, "tpl_cf_")
	cfRepo := customfields.NewRepositoryWithDB(db)

	var createdTicketID int
	t.Cleanup(func() {
		if createdTicketID > 0 {
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM gk_custom_field_value WHERE field_id = ? AND entity_id = ?`), cfID, createdTicketID)
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field_value WHERE object_id = ?`), createdTicketID)
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_history WHERE ticket_id = ?`), createdTicketID)
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`), createdTicketID)
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article WHERE ticket_id = ?`), createdTicketID)
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket WHERE id = ?`), createdTicketID)
		}
		_ = svc.DeleteProcessTemplate(ctx, tplID)
		_ = svc.DeleteProcess(ctx, procID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_entity_sync WHERE entity_id LIKE ?`), "%"+sfx+"%")
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_activity WHERE entity_id LIKE ?`), "%"+sfx+"%")
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_transition WHERE entity_id LIKE ?`), "%"+sfx+"%")
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field WHERE id = ?`), dfID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM gk_custom_field_def WHERE id = ?`), cfID)
	})

	_, err := svc.CreatePipeline(ctx, PipelineCreateRequest{
		EntityID:      procID,
		Name:          "Onboarding Pipeline " + sfx,
		StateEntityID: StateActive,
		Stages: []PipelineStageInput{
			{
				ID:   stage1,
				Name: "IT Setup",
				SLA:  &StepSLAConfig{DeadlineMinutes: 45, NotifyPercent: 75},
			},
			{
				ID:   stage2,
				Name: "Complete",
			},
		},
	}, 1)
	require.NoError(t, err)

	autoStart := true
	saved, err := svc.SaveProcessTemplate(ctx, ProcessTemplateUpsertRequest{
		EntityID:        tplID,
		ProcessEntityID: procID,
		Name:            "Employee Onboarding " + sfx,
		Description:     "Initial onboarding template",
		Config: ProcessTemplateConfig{
			Title:      "Onboard {{employee}}",
			Body:       "Provision access for {{employee}} in {{region}}.",
			QueueID:    1,
			PriorityID: 4,
			DynamicFields: map[string]string{
				dfName: "{{region}}",
			},
			CustomFields: map[string]any{
				cfName: 3,
			},
			AutoStart: &autoStart,
		},
	}, 1)
	require.NoError(t, err)
	assert.Equal(t, tplID, saved.EntityID)
	assert.Equal(t, []string{"employee", "region"}, saved.Placeholders)

	list, err := svc.ListProcessTemplates(ctx, procID, true)
	require.NoError(t, err)
	require.Len(t, list, 1)

	saved, err = svc.SaveProcessTemplate(ctx, ProcessTemplateUpsertRequest{
		EntityID:        tplID,
		ProcessEntityID: procID,
		Name:            "Employee Onboarding " + sfx,
		Description:     "Updated description",
		Config:          saved.Config,
	}, 1)
	require.NoError(t, err)
	assert.Equal(t, "Updated description", saved.Description)

	res, err := svc.InstantiateTemplate(ctx, tplID, InstantiateTemplateRequest{
		Variables: map[string]string{
			"employee": "Grace Hopper",
			"region":   "US-East",
		},
	}, 1)
	require.NoError(t, err)
	require.Greater(t, res.TicketID, 0)
	createdTicketID = res.TicketID

	assert.Equal(t, "Onboard Grace Hopper", res.Title)
	assert.Greater(t, res.ArticleID, 0)
	require.NotNil(t, res.ProcessStatus)
	assert.Equal(t, procID, res.ProcessStatus.ProcessEntityID)
	assert.Equal(t, stage1, res.ProcessStatus.ActivityEntityID)
	require.NotNil(t, res.ProcessStatus.StepSLA)
	assert.Equal(t, 45, res.ProcessStatus.StepSLA.DeadlineMinutes)
	assert.Contains(t, res.AppliedDynamicFields, dfName)
	assert.Contains(t, res.AppliedCustomFields, cfName)

	var escTime int64
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`
		SELECT escalation_time FROM ticket WHERE id = ?
	`), createdTicketID).Scan(&escTime))
	assert.Greater(t, escTime, int64(0))

	_, valRaw, err := svc.loadOTRSDynamicFieldAndValue(ctx, dfName, createdTicketID)
	require.NoError(t, err)
	assert.Equal(t, "US-East", strings.TrimSpace(scalarString(valRaw)))

	cfVals, err := cfRepo.GetValues(customfields.EntityTicket, int64(createdTicketID), []string{cfName})
	require.NoError(t, err)
	assert.EqualValues(t, 3, cfVals[cfName])

	require.NoError(t, svc.DeleteProcessTemplate(ctx, tplID))
	_, err = svc.GetProcessTemplate(ctx, tplID)
	assert.ErrorIs(t, err, ErrTemplateNotFound)
}
