// Package process implements GoatFlow's OTRS-compatible ticket workflow process engine.
package process

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Process lifecycle states matching OTRS pm_process.state_entity_id values.
const (
	StateActive   = "S1"
	StateInactive = "S2"
	StateFadeAway = "S3"
)

// Process interface names matching OTRS pm_activity_dialog.config.Interface.
const (
	InterfaceAgent    = "AgentInterface"
	InterfaceCustomer = "CustomerInterface"
)

// OTRS ActivityDialog field Display values.
const (
	DisplayHidden   = 0
	DisplayOptional = 1
	DisplayRequired = 2
)

// Internal dynamic field names used to track process state and step deadlines on tickets.
const (
	FieldProcessID     = "ProcessManagementProcessID"
	FieldActivityID    = "ProcessManagementActivityID"
	FieldStepEnteredAt = "ProcessManagementStepEnteredAt"
	FieldStepDeadline  = "ProcessManagementStepDeadline"
	FieldStepNotifyAt  = "ProcessManagementStepNotifyAt"
	FieldStepCalendar  = "ProcessManagementStepCalendar"
)

// Entity type identifiers for pm_entity_sync.
const (
	EntityTypeProcess          = "Process"
	EntityTypeActivity         = "Activity"
	EntityTypeActivityDialog   = "ActivityDialog"
	EntityTypeTransition       = "Transition"
	EntityTypeTransitionAction = "TransitionAction"
	EntityTypeProcessTemplate  = "ProcessTemplate"
)

// Ticket history type names recorded on process start, dialog submit, actions, step SLAs, and transitions.
const (
	HistoryTypeProcessStart        = "ProcessStart"
	HistoryTypeProcessStep         = "ProcessStep"
	HistoryTypeDialogSubmit        = "ProcessDialogSubmit"
	HistoryTypeTransitionAction    = "ProcessTransitionAction"
	HistoryTypeDynamicFieldUpdate  = "TicketDynamicFieldUpdate"
	HistoryTypeStepSLAStart        = "EscalationStepTimeStart"
	HistoryTypeStepSLANotifyBefore = "EscalationStepTimeNotifyBefore"
	HistoryTypeStepSLAStop         = "EscalationStepTimeStop"
)

// Process preference keys stored in pm_process_preferences for multi-stage pipelines and step SLAs.
const (
	PrefPipelineMode       = "pipeline_mode"
	PrefPipelineStageOrder = "pipeline_stage_order"
	PrefStepSLAPrefix      = "step_sla:"
)

// Sentinel errors returned by process engine operations.
var (
	ErrProcessNotFound           = errors.New("process not found")
	ErrProcessExists             = errors.New("process already exists")
	ErrProcessNotActive          = errors.New("process is not active for new assignments")
	ErrProcessInactive           = errors.New("process is inactive and cannot step tickets")
	ErrTicketAlreadyInProcess    = errors.New("ticket is already enrolled in a process")
	ErrTicketNotInProcess        = errors.New("ticket is not enrolled in a process")
	ErrInvalidTransition         = errors.New("transition is not valid from current activity")
	ErrTransitionConditionNotMet = errors.New("transition conditions are not met")
	ErrTicketNotFound            = errors.New("ticket not found")
	ErrInvalidProcessExport      = errors.New("invalid process export")
	ErrDialogNotFound            = errors.New("activity dialog not available for current activity")
	ErrDialogForbidden           = errors.New("activity dialog is not permitted on this interface")
	ErrDialogValidation          = errors.New("activity dialog validation failed")
	ErrTemplateNotFound          = errors.New("process template not found")
	ErrTemplateExists            = errors.New("process template already exists")
)

// DialogValidationError holds per-field validation messages for an activity dialog submission.
type DialogValidationError struct {
	FieldErrors map[string]string
}

func (e *DialogValidationError) Error() string {
	if e == nil || len(e.FieldErrors) == 0 {
		return ErrDialogValidation.Error()
	}
	keys := make([]string, 0, len(e.FieldErrors))
	for k := range e.FieldErrors {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s: %s", k, e.FieldErrors[k]))
	}
	return "validation failed: " + strings.Join(parts, "; ")
}

func (e *DialogValidationError) Unwrap() error {
	return ErrDialogValidation
}

// StateLabel returns a human-readable label for a process state entity ID.
func StateLabel(stateEntityID string) string {
	switch strings.TrimSpace(stateEntityID) {
	case StateActive:
		return "Active"
	case StateInactive:
		return "Inactive"
	case StateFadeAway:
		return "FadeAway"
	default:
		if stateEntityID == "" {
			return "Unknown"
		}
		return stateEntityID
	}
}

