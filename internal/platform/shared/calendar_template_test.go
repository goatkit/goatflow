package shared

import (
	"encoding/json"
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
	for _, id := range []string{
		"gkCalendarApp", "calendarList",
		"calActionMenu", "calMenuDot", "calMenuName", "calMenuRoTag",
		"calMenuSolo", "calMenuPin", "calMenuColorSection", "calMenuColors",
		"calMenuCopySub", "calMenuExport", "calMenuSync", "calMenuSettings",
		"calToast",
		"btnNewCalendar", "btnNewAppt", "btnRefreshCal",
		"btnPrev", "btnToday", "btnNext", "rangeTitle", "calendarGrid",
		"calendarModal", "calendarForm", "calId", "calName", "calGroup", "calColor",
		"calShareFields", "calShareUsers", "calShareGroups", "calEscField", "calModalSyncBtn",
		"calIcalSection", "calSubURL", "calCopySubBtn", "calExportLink", "calRotateTokenBtn",
		"calCancelBtn", "calSaveBtn", "calErr",
		"apptModal", "apptForm", "apptId", "apptCalendar", "apptTitle",
		"apptStart", "apptEnd", "apptTicket", "apptRecur", "apptRecurInterval",
		"apptRecurCount", "apptRecurUntil", "apptAllDay", "apptNotify",
		"apptLocation", "apptDescription", "apptErr",
		"calSearch", "calAllBtn", "calNoneBtn", "calVisCount",
		"calShareUserSelect", "calShareGroupSelect",
	} {
		if !strings.Contains(body, `id="`+id+`"`) {
			t.Errorf("rendered calendar template missing id %q", id)
		}
	}
	// Permanent sidebar options card and Unicode gear must stay removed.
	for _, forbidden := range []string{`id="selectedCalCard"`, `id="selCalHint"`, `\u2699`} {
		if strings.Contains(body, forbidden) {
			t.Errorf("rendered calendar template must not contain %q", forbidden)
		}
	}
	// Validate calendar-i18n JSON block parses cleanly.
	const openTag = `<script id="calendar-i18n" type="application/json">`
	startIdx := strings.Index(body, openTag)
	if startIdx < 0 {
		t.Fatal("rendered calendar template missing calendar-i18n script")
	}
	rest := body[startIdx+len(openTag):]
	endIdx := strings.Index(rest, `</script>`)
	if endIdx < 0 {
		t.Fatal("calendar-i18n script not closed")
	}
	var i18nMap map[string]string
	if err := json.Unmarshal([]byte(rest[:endIdx]), &i18nMap); err != nil {
		t.Fatalf("calendar-i18n JSON is invalid: %v", err)
	}
	for _, key := range []string{"optionsButton", "displayOnlyThis", "copySubUrl", "settingsAndSharing", "icalSectionHeading", "roBadge"} {
		if _, ok := i18nMap[key]; !ok {
			t.Errorf("calendar-i18n missing key %q", key)
		}
	}
	if !strings.Contains(body, `recur_until: document.getElementById('apptRecurUntil').value`) {
		t.Error("rendered calendar template must submit recur_until from #apptRecurUntil")
	}
	if !strings.Contains(body, `document.documentElement.lang`) {
		t.Error("rendered calendar template must pass active GoatFlow language to date formatting")
	}
	if strings.Contains(body, `toLocaleDateString(undefined, { weekday:`) || strings.Contains(body, `toLocaleDateString(undefined, { year:`) {
		t.Error("rendered calendar template must format dates via fmtDate rather than browser-default locale")
	}
	if !strings.Contains(body, `data-view="day"`) || !strings.Contains(body, `data-view="week"`) || !strings.Contains(body, `data-view="month"`) {
		t.Error("rendered calendar template missing view buttons")
	}
}
