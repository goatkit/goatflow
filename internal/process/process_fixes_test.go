package process

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	_ "github.com/mattn/go-sqlite3"
)

// newProcessSQLiteDB builds a file-backed sqlite database with just the
// tables the process engine touches, for tests that cannot use the live
// MySQL/Postgres test database. _txlock=immediate makes every transaction
// acquire the write lock at BEGIN, serializing writers the way the
// SELECT ... FOR UPDATE row lock does on MySQL/PostgreSQL, while WAL
// still allows the pool lookups history writes perform on the *sql.DB.
func newProcessSQLiteDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?_busy_timeout=5000&_journal_mode=WAL&_txlock=immediate", filepath.Join(t.TempDir(), "process.db")))
	require.NoError(t, err)
	db.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = db.Close() })
	for _, q := range processSQLiteDDL {
		if _, err := db.Exec(database.ConvertPlaceholders(q)); err != nil {
			t.Fatalf("sqlite ddl %q: %v", q, err)
		}
	}
	seed := []string{
		`INSERT INTO users (id, login, valid_id) VALUES (1, 'admin', 1)`,
		`INSERT INTO queue (id, name, valid_id) VALUES (1, 'Postmaster', 1)`,
		`INSERT INTO ticket_state_type (id, name) VALUES (1, 'new'), (2, 'open')`,
		`INSERT INTO ticket_state (id, name, type_id, valid_id) VALUES (1, 'new', 1, 1)`,
		`INSERT INTO ticket_priority (id, name, valid_id) VALUES (1, '3 normal', 1)`,
		`INSERT INTO ticket_type (id, name, valid_id) VALUES (1, 'Unclassified', 1)`,
		`INSERT INTO ticket_lock_type (id, name) VALUES (1, 'unlock')`,
		`INSERT INTO ticket_history_type (id, name, valid_id) VALUES (1, 'TicketDynamicFieldUpdate', 1), (2, 'ProcessStart', 1), (3, 'ProcessStep', 1), (4, 'ProcessTransitionAction', 1), (5, 'NewTicket', 1), (6, 'EscalationStepTimeStop', 1), (7, 'SLAUpdate', 1)`,
	}
	for _, q := range seed {
		if _, err := db.Exec(database.ConvertPlaceholders(q)); err != nil {
			t.Fatalf("sqlite seed %q: %v", q, err)
		}
	}
	return db
}

