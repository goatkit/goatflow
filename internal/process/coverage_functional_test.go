package process

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/customfields"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/repository"
)

// TestListProcesses_SummariesAndActiveFilter pins the admin listing: counts of
// activities/transitions derived from the config, state labels, and the
// activeOnly filter.
func TestListProcesses_SummariesAndActiveFilter(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()

	require.NoError(t, svc.Repository().UpsertProcess(ctx, &Process{
		EntityID: "Process-List-A", Name: "Alpha", StateEntityID: StateActive,
		Config: ProcessConfig{
			Description:   "listed",
			StartActivity: "A1",
			Path: map[string]map[string]PathStep{
				"A1": {"T12": {ActivityEntityID: "A2"}, "T13": {ActivityEntityID: "A3"}},
			},
		},
	}, 1))
	require.NoError(t, svc.Repository().UpsertProcess(ctx, &Process{
		EntityID: "Process-List-B", Name: "Beta", StateEntityID: StateInactive,
		Config: ProcessConfig{StartActivity: "B1"},
	}, 1))

	all, err := svc.ListProcesses(ctx, false)
	require.NoError(t, err)
	require.Len(t, all, 2)
	// Ordered by name.
	assert.Equal(t, "Alpha", all[0].Name)
	assert.Equal(t, "Active", all[0].StateLabel)
	assert.Equal(t, "listed", all[0].Description)
	assert.Equal(t, "A1", all[0].StartActivity)
	// A1 start + A2/A3 targets, plus the transition sources.
	assert.Equal(t, 3, all[0].ActivityCount)
	assert.Equal(t, 2, all[0].TransitionCount)
	assert.Equal(t, "Inactive", all[1].StateLabel)

	active, err := svc.ListProcesses(ctx, true)
	require.NoError(t, err)
	require.Len(t, active, 1)
	assert.Equal(t, "Process-List-A", active[0].EntityID)
}

func TestTruncateHistoryName(t *testing.T) {
	assert.Equal(t, "short", truncateHistoryName("short", 200))
	assert.Equal(t, "", truncateHistoryName("", 10))

	long := "abcdefghij" // 10 runes
	assert.Equal(t, "abcdefghij", truncateHistoryName(long, 10), "exact fit is untouched")
	got := truncateHistoryName(long, 7)
	assert.Equal(t, "abcd...", got)
	assert.LessOrEqual(t, len(got), 7)

	// Tiny budgets drop runes without splitting them.
	assert.Equal(t, "ab", truncateHistoryName("abc", 2))
	assert.Equal(t, "...", truncateHistoryName("🇬🇧xy", 4), "multi-byte runes are removed whole")

	// The ellipsis budget leaves room for exactly maxLen bytes.
	assert.Equal(t, "ä...", truncateHistoryName("äöüünde", 6))
}

func TestDialogValidationError_ErrorAndUnwrap(t *testing.T) {
	err := &DialogValidationError{FieldErrors: map[string]string{"B": "second", "A": "first"}}
	assert.Equal(t, "validation failed: A: first; B: second", err.Error())
	assert.ErrorIs(t, err, ErrDialogValidation)

	empty := &DialogValidationError{}
	assert.Equal(t, ErrDialogValidation.Error(), empty.Error())
	assert.ErrorIs(t, empty, ErrDialogValidation)

	var nilErr *DialogValidationError
	assert.Equal(t, ErrDialogValidation.Error(), nilErr.Error())
}

func TestStateLabel_Defaults(t *testing.T) {
	assert.Equal(t, "Active", StateLabel(StateActive))
	assert.Equal(t, "Unknown", StateLabel(""))
	assert.Equal(t, "S9", StateLabel("S9"))
	assert.True(t, IsValidState(StateFadeAway))
	assert.False(t, IsValidState("S9"))
}

func TestGenerateTemplateEntityID(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		id := generateTemplateEntityID()
		assert.Contains(t, id, "Template-")
		assert.NotEqual(t, "Template-", id)
		assert.False(t, seen[id], "entity IDs must not collide")
		seen[id] = true
	}
}

