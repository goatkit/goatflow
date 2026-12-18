package process

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// OTRSProcessExport represents a decoded OTRS/Znuny Process Management YAML or JSON export.
type OTRSProcessExport struct {
	Process           Process
	Activities        map[string]Activity
	ActivityDialogs   map[string]ActivityDialog
	Transitions       map[string]Transition
	TransitionActions map[string]TransitionAction
}

type rawExportDoc struct {
	Process           rawProcess                  `yaml:"Process" json:"Process"`
	Activities        entityCollection[rawEntity] `yaml:"Activities" json:"Activities"`
	ActivityDialogs   entityCollection[rawEntity] `yaml:"ActivityDialogs" json:"ActivityDialogs"`
	Transitions       entityCollection[rawEntity] `yaml:"Transitions" json:"Transitions"`
	TransitionActions entityCollection[rawEntity] `yaml:"TransitionActions" json:"TransitionActions"`
}

type rawProcess struct {
	EntityID      string                    `yaml:"EntityID" json:"EntityID"`
	Name          string                    `yaml:"Name" json:"Name"`
	StateEntityID string                    `yaml:"StateEntityID" json:"StateEntityID"`
	State         string                    `yaml:"State" json:"State"`
	Layout        map[string]LayoutPosition `yaml:"Layout" json:"Layout"`
	Config        ProcessConfig             `yaml:"Config" json:"Config"`
}

type rawEntity struct {
	EntityID        string        `yaml:"EntityID" json:"EntityID"`
	Name            string        `yaml:"Name" json:"Name"`
	Config          yaml.Node     `yaml:"Config" json:"Config"`
	ActivityDialogs OrderedIDList `yaml:"ActivityDialogs" json:"ActivityDialogs"`
}

// entityCollection decodes either a map keyed by EntityID or a sequence of entities.
type entityCollection[T any] struct {
	Items map[string]T
}

func (c *entityCollection[T]) UnmarshalYAML(value *yaml.Node) error {
	c.Items = make(map[string]T)
	switch value.Kind {
	case yaml.MappingNode:
		var m map[string]T
		if err := value.Decode(&m); err != nil {
			return err
		}
		c.Items = m
		return nil
	case yaml.SequenceNode:
		var list []yaml.Node
		if err := value.Decode(&list); err != nil {
			return err
		}
		for i := range list {
			var meta struct {
				EntityID string `yaml:"EntityID"`
			}
			_ = list[i].Decode(&meta) // best effort key extraction
			var item T
			if err := list[i].Decode(&item); err != nil {
				return err
			}
			key := strings.TrimSpace(meta.EntityID)
			if key == "" {
				key = fmt.Sprintf("item-%d", i)
			}
			c.Items[key] = item
		}
		return nil
	default:
		return nil
	}
}

func (c *entityCollection[T]) UnmarshalJSON(data []byte) error {
	c.Items = make(map[string]T)
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '{' {
		return json.Unmarshal(trimmed, &c.Items)
	}
	if trimmed[0] == '[' {
		var list []json.RawMessage
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return err
		}
		for i, raw := range list {
			var meta struct {
				EntityID string `json:"EntityID"`
			}
			_ = json.Unmarshal(raw, &meta)
			var item T
			if err := json.Unmarshal(raw, &item); err != nil {
				return err
			}
			key := strings.TrimSpace(meta.EntityID)
			if key == "" {
				key = fmt.Sprintf("item-%d", i)
			}
			c.Items[key] = item
		}
	}
	return nil
}

