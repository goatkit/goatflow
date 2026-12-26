package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// mockInnerHostAPI records calls for assertion.
type mockInnerHostAPI struct {
	mu           sync.Mutex
	queryCalls   int
	execCalls    int
	cacheCalls   int
	httpCalls    int
	emailCalls   int
	configCalls  int
	callCalls    int
	pdfCalls     int
	lastCacheKey string
	// Custom field recording for sandbox scoping tests.
	customFieldsCalls  int
	lastCustomFields   []string
	customFieldsNil    bool
	customFieldsResult map[string]any
}

func (m *mockInnerHostAPI) DBQuery(_ context.Context, _ string, _ ...any) ([]map[string]any, error) {
	m.mu.Lock()
	m.queryCalls++
	m.mu.Unlock()
	return nil, nil
}
func (m *mockInnerHostAPI) DBExec(_ context.Context, _ string, _ ...any) (int64, error) {
	m.mu.Lock()
	m.execCalls++
	m.mu.Unlock()
	return 0, nil
}
func (m *mockInnerHostAPI) CacheGet(_ context.Context, key string) ([]byte, bool, error) {
	m.mu.Lock()
	m.cacheCalls++
	m.lastCacheKey = key
	m.mu.Unlock()
	return nil, false, nil
}
func (m *mockInnerHostAPI) CacheSet(_ context.Context, key string, _ []byte, _ int) error {
	m.mu.Lock()
	m.cacheCalls++
	m.lastCacheKey = key
	m.mu.Unlock()
	return nil
}
func (m *mockInnerHostAPI) CacheDelete(_ context.Context, key string) error {
	m.mu.Lock()
	m.cacheCalls++
	m.lastCacheKey = key
	m.mu.Unlock()
	return nil
}
func (m *mockInnerHostAPI) HTTPRequest(_ context.Context, _, _ string, _ map[string]string, _ []byte) (int, []byte, error) {
	m.mu.Lock()
	m.httpCalls++
	m.mu.Unlock()
	return 200, nil, nil
}
func (m *mockInnerHostAPI) SendEmail(_ context.Context, _, _, _ string, _ bool) error {
	m.mu.Lock()
	m.emailCalls++
	m.mu.Unlock()
	return nil
}
func (m *mockInnerHostAPI) SendPushNotification(_ context.Context, _ []int64, _, _, _ string) (int, error) {
	return 0, nil
}
func (m *mockInnerHostAPI) Log(_ context.Context, _, _ string, _ map[string]any) {}
func (m *mockInnerHostAPI) ConfigGet(_ context.Context, _ string) (string, error) {
	m.mu.Lock()
	m.configCalls++
	m.mu.Unlock()
	return "val", nil
}
func (m *mockInnerHostAPI) Translate(_ context.Context, key string, _ ...any) string { return key }
func (m *mockInnerHostAPI) CallPlugin(_ context.Context, _, _ string, _ json.RawMessage) (json.RawMessage, error) {
	m.mu.Lock()
	m.callCalls++
	m.mu.Unlock()
	return nil, nil
}

func (m *mockInnerHostAPI) PublishEvent(ctx context.Context, channel string, eventType string, data string) error {
	return nil
}

func (m *mockInnerHostAPI) EntitySoftDelete(ctx context.Context, entityType string, entityID int64, reason string) error {
	return nil
}

func (m *mockInnerHostAPI) EntityRestore(ctx context.Context, entityType string, entityID int64) error {
	return nil
}

func (m *mockInnerHostAPI) EntityHardDelete(ctx context.Context, entityType string, entityID int64, reason string) error {
	return nil
}

func (m *mockInnerHostAPI) RecycleBinList(ctx context.Context, entityType string) (json.RawMessage, error) {
	return nil, nil
}

func (m *mockInnerHostAPI) SecureConfigGet(ctx context.Context, key string) (string, error) {
	return "", nil
}

func (m *mockInnerHostAPI) SecureConfigSet(ctx context.Context, key string, value string) error {
	return nil
}