func TestInterpolateTemplateVars_CaseInsensitiveFallback(t *testing.T) {
	vars := map[string]string{"Employee": "Grace"}
	// Exact key wins.
	assert.Equal(t, "Hi Grace", interpolateTemplateVars("Hi {{Employee}}", vars))
	// Unknown-case key falls back to a case-insensitive match.
	assert.Equal(t, "Hi Grace", interpolateTemplateVars("Hi {{employee}}", vars))
	// Whitespace inside the braces is tolerated.
	assert.Equal(t, "Hi Grace", interpolateTemplateVars("Hi {{ employee }}", vars))
	// Unknown placeholders are left verbatim.
	assert.Equal(t, "{{missing}}", interpolateTemplateVars("{{missing}}", vars))
	assert.Equal(t, "", interpolateTemplateVars("", vars))
	assert.Equal(t, "raw", interpolateTemplateVars("raw", nil))
}

func TestCoerceCustomFieldValue(t *testing.T) {
	intDef := &customfields.FieldDef{Label: "Cost", FieldType: customfields.FieldInteger}
	decDef := &customfields.FieldDef{Label: "Rate", FieldType: customfields.FieldDecimal}
	boolDef := &customfields.FieldDef{Label: "Flag", FieldType: customfields.FieldBoolean}
	multiDef := &customfields.FieldDef{Label: "Tags", FieldType: customfields.FieldMultiSelect}
	emailDef := &customfields.FieldDef{Label: "Mail", FieldType: customfields.FieldEmail}
	textDef := &customfields.FieldDef{Label: "Note", FieldType: "text"}

	v, err := coerceCustomFieldValue(intDef, " 42 ")
	require.NoError(t, err)
	assert.EqualValues(t, int64(42), v)
	_, err = coerceCustomFieldValue(intDef, "abc")
	assert.Error(t, err)

	v, err = coerceCustomFieldValue(decDef, "1.5")
	require.NoError(t, err)
	assert.InDelta(t, 1.5, v, 1e-9)

	v, err = coerceCustomFieldValue(boolDef, "on")
	require.NoError(t, err)
	assert.Equal(t, true, v)

	v, err = coerceCustomFieldValue(multiDef, "a, b ,,c")
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "c"}, v)
	v, err = coerceCustomFieldValue(multiDef, " , ")
	require.NoError(t, err)
	assert.Nil(t, v)
	// Non-string slices pass through.
	v, err = coerceCustomFieldValue(multiDef, []any{"x", 5})
	require.NoError(t, err)
	assert.Equal(t, []string{"x", "5"}, v)

	v, err = coerceCustomFieldValue(emailDef, "a@b.com")
	require.NoError(t, err)
	assert.Equal(t, "a@b.com", v)
	_, err = coerceCustomFieldValue(emailDef, "not-an-email")
	assert.Error(t, err)

	// Blank and nil input clear the value.
	v, err = coerceCustomFieldValue(textDef, "   ")
	require.NoError(t, err)
	assert.Nil(t, v)
	v, err = coerceCustomFieldValue(textDef, nil)
	require.NoError(t, err)
	assert.Nil(t, v)
	// Plain text passes through trimmed.
	v, err = coerceCustomFieldValue(textDef, " hi ")
	require.NoError(t, err)
	assert.Equal(t, "hi", v)
}

