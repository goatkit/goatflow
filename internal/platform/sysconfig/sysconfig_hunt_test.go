package sysconfig

import (
	"errors"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Set refreshes the cache: a following Get sees the new value without
// re-querying sysconfig_modified.
func TestSetRefreshesCacheSoGetNeedsNoRequery(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	m := NewManager(db)
	m.settings["App.Name"] = &Setting{
		ID: 1, Name: "App.Name", EffectiveValue: "old",
		UserModificationPossible: true,
	}

	mock.ExpectExec("UPDATE sysconfig_modified").
		WithArgs("new", 7, "App.Name").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, m.Set("App.Name", "new", 7))

	// No further DB expectations: Get must be served from the cache.
	val, err := m.Get("App.Name")
	require.NoError(t, err)
	assert.Equal(t, "new", val)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSetInsertPathAlsoRefreshesCache(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	m := NewManager(db)
	m.settings["App.Name"] = &Setting{
		ID: 2, Name: "App.Name", EffectiveValue: "old",
		UserModificationPossible: true,
	}

	mock.ExpectExec("UPDATE sysconfig_modified").
		WithArgs("new", 7, "App.Name").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("INSERT INTO sysconfig_modified").
		WithArgs(2, "App.Name", "new", 7, 7).
		WillReturnResult(sqlmock.NewResult(3, 1))

	require.NoError(t, m.Set("App.Name", "new", 7))
	val, err := m.Get("App.Name")
	require.NoError(t, err)
	assert.Equal(t, "new", val)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestParseValueRejectsMalformedValues(t *testing.T) {
	m := &Manager{}
	_, err := m.parseValue("not-an-int", "integer")
	assert.True(t, errors.Is(err, ErrInvalidSettingValue), "integer garbage: %v", err)
	_, err = m.parseValue("yes", "boolean")
	assert.True(t, errors.Is(err, ErrInvalidSettingValue), "boolean garbage: %v", err)
	_, err = m.parseValue(`["unclosed`, "array")
	assert.True(t, errors.Is(err, ErrInvalidSettingValue), "array garbage: %v", err)

	v, err := m.parseValue("42", "integer")
	require.NoError(t, err)
	assert.Equal(t, 42, v)
	v, err = m.parseValue("true", "boolean")
	require.NoError(t, err)
	assert.Equal(t, true, v)
}

func TestGetSettingsReturnsClones(t *testing.T) {
	m := NewManager(nil)
	min := 1
	m.settings["k"] = &Setting{
		Name: "k", Options: []Option{{Value: "a", Label: "A"}}, Min: &min,
	}
	got := m.GetSettings()
	got["k"].EffectiveValue = "mutated"
	got["k"].Options[0].Value = "mutated"
	*goutMin(got["k"]) = 99

	assert.Equal(t, "", m.settings["k"].EffectiveValue)
	assert.Equal(t, "a", m.settings["k"].Options[0].Value)
	assert.Equal(t, 1, *m.settings["k"].Min)
}

func goutMin(s *Setting) *int { return s.Min }

func TestParseIntFromStringRejectsGarbage(t *testing.T) {
	target := 7
	_, err := parseIntFromString("12a", &target)
	require.Error(t, err)
	assert.Equal(t, 7, target, "target must be untouched on garbage")

	got, err := parseIntFromString("0012", &target)
	require.NoError(t, err)
	assert.Equal(t, 12, got)
	assert.Equal(t, 12, target)
}
