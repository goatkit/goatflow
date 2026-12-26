package dynamic

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWave4GenerateCSVResponseFormatsTypes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &DynamicModuleHandler{}
	cfg := &ModuleConfig{
		Fields: []Field{
			{Name: "name", Label: "Name", Type: "text", ShowInList: true},
			{Name: "active", Label: "Active", Type: "bool", ShowInList: true},
			{Name: "when", Label: "When", Type: "datetime", ShowInList: true},
			{Name: "hidden", Label: "Hidden", Type: "text", ShowInList: false},
		},
		ComputedFields: []ComputedField{
			{Name: "badge", Label: "Badge", ShowInList: true},
		},
	}
	items := []map[string]interface{}{
		{"name": "alpha", "active": true, "when": time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), "hidden": "nope", "badge": "ok"},
		{"name": "beta", "active": false, "when": "raw", "hidden": "nope", "badge": "<span class=\"text-gray-400\">x</span>"},
		{"name_display": "Shown", "name": "rawname", "active": true, "when": time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC), "badge": "y"},
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	h.generateCSVResponse(c, cfg, items)
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "Name,Active,When,Badge")
	assert.Contains(t, body, "alpha,Yes,2026-01-02 03:04:05,ok")
	assert.Contains(t, body, "beta,No,raw,x")
	assert.Contains(t, body, "Shown,Yes,2026-06-07 08:09:10,y")
	assert.NotContains(t, body, "Hidden")
	assert.NotContains(t, body, "rawname")
	assert.True(t, strings.HasPrefix(body, "Name"), "CSV must start with header row")
}
