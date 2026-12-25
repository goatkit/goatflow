package process

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/goatkit/goatflow/internal/platform/database"
)

func resolvePipelineStageOrder(def *ProcessDefinition) []string {
	if def == nil {
		return nil
	}
	seen := make(map[string]struct{}, len(def.Activities))
	var ordered []string

	if rawOrder := strings.TrimSpace(def.Preferences[PrefPipelineStageOrder]); rawOrder != "" {
		for _, part := range strings.Split(rawOrder, ",") {
			id := strings.TrimSpace(part)
			if id == "" {
				continue
			}
			if _, ok := def.Activities[id]; ok {
				if _, dup := seen[id]; !dup {
					seen[id] = struct{}{}
					ordered = append(ordered, id)
				}
			}
		}
	}

	// Deterministic BFS from StartActivity, ordered by Layout.Left then Activity Name.
	start := strings.TrimSpace(def.Process.Config.StartActivity)
	if start != "" {
		if _, ok := seen[start]; !ok {
			if _, exists := def.Activities[start]; exists {
				seen[start] = struct{}{}
				ordered = append(ordered, start)
			}
		}
		queue := []string{start}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]

			stepMap := def.Process.Config.Path[cur]
			if len(stepMap) == 0 {
				continue
			}
			targets := make([]string, 0, len(stepMap))
			for _, step := range stepMap {
				tid := strings.TrimSpace(step.ActivityEntityID)
				if tid == "" {
					continue
				}
				if _, dup := seen[tid]; dup {
					continue
				}
				if _, exists := def.Activities[tid]; !exists {
					continue
				}
				targets = append(targets, tid)
			}
			sort.Slice(targets, func(i, j int) bool {
				li := def.Process.Layout[targets[i]].Left
				lj := def.Process.Layout[targets[j]].Left
				if li != lj {
					return li < lj
				}
				ni := activityDisplayName(def, targets[i])
				nj := activityDisplayName(def, targets[j])
				if ni != nj {
					return ni < nj
				}
				return targets[i] < targets[j]
			})
			for _, tid := range targets {
				if _, dup := seen[tid]; !dup {
					seen[tid] = struct{}{}
					ordered = append(ordered, tid)
					queue = append(queue, tid)
				}
			}
		}
	}

	// Include any remaining orphan activities deterministically.
	var rest []string
	for aid := range def.Activities {
		if _, dup := seen[aid]; !dup {
			rest = append(rest, aid)
		}
	}
	sort.Strings(rest)
	ordered = append(ordered, rest...)
	return ordered
}

func (s *Service) buildPipelineProgress(
	ctx context.Context,
	def *ProcessDefinition,
	ticketID int,
	currentActID string,
	isComplete bool,
) *PipelineProgress {
	if def == nil {
		return nil
	}
	stageIDs := resolvePipelineStageOrder(def)
	if len(stageIDs) == 0 {
		return nil
	}

	enteredAt := make(map[string]time.Time)
	if s != nil && s.repo != nil && s.repo.db != nil && ticketID > 0 {
		rows, err := s.repo.db.QueryContext(ctx, database.ConvertPlaceholders(`
			SELECT th.name, th.create_time
			FROM ticket_history th
			INNER JOIN ticket_history_type tht ON tht.id = th.history_type_id
			WHERE th.ticket_id = ?
			  AND tht.name = 'TicketDynamicFieldUpdate'
			ORDER BY th.create_time ASC, th.id ASC
		`), ticketID)
		if err == nil {
			defer rows.Close()
			prefix := "%%FieldName%%" + FieldActivityID + "%%Value%%"
			for rows.Next() {
				var name string
				var at time.Time
				if scanErr := rows.Scan(&name, &at); scanErr != nil {
					continue
				}
				if strings.HasPrefix(name, prefix) {
					rest := strings.TrimPrefix(name, prefix)
					actID := rest
					if idx := strings.Index(rest, "%%"); idx >= 0 {
						actID = rest[:idx]
					}
					actID = strings.TrimSpace(actID)
					if actID != "" {
						// Rows are ordered ASC by time/id, so overwriting
						// keeps the latest visit, not the first.
						enteredAt[actID] = at
					}
				}
			}
		}
	}

	currentIdx := -1
	for i, id := range stageIDs {
		if id == currentActID {
			currentIdx = i
			break
		}
	}

	stages := make([]PipelineStage, 0, len(stageIDs))
	completedCount := 0
	for i, id := range stageIDs {
		isTerminal := len(def.Process.Config.Path[id]) == 0
		status := "pending"
		var entPtr, compPtr *time.Time
		if ts, ok := enteredAt[id]; ok {
			t := ts
			entPtr = &t
		}

		switch {
		case id == currentActID && isComplete:
			status = "completed"
			completedCount++
			if entPtr != nil {
				t := *entPtr
				compPtr = &t
			}
		case id == currentActID:
			status = "current"
		case currentIdx >= 0 && i < currentIdx:
			if _, visited := enteredAt[id]; visited {
				status = "completed"
				completedCount++
			} else {
				status = "skipped"
			}
			if i+1 < len(stageIDs) {
				if nextTS, ok := enteredAt[stageIDs[i+1]]; ok {
					t := nextTS
					compPtr = &t
				}
			}
		case entPtr != nil:
			status = "completed"
			completedCount++
		}

		stages = append(stages, PipelineStage{
			EntityID:    id,
			Name:        activityDisplayName(def, id),
			Order:       i + 1,
			Status:      status,
			EnteredAt:   entPtr,
			CompletedAt: compPtr,
			IsTerminal:  isTerminal,
		})
	}

	pct := 0
	if len(stages) > 0 {
		if isComplete {
			pct = 100
		} else {
			pct = (completedCount * 100) / len(stages)
		}
	}

	return &PipelineProgress{
		ProcessEntityID:   def.Process.EntityID,
		ProcessName:       def.Process.Name,
		TotalStages:       len(stages),
		CompletedStages:   completedCount,
		CurrentStageIndex: currentIdx + 1,
		PercentComplete:   pct,
		Stages:            stages,
	}
}