func TestValidateAndBuildOTRSDynamicField(t *testing.T) {
	multi := &otrsDynamicFieldDef{
		Name: "Tags", FieldType: "Multiselect",
		Config: otrsDynamicFieldConfig{PossibleValues: map[string]string{"a": "A", "b": "B"}},
	}
	prep, err := validateAndBuildOTRSDynamicField(multi, []any{"a", " b "}, "old")
	require.NoError(t, err)
	assert.Equal(t, "a||b", prep.RawText)
	assert.Equal(t, "old", prep.OldText)
	_, err = validateAndBuildOTRSDynamicField(multi, []any{"zzz"}, "")
	assert.Error(t, err)

	drop := &otrsDynamicFieldDef{
		Name: "Color", FieldType: "Dropdown",
		Config: otrsDynamicFieldConfig{PossibleValues: map[string]string{"red": "Red"}},
	}
	prep, err = validateAndBuildOTRSDynamicField(drop, "red", "")
	require.NoError(t, err)
	assert.Equal(t, "red", prep.RawText)
	_, err = validateAndBuildOTRSDynamicField(drop, "green", "")
	assert.Error(t, err)

	check := &otrsDynamicFieldDef{Name: "Flag", FieldType: "Checkbox"}
	prep, err = validateAndBuildOTRSDynamicField(check, "1", "0")
	require.NoError(t, err)
	require.NotNil(t, prep.BoolInt)
	assert.Equal(t, int64(1), *prep.BoolInt)
	prep, err = validateAndBuildOTRSDynamicField(check, "no", "0")
	require.NoError(t, err)
	assert.Equal(t, int64(0), *prep.BoolInt)

	date := &otrsDynamicFieldDef{Name: "D", FieldType: "Date"}
	prep, err = validateAndBuildOTRSDynamicField(date, "2026-01-02", "")
	require.NoError(t, err)
	require.NotNil(t, prep.DateVal)
	assert.Equal(t, "2026-01-02", prep.RawText)
	_, err = validateAndBuildOTRSDynamicField(date, "yesterday", "")
	assert.Error(t, err)

	datetime := &otrsDynamicFieldDef{Name: "DT", FieldType: "DateTime"}
	prep, err = validateAndBuildOTRSDynamicField(datetime, "2026-01-02 10:30:00", "")
	require.NoError(t, err)
	assert.Equal(t, "2026-01-02 10:30:00", prep.RawText)
	_, err = validateAndBuildOTRSDynamicField(datetime, "nope", "")
	assert.Error(t, err)

	text := &otrsDynamicFieldDef{
		Name: "Code", FieldType: "Text",
		Config: otrsDynamicFieldConfig{
			MaxLength: 5,
			RegExList: []otrsRegExRule{{Value: `^AP-[0-9]+$`, ErrorMessage: "must be AP-NNN"}},
		},
	}
	prep, err = validateAndBuildOTRSDynamicField(text, "AP-12", "")
	require.NoError(t, err)
	assert.Equal(t, "AP-12", prep.RawText)
	_, err = validateAndBuildOTRSDynamicField(text, "AP-123456", "")
	assert.Error(t, err)
	_, err = validateAndBuildOTRSDynamicField(text, "XX-1", "")
	assert.Error(t, err)
}

func TestExtractSubmittedValue(t *testing.T) {
	values := map[string]any{
		"Title":                 "t",
		"Tags[]":                []any{"a"},
		"short":                 "s",
		"Cost":                  3,
		"DynamicField_Approved": "yes",
	}
	v, ok := extractSubmittedValue(values, parsedDialogField{Key: "Title"})
	assert.True(t, ok)
	assert.Equal(t, "t", v)

	// Array-suffixed keys resolve.
	v, ok = extractSubmittedValue(values, parsedDialogField{Key: "Tags"})
	assert.True(t, ok)
	assert.Equal(t, []any{"a"}, v)

	// DynamicField_/CustomField_ keys also resolve by their short name.
	v, ok = extractSubmittedValue(values, parsedDialogField{Key: "DynamicField_Approved"})
	assert.True(t, ok)
	assert.Equal(t, "yes", v)
	v, ok = extractSubmittedValue(map[string]any{"Approved": "y"}, parsedDialogField{Key: "DynamicField_Approved"})
	assert.True(t, ok)
	assert.Equal(t, "y", v)
	v, ok = extractSubmittedValue(map[string]any{"Cost": 1}, parsedDialogField{Key: "CustomField_Cost"})
	assert.True(t, ok)
	assert.Equal(t, 1, v)

	_, ok = extractSubmittedValue(values, parsedDialogField{Key: "Missing"})
	assert.False(t, ok)
	_, ok = extractSubmittedValue(nil, parsedDialogField{Key: "Title"})
	assert.False(t, ok)
}

func TestImportEntityHelpers(t *testing.T) {
	act := &Activity{EntityID: "A1", Name: "Start", Config: ActivityConfig{ActivityDialog: OrderedIDList{"D1"}}}
	assert.Equal(t, "A1", act.getImportEntityID())
	assert.Equal(t, "Start", act.getImportName())
	raw, err := act.marshalImportConfig()
	require.NoError(t, err)
	assert.Contains(t, string(raw), "D1")

	tr := &Transition{EntityID: "T1", Name: "Go", Config: TransitionConfig{ConditionLinking: "and"}}
	assert.Equal(t, "T1", tr.getImportEntityID())
	assert.Equal(t, "Go", tr.getImportName())
	_, err = tr.marshalImportConfig()
	require.NoError(t, err)

	ta := &TransitionAction{EntityID: "TA1", Name: "Act", Config: TransitionActionConfig{Module: "M", Config: map[string]any{"K": "V"}}}
	assert.Equal(t, "TA1", ta.getImportEntityID())
	assert.Equal(t, "Act", ta.getImportName())
	raw, err = ta.marshalImportConfig()
	require.NoError(t, err)
	assert.Contains(t, string(raw), "M")

	// The upsert helper refuses tables outside the fixed pm_* set.
	err = upsertNamedEntityTx(context.Background(), nil, "ticket", act, 1)
	assert.Error(t, err)
}

