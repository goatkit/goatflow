package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const wave2Spec = `
openapi: 3.0.0
paths:
  /api/v1/tickets/{id}:
    get:
      summary: Get ticket
      description: Fetch one ticket
      parameters:
        - name: id
          in: path
          required: true
          schema:
            type: integer
        - $ref: '#/components/parameters/Verbose'
    post:
      summary: Create ticket
      requestBody:
        content:
          application/json:
            schema:
              $ref: '#/components/schemas/TicketCreate'
components:
  parameters:
    Verbose:
      name: verbose
      in: query
      required: false
      description: Include history
      schema:
        type: boolean
  schemas:
    TicketCreate:
      type: object
      required: [title]
      properties:
        title:
          type: string
          description: Ticket title
        status:
          type: string
          enum: [new, open]
          default: new
        queue_id:
          $ref: '#/components/schemas/QueueID'
    QueueID:
      type: integer
      format: int64
`

func writeWave2Spec(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "openapi.yaml")
	require.NoError(t, os.WriteFile(p, []byte(wave2Spec), 0o600))
	return p
}

func TestWave2ParseOpenAPIAndLookup(t *testing.T) {
	_, err := ParseOpenAPIFile(filepath.Join(t.TempDir(), "missing.yaml"))
	require.Error(t, err)

	bad := filepath.Join(t.TempDir(), "bad.yaml")
	require.NoError(t, os.WriteFile(bad, []byte("paths: [unclosed"), 0o600))
	_, err = ParseOpenAPIFile(bad)
	require.Error(t, err)

	spec, err := ParseOpenAPIFile(writeWave2Spec(t))
	require.NoError(t, err)

	op := spec.LookupOperation("GET", "/api/v1/tickets/{id}")
	require.NotNil(t, op)
	assert.Equal(t, "Get ticket", op.Summary)
	assert.Equal(t, "Fetch one ticket", op.Description)
	require.Len(t, op.Parameters, 2)
	assert.Equal(t, "id", op.Parameters[0].Name)
	assert.Equal(t, "integer", op.Parameters[0].Type)
	assert.Equal(t, "verbose", op.Parameters[1].Name)
	assert.Equal(t, "boolean", op.Parameters[1].Type)
	assert.Nil(t, op.BodySchema)

	op = spec.LookupOperation("POST", "/api/v1/tickets/{id}")
	require.NotNil(t, op)
	require.NotNil(t, op.BodySchema)
	assert.Equal(t, []string{"title"}, op.BodySchema.Required)
	assert.Equal(t, "new", op.BodySchema.Properties["status"].Default)
	assert.Equal(t, []string{"new", "open"}, op.BodySchema.Properties["status"].Enum)
	assert.Equal(t, "int64", op.BodySchema.Properties["queue_id"].Format)

	assert.Nil(t, spec.LookupOperation("DELETE", "/api/v1/tickets/{id}"))
	assert.Nil(t, spec.LookupOperation("GET", "/nope"))
	var nilSpec *OpenAPISpec
	assert.Nil(t, nilSpec.LookupOperation("GET", "/x"))
	assert.Nil(t, spec.resolveRef("http://example.com/x"))
	assert.Nil(t, spec.resolveRef("#/components/schemas/Missing"))
}

