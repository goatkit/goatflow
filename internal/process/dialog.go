package process

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/constants"
	"github.com/goatkit/goatflow/internal/platform/customfields"
	"github.com/goatkit/goatflow/internal/platform/database"
)

const dialogRegexTimeout = 100 * time.Millisecond

type parsedDialogField struct {
	Key              string
	Display          int
	HasDisplay       bool
	DefaultValue     string
	DescriptionShort string
	DescriptionLong  string
	Config           map[string]any
}

type otrsDynamicFieldDef struct {
	ID         int
	Name       string
	Label      string
	FieldType  string
	ObjectType string
	ValidID    int
	Config     otrsDynamicFieldConfig
}

type otrsDynamicFieldConfig struct {
	DefaultValue   string            `yaml:"DefaultValue,omitempty" json:"DefaultValue,omitempty"`
	MaxLength      int               `yaml:"MaxLength,omitempty" json:"MaxLength,omitempty"`
	RegExList      []otrsRegExRule   `yaml:"RegExList,omitempty" json:"RegExList,omitempty"`
	PossibleValues map[string]string `yaml:"PossibleValues,omitempty" json:"PossibleValues,omitempty"`
}

type otrsRegExRule struct {
	Value        string `yaml:"Value" json:"Value"`
	ErrorMessage string `yaml:"ErrorMessage" json:"ErrorMessage"`
}

type pendingArticleInsert struct {
	Subject     string
	Body        string
	SenderID    int
	ChannelID   int
	CustomerVis int
	FromAddr    string
}

type preparedDynamicFieldWrite struct {
	Field   otrsDynamicFieldDef
	RawText string
	BoolInt *int64
	DateVal *time.Time
	OldText string
}

type preparedTicketUpdates struct {
	Title         *string
	QueueID       *int
	StateID       *int
	PriorityID    *int
	TypeID        *int
	ServiceID     *int
	SLAID         *int
	OwnerID       *int
	ResponsibleID *int
	Article       *pendingArticleInsert
	DynamicFields []preparedDynamicFieldWrite
	CustomFields  map[string]any
	UpdatedKeys   []string
}

func normalizeInterface(iface string) string {
	switch strings.ToLower(strings.TrimSpace(iface)) {
	case "customer", "customerinterface":
		return InterfaceCustomer
	default:
		return InterfaceAgent
	}
}

func dialogAllowedForInterface(dlg *ActivityDialog, iface string) bool {
	if dlg == nil {
		return false
	}
	if len(dlg.Config.Interface) == 0 {
		return iface == InterfaceAgent
	}
	for _, allowed := range dlg.Config.Interface {
		if normalizeInterface(allowed) == iface {
			return true
		}
	}
	return false
}

func buildAvailableDialogs(def *ProcessDefinition, activityID, iface string) []DialogSummary {
	if def == nil {
		return nil
	}
	act, ok := def.Activities[activityID]
	if !ok || act == nil {
		return nil
	}
	var out []DialogSummary
	seen := make(map[string]struct{})
	for _, did := range act.Config.ActivityDialog {
		did = strings.TrimSpace(did)
		if did == "" {
			continue
		}
		if _, dup := seen[did]; dup {
			continue
		}
		seen[did] = struct{}{}
		dlg, ok := def.ActivityDialogs[did]
		if !ok || dlg == nil || !dialogAllowedForInterface(dlg, iface) {
			continue
		}
		out = append(out, DialogSummary{
			EntityID:         dlg.EntityID,
			Name:             dlg.Name,
			DescriptionShort: dlg.Config.DescriptionShort,
			DescriptionLong:  dlg.Config.DescriptionLong,
			SubmitAdviceText: dlg.Config.SubmitAdviceText,
			SubmitButtonText: dlg.Config.SubmitButtonText,
			Interface:        append([]string(nil), dlg.Config.Interface...),
			FieldCount:       len(dlg.Config.Fields),
		})
	}
	return out
}

func isCustomerDisallowedField(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "queue", "owner", "responsible", "sla", "lock":
		return true
	default:
		return false
	}
}

// GetActivityDialog builds a renderable dialog specification with options and current ticket values.
// It enforces dialog RequiredLock/Permission only where identity is known
// (see GetActivityDialogForUser); use the ForUser variant for callers that
// know the acting user.
func (s *Service) GetActivityDialog(ctx context.Context, ticketID int, dialogEntityID string, iface string) (*DialogSpec, error) {
	return s.GetActivityDialogForUser(ctx, ticketID, dialogEntityID, iface, 0)
}

