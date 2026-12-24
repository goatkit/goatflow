package process

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
	_ "github.com/mattn/go-sqlite3"
)

// auditNewSQLiteDB returns an in-memory sqlite database with the minimal
// schema the process dialog/action/import code touches.
func auditNewSQLiteDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file::memory:?cache=shared")
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	stmts := []string{
		`CREATE TABLE ticket (id INTEGER PRIMARY KEY, tn TEXT, title TEXT, queue_id INTEGER,
			ticket_lock_id INTEGER, type_id INTEGER, service_id INTEGER, sla_id INTEGER,
			user_id INTEGER, responsible_user_id INTEGER, customer_id TEXT, customer_user_id TEXT,
			ticket_state_id INTEGER, ticket_priority_id INTEGER, until_time INTEGER,
			escalation_time INTEGER, escalation_update_time INTEGER, escalation_response_time INTEGER,
			escalation_solution_time INTEGER, archive_flag INTEGER, create_time TIMESTAMP, create_by INTEGER,
			change_time TIMESTAMP, change_by INTEGER)`,
		`CREATE TABLE queue (id INTEGER PRIMARY KEY, name TEXT, valid_id INTEGER)`,
		`CREATE TABLE ticket_state (id INTEGER PRIMARY KEY, name TEXT, type_id INTEGER, valid_id INTEGER)`,
		`CREATE TABLE ticket_state_type (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE ticket_priority (id INTEGER PRIMARY KEY, name TEXT, valid_id INTEGER)`,
		`CREATE TABLE ticket_type (id INTEGER PRIMARY KEY, name TEXT, valid_id INTEGER)`,
		`CREATE TABLE service (id INTEGER PRIMARY KEY, name TEXT, valid_id INTEGER)`,
		`CREATE TABLE sla (id INTEGER PRIMARY KEY, name TEXT, valid_id INTEGER)`,
		`CREATE TABLE users (id INTEGER PRIMARY KEY, login TEXT, valid_id INTEGER)`,
		`CREATE TABLE ticket_lock_type (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE ticket_history_type (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE ticket_history (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT, history_type_id INTEGER,
			ticket_id INTEGER, article_id INTEGER, type_id INTEGER, queue_id INTEGER, owner_id INTEGER,
			priority_id INTEGER, state_id INTEGER, create_time TEXT, create_by INTEGER, change_time TEXT, change_by INTEGER)`,
		`CREATE TABLE dynamic_field (id INTEGER PRIMARY KEY, name TEXT, label TEXT, field_type TEXT,
			object_type TEXT, valid_id INTEGER, config TEXT)`,
		`CREATE TABLE dynamic_field_value (id INTEGER PRIMARY KEY AUTOINCREMENT, field_id INTEGER,
			object_id INTEGER, value_text TEXT, value_date TEXT, value_int INTEGER)`,
		`CREATE TABLE gk_custom_field_def (id INTEGER PRIMARY KEY, name TEXT, label TEXT, entity_type TEXT,
			field_type TEXT, owner_type TEXT, owner_name TEXT, migrated_from INTEGER, section TEXT,
			field_order INTEGER, description TEXT, placeholder TEXT, required INTEGER, config TEXT,
			valid_id INTEGER, create_time TIMESTAMP, create_by INTEGER, change_time TIMESTAMP, change_by INTEGER)`,
		`CREATE TABLE pm_process (id INTEGER PRIMARY KEY AUTOINCREMENT, entity_id TEXT, name TEXT,
			state_entity_id TEXT, layout TEXT, config TEXT, create_time TIMESTAMP, create_by INTEGER,
			change_time TIMESTAMP, change_by INTEGER)`,
		`CREATE TABLE pm_activity (id INTEGER PRIMARY KEY AUTOINCREMENT, entity_id TEXT, name TEXT,
			config TEXT, create_time TIMESTAMP, create_by INTEGER, change_time TIMESTAMP, change_by INTEGER)`,
		`CREATE TABLE pm_activity_dialog (id INTEGER PRIMARY KEY AUTOINCREMENT, entity_id TEXT, name TEXT,
			config TEXT, create_time TIMESTAMP, create_by INTEGER, change_time TIMESTAMP, change_by INTEGER)`,
		`CREATE TABLE pm_transition (id INTEGER PRIMARY KEY AUTOINCREMENT, entity_id TEXT, name TEXT,
			config TEXT, create_time TIMESTAMP, create_by INTEGER, change_time TIMESTAMP, change_by INTEGER)`,
		`CREATE TABLE pm_transition_action (id INTEGER PRIMARY KEY AUTOINCREMENT, entity_id TEXT, name TEXT,
			config TEXT, create_time TIMESTAMP, create_by INTEGER, change_time TIMESTAMP, change_by INTEGER)`,
		`CREATE TABLE pm_process_preferences (process_entity_id TEXT, preferences_key TEXT, preferences_value TEXT)`,
		`CREATE TABLE pm_entity_sync (id INTEGER PRIMARY KEY AUTOINCREMENT, entity_type TEXT, entity_id TEXT,
			sync_state TEXT, create_time TEXT, change_time TEXT)`,
		`CREATE TABLE groups (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE group_user (user_id INTEGER, group_id INTEGER, permission_key TEXT)`,
	}
	for _, q := range stmts {
		_, err := db.Exec(database.ConvertPlaceholders(q))
		require.NoError(t, err, "ddl: %s", q)
	}
	return db
}