// IsValidState reports whether s is a valid OTRS process state entity ID.
func IsValidState(s string) bool {
	return s == StateActive || s == StateInactive || s == StateFadeAway
}

// MarshalConfigYAML serializes any process configuration or layout value as canonical YAML.
func MarshalConfigYAML(v any) ([]byte, error) {
	if v == nil {
		return []byte("{}\n"), nil
	}
	data, err := yaml.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal process config YAML: %w", err)
	}
	return data, nil
}

// UnmarshalConfig decodes a pm_*.config or layout blob stored as YAML or JSON.
// JSON payloads (both OTRS PascalCase and GoatFlow snake_case keys) are accepted
// transparently so JSON rows convert to canonical YAML on next save.
//
// Decoding runs into a fresh temporary value and only assigns to out on
// success, so a failed second decode attempt can never partially overwrite
// fields decoded by a first attempt.
func UnmarshalConfig(raw []byte, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		// JSON and YAML key spellings differ (snake_case vs PascalCase), so
		// decode both into separate temps and merge: a key the JSON decoder
		// skipped (e.g. PascalCase) is filled from the YAML decode, and a
		// key the YAML decoder skipped keeps its JSON value. Each decode is
		// all-or-nothing into its own temp, so a failing pass can never
		// partially overwrite the other pass's result.
		jsonTmp, jsonErr := decodeConfigTemp(trimmed, out, json.Unmarshal)
		yamlTmp, yamlErr := decodeConfigTemp(trimmed, out, yaml.Unmarshal)
		switch {
		case jsonErr == nil && yamlErr == nil:
			mergeNonZeroFields(jsonTmp, yamlTmp)
			assignConfigTemp(out, jsonTmp)
			return nil
		case jsonErr == nil:
			assignConfigTemp(out, jsonTmp)
			return nil
		case yamlErr == nil:
			assignConfigTemp(out, yamlTmp)
			return nil
		default:
			return errors.New("unmarshal process config: invalid JSON or YAML")
		}
	}
	return decodeConfigIntoTemp(trimmed, out, yaml.Unmarshal)
}

// decodeConfigTemp decodes trimmed into a fresh value of out's element type
// and returns it (without assigning to out).
func decodeConfigTemp(trimmed []byte, out any, decode func([]byte, any) error) (reflect.Value, error) {
	rv := reflect.ValueOf(out)
	if !rv.IsValid() || rv.Kind() != reflect.Pointer || rv.IsNil() {
		return reflect.Value{}, errors.New("unmarshal process config: out must be a non-nil pointer")
	}
	tmp := reflect.New(rv.Type().Elem())
	if err := decode(trimmed, tmp.Interface()); err != nil {
		return reflect.Value{}, err
	}
	return tmp, nil
}

func assignConfigTemp(out any, tmp reflect.Value) {
	reflect.ValueOf(out).Elem().Set(tmp.Elem())
}

// mergeNonZeroFields copies every non-zero exported field from src into dst.
func mergeNonZeroFields(dst, src reflect.Value) {
	dv, sv := dst.Elem(), src.Elem()
	if dv.Kind() != reflect.Struct || sv.Kind() != reflect.Struct || dv.Type() != sv.Type() {
		return
	}
	for i := range dv.NumField() {
		if dv.Field(i).CanSet() && !sv.Field(i).IsZero() {
			dv.Field(i).Set(sv.Field(i))
		}
	}
}

func decodeConfigIntoTemp(trimmed []byte, out any, decode func([]byte, any) error) error {
	rv := reflect.ValueOf(out)
	if !rv.IsValid() || rv.Kind() != reflect.Pointer || rv.IsNil() {
		return errors.New("unmarshal process config: out must be a non-nil pointer")
	}
	tmp := reflect.New(rv.Type().Elem())
	if err := decode(trimmed, tmp.Interface()); err != nil {
		return err
	}
	rv.Elem().Set(tmp.Elem())
	return nil
}

// OrderedIDList decodes either a YAML/JSON sequence of entity IDs or an OTRS
// position-keyed map ({"1": "ID-1", "2": "ID-2"}) into a deterministically
// ordered slice of entity IDs.
type OrderedIDList []string

// UnmarshalYAML implements yaml.Unmarshaler for OrderedIDList.
func (o *OrderedIDList) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.SequenceNode:
		var items []string
		if err := value.Decode(&items); err != nil {
			return err
		}
		*o = compactNonEmpty(items)
		return nil
	case yaml.MappingNode:
		var m map[string]string
		if err := value.Decode(&m); err != nil {
			return err
		}
		*o = orderedMapValues(m)
		return nil
	case yaml.ScalarNode:
		if value.Tag == "!!null" || strings.TrimSpace(value.Value) == "" {
			*o = nil
			return nil
		}
		*o = []string{strings.TrimSpace(value.Value)}
		return nil
	default:
		*o = nil
		return nil
	}
}