// GetActivityDialogForUser is GetActivityDialog with the acting user ID,
// used to enforce RequiredLock (ticket locked by this user) and Permission.
func (s *Service) GetActivityDialogForUser(ctx context.Context, ticketID int, dialogEntityID string, iface string, userID int) (*DialogSpec, error) {
	if s == nil || s.repo == nil || s.ticketRepo == nil {
		return nil, errors.New("process service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ticketID <= 0 {
		return nil, ErrTicketNotFound
	}
	iface = normalizeInterface(iface)

	ticket, def, actID, dlg, err := s.loadEnrolledDialogForUser(ctx, ticketID, dialogEntityID, iface, userID)
	if err != nil {
		return nil, err
	}

	transitions, err := buildEvaluatedTransitions(ctx, s, def, actID, ticket)
	if err != nil {
		return nil, err
	}
	entries := orderedDialogFields(dlg)
	spec := &DialogSpec{
		TicketID:             ticket.ID,
		ProcessEntityID:      def.Process.EntityID,
		ProcessName:          def.Process.Name,
		ActivityEntityID:     actID,
		ActivityName:         activityDisplayName(def, actID),
		DialogEntityID:       dlg.EntityID,
		DialogName:           dlg.Name,
		DescriptionShort:     dlg.Config.DescriptionShort,
		DescriptionLong:      dlg.Config.DescriptionLong,
		SubmitAdviceText:     dlg.Config.SubmitAdviceText,
		SubmitButtonText:     dlg.Config.SubmitButtonText,
		Interface:            iface,
		Fields:               make([]DialogFieldSpec, 0, len(entries)),
		AvailableTransitions: transitions,
	}
	for _, tr := range transitions {
		if tr.HasConditions && tr.Matched {
			spec.AutoAdvanceTransitionID = tr.TransitionEntityID
			break
		}
	}
	if spec.AutoAdvanceTransitionID == "" && len(spec.AvailableTransitions) == 1 && !spec.AvailableTransitions[0].HasConditions {
		spec.AutoAdvanceTransitionID = spec.AvailableTransitions[0].TransitionEntityID
	}

	cfRepo := customfields.NewRepositoryWithDB(s.repo.db)
	for _, entry := range entries {
		if iface == InterfaceCustomer && isCustomerDisallowedField(entry.Key) {
			continue
		}
		fieldSpec, ok, buildErr := s.buildDialogFieldSpec(ctx, ticket, cfRepo, entry, iface)
		if buildErr != nil {
			return nil, buildErr
		}
		if ok {
			spec.Fields = append(spec.Fields, fieldSpec)
		}
	}

	return spec, nil
}

// SubmitActivityDialog validates and applies an activity dialog submission,
// records ticket history, and optionally advances along an outgoing transition.
func (s *Service) SubmitActivityDialog(ctx context.Context, req DialogSubmitRequest) (*DialogSubmitResult, error) {
	if s == nil || s.repo == nil || s.ticketRepo == nil {
		return nil, errors.New("process service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if req.TicketID <= 0 {
		return nil, ErrTicketNotFound
	}
	iface := normalizeInterface(req.Interface)
	userID := req.ActorUserID
	if userID <= 0 {
		userID = 1
	}

	ticket, def, actID, dlg, err := s.loadEnrolledDialogForUser(ctx, req.TicketID, req.DialogEntityID, iface, userID)
	if err != nil {
		return nil, err
	}

	outgoing := buildAvailableTransitions(def, actID)
	chosenTransID := strings.TrimSpace(req.TransitionEntityID)
	if chosenTransID != "" {
		found := false
		for _, tr := range outgoing {
			if tr.TransitionEntityID == chosenTransID {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("%w: %s from activity %s", ErrInvalidTransition, chosenTransID, actID)
		}
	}

	fieldErrors := make(map[string]string)
	if iface == InterfaceCustomer {
		for k := range req.Values {
			if isCustomerDisallowedField(k) {
				fieldErrors[k] = "field is not editable in customer portal"
			}
		}
		if len(fieldErrors) > 0 {
			return nil, fmt.Errorf("%w: agent-only fields cannot be submitted on customer portal", ErrDialogForbidden)
		}
	}

	cfRepo := customfields.NewRepositoryWithDB(s.repo.db)
	entries := orderedDialogFields(dlg)
	updates := &preparedTicketUpdates{
		CustomFields: make(map[string]any),
	}

	for _, entry := range entries {
		if iface == InterfaceCustomer && isCustomerDisallowedField(entry.Key) {
			continue
		}
		s.validateAndPrepareField(ctx, ticket, cfRepo, entry, req, iface, updates, fieldErrors)
	}

	if len(fieldErrors) > 0 {
		return nil, &DialogValidationError{FieldErrors: fieldErrors}
	}

	// Field/article/history/step writes share one transaction: a failure
	// anywhere (including a rejected transition action in the step) rolls
	// the whole submission back instead of leaving partial updates behind.
	tx, err := s.repo.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	articleID, err := s.applyPreparedDialogUpdates(ctx, tx, ticket, cfRepo, updates, userID)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	for _, df := range updates.DynamicFields {
		if df.RawText != df.OldText {
			if err := s.recordHistoryWith(ctx, tx, ticket, userID, now, HistoryTypeDynamicFieldUpdate,
				formatDynamicFieldHistoryName(df.Field.Name, df.RawText, df.OldText)); err != nil {
				return nil, fmt.Errorf("record dynamic field history: %w", err)
			}
		}
	}

	msg := fmt.Sprintf("Process %q: submitted dialog %q", def.Process.Name, dlg.Name)
	if len(updates.UpdatedKeys) > 0 {
		msg = fmt.Sprintf("%s (%s)", msg, strings.Join(updates.UpdatedKeys, ", "))
	}
	if err := s.recordHistoryWith(ctx, tx, ticket, userID, now, HistoryTypeDialogSubmit, msg); err != nil {
		return nil, fmt.Errorf("record dialog submit history: %w", err)
	}

	stepped := false
	if chosenTransID == "" && (req.Advance == nil || *req.Advance) {
		evaluated, evalErr := buildEvaluatedTransitionsWith(ctx, s, def, actID, ticket, tx)
		if evalErr != nil {
			return nil, evalErr
		}
		for _, tr := range evaluated {
			if tr.HasConditions && tr.Matched {
				chosenTransID = tr.TransitionEntityID
				break
			}
		}
		if chosenTransID == "" && len(evaluated) == 1 && !evaluated[0].HasConditions {
			chosenTransID = evaluated[0].TransitionEntityID
		}
	}
	if chosenTransID != "" {
		if _, err := s.stepProcessInTx(ctx, tx, ticket, def, actID, chosenTransID, userID); err != nil {
			return nil, err
		}
		stepped = true
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if stepped {
		if err := s.rebuildStepEscalationIndex(ctx, ticket, userID); err != nil {
			return nil, err
		}
	}
	nextStatus, err := s.GetTicketProcessForInterface(ctx, ticket.ID, iface)
	if err != nil {
		return nil, err
	}

	return &DialogSubmitResult{
		Status:             nextStatus,
		DialogEntityID:     dlg.EntityID,
		DialogName:         dlg.Name,
		Stepped:            stepped,
		TransitionEntityID: chosenTransID,
		ArticleID:          articleID,
		UpdatedFields:      updates.UpdatedKeys,
	}, nil
}

func (s *Service) loadEnrolledDialog(
	ctx context.Context,
	ticketID int,
	dialogEntityID string,
	iface string,
) (*models.Ticket, *ProcessDefinition, string, *ActivityDialog, error) {
	return s.loadEnrolledDialogForUser(ctx, ticketID, dialogEntityID, iface, 0)
}

func (s *Service) loadEnrolledDialogForUser(
	ctx context.Context,
	ticketID int,
	dialogEntityID string,
	iface string,
	userID int,
) (*models.Ticket, *ProcessDefinition, string, *ActivityDialog, error) {
	ticket, err := s.ticketRepo.GetByID(uint(ticketID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, "", nil, ErrTicketNotFound
		}
		return nil, nil, "", nil, fmt.Errorf("load ticket %d: %w", ticketID, err)
	}

	processID, actID, err := s.repo.GetTicketProcessFields(ctx, ticketID)
	if err != nil {
		return nil, nil, "", nil, err
	}
	if processID == "" {
		return nil, nil, "", nil, ErrTicketNotInProcess
	}

	def, err := s.repo.LoadProcess(ctx, processID)
	if err != nil {
		return nil, nil, "", nil, err
	}
	if def.Process.StateEntityID != StateActive && def.Process.StateEntityID != StateFadeAway {
		return nil, nil, "", nil, fmt.Errorf("%w: process %s is in state %s", ErrProcessInactive, def.Process.EntityID, StateLabel(def.Process.StateEntityID))
	}

	if actID == "" {
		actID = def.Process.Config.StartActivity
	}

	dialogEntityID = strings.TrimSpace(dialogEntityID)
	act, ok := def.Activities[actID]
	if !ok || act == nil {
		return nil, nil, "", nil, ErrDialogNotFound
	}

	attached := false
	for _, id := range act.Config.ActivityDialog {
		if strings.TrimSpace(id) == dialogEntityID {
			attached = true
			break
		}
	}
	if !attached {
		return nil, nil, "", nil, fmt.Errorf("%w: %s is not attached to activity %s", ErrDialogNotFound, dialogEntityID, actID)
	}

	dlg, ok := def.ActivityDialogs[dialogEntityID]
	if !ok || dlg == nil {
		return nil, nil, "", nil, fmt.Errorf("%w: %s", ErrDialogNotFound, dialogEntityID)
	}
	if !dialogAllowedForInterface(dlg, iface) {
		return nil, nil, "", nil, fmt.Errorf("%w: %s does not allow %s", ErrDialogForbidden, dialogEntityID, iface)
	}
	if err := s.enforceDialogAccess(ctx, ticket, dlg, iface, userID); err != nil {
		return nil, nil, "", nil, err
	}
	return ticket, def, actID, dlg, nil
}

// enforceDialogAccess checks the dialog's RequiredLock and Permission
// settings against the ticket and acting user.
//
//   - RequiredLock != 0 requires the ticket to be locked; when the acting
//     user is known, the lock holder (ticket.user_id, set by LockTicket)
//     must be that user. With an unknown actor only lock presence is checked.
//   - Permission: empty means unrestricted. "admin" requires membership of
//     the admin group, "agent"/"customer" require the matching interface
//     with a known user, and any other value is a permission_key the user
//     must hold in some group (group_user). Unknown actors fail closed.
func (s *Service) enforceDialogAccess(ctx context.Context, ticket *models.Ticket, dlg *ActivityDialog, iface string, userID int) error {
	if ticket == nil || dlg == nil {
		return ErrDialogNotFound
	}
	if int(dlg.Config.RequiredLock) != 0 {
		if ticket.TicketLockID == models.TicketUnlocked {
			return fmt.Errorf("%w: dialog %s requires a locked ticket", ErrDialogForbidden, dlg.EntityID)
		}
		// Customer submissions are attributed to the system user, not the
		// lock holder, so for the customer interface RequiredLock means
		// only that the ticket is locked by anyone.
		if iface != InterfaceCustomer && userID > 0 && (ticket.UserID == nil || *ticket.UserID != userID) {
			return fmt.Errorf("%w: dialog %s requires the ticket to be locked by user %d", ErrDialogForbidden, dlg.EntityID, userID)
		}
	}
	perm := strings.TrimSpace(dlg.Config.Permission)
	if perm == "" {
		return nil
	}
	switch strings.ToLower(perm) {
	case "admin":
		if userID <= 0 || !s.userInGroup(ctx, userID, "admin") {
			return fmt.Errorf("%w: dialog %s requires admin permission", ErrDialogForbidden, dlg.EntityID)
		}
		return nil
	case "agent":
		if iface != InterfaceAgent || userID <= 0 || !s.userExists(ctx, userID) {
			return fmt.Errorf("%w: dialog %s requires agent permission", ErrDialogForbidden, dlg.EntityID)
		}
		return nil
	case "customer":
		if iface != InterfaceCustomer {
			return fmt.Errorf("%w: dialog %s requires customer permission", ErrDialogForbidden, dlg.EntityID)
		}
		return nil
	default:
		if userID <= 0 || !s.userHasPermissionKey(ctx, userID, perm) {
			return fmt.Errorf("%w: dialog %s requires permission %q", ErrDialogForbidden, dlg.EntityID, perm)
		}
		return nil
	}
}

func (s *Service) userExists(ctx context.Context, userID int) bool {
	var count int
	err := s.repo.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT COUNT(*) FROM users WHERE id = ? AND valid_id = 1
	`), userID).Scan(&count)
	return err == nil && count > 0
}

func (s *Service) userInGroup(ctx context.Context, userID int, groupName string) bool {
	var count int
	err := s.repo.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT COUNT(*) FROM group_user gu
		JOIN groups g ON g.id = gu.group_id
		WHERE gu.user_id = ? AND LOWER(g.name) = LOWER(?)
	`), userID, groupName).Scan(&count)
	return err == nil && count > 0
}

func (s *Service) userHasPermissionKey(ctx context.Context, userID int, permissionKey string) bool {
	var count int
	err := s.repo.db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT COUNT(*) FROM group_user
		WHERE user_id = ? AND LOWER(permission_key) = LOWER(?)
	`), userID, permissionKey).Scan(&count)
	return err == nil && count > 0
}

func orderedDialogFields(dlg *ActivityDialog) []parsedDialogField {
	if dlg == nil || len(dlg.Config.Fields) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(dlg.Config.Fields))
	orderedKeys := make([]string, 0, len(dlg.Config.Fields))

	for _, k := range dlg.Config.FieldOrder {
		k = strings.TrimSpace(k)
		if _, exists := dlg.Config.Fields[k]; exists {
			if _, dup := seen[k]; !dup {
				seen[k] = struct{}{}
				orderedKeys = append(orderedKeys, k)
			}
		}
	}

	remaining := make([]string, 0, len(dlg.Config.Fields))
	for k := range dlg.Config.Fields {
		if _, dup := seen[k]; !dup {
			remaining = append(remaining, k)
		}
	}
	sort.Strings(remaining)
	orderedKeys = append(orderedKeys, remaining...)

	out := make([]parsedDialogField, 0, len(orderedKeys))
	for _, k := range orderedKeys {
		out = append(out, parseDialogFieldEntry(k, dlg.Config.Fields[k]))
	}
	return out
}

func parseDialogFieldEntry(key string, raw any) parsedDialogField {
	out := parsedDialogField{
		Key:     key,
		Display: DisplayOptional,
	}
	m, ok := raw.(map[string]any)
	if !ok || m == nil {
		return out
	}

	if dv, exists := lookupMapCI(m, "Display"); exists {
		out.Display, out.HasDisplay = parseDisplayInt(dv)
	}
	if defVal, exists := lookupMapCI(m, "DefaultValue"); exists {
		out.DefaultValue = scalarString(defVal)
	}
	if ds, exists := lookupMapCI(m, "DescriptionShort"); exists {
		out.DescriptionShort = scalarString(ds)
	}
	if dl, exists := lookupMapCI(m, "DescriptionLong"); exists {
		out.DescriptionLong = scalarString(dl)
	}
	if cfgRaw, exists := lookupMapCI(m, "Config"); exists {
		if cfgMap, ok := cfgRaw.(map[string]any); ok {
			out.Config = cfgMap
		}
	}
	return out
}

func lookupMapCI(m map[string]any, key string) (any, bool) {
	if v, ok := m[key]; ok {
		return v, true
	}
	lower := strings.ToLower(key)
	for k, v := range m {
		if strings.ToLower(k) == lower {
			return v, true
		}
	}
	return nil, false
}

func parseDisplayInt(v any) (int, bool) {
	switch tv := v.(type) {
	case int:
		return tv, true
	case int64:
		return int(tv), true
	case float64:
		return int(tv), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(tv))
		if err == nil {
			return n, true
		}
	}
	return DisplayOptional, false
}

func scalarString(v any) string {
	if v == nil {
		return ""
	}
	switch tv := v.(type) {
	case string:
		return strings.TrimSpace(tv)
	case bool:
		if tv {
			return "1"
		}
		return "0"
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", tv))
	}
}

func (s *Service) buildDialogFieldSpec(
	ctx context.Context,
	ticket *models.Ticket,
	cfRepo *customfields.Repository,
	entry parsedDialogField,
	iface string,
) (DialogFieldSpec, bool, error) {
	base := DialogFieldSpec{
		Key:          entry.Key,
		Display:      entry.Display,
		Required:     entry.Display == DisplayRequired,
		Hidden:       entry.Display == DisplayHidden,
		DefaultValue: entry.DefaultValue,
		Description:  firstNonEmpty(entry.DescriptionLong, entry.DescriptionShort),
		Config:       entry.Config,
	}

	if strings.HasPrefix(entry.Key, "DynamicField_") {
		dfName := strings.TrimPrefix(entry.Key, "DynamicField_")
		df, val, err := s.loadOTRSDynamicFieldAndValue(ctx, dfName, ticket.ID)
		if err != nil {
			return DialogFieldSpec{}, false, err
		}
		if df == nil {
			return DialogFieldSpec{}, false, nil
		}
		base.Kind = "dynamic_field"
		base.FieldName = df.Name
		base.Label = firstNonEmpty(entry.DescriptionShort, df.Label)
		base.InputType = mapOTRSDynamicFieldInputType(df.FieldType)
		if entry.DefaultValue == "" {
			base.DefaultValue = df.Config.DefaultValue
		}
		if val != nil && val != "" {
			base.Value = val
		} else if base.DefaultValue != "" {
			base.Value = base.DefaultValue
		}
		if len(df.Config.PossibleValues) > 0 {
			keys := make([]string, 0, len(df.Config.PossibleValues))
			for k := range df.Config.PossibleValues {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			opts := make([]DialogFieldOption, 0, len(keys))
			for _, k := range keys {
				opts = append(opts, DialogFieldOption{Value: k, Label: df.Config.PossibleValues[k]})
			}
			base.Options = opts
		}
		return base, true, nil
	}

	if strings.HasPrefix(entry.Key, "CustomField_") {
		cfName := strings.TrimPrefix(entry.Key, "CustomField_")
		def, err := cfRepo.GetDefByEntityAndName(customfields.EntityTicket, cfName)
		if err != nil || def == nil || !def.IsActive() {
			return DialogFieldSpec{}, false, err
		}
		base.Kind = "custom_field"
		base.FieldName = def.Name
		base.Label = firstNonEmpty(entry.DescriptionShort, def.Label)
		base.Required = base.Required || def.Required
		base.InputType = mapCustomFieldInputType(def.FieldType)
		if base.Description == "" && def.Description != nil {
			base.Description = *def.Description
		}

		vals, err := cfRepo.GetValues(customfields.EntityTicket, int64(ticket.ID), []string{def.Name})
		if err == nil {
			if curVal, exists := vals[def.Name]; exists && curVal != nil {
				base.Value = curVal
			} else if base.DefaultValue != "" {
				base.Value = base.DefaultValue
			}
		}

		if cfg, cfgErr := def.ParsedConfig(); cfgErr == nil && cfg != nil && len(cfg.Options) > 0 {
			opts := make([]DialogFieldOption, 0, len(cfg.Options))
			for _, opt := range cfg.Options {
				opts = append(opts, DialogFieldOption{Value: opt.Value, Label: opt.Label})
			}
			base.Options = opts
		}
		return base, true, nil
	}

	base.Kind = "ticket_field"
	base.FieldName = entry.Key

	switch entry.Key {
	case "Title":
		base.Label = firstNonEmpty(entry.DescriptionShort, "Title")
		base.InputType = "text"
		base.Value = firstNonEmpty(ticket.Title, entry.DefaultValue)
	case "Queue":
		base.Label = firstNonEmpty(entry.DescriptionShort, "Queue")
		base.InputType = "select"
		base.Value = strconv.Itoa(ticket.QueueID)
		base.Options, _ = s.queryIDNameOptions(ctx, `SELECT id, name FROM queue WHERE valid_id = 1 ORDER BY name`)
	case "State":
		base.Label = firstNonEmpty(entry.DescriptionShort, "State")
		base.InputType = "select"
		base.Value = strconv.Itoa(ticket.TicketStateID)
		base.Options, _ = s.queryIDNameOptions(ctx, `SELECT id, name FROM ticket_state WHERE valid_id = 1 ORDER BY name`)
	case "Priority":
		base.Label = firstNonEmpty(entry.DescriptionShort, "Priority")
		base.InputType = "select"
		base.Value = strconv.Itoa(ticket.TicketPriorityID)
		base.Options, _ = s.queryIDNameOptions(ctx, `SELECT id, name FROM ticket_priority WHERE valid_id = 1 ORDER BY id`)
	case "Type":
		base.Label = firstNonEmpty(entry.DescriptionShort, "Type")
		base.InputType = "select"
		if ticket.TypeID != nil && *ticket.TypeID > 0 {
			base.Value = strconv.Itoa(*ticket.TypeID)
		}
		base.Options, _ = s.queryIDNameOptions(ctx, `SELECT id, name FROM ticket_type WHERE valid_id = 1 ORDER BY name`)
	case "Service":
		base.Label = firstNonEmpty(entry.DescriptionShort, "Service")
		base.InputType = "select"
		if ticket.ServiceID != nil && *ticket.ServiceID > 0 {
			base.Value = strconv.Itoa(*ticket.ServiceID)
		}
		base.Options, _ = s.queryIDNameOptions(ctx, `SELECT id, name FROM service WHERE valid_id = 1 ORDER BY name`)
	case "SLA":
		base.Label = firstNonEmpty(entry.DescriptionShort, "SLA")
		base.InputType = "select"
		if ticket.SLAID != nil && *ticket.SLAID > 0 {
			base.Value = strconv.Itoa(*ticket.SLAID)
		}
		base.Options, _ = s.queryIDNameOptions(ctx, `SELECT id, name FROM sla WHERE valid_id = 1 ORDER BY name`)
	case "Owner":
		base.Label = firstNonEmpty(entry.DescriptionShort, "Owner")
		base.InputType = "select"
		if ticket.UserID != nil && *ticket.UserID > 0 {
			base.Value = strconv.Itoa(*ticket.UserID)
		}
		base.Options, _ = s.queryUserOptions(ctx)
	case "Responsible":
		base.Label = firstNonEmpty(entry.DescriptionShort, "Responsible")
		base.InputType = "select"
		if ticket.ResponsibleUserID != nil && *ticket.ResponsibleUserID > 0 {
			base.Value = strconv.Itoa(*ticket.ResponsibleUserID)
		}
		base.Options, _ = s.queryUserOptions(ctx)
	case "Article":
		base.Kind = "article"
		base.FieldName = "Article"
		base.Label = firstNonEmpty(entry.DescriptionShort, "Article")
		base.InputType = "article"
		if iface == InterfaceCustomer {
			base.Config = map[string]any{"is_visible_for_customer": true, "customer_locked": true}
		} else {
			vis := parseConfigBool(entry.Config, "IsVisibleForCustomer", false)
			base.Config = map[string]any{"is_visible_for_customer": vis}
		}
	default:
		base.Label = firstNonEmpty(entry.DescriptionShort, entry.Key)
		base.InputType = "text"
		if entry.DefaultValue != "" {
			base.Value = entry.DefaultValue
		}
	}

	return base, true, nil
}

func (s *Service) validateAndPrepareField(
	ctx context.Context,
	ticket *models.Ticket,
	cfRepo *customfields.Repository,
	entry parsedDialogField,
	req DialogSubmitRequest,
	iface string,
	updates *preparedTicketUpdates,
	fieldErrors map[string]string,
) {
	submittedVal, hasSubmitted := extractSubmittedValue(req.Values, entry)

	if strings.HasPrefix(entry.Key, "DynamicField_") {
		dfName := strings.TrimPrefix(entry.Key, "DynamicField_")
		df, curRaw, err := s.loadOTRSDynamicFieldAndValue(ctx, dfName, ticket.ID)
		if err != nil || df == nil {
			if err != nil {
				fieldErrors[entry.Key] = err.Error()
			} else if entry.Display == DisplayRequired {
				fieldErrors[entry.Key] = fmt.Sprintf("dynamic field %s not found", dfName)
			}
			return
		}
		if !hasSubmitted {
			if entry.Display == DisplayHidden {
				if defVal := firstNonEmpty(entry.DefaultValue, df.Config.DefaultValue); defVal != "" {
					submittedVal = defVal
					hasSubmitted = true
				}
			}
		}
		if !hasSubmitted || isEmptyValue(submittedVal) {
			if entry.Display == DisplayRequired {
				fieldErrors[entry.Key] = fmt.Sprintf("%s is required", firstNonEmpty(entry.DescriptionShort, df.Label))
			}
			return
		}
		prep, valErr := validateAndBuildOTRSDynamicField(df, submittedVal, scalarString(curRaw))
		if valErr != nil {
			fieldErrors[entry.Key] = valErr.Error()
			return
		}
		updates.DynamicFields = append(updates.DynamicFields, prep)
		updates.UpdatedKeys = append(updates.UpdatedKeys, entry.Key)
		return
	}

	if strings.HasPrefix(entry.Key, "CustomField_") {
		cfName := strings.TrimPrefix(entry.Key, "CustomField_")
		def, err := cfRepo.GetDefByEntityAndName(customfields.EntityTicket, cfName)
		if err != nil || def == nil || !def.IsActive() {
			if entry.Display == DisplayRequired {
				fieldErrors[entry.Key] = fmt.Sprintf("custom field %s not found", cfName)
			}
			return
		}
		if !hasSubmitted && entry.Display == DisplayHidden && entry.DefaultValue != "" {
			submittedVal = entry.DefaultValue
			hasSubmitted = true
		}
		if !hasSubmitted {
			if entry.Display == DisplayRequired || def.Required {
				fieldErrors[entry.Key] = fmt.Sprintf("%s is required", firstNonEmpty(entry.DescriptionShort, def.Label))
			}
			return
		}
		coerced, coerceErr := coerceCustomFieldValue(def, submittedVal)
		if coerceErr != nil {
			fieldErrors[entry.Key] = coerceErr.Error()
			return
		}
		if coerced == nil {
			if entry.Display == DisplayRequired || def.Required {
				fieldErrors[entry.Key] = fmt.Sprintf("%s is required", firstNonEmpty(entry.DescriptionShort, def.Label))
			}
			return
		}
		if err := customfields.ValidateValue(def, coerced); err != nil {
			fieldErrors[entry.Key] = err.Error()
			return
		}
		updates.CustomFields[def.Name] = coerced
		updates.UpdatedKeys = append(updates.UpdatedKeys, entry.Key)
		return
	}

	if entry.Key == "Article" {
		subject, body, vis, hasArticle := extractArticleInput(req.Values, entry, iface)
		if !hasArticle || strings.TrimSpace(body) == "" {
			if entry.Display == DisplayRequired {
				fieldErrors[entry.Key] = "Article message body is required"
			}
			return
		}
		if strings.TrimSpace(subject) == "" {
			subject = ticket.Title
		}
		channelID := constants.CommunicationChannelInternal
		senderID := constants.ArticleSenderAgent
		fromAddr := ""
		if iface == InterfaceCustomer {
			channelID = constants.CommunicationChannelEmail
			senderID = constants.ArticleSenderCustomer
			vis = 1
			fromAddr = firstNonEmpty(req.CustomerEmail, req.CustomerLogin)
		} else {
			ch := strings.ToLower(scalarString(entry.Config["CommunicationChannel"]))
			switch ch {
			case "email":
				channelID = constants.CommunicationChannelEmail
			case "phone":
				channelID = constants.CommunicationChannelPhone
			case "chat":
				channelID = constants.CommunicationChannelChat
			default:
				channelID = constants.CommunicationChannelInternal
			}
		}
		updates.Article = &pendingArticleInsert{
			Subject:     subject,
			Body:        body,
			SenderID:    senderID,
			ChannelID:   channelID,
			CustomerVis: vis,
			FromAddr:    fromAddr,
		}
		updates.UpdatedKeys = append(updates.UpdatedKeys, "Article")
		return
	}

	// Standard ticket fields.
	if !hasSubmitted {
		if entry.Display == DisplayHidden && entry.DefaultValue != "" {
			submittedVal = entry.DefaultValue
			hasSubmitted = true
		}
	}
	if !hasSubmitted || isEmptyValue(submittedVal) {
		if entry.Display == DisplayRequired {
			fieldErrors[entry.Key] = fmt.Sprintf("%s is required", firstNonEmpty(entry.DescriptionShort, entry.Key))
		}
		return
	}

	valStr := scalarString(submittedVal)
	switch entry.Key {
	case "Title":
		updates.Title = &valStr
		updates.UpdatedKeys = append(updates.UpdatedKeys, "Title")
	case "Queue":
		id, ok := s.resolveLookupID(ctx, s.repo.db, `SELECT id FROM queue WHERE valid_id = 1 AND id = ?`, `SELECT id FROM queue WHERE valid_id = 1 AND LOWER(name) = LOWER(?)`, valStr)
		if !ok {
			fieldErrors[entry.Key] = fmt.Sprintf("invalid queue %q", valStr)
			return
		}
		updates.QueueID = &id
		updates.UpdatedKeys = append(updates.UpdatedKeys, "Queue")
	case "State":
		id, ok := s.resolveLookupID(ctx, s.repo.db, `SELECT id FROM ticket_state WHERE valid_id = 1 AND id = ?`, `SELECT id FROM ticket_state WHERE valid_id = 1 AND LOWER(name) = LOWER(?)`, valStr)
		if !ok {
			fieldErrors[entry.Key] = fmt.Sprintf("invalid state %q", valStr)
			return
		}
		updates.StateID = &id
		updates.UpdatedKeys = append(updates.UpdatedKeys, "State")
	case "Priority":
		id, ok := s.resolveLookupID(ctx, s.repo.db, `SELECT id FROM ticket_priority WHERE valid_id = 1 AND id = ?`, `SELECT id FROM ticket_priority WHERE valid_id = 1 AND LOWER(name) = LOWER(?)`, valStr)
		if !ok {
			fieldErrors[entry.Key] = fmt.Sprintf("invalid priority %q", valStr)
			return
		}
		updates.PriorityID = &id
		updates.UpdatedKeys = append(updates.UpdatedKeys, "Priority")
	case "Type":
		id, ok := s.resolveLookupID(ctx, s.repo.db, `SELECT id FROM ticket_type WHERE valid_id = 1 AND id = ?`, `SELECT id FROM ticket_type WHERE valid_id = 1 AND LOWER(name) = LOWER(?)`, valStr)
		if !ok {
			fieldErrors[entry.Key] = fmt.Sprintf("invalid type %q", valStr)
			return
		}
		updates.TypeID = &id
		updates.UpdatedKeys = append(updates.UpdatedKeys, "Type")
	case "Service":
		id, ok := s.resolveLookupID(ctx, s.repo.db, `SELECT id FROM service WHERE valid_id = 1 AND id = ?`, `SELECT id FROM service WHERE valid_id = 1 AND LOWER(name) = LOWER(?)`, valStr)
		if !ok {
			fieldErrors[entry.Key] = fmt.Sprintf("invalid service %q", valStr)
			return
		}
		updates.ServiceID = &id
		updates.UpdatedKeys = append(updates.UpdatedKeys, "Service")
	case "SLA":
		id, ok := s.resolveLookupID(ctx, s.repo.db, `SELECT id FROM sla WHERE valid_id = 1 AND id = ?`, `SELECT id FROM sla WHERE valid_id = 1 AND LOWER(name) = LOWER(?)`, valStr)
		if !ok {
			fieldErrors[entry.Key] = fmt.Sprintf("invalid SLA %q", valStr)
			return
		}
		updates.SLAID = &id
		updates.UpdatedKeys = append(updates.UpdatedKeys, "SLA")
	case "Owner":
		id, ok := s.resolveLookupID(ctx, s.repo.db, `SELECT id FROM users WHERE valid_id = 1 AND id = ?`, `SELECT id FROM users WHERE valid_id = 1 AND LOWER(login) = LOWER(?)`, valStr)
		if !ok {
			fieldErrors[entry.Key] = fmt.Sprintf("invalid owner %q", valStr)
			return
		}
		updates.OwnerID = &id
		updates.UpdatedKeys = append(updates.UpdatedKeys, "Owner")
	case "Responsible":
		id, ok := s.resolveLookupID(ctx, s.repo.db, `SELECT id FROM users WHERE valid_id = 1 AND id = ?`, `SELECT id FROM users WHERE valid_id = 1 AND LOWER(login) = LOWER(?)`, valStr)
		if !ok {
			fieldErrors[entry.Key] = fmt.Sprintf("invalid responsible user %q", valStr)
			return
		}
		updates.ResponsibleID = &id
		updates.UpdatedKeys = append(updates.UpdatedKeys, "Responsible")
	}
}

// applyPreparedDialogUpdates applies validated dialog writes through tx so
// the whole submission (including history and any following step) commits
// or rolls back as one unit.
func (s *Service) applyPreparedDialogUpdates(
	ctx context.Context,
	tx *sql.Tx,
	ticket *models.Ticket,
	cfRepo *customfields.Repository,
	u *preparedTicketUpdates,
	userID int,
) (int, error) {
	now := time.Now().UTC()

	if u.Title != nil {
		if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE ticket SET title = ?, change_time = ?, change_by = ? WHERE id = ?
		`), *u.Title, now, userID, ticket.ID); err != nil {
			return 0, fmt.Errorf("update ticket title: %w", err)
		}
		ticket.Title = *u.Title
	}
	if u.QueueID != nil {
		if err := s.ticketRepo.UpdateQueueWith(ctx, tx, uint(ticket.ID), uint(*u.QueueID), uint(userID)); err != nil {
			return 0, fmt.Errorf("update ticket queue: %w", err)
		}
		ticket.QueueID = *u.QueueID
	}
	if u.StateID != nil {
		if err := s.ticketRepo.UpdateStatusWith(ctx, tx, uint(ticket.ID), uint(*u.StateID), uint(userID)); err != nil {
			return 0, fmt.Errorf("update ticket state: %w", err)
		}
		ticket.TicketStateID = *u.StateID
	}
	if u.PriorityID != nil {
		if err := s.ticketRepo.UpdatePriorityWith(ctx, tx, uint(ticket.ID), uint(*u.PriorityID), uint(userID)); err != nil {
			return 0, fmt.Errorf("update ticket priority: %w", err)
		}
		ticket.TicketPriorityID = *u.PriorityID
	}
	if u.TypeID != nil {
		if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE ticket SET type_id = ?, change_time = ?, change_by = ? WHERE id = ?
		`), *u.TypeID, now, userID, ticket.ID); err != nil {
			return 0, fmt.Errorf("update ticket type: %w", err)
		}
		ticket.TypeID = u.TypeID
	}
	if u.ServiceID != nil {
		if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE ticket SET service_id = ?, change_time = ?, change_by = ? WHERE id = ?
		`), *u.ServiceID, now, userID, ticket.ID); err != nil {
			return 0, fmt.Errorf("update ticket service: %w", err)
		}
		ticket.ServiceID = u.ServiceID
	}
	if u.SLAID != nil {
		if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE ticket SET sla_id = ?, change_time = ?, change_by = ? WHERE id = ?
		`), *u.SLAID, now, userID, ticket.ID); err != nil {
			return 0, fmt.Errorf("update ticket sla: %w", err)
		}
		ticket.SLAID = u.SLAID
	}
	if u.OwnerID != nil {
		if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE ticket SET user_id = ?, change_time = ?, change_by = ? WHERE id = ?
		`), *u.OwnerID, now, userID, ticket.ID); err != nil {
			return 0, fmt.Errorf("update ticket owner: %w", err)
		}
		ticket.UserID = u.OwnerID
	}
	if u.ResponsibleID != nil {
		if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(`
			UPDATE ticket SET responsible_user_id = ?, change_time = ?, change_by = ? WHERE id = ?
		`), *u.ResponsibleID, now, userID, ticket.ID); err != nil {
			return 0, fmt.Errorf("update ticket responsible: %w", err)
		}
		ticket.ResponsibleUserID = u.ResponsibleID
	}

	articleID := 0
	if u.Article != nil {
		aid, err := s.insertDialogArticle(ctx, tx, ticket.ID, u.Article, userID, now)
		if err != nil {
			return 0, err
		}
		articleID = aid
	}

	for _, df := range u.DynamicFields {
		if err := s.writeOTRSDynamicFieldValue(ctx, tx, ticket.ID, df); err != nil {
			return articleID, err
		}
	}

	if len(u.CustomFields) > 0 {
		if err := cfRepo.SetValuesWith(ctx, tx, customfields.EntityTicket, int64(ticket.ID), u.CustomFields); err != nil {
			return articleID, fmt.Errorf("save custom fields: %w", err)
		}
	}

	return articleID, nil
}

