package process

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/customfields"
)

func TestWave3DialogScalarHelpers(t *testing.T) {
	assert.Equal(t, InterfaceCustomer, normalizeInterface(" CustomerInterface "))
	assert.Equal(t, InterfaceCustomer, normalizeInterface("customer"))
	assert.Equal(t, InterfaceAgent, normalizeInterface(""))
	assert.Equal(t, InterfaceAgent, normalizeInterface("agent"))
	assert.False(t, dialogAllowedForInterface(nil, InterfaceAgent))
	dlg := &ActivityDialog{Config: ActivityDialogConfig{}}
	assert.True(t, dialogAllowedForInterface(dlg, InterfaceAgent))
	assert.False(t, dialogAllowedForInterface(dlg, InterfaceCustomer))
	dlg.Config.Interface = []string{"CustomerInterface"}
	assert.True(t, dialogAllowedForInterface(dlg, InterfaceCustomer))
	assert.False(t, dialogAllowedForInterface(dlg, InterfaceAgent))
	assert.True(t, isCustomerDisallowedField(" Queue "))
	assert.True(t, isCustomerDisallowedField("SLA"))
	assert.False(t, isCustomerDisallowedField("Title"))

	assert.Nil(t, orderedDialogFields(nil))
	assert.Nil(t, orderedDialogFields(&ActivityDialog{}))
	fields := orderedDialogFields(&ActivityDialog{Config: ActivityDialogConfig{
		FieldOrder: []string{"B", "missing", "A", "B"},
		Fields: map[string]any{
			"A": map[string]any{"Display": "1", "DefaultValue": " dflt ", "DescriptionShort": "short", "DescriptionLong": "long", "Config": map[string]any{"x": 1}},
			"B": map[string]any{"display": int64(2)},
			"C": "not-a-map",
		},
	}})
	require.Len(t, fields, 3)
	assert.Equal(t, "B", fields[0].Key)
	assert.Equal(t, 2, fields[0].Display)
	assert.True(t, fields[0].HasDisplay)
	assert.Equal(t, "A", fields[1].Key)
	assert.Equal(t, "dflt", fields[1].DefaultValue)
	assert.Equal(t, "short", fields[1].DescriptionShort)
	assert.Equal(t, "long", fields[1].DescriptionLong)
	assert.Equal(t, map[string]any{"x": 1}, fields[1].Config)
	assert.Equal(t, "C", fields[2].Key)
	assert.Equal(t, DisplayOptional, fields[2].Display)
	assert.False(t, fields[2].HasDisplay)

	assert.Equal(t, int(1), func() int { v, _ := parseDisplayInt(int(1)); return v }())
	v, ok := parseDisplayInt(float64(3.9))
	assert.True(t, ok)
	assert.Equal(t, 3, v)
	v, ok = parseDisplayInt(" 4 ")
	assert.True(t, ok)
	assert.Equal(t, 4, v)
	_, ok = parseDisplayInt("nope")
	assert.False(t, ok)
	_, ok = parseDisplayInt(nil)
	assert.False(t, ok)
	assert.Equal(t, "", scalarString(nil))
	assert.Equal(t, "x", scalarString(" x "))
	assert.Equal(t, "1", scalarString(true))
	assert.Equal(t, "0", scalarString(false))
	assert.Equal(t, "42", scalarString(42))
	assert.True(t, parseCheckboxBool("YES"))
	assert.True(t, parseCheckboxBool(2))
	assert.False(t, parseCheckboxBool("no"))
	assert.False(t, parseCheckboxBool(nil))
	assert.Equal(t, []string{"a", "b"}, toStringSlice([]string{" a ", "", "b"}))
	assert.Equal(t, []string{"1", "x"}, toStringSlice([]any{1, " x ", ""}))
	assert.Equal(t, []string{"a", "b"}, toStringSlice("a, b,,"))
	assert.Nil(t, toStringSlice(42))
	assert.Nil(t, toStringSlice(nil))
	assert.True(t, isEmptyValue(nil))
	assert.True(t, isEmptyValue(" "))
	assert.True(t, isEmptyValue([]string{}))
	assert.False(t, isEmptyValue(0))
	assert.False(t, isEmptyValue("x"))
	assert.True(t, parseConfigBool(map[string]any{"flag": "on"}, "Flag", false))
	assert.False(t, parseConfigBool(nil, "flag", false))
	assert.True(t, parseConfigBool(map[string]any{}, "flag", true))
	tm, err := parseFlexibleDateTime("2026-01-02T03:04:05Z")
	require.NoError(t, err)
	assert.Equal(t, 2026, tm.Year())
	tm, err = parseFlexibleDateTime("2026-01-02 03:04")
	require.NoError(t, err)
	assert.Equal(t, 3, tm.Hour())
	_, err = parseFlexibleDateTime("not-a-date")
	require.Error(t, err)
}

