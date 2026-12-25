package sysconfig

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	_ "github.com/mattn/go-sqlite3"
)

func newSysconfigDB(t *testing.T) *sql.DB {
	t.Helper()
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	stmts := []string{
		`CREATE TABLE sysconfig_default (id INTEGER PRIMARY KEY, name TEXT, description TEXT, navigation TEXT,
			is_invisible INTEGER, is_readonly INTEGER, is_required INTEGER, is_valid INTEGER,
			has_configlevel INTEGER, user_modification_possible INTEGER, user_modification_active INTEGER,
			xml_content_raw TEXT, xml_content_parsed TEXT, xml_filename TEXT, effective_value TEXT,
			create_time DATETIME, change_time DATETIME, create_by INTEGER, change_by INTEGER)`,
		`CREATE TABLE sysconfig_modified (id INTEGER PRIMARY KEY, sysconfig_default_id INTEGER, name TEXT,
			user_id INTEGER, effective_value TEXT, is_valid INTEGER, user_modification_active INTEGER,
			is_dirty INTEGER, reset_to_default INTEGER, create_time DATETIME, create_by INTEGER,
			change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE customer_user (id INTEGER PRIMARY KEY, login TEXT, customer_id TEXT)`,
	}
	for _, s := range stmts {
		// sql-converted: statements are static literals from the slice above
		_, err := db.Exec(database.ConvertPlaceholders(s))
		require.NoError(t, err, s)
	}
	return db
}

func seedDefault(t *testing.T, db *sql.DB, name, parsed, value string) {
	t.Helper()
	_, err := db.Exec(database.ConvertPlaceholders(`INSERT INTO sysconfig_default
		(name, description, navigation, is_invisible, is_readonly, is_required, is_valid,
		 has_configlevel, user_modification_possible, user_modification_active,
		 xml_content_raw, xml_content_parsed, xml_filename, effective_value,
		 create_time, change_time, create_by, change_by)
		VALUES (?, '', 'Test', 0, 0, 0, 1, 0, 1, 0, '', ?, '', ?, '2026-01-01 00:00:00', '2026-01-01 00:00:00', 1, 1)`),
		name, parsed, value)
	require.NoError(t, err)
}

func seedModified(t *testing.T, db *sql.DB, name, value string) {
	t.Helper()
	_, err := db.Exec(database.ConvertPlaceholders(`INSERT INTO sysconfig_modified
		(sysconfig_default_id, name, user_id, effective_value, is_valid, user_modification_active,
		 is_dirty, reset_to_default, create_time, create_by, change_time, change_by)
		VALUES (1, ?, NULL, ?, 1, 1, 0, 0, '2026-01-02 00:00:00', 7, '2026-01-02 00:00:00', 7)`), name, value)
	require.NoError(t, err)
}

func TestParseValueTypesAndErrors(t *testing.T) {
	m := &Manager{}
	for in, want := range map[string]interface{}{
		"true": true, "TRUE": true, "1": true, "false": false, "0": false, " False ": false,
	} {
		got, err := m.parseValue(in, "boolean")
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, bad := range []string{"yes", "", "2"} {
		_, err := m.parseValue(bad, "boolean")
		require.ErrorIs(t, err, ErrInvalidSettingValue, bad)
	}
	got, err := m.parseValue(" 42 ", "integer")
	require.NoError(t, err)
	assert.Equal(t, 42, got)
	_, err = m.parseValue("4.2", "integer")
	require.ErrorIs(t, err, ErrInvalidSettingValue)

	got, err = m.parseValue(`["a","b"]`, "array")
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, got)
	got, err = m.parseValue("a,b", "array")
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, got)
	_, err = m.parseValue(`[1,2]`, "array")
	require.ErrorIs(t, err, ErrInvalidSettingValue, "non-string JSON array is rejected, not coerced")

	got, err = m.parseValue("plain", "string")
	require.NoError(t, err)
	assert.Equal(t, "plain", got)
}

