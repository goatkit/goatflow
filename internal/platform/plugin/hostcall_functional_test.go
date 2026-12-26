package plugin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/notifications"
)

// recordingHostAPI implements HostAPI and captures arguments/returns configurable
// results or errors for every host method so DispatchHostCall can be exercised
// end to end (both directly and wrapped in SandboxedHostAPI).
type recordingHostAPI struct {
	mu       sync.Mutex
	errOn    map[string]error
	lastCall string
	lastArgs map[string]any

	dbRows        []map[string]any
	dbAffected    int64
	cacheVal      []byte
	cacheFound    bool
	httpStatus    int
	httpBody      []byte
	pushDelivered int
	configVal     string
	translateVal  string
	pluginResp    json.RawMessage
	recycleResp   json.RawMessage
	secureVal     string
	orgID         int64
	cfValues      map[string]any
	cfIDs         []int64
	fileData      []byte
	fileMeta      map[string]string
	fileList      []FileInfo
	thumbData     []byte
	thumbCT       string
	attachmentID  int64
	attachments   []ArticleAttachment
	attachment    ArticleAttachment
	attachmentRaw []byte
	articleID     int64
	ticketStates  []TicketStateInfo
	ticketViews   []TicketViewInfo
	pdfBytes      []byte
}

func newRecordingHostAPI() *recordingHostAPI {
	return &recordingHostAPI{
		errOn:         map[string]error{},
		dbRows:        []map[string]any{{"id": float64(7), "name": "row"}},
		dbAffected:    3,
		cacheVal:      []byte("cached-bytes"),
		cacheFound:    true,
		httpStatus:    201,
		httpBody:      []byte(`{"ok":true}`),
		pushDelivered: 2,
		configVal:     "GoatFlow",
		translateVal:  "Hallo Welt",
		pluginResp:    json.RawMessage(`{"sum":42}`),
		recycleResp:   json.RawMessage(`[{"id":9,"entity_type":"ticket"}]`),
		secureVal:     "top-secret",
		orgID:         17,
		cfValues:      map[string]any{"color": "blue"},
		cfIDs:         []int64{10, 20},
		fileData:      []byte("file-body"),
		fileMeta:      map[string]string{"mime": "text/plain"},
		fileList:      []FileInfo{{Key: "a/b.txt", Size: 9}},
		thumbData:     []byte("png-thumb"),
		thumbCT:       "image/png",
		attachmentID:  55,
		attachments:   []ArticleAttachment{{ID: 55, Filename: "doc.pdf", ContentType: "application/pdf"}},
		attachment:    ArticleAttachment{ID: 55, Filename: "doc.pdf", ContentType: "application/pdf"},
		attachmentRaw: []byte("pdf-raw"),
		articleID:     88,
		ticketStates:  []TicketStateInfo{{ID: 1, Name: "new", TypeName: "new"}},
		ticketViews:   []TicketViewInfo{{PluginName: "cal", UIID: "cal_ui", Label: "Cal", URL: "/ui/cal/{ticket_id}"}},
		pdfBytes:      []byte("%PDF-1.7"),
	}
}

func (r *recordingHostAPI) record(method string, args map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastCall = method
	r.lastArgs = args
	return r.errOn[method]
}

func (r *recordingHostAPI) DBQuery(_ context.Context, query string, args ...any) ([]map[string]any, error) {
	if err := r.record("db_query", map[string]any{"query": query, "args": args}); err != nil {
		return nil, err
	}
	return r.dbRows, nil
}

func (r *recordingHostAPI) DBExec(_ context.Context, query string, args ...any) (int64, error) {
	if err := r.record("db_exec", map[string]any{"query": query, "args": args}); err != nil {
		return 0, err
	}
	return r.dbAffected, nil
}

func (r *recordingHostAPI) CacheGet(_ context.Context, key string) ([]byte, bool, error) {
	if err := r.record("cache_get", map[string]any{"key": key}); err != nil {
		return nil, false, err
	}
	return r.cacheVal, r.cacheFound, nil
}

func (r *recordingHostAPI) CacheSet(_ context.Context, key string, value []byte, ttlSeconds int) error {
	return r.record("cache_set", map[string]any{"key": key, "value": value, "ttl": ttlSeconds})
}

func (r *recordingHostAPI) CacheDelete(_ context.Context, key string) error {
	return r.record("cache_delete", map[string]any{"key": key})
}

func (r *recordingHostAPI) HTTPRequest(_ context.Context, method, url string, headers map[string]string, body []byte) (int, []byte, error) {
	if err := r.record("http_request", map[string]any{"method": method, "url": url, "headers": headers, "body": body}); err != nil {
		return 0, nil, err
	}
	return r.httpStatus, r.httpBody, nil
}

func (r *recordingHostAPI) SendEmail(_ context.Context, to, subject, body string, html bool) error {
	return r.record("send_email", map[string]any{"to": to, "subject": subject, "body": body, "html": html})
}