func TestUserExistsAndGroupMembership(t *testing.T) {
	db := auditNewSQLiteDB(t)
	auditSeedTicketBasics(t, db)
	svc := NewService(db)
	ctx := context.Background()

	assert.True(t, svc.userExists(ctx, 7))
	assert.False(t, svc.userExists(ctx, 999))

	_, err := db.Exec(database.ConvertPlaceholders(`INSERT INTO groups (id, name) VALUES (1, 'admin'), (2, 'agents')`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO group_user (user_id, group_id, permission_key) VALUES (7, 1, 'rw'), (7, 2, 'raw')`))
	require.NoError(t, err)

	assert.True(t, svc.userInGroup(ctx, 7, "admin"))
	assert.True(t, svc.userInGroup(ctx, 7, "ADMIN"), "group lookup is case-insensitive")
	assert.False(t, svc.userInGroup(ctx, 8, "admin"))
	assert.True(t, svc.userHasPermissionKey(ctx, 7, "raw"))
	assert.False(t, svc.userHasPermissionKey(ctx, 7, "rw "), "keys are trimmed but must match exactly")
}

func TestEnforceDialogAccess(t *testing.T) {
	db := auditNewSQLiteDB(t)
	auditSeedTicketBasics(t, db)
	svc := NewService(db)
	ctx := context.Background()

	_, err := db.Exec(database.ConvertPlaceholders(`INSERT INTO groups (id, name) VALUES (1, 'admin')`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO group_user (user_id, group_id, permission_key) VALUES (7, 1, 'rw')`))
	require.NoError(t, err)

	unlocked := &models.Ticket{ID: 1, TicketLockID: models.TicketUnlocked, UserID: new(7)}
	lockedBy7 := &models.Ticket{ID: 1, TicketLockID: models.TicketLocked, UserID: new(7)}

	// RequiredLock: unlocked ticket is refused; agent must be the lock holder.
	dlg := &ActivityDialog{EntityID: "D", Config: ActivityDialogConfig{RequiredLock: 1}}
	assert.ErrorIs(t, svc.enforceDialogAccess(ctx, unlocked, dlg, InterfaceAgent, 7), ErrDialogForbidden)
	assert.NoError(t, svc.enforceDialogAccess(ctx, lockedBy7, dlg, InterfaceAgent, 7))
	assert.ErrorIs(t, svc.enforceDialogAccess(ctx, lockedBy7, dlg, InterfaceAgent, 8), ErrDialogForbidden)
	// Customer submissions only require that anyone holds the lock.
	assert.NoError(t, svc.enforceDialogAccess(ctx, lockedBy7, dlg, InterfaceCustomer, 1))

	// Permission admin: needs membership.
	_, err = db.Exec(database.ConvertPlaceholders(`UPDATE group_user SET user_id = 8 WHERE user_id = 7`))
	require.NoError(t, err)
	adminDlg := &ActivityDialog{EntityID: "D", Config: ActivityDialogConfig{Permission: "admin"}}
	assert.ErrorIs(t, svc.enforceDialogAccess(ctx, lockedBy7, adminDlg, InterfaceAgent, 7), ErrDialogForbidden)
	assert.NoError(t, svc.enforceDialogAccess(ctx, lockedBy7, adminDlg, InterfaceAgent, 8))
	_, err = db.Exec(database.ConvertPlaceholders(`UPDATE group_user SET user_id = 7 WHERE user_id = 8`))
	require.NoError(t, err)

	// Permission agent: interface + existing user.
	agentDlg := &ActivityDialog{EntityID: "D", Config: ActivityDialogConfig{Permission: "agent"}}
	assert.NoError(t, svc.enforceDialogAccess(ctx, lockedBy7, agentDlg, InterfaceAgent, 7))
	assert.ErrorIs(t, svc.enforceDialogAccess(ctx, lockedBy7, agentDlg, InterfaceCustomer, 7), ErrDialogForbidden)
	assert.ErrorIs(t, svc.enforceDialogAccess(ctx, lockedBy7, agentDlg, InterfaceAgent, 999), ErrDialogForbidden)

	// Permission customer: customer interface only.
	custDlg := &ActivityDialog{EntityID: "D", Config: ActivityDialogConfig{Permission: "customer"}}
	assert.NoError(t, svc.enforceDialogAccess(ctx, lockedBy7, custDlg, InterfaceCustomer, 0))
	assert.ErrorIs(t, svc.enforceDialogAccess(ctx, lockedBy7, custDlg, InterfaceAgent, 7), ErrDialogForbidden)

	// Arbitrary permission_key must be held in some group.
	keyDlg := &ActivityDialog{EntityID: "D", Config: ActivityDialogConfig{Permission: "rw"}}
	assert.NoError(t, svc.enforceDialogAccess(ctx, lockedBy7, keyDlg, InterfaceAgent, 7))
	assert.ErrorIs(t, svc.enforceDialogAccess(ctx, lockedBy7, keyDlg, InterfaceAgent, 8), ErrDialogForbidden)

	// Unknown actors fail closed on non-empty permissions.
	assert.ErrorIs(t, svc.enforceDialogAccess(ctx, lockedBy7, adminDlg, InterfaceAgent, 0), ErrDialogForbidden)
	// Empty permission is unrestricted.
	open := &ActivityDialog{EntityID: "D", Config: ActivityDialogConfig{}}
	assert.NoError(t, svc.enforceDialogAccess(ctx, unlocked, open, InterfaceAgent, 0))
}