func TestValidateValueSelectEmailRegex(t *testing.T) {
	m := &Manager{}
	sel := &Setting{Type: "select", Options: []Option{{Value: "a"}, {Value: "b"}}}
	require.NoError(t, m.validateValue(sel, "b"))
	require.ErrorContains(t, m.validateValue(sel, "c"), "allowed options")
	// A select without options accepts anything (no constraint declared).
	require.NoError(t, m.validateValue(&Setting{Type: "select"}, "anything"))

	require.NoError(t, m.validateValue(&Setting{Type: "email"}, "a@b.test"))
	require.ErrorContains(t, m.validateValue(&Setting{Type: "email"}, "no-at-sign"), "email")
	require.NoError(t, m.validateValue(&Setting{Type: "string", Validation: `^[A-Z]+$`}, "ABC"))
	require.ErrorContains(t, m.validateValue(&Setting{Type: "string", Validation: `^[A-Z]+$`}, "abc"), "must match pattern")
	require.ErrorContains(t, m.validateValue(&Setting{Type: "string", Validation: `([`}, "x"), "invalid validation pattern")
}

func TestTypedGettersFromStringValues(t *testing.T) {
	m := &Manager{settings: map[string]*Setting{}, overrides: map[string]string{}}
	m.settings["n"] = &Setting{Name: "n", Type: "string", EffectiveValue: "42"}
	m.settings["flag"] = &Setting{Name: "flag", Type: "string", EffectiveValue: "true"}
	m.settings["one"] = &Setting{Name: "one", Type: "string", EffectiveValue: "1"}
	m.settings["badn"] = &Setting{Name: "badn", Type: "string", EffectiveValue: "x"}
	for name := range m.settings {
		m.overrides[name] = m.settings[name].EffectiveValue
	}
	assert.Equal(t, 42, m.GetInt("n"))
	assert.True(t, m.GetBool("flag"))
	assert.False(t, m.GetBool("one"), "string-typed '1' is not the boolean literal true")
	assert.Equal(t, 0, m.GetInt("badn"))
	assert.Equal(t, []string{"true"}, m.GetArray("flag"), "non-JSON string falls back to comma-split")
}

