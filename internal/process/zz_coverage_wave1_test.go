package process

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
)

// --- JSON unmarshalers (importer/models) -----------------------------------

func TestZZ_OrderedIDListJSON(t *testing.T) {
	var o OrderedIDList
	require.NoError(t, json.Unmarshal([]byte(`[" B ", "", "A"]`), &o))
	assert.Equal(t, []string{"B", "A"}, []string(o))

	require.NoError(t, json.Unmarshal([]byte(`{"2":"y","10":"z","1":"x"}`), &o))
	assert.Equal(t, []string{"x", "y", "z"}, []string(o), "numeric map keys order numerically")

	require.NoError(t, json.Unmarshal([]byte(`{"b":"2","a":"1"}`), &o))
	assert.Equal(t, []string{"1", "2"}, []string(o), "map form orders by key, returns values")

	require.NoError(t, json.Unmarshal([]byte(`" solo "`), &o))
	assert.Equal(t, []string{"solo"}, []string(o))

	require.NoError(t, json.Unmarshal([]byte(`null`), &o))
	assert.Nil(t, o)
	require.NoError(t, json.Unmarshal([]byte(`"  "`), &o))
	assert.Empty(t, o)
	assert.Error(t, json.Unmarshal([]byte(`[1,2]`), &o))
}

func TestZZ_FlexIntJSON(t *testing.T) {
	var f FlexInt
	require.NoError(t, json.Unmarshal([]byte(`42`), &f))
	assert.Equal(t, FlexInt(42), f)
	require.NoError(t, json.Unmarshal([]byte(`" -7 "`), &f))
	assert.Equal(t, FlexInt(-7), f)
	require.NoError(t, json.Unmarshal([]byte(`""`), &f))
	assert.Equal(t, FlexInt(0), f)
	require.NoError(t, json.Unmarshal([]byte(`null`), &f))
	assert.Equal(t, FlexInt(0), f)
	assert.Error(t, json.Unmarshal([]byte(`"abc"`), &f))
	assert.Error(t, json.Unmarshal([]byte(`1.5`), &f))
}

func TestZZ_EntityCollectionJSONViaExport(t *testing.T) {
	// Sequence form with EntityID keys and a fallback index key.
	data := []byte(`{"Process":{"EntityID":"Process-JSON","Name":"JSON Proc","StateEntityID":"S1","Config":{"StartActivity":"A1"}},
		"Activities":[{"EntityID":"A1","Name":"First"},{"Name":"NoID"}],
		"ActivityDialogs":{"D1":{"EntityID":"D1","Name":"Dialog One"}},
		"Transitions":[],"TransitionActions":null}`)
	exp, warns, err := ParseOTRSExport(data)
	require.NoError(t, err)
	assert.Empty(t, warns)
	require.Len(t, exp.Activities, 2)
	assert.Equal(t, "First", exp.Activities["A1"].Name)
	assert.Equal(t, "NoID", exp.Activities["item-1"].Name)
	assert.Equal(t, "Dialog One", exp.ActivityDialogs["D1"].Name)

	// Object form for activities.
	data2 := []byte(`{"Process":{"EntityID":"Process-JSON2","Name":"P2","StateEntityID":"S1","Config":{"StartActivity":"A1"}},
		"Activities":{"A1":{"EntityID":"A1","Name":"Only"}}}`)
	exp2, _, err := ParseOTRSExport(data2)
	require.NoError(t, err)
	assert.Equal(t, "Only", exp2.Activities["A1"].Name)

	// Scalar fallback key used by entityCollection.UnmarshalJSON.
	var coll entityCollection[rawEntity]
	require.NoError(t, json.Unmarshal([]byte(`"bogus"`), &coll))
	assert.Empty(t, coll.Items)
	require.NoError(t, json.Unmarshal([]byte(`null`), &coll))
	assert.Empty(t, coll.Items)
	require.Error(t, json.Unmarshal([]byte(`[{"EntityID":123}]`), &coll))
}

func TestZZ_ParseOTRSExport_JSONConfigRoundTrip(t *testing.T) {
	// FlexInt / OrderedIDList inside a JSON export config.
	data := []byte(`{"Process":{"EntityID":"Process-JSON3","Name":"P3","StateEntityID":"S1","Config":{"StartActivity":"A1","Path":{"A1":{"T1":{"ActivityEntityID":"A2"}}}}},
		"Activities":{"A1":{"EntityID":"A1","Name":"A1","Config":{"ActivityDialog":["D1"]}},
		              "A2":{"EntityID":"A2","Name":"A2","Config":{}}},
		"ActivityDialogs":{"D1":{"EntityID":"D1","Name":"D1","Config":{"RequiredLock":"1","Interface":["AgentInterface"]}}},
		"Transitions":{"T1":{"EntityID":"T1","Name":"T1","Config":{}}}}`)
	exp, _, err := ParseOTRSExport(data)
	require.NoError(t, err)
	require.Len(t, exp.ActivityDialogs, 1)
	assert.Equal(t, FlexInt(1), exp.ActivityDialogs["D1"].Config.RequiredLock)
	assert.Equal(t, OrderedIDList{"AgentInterface"}, exp.ActivityDialogs["D1"].Config.Interface)
}