func TestQueryUserOptions(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO users (id, login, first_name, last_name, valid_id) VALUES (2, 'agent2', 'Ann', 'Lee', 1), (3, 'gone', 'X', 'Y', 2)`))
	require.NoError(t, err)

	opts, err := svc.queryUserOptions(context.Background())
	require.NoError(t, err)
	byValue := map[string]string{}
	for _, o := range opts {
		byValue[o.Value] = o.Label
	}
	assert.Contains(t, byValue, "1")
	assert.Contains(t, byValue, "2")
	assert.NotContains(t, byValue, "3", "invalid users are excluded")
}

func TestExecuteTransitionActions_TicketFieldModules(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	ticketRepo := repository.NewTicketRepository(db)

	_, err := db.Exec(database.ConvertPlaceholders(`INSERT INTO ticket_state (id, name, type_id, valid_id) VALUES (2, 'open', 1, 1)`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO users (id, login, valid_id) VALUES (2, 'agent2', 1)`))
	require.NoError(t, err)

	ticketID := insertSQLiteTicket(t, db, "TN-ACT-1")
	ticket, err := ticketRepo.GetByID(uint(ticketID))
	require.NoError(t, err)

	def := &ProcessDefinition{
		Process: Process{Name: "Act"},
		TransitionActions: map[string]*TransitionAction{
			"TA-State": {EntityID: "TA-State", Name: "State", Config: TransitionActionConfig{
				Module: "Kernel::System::ProcessManagement::TransitionAction::TicketStateSet",
				Config: map[string]any{"State": "open"},
			}},
			"TA-Owner": {EntityID: "TA-Owner", Name: "Owner", Config: TransitionActionConfig{
				Module: "Kernel::System::ProcessManagement::TransitionAction::TicketOwnerSet",
				Config: map[string]any{"Owner": "agent2"},
			}},
			"TA-Title": {EntityID: "TA-Title", Name: "Title", Config: TransitionActionConfig{
				Module: "Kernel::System::ProcessManagement::TransitionAction::TicketTitleSet",
				Config: map[string]any{"Title": "<OTRS_TICKET_TicketNumber> triaged"},
			}},
			"TA-Article": {EntityID: "TA-Article", Name: "Article", Config: TransitionActionConfig{
				Module: "Kernel::System::ProcessManagement::TransitionAction::TicketArticleCreate",
				Config: map[string]any{"Body": "auto note", "Subject": "<OTRS_TICKET_Title>"},
			}},
		},
	}

	executed, err := svc.executeTransitionActions(ctx, db, ticket, def,
		[]string{"TA-State", "TA-Owner", "TA-Title", "TA-Article", "TA-Missing"}, 1)
	require.NoError(t, err)
	require.Len(t, executed, 4, "unknown action IDs are skipped silently")
	assert.Equal(t, "State=open", executed[0])
	assert.Equal(t, "Owner=agent2", executed[1])
	assert.Equal(t, "Title updated", executed[2])
	assert.Contains(t, executed[3], "Article #")

	var stateID, ownerID int
	var title string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT ticket_state_id, user_id, title FROM ticket WHERE id = ?`), ticketID).Scan(&stateID, &ownerID, &title))
	assert.Equal(t, 2, stateID)
	assert.Equal(t, 2, ownerID)
	assert.Equal(t, "TN-ACT-1 triaged", title)

	var body string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`
		SELECT a_body FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`), ticketID).Scan(&body))
	assert.Equal(t, "auto note", body)

	// One action history row per executed action.
	var histCount int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`
		SELECT COUNT(*) FROM ticket_history th
		JOIN ticket_history_type tht ON tht.id = th.history_type_id
		WHERE th.ticket_id = ? AND tht.name = 'ProcessTransitionAction'`), ticketID).Scan(&histCount))
	assert.Equal(t, 4, histCount)
}

func TestEvaluateAndAdvance_ConditionalTransitions(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	repo := svc.Repository()

	procID := "Process-EvalAdv"
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: procID + "-A1", Name: "Start"}, 1))
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: procID + "-A2", Name: "Next"}, 1))
	require.NoError(t, repo.UpsertTransition(ctx, &Transition{
		EntityID: procID + "-T12", Name: "Advance",
		Config: TransitionConfig{
			Condition: map[string]any{"1": map[string]any{
				"Type": "and",
				"Fields": map[string]any{
					"State": map[string]any{"Type": "String", "Match": "new"},
				},
			}},
		},
	}, 1))
	require.NoError(t, repo.UpsertProcess(ctx, &Process{
		EntityID: procID, Name: "Eval", StateEntityID: StateActive,
		Config: ProcessConfig{
			StartActivity: procID + "-A1",
			Path: map[string]map[string]PathStep{
				procID + "-A1": {procID + "-T12": {ActivityEntityID: procID + "-A2"}},
			},
		},
	}, 1))

	ticketID := insertSQLiteTicket(t, db, "TN-EVAL-1")
	_, err := svc.StartProcess(ctx, ticketID, procID, 1)
	require.NoError(t, err)

	// Ticket state is 'new' -> the conditional transition matches and steps.
	res, err := svc.EvaluateAndAdvance(ctx, ticketID, 1)
	require.NoError(t, err)
	assert.True(t, res.Stepped)
	assert.Equal(t, procID+"-T12", res.TransitionEntityID)
	require.NotNil(t, res.Status)
	assert.Equal(t, procID+"-A2", res.Status.ActivityEntityID)

	// No further outgoing transitions -> nothing to advance.
	res, err = svc.EvaluateAndAdvance(ctx, ticketID, 1)
	require.NoError(t, err)
	assert.False(t, res.Stepped)
	require.NotNil(t, res.Status)
	assert.True(t, res.Status.IsComplete)

	// Guards.
	_, err = svc.EvaluateAndAdvance(ctx, 0, 1)
	assert.ErrorIs(t, err, ErrTicketNotFound)
	unenrolledID := insertSQLiteTicket(t, db, "TN-EVAL-UNENROLLED")
	_, err = svc.EvaluateAndAdvance(ctx, unenrolledID, 1)
	assert.ErrorIs(t, err, ErrTicketNotInProcess)

	// A ticket whose state no longer matches is left alone.
	ticketID2 := insertSQLiteTicket(t, db, "TN-EVAL-2")
	_, err = db.Exec(database.ConvertPlaceholders(`UPDATE ticket SET ticket_state_id = 2 WHERE id = ?`), ticketID2)
	require.NoError(t, err)
	_, err = svc.StartProcess(ctx, ticketID2, procID, 1)
	require.NoError(t, err)
	res, err = svc.EvaluateAndAdvance(ctx, ticketID2, 1)
	require.NoError(t, err)
	assert.False(t, res.Stepped, "condition on State='new' must not match state 2")
}

func TestBuildStepSLAStatus_BreachAndWarning(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()

	def := &ProcessDefinition{
		Process:     Process{EntityID: "P-SLA", Name: "SLA"},
		Activities:  map[string]*Activity{"A1": {EntityID: "A1", Name: "One"}},
		Preferences: map[string]string{},
	}
	ticketID := insertSQLiteTicket(t, db, "TN-SLA-STATUS-1")

	now := time.Now().UTC()
	// Notify time passed, deadline still in the future -> warning.
	require.NoError(t, svc.Repository().SetTicketStepSLAFields(ctx, ticketID,
		now.Add(-time.Hour).Unix(), now.Add(time.Hour).Unix(), now.Add(-time.Minute).Unix(), "", 1))
	st, err := svc.buildStepSLAStatus(ctx, def, ticketID, "A1", false)
	require.NoError(t, err)
	require.NotNil(t, st)
	assert.False(t, st.Breached)
	assert.True(t, st.Warning)
	assert.NotNil(t, st.DeadlineAt)
	assert.NotEmpty(t, st.DeadlineText)

	// Deadline passed -> breached, no warning.
	require.NoError(t, svc.Repository().SetTicketStepSLAFields(ctx, ticketID,
		now.Add(-2*time.Hour).Unix(), now.Add(-time.Minute).Unix(), now.Add(-90*time.Minute).Unix(), "", 1))
	st, err = svc.buildStepSLAStatus(ctx, def, ticketID, "A1", false)
	require.NoError(t, err)
	require.NotNil(t, st)
	assert.True(t, st.Breached)
	assert.False(t, st.Warning)

	// Completed steps report no deadline.
	st, err = svc.buildStepSLAStatus(ctx, def, ticketID, "A1", true)
	require.NoError(t, err)
	require.NotNil(t, st)
	assert.Nil(t, st.DeadlineAt)
}

func TestResolveTicketCalendar_Wrapper(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()

	_, err := db.Exec(database.ConvertPlaceholders(`
		UPDATE queue SET calendar_name = 'qcal' WHERE id = 1`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO sla (id, name, valid_id, calendar_name) VALUES (5, 'Sla5', 1, 'scal')`))
	require.NoError(t, err)

	assert.Equal(t, "override", svc.resolveTicketCalendar(ctx, &models.Ticket{QueueID: 1}, " override "))
	assert.Equal(t, "scal", svc.resolveTicketCalendar(ctx, &models.Ticket{QueueID: 1, SLAID: new(5)}, ""))
	assert.Equal(t, "qcal", svc.resolveTicketCalendar(ctx, &models.Ticket{QueueID: 1}, ""))
	assert.Equal(t, "", svc.resolveTicketCalendar(ctx, &models.Ticket{}, ""))
}

