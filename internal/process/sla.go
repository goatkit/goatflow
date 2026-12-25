package process

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/services/escalation"
)

func resolveStepSLAConfig(def *ProcessDefinition, activityID string) *StepSLAConfig {
	if def == nil || strings.TrimSpace(activityID) == "" {
		return nil
	}
	if raw := strings.TrimSpace(def.Preferences[PrefStepSLAPrefix+activityID]); raw != "" {
		var prefCfg StepSLAConfig
		if err := UnmarshalConfig([]byte(raw), &prefCfg); err == nil {
			if prefCfg.DeadlineMinutes > 0 || prefCfg.SLAID > 0 || strings.TrimSpace(prefCfg.Calendar) != "" || prefCfg.NotifyPercent > 0 {
				return &prefCfg
			}
		}
	}
	if act, ok := def.Activities[activityID]; ok && act != nil && act.Config.SLA != nil {
		cp := *act.Config.SLA
		if cp.DeadlineMinutes > 0 || cp.SLAID > 0 || strings.TrimSpace(cp.Calendar) != "" || cp.NotifyPercent > 0 {
			return &cp
		}
	}
	return nil
}

func (s *Service) resolveTicketCalendar(ctx context.Context, ticket *models.Ticket, override string) string {
	if s == nil || s.repo == nil {
		return strings.TrimSpace(override)
	}
	return s.resolveTicketCalendarWith(ctx, s.repo.db, ticket, override)
}

func (s *Service) resolveTicketCalendarWith(ctx context.Context, q processQuerier, ticket *models.Ticket, override string) string {
	if trimmed := strings.TrimSpace(override); trimmed != "" {
		return trimmed
	}
	if s == nil || s.repo == nil || q == nil || ticket == nil {
		return ""
	}
	var calName string
	if ticket.SLAID != nil && *ticket.SLAID > 0 {
		err := q.QueryRowContext(ctx, database.ConvertPlaceholders(`
			SELECT COALESCE(calendar_name, '') FROM sla WHERE id = ?
		`), *ticket.SLAID).Scan(&calName)
		if err == nil && strings.TrimSpace(calName) != "" {
			return strings.TrimSpace(calName)
		}
	}
	if ticket.QueueID > 0 {
		err := q.QueryRowContext(ctx, database.ConvertPlaceholders(`
			SELECT COALESCE(calendar_name, '') FROM queue WHERE id = ?
		`), ticket.QueueID).Scan(&calName)
		if err == nil && strings.TrimSpace(calName) != "" {
			return strings.TrimSpace(calName)
		}
	}
	return ""
}

func (s *Service) applyStepSLA(
	ctx context.Context,
	ticket *models.Ticket,
	def *ProcessDefinition,
	activityID string,
	isTerminal bool,
	enteredAt time.Time,
	userID int,
) error {
	if s == nil || s.repo == nil || s.repo.db == nil || ticket == nil {
		return nil
	}
	if err := s.applyStepSLAFields(ctx, s.repo.db, ticket, def, activityID, isTerminal, enteredAt, userID); err != nil {
		return err
	}
	return s.rebuildStepEscalationIndex(ctx, ticket, userID)
}

func (s *Service) rebuildStepEscalationIndex(ctx context.Context, ticket *models.Ticket, userID int) error {
	if s == nil || s.repo == nil || s.repo.db == nil || ticket == nil {
		return nil
	}
	if err := escalation.NewService(s.repo.db).TicketEscalationIndexBuild(ctx, ticket.ID, userID); err != nil {
		return fmt.Errorf("rebuild ticket escalation index: %w", err)
	}
	return nil
}

