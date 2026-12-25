package process

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/repository"
)

const maxHistoryNameLen = 200

// Service orchestrates OTRS-compatible ticket process execution.
type Service struct {
	repo       *Repository
	ticketRepo *repository.TicketRepository
}

// NewService constructs a process engine Service using the given database handle.
func NewService(db *sql.DB) *Service {
	return &Service{
		repo:       NewRepository(db),
		ticketRepo: repository.NewTicketRepository(db),
	}
}

// Repository exposes the underlying process Repository.
func (s *Service) Repository() *Repository {
	if s == nil {
		return nil
	}
	return s.repo
}

// ListProcesses returns summaries for all processes or active (S1) processes only.
func (s *Service) ListProcesses(ctx context.Context, activeOnly bool) ([]ProcessSummary, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("process service is not initialized")
	}
	return s.repo.ListProcesses(ctx, activeOnly)
}

// LoadProcess loads a full process graph by entity ID.
func (s *Service) LoadProcess(ctx context.Context, entityID string) (*ProcessDefinition, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("process service is not initialized")
	}
	return s.repo.LoadProcess(ctx, entityID)
}

// DeleteProcess removes a process definition from pm_process and associated tables.
func (s *Service) DeleteProcess(ctx context.Context, entityID string) error {
	if s == nil || s.repo == nil {
		return errors.New("process service is not initialized")
	}
	return s.repo.DeleteProcess(ctx, entityID)
}

// ImportYAML parses, validates, and imports an OTRS process YAML/JSON export.
func (s *Service) ImportYAML(ctx context.Context, data []byte, opts ImportOptions) (*ImportResult, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("process service is not initialized")
	}
	return ImportOTRSYAML(ctx, s.repo, data, opts)
}

// StartProcess enrolls an existing ticket into an active (S1) process at its StartActivity.
func (s *Service) StartProcess(ctx context.Context, ticketID int, processEntityID string, userID int) (*TicketProcessStatus, error) {
	if s == nil || s.repo == nil || s.ticketRepo == nil {
		return nil, errors.New("process service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ticketID <= 0 {
		return nil, ErrTicketNotFound
	}
	if userID <= 0 {
		userID = 1
	}

	ticket, err := s.ticketRepo.GetByID(uint(ticketID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrTicketNotFound
		}
		return nil, fmt.Errorf("load ticket %d: %w", ticketID, err)
	}

	def, err := s.repo.LoadProcess(ctx, strings.TrimSpace(processEntityID))
	if err != nil {
		return nil, err
	}
	if def.Process.StateEntityID != StateActive {
		return nil, fmt.Errorf("%w: process %s is in state %s", ErrProcessNotActive, def.Process.EntityID, StateLabel(def.Process.StateEntityID))
	}

	startActID := strings.TrimSpace(def.Process.Config.StartActivity)
	if startActID == "" {
		return nil, fmt.Errorf("%w: process %s has no StartActivity", ErrInvalidProcessExport, def.Process.EntityID)
	}

	// Lock the ticket row and re-check enrolment inside one transaction so
	// two concurrent starts cannot both pass the already-enrolled check.
	tx, err := s.repo.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockTicketRow(ctx, tx, s.repo.db, ticketID); err != nil {
		return nil, err
	}
	existingProcID, _, err := s.repo.getTicketProcessFieldsWith(ctx, tx, ticketID)
	if err != nil {
		return nil, err
	}
	if existingProcID != "" {
		return nil, fmt.Errorf("%w: %s", ErrTicketAlreadyInProcess, existingProcID)
	}
	if err := s.repo.setTicketProcessFieldsWith(ctx, tx, ticketID, def.Process.EntityID, startActID, userID); err != nil {
		return nil, err
	}

	startActName := activityDisplayName(def, startActID)
	now := time.Now().UTC()
	if err := s.recordHistoryWith(ctx, tx, ticket, userID, now, HistoryTypeDynamicFieldUpdate,
		formatDynamicFieldHistoryName(FieldProcessID, def.Process.EntityID, "")); err != nil {
		return nil, fmt.Errorf("record process field history: %w", err)
	}
	if err := s.recordHistoryWith(ctx, tx, ticket, userID, now, HistoryTypeDynamicFieldUpdate,
		formatDynamicFieldHistoryName(FieldActivityID, startActID, "")); err != nil {
		return nil, fmt.Errorf("record activity field history: %w", err)
	}
	startMsg := fmt.Sprintf("Started process %q at activity %q", def.Process.Name, startActName)
	if err := s.recordHistoryWith(ctx, tx, ticket, userID, now, HistoryTypeProcessStart, startMsg); err != nil {
		return nil, fmt.Errorf("record process start history: %w", err)
	}
	isTerminalStart := len(def.Process.Config.Path[startActID]) == 0
	if err := s.applyStepSLAFields(ctx, tx, ticket, def, startActID, isTerminalStart, now, userID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if err := s.rebuildStepEscalationIndex(ctx, ticket, userID); err != nil {
		return nil, err
	}
	return s.GetTicketProcess(ctx, ticketID)
}

// lockTicketRow takes a row lock on the ticket (MySQL/PostgreSQL) so the
// read-validate-write sequence in StartProcess/stepProcessInternal is
// serialized against concurrent steps. SQLite has no FOR UPDATE; its
// single-connection test pools serialize transactions instead.
func lockTicketRow(ctx context.Context, tx *sql.Tx, db *sql.DB, ticketID int) error {
	query := database.ConvertPlaceholders(`SELECT id FROM ticket WHERE id = ?`)
	if !isSQLiteDB(db) {
		query += " FOR UPDATE"
	}
	var id int
	// sql-converted: query built with ConvertPlaceholders above; FOR UPDATE is a clause, not a placeholder
	if err := tx.QueryRowContext(ctx, query, ticketID).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTicketNotFound
		}
		return fmt.Errorf("lock ticket %d: %w", ticketID, err)
	}
	return nil
}