func TestApplyStepSLA_DeadlineAndTerminalClear(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()

	def := &ProcessDefinition{
		Process: Process{EntityID: "P-ApplySLA", Name: "Apply"},
		Activities: map[string]*Activity{"A1": {
			EntityID: "A1", Name: "One",
			Config: ActivityConfig{SLA: &StepSLAConfig{DeadlineMinutes: 30, NotifyPercent: 50}},
		}},
		Preferences: map[string]string{},
	}
	ticketID := insertSQLiteTicket(t, db, "TN-APPLY-SLA-1")
	ticket := &models.Ticket{ID: ticketID, TicketNumber: "TN-APPLY-SLA-1", QueueID: 1, TicketLockID: 1, TicketStateID: 1, TicketPriorityID: 1}

	entered := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	require.NoError(t, svc.applyStepSLA(ctx, ticket, def, "A1", false, entered, 1))

	fields, err := svc.Repository().GetTicketStepSLAFields(ctx, ticketID)
	require.NoError(t, err)
	assert.Equal(t, entered.Unix(), fields.EnteredAtUnix)
	// The default sqlite calendar has no working hours configured, so the
	// deadline can equal the entry time; it must never precede it.
	assert.GreaterOrEqual(t, fields.DeadlineUnix, fields.EnteredAtUnix)
	assert.GreaterOrEqual(t, fields.NotifyAtUnix, fields.EnteredAtUnix)
	assert.LessOrEqual(t, fields.NotifyAtUnix, fields.DeadlineUnix)

	// Terminal steps clear the deadline fields.
	require.NoError(t, svc.applyStepSLA(ctx, ticket, def, "A1", true, entered, 1))
	fields, err = svc.Repository().GetTicketStepSLAFields(ctx, ticketID)
	require.NoError(t, err)
	assert.Zero(t, fields.DeadlineUnix)
	assert.Zero(t, fields.NotifyAtUnix)
}

