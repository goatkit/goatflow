package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const goodRoutesYAML = `apiVersion: goatflow.io/v1
kind: RouteGroup
metadata:
  name: grp
  namespace: core
  enabled: true
spec:
  prefix: /api
  routes:
    - path: /hello
      method: GET
      handler: Hello
      name: hello
      description: hello route
      testCases:
        - name: ok
          statusCode: 200
          contains:
            - hi
`

func writeRoutes(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunUsage(t *testing.T) {
	var stdout bytes.Buffer
	if code := run([]string{"route-test"}, &stdout, io.Discard); code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(stdout.String(), "Usage: route-test") {
		t.Errorf("usage not printed:\n%s", stdout.String())
	}
}

func TestCheckResult(t *testing.T) {
	tr := &TestRunner{}
	cases := []struct {
		name string
		tc   TestCase
		code int
		body string
		want bool
	}{
		{"exact status", TestCase{StatusCode: 201}, 201, "", true},
		{"200 accepts 2xx", TestCase{StatusCode: 200}, 204, "", true},
		{"200 accepts 3xx", TestCase{StatusCode: 200}, 302, "", true},
		{"200 rejects 4xx", TestCase{StatusCode: 200}, 404, "", false},
		{"exact status mismatch", TestCase{StatusCode: 201}, 200, "", false},
		{"contains ok", TestCase{StatusCode: 200, Contains: []string{"abc"}}, 200, "xxabcyy", true},
		{"contains fail", TestCase{StatusCode: 200, Contains: []string{"xyz"}}, 200, "xxabcyy", false},
		{"notContains ok", TestCase{StatusCode: 200, NotContains: []string{"bad"}}, 200, "clean", true},
		{"notContains fail", TestCase{StatusCode: 200, NotContains: []string{"bad"}}, 200, "hasbad", false},
	}
	for _, tc := range cases {
		if got := tr.checkResult(tc.tc, tc.code, tc.body); got != tc.want {
			t.Errorf("%s: checkResult = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestLoadRoutes(t *testing.T) {
	dir := t.TempDir()
	writeRoutes(t, dir, "grp.yaml", goodRoutesYAML)
	// Disabled groups are skipped.
	disabled := strings.Replace(goodRoutesYAML, "enabled: true", "enabled: false", 1)
	writeRoutes(t, dir, "off.yaml", disabled)
	// Non-YAML files are ignored.
	writeRoutes(t, dir, "notes.txt", "ignored")

	var out bytes.Buffer
	tr := &TestRunner{out: &out}
	if err := tr.LoadRoutes(dir); err != nil {
		t.Fatal(err)
	}
	if len(tr.routes) != 1 || tr.routes[0].Metadata.Name != "grp" {
		t.Fatalf("loaded %v", tr.routes)
	}

	// Verbose mode reports the skipped group.
	out.Reset()
	tr2 := &TestRunner{out: &out, verbose: true}
	if err := tr2.LoadRoutes(dir); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Skipping disabled route group: grp") {
		t.Errorf("verbose skip message missing:\n%s", out.String())
	}

	// Invalid YAML surfaces an error.
	writeRoutes(t, dir, "broken.yaml", "a: [unclosed")
	if err := (&TestRunner{}).LoadRoutes(dir); err == nil {
		t.Error("expected parse error")
	}
	if err := (&TestRunner{}).LoadRoutes(filepath.Join(dir, "missing")); err == nil {
		t.Error("expected error for missing dir")
	}
}

func TestRunTestCaseAgainstServer(t *testing.T) {
	var gotAuth, gotBody string
	var gotCT string
	helloQuery := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.URL.Path == "/api/hello" {
			helloQuery = r.URL.RawQuery
		}
		gotCT = r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		if r.URL.Path == "/api/users/1" {
			w.WriteHeader(201)
			_, _ = w.Write([]byte(`{"id":1}`))
			return
		}
		_, _ = w.Write([]byte("hi there"))
	}))
	defer srv.Close()

	dir := t.TempDir()
	yaml := `apiVersion: goatflow.io/v1
kind: RouteGroup
metadata:
  name: grp
  enabled: true
spec:
  prefix: /api
  routes:
    - path: /hello
      method: GET
      handler: Hello
      name: hello
      description: hello
      testCases:
        - name: with-input
          statusCode: 200
          input:
            q: searchterm
    - path: /users/:id
      method: POST
      handler: UserCreate
      name: user-create
      description: create
      testCases:
        - name: created
          statusCode: 201
          input:
            name: bob
          headers:
            X-Custom: yes
    - path: /skipme
      method: GET
      handler: Skip
      name: skipme
      description: skip
      testCases:
        - name: skipped
          skip: true
          skipReason: not ready
`
	writeRoutes(t, dir, "grp.yaml", yaml)

	tr := &TestRunner{
		baseURL:   srv.URL,
		client:    srv.Client(),
		authToken: "Bearer tok123",
		out:       io.Discard,
	}
	if err := tr.LoadRoutes(dir); err != nil {
		t.Fatal(err)
	}
	tr.RunTests()

	if len(tr.results) != 3 {
		t.Fatalf("results = %d, want 3: %+v", len(tr.results), tr.results)
	}

	// GET input became query parameters.
	r0 := tr.results[0]
	if !r0.Passed || !strings.Contains(helloQuery, "q=searchterm") {
		t.Errorf("GET input handling: passed=%v query=%q", r0.Passed, helloQuery)
	}
	if gotAuth != "Bearer tok123" {
		t.Errorf("auth header = %q", gotAuth)
	}

	// POST input became a JSON body with the right content type, :id replaced.
	r1 := tr.results[1]
	if !r1.Passed {
		t.Errorf("POST test failed: %+v", r1)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte(gotBody), &body); err != nil || body["name"] != "bob" {
		t.Errorf("POST body = %q (%v)", gotBody, err)
	}
	if gotCT != "application/json" {
		t.Errorf("content type = %q", gotCT)
	}
	if !strings.Contains(r1.URL, "/api/users/1") {
		t.Errorf(":id not replaced in %q", r1.URL)
	}

	// Skipped case recorded without a request.
	r2 := tr.results[2]
	if !r2.Skipped || r2.SkipReason != "not ready" {
		t.Errorf("skip recording = %+v", r2)
	}
}

