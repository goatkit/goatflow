package service

import (
	"database/sql"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupPrefsDB(t *testing.T) *sql.DB {
	t.Helper()
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, err := sql.Open("sqlite3", "file:svcprefstest?mode=memory&cache=shared")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`CREATE TABLE customer_preferences (user_id TEXT NOT NULL, preferences_key TEXT NOT NULL, preferences_value TEXT)`)
	require.NoError(t, err)
	return db
}

func TestCustomerPreferencesRoundTripAndReplace(t *testing.T) {
	db := setupPrefsDB(t)
	svc := NewCustomerPreferencesService(db)

	v, err := svc.GetPreference("ada", "Language")
	require.NoError(t, err)
	assert.Empty(t, v, "unset preference reads as empty, not an error")

	require.NoError(t, svc.SetPreference("ada", "Language", "en"))
	v, err = svc.GetPreference("ada", "Language")
	require.NoError(t, err)
	assert.Equal(t, "en", v)

	// Setting again replaces the single row instead of stacking duplicates.
	require.NoError(t, svc.SetPreference("ada", "Language", "de"))
	assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM customer_preferences WHERE user_id = 'ada' AND preferences_key = 'Language'`))
	v, _ = svc.GetPreference("ada", "Language")
	assert.Equal(t, "de", v)

	// Other users/keys are unaffected.
	require.NoError(t, svc.SetPreference("bob", "Language", "fr"))
	v, _ = svc.GetPreference("bob", "Language")
	assert.Equal(t, "fr", v)
	v, _ = svc.GetPreference("ada", "Language")
	assert.Equal(t, "de", v)

	require.NoError(t, svc.DeletePreference("ada", "Language"))
	v, _ = svc.GetPreference("ada", "Language")
	assert.Empty(t, v)
}

func TestCustomerPreferencesTypedAccessorsClampAndClear(t *testing.T) {
	db := setupPrefsDB(t)
	svc := NewCustomerPreferencesService(db)

	assert.Equal(t, 0, svc.GetSessionTimeout("ada"), "unset timeout is system default 0")
	require.NoError(t, svc.SetSessionTimeout("ada", 7200))
	assert.Equal(t, 7200, svc.GetSessionTimeout("ada"))
	require.NoError(t, svc.SetSessionTimeout("ada", 60))
	assert.Equal(t, 3600, svc.GetSessionTimeout("ada"), "below-minimum timeouts clamp to MinSessionTimeout")
	require.NoError(t, svc.SetSessionTimeout("ada", 99999999))
	assert.Equal(t, 604800, svc.GetSessionTimeout("ada"), "above-maximum timeouts clamp to MaxSessionTimeout")
	require.NoError(t, svc.SetSessionTimeout("ada", 0))
	assert.Equal(t, 0, svc.GetSessionTimeout("ada"), "0 means system default")

	// A corrupt stored value degrades to 0 rather than erroring.
	require.NoError(t, svc.SetPreference("ada", "SessionTimeout", "not-a-number"))
	assert.Equal(t, 0, svc.GetSessionTimeout("ada"))

	require.NoError(t, svc.SetLanguage("ada", "fr"))
	assert.Equal(t, "fr", svc.GetLanguage("ada"))
	require.NoError(t, svc.SetLanguage("ada", ""))
	assert.Empty(t, svc.GetLanguage("ada"), "empty language clears the preference")

	require.NoError(t, svc.SetTheme("ada", "dark"))
	assert.Equal(t, "dark", svc.GetTheme("ada"))
	require.NoError(t, svc.SetTheme("ada", ""))
	assert.Empty(t, svc.GetTheme("ada"))

	require.NoError(t, svc.SetThemeMode("ada", "dark"))
	assert.Equal(t, "dark", svc.GetThemeMode("ada"))
	require.NoError(t, svc.SetThemeMode("ada", ""))
	assert.Empty(t, svc.GetThemeMode("ada"))
}