func (m *mockInnerHostAPI) OrgID(ctx context.Context) int64 {
	return 0
}

func (m *mockInnerHostAPI) CustomFieldsGet(ctx context.Context, entityType string, objectID int64, fields []string) (map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.customFieldsCalls++
	m.lastCustomFields = fields
	m.customFieldsNil = fields == nil
	return m.customFieldsResult, nil
}

func (m *mockInnerHostAPI) CustomFieldsSet(ctx context.Context, entityType string, objectID int64, values map[string]any) error {
	return nil
}

func (m *mockInnerHostAPI) CustomFieldsQuery(ctx context.Context, entityType string, filters []CustomFieldFilter) ([]int64, error) {
	return nil, nil
}

func TestSandbox_DBReadOnly(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{{Type: "db", Access: "read"}},
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	// Read should work
	_, err := s.DBQuery(ctx, "SELECT * FROM tickets")
	if err != nil {
		t.Errorf("DBQuery should work with read permission: %v", err)
	}
	if inner.queryCalls != 1 {
		t.Errorf("expected 1 query call, got %d", inner.queryCalls)
	}

	// Write should be blocked
	_, err = s.DBExec(ctx, "INSERT INTO tickets (title) VALUES ('test')")
	if err == nil {
		t.Error("DBExec should fail with read-only permission")
	}
	if inner.execCalls != 0 {
		t.Error("inner DBExec should not have been called")
	}
}

func TestSandbox_DBReadWrite(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{{Type: "db", Access: "readwrite"}},
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	_, err := s.DBQuery(ctx, "SELECT 1")
	if err != nil {
		t.Errorf("DBQuery should work: %v", err)
	}

	_, err = s.DBExec(ctx, "UPDATE tickets SET title='x' WHERE id=1")
	if err != nil {
		t.Errorf("DBExec should work with readwrite: %v", err)
	}
}

func TestSandbox_DBBlocksDDL(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{{Type: "db", Access: "read"}},
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	ddlStatements := []string{
		"DROP TABLE tickets",
		"ALTER TABLE tickets ADD COLUMN x INT",
		"TRUNCATE TABLE tickets",
		"CREATE TABLE evil (id INT)",
		"GRANT ALL ON tickets TO hacker",
	}

	for _, stmt := range ddlStatements {
		_, err := s.DBQuery(ctx, stmt)
		if err == nil {
			t.Errorf("DDL should be blocked: %s", stmt)
			continue
		}
		if !strings.Contains(err.Error(), "DDL") {
			t.Errorf("error should mention DDL: %v", err)
		}
	}
}

func TestSandbox_NoDB(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{}, // No DB permission
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	_, err := s.DBQuery(ctx, "SELECT 1")
	if err == nil {
		t.Error("should fail without db permission")
	}
}

func TestSandbox_CacheNamespacing(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{{Type: "cache", Access: "readwrite"}},
	}
	s := NewSandboxedHostAPI(inner, "stats", policy)
	ctx := context.Background()

	s.CacheGet(ctx, "mykey")
	if inner.lastCacheKey != "plugin:stats:mykey" {
		t.Errorf("expected namespaced key 'plugin:stats:mykey', got %q", inner.lastCacheKey)
	}

	s.CacheSet(ctx, "another", nil, 60)
	if inner.lastCacheKey != "plugin:stats:another" {
		t.Errorf("expected namespaced key 'plugin:stats:another', got %q", inner.lastCacheKey)
	}

	s.CacheDelete(ctx, "old")
	if inner.lastCacheKey != "plugin:stats:old" {
		t.Errorf("expected namespaced key 'plugin:stats:old', got %q", inner.lastCacheKey)
	}
}

func TestSandbox_CacheBlocked(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{{Type: "cache", Access: "read"}},
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	// Read should work
	_, _, err := s.CacheGet(ctx, "key")
	if err != nil {
		t.Errorf("CacheGet should work with read: %v", err)
	}

	// Write should fail
	err = s.CacheSet(ctx, "key", []byte("val"), 60)
	if err == nil {
		t.Error("CacheSet should fail with read-only")
	}

	err = s.CacheDelete(ctx, "key")
	if err == nil {
		t.Error("CacheDelete should fail with read-only")
	}
}

