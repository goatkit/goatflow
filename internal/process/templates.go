package process

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/constants"
	"github.com/goatkit/goatflow/internal/platform/customfields"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/repository"
	"github.com/goatkit/goatflow/internal/ticketnumber"
)

var templatePlaceholderRE = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_.-]+)\s*\}\}`)

func extractTemplatePlaceholders(cfg ProcessTemplateConfig) []string {
	seen := make(map[string]struct{})
	scan := func(s string) {
		for _, m := range templatePlaceholderRE.FindAllStringSubmatch(s, -1) {
			if len(m) >= 2 && m[1] != "" {
				seen[m[1]] = struct{}{}
			}
		}
	}
	scan(cfg.Title)
	scan(cfg.Subject)
	scan(cfg.Body)
	scan(cfg.CustomerUserID)
	scan(cfg.CustomerID)
	for _, v := range cfg.DynamicFields {
		scan(v)
	}
	for _, raw := range cfg.CustomFields {
		if str, ok := raw.(string); ok {
			scan(str)
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func interpolateTemplateVars(s string, vars map[string]string) string {
	if s == "" || len(vars) == 0 {
		return s
	}
	return templatePlaceholderRE.ReplaceAllStringFunc(s, func(match string) string {
		sub := templatePlaceholderRE.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		key := sub[1]
		if v, ok := vars[key]; ok {
			return v
		}
		for k, v := range vars {
			if strings.EqualFold(strings.TrimSpace(k), key) {
				return v
			}
		}
		return match
	})
}

func generateTemplateEntityID() string {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("Template-%d", time.Now().UTC().UnixNano())
	}
	return "Template-" + hex.EncodeToString(buf)
}

// ListProcessTemplates lists process ticket templates, optionally filtered by processEntityID or valid_id=1.
func (s *Service) ListProcessTemplates(ctx context.Context, processEntityID string, validOnly bool) ([]ProcessTemplate, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("process service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.repo.ListProcessTemplates(ctx, processEntityID, validOnly)
}

// GetProcessTemplate loads a single process ticket template by entity_id.
func (s *Service) GetProcessTemplate(ctx context.Context, entityID string) (*ProcessTemplate, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("process service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.repo.GetProcessTemplate(ctx, entityID)
}

// SaveProcessTemplate creates or updates a process ticket template.
func (s *Service) SaveProcessTemplate(ctx context.Context, req ProcessTemplateUpsertRequest, userID int) (*ProcessTemplate, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("process service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if userID <= 0 {
		userID = 1
	}

	procID := strings.TrimSpace(req.ProcessEntityID)
	if procID == "" {
		return nil, fmt.Errorf("%w: process_entity_id is required", ErrInvalidProcessExport)
	}
	if _, err := s.repo.GetProcessRow(ctx, procID); err != nil {
		return nil, err
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, fmt.Errorf("%w: template name is required", ErrInvalidProcessExport)
	}

	entityID := strings.TrimSpace(req.EntityID)
	if entityID == "" {
		entityID = generateTemplateEntityID()
	}

	validID := 1
	if req.ValidID != nil {
		if *req.ValidID <= 0 {
			validID = 2
		} else {
			validID = *req.ValidID
		}
	}

	cfg := req.Config
	if strings.TrimSpace(cfg.Title) == "" && strings.TrimSpace(cfg.Subject) != "" {
		cfg.Title = strings.TrimSpace(cfg.Subject)
	}

	tmpl := &ProcessTemplate{
		EntityID:        entityID,
		ProcessEntityID: procID,
		Name:            name,
		Description:     strings.TrimSpace(req.Description),
		Config:          cfg,
		ValidID:         validID,
	}
	if err := s.repo.SaveProcessTemplate(ctx, tmpl, userID); err != nil {
		return nil, err
	}
	if err := s.repo.SetEntitySync(ctx, EntityTypeProcessTemplate, entityID, "active"); err != nil {
		return nil, err
	}
	return s.repo.GetProcessTemplate(ctx, entityID)
}

// DeleteProcessTemplate removes a process ticket template by entity_id.
func (s *Service) DeleteProcessTemplate(ctx context.Context, entityID string) error {
	if s == nil || s.repo == nil {
		return errors.New("process service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.repo.DeleteProcessTemplate(ctx, entityID)
}

// InstantiateTemplate creates a new ticket populated with template defaults, variable values,
// optional article note, dynamic/custom fields, and optionally enrolls it into the linked process.
func (s *Service) InstantiateTemplate(
	ctx context.Context,
	templateEntityID string,
	req InstantiateTemplateRequest,
	userID int,
) (result *InstantiateTemplateResult, err error) {
	if s == nil || s.repo == nil || s.ticketRepo == nil {
		return nil, errors.New("process service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if userID <= 0 {
		userID = 1
	}
	// Any failure after the ticket row is created must not leave an orphan
	// ticket behind: history, article, fields and enrolment are written
	// through separate repositories that cannot share one transaction with
	// TicketRepository.Create, so roll the created ticket back on error.
	createdTicketID := 0
	defer func() {
		if err != nil && createdTicketID > 0 {
			_ = s.rollbackInstantiatedTicket(ctx, createdTicketID)
		}
	}()

	tmpl, err := s.repo.GetProcessTemplate(ctx, templateEntityID)
	if err != nil {
		return nil, err
	}

	autoStart := true
	if tmpl.Config.AutoStart != nil {
		autoStart = *tmpl.Config.AutoStart
	}
	if req.AutoStart != nil {
		autoStart = *req.AutoStart
	}

	proc, err := s.repo.GetProcessRow(ctx, tmpl.ProcessEntityID)
	if err != nil {
		return nil, err
	}
	if autoStart && proc.StateEntityID != StateActive {
		return nil, fmt.Errorf("%w: process %s is in state %s", ErrProcessNotActive, proc.EntityID, StateLabel(proc.StateEntityID))
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = strings.TrimSpace(tmpl.Config.Title)
	}
	if title == "" {
		title = strings.TrimSpace(tmpl.Config.Subject)
	}
	if title == "" {
		title = tmpl.Name
	}
	title = interpolateTemplateVars(title, req.Variables)

	subject := strings.TrimSpace(tmpl.Config.Subject)
	if subject == "" {
		subject = title
	} else {
		subject = interpolateTemplateVars(subject, req.Variables)
	}

	body := strings.TrimSpace(req.Body)
	if body == "" {
		body = strings.TrimSpace(tmpl.Config.Body)
	}
	body = interpolateTemplateVars(body, req.Variables)

	queueID := firstPositiveInt(req.QueueID, tmpl.Config.QueueID, 1)
	priorityID := firstPositiveInt(req.PriorityID, tmpl.Config.PriorityID, 3)
	stateID := firstPositiveInt(req.StateID, tmpl.Config.StateID, 1)
	typeID := firstPositiveInt(req.TypeID, tmpl.Config.TypeID, 1)
	serviceID := firstPositiveInt(req.ServiceID, tmpl.Config.ServiceID, 0)
	slaID := firstPositiveInt(req.SLAID, tmpl.Config.SLAID, 0)
	ownerID := firstPositiveInt(req.OwnerID, tmpl.Config.OwnerID, userID)
	respID := firstPositiveInt(tmpl.Config.ResponsibleID, ownerID, userID)

	custUserID := strings.TrimSpace(req.CustomerUserID)
	if custUserID == "" {
		custUserID = strings.TrimSpace(tmpl.Config.CustomerUserID)
	}
	custUserID = interpolateTemplateVars(custUserID, req.Variables)

	custID := strings.TrimSpace(req.CustomerID)
	if custID == "" {
		custID = strings.TrimSpace(tmpl.Config.CustomerID)
	}
	custID = interpolateTemplateVars(custID, req.Variables)

	if genName, _ := repository.TicketNumberGeneratorInfo(); genName == "" {
		if gen, gErr := ticketnumber.Resolve("DateChecksum", "10", nil); gErr == nil {
			repository.SetTicketNumberGenerator(gen, ticketnumber.NewDBStore(s.repo.db, "10"))
		}
	}

	now := time.Now().UTC()
	ticket := &models.Ticket{
		Title:            title,
		QueueID:          queueID,
		TicketLockID:     1,
		TicketStateID:    stateID,
		TicketPriorityID: priorityID,
		CreateBy:         userID,
		ChangeBy:         userID,
		CreateTime:       now,
		ChangeTime:       now,
	}
	if typeID > 0 {
		v := typeID
		ticket.TypeID = &v
	}
	if serviceID > 0 {
		v := serviceID
		ticket.ServiceID = &v
	}
	if slaID > 0 {
		v := slaID
		ticket.SLAID = &v
	}
	if ownerID > 0 {
		v := ownerID
		ticket.UserID = &v
	}
	if respID > 0 {
		v := respID
		ticket.ResponsibleUserID = &v
	}
	if custUserID != "" {
		v := custUserID
		ticket.CustomerUserID = &v
	}
	if custID != "" {
		v := custID
		ticket.CustomerID = &v
	}

	if err := s.ticketRepo.Create(ticket); err != nil {
		return nil, fmt.Errorf("create ticket from template %s: %w", tmpl.EntityID, err)
	}
	createdTicketID = ticket.ID

	newTicketMsg := fmt.Sprintf("%%%%%s%%%%%d%%%%%d%%%%%d", ticket.TicketNumber, ticket.QueueID, ticket.TicketPriorityID, ticket.TicketStateID)
	if err := s.recordHistory(ctx, ticket, userID, now, "NewTicket", newTicketMsg); err != nil {
		return nil, fmt.Errorf("record new ticket history: %w", err)
	}

	var articleID int
	if body != "" {
		vis := 1
		if tmpl.Config.IsVisibleForCustomer != nil && !*tmpl.Config.IsVisibleForCustomer {
			vis = 0
		}
		channelID := constants.CommunicationChannelInternal
		switch strings.ToLower(strings.TrimSpace(tmpl.Config.CommunicationChannel)) {
		case "email":
			channelID = constants.CommunicationChannelEmail
		case "phone":
			channelID = constants.CommunicationChannelPhone
		case "chat":
			channelID = constants.CommunicationChannelChat
		}
		senderID := constants.ArticleSenderAgent
		switch strings.ToLower(strings.TrimSpace(tmpl.Config.SenderType)) {
		case "system":
			senderID = constants.ArticleSenderSystem
		case "customer":
			senderID = constants.ArticleSenderCustomer
		}
		aid, aErr := s.insertDialogArticle(ctx, s.repo.db, ticket.ID, &pendingArticleInsert{
			Subject:     subject,
			Body:        body,
			SenderID:    senderID,
			ChannelID:   channelID,
			CustomerVis: vis,
		}, userID, now)
		if aErr != nil {
			return nil, aErr
		}
		articleID = aid
	}

	mergedDF := make(map[string]string, len(tmpl.Config.DynamicFields)+len(req.DynamicFields))
	for k, v := range tmpl.Config.DynamicFields {
		mergedDF[k] = interpolateTemplateVars(v, req.Variables)
	}
	for k, v := range req.DynamicFields {
		mergedDF[k] = interpolateTemplateVars(v, req.Variables)
	}

	var appliedDF []string
	if len(mergedDF) > 0 {
		dfKeys := make([]string, 0, len(mergedDF))
		for k := range mergedDF {
			dfKeys = append(dfKeys, k)
		}
		sort.Strings(dfKeys)
		for _, rawKey := range dfKeys {
			dfName := strings.TrimPrefix(strings.TrimSpace(rawKey), "DynamicField_")
			if dfName == "" {
				continue
			}
			df, curRaw, dfErr := s.loadOTRSDynamicFieldAndValue(ctx, dfName, ticket.ID)
			if dfErr != nil {
				return nil, dfErr
			}
			if df == nil {
				return nil, fmt.Errorf("dynamic field %q not found", dfName)
			}
			prep, valErr := validateAndBuildOTRSDynamicField(df, mergedDF[rawKey], scalarString(curRaw))
			if valErr != nil {
				return nil, valErr
			}
			if err := s.writeOTRSDynamicFieldValue(ctx, s.repo.db, ticket.ID, prep); err != nil {
				return nil, err
			}
			if prep.RawText != prep.OldText {
				if err := s.recordHistory(ctx, ticket, userID, now, HistoryTypeDynamicFieldUpdate,
					formatDynamicFieldHistoryName(df.Name, prep.RawText, prep.OldText)); err != nil {
					return nil, err
				}
			}
			appliedDF = append(appliedDF, df.Name)
		}
	}

	mergedCF := make(map[string]any, len(tmpl.Config.CustomFields)+len(req.CustomFields))
	for k, v := range tmpl.Config.CustomFields {
		if str, ok := v.(string); ok {
			mergedCF[k] = interpolateTemplateVars(str, req.Variables)
		} else {
			mergedCF[k] = v
		}
	}
	for k, v := range req.CustomFields {
		if str, ok := v.(string); ok {
			mergedCF[k] = interpolateTemplateVars(str, req.Variables)
		} else {
			mergedCF[k] = v
		}
	}

	var appliedCF []string
	if len(mergedCF) > 0 {
		cfRepo := customfields.NewRepositoryWithDB(s.repo.db)
		cfKeys := make([]string, 0, len(mergedCF))
		for k := range mergedCF {
			cfKeys = append(cfKeys, k)
		}
		sort.Strings(cfKeys)
		toWrite := make(map[string]any, len(cfKeys))
		for _, rawKey := range cfKeys {
			cfName := strings.TrimPrefix(strings.TrimSpace(rawKey), "CustomField_")
			if cfName == "" {
				continue
			}
			def, cfErr := cfRepo.GetDefByEntityAndName(customfields.EntityTicket, cfName)
			if cfErr != nil {
				return nil, cfErr
			}
			if def == nil || !def.IsActive() {
				return nil, fmt.Errorf("custom field %q not found", cfName)
			}
			coerced, cErr := coerceCustomFieldValue(def, mergedCF[rawKey])
			if cErr != nil {
				return nil, cErr
			}
			if err := customfields.ValidateValue(def, coerced); err != nil {
				return nil, err
			}
			toWrite[def.Name] = coerced
			appliedCF = append(appliedCF, def.Name)
		}
		if len(toWrite) > 0 {
			if err := cfRepo.SetValues(customfields.EntityTicket, int64(ticket.ID), toWrite); err != nil {
				return nil, fmt.Errorf("save template custom fields: %w", err)
			}
		}
	}

	var status *TicketProcessStatus
	if autoStart {
		status, err = s.StartProcess(ctx, ticket.ID, tmpl.ProcessEntityID, userID)
		if err != nil {
			return nil, err
		}
	}

	return &InstantiateTemplateResult{
		TicketID:             ticket.ID,
		TicketNumber:         ticket.TicketNumber,
		Title:                title,
		ArticleID:            articleID,
		ProcessStatus:        status,
		AppliedDynamicFields: appliedDF,
		AppliedCustomFields:  appliedCF,
	}, nil
}

// rollbackInstantiatedTicket removes a ticket created by InstantiateTemplate
// together with the history, article, dynamic-field and custom-field rows
// written for it, in one transaction, when a later step fails.
func (s *Service) rollbackInstantiatedTicket(ctx context.Context, ticketID int) error {
	if s == nil || s.repo == nil || s.repo.db == nil || ticketID <= 0 {
		return nil
	}
	tx, err := s.repo.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmts := []string{
		`DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`,
		`DELETE FROM article WHERE ticket_id = ?`,
		`DELETE FROM ticket_history WHERE ticket_id = ?`,
		// object_id is a shared namespace across object types: restrict to
		// Ticket fields so a User (or other) value with the same id survives.
		`DELETE FROM dynamic_field_value WHERE object_id = ? AND field_id IN (SELECT id FROM dynamic_field WHERE LOWER(object_type) = 'ticket')`,
		`DELETE FROM ticket WHERE id = ?`,
	}
	for _, q := range stmts {
		if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(q), ticketID); err != nil {
			return fmt.Errorf("rollback instantiated ticket %d: %w", ticketID, err)
		}
	}
	// Custom-field values are optional storage; ignore a missing table.
	_, _ = tx.ExecContext(ctx, database.ConvertPlaceholders(`DELETE FROM gk_custom_field_value WHERE object_id = ? AND field_id IN (SELECT id FROM gk_custom_field_def WHERE LOWER(entity_type) = 'ticket')`), ticketID)
	return tx.Commit()
}

func firstPositiveInt(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}