func TestWave3DialogRegexAndCoerce(t *testing.T) {
	assert.NoError(t, checkRegExWithTimeout("", "anything", "m"))
	assert.NoError(t, checkRegExWithTimeout(`^\d+$`, "123", "bad"))
	require.ErrorContains(t, checkRegExWithTimeout(`^\d+$`, "abc", "bad digits"), "bad digits")
	require.Error(t, checkRegExWithTimeout("[invalid", "x", ""))
	assert.NoError(t, checkRegExWithTimeout(`^\d+$`, "123", ""))

	// coerceCustomFieldValue branches.
	assert.Nil(t, func() any { v, _ := coerceCustomFieldValue(&customfields.FieldDef{}, nil); return v }())
	v, err := coerceCustomFieldValue(&customfields.FieldDef{FieldType: customfields.FieldInteger, Label: "Count"}, " 42 ")
	require.NoError(t, err)
	assert.Equal(t, int64(42), v)
	_, err = coerceCustomFieldValue(&customfields.FieldDef{FieldType: customfields.FieldInteger, Label: "Count"}, "x")
	require.ErrorContains(t, err, "must be an integer")
	v, err = coerceCustomFieldValue(&customfields.FieldDef{FieldType: customfields.FieldDecimal, Label: "Amt"}, "1.5")
	require.NoError(t, err)
	assert.Equal(t, 1.5, v)
	_, err = coerceCustomFieldValue(&customfields.FieldDef{FieldType: customfields.FieldDecimal, Label: "Amt"}, "x")
	require.ErrorContains(t, err, "valid number")
	v, err = coerceCustomFieldValue(&customfields.FieldDef{FieldType: customfields.FieldBoolean}, "yes")
	require.NoError(t, err)
	assert.Equal(t, true, v)
	v, err = coerceCustomFieldValue(&customfields.FieldDef{FieldType: customfields.FieldMultiSelect}, "a, b,, c")
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "c"}, v)
	v, err = coerceCustomFieldValue(&customfields.FieldDef{FieldType: customfields.FieldMultiSelect}, []any{"x", " y "})
	require.NoError(t, err)
	assert.Equal(t, []string{"x", "y"}, v)
	_, err = coerceCustomFieldValue(&customfields.FieldDef{FieldType: customfields.FieldEmail, Label: "Mail"}, "not-email")
	require.ErrorContains(t, err, "valid email")
	v, err = coerceCustomFieldValue(&customfields.FieldDef{FieldType: customfields.FieldText}, " hello ")
	require.NoError(t, err)
	assert.Equal(t, "hello", v)
	// Non-string raw passes through except multiselect.
	v, err = coerceCustomFieldValue(&customfields.FieldDef{FieldType: customfields.FieldInteger}, 7)
	require.NoError(t, err)
	assert.Equal(t, 7, v)
}