// ParseOTRSExport parses and validates an OTRS/Znuny Process Management export (YAML or JSON).
func ParseOTRSExport(data []byte) (*OTRSProcessExport, []string, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil, fmt.Errorf("%w: empty export payload", ErrInvalidProcessExport)
	}

	// Unmarshal via yaml.v3 directly for YAML so yaml.Node config subtrees remain
	// decodeable; if the input is JSON, convert via generic YAML/JSON decode.
	var doc rawExportDoc
	if trimmed[0] == '{' {
		// Normalize JSON through yaml.v3 by decoding via interface{} -> yaml.Marshal -> yaml.Unmarshal
		// so yaml.Node Config fields are always populated uniformly.
		var generic any
		if err := json.Unmarshal(trimmed, &generic); err != nil {
			return nil, nil, fmt.Errorf("%w: invalid JSON: %v", ErrInvalidProcessExport, err)
		}
		yamlBytes, err := yaml.Marshal(generic)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: normalize JSON export: %v", ErrInvalidProcessExport, err)
		}
		if err := yaml.Unmarshal(yamlBytes, &doc); err != nil {
			return nil, nil, fmt.Errorf("%w: decode export: %v", ErrInvalidProcessExport, err)
		}
	} else {
		if err := yaml.Unmarshal(trimmed, &doc); err != nil {
			return nil, nil, fmt.Errorf("%w: invalid YAML: %v", ErrInvalidProcessExport, err)
		}
	}

	procEntityID := strings.TrimSpace(doc.Process.EntityID)
	procName := strings.TrimSpace(doc.Process.Name)
	if procEntityID == "" {
		return nil, nil, fmt.Errorf("%w: Process.EntityID is required", ErrInvalidProcessExport)
	}
	if procName == "" {
		return nil, nil, fmt.Errorf("%w: Process.Name is required", ErrInvalidProcessExport)
	}

	stateID := normalizeStateEntityID(doc.Process.StateEntityID, doc.Process.State)
	if !IsValidState(stateID) {
		return nil, nil, fmt.Errorf("%w: unsupported StateEntityID %q (expected S1, S2, or S3)", ErrInvalidProcessExport, stateID)
	}

	export := &OTRSProcessExport{
		Process: Process{
			EntityID:      procEntityID,
			Name:          procName,
			StateEntityID: stateID,
			Layout:        doc.Process.Layout,
			Config:        doc.Process.Config,
		},
		Activities:        make(map[string]Activity, len(doc.Activities.Items)),
		ActivityDialogs:   make(map[string]ActivityDialog, len(doc.ActivityDialogs.Items)),
		Transitions:       make(map[string]Transition, len(doc.Transitions.Items)),
		TransitionActions: make(map[string]TransitionAction, len(doc.TransitionActions.Items)),
	}

	for key, raw := range doc.Activities.Items {
		eid := firstNonEmpty(raw.EntityID, key)
		var cfg ActivityConfig
		if raw.Config.Kind != 0 {
			if err := raw.Config.Decode(&cfg); err != nil {
				return nil, nil, fmt.Errorf("%w: activity %s config: %v", ErrInvalidProcessExport, eid, err)
			}
		}
		if len(cfg.ActivityDialog) == 0 && len(raw.ActivityDialogs) > 0 {
			cfg.ActivityDialog = raw.ActivityDialogs
		}
		export.Activities[eid] = Activity{
			EntityID: eid,
			Name:     firstNonEmpty(raw.Name, eid),
			Config:   cfg,
		}
	}

	for key, raw := range doc.ActivityDialogs.Items {
		eid := firstNonEmpty(raw.EntityID, key)
		var cfg ActivityDialogConfig
		if raw.Config.Kind != 0 {
			if err := raw.Config.Decode(&cfg); err != nil {
				return nil, nil, fmt.Errorf("%w: activity dialog %s config: %v", ErrInvalidProcessExport, eid, err)
			}
		}
		export.ActivityDialogs[eid] = ActivityDialog{
			EntityID: eid,
			Name:     firstNonEmpty(raw.Name, eid),
			Config:   cfg,
		}
	}

	for key, raw := range doc.Transitions.Items {
		eid := firstNonEmpty(raw.EntityID, key)
		var cfg TransitionConfig
		if raw.Config.Kind != 0 {
			if err := raw.Config.Decode(&cfg); err != nil {
				return nil, nil, fmt.Errorf("%w: transition %s config: %v", ErrInvalidProcessExport, eid, err)
			}
		}
		export.Transitions[eid] = Transition{
			EntityID: eid,
			Name:     firstNonEmpty(raw.Name, eid),
			Config:   cfg,
		}
	}

	for key, raw := range doc.TransitionActions.Items {
		eid := firstNonEmpty(raw.EntityID, key)
		var cfg TransitionActionConfig
		if raw.Config.Kind != 0 {
			if err := raw.Config.Decode(&cfg); err != nil {
				return nil, nil, fmt.Errorf("%w: transition action %s config: %v", ErrInvalidProcessExport, eid, err)
			}
		}
		export.TransitionActions[eid] = TransitionAction{
			EntityID: eid,
			Name:     firstNonEmpty(raw.Name, eid),
			Config:   cfg,
		}
	}

	warnings, err := validateExportReferences(export)
	if err != nil {
		return nil, warnings, err
	}
	return export, warnings, nil
}