// insertDialogArticle inserts an article + its mime content through q. When
// q is the step transaction it joins it: the article's FK on ticket_id
// would otherwise block on the parent row lock held by the transaction.
func (s *Service) insertDialogArticle(
	ctx context.Context,
	q processQuerier,
	ticketID int,
	art *pendingArticleInsert,
	userID int,
	now time.Time,
) (int, error) {
	articleQuery := database.ConvertPlaceholders(`
		INSERT INTO article (
			ticket_id, article_sender_type_id, communication_channel_id,
			is_visible_for_customer, search_index_needs_rebuild,
			create_time, create_by, change_time, change_by
		) VALUES (?, ?, ?, ?, 1, ?, ?, ?, ?)
		RETURNING id
	`)
	var aid64 int64
	var err error
	if tx, ok := q.(*sql.Tx); ok {
		aid64, err = database.GetAdapter().InsertWithReturningTx(tx, articleQuery, ticketID, art.SenderID, art.ChannelID, art.CustomerVis, now, userID, now, userID)
	} else {
		aid64, err = database.GetAdapter().InsertWithReturning(s.repo.db, articleQuery, ticketID, art.SenderID, art.ChannelID, art.CustomerVis, now, userID, now, userID)
	}
	if err != nil {
		return 0, fmt.Errorf("insert dialog article: %w", err)
	}

	if q == nil {
		q = s.repo.db
	}
	_, err = q.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO article_data_mime (
			article_id, a_from, a_subject, a_body, a_content_type,
			incoming_time, create_time, create_by, change_time, change_by
		) VALUES (?, ?, ?, ?, 'text/plain; charset=utf-8', ?, ?, ?, ?, ?)
	`), aid64, art.FromAddr, art.Subject, art.Body, now.Unix(), now, userID, now, userID)
	if err != nil {
		return 0, fmt.Errorf("insert dialog article content: %w", err)
	}
	return int(aid64), nil
}

func (s *Service) loadOTRSDynamicFieldAndValue(ctx context.Context, name string, ticketID int) (*otrsDynamicFieldDef, any, error) {
	return s.loadOTRSDynamicFieldAndValueWith(ctx, s.repo.db, name, ticketID)
}

func (s *Service) loadOTRSDynamicFieldAndValueWith(ctx context.Context, q processQuerier, name string, ticketID int) (*otrsDynamicFieldDef, any, error) {
	if q == nil {
		q = s.repo.db
	}
	var (
		df     otrsDynamicFieldDef
		cfgRaw []byte
	)
	err := q.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT id, name, label, field_type, object_type, valid_id, config
		FROM dynamic_field
		WHERE name = ? AND valid_id = 1
	`), name).Scan(&df.ID, &df.Name, &df.Label, &df.FieldType, &df.ObjectType, &df.ValidID, &cfgRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("load dynamic field %s: %w", name, err)
	}
	if len(cfgRaw) > 0 {
		_ = UnmarshalConfig(cfgRaw, &df.Config)
	}

	var (
		valText sql.NullString
		valDate sql.NullTime
		valInt  sql.NullInt64
	)
	vErr := q.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT value_text, value_date, value_int
		FROM dynamic_field_value
		WHERE field_id = ? AND object_id = ?
		LIMIT 1
	`), df.ID, ticketID).Scan(&valText, &valDate, &valInt)
	if errors.Is(vErr, sql.ErrNoRows) {
		return &df, nil, nil
	}
	if vErr != nil {
		return nil, nil, fmt.Errorf("load dynamic field %s value: %w", name, vErr)
	}

	switch df.FieldType {
	case "Checkbox":
		if valInt.Valid {
			return &df, strconv.FormatInt(valInt.Int64, 10), nil
		}
	case "Date":
		if valDate.Valid {
			return &df, valDate.Time.Format("2006-01-02"), nil
		}
	case "DateTime":
		if valDate.Valid {
			return &df, valDate.Time.Format("2006-01-02T15:04"), nil
		}
	}
	if valText.Valid {
		if df.FieldType == "Multiselect" && strings.Contains(valText.String, "||") {
			return &df, strings.Split(valText.String, "||"), nil
		}
		return &df, valText.String, nil
	}
	return &df, nil, nil
}

func (s *Service) writeOTRSDynamicFieldValue(ctx context.Context, q processQuerier, ticketID int, df preparedDynamicFieldWrite) error {
	// Join the caller's transaction when q is a *sql.Tx so the write rolls
	// back with it; only open a new tx when q is not a tx.
	if tx, ok := q.(*sql.Tx); ok {
		return writeDynamicFieldValueOn(ctx, tx, ticketID, df)
	}
	db := s.repo.db
	if d, ok := q.(*sql.DB); ok {
		db = d
	}
	if db == nil {
		return fmt.Errorf("begin dynamic field %s write: no database", df.Field.Name)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin dynamic field %s write: %w", df.Field.Name, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := writeDynamicFieldValueOn(ctx, tx, ticketID, df); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit dynamic field %s value: %w", df.Field.Name, err)
	}
	return nil
}

func writeDynamicFieldValueOn(ctx context.Context, tx *sql.Tx, ticketID int, df preparedDynamicFieldWrite) error {
	// DELETE+INSERT must be atomic: a failed insert must not leave the
	// field with no value at all.
	if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM dynamic_field_value WHERE field_id = ? AND object_id = ?
	`), df.Field.ID, ticketID); err != nil {
		return fmt.Errorf("clear dynamic field %s value: %w", df.Field.Name, err)
	}
	var insertErr error
	switch {
	case df.DateVal != nil:
		_, insertErr = tx.ExecContext(ctx, database.ConvertPlaceholders(`
			INSERT INTO dynamic_field_value (field_id, object_id, value_date) VALUES (?, ?, ?)
		`), df.Field.ID, ticketID, *df.DateVal)
	case df.BoolInt != nil:
		_, insertErr = tx.ExecContext(ctx, database.ConvertPlaceholders(`
			INSERT INTO dynamic_field_value (field_id, object_id, value_int) VALUES (?, ?, ?)
		`), df.Field.ID, ticketID, *df.BoolInt)
	default:
		_, insertErr = tx.ExecContext(ctx, database.ConvertPlaceholders(`
			INSERT INTO dynamic_field_value (field_id, object_id, value_text) VALUES (?, ?, ?)
		`), df.Field.ID, ticketID, df.RawText)
	}
	if insertErr != nil {
		return fmt.Errorf("insert dynamic field %s value: %w", df.Field.Name, insertErr)
	}
	return nil
}

