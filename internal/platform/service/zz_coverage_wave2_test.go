package service

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func wave2MockDB(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db, mock
}

func TestWave2UserPreferencesDerived(t *testing.T) {
	db, mock := wave2MockDB(t)
	svc := NewUserPreferencesService(db)

	// GetPreference: present and absent.
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(5, "Language").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow([]byte("de")))
	assert.Equal(t, "de", svc.GetLanguage(5))
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(5, "Language").
		WillReturnError(sql.ErrNoRows)
	assert.Equal(t, "", svc.GetLanguage(5))

	// SetPreference: delete-then-insert in a transaction.
	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM user_preferences").WithArgs(5, "Theme").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO user_preferences").WithArgs(5, "Theme", []byte("dark")).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	require.NoError(t, svc.SetTheme(5, "dark"))

	// Empty theme clears the preference.
	mock.ExpectExec("DELETE FROM user_preferences").WithArgs(5, "Theme").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, svc.SetTheme(5, ""))

	// Session timeout: unset -> 0, out-of-range clamps.
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(5, "SessionTimeout").
		WillReturnError(sql.ErrNoRows)
	assert.Equal(t, 0, svc.GetSessionTimeout(5))
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(5, "SessionTimeout").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow([]byte("99999")))
	gotTimeout := svc.GetSessionTimeout(5)
	assert.Positive(t, gotTimeout)
	assert.LessOrEqual(t, gotTimeout, 99999)

	// Reminders default enabled; stored "0" disables.
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(5, "RemindersEnabled").
		WillReturnError(sql.ErrNoRows)
	enabled, err := svc.GetRemindersEnabled(5)
	require.NoError(t, err)
	assert.True(t, enabled)
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(5, "RemindersEnabled").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow([]byte("0")))
	enabled, err = svc.GetRemindersEnabled(5)
	require.NoError(t, err)
	assert.False(t, enabled)

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2ValidateTimezone(t *testing.T) {
	require.NoError(t, ValidateTimezone("Europe/London"))
	require.ErrorIs(t, ValidateTimezone(""), ErrInvalidTimezone)
	require.ErrorIs(t, ValidateTimezone("Local"), ErrInvalidTimezone)
	require.ErrorIs(t, ValidateTimezone("Not/AZone"), ErrInvalidTimezone)
	require.ErrorIs(t, ValidateTimezone("x"), ErrInvalidTimezone)

	db, _ := wave2MockDB(t)
	svc := NewUserPreferencesService(db)
	require.ErrorIs(t, svc.SetTimezone(1, "Not/AZone"), ErrInvalidTimezone)
	require.ErrorIs(t, svc.SetTimezone(1, "Local"), ErrInvalidTimezone)
}

