package i18n

import (
	"html/template"
	"strings"
	"testing"
	"time"
)

func wave4I18n() *I18n {
	return &I18n{
		translations: map[string]map[string]interface{}{
			"en": {
				"errors":   map[string]interface{}{"validation": map[string]interface{}{"required": "This field is required"}},
				"success":  map[string]interface{}{"saved": "Saved %s"},
				"labels":   map[string]interface{}{"name": "Name"},
				"buttons":  map[string]interface{}{"save": "Save"},
				"messages": map[string]interface{}{"hello": "Hello"},
				"validation": map[string]interface{}{"min": "Too short"},
				"plain":    "Plain",
			},
			"es": {"plain": "Plano"},
		},
		defaultLang:    "en",
		supportedLangs: []string{"en", "es"},
	}
}

func TestWave4TranslateAndHelpers(t *testing.T) {
	i := wave4I18n()
	if got := i.Translate("en", "errors.validation.required"); got != "This field is required" {
		t.Errorf("nested = %q", got)
	}
	if got := i.Translate("es", "errors.validation.required"); got != "This field is required" {
		t.Errorf("fallback to default = %q", got)
	}
	if got := i.Translate("xx", "plain"); got != "Plain" {
		t.Errorf("unsupported falls back = %q", got)
	}
	if got := i.Translate("en", "missing.key"); got != "missing.key" {
		t.Errorf("missing returns key = %q", got)
	}
	if got := i.Translate("en", "success.saved", "OK"); got != "Saved OK" {
		t.Errorf("args = %q", got)
	}
	if got := i.Translate("en", "plain"); got != "Plain" {
		t.Errorf("plain = %q", got)
	}
	if i.GetDefaultLanguage() != "en" {
		t.Error("default")
	}
	if err := i.SetDefaultLanguage("de"); err == nil {
		t.Error("expected error for unsupported default")
	}
	if err := i.SetDefaultLanguage("es"); err != nil || i.GetDefaultLanguage() != "es" {
		t.Errorf("set default: %v %q", err, i.GetDefaultLanguage())
	}
	i.AddTranslation("es", "new.deep.key", "Valor")
	if got := i.T("es", "new.deep.key"); got != "Valor" {
		t.Errorf("AddTranslation nested = %q", got)
	}
	i.AddTranslation("fr", "top", "Haut")
	if got := i.GetTranslations("fr")["top"]; got != "Haut" {
		t.Errorf("AddTranslation new lang stored = %v", got)
	}
}

func TestWave4LoadCustomTranslations(t *testing.T) {
	i := wave4I18n()
	if err := i.LoadCustomTranslations("en", "{bad"); err == nil {
		t.Error("expected parse error")
	}
	if err := i.LoadCustomTranslations("en", `{"plain":"Custom","extra":{"k":"v"}}`); err != nil {
		t.Fatal(err)
	}
	if got := i.T("en", "plain"); got != "Custom" {
		t.Errorf("merged override = %q", got)
	}
	if got := i.T("en", "extra.k"); got != "v" {
		t.Errorf("merged new key = %q", got)
	}
	if got := i.T("en", "labels.name"); got != "Name" {
		t.Errorf("existing preserved = %q", got)
	}
	if err := i.LoadCustomTranslations("de", `{"x":"y"}`); err != nil || i.GetTranslations("de")["x"] != "y" {
		t.Errorf("new lang load: %v", err)
	}
}

func TestWave4PackageHelpers(t *testing.T) {
	// Ensure global instance exists (idempotent).
	_ = GetInstance()
	if got := Error("en", "validation.required"); !strings.Contains(got, "required") && got == "" {
		t.Error("Error helper empty")
	}
	// Success/Label/etc use prefixed keys; missing keys return full key.
	if got := Label("en", "nope"); got != "labels.nope" {
		t.Errorf("Label missing = %q", got)
	}
	if got := Button("en", "nope"); got != "buttons.nope" {
		t.Errorf("Button missing = %q", got)
	}
	if got := Message("en", "nope"); got != "messages.nope" {
		t.Errorf("Message missing = %q", got)
	}
	if got := Validation("en", "nope"); got != "validation.nope" {
		t.Errorf("Validation missing = %q", got)
	}
	_ = Success("en", "nope")
}