func auditSeedTicketBasics(t *testing.T, db *sql.DB) {
	t.Helper()
	now := time.Now().UTC()
	execs := [][2]any{
		{`INSERT INTO queue (id, name, valid_id) VALUES (1, 'Postmaster', 1)`, nil},
		{`INSERT INTO ticket_state_type (id, name) VALUES (1, 'new')`, nil},
		{`INSERT INTO ticket_state (id, name, type_id, valid_id) VALUES (1, 'new', 1, 1)`, nil},
		{`INSERT INTO ticket_state (id, name, type_id, valid_id) VALUES (2, 'closed', 1, 1)`, nil},
		{`INSERT INTO ticket_priority (id, name, valid_id) VALUES (1, '3 normal', 1)`, nil},
		{`INSERT INTO ticket_type (id, name, valid_id) VALUES (1, 'Unclassified', 1)`, nil},
		{`INSERT INTO ticket_lock_type (id, name) VALUES (1, 'unlock'), (2, 'lock')`, nil},
		{`INSERT INTO ticket_history_type (id, name) VALUES (1, 'ProcessTransitionAction')`, nil},
		{`INSERT INTO users (id, login, valid_id) VALUES (7, 'agent7', 1), (8, 'agent8', 1)`, nil},
	}
	for _, e := range execs {
		_, err := db.Exec(database.ConvertPlaceholders(e[0].(string)))
		require.NoError(t, err)
	}
	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO ticket (id, tn, title, queue_id, ticket_lock_id, type_id, user_id,
			ticket_state_id, ticket_priority_id, until_time, escalation_time,
			escalation_update_time, escalation_response_time, escalation_solution_time,
			archive_flag, create_time, create_by, change_time, change_by)
		VALUES (1, '202612240001', 'Audit ticket', 1, 1, 1, 7, 1, 1, 0, 0, 0, 0, 0, 0, ?, 7, ?, 7)`), now, now)
	require.NoError(t, err)
}

func TestUnmarshalConfig_DuplicateJSONKeyKeepsJSONValue(t *testing.T) {
	var cfg ProcessConfig
	// json.Unmarshal accepts duplicate keys (last wins); yaml.v3 rejects them.
	// The old code decoded into out with both, letting the failing YAML pass
	// overwrite the JSON result with the first value.
	require.NoError(t, UnmarshalConfig([]byte(`{"Description":"first","Description":"second"}`), &cfg))
	assert.Equal(t, "second", cfg.Description)
}

func TestUnmarshalConfig_FailedDecodeLeavesOutUntouched(t *testing.T) {
	cfg := ProcessConfig{Description: "keep", StartActivity: "keep"}
	err := UnmarshalConfig([]byte(`{"Description": [1, 2]}`), &cfg)
	require.Error(t, err)
	assert.Equal(t, "keep", cfg.Description)
	assert.Equal(t, "keep", cfg.StartActivity)
}

func TestParseOTRSExport_MissingStateErrors(t *testing.T) {
	assert.Equal(t, "", normalizeStateEntityID("", ""))
	_, _, err := ParseOTRSExport([]byte(`
Process:
  EntityID: P-NoState
  Name: No State
  Config:
    StartActivity: Activity-1
Activities:
  Activity-1:
    EntityID: Activity-1
    Name: One
`))
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrInvalidProcessExport)
}

func TestImportOTRSYAML_AtomicOnFailure(t *testing.T) {
	db := auditNewSQLiteDB(t)
	// Drop pm_transition so the import fails after dialogs and activities
	// have already been written inside the transaction.
	_, err := db.Exec(database.ConvertPlaceholders(`DROP TABLE pm_transition`))
	require.NoError(t, err)

	_, err = ImportOTRSYAML(context.Background(), NewRepository(db), []byte(sampleOTRSExportYAML), ImportOptions{UserID: 1})
	require.Error(t, err)

	for _, table := range []string{"pm_activity_dialog", "pm_activity", "pm_transition_action", "pm_process", "pm_entity_sync"} {
		var count int
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT COUNT(*) FROM "+table)).Scan(&count))
		assert.Equal(t, 0, count, "%s must be rolled back", table)
	}
}

func TestExecuteTransitionAction_UnknownModuleErrors(t *testing.T) {
	svc := &Service{}
	ta := &TransitionAction{
		EntityID: "TA-Bogus",
		Name:     "Bogus",
		Config:   TransitionActionConfig{Module: "Kernel::System::ProcessManagement::TransitionAction::NoSuchModule"},
	}
	// Unknown modules error before any DB access, so q may be nil.
	_, err := svc.executeSingleTransitionAction(context.Background(), nil, &models.Ticket{ID: 1}, nil, ta, 1, time.Now().UTC())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "NoSuchModule")
}

func TestExecuteTransitionActions_ReloadsSnapshotBetweenActions(t *testing.T) {
	db := auditNewSQLiteDB(t)
	auditSeedTicketBasics(t, db)
	svc := NewService(db)
	ctx := context.Background()

	def := &ProcessDefinition{
		Process: Process{Name: "Audit"},
		TransitionActions: map[string]*TransitionAction{
			"TA-1": {EntityID: "TA-1", Name: "Close", Config: TransitionActionConfig{
				Module: "Kernel::System::ProcessManagement::TransitionAction::TicketStateSet",
				Config: map[string]any{"State": "closed"},
			}},
			"TA-2": {EntityID: "TA-2", Name: "Reapply", Config: TransitionActionConfig{
				Module: "Kernel::System::ProcessManagement::TransitionAction::TicketStateSet",
				Config: map[string]any{"State": "<OTRS_TICKET_State>"},
			}},
		},
	}
	ticket := &models.Ticket{ID: 1, TicketNumber: "202612240001", Title: "Audit ticket", QueueID: 1, TicketLockID: 1, TypeID: new(1), UserID: new(7), TicketStateID: 1, TicketPriorityID: 1}

	_, err := svc.executeTransitionActions(ctx, db, ticket, def, []string{"TA-1", "TA-2"}, 7)
	require.NoError(t, err)
	assert.Equal(t, 2, ticket.TicketStateID, "second action must see the state set by the first")

	var dbState int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT ticket_state_id FROM ticket WHERE id = 1`)).Scan(&dbState))
	assert.Equal(t, 2, dbState)
}