// applyStepSLAFields writes the step-SLA dynamic fields and history through
// querier q (a *sql.Tx when called from StartProcess/StepProcess) without
// rebuilding the escalation index; callers commit first, then rebuild.
func (s *Service) applyStepSLAFields(
	ctx context.Context,
	q processQuerier,
	ticket *models.Ticket,
	def *ProcessDefinition,
	activityID string,
	isTerminal bool,
	enteredAt time.Time,
	userID int,
) error {
	if s == nil || s.repo == nil || q == nil || ticket == nil {
		return nil
	}
	if enteredAt.IsZero() {
		enteredAt = time.Now().UTC()
	}
	// History writes go through the transaction when q is a *sql.Tx.
	var exec any
	if tx, ok := q.(*sql.Tx); ok {
		exec = tx
	}
	prev, err := s.repo.getTicketStepSLAFieldsWith(ctx, q, ticket.ID)
	if err != nil {
		return err
	}
	if prev.DeadlineUnix > 0 && prev.DeadlineUnix <= enteredAt.Unix() {
		stopMsg := fmt.Sprintf("Process %q: step deadline stopped for ticket #%s", def.Process.Name, ticket.TicketNumber)
		if histErr := s.recordHistoryWith(ctx, exec, ticket, userID, enteredAt, HistoryTypeStepSLAStop, stopMsg); histErr != nil {
			return fmt.Errorf("record step sla stop history: %w", histErr)
		}
	}

	cfg := resolveStepSLAConfig(def, activityID)
	if cfg != nil && cfg.SLAID > 0 {
		prevSLA := 0
		if ticket.SLAID != nil {
			prevSLA = *ticket.SLAID
		}
		if prevSLA != cfg.SLAID {
			if _, updErr := q.ExecContext(ctx, database.ConvertPlaceholders(`
				UPDATE ticket SET sla_id = ?, change_time = ?, change_by = ? WHERE id = ?
			`), cfg.SLAID, enteredAt, userID, ticket.ID); updErr != nil {
				return fmt.Errorf("update ticket sla for step %s: %w", activityID, updErr)
			}
			slaVal := cfg.SLAID
			ticket.SLAID = &slaVal
			if histErr := s.recordHistoryWith(ctx, exec, ticket, userID, enteredAt, "SLAUpdate",
				fmt.Sprintf("%%%%%d%%%%%d", cfg.SLAID, prevSLA)); histErr != nil {
				return fmt.Errorf("record step sla ticket sla history: %w", histErr)
			}
		}
	}

	escSvc := escalation.NewService(s.repo.db)
	if !isTerminal && cfg != nil && cfg.DeadlineMinutes > 0 {
		calName := s.resolveTicketCalendarWith(ctx, q, ticket, cfg.Calendar)
		deadlineAt, dErr := escSvc.AddWorkingMinutes(ctx, calName, enteredAt, cfg.DeadlineMinutes)
		if dErr != nil {
			return fmt.Errorf("compute step deadline for %s: %w", activityID, dErr)
		}
		var notifyUnix int64
		if cfg.NotifyPercent > 0 && cfg.NotifyPercent < 100 {
			notifyMins := (cfg.DeadlineMinutes * cfg.NotifyPercent) / 100
			if notifyMins < 1 {
				notifyMins = 1
			}
			notifyAt, nErr := escSvc.AddWorkingMinutes(ctx, calName, enteredAt, notifyMins)
			if nErr != nil {
				return fmt.Errorf("compute step notify time for %s: %w", activityID, nErr)
			}
			notifyUnix = notifyAt.Unix()
		}
		if err := s.repo.setTicketStepSLAFieldsWith(ctx, q, ticket.ID, enteredAt.Unix(), deadlineAt.Unix(), notifyUnix, calName, userID); err != nil {
			return err
		}
	} else {
		if err := s.repo.setTicketStepSLAFieldsWith(ctx, q, ticket.ID, enteredAt.Unix(), 0, 0, "", userID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) buildStepSLAStatus(
	ctx context.Context,
	def *ProcessDefinition,
	ticketID int,
	activityID string,
	isComplete bool,
) (*StepSLAStatus, error) {
	if s == nil || s.repo == nil || def == nil || ticketID <= 0 {
		return nil, nil
	}
	cfg := resolveStepSLAConfig(def, activityID)
	fields, err := s.repo.GetTicketStepSLAFields(ctx, ticketID)
	if err != nil {
		return nil, fmt.Errorf("load step SLA fields for ticket %d: %w", ticketID, err)
	}
	if cfg == nil && fields.DeadlineUnix <= 0 {
		return nil, nil
	}

	st := &StepSLAStatus{
		ActivityEntityID: activityID,
		ActivityName:     activityDisplayName(def, activityID),
	}
	if cfg != nil {
		st.DeadlineMinutes = cfg.DeadlineMinutes
		st.NotifyPercent = cfg.NotifyPercent
		st.Calendar = cfg.Calendar
		st.SLAID = cfg.SLAID
	}
	if fields.Calendar != "" {
		st.Calendar = fields.Calendar
	}
	if fields.EnteredAtUnix > 0 {
		t := time.Unix(fields.EnteredAtUnix, 0).UTC()
		st.EnteredAt = &t
	}
	if !isComplete && fields.DeadlineUnix > 0 {
		dt := time.Unix(fields.DeadlineUnix, 0).UTC()
		st.DeadlineAt = &dt
		st.DeadlineText = dt.Format("2006-01-02 15:04 UTC")
		nowUnix := time.Now().UTC().Unix()
		st.RemainingSeconds = fields.DeadlineUnix - nowUnix
		st.Breached = nowUnix >= fields.DeadlineUnix
		if fields.NotifyAtUnix > 0 {
			nt := time.Unix(fields.NotifyAtUnix, 0).UTC()
			st.NotifyAt = &nt
			if !st.Breached && nowUnix >= fields.NotifyAtUnix {
				st.Warning = true
			}
		}
	}
	return st, nil
}

// GetProcessStepSLAs returns ordered activity step SLA configurations for a process.
func (s *Service) GetProcessStepSLAs(ctx context.Context, processEntityID string) ([]ProcessStepSLAEntry, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("process service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	def, err := s.repo.LoadProcess(ctx, processEntityID)
	if err != nil {
		return nil, err
	}
	stageIDs := resolvePipelineStageOrder(def)
	entries := make([]ProcessStepSLAEntry, 0, len(stageIDs))
	for i, aid := range stageIDs {
		entry := ProcessStepSLAEntry{
			ActivityEntityID: aid,
			ActivityName:     activityDisplayName(def, aid),
			Order:            i + 1,
			IsTerminal:       len(def.Process.Config.Path[aid]) == 0,
		}
		if cfg := resolveStepSLAConfig(def, aid); cfg != nil {
			entry.SLA = *cfg
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// SetProcessStepSLAs persists per-activity SLA overrides in pm_process_preferences
// and re-evaluates active step deadlines for tickets currently enrolled in the process.
func (s *Service) SetProcessStepSLAs(
	ctx context.Context,
	processEntityID string,
	steps map[string]StepSLAConfig,
	userID int,
) ([]ProcessStepSLAEntry, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("process service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if userID <= 0 {
		userID = 1
	}

	def, err := s.repo.LoadProcess(ctx, processEntityID)
	if err != nil {
		return nil, err
	}

	// Validate and marshal every entry before writing anything, so a bad
	// entry cannot leave a partial set of preferences behind. Sorted by
	// activity ID for deterministic write order.
	type pendingSLAWrite struct {
		prefKey string
		rawYAML string
		remove  bool
	}
	pending := make([]pendingSLAWrite, 0, len(steps))
	for aid, cfg := range steps {
		trimmedID := strings.TrimSpace(aid)
		if _, ok := def.Activities[trimmedID]; !ok {
			return nil, fmt.Errorf("%w: unknown activity %q", ErrInvalidProcessExport, aid)
		}
		if cfg.DeadlineMinutes < 0 {
			return nil, fmt.Errorf("%w: deadline_minutes must be >= 0 for activity %s", ErrInvalidProcessExport, trimmedID)
		}
		if cfg.NotifyPercent < 0 || cfg.NotifyPercent >= 100 {
			return nil, fmt.Errorf("%w: notify_percent must be between 0 and 99 for activity %s", ErrInvalidProcessExport, trimmedID)
		}
		if cfg.SLAID < 0 {
			return nil, fmt.Errorf("%w: sla_id must be >= 0 for activity %s", ErrInvalidProcessExport, trimmedID)
		}
		cfg.Calendar = strings.TrimSpace(cfg.Calendar)
		prefKey := PrefStepSLAPrefix + trimmedID
		if cfg.DeadlineMinutes == 0 && cfg.SLAID == 0 && cfg.Calendar == "" && cfg.NotifyPercent == 0 {
			pending = append(pending, pendingSLAWrite{prefKey: prefKey, remove: true})
			continue
		}
		rawYAML, mErr := MarshalConfigYAML(cfg)
		if mErr != nil {
			return nil, mErr
		}
		pending = append(pending, pendingSLAWrite{prefKey: prefKey, rawYAML: string(rawYAML)})
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i].prefKey < pending[j].prefKey })
	if len(pending) > 0 {
		tx, err := s.repo.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Rollback() }()
		for _, w := range pending {
			if w.remove {
				if err := deleteProcessPreferenceWith(ctx, tx, def.Process.EntityID, w.prefKey); err != nil {
					return nil, err
				}
			} else if err := setProcessPreferenceWith(ctx, tx, def.Process.EntityID, w.prefKey, w.rawYAML); err != nil {
				return nil, err
			}
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
	}

	reloaded, err := s.repo.LoadProcess(ctx, def.Process.EntityID)
	if err != nil {
		return nil, err
	}

	if s.ticketRepo != nil && s.repo.db != nil {
		if err := s.reapplyEnrolledStepSLAs(ctx, reloaded, userID); err != nil {
			return nil, err
		}
	}

	return s.GetProcessStepSLAs(ctx, def.Process.EntityID)
}

func (s *Service) reapplyEnrolledStepSLAs(ctx context.Context, def *ProcessDefinition, userID int) error {
	rows, err := s.repo.db.QueryContext(ctx, database.ConvertPlaceholders(`
		SELECT pv.object_id, COALESCE(actv.value_text, '')
		FROM dynamic_field_value pv
		INNER JOIN dynamic_field pf ON pf.id = pv.field_id AND pf.name = 'ProcessManagementProcessID'
		LEFT JOIN dynamic_field af ON af.name = 'ProcessManagementActivityID'
		LEFT JOIN dynamic_field_value actv ON actv.field_id = af.id AND actv.object_id = pv.object_id
		WHERE pv.value_text = ?
	`), def.Process.EntityID)
	if err != nil {
		return fmt.Errorf("query enrolled tickets for step sla refresh: %w", err)
	}
	type rowItem struct {
		ticketID   int
		activityID string
	}
	var items []rowItem
	for rows.Next() {
		var item rowItem
		if scanErr := rows.Scan(&item.ticketID, &item.activityID); scanErr != nil {
			_ = rows.Close()
			return scanErr
		}
		if item.activityID == "" {
			item.activityID = def.Process.Config.StartActivity
		}
		items = append(items, item)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		_ = rows.Close()
		return rowsErr
	}
	if closeErr := rows.Close(); closeErr != nil {
		return closeErr
	}

	var errs []error
	for _, item := range items {
		if item.ticketID <= 0 {
			continue
		}
		tkt, tErr := s.ticketRepo.GetByID(uint(item.ticketID))
		if tErr != nil {
			if errors.Is(tErr, sql.ErrNoRows) {
				continue
			}
			errs = append(errs, fmt.Errorf("reapply step SLA for ticket %d: %w", item.ticketID, tErr))
			continue
		}
		prev, prevErr := s.repo.GetTicketStepSLAFields(ctx, item.ticketID)
		if prevErr != nil {
			errs = append(errs, fmt.Errorf("reapply step SLA for ticket %d: load previous SLA fields: %w", item.ticketID, prevErr))
			continue
		}
		enteredAt := time.Now().UTC()
		if prev.EnteredAtUnix > 0 {
			enteredAt = time.Unix(prev.EnteredAtUnix, 0).UTC()
		}
		isTerminal := len(def.Process.Config.Path[item.activityID]) == 0
		if err := s.applyStepSLA(ctx, tkt, def, item.activityID, isTerminal, enteredAt, userID); err != nil {
			errs = append(errs, fmt.Errorf("reapply step SLA for ticket %d: %w", item.ticketID, err))
		}
	}
	return errors.Join(errs...)
}
