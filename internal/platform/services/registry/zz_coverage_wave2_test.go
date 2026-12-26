package registry

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type wave2FakeService struct {
	id       string
	typ      ServiceType
	prov     ServiceProvider
	cfg      *ServiceConfig
	connectE error
	discE    error
	healthE  error
	health   *ServiceHealth
	connected bool
	disconnected bool
}

func (f *wave2FakeService) Connect(ctx context.Context) error {
	if f.connectE != nil {
		return f.connectE
	}
	f.connected = true
	return nil
}
func (f *wave2FakeService) Disconnect(ctx context.Context) error {
	f.disconnected = true
	return f.discE
}
func (f *wave2FakeService) Ping(ctx context.Context) error { return nil }
func (f *wave2FakeService) Health(ctx context.Context) (*ServiceHealth, error) {
	if f.healthE != nil {
		return nil, f.healthE
	}
	if f.health != nil {
		return f.health, nil
	}
	return &ServiceHealth{ServiceID: f.id, Status: StatusHealthy, LastChecked: time.Now()}, nil
}
func (f *wave2FakeService) Metrics(ctx context.Context) (*ServiceMetrics, error) {
	return &ServiceMetrics{ServiceID: f.id}, nil
}
func (f *wave2FakeService) GetConfig() *ServiceConfig    { return f.cfg }
func (f *wave2FakeService) UpdateConfig(c *ServiceConfig) error {
	f.cfg = c
	return nil
}
func (f *wave2FakeService) Type() ServiceType         { return f.typ }
func (f *wave2FakeService) Provider() ServiceProvider { return f.prov }
func (f *wave2FakeService) ID() string                { return f.id }

type wave2FakeFactory struct {
	make func(*ServiceConfig) (ServiceInterface, error)
	err  error
}

func (f *wave2FakeFactory) CreateService(c *ServiceConfig) (ServiceInterface, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.make != nil {
		return f.make(c)
	}
	return &wave2FakeService{id: c.ID, typ: c.Type, prov: c.Provider, cfg: c}, nil
}
func (f *wave2FakeFactory) SupportedProviders() []ServiceProvider { return []ServiceProvider{ProviderPostgres} }

func wave2Register(t *testing.T, r *ServiceRegistry, typ ServiceType, factory ServiceFactory) {
	t.Helper()
	if err := r.RegisterFactory(typ, factory); err != nil {
		t.Fatal(err)
	}
}

func wave2Config(id string, typ ServiceType) *ServiceConfig {
	return &ServiceConfig{ID: id, Name: id, Type: typ, Provider: ProviderPostgres}
}

func TestWave2RegisterFactoryDuplicate(t *testing.T) {
	r := NewServiceRegistry()
	defer r.Shutdown(context.Background())
	wave2Register(t, r, ServiceTypeDatabase, &wave2FakeFactory{})
	if err := r.RegisterFactory(ServiceTypeDatabase, &wave2FakeFactory{}); err == nil ||
		!strings.Contains(err.Error(), "already registered") {
		t.Fatalf("duplicate factory err=%v", err)
	}
}

func TestWave2RegisterServiceErrors(t *testing.T) {
	r := NewServiceRegistry()
	defer r.Shutdown(context.Background())

	// No factory for the type.
	if err := r.RegisterService(wave2Config("a", ServiceTypeDatabase)); err == nil ||
		!strings.Contains(err.Error(), "no factory") {
		t.Fatalf("missing factory err=%v", err)
	}
	// Factory fails.
	wave2Register(t, r, ServiceTypeDatabase, &wave2FakeFactory{err: errors.New("boom")})
	if err := r.RegisterService(wave2Config("a", ServiceTypeDatabase)); err == nil ||
		!strings.Contains(err.Error(), "failed to create service a") {
		t.Fatalf("factory error err=%v", err)
	}
}

