package customfields

import (
	"log/slog"
	"testing"

	"github.com/goatkit/goatflow/internal/platform/database"
)

func TestWave4CustomfieldsConstructorsAndHelpers(t *testing.T) {
	if r := NewRepositoryWithDB(nil); r == nil {
		t.Fatal("nil-db repo")
	}
	if err := database.InitTestDB(); err == nil {
		if r, err := NewRepository(); err != nil || r == nil {
			t.Errorf("NewRepository: %v", err)
		}
		if err := MigrateLegacyFields(slog.Default()); err != nil {
			t.Errorf("MigrateLegacyFields (no legacy table expected): %v", err)
		}
	}
	if got := toLowerSnake("MyFieldName"); got != "my_field_name" {
		t.Errorf("toLowerSnake = %q", got)
	}
	if got := toLowerSnake("ABC"); got != "a_b_c" {
		t.Errorf("toLowerSnake ABC = %q", got)
	}
	if got := toLowerSnake("already"); got != "already" {
		t.Errorf("toLowerSnake plain = %q", got)
	}
	if cfg, err := convertLegacyConfig("Text", nil); err != nil || cfg != nil {
		t.Errorf("empty config: %v %v", err, cfg)
	}
	if _, err := convertLegacyConfig("Text", []byte("MaxLength: [")); err == nil {
		t.Error("expected yaml error")
	}
	cfg, err := convertLegacyConfig("Text", []byte("MaxLength: 42\n"))
	if err != nil || cfg == nil || string(*cfg) == "" {
		t.Errorf("Text config: %v %v", err, cfg)
	}
	cfg, err = convertLegacyConfig("Dropdown", []byte("PossibleValues:\n  a: Alpha\n  b: Beta\n"))
	if err != nil || cfg == nil {
		t.Fatalf("Dropdown config: %v", err)
	}
	if !contains(string(*cfg), "Alpha") {
		t.Errorf("dropdown options missing: %s", *cfg)
	}
	if cfg, err := convertLegacyConfig("TextArea", []byte("Foo: 1\n")); err != nil || cfg != nil {
		t.Errorf("TextArea should give nil config: %v %v", err, cfg)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