var processSQLiteDDL = []string{
	`CREATE TABLE users (id INTEGER PRIMARY KEY, login TEXT, first_name TEXT, last_name TEXT, valid_id INTEGER DEFAULT 1)`,
	`CREATE TABLE queue (id INTEGER PRIMARY KEY, name TEXT, valid_id INTEGER DEFAULT 1, first_response_time INTEGER DEFAULT 0, first_response_notify INTEGER DEFAULT 0, update_time INTEGER DEFAULT 0, update_notify INTEGER DEFAULT 0, solution_time INTEGER DEFAULT 0, solution_notify INTEGER DEFAULT 0, calendar_name TEXT DEFAULT '')`,
	`CREATE TABLE ticket_state_type (id INTEGER PRIMARY KEY, name TEXT)`,
	`CREATE TABLE ticket_state (id INTEGER PRIMARY KEY, name TEXT, type_id INTEGER, valid_id INTEGER DEFAULT 1)`,
	`CREATE TABLE ticket_priority (id INTEGER PRIMARY KEY, name TEXT, valid_id INTEGER DEFAULT 1)`,
	`CREATE TABLE ticket_type (id INTEGER PRIMARY KEY, name TEXT, valid_id INTEGER DEFAULT 1)`,
	`CREATE TABLE ticket_lock_type (id INTEGER PRIMARY KEY, name TEXT)`,
	`CREATE TABLE ticket_history_type (id INTEGER PRIMARY KEY, name TEXT, valid_id INTEGER DEFAULT 1, create_time TEXT, create_by INTEGER, change_time TEXT, change_by INTEGER)`,
	`CREATE TABLE ticket (
		id INTEGER PRIMARY KEY AUTOINCREMENT, tn TEXT, title TEXT, queue_id INTEGER,
		ticket_lock_id INTEGER, type_id INTEGER, service_id INTEGER, sla_id INTEGER,
		user_id INTEGER, responsible_user_id INTEGER, customer_id TEXT, customer_user_id TEXT,
		ticket_state_id INTEGER, ticket_priority_id INTEGER, timeout INTEGER DEFAULT 0,
		until_time INTEGER DEFAULT 0, escalation_time INTEGER DEFAULT 0,
		escalation_update_time INTEGER DEFAULT 0, escalation_response_time INTEGER DEFAULT 0,
		escalation_solution_time INTEGER DEFAULT 0, archive_flag INTEGER DEFAULT 0,
		create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
	`CREATE TABLE ticket_history (
		id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT, history_type_id INTEGER,
		ticket_id INTEGER, article_id INTEGER, type_id INTEGER, queue_id INTEGER,
		owner_id INTEGER, priority_id INTEGER, state_id INTEGER,
		create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
	`CREATE TABLE dynamic_field (
		id INTEGER PRIMARY KEY AUTOINCREMENT, internal_field INTEGER, name TEXT UNIQUE,
		label TEXT, field_order INTEGER, field_type TEXT, object_type TEXT, config BLOB,
		valid_id INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
	`CREATE TABLE dynamic_field_value (
		id INTEGER PRIMARY KEY AUTOINCREMENT, field_id INTEGER, object_id INTEGER,
		value_text TEXT, value_date DATETIME, value_int INTEGER)`,
	`CREATE TABLE pm_process (
		id INTEGER PRIMARY KEY AUTOINCREMENT, entity_id TEXT UNIQUE, name TEXT,
		state_entity_id TEXT, layout BLOB, config BLOB,
		create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
	`CREATE TABLE pm_activity (
		id INTEGER PRIMARY KEY AUTOINCREMENT, entity_id TEXT UNIQUE, name TEXT, config BLOB,
		create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
	`CREATE TABLE pm_activity_dialog (
		id INTEGER PRIMARY KEY AUTOINCREMENT, entity_id TEXT UNIQUE, name TEXT, config BLOB,
		create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
	`CREATE TABLE pm_transition (
		id INTEGER PRIMARY KEY AUTOINCREMENT, entity_id TEXT UNIQUE, name TEXT, config BLOB,
		create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
	`CREATE TABLE pm_transition_action (
		id INTEGER PRIMARY KEY AUTOINCREMENT, entity_id TEXT UNIQUE, name TEXT, config BLOB,
		create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
	`CREATE TABLE pm_process_preferences (
		process_entity_id TEXT, preferences_key TEXT, preferences_value TEXT)`,
	`CREATE TABLE pm_entity_sync (
		entity_type TEXT, entity_id TEXT, sync_state TEXT, create_time DATETIME, change_time DATETIME,
		UNIQUE (entity_type, entity_id))`,
	`CREATE TABLE pm_process_template (
		id INTEGER PRIMARY KEY AUTOINCREMENT, entity_id TEXT UNIQUE, process_entity_id TEXT,
		name TEXT, description TEXT DEFAULT '', config BLOB, valid_id INTEGER DEFAULT 1,
		create_time DATETIME, change_time DATETIME)`,
	`CREATE TABLE article (
		id INTEGER PRIMARY KEY AUTOINCREMENT, ticket_id INTEGER, article_sender_type_id INTEGER,
		communication_channel_id INTEGER, is_visible_for_customer INTEGER,
		search_index_needs_rebuild INTEGER DEFAULT 1, insert_fingerprint TEXT,
		create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
	`CREATE TABLE article_data_mime (
		id INTEGER PRIMARY KEY AUTOINCREMENT, article_id INTEGER, a_from TEXT, a_subject TEXT,
		a_body TEXT, a_content_type TEXT, incoming_time INTEGER,
		create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
	`CREATE TABLE gk_custom_field_value (
		id INTEGER PRIMARY KEY AUTOINCREMENT, field_id INTEGER, object_id INTEGER, val_text TEXT)`,
	`CREATE TABLE gk_custom_field_def (
		id INTEGER PRIMARY KEY, name TEXT, label TEXT, entity_type TEXT,
		field_type TEXT, owner_type TEXT, owner_name TEXT, migrated_from INTEGER, section TEXT,
		field_order INTEGER, description TEXT, placeholder TEXT, required INTEGER, config TEXT,
		valid_id INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
	`CREATE TABLE service (id INTEGER PRIMARY KEY, name TEXT, valid_id INTEGER DEFAULT 1)`,
	`CREATE TABLE sla (id INTEGER PRIMARY KEY, name TEXT, valid_id INTEGER DEFAULT 1, calendar_name TEXT DEFAULT '')`,
}

// newProcessFileDB is a file-backed sqlite database with multiple
// connections, so concurrent writers really race (unlike :memory:).
func newProcessFileDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?_busy_timeout=5000&_journal_mode=WAL&_txlock=immediate", filepath.Join(t.TempDir(), "process.db")))
	require.NoError(t, err)
	db.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = db.Close() })
	for _, q := range processSQLiteDDL {
		if _, err := db.Exec(database.ConvertPlaceholders(q)); err != nil {
			t.Fatalf("file sqlite ddl: %v", err)
		}
	}
	return db
}

func insertSQLiteTicket(t *testing.T, db *sql.DB, tn string) int {
	t.Helper()
	now := time.Now().UTC()
	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO ticket (tn, title, queue_id, ticket_lock_id, type_id, user_id,
			responsible_user_id, ticket_state_id, ticket_priority_id,
			create_time, create_by, change_time, change_by)
		VALUES (?, ?, 1, 1, 1, 1, 1, 1, 1, ?, 1, ?, 1)
	`), tn, "Process test "+tn, now, now)
	require.NoError(t, err)
	var id int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM ticket WHERE tn = ?`), tn).Scan(&id))
	return id
}

func seedSQLiteProcess(t *testing.T, svc *Service, procID string, withFailingAction bool) {
	t.Helper()
	ctx := context.Background()
	repo := svc.Repository()
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: procID + "-A1", Name: "Start"}, 1))
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: procID + "-A2", Name: "Middle"}, 1))
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: procID + "-A3", Name: "Done"}, 1))
	require.NoError(t, repo.UpsertTransition(ctx, &Transition{EntityID: procID + "-T12", Name: "Advance"}, 1))
	require.NoError(t, repo.UpsertTransition(ctx, &Transition{EntityID: procID + "-T23", Name: "Finish"}, 1))
	path := map[string]map[string]PathStep{
		procID + "-A1": {procID + "-T12": {ActivityEntityID: procID + "-A2"}},
		procID + "-A2": {procID + "-T23": {ActivityEntityID: procID + "-A3"}},
	}
	if withFailingAction {
		require.NoError(t, repo.UpsertTransitionAction(ctx, &TransitionAction{
			EntityID: procID + "-ACT1", Name: "Bad state",
			Config: TransitionActionConfig{
				Module: "Kernel::System::ProcessManagement::TransitionAction::TicketStateSet",
				Config: map[string]any{"StateID": "NoSuchState-xyz"},
			},
		}, 1))
		path[procID+"-A1"][procID+"-T12"] = PathStep{
			ActivityEntityID: procID + "-A2",
			TransitionAction: OrderedIDList{procID + "-ACT1"},
		}
	}
	require.NoError(t, repo.UpsertProcess(ctx, &Process{
		EntityID: procID, Name: "Fix Test " + procID, StateEntityID: StateActive,
		Layout: map[string]LayoutPosition{
			procID + "-A1": {Left: FlexInt(100), Top: FlexInt(100)},
			procID + "-A2": {Left: FlexInt(360), Top: FlexInt(100)},
			procID + "-A3": {Left: FlexInt(620), Top: FlexInt(100)},
		},
		Config: ProcessConfig{StartActivity: procID + "-A1", Path: path},
	}, 1))
}

func countDynamicFieldValues(t *testing.T, db *sql.DB, objectID int) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`
		SELECT COUNT(*) FROM dynamic_field_value dfv
		INNER JOIN dynamic_field df ON df.id = dfv.field_id
		WHERE dfv.object_id = ? AND df.name LIKE 'ProcessManagement%'
	`), objectID).Scan(&n))
	return n
}

func TestStepProcess_ConcurrentStepsOnlyOneSucceeds(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	procID := "Process-Conc"
	seedSQLiteProcess(t, svc, procID, false)
	ticketID := insertSQLiteTicket(t, db, "TN-CONC-1")
	_, err := svc.StartProcess(ctx, ticketID, procID, 1)
	require.NoError(t, err)

	type result struct {
		status *TicketProcessStatus
		err    error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			status, err := svc.StepProcess(ctx, ticketID, procID+"-T12", 1)
			results <- result{status, err}
		}()
	}
	close(start)
	var successes, invalid int
	for range 2 {
		r := <-results
		if r.err == nil {
			successes++
			require.Equal(t, procID+"-A2", r.status.ActivityEntityID)
		} else if assert.ErrorIs(t, r.err, ErrInvalidTransition) {
			invalid++
		}
	}
	assert.Equal(t, 1, successes)
	assert.Equal(t, 1, invalid)

	// Sequential retry of the same transition from the advanced state.
	_, err = svc.StepProcess(ctx, ticketID, procID+"-T12", 1)
	assert.ErrorIs(t, err, ErrInvalidTransition)
	status, err := svc.GetTicketProcess(ctx, ticketID)
	require.NoError(t, err)
	assert.Equal(t, procID+"-A2", status.ActivityEntityID)
}

func TestStepProcess_FailingTransitionActionRollsBackAdvance(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	procID := "Process-Rollback"
	seedSQLiteProcess(t, svc, procID, true)
	ticketID := insertSQLiteTicket(t, db, "TN-ROLLBACK-1")
	_, err := svc.StartProcess(ctx, ticketID, procID, 1)
	require.NoError(t, err)

	_, err = svc.StepProcess(ctx, ticketID, procID+"-T12", 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown ticket state")

	status, err := svc.GetTicketProcess(ctx, ticketID)
	require.NoError(t, err)
	assert.Equal(t, procID+"-A1", status.ActivityEntityID, "failed action must not advance the ticket")

	var stepHistory int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`
		SELECT COUNT(*) FROM ticket_history th
		INNER JOIN ticket_history_type tht ON tht.id = th.history_type_id
		WHERE th.ticket_id = ? AND tht.name = 'ProcessStep'
	`), ticketID).Scan(&stepHistory))
	assert.Equal(t, 0, stepHistory)
}

func TestDeleteProcess_ClearsEnrolledTicketFields(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	repo := svc.Repository()
	procID := "Process-ToDelete"
	require.NoError(t, repo.UpsertProcess(ctx, &Process{
		EntityID: procID, Name: "Delete me", StateEntityID: StateActive,
		Config: ProcessConfig{StartActivity: procID + "-A1"},
	}, 1))
	for _, name := range []string{FieldProcessID, FieldActivityID, FieldStepEnteredAt, FieldStepDeadline, FieldStepNotifyAt, FieldStepCalendar} {
		_, err := db.Exec(database.ConvertPlaceholders(`
			INSERT INTO dynamic_field (internal_field, name, label, field_order, field_type, object_type, config, valid_id, create_time, create_by, change_time, change_by)
			VALUES (1, ?, ?, 1, 'Text', 'Ticket', '{}', 1, ?, 1, ?, 1)
		`), name, name, time.Now().UTC(), time.Now().UTC())
		require.NoError(t, err)
	}
	fieldID := func(name string) int {
		var id int
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM dynamic_field WHERE name = ?`), name).Scan(&id))
		return id
	}
	enrolled := insertSQLiteTicket(t, db, "TN-DEL-1")
	other := insertSQLiteTicket(t, db, "TN-DEL-2")
	for _, tc := range []struct {
		ticketID int
		proc     string
		act      string
	}{
		{enrolled, procID, procID + "-A1"},
		{other, "Process-Other", "Process-Other-A1"},
	} {
		_, err := db.Exec(database.ConvertPlaceholders(`INSERT INTO dynamic_field_value (field_id, object_id, value_text) VALUES (?, ?, ?)`), fieldID(FieldProcessID), tc.ticketID, tc.proc)
		require.NoError(t, err)
		_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO dynamic_field_value (field_id, object_id, value_text) VALUES (?, ?, ?)`), fieldID(FieldActivityID), tc.ticketID, tc.act)
		require.NoError(t, err)
		_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO dynamic_field_value (field_id, object_id, value_text) VALUES (?, ?, ?)`), fieldID(FieldStepDeadline), tc.ticketID, "1893456000")
		require.NoError(t, err)
	}
	require.NoError(t, svc.DeleteProcess(ctx, procID))

	_, err := repo.GetProcessRow(ctx, procID)
	assert.ErrorIs(t, err, ErrProcessNotFound)
	assert.Equal(t, 0, countDynamicFieldValues(t, db, enrolled), "enrolled ticket ProcessManagement* values must be cleared")
	assert.Equal(t, 3, countDynamicFieldValues(t, db, other), "other process enrolment must be untouched")
}