func TestWave4TemplateFuncs(t *testing.T) {
	fm := TemplateFuncs("en")
	for _, k := range []string{"t", "T", "trans", "timeAgo", "formatDate", "formatTime", "formatDateTime", "pluralize", "currency", "number", "percent"} {
		if _, ok := fm[k]; !ok {
			t.Errorf("missing func %s", k)
		}
	}
	now := time.Date(2026, 12, 26, 15, 4, 5, 0, time.UTC)
	if got := fm["formatDate"].(func(time.Time) string)(now); got != "Dec 26, 2026" {
		t.Errorf("formatDate en = %q", got)
	}
	if got := fm["formatDate"].(func(time.Time) string)(now); got == "" {
		t.Error("formatDate empty")
	}
	// Direct creators for locale branches.
	if got := createFormatDateFunc("fr")(now); got != "26 Dec 2026" {
		t.Errorf("fr date = %q", got)
	}
	if got := createFormatDateFunc("de")(now); got != "26. Dec 2026" {
		t.Errorf("de date = %q", got)
	}
	if got := createFormatDateFunc("ja")(now); got != "2026年12月26日" {
		t.Errorf("ja date = %q", got)
	}
	if got := createFormatDateFunc("xx")(now); got != "2026-12-26" {
		t.Errorf("default date = %q", got)
	}
	if got := createFormatTimeFunc("en")(now); got != "3:04 PM" {
		t.Errorf("en time = %q", got)
	}
	if got := createFormatTimeFunc("de")(now); got != "15:04" {
		t.Errorf("de time = %q", got)
	}
	if got := createFormatDateTimeFunc("en")(now); got != "Dec 26, 2026 3:04 PM" {
		t.Errorf("datetime = %q", got)
	}
	if got := createPluralizeFunc("en")(1, "apple", "apples"); got != "apple" {
		t.Errorf("plural 1 = %q", got)
	}
	if got := createPluralizeFunc("en")(0, "apple", "apples"); got != "apples" {
		t.Errorf("plural 0 = %q", got)
	}
	if got := createCurrencyFunc("en")(12.5); got != "$12.50" {
		t.Errorf("currency en = %q", got)
	}
	if got := createCurrencyFunc("de")(12.5); got != "12,50 €" {
		t.Errorf("currency de = %q", got)
	}
	if got := createCurrencyFunc("ja")(1200); got != "¥1,200" {
		t.Errorf("currency ja = %q", got)
	}
	if got := createNumberFunc("en")(1234567); got != "1,234,567" {
		t.Errorf("number int = %q", got)
	}
	if got := createNumberFunc("en")(int64(42)); got != "42" {
		t.Errorf("number int64 = %q", got)
	}
	if got := createNumberFunc("en")(float32(3)); got != "3" {
		t.Errorf("number float32 = %q", got)
	}
	if got := createNumberFunc("en")(2.9); got != "3" {
		t.Errorf("number float64 = %q", got)
	}
	if got := createNumberFunc("en")("nope"); got != "0" {
		t.Errorf("number other = %q", got)
	}
	if got := createPercentFunc("en")(0.5); got != "50.0%" {
		t.Errorf("percent = %q", got)
	}
	if got := formatNumber(1234567.891, 2, "fr"); got != "1.234.567,89" {
		t.Errorf("formatNumber fr = %q", got)
	}
	if got := formatNumber(-1234.5, 1, "en"); got != "-1,234.5" {
		t.Errorf("formatNumber neg = %q", got)
	}
	if got := formatNumber(42, 0, "en"); got != "42" {
		t.Errorf("formatNumber small = %q", got)
	}
	// timeAgo buckets
	if got := createTimeAgoFunc("en")(time.Now().Add(-30 * time.Second)); got == "" {
		t.Error("timeAgo just now empty")
	}
	if got := createTimeAgoFunc("en")(time.Now().Add(-90 * time.Second)); got == "" {
		t.Error("timeAgo minutes empty")
	}
	if got := createTimeAgoFunc("en")(time.Now().Add(-2 * time.Hour)); got == "" {
		t.Error("timeAgo hours empty")
	}
	if got := createTimeAgoFunc("en")(time.Now().Add(-48 * time.Hour)); got == "" {
		t.Error("timeAgo days empty")
	}
	if got := createTimeAgoFunc("en")(time.Now().Add(-10 * 24 * time.Hour)); got == "" {
		t.Error("timeAgo weeks empty")
	}
	if got := createTimeAgoFunc("en")(time.Now().Add(-60 * 24 * time.Hour)); got == "" {
		t.Error("timeAgo months empty")
	}
	if got := createTimeAgoFunc("en")(time.Now().Add(-400 * 24 * time.Hour)); got == "" {
		t.Error("timeAgo years empty")
	}
	// Render through a real template.
	tpl, err := template.New("x").Funcs(fm).Parse(`{{formatDate .}}|{{pluralize 2 "a" "as"}}|{{currency 1}}`)
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	if err := tpl.Execute(&sb, now); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sb.String(), "Dec 26, 2026") {
		t.Errorf("template render = %q", sb.String())
	}
}
