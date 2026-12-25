package shared

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flosch/pongo2/v6"
	"github.com/gin-gonic/gin"
)

func TestCalendarTemplateRendersPinnedIDs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	renderer, err := NewTemplateRenderer(filepath.Join("..", "..", "..", "templates"))
	if err != nil {
		t.Fatalf("failed to create renderer: %v", err)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/calendar", nil)
	renderer.HTML(c, http.StatusOK, "pages/calendar/index.pongo2", pongo2.Context{
		"PluginTitle": "Calendar",
		"ActivePage":  "calendar",
		"User":        map[string]any{"Login": "agent"},
	})
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("render failed: code=%d body=%.300s", w.Code, body)
	}
	for _, id := range []string{"gkCalendarApp", "calendarList", "selCalTitle", "selCalExport", "selCalShare", "selCalSync", "selCalSubURL", "selCalCopySub", "selCalRotate", "selectedCalCard", "btnNewCalendar", "btnNewAppt", "btnRefreshCal", "btnPrev", "btnToday", "btnNext", "rangeTitle", "calendarGrid", "calendarModal", "calendarForm", "calId", "calName", "calGroup", "calColor", "calShareFields", "calShareUsers", "calShareGroups", "calEscField", "calErr", "apptModal", "apptForm", "apptId", "apptCalendar", "apptTitle", "apptStart", "apptEnd", "apptTicket", "apptRecur", "apptRecurInterval", "apptRecurCount", "apptRecurUntil", "apptAllDay", "apptNotify", "apptLocation", "apptDescription", "apptErr", "calSearch", "calAllBtn", "calNoneBtn", "calVisCount", "calShareUserSelect", "calShareGroupSelect"} {
		if !strings.Contains(body, `id="`+id+`"`) {
			t.Errorf("rendered calendar template missing id %q", id)
		}
	}
	if !strings.Contains(body, `<script id="calendar-i18n" type="application/json">`) {
		t.Error("rendered calendar template missing calendar-i18n script")
	}
	if !strings.Contains(body, `data-view="day"`) || !strings.Contains(body, `data-view="week"`) || !strings.Contains(body, `data-view="month"`) {
		t.Error("rendered calendar template missing view buttons")
	}
}