func TestWave2DashboardWidgets(t *testing.T) {
	db, mock := wave2MockDB(t)
	svc := NewUserPreferencesService(db)

	// No config -> nil config, all widgets enabled by default.
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(9, "DashboardWidgets").
		WillReturnError(sql.ErrNoRows)
	config, err := svc.GetDashboardWidgets(9)
	require.NoError(t, err)
	assert.Nil(t, config)
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(9, "DashboardWidgets").
		WillReturnError(sql.ErrNoRows)
	assert.True(t, svc.IsWidgetEnabled(9, "plugin", "widget"))

	// Stored config with one disabled widget.
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(9, "DashboardWidgets").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).
			AddRow([]byte(`[{"widget_id":"plugin:widget","enabled":false},{"widget_id":"plugin:other","enabled":true}]`)))
	assert.False(t, svc.IsWidgetEnabled(9, "plugin", "widget"))
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(9, "DashboardWidgets").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).
			AddRow([]byte(`[{"widget_id":"plugin:widget","enabled":false}]`)))
	assert.True(t, svc.IsWidgetEnabled(9, "plugin", "unlisted"), "unlisted widgets default enabled")

	// Malformed stored config is an error, not a silent default.
	mock.ExpectQuery("SELECT preferences_value FROM user_preferences").WithArgs(9, "DashboardWidgets").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow([]byte("{bad json")))
	_, err = svc.GetDashboardWidgets(9)
	require.Error(t, err)

	// Empty config deletes the preference.
	mock.ExpectExec("DELETE FROM user_preferences").WithArgs(9, "DashboardWidgets").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, svc.SetDashboardWidgets(9, nil))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2CustomerPreferencesBackend(t *testing.T) {
	db, mock := wave2MockDB(t)
	b := NewCustomerPreferencesBackend(db, "customer@example.com")

	mock.ExpectQuery("SELECT preferences_value FROM customer_preferences").WithArgs("customer@example.com", "K").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow("v"))
	v, err := b.Get("K")
	require.NoError(t, err)
	assert.Equal(t, "v", v)

	mock.ExpectQuery("SELECT preferences_value FROM customer_preferences").WithArgs("customer@example.com", "Missing").
		WillReturnError(sql.ErrNoRows)
	v, err = b.Get("Missing")
	require.NoError(t, err)
	assert.Equal(t, "", v)

	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM customer_preferences").WithArgs("customer@example.com", "K").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO customer_preferences").WithArgs("customer@example.com", "K", "new").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	require.NoError(t, b.Set("K", "new"))

	mock.ExpectExec("DELETE FROM customer_preferences").WithArgs("customer@example.com", "K").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, b.Delete("K"))

	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM customer_preferences").WithArgs("customer@example.com", "Old").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("DELETE FROM customer_preferences").WithArgs("customer@example.com", "New").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO customer_preferences").WithArgs("customer@example.com", "New", "val").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	require.NoError(t, b.SetAndDelete(map[string]string{"New": "val"}, []string{"Old"}))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2UserPreferencesBackendSetAndDelete(t *testing.T) {
	db, mock := wave2MockDB(t)
	b := NewUserPreferencesBackend(db, 42)

	// Existing row: UPDATE affects 1, no insert.
	mock.ExpectExec("UPDATE user_preferences").WithArgs("v", 42, "K").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, b.Set("K", "v"))
	// Missing row: UPDATE affects 0, then INSERT.
	mock.ExpectExec("UPDATE user_preferences").WithArgs("v2", 42, "K2").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("INSERT INTO user_preferences").WithArgs(42, "K2", "v2").WillReturnResult(sqlmock.NewResult(1, 1))
	require.NoError(t, b.Set("K2", "v2"))

	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM user_preferences").WithArgs(42, "Del").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("DELETE FROM user_preferences").WithArgs(42, "New").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO user_preferences").WithArgs(42, "New", "val").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	require.NoError(t, b.SetAndDelete(map[string]string{"New": "val"}, []string{"Del"}))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2TOTPForCustomerAndStatus(t *testing.T) {
	db, mock := wave2MockDB(t)
	svc := NewCustomerTOTPService(db, "GoatFlow", "cust@example.com")
	assert.NotNil(t, svc.ForUser(1))
	assert.NotNil(t, svc.ForCustomer("other"))

	// Disabled customer: enabled flag unset.
	mock.ExpectQuery("SELECT preferences_value FROM customer_preferences").WithArgs("cust@example.com", "UserTOTPEnabled").
		WillReturnError(sql.ErrNoRows)
	assert.False(t, svc.IsEnabledForCustomer("cust@example.com"))

	// LoginStatus surfaces the enabled flag and recovery code count.
	mock.ExpectQuery("SELECT preferences_value FROM customer_preferences").WithArgs("cust@example.com", "UserTOTPEnabled").
		WillReturnRows(sqlmock.NewRows([]string{"preferences_value"}).AddRow("0"))
	mock.ExpectQuery("SELECT preferences_value FROM customer_preferences").WithArgs("cust@example.com", "UserTOTPRecoveryCodes").
		WillReturnError(sql.ErrNoRows)
	enabled, codes, err := svc.LoginStatusForCustomer("cust@example.com")
	require.NoError(t, err)
	assert.False(t, enabled)
	assert.Equal(t, 0, codes)

	// ForceDisable clears TOTP keys via SetAndDelete.
	mock.ExpectBegin()
	for _, k := range []string{"UserTOTPSecret", "UserTOTPEnabled", "UserTOTPRecoveryCodes", "UserTOTPPendingSecret", "UserTOTPPendingRecoveryCodes"} {
		mock.ExpectExec("DELETE FROM customer_preferences").WithArgs("cust@example.com", k).WillReturnResult(sqlmock.NewResult(0, 1))
	}
	mock.ExpectCommit()
	require.NoError(t, svc.ForceDisableForCustomer("cust@example.com"))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2WebAuthnHelpers(t *testing.T) {
	assert.Equal(t, "", hostWithoutPort(""))
	assert.Equal(t, "example.com", hostWithoutPort("example.com:8080"))
	assert.Equal(t, "example.com", hostWithoutPort("example.com"))
	assert.Equal(t, "::1", hostWithoutPort("[::1]:8443"))

	assert.Equal(t, []string{"a", "b"}, splitCSV(" a, b,, "))
	assert.Empty(t, splitCSV(""))

	req := httptest.NewRequest(http.MethodGet, "https://example.com:8443/login", nil)
	assert.Equal(t, "https://example.com:8443/login", req.URL.String())
	assert.Equal(t, "https://example.com:8443", requestOrigin(req))
	assert.Equal(t, "", requestOrigin(nil))
	req2 := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	req2.Header.Set("X-Forwarded-Proto", "https")
	req2.Header.Set("X-Forwarded-Host", "public.example.com")
	assert.Equal(t, "https://public.example.com", requestOrigin(req2))

	t.Setenv("GOATFLOW_WEBAUTHN_RP_ID", "")
	t.Setenv("GOATFLOW_WEBAUTHN_ORIGINS", "")
	cfg := webAuthnConfigFromRequest(req)
	assert.Equal(t, "example.com", cfg.RPID)
	assert.Equal(t, "GoatFlow", cfg.RPDisplayName)
	assert.Contains(t, cfg.RPOrigins, "https://example.com:8443")

	assert.Equal(t, "42", AgentWebAuthnUserKey(42))
	assert.Equal(t, []byte("agent:42"), webAuthnUserID(WebAuthnUserTypeAgent, "42"))
	typ, key, ok := parseWebAuthnUserID([]byte("customer:terry"))
	assert.True(t, ok)
	assert.Equal(t, "customer", typ)
	assert.Equal(t, "terry", key)
	_, _, ok = parseWebAuthnUserID([]byte("bogus"))
	assert.False(t, ok)
	_, _, ok = parseWebAuthnUserID([]byte("agent:"))
	assert.False(t, ok)
	assert.True(t, validWebAuthnUserType(WebAuthnUserTypeAgent))
	assert.False(t, validWebAuthnUserType("other"))

	token, err := randomWebAuthnToken()
	require.NoError(t, err)
	assert.Len(t, token, 43)
	assert.Equal(t, "aGVsbG8", encodeCredentialID([]byte("hello")))

	// CountCredentials via sqlmock.
	db, mock := wave2MockDB(t)
	mock.ExpectQuery("SELECT COUNT").WithArgs(WebAuthnUserTypeAgent, "42").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))
	n, err := CountWebAuthnCredentials(db, WebAuthnUserTypeAgent, "42")
	require.NoError(t, err)
	assert.Equal(t, 2, n)

	// IsEnabled / DeleteAll.
	svc := &WebAuthnService{db: db}
	mock.ExpectQuery("SELECT COUNT").WithArgs(WebAuthnUserTypeAgent, "42").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	assert.True(t, svc.IsEnabled(WebAuthnUserTypeAgent, "42"))
	mock.ExpectExec("DELETE FROM gk_webauthn_credential").WithArgs(WebAuthnUserTypeAgent, "42").
		WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, DeleteAllWebAuthnCredentials(db, WebAuthnUserTypeAgent, "42"))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2WebAuthnCeremonyStore(t *testing.T) {
	store := &webAuthnCeremonyStore{sessions: map[string]webAuthnCeremony{}}
	store.Put(WebAuthnUserTypeAgent, "42", "login", webauthn.SessionData{Challenge: "x"})
	c, ok := store.Take(WebAuthnUserTypeAgent, "42", "login")
	require.True(t, ok)
	assert.Equal(t, "agent", c.UserType)
	_, ok = store.Take(WebAuthnUserTypeAgent, "42", "login")
	assert.False(t, ok, "ceremonies are single-use")

	// Expired ceremonies are dropped on Put.
	store.PutCeremony(webAuthnCeremony{UserType: "agent", UserKey: "1", Purpose: "login", Expires: time.Now().Add(-time.Hour)})
	_, ok = store.Take("agent", "1", "login")
	assert.False(t, ok)
}