func (r *recordingHostAPI) SendPushNotification(_ context.Context, userIDs []int64, title, body, url string) (int, error) {
	if err := r.record("send_push_notification", map[string]any{"user_ids": userIDs, "title": title, "body": body, "url": url}); err != nil {
		return 0, err
	}
	return r.pushDelivered, nil
}

func (r *recordingHostAPI) Log(_ context.Context, level, message string, fields map[string]any) {
	_ = r.record("log", map[string]any{"level": level, "message": message, "fields": fields})
}

func (r *recordingHostAPI) ConfigGet(_ context.Context, key string) (string, error) {
	if err := r.record("config_get", map[string]any{"key": key}); err != nil {
		return "", err
	}
	return r.configVal, nil
}

func (r *recordingHostAPI) Translate(_ context.Context, key string, args ...any) string {
	_ = r.record("translate", map[string]any{"key": key, "args": args})
	return r.translateVal
}

func (r *recordingHostAPI) CallPlugin(_ context.Context, pluginName, fn string, args json.RawMessage) (json.RawMessage, error) {
	if err := r.record("plugin_call", map[string]any{"plugin": pluginName, "function": fn, "args": args}); err != nil {
		return nil, err
	}
	return r.pluginResp, nil
}

func (r *recordingHostAPI) PublishEvent(_ context.Context, channel, eventType, data string) error {
	return r.record("publish_event", map[string]any{"channel": channel, "event_type": eventType, "data": data})
}

func (r *recordingHostAPI) EntitySoftDelete(_ context.Context, entityType string, entityID int64, reason string) error {
	return r.record("entity_soft_delete", map[string]any{"entity_type": entityType, "entity_id": entityID, "reason": reason})
}

func (r *recordingHostAPI) EntityRestore(_ context.Context, entityType string, entityID int64) error {
	return r.record("entity_restore", map[string]any{"entity_type": entityType, "entity_id": entityID})
}

func (r *recordingHostAPI) EntityHardDelete(_ context.Context, entityType string, entityID int64, reason string) error {
	return r.record("entity_hard_delete", map[string]any{"entity_type": entityType, "entity_id": entityID, "reason": reason})
}

func (r *recordingHostAPI) RecycleBinList(_ context.Context, entityType string) (json.RawMessage, error) {
	if err := r.record("recycle_bin_list", map[string]any{"entity_type": entityType}); err != nil {
		return nil, err
	}
	return r.recycleResp, nil
}

func (r *recordingHostAPI) SecureConfigGet(_ context.Context, key string) (string, error) {
	if err := r.record("secure_config_get", map[string]any{"key": key}); err != nil {
		return "", err
	}
	return r.secureVal, nil
}

func (r *recordingHostAPI) SecureConfigSet(_ context.Context, key, value string) error {
	return r.record("secure_config_set", map[string]any{"key": key, "value": value})
}

func (r *recordingHostAPI) OrgID(_ context.Context) int64 {
	_ = r.record("org_id", nil)
	return r.orgID
}

func (r *recordingHostAPI) CustomFieldsGet(_ context.Context, entityType string, objectID int64, fields []string) (map[string]any, error) {
	if err := r.record("custom_fields_get", map[string]any{"entity_type": entityType, "object_id": objectID, "fields": fields}); err != nil {
		return nil, err
	}
	return r.cfValues, nil
}

func (r *recordingHostAPI) CustomFieldsSet(_ context.Context, entityType string, objectID int64, values map[string]any) error {
	return r.record("custom_fields_set", map[string]any{"entity_type": entityType, "object_id": objectID, "values": values})
}

func (r *recordingHostAPI) CustomFieldsQuery(_ context.Context, entityType string, filters []CustomFieldFilter) ([]int64, error) {
	if err := r.record("custom_fields_query", map[string]any{"entity_type": entityType, "filters": filters}); err != nil {
		return nil, err
	}
	return r.cfIDs, nil
}

func (r *recordingHostAPI) StoreFile(_ context.Context, key string, data []byte, metadata map[string]string) error {
	return r.record("store_file", map[string]any{"key": key, "data": data, "metadata": metadata})
}

func (r *recordingHostAPI) GetFile(_ context.Context, key string) ([]byte, map[string]string, error) {
	if err := r.record("get_file", map[string]any{"key": key}); err != nil {
		return nil, nil, err
	}
	return r.fileData, r.fileMeta, nil
}

func (r *recordingHostAPI) DeleteFile(_ context.Context, key string) error {
	return r.record("delete_file", map[string]any{"key": key})
}

func (r *recordingHostAPI) ListFiles(_ context.Context, prefix string) ([]FileInfo, error) {
	if err := r.record("list_files", map[string]any{"prefix": prefix}); err != nil {
		return nil, err
	}
	return r.fileList, nil
}