func TestManagerLoadSetResetRoundTripSQLite(t *testing.T) {
	db := newSysconfigDB(t)
	seedDefault(t, db, "App.Name", `{"type":"string","default":"GoatFlow"}`, "GoatFlow")
	seedDefault(t, db, "App.Port", `{"type":"integer","min":1,"max":65535,"default":8080}`, "8080")

	m := NewManager(db)
	require.NoError(t, m.Load())
	assert.Equal(t, "GoatFlow", m.GetString("App.Name"))
	assert.Equal(t, 8080, m.GetInt("App.Port"))

	// Insert path: first Set creates the modified row; Get serves the cache.
	require.NoError(t, m.Set("App.Port", "9090", 7))
	assert.Equal(t, 9090, m.GetInt("App.Port"))
	var stored string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT effective_value FROM sysconfig_modified WHERE name = 'App.Port'`)).Scan(&stored))
	assert.Equal(t, "9090", stored)

	// Update path: second Set rewrites the same global row (no duplicate).
	require.NoError(t, m.Set("App.Port", "7070", 7))
	assert.Equal(t, 7070, m.GetInt("App.Port"))
	var n int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT COUNT(*) FROM sysconfig_modified WHERE name = 'App.Port' AND user_id IS NULL`)).Scan(&n))
	assert.Equal(t, 1, n)

	// Reset deletes the override and restores the default everywhere.
	require.NoError(t, m.Reset("App.Port", 7))
	assert.Equal(t, 8080, m.GetInt("App.Port"))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT COUNT(*) FROM sysconfig_modified WHERE name = 'App.Port'`)).Scan(&n))
	assert.Equal(t, 0, n)
	require.ErrorContains(t, m.Reset("App.Missing", 7), "not found")
}

func TestLoadRejectsInvalidParsedJSON(t *testing.T) {
	db := newSysconfigDB(t)
	seedDefault(t, db, "App.Bad", `{not json`, "x")
	require.ErrorContains(t, NewManager(db).Load(), "failed to parse config")
}

func TestParseIntFromStringOverflowAndShapes(t *testing.T) {
	var target int
	got, err := parseIntFromString("007", &target)
	require.NoError(t, err)
	assert.Equal(t, 7, got)
	assert.Equal(t, 7, target)
	target = 5
	_, err = parseIntFromString("99999999999999999999999999999", &target)
	require.Error(t, err)
	assert.Equal(t, 5, target, "overflow must leave the target untouched")
	for _, bad := range []string{"-1", "1.0", "", "  ", "12a"} {
		target = 5
		_, err := parseIntFromString(bad, &target)
		assert.Error(t, err, bad)
		assert.Equal(t, 5, target, bad)
	}
}

func TestPasswordPolicyValidationOrderAndUnicode(t *testing.T) {
	// Regex is checked before min-size.
	p := &PasswordPolicy{PasswordRegExp: `^\d+$`, PasswordMinSize: 8}
	err := p.ValidatePassword("abc")
	require.NotNil(t, err)
	assert.Equal(t, "regexp_mismatch", err.Code)
	err = p.ValidatePassword("123")
	require.NotNil(t, err)
	assert.Equal(t, "min_size", err.Code)

	// Unicode digit (Arabic-Indic) and letters count.
	p = &PasswordPolicy{PasswordNeedDigit: true, PasswordMin2Characters: true}
	assert.Nil(t, p.ValidatePassword("ab٣"))
	require.NotNil(t, p.ValidatePassword("ab"))

	p = &PasswordPolicy{PasswordMin2Lower2UpperCharacters: true}
	assert.Nil(t, p.ValidatePassword("abAB"))
	assert.Equal(t, "min_2_lower_2_upper", p.ValidatePassword("abA").Code)
	assert.Equal(t, "password.min_2_upper_2_lower", PasswordRequirementKey("min_2_lower_2_upper"))
	assert.Equal(t, "self_service.reset_password.policy_regexp", PasswordRequirementKey("regexp_mismatch"))
	assert.Equal(t, []string{"min_size", "need_digit", "regexp"},
		(&PasswordPolicy{PasswordMinSize: 4, PasswordNeedDigit: true, PasswordRegExp: "x"}).GetRequirements())
	policy := &PasswordPolicy{PasswordNeedDigit: true}
	assert.True(t, policy.HasRequirements())
	def := DefaultCustomerPasswordPolicy()
	assert.False(t, def.HasRequirements())
}

func TestPasswordPolicyLoadPrefersModifiedAndIgnoresGarbage(t *testing.T) {
	db := newSysconfigDB(t)
	seedDefault(t, db, "PreferencesGroups###Password::PasswordMinSize", `{}`, "10")
	seedDefault(t, db, "PreferencesGroups###Password::PasswordNeedDigit", `{}`, "1")
	seedModified(t, db, "PreferencesGroups###Password::PasswordMinSize", "12")
	seedDefault(t, db, "PreferencesGroups###Password::PasswordRegExp", `{}`, `[a-z]`)
	seedDefault(t, db, "PreferencesGroups###Password::PasswordMaxLoginFailed", `{}`, "garbage")

	p, err := LoadAgentPasswordPolicy(db)
	require.NoError(t, err)
	assert.Equal(t, 12, p.PasswordMinSize, "modified row wins over default")
	assert.True(t, p.PasswordNeedDigit)
	assert.Equal(t, `[a-z]`, p.PasswordRegExp)
	assert.Equal(t, 0, p.PasswordMaxLoginFailed, "garbage integer leaves the default 0")
}

func TestDecisionFilterNormalizeValidateAndRoundTrip(t *testing.T) {
	var cfg DecisionFilterConfig
	cfg.Queue.Enabled = true
	cfg.Queue.Instructions = "  pick  "
	cfg.Queue.Options = []DecisionFilterOption{
		{Name: " Support ", Description: " d "},
		{Name: "Support"},
		{Name: "  "},
		{Name: "Sales"},
	}
	cfg.Normalize()
	assert.Equal(t, "pick", cfg.Queue.Instructions)
	assert.Equal(t, []DecisionFilterOption{{Name: "Support", Description: "d"}, {Name: "Sales"}}, cfg.Queue.Options)

	// Disabled filter with no fields is valid; enabled with none is not.
	assert.NoError(t, DefaultDecisionFilterConfig().Validate())
	enabled := DefaultDecisionFilterConfig()
	enabled.Enabled = true
	require.ErrorContains(t, enabled.Validate(), "enable at least one")

	valid := DefaultDecisionFilterConfig()
	valid.Enabled = true
	valid.Queue.Enabled = true
	valid.Queue.Options = []DecisionFilterOption{{Name: "Support"}, {Name: "Sales"}}
	assert.NoError(t, valid.Validate())
	valid.Queue.Options = valid.Queue.Options[:1]
	require.ErrorContains(t, valid.Validate(), "between 2 and")
	valid.Threshold = 1.5
	require.ErrorContains(t, valid.Validate(), "threshold")
	valid.Threshold = 0.5
	valid.TimeoutSeconds = 0
	require.ErrorContains(t, valid.Validate(), "timeout_seconds")

	db := newSysconfigDB(t)
	seedDefault(t, db, DecisionFilterKey, `{"type":"json"}`, `{"enabled":false,"threshold":0.5,"timeout_seconds":30}`)
	// Invalid save returns a typed validation error and writes nothing.
	var verErr *DecisionFilterValidationError
	require.ErrorAs(t, SaveDecisionFilterConfig(db, enabled, 7), &verErr)
	var rows int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT COUNT(*) FROM sysconfig_modified`)).Scan(&rows))
	assert.Equal(t, 0, rows)

	good := DefaultDecisionFilterConfig()
	good.Enabled = true
	good.Queue.Enabled = true
	good.Queue.Options = []DecisionFilterOption{{Name: "Support"}, {Name: "Sales"}}
	require.NoError(t, SaveDecisionFilterConfig(db, good, 7))
	loaded, err := LoadDecisionFilterConfig(db)
	require.NoError(t, err)
	assert.True(t, loaded.Enabled)
	assert.Len(t, loaded.Queue.Options, 2)

	// Malformed stored JSON is an error, not a silent default.
	_, err = db.Exec(database.ConvertPlaceholders(`DELETE FROM sysconfig_modified`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO sysconfig_modified
		(sysconfig_default_id, name, user_id, effective_value, is_valid, user_modification_active,
		 is_dirty, reset_to_default, create_time, create_by, change_time, change_by)
		VALUES (1, ?, NULL, '{bad', 1, 1, 0, 0, '2026-01-01', 1, '2026-01-01', 1)`), DecisionFilterKey)
	require.NoError(t, err)
	_, err = LoadDecisionFilterConfig(db)
	require.Error(t, err)
}

func TestAuditSettingsSaveInvalidatesReadAccessCache(t *testing.T) {
	InvalidateAuditReadAccess()
	defer InvalidateAuditReadAccess()
	db := newSysconfigDB(t)
	seedDefault(t, db, AuditSettingsKey, `{"type":"json"}`, `{"retention_days":365,"record_read_access":true}`)

	assert.True(t, AuditReadAccessEnabled(db))
	// Cached: flipping the underlying row alone does not change the answer.
	_, err := db.Exec(database.ConvertPlaceholders(`UPDATE sysconfig_default SET effective_value = '{"retention_days":365,"record_read_access":false}' WHERE name = ?`), AuditSettingsKey)
	require.NoError(t, err)
	assert.True(t, AuditReadAccessEnabled(db), "cache must serve the previous value")

	// Saving through the API invalidates the cache.
	require.NoError(t, SaveAuditSettings(db, AuditSettings{RetentionDays: 30, RecordReadAccess: false}, 7))
	assert.False(t, AuditReadAccessEnabled(db))

	loaded, err := LoadAuditSettings(db)
	require.NoError(t, err)
	assert.Equal(t, AuditSettings{RetentionDays: 30, RecordReadAccess: false}, loaded)

	// Validation failures are typed and write nothing.
	var verr *AuditSettingsValidationError
	require.ErrorAs(t, SaveAuditSettings(db, AuditSettings{RetentionDays: -1}, 7), &verr)
	assert.False(t, AuditReadAccessEnabled(nil), "nil DB reports read access disabled")
}

func TestCustomerPortalLoadCompanyOverrideAndDelete(t *testing.T) {
	db := newSysconfigDB(t)
	seedDefault(t, db, "CustomerPortal::Enabled", `{}`, "true")
	seedDefault(t, db, "CustomerPortal::LoginRequired", `{}`, "true")
	seedDefault(t, db, "CustomerPortal::Title", `{}`, "Global Portal")
	seedDefault(t, db, "CustomerPortal::FooterText", `{}`, "Global Footer")
	seedDefault(t, db, "CustomerPortal::LandingPage", `{}`, "/customer/tickets")
	seedModified(t, db, "CustomerPortal::Title::acme", "Acme Portal")
	seedModified(t, db, "CustomerPortal::Enabled::acme", "false")

	global, err := LoadCustomerPortalConfig(db)
	require.NoError(t, err)
	assert.Equal(t, "Global Portal", global.Title)
	assert.True(t, global.Enabled)

	company, err := LoadCustomerPortalConfigForCompany(db, "acme")
	require.NoError(t, err)
	assert.Equal(t, "Acme Portal", company.Title)
	assert.False(t, company.Enabled)
	assert.Equal(t, "Global Footer", company.FooterText, "unset fields inherit the global value")

	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO customer_user VALUES (1, 'alice', 'acme')`))
	require.NoError(t, err)
	byUser, err := LoadCustomerPortalConfigForCustomerUser(db, "alice")
	require.NoError(t, err)
	assert.Equal(t, "Acme Portal", byUser.Title)
	byUnknown, err := LoadCustomerPortalConfigForCustomerUser(db, "nobody")
	require.NoError(t, err)
	assert.Equal(t, "Global Portal", byUnknown.Title)

	overrides := CustomerPortalOverrides(db, "acme")
	assert.Equal(t, map[string]bool{"enabled": true, "login": false, "title": true, "footer": false, "landing": false}, overrides)

	require.ErrorContains(t, DeleteCustomerPortalConfigKeyForCompany(db, "", "title"), "customer id required")
	require.ErrorContains(t, DeleteCustomerPortalConfigKeyForCompany(db, "acme", "bogus"), "unknown portal key")
	require.NoError(t, DeleteCustomerPortalConfigKeyForCompany(db, "acme", "title"))
	company, err = LoadCustomerPortalConfigForCompany(db, "acme")
	require.NoError(t, err)
	assert.Equal(t, "Global Portal", company.Title, "deleting the override restores the global value")
}

