package process

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Repository handles persistence for OTRS pm_* process tables and ticket process fields.
type Repository struct {
	db *sql.DB
}

// NewRepository creates a process Repository backed by db.
func NewRepository(db *sql.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) ensureReady(ctx context.Context) (context.Context, int, error) {
	if r == nil || r.db == nil {
		return ctx, 0, errors.New("process repository is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return ctx, 1, nil
}

// ListProcesses returns summaries for all processes (or only active S1 processes when activeOnly is true).
func (r *Repository) ListProcesses(ctx context.Context, activeOnly bool) ([]ProcessSummary, error) {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return nil, err
	}

	var rows *sql.Rows
	if activeOnly {
		rows, err = r.db.QueryContext(ctx, database.ConvertPlaceholders(`
			SELECT id, entity_id, name, state_entity_id, config, create_time, change_time
			FROM pm_process
			WHERE state_entity_id = ?
			ORDER BY name, id
		`), StateActive)
	} else {
		rows, err = r.db.QueryContext(ctx, database.ConvertPlaceholders(`
			SELECT id, entity_id, name, state_entity_id, config, create_time, change_time
			FROM pm_process
			ORDER BY name, id
		`))
	}
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	defer rows.Close()

	var result []ProcessSummary
	for rows.Next() {
		var (
			id         int
			entityID   string
			name       string
			stateID    string
			cfgRaw     []byte
			createTime time.Time
			changeTime time.Time
		)
		if err := rows.Scan(&id, &entityID, &name, &stateID, &cfgRaw, &createTime, &changeTime); err != nil {
			return nil, fmt.Errorf("scan process summary: %w", err)
		}

		var cfg ProcessConfig
		if err := UnmarshalConfig(cfgRaw, &cfg); err != nil {
			return nil, fmt.Errorf("decode process %s config: %w", entityID, err)
		}

		actSet := make(map[string]struct{})
		if cfg.StartActivity != "" {
			actSet[cfg.StartActivity] = struct{}{}
		}
		transCount := 0
		for src, stepMap := range cfg.Path {
			actSet[src] = struct{}{}
			for _, step := range stepMap {
				transCount++
				if step.ActivityEntityID != "" {
					actSet[step.ActivityEntityID] = struct{}{}
				}
			}
		}

		result = append(result, ProcessSummary{
			ID:              id,
			EntityID:        entityID,
			Name:            name,
			StateEntityID:   stateID,
			StateLabel:      StateLabel(stateID),
			Description:     cfg.Description,
			StartActivity:   cfg.StartActivity,
			ActivityCount:   len(actSet),
			TransitionCount: transCount,
			CreateTime:      createTime,
			ChangeTime:      changeTime,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate processes: %w", err)
	}
	return result, nil
}

// GetProcessRow loads a single pm_process row by entity_id without loading referenced entities.
func (r *Repository) GetProcessRow(ctx context.Context, entityID string) (*Process, error) {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return nil, err
	}
	entityID = strings.TrimSpace(entityID)
	if entityID == "" {
		return nil, ErrProcessNotFound
	}

	var (
		p         Process
		layoutRaw []byte
		configRaw []byte
	)
	err = r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id, entity_id, name, state_entity_id, layout, config, create_time, create_by, change_time, change_by
		FROM pm_process
		WHERE entity_id = ?
	`), entityID).Scan(
		&p.ID, &p.EntityID, &p.Name, &p.StateEntityID, &layoutRaw, &configRaw,
		&p.CreateTime, &p.CreateBy, &p.ChangeTime, &p.ChangeBy,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrProcessNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load process %s: %w", entityID, err)
	}

	if err := UnmarshalConfig(layoutRaw, &p.Layout); err != nil {
		return nil, fmt.Errorf("decode process %s layout: %w", entityID, err)
	}
	if err := UnmarshalConfig(configRaw, &p.Config); err != nil {
		return nil, fmt.Errorf("decode process %s config: %w", entityID, err)
	}
	return &p, nil
}

// LoadProcess loads a ProcessDefinition including all referenced activities,
// activity dialogs, transitions, transition actions, and process preferences.
func (r *Repository) LoadProcess(ctx context.Context, entityID string) (*ProcessDefinition, error) {
	proc, err := r.GetProcessRow(ctx, entityID)
	if err != nil {
		return nil, err
	}

	def := &ProcessDefinition{
		Process:           *proc,
		Activities:        make(map[string]*Activity),
		ActivityDialogs:   make(map[string]*ActivityDialog),
		Transitions:       make(map[string]*Transition),
		TransitionActions: make(map[string]*TransitionAction),
		Preferences:       make(map[string]string),
	}

	actIDs := make(map[string]struct{})
	if proc.Config.StartActivity != "" {
		actIDs[proc.Config.StartActivity] = struct{}{}
	}
	dialogIDs := make(map[string]struct{})
	if proc.Config.StartActivityDialog != "" {
		dialogIDs[proc.Config.StartActivityDialog] = struct{}{}
	}
	transIDs := make(map[string]struct{})
	actionIDs := make(map[string]struct{})

	for srcAct, stepMap := range proc.Config.Path {
		if srcAct != "" {
			actIDs[srcAct] = struct{}{}
		}
		for transID, step := range stepMap {
			if transID != "" {
				transIDs[transID] = struct{}{}
			}
			if step.ActivityEntityID != "" {
				actIDs[step.ActivityEntityID] = struct{}{}
			}
			for _, actionID := range step.TransitionAction {
				if actionID != "" {
					actionIDs[actionID] = struct{}{}
				}
			}
		}
	}

	for _, aid := range sortedKeys(actIDs) {
		act, err := r.GetActivity(ctx, aid)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if act != nil {
			def.Activities[aid] = act
			for _, did := range act.Config.ActivityDialog {
				if did != "" {
					dialogIDs[did] = struct{}{}
				}
			}
		}
	}

	for _, did := range sortedKeys(dialogIDs) {
		dlg, err := r.GetActivityDialog(ctx, did)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if dlg != nil {
			def.ActivityDialogs[did] = dlg
		}
	}

	for _, tid := range sortedKeys(transIDs) {
		tr, err := r.GetTransition(ctx, tid)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if tr != nil {
			def.Transitions[tid] = tr
		}
	}

	for _, taid := range sortedKeys(actionIDs) {
		ta, err := r.GetTransitionAction(ctx, taid)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if ta != nil {
			def.TransitionActions[taid] = ta
		}
	}

	prefs, err := r.GetProcessPreferences(ctx, proc.EntityID)
	if err != nil {
		return nil, err
	}
	def.Preferences = prefs

	return def, nil
}

// GetActivity fetches a pm_activity row by entity_id.
func (r *Repository) GetActivity(ctx context.Context, entityID string) (*Activity, error) {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return nil, err
	}
	var (
		a      Activity
		cfgRaw []byte
	)
	err = r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id, entity_id, name, config, create_time, create_by, change_time, change_by
		FROM pm_activity
		WHERE entity_id = ?
	`), entityID).Scan(
		&a.ID, &a.EntityID, &a.Name, &cfgRaw,
		&a.CreateTime, &a.CreateBy, &a.ChangeTime, &a.ChangeBy,
	)
	if err != nil {
		return nil, err
	}
	if err := UnmarshalConfig(cfgRaw, &a.Config); err != nil {
		return nil, fmt.Errorf("decode activity %s config: %w", entityID, err)
	}
	return &a, nil
}

