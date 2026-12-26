package ticket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// --- fakes ---

type fakeRepo struct {
	tickets map[string]*Ticket
	create  error
	getErr  error
	update  error
	delete  error
	list    error
	search  error
	created *Ticket
	updated *Ticket
}

func newFakeRepo() *fakeRepo { return &fakeRepo{tickets: map[string]*Ticket{}} }

func (f *fakeRepo) seed(t *Ticket) { f.tickets[t.ID] = t }

func (f *fakeRepo) Create(_ context.Context, t *Ticket) error {
	if f.create != nil {
		return f.create
	}
	f.created = t
	f.tickets[t.ID] = t
	return nil
}
func (f *fakeRepo) GetByID(_ context.Context, id string) (*Ticket, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	t, ok := f.tickets[id]
	if !ok {
		return nil, errors.New("not found")
	}
	return t, nil
}
func (f *fakeRepo) Update(_ context.Context, t *Ticket) error {
	if f.update != nil {
		return f.update
	}
	f.updated = t
	f.tickets[t.ID] = t
	return nil
}
func (f *fakeRepo) Delete(_ context.Context, id string) error {
	if f.delete != nil {
		return f.delete
	}
	delete(f.tickets, id)
	return nil
}
func (f *fakeRepo) List(_ context.Context, _ *ListFilter) ([]*Ticket, error) {
	if f.list != nil {
		return nil, f.list
	}
	out := make([]*Ticket, 0, len(f.tickets))
	for _, t := range f.tickets {
		out = append(out, t)
	}
	return out, nil
}
func (f *fakeRepo) Search(_ context.Context, _ string) ([]*Ticket, error) {
	if f.search != nil {
		return nil, f.search
	}
	return f.List(context.Background(), nil)
}

type fakeCache struct {
	store       map[string][]byte
	getErr      error
	setErr      error
	delErr      error
	invErr      error
	invalidated []string
	deleted     []string
}

func newFakeCache() *fakeCache { return &fakeCache{store: map[string][]byte{}} }
func (c *fakeCache) Get(_ context.Context, k string) ([]byte, error) {
	if c.getErr != nil {
		return nil, c.getErr
	}
	v, ok := c.store[k]
	if !ok {
		return nil, errors.New("cache miss")
	}
	return v, nil
}
func (c *fakeCache) Set(_ context.Context, k string, v []byte, _ time.Duration) error {
	if c.setErr != nil {
		return c.setErr
	}
	c.store[k] = append([]byte(nil), v...)
	return nil
}
func (c *fakeCache) Delete(_ context.Context, k string) error {
	if c.delErr != nil {
		return c.delErr
	}
	c.deleted = append(c.deleted, k)
	delete(c.store, k)
	return nil
}
func (c *fakeCache) Invalidate(_ context.Context, p string) error {
	c.invalidated = append(c.invalidated, p)
	return c.invErr
}

type fakeBus struct {
	published []Event
	pubErr    error
	subs      map[string]EventHandler
}

func (b *fakeBus) Publish(_ context.Context, e Event) error {
	if b.pubErr != nil {
		return b.pubErr
	}
	b.published = append(b.published, e)
	return nil
}
func (b *fakeBus) Subscribe(_ context.Context, topic string, h EventHandler) error {
	if b.subs == nil {
		b.subs = map[string]EventHandler{}
	}
	b.subs[topic] = h
	return nil
}

type fakeMetrics struct {
	counters  map[string]int
	durations map[string]time.Duration
	gauges    map[string]float64
}

func newFakeMetrics() *fakeMetrics {
	return &fakeMetrics{counters: map[string]int{}, durations: map[string]time.Duration{}, gauges: map[string]float64{}}
}
func (m *fakeMetrics) IncrementCounter(n string, _ map[string]string) { m.counters[n]++ }
func (m *fakeMetrics) RecordDuration(n string, d time.Duration, _ map[string]string) {
	m.durations[n] = d
}
func (m *fakeMetrics) SetGauge(n string, v float64, _ map[string]string) { m.gauges[n] = v }

func newSvc() (*TicketService, *fakeRepo, *fakeCache, *fakeBus, *fakeMetrics) {
	r, c, b, m := newFakeRepo(), newFakeCache(), &fakeBus{}, newFakeMetrics()
	return NewTicketService(r, c, b, m), r, c, b, m
}

