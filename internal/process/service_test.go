package process

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/repository"
)

func getProcessTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.GetDB()
	if err != nil || db == nil {
		t.Skip("Test database not available — skipping process DB integration test")
	}
	var count int
	err = db.QueryRow(database.ConvertPlaceholders(`
		SELECT COUNT(*) FROM information_schema.tables WHERE table_name = 'pm_process'
	`)).Scan(&count)
	if err != nil || count == 0 {
		t.Skipf("pm_process table not found (count=%d, err=%v)", count, err)
	}
	return db
}

func uniqueTestProcessYAML(suffix string, stateID string) []byte {
	return []byte(fmt.Sprintf(`---
Activities:
  Activity-Triage-%s:
    EntityID: Activity-Triage-%s
    Name: Triage %s
    Config:
      ActivityDialog:
        '1': ActivityDialog-Intake-%s
  Activity-Approval-%s:
    EntityID: Activity-Approval-%s
    Name: Approval %s
    Config: {}
  Activity-Done-%s:
    EntityID: Activity-Done-%s
    Name: Done %s
    Config: {}
ActivityDialogs:
  ActivityDialog-Intake-%s:
    EntityID: ActivityDialog-Intake-%s
    Name: Intake Dialog %s
    Config:
      SubmitButtonText: Continue
Transitions:
  Transition-Approve-%s:
    EntityID: Transition-Approve-%s
    Name: Approve
    Config: {}
  Transition-FastTrack-%s:
    EntityID: Transition-FastTrack-%s
    Name: Fast-Track
    Config: {}
  Transition-Complete-%s:
    EntityID: Transition-Complete-%s
    Name: Complete
    Config: {}
Process:
  EntityID: Process-%s
  Name: Test Workflow %s
  StateEntityID: %s
  Layout:
    Activity-Triage-%s:
      Left: '100'
      Top: '100'
  Config:
    Description: Automated process engine integration test
    StartActivity: Activity-Triage-%s
    StartActivityDialog: ActivityDialog-Intake-%s
    Path:
      Activity-Triage-%s:
        Transition-Approve-%s:
          ActivityEntityID: Activity-Approval-%s
        Transition-FastTrack-%s:
          ActivityEntityID: Activity-Done-%s
      Activity-Approval-%s:
        Transition-Complete-%s:
          ActivityEntityID: Activity-Done-%s
`,
		suffix, suffix, suffix, suffix,
		suffix, suffix, suffix,
		suffix, suffix, suffix,
		suffix, suffix, suffix,
		suffix, suffix,
		suffix, suffix,
		suffix, suffix,
		suffix, suffix, stateID,
		suffix,
		suffix, suffix,
		suffix, suffix, suffix,
		suffix, suffix,
		suffix, suffix, suffix,
	))
}

func createTempTestTicket(t *testing.T, db *sql.DB, suffix string) int {
	t.Helper()
	now := time.Now().UTC()
	tn := fmt.Sprintf("99%s", suffix)
	if len(tn) > 40 {
		tn = tn[:40]
	}

	var queueID, typeID, prioID, stateID, userID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT MIN(id) FROM queue WHERE valid_id = 1`)).Scan(&queueID))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT MIN(id) FROM ticket_type WHERE valid_id = 1`)).Scan(&typeID))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT MIN(id) FROM ticket_priority WHERE valid_id = 1`)).Scan(&prioID))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT MIN(id) FROM ticket_state WHERE valid_id = 1`)).Scan(&stateID))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT MIN(id) FROM users WHERE valid_id = 1`)).Scan(&userID))

	query := database.ConvertPlaceholders(`
		INSERT INTO ticket (
			tn, title, queue_id, ticket_lock_id, type_id, user_id, responsible_user_id,
			ticket_priority_id, ticket_state_id,
			timeout, until_time, escalation_time, escalation_update_time, escalation_response_time, escalation_solution_time,
			create_time, create_by, change_time, change_by
		) VALUES (?, ?, ?, 1, ?, ?, ?, ?, ?, 0, 0, 0, 0, 0, 0, ?, ?, ?, ?)
	`)
	_, err := db.Exec(query, tn, "Process test ticket "+suffix, queueID, typeID, userID, userID, prioID, stateID, now, userID, now, userID)
	require.NoError(t, err)

	var ticketID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM ticket WHERE tn = ?`), tn).Scan(&ticketID))
	return ticketID
}