// GetActivityDialog fetches a pm_activity_dialog row by entity_id.
func (r *Repository) GetActivityDialog(ctx context.Context, entityID string) (*ActivityDialog, error) {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return nil, err
	}
	var (
		d      ActivityDialog
		cfgRaw []byte
	)
	err = r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id, entity_id, name, config, create_time, create_by, change_time, change_by
		FROM pm_activity_dialog
		WHERE entity_id = ?
	`), entityID).Scan(
		&d.ID, &d.EntityID, &d.Name, &cfgRaw,
		&d.CreateTime, &d.CreateBy, &d.ChangeTime, &d.ChangeBy,
	)
	if err != nil {
		return nil, err
	}
	if err := UnmarshalConfig(cfgRaw, &d.Config); err != nil {
		return nil, fmt.Errorf("decode activity dialog %s config: %w", entityID, err)
	}
	return &d, nil
}

// GetTransition fetches a pm_transition row by entity_id.
func (r *Repository) GetTransition(ctx context.Context, entityID string) (*Transition, error) {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return nil, err
	}
	var (
		tr     Transition
		cfgRaw []byte
	)
	err = r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id, entity_id, name, config, create_time, create_by, change_time, change_by
		FROM pm_transition
		WHERE entity_id = ?
	`), entityID).Scan(
		&tr.ID, &tr.EntityID, &tr.Name, &cfgRaw,
		&tr.CreateTime, &tr.CreateBy, &tr.ChangeTime, &tr.ChangeBy,
	)
	if err != nil {
		return nil, err
	}
	if err := UnmarshalConfig(cfgRaw, &tr.Config); err != nil {
		return nil, fmt.Errorf("decode transition %s config: %w", entityID, err)
	}
	return &tr, nil
}

