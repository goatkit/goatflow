package pluginui

import (
	"database/sql"
	"encoding/json"
	"regexp"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/goatkit/goatflow/internal/platform/database"
)

var pluginUICols = []string{"id", "plugin_name", "ui_id", "full_id", "name", "description",
	"ui_type", "shell", "icon", "config", "enabled", "custom_domain",
	"valid_id", "create_time", "create_by", "change_time", "change_by"}

func pluginUIRow(id int64, fullID string) *sqlmock.Rows {
	desc := "desc"
	icon := "icon"
	domain := "example.com"
	now := time.Now().UTC()
	cfg := json.RawMessage(`{"routes":[{"path":"/","handler":"home"}]}`)
	return sqlmock.NewRows(pluginUICols).
		AddRow(id, "plug", "ui", fullID, "App", &desc, TypeAgentApp, ShellMinimal,
			&icon, &cfg, true, &domain, 1, now, 7, now, 8)
}

func newMockRepo(t *testing.T) (*Repository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewRepositoryWithDB(db), mock
}

// expectInsert pins Create on either driver: MySQL adapters Exec and read
// LastInsertId, PostgreSQL adapters QueryRow with RETURNING.
func expectInsert(mock sqlmock.Sqlmock, id int64) {
	switch database.GetAdapter().(type) {
	case *database.PostgreSQLAdapter:
		mock.ExpectQuery(regexp.QuoteMeta("INSERT INTO gk_plugin_ui")).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(id))
	default:
		mock.ExpectExec(regexp.QuoteMeta("INSERT INTO gk_plugin_ui")).
			WillReturnResult(sqlmock.NewResult(id, 1))
	}
}

func TestRepositoryMockCreateAndGet(t *testing.T) {
	repo, mock := newMockRepo(t)
	cfg := json.RawMessage(`{"routes":[{"path":"/","handler":"home"}]}`)
	u := &PluginUI{PluginName: "plug", UIID: "ui", FullID: "plug_ui", Name: "App",
		UIType: TypeAgentApp, Shell: ShellMinimal, Config: &cfg, Enabled: true, ValidID: 1}

	expectInsert(mock, 42)
	id, err := repo.Create(u, 7)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if id != 42 {
		t.Fatalf("Create id = %d, want 42", id)
	}

	mock.ExpectQuery(`FROM gk_plugin_ui WHERE full_id =`).
		WillReturnRows(pluginUIRow(42, "plug_ui"))
	got, err := repo.GetByFullID("plug_ui")
	if err != nil {
		t.Fatalf("GetByFullID: %v", err)
	}
	if got == nil || got.ID != 42 || got.FullID != "plug_ui" || got.PluginName != "plug" ||
		!got.Enabled || got.ValidID != 1 || got.CreateBy != 7 || got.ChangeBy != 8 {
		t.Fatalf("GetByFullID returned %+v", got)
	}

	// Missing row is (nil, nil), not an error: callers distinguish "absent".
	mock.ExpectQuery(`FROM gk_plugin_ui WHERE id =`).WillReturnError(sql.ErrNoRows)
	got, err = repo.GetByID(999)
	if err != nil || got != nil {
		t.Fatalf("GetByID missing = (%v, %v), want (nil, nil)", got, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryMockListFilters(t *testing.T) {
	repo, mock := newMockRepo(t)
	mock.ExpectQuery(`FROM gk_plugin_ui.*WHERE plugin_name =`).
		WillReturnRows(pluginUIRow(1, "plug_ui"))
	rows, err := repo.List("plug", "", false)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(rows) != 1 || rows[0].FullID != "plug_ui" {
		t.Fatalf("List returned %+v", rows)
	}

	// ListActive adds the enabled+valid gate.
	mock.ExpectQuery(`enabled = TRUE AND valid_id = 1`).WillReturnRows(sqlmock.NewRows(pluginUICols))
	rows, err = repo.ListActive()
	if err != nil || len(rows) != 0 {
		t.Fatalf("ListActive = (%v, %v), want empty list", rows, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryMockUpdateSetEnabledDelete(t *testing.T) {
	repo, mock := newMockRepo(t)
	cfg := json.RawMessage(`{}`)
	u := &PluginUI{ID: 5, Name: "New", UIType: TypeAgentApp, Shell: ShellNone, Config: &cfg, Enabled: false, ValidID: 2}
	mock.ExpectExec(`UPDATE gk_plugin_ui SET`).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.Update(u, 9); err != nil {
		t.Fatalf("Update: %v", err)
	}
	mock.ExpectExec(`UPDATE gk_plugin_ui SET enabled`).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.SetEnabled(5, true, 9); err != nil {
		t.Fatalf("SetEnabled: %v", err)
	}
	mock.ExpectExec(`DELETE FROM gk_plugin_ui WHERE id =`).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.Delete(5); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryMockUpdateAdminOverrides(t *testing.T) {
	repo, mock := newMockRepo(t)
	domain := "  new.example.com "
	branding := &UIBrandingConfig{AppName: " Renamed ", Color: "#123456"}
	mock.ExpectQuery(`FROM gk_plugin_ui WHERE id =`).WillReturnRows(pluginUIRow(3, "plug_ui"))
	mock.ExpectExec(`UPDATE gk_plugin_ui SET`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`FROM gk_plugin_ui WHERE id =`).WillReturnRows(pluginUIRow(3, "plug_ui"))
	got, err := repo.UpdateAdminOverrides(3, &domain, branding, 4)
	if err != nil {
		t.Fatalf("UpdateAdminOverrides: %v", err)
	}
	if got == nil || got.ID != 3 {
		t.Fatalf("UpdateAdminOverrides returned %+v", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	// Missing UI: no update attempted, returns (nil, nil).
	repo2, mock2 := newMockRepo(t)
	mock2.ExpectQuery(`FROM gk_plugin_ui WHERE id =`).WillReturnError(sql.ErrNoRows)
	got, err = repo2.UpdateAdminOverrides(404, nil, nil, 4)
	if err != nil || got != nil {
		t.Fatalf("UpdateAdminOverrides missing = (%v, %v), want (nil, nil)", got, err)
	}
	if err := mock2.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCleanOptionalStringAndUISpecError(t *testing.T) {
	if cleanOptionalString(nil) != nil {
		t.Fatal("nil pointer must stay nil")
	}
	blank := "  "
	if cleanOptionalString(&blank) != nil {
		t.Fatal("whitespace-only must become nil")
	}
	v := "  x.example.com "
	got := cleanOptionalString(&v)
	if got == nil || *got != "x.example.com" {
		t.Fatalf("cleanOptionalString = %v, want trimmed", got)
	}
	if _, err := UISpecToConfig(make(chan int)); err == nil {
		t.Fatal("unmarshalable spec must error")
	}
	if got := BuildFullID("plug", "ui"); got != "plug_ui" {
		t.Fatalf("BuildFullID = %q", got)
	}
}