// GetTicketProcess returns the current process status, available AgentInterface
// activity dialogs, and outgoing step buttons for a ticket.
// If the ticket is not enrolled in a process, it returns nil, nil.
func (s *Service) GetTicketProcess(ctx context.Context, ticketID int) (*TicketProcessStatus, error) {
	return s.GetTicketProcessForInterface(ctx, ticketID, InterfaceAgent)
}

// GetTicketProcessForInterface returns the current process status with available
// activity dialogs filtered for the target interface (AgentInterface or CustomerInterface).
func (s *Service) GetTicketProcessForInterface(ctx context.Context, ticketID int, iface string) (*TicketProcessStatus, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("process service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ticketID <= 0 {
		return nil, nil
	}
	iface = normalizeInterface(iface)

	processID, activityID, err := s.repo.GetTicketProcessFields(ctx, ticketID)
	if err != nil {
		return nil, err
	}
	if processID == "" {
		return nil, nil
	}

	def, err := s.repo.LoadProcess(ctx, processID)
	if err != nil {
		return nil, err
	}

	if activityID == "" {
		activityID = def.Process.Config.StartActivity
	}

	var ticket *models.Ticket
	if s.ticketRepo != nil {
		t, tErr := s.ticketRepo.GetByID(uint(ticketID))
		if tErr != nil {
			return nil, fmt.Errorf("load ticket %d: %w", ticketID, tErr)
		}
		ticket = t
	}

	outgoing, err := buildEvaluatedTransitions(ctx, s, def, activityID, ticket)
	if err != nil {
		return nil, err
	}
	dialogs := buildAvailableDialogs(def, activityID, iface)
	canStep := (def.Process.StateEntityID == StateActive || def.Process.StateEntityID == StateFadeAway) && len(outgoing) > 0
	isComplete := len(outgoing) == 0
	stepSLA, err := s.buildStepSLAStatus(ctx, def, ticketID, activityID, isComplete)
	if err != nil {
		return nil, err
	}

	return &TicketProcessStatus{
		TicketID:             ticketID,
		ProcessEntityID:      def.Process.EntityID,
		ProcessName:          def.Process.Name,
		ProcessState:         def.Process.StateEntityID,
		ProcessStateLabel:    StateLabel(def.Process.StateEntityID),
		ActivityEntityID:     activityID,
		ActivityName:         activityDisplayName(def, activityID),
		AvailableDialogs:     dialogs,
		AvailableTransitions: outgoing,
		Pipeline:             s.buildPipelineProgress(ctx, def, ticketID, activityID, isComplete),
		StepSLA:              stepSLA,
		CanStep:              canStep,
		IsComplete:           isComplete,
	}, nil
}