func TestWave3ExtractSubmittedAndArticleInput(t *testing.T) {
	entry := parsedDialogField{Key: "Title"}
	v, ok := extractSubmittedValue(map[string]any{"Title": "Hello"}, entry)
	assert.True(t, ok)
	assert.Equal(t, "Hello", v)
	v, ok = extractSubmittedValue(map[string]any{"Title[]": []string{"a"}}, entry)
	assert.True(t, ok)
	assert.Equal(t, []string{"a"}, v)
	_, ok = extractSubmittedValue(nil, entry)
	assert.False(t, ok)
	_, ok = extractSubmittedValue(map[string]any{"Other": 1}, entry)
	assert.False(t, ok)
	// DynamicField fallback keys.
	dyn := parsedDialogField{Key: "DynamicField_Priority"}
	v, ok = extractSubmittedValue(map[string]any{"Priority": "high"}, dyn)
	assert.True(t, ok)
	assert.Equal(t, "high", v)

	subj, body, vis, present := extractArticleInput(map[string]any{}, entry, InterfaceAgent)
	assert.False(t, present)
	_ = subj
	_ = body
	_ = vis
}

func TestWave3AvailableDialogsAndTransitions(t *testing.T) {
	def := &ProcessDefinition{
		Activities: map[string]*Activity{
			"A1": {EntityID: "A1", Config: ActivityConfig{ActivityDialog: []string{" D1 ", "D1", "", "missing", "D2"}}},
		},
		ActivityDialogs: map[string]*ActivityDialog{
			"D1": {EntityID: "D1", Name: "One", Config: ActivityDialogConfig{Interface: []string{"AgentInterface"}, Fields: map[string]any{"Title": map[string]any{}}}},
			"D2": {EntityID: "D2", Name: "Two", Config: ActivityDialogConfig{Interface: []string{"CustomerInterface"}}},
		},
	}
	assert.Nil(t, buildAvailableDialogs(nil, "A1", InterfaceAgent))
	assert.Nil(t, buildAvailableDialogs(def, "nope", InterfaceAgent))
	agent := buildAvailableDialogs(def, "A1", InterfaceAgent)
	require.Len(t, agent, 1)
	assert.Equal(t, "D1", agent[0].EntityID)
	assert.Equal(t, 1, agent[0].FieldCount)
	cust := buildAvailableDialogs(def, "A1", InterfaceCustomer)
	require.Len(t, cust, 1)
	assert.Equal(t, "D2", cust[0].EntityID)

	trs := buildAvailableTransitions(def, "A1")
	assert.Empty(t, trs)
	def.Process.Config.Path = map[string]map[string]PathStep{"A1": {"T1": {ActivityEntityID: "A2"}, "T2": {ActivityEntityID: "A3"}}}
	trs = buildAvailableTransitions(def, "A1")
	require.Len(t, trs, 2)
	assert.Equal(t, "T1", trs[0].TransitionEntityID)
	assert.Equal(t, "A1", activityDisplayName(def, "A1"))
	assert.Equal(t, "missing", activityDisplayName(def, "missing"))
	assert.Equal(t, "T1", transitionDisplayName(def, "T1"))
	assert.Equal(t, "missing", transitionDisplayName(def, "missing"))
	assert.Contains(t, formatDynamicFieldHistoryName("F", "v", "o"), "F")
	assert.Contains(t, formatDynamicFieldHistoryName("F", "v", "o"), "v")
	assert.Equal(t, []any{1, 2}, fieldIDsAsAny([]int{1, 2}))
	assert.Equal(t, []any{}, fieldIDsAsAny(nil))
	// Sorted transition IDs deterministic.
	m := map[string]PathStep{"b": {}, "a": {}, "c": {}}
	assert.Equal(t, []string{"a", "b", "c"}, sortedProcessTransitionIDs(m))
	// actionShortModule.
	assert.Equal(t, "Foo", actionShortModule("Kernel::System::Foo"))
	assert.Equal(t, "Plain", actionShortModule(" Plain "))
	assert.Equal(t, "", actionShortModule("  "))
	assert.Equal(t, 2, firstPositiveInt(0, 2, 3))
	assert.Equal(t, 0, firstPositiveInt(0, -1))
	assert.Equal(t, 5, firstPositiveInt(5))
}