func TestWave2GinPathAndBuildInputSchema(t *testing.T) {
	assert.Equal(t, "/api/v1/tickets/{id}", ginPathToOpenAPI("/api/v1/tickets/:id"))
	assert.Equal(t, "/a/{x}/b/{y}", ginPathToOpenAPI("/a/:x/b/:y"))
	assert.Equal(t, "/plain", ginPathToOpenAPI("/plain"))

	spec, err := ParseOpenAPIFile(writeWave2Spec(t))
	require.NoError(t, err)

	// POST: path param + query param + body props, required merged.
	schema := buildInputSchema(spec, "POST", "/api/v1/tickets/:id", []string{"id"})
	assert.Equal(t, "integer", schema.Properties["id"].Type)
	assert.Contains(t, schema.Required, "id")
	assert.Contains(t, schema.Required, "title")
	assert.Equal(t, "string", schema.Properties["title"].Type)
	assert.Equal(t, []string{"new", "open"}, schema.Properties["status"].Enum)

	// GET: body schema ignored, query params present.
	schema = buildInputSchema(spec, "GET", "/api/v1/tickets/:id", []string{"id"})
	assert.NotContains(t, schema.Properties, "title")
	assert.Contains(t, schema.Properties, "verbose")

	// Nil spec: only path params.
	schema = buildInputSchema(nil, "GET", "/x/:id", []string{"id"})
	require.Len(t, schema.Properties, 1)

	// Unknown path in spec: only path params.
	schema = buildInputSchema(spec, "GET", "/nope/:id", []string{"id"})
	require.Len(t, schema.Properties, 1)
}

