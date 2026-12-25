// Package grpcutil provides shared types for gRPC plugin communication.
// This file provides the plugin-side HostAPI client that allows plugins
// to call back to the GoatFlow host for database, cache, and other operations.
package grpcutil

import (
	"context"
	"encoding/json"
	"fmt"
	"net/rpc"

	plugin "github.com/goatkit/goatflow/pkg/plugin"
)

// HostAPIRPCRequest is a generic host API request.
type HostAPIRPCRequest struct {
	Method       string          `json:"method"`
	Args         json.RawMessage `json:"args"`
	CallerPlugin string          `json:"caller_plugin"`
	CallToken    string          `json:"call_token"`
}

// HostAPIRPCResponse is a generic host API response.
type HostAPIRPCResponse struct {
	Result json.RawMessage `json:"result"`
	Error  string          `json:"error"`
}

// HostAPIClient implements plugin.HostAPI by making RPC calls back to the host.
// Plugins use this to access database, cache, HTTP, email, config, and i18n.
// A ctx received in GKPluginWithContext.CallWithContext (or derived from it)
// ties each call to the host call it belongs to; see GKPluginWithContext.
type HostAPIClient struct {
	client     *rpc.Client
	pluginName string
}

// NewHostAPIClient creates a new HostAPI client for plugin-to-host RPC calls.
func NewHostAPIClient(client *rpc.Client, pluginName string) *HostAPIClient {
	return &HostAPIClient{client: client, pluginName: pluginName}
}

func (c *HostAPIClient) call(ctx context.Context, method string, args any) (json.RawMessage, error) {
	argsJSON, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("marshal args: %w", err)
	}

	req := HostAPIRPCRequest{
		Method:       method,
		Args:         argsJSON,
		CallerPlugin: c.pluginName,
		CallToken:    callTokenFrom(ctx),
	}
	var resp HostAPIRPCResponse

	if err := c.client.Call("Plugin.Call", req, &resp); err != nil {
		return nil, fmt.Errorf("host rpc: %w", err)
	}
	if resp.Error != "" {
		return nil, fmt.Errorf("host: %s", resp.Error)
	}
	return resp.Result, nil
}

// DBQuery executes a read query via the host's database.
func (c *HostAPIClient) DBQuery(ctx context.Context, query string, args ...any) ([]map[string]any, error) {
	result, err := c.call(ctx, "db_query", map[string]any{"query": query, "args": args})
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	if err := json.Unmarshal(result, &rows); err != nil {
		return nil, fmt.Errorf("unmarshal rows: %w", err)
	}
	return rows, nil
}

// DBExec executes a write query via the host's database.
func (c *HostAPIClient) DBExec(ctx context.Context, query string, args ...any) (int64, error) {
	result, err := c.call(ctx, "db_exec", map[string]any{"query": query, "args": args})
	if err != nil {
		return 0, err
	}
	var resp struct {
		Affected int64 `json:"affected"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return 0, err
	}
	return resp.Affected, nil
}

// CacheGet retrieves a cached value.
func (c *HostAPIClient) CacheGet(ctx context.Context, key string) ([]byte, bool, error) {
	result, err := c.call(ctx, "cache_get", map[string]any{"key": key})
	if err != nil {
		return nil, false, err
	}
	var resp struct {
		Value []byte `json:"value"`
		Found bool   `json:"found"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, false, err
	}
	return resp.Value, resp.Found, nil
}

// CacheSet stores a cached value with TTL.
func (c *HostAPIClient) CacheSet(ctx context.Context, key string, value []byte, ttlSeconds int) error {
	_, err := c.call(ctx, "cache_set", map[string]any{"key": key, "value": value, "ttl": ttlSeconds})
	return err
}

// CacheDelete removes a cached value.
func (c *HostAPIClient) CacheDelete(ctx context.Context, key string) error {
	_, err := c.call(ctx, "cache_delete", map[string]any{"key": key})
	return err
}

