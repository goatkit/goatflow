package service

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWave3UserPreferencesTimezoneAndWidgets(t *testing.T) {
	require.ErrorIs(t, ValidateTimezone(""), ErrInvalidTimezone)
	require.ErrorIs(t, ValidateTimezone("Local"), ErrInvalidTimezone)
	require.ErrorIs(t, ValidateTimezone("Not/AZone"), ErrInvalidTimezone)
	require.ErrorIs(t, ValidateTimezone("Europe/"+string(make([]byte, 60))), ErrInvalidTimezone)
	require.NoError(t, ValidateTimezone("Europe/London"))
	require.NoError(t, ValidateTimezone("UTC"))

	db, mock := wave2MockDB(t)
	svc := NewUserPreferencesService(db)
	// GetTimezone: valid stored, invalid stored -> "".
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(7, "UserTimeZone").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow("Europe/London"))
	assert.Equal(t, "Europe/London", svc.GetTimezone(7))
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(7, "UserTimeZone").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow("Bogus/Zone"))
	assert.Equal(t, "", svc.GetTimezone(7))
	// SetTimezone valid: delete+insert tx.
	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM user_preferences").WithArgs(7, "UserTimeZone").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO user_preferences").WithArgs(7, "UserTimeZone", []byte("UTC")).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	require.NoError(t, svc.SetTimezone(7, "UTC"))
	// SetTimezone invalid / empty (delete only).
	require.ErrorIs(t, svc.SetTimezone(7, "Bogus/Zone"), ErrInvalidTimezone)
	mock.ExpectExec("DELETE FROM user_preferences").WithArgs(7, "UserTimeZone").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, svc.SetTimezone(7, ""))

	// Widgets: empty config -> nil; bad JSON -> error; stored parsed.
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(8, "DashboardWidgets").
		WillReturnError(sql.ErrNoRows)
	cfg, err := svc.GetDashboardWidgets(8)
	require.NoError(t, err)
	assert.Nil(t, cfg)
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(8, "DashboardWidgets").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow("{bad"))
	_, err = svc.GetDashboardWidgets(8)
	require.Error(t, err)
	stored := []DashboardWidgetConfig{{WidgetID: "plug:wid", Enabled: false, Position: 1}}
	raw, _ := json.Marshal(stored)
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(8, "DashboardWidgets").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow(raw))
	cfg, err = svc.GetDashboardWidgets(8)
	require.NoError(t, err)
	assert.Equal(t, stored, cfg)
	// IsWidgetEnabled: explicit false, missing -> true, no config -> true.
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(8, "DashboardWidgets").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow(raw))
	assert.False(t, svc.IsWidgetEnabled(8, "plug", "wid"))
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(8, "DashboardWidgets").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow(raw))
	assert.True(t, svc.IsWidgetEnabled(8, "plug", "other"))
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(9, "DashboardWidgets").
		WillReturnError(sql.ErrNoRows)
	assert.True(t, svc.IsWidgetEnabled(9, "plug", "wid"))
	// SetDashboardWidgets: empty deletes; non-empty inserts.
	mock.ExpectExec("DELETE FROM user_preferences").WithArgs(8, "DashboardWidgets").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, svc.SetDashboardWidgets(8, nil))
	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM user_preferences").WithArgs(8, "DashboardWidgets").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO user_preferences").WithArgs(8, "DashboardWidgets", sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	require.NoError(t, svc.SetDashboardWidgets(8, stored))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave3UserPreferencesErrorsAndClamps(t *testing.T) {
	db, mock := wave2MockDB(t)
	svc := NewUserPreferencesService(db)
	// GetPreference non-NoRows error surfaces.
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(1, "K").
		WillReturnError(sql.ErrConnDone)
	_, err := svc.GetPreference(1, "K")
	require.Error(t, err)
	// SetPreference delete failure rolls back.
	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM user_preferences").WithArgs(1, "K").WillReturnError(sql.ErrConnDone)
	mock.ExpectRollback()
	require.Error(t, svc.SetPreference(1, "K", "v"))
	// SetSessionTimeout clamps low/high and passes 0 through.
	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM user_preferences").WithArgs(1, "SessionTimeout").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO user_preferences").WithArgs(1, "SessionTimeout", []byte("3600")).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	require.NoError(t, svc.SetSessionTimeout(1, 10))
	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM user_preferences").WithArgs(1, "SessionTimeout").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO user_preferences").WithArgs(1, "SessionTimeout", []byte("604800")).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	require.NoError(t, svc.SetSessionTimeout(1, 99999999))
	// GetSessionTimeout clamps + non-numeric.
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(1, "SessionTimeout").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow([]byte("100")))
	assert.Equal(t, 3600, svc.GetSessionTimeout(1))
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(1, "SessionTimeout").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow([]byte("abc")))
	assert.Equal(t, 0, svc.GetSessionTimeout(1))
	// Derived setters: theme mode empty deletes, reminders on/off.
	mock.ExpectExec("DELETE FROM user_preferences").WithArgs(1, "ThemeMode").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, svc.SetThemeMode(1, ""))
	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM user_preferences").WithArgs(1, "RemindersEnabled").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO user_preferences").WithArgs(1, "RemindersEnabled", []byte("0")).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	require.NoError(t, svc.SetRemindersEnabled(1, false))
	// GetRemindersEnabled propagates DB error.
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(1, "RemindersEnabled").
		WillReturnError(sql.ErrConnDone)
	_, err = svc.GetRemindersEnabled(1)
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave3AuthServiceConstructionAndProviderOrder(t *testing.T) {
	t.Setenv("AUTH_PROVIDERS", " database, , unknown-provider-xyz ")
	svc := NewAuthService(nil, nil, nil, nil, nil)
	require.NotNil(t, svc)
	t.Setenv("AUTH_PROVIDERS", "")
	svc = NewAuthService(nil, nil, nil, nil, nil)
	require.NotNil(t, svc)
	// ValidateAuthProviders with no LDAP env: no error.
	t.Setenv("LDAP_ENABLED", "")
	require.NoError(t, ValidateAuthProviders())
}

