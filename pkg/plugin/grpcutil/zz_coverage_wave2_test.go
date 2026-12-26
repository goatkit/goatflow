package grpcutil

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/rpc"
	"testing"

	"github.com/goatkit/goatflow/pkg/plugin"
)

// hostServer implements Plugin.Call by delegating to a handler keyed by method.
type hostServer struct {
	handlers map[string]func(HostAPIRPCRequest, *HostAPIRPCResponse) error
}

func (s *hostServer) Call(req HostAPIRPCRequest, resp *HostAPIRPCResponse) error {
	if h, ok := s.handlers[req.Method]; ok {
		return h(req, resp)
	}
	resp.Error = "unknown method " + req.Method
	return nil
}

func okResult(data string) func(HostAPIRPCRequest, *HostAPIRPCResponse) error {
	return func(_ HostAPIRPCRequest, resp *HostAPIRPCResponse) error {
		resp.Result = json.RawMessage(data)
		return nil
	}
}

func errResult(msg string) func(HostAPIRPCRequest, *HostAPIRPCResponse) error {
	return func(_ HostAPIRPCRequest, resp *HostAPIRPCResponse) error {
		resp.Error = msg
		return nil
	}
}

func dialHostAPI(t *testing.T, handlers map[string]func(HostAPIRPCRequest, *HostAPIRPCResponse) error) *HostAPIClient {
	t.Helper()
	srv := rpc.NewServer()
	if err := srv.RegisterName("Plugin", &hostServer{handlers: handlers}); err != nil {
		t.Fatal(err)
	}
	clientConn, serverConn := net.Pipe()
	go srv.ServeConn(serverConn)
	t.Cleanup(func() { clientConn.Close(); serverConn.Close() })
	return NewHostAPIClient(rpc.NewClient(clientConn), "test-plugin")
}

