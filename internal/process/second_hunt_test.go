package process

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
)

// TestTransitionActions_FieldWritesRollBackWithStepTx proves DynamicFieldSet
// and CustomFieldSet writes made inside the step transaction are rolled back
// when a later action fails, and that loadTicketSnapshot through the tx sees
// the uncommitted custom-field write.
func TestTransitionActions_FieldWritesRollBackWithStepTx(t *testing.T) {
	db := auditNewSQLiteDB(t)
	auditSeedTicketBasics(t, db)
	ctx := context.Background()
	for _, col := range []string{"valid_id INTEGER", "create_time TEXT", "create_by INTEGER", "change_time TEXT", "change_by INTEGER"} {
		_, err := db.Exec(database.ConvertPlaceholders(`ALTER TABLE ticket_history_type ADD COLUMN ` + col))
		require.NoError(t, err)
	}
	svc := NewService(db)

	_, err := db.Exec(database.ConvertPlaceholders(`CREATE TABLE gk_custom_field_value (
		id INTEGER PRIMARY KEY AUTOINCREMENT, field_id INTEGER, object_id INTEGER,
		val_text TEXT, val_int INTEGER, val_decimal REAL, val_decimal2 REAL,
		val_date TEXT, val_datetime TEXT, val_json TEXT)`))
	require.NoError(t, err)

	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO dynamic_field (id, name, label, field_type, object_type, valid_id, config)
		VALUES (10, 'RollDF', 'Roll DF', 'Text', 'Ticket', 1, '{}')`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO gk_custom_field_def (id, name, label, entity_type, field_type, owner_type, owner_name,
			migrated_from, section, field_order, description, placeholder, required, config,
			valid_id, create_time, create_by, change_time, change_by)
		VALUES (10, 'roll_cf', 'Roll CF', 'ticket', 'text', 'admin', '', 0, 'workflow', 10, '', '', 0, X'7b7d', 1, '2026-12-24T00:00:00Z', 1, '2026-12-24T00:00:00Z', 1)`))
	require.NoError(t, err)

	def := &ProcessDefinition{
		Process: Process{Name: "Roll"},
		TransitionActions: map[string]*TransitionAction{
			"TA-DF": {EntityID: "TA-DF", Name: "DF", Config: TransitionActionConfig{
				Module: "Kernel::System::ProcessManagement::TransitionAction::DynamicFieldSet",
				Config: map[string]any{"RollDF": "tx-value"},
			}},
			"TA-CF": {EntityID: "TA-CF", Name: "CF", Config: TransitionActionConfig{
				Module: "Kernel::System::ProcessManagement::TransitionAction::CustomFieldSet",
				Config: map[string]any{"roll_cf": "tx-cf"},
			}},
			"TA-BAD": {EntityID: "TA-BAD", Name: "Bad", Config: TransitionActionConfig{
				Module: "Kernel::System::ProcessManagement::TransitionAction::TicketStateSet",
				Config: map[string]any{"State": "no-such-state"},
			}},
		},
	}
	ticket := &models.Ticket{ID: 1, TicketNumber: "202612240001", Title: "Audit ticket", QueueID: 1, TicketLockID: 1, TypeID: new(1), UserID: new(7), TicketStateID: 1, TicketPriorityID: 1}

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = svc.executeTransitionActions(ctx, tx, ticket, def, []string{"TA-DF", "TA-CF", "TA-BAD"}, 7)
	t.Logf("executeTransitionActions error: %v", err)
	require.Error(t, err)

	// Snapshot through the same tx must see the uncommitted writes.
	snap, err := svc.loadTicketSnapshot(ctx, tx, ticket)
	require.NoError(t, err)
	assert.Contains(t, snap.Fields["customfield_roll_cf"], "tx-cf")
	assert.Contains(t, snap.Fields["dynamicfield_rolldf"], "tx-value")

	require.NoError(t, tx.Rollback())

	var dfCount, cfCount int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT COUNT(*) FROM dynamic_field_value WHERE field_id = 10 AND object_id = 1`)).Scan(&dfCount))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT COUNT(*) FROM gk_custom_field_value WHERE field_id = 10 AND object_id = 1`)).Scan(&cfCount))
	assert.Equal(t, 0, dfCount, "dynamic field write must roll back with the step tx")
	assert.Equal(t, 0, cfCount, "custom field write must roll back with the step tx")
}