func validateAndBuildOTRSDynamicField(df *otrsDynamicFieldDef, val any, oldText string) (preparedDynamicFieldWrite, error) {
	prep := preparedDynamicFieldWrite{Field: *df, OldText: oldText}

	switch df.FieldType {
	case "Multiselect":
		items := toStringSlice(val)
		if len(df.Config.PossibleValues) > 0 {
			for _, item := range items {
				if _, ok := df.Config.PossibleValues[item]; !ok {
					return prep, fmt.Errorf("invalid option %q", item)
				}
			}
		}
		prep.RawText = strings.Join(items, "||")
		return prep, nil
	case "Checkbox":
		b := parseCheckboxBool(val)
		var iv int64
		if b {
			iv = 1
		}
		prep.BoolInt = &iv
		prep.RawText = strconv.FormatInt(iv, 10)
		return prep, nil
	case "Date":
		s := scalarString(val)
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			return prep, errors.New("must be a valid date (YYYY-MM-DD)")
		}
		prep.DateVal = &t
		prep.RawText = s
		return prep, nil
	case "DateTime":
		s := scalarString(val)
		t, err := parseFlexibleDateTime(s)
		if err != nil {
			return prep, errors.New("must be a valid date/time")
		}
		prep.DateVal = &t
		prep.RawText = t.Format("2006-01-02 15:04:05")
		return prep, nil
	case "Dropdown":
		s := scalarString(val)
		if len(df.Config.PossibleValues) > 0 {
			if _, ok := df.Config.PossibleValues[s]; !ok {
				return prep, fmt.Errorf("invalid option %q", s)
			}
		}
		prep.RawText = s
		return prep, nil
	default:
		s := scalarString(val)
		if df.Config.MaxLength > 0 && len(s) > df.Config.MaxLength {
			return prep, fmt.Errorf("must be at most %d characters", df.Config.MaxLength)
		}
		for _, rule := range df.Config.RegExList {
			if err := checkRegExWithTimeout(rule.Value, s, rule.ErrorMessage); err != nil {
				return prep, err
			}
		}
		prep.RawText = s
		return prep, nil
	}
}

