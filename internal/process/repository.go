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

// processQuerier is satisfied by both *sql.DB and *sql.Tx, letting repository
// writes participate in a caller's transaction.
type processQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func isSQLiteDB(db *sql.DB) bool {
	if db == nil {
		return false
	}
	return strings.Contains(strings.ToLower(fmt.Sprintf("%T", db.Driver())), "sqlite")
}

// updateExistingOrInsert handles the insert-conflict fallback shared by the
// Upsert* methods: run insert, and if it fails because a concurrent writer
// created the row first, fall back to updating the now-existing row.
func updateExistingOrInsert(insert func() error, lookup func() (int, bool, error), update func(id int) error) error {
	if err := insert(); err == nil {
		return nil
	} else {
		id, found, lookupErr := lookup()
		if lookupErr != nil || !found {
			return err
		}
		return update(id)
	}
}

// upsertEntity inserts or updates a row keyed by entity_id. Queries are
// written by callers with literal table names; insertArgs/updateArgs must
// match their placeholders. On a duplicate-key insert failure it retries as
// an update of the now-existing row instead of surfacing a raw conflict.
func (r *Repository) upsertEntity(ctx context.Context, selectQuery, insertQuery, updateQuery string, entityID string, insertArgs []any, updateArgs func(id int) []any, setID func(int)) error {
	return r.upsertEntityWith(ctx, r.db, selectQuery, insertQuery, updateQuery, entityID, insertArgs, updateArgs, setID)
}

func (r *Repository) upsertEntityWith(ctx context.Context, q processQuerier, selectQuery, insertQuery, updateQuery string, entityID string, insertArgs []any, updateArgs func(id int) []any, setID func(int)) error {
	if q == nil {
		q = r.db
	}
	// Callers pass ?-placeholder queries; convert exactly once here.
	lookup := func() (int, bool, error) {
		var id int
		err := q.QueryRowContext(ctx, database.ConvertPlaceholders(selectQuery), entityID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, err
		}
		return id, true, nil
	}
	doUpdate := func(id int) error {
		if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(updateQuery), updateArgs(id)...); err != nil {
			return err
		}
		setID(id)
		return nil
	}
	existingID, found, err := lookup()
	if err != nil {
		return err
	}
	if found {
		return doUpdate(existingID)
	}
	insert := func() error {
		if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(insertQuery), insertArgs...); err != nil {
			return err
		}
		id, found, err := lookup()
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("inserted entity %s has no id", entityID)
		}
		setID(id)
		return nil
	}
	return updateExistingOrInsert(insert, lookup, doUpdate)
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
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := setProcessPreferenceWith(ctx, tx, processEntityID, key, value); err != nil {
		return err
	}
	return tx.Commit()
}

func setProcessPreferenceWith(ctx context.Context, q processQuerier, processEntityID, key, value string) error {
	if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM pm_process_preferences
		WHERE process_entity_id = ? AND preferences_key = ?
	`), processEntityID, key); err != nil {
		return fmt.Errorf("clear process preference %s.%s: %w", processEntityID, key, err)
	}
	if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO pm_process_preferences (process_entity_id, preferences_key, preferences_value)
		VALUES (?, ?, ?)
	`), processEntityID, key, value); err != nil {
		return fmt.Errorf("save process preference %s.%s: %w", processEntityID, key, err)
	}
	return nil
}

// UpsertProcess inserts or updates a pm_process row using canonical YAML for layout and config.
func (r *Repository) UpsertProcess(ctx context.Context, p *Process, userID int) error {
	return r.UpsertProcessWith(ctx, r.db, p, userID)
}