func TestEnsureProcessDynamicFieldsAndPreferences(t *testing.T) {
	db := newProcessSQLiteDB(t)
	repo := NewRepository(db)
	ctx := context.Background()

	procID, actID, err := repo.EnsureProcessDynamicFields(ctx, 0)
	require.NoError(t, err)
	assert.Greater(t, procID, 0)
	assert.Greater(t, actID, 0)

	// Idempotent: the same rows come back.
	procID2, actID2, err := repo.EnsureProcessDynamicFields(ctx, 1)
	require.NoError(t, err)
	assert.Equal(t, procID, procID2)
	assert.Equal(t, actID, actID2)

	// Enrolment writes both values; clearing the activity removes its row.
	ticketID := insertSQLiteTicket(t, db, "TN-ENSURE-1")
	require.NoError(t, repo.SetTicketProcessFields(ctx, ticketID, "Process-X", "Activity-X", 1))
	gotProc, gotAct, err := repo.GetTicketProcessFields(ctx, ticketID)
	require.NoError(t, err)
	assert.Equal(t, "Process-X", gotProc)
	assert.Equal(t, "Activity-X", gotAct)

	require.NoError(t, repo.SetTicketProcessFields(ctx, ticketID, "Process-X", "", 1))
	gotProc, gotAct, err = repo.GetTicketProcessFields(ctx, ticketID)
	require.NoError(t, err)
	assert.Equal(t, "Process-X", gotProc)
	assert.Equal(t, "", gotAct)

	// Preference lifecycle.
	require.NoError(t, repo.SetProcessPreference(ctx, "Process-X", "k1", "v1"))
	prefs, err := repo.GetProcessPreferences(ctx, "Process-X")
	require.NoError(t, err)
	assert.Equal(t, "v1", prefs["k1"])
	require.NoError(t, repo.DeleteProcessPreference(ctx, "Process-X", "k1"))
	prefs, err = repo.GetProcessPreferences(ctx, "Process-X")
	require.NoError(t, err)
	assert.NotContains(t, prefs, "k1")
}

