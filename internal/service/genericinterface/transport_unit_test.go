package genericinterface

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/goatkit/goatflow/internal/models"
)

func TestParseGITimeout(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"30s":   30 * time.Second,
		"30":    30 * time.Second,
		"500ms": 500 * time.Millisecond,
		"1m":    time.Minute,
	} {
		got, err := parseGITimeout(in)
		if err != nil || got != want {
			t.Errorf("parseGITimeout(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := parseGITimeout("30ss"); err == nil {
		t.Error("parseGITimeout(30ss): want error")
	}
}

func TestSOAPBuildBodyRejectsBadNames(t *testing.T) {
	soap := NewSOAPTransport()
	for _, tc := range []struct {
		op   string
		data map[string]interface{}
	}{
		{"Ping", map[string]interface{}{"</evil>": 1}},
		{"Ping</evil>", map[string]interface{}{"x": 1}},
		{"Ping", map[string]interface{}{"1bad": 1}},
		{"Ping", map[string]interface{}{"ns:x": 1}},
	} {
		if _, err := soap.buildSOAPBody(models.TransportHTTPConfig{}, &Request{Operation: tc.op, Data: tc.data}); err == nil {
			t.Errorf("buildSOAPBody(%q, %v): want error", tc.op, tc.data)
		}
	}
	if _, err := soap.buildSOAPBody(models.TransportHTTPConfig{NameSpace: "not-a-url"}, &Request{Operation: "Ping"}); err == nil {
		t.Error("non-URL namespace: want error")
	}
}

func TestSOAPBuildBodyEscapesValues(t *testing.T) {
	soap := NewSOAPTransport()
	body, err := soap.buildSOAPBody(models.TransportHTTPConfig{NameSpace: "http://example.com/"}, &Request{
		Operation: "Ping",
		Data:      map[string]interface{}{"msg": `<b>&"x"</b>`},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if strings.Contains(s, `<b>&`) || !strings.Contains(s, "&lt;b&gt;&amp;") {
		t.Errorf("value not escaped: %s", s)
	}
	if !strings.Contains(s, `xmlns="http://example.com/"`) {
		t.Errorf("missing xmlns: %s", s)
	}
}

func TestTransportApplyAuthBearer(t *testing.T) {
	for _, tr := range []struct {
		name  string
		apply func(*http.Request, models.AuthConfig) error
	}{
		{"REST", NewRESTTransport().applyAuth},
		{"SOAP", NewSOAPTransport().applyAuth},
	} {
		req := httptest.NewRequest("GET", "https://example.com/", nil)
		if err := tr.apply(req, models.AuthConfig{AuthType: "Bearer", APIKey: "tok123"}); err != nil {
			t.Fatalf("%s Bearer: %v", tr.name, err)
		}
		if got := req.Header.Get("Authorization"); got != "Bearer tok123" {
			t.Errorf("%s Bearer header = %q", tr.name, got)
		}
		for _, typ := range []string{"OAuth2", "JWT", "Digest"} {
			if err := tr.apply(req, models.AuthConfig{AuthType: typ, APIKey: "x"}); err == nil {
				t.Errorf("%s %s: want error", tr.name, typ)
			}
		}
	}
}

func TestRESTExecuteOversizedResponseErrors(t *testing.T) {
	t.Setenv("GOATFLOW_WEBHOOK_ALLOW_PRIVATE_TARGETS", "true")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, maxGIResponseBodyBytes+1))
	}))
	defer srv.Close()
	_, err := NewRESTTransport().Execute(context.Background(),
		models.TransportHTTPConfig{Host: srv.URL, Timeout: "30s"},
		&Request{Operation: "ping", Method: "GET"})
	if err == nil {
		t.Fatal("oversized response: want error")
	}
}

func TestRESTExecuteBearerHeaderSent(t *testing.T) {
	t.Setenv("GOATFLOW_WEBHOOK_ALLOW_PRIVATE_TARGETS", "true")
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	resp, err := NewRESTTransport().Execute(context.Background(),
		models.TransportHTTPConfig{Host: srv.URL, Authentication: models.AuthConfig{AuthType: "Bearer", APIKey: "tok123"}},
		&Request{Operation: "ping", Method: "GET"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !resp.Success {
		t.Fatalf("resp not success: %+v", resp)
	}
	if gotAuth != "Bearer tok123" {
		t.Errorf("server saw Authorization %q, want Bearer tok123", gotAuth)
	}
}

func TestApplySimpleMapping_KeyMapConfiguredEmptyResult(t *testing.T) {
	s := &Service{}
	out, err := s.applySimpleMapping(models.MappingConfig{Type: "Simple", Config: map[string]interface{}{"KeyMap": map[string]interface{}{"missing": "target"}}}, map[string]interface{}{"other": 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 0 {
		t.Fatalf("expected empty mapped result, got %v", out)
	}
}
