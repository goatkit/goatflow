package process

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/customfields"
	"github.com/goatkit/goatflow/internal/platform/database"
)

type ticketSnapshot struct {
	Ticket     *models.Ticket
	QueueName  string
	StateName  string
	StateType  string
	PrioName   string
	TypeName   string
	SvcName    string
	SLAName    string
	OwnerLogin string
	RespLogin  string
	LockName   string
	Fields     map[string][]string
}

// loadTicketSnapshot reads through q so callers inside a transaction see
// their own uncommitted writes (e.g. a state change from an earlier
// transition action) instead of a stale snapshot from another connection.
func (s *Service) loadTicketSnapshot(ctx context.Context, q processQuerier, ticket *models.Ticket) (*ticketSnapshot, error) {
	if ticket == nil {
		return nil, ErrTicketNotFound
	}
	if q == nil {
		q = s.repo.db
	}
	snap := &ticketSnapshot{
		Ticket: ticket,
		Fields: make(map[string][]string),
	}

	var (
		qName, sName, sType, pName, tName, svcName, slaName, ownerLogin, respLogin, lockName sql.NullString
	)
	err := q.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT
			q.name, ts.name, tst.name, tp.name, tt.name,
			svc.name, sl.name, ou.login, ru.login, tl.name
		FROM ticket t
		LEFT JOIN queue q ON q.id = t.queue_id
		LEFT JOIN ticket_state ts ON ts.id = t.ticket_state_id
		LEFT JOIN ticket_state_type tst ON tst.id = ts.type_id
		LEFT JOIN ticket_priority tp ON tp.id = t.ticket_priority_id
		LEFT JOIN ticket_type tt ON tt.id = t.type_id
		LEFT JOIN service svc ON svc.id = t.service_id
		LEFT JOIN sla sl ON sl.id = t.sla_id
		LEFT JOIN users ou ON ou.id = t.user_id
		LEFT JOIN users ru ON ru.id = t.responsible_user_id
		LEFT JOIN ticket_lock_type tl ON tl.id = t.ticket_lock_id
		WHERE t.id = ?
	`), ticket.ID).Scan(&qName, &sName, &sType, &pName, &tName, &svcName, &slaName, &ownerLogin, &respLogin, &lockName)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("load ticket snapshot %d: %w", ticket.ID, err)
	}

	snap.QueueName = qName.String
	snap.StateName = sName.String
	snap.StateType = sType.String
	snap.PrioName = pName.String
	snap.TypeName = tName.String
	snap.SvcName = svcName.String
	snap.SLAName = slaName.String
	snap.OwnerLogin = ownerLogin.String
	snap.RespLogin = respLogin.String
	snap.LockName = lockName.String

	snap.add("TicketID", strconv.Itoa(ticket.ID))
	snap.add("TicketNumber", ticket.TicketNumber)
	snap.add("TN", ticket.TicketNumber)
	snap.add("Title", ticket.Title)
	snap.add("QueueID", strconv.Itoa(ticket.QueueID))
	snap.add("Queue", qName.String, strconv.Itoa(ticket.QueueID))
	snap.add("StateID", strconv.Itoa(ticket.TicketStateID))
	snap.add("State", sName.String, strconv.Itoa(ticket.TicketStateID))
	snap.add("StateType", sType.String)
	snap.add("PriorityID", strconv.Itoa(ticket.TicketPriorityID))
	snap.add("Priority", pName.String, strconv.Itoa(ticket.TicketPriorityID))
	snap.add("LockID", strconv.Itoa(ticket.TicketLockID))
	snap.add("Lock", lockName.String, strconv.Itoa(ticket.TicketLockID))

	if ticket.TypeID != nil && *ticket.TypeID > 0 {
		snap.add("TypeID", strconv.Itoa(*ticket.TypeID))
		snap.add("Type", tName.String, strconv.Itoa(*ticket.TypeID))
	}
	if ticket.ServiceID != nil && *ticket.ServiceID > 0 {
		snap.add("ServiceID", strconv.Itoa(*ticket.ServiceID))
		snap.add("Service", svcName.String, strconv.Itoa(*ticket.ServiceID))
	}
	if ticket.SLAID != nil && *ticket.SLAID > 0 {
		snap.add("SLAID", strconv.Itoa(*ticket.SLAID))
		snap.add("SLA", slaName.String, strconv.Itoa(*ticket.SLAID))
	}
	if ticket.UserID != nil && *ticket.UserID > 0 {
		snap.add("OwnerID", strconv.Itoa(*ticket.UserID))
		snap.add("Owner", ownerLogin.String, strconv.Itoa(*ticket.UserID))
	}
	if ticket.ResponsibleUserID != nil && *ticket.ResponsibleUserID > 0 {
		snap.add("ResponsibleID", strconv.Itoa(*ticket.ResponsibleUserID))
		snap.add("Responsible", respLogin.String, strconv.Itoa(*ticket.ResponsibleUserID))
	}
	if ticket.CustomerID != nil {
		snap.add("CustomerID", *ticket.CustomerID)
	}
	if ticket.CustomerUserID != nil {
		snap.add("CustomerUserID", *ticket.CustomerUserID)
	}

	// Load OTRS dynamic field values. object_id is a shared bigint namespace
	// across object types, so restrict to Ticket rows — other objects with the
	// same numeric id would otherwise leak into transition conditionals.
	dfRows, dfErr := q.QueryContext(ctx, database.ConvertPlaceholders(`
		SELECT df.name, df.field_type, dfv.value_text, dfv.value_date, dfv.value_int
		FROM dynamic_field_value dfv
		INNER JOIN dynamic_field df ON df.id = dfv.field_id
		WHERE dfv.object_id = ? AND df.object_type = 'Ticket'
	`), ticket.ID)
	if dfErr != nil {
		return nil, fmt.Errorf("load dynamic field values for ticket %d: %w", ticket.ID, dfErr)
	}
	defer dfRows.Close()
	for dfRows.Next() {
		var (
			name, ftype string
			vt          sql.NullString
			vd          sql.NullTime
			vi          sql.NullInt64
		)
		if scanErr := dfRows.Scan(&name, &ftype, &vt, &vd, &vi); scanErr != nil {
			return nil, fmt.Errorf("scan dynamic field value for ticket %d: %w", ticket.ID, scanErr)
		}
		var val string
		switch {
		case ftype == "Checkbox" && vi.Valid:
			val = strconv.FormatInt(vi.Int64, 10)
		case (ftype == "Date" || ftype == "DateTime") && vd.Valid:
			if ftype == "Date" {
				val = vd.Time.Format("2006-01-02")
			} else {
				val = vd.Time.Format("2006-01-02 15:04:05")
			}
		case vt.Valid:
			val = vt.String
		}
		if val != "" {
			snap.add("DynamicField_"+name, val)
			snap.add(name, val)
		}
	}
	if err := dfRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate dynamic field values for ticket %d: %w", ticket.ID, err)
	}

	// Load GoatKit custom field values through q so writes made earlier
	// in the same transaction are visible to the next action.
	cfRepo := customfields.NewRepositoryWithDB(s.repo.db)
	defs, err := cfRepo.ListDefsWith(ctx, q, customfields.EntityTicket, "", "", true)
	if err != nil {
		return nil, fmt.Errorf("load custom field defs for ticket %d: %w", ticket.ID, err)
	}
	if len(defs) > 0 {
		names := make([]string, 0, len(defs))
		for _, d := range defs {
			names = append(names, d.Name)
		}
		vals, err := cfRepo.GetValuesWith(ctx, q, customfields.EntityTicket, int64(ticket.ID), names)
		if err != nil {
			return nil, fmt.Errorf("load custom field values for ticket %d: %w", ticket.ID, err)
		}
		for k, v := range vals {
			if v != nil {
				str := scalarString(v)
				snap.add("CustomField_"+k, str)
			}
		}
	}

	return snap, nil
}

func (snap *ticketSnapshot) add(key string, vals ...string) {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return
	}
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if v != "" {
			snap.Fields[lower] = append(snap.Fields[lower], v)
		}
	}
}

func (snap *ticketSnapshot) get(key string) []string {
	if snap == nil {
		return nil
	}
	return snap.Fields[strings.ToLower(strings.TrimSpace(key))]
}

func (snap *ticketSnapshot) interpolateTokens(raw string) string {
	if snap == nil || snap.Ticket == nil || !strings.Contains(raw, "<OTRS_TICKET_") {
		return raw
	}
	replacer := strings.NewReplacer(
		"<OTRS_TICKET_TicketNumber>", snap.Ticket.TicketNumber,
		"<OTRS_TICKET_TicketID>", strconv.Itoa(snap.Ticket.ID),
		"<OTRS_TICKET_Title>", snap.Ticket.Title,
		"<OTRS_TICKET_State>", snap.StateName,
		"<OTRS_TICKET_Queue>", snap.QueueName,
		"<OTRS_TICKET_Priority>", snap.PrioName,
		"<OTRS_TICKET_Owner>", snap.OwnerLogin,
	)
	return replacer.Replace(raw)
}

func buildEvaluatedTransitions(
	ctx context.Context,
	s *Service,
	def *ProcessDefinition,
	activityID string,
	ticket *models.Ticket,
) ([]AvailableTransition, error) {
	return buildEvaluatedTransitionsWith(ctx, s, def, activityID, ticket, nil)
}

func buildEvaluatedTransitionsWith(
	ctx context.Context,
	s *Service,
	def *ProcessDefinition,
	activityID string,
	ticket *models.Ticket,
	q processQuerier,
) ([]AvailableTransition, error) {
	transitions := buildAvailableTransitions(def, activityID)
	if len(transitions) == 0 {
		return transitions, nil
	}

	var snap *ticketSnapshot
	for i := range transitions {
		stepMap := def.Process.Config.Path[activityID]
		step := stepMap[transitions[i].TransitionEntityID]
		transitions[i].ActionCount = len(step.TransitionAction)

		tr := def.Transitions[transitions[i].TransitionEntityID]
		if tr == nil || len(tr.Config.Condition) == 0 {
			transitions[i].HasConditions = false
			transitions[i].Matched = true
			continue
		}

		if snap == nil && ticket != nil && s != nil && s.repo != nil {
			var err error
			if q == nil {
				q = s.repo.db
			}
			snap, err = s.loadTicketSnapshot(ctx, q, ticket)
			if err != nil {
				return nil, err
			}
		}
		hasCond, matched := evaluateTransition(tr, snap)
		transitions[i].HasConditions = hasCond
		transitions[i].Matched = matched
	}
	return transitions, nil
}

// evaluateTransition checks OTRS Condition groups against a ticket snapshot.
// Transitions with no Condition blocks always return (false, true).
func evaluateTransition(tr *Transition, snap *ticketSnapshot) (hasConditions bool, matched bool) {
	if tr == nil || len(tr.Config.Condition) == 0 {
		return false, true
	}

	groupKeys := make([]string, 0, len(tr.Config.Condition))
	for k := range tr.Config.Condition {
		groupKeys = append(groupKeys, k)
	}
	sort.Strings(groupKeys)

	// Detect flat single group shorthand: Condition: {Type: "and", Fields: {...}}
	if _, hasFields := lookupMapCI(tr.Config.Condition, "Fields"); hasFields {
		grpMatch := evaluateConditionGroup(tr.Config.Condition, snap)
		return true, grpMatch
	}

	results := make([]bool, 0, len(groupKeys))
	for _, k := range groupKeys {
		rawGrp := tr.Config.Condition[k]
		grpMap, ok := rawGrp.(map[string]any)
		if !ok || len(grpMap) == 0 {
			continue
		}
		// Supports either {Type, Fields} or direct {Type: ..., Match: ...} shorthand.
		if _, hasFields := lookupMapCI(grpMap, "Fields"); hasFields {
			results = append(results, evaluateConditionGroup(grpMap, snap))
		} else if _, hasMatch := lookupMapCI(grpMap, "Match"); hasMatch {
			results = append(results, evaluateFieldMatcher(k, grpMap, snap))
		}
	}
	if len(results) == 0 {
		// A non-empty Condition that produced no evaluable groups (malformed
		// group keys, non-map entries) must not silently disable the guard:
		// treat it as conditions present but not matched. Empty Condition
		// already returned early above.
		return true, false
	}
	return true, combineBoolResults(tr.Config.ConditionLinking, results)
}

func evaluateConditionGroup(grp map[string]any, snap *ticketSnapshot) bool {
	groupLinking := "and"
	if tRaw, ok := lookupMapCI(grp, "Type"); ok {
		groupLinking = scalarString(tRaw)
	}
	fieldsRaw, ok := lookupMapCI(grp, "Fields")
	if !ok {
		return false
	}
	fieldsMap, ok := fieldsRaw.(map[string]any)
	if !ok || len(fieldsMap) == 0 {
		return false
	}

	fieldKeys := make([]string, 0, len(fieldsMap))
	for k := range fieldsMap {
		fieldKeys = append(fieldKeys, k)
	}
	sort.Strings(fieldKeys)

	results := make([]bool, 0, len(fieldKeys))
	for _, fk := range fieldKeys {
		matcherMap, ok := fieldsMap[fk].(map[string]any)
		if !ok {
			results = append(results, false)
			continue
		}
		results = append(results, evaluateFieldMatcher(fk, matcherMap, snap))
	}
	return combineBoolResults(groupLinking, results)
}

func evaluateFieldMatcher(fieldKey string, matcher map[string]any, snap *ticketSnapshot) bool {
	matchType := "String"
	if tRaw, ok := lookupMapCI(matcher, "Type"); ok && scalarString(tRaw) != "" {
		matchType = scalarString(tRaw)
	}
	var expected string
	if mRaw, ok := lookupMapCI(matcher, "Match"); ok {
		expected = scalarString(mRaw)
	}

	candidates := snap.get(fieldKey)
	op := strings.ToLower(strings.TrimSpace(matchType))

	switch op {
	case "empty":
		return len(candidates) == 0
	case "notempty":
		return len(candidates) > 0
	case "notstring":
		if len(candidates) == 0 {
			return expected != ""
		}
		for _, c := range candidates {
			if strings.EqualFold(c, expected) {
				return false
			}
		}
		return true
	case "in":
		allowed := strings.Split(expected, ",")
		for _, item := range allowed {
			target := strings.TrimSpace(item)
			for _, c := range candidates {
				if strings.EqualFold(c, target) {
					return true
				}
			}
		}
		return false
	case "contains":
		needle := strings.ToLower(expected)
		if needle == "" {
			return false
		}
		for _, c := range candidates {
			if strings.Contains(strings.ToLower(c), needle) {
				return true
			}
		}
		return false
	case "regexp", "regex":
		for _, c := range candidates {
			if checkRegExWithTimeout(expected, c, "mismatch") == nil {
				return true
			}
		}
		return false
	case "numericeq", "numericgt", "numericgte", "numericlt", "numericlte":
		expNum, err := strconv.ParseFloat(expected, 64)
		if err != nil {
			return false
		}
		for _, c := range candidates {
			actualNum, numErr := strconv.ParseFloat(c, 64)
			if numErr != nil {
				continue
			}
			switch op {
			case "numericeq":
				if actualNum == expNum {
					return true
				}
			case "numericgt":
				if actualNum > expNum {
					return true
				}
			case "numericgte":
				if actualNum >= expNum {
					return true
				}
			case "numericlt":
				if actualNum < expNum {
					return true
				}
			case "numericlte":
				if actualNum <= expNum {
					return true
				}
			}
		}
		return false
	default: // "string" or OTRS default exact match
		// Absent (no candidate values) is not the same as a present empty
		// value: a String matcher never matches an absent field, even when
		// the expected value is empty. Use the "empty" operator for that.
		for _, c := range candidates {
			if strings.EqualFold(c, expected) {
				return true
			}
		}
		return false
	}
}

func combineBoolResults(linking string, results []bool) bool {
	if len(results) == 0 {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(linking)) {
	case "or":
		for _, r := range results {
			if r {
				return true
			}
		}
		return false
	case "xor":
		trues := 0
		for _, r := range results {
			if r {
				trues++
			}
		}
		return trues == 1
	default: // "and"
		for _, r := range results {
			if !r {
				return false
			}
		}
		return true
	}
}

// EvaluateAndAdvance evaluates outgoing conditional transitions for an enrolled ticket
// and executes the first matched conditional transition (if any).
func (s *Service) EvaluateAndAdvance(ctx context.Context, ticketID int, userID int) (*EvaluateResult, error) {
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

	processID, currentActID, err := s.repo.GetTicketProcessFields(ctx, ticketID)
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
	if currentActID == "" {
		currentActID = def.Process.Config.StartActivity
	}

	transitions, err := buildEvaluatedTransitions(ctx, s, def, currentActID, ticket)
	if err != nil {
		return nil, err
	}

	for _, tr := range transitions {
		if tr.HasConditions && tr.Matched {
			status, executed, stepErr := s.stepProcessInternal(ctx, ticket, def, currentActID, tr.TransitionEntityID, userID)
			if stepErr != nil {
				return nil, stepErr
			}
			return &EvaluateResult{
				Status:             status,
				Stepped:            true,
				TransitionEntityID: tr.TransitionEntityID,
				ExecutedActions:    executed,
			}, nil
		}
	}

	status, err := s.GetTicketProcessForInterface(ctx, ticketID, InterfaceAgent)
	if err != nil {
		return nil, err
	}
	return &EvaluateResult{
		Status:  status,
		Stepped: false,
	}, nil
}