// GetTransitionAction fetches a pm_transition_action row by entity_id.
func (r *Repository) GetTransitionAction(ctx context.Context, entityID string) (*TransitionAction, error) {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return nil, err
	}
	var (
		ta     TransitionAction
		cfgRaw []byte
	)
	err = r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id, entity_id, name, config, create_time, create_by, change_time, change_by
		FROM pm_transition_action
		WHERE entity_id = ?
	`), entityID).Scan(
		&ta.ID, &ta.EntityID, &ta.Name, &cfgRaw,
		&ta.CreateTime, &ta.CreateBy, &ta.ChangeTime, &ta.ChangeBy,
	)
	if err != nil {
		return nil, err
	}
	if err := UnmarshalConfig(cfgRaw, &ta.Config); err != nil {
		return nil, fmt.Errorf("decode transition action %s config: %w", entityID, err)
	}
	return &ta, nil
}

// GetProcessPreferences returns all key/value preferences for a process entity_id.
func (r *Repository) GetProcessPreferences(ctx context.Context, processEntityID string) (map[string]string, error) {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, database.ConvertPlaceholders(`
		SELECT preferences_key, COALESCE(preferences_value, '')
		FROM pm_process_preferences
		WHERE process_entity_id = ?
		ORDER BY preferences_key
	`), processEntityID)
	if err != nil {
		return nil, fmt.Errorf("load process preferences for %s: %w", processEntityID, err)
	}
	defer rows.Close()

	prefs := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("scan process preference: %w", err)
		}
		prefs[k] = v
	}
	return prefs, rows.Err()
}

// SetProcessPreference upserts a single preference key/value pair in pm_process_preferences.
func (r *Repository) SetProcessPreference(ctx context.Context, processEntityID, key, value string) error {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	processEntityID = strings.TrimSpace(processEntityID)
	key = strings.TrimSpace(key)
	if processEntityID == "" || key == "" {
		return nil
	}

	if _, err := r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM pm_process_preferences
		WHERE process_entity_id = ? AND preferences_key = ?
	`), processEntityID, key); err != nil {
		return fmt.Errorf("clear process preference %s.%s: %w", processEntityID, key, err)
	}

	if _, err := r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO pm_process_preferences (process_entity_id, preferences_key, preferences_value)
		VALUES (?, ?, ?)
	`), processEntityID, key, value); err != nil {
		return fmt.Errorf("save process preference %s.%s: %w", processEntityID, key, err)
	}
	return nil
}

// UpsertProcess inserts or updates a pm_process row using canonical YAML for layout and config.
func (r *Repository) UpsertProcess(ctx context.Context, p *Process, userID int) error {
	ctx, defaultUser, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	if userID <= 0 {
		userID = defaultUser
	}

	layoutYAML, err := MarshalConfigYAML(p.Layout)
	if err != nil {
		return err
	}
	configYAML, err := MarshalConfigYAML(p.Config)
	if err != nil {
		return err
	}
	now := time.Now().UTC()

	var existingID int
	err = r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id FROM pm_process WHERE entity_id = ?
	`), p.EntityID).Scan(&existingID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	if existingID > 0 {
		_, err = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE pm_process
			SET name = ?, state_entity_id = ?, layout = ?, config = ?, change_time = ?, change_by = ?
			WHERE id = ?
		`), p.Name, p.StateEntityID, layoutYAML, configYAML, now, userID, existingID)
		p.ID = existingID
		return err
	}

	_, err = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO pm_process (entity_id, name, state_entity_id, layout, config, create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`), p.EntityID, p.Name, p.StateEntityID, layoutYAML, configYAML, now, userID, now, userID)
	if err != nil {
		return err
	}

	_ = r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id FROM pm_process WHERE entity_id = ?
	`), p.EntityID).Scan(&p.ID)
	return nil
}

// UpsertActivity inserts or updates a pm_activity row with canonical YAML config.
func (r *Repository) UpsertActivity(ctx context.Context, a *Activity, userID int) error {
	ctx, defaultUser, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	if userID <= 0 {
		userID = defaultUser
	}

	cfgYAML, err := MarshalConfigYAML(a.Config)
	if err != nil {
		return err
	}
	now := time.Now().UTC()

	var existingID int
	err = r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id FROM pm_activity WHERE entity_id = ?
	`), a.EntityID).Scan(&existingID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	if existingID > 0 {
		_, err = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE pm_activity SET name = ?, config = ?, change_time = ?, change_by = ? WHERE id = ?
		`), a.Name, cfgYAML, now, userID, existingID)
		a.ID = existingID
		return err
	}

	_, err = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO pm_activity (entity_id, name, config, create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`), a.EntityID, a.Name, cfgYAML, now, userID, now, userID)
	return err
}