func TestWave3TransitionEvaluationPure(t *testing.T) {
	snap := &ticketSnapshot{Ticket: &models.Ticket{ID: 7, TicketNumber: "1007", Title: "Help"}, Fields: map[string][]string{}, StateName: "open"}
	snap.add("State", "open")
	snap.add("Queue", "Postmaster")
	snap.add("Priority", "3")
	snap.add("Title", "Help")
	assert.Nil(t, (*ticketSnapshot)(nil).get("State"))
	assert.Equal(t, "open", snap.get("state")[0])
	assert.Equal(t, "open", snap.get(" State ")[0])
	assert.Equal(t, "Help open", snap.interpolateTokens("Help <OTRS_TICKET_State>"))
	assert.Contains(t, snap.interpolateTokens("Ticket <OTRS_TICKET_TicketNumber> id <OTRS_TICKET_TicketID>"), "1007")
	assert.Equal(t, "plain", snap.interpolateTokens("plain"))

	// Matchers.
	assert.True(t, evaluateFieldMatcher("State", map[string]any{"Type": "String", "Match": "OPEN"}, snap))
	assert.False(t, evaluateFieldMatcher("State", map[string]any{"Type": "String", "Match": "closed"}, snap))
	assert.True(t, evaluateFieldMatcher("Missing", map[string]any{"Type": "Empty"}, snap))
	assert.True(t, evaluateFieldMatcher("State", map[string]any{"Type": "NotEmpty"}, snap))
	assert.True(t, evaluateFieldMatcher("State", map[string]any{"Type": "NotString", "Match": "closed"}, snap))
	assert.False(t, evaluateFieldMatcher("State", map[string]any{"Type": "NotString", "Match": "open"}, snap))
	assert.True(t, evaluateFieldMatcher("Queue", map[string]any{"Type": "In", "Match": "Support, Postmaster"}, snap))
	assert.False(t, evaluateFieldMatcher("Queue", map[string]any{"Type": "In", "Match": "Support"}, snap))
	assert.True(t, evaluateFieldMatcher("Title", map[string]any{"Type": "Contains", "Match": "ELP"}, snap))
	assert.False(t, evaluateFieldMatcher("Title", map[string]any{"Type": "Contains", "Match": ""}, snap))
	assert.True(t, evaluateFieldMatcher("State", map[string]any{"Type": "Regex", "Match": "^o"}, snap))
	assert.False(t, evaluateFieldMatcher("State", map[string]any{"Type": "Regexp", "Match": "^z"}, snap))
	assert.True(t, evaluateFieldMatcher("Priority", map[string]any{"Type": "NumericEq", "Match": "3"}, snap))
	assert.True(t, evaluateFieldMatcher("Priority", map[string]any{"Type": "NumericGT", "Match": "2"}, snap))
	assert.False(t, evaluateFieldMatcher("Priority", map[string]any{"Type": "NumericGT", "Match": "3"}, snap))
	assert.True(t, evaluateFieldMatcher("Priority", map[string]any{"Type": "NumericGTE", "Match": "3"}, snap))
	assert.True(t, evaluateFieldMatcher("Priority", map[string]any{"Type": "NumericLT", "Match": "4"}, snap))
	assert.True(t, evaluateFieldMatcher("Priority", map[string]any{"Type": "NumericLTE", "Match": "3"}, snap))
	assert.False(t, evaluateFieldMatcher("Priority", map[string]any{"Type": "NumericEq", "Match": "nan"}, snap))
	assert.True(t, combineBoolResults("or", []bool{false, true}))
	assert.False(t, combineBoolResults("or", []bool{false}))
	assert.True(t, combineBoolResults("xor", []bool{true, false}))
	assert.False(t, combineBoolResults("xor", []bool{true, true}))
	assert.True(t, combineBoolResults("and", []bool{true, true}))
	assert.False(t, combineBoolResults("and", []bool{true, false}))
	assert.True(t, combineBoolResults("and", nil))

	has, matched := evaluateTransition(nil, snap)
	assert.False(t, has)
	assert.True(t, matched)
	flat := &Transition{Config: TransitionConfig{Condition: map[string]any{"Type": "and", "Fields": map[string]any{"State": map[string]any{"Type": "String", "Match": "open"}}}}}
	has, matched = evaluateTransition(flat, snap)
	assert.True(t, has)
	assert.True(t, matched)
	grouped := &Transition{Config: TransitionConfig{Condition: map[string]any{"G1": map[string]any{"Type": "and", "Fields": map[string]any{"State": map[string]any{"Type": "String", "Match": "closed"}}}}}}
	has, matched = evaluateTransition(grouped, snap)
	assert.True(t, has)
	assert.False(t, matched)
	// Malformed group fails closed.
	bad := &Transition{Config: TransitionConfig{Condition: map[string]any{"G1": "not-a-map"}}}
	has, matched = evaluateTransition(bad, snap)
	assert.True(t, has)
	assert.False(t, matched)
	// Direct Match shorthand group.
	direct := &Transition{Config: TransitionConfig{Condition: map[string]any{"State": map[string]any{"Match": "open"}}}}
	has, matched = evaluateTransition(direct, snap)
	assert.True(t, has)
	assert.True(t, matched)
}