func validateExportReferences(exp *OTRSProcessExport) ([]string, error) {
	var warnings []string

	startAct := strings.TrimSpace(exp.Process.Config.StartActivity)
	if startAct == "" {
		return warnings, fmt.Errorf("%w: Process.Config.StartActivity is required", ErrInvalidProcessExport)
	}
	if _, ok := exp.Activities[startAct]; !ok {
		return warnings, fmt.Errorf("%w: StartActivity %q not found in Activities", ErrInvalidProcessExport, startAct)
	}
	exp.Process.Config.StartActivity = startAct

	if dlg := strings.TrimSpace(exp.Process.Config.StartActivityDialog); dlg != "" {
		if _, ok := exp.ActivityDialogs[dlg]; !ok {
			warnings = append(warnings, fmt.Sprintf("StartActivityDialog %q not defined in export", dlg))
		}
	}

	for actID, transMap := range exp.Process.Config.Path {
		if _, ok := exp.Activities[actID]; !ok {
			return warnings, fmt.Errorf("%w: Path references unknown source activity %q", ErrInvalidProcessExport, actID)
		}
		for transID, step := range transMap {
			if _, ok := exp.Transitions[transID]; !ok {
				return warnings, fmt.Errorf("%w: Path[%s] references unknown transition %q", ErrInvalidProcessExport, actID, transID)
			}
			targetID := strings.TrimSpace(step.ActivityEntityID)
			if targetID == "" {
				return warnings, fmt.Errorf("%w: Path[%s][%s].ActivityEntityID is required", ErrInvalidProcessExport, actID, transID)
			}
			if _, ok := exp.Activities[targetID]; !ok {
				return warnings, fmt.Errorf("%w: Path[%s][%s] references unknown target activity %q", ErrInvalidProcessExport, actID, transID, targetID)
			}
			for _, actionID := range step.TransitionAction {
				if _, ok := exp.TransitionActions[actionID]; !ok {
					warnings = append(warnings, fmt.Sprintf("TransitionAction %q referenced by Path[%s][%s] not defined in export", actionID, actID, transID))
				}
			}
		}
	}

	for actID, act := range exp.Activities {
		for _, dlgID := range act.Config.ActivityDialog {
			if _, ok := exp.ActivityDialogs[dlgID]; !ok {
				warnings = append(warnings, fmt.Sprintf("ActivityDialog %q referenced by Activity %q not defined in export", dlgID, actID))
			}
		}
	}

	sort.Strings(warnings)
	return warnings, nil
}

