package plugin

import (
	"context"
	"strings"
	"testing"
)

// Plugin prefixes must be injective and none may be a prefix of another's,
// or one plugin's namespace (e.g. "foo") would swallow another's
// ("foo-bar") through the HasPrefix checks in prefixFieldName and
// filterOwnPrefix.
func TestFieldPrefixIsInjectiveAndNonPrefixing(t *testing.T) {
	names := []string{"foo", "foo-bar", "foo_bar", "foo_", "foo1", "a", "a-b", "a_b", "my-plugin", "my_plugin"}
	seen := map[string]string{}
	for _, n := range names {
		p := fieldPrefix(n)
		if prev, dup := seen[p]; dup {
			t.Errorf("fieldPrefix(%q) = %q collides with fieldPrefix(%q)", n, p, prev)
		}
		seen[p] = n
	}
	for _, a := range names {
		for _, b := range names {
			if a != b && strings.HasPrefix(fieldPrefix(b), fieldPrefix(a)) {
				t.Errorf("fieldPrefix(%q) = %q is a prefix of fieldPrefix(%q) = %q", a, fieldPrefix(a), b, fieldPrefix(b))
			}
		}
	}
	if fieldPrefix("foo") != "foo_3_" || fieldPrefix("foo-bar") != "foo_dbar_7_" {
		t.Errorf("unexpected encodings: foo=%q foo-bar=%q", fieldPrefix("foo"), fieldPrefix("foo-bar"))
	}
}

// Plugin "foo" must not read or write plugin "foo-bar"'s custom fields.
func TestSandboxFooCannotAccessFooBarFields(t *testing.T) {
	ctx := context.Background()
	inner := &mockInnerHostAPI{}
	inner.customFieldsResult = map[string]any{
		"foo_3_status":      "foo-value",
		"foo_dbar_7_status": "bar-value",
	}
	foo := NewSandboxedHostAPI(inner, "foo", ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{{Type: "db", Access: "readwrite"}},
	})
	got, err := foo.CustomFieldsGet(ctx, "Ticket", 1, nil)
	if err != nil {
		t.Fatalf("foo CustomFieldsGet: %v", err)
	}
	if len(got) != 1 || got["status"] != "foo-value" {
		t.Errorf("foo enumeration leaked other plugin's fields: %v", got)
	}
	if foo.prefixFieldName("foo_dbar_7_status") == "foo_dbar_7_status" {
		t.Error("foo.prefixFieldName must not pass through foo-bar's prefixed name")
	}
	if foo.prefixFieldName("status") != "foo_3_status" {
		t.Errorf("foo prefixFieldName = %q, want foo_3_status", foo.prefixFieldName("status"))
	}

	bar := NewSandboxedHostAPI(inner, "foo-bar", ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{{Type: "db", Access: "readwrite"}},
	})
	got, err = bar.CustomFieldsGet(ctx, "Ticket", 1, nil)
	if err != nil {
		t.Fatalf("foo-bar CustomFieldsGet: %v", err)
	}
	if len(got) != 1 || got["status"] != "bar-value" {
		t.Errorf("foo-bar enumeration wrong: %v", got)
	}
}