func TestRunTestCaseConnectionError(t *testing.T) {
	// A closed server produces a failed result with an error message.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()

	tr := &TestRunner{baseURL: url, client: &http.Client{}, out: io.Discard}
	group := RouteConfig{}
	group.Metadata.Name = "g"
	group.Metadata.Enabled = true
	route := Route{Path: "/x", Method: "GET", Name: "x", TestCases: []TestCase{{Name: "t", StatusCode: 200}}}
	tr.testRoute(group, route)
	if len(tr.results) != 1 || tr.results[0].Passed || tr.results[0].Error == "" {
		t.Errorf("connection error not recorded: %+v", tr.results)
	}
}

func TestCreateBasicTests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	tr := &TestRunner{baseURL: srv.URL, client: srv.Client(), out: io.Discard}
	group := RouteConfig{}
	group.Metadata.Name = "g"
	group.Metadata.Enabled = true
	group.Spec.Prefix = "/api"
	// No test cases: one basic test per declared method.
	route := Route{Path: "/multi", Method: []interface{}{"GET", "POST"}, Name: "multi"}
	tr.testRoute(group, route)
	if len(tr.results) != 2 {
		t.Fatalf("basic tests = %d, want 2: %+v", len(tr.results), tr.results)
	}
	for _, r := range tr.results {
		if !r.Passed {
			t.Errorf("basic test failed: %+v", r)
		}
		if !strings.HasPrefix(r.TestName, "Basic ") {
			t.Errorf("test name = %q", r.TestName)
		}
	}
}

func TestRunEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/api/bad" {
			w.WriteHeader(500)
			_, _ = w.Write([]byte("boom"))
			return
		}
		_, _ = w.Write([]byte("hi there"))
	}))
	defer srv.Close()

	dir := t.TempDir()
	yaml := strings.Replace(goodRoutesYAML, "testCases:\n        - name: ok\n          statusCode: 200\n          contains:\n            - hi\n", "testCases:\n        - name: ok\n          statusCode: 200\n          contains:\n            - hi\n    - path: /bad\n      method: GET\n      handler: Bad\n      name: bad\n      description: bad\n      testCases:\n        - name: will-fail\n          statusCode: 200\n", 1)
	writeRoutes(t, dir, "grp.yaml", yaml)

	var stdout bytes.Buffer
	code := run([]string{"route-test", dir, srv.URL + "/", "--auth", "Bearer:tok"}, &stdout, io.Discard)
	if code != 1 {
		t.Errorf("exit = %d, want 1 (one failing test)\n%s", code, stdout.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "Passed: 1") || !strings.Contains(out, "Failed: 1") {
		t.Errorf("summary wrong:\n%s", out)
	}
	if !strings.Contains(out, "Using authentication: Bearer") {
		t.Errorf("auth banner missing:\n%s", out)
	}
	// Base URL trailing slash was trimmed.
	if !strings.Contains(out, srv.URL) {
		t.Errorf("base URL missing:\n%s", out)
	}
}

func TestRunLoadFailure(t *testing.T) {
	dir := t.TempDir()
	writeRoutes(t, dir, "broken.yaml", "a: [unclosed")
	var stderr bytes.Buffer
	if code := run([]string{"route-test", dir, "http://localhost:1"}, &bytes.Buffer{}, &stderr); code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "Failed to load routes") {
		t.Errorf("stderr missing load failure:\n%s", stderr.String())
	}
}