// UpsertActivityDialog inserts or updates a pm_activity_dialog row with canonical YAML config.
func (r *Repository) UpsertActivityDialog(ctx context.Context, d *ActivityDialog, userID int) error {
	ctx, defaultUser, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	if userID <= 0 {
		userID = defaultUser
	}

	cfgYAML, err := MarshalConfigYAML(d.Config)
	if err != nil {
		return err
	}
	now := time.Now().UTC()

	var existingID int
	err = r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id FROM pm_activity_dialog WHERE entity_id = ?
	`), d.EntityID).Scan(&existingID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	if existingID > 0 {
		_, err = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE pm_activity_dialog SET name = ?, config = ?, change_time = ?, change_by = ? WHERE id = ?
		`), d.Name, cfgYAML, now, userID, existingID)
		d.ID = existingID
		return err
	}

	_, err = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO pm_activity_dialog (entity_id, name, config, create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`), d.EntityID, d.Name, cfgYAML, now, userID, now, userID)
	return err
}

// UpsertTransition inserts or updates a pm_transition row with canonical YAML config.
func (r *Repository) UpsertTransition(ctx context.Context, tr *Transition, userID int) error {
	ctx, defaultUser, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	if userID <= 0 {
		userID = defaultUser
	}

	cfgYAML, err := MarshalConfigYAML(tr.Config)
	if err != nil {
		return err
	}
	now := time.Now().UTC()

	var existingID int
	err = r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id FROM pm_transition WHERE entity_id = ?
	`), tr.EntityID).Scan(&existingID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	if existingID > 0 {
		_, err = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE pm_transition SET name = ?, config = ?, change_time = ?, change_by = ? WHERE id = ?
		`), tr.Name, cfgYAML, now, userID, existingID)
		tr.ID = existingID
		return err
	}

	_, err = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO pm_transition (entity_id, name, config, create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`), tr.EntityID, tr.Name, cfgYAML, now, userID, now, userID)
	return err
}

// UpsertTransitionAction inserts or updates a pm_transition_action row with canonical YAML config.
func (r *Repository) UpsertTransitionAction(ctx context.Context, ta *TransitionAction, userID int) error {
	ctx, defaultUser, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	if userID <= 0 {
		userID = defaultUser
	}

	cfgYAML, err := MarshalConfigYAML(ta.Config)
	if err != nil {
		return err
	}
	now := time.Now().UTC()

	var existingID int
	err = r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id FROM pm_transition_action WHERE entity_id = ?
	`), ta.EntityID).Scan(&existingID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	if existingID > 0 {
		_, err = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE pm_transition_action SET name = ?, config = ?, change_time = ?, change_by = ? WHERE id = ?
		`), ta.Name, cfgYAML, now, userID, existingID)
		ta.ID = existingID
		return err
	}

	_, err = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO pm_transition_action (entity_id, name, config, create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`), ta.EntityID, ta.Name, cfgYAML, now, userID, now, userID)
	return err
}

// SetEntitySync records sync state in pm_entity_sync.
func (r *Repository) SetEntitySync(ctx context.Context, entityType, entityID, syncState string) error {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	now := time.Now().UTC()

	var count int
	err = r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT COUNT(*) FROM pm_entity_sync WHERE entity_type = ? AND entity_id = ?
	`), entityType, entityID).Scan(&count)
	if err != nil {
		return fmt.Errorf("check pm_entity_sync: %w", err)
	}

	if count > 0 {
		if _, err := r.db.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE pm_entity_sync SET sync_state = ?, change_time = ?
			WHERE entity_type = ? AND entity_id = ?
		`), syncState, now, entityType, entityID); err != nil {
			return fmt.Errorf("update pm_entity_sync: %w", err)
		}
		return nil
	}

	_, err = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO pm_entity_sync (entity_type, entity_id, sync_state, create_time, change_time)
		VALUES (?, ?, ?, ?, ?)
	`), entityType, entityID, syncState, now, now)
	if err != nil {
		return fmt.Errorf("insert pm_entity_sync: %w", err)
	}
	return nil
}