func (r *Repository) UpsertProcessWith(ctx context.Context, q processQuerier, p *Process, userID int) error {
	ctx, defaultUser, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	if q == nil {
		q = r.db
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

	lookup := func() (int, bool, error) {
		var id int
		err := q.QueryRowContext(ctx, database.ConvertPlaceholders(`
			SELECT id FROM pm_process WHERE entity_id = ?
		`), p.EntityID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, err
		}
		return id, true, nil
	}
	doUpdate := func(id int) error {
		_, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE pm_process
			SET name = ?, state_entity_id = ?, layout = ?, config = ?, change_time = ?, change_by = ?
			WHERE id = ?
		`), p.Name, p.StateEntityID, layoutYAML, configYAML, now, userID, id)
		if err == nil {
			p.ID = id
		}
		return err
	}
	existingID, found, err := lookup()
	if err != nil {
		return err
	}
	if found {
		return doUpdate(existingID)
	}
	insert := func() error {
		if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
			INSERT INTO pm_process (entity_id, name, state_entity_id, layout, config, create_time, create_by, change_time, change_by)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`), p.EntityID, p.Name, p.StateEntityID, layoutYAML, configYAML, now, userID, now, userID); err != nil {
			return err
		}
		id, found, err := lookup()
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("inserted process %s has no id", p.EntityID)
		}
		p.ID = id
		return nil
	}
	return updateExistingOrInsert(insert, lookup, doUpdate)
}

// UpsertActivity inserts or updates a pm_activity row with canonical YAML config.
func (r *Repository) UpsertActivity(ctx context.Context, a *Activity, userID int) error {
	return r.UpsertActivityWith(ctx, r.db, a, userID)
}

func (r *Repository) UpsertActivityWith(ctx context.Context, q processQuerier, a *Activity, userID int) error {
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

	return r.upsertEntityWith(ctx, q,
		`SELECT id FROM pm_activity WHERE entity_id = ?`,
		`INSERT INTO pm_activity (entity_id, name, config, create_time, create_by, change_time, change_by) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		`UPDATE pm_activity SET name = ?, config = ?, change_time = ?, change_by = ? WHERE id = ?`,
		a.EntityID,
		[]any{a.EntityID, a.Name, cfgYAML, now, userID, now, userID},
		func(id int) []any { return []any{a.Name, cfgYAML, now, userID, id} },
		func(id int) { a.ID = id })
}

// UpsertActivityDialog inserts or updates a pm_activity_dialog row with canonical YAML config.
func (r *Repository) UpsertActivityDialog(ctx context.Context, d *ActivityDialog, userID int) error {
	return r.UpsertActivityDialogWith(ctx, r.db, d, userID)
}

func (r *Repository) UpsertActivityDialogWith(ctx context.Context, q processQuerier, d *ActivityDialog, userID int) error {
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

	return r.upsertEntityWith(ctx, q,
		`SELECT id FROM pm_activity_dialog WHERE entity_id = ?`,
		`INSERT INTO pm_activity_dialog (entity_id, name, config, create_time, create_by, change_time, change_by) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		`UPDATE pm_activity_dialog SET name = ?, config = ?, change_time = ?, change_by = ? WHERE id = ?`,
		d.EntityID,
		[]any{d.EntityID, d.Name, cfgYAML, now, userID, now, userID},
		func(id int) []any { return []any{d.Name, cfgYAML, now, userID, id} },
		func(id int) { d.ID = id })
}

// UpsertTransition inserts or updates a pm_transition row with canonical YAML config.
func (r *Repository) UpsertTransition(ctx context.Context, tr *Transition, userID int) error {
	return r.UpsertTransitionWith(ctx, r.db, tr, userID)
}

func (r *Repository) UpsertTransitionWith(ctx context.Context, q processQuerier, tr *Transition, userID int) error {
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

	return r.upsertEntityWith(ctx, q,
		`SELECT id FROM pm_transition WHERE entity_id = ?`,
		`INSERT INTO pm_transition (entity_id, name, config, create_time, create_by, change_time, change_by) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		`UPDATE pm_transition SET name = ?, config = ?, change_time = ?, change_by = ? WHERE id = ?`,
		tr.EntityID,
		[]any{tr.EntityID, tr.Name, cfgYAML, now, userID, now, userID},
		func(id int) []any { return []any{tr.Name, cfgYAML, now, userID, id} },
		func(id int) { tr.ID = id })
}

// UpsertTransitionAction inserts or updates a pm_transition_action row with canonical YAML config.
func (r *Repository) UpsertTransitionAction(ctx context.Context, ta *TransitionAction, userID int) error {
	return r.UpsertTransitionActionWith(ctx, r.db, ta, userID)
}

func (r *Repository) UpsertTransitionActionWith(ctx context.Context, q processQuerier, ta *TransitionAction, userID int) error {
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

	return r.upsertEntityWith(ctx, q,
		`SELECT id FROM pm_transition_action WHERE entity_id = ?`,
		`INSERT INTO pm_transition_action (entity_id, name, config, create_time, create_by, change_time, change_by) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		`UPDATE pm_transition_action SET name = ?, config = ?, change_time = ?, change_by = ? WHERE id = ?`,
		ta.EntityID,
		[]any{ta.EntityID, ta.Name, cfgYAML, now, userID, now, userID},
		func(id int) []any { return []any{ta.Name, cfgYAML, now, userID, id} },
		func(id int) { ta.ID = id })
}