// ImportOTRSYAML parses, validates, and optionally persists an OTRS process YAML export.
func ImportOTRSYAML(ctx context.Context, repo *Repository, data []byte, opts ImportOptions) (*ImportResult, error) {
	if repo == nil {
		return nil, errors.New("process repository is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	userID := opts.UserID
	if userID <= 0 {
		userID = 1
	}

	exp, warnings, err := ParseOTRSExport(data)
	if err != nil {
		return nil, err
	}

	existing, err := repo.GetProcessRow(ctx, exp.Process.EntityID)
	exists := err == nil && existing != nil
	if err != nil && !errors.Is(err, ErrProcessNotFound) {
		return nil, err
	}

	if exists && !opts.Overwrite {
		return nil, fmt.Errorf("%w: %s", ErrProcessExists, exp.Process.EntityID)
	}

	result := &ImportResult{
		ProcessEntityID:   exp.Process.EntityID,
		ProcessName:       exp.Process.Name,
		StateEntityID:     exp.Process.StateEntityID,
		Created:           !exists,
		Updated:           exists,
		DryRun:            opts.DryRun,
		Activities:        len(exp.Activities),
		ActivityDialogs:   len(exp.ActivityDialogs),
		Transitions:       len(exp.Transitions),
		TransitionActions: len(exp.TransitionActions),
		Warnings:          warnings,
	}

	if opts.DryRun {
		return result, nil
	}

	for _, eid := range sortedKeys(exp.ActivityDialogs) {
		dlg := exp.ActivityDialogs[eid]
		if err := repo.UpsertActivityDialog(ctx, &dlg, userID); err != nil {
			return nil, fmt.Errorf("upsert activity dialog %s: %w", eid, err)
		}
		if err := repo.SetEntitySync(ctx, EntityTypeActivityDialog, eid, "active"); err != nil {
			return nil, err
		}
	}

	for _, eid := range sortedKeys(exp.Activities) {
		act := exp.Activities[eid]
		if err := repo.UpsertActivity(ctx, &act, userID); err != nil {
			return nil, fmt.Errorf("upsert activity %s: %w", eid, err)
		}
		if err := repo.SetEntitySync(ctx, EntityTypeActivity, eid, "active"); err != nil {
			return nil, err
		}
	}

	for _, eid := range sortedKeys(exp.Transitions) {
		tr := exp.Transitions[eid]
		if err := repo.UpsertTransition(ctx, &tr, userID); err != nil {
			return nil, fmt.Errorf("upsert transition %s: %w", eid, err)
		}
		if err := repo.SetEntitySync(ctx, EntityTypeTransition, eid, "active"); err != nil {
			return nil, err
		}
	}

	for _, eid := range sortedKeys(exp.TransitionActions) {
		ta := exp.TransitionActions[eid]
		if err := repo.UpsertTransitionAction(ctx, &ta, userID); err != nil {
			return nil, fmt.Errorf("upsert transition action %s: %w", eid, err)
		}
		if err := repo.SetEntitySync(ctx, EntityTypeTransitionAction, eid, "active"); err != nil {
			return nil, err
		}
	}

	proc := exp.Process
	if err := repo.UpsertProcess(ctx, &proc, userID); err != nil {
		return nil, fmt.Errorf("upsert process %s: %w", proc.EntityID, err)
	}
	if err := repo.SetEntitySync(ctx, EntityTypeProcess, proc.EntityID, "active"); err != nil {
		return nil, err
	}

	return result, nil
}

func normalizeStateEntityID(stateEntityID, stateName string) string {
	candidate := strings.TrimSpace(stateEntityID)
	if candidate == "" {
		candidate = strings.TrimSpace(stateName)
	}
	if candidate == "" {
		return StateActive
	}
	switch strings.ToLower(candidate) {
	case "s1", "active":
		return StateActive
	case "s2", "inactive":
		return StateInactive
	case "s3", "fadeaway", "fade away", "fade_away":
		return StateFadeAway
	default:
		return candidate
	}
}

func firstNonEmpty(a, b string) string {
	if s := strings.TrimSpace(a); s != "" {
		return s
	}
	return strings.TrimSpace(b)
}

func sortedKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