func TestLandingPathSecurity(t *testing.T) {
	for in, want := range map[string]string{
		"":                     DefaultCustomerPortalLandingPage,
		"/customer/tickets":    "/customer/tickets",
		"tickets":              "/customer/tickets",
		"./tickets":            "/customer/tickets",
		"//evil.example/x":     DefaultCustomerPortalLandingPage,
		"https://evil.example": DefaultCustomerPortalLandingPage,
		`C:\windows`:           DefaultCustomerPortalLandingPage,
		"  tickets  ":          "/customer/tickets",
		"/customer/../admin":   "/customer/../admin", // absolute paths are used as-is
	} {
		assert.Equal(t, want, (CustomerPortalConfig{LandingPage: in}).LandingPath(), in)
	}
}

func TestSysconfigValueNilDBDefaultsAndMissingDetection(t *testing.T) {
	val, ok := Value(nil, "CustomerPortal::Title")
	assert.True(t, ok)
	assert.Equal(t, "Customer Portal", val)
	_, ok = Value(nil, "No.Such.Key")
	assert.False(t, ok)
	assert.False(t, isSysconfigMissing(nil))
	assert.False(t, isSysconfigMissing(errors.New("syntax error")))
	assert.True(t, isSysconfigMissing(errors.New("no such table: sysconfig_default")))
	assert.True(t, isSysconfigMissing(errors.New(`relation "sysconfig_default" does not exist`)))
}

func TestGetSettingsCloneIsolation(t *testing.T) {
	m := &Manager{settings: map[string]*Setting{}, overrides: map[string]string{}}
	min := 1
	m.settings["App.Port"] = &Setting{Name: "App.Port", Type: "integer", Min: &min, Options: []Option{{Value: "a"}}}
	got := m.GetSettings()["App.Port"]
	got.EffectiveValue = "mutated"
	got.Options[0].Value = "mutated"
	*got.Min = 99
	assert.Equal(t, "", m.settings["App.Port"].EffectiveValue)
	assert.Equal(t, "a", m.settings["App.Port"].Options[0].Value)
	assert.Equal(t, 1, *m.settings["App.Port"].Min)
}