// --- Repository CRUD / preferences / SLA fields -----------------------------

func TestZZ_RepositoryUpsertGetDeleteRoundTrip(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	repo := svc.Repository()

	require.NoError(t, repo.UpsertProcess(ctx, &Process{EntityID: "Process-ZZ1", Name: "ZZ", StateEntityID: StateActive,
		Config: ProcessConfig{StartActivity: "A1", Path: map[string]map[string]PathStep{"A1": {"T1": {ActivityEntityID: "A2"}}}}}, 1))
	// Update path: same entity ID, new name.
	require.NoError(t, repo.UpsertProcess(ctx, &Process{EntityID: "Process-ZZ1", Name: "ZZ Renamed", StateEntityID: StateActive,
		Config: ProcessConfig{StartActivity: "A1"}}, 1))
	got, err := repo.GetProcessRow(ctx, "Process-ZZ1")
	require.NoError(t, err)
	assert.Equal(t, "ZZ Renamed", got.Name)
	assert.Equal(t, 1, got.ID)

	_, err = repo.GetProcessRow(ctx, "Process-Missing")
	assert.ErrorIs(t, err, ErrProcessNotFound)
	assert.ErrorIs(t, err, ErrProcessNotFound)
	_, err = repo.GetProcessRow(ctx, "  ")
	assert.ErrorIs(t, err, ErrProcessNotFound)

	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: "A1", Name: "One"}, 1))
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: "A1", Name: "One v2"}, 1))
	act, err := repo.GetActivity(ctx, "A1")
	require.NoError(t, err)
	assert.Equal(t, "One v2", act.Name)
	_, err = repo.GetActivity(ctx, "nope")
	assert.Error(t, err)

	require.NoError(t, repo.UpsertActivityDialog(ctx, &ActivityDialog{EntityID: "D1", Name: "Dlg"}, 1))
	dlg, err := repo.GetActivityDialog(ctx, "D1")
	require.NoError(t, err)
	assert.Equal(t, "Dlg", dlg.Name)
	_, err = repo.GetActivityDialog(ctx, "nope")
	assert.Error(t, err)

	require.NoError(t, repo.UpsertTransition(ctx, &Transition{EntityID: "T1", Name: "Go"}, 1))
	tr, err := repo.GetTransition(ctx, "T1")
	require.NoError(t, err)
	assert.Equal(t, "Go", tr.Name)
	_, err = repo.GetTransition(ctx, "nope")
	assert.Error(t, err)

	require.NoError(t, repo.UpsertTransitionAction(ctx, &TransitionAction{EntityID: "TA1", Name: "Act"}, 1))
	ta, err := repo.GetTransitionAction(ctx, "TA1")
	require.NoError(t, err)
	assert.Equal(t, "Act", ta.Name)
	_, err = repo.GetTransitionAction(ctx, "nope")
	assert.Error(t, err)

	// Entity sync idempotency: second set overwrites state.
	require.NoError(t, repo.SetEntitySync(ctx, EntityTypeActivity, "A1", "active"))
	require.NoError(t, repo.SetEntitySync(ctx, EntityTypeActivity, "A1", "inactive"))
	var state string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT sync_state FROM pm_entity_sync WHERE entity_type=? AND entity_id=?`), EntityTypeActivity, "A1").Scan(&state))
	assert.Equal(t, "inactive", state)

	// Preferences: set, overwrite, list, delete, missing delete is error.
	require.NoError(t, repo.SetProcessPreference(ctx, "Process-ZZ1", "k1", "v1"))
	require.NoError(t, repo.SetProcessPreference(ctx, "Process-ZZ1", "k1", "v2"))
	require.NoError(t, repo.SetProcessPreference(ctx, "Process-ZZ1", "k2", "v3"))
	prefs, err := repo.GetProcessPreferences(ctx, "Process-ZZ1")
	require.NoError(t, err)
	assert.Equal(t, "v2", prefs["k1"])
	assert.Equal(t, "v3", prefs["k2"])
	require.NoError(t, repo.DeleteProcessPreference(ctx, "Process-ZZ1", "k1"))
	prefs, err = repo.GetProcessPreferences(ctx, "Process-ZZ1")
	require.NoError(t, err)
	_, ok := prefs["k1"]
	assert.False(t, ok)
	assert.NoError(t, repo.DeleteProcessPreference(ctx, "Process-ZZ1", "missing"), "deleting an absent preference is idempotent")
}

func TestZZ_TicketProcessFieldsAndSLAFields(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	repo := svc.Repository()

	ticketID := createTempTestTicket(t, db, "zzsla")

	procID, actID, err := repo.GetTicketProcessFields(ctx, ticketID)
	require.NoError(t, err)
	assert.Empty(t, procID)
	assert.Empty(t, actID)

	require.NoError(t, repo.SetTicketProcessFields(ctx, ticketID, "Process-ZZ2", "A1", 1))
	require.NoError(t, repo.SetTicketProcessFields(ctx, ticketID, "Process-ZZ2", "A2", 1))
	procID, actID, err = repo.GetTicketProcessFields(ctx, ticketID)
	require.NoError(t, err)
	assert.Equal(t, "Process-ZZ2", procID)
	assert.Equal(t, "A2", actID)

	// EnsureProcessDynamicFields creates the two internal fields once and
	// returns the same stable IDs on a repeat call.
	procFieldID, actFieldID, err := repo.EnsureProcessDynamicFields(ctx, 1)
	require.NoError(t, err)
	assert.Greater(t, procFieldID, 0)
	assert.Greater(t, actFieldID, 0)
	procFieldID2, actFieldID2, err := repo.EnsureProcessDynamicFields(ctx, 1)
	require.NoError(t, err)
	assert.Equal(t, procFieldID, procFieldID2)
	assert.Equal(t, actFieldID, actFieldID2)

	// upsertDynamicFieldText (public wrapper) via SetTicketProcessFields path already
	// covered; exercise direct helper through SLA fields.
	require.NoError(t, repo.SetTicketStepSLAFields(ctx, ticketID, 1000, 2000, 1500, "24x7", 1))
	sla, err := repo.GetTicketStepSLAFields(ctx, ticketID)
	require.NoError(t, err)
	assert.Equal(t, int64(1000), sla.EnteredAtUnix)
	assert.Equal(t, int64(2000), sla.DeadlineUnix)
	assert.Equal(t, int64(1500), sla.NotifyAtUnix)
	assert.Equal(t, "24x7", sla.Calendar)
	// Overwrite.
	require.NoError(t, repo.SetTicketStepSLAFields(ctx, ticketID, 3000, 4000, 0, "", 1))
	sla, err = repo.GetTicketStepSLAFields(ctx, ticketID)
	require.NoError(t, err)
	assert.Equal(t, int64(3000), sla.EnteredAtUnix)
	assert.Equal(t, int64(4000), sla.DeadlineUnix)

	// ensureStepSLADynamicFields public wrapper is idempotent.
	enteredID, deadlineID, _, calID, err := repo.ensureStepSLADynamicFields(ctx, 1)
	require.NoError(t, err)
	assert.Greater(t, enteredID, 0)
	assert.Greater(t, deadlineID, 0)
	assert.Greater(t, calID, 0)
	entered2, _, _, _, err := repo.ensureStepSLADynamicFields(ctx, 1)
	require.NoError(t, err)
	assert.Equal(t, enteredID, entered2)
}

func TestZZ_ProcessTemplatesRepositoryAndService(t *testing.T) {
	db := newProcessSQLiteDB(t)
	// The sqlite test DDL predates the template audit columns SaveProcessTemplate writes.
	// sql-converted: SQLite-only test fixture
	_, _ = db.Exec(`ALTER TABLE pm_process_template ADD COLUMN create_by INTEGER`)
	// sql-converted: SQLite-only test fixture
	_, _ = db.Exec(`ALTER TABLE pm_process_template ADD COLUMN change_by INTEGER`)
	svc := NewService(db)
	ctx := context.Background()
	repo := svc.Repository()

	require.NoError(t, repo.UpsertProcess(ctx, &Process{EntityID: "Process-TMPL", Name: "Tmpl Proc", StateEntityID: StateActive,
		Config: ProcessConfig{StartActivity: "A1"}}, 1))

	// Service save requires existing process and a name.
	_, err := svc.SaveProcessTemplate(ctx, ProcessTemplateUpsertRequest{ProcessEntityID: "Process-TMPL"}, 1)
	assert.Error(t, err)
	_, err = svc.SaveProcessTemplate(ctx, ProcessTemplateUpsertRequest{ProcessEntityID: "Process-Gone", Name: "X"}, 1)
	assert.Error(t, err)

	saved, err := svc.SaveProcessTemplate(ctx, ProcessTemplateUpsertRequest{
		ProcessEntityID: "Process-TMPL", Name: "Welcome {{Customer}}",
		Config: ProcessTemplateConfig{Title: "Hello {{Customer}}", Subject: "Welcome", Body: "Hi {{Customer}}"},
	}, 1)
	require.NoError(t, err)
	assert.NotEmpty(t, saved.EntityID)
	assert.Contains(t, saved.Placeholders, "Customer")

	// Update same template (explicit entity id) and invalidate it.
	valid := 0
	updated, err := svc.SaveProcessTemplate(ctx, ProcessTemplateUpsertRequest{
		EntityID: saved.EntityID, ProcessEntityID: "Process-TMPL", Name: "Welcome v2", ValidID: &valid,
		Config: ProcessTemplateConfig{Title: "T2"},
	}, 1)
	require.NoError(t, err)
	assert.Equal(t, "Welcome v2", updated.Name)
	assert.Equal(t, 2, updated.ValidID)

	list, err := repo.ListProcessTemplates(ctx, "Process-TMPL", false)
	require.NoError(t, err)
	assert.Len(t, list, 1)
	validOnly, err := repo.ListProcessTemplates(ctx, "Process-TMPL", true)
	require.NoError(t, err)
	assert.Empty(t, validOnly)
	all, err := repo.ListProcessTemplates(ctx, "", false)
	require.NoError(t, err)
	assert.Len(t, all, 1)

	_, err = repo.GetProcessTemplate(ctx, "missing")
	assert.ErrorIs(t, err, ErrTemplateNotFound)
	_, err = repo.GetProcessTemplate(ctx, "  ")
	assert.ErrorIs(t, err, ErrTemplateNotFound)
	assert.ErrorIs(t, repo.DeleteProcessTemplate(ctx, "missing"), ErrTemplateNotFound)
	assert.ErrorIs(t, repo.DeleteProcessTemplate(ctx, " "), ErrTemplateNotFound)

	// Bulk delete by process.
	require.NoError(t, repo.DeleteProcessTemplatesByProcess(ctx, "Process-TMPL"))
	list, err = repo.ListProcessTemplates(ctx, "Process-TMPL", false)
	require.NoError(t, err)
	assert.Empty(t, list)
	require.NoError(t, repo.DeleteProcessTemplatesByProcess(ctx, "Process-TMPL"))

	// Nil-service guards.
	var nilSvc *Service
	_, err = nilSvc.ListProcessTemplates(ctx, "", false)
	assert.Error(t, err)
	_, err = nilSvc.SaveProcessTemplate(ctx, ProcessTemplateUpsertRequest{}, 1)
	assert.Error(t, err)
	assert.Error(t, nilSvc.DeleteProcessTemplate(ctx, "x"))
}

func TestZZ_ExtractTemplatePlaceholders(t *testing.T) {
	got := extractTemplatePlaceholders(ProcessTemplateConfig{
		Title: "Hi {{ Name }}", Subject: "{{customer_id}}", Body: "{{missing}} {{ Name }}",
		DynamicFields:  map[string]string{"F1": "{{ dyn }}"},
		CustomFields:   map[string]any{"S": "{{ str }}", "N": 42},
		CustomerUserID: "{{ uid }}", CustomerID: "{{ cid }}",
	})
	assert.Contains(t, got, "Name")
	assert.Contains(t, got, "customer_id")
	assert.Contains(t, got, "dyn")
	assert.Contains(t, got, "str")
	assert.Contains(t, got, "uid")
	assert.Contains(t, got, "cid")
	assert.Len(t, got, 7)
	assert.Nil(t, extractTemplatePlaceholders(ProcessTemplateConfig{}))
}

// --- Pipeline ----------------------------------------------------------------

func TestZZ_CreatePipelineValidationAndBoard(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()

	_, err := svc.CreatePipeline(ctx, PipelineCreateRequest{Name: "x"}, 1)
	assert.Error(t, err) // missing entity id
	_, err = svc.CreatePipeline(ctx, PipelineCreateRequest{EntityID: "Pipe-ZZ", Stages: []PipelineStageInput{{Name: "A"}, {Name: "B"}}}, 1)
	assert.Error(t, err) // missing name
	_, err = svc.CreatePipeline(ctx, PipelineCreateRequest{EntityID: "Pipe-ZZ", Name: "P", Stages: []PipelineStageInput{{Name: "A"}}}, 1)
	assert.Error(t, err) // <2 stages
	_, err = svc.CreatePipeline(ctx, PipelineCreateRequest{EntityID: "Pipe-ZZ", Name: "P", StateEntityID: "bogus", Stages: []PipelineStageInput{{Name: "A"}, {Name: "B"}}}, 1)
	assert.Error(t, err) // invalid state

	res, err := svc.CreatePipeline(ctx, PipelineCreateRequest{
		EntityID: "Pipe-ZZ", Name: "ZZ Pipeline", Stages: []PipelineStageInput{
			{ID: "Stage-1", Name: "Intake", SLA: &StepSLAConfig{DeadlineMinutes: 60}},
			{ID: "Stage-2", Name: "Review"},
			{ID: "Stage-3", Name: "Done"},
		},
	}, 1)
	require.NoError(t, err)
	assert.True(t, res.Created)
	assert.Equal(t, 3, res.Activities)
	assert.Equal(t, 2, res.Transitions, "auto-wired sequential transitions")

	// Duplicate without overwrite is rejected; with overwrite succeeds.
	_, err = svc.CreatePipeline(ctx, PipelineCreateRequest{EntityID: "Pipe-ZZ", Name: "ZZ Pipeline", Stages: []PipelineStageInput{{ID: "Stage-1", Name: "Intake"}, {ID: "Stage-2", Name: "Review"}}}, 1)
	assert.ErrorIs(t, err, ErrProcessExists)
	res, err = svc.CreatePipeline(ctx, PipelineCreateRequest{EntityID: "Pipe-ZZ", Name: "ZZ Pipeline", Overwrite: true, Stages: []PipelineStageInput{{ID: "Stage-1", Name: "Intake"}, {ID: "Stage-2", Name: "Review"}}}, 1)
	require.NoError(t, err)
	assert.True(t, res.Updated)

	// Duplicate stage id rejected.
	_, err = svc.CreatePipeline(ctx, PipelineCreateRequest{EntityID: "Pipe-Dup", Name: "Dup", Stages: []PipelineStageInput{{ID: "S", Name: "A"}, {ID: "S", Name: "B"}}}, 1)
	assert.Error(t, err)
	// Unknown target stage rejected.
	_, err = svc.CreatePipeline(ctx, PipelineCreateRequest{EntityID: "Pipe-Bad", Name: "Bad", Stages: []PipelineStageInput{
		{ID: "S1", Name: "A", Transitions: []PipelineTransitionInput{{Name: "Go", TargetStageID: "Nope"}}},
		{ID: "S2", Name: "B"},
	}}, 1)
	assert.Error(t, err)

	def, err := svc.LoadProcess(ctx, "Pipe-ZZ")
	require.NoError(t, err)
	assert.Equal(t, "Stage-1", def.Process.Config.StartActivity)
	assert.Len(t, def.Activities, 2)

	board, err := svc.GetProcessPipelineBoard(ctx, "Pipe-ZZ")
	require.NoError(t, err)
	require.Len(t, board.Stages, 2)
	assert.Equal(t, "Intake", board.Stages[0].Name)
	_, err = svc.GetProcessPipelineBoard(ctx, "Pipe-Gone")
	assert.Error(t, err)
	var nilSvc *Service
	_, err = nilSvc.GetProcessPipelineBoard(ctx, "Pipe-ZZ")
	assert.Error(t, err)
	_, err = nilSvc.CreatePipeline(ctx, PipelineCreateRequest{}, 1)
	assert.Error(t, err)
}

func TestZZ_ResolvePipelineStageOrder(t *testing.T) {
	def := &ProcessDefinition{
		Process: Process{Config: ProcessConfig{
			StartActivity: "B",
			Path: map[string]map[string]PathStep{
				"B": {"T1": {ActivityEntityID: "C"}},
				"C": {"T2": {ActivityEntityID: "D"}},
				"Z": {"T3": {ActivityEntityID: "B"}},
			},
		}},
		Activities: map[string]*Activity{"B": {EntityID: "B"}, "C": {EntityID: "C"}, "D": {EntityID: "D"}, "Z": {EntityID: "Z"}},
	}
	order := resolvePipelineStageOrder(def)
	assert.Equal(t, []string{"B", "C", "D", "Z"}, order, "BFS from start, then unvisited sorted")
	assert.Empty(t, resolvePipelineStageOrder(nil))
	assert.Empty(t, resolvePipelineStageOrder(&ProcessDefinition{}))
}

// --- SLA ----------------------------------------------------------------------

func TestZZ_StepSLAConfigPrecedenceAndEntries(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	repo := svc.Repository()

	require.NoError(t, repo.UpsertProcess(ctx, &Process{EntityID: "Process-SLA", Name: "SLA Proc", StateEntityID: StateActive,
		Config: ProcessConfig{StartActivity: "A1", Path: map[string]map[string]PathStep{"A1": {"T1": {ActivityEntityID: "A2"}}}}}, 1))
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: "A1", Name: "First", Config: ActivityConfig{SLA: &StepSLAConfig{DeadlineMinutes: 45, NotifyPercent: 80}}}, 1))
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: "A2", Name: "Second"}, 1))

	def, err := svc.LoadProcess(ctx, "Process-SLA")
	require.NoError(t, err)
	cfg := resolveStepSLAConfig(def, "A1")
	require.NotNil(t, cfg)
	assert.Equal(t, 45, cfg.DeadlineMinutes)
	assert.Nil(t, resolveStepSLAConfig(def, "A2"))
	assert.Nil(t, resolveStepSLAConfig(def, ""))
	assert.Nil(t, resolveStepSLAConfig(nil, "A1"))

	entries, err := svc.GetProcessStepSLAs(ctx, "Process-SLA")
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, "First", entries[0].ActivityName)
	assert.False(t, entries[0].IsTerminal)
	assert.True(t, entries[1].IsTerminal)
	assert.Equal(t, 45, entries[0].SLA.DeadlineMinutes)

	// Preference overrides activity SLA.
	require.NoError(t, repo.SetProcessPreference(ctx, "Process-SLA", PrefStepSLAPrefix+"A1", "DeadlineMinutes: 99\n"))
	def, err = svc.LoadProcess(ctx, "Process-SLA")
	require.NoError(t, err)
	assert.Equal(t, 99, resolveStepSLAConfig(def, "A1").DeadlineMinutes)

	// Validation: unknown activity, negative deadline, bad notify, bad SLA id.
	_, err = svc.SetProcessStepSLAs(ctx, "Process-SLA", map[string]StepSLAConfig{"Nope": {DeadlineMinutes: 1}}, 1)
	assert.Error(t, err)
	_, err = svc.SetProcessStepSLAs(ctx, "Process-SLA", map[string]StepSLAConfig{"A1": {DeadlineMinutes: -1}}, 1)
	assert.Error(t, err)
	_, err = svc.SetProcessStepSLAs(ctx, "Process-SLA", map[string]StepSLAConfig{"A1": {NotifyPercent: 100}}, 1)
	assert.Error(t, err)
	_, err = svc.SetProcessStepSLAs(ctx, "Process-SLA", map[string]StepSLAConfig{"A1": {SLAID: -2}}, 1)
	assert.Error(t, err)
	_, err = svc.SetProcessStepSLAs(ctx, "Process-Gone", map[string]StepSLAConfig{}, 1)
	assert.Error(t, err)

	// Zero config removes the preference; real config persists and re-reads.
	entries, err = svc.SetProcessStepSLAs(ctx, "Process-SLA", map[string]StepSLAConfig{"A1": {DeadlineMinutes: 120, NotifyPercent: 50}}, 1)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, 120, entries[0].SLA.DeadlineMinutes)
	entries, err = svc.SetProcessStepSLAs(ctx, "Process-SLA", map[string]StepSLAConfig{"A1": {}}, 1)
	require.NoError(t, err)
	assert.Equal(t, 45, entries[0].SLA.DeadlineMinutes, "removing preference falls back to activity SLA")

	_, err = svc.GetProcessStepSLAs(ctx, "Process-Gone")
	assert.Error(t, err)
	var nilSvc *Service
	_, err = nilSvc.GetProcessStepSLAs(ctx, "Process-SLA")
	assert.Error(t, err)
	_, err = nilSvc.SetProcessStepSLAs(ctx, "Process-SLA", nil, 1)
	assert.Error(t, err)
}

func TestZZ_ResolveTicketCalendarWith(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	// Override wins without any DB hit.
	assert.Equal(t, "24x7", svc.resolveTicketCalendarWith(ctx, db, nil, " 24x7 "))
	// Queue calendar used when no SLA.
	_, err := db.Exec(database.ConvertPlaceholders(`UPDATE queue SET calendar_name='BizHours' WHERE id=1`))
	require.NoError(t, err)
	qid := 1
	assert.Equal(t, "BizHours", svc.resolveTicketCalendarWith(ctx, db, &models.Ticket{QueueID: qid}, ""))
	// SLA calendar beats queue.
	slaID := 7
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO sla (id, name, calendar_name) VALUES (7, 'Gold', 'SLACal')`))
	require.NoError(t, err)
	tk := &models.Ticket{QueueID: qid, SLAID: &slaID}
	assert.Equal(t, "SLACal", svc.resolveTicketCalendarWith(ctx, db, tk, ""))
	// Unknown SLA falls back to queue calendar.
	goneID := 99
	assert.Equal(t, "BizHours", svc.resolveTicketCalendarWith(ctx, db, &models.Ticket{QueueID: qid, SLAID: &goneID}, ""))
	assert.Equal(t, "", svc.resolveTicketCalendarWith(ctx, db, &models.Ticket{}, ""))
	var nilSvc *Service
	assert.Equal(t, "X", nilSvc.resolveTicketCalendar(ctx, nil, "X"))
}