func (r *recordingHostAPI) GenerateThumbnail(_ context.Context, data []byte, contentType string, maxWidth, maxHeight int) ([]byte, string, error) {
	if err := r.record("generate_thumbnail", map[string]any{
		"data": data, "content_type": contentType, "max_width": maxWidth, "max_height": maxHeight,
	}); err != nil {
		return nil, "", err
	}
	return r.thumbData, r.thumbCT, nil
}

func (r *recordingHostAPI) CreateArticleAttachment(_ context.Context, articleID, createdBy int64, filename, contentType string, content []byte) (int64, error) {
	if err := r.record("create_article_attachment", map[string]any{
		"article_id": articleID, "created_by": createdBy, "filename": filename, "content_type": contentType, "content": content,
	}); err != nil {
		return 0, err
	}
	return r.attachmentID, nil
}

func (r *recordingHostAPI) ListArticleAttachments(_ context.Context, articleID int64) ([]ArticleAttachment, error) {
	if err := r.record("list_article_attachments", map[string]any{"article_id": articleID}); err != nil {
		return nil, err
	}
	return r.attachments, nil
}

func (r *recordingHostAPI) ReadArticleAttachment(_ context.Context, articleID, attachmentID int64) (ArticleAttachment, []byte, error) {
	if err := r.record("read_article_attachment", map[string]any{"article_id": articleID, "attachment_id": attachmentID}); err != nil {
		return ArticleAttachment{}, nil, err
	}
	return r.attachment, r.attachmentRaw, nil
}

func (r *recordingHostAPI) DeleteArticleAttachment(_ context.Context, articleID, attachmentID int64) error {
	return r.record("delete_article_attachment", map[string]any{"article_id": articleID, "attachment_id": attachmentID})
}

func (r *recordingHostAPI) CreateArticle(_ context.Context, ticketID, createdBy int64, subject, body string, visibleToCustomer bool) (int64, error) {
	if err := r.record("create_article", map[string]any{
		"ticket_id": ticketID, "created_by": createdBy, "subject": subject, "body": body, "visible_to_customer": visibleToCustomer,
	}); err != nil {
		return 0, err
	}
	return r.articleID, nil
}

func (r *recordingHostAPI) ChangeTicketStatus(_ context.Context, ticketID, stateID, userID, untilTime int64) error {
	return r.record("change_ticket_status", map[string]any{
		"ticket_id": ticketID, "state_id": stateID, "user_id": userID, "until_time": untilTime,
	})
}

func (r *recordingHostAPI) ListTicketStates(_ context.Context) ([]TicketStateInfo, error) {
	if err := r.record("list_ticket_states", nil); err != nil {
		return nil, err
	}
	return r.ticketStates, nil
}

func (r *recordingHostAPI) ListTicketViews(_ context.Context) ([]TicketViewInfo, error) {
	if err := r.record("list_ticket_views", nil); err != nil {
		return nil, err
	}
	return r.ticketViews, nil
}

func (r *recordingHostAPI) RenderMarkdownToPdf(_ context.Context, markdown string, options PdfRenderOptions) ([]byte, error) {
	if err := r.record("render_markdown_to_pdf", map[string]any{"markdown": markdown, "options": options}); err != nil {
		return nil, err
	}
	return r.pdfBytes, nil
}

