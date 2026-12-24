package process

import (
	"context"
	"database/sql"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
)

func TestParseFlexibleDateTimeLayouts(t *testing.T) {
	cases := map[string]string{
		"2026-01-15T10:30:00Z":      "2026-01-15 10:30:00",
		"2026-01-15T10:30":          "2026-01-15 10:30:00",
		"2026-01-15T10:30:45":       "2026-01-15 10:30:45",
		"2026-01-15 10:30:45":       "2026-01-15 10:30:45",
		"2026-01-15 10:30":          "2026-01-15 10:30:00",
		"2026-01-15T10:30:00+02:00": "2026-01-15 08:30:00", // converted to UTC
	}
	for in, want := range cases {
		got, err := parseFlexibleDateTime(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got.Format("2006-01-02 15:04:05"), in)
		assert.Equal(t, time.UTC, got.Location(), in)
	}
	for _, bad := range []string{"", "15/01/2026", "2026-13-01 10:00", "not-a-date"} {
		_, err := parseFlexibleDateTime(bad)
		assert.Error(t, err, bad)
	}
}

func TestParseCheckboxBoolAndConfigBool(t *testing.T) {
	assert.True(t, parseCheckboxBool(true))
	assert.False(t, parseCheckboxBool(false))
	assert.True(t, parseCheckboxBool(1))
	assert.False(t, parseCheckboxBool(0))
	assert.True(t, parseCheckboxBool(int64(-2)))
	assert.True(t, parseCheckboxBool(0.5))
	assert.True(t, parseCheckboxBool("YES"))
	assert.True(t, parseCheckboxBool(" on "))
	assert.True(t, parseCheckboxBool("1"))
	assert.False(t, parseCheckboxBool("no"))
	assert.False(t, parseCheckboxBool(nil))
	assert.False(t, parseCheckboxBool(""))

	// Case-insensitive key lookup, fallback only when key absent.
	assert.True(t, parseConfigBool(map[string]any{"Required": "true"}, "required", false))
	assert.False(t, parseConfigBool(map[string]any{"Required": "false"}, "required", true))
	assert.True(t, parseConfigBool(map[string]any{}, "required", true))
	assert.True(t, parseConfigBool(nil, "required", true))
	assert.False(t, parseConfigBool(map[string]any{"other": 1}, "required", false))
}

func TestToStringSliceAndIsEmptyValue(t *testing.T) {
	assert.Equal(t, []string{"a", "b"}, toStringSlice([]any{" a ", "", "b"}))
	assert.Equal(t, []string{"x", "y"}, toStringSlice("x, y,, "))
	assert.Equal(t, []string{"only"}, toStringSlice([]string{" only "}))
	assert.Nil(t, toStringSlice(42))
	assert.Nil(t, toStringSlice(nil))

	assert.True(t, isEmptyValue(nil))
	assert.True(t, isEmptyValue("  "))
	assert.True(t, isEmptyValue([]any{}))
	assert.True(t, isEmptyValue([]string{}))
	assert.False(t, isEmptyValue("x"))
	assert.False(t, isEmptyValue(0), "zero is a submitted value, not empty")
	assert.False(t, isEmptyValue(false))
}

func TestFieldTypeMappings(t *testing.T) {
	assert.Equal(t, "textarea", mapOTRSDynamicFieldInputType("TextArea"))
	assert.Equal(t, "select", mapOTRSDynamicFieldInputType("Dropdown"))
	assert.Equal(t, "multiselect", mapOTRSDynamicFieldInputType("Multiselect"))
	assert.Equal(t, "checkbox", mapOTRSDynamicFieldInputType("Checkbox"))
	assert.Equal(t, "date", mapOTRSDynamicFieldInputType("Date"))
	assert.Equal(t, "datetime", mapOTRSDynamicFieldInputType("DateTime"))
	assert.Equal(t, "text", mapOTRSDynamicFieldInputType("SomethingElse"))

	// Custom-field mapping is driven by the shared customfields constants.
	assert.Equal(t, "textarea", mapCustomFieldInputType("textarea"))
	assert.Equal(t, "number", mapCustomFieldInputType("integer"))
	assert.Equal(t, "number", mapCustomFieldInputType("decimal"))
	assert.Equal(t, "checkbox", mapCustomFieldInputType("boolean"))
	assert.Equal(t, "datetime", mapCustomFieldInputType("datetime"))
	assert.Equal(t, "email", mapCustomFieldInputType("email"))
	assert.Equal(t, "url", mapCustomFieldInputType("url"))
	assert.Equal(t, "tel", mapCustomFieldInputType("phone"))
	assert.Equal(t, "select", mapCustomFieldInputType("select"))
	assert.Equal(t, "multiselect", mapCustomFieldInputType("multi_select"))
	assert.Equal(t, "text", mapCustomFieldInputType("UnknownKind"))
}