// --- Dialog enrollment -------------------------------------------------------

func TestZZ_LoadEnrolledDialogErrors(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()

	// Missing ticket.
	_, _, _, _, err := svc.loadEnrolledDialog(ctx, 999, "D1", InterfaceAgent)
	assert.ErrorIs(t, err, ErrTicketNotFound)

	// Ticket not enrolled.
	tid := createTempTestTicket(t, db, "zzdlg")
	_, _, _, _, err = svc.loadEnrolledDialog(ctx, tid, "D1", InterfaceAgent)
	assert.ErrorIs(t, err, ErrTicketNotInProcess)

	// Enroll in an inactive process: loadEnrolledDialog must refuse.
	repo := svc.Repository()
	require.NoError(t, repo.UpsertProcess(ctx, &Process{EntityID: "Process-Inact", Name: "Inact", StateEntityID: StateInactive,
		Config: ProcessConfig{StartActivity: "A1"}}, 1))
	require.NoError(t, repo.SetTicketProcessFields(ctx, tid, "Process-Inact", "A1", 1))
	_, _, _, _, err = svc.loadEnrolledDialog(ctx, tid, "D1", InterfaceAgent)
	assert.ErrorIs(t, err, ErrProcessInactive)

	// Active process but unknown activity.
	require.NoError(t, repo.UpsertProcess(ctx, &Process{EntityID: "Process-Act", Name: "Act", StateEntityID: StateActive,
		Config: ProcessConfig{StartActivity: "A1"}}, 1))
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: "A1", Name: "One", Config: ActivityConfig{ActivityDialog: OrderedIDList{"D1"}}}, 1))
	require.NoError(t, repo.SetTicketProcessFields(ctx, tid, "Process-Act", "A1", 1))
	_, _, _, _, err = svc.loadEnrolledDialog(ctx, tid, "D1", InterfaceAgent)
	// Dialog row missing from definition -> ErrDialogNotFound (def has no dialogs).
	assert.ErrorIs(t, err, ErrDialogNotFound)

	// Dialog present but not attached to activity.
	require.NoError(t, repo.UpsertActivityDialog(ctx, &ActivityDialog{EntityID: "D2", Name: "Other", Config: ActivityDialogConfig{Interface: OrderedIDList{InterfaceAgent}}}, 1))
	_, _, _, _, err = svc.loadEnrolledDialog(ctx, tid, "D2", InterfaceAgent)
	assert.ErrorIs(t, err, ErrDialogNotFound)

	// Attached dialog for a different interface.
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: "A1", Name: "One", Config: ActivityConfig{ActivityDialog: OrderedIDList{"D3"}}}, 1))
	require.NoError(t, repo.UpsertActivityDialog(ctx, &ActivityDialog{EntityID: "D3", Name: "CustOnly", Config: ActivityDialogConfig{Interface: OrderedIDList{InterfaceCustomer}}}, 1))
	_, _, _, _, err = svc.loadEnrolledDialog(ctx, tid, "D3", InterfaceAgent)
	assert.ErrorIs(t, err, ErrDialogForbidden)

	// Happy path.
	require.NoError(t, repo.UpsertActivityDialog(ctx, &ActivityDialog{EntityID: "D4", Name: "Agent Dlg", Config: ActivityDialogConfig{Interface: OrderedIDList{InterfaceAgent}}}, 1))
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: "A1", Name: "One", Config: ActivityConfig{ActivityDialog: OrderedIDList{"D4"}}}, 1))
	ticket, def, actID, dlg, err := svc.loadEnrolledDialog(ctx, tid, " D4 ", InterfaceAgent)
	require.NoError(t, err)
	assert.Equal(t, tid, ticket.ID)
	assert.Equal(t, "Process-Act", def.Process.EntityID)
	assert.Equal(t, "A1", actID)
	assert.Equal(t, "D4", dlg.EntityID)
	// GetActivityDialog delegates through the same path.
	_, err = svc.GetActivityDialog(ctx, tid, "D4", InterfaceAgent)
	require.NoError(t, err)
}