func sampleTicket(id string) *Ticket {
	now := time.Now()
	return &Ticket{
		ID: id, Number: "100" + id, Title: "Help", Description: "broken",
		Priority: PriorityNormal, Status: StatusOpen, QueueID: "q1",
		CustomerID: "cust1", CreatedAt: now, UpdatedAt: now,
	}
}

func assertCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s error, got nil", want)
	}
	st, ok := status.FromError(err)
	if !ok || st.Code() != want {
		t.Fatalf("expected code %s, got %v", want, err)
	}
}

func TestCreateTicketHappyPath(t *testing.T) {
	s, r, c, b, m := newSvc()
	resp, err := s.CreateTicket(context.Background(), &CreateTicketRequest{
		Title: "T", Description: "D", Priority: PriorityHigh, QueueId: "q9", CustomerId: "c1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Ticket == nil || resp.Ticket.Title != "T" || resp.Ticket.Status != StatusOpen ||
		resp.Ticket.QueueId != "q9" || !strings.HasPrefix(resp.Ticket.Id, "TKT-") {
		t.Fatalf("bad response: %+v", resp.Ticket)
	}
	if r.created == nil || r.created.Priority != PriorityHigh {
		t.Fatalf("repo did not receive ticket: %+v", r.created)
	}
	if len(b.published) != 1 || b.published[0].Type != "ticket.created" ||
		b.published[0].Data["ticket_id"] != resp.Ticket.Id || b.published[0].Source != "ticket-service" {
		t.Fatalf("event not published: %+v", b.published)
	}
	if len(c.invalidated) != 1 || c.invalidated[0] != "tickets:*" {
		t.Fatalf("cache not invalidated: %v", c.invalidated)
	}
	if m.counters["ticket.created"] != 1 {
		t.Fatalf("missing created counter: %+v", m.counters)
	}
	if _, ok := m.durations["ticket.create.duration"]; !ok {
		t.Fatalf("missing create duration: %+v", m.durations)
	}
}

func TestCreateTicketValidation(t *testing.T) {
	for _, req := range []*CreateTicketRequest{
		{Description: "D", QueueId: "q"},
		{Title: "T", QueueId: "q"},
		{Title: "T", Description: "D"},
	} {
		s, _, _, b, m := newSvc()
		_, err := s.CreateTicket(context.Background(), req)
		assertCode(t, err, codes.InvalidArgument)
		if len(b.published) != 0 || m.counters["ticket.create.validation_error"] != 1 {
			t.Fatalf("validation path should not publish/metric wrong: %v %v", b.published, m.counters)
		}
	}
}

func TestCreateTicketRepoErrorAndCacheEventFailuresAreNonFatal(t *testing.T) {
	s, r, c, b, _ := newSvc()
	r.create = errors.New("db down")
	_, err := s.CreateTicket(context.Background(), &CreateTicketRequest{Title: "T", Description: "D", QueueId: "q"})
	assertCode(t, err, codes.Internal)

	s, _, c, b, _ = newSvc()
	c.invErr, b.pubErr = errors.New("cache"), errors.New("bus")
	resp, err := s.CreateTicket(context.Background(), &CreateTicketRequest{Title: "T", Description: "D", QueueId: "q"})
	if err != nil || resp.Ticket == nil {
		t.Fatalf("cache/event failures must not fail creation: %v %+v", err, resp)
	}
}

func TestGetTicketCacheHitMissAndErrors(t *testing.T) {
	ctx := context.Background()
	s, r, c, _, _ := newSvc()
	r.seed(sampleTicket("1"))

	// Miss -> repo, then cached.
	resp, err := s.GetTicket(ctx, &GetTicketRequest{Id: "1"})
	if err != nil || resp.Ticket.Title != "Help" {
		t.Fatalf("miss: %v %+v", err, resp)
	}
	if _, ok := c.store["ticket:1"]; !ok {
		t.Fatal("result was not cached")
	}
	// Hit -> poison repo so a hit proves cache use.
	r.getErr = errors.New("must not be called")
	resp, err = s.GetTicket(ctx, &GetTicketRequest{Id: "1"})
	if err != nil || resp.Ticket.Number != "1001" {
		t.Fatalf("hit: %v %+v", err, resp)
	}

	// Corrupt cache entry falls through to repo.
	c.store["ticket:1"] = []byte("{not json")
	r.getErr = nil
	if _, err := s.GetTicket(ctx, &GetTicketRequest{Id: "1"}); err != nil {
		t.Fatalf("corrupt cache should fall through: %v", err)
	}
	// Cache Get error falls through.
	c.getErr = errors.New("redis down")
	if _, err := s.GetTicket(ctx, &GetTicketRequest{Id: "1"}); err != nil {
		t.Fatalf("cache error should fall through: %v", err)
	}
	c.getErr = nil
	// Cache Set error is non-fatal.
	c.setErr = errors.New("read-only")
	if _, err := s.GetTicket(ctx, &GetTicketRequest{Id: "1"}); err != nil {
		t.Fatalf("cache set failure must not fail get: %v", err)
	}
	// Missing ticket -> NotFound.
	_, err = s.GetTicket(ctx, &GetTicketRequest{Id: "nope"})
	assertCode(t, err, codes.NotFound)
}

func TestUpdateTicket(t *testing.T) {
	ctx := context.Background()
	s, r, c, b, _ := newSvc()
	r.seed(sampleTicket("2"))
	c.store["ticket:2"] = []byte(`{"id":"2"}`)

	resp, err := s.UpdateTicket(ctx, &UpdateTicketRequest{Id: "2", Title: "New", Status: StatusInProgress})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Ticket.Title != "New" || resp.Ticket.Status != StatusInProgress ||
		resp.Ticket.Description != "broken" || resp.Ticket.Priority != PriorityNormal {
		t.Fatalf("partial update wrong: %+v", resp.Ticket)
	}
	if len(c.deleted) != 1 || len(c.invalidated) != 1 {
		t.Fatalf("expected cache eviction+invalidation: %v %v", c.deleted, c.invalidated)
	}
	if len(b.published) != 1 {
		t.Fatalf("expected updated event: %+v", b.published)
	}
	changes, _ := b.published[0].Data["changes"].(map[string]interface{})
	if _, ok := changes["title"]; !ok {
		t.Fatalf("changes should include title: %v", changes)
	}
	if _, ok := changes["description"]; ok {
		t.Fatalf("unchanged description must not appear in changes: %v", changes)
	}
	if b.published[0].Data["previous_state"] == nil || b.published[0].Data["current_state"] == nil {
		t.Fatal("event must carry previous/current state")
	}
	// Empty update only bumps UpdatedAt.
	resp, err = s.UpdateTicket(ctx, &UpdateTicketRequest{Id: "2"})
	if err != nil || resp.Ticket.Title != "New" {
		t.Fatalf("no-op update: %v %+v", err, resp)
	}
	// Cache delete/invalidate and publish failures are non-fatal.
	c.delErr, c.invErr, b.pubErr = errors.New("x"), errors.New("x"), errors.New("x")
	if _, err := s.UpdateTicket(ctx, &UpdateTicketRequest{Id: "2", Priority: PriorityUrgent}); err != nil {
		t.Fatalf("aux failures must not fail update: %v", err)
	}
	c.delErr, c.invErr, b.pubErr = nil, nil, nil
	// Missing ticket.
	_, err = s.UpdateTicket(ctx, &UpdateTicketRequest{Id: "ghost"})
	assertCode(t, err, codes.NotFound)
	// Repo update failure.
	r.update = errors.New("db")
	_, err = s.UpdateTicket(ctx, &UpdateTicketRequest{Id: "2", Title: "X"})
	assertCode(t, err, codes.Internal)
}

func TestListTicketsCacheAndErrors(t *testing.T) {
	ctx := context.Background()
	s, r, c, _, _ := newSvc()
	r.seed(sampleTicket("a"))
	r.seed(sampleTicket("b"))

	resp, err := s.ListTickets(ctx, &ListTicketsRequest{Status: StatusOpen, Limit: 10, Offset: 0})
	if err != nil || resp.Total != 2 || len(resp.Tickets) != 2 {
		t.Fatalf("list miss: %v %+v", err, resp)
	}
	if _, ok := c.store["tickets:list:"]; !ok && len(c.store) != 1 {
		t.Fatalf("list result not cached: %v", c.store)
	}
	// Second call served from cache even when repo fails.
	r.list = errors.New("db")
	resp, err = s.ListTickets(ctx, &ListTicketsRequest{Status: StatusOpen, Limit: 10, Offset: 0})
	if err != nil || resp.Total != 2 {
		t.Fatalf("list hit: %v %+v", err, resp)
	}
	// Different filter is a miss and surfaces repo error.
	_, err = s.ListTickets(ctx, &ListTicketsRequest{Status: StatusClosed})
	assertCode(t, err, codes.Internal)
	// Cache failures non-fatal.
	r.list, c.setErr = nil, errors.New("ro")
	if _, err := s.ListTickets(ctx, &ListTicketsRequest{Status: StatusPending}); err != nil {
		t.Fatalf("cache set failure must not fail list: %v", err)
	}
	// Corrupt cache entry falls through.
	for k := range c.store {
		c.store[k] = []byte("bogus")
	}
	if _, err := s.ListTickets(ctx, &ListTicketsRequest{Status: StatusOpen, Limit: 10}); err != nil {
		t.Fatalf("corrupt list cache should fall through: %v", err)
	}
}

func TestSearchTickets(t *testing.T) {
	s, r, _, _, _ := newSvc()
	r.seed(sampleTicket("s1"))
	resp, err := s.SearchTickets(context.Background(), &SearchTicketsRequest{Query: "help"})
	if err != nil || resp.Total != 1 || len(resp.Tickets) != 1 {
		t.Fatalf("search: %v %+v", err, resp)
	}
	r.search = errors.New("db")
	_, err = s.SearchTickets(context.Background(), &SearchTicketsRequest{Query: "x"})
	assertCode(t, err, codes.Internal)
}

func TestTicketModels(t *testing.T) {
	now := time.Now()
	ticket := &Ticket{
		ID: "1", Number: "N1", Title: "T", Description: "D", Priority: "high",
		Status: "open", QueueID: "q", CustomerID: "c",
		CreatedAt: now, UpdatedAt: now,
		Tags: []string{"a", "b"}, CustomFields: map[string]interface{}{"k": "v"},
		Articles: []Article{{ID: "art"}}, Attachments: []Attachment{{ID: "att"}},
		History: []HistoryItem{{ID: "h"}},
	}
	clone := ticket.Clone()
	clone.Tags[0] = "z"
	clone.CustomFields["k"] = "changed"
	clone.Articles[0].ID = "other"
	if ticket.Tags[0] != "a" || ticket.CustomFields["k"] != "v" || ticket.Articles[0].ID != "art" {
		t.Fatal("Clone must deep-copy slices/maps/relationships")
	}
	// Nil-slice clone stays nil.
	if (&Ticket{}).Clone().Tags != nil {
		t.Fatal("nil Tags should stay nil")
	}
	p := ticket.ToProto()
	if p.Id != "1" || p.CreatedAt != now.Unix() || len(p.Tags) != 2 {
		t.Fatalf("ToProto: %+v", p)
	}
	assigned, resolved, due := "agent-7", now.Add(time.Hour), now.Add(2*time.Hour)
	ticket.AssignedTo, ticket.ResolvedAt, ticket.DueAt = &assigned, &resolved, &due
	p = ticket.ToProto()
	if p.AssignedTo != "agent-7" || p.ResolvedAt != resolved.Unix() || p.DueAt != due.Unix() {
		t.Fatalf("ToProto optional fields: %+v", p)
	}
	closed, first := now.Add(3*time.Hour), now.Add(4*time.Hour)
	ticket.ClosedAt, ticket.FirstResponseAt = &closed, &first
	p = ticket.ToProto()
	if p.ClosedAt != closed.Unix() || p.FirstResponseAt != first.Unix() {
		t.Fatalf("ToProto optional times: %+v", p)
	}
	// Hash is deterministic and field-sensitive.
	f1 := &ListFilter{Status: "open", Limit: 5}
	f2 := &ListFilter{Status: "open", Limit: 5}
	f3 := &ListFilter{Status: "closed", Limit: 5}
	if f1.Hash() != f2.Hash() || f1.Hash() == f3.Hash() || f1.Hash() == "" {
		t.Fatal("Hash must be deterministic and field-sensitive")
	}
	if len(f1.Hash()) != 64 {
		t.Fatalf("Hash must be sha256 hex: %q", f1.Hash())
	}
}

func TestHelpersAndStubs(t *testing.T) {
	if protoCount(-1) != 0 || protoCount(42) != 42 || protoCount(1<<31) != 1<<31-1 {
		t.Fatal("protoCount must clamp")
	}
	if grpcStatusCode(nil) != "OK" ||
		grpcStatusCode(status.Error(codes.NotFound, "x")) != "NotFound" ||
		grpcStatusCode(errors.New("plain")) != "UNKNOWN" {
		t.Fatal("grpcStatusCode mapping wrong")
	}
	s, _, _, _, _ := newSvc()
	old, newT := sampleTicket("1"), sampleTicket("1")
	newT.Title, newT.Description, newT.Priority, newT.Status = "T2", "D2", "urgent", "closed"
	changes := s.detectChanges(old, newT)
	if len(changes) != 4 {
		t.Fatalf("expected 4 changes: %v", changes)
	}
	if len(s.detectChanges(old, sampleTicket("1"))) != 0 {
		t.Fatal("identical tickets must have no changes")
	}
	resp := s.buildListResponse([]*Ticket{sampleTicket("x")})
	if resp.Total != 1 || len(resp.Tickets) != 1 {
		t.Fatalf("buildListResponse: %+v", resp)
	}
	if s.validateCreateRequest(&CreateTicketRequest{Title: "T", Description: "D", QueueId: "q"}) != nil {
		t.Fatal("valid create request rejected")
	}
	if got := s.ticketsToProto(nil); len(got) != 0 {
		t.Fatalf("nil slice -> empty proto slice, got %v", got)
	}
	// Unimplemented stubs return nil,nil (forward compat).
	var u UnimplementedTicketServiceServer
	ctx := context.Background()
	if r, err := u.CreateTicket(ctx, nil); r != nil || err != nil {
		t.Fatal("stub CreateTicket")
	}
	if r, err := u.GetTicket(ctx, nil); r != nil || err != nil {
		t.Fatal("stub GetTicket")
	}
	if r, err := u.UpdateTicket(ctx, nil); r != nil || err != nil {
		t.Fatal("stub UpdateTicket")
	}
	if r, err := u.DeleteTicket(ctx, nil); r != nil || err != nil {
		t.Fatal("stub DeleteTicket")
	}
	if r, err := u.ListTickets(ctx, nil); r != nil || err != nil {
		t.Fatal("stub ListTickets")
	}
	if r, err := u.SearchTickets(ctx, nil); r != nil || err != nil {
		t.Fatal("stub SearchTickets")
	}
	RegisterTicketServiceServer(nil, u) // stub no-op, must not panic
	// ID generators produce distinct, prefixed values.
	if id := generateTicketID(); !strings.HasPrefix(id, "TKT-") {
		t.Fatalf("ticket id prefix: %s", id)
	}
	if id := generateEventID(); !strings.HasPrefix(id, "EVT-") {
		t.Fatalf("event id prefix: %s", id)
	}
	// EventBus Subscribe stores handlers; Metrics SetGauge records.
	_, _, _, bus, m := newSvc()
	h := func(context.Context, Event) error { return nil }
	if err := bus.Subscribe(ctx, "ticket.created", h); err != nil || bus.subs["ticket.created"] == nil {
		t.Fatal("Subscribe must store handler")
	}
	m.SetGauge("g", 1.5, nil)
	if m.gauges["g"] != 1.5 {
		t.Fatal("SetGauge")
	}
	// JSON round-trip of a ticket through cache exercises struct tags.
	data, err := json.Marshal(sampleTicket("j"))
	if err != nil || !strings.Contains(string(data), `"queue_id":"q1"`) {
		t.Fatalf("marshal: %v %s", err, data)
	}
}

func TestUnaryInterceptor(t *testing.T) {
	s, _, _, _, m := newSvc()
	ctx := context.Background()
	info := &struct{ FullMethod string }{}
	_ = info
	// Build a real UnaryServerInfo via reflection-free construction.
	// grpc.UnaryServerInfo fields are exported.
	si := &grpc.UnaryServerInfo{FullMethod: "/ticket.TicketService/GetTicket"}
	handler := func(_ context.Context, _ interface{}) (interface{}, error) {
		return "ok", nil
	}
	resp, err := s.unaryInterceptor(ctx, nil, si, handler)
	if err != nil || resp != "ok" {
		t.Fatalf("interceptor pass-through: %v %v", err, resp)
	}
	if _, ok := m.durations["grpc.request.duration"]; !ok {
		t.Fatal("interceptor must record duration")
	}
	// Error path increments counter and logs, returns original error.
	boom := errors.New("boom")
	resp, err = s.unaryInterceptor(ctx, nil, si, func(_ context.Context, _ interface{}) (interface{}, error) {
		return nil, boom
	})
	if resp != nil || !errors.Is(err, boom) || m.counters["grpc.request.error"] != 1 {
		t.Fatalf("interceptor error path: %v %v %v", resp, err, m.counters)
	}
	_ = fmt.Sprint()
}