// UnmarshalJSON implements json.Unmarshaler for OrderedIDList.
func (o *OrderedIDList) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*o = nil
		return nil
	}
	if trimmed[0] == '[' {
		var items []string
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return err
		}
		*o = compactNonEmpty(items)
		return nil
	}
	if trimmed[0] == '{' {
		var m map[string]string
		if err := json.Unmarshal(trimmed, &m); err != nil {
			return err
		}
		*o = orderedMapValues(m)
		return nil
	}
	var single string
	if err := json.Unmarshal(trimmed, &single); err != nil {
		return err
	}
	if strings.TrimSpace(single) != "" {
		*o = []string{strings.TrimSpace(single)}
	}
	return nil
}

func compactNonEmpty(items []string) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s := strings.TrimSpace(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func orderedMapValues(m map[string]string) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		ni, ei := strconv.Atoi(keys[i])
		nj, ej := strconv.Atoi(keys[j])
		if ei == nil && ej == nil {
			return ni < nj
		}
		return keys[i] < keys[j]
	})
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if v := strings.TrimSpace(m[k]); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// FlexInt decodes integers stored either as numeric scalars or quoted strings in OTRS exports.
type FlexInt int

// UnmarshalYAML implements yaml.Unmarshaler for FlexInt.
func (f *FlexInt) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.ScalarNode || value.Tag == "!!null" || strings.TrimSpace(value.Value) == "" {
		*f = 0
		return nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(value.Value))
	if err != nil {
		return err
	}
	*f = FlexInt(n)
	return nil
}

// UnmarshalJSON implements json.Unmarshaler for FlexInt.
func (f *FlexInt) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = 0
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		if strings.TrimSpace(s) == "" {
			*f = 0
			return nil
		}
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil {
			return err
		}
		*f = FlexInt(n)
		return nil
	}
	var n int
	if err := json.Unmarshal(trimmed, &n); err != nil {
		return err
	}
	*f = FlexInt(n)
	return nil
}

// Process represents a row in pm_process.
type Process struct {
	ID            int                        `json:"id" yaml:"ID,omitempty"`
	EntityID      string                     `json:"entity_id" yaml:"EntityID"`
	Name          string                     `json:"name" yaml:"Name"`
	StateEntityID string                     `json:"state_entity_id" yaml:"StateEntityID"`
	Layout        map[string]LayoutPosition  `json:"layout,omitempty" yaml:"Layout,omitempty"`
	Config        ProcessConfig              `json:"config" yaml:"Config"`
	CreateTime    time.Time                  `json:"create_time" yaml:"CreateTime,omitempty"`
	CreateBy      int                        `json:"create_by" yaml:"CreateBy,omitempty"`
	ChangeTime    time.Time                  `json:"change_time" yaml:"ChangeTime,omitempty"`
	ChangeBy      int                        `json:"change_by" yaml:"ChangeBy,omitempty"`
}

// LayoutPosition stores canvas coordinates for an activity node in pm_process.layout.
type LayoutPosition struct {
	Left FlexInt `json:"left" yaml:"Left"`
	Top  FlexInt `json:"top" yaml:"Top"`
}

// ProcessConfig matches OTRS pm_process.config.
type ProcessConfig struct {
	Description         string                         `json:"description,omitempty" yaml:"Description,omitempty"`
	StartActivity       string                         `json:"start_activity" yaml:"StartActivity"`
	StartActivityDialog string                         `json:"start_activity_dialog,omitempty" yaml:"StartActivityDialog,omitempty"`
	Path                map[string]map[string]PathStep `json:"path,omitempty" yaml:"Path,omitempty"`
}

// PathStep defines a transition target activity and transition actions within ProcessConfig.Path.
type PathStep struct {
	ActivityEntityID string        `json:"activity_entity_id" yaml:"ActivityEntityID"`
	TransitionAction OrderedIDList `json:"transition_action,omitempty" yaml:"TransitionAction,omitempty"`
}

// Activity represents a row in pm_activity.
type Activity struct {
	ID         int            `json:"id" yaml:"ID,omitempty"`
	EntityID   string         `json:"entity_id" yaml:"EntityID"`
	Name       string         `json:"name" yaml:"Name"`
	Config     ActivityConfig `json:"config" yaml:"Config"`
	CreateTime time.Time      `json:"create_time" yaml:"CreateTime,omitempty"`
	CreateBy   int            `json:"create_by" yaml:"CreateBy,omitempty"`
	ChangeTime time.Time      `json:"change_time" yaml:"ChangeTime,omitempty"`
	ChangeBy   int            `json:"change_by" yaml:"ChangeBy,omitempty"`
}

