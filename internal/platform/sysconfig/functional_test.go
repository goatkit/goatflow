package sysconfig

import (
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// Load must populate typed fields from xml_content_parsed JSON and make
// Get fall back to the stored effective value when no override exists.
func TestLoadThenGetDefaultAndTypedGetters(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	rows := sqlmock.NewRows([]string{"id", "name", "description", "navigation", "is_invisible", "is_readonly", "is_required", "is_valid", "has_configlevel", "user_modification_possible", "user_modification_active", "xml_content_raw", "xml_content_parsed", "xml_filename", "effective_value", "create_time", "change_time", "create_by", "change_by"}).
		AddRow(1, "App.Name", "", "App", 0, 0, 0, 1, 1, 1, 0, "", `{"type":"string","default":"GoatFlow"}`, "", "GoatFlow", time.Now(), time.Now(), 1, 1).
		AddRow(2, "App.Port", "", "App", 0, 0, 0, 1, 1, 1, 0, "", `{"type":"integer","min":1,"max":65535}`, "", "8080", time.Now(), time.Now(), 1, 1)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT") + `.*FROM sysconfig_default`).WillReturnRows(rows)
	m := NewManager(db)
	require.NoError(t, m.Load())

	// No modified rows for either setting.
	mock.ExpectQuery("SELECT effective_value").WithArgs("App.Name").WillReturnRows(sqlmock.NewRows([]string{"effective_value"}))
	mock.ExpectQuery("SELECT effective_value").WithArgs("App.Name").WillReturnRows(sqlmock.NewRows([]string{"effective_value"}))
	mock.ExpectQuery("SELECT effective_value").WithArgs("App.Port").WillReturnRows(sqlmock.NewRows([]string{"effective_value"}))
	v, err := m.Get("App.Name")
	require.NoError(t, err)
	assert.Equal(t, "GoatFlow", v)
	assert.Equal(t, "GoatFlow", m.GetString("App.Name"))
	assert.Equal(t, 8080, m.GetInt("App.Port"))
	assert.Equal(t, "string", m.GetSettings()["App.Name"].Type)
	require.NotNil(t, m.GetSettings()["App.Port"].Max)
	assert.Equal(t, 65535, *m.GetSettings()["App.Port"].Max)
	_, err = m.Get("Nope")
	require.ErrorContains(t, err, "not found")
	require.NoError(t, mock.ExpectationsWereMet())
}

// A modified row wins over the default; a NULL effective_value is a miss.
func TestGetPrefersModifiedValue(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	m := NewManager(db)
	m.settings["App.Name"] = &Setting{ID: 1, Name: "App.Name", EffectiveValue: "default", Type: "string"}
	mock.ExpectQuery("SELECT effective_value").WithArgs("App.Name").
		WillReturnRows(sqlmock.NewRows([]string{"effective_value"}).AddRow("modified"))
	v, err := m.Get("App.Name")
	require.NoError(t, err)
	assert.Equal(t, "modified", v)
	require.NoError(t, mock.ExpectationsWereMet())

	m.settings["App.Port"] = &Setting{ID: 2, Name: "App.Port", EffectiveValue: "8080", Type: "integer"}
	mock.ExpectQuery("SELECT effective_value").WithArgs("App.Port").
		WillReturnRows(sqlmock.NewRows([]string{"effective_value"}).AddRow(sql.NullString{Valid: false}))
	v, err = m.Get("App.Port")
	require.NoError(t, err)
	assert.Equal(t, 8080, v, "NULL modified row must fall back to default")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSetValidatesAndRejects(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	m := NewManager(db)
	m.settings["App.Port"] = &Setting{ID: 1, Name: "App.Port", EffectiveValue: "8080", Type: "integer", UserModificationPossible: true}
	min, max := 1, 65535
	m.settings["App.Port"].Min, m.settings["App.Port"].Max = &min, &max
	require.ErrorContains(t, m.Set("App.Port", "not-a-number", 7), "must be an integer")
	require.ErrorContains(t, m.Set("App.Port", "0", 7), "at least 1")
	require.ErrorContains(t, m.Set("App.Port", "99999", 7), "at most 65535")
	require.ErrorContains(t, m.Set("Missing", "1", 7), "not found")

	m.settings["App.Flag"] = &Setting{ID: 2, Name: "App.Flag", Type: "boolean", UserModificationPossible: true}
	require.ErrorContains(t, m.Set("App.Flag", "yes", 7), "true or false")
	m.settings["App.Flag"].IsReadonly = true
	require.ErrorContains(t, m.Set("App.Flag", "true", 7), "read-only")
	m.settings["App.Flag"].IsReadonly = false
	m.settings["App.Flag"].UserModificationPossible = false
	require.ErrorContains(t, m.Set("App.Flag", "true", 7), "cannot be modified")
	require.NoError(t, mock.ExpectationsWereMet(), "rejected Sets must not touch the DB")
}

// Reset deletes the override and restores the default in the cache, so a
// following Get returns the default without a modified-value query.
func TestResetRestoresDefaultAndClearsCache(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	m := NewManager(db)
	m.settings["App.Name"] = &Setting{ID: 1, Name: "App.Name", EffectiveValue: "changed", Type: "string", UserModificationPossible: true}
	m.overrides["App.Name"] = "changed"

	mock.ExpectQuery("SELECT effective_value").WithArgs("App.Name").
		WillReturnRows(sqlmock.NewRows([]string{"effective_value"}).AddRow("default"))
	mock.ExpectExec("DELETE FROM sysconfig_modified").WithArgs("App.Name").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, m.Reset("App.Name", 7))
	// Get re-checks the (now empty) modified table, then serves the default
	// that Reset restored into the cache.
	mock.ExpectQuery("SELECT effective_value").WithArgs("App.Name").WillReturnRows(sqlmock.NewRows([]string{"effective_value"}))
	v, err := m.Get("App.Name")
	require.NoError(t, err)
	assert.Equal(t, "default", v)
	require.NoError(t, mock.ExpectationsWereMet())

	mock.ExpectQuery("SELECT effective_value").WithArgs("Nope").WillReturnError(sql.ErrNoRows)
	require.ErrorContains(t, m.Reset("Nope", 7), "not found")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestTypedGettersCoerceAndReject(t *testing.T) {
	m := &Manager{settings: map[string]*Setting{}, overrides: map[string]string{}}
	m.settings["b"] = &Setting{Name: "b", Type: "boolean", EffectiveValue: "1"}
	m.settings["arr"] = &Setting{Name: "arr", Type: "string", EffectiveValue: `["a","b"]`} // GetArray parses JSON from string-typed values
	m.settings["csv"] = &Setting{Name: "csv", Type: "string", EffectiveValue: "x,y"}
	m.settings["bad"] = &Setting{Name: "bad", Type: "integer", EffectiveValue: "oops"}
	// Force cache-serving path by pre-populating overrides so Get never queries.
	for _, n := range []string{"b", "arr", "csv", "bad"} {
		m.overrides[n] = m.settings[n].EffectiveValue
	}
	assert.True(t, m.GetBool("b"))
	assert.Equal(t, []string{"a", "b"}, m.GetArray("arr"))
	assert.Equal(t, []string{"x", "y"}, m.GetArray("csv"))
	_, err := m.Get("bad")
	require.ErrorIs(t, err, ErrInvalidSettingValue)
	assert.Equal(t, 0, m.GetInt("bad"))
	assert.Equal(t, "", m.GetString("missing"))
	assert.False(t, m.GetBool("missing"))
}

func TestDeployWritesTypedYAML(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	m := NewManager(db)
	m.settings["App.Name"] = &Setting{ID: 1, Name: "App.Name", Type: "string", EffectiveValue: "GoatFlow"}
	m.settings["App.Port"] = &Setting{ID: 2, Name: "App.Port", Type: "integer", EffectiveValue: "8080"}
	// Deploy queries the modified table for each non-overridden setting
	// (map iteration order is unspecified, so expectations are unordered).
	mock.MatchExpectationsInOrder(false)
	mock.ExpectQuery("SELECT effective_value").WithArgs("App.Name").WillReturnRows(sqlmock.NewRows([]string{"effective_value"}))
	mock.ExpectQuery("SELECT effective_value").WithArgs("App.Port").WillReturnRows(sqlmock.NewRows([]string{"effective_value"}))
	out := filepath.Join(t.TempDir(), "sub", "config.yaml")
	require.NoError(t, m.Deploy(out))
	data, err := os.ReadFile(out)
	require.NoError(t, err)
	var deployed DeployedConfig
	require.NoError(t, yaml.Unmarshal(data, &deployed))
	assert.Equal(t, "GoatFlow", deployed.Settings["App.Name"])
	assert.Equal(t, 8080, deployed.Settings["App.Port"])
	fi, err := os.Stat(out)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), fi.Mode().Perm(), "deployed config may hold credentials")
	require.NoError(t, mock.ExpectationsWereMet())
}
