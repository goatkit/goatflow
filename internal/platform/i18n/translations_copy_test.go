package i18n

import "testing"

func TestGetTranslations_ReturnsDeepCopy(t *testing.T) {
	i := &I18n{translations: map[string]map[string]interface{}{
		"en": {
			"app":  map[string]interface{}{"name": "GoatFlow"},
			"flat": "value",
		},
	}}

	got := i.GetTranslations("en")
	got["flat"] = "mutated"
	got["app"].(map[string]interface{})["name"] = "mutated"

	again := i.GetTranslations("en")
	if again["flat"] != "value" {
		t.Errorf("top-level mutation leaked into internal translations: %v", again["flat"])
	}
	if again["app"].(map[string]interface{})["name"] != "GoatFlow" {
		t.Errorf("nested mutation leaked into internal translations: %v", again["app"])
	}
	if i.GetTranslations("missing") != nil {
		t.Error("unknown language should return nil")
	}
}
