package shared

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// These tests verify the shared wrapper functions correctly delegate to the convert package.
// Exhaustive conversion tests are in internal/convert/convert_test.go.

func TestToInt(t *testing.T) {
	// Verify wrapper delegates correctly with representative cases
	tests := []struct {
		name     string
		input    interface{}
		fallback int
		want     int
	}{
		{"int", 42, 0, 42},
		{"uint", uint(42), 0, 42},
		{"string valid", "42", 0, 42},
		{"string invalid", "abc", 99, 99},
		{"nil", nil, 99, 99},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ToInt(tt.input, tt.fallback); got != tt.want {
				t.Errorf("ToInt(%v, %d) = %v, want %v", tt.input, tt.fallback, got, tt.want)
			}
		})
	}
}

func TestToUint(t *testing.T) {
	// Verify wrapper delegates correctly with representative cases
	tests := []struct {
		name     string
		input    interface{}
		fallback uint
		want     uint
	}{
		{"int positive", 42, 0, 42},
		{"int negative", -5, 99, 99},
		{"uint", uint(42), 0, 42},
		{"string valid", "42", 0, 42},
		{"nil", nil, 99, 99},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ToUint(tt.input, tt.fallback); got != tt.want {
				t.Errorf("ToUint(%v, %d) = %v, want %v", tt.input, tt.fallback, got, tt.want)
			}
		})
	}
}

func TestToString(t *testing.T) {
	// Verify wrapper delegates correctly with representative cases
	tests := []struct {
		name     string
		input    interface{}
		fallback string
		want     string
	}{
		{"string", "hello", "", "hello"},
		{"int", 42, "", "42"},
		{"nil", nil, "fallback", "fallback"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ToString(tt.input, tt.fallback); got != tt.want {
				t.Errorf("ToString(%v, %q) = %q, want %q", tt.input, tt.fallback, got, tt.want)
			}
		})
	}
}

func TestGetUserIDIgnoresPlantedCookie(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/", nil)
	c.Request.AddCookie(&http.Cookie{Name: "user_id", Value: "42"})

	if got := GetUserID(c); got != 0 {
		t.Errorf("GetUserID with planted cookie = %d, want 0", got)
	}
	m := GetUserMapForTemplate(c)
	if m["ID"] != 0 {
		t.Errorf("GetUserMapForTemplate ID with planted cookie = %v, want 0", m["ID"])
	}
	if IsAuthenticated(c) {
		t.Error("IsAuthenticated with planted cookie = true, want false")
	}

	// A context value set by auth middleware is honoured.
	c.Set("user_id", 7)
	if got := GetUserID(c); got != 7 {
		t.Errorf("GetUserID with middleware context = %d, want 7", got)
	}
}

func TestSendToastEscapesMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/", nil)
	c.Request.Header.Set("HX-Request", "true")
	SendToastResponse(c, true, "<script>alert(1)</script>", "")
	if strings.Contains(w.Body.String(), "<script>alert(1)</script>") {
		t.Errorf("toast message not escaped: %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "&lt;script&gt;") {
		t.Errorf("toast message missing escaped form: %s", w.Body.String())
	}

	w2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(w2)
	c2.Request = httptest.NewRequest("GET", "/", nil)
	c2.Request.Header.Set("HX-Request", "true")
	SendToastError(c2, http.StatusBadRequest, "<img src=x onerror=alert(1)>")
	if strings.Contains(w2.Body.String(), "<img src=x onerror") {
		t.Errorf("toast error message not escaped: %s", w2.Body.String())
	}
}
