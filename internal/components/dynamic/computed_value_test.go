package dynamic

import "testing"

func TestPrepareComputedValueEscapesScript(t *testing.T) {
	got := prepareComputedValue(`<script>alert(1)</script>`, false)
	if want := `&lt;script&gt;alert(1)&lt;/script&gt;`; got != want {
		t.Fatalf("prepareComputedValue(non-HTML) = %q, want %q", got, want)
	}
}

func TestPrepareComputedValueSanitizesDeclaredHTML(t *testing.T) {
	got := prepareComputedValue(`<span class="badge">ok</span><script>alert(1)</script>`, true)
	if want := `<span class="badge">ok</span>`; got != want {
		t.Fatalf("prepareComputedValue(HTML) = %q, want %q", got, want)
	}
	if got == `<span class="badge">ok</span><script>alert(1)</script>` {
		t.Fatal("script survived sanitization")
	}
}