// DeleteProcess removes a process row along with its preferences and pm_entity_sync record.
func (r *Repository) DeleteProcess(ctx context.Context, entityID string) error {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	entityID = strings.TrimSpace(entityID)
	if entityID == "" {
		return ErrProcessNotFound
	}

	if _, err := r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM pm_process_preferences WHERE process_entity_id = ?
	`), entityID); err != nil {
		return fmt.Errorf("delete process preferences: %w", err)
	}

	if err := r.DeleteProcessTemplatesByProcess(ctx, entityID); err != nil {
		return err
	}

	if _, err := r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM pm_entity_sync WHERE entity_type = ? AND entity_id = ?
	`), EntityTypeProcess, entityID); err != nil {
		return fmt.Errorf("delete process entity sync: %w", err)
	}

	res, err := r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM pm_process WHERE entity_id = ?
	`), entityID)
	if err != nil {
		return fmt.Errorf("delete process %s: %w", entityID, err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrProcessNotFound
	}
	return nil
}

// EnsureProcessDynamicFields guarantees the internal OTRS process tracking
// dynamic fields exist on Ticket objects.
func (r *Repository) EnsureProcessDynamicFields(ctx context.Context, userID int) (int, int, error) {
	ctx, defaultUser, err := r.ensureReady(ctx)
	if err != nil {
		return 0, 0, err
	}
	if userID <= 0 {
		userID = defaultUser
	}

	procFieldID, err := r.ensureInternalTicketField(ctx, FieldProcessID, "Process", userID)
	if err != nil {
		return 0, 0, err
	}
	actFieldID, err := r.ensureInternalTicketField(ctx, FieldActivityID, "Activity", userID)
	if err != nil {
		return 0, 0, err
	}
	return procFieldID, actFieldID, nil
}

func (r *Repository) ensureInternalTicketField(ctx context.Context, name, label string, userID int) (int, error) {
	var id int
	err := r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id FROM dynamic_field WHERE name = ?
	`), name).Scan(&id)
	if err == nil && id > 0 {
		return id, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("lookup dynamic field %s: %w", name, err)
	}

	var nextOrder int
	if err := r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT COALESCE(MAX(field_order), 0) + 1 FROM dynamic_field
	`)).Scan(&nextOrder); err != nil {
		nextOrder = 1
	}

	now := time.Now().UTC()
	cfg := []byte("{}\n")
	_, insertErr := r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO dynamic_field (
			internal_field, name, label, field_order,
			field_type, object_type, config, valid_id,
			create_time, create_by, change_time, change_by
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`), 1, name, label, nextOrder, "Text", "Ticket", cfg, 1, now, userID, now, userID)

	if err := r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id FROM dynamic_field WHERE name = ?
	`), name).Scan(&id); err != nil {
		if insertErr != nil {
			return 0, fmt.Errorf("create internal dynamic field %s: %w", name, insertErr)
		}
		return 0, fmt.Errorf("reload internal dynamic field %s: %w", name, err)
	}
	return id, nil
}

// GetTicketProcessFields returns the ProcessManagementProcessID and ProcessManagementActivityID values for a ticket.
func (r *Repository) GetTicketProcessFields(ctx context.Context, ticketID int) (string, string, error) {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return "", "", err
	}
	rows, err := r.db.QueryContext(ctx, database.ConvertPlaceholders(`
		SELECT df.name, COALESCE(dfv.value_text, '')
		FROM dynamic_field_value dfv
		INNER JOIN dynamic_field df ON df.id = dfv.field_id
		WHERE dfv.object_id = ?
		  AND df.name IN ('ProcessManagementProcessID', 'ProcessManagementActivityID')
	`), ticketID)
	if err != nil {
		return "", "", fmt.Errorf("query ticket process dynamic fields: %w", err)
	}
	defer rows.Close()

	var processID, activityID string
	for rows.Next() {
		var name, val string
		if err := rows.Scan(&name, &val); err != nil {
			return "", "", fmt.Errorf("scan ticket process field: %w", err)
		}
		switch name {
		case FieldProcessID:
			processID = strings.TrimSpace(val)
		case FieldActivityID:
			activityID = strings.TrimSpace(val)
		}
	}
	return processID, activityID, rows.Err()
}

// SetTicketProcessFields stores ProcessManagementProcessID and ProcessManagementActivityID for a ticket.
func (r *Repository) SetTicketProcessFields(ctx context.Context, ticketID int, processEntityID, activityEntityID string, userID int) error {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	procFieldID, actFieldID, err := r.EnsureProcessDynamicFields(ctx, userID)
	if err != nil {
		return err
	}

	if err := r.upsertDynamicFieldText(ctx, procFieldID, ticketID, processEntityID); err != nil {
		return err
	}
	if err := r.upsertDynamicFieldText(ctx, actFieldID, ticketID, activityEntityID); err != nil {
		return err
	}
	return nil
}

func (r *Repository) upsertDynamicFieldText(ctx context.Context, fieldID, objectID int, value string) error {
	if _, err := r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM dynamic_field_value WHERE field_id = ? AND object_id = ?
	`), fieldID, objectID); err != nil {
		return fmt.Errorf("delete dynamic_field_value (%d, %d): %w", fieldID, objectID, err)
	}

	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil
	}

	if _, err := r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO dynamic_field_value (field_id, object_id, value_text)
		VALUES (?, ?, ?)
	`), fieldID, objectID, trimmed); err != nil {
		return fmt.Errorf("insert dynamic_field_value (%d, %d): %w", fieldID, objectID, err)
	}
	return nil
}

// sortedProcessTransitionIDs returns deterministic outgoing transition ordering.
func sortedProcessTransitionIDs(stepMap map[string]PathStep) []string {
	ids := make([]string, 0, len(stepMap))
	for tid := range stepMap {
		ids = append(ids, tid)
	}
	sort.Strings(ids)
	return ids
}

// DeleteProcessPreference removes a single key from pm_process_preferences.
func (r *Repository) DeleteProcessPreference(ctx context.Context, processEntityID, key string) error {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM pm_process_preferences WHERE process_entity_id = ? AND preferences_key = ?
	`), strings.TrimSpace(processEntityID), strings.TrimSpace(key))
	if err != nil {
		return fmt.Errorf("delete process preference %s/%s: %w", processEntityID, key, err)
	}
	return nil
}

