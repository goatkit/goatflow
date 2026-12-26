package service

import (
	"fmt"
	"testing"
	"time"

	"github.com/goatkit/goatflow/internal/platform/database"
)

func TestWave4UserPreferencesRoundTrip(t *testing.T) {
	if err := database.InitTestDB(); err != nil {
		t.Fatalf("InitTestDB: %v", err)
	}
	db, err := database.GetDB()
	if err != nil {
		t.Fatalf("GetDB: %v", err)
	}
	// sql-converted: SQLite-only test fixture
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS user_preferences (user_id INTEGER NOT NULL, preferences_key VARCHAR(255) NOT NULL, preferences_value BLOB)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	userID := int(time.Now().UnixNano() % 100000000)
	if _, err := db.Exec(database.ConvertPlaceholders(	`INSERT INTO users (id, login, first_name, last_name, valid_id, pw, create_time, create_by, change_time, change_by) VALUES (?, ?, ?, ?, 1, '', NOW(), 1, NOW(), 1)`), userID, fmt.Sprintf("wave4_pref_%d", userID), "Wave4", "Pref"); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	svc := NewUserPreferencesService(db)
	if svc == nil {
		t.Fatal("nil service")
	}
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM user_preferences WHERE user_id = ?`), userID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM users WHERE id = ?`), userID)
	})
	// Unset preference: empty, no error.
	if v, err := svc.GetPreference(userID, "Language"); err != nil || v != "" {
		t.Errorf("unset = %q err=%v", v, err)
	}
	if err := svc.SetLanguage(userID, "de"); err != nil {
		t.Fatal(err)
	}
	if got := svc.GetLanguage(userID); got != "de" {
		t.Errorf("language = %q", got)
	}
	// Re-set replaces (delete-then-insert).
	if err := svc.SetLanguage(userID, "fr"); err != nil {
		t.Fatal(err)
	}
	if got := svc.GetLanguage(userID); got != "fr" {
		t.Errorf("language after replace = %q", got)
	}
	// Empty deletes.
	if err := svc.SetLanguage(userID, ""); err != nil {
		t.Fatal(err)
	}
	if got := svc.GetLanguage(userID); got != "" {
		t.Errorf("language after clear = %q", got)
	}
	if err := svc.SetTheme(userID, "dark"); err != nil || svc.GetTheme(userID) != "dark" {
		t.Errorf("theme round trip")
	}
	if err := svc.SetTheme(userID, ""); err != nil || svc.GetTheme(userID) != "" {
		t.Errorf("theme clear")
	}
	if err := svc.SetThemeMode(userID, "dark"); err != nil || svc.GetThemeMode(userID) != "dark" {
		t.Errorf("theme mode round trip")
	}
	if err := svc.SetThemeMode(userID, ""); err != nil || svc.GetThemeMode(userID) != "" {
		t.Errorf("theme mode clear")
	}
	// Session timeout clamping.
	if err := svc.SetSessionTimeout(userID, 10); err != nil {
		t.Fatal(err)
	}
	if got := svc.GetSessionTimeout(userID); got < 3600 {
		t.Errorf("timeout clamped low = %d", got)
	}
	if err := svc.SetSessionTimeout(userID, 99999999); err != nil {
		t.Fatal(err)
	}
	if got := svc.GetSessionTimeout(userID); got > 604800 {
		t.Errorf("timeout clamped high = %d", got)
	}
	if err := svc.SetSessionTimeout(userID, 7200); err != nil || svc.GetSessionTimeout(userID) != 7200 {
		t.Errorf("timeout exact")
	}
	if err := svc.DeletePreference(userID, "SessionTimeout"); err != nil || svc.GetSessionTimeout(userID) != 0 {
		t.Errorf("timeout deleted should be 0")
	}
	_ = fmt.Sprint()
}