func checkRegExWithTimeout(pattern, input, msg string) error {
	if pattern == "" {
		return nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return fmt.Errorf("invalid field pattern: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), dialogRegexTimeout)
	defer cancel()
	done := make(chan bool, 1)
	var matched bool
	go func() {
		matched = re.MatchString(input)
		done <- true
	}()
	select {
	case <-done:
		if !matched {
			if msg != "" {
				return errors.New(msg)
			}
			return errors.New("value does not match required format")
		}
		return nil
	case <-ctx.Done():
		return errors.New("pattern validation timed out")
	}
}

func coerceCustomFieldValue(def *customfields.FieldDef, raw any) (any, error) {
	if raw == nil {
		return nil, nil
	}
	if s, ok := raw.(string); ok {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, nil
		}
		switch def.FieldType {
		case customfields.FieldInteger:
			n, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("%s must be an integer", def.Label)
			}
			return n, nil
		case customfields.FieldDecimal:
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
				return nil, fmt.Errorf("%s must be a valid number", def.Label)
			}
			return f, nil
		case customfields.FieldBoolean:
			return parseCheckboxBool(s), nil
		case customfields.FieldMultiSelect:
			parts := strings.Split(s, ",")
			out := make([]string, 0, len(parts))
			for _, p := range parts {
				if tp := strings.TrimSpace(p); tp != "" {
					out = append(out, tp)
				}
			}
			if len(out) == 0 {
				return nil, nil
			}
			return out, nil
		case customfields.FieldEmail:
			if _, err := mail.ParseAddress(s); err != nil {
				return nil, fmt.Errorf("%s must be a valid email address", def.Label)
			}
			return s, nil
		default:
			return s, nil
		}
	}

	if def.FieldType == customfields.FieldMultiSelect {
		slice := toStringSlice(raw)
		if len(slice) == 0 {
			return nil, nil
		}
		return slice, nil
	}
	return raw, nil
}