func TestWave2HostAPIClientDBAndCache(t *testing.T) {
	c := dialHostAPI(t, map[string]func(HostAPIRPCRequest, *HostAPIRPCResponse) error{
		"db_query": okResult(`[{"id":1,"name":"a"}]`),
		"db_exec":  okResult(`{"affected":7}`),
		"cache_get": func(req HostAPIRPCRequest, resp *HostAPIRPCResponse) error {
			var args map[string]any
			_ = json.Unmarshal(req.Args, &args)
			if req.CallerPlugin != "test-plugin" || args["key"] != "k1" {
				t.Errorf("request envelope %+v args=%v", req, args)
			}
			resp.Result = json.RawMessage(`{"value":"dmFsdWU=","found":true}`)
			return nil
		},
		"cache_set":    okResult(`null`),
		"cache_delete": okResult(`null`),
		"http_request": okResult(`{"status":201,"body":"aGk="}`),
	})
	rows, err := c.DBQuery(context.Background(), "SELECT * FROM t", 1)
	if err != nil || len(rows) != 1 || rows[0]["name"] != "a" {
		t.Fatalf("DBQuery rows=%v err=%v", rows, err)
	}
	if n, err := c.DBExec(context.Background(), "UPDATE t"); err != nil || n != 7 {
		t.Fatalf("DBExec n=%d err=%v", n, err)
	}
	v, found, err := c.CacheGet(context.Background(), "k1")
	if err != nil || !found || string(v) != "value" {
		t.Fatalf("CacheGet v=%q found=%v err=%v", v, found, err)
	}
	if err := c.CacheSet(context.Background(), "k", []byte("v"), 60); err != nil {
		t.Fatal(err)
	}
	if err := c.CacheDelete(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
	st, body, err := c.HTTPRequest(context.Background(), "GET", "https://x/", nil, nil)
	if err != nil || st != 201 || string(body) != "hi" {
		t.Fatalf("HTTPRequest st=%d body=%q err=%v", st, body, err)
	}
}

func TestWave2HostAPIClientErrorPaths(t *testing.T) {
	c := dialHostAPI(t, map[string]func(HostAPIRPCRequest, *HostAPIRPCResponse) error{
		"db_query": errResult("db down"),
		"db_exec":  okResult(`not json`),
		"cache_get": okResult(`123`),
	})
	if _, err := c.DBQuery(context.Background(), "SELECT 1"); err == nil || err.Error() != "host: db down" {
		t.Fatalf("DBQuery host error=%v", err)
	}
	if _, err := c.DBExec(context.Background(), "DELETE"); err == nil {
		t.Fatal("DBExec bad JSON accepted")
	}
	if _, _, err := c.CacheGet(context.Background(), "k"); err == nil {
		t.Fatal("CacheGet bad JSON accepted")
	}
	// Unknown method: host server sets resp.Error.
	if err := c.CacheSet(context.Background(), "k", nil, 0); err == nil {
		t.Fatal("unknown method accepted")
	}
}

func TestWave2HostAPIClientMiscMethods(t *testing.T) {
	c := dialHostAPI(t, map[string]func(HostAPIRPCRequest, *HostAPIRPCResponse) error{
		"send_email":           okResult(`null`),
		"send_push_notification": okResult(`{"delivered":3}`),
		"log":                  okResult(`null`),
		"config_get":           okResult(`{"value":"v1"}`),
		"translate":            okResult(`{"value":"Hola"}`),
		"plugin_call":          okResult(`{"ok":true}`),
		"publish_event":        okResult(`null`),
		"create_article":       okResult(`{"id":42}`),
		"create_article_attachment": okResult(`{"id":9}`),
		"list_article_attachments": okResult(`{"attachments":[{"id":9,"filename":"a.txt"}]}`),
		"read_article_attachment": okResult(`{"attachment":{"id":9},"content":"aGk="}`),
		"delete_article_attachment": okResult(`null`),
		"render_markdown_to_pdf": okResult(`{"pdf":"JVBERi0="}`),
		"change_ticket_status": okResult(`null`),
		"list_ticket_states":   okResult(`{"states":[{"id":1,"name":"open"}]}`),
		"list_ticket_views":    okResult(`{"views":[{"plugin_name":"p","label":"V"}]}`),
		"entity_soft_delete":   okResult(`null`),
		"entity_restore":       okResult(`null`),
		"entity_hard_delete":   okResult(`null`),
		"recycle_bin_list":     okResult(`[{"id":1}]`),
		"secure_config_get":    okResult(`{"value":"secret"}`),
		"secure_config_set":    okResult(`null`),
		"org_id":               okResult(`12`),
		"custom_fields_get":    okResult(`{"f":"v"}`),
		"custom_fields_set":    okResult(`null`),
		"custom_fields_query":  okResult(`[1,2]`),
		"store_file":           okResult(`null`),
		"get_file":             okResult(`{"data":"aGk=","metadata":{"k":"v"}}`),
		"delete_file":          okResult(`null`),
		"list_files":           okResult(`[{"key":"a"}]`),
		"generate_thumbnail":   okResult(`{"thumb_data":"aGk=","thumb_content_type":"image/png"}`),
		"call_token_probe":     okResult(`null`),
	})
	ctx := context.Background()
	if err := c.SendEmail(ctx, "a@b.c", "s", "b", true); err != nil {
		t.Fatal(err)
	}
	if n, err := c.SendPushNotification(ctx, []int64{1}, "t", "b", "https://x"); err != nil || n != 3 {
		t.Fatalf("push n=%d err=%v", n, err)
	}
	c.Log(ctx, "info", "hello", nil) // must not panic
	if v, err := c.ConfigGet(ctx, "k"); err != nil || v != "v1" {
		t.Fatalf("ConfigGet=%q %v", v, err)
	}
	if got := c.Translate(ctx, "key"); got != "Hola" {
		t.Fatalf("Translate=%q", got)
	}
	raw, err := c.CallPlugin(ctx, "other", "fn", json.RawMessage(`{}`))
	if err != nil || string(raw) != `{"ok":true}` {
		t.Fatalf("CallPlugin raw=%s err=%v", raw, err)
	}
	if err := c.PublishEvent(ctx, "ch", "evt", "data"); err != nil {
		t.Fatal(err)
	}
	if id, err := c.CreateArticle(ctx, 1, 2, "s", "b", false); err != nil || id != 42 {
		t.Fatalf("CreateArticle id=%d err=%v", id, err)
	}
	if id, err := c.CreateArticleAttachment(ctx, 1, 2, "a.txt", "text/plain", []byte("x")); err != nil || id != 9 {
		t.Fatalf("CreateArticleAttachment id=%d err=%v", id, err)
	}
	if atts, err := c.ListArticleAttachments(ctx, 1); err != nil || len(atts) != 1 || atts[0].Filename != "a.txt" {
		t.Fatalf("ListArticleAttachments=%+v err=%v", atts, err)
	}
	att, content, err := c.ReadArticleAttachment(ctx, 1, 9)
	if err != nil || att.ID != 9 || string(content) != "hi" {
		t.Fatalf("ReadArticleAttachment %+v %q %v", att, content, err)
	}
	if err := c.DeleteArticleAttachment(ctx, 1, 9); err != nil {
		t.Fatal(err)
	}
	if pdf, err := c.RenderMarkdownToPdf(ctx, "# hi", plugin.PdfRenderOptions{}); err != nil || string(pdf) != "%PDF-" {
		t.Fatalf("RenderMarkdownToPdf %q %v", pdf, err)
	}
	if err := c.ChangeTicketStatus(ctx, 1, 2, 3, 0); err != nil {
		t.Fatal(err)
	}
	if states, err := c.ListTicketStates(ctx); err != nil || len(states) != 1 || states[0].Name != "open" {
		t.Fatalf("ListTicketStates=%+v %v", states, err)
	}
	if views, err := c.ListTicketViews(ctx); err != nil || len(views) != 1 || views[0].Label != "V" {
		t.Fatalf("ListTicketViews=%+v %v", views, err)
	}
	for _, fn := range []func() error{
		func() error { return c.EntitySoftDelete(ctx, "ticket", 1, "r") },
		func() error { return c.EntityRestore(ctx, "ticket", 1) },
		func() error { return c.EntityHardDelete(ctx, "ticket", 1, "r") },
		func() error { return c.SecureConfigSet(ctx, "k", "v") },
		func() error { return c.CustomFieldsSet(ctx, "ticket", 1, map[string]any{"f": "v"}) },
		func() error { return c.StoreFile(ctx, "k", []byte("x"), nil) },
		func() error { return c.DeleteFile(ctx, "k") },
	} {
		if err := fn(); err != nil {
			t.Fatal(err)
		}
	}
	if raw, err := c.RecycleBinList(ctx, "ticket"); err != nil || string(raw) != `[{"id":1}]` {
		t.Fatalf("RecycleBinList raw=%s err=%v", raw, err)
	}
	if v, err := c.SecureConfigGet(ctx, "k"); err != nil || v != "secret" {
		t.Fatalf("SecureConfigGet=%q %v", v, err)
	}
	if got := c.OrgID(ctx); got != 12 {
		t.Fatalf("OrgID=%d", got)
	}
	if vals, err := c.CustomFieldsGet(ctx, "ticket", 1, []string{"f"}); err != nil || vals["f"] != "v" {
		t.Fatalf("CustomFieldsGet=%v %v", vals, err)
	}
	if ids, err := c.CustomFieldsQuery(ctx, "ticket", nil); err != nil || len(ids) != 2 {
		t.Fatalf("CustomFieldsQuery=%v %v", ids, err)
	}
	if data, meta, err := c.GetFile(ctx, "k"); err != nil || string(data) != "hi" || meta["k"] != "v" {
		t.Fatalf("GetFile=%q %v %v", data, meta, err)
	}
	if files, err := c.ListFiles(ctx, ""); err != nil || len(files) != 1 || files[0].Key != "a" {
		t.Fatalf("ListFiles=%+v %v", files, err)
	}
	if thumb, ct, err := c.GenerateThumbnail(ctx, []byte("x"), "image/png", 10, 10); err != nil || string(thumb) != "hi" || ct != "image/png" {
		t.Fatalf("GenerateThumbnail %q %q %v", thumb, ct, err)
	}
}

func TestWave2HostAPIClientFallbacksOnError(t *testing.T) {
	c := dialHostAPI(t, map[string]func(HostAPIRPCRequest, *HostAPIRPCResponse) error{
		"translate": okResult(`not json`),
		"org_id":    okResult(`not json`),
	})
	if got := c.Translate(context.Background(), "missing.key"); got != "missing.key" {
		t.Fatalf("Translate fallback=%q", got)
	}
	if got := c.OrgID(context.Background()); got != 0 {
		t.Fatalf("OrgID fallback=%d", got)
	}
	// A client whose connection is dead: Log swallows, others error.
	dead := NewHostAPIClient(nil, "x")
	_ = dead // nil client would panic on Call; only exercise pure helpers below.
	if callTokenFrom(nil) != "" || callTokenFrom(context.Background()) != "" {
		t.Fatal("callTokenFrom must be empty for absent token")
	}
	if callTokenFrom(withCallToken(context.Background(), "tok-1")) != "tok-1" {
		t.Fatal("call token roundtrip failed")
	}
	if withCallToken(context.Background(), "") == nil {
		t.Fatal("empty token must return usable ctx")
	}
}

type wave2Impl struct {
	reg      *plugin.GKRegistration
	regErr   error
	initErr  error
	callErr  error
	callRes  json.RawMessage
	shutErr  error
	initHost bool
	called   string
}

func (i *wave2Impl) GKRegister() (*plugin.GKRegistration, error) {
	if i.regErr != nil {
		return nil, i.regErr
	}
	return i.reg, nil
}
func (i *wave2Impl) Init(map[string]string) error { return i.initErr }
func (i *wave2Impl) Call(fn string, args json.RawMessage) (json.RawMessage, error) {
	i.called = fn
	if i.callErr != nil {
		return nil, i.callErr
	}
	return i.callRes, nil
}
func (i *wave2Impl) Shutdown() error { return i.shutErr }
func (i *wave2Impl) InitWithHost(map[string]string, plugin.HostAPI) error {
	i.initHost = true
	return i.initErr
}
func (i *wave2Impl) CallWithContext(ctx context.Context, fn string, args json.RawMessage) (json.RawMessage, error) {
	i.called = fn + ":" + callTokenFrom(ctx)
	if i.callErr != nil {
		return nil, i.callErr
	}
	return i.callRes, nil
}

func dialPluginRPC(t *testing.T, impl GKPluginInterface) (*GKPluginRPCClient, func()) {
	t.Helper()
	srv := rpc.NewServer()
	if err := srv.RegisterName("Plugin", &GKPluginRPCServer{Impl: impl}); err != nil {
		t.Fatal(err)
	}
	clientConn, serverConn := net.Pipe()
	go srv.ServeConn(serverConn)
	return &GKPluginRPCClient{client: rpc.NewClient(clientConn)}, func() {
		clientConn.Close()
		serverConn.Close()
	}
}

func TestWave2PluginRPCRoundTrip(t *testing.T) {
	impl := &wave2Impl{
		reg:     &plugin.GKRegistration{Name: "p", Version: "1.0.0"},
		callRes: json.RawMessage(`{"ok":1}`),
	}
	c, closeFn := dialPluginRPC(t, impl)
	defer closeFn()
	reg, err := c.GKRegister()
	if err != nil || reg.Name != "p" || reg.Version != "1.0.0" {
		t.Fatalf("GKRegister=%+v %v", reg, err)
	}
	if err := c.Init(map[string]string{"k": "v"}); err != nil {
		t.Fatal(err)
	}
	// InitRequest with HostAPIID>0 but broker nil falls back to plain Init.
	srv2 := &GKPluginRPCServer{Impl: impl}
	var resp interface{}
	if err := srv2.Init(InitRequest{Config: map[string]string{}, HostAPIID: 7}, &resp); err != nil {
		t.Fatal(err)
	}
	if impl.initHost {
		t.Fatal("InitWithHost must not run without a broker")
	}
	res, err := c.Call("fn1", json.RawMessage(`{}`))
	if err != nil || string(res) != `{"ok":1}` {
		t.Fatalf("Call=%s %v", res, err)
	}
	// CallWithContext receives the token carried by CallRequest.
	var callResp CallResponse
	if err := srv2.Call(CallRequest{Function: "fn2", Args: json.RawMessage(`{}`), CallToken: "tok-9"}, &callResp); err != nil {
		t.Fatal(err)
	}
	if impl.called != "fn2:tok-9" || string(callResp.Result) != `{"ok":1}` {
		t.Fatalf("called=%q resp=%+v", impl.called, callResp)
	}
	if err := c.Shutdown(); err != nil {
		t.Fatal(err)
	}
}

func TestWave2PluginRPCErrorPaths(t *testing.T) {
	impl := &wave2Impl{regErr: errors.New("no reg"), callErr: errors.New("call boom"), shutErr: errors.New("shut boom")}
	c, closeFn := dialPluginRPC(t, impl)
	defer closeFn()
	if _, err := c.GKRegister(); err == nil || err.Error() != "no reg" {
		t.Fatalf("GKRegister err=%v", err)
	}
	if _, err := c.Call("f", nil); err == nil || err.Error() != "call boom" {
		t.Fatalf("Call err=%v", err)
	}
	if err := c.Shutdown(); err == nil || err.Error() != "shut boom" {
		t.Fatalf("Shutdown err=%v", err)
	}
	// Server-side error encoding for Call: returns nil, sets resp.Error.
	srv := &GKPluginRPCServer{Impl: impl}
	var cr CallResponse
	if err := srv.Call(CallRequest{Function: "f"}, &cr); err != nil || cr.Error != "call boom" {
		t.Fatalf("server Call err=%v resp=%+v", err, cr)
	}
	// GKRegister marshal path on a healthy impl.
	good := &GKPluginRPCServer{Impl: &wave2Impl{reg: &plugin.GKRegistration{Name: "x"}}}
	var data []byte
	if err := good.GKRegister(nil, &data); err != nil {
		t.Fatal(err)
	}
	var reg plugin.GKRegistration
	if err := json.Unmarshal(data, &reg); err != nil || reg.Name != "x" {
		t.Fatalf("server GKRegister data=%s %v", data, err)
	}
}

func TestWave2GKPluginPluginServerClientAccessors(t *testing.T) {
	p := &GKPluginPlugin{Impl: &wave2Impl{}}
	s, err := p.Server(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.(*GKPluginRPCServer); !ok {
		t.Fatalf("Server=%T", s)
	}
	c, err := p.Client(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.(*GKPluginRPCClient); !ok {
		t.Fatalf("Client=%T", c)
	}
	if Handshake.MagicCookieKey != "GOATKIT_PLUGIN" || Handshake.ProtocolVersion != 1 {
		t.Fatalf("handshake=%+v", Handshake)
	}
	// GKRegister client-side bad JSON: server returns non-JSON bytes via impl? Use
	// a server whose Impl returns reg that marshals fine, so exercise only the
	// happy path here; error path covered above.
}