func TestStepProcess_ConditionNotMetRollsBack(t *testing.T) {
	db := newProcessSQLiteDB(t)
	svc := NewService(db)
	ctx := context.Background()
	repo := svc.Repository()

	procID := "Process-CondStep"
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: procID + "-A1", Name: "Start"}, 1))
	require.NoError(t, repo.UpsertActivity(ctx, &Activity{EntityID: procID + "-A2", Name: "Next"}, 1))
	require.NoError(t, repo.UpsertTransition(ctx, &Transition{
		EntityID: procID + "-T12", Name: "Advance",
		Config: TransitionConfig{
			Condition: map[string]any{"1": map[string]any{
				"Type": "and",
				"Fields": map[string]any{
					"State": map[string]any{"Type": "String", "Match": "closed-never"},
				},
			}},
		},
	}, 1))
	require.NoError(t, repo.UpsertProcess(ctx, &Process{
		EntityID: procID, Name: "Cond", StateEntityID: StateActive,
		Config: ProcessConfig{
			StartActivity: procID + "-A1",
			Path: map[string]map[string]PathStep{
				procID + "-A1": {procID + "-T12": {ActivityEntityID: procID + "-A2"}},
			},
		},
	}, 1))

	ticketID := insertSQLiteTicket(t, db, "TN-COND-1")
	_, err := svc.StartProcess(ctx, ticketID, procID, 1)
	require.NoError(t, err)

	_, err = svc.StepProcess(ctx, ticketID, procID+"-T12", 1)
	assert.ErrorIs(t, err, ErrTransitionConditionNotMet)

	status, err := svc.GetTicketProcess(ctx, ticketID)
	require.NoError(t, err)
	assert.Equal(t, procID+"-A1", status.ActivityEntityID, "rejected step must not advance")

	// StartProcess guards.
	_, err = svc.StartProcess(ctx, 0, procID, 1)
	assert.ErrorIs(t, err, ErrTicketNotFound)
	_, err = svc.StartProcess(ctx, 999999, procID, 1)
	assert.ErrorIs(t, err, ErrTicketNotFound)
	_, err = svc.StartProcess(ctx, ticketID, procID, 1)
	assert.ErrorIs(t, err, ErrTicketAlreadyInProcess)
}