func TestWave3RepositoryNilAndBasicAccessors(t *testing.T) {
	ctx := context.Background()
	var nilRepo *Repository
	_, _, err := nilRepo.ensureReady(ctx)
	require.Error(t, err)
	assert.False(t, isSQLiteDB(nil))
	db := newProcessSQLiteDB(t)
	assert.True(t, isSQLiteDB(db))
	repo := NewRepository(db)
	assert.NotNil(t, repo)
	// updateExistingOrInsert: insert success, lookup-error fallback, update path.
	require.NoError(t, updateExistingOrInsert(func() error { return nil }, func() (int, bool, error) { return 0, false, nil }, func(int) error { return errors.New("unused") }))
	updated := 0
	require.NoError(t, updateExistingOrInsert(func() error { return errors.New("dup") }, func() (int, bool, error) { return 9, true, nil }, func(id int) error { updated = id; return nil }))
	assert.Equal(t, 9, updated)
	require.Error(t, updateExistingOrInsert(func() error { return errors.New("boom") }, func() (int, bool, error) { return 0, false, nil }, func(int) error { return nil }))
	require.Error(t, updateExistingOrInsert(func() error { return errors.New("boom") }, func() (int, bool, error) { return 0, false, errors.New("lookup") }, func(int) error { return nil }))

	svc := NewService(db)
	assert.NotNil(t, svc.Repository())
	// Missing entities.
	_, err = repo.GetActivity(ctx, "missing")
	require.Error(t, err)
	_, err = repo.GetActivityDialog(ctx, "missing")
	require.Error(t, err)
	_, err = repo.GetTransition(ctx, "missing")
	require.Error(t, err)
	_, err = repo.GetTransitionAction(ctx, "missing")
	require.Error(t, err)
	_, err = repo.GetProcessTemplate(ctx, "missing")
	require.Error(t, err)
	// Preferences round trip.
	require.NoError(t, repo.SetProcessPreference(ctx, "Process-X", "k", "v1"))
	prefs, err := repo.GetProcessPreferences(ctx, "Process-X")
	require.NoError(t, err)
	assert.Equal(t, "v1", prefs["k"])
	require.NoError(t, repo.SetProcessPreference(ctx, "Process-X", "k", "v2"))
	prefs, _ = repo.GetProcessPreferences(ctx, "Process-X")
	assert.Equal(t, "v2", prefs["k"])
	require.NoError(t, repo.DeleteProcessPreference(ctx, "Process-X", "k"))
	prefs, _ = repo.GetProcessPreferences(ctx, "Process-X")
	assert.Empty(t, prefs)
	// Ticket process fields on ticket without process.
	tid := insertSQLiteTicket(t, db, "W3-1")
	proc, act, err := repo.GetTicketProcessFields(ctx, tid)
	require.NoError(t, err)
	assert.Empty(t, proc)
	assert.Empty(t, act)
	// Service-level nil / invalid guards.
	var nilSvc *Service
	_, err = nilSvc.ListProcesses(ctx, false)
	require.Error(t, err)
	status0, err := svc.GetTicketProcess(ctx, 0)
	require.NoError(t, err)
	assert.Nil(t, status0)
	statusMissing, err := svc.GetTicketProcess(ctx, 99999)
	require.NoError(t, err)
	assert.Nil(t, statusMissing) // unenrolled ticket: nil status, no error
	_, err = svc.StartProcess(ctx, 0, "Process-X", 1)
	require.Error(t, err)
	_, err = svc.StepProcess(ctx, tid, "T1", 1)
	require.Error(t, err)
}