func TestSandbox_HTTPWithScope(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status: "approved",
		Permissions: []Permission{
			{Type: "http", Scope: []string{"*.tenor.com", "api.giphy.com"}},
		},
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	// Allowed URLs
	_, _, err := s.HTTPRequest(ctx, "GET", "https://api.tenor.com/v2/search?q=cat", nil, nil)
	if err != nil {
		t.Errorf("tenor should be allowed: %v", err)
	}

	_, _, err = s.HTTPRequest(ctx, "GET", "https://api.giphy.com/v1/gifs/search", nil, nil)
	if err != nil {
		t.Errorf("giphy should be allowed: %v", err)
	}

	// Blocked URL
	_, _, err = s.HTTPRequest(ctx, "GET", "https://evil.com/steal-data", nil, nil)
	if err == nil {
		t.Error("evil.com should be blocked")
	}
}

func TestSandbox_HTTPNoScope(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{{Type: "http"}}, // No scope = allow all
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	_, _, err := s.HTTPRequest(ctx, "GET", "https://anywhere.com", nil, nil)
	if err != nil {
		t.Errorf("should allow any URL without scope: %v", err)
	}
}

func TestSandbox_HTTPBlocked(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{}, // No HTTP permission
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	_, _, err := s.HTTPRequest(ctx, "GET", "https://api.tenor.com/v2/search", nil, nil)
	if err == nil {
		t.Error("should fail without http permission")
	}
}

func TestSandbox_EmailBlocked(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{},
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	err := s.SendEmail(ctx, "test@example.com", "hi", "body", false)
	if err == nil {
		t.Error("should fail without email permission")
	}
}

func TestSandbox_EmailAllowed(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{{Type: "email"}},
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	err := s.SendEmail(ctx, "test@example.com", "hi", "body", false)
	if err != nil {
		t.Errorf("should work with email permission: %v", err)
	}
	if inner.emailCalls != 1 {
		t.Error("inner SendEmail should have been called")
	}
}

func TestSandbox_PluginCallScope(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status: "approved",
		Permissions: []Permission{
			{Type: "plugin_call", Scope: []string{"stats"}},
		},
	}
	s := NewSandboxedHostAPI(inner, "testplugin", policy)
	ctx := context.Background()

	// Allowed
	_, err := s.CallPlugin(ctx, "stats", "overview", nil)
	if err != nil {
		t.Errorf("calling stats should work: %v", err)
	}

	// Blocked
	_, err = s.CallPlugin(ctx, "evil-plugin", "steal", nil)
	if err == nil {
		t.Error("calling evil-plugin should be blocked")
	}
}

func TestSandbox_PluginCallWildcard(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status: "approved",
		Permissions: []Permission{
			{Type: "plugin_call", Scope: []string{"*"}},
		},
	}
	s := NewSandboxedHostAPI(inner, "testplugin", policy)
	ctx := context.Background()

	_, err := s.CallPlugin(ctx, "anything", "fn", nil)
	if err != nil {
		t.Errorf("wildcard should allow any plugin call: %v", err)
	}
}

func TestSandbox_ConfigBlocked(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{},
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	_, err := s.ConfigGet(ctx, "app.name")
	if err == nil {
		t.Error("should fail without config permission")
	}
}

func TestSandbox_BlockedStatus(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status: "blocked",
		Permissions: []Permission{
			{Type: "db", Access: "readwrite"},
			{Type: "cache", Access: "readwrite"},
			{Type: "http"},
		},
	}
	s := NewSandboxedHostAPI(inner, "blocked-plugin", policy)
	ctx := context.Background()

	// Everything should fail when status is blocked
	_, err := s.DBQuery(ctx, "SELECT 1")
	if err == nil {
		t.Error("blocked plugin should not access DB")
	}
	_, _, err = s.HTTPRequest(ctx, "GET", "https://example.com", nil, nil)
	if err == nil {
		t.Error("blocked plugin should not access HTTP")
	}
}