// CreatePipeline compiles a structured multi-stage pipeline definition into OTRS pm_*
// tables and stores stage order metadata in pm_process_preferences.
func (s *Service) CreatePipeline(ctx context.Context, req PipelineCreateRequest, userID int) (*ImportResult, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("process service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if userID <= 0 {
		userID = 1
	}

	procID := strings.TrimSpace(req.EntityID)
	procName := strings.TrimSpace(req.Name)
	if procID == "" {
		return nil, fmt.Errorf("%w: pipeline entity_id is required", ErrInvalidProcessExport)
	}
	if procName == "" {
		return nil, fmt.Errorf("%w: pipeline name is required", ErrInvalidProcessExport)
	}
	if len(req.Stages) < 2 {
		return nil, fmt.Errorf("%w: pipeline requires at least 2 stages", ErrInvalidProcessExport)
	}

	// Omitted state defaults to active (S1) for first-party pipeline creation;
	// imported OTRS exports stay strict and reject a missing state.
	if strings.TrimSpace(req.StateEntityID) == "" {
		req.StateEntityID = "S1"
	}
	stateID := normalizeStateEntityID(req.StateEntityID, "")
	if !IsValidState(stateID) {
		return nil, fmt.Errorf("%w: unsupported state_entity_id %q", ErrInvalidProcessExport, stateID)
	}

	existing, err := s.repo.GetProcessRow(ctx, procID)
	exists := err == nil && existing != nil
	if err != nil && !errors.Is(err, ErrProcessNotFound) {
		return nil, err
	}
	if exists && !req.Overwrite {
		return nil, fmt.Errorf("%w: %s", ErrProcessExists, procID)
	}

	stageIDs := make([]string, 0, len(req.Stages))
	stageIndex := make(map[string]int, len(req.Stages))
	for i, st := range req.Stages {
		if strings.TrimSpace(st.Name) == "" {
			return nil, fmt.Errorf("%w: stage %d name is required", ErrInvalidProcessExport, i+1)
		}
		sid := strings.TrimSpace(st.ID)
		if sid == "" {
			sid = fmt.Sprintf("Activity-%s-Stage-%d", procID, i+1)
		}
		if _, dup := stageIndex[sid]; dup {
			return nil, fmt.Errorf("%w: duplicate stage id %q", ErrInvalidProcessExport, sid)
		}
		stageIndex[sid] = i
		stageIDs = append(stageIDs, sid)
	}

	layout := make(map[string]LayoutPosition, len(req.Stages))
	path := make(map[string]map[string]PathStep, len(req.Stages))
	activities := make([]Activity, 0, len(req.Stages))
	transitions := make([]Transition, 0)
	actions := make([]TransitionAction, 0)

	for i, st := range req.Stages {
		sid := stageIDs[i]
		layout[sid] = LayoutPosition{Left: FlexInt(100 + i*260), Top: FlexInt(120)}
		actCfg := ActivityConfig{}
		if st.SLA != nil {
			cp := *st.SLA
			actCfg.SLA = &cp
		}
		activities = append(activities, Activity{
			EntityID: sid,
			Name:     strings.TrimSpace(st.Name),
			Config:   actCfg,
		})

		stageTransitions := st.Transitions
		// If non-terminal stage omits explicit transitions, auto-wire a sequential step to the next stage.
		if len(stageTransitions) == 0 && i+1 < len(req.Stages) {
			stageTransitions = []PipelineTransitionInput{
				{
					Name:          "Advance to " + strings.TrimSpace(req.Stages[i+1].Name),
					TargetStageID: stageIDs[i+1],
				},
			}
		}
		if len(stageTransitions) == 0 {
			continue
		}

		path[sid] = make(map[string]PathStep, len(stageTransitions))
		for j, trIn := range stageTransitions {
			tid := strings.TrimSpace(trIn.ID)
			if tid == "" {
				tid = fmt.Sprintf("Transition-%s-%d-%d", procID, i+1, j+1)
			}
			targetID := strings.TrimSpace(trIn.TargetStageID)
			if targetID == "" && i+1 < len(req.Stages) {
				targetID = stageIDs[i+1]
			}
			if _, validTarget := stageIndex[targetID]; !validTarget {
				return nil, fmt.Errorf("%w: transition %q targets unknown stage %q", ErrInvalidProcessExport, trIn.Name, targetID)
			}

			var tCfg TransitionConfig
			if trIn.Condition != nil && len(trIn.Condition.Fields) > 0 {
				linking := strings.TrimSpace(trIn.Condition.Linking)
				if linking == "" {
					linking = "and"
				}
				tCfg.ConditionLinking = linking
				fieldMap := make(map[string]any, len(trIn.Condition.Fields))
				for fk, fv := range trIn.Condition.Fields {
					mType := strings.TrimSpace(fv.Type)
					if mType == "" {
						mType = "String"
					}
					fieldMap[fk] = map[string]any{
						"Type":  mType,
						"Match": fv.Match,
					}
				}
				tCfg.Condition = map[string]any{
					"1": map[string]any{
						"Type":   linking,
						"Fields": fieldMap,
					},
				}
			}

			tName := strings.TrimSpace(trIn.Name)
			if tName == "" {
				tName = tid
			}
			transitions = append(transitions, Transition{
				EntityID: tid,
				Name:     tName,
				Config:   tCfg,
			})

			actionIDs := make(OrderedIDList, 0, len(trIn.Actions))
			for k, actIn := range trIn.Actions {
				aid := fmt.Sprintf("TransitionAction-%s-%d-%d-%d", procID, i+1, j+1, k+1)
				aName := strings.TrimSpace(actIn.Name)
				if aName == "" {
					aName = actionShortModule(actIn.Module)
				}
				actions = append(actions, TransitionAction{
					EntityID: aid,
					Name:     aName,
					Config: TransitionActionConfig{
						Module: actIn.Module,
						Config: actIn.Config,
					},
				})
				actionIDs = append(actionIDs, aid)
			}

			path[sid][tid] = PathStep{
				ActivityEntityID: targetID,
				TransitionAction: actionIDs,
			}
		}
	}

	// All upserts in one transaction: a failure mid-way must not leave a
	// half-built pipeline (orphan activities/transitions without the
	// process row, or vice versa).
	tx, err := s.repo.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	for i := range activities {
		act := activities[i]
		if err := s.repo.UpsertActivityWith(ctx, tx, &act, userID); err != nil {
			return nil, fmt.Errorf("upsert pipeline stage %s: %w", act.EntityID, err)
		}
		if err := s.repo.SetEntitySyncWith(ctx, tx, EntityTypeActivity, act.EntityID, "active"); err != nil {
			return nil, err
		}
	}
	for i := range transitions {
		tr := transitions[i]
		if err := s.repo.UpsertTransitionWith(ctx, tx, &tr, userID); err != nil {
			return nil, fmt.Errorf("upsert pipeline transition %s: %w", tr.EntityID, err)
		}
		if err := s.repo.SetEntitySyncWith(ctx, tx, EntityTypeTransition, tr.EntityID, "active"); err != nil {
			return nil, err
		}
	}
	for i := range actions {
		ta := actions[i]
		if err := s.repo.UpsertTransitionActionWith(ctx, tx, &ta, userID); err != nil {
			return nil, fmt.Errorf("upsert pipeline action %s: %w", ta.EntityID, err)
		}
		if err := s.repo.SetEntitySyncWith(ctx, tx, EntityTypeTransitionAction, ta.EntityID, "active"); err != nil {
			return nil, err
		}
	}

	proc := Process{
		EntityID:      procID,
		Name:          procName,
		StateEntityID: stateID,
		Layout:        layout,
		Config: ProcessConfig{
			Description:   strings.TrimSpace(req.Description),
			StartActivity: stageIDs[0],
			Path:          path,
		},
	}
	if err := s.repo.UpsertProcessWith(ctx, tx, &proc, userID); err != nil {
		return nil, fmt.Errorf("upsert pipeline process %s: %w", procID, err)
	}
	if err := s.repo.SetEntitySyncWith(ctx, tx, EntityTypeProcess, procID, "active"); err != nil {
		return nil, err
	}
	if err := setProcessPreferenceWith(ctx, tx, procID, PrefPipelineMode, "true"); err != nil {
		return nil, err
	}
	if err := setProcessPreferenceWith(ctx, tx, procID, PrefPipelineStageOrder, strings.Join(stageIDs, ",")); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit pipeline %s: %w", procID, err)
	}

	return &ImportResult{
		ProcessEntityID:   procID,
		ProcessName:       procName,
		StateEntityID:     stateID,
		Created:           !exists,
		Updated:           exists,
		Activities:        len(activities),
		Transitions:       len(transitions),
		TransitionActions: len(actions),
	}, nil
}