func TestWave3WebAuthnPureHelpers(t *testing.T) {
	assert.True(t, validWebAuthnUserType("agent"))
	assert.True(t, validWebAuthnUserType("customer"))
	assert.False(t, validWebAuthnUserType("bogus"))
	assert.Equal(t, "42", AgentWebAuthnUserKey(42))
	assert.Equal(t, []byte("agent:42"), webAuthnUserID("agent", "42"))
	typ, key, ok := parseWebAuthnUserID([]byte("customer:login@x"))
	assert.True(t, ok)
	assert.Equal(t, "customer", typ)
	assert.Equal(t, "login@x", key)
	_, _, ok = parseWebAuthnUserID([]byte("nocolon"))
	assert.False(t, ok)
	_, _, ok = parseWebAuthnUserID([]byte(":key"))
	assert.False(t, ok)
	assert.Equal(t, []string{"a", "b", "c"}, splitCSV("a, b,,c"))
	assert.Equal(t, []string{}, splitCSV(""))
	assert.Equal(t, []string{}, splitCSV(" , ,"))
	assert.Equal(t, "YWJj", encodeCredentialID([]byte("abc"))) // base64url
	assert.Equal(t, "host.example", hostWithoutPort("host.example:443"))
	assert.Equal(t, "host.example", hostWithoutPort("host.example"))
	// Request origin from httptest request.
	req := httptest.NewRequest(http.MethodGet, "https://example.com:8443/x", nil)
	assert.Contains(t, requestOrigin(req), "example.com")
	// Ceremony store put/take + expiry cleanup.
	store := &webAuthnCeremonyStore{sessions: map[string]webAuthnCeremony{}}
	assert.NotEmpty(t, webAuthnCeremonyKey("agent", "42", "registration"))
	assert.NotEqual(t, webAuthnCeremonyKey("agent", "42", "registration"), webAuthnCeremonyKey("agent", "42", "login"))
	cer := newWebAuthnCeremony("agent", "42", "registration", webauthn.SessionData{})
	assert.Equal(t, "agent", cer.UserType)
	assert.False(t, cer.Expires.IsZero())
	store.Put("agent", "42", "registration", webauthn.SessionData{})
	taken, ok := store.Take("agent", "42", "registration")
	assert.True(t, ok)
	assert.Equal(t, "agent", taken.UserType)
	_, ok = store.Take("agent", "42", "registration")
	assert.False(t, ok)
	_, ok = store.Take("missing", "1", "login")
	assert.False(t, ok)
	// Expired ceremony is dropped on Take.
	store.PutCeremony(webAuthnCeremony{UserType: "agent", UserKey: "9", Purpose: "login", Expires: time.Now().Add(-time.Minute)})
	_, ok = store.Take("agent", "9", "login")
	assert.False(t, ok)
	tok, err := randomWebAuthnToken()
	require.NoError(t, err)
	assert.NotEmpty(t, tok)
}