func TestSandbox_LogAlwaysWorks(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{}, // No permissions at all
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	// Should not panic
	s.Log(ctx, "info", "test message", nil)
	s.Log(ctx, "error", "with fields", map[string]any{"key": "val"})
}

func TestSandbox_TranslateAlwaysWorks(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{},
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	result := s.Translate(ctx, "stats.title")
	if result != "stats.title" {
		t.Errorf("expected key passthrough, got %q", result)
	}
}

func TestSandbox_Stats(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status: "approved",
		Permissions: []Permission{
			{Type: "db", Access: "readwrite"},
			{Type: "cache", Access: "readwrite"},
			{Type: "http"},
		},
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	s.DBQuery(ctx, "SELECT 1")
	s.DBQuery(ctx, "SELECT 2")
	s.DBExec(ctx, "INSERT INTO t VALUES (1)")
	s.CacheGet(ctx, "k")
	s.CacheSet(ctx, "k", nil, 60)
	s.HTTPRequest(ctx, "GET", "https://example.com", nil, nil)

	stats := s.Stats()
	if stats.PluginName != "test-plugin" {
		t.Errorf("expected plugin name test-plugin, got %q", stats.PluginName)
	}
	if stats.DBQueries != 2 {
		t.Errorf("expected 2 queries, got %d", stats.DBQueries)
	}
	if stats.DBExecs != 1 {
		t.Errorf("expected 1 exec, got %d", stats.DBExecs)
	}
	if stats.CacheOps != 2 {
		t.Errorf("expected 2 cache ops, got %d", stats.CacheOps)
	}
	if stats.HTTPRequests != 1 {
		t.Errorf("expected 1 http request, got %d", stats.HTTPRequests)
	}
	if stats.LastCallAt == 0 {
		t.Error("expected LastCallAt to be set")
	}
}

func TestSandbox_RateLimit(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status: "approved",
		Permissions: []Permission{
			{Type: "db", Access: "read"},
		},
		MaxDBQueriesPerMin: 3, // Very low for testing
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	// First 3 should work
	for i := 0; i < 3; i++ {
		_, err := s.DBQuery(ctx, "SELECT 1")
		if err != nil {
			t.Errorf("query %d should work: %v", i, err)
		}
	}

	// 4th should be rate limited
	_, err := s.DBQuery(ctx, "SELECT 1")
	if err == nil {
		t.Error("4th query should be rate limited")
	}
	if !strings.Contains(err.Error(), "rate limit") {
		t.Errorf("error should mention rate limit: %v", err)
	}
}

func TestSandbox_RateLimitConcurrent(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status: "approved",
		Permissions: []Permission{
			{Type: "db", Access: "read"},
		},
		MaxDBQueriesPerMin: 50,
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	// Concurrent access should not race
	var wg sync.WaitGroup
	errors := make(chan error, 100)
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.DBQuery(ctx, "SELECT 1")
			if err != nil {
				errors <- err
			}
		}()
	}
	wg.Wait()
	close(errors)

	// Some should succeed, some should be rate limited
	errCount := 0
	for range errors {
		errCount++
	}
	// At least 50 should succeed (our limit), so at least 50 errors
	if errCount < 50 {
		t.Errorf("expected at least 50 rate limited errors, got %d", errCount)
	}
}