// SetEntitySync records sync state in pm_entity_sync.
func (r *Repository) SetEntitySync(ctx context.Context, entityType, entityID, syncState string) error {
	return r.SetEntitySyncWith(ctx, r.db, entityType, entityID, syncState)
}

func (r *Repository) SetEntitySyncWith(ctx context.Context, q processQuerier, entityType, entityID, syncState string) error {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	if q == nil {
		q = r.db
	}
	now := time.Now().UTC()

	doUpdate := func() error {
		_, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE pm_entity_sync SET sync_state = ?, change_time = ?
			WHERE entity_type = ? AND entity_id = ?
		`), syncState, now, entityType, entityID)
		if err != nil {
			return fmt.Errorf("update pm_entity_sync: %w", err)
		}
		return nil
	}
	var count int
	if err := q.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT COUNT(*) FROM pm_entity_sync WHERE entity_type = ? AND entity_id = ?
	`), entityType, entityID).Scan(&count); err != nil {
		return fmt.Errorf("check pm_entity_sync: %w", err)
	}
	if count > 0 {
		return doUpdate()
	}
	insert := func() error {
		if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
			INSERT INTO pm_entity_sync (entity_type, entity_id, sync_state, create_time, change_time)
			VALUES (?, ?, ?, ?, ?)
		`), entityType, entityID, syncState, now, now); err != nil {
			return fmt.Errorf("insert pm_entity_sync: %w", err)
		}
		return nil
	}
	lookup := func() (int, bool, error) {
		var n int
		if err := q.QueryRowContext(ctx, database.ConvertPlaceholders(`
			SELECT COUNT(*) FROM pm_entity_sync WHERE entity_type = ? AND entity_id = ?
		`), entityType, entityID).Scan(&n); err != nil {
			return 0, false, err
		}
		return n, n > 0, nil
	}
	return updateExistingOrInsert(insert, lookup, func(int) error { return doUpdate() })
}

// DeleteProcess removes a process row along with its preferences and pm_entity_sync
// record, and clears every ProcessManagement* dynamic-field value on tickets
// enrolled in the process so no phantom escalations or stale enrolments remain.
func (r *Repository) DeleteProcess(ctx context.Context, entityID string) error {
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	entityID = strings.TrimSpace(entityID)
	if entityID == "" {
		return ErrProcessNotFound
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := clearEnrolledTicketProcessFields(ctx, tx, entityID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM pm_process_preferences WHERE process_entity_id = ?
	`), entityID); err != nil {
		return fmt.Errorf("delete process preferences: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM pm_process_template WHERE process_entity_id = ?
	`), entityID); err != nil {
		return fmt.Errorf("delete templates for process %s: %w", entityID, err)
	}
	if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM pm_entity_sync WHERE entity_type = ? AND entity_id = ?
	`), EntityTypeProcess, entityID); err != nil {
		return fmt.Errorf("delete process entity sync: %w", err)
	}
	if err := deleteProcessReferencedEntities(ctx, tx, entityID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM pm_process WHERE entity_id = ?
	`), entityID)
	if err != nil {
		return fmt.Errorf("delete process %s: %w", entityID, err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrProcessNotFound
	}
	return tx.Commit()
}

// deleteProcessReferencedEntities removes the pm_activity, pm_transition,
// pm_transition_action and pm_activity_dialog rows referenced by the
// process's config (Path / StartActivity / activity dialog lists) in the
// same transaction, along with their pm_entity_sync rows. It returns
// ErrProcessNotFound when the process row does not exist, so a stray
// entity is never deleted for a non-existent process.
func deleteProcessReferencedEntities(ctx context.Context, q processQuerier, entityID string) error {
	var cfgRaw []byte
	err := q.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT config FROM pm_process WHERE entity_id = ?
	`), entityID).Scan(&cfgRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrProcessNotFound
	}
	if err != nil {
		return fmt.Errorf("load process %s for delete: %w", entityID, err)
	}
	var cfg ProcessConfig
	if err := UnmarshalConfig(cfgRaw, &cfg); err != nil {
		return fmt.Errorf("decode process %s config for delete: %w", entityID, err)
	}
	actIDs := make(map[string]struct{})
	if cfg.StartActivity != "" {
		actIDs[cfg.StartActivity] = struct{}{}
	}
	dialogIDs := make(map[string]struct{})
	if cfg.StartActivityDialog != "" {
		dialogIDs[cfg.StartActivityDialog] = struct{}{}
	}
	transIDs := make(map[string]struct{})
	actionIDs := make(map[string]struct{})
	for srcAct, stepMap := range cfg.Path {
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
			for _, aid := range step.TransitionAction {
				if aid != "" {
					actionIDs[aid] = struct{}{}
				}
			}
		}
	}
	// Dialogs hang off activity configs, not the process config.
	for _, aid := range sortedKeys(actIDs) {
		var actCfgRaw []byte
		if err := q.QueryRowContext(ctx, database.ConvertPlaceholders(`
			SELECT config FROM pm_activity WHERE entity_id = ?
		`), aid).Scan(&actCfgRaw); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return fmt.Errorf("load activity %s for delete: %w", aid, err)
		}
		var actCfg ActivityConfig
		if err := UnmarshalConfig(actCfgRaw, &actCfg); err != nil {
			return fmt.Errorf("decode activity %s config for delete: %w", aid, err)
		}
		for _, did := range actCfg.ActivityDialog {
			if did != "" {
				dialogIDs[did] = struct{}{}
			}
		}
	}
	deleteByIDs := func(table, entityType string, ids map[string]struct{}) error {
		for _, id := range sortedKeys(ids) {
			if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(
				"DELETE FROM "+table+" WHERE entity_id = ?"), id); err != nil {
				return fmt.Errorf("delete %s %s: %w", table, id, err)
			}
			if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
				DELETE FROM pm_entity_sync WHERE entity_type = ? AND entity_id = ?
			`), entityType, id); err != nil {
				return fmt.Errorf("delete %s entity sync %s: %w", entityType, id, err)
			}
		}
		return nil
	}
	if err := deleteByIDs("pm_transition_action", EntityTypeTransitionAction, actionIDs); err != nil {
		return err
	}
	if err := deleteByIDs("pm_transition", EntityTypeTransition, transIDs); err != nil {
		return err
	}
	if err := deleteByIDs("pm_activity_dialog", EntityTypeActivityDialog, dialogIDs); err != nil {
		return err
	}
	if err := deleteByIDs("pm_activity", EntityTypeActivity, actIDs); err != nil {
		return err
	}
	return nil
}

// clearEnrolledTicketProcessFields deletes all ProcessManagement* dynamic
// field values belonging to tickets whose ProcessManagementProcessID is
// entityID, using querier q (a transaction in DeleteProcess).
func clearEnrolledTicketProcessFields(ctx context.Context, q processQuerier, entityID string) error {
	var fieldIDs []int
	rows, err := q.QueryContext(ctx, database.ConvertPlaceholders(`
		SELECT id FROM dynamic_field WHERE name LIKE 'ProcessManagement%'
	`))
	if err != nil {
		return fmt.Errorf("list process dynamic fields: %w", err)
	}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan process dynamic field: %w", err)
		}
		fieldIDs = append(fieldIDs, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if len(fieldIDs) == 0 {
		return nil
	}
	var objectIDs []int
	rows, err = q.QueryContext(ctx, database.ConvertPlaceholders(`
		SELECT DISTINCT pv.object_id
		FROM dynamic_field_value pv
		INNER JOIN dynamic_field pf ON pf.id = pv.field_id AND pf.name = ?
		WHERE pv.value_text = ?
	`), FieldProcessID, entityID)
	if err != nil {
		return fmt.Errorf("list enrolled tickets for process %s: %w", entityID, err)
	}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan enrolled ticket: %w", err)
		}
		objectIDs = append(objectIDs, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if len(objectIDs) == 0 {
		return nil
	}
	objPlaceholders := make([]string, len(objectIDs))
	objArgs := make([]any, len(objectIDs))
	for i, id := range objectIDs {
		objPlaceholders[i] = "?"
		objArgs[i] = id
	}
	fieldPlaceholders := make([]string, len(fieldIDs))
	for i := range fieldIDs {
		fieldPlaceholders[i] = "?"
	}
	args := append(append([]any{}, objArgs...), fieldIDsAsAny(fieldIDs)...)
	query := fmt.Sprintf("DELETE FROM dynamic_field_value WHERE object_id IN (%s) AND field_id IN (%s)", //nolint:gk-sql-sprintf // placeholder list only; ids bound via args
		strings.Join(objPlaceholders, ", "), strings.Join(fieldPlaceholders, ", "))
	if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(query), args...); err != nil {
		return fmt.Errorf("clear enrolled ticket process fields for %s: %w", entityID, err)
	}
	return nil
}

func fieldIDsAsAny(ids []int) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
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

func (r *Repository) ensureProcessDynamicFieldsWith(ctx context.Context, q processQuerier, userID int) (int, int, error) {
	procFieldID, err := r.ensureInternalTicketFieldWith(ctx, q, FieldProcessID, "Process", userID)
	if err != nil {
		return 0, 0, err
	}
	actFieldID, err := r.ensureInternalTicketFieldWith(ctx, q, FieldActivityID, "Activity", userID)
	if err != nil {
		return 0, 0, err
	}
	return procFieldID, actFieldID, nil
}

func (r *Repository) ensureInternalTicketField(ctx context.Context, name, label string, userID int) (int, error) {
	return r.ensureInternalTicketFieldWith(ctx, r.db, name, label, userID)
}

func (r *Repository) ensureInternalTicketFieldWith(ctx context.Context, q processQuerier, name, label string, userID int) (int, error) {
	var id int
	err := q.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id FROM dynamic_field WHERE name = ?
	`), name).Scan(&id)
	if err == nil && id > 0 {
		return id, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("lookup dynamic field %s: %w", name, err)
	}

	var nextOrder int
	if err := q.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT COALESCE(MAX(field_order), 0) + 1 FROM dynamic_field
	`)).Scan(&nextOrder); err != nil {
		nextOrder = 1
	}

	now := time.Now().UTC()
	cfg := []byte("{}\n")
	_, insertErr := q.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO dynamic_field (
			internal_field, name, label, field_order,
			field_type, object_type, config, valid_id,
			create_time, create_by, change_time, change_by
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`), 1, name, label, nextOrder, "Text", "Ticket", cfg, 1, now, userID, now, userID)

	if err := q.QueryRowContext(ctx, database.ConvertPlaceholders(`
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
	return r.getTicketProcessFieldsWith(ctx, r.db, ticketID)
}

func (r *Repository) getTicketProcessFieldsWith(ctx context.Context, q processQuerier, ticketID int) (string, string, error) {
	rows, err := q.QueryContext(ctx, database.ConvertPlaceholders(`
		SELECT df.name, COALESCE(dfv.value_text, '')
		FROM dynamic_field_value dfv
		INNER JOIN dynamic_field df ON df.id = dfv.field_id
		WHERE dfv.object_id = ?
		  AND df.object_type = 'Ticket'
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
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := r.setTicketProcessFieldsWith(ctx, tx, ticketID, processEntityID, activityEntityID, userID); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Repository) setTicketProcessFieldsWith(ctx context.Context, q processQuerier, ticketID int, processEntityID, activityEntityID string, userID int) error {
	procFieldID, actFieldID, err := r.ensureProcessDynamicFieldsWith(ctx, q, userID)
	if err != nil {
		return err
	}
	if err := r.upsertDynamicFieldTextWith(ctx, q, procFieldID, ticketID, processEntityID); err != nil {
		return err
	}
	return r.upsertDynamicFieldTextWith(ctx, q, actFieldID, ticketID, activityEntityID)
}

func (r *Repository) upsertDynamicFieldText(ctx context.Context, fieldID, objectID int, value string) error {
	return r.upsertDynamicFieldTextWith(ctx, r.db, fieldID, objectID, value)
}

func (r *Repository) upsertDynamicFieldTextWith(ctx context.Context, q processQuerier, fieldID, objectID int, value string) error {
	if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM dynamic_field_value WHERE field_id = ? AND object_id = ?
	`), fieldID, objectID); err != nil {
		return fmt.Errorf("delete dynamic_field_value (%d, %d): %w", fieldID, objectID, err)
	}
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil
	}
	if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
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
	return deleteProcessPreferenceWith(ctx, r.db, processEntityID, key)
}

func deleteProcessPreferenceWith(ctx context.Context, q processQuerier, processEntityID, key string) error {
	if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM pm_process_preferences WHERE process_entity_id = ? AND preferences_key = ?
	`), strings.TrimSpace(processEntityID), strings.TrimSpace(key)); err != nil {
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
	return r.ensureStepSLADynamicFieldsWith(ctx, r.db, userID)
}

