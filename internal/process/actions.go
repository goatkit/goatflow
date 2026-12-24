package process

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/constants"
	"github.com/goatkit/goatflow/internal/platform/customfields"
	"github.com/goatkit/goatflow/internal/platform/database"
)

func actionShortModule(module string) string {
	trimmed := strings.TrimSpace(module)
	if idx := strings.LastIndex(trimmed, "::"); idx >= 0 {
		return trimmed[idx+2:]
	}
	return trimmed
}

func (s *Service) executeTransitionActions(
	ctx context.Context,
	q processQuerier,
	ticket *models.Ticket,
	def *ProcessDefinition,
	actionIDs []string,
	userID int,
) ([]string, error) {
	if len(actionIDs) == 0 {
		return nil, nil
	}

	executed := make([]string, 0, len(actionIDs))
	now := time.Now().UTC()

	for _, actionID := range actionIDs {
		actionID = strings.TrimSpace(actionID)
		if actionID == "" {
			continue
		}
		ta, ok := def.TransitionActions[actionID]
		if !ok || ta == nil {
			continue
		}

		// Re-load the snapshot for every action: earlier actions mutate the
		// ticket (state, queue, owner, dynamic/custom fields), and tokens
		// such as <OTRS_TICKET_State> must resolve against the updated state,
		// not the pre-action snapshot. Reading through q (the step
		// transaction) sees the tx's own uncommitted writes.
		snap, err := s.loadTicketSnapshot(ctx, q, ticket)
		if err != nil {
			return executed, err
		}
		summary, execErr := s.executeSingleTransitionAction(ctx, q, ticket, snap, ta, userID, now)
		if execErr != nil {
			return executed, fmt.Errorf("transition action %s (%s): %w", ta.EntityID, ta.Config.Module, execErr)
		}
		if summary != "" {
			executed = append(executed, summary)
			histMsg := fmt.Sprintf("Process %q: action %q (%s)", def.Process.Name, ta.Name, summary)
			if err := s.recordHistoryWith(ctx, q, ticket, userID, now, HistoryTypeTransitionAction, histMsg); err != nil {
				return executed, fmt.Errorf("record transition action history: %w", err)
			}
		}
	}

	return executed, nil
}