func TestSandbox_DefaultPolicy(t *testing.T) {
	policy := DefaultResourcePolicy("my-plugin")

	if policy.Status != "pending_review" {
		t.Errorf("default status should be pending_review, got %q", policy.Status)
	}
	if policy.MemoryMB != 512 || policy.CPUMillis != 1000 {
		t.Errorf("default limits should be 512MB and 1000 millicores, got %d MB, %d", policy.MemoryMB, policy.CPUMillis)
	}
	if policy.MaxCallsPerSecond != 100 {
		t.Errorf("default call rate should be 100/s, got %d", policy.MaxCallsPerSecond)
	}

	// Default should grant db:read and cache:readwrite
	inner := &mockInnerHostAPI{}
	s := NewSandboxedHostAPI(inner, "my-plugin", policy)
	ctx := context.Background()

	_, err := s.DBQuery(ctx, "SELECT 1")
	if err != nil {
		t.Errorf("default should allow db read: %v", err)
	}

	_, err = s.DBExec(ctx, "INSERT INTO t VALUES (1)")
	if err == nil {
		t.Error("default should block db write")
	}
}

func TestMatchURLPattern(t *testing.T) {
	tests := []struct {
		pattern string
		url     string
		want    bool
	}{
		{"api.tenor.com", "https://api.tenor.com/v2/search", true},
		{"api.tenor.com", "https://api.tenor.com:443/v2/search", true},
		{"*.tenor.com", "https://api.tenor.com/v2/search", true},
		{"*.tenor.com", "https://cdn.tenor.com/images/abc.gif", true},
		{"*.tenor.com", "https://tenor.com/search", true},
		{"*.example.com", "https://evil.com/redirect?to=example.com", false},
		{"api.giphy.com", "https://api.giphy.com/v1/gifs", true},
		{"api.giphy.com", "https://cdn.giphy.com/media/abc.gif", false},
		{"*.bbc.co.uk", "https://feeds.bbc.co.uk/rss", true},
		// The host is what the HTTP client connects to: a query string,
		// fragment or userinfo before the first "/" must not pass as it.
		{"*.tenor.com", "https://evil.com?x=.tenor.com", false},
		{"*.tenor.com", "https://evil.com#.tenor.com", false},
		{"*.tenor.com", "https://evil.com?.tenor.com/v2/search", false},
		{"api.tenor.com", "https://api.tenor.com@evil.com/v2/search", false},
		{"*.tenor.com", "https://api.tenor.com@evil.com/v2/search", false},
		{"api.tenor.com", "https://api.tenor.com./v2/search", true},
		{"127.0.0.1", "http://127.0.0.1:8080/x", true},
		{"127.0.0.1", "http://127.0.0.2/x", false},
		{"[::1]", "http://[::1]:8080/x", true},
		{"::1", "http://[0:0:0:0:0:0:0:1]/x", true},
		{"api.tenor.com", "not a url", false},
		{"api.tenor.com", "", false},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s_%s", tt.pattern, tt.url), func(t *testing.T) {
			got := matchURLPattern(tt.pattern, tt.url)
			if got != tt.want {
				t.Errorf("matchURLPattern(%q, %q) = %v, want %v", tt.pattern, tt.url, got, tt.want)
			}
		})
	}
}

func TestSandbox_ErrorCounting(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{}, // Nothing allowed
	}
	s := NewSandboxedHostAPI(inner, "test-plugin", policy)
	ctx := context.Background()

	s.DBQuery(ctx, "SELECT 1")
	s.DBExec(ctx, "INSERT INTO t VALUES (1)")
	s.HTTPRequest(ctx, "GET", "https://example.com", nil, nil)
	s.CacheGet(ctx, "k")

	stats := s.Stats()
	if stats.Errors != 4 {
		t.Errorf("expected 4 errors, got %d", stats.Errors)
	}
}

func TestRateLimiter_Disabled(t *testing.T) {
	r := rateLimiter{disabled: true}
	if r.enabled() {
		t.Error("disabled limiter should not be enabled")
	}

	r2 := rateLimiter{max: 0}
	if r2.enabled() {
		t.Error("zero-max limiter should not be enabled")
	}
}

func TestRateLimiter_WindowExpiry(t *testing.T) {
	r := newRateLimiter(2, 50*time.Millisecond)

	if !r.allow() {
		t.Error("first should be allowed")
	}
	if !r.allow() {
		t.Error("second should be allowed")
	}
	if r.allow() {
		t.Error("third should be blocked")
	}

	// Wait for window to expire
	time.Sleep(60 * time.Millisecond)

	if !r.allow() {
		t.Error("should be allowed after window expiry")
	}
}