func extractSubmittedValue(values map[string]any, entry parsedDialogField) (any, bool) {
	if len(values) == 0 {
		return nil, false
	}
	if v, ok := values[entry.Key]; ok {
		return v, true
	}
	if v, ok := values[entry.Key+"[]"]; ok {
		return v, true
	}
	if strings.HasPrefix(entry.Key, "DynamicField_") {
		short := strings.TrimPrefix(entry.Key, "DynamicField_")
		if v, ok := values[short]; ok {
			return v, true
		}
	}
	if strings.HasPrefix(entry.Key, "CustomField_") {
		short := strings.TrimPrefix(entry.Key, "CustomField_")
		if v, ok := values[short]; ok {
			return v, true
		}
	}
	return nil, false
}

func extractArticleInput(values map[string]any, entry parsedDialogField, iface string) (subject, body string, vis int, present bool) {
	defaultVis := 0
	if iface == InterfaceCustomer || parseConfigBool(entry.Config, "IsVisibleForCustomer", false) {
		defaultVis = 1
	}
	vis = defaultVis
	if len(values) == 0 {
		return "", "", vis, false
	}

	if rawArt, ok := values["Article"]; ok && rawArt != nil {
		switch tv := rawArt.(type) {
		case string:
			body = strings.TrimSpace(tv)
			present = body != ""
			return subject, body, vis, present
		case map[string]any:
			if s, ok := lookupMapCI(tv, "Subject"); ok {
				subject = scalarString(s)
			}
			if b, ok := lookupMapCI(tv, "Body"); ok {
				body = scalarString(b)
			}
			if iface != InterfaceCustomer {
				if v, ok := lookupMapCI(tv, "is_visible_for_customer"); ok {
					if parseCheckboxBool(v) {
						vis = 1
					} else {
						vis = 0
					}
				}
			}
			present = body != "" || subject != ""
			return subject, body, vis, present
		}
	}

	if b, ok := lookupMapCI(values, "Article_body"); ok {
		body = scalarString(b)
		present = body != ""
	}
	if s, ok := lookupMapCI(values, "Article_subject"); ok {
		subject = scalarString(s)
		if subject != "" {
			present = true
		}
	}
	if iface != InterfaceCustomer {
		if v, ok := lookupMapCI(values, "Article_is_visible_for_customer"); ok {
			if parseCheckboxBool(v) {
				vis = 1
			} else {
				vis = 0
			}
		}
	}
	return subject, body, vis, present
}