func TestWave3RepositoryUpsertsAndSync(t *testing.T) {
	ctx := context.Background()
	db := newProcessSQLiteDB(t)
	repo := NewRepository(db)
	// Activity/dialog/transition/action upsert + re-upsert (update path).
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: "A1", Name: "One"}, 1))
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: "A1", Name: "One Renamed"}, 1))
	got, err := repo.GetActivity(ctx, "A1")
	require.NoError(t, err)
	assert.Equal(t, "One Renamed", got.Name)
	require.NoError(t, repo.UpsertActivityDialog(ctx, &ActivityDialog{EntityID: "D1", Name: "Dlg"}, 1))
	require.NoError(t, repo.UpsertActivityDialog(ctx, &ActivityDialog{EntityID: "D1", Name: "Dlg2"}, 1))
	gotD, err := repo.GetActivityDialog(ctx, "D1")
	require.NoError(t, err)
	assert.Equal(t, "Dlg2", gotD.Name)
	require.NoError(t, repo.UpsertTransition(ctx, &Transition{EntityID: "T1", Name: "Go"}, 1))
	require.NoError(t, repo.UpsertTransition(ctx, &Transition{EntityID: "T1", Name: "Go2"}, 1))
	gotT, err := repo.GetTransition(ctx, "T1")
	require.NoError(t, err)
	assert.Equal(t, "Go2", gotT.Name)
	require.NoError(t, repo.UpsertTransitionAction(ctx, &TransitionAction{EntityID: "ACT1", Name: "Act"}, 1))
	gotA, err := repo.GetTransitionAction(ctx, "ACT1")
	require.NoError(t, err)
	assert.Equal(t, "Act", gotA.Name)
	// Entity sync idempotent-ish: set twice, no error.
	require.NoError(t, repo.SetEntitySync(ctx, "Activity", "A1", "synced"))
	require.NoError(t, repo.SetEntitySync(ctx, "Activity", "A1", "pending"))
}

func TestWave3StartAndStepProcessFlow(t *testing.T) {
	ctx := context.Background()
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	seedSQLiteProcess(t, svc, "W3Proc", false)
	tid := insertSQLiteTicket(t, db, "W3-Flow")
	status, err := svc.StartProcess(ctx, tid, "W3Proc", 1)
	require.NoError(t, err)
	assert.Equal(t, "W3Proc-A1", status.ActivityEntityID)
	status, err = svc.StepProcess(ctx, tid, "W3Proc-T12", 1)
	require.NoError(t, err)
	assert.Equal(t, "W3Proc-A2", status.ActivityEntityID)
	status, err = svc.StepProcess(ctx, tid, "W3Proc-T23", 1)
	require.NoError(t, err)
	assert.Equal(t, "W3Proc-A3", status.ActivityEntityID)
	// No outgoing transitions from terminal activity.
	_, err = svc.StepProcess(ctx, tid, "W3Proc-T12", 1)
	require.Error(t, err)
	// GetTicketProcess reflects final activity.
	status, err = svc.GetTicketProcess(ctx, tid)
	require.NoError(t, err)
	assert.Equal(t, "W3Proc-A3", status.ActivityEntityID)
	// Interface variant: customer sees same enrollment.
	status, err = svc.GetTicketProcessForInterface(ctx, tid, "customer")
	require.NoError(t, err)
	assert.NotNil(t, status)
}