// GetProcessPipelineBoard returns all ordered stages and enrolled tickets grouped by current stage.
func (s *Service) GetProcessPipelineBoard(ctx context.Context, processEntityID string) (*PipelineBoard, error) {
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
	stages := make([]PipelineBoardStage, 0, len(stageIDs))
	stageIdx := make(map[string]int, len(stageIDs))
	for i, sid := range stageIDs {
		stageIdx[sid] = i
		stages = append(stages, PipelineBoardStage{
			EntityID:   sid,
			Name:       activityDisplayName(def, sid),
			Order:      i + 1,
			IsTerminal: len(def.Process.Config.Path[sid]) == 0,
			Tickets:    []PipelineBoardTicket{},
		})
	}

	rows, err := s.repo.db.QueryContext(ctx, database.ConvertPlaceholders(`
		SELECT
			t.id, t.tn, COALESCE(t.title, ''), COALESCE(ts.name, ''), COALESCE(tp.name, ''),
			COALESCE(u.login, ''), t.change_time, COALESCE(actv.value_text, '')
		FROM dynamic_field_value pv
		INNER JOIN dynamic_field pf ON pf.id = pv.field_id AND pf.name = 'ProcessManagementProcessID'
		INNER JOIN ticket t ON t.id = pv.object_id
		LEFT JOIN ticket_state ts ON ts.id = t.ticket_state_id
		LEFT JOIN ticket_priority tp ON tp.id = t.ticket_priority_id
		LEFT JOIN users u ON u.id = t.user_id
		LEFT JOIN dynamic_field af ON af.name = 'ProcessManagementActivityID'
		LEFT JOIN dynamic_field_value actv ON actv.field_id = af.id AND actv.object_id = t.id
		WHERE pv.value_text = ?
		ORDER BY t.change_time DESC, t.id DESC
	`), def.Process.EntityID)
	if err != nil {
		return nil, fmt.Errorf("query pipeline tickets for %s: %w", def.Process.EntityID, err)
	}
	defer rows.Close()

	total := 0
	completed := 0
	nowUnix := time.Now().UTC().Unix()
	for rows.Next() {
		var (
			bt    PipelineBoardTicket
			actID string
		)
		if err := rows.Scan(&bt.TicketID, &bt.TicketNumber, &bt.Title, &bt.StateName, &bt.PriorityName, &bt.OwnerLogin, &bt.ChangeTime, &actID); err != nil {
			return nil, fmt.Errorf("scan pipeline ticket: %w", err)
		}
		if actID == "" {
			actID = def.Process.Config.StartActivity
		}
		if slaFields, slaErr := s.repo.GetTicketStepSLAFields(ctx, bt.TicketID); slaErr == nil && slaFields.DeadlineUnix > 0 {
			dt := time.Unix(slaFields.DeadlineUnix, 0).UTC()
			bt.StepDeadlineAt = &dt
			bt.StepDeadlineText = dt.Format("2006-01-02 15:04 UTC")
			bt.StepSLABreached = nowUnix >= slaFields.DeadlineUnix
			if !bt.StepSLABreached && slaFields.NotifyAtUnix > 0 && nowUnix >= slaFields.NotifyAtUnix {
				bt.StepSLAWarning = true
			}
		}
		// Only placed tickets count toward the total, so TotalTickets
		// always agrees with the sum of the stage columns; tickets on an
		// unknown activity are excluded rather than inflating it.
		if idx, ok := stageIdx[actID]; ok {
			total++
			stages[idx].Tickets = append(stages[idx].Tickets, bt)
			stages[idx].TicketCount++
			if stages[idx].IsTerminal {
				completed++
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	compPct := 0
	if total > 0 {
		compPct = (completed * 100) / total
	}

	return &PipelineBoard{
		ProcessEntityID:   def.Process.EntityID,
		ProcessName:       def.Process.Name,
		StateEntityID:     def.Process.StateEntityID,
		StateLabel:        StateLabel(def.Process.StateEntityID),
		Description:       def.Process.Config.Description,
		TotalTickets:      total,
		CompletedTickets:  completed,
		CompletionPercent: compPct,
		Stages:            stages,
	}, nil
}
