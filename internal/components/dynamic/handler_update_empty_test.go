package dynamic

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"
)

// An update with no updatable fields must not emit `UPDATE … SET  WHERE …`.
func TestHandleUpdateEmptySetsReturns400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()

	// auditState probe: no such record.
	mock.ExpectQuery("SELECT").WillReturnError(sql.ErrNoRows)

	h := &DynamicModuleHandler{db: db}
	config := &ModuleConfig{}
	config.Module.Name = "thing"
	config.Module.Singular = "Thing"
	config.Module.Table = "thing"
	config.Fields = []Field{
		{Name: "id", Type: "int", DBColumn: "id"},
		{Name: "name", Type: "string", DBColumn: "name", ShowInForm: true},
	}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPut, "/dynamic/thing/42", strings.NewReader(url.Values{}.Encode()))
	c.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	h.handleUpdate(c, config, "42")

	if w.Code != http.StatusBadRequest {
		t.Fatalf("handleUpdate() = %d, want %d (%s)", w.Code, http.StatusBadRequest, w.Body.String())
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unfulfilled expectations: %v", err)
	}
}