// --- Transition helpers -------------------------------------------------------

func TestZZ_TransitionMatcherAndGrouping(t *testing.T) {
	snap := &ticketSnapshot{Fields: map[string][]string{}}
	snap.add("Title", "Wanted Ticket")
	snap.add("PriorityID", "3")
	snap.add("Queue", "Postmaster")

	m := func(typ, match string) map[string]any { return map[string]any{"Type": typ, "Match": match} }
	assert.True(t, evaluateFieldMatcher("Title", m("String", "wanted ticket"), snap), "exact match is case-insensitive")
	assert.False(t, evaluateFieldMatcher("Title", m("String", "other"), snap))
	assert.True(t, evaluateFieldMatcher("Title", m("contains", "wanted"), snap))
	assert.False(t, evaluateFieldMatcher("Title", m("contains", ""), snap))
	assert.False(t, evaluateFieldMatcher("Missing", m("String", ""), snap), "absent field never exact-matches, even empty")
	assert.True(t, evaluateFieldMatcher("Missing", m("empty", ""), snap))
	assert.False(t, evaluateFieldMatcher("Title", m("empty", ""), snap))
	assert.True(t, evaluateFieldMatcher("Title", m("notempty", ""), snap))
	assert.True(t, evaluateFieldMatcher("PriorityID", m("numericgt", "2"), snap))
	assert.False(t, evaluateFieldMatcher("PriorityID", m("numericgt", "3"), snap))
	assert.True(t, evaluateFieldMatcher("PriorityID", m("numericgte", "3"), snap))
	assert.True(t, evaluateFieldMatcher("PriorityID", m("numericeq", "3"), snap))
	assert.False(t, evaluateFieldMatcher("PriorityID", m("numericeq", "x"), snap))
	assert.True(t, evaluateFieldMatcher("Title", m("in", "foo, Wanted Ticket"), snap))
	assert.False(t, evaluateFieldMatcher("Title", m("notstring", "wanted ticket"), snap))
	assert.True(t, evaluateFieldMatcher("Title", m("regexp", "^Wanted"), snap))
	assert.False(t, evaluateFieldMatcher("Title", m("regexp", "^Other"), snap))

	// Groups: vacuous fails closed; AND/OR/XOR linking.
	assert.False(t, evaluateConditionGroup(map[string]any{"Type": "and", "Fields": map[string]any{}}, snap))
	assert.True(t, evaluateConditionGroup(map[string]any{"Type": "and", "Fields": map[string]any{
		"Title": m("String", "wanted ticket"), "PriorityID": m("numericgt", "1"),
	}}, snap))
	assert.False(t, evaluateConditionGroup(map[string]any{"Type": "and", "Fields": map[string]any{
		"Title": m("String", "wanted ticket"), "PriorityID": m("numericgt", "9"),
	}}, snap))
	assert.True(t, evaluateConditionGroup(map[string]any{"Type": "or", "Fields": map[string]any{
		"Title": m("String", "nope"), "PriorityID": m("numericgt", "1"),
	}}, snap))
	assert.False(t, evaluateConditionGroup(map[string]any{"Type": "or", "Fields": map[string]any{
		"Title": m("String", "nope"), "PriorityID": m("numericgt", "9"),
	}}, snap))
	assert.True(t, evaluateConditionGroup(map[string]any{"Type": "xor", "Fields": map[string]any{
		"Title": m("String", "wanted ticket"), "PriorityID": m("numericgt", "9"),
	}}, snap))
	assert.False(t, evaluateConditionGroup(map[string]any{"Type": "xor", "Fields": map[string]any{
		"Title": m("String", "wanted ticket"), "PriorityID": m("numericgt", "1"),
	}}, snap))
	assert.False(t, evaluateConditionGroup(map[string]any{"Type": "and"}, snap))
	assert.False(t, evaluateConditionGroup(map[string]any{"Type": "and", "Fields": "not-a-map"}, snap))
	assert.False(t, evaluateConditionGroup(map[string]any{"Type": "and", "Fields": map[string]any{"Title": "not-a-map"}}, snap))

	// evaluateTransition: no condition always matches; malformed condition fails closed.
	has, matched := evaluateTransition(&Transition{}, snap)
	assert.False(t, has)
	assert.True(t, matched)
	has, matched = evaluateTransition(nil, snap)
	assert.False(t, has)
	assert.True(t, matched)
	bad := &Transition{Config: TransitionConfig{Condition: map[string]any{"1": "nope"}}}
	has, matched = evaluateTransition(bad, snap)
	assert.True(t, has)
	assert.False(t, matched, "non-empty but unevaluable condition must not disable the guard")
	good := &Transition{Config: TransitionConfig{Condition: map[string]any{
		"1": map[string]any{"Type": "and", "Fields": map[string]any{"Title": m("String", "wanted ticket")}},
	}}}
	has, matched = evaluateTransition(good, snap)
	assert.True(t, has)
	assert.True(t, matched)
	flat := &Transition{Config: TransitionConfig{Condition: map[string]any{
		"Type": "and", "Fields": map[string]any{"Title": m("String", "wanted ticket")},
	}}}
	has, matched = evaluateTransition(flat, snap)
	assert.True(t, has)
	assert.True(t, matched)
	assert.Equal(t, true, combineBoolResults("and", []bool{true, true}))
	assert.False(t, combineBoolResults("or", []bool{false}))
	assert.True(t, combineBoolResults("bogus", []bool{true}))
}