// StepSLAConfig defines the per-step deadline and optional OTRS SLA linkage for an activity.
type StepSLAConfig struct {
	DeadlineMinutes int    `json:"deadline_minutes,omitempty" yaml:"DeadlineMinutes,omitempty"`
	NotifyPercent   int    `json:"notify_percent,omitempty" yaml:"NotifyPercent,omitempty"`
	Calendar        string `json:"calendar,omitempty" yaml:"Calendar,omitempty"`
	SLAID           int    `json:"sla_id,omitempty" yaml:"SLAID,omitempty"`
}

// ActivityConfig matches OTRS pm_activity.config.
type ActivityConfig struct {
	ActivityDialog OrderedIDList  `json:"activity_dialog,omitempty" yaml:"ActivityDialog,omitempty"`
	SLA            *StepSLAConfig `json:"sla,omitempty" yaml:"SLA,omitempty"`
}

// ActivityDialog represents a row in pm_activity_dialog.
type ActivityDialog struct {
	ID         int                  `json:"id" yaml:"ID,omitempty"`
	EntityID   string               `json:"entity_id" yaml:"EntityID"`
	Name       string               `json:"name" yaml:"Name"`
	Config     ActivityDialogConfig `json:"config" yaml:"Config"`
	CreateTime time.Time            `json:"create_time" yaml:"CreateTime,omitempty"`
	CreateBy   int                  `json:"create_by" yaml:"CreateBy,omitempty"`
	ChangeTime time.Time            `json:"change_time" yaml:"ChangeTime,omitempty"`
	ChangeBy   int                  `json:"change_by" yaml:"ChangeBy,omitempty"`
}

// ActivityDialogConfig matches OTRS pm_activity_dialog.config.
type ActivityDialogConfig struct {
	DescriptionShort string         `json:"description_short,omitempty" yaml:"DescriptionShort,omitempty"`
	DescriptionLong  string         `json:"description_long,omitempty" yaml:"DescriptionLong,omitempty"`
	Interface        OrderedIDList  `json:"interface,omitempty" yaml:"Interface,omitempty"`
	Permission       string         `json:"permission,omitempty" yaml:"Permission,omitempty"`
	RequiredLock     FlexInt        `json:"required_lock,omitempty" yaml:"RequiredLock,omitempty"`
	SubmitAdviceText string         `json:"submit_advice_text,omitempty" yaml:"SubmitAdviceText,omitempty"`
	SubmitButtonText string         `json:"submit_button_text,omitempty" yaml:"SubmitButtonText,omitempty"`
	Fields           map[string]any `json:"fields,omitempty" yaml:"Fields,omitempty"`
	FieldOrder       OrderedIDList  `json:"field_order,omitempty" yaml:"FieldOrder,omitempty"`
}

// Transition represents a row in pm_transition.
type Transition struct {
	ID         int              `json:"id" yaml:"ID,omitempty"`
	EntityID   string           `json:"entity_id" yaml:"EntityID"`
	Name       string           `json:"name" yaml:"Name"`
	Config     TransitionConfig `json:"config" yaml:"Config"`
	CreateTime time.Time        `json:"create_time" yaml:"CreateTime,omitempty"`
	CreateBy   int              `json:"create_by" yaml:"CreateBy,omitempty"`
	ChangeTime time.Time        `json:"change_time" yaml:"ChangeTime,omitempty"`
	ChangeBy   int              `json:"change_by" yaml:"ChangeBy,omitempty"`
}

// TransitionConfig matches OTRS pm_transition.config.
type TransitionConfig struct {
	Condition        map[string]any `json:"condition,omitempty" yaml:"Condition,omitempty"`
	ConditionLinking string         `json:"condition_linking,omitempty" yaml:"ConditionLinking,omitempty"`
}

// TransitionAction represents a row in pm_transition_action.
type TransitionAction struct {
	ID         int                    `json:"id" yaml:"ID,omitempty"`
	EntityID   string                 `json:"entity_id" yaml:"EntityID"`
	Name       string                 `json:"name" yaml:"Name"`
	Config     TransitionActionConfig `json:"config" yaml:"Config"`
	CreateTime time.Time              `json:"create_time" yaml:"CreateTime,omitempty"`
	CreateBy   int                    `json:"create_by" yaml:"CreateBy,omitempty"`
	ChangeTime time.Time              `json:"change_time" yaml:"ChangeTime,omitempty"`
	ChangeBy   int                    `json:"change_by" yaml:"ChangeBy,omitempty"`
}

