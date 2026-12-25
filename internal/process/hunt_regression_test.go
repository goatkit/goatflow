package process

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
	_ "github.com/mattn/go-sqlite3"
)

func huntSnap(fields map[string][]string) *ticketSnapshot {
	return &ticketSnapshot{Ticket: &models.Ticket{ID: 1}, Fields: fields}
}

func huntTransition(condition map[string]any) *Transition {
	return &Transition{EntityID: "T-hunt", Config: TransitionConfig{Condition: condition}}
}

// Missing, non-map or empty Fields must be non-matching, not vacuously true.
func TestEvaluateConditionGroup_VacuousFieldsNonMatching(t *testing.T) {
	snap := huntSnap(map[string][]string{"state": {"open"}})

	_, matched := evaluateTransition(huntTransition(map[string]any{
		"1": map[string]any{"Type": "and"},
	}), snap)
	assert.False(t, matched, "missing Fields must not match")

	_, matched = evaluateTransition(huntTransition(map[string]any{
		"1": map[string]any{"Type": "and", "Fields": "not-a-map"},
	}), snap)
	assert.False(t, matched, "non-map Fields must not match")

	_, matched = evaluateTransition(huntTransition(map[string]any{
		"1": map[string]any{"Type": "and", "Fields": map[string]any{}},
	}), snap)
	assert.False(t, matched, "empty Fields must not match")

	// Flat shorthand with missing Fields likewise.
	_, matched = evaluateTransition(huntTransition(map[string]any{"Type": "and"}), snap)
	assert.False(t, matched, "flat group without Fields must not match")
}

// An empty contains needle matches every string vacuously; it must not.
func TestEvaluateFieldMatcher_EmptyContainsNeedleNonMatch(t *testing.T) {
	snap := huntSnap(map[string][]string{"title": {"hello"}})
	assert.False(t, evaluateFieldMatcher("Title", map[string]any{"Type": "Contains", "Match": ""}, snap))
	assert.True(t, evaluateFieldMatcher("Title", map[string]any{"Type": "Contains", "Match": "ell"}, snap))
}

// String on an absent field must not match even an empty expected value:
// absence is not an empty value (the "empty" operator covers that).
func TestEvaluateFieldMatcher_StringAbsentVsEmpty(t *testing.T) {
	snap := huntSnap(map[string][]string{"state": {"open"}})
	assert.False(t, evaluateFieldMatcher("Missing", map[string]any{"Type": "String", "Match": ""}, snap),
		"absent field must not String-match empty")
	assert.True(t, evaluateFieldMatcher("State", map[string]any{"Type": "String", "Match": "open"}, snap))
	assert.False(t, evaluateFieldMatcher("State", map[string]any{"Type": "String", "Match": ""}, snap))
	assert.True(t, evaluateFieldMatcher("Missing", map[string]any{"Type": "Empty", "Match": ""}, snap),
		"Empty operator still matches an absent field")
}