func (s *Service) executeSingleTransitionAction(
	ctx context.Context,
	q processQuerier,
	ticket *models.Ticket,
	snap *ticketSnapshot,
	ta *TransitionAction,
	userID int,
	now time.Time,
) (string, error) {
	cfg := ta.Config.Config
	shortMod := actionShortModule(ta.Config.Module)

	readCfgVal := func(keys ...string) (string, bool) {
		for _, k := range keys {
			if raw, ok := lookupMapCI(cfg, k); ok {
				s := strings.TrimSpace(snap.interpolateTokens(scalarString(raw)))
				if s != "" {
					return s, true
				}
			}
		}
		return "", false
	}

	switch shortMod {
	case "TicketStateSet":
		val, ok := readCfgVal("StateID", "State")
		if !ok {
			return "", nil
		}
		id, resolved := s.resolveLookupID(ctx, q, 
			`SELECT id FROM ticket_state WHERE valid_id = 1 AND id = ?`,
			`SELECT id FROM ticket_state WHERE valid_id = 1 AND LOWER(name) = LOWER(?)`, val)
		if !resolved {
			return "", fmt.Errorf("unknown ticket state %q", val)
		}
		if err := s.ticketRepo.UpdateStatusWith(ctx, q, uint(ticket.ID), uint(id), uint(userID)); err != nil {
			return "", err
		}
		ticket.TicketStateID = id
		return "State=" + val, nil

	case "TicketQueueSet":
		val, ok := readCfgVal("QueueID", "Queue")
		if !ok {
			return "", nil
		}
		id, resolved := s.resolveLookupID(ctx, q, 
			`SELECT id FROM queue WHERE valid_id = 1 AND id = ?`,
			`SELECT id FROM queue WHERE valid_id = 1 AND LOWER(name) = LOWER(?)`, val)
		if !resolved {
			return "", fmt.Errorf("unknown queue %q", val)
		}
		if err := s.ticketRepo.UpdateQueueWith(ctx, q, uint(ticket.ID), uint(id), uint(userID)); err != nil {
			return "", err
		}
		ticket.QueueID = id
		return "Queue=" + val, nil

	case "TicketOwnerSet":
		val, ok := readCfgVal("OwnerID", "Owner", "NewUserID", "NewUser")
		if !ok {
			return "", nil
		}
		id, resolved := s.resolveLookupID(ctx, q, 
			`SELECT id FROM users WHERE valid_id = 1 AND id = ?`,
			`SELECT id FROM users WHERE valid_id = 1 AND LOWER(login) = LOWER(?)`, val)
		if !resolved {
			return "", fmt.Errorf("unknown owner user %q", val)
		}
		if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE ticket SET user_id = ?, change_time = ?, change_by = ? WHERE id = ?
		`), id, now, userID, ticket.ID); err != nil {
			return "", err
		}
		ticket.UserID = &id
		return "Owner=" + val, nil

	case "TicketResponsibleSet":
		val, ok := readCfgVal("ResponsibleID", "Responsible", "NewUserID", "NewUser")
		if !ok {
			return "", nil
		}
		id, resolved := s.resolveLookupID(ctx, q, 
			`SELECT id FROM users WHERE valid_id = 1 AND id = ?`,
			`SELECT id FROM users WHERE valid_id = 1 AND LOWER(login) = LOWER(?)`, val)
		if !resolved {
			return "", fmt.Errorf("unknown responsible user %q", val)
		}
		if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE ticket SET responsible_user_id = ?, change_time = ?, change_by = ? WHERE id = ?
		`), id, now, userID, ticket.ID); err != nil {
			return "", err
		}
		ticket.ResponsibleUserID = &id
		return "Responsible=" + val, nil

	case "TicketPrioritySet":
		val, ok := readCfgVal("PriorityID", "Priority")
		if !ok {
			return "", nil
		}
		id, resolved := s.resolveLookupID(ctx, q, 
			`SELECT id FROM ticket_priority WHERE valid_id = 1 AND id = ?`,
			`SELECT id FROM ticket_priority WHERE valid_id = 1 AND LOWER(name) = LOWER(?)`, val)
		if !resolved {
			return "", fmt.Errorf("unknown priority %q", val)
		}
		if err := s.ticketRepo.UpdatePriorityWith(ctx, q, uint(ticket.ID), uint(id), uint(userID)); err != nil {
			return "", err
		}
		ticket.TicketPriorityID = id
		return "Priority=" + val, nil

	case "TicketTypeSet":
		val, ok := readCfgVal("TypeID", "Type")
		if !ok {
			return "", nil
		}
		id, resolved := s.resolveLookupID(ctx, q, 
			`SELECT id FROM ticket_type WHERE valid_id = 1 AND id = ?`,
			`SELECT id FROM ticket_type WHERE valid_id = 1 AND LOWER(name) = LOWER(?)`, val)
		if !resolved {
			return "", fmt.Errorf("unknown type %q", val)
		}
		if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE ticket SET type_id = ?, change_time = ?, change_by = ? WHERE id = ?
		`), id, now, userID, ticket.ID); err != nil {
			return "", err
		}
		ticket.TypeID = &id
		return "Type=" + val, nil

	case "TicketTitleSet":
		val, ok := readCfgVal("Title")
		if !ok {
			return "", nil
		}
		if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE ticket SET title = ?, change_time = ?, change_by = ? WHERE id = ?
		`), val, now, userID, ticket.ID); err != nil {
			return "", err
		}
		ticket.Title = val
		return "Title updated", nil

	case "TicketServiceSet":
		val, ok := readCfgVal("ServiceID", "Service")
		if !ok {
			return "", nil
		}
		id, resolved := s.resolveLookupID(ctx, q, 
			`SELECT id FROM service WHERE valid_id = 1 AND id = ?`,
			`SELECT id FROM service WHERE valid_id = 1 AND LOWER(name) = LOWER(?)`, val)
		if !resolved {
			return "", fmt.Errorf("unknown service %q", val)
		}
		if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE ticket SET service_id = ?, change_time = ?, change_by = ? WHERE id = ?
		`), id, now, userID, ticket.ID); err != nil {
			return "", err
		}
		ticket.ServiceID = &id
		return "Service=" + val, nil

	case "TicketSLASet":
		val, ok := readCfgVal("SLAID", "SLA")
		if !ok {
			return "", nil
		}
		id, resolved := s.resolveLookupID(ctx, q, 
			`SELECT id FROM sla WHERE valid_id = 1 AND id = ?`,
			`SELECT id FROM sla WHERE valid_id = 1 AND LOWER(name) = LOWER(?)`, val)
		if !resolved {
			return "", fmt.Errorf("unknown sla %q", val)
		}
		if _, err := q.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE ticket SET sla_id = ?, change_time = ?, change_by = ? WHERE id = ?
		`), id, now, userID, ticket.ID); err != nil {
			return "", err
		}
		ticket.SLAID = &id
		return "SLA=" + val, nil

	case "DynamicFieldSet":
		if len(cfg) == 0 {
			return "", nil
		}
		keys := make([]string, 0, len(cfg))
		for k := range cfg {
			if strings.EqualFold(k, "UserID") {
				continue
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)

		updated := make([]string, 0, len(keys))
		for _, k := range keys {
			dfName := strings.TrimPrefix(k, "DynamicField_")
			df, curRaw, err := s.loadOTRSDynamicFieldAndValueWith(ctx, q, dfName, ticket.ID)
			if err != nil {
				return "", err
			}
			if df == nil {
				return "", fmt.Errorf("dynamic field %q not found", dfName)
			}
			rawVal := cfg[k]
			if sVal, ok := rawVal.(string); ok {
				rawVal = snap.interpolateTokens(sVal)
			}
			prep, valErr := validateAndBuildOTRSDynamicField(df, rawVal, scalarString(curRaw))
			if valErr != nil {
				return "", valErr
			}
			if err := s.writeOTRSDynamicFieldValue(ctx, q, ticket.ID, prep); err != nil {
				return "", err
			}
			if prep.RawText != prep.OldText {
				if err := s.recordHistoryWith(ctx, q, ticket, userID, now, HistoryTypeDynamicFieldUpdate,
					formatDynamicFieldHistoryName(df.Name, prep.RawText, prep.OldText)); err != nil {
					return "", err
				}
			}
			updated = append(updated, df.Name)
		}
		if len(updated) == 0 {
			return "", nil
		}
		return "DynamicFields=" + strings.Join(updated, ","), nil

	case "CustomFieldSet":
		if len(cfg) == 0 {
			return "", nil
		}
		keys := make([]string, 0, len(cfg))
		for k := range cfg {
			if strings.EqualFold(k, "UserID") {
				continue
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)

		toWrite := make(map[string]any, len(keys))
		updated := make([]string, 0, len(keys))
		for _, k := range keys {
			cfName := strings.TrimPrefix(k, "CustomField_")
			def, err := customfields.NewRepositoryWithDB(s.repo.db).GetDefByEntityAndNameWith(ctx, q, customfields.EntityTicket, cfName)
			if err != nil {
				return "", err
			}
			if def == nil || !def.IsActive() {
				return "", fmt.Errorf("custom field %q not found", cfName)
			}
			rawVal := cfg[k]
			if sVal, ok := rawVal.(string); ok {
				rawVal = snap.interpolateTokens(sVal)
			}
			coerced, coerceErr := coerceCustomFieldValue(def, rawVal)
			if coerceErr != nil {
				return "", coerceErr
			}
			if err := customfields.ValidateValue(def, coerced); err != nil {
				return "", err
			}
			toWrite[def.Name] = coerced
			updated = append(updated, def.Name)
		}
		if len(toWrite) > 0 {
			if err := customfields.NewRepositoryWithDB(s.repo.db).SetValuesWith(ctx, q, customfields.EntityTicket, int64(ticket.ID), toWrite); err != nil {
				return "", err
			}
			return "CustomFields=" + strings.Join(updated, ","), nil
		}
		return "", nil

	case "TicketArticleCreate":
		body, hasBody := readCfgVal("Body")
		if !hasBody {
			return "", nil
		}
		subject, hasSubj := readCfgVal("Subject")
		if !hasSubj {
			subject = ticket.Title
		}
		vis := 0
		if parseConfigBool(cfg, "IsVisibleForCustomer", false) {
			vis = 1
		}
		channelID := constants.CommunicationChannelInternal
		if chStr, hasCh := readCfgVal("CommunicationChannel"); hasCh {
			switch strings.ToLower(chStr) {
			case "email":
				channelID = constants.CommunicationChannelEmail
			case "phone":
				channelID = constants.CommunicationChannelPhone
			case "chat":
				channelID = constants.CommunicationChannelChat
			}
		}
		senderID := constants.ArticleSenderSystem
		if senderStr, hasSender := readCfgVal("SenderType"); hasSender {
			switch strings.ToLower(senderStr) {
			case "agent":
				senderID = constants.ArticleSenderAgent
			case "customer":
				senderID = constants.ArticleSenderCustomer
			}
		}
		aid, err := s.insertDialogArticle(ctx, q, ticket.ID, &pendingArticleInsert{
			Subject:     subject,
			Body:        body,
			SenderID:    senderID,
			ChannelID:   channelID,
			CustomerVis: vis,
		}, userID, now)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Article #%d", aid), nil

	default:
		return "", fmt.Errorf("unknown transition action module %q", ta.Config.Module)
	}
}