// File storage stubs
func (m *mockInnerHostAPI) CreateArticleAttachment(ctx context.Context, articleID, createdBy int64, filename, contentType string, content []byte) (int64, error) {
	return 0, fmt.Errorf("not implemented")
}
func (m *mockInnerHostAPI) RenderMarkdownToPdf(ctx context.Context, markdown string, options PdfRenderOptions) ([]byte, error) {
	m.mu.Lock()
	m.pdfCalls++
	m.mu.Unlock()
	return []byte("%PDF"), nil
}
func (m *mockInnerHostAPI) CreateArticle(ctx context.Context, ticketID, createdBy int64, subject, body string, visibleToCustomer bool) (int64, error) {
	return 0, fmt.Errorf("not implemented")
}
func (m *mockInnerHostAPI) ChangeTicketStatus(ctx context.Context, ticketID, stateID, userID int64, untilTime int64) error {
	return fmt.Errorf("not implemented")
}
func (m *mockInnerHostAPI) ListTicketStates(ctx context.Context) ([]TicketStateInfo, error) {
	return nil, fmt.Errorf("not implemented")
}
func (m *mockInnerHostAPI) ListTicketViews(ctx context.Context) ([]TicketViewInfo, error) {
	return nil, fmt.Errorf("not implemented")
}

func (m *mockInnerHostAPI) ListArticleAttachments(ctx context.Context, articleID int64) ([]ArticleAttachment, error) {
	return nil, fmt.Errorf("not implemented")
}
func (m *mockInnerHostAPI) DeleteArticleAttachment(ctx context.Context, articleID, attachmentID int64) error {
	return fmt.Errorf("not implemented")
}

func (m *mockInnerHostAPI) ReadArticleAttachment(ctx context.Context, articleID, fileID int64) (ArticleAttachment, []byte, error) {
	return ArticleAttachment{}, nil, fmt.Errorf("not implemented")
}
func (m *mockInnerHostAPI) StoreFile(ctx context.Context, key string, data []byte, metadata map[string]string) error {
	return nil
}
func (m *mockInnerHostAPI) GetFile(ctx context.Context, key string) ([]byte, map[string]string, error) {
	return nil, nil, nil
}
func (m *mockInnerHostAPI) DeleteFile(ctx context.Context, key string) error { return nil }
func (m *mockInnerHostAPI) ListFiles(ctx context.Context, prefix string) ([]FileInfo, error) {
	return nil, nil
}

func (m *mockInnerHostAPI) GenerateThumbnail(_ context.Context, _ []byte, _ string, _, _ int) ([]byte, string, error) {
	return nil, "", fmt.Errorf("not implemented")
}

func TestSandbox_CustomFieldsGetRequiresDBReadAndFiltersNilEnumeration(t *testing.T) {
	ctx := context.Background()

	// No db permission: denied before the inner API is touched.
	inner := &mockInnerHostAPI{}
	s := NewSandboxedHostAPI(inner, "my-plugin", ResourcePolicy{Status: "approved"})
	if _, err := s.CustomFieldsGet(ctx, "Ticket", 1, []string{"note"}); err == nil {
		t.Fatal("CustomFieldsGet without db read permission should be denied")
	}
	if inner.customFieldsCalls != 0 {
		t.Errorf("inner CustomFieldsGet called %d times without permission", inner.customFieldsCalls)
	}

	// nil field list: inner sees a non-nil list and other plugins'
	// values are filtered out of the result.
	inner.customFieldsResult = map[string]any{
		"my_dplugin_9_note":  "mine",
		"other_plugin_x":     "leak",
		"unprefixed":         "leak",
		"my_dplugin_9_other": 42,
	}
	s = NewSandboxedHostAPI(inner, "my-plugin", ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{{Type: "db", Access: "read"}},
	})
	got, err := s.CustomFieldsGet(ctx, "Ticket", 1, nil)
	if err != nil {
		t.Fatalf("CustomFieldsGet with db read: %v", err)
	}
	if inner.customFieldsNil {
		t.Error("sandbox forwarded a nil field list to the inner API")
	}
	if len(got) != 2 || got["note"] != "mine" || got["other"] != 42 {
		t.Errorf("nil enumeration should return only own prefixed fields, got %v", got)
	}
}