func cleanupProcessTestEntities(t *testing.T, db *sql.DB, suffix string, ticketIDs ...int) {
	t.Helper()
	for _, tid := range ticketIDs {
		if tid > 0 {
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_history WHERE ticket_id = ?`), tid)
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field_value WHERE object_id = ?`), tid)
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket WHERE id = ?`), tid)
		}
	}
	procID := "Process-" + suffix
	_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process_preferences WHERE process_entity_id = ?`), procID)
	_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_process WHERE entity_id = ?`), procID)
	_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_entity_sync WHERE entity_id LIKE ?`), "%"+suffix)
	_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_activity WHERE entity_id LIKE ?`), "%"+suffix)
	_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_activity_dialog WHERE entity_id LIKE ?`), "%"+suffix)
	_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_transition WHERE entity_id LIKE ?`), "%"+suffix)
	_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM pm_transition_action WHERE entity_id LIKE ?`), "%"+suffix)
}

func TestService_ImportStartStepAndHistory(t *testing.T) {
	db := getProcessTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	ticketRepo := repository.NewTicketRepository(db)

	suffix := fmt.Sprintf("P%d", time.Now().UnixNano()%1000000000)
	ticketID := createTempTestTicket(t, db, suffix)
	t.Cleanup(func() {
		cleanupProcessTestEntities(t, db, suffix, ticketID)
	})

	yamlData := uniqueTestProcessYAML(suffix, StateActive)

	// Dry run should validate without persisting.
	dryRes, err := svc.ImportYAML(ctx, yamlData, ImportOptions{DryRun: true, UserID: 1})
	require.NoError(t, err)
	assert.True(t, dryRes.DryRun)
	assert.True(t, dryRes.Created)
	assert.Equal(t, 3, dryRes.Activities)
	assert.Equal(t, 3, dryRes.Transitions)

	_, err = svc.LoadProcess(ctx, "Process-"+suffix)
	assert.ErrorIs(t, err, ErrProcessNotFound)

	// Actual import persists entities and canonical YAML blobs.
	impRes, err := svc.ImportYAML(ctx, yamlData, ImportOptions{UserID: 1})
	require.NoError(t, err)
	assert.False(t, impRes.DryRun)
	assert.True(t, impRes.Created)

	// Re-import without overwrite must fail with ErrProcessExists.
	_, err = svc.ImportYAML(ctx, yamlData, ImportOptions{Overwrite: false, UserID: 1})
	assert.ErrorIs(t, err, ErrProcessExists)

	// Verify stored pm_process.config and layout are canonical YAML (not JSON).
	var storedLayout, storedConfig []byte
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT layout, config FROM pm_process WHERE entity_id = ?
	`), "Process-"+suffix).Scan(&storedLayout, &storedConfig))
	assert.False(t, strings.HasPrefix(strings.TrimSpace(string(storedConfig)), "{"))
	assert.Contains(t, string(storedConfig), "StartActivity:")

	// Start process on existing ticket.
	status, err := svc.StartProcess(ctx, ticketID, "Process-"+suffix, 1)
	require.NoError(t, err)
	assert.Equal(t, "Process-"+suffix, status.ProcessEntityID)
	assert.Equal(t, "Activity-Triage-"+suffix, status.ActivityEntityID)
	assert.Equal(t, "Triage "+suffix, status.ActivityName)
	assert.True(t, status.CanStep)
	assert.False(t, status.IsComplete)
	require.Len(t, status.AvailableTransitions, 2)
	assert.Equal(t, "Approve", status.AvailableTransitions[0].TransitionName)
	assert.Equal(t, "Fast-Track", status.AvailableTransitions[1].TransitionName)

	// Duplicate start on same ticket must fail.
	_, err = svc.StartProcess(ctx, ticketID, "Process-"+suffix, 1)
	assert.ErrorIs(t, err, ErrTicketAlreadyInProcess)

	// Invalid transition from current activity must fail.
	_, err = svc.StepProcess(ctx, ticketID, "Transition-Complete-"+suffix, 1)
	assert.ErrorIs(t, err, ErrInvalidTransition)

	// Step through Approve -> Approval.
	status, err = svc.StepProcess(ctx, ticketID, "Transition-Approve-"+suffix, 1)
	require.NoError(t, err)
	assert.Equal(t, "Activity-Approval-"+suffix, status.ActivityEntityID)
	assert.True(t, status.CanStep)
	require.Len(t, status.AvailableTransitions, 1)
	assert.Equal(t, "Complete", status.AvailableTransitions[0].TransitionName)

	// Transition process to FadeAway (S3): existing ticket must STILL be allowed to step!
	fadeRes, err := svc.ImportYAML(ctx, uniqueTestProcessYAML(suffix, StateFadeAway), ImportOptions{Overwrite: true, UserID: 1})
	require.NoError(t, err)
	assert.True(t, fadeRes.Updated)

	status, err = svc.StepProcess(ctx, ticketID, "Transition-Complete-"+suffix, 1)
	require.NoError(t, err)
	assert.Equal(t, "Activity-Done-"+suffix, status.ActivityEntityID)
	assert.True(t, status.IsComplete)
	assert.False(t, status.CanStep)
	assert.Empty(t, status.AvailableTransitions)

	// Verify both TicketDynamicFieldUpdate and ProcessStart/ProcessStep history entries were written.
	entries, err := ticketRepo.GetTicketHistoryEntries(uint(ticketID), 20)
	require.NoError(t, err)
	historyTypes := make(map[string]int)
	for _, e := range entries {
		historyTypes[e.HistoryType]++
	}
	assert.GreaterOrEqual(t, historyTypes[HistoryTypeProcessStart], 1)
	assert.GreaterOrEqual(t, historyTypes[HistoryTypeProcessStep], 2)
	assert.GreaterOrEqual(t, historyTypes[HistoryTypeDynamicFieldUpdate], 4)
}

func TestRepository_JSONOnReadConvertsToYAMLOnWrite(t *testing.T) {
	db := getProcessTestDB(t)
	ctx := context.Background()
	repo := NewRepository(db)

	suffix := fmt.Sprintf("J%d", time.Now().UnixNano()%1000000000)
	procID := "Process-" + suffix
	t.Cleanup(func() {
		cleanupProcessTestEntities(t, db, suffix)
	})

	// Seed a legacy JSON-encoded pm_process row directly into DB.
	now := time.Now().UTC()
	jsonConfig, err := json.Marshal(ProcessConfig{
		Description:   "Seeded JSON process",
		StartActivity: "Act-1",
	})
	require.NoError(t, err)
	jsonLayout := []byte(`{"Act-1":{"Left":50,"Top":75}}`)

	_, err = db.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO pm_process (entity_id, name, state_entity_id, layout, config, create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, ?, ?, ?, 1, ?, 1)
	`), procID, "JSON Legacy", StateActive, jsonLayout, jsonConfig, now, now)
	require.NoError(t, err)

	// Reading must decode JSON seamlessly.
	proc, err := repo.GetProcessRow(ctx, procID)
	require.NoError(t, err)
	assert.Equal(t, "Seeded JSON process", proc.Config.Description)
	assert.Equal(t, FlexInt(50), proc.Layout["Act-1"].Left)

	// Re-saving must store canonical YAML in the database.
	require.NoError(t, repo.UpsertProcess(ctx, proc, 1))
	var savedLayout, savedConfig []byte
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT layout, config FROM pm_process WHERE entity_id = ?
	`), procID).Scan(&savedLayout, &savedConfig))
	assert.False(t, strings.HasPrefix(strings.TrimSpace(string(savedConfig)), "{"))
	assert.False(t, strings.HasPrefix(strings.TrimSpace(string(savedLayout)), "{"))
	assert.Contains(t, string(savedConfig), "StartActivity: Act-1")
}

func TestService_InactiveAndFadeAwayRules(t *testing.T) {
	db := getProcessTestDB(t)
	ctx := context.Background()
	svc := NewService(db)

	suffix := fmt.Sprintf("S%d", time.Now().UnixNano()%1000000000)
	ticketID := createTempTestTicket(t, db, suffix)
	t.Cleanup(func() {
		cleanupProcessTestEntities(t, db, suffix, ticketID)
	})

	// FadeAway process cannot start on a ticket.
	_, err := svc.ImportYAML(ctx, uniqueTestProcessYAML(suffix, StateFadeAway), ImportOptions{UserID: 1})
	require.NoError(t, err)
	_, err = svc.StartProcess(ctx, ticketID, "Process-"+suffix, 1)
	assert.ErrorIs(t, err, ErrProcessNotActive)

	// Switch to Active and start.
	_, err = svc.ImportYAML(ctx, uniqueTestProcessYAML(suffix, StateActive), ImportOptions{Overwrite: true, UserID: 1})
	require.NoError(t, err)
	_, err = svc.StartProcess(ctx, ticketID, "Process-"+suffix, 1)
	require.NoError(t, err)

	// Switch to Inactive (S2): stepping existing ticket must fail with ErrProcessInactive.
	_, err = svc.ImportYAML(ctx, uniqueTestProcessYAML(suffix, StateInactive), ImportOptions{Overwrite: true, UserID: 1})
	require.NoError(t, err)
	_, err = svc.StepProcess(ctx, ticketID, "Transition-Approve-"+suffix, 1)
	assert.ErrorIs(t, err, ErrProcessInactive)
}