// TestDispatchHostCallAllMethods exercises every DispatchHostCall method's
// happy path (verifying forwarded args and JSON response wire format),
// invalid-JSON rejection, and host error propagation.
func TestDispatchHostCallAllMethods(t *testing.T) {
	ctx := context.Background()
	b64Hello := base64.StdEncoding.EncodeToString([]byte("hello"))

	cases := []struct {
		method      string
		args        string
		hasJSONArgs bool
		canFail     bool
		check       func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage)
	}{
		{
			method:      "db_query",
			args:        fmt.Sprintf(`{"query":"SELECT * FROM t WHERE x=? AND b=?","args":["v",{"_bytes_b64":%q}]}`, b64Hello),
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, []any{"v", []byte("hello")}, rec.lastArgs["args"])
				var rows []map[string]any
				require.NoError(t, json.Unmarshal(raw, &rows))
				require.Len(t, rows, 1)
				assert.Equal(t, "row", rows[0]["name"])
			},
		},
		{
			method:      "db_exec",
			args:        fmt.Sprintf(`{"query":"UPDATE t SET b=?","args":[{"_bytes_b64":%q}]}`, b64Hello),
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, []any{[]byte("hello")}, rec.lastArgs["args"])
				var resp map[string]int64
				require.NoError(t, json.Unmarshal(raw, &resp))
				assert.Equal(t, int64(3), resp["affected"])
			},
		},
		{
			method:      "cache_get",
			args:        `{"key":"k1"}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, "k1", rec.lastArgs["key"])
				var resp struct {
					Value []byte `json:"value"`
					Found bool   `json:"found"`
				}
				require.NoError(t, json.Unmarshal(raw, &resp))
				assert.True(t, resp.Found)
				assert.Equal(t, []byte("cached-bytes"), resp.Value)
			},
		},
		{
			method:      "cache_set",
			args:        fmt.Sprintf(`{"key":"k2","value":%q,"ttl":60}`, b64Hello),
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, []byte("hello"), rec.lastArgs["value"])
				assert.Equal(t, 60, rec.lastArgs["ttl"])
				assert.JSONEq(t, `{"ok":true}`, string(raw))
			},
		},
		{
			method:      "cache_delete",
			args:        `{"key":"k2"}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, "k2", rec.lastArgs["key"])
				assert.JSONEq(t, `{"ok":true}`, string(raw))
			},
		},
		{
			method:      "http_request",
			args:        fmt.Sprintf(`{"method":"POST","url":"https://api.example.com/v1","headers":{"X-A":"1"},"body":%q}`, b64Hello),
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, "POST", rec.lastArgs["method"])
				assert.Equal(t, []byte("hello"), rec.lastArgs["body"])
				var resp struct {
					Status int    `json:"status"`
					Body   []byte `json:"body"`
				}
				require.NoError(t, json.Unmarshal(raw, &resp))
				assert.Equal(t, 201, resp.Status)
				assert.Equal(t, []byte(`{"ok":true}`), resp.Body)
			},
		},
		{
			method:      "send_email",
			args:        `{"to":"a@example.com","subject":"Hi","body":"<p>ok</p>","html":true}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, true, rec.lastArgs["html"])
				assert.JSONEq(t, `{"ok":true}`, string(raw))
			},
		},
		{
			method:      "send_push_notification",
			args:        `{"user_ids":[1,2],"title":"Alert","body":"Done","url":"/tickets/1"}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, []int64{1, 2}, rec.lastArgs["user_ids"])
				assert.JSONEq(t, `{"delivered":2}`, string(raw))
			},
		},
		{
			method:      "log",
			args:        `{"level":"warn","message":"slow","fields":{"ms":42}}`,
			hasJSONArgs: true,
			canFail:     false,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, "warn", rec.lastArgs["level"])
				assert.Equal(t, "slow", rec.lastArgs["message"])
				assert.JSONEq(t, `{"ok":true}`, string(raw))
			},
		},
		{
			method:      "config_get",
			args:        `{"key":"app.name"}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.JSONEq(t, `{"value":"GoatFlow"}`, string(raw))
			},
		},
		{
			method:      "time_now",
			args:        `{}`,
			hasJSONArgs: false,
			canFail:     false,
			check: func(t *testing.T, _ *recordingHostAPI, raw json.RawMessage) {
				var resp map[string]string
				require.NoError(t, json.Unmarshal(raw, &resp))
				parsed, err := time.Parse(time.RFC3339Nano, resp["now"])
				require.NoError(t, err)
				assert.WithinDuration(t, time.Now(), parsed, 5*time.Second)
			},
		},
		{
			method:      "translate",
			args:        `{"key":"greet","args":["World"]}`,
			hasJSONArgs: true,
			canFail:     false,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, "greet", rec.lastArgs["key"])
				assert.JSONEq(t, `{"value":"Hallo Welt"}`, string(raw))
			},
		},
		{
			method:      "plugin_call",
			args:        `{"plugin":"math","function":"add","args":{"a":20,"b":22}}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, "math", rec.lastArgs["plugin"])
				assert.JSONEq(t, `{"sum":42}`, string(raw))
			},
		},
		{
			method:      "publish_event",
			args:        `{"channel":"cal","event_type":"refresh","data":"{}"}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, "cal", rec.lastArgs["channel"])
				assert.JSONEq(t, `{"status":"ok"}`, string(raw))
			},
		},
		{
			method:      "entity_soft_delete",
			args:        `{"entity_type":"ticket","entity_id":12,"reason":"dup"}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, int64(12), rec.lastArgs["entity_id"])
				assert.JSONEq(t, `{"status":"ok"}`, string(raw))
			},
		},
		{
			method:      "entity_restore",
			args:        `{"entity_type":"ticket","entity_id":12}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, int64(12), rec.lastArgs["entity_id"])
				assert.JSONEq(t, `{"status":"ok"}`, string(raw))
			},
		},
		{
			method:      "entity_hard_delete",
			args:        `{"entity_type":"ticket","entity_id":12,"reason":"gdpr"}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, "gdpr", rec.lastArgs["reason"])
				assert.JSONEq(t, `{"status":"ok"}`, string(raw))
			},
		},
		{
			method:      "recycle_bin_list",
			args:        `{"entity_type":"ticket"}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.JSONEq(t, `[{"id":9,"entity_type":"ticket"}]`, string(raw))
			},
		},
		{
			method:      "secure_config_get",
			args:        `{"key":"api_key"}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, _ *recordingHostAPI, raw json.RawMessage) {
				assert.JSONEq(t, `{"value":"top-secret"}`, string(raw))
			},
		},
		{
			method:      "secure_config_set",
			args:        `{"key":"api_key","value":"s3cr3t"}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, "s3cr3t", rec.lastArgs["value"])
				assert.JSONEq(t, `{"status":"ok"}`, string(raw))
			},
		},
		{
			method:      "org_id",
			args:        `{}`,
			hasJSONArgs: false,
			canFail:     false,
			check: func(t *testing.T, _ *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, "17", string(raw))
			},
		},
		{
			method:      "custom_fields_get",
			args:        `{"entity_type":"Ticket","object_id":5,"fields":["color"]}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, _ *recordingHostAPI, raw json.RawMessage) {
				assert.JSONEq(t, `{"color":"blue"}`, string(raw))
			},
		},
		{
			method:      "custom_fields_set",
			args:        `{"entity_type":"Ticket","object_id":5,"values":{"color":"green"}}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, _ *recordingHostAPI, raw json.RawMessage) {
				assert.JSONEq(t, `{"status":"ok"}`, string(raw))
			},
		},
		{
			method:      "custom_fields_query",
			args:        `{"entity_type":"Ticket","filters":[{"field":"color","operator":"eq","value":"blue"}]}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, _ *recordingHostAPI, raw json.RawMessage) {
				assert.JSONEq(t, `[10,20]`, string(raw))
			},
		},
		{
			method:      "store_file",
			args:        fmt.Sprintf(`{"key":"k.txt","data":%q,"metadata":{"a":"b"}}`, b64Hello),
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, []byte("hello"), rec.lastArgs["data"])
				assert.JSONEq(t, `{"status":"ok"}`, string(raw))
			},
		},
		{
			method:      "get_file",
			args:        `{"key":"k.txt"}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, _ *recordingHostAPI, raw json.RawMessage) {
				var resp struct {
					Data     []byte            `json:"data"`
					Metadata map[string]string `json:"metadata"`
				}
				require.NoError(t, json.Unmarshal(raw, &resp))
				assert.Equal(t, []byte("file-body"), resp.Data)
				assert.Equal(t, "text/plain", resp.Metadata["mime"])
			},
		},
		{
			method:      "delete_file",
			args:        `{"key":"k.txt"}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, _ *recordingHostAPI, raw json.RawMessage) {
				assert.JSONEq(t, `{"status":"ok"}`, string(raw))
			},
		},
		{
			method:      "list_files",
			args:        `{"prefix":"a/"}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, _ *recordingHostAPI, raw json.RawMessage) {
				var list []FileInfo
				require.NoError(t, json.Unmarshal(raw, &list))
				require.Len(t, list, 1)
				assert.Equal(t, "a/b.txt", list[0].Key)
			},
		},
		{
			method:      "generate_thumbnail",
			args:        fmt.Sprintf(`{"data":%q,"content_type":"image/jpeg"}`, b64Hello),
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				// Zero/omitted dimensions must default to 200x200.
				assert.Equal(t, 200, rec.lastArgs["max_width"])
				assert.Equal(t, 200, rec.lastArgs["max_height"])
				var resp struct {
					ThumbData []byte `json:"thumb_data"`
					ThumbCT   string `json:"thumb_content_type"`
				}
				require.NoError(t, json.Unmarshal(raw, &resp))
				assert.Equal(t, []byte("png-thumb"), resp.ThumbData)
				assert.Equal(t, "image/png", resp.ThumbCT)
			},
		},
		{
			method:      "create_article_attachment",
			args:        fmt.Sprintf(`{"article_id":1,"created_by":2,"filename":"f.pdf","content_type":"application/pdf","content":%q}`, b64Hello),
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, []byte("hello"), rec.lastArgs["content"])
				assert.JSONEq(t, `{"id":55}`, string(raw))
			},
		},
		{
			method:      "list_article_attachments",
			args:        `{"article_id":1}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, _ *recordingHostAPI, raw json.RawMessage) {
				var resp struct {
					Attachments []ArticleAttachment `json:"attachments"`
				}
				require.NoError(t, json.Unmarshal(raw, &resp))
				require.Len(t, resp.Attachments, 1)
				assert.Equal(t, "doc.pdf", resp.Attachments[0].Filename)
			},
		},
		{
			method:      "read_article_attachment",
			args:        `{"article_id":1,"attachment_id":55}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, _ *recordingHostAPI, raw json.RawMessage) {
				var resp struct {
					Attachment ArticleAttachment `json:"attachment"`
					Content    []byte            `json:"content"`
				}
				require.NoError(t, json.Unmarshal(raw, &resp))
				assert.Equal(t, int64(55), resp.Attachment.ID)
				assert.Equal(t, []byte("pdf-raw"), resp.Content)
			},
		},
		{
			method:      "delete_article_attachment",
			args:        `{"article_id":1,"attachment_id":55}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, _ *recordingHostAPI, raw json.RawMessage) {
				assert.JSONEq(t, `{"status":"ok"}`, string(raw))
			},
		},
		{
			method:      "create_article",
			args:        `{"ticket_id":3,"created_by":2,"subject":"Note","body":"Hi","visible_to_customer":true}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, true, rec.lastArgs["visible_to_customer"])
				assert.JSONEq(t, `{"id":88}`, string(raw))
			},
		},
		{
			method:      "change_ticket_status",
			args:        `{"ticket_id":3,"state_id":4,"user_id":2,"until_time":1700000000}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, int64(1700000000), rec.lastArgs["until_time"])
				assert.JSONEq(t, `{"status":"ok"}`, string(raw))
			},
		},
		{
			method:      "list_ticket_states",
			args:        `{}`,
			hasJSONArgs: false,
			canFail:     true,
			check: func(t *testing.T, _ *recordingHostAPI, raw json.RawMessage) {
				var resp struct {
					States []TicketStateInfo `json:"states"`
				}
				require.NoError(t, json.Unmarshal(raw, &resp))
				require.Len(t, resp.States, 1)
				assert.Equal(t, "new", resp.States[0].Name)
			},
		},
		{
			method:      "list_ticket_views",
			args:        `{}`,
			hasJSONArgs: false,
			canFail:     true,
			check: func(t *testing.T, _ *recordingHostAPI, raw json.RawMessage) {
				var resp struct {
					Views []TicketViewInfo `json:"views"`
				}
				require.NoError(t, json.Unmarshal(raw, &resp))
				require.Len(t, resp.Views, 1)
				assert.Equal(t, "cal", resp.Views[0].PluginName)
			},
		},
		{
			method:      "render_markdown_to_pdf",
			args:        `{"markdown":"# Hello","options":{"title":"Doc"}}`,
			hasJSONArgs: true,
			canFail:     true,
			check: func(t *testing.T, rec *recordingHostAPI, raw json.RawMessage) {
				assert.Equal(t, "# Hello", rec.lastArgs["markdown"])
				var resp struct {
					PDF []byte `json:"pdf"`
				}
				require.NoError(t, json.Unmarshal(raw, &resp))
				assert.Equal(t, []byte("%PDF-1.7"), resp.PDF)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.method, func(t *testing.T) {
			rec := newRecordingHostAPI()
			raw, err := DispatchHostCall(ctx, rec, tc.method, json.RawMessage(tc.args))
			require.NoError(t, err)
			tc.check(t, rec, raw)

			if tc.hasJSONArgs {
				_, err = DispatchHostCall(ctx, rec, tc.method, json.RawMessage(`{invalid`))
				require.Error(t, err, "invalid JSON must be rejected")
			}

			if tc.canFail {
				rec.errOn[tc.method] = errors.New("boom-" + tc.method)
				_, err = DispatchHostCall(ctx, rec, tc.method, json.RawMessage(tc.args))
				require.Error(t, err)
				assert.Contains(t, err.Error(), "boom-"+tc.method)
			}
		})
	}

	t.Run("unknown_method", func(t *testing.T) {
		rec := newRecordingHostAPI()
		_, err := DispatchHostCall(ctx, rec, "no_such_method", json.RawMessage(`{}`))
		var unknown *UnknownHostMethodError
		require.ErrorAs(t, err, &unknown)
		assert.Equal(t, "no_such_method", unknown.Method)
		assert.Contains(t, err.Error(), "no_such_method")
	})

	t.Run("db_invalid_bytes_b64", func(t *testing.T) {
		rec := newRecordingHostAPI()
		for _, m := range []string{"db_query", "db_exec"} {
			_, err := DispatchHostCall(ctx, rec, m, json.RawMessage(`{"query":"SELECT ?","args":[{"_bytes_b64":"!!!bad!!!"}]}`))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "_bytes_b64")
		}
	})
}