// TransitionActionConfig matches OTRS pm_transition_action.config.
type TransitionActionConfig struct {
	Module string         `json:"module,omitempty" yaml:"Module,omitempty"`
	Config map[string]any `json:"config,omitempty" yaml:"Config,omitempty"`
}

// ProcessDefinition holds a complete loaded process graph and all referenced entities.
type ProcessDefinition struct {
	Process           Process                      `json:"process"`
	Activities        map[string]*Activity         `json:"activities"`
	ActivityDialogs   map[string]*ActivityDialog   `json:"activity_dialogs"`
	Transitions       map[string]*Transition       `json:"transitions"`
	TransitionActions map[string]*TransitionAction `json:"transition_actions"`
	Preferences       map[string]string            `json:"preferences,omitempty"`
}

// ProcessSummary summarizes a process for admin and agent listings.
type ProcessSummary struct {
	ID              int       `json:"id"`
	EntityID        string    `json:"entity_id"`
	Name            string    `json:"name"`
	StateEntityID   string    `json:"state_entity_id"`
	StateLabel      string    `json:"state_label"`
	Description     string    `json:"description,omitempty"`
	StartActivity   string    `json:"start_activity,omitempty"`
	ActivityCount   int       `json:"activity_count"`
	TransitionCount int       `json:"transition_count"`
	CreateTime      time.Time `json:"create_time"`
	ChangeTime      time.Time `json:"change_time"`
}

// AvailableTransition describes an outgoing step button from a ticket's current activity.
type AvailableTransition struct {
	TransitionEntityID     string `json:"transition_entity_id"`
	TransitionName         string `json:"transition_name"`
	TargetActivityEntityID string `json:"target_activity_entity_id"`
	TargetActivityName     string `json:"target_activity_name"`
	HasConditions          bool   `json:"has_conditions"`
	Matched                bool   `json:"matched"`
	ActionCount            int    `json:"action_count"`
}

// DialogSummary describes an activity dialog available to execute on the current activity.
type DialogSummary struct {
	EntityID         string   `json:"entity_id"`
	Name             string   `json:"name"`
	DescriptionShort string   `json:"description_short,omitempty"`
	DescriptionLong  string   `json:"description_long,omitempty"`
	SubmitAdviceText string   `json:"submit_advice_text,omitempty"`
	SubmitButtonText string   `json:"submit_button_text,omitempty"`
	Interface        []string `json:"interface,omitempty"`
	FieldCount       int      `json:"field_count"`
}

// DialogFieldOption represents an option for select/lookup fields in an activity dialog.
type DialogFieldOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// DialogFieldSpec describes a single rendered form field inside an activity dialog.
type DialogFieldSpec struct {
	Key          string              `json:"key"`
	Kind         string              `json:"kind"`
	FieldName    string              `json:"field_name"`
	Label        string              `json:"label"`
	Description  string              `json:"description,omitempty"`
	InputType    string              `json:"input_type"`
	Display      int                 `json:"display"`
	Required     bool                `json:"required"`
	Hidden       bool                `json:"hidden"`
	Value        any                 `json:"value,omitempty"`
	DefaultValue string              `json:"default_value,omitempty"`
	Options      []DialogFieldOption `json:"options,omitempty"`
	Config       map[string]any      `json:"config,omitempty"`
}

// DialogSpec is the complete form definition returned for rendering an activity dialog.
type DialogSpec struct {
	TicketID                int                   `json:"ticket_id"`
	ProcessEntityID         string                `json:"process_entity_id"`
	ProcessName             string                `json:"process_name"`
	ActivityEntityID        string                `json:"activity_entity_id"`
	ActivityName            string                `json:"activity_name"`
	DialogEntityID          string                `json:"dialog_entity_id"`
	DialogName              string                `json:"dialog_name"`
	DescriptionShort        string                `json:"description_short,omitempty"`
	DescriptionLong         string                `json:"description_long,omitempty"`
	SubmitAdviceText        string                `json:"submit_advice_text,omitempty"`
	SubmitButtonText        string                `json:"submit_button_text,omitempty"`
	Interface               string                `json:"interface"`
	Fields                  []DialogFieldSpec     `json:"fields"`
	AvailableTransitions    []AvailableTransition `json:"available_transitions"`
	AutoAdvanceTransitionID string                `json:"auto_advance_transition_id,omitempty"`
}

// DialogSubmitRequest encapsulates a submitted activity dialog payload.
type DialogSubmitRequest struct {
	TicketID           int
	DialogEntityID     string
	Interface          string
	Values             map[string]any
	TransitionEntityID string
	Advance            *bool
	ActorUserID        int
	CustomerLogin      string
	CustomerEmail      string
}