// HTTPRequest makes an HTTP request via the host.
func (c *HostAPIClient) HTTPRequest(ctx context.Context, method, url string, headers map[string]string, body []byte) (int, []byte, error) {
	result, err := c.call(ctx, "http_request", map[string]any{
		"method":  method,
		"url":     url,
		"headers": headers,
		"body":    body,
	})
	if err != nil {
		return 0, nil, err
	}
	var resp struct {
		Status int    `json:"status"`
		Body   []byte `json:"body"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return 0, nil, err
	}
	return resp.Status, resp.Body, nil
}

// SendEmail sends email via the host.
func (c *HostAPIClient) SendEmail(ctx context.Context, to, subject, body string, html bool) error {
	_, err := c.call(ctx, "send_email", map[string]any{
		"to":      to,
		"subject": subject,
		"body":    body,
		"html":    html,
	})
	return err
}

// SendPushNotification delivers a Web Push notification via the host.
func (c *HostAPIClient) SendPushNotification(ctx context.Context, userIDs []int64, title, body, url string) (int, error) {
	result, err := c.call(ctx, "send_push_notification", map[string]any{
		"user_ids": userIDs,
		"title":    title,
		"body":     body,
		"url":      url,
	})
	if err != nil {
		return 0, err
	}
	var out struct {
		Delivered int `json:"delivered"`
	}
	if err := json.Unmarshal(result, &out); err != nil {
		return 0, err
	}
	return out.Delivered, nil
}

// Log writes a log entry via the host.
func (c *HostAPIClient) Log(ctx context.Context, level, message string, fields map[string]any) {
	// Log has no error return by interface contract; a failed host log call is dropped.
	_, _ = c.call(ctx, "log", map[string]any{"level": level, "message": message, "fields": fields})
}

// ConfigGet retrieves a configuration value.
func (c *HostAPIClient) ConfigGet(ctx context.Context, key string) (string, error) {
	result, err := c.call(ctx, "config_get", map[string]any{"key": key})
	if err != nil {
		return "", err
	}
	var resp struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return "", err
	}
	return resp.Value, nil
}

// Translate returns a translated string for the given key.
func (c *HostAPIClient) Translate(ctx context.Context, key string, args ...any) string {
	result, err := c.call(ctx, "translate", map[string]any{"key": key, "args": args})
	if err != nil {
		return key // Fallback to key
	}
	var resp struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return key
	}
	return resp.Value
}

// CallPlugin calls another plugin.
func (c *HostAPIClient) CallPlugin(ctx context.Context, pluginName, fn string, args json.RawMessage) (json.RawMessage, error) {
	return c.call(ctx, "plugin_call", map[string]any{
		"plugin":   pluginName,
		"function": fn,
		"args":     args,
	})
}

// PublishEvent sends an SSE event to a named channel for connected browser clients.
func (c *HostAPIClient) PublishEvent(ctx context.Context, channel string, eventType string, data string) error {
	_, err := c.call(ctx, "publish_event", map[string]any{
		"channel":    channel,
		"event_type": eventType,
		"data":       data,
	})
	return err
}

// CreateArticleAttachment attaches a file to an article's thread.
func (c *HostAPIClient) CreateArticleAttachment(ctx context.Context, articleID, createdBy int64, filename, contentType string, content []byte) (int64, error) {
	raw, err := c.call(ctx, "create_article_attachment", map[string]any{
		"article_id":   articleID,
		"created_by":   createdBy,
		"filename":     filename,
		"content_type": contentType,
		"content":      content,
	})
	if err != nil {
		return 0, err
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return 0, err
	}
	return out.ID, nil
}

// CreateArticle creates an article (note/transcript/deliverable) on a ticket.
func (c *HostAPIClient) CreateArticle(ctx context.Context, ticketID, createdBy int64, subject, body string, visibleToCustomer bool) (int64, error) {
	result, err := c.call(ctx, "create_article", map[string]any{
		"ticket_id":           ticketID,
		"created_by":          createdBy,
		"subject":             subject,
		"body":                body,
		"visible_to_customer": visibleToCustomer,
	})
	if err != nil {
		return 0, err
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(result, &out); err != nil {
		return 0, err
	}
	return out.ID, nil
}

// ListArticleAttachments returns metadata for an article's attachments.
func (c *HostAPIClient) ListArticleAttachments(ctx context.Context, articleID int64) ([]plugin.ArticleAttachment, error) {
	raw, err := c.call(ctx, "list_article_attachments", map[string]any{"article_id": articleID})
	if err != nil {
		return nil, err
	}
	var out struct {
		Attachments []plugin.ArticleAttachment `json:"attachments"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out.Attachments, nil
}

// ReadArticleAttachment returns one attachment's metadata and content bytes.
// The host does not apply helpdesk queue gates to this call; the plugin
// enforces its own caller-level authorisation.
func (c *HostAPIClient) ReadArticleAttachment(ctx context.Context, articleID, fileID int64) (plugin.ArticleAttachment, []byte, error) {
	raw, err := c.call(ctx, "read_article_attachment", map[string]any{
		"article_id":    articleID,
		"attachment_id": fileID,
	})
	if err != nil {
		return plugin.ArticleAttachment{}, nil, err
	}
	var out struct {
		Attachment plugin.ArticleAttachment `json:"attachment"`
		Content    []byte                   `json:"content"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return plugin.ArticleAttachment{}, nil, err
	}
	return out.Attachment, out.Content, nil
}

// DeleteArticleAttachment removes one attachment from an article.
func (c *HostAPIClient) DeleteArticleAttachment(ctx context.Context, articleID, attachmentID int64) error {
	_, err := c.call(ctx, "delete_article_attachment", map[string]any{
		"article_id":    articleID,
		"attachment_id": attachmentID,
	})
	return err
}

// RenderMarkdownToPdf renders a markdown document to PDF bytes via the host.
func (c *HostAPIClient) RenderMarkdownToPdf(ctx context.Context, markdown string, options plugin.PdfRenderOptions) ([]byte, error) {
	result, err := c.call(ctx, "render_markdown_to_pdf", map[string]any{
		"markdown": markdown,
		"options":  options,
	})
	if err != nil {
		return nil, err
	}
	var resp struct {
		PDF []byte `json:"pdf"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, err
	}
	return resp.PDF, nil
}

// ChangeTicketStatus changes a ticket's state with core semantics.
func (c *HostAPIClient) ChangeTicketStatus(ctx context.Context, ticketID, stateID, userID int64, untilTime int64) error {
	_, err := c.call(ctx, "change_ticket_status", map[string]any{
		"ticket_id":  ticketID,
		"state_id":   stateID,
		"user_id":    userID,
		"until_time": untilTime,
	})
	return err
}

// ListTicketStates returns all valid ticket states with type info.
func (c *HostAPIClient) ListTicketStates(ctx context.Context) ([]plugin.TicketStateInfo, error) {
	result, err := c.call(ctx, "list_ticket_states", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out struct {
		States []plugin.TicketStateInfo `json:"states"`
	}
	if err := json.Unmarshal(result, &out); err != nil {
		return nil, err
	}
	return out.States, nil
}

// ListTicketViews returns the ticket-view URL templates declared by the
// enabled plugins.
func (c *HostAPIClient) ListTicketViews(ctx context.Context) ([]plugin.TicketViewInfo, error) {
	result, err := c.call(ctx, "list_ticket_views", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out struct {
		Views []plugin.TicketViewInfo `json:"views"`
	}
	if err := json.Unmarshal(result, &out); err != nil {
		return nil, err
	}
	return out.Views, nil
}

// EntitySoftDelete soft-deletes an entity.
func (c *HostAPIClient) EntitySoftDelete(ctx context.Context, entityType string, entityID int64, reason string) error {
	_, err := c.call(ctx, "entity_soft_delete", map[string]any{"entity_type": entityType, "entity_id": entityID, "reason": reason})
	return err
}

// EntityRestore restores a soft-deleted entity.
func (c *HostAPIClient) EntityRestore(ctx context.Context, entityType string, entityID int64) error {
	_, err := c.call(ctx, "entity_restore", map[string]any{"entity_type": entityType, "entity_id": entityID})
	return err
}

// EntityHardDelete permanently removes an entity.
func (c *HostAPIClient) EntityHardDelete(ctx context.Context, entityType string, entityID int64, reason string) error {
	_, err := c.call(ctx, "entity_hard_delete", map[string]any{"entity_type": entityType, "entity_id": entityID, "reason": reason})
	return err
}

// RecycleBinList lists soft-deleted entities.
func (c *HostAPIClient) RecycleBinList(ctx context.Context, entityType string) (json.RawMessage, error) {
	return c.call(ctx, "recycle_bin_list", map[string]any{"entity_type": entityType})
}

// SecureConfigGet retrieves a decrypted secret.
func (c *HostAPIClient) SecureConfigGet(ctx context.Context, key string) (string, error) {
	result, err := c.call(ctx, "secure_config_get", map[string]any{"key": key})
	if err != nil {
		return "", err
	}
	var resp struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return "", err
	}
	return resp.Value, nil
}

// SecureConfigSet stores an encrypted secret.
func (c *HostAPIClient) SecureConfigSet(ctx context.Context, key string, value string) error {
	_, err := c.call(ctx, "secure_config_set", map[string]any{"key": key, "value": value})
	return err
}

// OrgID returns the active organisation ID.
func (c *HostAPIClient) OrgID(ctx context.Context) int64 {
	result, err := c.call(ctx, "org_id", map[string]any{})
	if err != nil {
		return 0
	}
	var id int64
	if err := json.Unmarshal(result, &id); err != nil {
		return 0
	}
	return id
}

// CustomFieldsGet retrieves custom field values for an entity.
func (c *HostAPIClient) CustomFieldsGet(ctx context.Context, entityType string, objectID int64, fields []string) (map[string]any, error) {
	result, err := c.call(ctx, "custom_fields_get", map[string]any{
		"entity_type": entityType,
		"object_id":   objectID,
		"fields":      fields,
	})
	if err != nil {
		return nil, err
	}
	var vals map[string]any
	if err := json.Unmarshal(result, &vals); err != nil {
		return nil, err
	}
	return vals, nil
}

// CustomFieldsSet stores custom field values for an entity.
func (c *HostAPIClient) CustomFieldsSet(ctx context.Context, entityType string, objectID int64, values map[string]any) error {
	_, err := c.call(ctx, "custom_fields_set", map[string]any{
		"entity_type": entityType,
		"object_id":   objectID,
		"values":      values,
	})
	return err
}

// CustomFieldsQuery finds entities by custom field values.
func (c *HostAPIClient) CustomFieldsQuery(ctx context.Context, entityType string, filters []plugin.CustomFieldFilter) ([]int64, error) {
	result, err := c.call(ctx, "custom_fields_query", map[string]any{
		"entity_type": entityType,
		"filters":     filters,
	})
	if err != nil {
		return nil, err
	}
	var ids []int64
	if err := json.Unmarshal(result, &ids); err != nil {
		return nil, err
	}
	return ids, nil
}

// ---- File Storage ----

func (c *HostAPIClient) StoreFile(ctx context.Context, key string, data []byte, metadata map[string]string) error {
	_, err := c.call(ctx, "store_file", map[string]any{
		"key":      key,
		"data":     data,
		"metadata": metadata,
	})
	return err
}

func (c *HostAPIClient) GetFile(ctx context.Context, key string) ([]byte, map[string]string, error) {
	result, err := c.call(ctx, "get_file", map[string]any{"key": key})
	if err != nil {
		return nil, nil, err
	}
	var resp struct {
		Data     []byte            `json:"data"`
		Metadata map[string]string `json:"metadata"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, nil, err
	}
	return resp.Data, resp.Metadata, nil
}

func (c *HostAPIClient) DeleteFile(ctx context.Context, key string) error {
	_, err := c.call(ctx, "delete_file", map[string]any{"key": key})
	return err
}

func (c *HostAPIClient) ListFiles(ctx context.Context, prefix string) ([]plugin.FileInfo, error) {
	result, err := c.call(ctx, "list_files", map[string]any{"prefix": prefix})
	if err != nil {
		return nil, err
	}
	var files []plugin.FileInfo
	if err := json.Unmarshal(result, &files); err != nil {
		return nil, err
	}
	return files, nil
}

func (c *HostAPIClient) GenerateThumbnail(ctx context.Context, data []byte, contentType string, maxWidth, maxHeight int) ([]byte, string, error) {
	result, err := c.call(ctx, "generate_thumbnail", map[string]any{
		"data":         data,
		"content_type": contentType,
		"max_width":    maxWidth,
		"max_height":   maxHeight,
	})
	if err != nil {
		return nil, "", err
	}
	var resp struct {
		ThumbData        []byte `json:"thumb_data"`
		ThumbContentType string `json:"thumb_content_type"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, "", err
	}
	return resp.ThumbData, resp.ThumbContentType, nil
}

// Verify HostAPIClient implements plugin.HostAPI at compile time.
var _ plugin.HostAPI = (*HostAPIClient)(nil)