func TestDispatchInAppReminderEdgeCasesAndURLSanitization(t *testing.T) {
	ctx := context.Background()
	rec := newRecordingHostAPI()

	// Install an isolated memory hub to observe real dispatched reminders.
	memHub := notifications.NewMemoryHub()
	prevHub := notifications.SetHub(memHub)
	t.Cleanup(func() { notifications.SetHub(prevHub) })

	// Non-positive user IDs only: delivers 0 without enqueuing anything.
	raw, err := DispatchHostCall(ctx, rec, "dispatch_in_app_reminder", json.RawMessage(`{"user_ids":[0,-5],"title":"Skip"}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"delivered":0}`, string(raw))
	assert.Empty(t, memHub.Consume(0))

	// Unsafe URLs (javascript:, external, protocol-relative, backslash, control char) fall back to /calendar.
	for _, badURL := range []string{"javascript:alert(1)", "https://evil.example/phish", "//evil.example/x", `/\evil`, "/bad\x01url", ""} {
		payload, _ := json.Marshal(map[string]any{
			"user_ids":       []int64{42, 0, -1},
			"appointment_id": 9,
			"title":          "Standup",
			"calendar_name":  "Team",
			"location":       "Room A",
			"start_time":     "2026-12-26T10:00:00Z",
			"url":            badURL,
		})
		raw, err := DispatchHostCall(ctx, rec, "dispatch_in_app_reminder", payload)
		require.NoError(t, err)
		assert.JSONEq(t, `{"delivered":1}`, string(raw))
		got := memHub.Consume(42)
		require.Len(t, got, 1)
		assert.Equal(t, "/calendar", got[0].URL, "unsafe url %q must fall back to /calendar", badURL)
		assert.Equal(t, 2026, got[0].PendingUntil.Year())
	}

	// Valid same-origin path is preserved verbatim.
	raw, err = DispatchHostCall(ctx, rec, "dispatch_in_app_reminder", json.RawMessage(`{"user_ids":[7],"title":"OK","url":"/ui/calendar/event/7?tab=1"}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"delivered":1}`, string(raw))
	got := memHub.Consume(7)
	require.Len(t, got, 1)
	assert.Equal(t, "/ui/calendar/event/7?tab=1", got[0].URL)

	// Invalid JSON fails cleanly.
	_, err = DispatchHostCall(ctx, rec, "dispatch_in_app_reminder", json.RawMessage(`{bad`))
	require.Error(t, err)
}

func TestSandbox_UpdatePolicyConcurrentNoRace(t *testing.T) {
	inner := &mockInnerHostAPI{}
	policy := ResourcePolicy{
		Status: "approved",
		Permissions: []Permission{
			{Type: "db", Access: "readwrite"},
			{Type: "http"},
		},
		MaxDBQueriesPerMin: 1000,
		MaxHTTPReqPerMin:   1000,
		MaxCallsPerSecond:  100,
	}
	s := NewSandboxedHostAPI(inner, "race-plugin", policy)
	ctx := context.Background()

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := range 40 {
			p := policy
			if i%2 == 0 {
				p.MaxDBQueriesPerMin = 0
				p.MaxHTTPReqPerMin = 0
				p.MaxCallsPerSecond = 0
			} else {
				p.MaxDBQueriesPerMin = 500 + i
				p.MaxHTTPReqPerMin = 500 + i
				p.MaxCallsPerSecond = 50 + i
			}
			s.UpdatePolicy(p)
		}
	}()
	go func() {
		defer wg.Done()
		for range 80 {
			_, _ = s.DBQuery(ctx, "SELECT 1")
			_, _ = s.DBExec(ctx, "UPDATE ticket SET title = ? WHERE id = 1", "a")
		}
	}()
	go func() {
		defer wg.Done()
		for range 80 {
			_, _, _ = s.HTTPRequest(ctx, "GET", "https://example.com/ok", nil, nil)
		}
	}()
	wg.Wait()
}

func TestSandbox_DDLWhitespaceBypassAndStringLiteral(t *testing.T) {
	inner := &mockInnerHostAPI{}
	s := NewSandboxedHostAPI(inner, "readonly-plugin", ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{{Type: "db", Access: "read"}},
	})
	ctx := context.Background()

	for _, ddl := range []string{
		"DROP\nTABLE ticket",
		"CREATE\tTABLE evil (id INT)",
		"ALTER\r\nTABLE ticket ADD COLUMN x INT",
		"TRUNCATE\tTABLE ticket",
		"REVOKE\nALL ON ticket FROM public",
	} {
		_, err := s.DBQuery(ctx, ddl)
		require.Error(t, err, "DDL with non-space whitespace must be blocked: %q", ddl)
		assert.Contains(t, err.Error(), "DDL")
	}

	// String literal mentioning DROP must NOT falsely trigger DDL rejection.
	_, err := s.DBQuery(ctx, "SELECT 'DROP TABLE x' AS label FROM ticket")
	require.NoError(t, err)
}