func TestWave3TemplatesServiceAndImporter(t *testing.T) {
	ctx := context.Background()
	db := newProcessSQLiteDB(t)
	// sql-converted: SQLite-only test fixture
	_, _ = db.Exec(`ALTER TABLE pm_process_template ADD COLUMN create_by INTEGER`)
	// sql-converted: SQLite-only test fixture
	_, _ = db.Exec(`ALTER TABLE pm_process_template ADD COLUMN change_by INTEGER`)
	svc := NewService(db)
	require.NoError(t, svc.Repository().UpsertProcess(ctx, &Process{EntityID: "Process-T", Name: "T", StateEntityID: StateActive, Config: ProcessConfig{StartActivity: "A1"}}, 1))
	// Save template (new ID generated), list, get, delete.
	saved, err := svc.SaveProcessTemplate(ctx, ProcessTemplateUpsertRequest{
		ProcessEntityID: "Process-T", Name: "Welcome", ValidID: new(1),
		Config: ProcessTemplateConfig{Title: "Hello {{name}}", Subject: "Sub"},
	}, 1)
	require.NoError(t, err)
	assert.NotEmpty(t, saved.EntityID)
	list, err := svc.ListProcessTemplates(ctx, "Process-T", true)
	require.NoError(t, err)
	assert.Len(t, list, 1)
	got, err := svc.GetProcessTemplate(ctx, saved.EntityID)
	require.NoError(t, err)
	assert.Equal(t, "Welcome", got.Name)
	// Update same ID.
	_, err = svc.SaveProcessTemplate(ctx, ProcessTemplateUpsertRequest{
		EntityID: saved.EntityID, ProcessEntityID: "Process-T", Name: "Welcome v2", ValidID: new(1),
		Config: ProcessTemplateConfig{Title: "Hello v2"},
	}, 1)
	require.NoError(t, err)
	got, _ = svc.GetProcessTemplate(ctx, saved.EntityID)
	assert.Equal(t, "Welcome v2", got.Name)
	require.NoError(t, svc.DeleteProcessTemplate(ctx, saved.EntityID))
	_, err = svc.GetProcessTemplate(ctx, saved.EntityID)
	require.Error(t, err)
	require.Error(t, svc.DeleteProcessTemplate(ctx, saved.EntityID))
	// extractTemplatePlaceholders across all fields.
	ph := extractTemplatePlaceholders(ProcessTemplateConfig{
		Title: "{{b}} {{a}}", Subject: "{{a}}", Body: "x", CustomerUserID: "{{c}}",
		DynamicFields: map[string]string{"f": "{{d}}"},
		CustomFields:  map[string]any{"k": "{{e}}", "n": 1},
	})
	assert.Equal(t, []string{"a", "b", "c", "d", "e"}, ph)
	assert.Nil(t, extractTemplatePlaceholders(ProcessTemplateConfig{}))
	// Importer validation: dangling activity reference warns/errors.
	exp := &OTRSProcessExport{Process: Process{EntityID: "P1", Name: "P"}}
	_, err = validateExportReferences(exp)
	require.Error(t, err) // no activities at all -> dangling? assert error path only if it errors
	_ = exp
	// Parse invalid YAML/JSON.
	_, _, err = ParseOTRSExport([]byte("{{{ not valid"))
	require.Error(t, err)
}

func TestWave3MapInputTypesAndLoadEnrolledErrors(t *testing.T) {
	assert.Equal(t, "text", mapOTRSDynamicFieldInputType("Text"))
	assert.Equal(t, "text", mapOTRSDynamicFieldInputType(""))
	assert.Equal(t, "text", mapCustomFieldInputType("Text"))
	assert.Equal(t, "text", mapCustomFieldInputType("unknown"))
	// GetActivityDialog guards.
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	_, err := svc.GetActivityDialog(ctx, 0, "D1", "agent")
	require.Error(t, err)
	_, err = svc.GetActivityDialog(ctx, 99999, "D1", "agent")
	require.Error(t, err)
	var nilSvc *Service
	_, err = nilSvc.GetActivityDialog(ctx, 1, "D1", "agent")
	require.Error(t, err)
	_, err = nilSvc.SubmitActivityDialog(ctx, DialogSubmitRequest{TicketID: 1})
	require.Error(t, err)
	_, err = svc.SubmitActivityDialog(ctx, DialogSubmitRequest{TicketID: 0})
	require.Error(t, err)
	// LoadProcess missing.
	_, err = svc.LoadProcess(ctx, "missing")
	require.Error(t, err)
	err = svc.DeleteProcess(ctx, "missing")
	require.Error(t, err)
}