func TestLoadTicketSnapshot_PropagatesCustomFieldLoadError(t *testing.T) {
	db, err := sql.Open("sqlite3", "file::memory:?cache=shared")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	for _, q := range []string{
		`CREATE TABLE queue (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE ticket_state_type (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE ticket_state (id INTEGER PRIMARY KEY, name TEXT, type_id INTEGER)`,
		`CREATE TABLE ticket_priority (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE ticket_type (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE service (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE sla (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE users (id INTEGER PRIMARY KEY, login TEXT)`,
		`CREATE TABLE ticket_lock_type (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE ticket (id INTEGER PRIMARY KEY, tn TEXT, title TEXT, queue_id INTEGER, ticket_lock_id INTEGER, type_id INTEGER, service_id INTEGER, sla_id INTEGER, user_id INTEGER, responsible_user_id INTEGER, customer_id TEXT, customer_user_id TEXT, ticket_state_id INTEGER, ticket_priority_id INTEGER, until_time INTEGER, escalation_time INTEGER, escalation_update_time INTEGER, escalation_response_time INTEGER, escalation_solution_time INTEGER, archive_flag INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE dynamic_field (id INTEGER PRIMARY KEY, name TEXT, field_type TEXT, object_type TEXT)`,
		`CREATE TABLE dynamic_field_value (id INTEGER PRIMARY KEY AUTOINCREMENT, field_id INTEGER, object_id INTEGER, value_text TEXT, value_date DATETIME, value_int INTEGER)`,
		// Deliberately no gk_custom_field_def: the custom-field load must surface, not degrade silently.
	} {
		_, err := db.Exec(database.ConvertPlaceholders(q))
		require.NoError(t, err, "ddl: %s", q)
	}
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO ticket (id, tn, title, queue_id, ticket_lock_id, type_id, ticket_state_id, ticket_priority_id) VALUES (1, 'TN-1', 't', 1, 1, 1, 1, 1)`))
	require.NoError(t, err)
	svc := NewService(db)
	_, err = svc.loadTicketSnapshot(context.Background(), db, &models.Ticket{ID: 1, TicketNumber: "TN-1", Title: "t", QueueID: 1, TicketLockID: 1, TicketStateID: 1, TicketPriorityID: 1})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "custom field")
}

func TestGetTicketProcessFieldsWith_IgnoresNonTicketObjectTypes(t *testing.T) {
	// auditNewSQLiteDB: dynamic_field.name is not UNIQUE there, so the
	// same name can exist for both a Ticket and a non-Ticket object type.
	db := auditNewSQLiteDB(t)
	repo := NewRepository(db)
	ctx := context.Background()
	for i, tc := range []struct {
		name, objType, val string
	}{
		{FieldProcessID, "Ticket", "Process-Ticket"},
		{FieldProcessID, "Article", "Process-Wrong"},
	} {
		_, err := db.Exec(database.ConvertPlaceholders(`
			INSERT INTO dynamic_field (id, name, label, field_type, object_type, valid_id, config)
			VALUES (?, ?, ?, 'Text', ?, 1, '{}')`), i+1, tc.name, tc.name, tc.objType)
		require.NoError(t, err)
		var fid int
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM dynamic_field WHERE name = ? AND object_type = ?`), tc.name, tc.objType).Scan(&fid))
		_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO dynamic_field_value (field_id, object_id, value_text) VALUES (?, 7, ?)`), fid, tc.val)
		require.NoError(t, err)
	}
	procID, _, err := repo.getTicketProcessFieldsWith(ctx, db, 7)
	require.NoError(t, err)
	assert.Equal(t, "Process-Ticket", procID, "non-Ticket dynamic field rows must not leak into process enrolment")
}

func TestDeleteProcess_RemovesReferencedEntities(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	repo := svc.Repository()
	procID := "Process-RefDelete"

	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: procID + "-A1", Name: "Start",
		Config: ActivityConfig{ActivityDialog: OrderedIDList{procID + "-Dlg"}}}, 1))
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: procID + "-A2", Name: "Done"}, 1))
	require.NoError(t, repo.UpsertActivityDialog(ctx, &ActivityDialog{EntityID: procID + "-Dlg", Name: "Dlg"}, 1))
	require.NoError(t, repo.UpsertTransition(ctx, &Transition{EntityID: procID + "-T", Name: "Go"}, 1))
	require.NoError(t, repo.UpsertTransitionAction(ctx, &TransitionAction{EntityID: procID + "-Act", Name: "Act"}, 1))
	require.NoError(t, repo.UpsertProcess(ctx, &Process{
		EntityID: procID, Name: "Ref", StateEntityID: StateActive,
		Config: ProcessConfig{
			StartActivity: procID + "-A1",
			Path: map[string]map[string]PathStep{
				procID + "-A1": {procID + "-T": {ActivityEntityID: procID + "-A2", TransitionAction: OrderedIDList{procID + "-Act"}}},
			},
		},
	}, 1))
	for _, st := range [][2]string{
		{EntityTypeActivity, procID + "-A1"}, {EntityTypeActivity, procID + "-A2"},
		{EntityTypeTransition, procID + "-T"}, {EntityTypeTransitionAction, procID + "-Act"},
		{EntityTypeActivityDialog, procID + "-Dlg"},
	} {
		require.NoError(t, repo.SetEntitySync(ctx, st[0], st[1], "active"))
	}

	require.NoError(t, svc.DeleteProcess(ctx, procID))

	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(query), args...).Scan(&n))
		return n
	}
	assert.Equal(t, 0, count(`SELECT COUNT(*) FROM pm_activity WHERE entity_id IN (?, ?)`, procID+"-A1", procID+"-A2"))
	assert.Equal(t, 0, count(`SELECT COUNT(*) FROM pm_transition WHERE entity_id = ?`, procID+"-T"))
	assert.Equal(t, 0, count(`SELECT COUNT(*) FROM pm_transition_action WHERE entity_id = ?`, procID+"-Act"))
	assert.Equal(t, 0, count(`SELECT COUNT(*) FROM pm_activity_dialog WHERE entity_id = ?`, procID+"-Dlg"))
	assert.Equal(t, 0, count(`SELECT COUNT(*) FROM pm_entity_sync WHERE entity_id IN (?, ?, ?, ?, ?)`,
		procID+"-A1", procID+"-A2", procID+"-T", procID+"-Act", procID+"-Dlg"))
}

// A dialog submission whose following step fails (failing transition
// action) must roll back its field updates too, not just the step.
func TestSubmitActivityDialog_RollsBackFieldUpdatesOnStepFailure(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	procID := "Process-DlgAtomic"
	seedSQLiteProcess(t, svc, procID, true) // T12 carries a failing TicketStateSet action

	repo := svc.Repository()
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: procID + "-A1", Name: "Start",
		Config: ActivityConfig{ActivityDialog: OrderedIDList{procID + "-Dlg"}}}, 1))
	require.NoError(t, repo.UpsertActivityDialog(ctx, &ActivityDialog{EntityID: procID + "-Dlg", Name: "Dlg",
		Config: ActivityDialogConfig{
			Interface:  OrderedIDList{InterfaceAgent},
			FieldOrder: OrderedIDList{"Title"},
			Fields:     map[string]any{"Title": map[string]any{"Display": DisplayOptional}},
		}}, 1))

	ticketID := insertSQLiteTicket(t, db, "TN-DLGATOMIC-1")
	_, err := svc.StartProcess(ctx, ticketID, procID, 1)
	require.NoError(t, err)

	var before string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT title FROM ticket WHERE id = ?`), ticketID).Scan(&before))

	_, err = svc.SubmitActivityDialog(ctx, DialogSubmitRequest{
		TicketID:           ticketID,
		DialogEntityID:     procID + "-Dlg",
		Interface:          InterfaceAgent,
		ActorUserID:        1,
		TransitionEntityID: procID + "-T12",
		Values:             map[string]any{"Title": "Changed by dialog"},
	})
	require.Error(t, err, "failing transition action must fail the submission")

	var after string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT title FROM ticket WHERE id = ?`), ticketID).Scan(&after))
	assert.Equal(t, before, after, "title update must roll back with the failed step")

	status, err := svc.GetTicketProcess(ctx, ticketID)
	require.NoError(t, err)
	assert.Equal(t, procID+"-A1", status.ActivityEntityID, "failed submission must not advance the ticket")
}