func (s *Service) queryIDNameOptions(ctx context.Context, query string) ([]DialogFieldOption, error) {
	rows, err := s.repo.db.QueryContext(ctx, database.ConvertPlaceholders(query))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var opts []DialogFieldOption
	for rows.Next() {
		var id int
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		opts = append(opts, DialogFieldOption{Value: strconv.Itoa(id), Label: name})
	}
	return opts, rows.Err()
}

func (s *Service) queryUserOptions(ctx context.Context) ([]DialogFieldOption, error) {
	rows, err := s.repo.db.QueryContext(ctx, database.ConvertPlaceholders(`
		SELECT id, login, COALESCE(first_name, ''), COALESCE(last_name, '')
		FROM users
		WHERE valid_id = 1
		ORDER BY login
	`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var opts []DialogFieldOption
	for rows.Next() {
		var id int
		var login, first, last string
		if err := rows.Scan(&id, &login, &first, &last); err != nil {
			return nil, err
		}
		fullName := strings.TrimSpace(first + " " + last)
		label := login
		if fullName != "" {
			label = fmt.Sprintf("%s (%s)", fullName, login)
		}
		opts = append(opts, DialogFieldOption{Value: strconv.Itoa(id), Label: label})
	}
	return opts, rows.Err()
}

func (s *Service) resolveLookupID(ctx context.Context, q processQuerier, idQuery, nameQuery, raw string) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	if q == nil {
		q = s.repo.db
	}
	var id int
	if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		if err := q.QueryRowContext(ctx, database.ConvertPlaceholders(idQuery), n).Scan(&id); err == nil && id > 0 {
			return id, true
		}
	}
	if err := q.QueryRowContext(ctx, database.ConvertPlaceholders(nameQuery), raw).Scan(&id); err == nil && id > 0 {
		return id, true
	}
	return 0, false
}

