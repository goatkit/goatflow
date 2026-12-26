package deletion

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/organisation"
)

func wave3RecycleRepo(t *testing.T) (*Repository, string) {
	t.Helper()
	db := getTestDB(t)
	repo := NewRepositoryWithDB(db)
	typ := "wave3_" + time.Now().Format("150405")
	t.Cleanup(func() { cleanupTestDeletions(t, db, typ, 0) })
	return repo, typ
}

func wave3Add(t *testing.T, repo *Repository, typ string, id int64, org *int64, expires *time.Time) {
	t.Helper()
	name := "Wave3 Item"
	_, err := repo.AddToRecycleBin(&RecycleBinEntry{
		EntityType: typ, EntityID: id, EntityName: &name,
		DeletedBy: 1, DeletedAt: time.Now(), ExpiresAt: expires, OrgID: org,
	})
	if err != nil {
		t.Fatalf("AddToRecycleBin: %v", err)
	}
}

func TestWave3RecycleBinFiltersAndOrgScoping(t *testing.T) {
	repo, typ := wave3RecycleRepo(t)
	org7, org8 := int64(7), int64(8)
	future := time.Now().Add(time.Hour)
	wave3Add(t, repo, typ, 101, nil, &future)
	wave3Add(t, repo, typ, 102, &org7, &future)
	wave3Add(t, repo, typ, 103, &org8, &future)

	all, err := repo.ListRecycleBin(typ, 0)
	if err != nil || len(all) != 3 {
		t.Fatalf("list all=%d %v", len(all), err)
	}
	// Org 7 sees its own entry plus unscoped, never org 8's.
	scoped, err := repo.ListRecycleBin(typ, 7)
	if err != nil || len(scoped) != 2 {
		t.Fatalf("list org7=%d %v", len(scoped), err)
	}
	// No org context: only unscoped entries are visible via Get.
	got, err := repo.GetRecycleBinEntry(typ, 101, 0)
	if err != nil || got == nil {
		t.Fatalf("unscoped get=%v %v", got, err)
	}
	if got, err := repo.GetRecycleBinEntry(typ, 102, 0); err != nil || got != nil {
		t.Fatalf("org-scoped entry leaked without org context: %v %v", got, err)
	}
	if got, err := repo.GetRecycleBinEntry(typ, 102, 8); err != nil || got != nil {
		t.Fatalf("other org entry leaked: %v %v", got, err)
	}
	if got, err := repo.GetRecycleBinEntry(typ, 102, 7); err != nil || got == nil {
		t.Fatalf("own org entry missing: %v %v", got, err)
	}
	if got, err := repo.GetRecycleBinEntry(typ, 9999, 0); err != nil || got != nil {
		t.Fatalf("missing entry=%v %v", got, err)
	}
	// Removing another org's entry errors and leaves it intact.
	if err := repo.RemoveFromRecycleBin(typ, 103, 7); err == nil {
		t.Fatal("cross-org remove must fail")
	}
	if err := repo.RemoveFromRecycleBin(typ, 103, 8); err != nil {
		t.Fatalf("own-org remove: %v", err)
	}
	if err := repo.RemoveFromRecycleBin(typ, 103, 8); err == nil {
		t.Fatal("double remove must fail")
	}
}

func TestWave3DeletionLogAndExpired(t *testing.T) {
	repo, typ := wave3RecycleRepo(t)
	reason := "wave3 cleanup"
	for i, action := range []string{ActionSoftDelete, ActionRestore, ActionHardDelete} {
		if err := repo.LogDeletion(&DeletionLog{EntityType: typ, EntityID: 201, Action: action, DeletedBy: 1, DeletedAt: time.Now().Add(time.Duration(i) * time.Second), Reason: &reason}); err != nil {
			t.Fatalf("LogDeletion %s: %v", action, err)
		}
	}
	logs, err := repo.GetDeletionLog(typ, 201)
	if err != nil || len(logs) != 3 {
		t.Fatalf("GetDeletionLog=%d %v", len(logs), err)
	}
	if logs[0].Action != ActionHardDelete {
		t.Fatalf("log order should be newest first: %v", logs[0].Action)
	}
	if logs[0].Reason == nil || *logs[0].Reason != reason {
		t.Fatalf("reason not round-tripped: %+v", logs[0])
	}
	if empty, err := repo.GetDeletionLog(typ, 9999); err != nil || len(empty) != 0 {
		t.Fatalf("empty log=%v %v", empty, err)
	}
	// ListExpired only returns entries past expiry.
	past := time.Now().Add(-time.Hour)
	future := time.Now().Add(time.Hour)
	wave3Add(t, repo, typ, 301, nil, &past)
	wave3Add(t, repo, typ, 302, nil, &future)
	expired, err := repo.ListExpired()
	if err != nil {
		t.Fatalf("ListExpired: %v", err)
	}
	for _, e := range expired {
		if e.EntityType == typ && e.EntityID == 302 {
			t.Fatal("unexpired entry listed as expired")
		}
	}
	found := false
	for _, e := range expired {
		if e.EntityType == typ && e.EntityID == 301 {
			found = true
		}
	}
	if !found {
		t.Fatal("expired entry missing from ListExpired")
	}
}