func TestWave2RegisterServiceConnectFailureStillRegisters(t *testing.T) {
	r := NewServiceRegistry()
	defer r.Shutdown(context.Background())
	wave2Register(t, r, ServiceTypeDatabase, &wave2FakeFactory{
		make: func(c *ServiceConfig) (ServiceInterface, error) {
			return &wave2FakeService{id: c.ID, typ: c.Type, connectE: errors.New("down")}, nil
		},
	})
	if err := r.RegisterService(wave2Config("svc", ServiceTypeDatabase)); err != nil {
		t.Fatalf("connect failure must not fail registration: %v", err)
	}
	got, err := r.GetService("svc")
	if err != nil || got.ID() != "svc" {
		t.Fatalf("GetService=%v err=%v", got, err)
	}
	if _, err := r.GetService("nope"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing GetService err=%v", err)
	}
	// Duplicate registration rejected.
	if err := r.RegisterService(wave2Config("svc", ServiceTypeDatabase)); err == nil {
		t.Fatal("duplicate service accepted")
	}
}

func TestWave2GetServicesByTypeAndUnregister(t *testing.T) {
	r := NewServiceRegistry()
	defer r.Shutdown(context.Background())
	wave2Register(t, r, ServiceTypeDatabase, &wave2FakeFactory{})
	wave2Register(t, r, ServiceTypeCache, &wave2FakeFactory{})
	_ = r.RegisterService(wave2Config("db1", ServiceTypeDatabase))
	_ = r.RegisterService(wave2Config("db2", ServiceTypeDatabase))
	_ = r.RegisterService(wave2Config("c1", ServiceTypeCache))
	if got := r.GetServicesByType(ServiceTypeDatabase); len(got) != 2 {
		t.Fatalf("by type db=%d", len(got))
	}
	if got := r.GetServicesByType(ServiceTypeQueue); len(got) != 0 {
		t.Fatalf("by type queue=%d", len(got))
	}
	if err := r.UnregisterService("missing"); err == nil {
		t.Fatal("unregister missing accepted")
	}
	if err := r.UnregisterService("db1"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.GetService("db1"); err == nil {
		t.Fatal("unregistered service still present")
	}
}

func TestWave2UnregisterDisconnectErrorReported(t *testing.T) {
	r := NewServiceRegistry()
	defer r.Shutdown(context.Background())
	wave2Register(t, r, ServiceTypeDatabase, &wave2FakeFactory{
		make: func(c *ServiceConfig) (ServiceInterface, error) {
			return &wave2FakeService{id: c.ID, typ: c.Type, discE: errors.New("hangup")}, nil
		},
	})
	_ = r.RegisterService(wave2Config("svc", ServiceTypeDatabase))
	if err := r.UnregisterService("svc"); err != nil {
		t.Fatalf("unregister must succeed despite disconnect error: %v", err)
	}
	select {
	case ev := <-r.ErrorEvents():
		if !strings.Contains(ev.Error(), "hangup") {
			t.Fatalf("error event=%v", ev)
		}
	default:
		t.Fatal("expected disconnect error event")
	}
}

func TestWave2BindingsAndBoundServicePriority(t *testing.T) {
	r := NewServiceRegistry()
	defer r.Shutdown(context.Background())
	wave2Register(t, r, ServiceTypeDatabase, &wave2FakeFactory{})
	_ = r.RegisterService(wave2Config("low", ServiceTypeDatabase))
	_ = r.RegisterService(wave2Config("high", ServiceTypeDatabase))

	if err := r.CreateBinding(&ServiceBinding{AppID: "app", ServiceID: "ghost", Purpose: "primary"}); err == nil {
		t.Fatal("binding to missing service accepted")
	}
	b1 := &ServiceBinding{AppID: "app", ServiceID: "low", Purpose: "primary", Priority: 1}
	b2 := &ServiceBinding{AppID: "app", ServiceID: "high", Purpose: "primary", Priority: 10}
	b3 := &ServiceBinding{AppID: "app", ServiceID: "low", Purpose: "replica", Priority: 99}
	for _, b := range []*ServiceBinding{b1, b2, b3} {
		if err := r.CreateBinding(b); err != nil {
			t.Fatal(err)
		}
	}
	if b1.CreatedAt.IsZero() || b1.UpdatedAt.IsZero() {
		t.Fatal("binding timestamps not stamped")
	}
	if got := r.GetBindings("app"); len(got) != 3 {
		t.Fatalf("bindings=%d", len(got))
	}
	if got := r.GetBindings("other"); len(got) != 0 {
		t.Fatalf("other app bindings=%d", len(got))
	}
	svc, err := r.GetBoundService("app", "primary")
	if err != nil || svc.ID() != "high" {
		t.Fatalf("highest priority bound service=%v err=%v", svc, err)
	}
	if _, err := r.GetBoundService("app", "nope"); err == nil {
		t.Fatal("unbound purpose accepted")
	}
	if _, err := r.GetBoundService("ghost-app", "primary"); err == nil {
		t.Fatal("unbound app accepted")
	}
	// Bound service deleted after binding: error names the service.
	_ = r.UnregisterService("high")
	if _, err := r.GetBoundService("app", "primary"); err == nil ||
		!strings.Contains(err.Error(), "bound service") {
		t.Fatalf("stale binding err=%v", err)
	}
}

func TestWave2StartMigrationValidationAndImmediate(t *testing.T) {
	r := NewServiceRegistry()
	defer r.Shutdown(context.Background())
	wave2Register(t, r, ServiceTypeDatabase, &wave2FakeFactory{})
	_ = r.RegisterService(wave2Config("from", ServiceTypeDatabase))
	_ = r.RegisterService(wave2Config("to", ServiceTypeDatabase))
	if _, err := r.StartMigration("ghost", "to", MigrationImmediate); err == nil ||
		!strings.Contains(err.Error(), "source service") {
		t.Fatalf("missing source err=%v", err)
	}
	if _, err := r.StartMigration("from", "ghost", MigrationImmediate); err == nil ||
		!strings.Contains(err.Error(), "target service") {
		t.Fatalf("missing target err=%v", err)
	}
	_ = r.CreateBinding(&ServiceBinding{AppID: "app", ServiceID: "from", Purpose: "primary"})
	m, err := r.StartMigration("from", "to", MigrationImmediate)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		got, _ := r.GetMigration(m.ID)
		if got.Status == "completed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("migration did not complete: %+v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := r.GetBindings("app")[0]; got.ServiceID != "to" {
		t.Fatalf("binding not rewritten: %s", got.ServiceID)
	}
	if _, err := r.GetMigration("migration-nope"); err == nil {
		t.Fatal("missing migration accepted")
	}
}

func TestWave2StartMigrationUnsupportedStrategyFails(t *testing.T) {
	r := NewServiceRegistry()
	defer r.Shutdown(context.Background())
	wave2Register(t, r, ServiceTypeDatabase, &wave2FakeFactory{})
	_ = r.RegisterService(wave2Config("a", ServiceTypeDatabase))
	_ = r.RegisterService(wave2Config("b", ServiceTypeDatabase))
	m, err := r.StartMigration("a", "b", MigrationStrategy("bogus"))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		got, _ := r.GetMigration(m.ID)
		if got.Status == "failed" {
			if got.Error == "" {
				t.Fatal("failed migration has no error")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("migration stuck: %+v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWave2ShutdownDisconnectsAndReportsErrors(t *testing.T) {
	r := NewServiceRegistry()
	wave2Register(t, r, ServiceTypeDatabase, &wave2FakeFactory{
		make: func(c *ServiceConfig) (ServiceInterface, error) {
			disc := errors.New("bye")
			if c.ID == "ok" {
				disc = nil
			}
			return &wave2FakeService{id: c.ID, typ: c.Type, discE: disc}, nil
		},
	})
	_ = r.RegisterService(wave2Config("ok", ServiceTypeDatabase))
	_ = r.RegisterService(wave2Config("bad", ServiceTypeDatabase))
	if err := r.Shutdown(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "shutdown errors") {
		t.Fatalf("shutdown err=%v", err)
	}
	r2 := NewServiceRegistry()
	wave2Register(t, r2, ServiceTypeDatabase, &wave2FakeFactory{})
	_ = r2.RegisterService(wave2Config("only", ServiceTypeDatabase))
	if err := r2.Shutdown(context.Background()); err != nil {
		t.Fatalf("clean shutdown: %v", err)
	}
	if r2.HealthEvents() == nil || r2.ErrorEvents() == nil {
		t.Fatal("event channels must be non-nil")
	}
}