func mapOTRSDynamicFieldInputType(ft string) string {
	switch ft {
	case "TextArea":
		return "textarea"
	case "Dropdown":
		return "select"
	case "Multiselect":
		return "multiselect"
	case "Checkbox":
		return "checkbox"
	case "Date":
		return "date"
	case "DateTime":
		return "datetime"
	default:
		return "text"
	}
}

func mapCustomFieldInputType(ft string) string {
	switch ft {
	case customfields.FieldTextArea:
		return "textarea"
	case customfields.FieldInteger, customfields.FieldDecimal:
		return "number"
	case customfields.FieldBoolean:
		return "checkbox"
	case customfields.FieldDate:
		return "date"
	case customfields.FieldDateTime:
		return "datetime"
	case customfields.FieldSelect:
		return "select"
	case customfields.FieldMultiSelect:
		return "multiselect"
	case customfields.FieldEmail:
		return "email"
	case customfields.FieldURL:
		return "url"
	case customfields.FieldPhone:
		return "tel"
	default:
		return "text"
	}
}

func parseFlexibleDateTime(s string) (time.Time, error) {
	for _, layout := range []string{
		time.RFC3339,
		"2006-01-02T15:04",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, errors.New("invalid datetime")
}

func parseConfigBool(cfg map[string]any, key string, fallback bool) bool {
	if len(cfg) == 0 {
		return fallback
	}
	v, ok := lookupMapCI(cfg, key)
	if !ok {
		return fallback
	}
	return parseCheckboxBool(v)
}

func parseCheckboxBool(v any) bool {
	switch tv := v.(type) {
	case bool:
		return tv
	case int:
		return tv != 0
	case int64:
		return tv != 0
	case float64:
		return tv != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(tv)) {
		case "1", "true", "yes", "on":
			return true
		}
	}
	return false
}

func toStringSlice(v any) []string {
	switch tv := v.(type) {
	case []string:
		var out []string
		for _, item := range tv {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		var out []string
		for _, item := range tv {
			if s := scalarString(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		var out []string
		for _, item := range strings.Split(tv, ",") {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func isEmptyValue(v any) bool {
	if v == nil {
		return true
	}
	switch tv := v.(type) {
	case string:
		return strings.TrimSpace(tv) == ""
	case []string:
		return len(tv) == 0
	case []any:
		return len(tv) == 0
	}
	return false
}