func TestDialogRequiredLockAndPermissionEnforced(t *testing.T) {
	db := auditNewSQLiteDB(t)
	auditSeedTicketBasics(t, db)
	ctx := context.Background()

	now := time.Now().UTC()
	procCfg, err := MarshalConfigYAML(ProcessConfig{StartActivity: "Activity-1"})
	require.NoError(t, err)
	actCfg, err := MarshalConfigYAML(ActivityConfig{ActivityDialog: OrderedIDList{"Dialog-1"}})
	require.NoError(t, err)
	dlgCfg, err := MarshalConfigYAML(ActivityDialogConfig{
		Interface:    OrderedIDList{InterfaceAgent},
		RequiredLock: 1,
		Permission:   "rw",
	})
	require.NoError(t, err)

	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO pm_process (entity_id, name, state_entity_id, layout, config, create_time, create_by, change_time, change_by) VALUES ('Process-1', 'P', 'S1', '{}', ?, ?, 1, ?, 1)`), procCfg, now, now)
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO pm_activity (entity_id, name, config, create_time, create_by, change_time, change_by) VALUES ('Activity-1', 'A', ?, ?, 1, ?, 1)`), actCfg, now, now)
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO pm_activity_dialog (entity_id, name, config, create_time, create_by, change_time, change_by) VALUES ('Dialog-1', 'D', ?, ?, 1, ?, 1)`), dlgCfg, now, now)
	require.NoError(t, err)

	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO dynamic_field (id, name, label, field_type, object_type, valid_id, config) VALUES (1, 'ProcessManagementProcessID', 'p', 'Text', 'Ticket', 1, '{}'), (2, 'ProcessManagementActivityID', 'a', 'Text', 'Ticket', 1, '{}')`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO dynamic_field_value (field_id, object_id, value_text) VALUES (1, 1, 'Process-1'), (2, 1, 'Activity-1')`))
	require.NoError(t, err)

	svc := NewService(db)

	// Unlocked ticket: rejected even for the would-be holder.
	_, err = svc.GetActivityDialogForUser(ctx, 1, "Dialog-1", InterfaceAgent, 7)
	require.ErrorIs(t, err, ErrDialogForbidden)

	// Locked by user 7, but actor is user 8.
	_, err = db.Exec(database.ConvertPlaceholders(`UPDATE ticket SET ticket_lock_id = 2, user_id = 7 WHERE id = 1`))
	require.NoError(t, err)
	_, err = svc.GetActivityDialogForUser(ctx, 1, "Dialog-1", InterfaceAgent, 8)
	require.ErrorIs(t, err, ErrDialogForbidden)

	// Locked by actor, but actor lacks the 'rw' permission key.
	_, err = svc.GetActivityDialogForUser(ctx, 1, "Dialog-1", InterfaceAgent, 7)
	require.ErrorIs(t, err, ErrDialogForbidden)

	// Grant 'rw': dialog loads; submit by a non-holder is still rejected.
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO group_user (user_id, group_id, permission_key) VALUES (7, 1, 'rw')`))
	require.NoError(t, err)
	_, err = svc.GetActivityDialogForUser(ctx, 1, "Dialog-1", InterfaceAgent, 7)
	require.NoError(t, err)

	_, err = svc.SubmitActivityDialog(ctx, DialogSubmitRequest{
		TicketID: 1, DialogEntityID: "Dialog-1", Interface: InterfaceAgent, ActorUserID: 8,
	})
	require.ErrorIs(t, err, ErrDialogForbidden)
}

func TestWriteOTRSDynamicFieldValue_RollsBackOnInsertFailure(t *testing.T) {
	db := auditNewSQLiteDB(t)
	svc := &Service{repo: NewRepository(db)}
	df := otrsDynamicFieldDef{ID: 1, Name: "AuditField", FieldType: "Text"}

	require.NoError(t, svc.writeOTRSDynamicFieldValue(context.Background(), db, 1, preparedDynamicFieldWrite{Field: df, RawText: "old"}))

	// sql-converted: sqlite trigger DDL; body contains ';' the stacked-query guard rejects
	_, err := db.Exec(`CREATE TRIGGER fail_df_insert BEFORE INSERT ON dynamic_field_value BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	require.NoError(t, err)

	err = svc.writeOTRSDynamicFieldValue(context.Background(), db, 1, preparedDynamicFieldWrite{Field: df, RawText: "new"})
	require.Error(t, err)

	var count int
	var val string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT COUNT(*), COALESCE(MAX(value_text), '') FROM dynamic_field_value WHERE field_id = 1 AND object_id = 1`)).Scan(&count, &val))
	assert.Equal(t, 1, count)
	assert.Equal(t, "old", val, "failed insert must roll back the delete")
}