func TestSandbox_EmailRecipientValidationPreventsInjection(t *testing.T) {
	inner := &mockInnerHostAPI{}
	scoped := NewSandboxedHostAPI(inner, "mailer", ResourcePolicy{
		Status: "approved",
		Permissions: []Permission{
			{Type: "email", Scope: []string{"@example.com", "exact@partner.org"}},
		},
	})
	ctx := context.Background()

	// Valid recipients allowed.
	require.NoError(t, scoped.SendEmail(ctx, "alice@example.com", "hi", "body", false))
	require.NoError(t, scoped.SendEmail(ctx, "Exact@Partner.org", "hi", "body", false))

	// Injection / bypass attempts must all be rejected.
	for _, bad := range []string{
		"",
		"   ",
		"@example.com",
		"evil@attacker.com,alice@example.com",
		"alice@example.com\r\nBcc: evil@attacker.com",
		"alice@example.com\nBcc: evil@attacker.com",
		"alice@notexample.com",
		"bob@partner.org",
	} {
		err := scoped.SendEmail(ctx, bad, "hi", "body", false)
		require.Error(t, err, "recipient %q must be rejected", bad)
		assert.Contains(t, err.Error(), "not allowed")
	}

	// Even unscoped email permission must reject CRLF / comma injection.
	unscoped := NewSandboxedHostAPI(inner, "mailer-all", ResourcePolicy{
		Status:      "approved",
		Permissions: []Permission{{Type: "email"}},
	})
	require.Error(t, unscoped.SendEmail(ctx, "alice@example.com\r\nBcc: evil@attacker.com", "hi", "body", false))
	require.Error(t, unscoped.SendEmail(ctx, "a@example.com,b@example.com", "hi", "body", false))
}