// TicketStepSLAFields stores the persisted dynamic field values for a ticket's current step deadline.
type TicketStepSLAFields struct {
	EnteredAtUnix int64
	DeadlineUnix  int64
	NotifyAtUnix  int64
	Calendar      string
}

func (r *Repository) ensureStepSLADynamicFields(ctx context.Context, userID int) (enteredID, deadlineID, notifyID, calID int, err error) {
	ctx, defaultUser, err := r.ensureReady(ctx)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	if userID <= 0 {
		userID = defaultUser
	}
	if enteredID, err = r.ensureInternalTicketField(ctx, FieldStepEnteredAt, "Process Step Entered At", userID); err != nil {
		return 0, 0, 0, 0, err
	}
	if deadlineID, err = r.ensureInternalTicketField(ctx, FieldStepDeadline, "Process Step Deadline", userID); err != nil {
		return 0, 0, 0, 0, err
	}
	if notifyID, err = r.ensureInternalTicketField(ctx, FieldStepNotifyAt, "Process Step Notify At", userID); err != nil {
		return 0, 0, 0, 0, err
	}
	if calID, err = r.ensureInternalTicketField(ctx, FieldStepCalendar, "Process Step Calendar", userID); err != nil {
		return 0, 0, 0, 0, err
	}
	return enteredID, deadlineID, notifyID, calID, nil
}

// SetTicketStepSLAFields stores or clears the internal dynamic fields backing process step SLAs.
func (r *Repository) SetTicketStepSLAFields(
	ctx context.Context,
	ticketID int,
	enteredAtUnix, deadlineUnix, notifyAtUnix int64,
	calendar string,
	userID int,
) error {
	enteredID, deadlineID, notifyID, calID, err := r.ensureStepSLADynamicFields(ctx, userID)
	if err != nil {
		return err
	}
	enteredVal := ""
	if enteredAtUnix > 0 {
		enteredVal = strconv.FormatInt(enteredAtUnix, 10)
	}
	deadlineVal := ""
	if deadlineUnix > 0 {
		deadlineVal = strconv.FormatInt(deadlineUnix, 10)
	}
	notifyVal := ""
	if notifyAtUnix > 0 {
		notifyVal = strconv.FormatInt(notifyAtUnix, 10)
	}

	if err := r.upsertDynamicFieldText(ctx, enteredID, ticketID, enteredVal); err != nil {
		return err
	}
	if err := r.upsertDynamicFieldText(ctx, deadlineID, ticketID, deadlineVal); err != nil {
		return err
	}
	if err := r.upsertDynamicFieldText(ctx, notifyID, ticketID, notifyVal); err != nil {
		return err
	}
	return r.upsertDynamicFieldText(ctx, calID, ticketID, strings.TrimSpace(calendar))
}