func (r *Repository) ensureStepSLADynamicFieldsWith(ctx context.Context, q processQuerier, userID int) (enteredID, deadlineID, notifyID, calID int, err error) {
	if enteredID, err = r.ensureInternalTicketFieldWith(ctx, q, FieldStepEnteredAt, "Process Step Entered At", userID); err != nil {
		return 0, 0, 0, 0, err
	}
	if deadlineID, err = r.ensureInternalTicketFieldWith(ctx, q, FieldStepDeadline, "Process Step Deadline", userID); err != nil {
		return 0, 0, 0, 0, err
	}
	if notifyID, err = r.ensureInternalTicketFieldWith(ctx, q, FieldStepNotifyAt, "Process Step Notify At", userID); err != nil {
		return 0, 0, 0, 0, err
	}
	if calID, err = r.ensureInternalTicketFieldWith(ctx, q, FieldStepCalendar, "Process Step Calendar", userID); err != nil {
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
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := r.setTicketStepSLAFieldsWith(ctx, tx, ticketID, enteredAtUnix, deadlineUnix, notifyAtUnix, calendar, userID); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Repository) setTicketStepSLAFieldsWith(ctx context.Context, q processQuerier, ticketID int, enteredAtUnix, deadlineUnix, notifyAtUnix int64, calendar string, userID int) error {
	enteredID, deadlineID, notifyID, calID, err := r.ensureStepSLADynamicFieldsWith(ctx, q, userID)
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
	if err := r.upsertDynamicFieldTextWith(ctx, q, enteredID, ticketID, enteredVal); err != nil {
		return err
	}
	if err := r.upsertDynamicFieldTextWith(ctx, q, deadlineID, ticketID, deadlineVal); err != nil {
		return err
	}
	if err := r.upsertDynamicFieldTextWith(ctx, q, notifyID, ticketID, notifyVal); err != nil {
		return err
	}
	return r.upsertDynamicFieldTextWith(ctx, q, calID, ticketID, strings.TrimSpace(calendar))
}

// GetTicketStepSLAFields reads the persisted step SLA dynamic fields for a ticket.
func (r *Repository) GetTicketStepSLAFields(ctx context.Context, ticketID int) (TicketStepSLAFields, error) {
	var out TicketStepSLAFields
	ctx, _, err := r.ensureReady(ctx)
	if err != nil {
		return out, err
	}
	return r.getTicketStepSLAFieldsWith(ctx, r.db, ticketID)
}

func (r *Repository) getTicketStepSLAFieldsWith(ctx context.Context, q processQuerier, ticketID int) (TicketStepSLAFields, error) {
	var out TicketStepSLAFields
	rows, err := q.QueryContext(ctx, database.ConvertPlaceholders(`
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

	return r.upsertEntity(ctx,
		`SELECT id FROM pm_process_template WHERE entity_id = ?`,
		`INSERT INTO pm_process_template (entity_id, process_entity_id, name, description, config, valid_id, create_time, create_by, change_time, change_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		`UPDATE pm_process_template SET process_entity_id = ?, name = ?, description = ?, config = ?, valid_id = ?, change_time = ?, change_by = ? WHERE id = ?`,
		t.EntityID,
		[]any{t.EntityID, t.ProcessEntityID, t.Name, t.Description, cfgYAML, t.ValidID, now, userID, now, userID},
		func(id int) []any {
			return []any{t.ProcessEntityID, t.Name, t.Description, cfgYAML, t.ValidID, now, userID, id}
		},
		func(id int) { t.ID = id })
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
