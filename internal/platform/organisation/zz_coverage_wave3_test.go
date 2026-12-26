package organisation

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
)

func wave3EmptyRepo(t *testing.T) *Repository {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewRepositoryWithDB(db)
}

func TestWave3Helpers(t *testing.T) {
	for _, ok := range []string{"acme", "acme-corp", "a1", "a"} {
		if !isValidSlug(ok) {
			t.Fatalf("slug %q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "Acme", "1acme", "-acme", "acme-", "acme_corp", "acme corp", "acme."} {
		if isValidSlug(bad) {
			t.Fatalf("slug %q should be invalid", bad)
		}
	}
	if v, ok := toInt(5); !ok || v != 5 {
		t.Fatal("toInt int")
	}
	if v, ok := toInt(int64(7)); !ok || v != 7 {
		t.Fatal("toInt int64")
	}
	if v, ok := toInt(float64(9.9)); !ok || v != 9 {
		t.Fatal("toInt float64")
	}
	if _, ok := toInt("5"); ok {
		t.Fatal("toInt string must fail")
	}
	if _, ok := toInt(nil); ok {
		t.Fatal("toInt nil must fail")
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	if getAdminUserID(c) != 1 {
		t.Fatal("getAdminUserID default")
	}
	c.Set("user_id", "nope")
	if getAdminUserID(c) != 1 {
		t.Fatal("getAdminUserID non-numeric default")
	}
	c.Set("user_id", int64(33))
	if getAdminUserID(c) != 33 {
		t.Fatal("getAdminUserID int64")
	}
	if f := orgAuditFields(&Organisation{Name: "N", Slug: "s", Status: "active"}); f["customer_company_id"] != nil {
		t.Fatalf("nil company must stay nil: %v", f)
	}
	cc := "cust1"
	if f := orgAuditFields(&Organisation{Name: "N", Slug: "s", Status: "active", CustomerCompanyID: &cc}); f["customer_company_id"] != "cust1" {
		t.Fatalf("company field=%v", f)
	}
	uid, login := 4, "cust@example.com"
	if f := memberAuditFields(&UserOrganisation{ID: 1, UserID: &uid, CustomerLogin: &login, Role: "admin", IsDefault: true}); f["user_id"] != 4 || f["customer_login"] != login || f["role"] != "admin" {
		t.Fatalf("memberAuditFields=%v", f)
	}
	if f := memberAuditFields(&UserOrganisation{ID: 2, Role: "member"}); f["user_id"] != nil || f["customer_login"] != nil {
		t.Fatalf("nil member fields must stay nil: %v", f)
	}
	// Context helpers.
	ctx := WithOrgID(t.Context(), 42)
	if OrgIDFromContext(ctx) != 42 || !HasOrgContext(ctx) {
		t.Fatal("org context round-trip")
	}
	if HasOrgContext(t.Context()) || OrgIDFromContext(t.Context()) != 0 {
		t.Fatal("empty context must have no org")
	}
	if (&Organisation{ValidID: 1, Status: StatusActive}).IsActive() != true {
		t.Fatal("active org")
	}
	if (&Organisation{ValidID: 1, Status: StatusSuspended}).IsActive() {
		t.Fatal("suspended org is not active")
	}
}

func TestWave3HandlersValidationWithEmptyDB(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := wave3EmptyRepo(t)
	r := gin.New()
	r.POST("/switch", HandleSwitchOrg(repo))
	r.GET("/orgs", HandleListUserOrgs(repo))
	r.GET("/admin/orgs", HandleAdminListOrgs(repo))
	r.POST("/admin/orgs", HandleAdminCreateOrg(repo))
	r.PUT("/admin/orgs/:id", HandleAdminUpdateOrg(repo))
	r.DELETE("/admin/orgs/:id", HandleAdminDeleteOrg(repo))
	r.GET("/admin/orgs/:id/members", HandleAdminListMembers(repo))
	r.POST("/admin/orgs/:id/members", HandleAdminAddMember(repo))
	r.DELETE("/admin/orgs/:id/members/:member_id", HandleAdminRemoveMember(repo))
	r.GET("/admin/orgs/:id/config", HandleAdminListOrgConfigs(repo))
	r.PUT("/admin/orgs/:id/config", HandleAdminSetOrgConfig(repo))
	r.DELETE("/admin/orgs/:id/config/:name", HandleAdminDeleteOrgConfig(repo))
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
	// Switch: binding, missing org (empty DB -> 404), unauthenticated.
	if w := do(http.MethodPost, "/switch", `{bad`); w.Code != http.StatusBadRequest {
		t.Fatalf("switch bad json=%d", w.Code)
	}
	if w := do(http.MethodPost, "/switch", `{"org_id":0}`); w.Code != http.StatusBadRequest {
		t.Fatalf("switch zero=%d", w.Code)
	}
	if w := do(http.MethodPost, "/switch", `{"org_id":1}`); w.Code != http.StatusNotFound {
		t.Fatalf("switch missing org=%d", w.Code)
	}
	// ListUserOrgs unauthenticated (no user_id in context: gin test request
	// has none, so 401).
	if w := do(http.MethodGet, "/orgs", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("list user orgs unauth=%d", w.Code)
	}
	// Admin list with empty DB: 500 (no table), not a panic.
	if w := do(http.MethodGet, "/admin/orgs", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("admin list=%d", w.Code)
	}
	// Create: validation before any DB use.
	if w := do(http.MethodPost, "/admin/orgs", `{"name":"","slug":"ok"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("create missing name=%d", w.Code)
	}
	if w := do(http.MethodPost, "/admin/orgs", `{"name":"N","slug":"Bad_Slug"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("create bad slug=%d", w.Code)
	}
	if w := do(http.MethodPost, "/admin/orgs", `{bad`); w.Code != http.StatusBadRequest {
		t.Fatalf("create bad json=%d", w.Code)
	}
	// Update/delete/members/config with bad IDs.
	if w := do(http.MethodPut, "/admin/orgs/nope", `{"name":"x"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("update bad id=%d", w.Code)
	}
	if w := do(http.MethodDelete, "/admin/orgs/nope", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("delete bad id=%d", w.Code)
	}
	if w := do(http.MethodDelete, "/admin/orgs/1", ""); w.Code != http.StatusNotFound {
		t.Fatalf("delete missing org=%d", w.Code)
	}
	if w := do(http.MethodGet, "/admin/orgs/nope/members", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("members bad id=%d", w.Code)
	}
	if w := do(http.MethodGet, "/admin/orgs/1/members", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("members empty db=%d", w.Code)
	}
	// AddMember validation.
	if w := do(http.MethodPost, "/admin/orgs/1/members", `{"role":"member"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("add member no identity=%d", w.Code)
	}
	if w := do(http.MethodPost, "/admin/orgs/1/members", `{"user_id":1,"role":"superuser"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("add member bad role=%d", w.Code)
	}
	if w := do(http.MethodPost, "/admin/orgs/nope/members", `{"user_id":1}`); w.Code != http.StatusBadRequest {
		t.Fatalf("add member bad id=%d", w.Code)
	}
	// RemoveMember: bad member id; empty-db remove -> 500.
	if w := do(http.MethodDelete, "/admin/orgs/1/members/nope", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("remove bad id=%d", w.Code)
	}
	if w := do(http.MethodDelete, "/admin/orgs/1/members/9", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("remove empty db=%d", w.Code)
	}
	// Config handlers.
	if w := do(http.MethodPut, "/admin/orgs/1/config", `{"name":"","value":"x"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("set config empty name=%d", w.Code)
	}
	if w := do(http.MethodPut, "/admin/orgs/nope/config", `{"name":"k","value":"v"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("set config bad id=%d", w.Code)
	}
	if w := do(http.MethodGet, "/admin/orgs/1/config", ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("list config empty db=%d", w.Code)
	}
	if w := do(http.MethodDelete, "/admin/orgs/nope/config/k", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("delete config bad id=%d", w.Code)
	}
}

func TestWave3RepositoryErrorPathsEmptyDB(t *testing.T) {
	repo := wave3EmptyRepo(t)
	ctx := t.Context()
	_ = ctx
	if _, err := repo.ListOrgs("", false); err == nil {
		t.Fatal("ListOrgs on missing table must error")
	}
	if _, err := repo.GetOrg(1); err == nil {
		t.Fatal("GetOrg on missing table must error")
	}
	if _, err := repo.GetOrgBySlug("x"); err == nil {
		t.Fatal("GetOrgBySlug on missing table must error")
	}
	if _, err := repo.CreateOrg(&Organisation{Name: "N", Slug: "n", Status: StatusActive, ValidID: 1}, 1); err == nil {
		t.Fatal("CreateOrg on missing table must error")
	}
	if err := repo.UpdateOrg(&Organisation{ID: 1, Name: "N"}, 1); err == nil {
		t.Fatal("UpdateOrg on missing table must error")
	}
	if err := repo.SetCaptivePlugin(1, nil, 1); err == nil {
		t.Fatal("SetCaptivePlugin on missing table must error")
	}
	if _, err := repo.GetCaptivePlugin(1); err == nil {
		t.Fatal("GetCaptivePlugin on missing table must error")
	}
	if err := repo.DeleteOrg(1); err == nil {
		t.Fatal("DeleteOrg on missing table must error")
	}
	if _, err := repo.ListMembers(1); err == nil {
		t.Fatal("ListMembers on missing table must error")
	}
	if _, err := repo.GetUserOrgs(1); err == nil {
		t.Fatal("GetUserOrgs on missing table must error")
	}
	if _, err := repo.GetCustomerOrgs("x"); err == nil {
		t.Fatal("GetCustomerOrgs on missing table must error")
	}
	if _, err := repo.GetDefaultOrgForUser(1); err == nil {
		t.Fatal("GetDefaultOrgForUser on missing table must error")
	}
	if _, err := repo.AddMember(&UserOrganisation{OrgID: 1, Role: RoleMember}, 1); err == nil {
		t.Fatal("AddMember on missing table must error")
	}
	if err := repo.RemoveMember(1); err == nil {
		t.Fatal("RemoveMember on missing table must error")
	}
	if err := repo.SetDefaultOrg(1, 1); err == nil {
		t.Fatal("SetDefaultOrg on missing table must error")
	}
	if _, err := repo.GetOrgConfig(1, "k"); err == nil {
		t.Fatal("GetOrgConfig on missing table must error")
	}
	if err := repo.SetOrgConfig(1, "k", []byte("v"), 1); err == nil {
		t.Fatal("SetOrgConfig on missing table must error")
	}
	if err := repo.DeleteOrgConfig(1, "k"); err == nil {
		t.Fatal("DeleteOrgConfig on missing table must error")
	}
	if _, err := repo.ListOrgConfigs(1); err == nil {
		t.Fatal("ListOrgConfigs on missing table must error")
	}
}

func TestWave3RepositoryCaptivePluginRealDB(t *testing.T) {
	db := getTestDB(t)
	repo := NewRepositoryWithDB(db)
	prefix := "wave3_" + time.Now().Format("15040506")
	t.Cleanup(func() { cleanupTestOrgs(t, db, prefix) })
	id, err := repo.CreateOrg(&Organisation{Name: "Wave3 Org", Slug: prefix + "org", Status: StatusActive, ValidID: 1}, 1)
	if err != nil {
		t.Fatalf("CreateOrg: %v", err)
	}
	got, err := repo.GetCaptivePlugin(id)
	if err != nil || got != "" {
		t.Fatalf("initial captive plugin=%q %v", got, err)
	}
	plugin := "calendar"
	if err := repo.SetCaptivePlugin(id, &plugin, 1); err != nil {
		t.Fatalf("SetCaptivePlugin: %v", err)
	}
	got, err = repo.GetCaptivePlugin(id)
	if err != nil || got != "calendar" {
		t.Fatalf("captive plugin=%q %v", got, err)
	}
	// Clearing with nil restores empty.
	if err := repo.SetCaptivePlugin(id, nil, 1); err != nil {
		t.Fatalf("clear captive: %v", err)
	}
	if got, _ := repo.GetCaptivePlugin(id); got != "" {
		t.Fatalf("cleared captive=%q", got)
	}
	// Missing org returns empty, not an error.
	if got, err := repo.GetCaptivePlugin(99999999); err != nil || got != "" {
		t.Fatalf("missing org captive=%q %v", got, err)
	}
	// ListOrgs with status filter and activeOnly.
	listed, err := repo.ListOrgs(StatusActive, true)
	if err != nil {
		t.Fatalf("ListOrgs active: %v", err)
	}
	for _, o := range listed {
		if o.Status != StatusActive || o.ValidID != 1 {
			t.Fatalf("activeOnly leaked %+v", o)
		}
	}
}
