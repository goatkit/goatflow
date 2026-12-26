package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/goatkit/goatflow/internal/platform/database"
)

func TestWave4DelegatingHandlersRespond(t *testing.T) {
	gin.SetMode(gin.TestMode)
	if err := database.InitTestDB(); err != nil {
		t.Fatalf("InitTestDB: %v", err)
	}
	handlers := map[string]func(*gin.Context){
		"handleAdminHardDelete":     handleAdminHardDelete,
		"handleAdminBatchSoftDelete": handleAdminBatchSoftDelete,
		"handleAdminBatchHardDelete": handleAdminBatchHardDelete,
		"handleAdminDeletionLog":     handleAdminDeletionLog,
		"handleSwitchOrg":            handleSwitchOrg,
		"handleListUserOrgs":         handleListUserOrgs,
		"handleAPIUpdateOrg":         handleAPIUpdateOrg,
		"handleAPIDeleteOrg":         handleAPIDeleteOrg,
		"handleAPIListMembers":       handleAPIListMembers,
		"handleAPIAddMember":         handleAPIAddMember,
		"handleAPIRemoveMember":      handleAPIRemoveMember,
		"handleAPIListOrgConfigs":    handleAPIListOrgConfigs,
		"handleAPISetOrgConfig":      handleAPISetOrgConfig,
		"handleAPIDeleteOrgConfig":   handleAPIDeleteOrgConfig,
	}
	for name, h := range handlers {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s panicked: %v", name, r)
				}
			}()
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/x", nil)
			h(c)
			if w.Code == 0 {
				t.Errorf("%s produced no response", name)
			}
			_ = name
		}()
	}
}