func TestSandbox_CallDepthAndConfigSensitiveKeys(t *testing.T) {
	inner := &mockInnerHostAPI{}
	s := NewSandboxedHostAPI(inner, "caller", ResourcePolicy{
		Status: "approved",
		Permissions: []Permission{
			{Type: "plugin_call", Scope: []string{"target"}},
			{Type: "config", Access: "read"},
		},
	})
	ctx := context.Background()

	// Exceeding max call depth (10) fails closed.
	deepCtx := contextWithCallDepth(ctx, 10)
	_, err := s.CallPlugin(deepCtx, "target", "fn", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "depth exceeded")

	// Unscoped config read permits non-sensitive keys, blocks sensitive keys.
	_, err = s.ConfigGet(ctx, "app.name")
	require.NoError(t, err)
	for _, secret := range []string{"database.password", "smtp.secret", "auth.token", "aws.key"} {
		_, err = s.ConfigGet(ctx, secret)
		require.Error(t, err, "sensitive config key %q must be denied", secret)
	}
}

func TestProdHostAPI_HelpersAndAdapters(t *testing.T) {
	ctx := context.Background()

	// Adapters wire closures cleanly.
	pdfCalled := false
	pdfRenderer := NewPdfRenderer(func(_ context.Context, md string, opts PdfRenderOptions) ([]byte, error) {
		pdfCalled = true
		return []byte("PDF:" + md + ":" + opts.Title), nil
	})
	thumbGen := NewThumbnailGenerator(func(data []byte, ct string, w, h int) ([]byte, string, error) {
		return []byte(fmt.Sprintf("%s:%dx%d", ct, w, h)), "image/webp", nil
	})
	broker := NewSSEBroker()
	h := NewProdHostAPI(
		WithPdfRenderer(pdfRenderer),
		WithThumbnailService(thumbGen),
	)
	h.SSEBroker = broker

	out, err := h.RenderMarkdownToPdf(ctx, "# Hi", PdfRenderOptions{Title: "T"})
	require.NoError(t, err)
	assert.True(t, pdfCalled)
	assert.Equal(t, []byte("PDF:# Hi:T"), out)

	thumb, ct, err := h.GenerateThumbnail(ctx, []byte("raw"), "image/png", 120, 80)
	require.NoError(t, err)
	assert.Equal(t, "image/webp", ct)
	assert.Equal(t, []byte("image/png:120x80"), thumb)

	// Nil cache degrades to miss / no-op without error.
	v, found, err := h.CacheGet(ctx, "k")
	require.NoError(t, err)
	assert.False(t, found)
	assert.Nil(t, v)
	require.NoError(t, h.CacheSet(ctx, "k", []byte("v"), 10))
	require.NoError(t, h.CacheDelete(ctx, "k"))

	// PublishEvent publishes to SSEBroker and fails when broker is nil.
	require.NoError(t, h.PublishEvent(context.WithValue(ctx, PluginCallerKey, "cal"), "ch1", "update", "{}"))
	h.SSEBroker = nil
	require.Error(t, h.PublishEvent(ctx, "ch1", "update", "{}"))

	// CallPlugin without manager fails cleanly.
	_, err = h.CallPlugin(ctx, "other", "fn", nil)
	require.Error(t, err)

	// SendPushNotification with empty userIDs is a no-op returning (0, nil).
	delivered, err := h.SendPushNotification(ctx, nil, "T", "B", "/dashboard")
	require.NoError(t, err)
	assert.Equal(t, 0, delivered)

	// Log writes to plugin log buffer across all levels.
	for _, lvl := range []string{"debug", "info", "warn", "error", "other"} {
		h.Log(context.WithValue(ctx, PluginCallerKey, "cal"), lvl, "msg-"+lvl, map[string]any{"k": 1})
	}
}
