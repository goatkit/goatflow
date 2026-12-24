package api

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// Textareas holding salutation/signature bodies are read back via
// JS .value, so their contents must always be |escape: |safe lets a
// stored `</textarea><script>` break out of the element.
func TestEmailIdentitiesTextareasEscapeBody(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "templates", "pages", "admin", "email_identities.pongo2"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	if regexp.MustCompile(`(?m)<textarea[^>]*>\{\{[^}]*\|safe[^}]*\}\}</textarea>`).MatchString(src) {
		t.Fatal("textarea renders a value with |safe")
	}
	for _, want := range []string{
		`{{ sal.Text|escape }}`,
		`{{ sig.Text|escape }}`,
	} {
		if !regexp.MustCompile(regexp.QuoteMeta(want)).MatchString(src) {
			t.Fatalf("template missing %q", want)
		}
	}
}