func TestSandbox_CustomFieldsSetAndQueryPermissions(t *testing.T) {
	ctx := context.Background()
	inner := &mockInnerHostAPI{}
	readOnly := NewSandboxedHostAPI(inner, "p", ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{{Type: "db", Access: "read"}},
	})
	if err := readOnly.CustomFieldsSet(ctx, "Ticket", 1, map[string]any{"x": 1}); err == nil {
		t.Error("CustomFieldsSet with read-only db permission should be denied")
	}
	if _, err := readOnly.CustomFieldsQuery(ctx, "Ticket", nil); err != nil {
		t.Errorf("CustomFieldsQuery with db read should work: %v", err)
	}

	noDB := NewSandboxedHostAPI(inner, "p", ResourcePolicy{Status: "approved"})
	if _, err := noDB.CustomFieldsQuery(ctx, "Ticket", nil); err == nil {
		t.Error("CustomFieldsQuery without db permission should be denied")
	}
}

func TestSandbox_SecureConfigAndPublishGated(t *testing.T) {
	ctx := context.Background()
	inner := &mockInnerHostAPI{}
	s := NewSandboxedHostAPI(inner, "p", ResourcePolicy{Status: "approved"})
	if _, err := s.SecureConfigGet(ctx, "token"); err == nil {
		t.Error("SecureConfigGet without secure_config read should be denied")
	}
	if err := s.SecureConfigSet(ctx, "token", "v"); err == nil {
		t.Error("SecureConfigSet without secure_config write should be denied")
	}
	if err := s.PublishEvent(ctx, "chan", "ev", "data"); err == nil {
		t.Error("PublishEvent without publish permission should be denied")
	}

	granted := NewSandboxedHostAPI(inner, "p", ResourcePolicy{
		Status: "approved",
		Permissions: []Permission{
			{Type: "secure_config", Access: "readwrite"},
			{Type: "publish", Access: "write", Scope: []string{"p-*"}},
		},
	})
	if _, err := granted.SecureConfigGet(ctx, "token"); err != nil {
		t.Errorf("SecureConfigGet with readwrite: %v", err)
	}
	if err := granted.SecureConfigSet(ctx, "token", "v"); err != nil {
		t.Errorf("SecureConfigSet with readwrite: %v", err)
	}
	if err := granted.PublishEvent(ctx, "p-events", "ev", "data"); err != nil {
		t.Errorf("PublishEvent on scoped channel: %v", err)
	}
	if err := granted.PublishEvent(ctx, "other-events", "ev", "data"); err == nil {
		t.Error("PublishEvent outside scope should be denied")
	}
}

func TestSandbox_DispatchInAppReminderRequiresPushPermission(t *testing.T) {
	ctx := context.Background()
	inner := &mockInnerHostAPI{}
	args := []byte(`{"user_ids":[99],"appointment_id":7,"title":"Sync","calendar_name":"Team","url":"/calendar"}`)

	denied := NewSandboxedHostAPI(inner, "untrusted", ResourcePolicy{Status: "approved"})
	if _, err := DispatchHostCall(ctx, denied, "dispatch_in_app_reminder", args); err == nil {
		t.Fatal("dispatch_in_app_reminder without push permission should be denied")
	}

	granted := NewSandboxedHostAPI(inner, "calendar", ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{{Type: "push"}},
	})
	resp, err := DispatchHostCall(ctx, granted, "dispatch_in_app_reminder", args)
	if err != nil {
		t.Fatalf("dispatch_in_app_reminder with push permission failed: %v", err)
	}
	if string(resp) != `{"delivered":1}` {
		t.Fatalf("unexpected response: %s", resp)
	}
}