// TestRollbackInstantiatedTicket_PreservesOtherObjectFieldValues proves
// rollback deletes only Ticket-scoped field values when object_id collides
// with a value belonging to another object type.
func TestRollbackInstantiatedTicket_PreservesOtherObjectFieldValues(t *testing.T) {
	db := auditNewSQLiteDB(t)
	ctx := context.Background()

	_, err := db.Exec(database.ConvertPlaceholders(`CREATE TABLE gk_custom_field_value (
		id INTEGER PRIMARY KEY AUTOINCREMENT, field_id INTEGER, object_id INTEGER,
		val_text TEXT, val_int INTEGER, val_decimal REAL, val_decimal2 REAL,
		val_date TEXT, val_datetime TEXT, val_json TEXT)`))
	require.NoError(t, err)

	_, err = db.Exec(database.ConvertPlaceholders(`
		CREATE TABLE article (id INTEGER PRIMARY KEY AUTOINCREMENT, ticket_id INTEGER)`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`
		CREATE TABLE article_data_mime (id INTEGER PRIMARY KEY AUTOINCREMENT, article_id INTEGER)`))
	require.NoError(t, err)
	now := time.Now().UTC()
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO ticket (id, tn, title, queue_id, ticket_lock_id, type_id, user_id,
			ticket_state_id, ticket_priority_id, until_time, escalation_time,
			escalation_update_time, escalation_response_time, escalation_solution_time,
			archive_flag, create_time, create_by, change_time, change_by)
		VALUES (99, '2026122499', 'Rollback ticket', 1, 1, 1, 7, 1, 1, 0, 0, 0, 0, 0, 0, ?, 7, ?, 7)`), now, now)
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO dynamic_field (id, name, label, field_type, object_type, valid_id, config)
		VALUES (1, 'TicketDF', 'T', 'Text', 'Ticket', 1, '{}'), (2, 'UserDF', 'U', 'Text', 'User', 1, '{}')`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO dynamic_field_value (field_id, object_id, value_text) VALUES (1, 99, 'ticket'), (2, 99, 'user')`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO gk_custom_field_def (id, name, label, entity_type, field_type, owner_type, owner_name,
			migrated_from, section, field_order, description, placeholder, required, config,
			valid_id, create_time, create_by, change_time, change_by)
		VALUES (1, 'ticket_cf', 'T', 'ticket', 'text', 'admin', '', 0, 'workflow', 10, '', '', 0, '{}', 1, ?, 1, ?, 1),
		       (2, 'agent_cf', 'A', 'agent', 'text', 'admin', '', 0, 'workflow', 10, '', '', 0, '{}', 1, ?, 1, ?, 1)`), now, now, now, now)
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO gk_custom_field_value (field_id, object_id, val_text) VALUES (1, 99, 'ticket'), (2, 99, 'agent')`))
	require.NoError(t, err)

	svc := NewService(db)
	require.NoError(t, svc.rollbackInstantiatedTicket(ctx, 99))

	count := func(query string, args ...any) int {
		var n int
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(query), args...).Scan(&n))
		return n
	}
	assert.Equal(t, 0, count(`SELECT COUNT(*) FROM dynamic_field_value WHERE field_id = 1 AND object_id = 99`))
	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM dynamic_field_value WHERE field_id = 2 AND object_id = 99`), "User dynamic field value must survive")
	assert.Equal(t, 0, count(`SELECT COUNT(*) FROM gk_custom_field_value WHERE field_id = 1 AND object_id = 99`))
	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM gk_custom_field_value WHERE field_id = 2 AND object_id = 99`), "non-Ticket custom field value must survive")
	assert.Equal(t, 0, count(`SELECT COUNT(*) FROM ticket WHERE id = ?`, 99))
}

// TestCustomerRequiredLock_MeansLockedByAnyone proves a customer dialog with
// RequiredLock loads/submits when the ticket is locked by an agent (customer
// submissions are attributed to the system user), and is blocked when unlocked.
func TestCustomerRequiredLock_MeansLockedByAnyone(t *testing.T) {
	db := auditNewSQLiteDB(t)
	auditSeedTicketBasics(t, db)
	ctx := context.Background()

	now := time.Now().UTC()
	procCfg, err := MarshalConfigYAML(ProcessConfig{StartActivity: "Activity-1"})
	require.NoError(t, err)
	actCfg, err := MarshalConfigYAML(ActivityConfig{ActivityDialog: OrderedIDList{"Dialog-1"}})
	require.NoError(t, err)
	dlgCfg, err := MarshalConfigYAML(ActivityDialogConfig{
		Interface:    OrderedIDList{InterfaceCustomer},
		RequiredLock: 1,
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

	_, err = db.Exec(database.ConvertPlaceholders(`ALTER TABLE ticket_history_type ADD COLUMN valid_id INTEGER`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`ALTER TABLE ticket_history_type ADD COLUMN create_time TEXT`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`ALTER TABLE ticket_history_type ADD COLUMN create_by INTEGER`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`ALTER TABLE ticket_history_type ADD COLUMN change_time TEXT`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`ALTER TABLE ticket_history_type ADD COLUMN change_by INTEGER`))
	require.NoError(t, err)

	svc := NewService(db)

	// Unlocked: blocked for the customer (system user 1).
	_, err = svc.GetActivityDialogForUser(ctx, 1, "Dialog-1", InterfaceCustomer, 1)
	require.ErrorIs(t, err, ErrDialogForbidden)

	// Locked by agent 7: customer (system user 1) may load and submit.
	_, err = db.Exec(database.ConvertPlaceholders(`UPDATE ticket SET ticket_lock_id = 2, user_id = 7 WHERE id = 1`))
	require.NoError(t, err)
	_, err = svc.GetActivityDialogForUser(ctx, 1, "Dialog-1", InterfaceCustomer, 1)
	require.NoError(t, err)
	_, err = svc.SubmitActivityDialog(ctx, DialogSubmitRequest{
		TicketID: 1, DialogEntityID: "Dialog-1", Interface: InterfaceCustomer, ActorUserID: 1,
		CustomerLogin: "cust@example.com", CustomerEmail: "cust@example.com",
	})
	require.NoError(t, err)
}