// DialogSubmitResult summarizes persisted updates and optional workflow transition after dialog submit.
type DialogSubmitResult struct {
	Status             *TicketProcessStatus `json:"status"`
	DialogEntityID     string               `json:"dialog_entity_id"`
	DialogName         string               `json:"dialog_name"`
	Stepped            bool                 `json:"stepped"`
	TransitionEntityID string               `json:"transition_entity_id,omitempty"`
	ArticleID          int                  `json:"article_id,omitempty"`
	UpdatedFields      []string             `json:"updated_fields,omitempty"`
}

// PipelineStage represents a single stage within a ticket's pipeline progress tracker.
type PipelineStage struct {
	EntityID    string     `json:"entity_id"`
	Name        string     `json:"name"`
	Order       int        `json:"order"`
	Status      string     `json:"status"`
	EnteredAt   *time.Time `json:"entered_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	IsTerminal  bool       `json:"is_terminal"`
}

// PipelineProgress summarizes ordered multi-stage progress for a ticket in a process/pipeline.
type PipelineProgress struct {
	ProcessEntityID   string          `json:"process_entity_id"`
	ProcessName       string          `json:"process_name"`
	TotalStages       int             `json:"total_stages"`
	CompletedStages   int             `json:"completed_stages"`
	CurrentStageIndex int             `json:"current_stage_index"`
	PercentComplete   int             `json:"percent_complete"`
	Stages            []PipelineStage `json:"stages"`
}

// PipelineBoardTicket summarizes an enrolled ticket inside a pipeline stage column.
type PipelineBoardTicket struct {
	TicketID         int        `json:"ticket_id"`
	TicketNumber     string     `json:"ticket_number"`
	Title            string     `json:"title"`
	StateName        string     `json:"state_name"`
	PriorityName     string     `json:"priority_name"`
	OwnerLogin       string     `json:"owner_login,omitempty"`
	ChangeTime       time.Time  `json:"change_time"`
	StepDeadlineAt   *time.Time `json:"step_deadline_at,omitempty"`
	StepDeadlineText string     `json:"step_deadline_text,omitempty"`
	StepSLAWarning   bool       `json:"step_sla_warning,omitempty"`
	StepSLABreached  bool       `json:"step_sla_breached,omitempty"`
}

// PipelineBoardStage summarizes one column of an admin process pipeline board.
type PipelineBoardStage struct {
	EntityID   string                `json:"entity_id"`
	Name       string                `json:"name"`
	Order      int                   `json:"order"`
	IsTerminal bool                  `json:"is_terminal"`
	TicketCount int                  `json:"ticket_count"`
	Tickets    []PipelineBoardTicket `json:"tickets"`
}

// PipelineBoard aggregates all stages and enrolled tickets for a process.
type PipelineBoard struct {
	ProcessEntityID   string               `json:"process_entity_id"`
	ProcessName       string               `json:"process_name"`
	StateEntityID     string               `json:"state_entity_id"`
	StateLabel        string               `json:"state_label"`
	Description       string               `json:"description,omitempty"`
	TotalTickets      int                  `json:"total_tickets"`
	CompletedTickets  int                  `json:"completed_tickets"`
	CompletionPercent int                  `json:"completion_percent"`
	Stages            []PipelineBoardStage `json:"stages"`
}

// PipelineFieldMatch defines one field condition matcher in a pipeline transition.
type PipelineFieldMatch struct {
	Type  string `json:"type"`
	Match string `json:"match"`
}

// PipelineConditionInput defines transition condition groups for CreatePipeline.
type PipelineConditionInput struct {
	Linking string                        `json:"linking,omitempty"`
	Fields  map[string]PipelineFieldMatch `json:"fields"`
}

// PipelineActionInput defines an automated action triggered when a pipeline transition fires.
type PipelineActionInput struct {
	Name   string         `json:"name,omitempty"`
	Module string         `json:"module"`
	Config map[string]any `json:"config"`
}

// PipelineTransitionInput defines a transition out of a pipeline stage.
type PipelineTransitionInput struct {
	ID            string                  `json:"id,omitempty"`
	Name          string                  `json:"name"`
	TargetStageID string                  `json:"target_stage_id,omitempty"`
	Condition     *PipelineConditionInput `json:"condition,omitempty"`
	Actions       []PipelineActionInput   `json:"actions,omitempty"`
}

// PipelineStageInput defines a stage in CreatePipeline.
type PipelineStageInput struct {
	ID          string                    `json:"id,omitempty"`
	Name        string                    `json:"name"`
	SLA         *StepSLAConfig            `json:"sla,omitempty"`
	Transitions []PipelineTransitionInput `json:"transitions,omitempty"`
}

// PipelineCreateRequest compiles a multi-stage workflow pipeline into OTRS pm_* rows.
type PipelineCreateRequest struct {
	EntityID      string               `json:"entity_id"`
	Name          string               `json:"name"`
	Description   string               `json:"description,omitempty"`
	StateEntityID string               `json:"state_entity_id,omitempty"`
	Overwrite     bool                 `json:"overwrite,omitempty"`
	Stages        []PipelineStageInput `json:"stages"`
}

// EvaluateResult reports the result of evaluating conditional transitions on a ticket.
type EvaluateResult struct {
	Status             *TicketProcessStatus `json:"status"`
	Stepped            bool                 `json:"stepped"`
	TransitionEntityID string               `json:"transition_entity_id,omitempty"`
	ExecutedActions    []string             `json:"executed_actions,omitempty"`
}

// TicketProcessStatus represents a ticket's current position in an enrolled process.
type TicketProcessStatus struct {
	TicketID             int                   `json:"ticket_id"`
	ProcessEntityID      string                `json:"process_entity_id"`
	ProcessName          string                `json:"process_name"`
	ProcessState         string                `json:"process_state"`
	ProcessStateLabel    string                `json:"process_state_label"`
	ActivityEntityID     string                `json:"activity_entity_id"`
	ActivityName         string                `json:"activity_name"`
	AvailableDialogs     []DialogSummary       `json:"available_dialogs,omitempty"`
	AvailableTransitions []AvailableTransition `json:"available_transitions"`
	Pipeline             *PipelineProgress     `json:"pipeline,omitempty"`
	StepSLA              *StepSLAStatus        `json:"step_sla,omitempty"`
	CanStep              bool                  `json:"can_step"`
	IsComplete           bool                  `json:"is_complete"`
}

// StepSLAStatus describes the live deadline status of a ticket's current workflow step.
type StepSLAStatus struct {
	ActivityEntityID string     `json:"activity_entity_id"`
	ActivityName     string     `json:"activity_name"`
	DeadlineMinutes  int        `json:"deadline_minutes"`
	NotifyPercent    int        `json:"notify_percent,omitempty"`
	Calendar         string     `json:"calendar,omitempty"`
	SLAID            int        `json:"sla_id,omitempty"`
	EnteredAt        *time.Time `json:"entered_at,omitempty"`
	DeadlineAt       *time.Time `json:"deadline_at,omitempty"`
	DeadlineText     string     `json:"deadline_text,omitempty"`
	NotifyAt         *time.Time `json:"notify_at,omitempty"`
	RemainingSeconds int64      `json:"remaining_seconds"`
	Warning          bool       `json:"warning"`
	Breached         bool       `json:"breached"`
}

// ProcessStepSLAEntry exposes per-step SLA configuration for an ordered process activity.
type ProcessStepSLAEntry struct {
	ActivityEntityID string        `json:"activity_entity_id"`
	ActivityName     string        `json:"activity_name"`
	Order            int           `json:"order"`
	IsTerminal       bool          `json:"is_terminal"`
	SLA              StepSLAConfig `json:"sla"`
}

// ProcessStepSLAUpdateRequest updates per-activity step SLA configs for a process.
type ProcessStepSLAUpdateRequest struct {
	Steps map[string]StepSLAConfig `json:"steps"`
}

// ProcessTemplateConfig defines the pre-filled ticket payload stored in pm_process_template.config.
type ProcessTemplateConfig struct {
	Title                string            `json:"title" yaml:"Title"`
	Subject              string            `json:"subject,omitempty" yaml:"Subject,omitempty"`
	Body                 string            `json:"body,omitempty" yaml:"Body,omitempty"`
	QueueID              int               `json:"queue_id,omitempty" yaml:"QueueID,omitempty"`
	StateID              int               `json:"state_id,omitempty" yaml:"StateID,omitempty"`
	PriorityID           int               `json:"priority_id,omitempty" yaml:"PriorityID,omitempty"`
	TypeID               int               `json:"type_id,omitempty" yaml:"TypeID,omitempty"`
	ServiceID            int               `json:"service_id,omitempty" yaml:"ServiceID,omitempty"`
	SLAID                int               `json:"sla_id,omitempty" yaml:"SLAID,omitempty"`
	OwnerID              int               `json:"owner_id,omitempty" yaml:"OwnerID,omitempty"`
	ResponsibleID        int               `json:"responsible_id,omitempty" yaml:"ResponsibleID,omitempty"`
	CustomerUserID       string            `json:"customer_user_id,omitempty" yaml:"CustomerUserID,omitempty"`
	CustomerID           string            `json:"customer_id,omitempty" yaml:"CustomerID,omitempty"`
	SenderType           string            `json:"sender_type,omitempty" yaml:"SenderType,omitempty"`
	CommunicationChannel string            `json:"communication_channel,omitempty" yaml:"CommunicationChannel,omitempty"`
	IsVisibleForCustomer *bool             `json:"is_visible_for_customer,omitempty" yaml:"IsVisibleForCustomer,omitempty"`
	DynamicFields        map[string]string `json:"dynamic_fields,omitempty" yaml:"DynamicFields,omitempty"`
	CustomFields         map[string]any    `json:"custom_fields,omitempty" yaml:"CustomFields,omitempty"`
	AutoStart            *bool             `json:"auto_start,omitempty" yaml:"AutoStart,omitempty"`
}

// ProcessTemplate represents a row in pm_process_template.
type ProcessTemplate struct {
	ID              int                   `json:"id"`
	EntityID        string                `json:"entity_id"`
	ProcessEntityID string                `json:"process_entity_id"`
	ProcessName     string                `json:"process_name,omitempty"`
	Name            string                `json:"name"`
	Description     string                `json:"description,omitempty"`
	Config          ProcessTemplateConfig `json:"config"`
	ValidID         int                   `json:"valid_id"`
	Placeholders    []string              `json:"placeholders,omitempty"`
	CreateTime      time.Time             `json:"create_time"`
	ChangeTime      time.Time             `json:"change_time"`
}

// ProcessTemplateUpsertRequest creates or updates a process ticket template.
type ProcessTemplateUpsertRequest struct {
	EntityID        string                `json:"entity_id,omitempty"`
	ProcessEntityID string                `json:"process_entity_id"`
	Name            string                `json:"name"`
	Description     string                `json:"description,omitempty"`
	Config          ProcessTemplateConfig `json:"config"`
	ValidID         *int                  `json:"valid_id,omitempty"`
}

// InstantiateTemplateRequest applies optional overrides and variable bindings to create a ticket from a template.
type InstantiateTemplateRequest struct {
	Variables      map[string]string `json:"variables,omitempty"`
	Title          string            `json:"title,omitempty"`
	Body           string            `json:"body,omitempty"`
	QueueID        int               `json:"queue_id,omitempty"`
	PriorityID     int               `json:"priority_id,omitempty"`
	StateID        int               `json:"state_id,omitempty"`
	TypeID         int               `json:"type_id,omitempty"`
	ServiceID      int               `json:"service_id,omitempty"`
	SLAID          int               `json:"sla_id,omitempty"`
	OwnerID        int               `json:"owner_id,omitempty"`
	CustomerUserID string            `json:"customer_user_id,omitempty"`
	CustomerID     string            `json:"customer_id,omitempty"`
	DynamicFields  map[string]string `json:"dynamic_fields,omitempty"`
	CustomFields   map[string]any    `json:"custom_fields,omitempty"`
	AutoStart      *bool             `json:"auto_start,omitempty"`
}

// InstantiateTemplateResult summarizes the ticket and enrolled process created from a template.
type InstantiateTemplateResult struct {
	TicketID             int                  `json:"ticket_id"`
	TicketNumber         string               `json:"ticket_number"`
	Title                string               `json:"title"`
	ArticleID            int                  `json:"article_id,omitempty"`
	ProcessStatus        *TicketProcessStatus `json:"process_status,omitempty"`
	AppliedDynamicFields []string             `json:"applied_dynamic_fields,omitempty"`
	AppliedCustomFields  []string             `json:"applied_custom_fields,omitempty"`
}

// ImportOptions controls OTRS process import behavior.
type ImportOptions struct {
	Overwrite bool `json:"overwrite"`
	DryRun    bool `json:"dry_run"`
	UserID    int  `json:"user_id"`
}

// ImportResult reports the outcome of importing or validating an OTRS process YAML export.
type ImportResult struct {
	ProcessEntityID   string   `json:"process_entity_id"`
	ProcessName       string   `json:"process_name"`
	StateEntityID     string   `json:"state_entity_id"`
	Created           bool     `json:"created"`
	Updated           bool     `json:"updated"`
	DryRun            bool     `json:"dry_run"`
	Activities        int      `json:"activities"`
	ActivityDialogs   int      `json:"activity_dialogs"`
	Transitions       int      `json:"transitions"`
	TransitionActions int      `json:"transition_actions"`
	Warnings          []string `json:"warnings,omitempty"`
}