func TestSetProcessPreference_ConcurrentWritesDoNotDuplicate(t *testing.T) {
	db := newProcessFileDB(t)
	repo := NewRepository(db)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := range 16 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- repo.SetProcessPreference(ctx, "Process-Pref", "key1", fmt.Sprintf("value-%d", i))
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	var n int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`
		SELECT COUNT(*) FROM pm_process_preferences WHERE process_entity_id = ? AND preferences_key = ?
	`), "Process-Pref", "key1").Scan(&n))
	assert.Equal(t, 1, n)
}

func TestSetTicketProcessFields_ConcurrentWritesDoNotDuplicate(t *testing.T) {
	db := newProcessFileDB(t)
	repo := NewRepository(db)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- repo.SetTicketProcessFields(ctx, 42, "Process-X", "Activity-X-1", 1)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	for _, name := range []string{FieldProcessID, FieldActivityID} {
		var n int
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`
			SELECT COUNT(*) FROM dynamic_field_value dfv
			INNER JOIN dynamic_field df ON df.id = dfv.field_id
			WHERE dfv.object_id = 42 AND df.name = ?
		`), name).Scan(&n))
		assert.Equal(t, 1, n, name)
	}
}

func TestUpsert_ConcurrentNoDuplicateAndIDSet(t *testing.T) {
	db := newProcessFileDB(t)
	repo := NewRepository(db)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	ids := make(chan int, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := &Process{EntityID: "Process-Up", Name: "Upserted", StateEntityID: StateActive,
				Config: ProcessConfig{StartActivity: "A1"}}
			if err := repo.UpsertProcess(ctx, p, 1); err != nil {
				errs <- err
				return
			}
			errs <- nil
			ids <- p.ID
		}()
	}
	wg.Wait()
	close(errs)
	close(ids)
	for err := range errs {
		require.NoError(t, err)
	}
	for id := range ids {
		assert.Greater(t, id, 0)
	}
	var n int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT COUNT(*) FROM pm_process WHERE entity_id = ?`), "Process-Up").Scan(&n))
	assert.Equal(t, 1, n)
}

func TestPipelineProgress_LatestEntryWinsAndUnvisitedStageSkipped(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	def := &ProcessDefinition{
		Process: Process{EntityID: "Process-PipeProg", Name: "Pipe",
			Config: ProcessConfig{StartActivity: "A1", Path: map[string]map[string]PathStep{
				"A1": {"T12": {ActivityEntityID: "A2"}},
				"A2": {"T23": {ActivityEntityID: "A3"}},
			}}},
		Activities: map[string]*Activity{
			"A1": {EntityID: "A1", Name: "One"}, "A2": {EntityID: "A2", Name: "Two"}, "A3": {EntityID: "A3", Name: "Three"},
		},
		Preferences: map[string]string{},
	}
	// History type 1 is seeded as TicketDynamicFieldUpdate.
	writeHistory := func(ticketID int, act string, at time.Time) {
		name := fmt.Sprintf("%%%%FieldName%%%%%s%%%%Value%%%%%s%%%%OldValue%%%%", FieldActivityID, act)
		_, err := db.Exec(database.ConvertPlaceholders(`
			INSERT INTO ticket_history (name, history_type_id, ticket_id, type_id, queue_id, owner_id, priority_id, state_id, create_time, create_by, change_time, change_by)
			VALUES (?, 1, ?, 1, 1, 1, 1, 1, ?, 1, ?, 1)
		`), name, ticketID, at, at)
		require.NoError(t, err)
	}
	t1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	t3 := t1.Add(2 * time.Hour)
	writeHistory(7, "A1", t1)
	writeHistory(7, "A2", t2)
	writeHistory(7, "A1", t3) // revisit A1 later than its first entry
	progress := svc.buildPipelineProgress(ctx, def, 7, "A2", false)
	require.NotNil(t, progress)
	require.Len(t, progress.Stages, 3)
	require.NotNil(t, progress.Stages[0].EnteredAt)
	assert.True(t, progress.Stages[0].EnteredAt.Equal(t3), "enteredAt must be the latest visit")

	// Ticket 8: current A3 but A1 was never visited -> skipped, not completed.
	writeHistory(8, "A2", t2)
	progress = svc.buildPipelineProgress(ctx, def, 8, "A3", true)
	require.Len(t, progress.Stages, 3)
	assert.Equal(t, "skipped", progress.Stages[0].Status)
	assert.Equal(t, "completed", progress.Stages[1].Status)
	// A2 visited (completed) plus the completed current stage A3.
	assert.Equal(t, 2, progress.CompletedStages)
}

func TestGetProcessPipelineBoard_TotalCountsOnlyPlacedTickets(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	procID := "Process-Board"
	seedSQLiteProcess(t, svc, procID, false)
	repo := svc.Repository()
	for _, tc := range []struct {
		tn  string
		act string
	}{
		{"TN-BRD-1", procID + "-A1"},
		{"TN-BRD-2", procID + "-A3"}, // terminal stage
		{"TN-BRD-3", "Activity-Unknown"},
	} {
		id := insertSQLiteTicket(t, db, tc.tn)
		require.NoError(t, repo.SetTicketProcessFields(ctx, id, procID, tc.act, 1))
	}
	board, err := svc.GetProcessPipelineBoard(ctx, procID)
	require.NoError(t, err)
	assert.Equal(t, 2, board.TotalTickets)
	assert.Equal(t, 1, board.CompletedTickets)
	placed := 0
	for _, st := range board.Stages {
		placed += st.TicketCount
	}
	assert.Equal(t, board.TotalTickets, placed)
}

func TestSetProcessStepSLAs_ValidatesAllBeforeWriting(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	procID := "Process-SLA-Validate"
	seedSQLiteProcess(t, svc, procID, false)
	_, err := svc.SetProcessStepSLAs(ctx, procID, map[string]StepSLAConfig{
		procID + "-A1": {DeadlineMinutes: 30},
		procID + "-A2": {DeadlineMinutes: 10, NotifyPercent: 100}, // invalid
	}, 1)
	require.Error(t, err)
	prefs, err := svc.Repository().GetProcessPreferences(ctx, procID)
	require.NoError(t, err)
	assert.Empty(t, prefs, "no preference may be written when any entry is invalid")

	_, err = svc.SetProcessStepSLAs(ctx, procID, map[string]StepSLAConfig{
		procID + "-A1": {DeadlineMinutes: 30},
		procID + "-A2": {DeadlineMinutes: 10, NotifyPercent: 50},
	}, 1)
	require.NoError(t, err)
	prefs, err = svc.Repository().GetProcessPreferences(ctx, procID)
	require.NoError(t, err)
	assert.Len(t, prefs, 2)
	// Clearing A1 removes only its preference.
	_, err = svc.SetProcessStepSLAs(ctx, procID, map[string]StepSLAConfig{
		procID + "-A1": {},
	}, 1)
	require.NoError(t, err)
	prefs, err = svc.Repository().GetProcessPreferences(ctx, procID)
	require.NoError(t, err)
	assert.Len(t, prefs, 1)
}

func TestGetTicketProcessForInterface_PropagatesTicketLoadError(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	procID := "Process-LoadErr"
	seedSQLiteProcess(t, svc, procID, false)
	// Enrol a ticket id that does not exist in the ticket table.
	require.NoError(t, svc.Repository().SetTicketProcessFields(ctx, 9999, procID, procID+"-A1", 1))
	_, err := svc.GetTicketProcess(ctx, 9999)
	require.Error(t, err)
}

func TestBuildStepSLAStatus_SurfacesFieldReadError(t *testing.T) {
	// DB without dynamic_field_value: the field read fails and must surface.
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	svc := NewService(db)
	def := &ProcessDefinition{
		Process: Process{EntityID: "Process-SLAErr", Name: "SLA"},
		Activities: map[string]*Activity{
			"A1": {EntityID: "A1", Name: "One", Config: ActivityConfig{SLA: &StepSLAConfig{DeadlineMinutes: 10}}},
		},
		Preferences: map[string]string{},
	}
	_, err = svc.buildStepSLAStatus(context.Background(), def, 1, "A1", false)
	require.Error(t, err)
}

func TestRollbackInstantiatedTicket_RemovesAllArtifacts(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	ticketID := insertSQLiteTicket(t, db, "TN-RB-1")
	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO ticket_history (name, history_type_id, ticket_id, type_id, queue_id, owner_id, priority_id, state_id, create_time, create_by, change_time, change_by)
		VALUES ('NewTicket', 5, ?, 1, 1, 1, 1, 1, ?, 1, ?, 1)
	`), ticketID, time.Now().UTC(), time.Now().UTC())
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO article (ticket_id, article_sender_type_id, communication_channel_id, is_visible_for_customer, create_time, create_by, change_time, change_by)
		VALUES (?, 1, 1, 1, ?, 1, ?, 1)
	`), ticketID, time.Now().UTC(), time.Now().UTC())
	require.NoError(t, err)
	var articleID int64
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM article WHERE ticket_id = ? ORDER BY id DESC LIMIT 1`), ticketID).Scan(&articleID))
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO article_data_mime (article_id, a_subject, a_body, a_content_type, incoming_time, create_time, create_by, change_time, change_by)
		VALUES (?, 's', 'b', 'text/plain', 0, ?, 1, ?, 1)
	`), articleID, time.Now().UTC(), time.Now().UTC())
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO dynamic_field (internal_field, name, label, field_order, field_type, object_type, config, valid_id, create_time, create_by, change_time, change_by) VALUES (1, 'SomeField', 'Some', 1, 'Text', 'Ticket', '{}', 1, ?, 1, ?, 1)`), time.Now().UTC(), time.Now().UTC())
	require.NoError(t, err)
	var dfID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM dynamic_field WHERE name = ?`), "SomeField").Scan(&dfID))
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO dynamic_field_value (field_id, object_id, value_text) VALUES (?, ?, 'v')`), dfID, ticketID)
	require.NoError(t, err)

	require.NoError(t, svc.rollbackInstantiatedTicket(ctx, ticketID))
	for _, q := range []string{
		`SELECT COUNT(*) FROM ticket WHERE id = ?`,
		`SELECT COUNT(*) FROM ticket_history WHERE ticket_id = ?`,
		`SELECT COUNT(*) FROM article WHERE ticket_id = ?`,
		`SELECT COUNT(*) FROM dynamic_field_value WHERE object_id = ?`,
	} {
		var n int
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(q), ticketID).Scan(&n), q)
		assert.Equal(t, 0, n, q)
	}
	var mimeCount int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT COUNT(*) FROM article_data_mime WHERE article_id = ?`), articleID).Scan(&mimeCount))
	assert.Equal(t, 0, mimeCount)
}

func TestInstantiateTemplate_FailingStartRollsBackTicket(t *testing.T) {
	db := getProcessTestDB(t)
	ctx := context.Background()
	svc := NewService(db)
	repo := svc.Repository()
	suffix := fmt.Sprintf("IT%d", time.Now().UnixNano()%1000000000)
	procID := "Process-Inst-" + suffix
	t.Cleanup(func() { cleanupProcessTestEntities(t, db, suffix) })
	require.NoError(t, repo.UpsertProcess(ctx, &Process{
		EntityID: procID, Name: "No Start " + suffix, StateEntityID: StateActive,
		Config: ProcessConfig{Description: "no StartActivity"},
	}, 1))
	tmplID := "Template-Inst-" + suffix
	require.NoError(t, repo.SaveProcessTemplate(ctx, &ProcessTemplate{
		EntityID: tmplID, ProcessEntityID: procID, Name: "Inst " + suffix, ValidID: 1,
		Config: ProcessTemplateConfig{Title: "Instantiated " + suffix, Subject: "Instantiated"},
	}, 1))
	var before int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT COUNT(*) FROM ticket`)).Scan(&before))
	_, err := svc.InstantiateTemplate(ctx, tmplID, InstantiateTemplateRequest{}, 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "StartActivity")
	var after int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT COUNT(*) FROM ticket`)).Scan(&after))
	assert.Equal(t, before, after, "failed instantiation must not leave an orphan ticket")
}