// StepProcess advances a ticket along a selected outgoing transition from its current activity.
func (s *Service) StepProcess(ctx context.Context, ticketID int, transitionEntityID string, userID int) (*TicketProcessStatus, error) {
	if s == nil || s.repo == nil || s.ticketRepo == nil {
		return nil, errors.New("process service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ticketID <= 0 {
		return nil, ErrTicketNotFound
	}
	if userID <= 0 {
		userID = 1
	}

	ticket, err := s.ticketRepo.GetByID(uint(ticketID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrTicketNotFound
		}
		return nil, fmt.Errorf("load ticket %d: %w", ticketID, err)
	}

	processID, currentActivityID, err := s.repo.GetTicketProcessFields(ctx, ticketID)
	if err != nil {
		return nil, err
	}
	if processID == "" {
		return nil, ErrTicketNotInProcess
	}

	def, err := s.repo.LoadProcess(ctx, processID)
	if err != nil {
		return nil, err
	}
	if def.Process.StateEntityID != StateActive && def.Process.StateEntityID != StateFadeAway {
		return nil, fmt.Errorf("%w: process %s is in state %s", ErrProcessInactive, def.Process.EntityID, StateLabel(def.Process.StateEntityID))
	}

	if currentActivityID == "" {
		currentActivityID = def.Process.Config.StartActivity
	}

	status, _, err := s.stepProcessInternal(ctx, ticket, def, currentActivityID, transitionEntityID, userID)
	return status, err
}

func (s *Service) stepProcessInternal(
	ctx context.Context,
	ticket *models.Ticket,
	def *ProcessDefinition,
	currentActivityID string,
	transitionEntityID string,
	userID int,
) (*TicketProcessStatus, []string, error) {
	transitionEntityID = strings.TrimSpace(transitionEntityID)
	if s == nil || s.repo == nil || s.repo.db == nil {
		return nil, nil, errors.New("process service is not initialized")
	}
	// Read-validate-write in one transaction: lock the ticket row, re-read
	// the current activity from the DB (the caller's hint may be stale
	// under concurrency), validate the transition against that state, then
	// write fields/history/SLA through the transaction. Any error —
	// including a failing transition action — rolls the advance back.
	tx, err := s.repo.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	executed, err := s.stepProcessInTx(ctx, tx, ticket, def, currentActivityID, transitionEntityID, userID)
	if err != nil {
		return nil, executed, err
	}
	if err := tx.Commit(); err != nil {
		return nil, executed, err
	}
	if err := s.rebuildStepEscalationIndex(ctx, ticket, userID); err != nil {
		return nil, executed, err
	}
	status, err := s.GetTicketProcessForInterface(ctx, ticket.ID, InterfaceAgent)
	return status, executed, err
}

// stepProcessInTx performs the read-validate-write of a step on an
// existing transaction (locking the ticket row, re-reading enrolment,
// validating the transition, writing process fields/history/actions/SLA).
// The caller owns commit/rollback, so SubmitActivityDialog can fold the
// step into the same transaction as its field/article/history writes.
func (s *Service) stepProcessInTx(
	ctx context.Context,
	tx *sql.Tx,
	ticket *models.Ticket,
	def *ProcessDefinition,
	currentActivityID string,
	transitionEntityID string,
	userID int,
) ([]string, error) {
	if err := lockTicketRow(ctx, tx, s.repo.db, ticket.ID); err != nil {
		return nil, err
	}
	procID, actualCurrentID, err := s.repo.getTicketProcessFieldsWith(ctx, tx, ticket.ID)
	if err != nil {
		return nil, err
	}
	if procID == "" {
		return nil, ErrTicketNotInProcess
	}
	if procID != def.Process.EntityID {
		return nil, fmt.Errorf("%w: ticket is enrolled in %s, not %s", ErrInvalidTransition, procID, def.Process.EntityID)
	}
	if actualCurrentID == "" {
		actualCurrentID = def.Process.Config.StartActivity
	}
	currentActivityID = actualCurrentID

	stepMap, ok := def.Process.Config.Path[currentActivityID]
	if !ok {
		return nil, fmt.Errorf("%w: activity %s has no outgoing transitions", ErrInvalidTransition, currentActivityID)
	}
	step, ok := stepMap[transitionEntityID]
	if !ok {
		return nil, fmt.Errorf("%w: %s from activity %s", ErrInvalidTransition, transitionEntityID, currentActivityID)
	}
	nextActivityID := strings.TrimSpace(step.ActivityEntityID)
	if nextActivityID == "" {
		return nil, fmt.Errorf("%w: transition %s has empty target activity", ErrInvalidTransition, transitionEntityID)
	}
	if tr := def.Transitions[transitionEntityID]; tr != nil && len(tr.Config.Condition) > 0 {
		snap, snapErr := s.loadTicketSnapshot(ctx, tx, ticket)
		if snapErr != nil {
			return nil, snapErr
		}
		if hasCond, matched := evaluateTransition(tr, snap); hasCond && !matched {
			return nil, fmt.Errorf("%w: transition %s from %s", ErrTransitionConditionNotMet, transitionEntityID, currentActivityID)
		}
	}

	if err := s.repo.setTicketProcessFieldsWith(ctx, tx, ticket.ID, def.Process.EntityID, nextActivityID, userID); err != nil {
		return nil, err
	}
	prevActivityName := activityDisplayName(def, currentActivityID)
	nextActivityName := activityDisplayName(def, nextActivityID)
	transitionName := transitionDisplayName(def, transitionEntityID)
	now := time.Now().UTC()
	if err := s.recordHistoryWith(ctx, tx, ticket, userID, now, HistoryTypeDynamicFieldUpdate,
		formatDynamicFieldHistoryName(FieldActivityID, nextActivityID, currentActivityID)); err != nil {
		return nil, fmt.Errorf("record activity field history: %w", err)
	}
	stepMsg := fmt.Sprintf("Process %q: %s -> %s (via %s)", def.Process.Name, prevActivityName, nextActivityName, transitionName)
	if err := s.recordHistoryWith(ctx, tx, ticket, userID, now, HistoryTypeProcessStep, stepMsg); err != nil {
		return nil, fmt.Errorf("record process step history: %w", err)
	}
	executed, err := s.executeTransitionActions(ctx, tx, ticket, def, step.TransitionAction, userID)
	if err != nil {
		return executed, err
	}
	isTerminalNext := len(def.Process.Config.Path[nextActivityID]) == 0
	if err := s.applyStepSLAFields(ctx, tx, ticket, def, nextActivityID, isTerminalNext, now, userID); err != nil {
		return executed, err
	}
	return executed, nil
}

func (s *Service) recordHistory(
	ctx context.Context,
	ticket *models.Ticket,
	userID int,
	at time.Time,
	historyType string,
	name string,
) error {
	return s.recordHistoryWith(ctx, nil, ticket, userID, at, historyType, name)
}

func (s *Service) recordHistoryWith(
	ctx context.Context,
	exec interface{},
	ticket *models.Ticket,
	userID int,
	at time.Time,
	historyType string,
	name string,
) error {
	typeID := 0
	if ticket.TypeID != nil && *ticket.TypeID > 0 {
		typeID = *ticket.TypeID
	}
	ownerID := userID
	if ticket.UserID != nil && *ticket.UserID > 0 {
		ownerID = *ticket.UserID
	}

	return s.ticketRepo.AddTicketHistoryEntry(ctx, exec, models.TicketHistoryInsert{
		TicketID:    ticket.ID,
		TypeID:      typeID,
		QueueID:     ticket.QueueID,
		OwnerID:     ownerID,
		PriorityID:  ticket.TicketPriorityID,
		StateID:     ticket.TicketStateID,
		CreatedBy:   userID,
		HistoryType: historyType,
		Name:        truncateHistoryName(name, maxHistoryNameLen),
		CreatedAt:   at,
	})
}

func buildAvailableTransitions(def *ProcessDefinition, activityID string) []AvailableTransition {
	stepMap := def.Process.Config.Path[activityID]
	if len(stepMap) == 0 {
		return []AvailableTransition{}
	}

	transitions := make([]AvailableTransition, 0, len(stepMap))
	for _, transID := range sortedProcessTransitionIDs(stepMap) {
		step := stepMap[transID]
		if strings.TrimSpace(step.ActivityEntityID) == "" {
			continue
		}
		transitions = append(transitions, AvailableTransition{
			TransitionEntityID:     transID,
			TransitionName:         transitionDisplayName(def, transID),
			TargetActivityEntityID: step.ActivityEntityID,
			TargetActivityName:     activityDisplayName(def, step.ActivityEntityID),
		})
	}

	sort.Slice(transitions, func(i, j int) bool {
		if transitions[i].TransitionName != transitions[j].TransitionName {
			return transitions[i].TransitionName < transitions[j].TransitionName
		}
		return transitions[i].TransitionEntityID < transitions[j].TransitionEntityID
	})
	return transitions
}

func activityDisplayName(def *ProcessDefinition, entityID string) string {
	if def != nil {
		if act, ok := def.Activities[entityID]; ok && strings.TrimSpace(act.Name) != "" {
			return act.Name
		}
	}
	return entityID
}

func transitionDisplayName(def *ProcessDefinition, entityID string) string {
	if def != nil {
		if tr, ok := def.Transitions[entityID]; ok && strings.TrimSpace(tr.Name) != "" {
			return tr.Name
		}
	}
	return entityID
}

func formatDynamicFieldHistoryName(fieldName, value, oldValue string) string {
	return fmt.Sprintf("%%%%FieldName%%%%%s%%%%Value%%%%%s%%%%OldValue%%%%%s", fieldName, value, oldValue)
}

func truncateHistoryName(s string, maxLen int) string {
	if len(s) <= maxLen || maxLen <= 0 {
		return s
	}
	if maxLen <= 3 {
		for len(s) > maxLen {
			_, size := utf8.DecodeLastRuneInString(s)
			s = s[:len(s)-size]
		}
		return s
	}
	limit := maxLen - 3
	for len(s) > limit {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s + "..."
}