func TestWave2ServerStatelessAndProtocol(t *testing.T) {
	s := NewStatelessServer(nil)
	assert.True(t, s.stateless)

	call := func(s *Server, body string) (int, map[string]any) {
		raw, err := s.HandleMessage(context.Background(), UserContext{Principal: "agent:1"}, []byte(body))
		if raw == nil {
			return 0, nil
		}
		require.NoError(t, err)
		var m map[string]any
		require.NoError(t, json.Unmarshal(raw, &m))
		return http.StatusOK, m
	}

	// ping works without initialize on stateless server.
	_, m := call(s, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	assert.NotNil(t, m["result"])

	// initialize negotiates an unknown client version to the base version.
	_, m = call(s, `{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2099-01-01"}}`)
	res := m["result"].(map[string]any)
	assert.Equal(t, ProtocolVersion, res["protocolVersion"])
	assert.Equal(t, ServerName, res["serverInfo"].(map[string]any)["name"])

	// Unknown method -> -32601.
	_, m = call(s, `{"jsonrpc":"2.0","id":3,"method":"nope"}`)
	assert.Equal(t, float64(ErrCodeMethodNotFound), m["error"].(map[string]any)["code"])

	// Bad JSON -> parse error, no ID.
	raw, err := s.HandleMessage(context.Background(), UserContext{}, []byte("{"))
	require.NoError(t, err)
	require.NotNil(t, raw)

	// Wrong JSON-RPC version with an id -> invalid request.
	_, m = call(s, `{"jsonrpc":"1.0","id":4,"method":"ping"}`)
	assert.Equal(t, float64(ErrCodeInvalidRequest), m["error"].(map[string]any)["code"])

	// Notification without id: no response.
	raw, err = s.HandleMessage(context.Background(), UserContext{}, []byte(`{"jsonrpc":"2.0","method":"initialized"}`))
	require.NoError(t, err)
	assert.Nil(t, raw)

	// tools/call for unknown tool is a result with isError, not a protocol error.
	_, m = call(s, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"missing_tool","arguments":{}}}`)
	res = m["result"].(map[string]any)
	assert.True(t, res["isError"].(bool))

	// Stateful server refuses tools/* before initialize.
	stateful := NewServer(nil)
	raw, err = stateful.HandleMessage(context.Background(), UserContext{}, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	require.NoError(t, err)
	var resp Response
	require.NoError(t, json.Unmarshal(raw, &resp))
	require.NotNil(t, resp.Error)
	assert.Contains(t, resp.Error.Message, "not initialized")
}

func TestWave2SSEHelpers(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteSSEEvent(rec, rec, "message", []byte(`{"x":1}`))
	assert.Contains(t, rec.Body.String(), "event: message\ndata: {\"x\":1}\n\n")

	rec = httptest.NewRecorder()
	WriteSSEEvent(rec, rec, "", []byte("plain"))
	assert.Contains(t, rec.Body.String(), "data: plain\n\n")

	rec = httptest.NewRecorder()
	WriteSSEMessage(rec, rec, []byte(`{}`))
	assert.Contains(t, rec.Body.String(), "event: message")

	rec = httptest.NewRecorder()
	WriteSSEHeartbeat(rec, rec)
	assert.Contains(t, rec.Body.String(), ": keepalive")
}

func TestWave2StreamableHTTPPostAndDelete(t *testing.T) {
	sessions := NewSessionManager(0)
	user := UserContext{Principal: "agent:7"}

	// Bad JSON body.
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	rec := httptest.NewRecorder()
	HandleStreamableHTTPPost(rec, req, sessions, nil, user)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// Initialize creates a session.
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`
	req = httptest.NewRequest(http.MethodPost, "/mcp", strReader(body))
	rec = httptest.NewRecorder()
	HandleStreamableHTTPPost(rec, req, sessions, nil, user)
	assert.Equal(t, http.StatusOK, rec.Code)
	sid := rec.Header().Get(SessionHeader)
	require.NotEmpty(t, sid)
	assert.Equal(t, 1, sessions.Count())

	// Non-initialize without session header -> 400.
	req = httptest.NewRequest(http.MethodPost, "/mcp", strReader(`{"jsonrpc":"2.0","id":2,"method":"ping"}`))
	rec = httptest.NewRecorder()
	HandleStreamableHTTPPost(rec, req, sessions, nil, user)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// Unknown session -> 404.
	req = httptest.NewRequest(http.MethodPost, "/mcp", strReader(`{"jsonrpc":"2.0","id":2,"method":"ping"}`))
	req.Header.Set(SessionHeader, "nope")
	rec = httptest.NewRecorder()
	HandleStreamableHTTPPost(rec, req, sessions, nil, user)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// Different principal -> 403.
	req = httptest.NewRequest(http.MethodPost, "/mcp", strReader(`{"jsonrpc":"2.0","id":2,"method":"ping"}`))
	req.Header.Set(SessionHeader, sid)
	rec = httptest.NewRecorder()
	HandleStreamableHTTPPost(rec, req, sessions, nil, UserContext{Principal: "agent:8"})
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Same principal: ping handled by session server.
	req = httptest.NewRequest(http.MethodPost, "/mcp", strReader(`{"jsonrpc":"2.0","id":2,"method":"ping"}`))
	req.Header.Set(SessionHeader, sid)
	rec = httptest.NewRecorder()
	HandleStreamableHTTPPost(rec, req, sessions, nil, user)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"result"`)

	// Notification -> 202, no body.
	req = httptest.NewRequest(http.MethodPost, "/mcp", strReader(`{"jsonrpc":"2.0","method":"initialized"}`))
	req.Header.Set(SessionHeader, sid)
	rec = httptest.NewRecorder()
	HandleStreamableHTTPPost(rec, req, sessions, nil, user)
	assert.Equal(t, http.StatusAccepted, rec.Code)

	// GET without session header -> 400.
	req = httptest.NewRequest(http.MethodGet, "/mcp", nil)
	rec = httptest.NewRecorder()
	HandleStreamableHTTPGet(rec, req, sessions, user)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// DELETE removes the session.
	req = httptest.NewRequest(http.MethodDelete, "/mcp", nil)
	req.Header.Set(SessionHeader, sid)
	rec = httptest.NewRecorder()
	HandleStreamableHTTPDelete(rec, req, sessions, user)
	assert.Equal(t, http.StatusNoContent, rec.Code)
	assert.Equal(t, 0, sessions.Count())

	// DELETE again -> 404.
	req = httptest.NewRequest(http.MethodDelete, "/mcp", nil)
	req.Header.Set(SessionHeader, sid)
	rec = httptest.NewRecorder()
	HandleStreamableHTTPDelete(rec, req, sessions, user)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// Oversize body is rejected before JSON parsing.
	big := make([]byte, (1<<20)+2)
	req = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(string(big)))
	rec = httptest.NewRecorder()
	HandleStreamableHTTPPost(rec, req, sessions, nil, user)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func strReader(s string) *strings.Reader { return strings.NewReader(s) }