func TestResolveStepSLAConfigPrecedence(t *testing.T) {
	act := &Activity{EntityID: "act-1", Config: ActivityConfig{SLA: &StepSLAConfig{DeadlineMinutes: 60, NotifyPercent: 80}}}
	def := &ProcessDefinition{Activities: map[string]*Activity{"act-1": act}, Preferences: map[string]string{}}

	// Activity config used when no preference override exists.
	cfg := resolveStepSLAConfig(def, "act-1")
	require.NotNil(t, cfg)
	assert.Equal(t, 60, cfg.DeadlineMinutes)

	// Preference override wins over activity config.
	def.Preferences[PrefStepSLAPrefix+"act-1"] = `{"deadline_minutes":240,"calendar":"24x7"}`
	cfg = resolveStepSLAConfig(def, "act-1")
	require.NotNil(t, cfg)
	assert.Equal(t, 240, cfg.DeadlineMinutes)
	assert.Equal(t, "24x7", cfg.Calendar)

	// Malformed / all-zero preference falls through to activity config.
	def.Preferences[PrefStepSLAPrefix+"act-1"] = `not json`
	assert.Equal(t, 60, resolveStepSLAConfig(def, "act-1").DeadlineMinutes)
	def.Preferences[PrefStepSLAPrefix+"act-1"] = `{}`
	assert.Equal(t, 60, resolveStepSLAConfig(def, "act-1").DeadlineMinutes)

	assert.Nil(t, resolveStepSLAConfig(def, "missing"))
	assert.Nil(t, resolveStepSLAConfig(nil, "act-1"))
	assert.Nil(t, resolveStepSLAConfig(def, ""))
	assert.Nil(t, resolveStepSLAConfig(&ProcessDefinition{Activities: map[string]*Activity{}}, "act-1"))
}

func TestResolveTicketCalendarWithPrecedence(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec(database.ConvertPlaceholders(`CREATE TABLE sla (id INTEGER PRIMARY KEY, calendar_name TEXT)`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`CREATE TABLE queue (id INTEGER PRIMARY KEY, calendar_name TEXT)`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO sla VALUES (1,'sla-cal'),(2,'')`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO queue VALUES (9,'queue-cal')`))
	require.NoError(t, err)
	_ = database.ConvertPlaceholders // driver placeholder shape used by the query under test

	svc := NewService(db)
	// Explicit override always wins.
	assert.Equal(t, "override", svc.resolveTicketCalendarWith(context.Background(), db, &models.Ticket{QueueID: 9}, " override "))
	// SLA calendar beats queue calendar.
	slaID := 1
	assert.Equal(t, "sla-cal", svc.resolveTicketCalendarWith(context.Background(), db, &models.Ticket{QueueID: 9, SLAID: &slaID}, ""))
	// Empty SLA calendar falls through to queue.
	slaID = 2
	assert.Equal(t, "queue-cal", svc.resolveTicketCalendarWith(context.Background(), db, &models.Ticket{QueueID: 9, SLAID: &slaID}, ""))
	assert.Equal(t, "", svc.resolveTicketCalendarWith(context.Background(), db, &models.Ticket{}, ""))
	assert.Equal(t, "", svc.resolveTicketCalendarWith(context.Background(), db, nil, ""))
}
