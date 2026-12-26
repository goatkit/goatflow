package service

import (
	"database/sql"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/repository"
)

func TestWave3SessionServiceWithMemoryRepo(t *testing.T) {
	svc := NewSessionService(repository.NewMemorySessionRepository())
	id, err := svc.CreateSession(1, "alice", "agent", "1.2.3.4", "UA")
	require.NoError(t, err)
	assert.Len(t, id, 64)
	id2, err := svc.CreateSessionWithDetails(1, "alice", "agent", "Ms", "Alice A", "1.2.3.4", "UA")
	require.NoError(t, err)
	assert.NotEqual(t, id, id2)
	_, err = svc.CreateSession(2, "bob", "agent", "", "")
	require.NoError(t, err)
	got, err := svc.GetSession(id)
	require.NoError(t, err)
	assert.Equal(t, 1, got.UserID)
	assert.Equal(t, "alice", got.UserLogin)
	got2, err := svc.GetSession(id2)
	require.NoError(t, err)
	assert.Equal(t, "Alice A", got2.UserFullName)
	assert.Equal(t, "Ms", got2.UserTitle)
	_, err = svc.GetSession("missing")
	require.Error(t, err)
	sessions, err := svc.GetUserSessions(1)
	require.NoError(t, err)
	assert.Len(t, sessions, 2)
	sessions, err = svc.GetUserSessions(999)
	require.NoError(t, err)
	assert.Empty(t, sessions)
	all, err := svc.ListSessions()
	require.NoError(t, err)
	assert.Len(t, all, 3)
	require.NoError(t, svc.TouchSession(id))
	require.Error(t, svc.TouchSession("missing"))
	require.NoError(t, svc.KillSession(id2))
	_, err = svc.GetSession(id2)
	require.Error(t, err)
	require.Error(t, svc.KillSession(id2))
	n, err := svc.KillUserSessions(1)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	n, err = svc.KillUserSessions(999)
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	// Cleanup by max age: fresh sessions survive tiny age, expire on huge age.
	n, err = svc.CleanupByMaxAge(time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	n, err = svc.CleanupByMaxAge(0)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	// CleanupExpired similarly.
	_, err = svc.CreateSession(3, "carol", "agent", "", "")
	require.NoError(t, err)
	n, err = svc.CleanupExpired(time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	n, err = svc.CleanupExpired(0)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	// Memory repo duplicate ID rejected.
	repo := repository.NewMemorySessionRepository()
	require.NoError(t, repo.Create(&models.Session{SessionID: "dup", UserID: 1}))
	require.Error(t, repo.Create(&models.Session{SessionID: "dup", UserID: 1}))
}

func TestWave3CustomerPreferencesWithMock(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	svc := NewCustomerPreferencesService(db)
	// GetPreference: present (NullString), no rows, NULL value.
	mock.ExpectQuery("SELECT preferences_value FROM customer_preferences").WithArgs("cust@x", "Language").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow("de"))
	v, err := svc.GetPreference("cust@x", "Language")
	require.NoError(t, err)
	assert.Equal(t, "de", v)
	mock.ExpectQuery("SELECT preferences_value FROM customer_preferences").WithArgs("cust@x", "Language").
		WillReturnError(sql.ErrNoRows)
	v, err = svc.GetPreference("cust@x", "Language")
	require.NoError(t, err)
	assert.Equal(t, "", v)
	mock.ExpectQuery("SELECT preferences_value FROM customer_preferences").WithArgs("cust@x", "Language").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow(nil))
	v, err = svc.GetPreference("cust@x", "Language")
	require.NoError(t, err)
	assert.Equal(t, "", v)
	// SetPreference tx delete+insert; DeletePreference.
	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM customer_preferences").WithArgs("cust@x", "Language").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO customer_preferences").WithArgs("cust@x", "Language", "fr").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	require.NoError(t, svc.SetPreference("cust@x", "Language", "fr"))
	mock.ExpectExec("DELETE FROM customer_preferences").WithArgs("cust@x", "Language").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, svc.DeletePreference("cust@x", "Language"))
	// Derived accessors.
	mock.ExpectQuery("SELECT preferences_value FROM customer_preferences").WithArgs("c", "SessionTimeout").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow("100"))
	assert.Equal(t, 3600, svc.GetSessionTimeout("c"))
	mock.ExpectQuery("SELECT preferences_value FROM customer_preferences").WithArgs("c", "SessionTimeout").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow("xyz"))
	assert.Equal(t, 0, svc.GetSessionTimeout("c"))
	mock.ExpectQuery("SELECT preferences_value FROM customer_preferences").WithArgs("c", "Language").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow("es"))
	assert.Equal(t, "es", svc.GetLanguage("c"))
	mock.ExpectExec("DELETE FROM customer_preferences").WithArgs("c", "Language").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, svc.SetLanguage("c", ""))
	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM customer_preferences").WithArgs("c", "Theme").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO customer_preferences").WithArgs("c", "Theme", "dark").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	require.NoError(t, svc.SetTheme("c", "dark"))
	mock.ExpectExec("DELETE FROM customer_preferences").WithArgs("c", "ThemeMode").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, svc.SetThemeMode("c", ""))
	mock.ExpectQuery("SELECT preferences_value FROM customer_preferences").WithArgs("c", "Theme").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow("light"))
	assert.Equal(t, "light", svc.GetTheme("c"))
	mock.ExpectQuery("SELECT preferences_value FROM customer_preferences").WithArgs("c", "ThemeMode").
		WillReturnError(sql.ErrNoRows)
	assert.Equal(t, "", svc.GetThemeMode("c"))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave3LookupServiceCacheAndTranslation(t *testing.T) {
	svc := NewLookupService()
	assert.NotNil(t, svc)
	svc.InvalidateCache()
	// getTranslation passes through unknown tables / names unchanged.
	assert.Equal(t, "new", svc.getTranslation("other_table", "new", "en"))
	// Seeded cache entry is returned without DB access.
	svc.cache["en"] = &models.TicketFormData{}
	svc.cacheTime["en"] = time.Now()
	got, err := svc.GetTicketFormDataWithLang("en")
	require.NoError(t, err)
	assert.NotNil(t, got)
	got, err = svc.GetTicketFormDataWithLang("") // defaults to en, cache hit
	require.NoError(t, err)
	assert.NotNil(t, got)
	svc.InvalidateCache()
}