func TestZZ_EvaluateAndAdvance_NoTransitionAvailable(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	// Unknown ticket id -> error from load.
	_, err := svc.EvaluateAndAdvance(ctx, 4242, 1)
	assert.Error(t, err)
}

// --- Importer errors ----------------------------------------------------------

func TestZZ_ImportOTRSYAMLErrors(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	_, err := svc.ImportYAML(ctx, []byte(""), ImportOptions{UserID: 1})
	assert.Error(t, err)
	_, err = svc.ImportYAML(ctx, []byte("not: [valid"), ImportOptions{UserID: 1})
	assert.Error(t, err)
	_, err = svc.ImportYAML(ctx, []byte(`{"Process":{"EntityID":"P","Name":"P"}}`), ImportOptions{UserID: 1})
	assert.Error(t, err) // missing state
	var nilSvc *Service
	_, err = nilSvc.ImportYAML(ctx, []byte("{}"), ImportOptions{})
	assert.Error(t, err)
	_, err = nilSvc.StartProcess(ctx, 1, "P", 1)
	assert.Error(t, err)
	_, err = nilSvc.LoadProcess(ctx, "P")
	assert.Error(t, err)
	assert.Error(t, nilSvc.DeleteProcess(ctx, "P"))
	assert.Nil(t, nilSvc.Repository())
	_ = errors.Is
	_ = fmt.Sprint()
	_ = time.Now
}