// GetTicketStepSLAFields reads the persisted step SLA dynamic fields for a ticket.
func (r *Repository) GetTicketStepSLAFields(ctx context.Context, ticketID int) (TicketStepSLAFields, error) {
	var out TicketStepSLAFields
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return out, err
	}
	rows, err := r.db.QueryContext(ctx, database.ConvertPlaceholders(`
		SELECT df.name, COALESCE(dfv.value_text, '')
		FROM dynamic_field_value dfv
		INNER JOIN dynamic_field df ON df.id = dfv.field_id
		WHERE dfv.object_id = ?
		  AND df.object_type = 'Ticket'
		  AND df.name IN (
			'ProcessManagementStepEnteredAt',
			'ProcessManagementStepDeadline',
			'ProcessManagementStepNotifyAt',
			'ProcessManagementStepCalendar'
		  )
	`), ticketID)
	if err != nil {
		return out, fmt.Errorf("query ticket step SLA dynamic fields: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var name, val string
		if err := rows.Scan(&name, &val); err != nil {
			return out, fmt.Errorf("scan ticket step SLA field: %w", err)
		}
		val = strings.TrimSpace(val)
		switch name {
		case FieldStepEnteredAt:
			if n, convErr := strconv.ParseInt(val, 10, 64); convErr == nil && n > 0 {
				out.EnteredAtUnix = n
			}
		case FieldStepDeadline:
			if n, convErr := strconv.ParseInt(val, 10, 64); convErr == nil && n > 0 {
				out.DeadlineUnix = n
			}
		case FieldStepNotifyAt:
			if n, convErr := strconv.ParseInt(val, 10, 64); convErr == nil && n > 0 {
				out.NotifyAtUnix = n
			}
		case FieldStepCalendar:
			out.Calendar = val
		}
	}
	return out, rows.Err()
}

// ListProcessTemplates lists process ticket templates with optional filters.
func (r *Repository) ListProcessTemplates(ctx context.Context, processEntityID string, validOnly bool) ([]ProcessTemplate, error) {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return nil, err
	}

	procFilter := strings.TrimSpace(processEntityID)
	var rows *sql.Rows
	switch {
	case procFilter != "" && validOnly:
		rows, err = r.db.QueryContext(ctx, database.ConvertPlaceholders(`
			SELECT pt.id, pt.entity_id, pt.process_entity_id, COALESCE(p.name, pt.process_entity_id),
			       pt.name, COALESCE(pt.description, ''), pt.config, pt.valid_id, pt.create_time, pt.change_time
			FROM pm_process_template pt
			LEFT JOIN pm_process p ON p.entity_id = pt.process_entity_id
			WHERE pt.process_entity_id = ? AND pt.valid_id = 1
			ORDER BY pt.name, pt.id
		`), procFilter)
	case procFilter != "":
		rows, err = r.db.QueryContext(ctx, database.ConvertPlaceholders(`
			SELECT pt.id, pt.entity_id, pt.process_entity_id, COALESCE(p.name, pt.process_entity_id),
			       pt.name, COALESCE(pt.description, ''), pt.config, pt.valid_id, pt.create_time, pt.change_time
			FROM pm_process_template pt
			LEFT JOIN pm_process p ON p.entity_id = pt.process_entity_id
			WHERE pt.process_entity_id = ?
			ORDER BY pt.name, pt.id
		`), procFilter)
	case validOnly:
		rows, err = r.db.QueryContext(ctx, database.ConvertPlaceholders(`
			SELECT pt.id, pt.entity_id, pt.process_entity_id, COALESCE(p.name, pt.process_entity_id),
			       pt.name, COALESCE(pt.description, ''), pt.config, pt.valid_id, pt.create_time, pt.change_time
			FROM pm_process_template pt
			LEFT JOIN pm_process p ON p.entity_id = pt.process_entity_id
			WHERE pt.valid_id = 1
			ORDER BY pt.name, pt.id
		`))
	default:
		rows, err = r.db.QueryContext(ctx, database.ConvertPlaceholders(`
			SELECT pt.id, pt.entity_id, pt.process_entity_id, COALESCE(p.name, pt.process_entity_id),
			       pt.name, COALESCE(pt.description, ''), pt.config, pt.valid_id, pt.create_time, pt.change_time
			FROM pm_process_template pt
			LEFT JOIN pm_process p ON p.entity_id = pt.process_entity_id
			ORDER BY pt.name, pt.id
		`))
	}
	if err != nil {
		return nil, fmt.Errorf("list process templates: %w", err)
	}
	defer rows.Close()

	var result []ProcessTemplate
	for rows.Next() {
		var (
			t      ProcessTemplate
			cfgRaw []byte
		)
		if scanErr := rows.Scan(
			&t.ID, &t.EntityID, &t.ProcessEntityID, &t.ProcessName,
			&t.Name, &t.Description, &cfgRaw, &t.ValidID, &t.CreateTime, &t.ChangeTime,
		); scanErr != nil {
			return nil, fmt.Errorf("scan process template: %w", scanErr)
		}
		if err := UnmarshalConfig(cfgRaw, &t.Config); err != nil {
			return nil, fmt.Errorf("decode process template %s config: %w", t.EntityID, err)
		}
		t.Placeholders = extractTemplatePlaceholders(t.Config)
		result = append(result, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate process templates: %w", err)
	}
	return result, nil
}

