package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestToolsCallBeforeInitializeRejected(t *testing.T) {
	server := NewServer(NewAPIBridge())
	for _, method := range []string{"tools/call", "tools/list", "ping"} {
		reqBytes, _ := json.Marshal(Request{JSONRPC: "2.0", ID: 1, Method: method})
		respBytes, err := server.HandleMessage(context.Background(), testAdmin, reqBytes)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		var resp Response
		if err := json.Unmarshal(respBytes, &resp); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		if resp.Error == nil {
			t.Errorf("%s before initialize should be rejected", method)
		}
	}
	// After initialize the same methods are accepted.
	initializeServer(t, server)
	reqBytes, _ := json.Marshal(Request{JSONRPC: "2.0", ID: 2, Method: "ping"})
	respBytes, err := server.HandleMessage(context.Background(), testAdmin, reqBytes)
	if err != nil {
		t.Fatal(err)
	}
	var resp Response
	if err := json.Unmarshal(respBytes, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error != nil {
		t.Errorf("ping after initialize should succeed: %v", resp.Error)
	}
}

func TestReadBody_OversizedRejected(t *testing.T) {
	req := httptest.NewRequest("POST", "/mcp", strings.NewReader(strings.Repeat("x", maxRequestBody+1)))
	if _, err := readBody(req); err == nil {
		t.Fatal("oversized body should be rejected")
	}
	req = httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0"}`))
	body, err := readBody(req)
	if err != nil || string(body) != `{"jsonrpc":"2.0"}` {
		t.Fatalf("normal body: %q, %v", body, err)
	}
}