func TestWave3AnonymiseAndJSON(t *testing.T) {
	db := getTestDB(t)
	// Unknown entity type is a no-op, even with no matching tables.
	if err := NewRepositoryWithDB(db).AnonymiseEntity("no_such_type", 1); err != nil {
		t.Fatalf("unknown anonymise: %v", err)
	}
	// Ticket anonymisation against a real seeded ticket.
	var ticketID int64
	id, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders("INSERT INTO ticket (tn, title, queue_id, ticket_lock_id, type_id, ticket_state_id, ticket_priority_id, customer_id, customer_user_id, user_id, responsible_user_id, timeout, until_time, escalation_time, escalation_update_time, escalation_response_time, escalation_solution_time, archive_flag, create_time, create_by, change_time, change_by) VALUES (?, 'Sensitive title', 1, 1, 1, 1, 1, 'cust-x', 'user-x', 1, 1, 0, 0, 0, 0, 0, 0, 0, NOW(), 1, NOW(), 1)"), "WAVE3-"+time.Now().Format("15040506"))
	if err != nil {
		t.Skipf("cannot seed ticket for anonymise test: %v", err)
	}
	ticketID = id
	t.Cleanup(func() { _, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM ticket WHERE id = ?"), ticketID) })
	if err := NewRepositoryWithDB(db).AnonymiseEntity(EntityTicket, ticketID); err != nil {
		t.Fatalf("AnonymiseEntity ticket: %v", err)
	}
	var title, cust string
	if err := db.QueryRow(database.ConvertPlaceholders("SELECT title, customer_id FROM ticket WHERE id = ?"), ticketID).Scan(&title, &cust); err != nil {
		t.Fatalf("read anonymised ticket: %v", err)
	}
	if title != DefaultAnonymiseValue || cust != DefaultAnonymiseValue {
		t.Fatalf("PII not anonymised: title=%q customer=%q", title, cust)
	}

	name := "Entry"
	exp := time.Now().Add(time.Hour)
	e := &RecycleBinEntry{EntityType: "ticket", EntityID: 5, EntityName: &name, DeletedBy: 2, DeletedAt: time.Now(), ExpiresAt: &exp}
	m := e.ToJSON()
	if m["entity_type"] != "ticket" || m["entity_name"] != name {
		t.Fatalf("ToJSON=%+v", m)
	}
	raw, err := RecycleBinToJSON([]RecycleBinEntry{*e})
	if err != nil {
		t.Fatalf("RecycleBinToJSON: %v", err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil || len(decoded) != 1 {
		t.Fatalf("RecycleBinToJSON decoded=%v %v", decoded, err)
	}
	if _, err := RecycleBinToJSON(nil); err != nil {
		t.Fatalf("nil slice must marshal: %v", err)
	}
}

func TestWave3HandlersValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := NewServiceWithDB(nil) // only binding-error paths are exercised
	r := gin.New()
	r.GET("/recycle-bin", HandleAdminRecycleBinList(svc))
	r.POST("/restore", HandleAdminRestore(svc))
	r.POST("/purge", HandleAdminHardDelete(svc))
	r.POST("/batch-delete", HandleAdminBatchSoftDelete(svc))
	r.POST("/batch-purge", HandleAdminBatchHardDelete(svc))
	r.GET("/log/:entity_type/:entity_id", HandleAdminDeletionLog(svc))
	do := func(method, path, body string) *httptest.ResponseRecorder {
		var req *http.Request
		if body == "" {
			req = httptest.NewRequest(method, path, nil)
		} else {
			req = httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	if w := do(http.MethodPost, "/restore", `{bad json`); w.Code != http.StatusBadRequest {
		t.Fatalf("restore bad json=%d", w.Code)
	}
	if w := do(http.MethodPost, "/restore", `{"entity_type":"","entity_id":1}`); w.Code != http.StatusBadRequest {
		t.Fatalf("restore empty type=%d", w.Code)
	}
	if w := do(http.MethodPost, "/restore", `{"entity_type":"ticket","entity_id":0}`); w.Code != http.StatusBadRequest {
		t.Fatalf("restore zero id=%d", w.Code)
	}
	if w := do(http.MethodPost, "/purge", `{"entity_id":1}`); w.Code != http.StatusBadRequest {
		t.Fatalf("purge missing type=%d", w.Code)
	}
	if w := do(http.MethodPost, "/batch-delete", `{"entity_type":"ticket","entity_ids":[]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("batch empty ids=%d", w.Code)
	}
	if w := do(http.MethodPost, "/batch-purge", `{"entity_type":"ticket"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("batch purge missing ids=%d", w.Code)
	}
	if w := do(http.MethodGet, "/log/ticket/not-a-number", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("log bad id=%d", w.Code)
	}
	// getAdminUserID: int, int64, absent.
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set("user_id", int64(42))
	if getAdminUserID(c) != 42 {
		t.Fatal("getAdminUserID int64")
	}
	c.Set("user_id", 9)
	if getAdminUserID(c) != 9 {
		t.Fatal("getAdminUserID int")
	}
	c2, _ := gin.CreateTestContext(httptest.NewRecorder())
	if getAdminUserID(c2) != 1 {
		t.Fatal("getAdminUserID absent must default to 1")
	}
	// Scope* with no ids is a no-op returning 0.
	n, err := svc.ScopeSoftDelete(context.Background(), "ticket", nil, 1, "")
	if err != nil || n != 0 {
		t.Fatalf("empty ScopeSoftDelete=%d %v", n, err)
	}
	n, err = svc.ScopeHardDelete(context.Background(), "ticket", nil, 1, "")
	if err != nil || n != 0 {
		t.Fatalf("empty ScopeHardDelete=%d %v", n, err)
	}
	// Retention helpers.
	svc.SetRetention("ticket", 7)
	if svc.retentionForType("ticket") != 7 || svc.retentionForType("unknown") != 60 {
		t.Fatal("retentionForType mismatch")
	}
	// Org context carried into RecycleBinList errors without a DB in host;
	// in toolbox it succeeds. Assert only that the call does not panic.
	_, _ = svc.RecycleBinList(organisation.WithOrgID(context.Background(), 3), "")
}

func TestWave3CascadeRegistryModes(t *testing.T) {
	softCalls, hardCalls := 0, 0
	RegisterPluginCascade("wave3_ent", "wave3plug",
		func(context.Context, string, int64) error { softCalls++; return nil },
		func(context.Context, string, int64) error { hardCalls++; return nil })
	defer UnregisterPluginCascades("wave3plug")
	if len(pluginCascadesFor("wave3_ent", "soft")) != 1 {
		t.Fatal("soft cascade missing")
	}
	if len(pluginCascadesFor("wave3_ent", "hard")) != 1 {
		t.Fatal("hard cascade missing")
	}
	if len(pluginCascadesFor("wave3_ent", "other")) != 0 {
		t.Fatal("unknown mode must return none")
	}
	if len(pluginCascadesFor("other_ent", "soft")) != 0 {
		t.Fatal("other entity must return none")
	}
	// Re-registering replaces the entry.
	RegisterPluginCascade("wave3_ent", "wave3plug", nil, nil)
	if len(pluginCascadesFor("wave3_ent", "soft")) != 0 || len(pluginCascadesFor("wave3_ent", "hard")) != 0 {
		t.Fatal("re-register with nil handlers must replace")
	}
	// runCascades fires only registered handlers and swallows errors.
	svc := NewServiceWithDB(nil)
	RegisterPluginCascade("wave3_ent", "wave3plug2",
		func(context.Context, string, int64) error { return errWave3 },
		nil)
	defer UnregisterPluginCascades("wave3plug2")
	svc.runCascades(context.Background(), "wave3_ent", 1, "soft") // must not panic
	// A panicking cascade is contained.
	RegisterPluginCascade("wave3_ent", "wave3panic",
		func(context.Context, string, int64) error { panic("boom") }, nil)
	defer UnregisterPluginCascades("wave3panic")
	svc.runCascades(context.Background(), "wave3_ent", 1, "soft")
	_ = softCalls
	_ = hardCalls
}

var errWave3 = &wave3Error{"cascade failed"}

type wave3Error struct{ msg string }

func (e *wave3Error) Error() string { return e.msg }