// GetProcessTemplate loads a single pm_process_template row by entity_id.
func (r *Repository) GetProcessTemplate(ctx context.Context, entityID string) (*ProcessTemplate, error) {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return nil, err
	}
	entityID = strings.TrimSpace(entityID)
	if entityID == "" {
		return nil, ErrTemplateNotFound
	}

	var (
		t      ProcessTemplate
		cfgRaw []byte
	)
	err = r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT pt.id, pt.entity_id, pt.process_entity_id, COALESCE(p.name, pt.process_entity_id),
		       pt.name, COALESCE(pt.description, ''), pt.config, pt.valid_id, pt.create_time, pt.change_time
		FROM pm_process_template pt
		LEFT JOIN pm_process p ON p.entity_id = pt.process_entity_id
		WHERE pt.entity_id = ?
	`), entityID).Scan(
		&t.ID, &t.EntityID, &t.ProcessEntityID, &t.ProcessName,
		&t.Name, &t.Description, &cfgRaw, &t.ValidID, &t.CreateTime, &t.ChangeTime,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTemplateNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load process template %s: %w", entityID, err)
	}
	if err := UnmarshalConfig(cfgRaw, &t.Config); err != nil {
		return nil, fmt.Errorf("decode process template %s config: %w", entityID, err)
	}
	t.Placeholders = extractTemplatePlaceholders(t.Config)
	return &t, nil
}

// SaveProcessTemplate inserts or updates a pm_process_template row with canonical YAML config.
func (r *Repository) SaveProcessTemplate(ctx context.Context, t *ProcessTemplate, userID int) error {
	ctx, defaultUser, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	if userID <= 0 {
		userID = defaultUser
	}

	cfgYAML, err := MarshalConfigYAML(t.Config)
	if err != nil {
		return err
	}
	now := time.Now().UTC()

	var existingID int
	err = r.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id FROM pm_process_template WHERE entity_id = ?
	`), t.EntityID).Scan(&existingID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	if existingID > 0 {
		_, err = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE pm_process_template
			SET process_entity_id = ?, name = ?, description = ?, config = ?, valid_id = ?, change_time = ?, change_by = ?
			WHERE id = ?
		`), t.ProcessEntityID, t.Name, t.Description, cfgYAML, t.ValidID, now, userID, existingID)
		t.ID = existingID
		return err
	}

	_, err = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO pm_process_template (
			entity_id, process_entity_id, name, description, config, valid_id,
			create_time, create_by, change_time, change_by
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`), t.EntityID, t.ProcessEntityID, t.Name, t.Description, cfgYAML, t.ValidID, now, userID, now, userID)
	return err
}

// DeleteProcessTemplate removes a process template by entity_id.
func (r *Repository) DeleteProcessTemplate(ctx context.Context, entityID string) error {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	entityID = strings.TrimSpace(entityID)
	if entityID == "" {
		return ErrTemplateNotFound
	}
	_, _ = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM pm_entity_sync WHERE entity_type = ? AND entity_id = ?
	`), EntityTypeProcessTemplate, entityID)

	res, err := r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM pm_process_template WHERE entity_id = ?
	`), entityID)
	if err != nil {
		return fmt.Errorf("delete process template %s: %w", entityID, err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrTemplateNotFound
	}
	return nil
}

// DeleteProcessTemplatesByProcess removes all templates attached to a process.
func (r *Repository) DeleteProcessTemplatesByProcess(ctx context.Context, processEntityID string) error {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM pm_process_template WHERE process_entity_id = ?
	`), strings.TrimSpace(processEntityID))
	if err != nil {
		return fmt.Errorf("delete templates for process %s: %w", processEntityID, err)
	}
	return nil
}
