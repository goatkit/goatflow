package pluginui

import (
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestRegisterOneUIRejectsUnsupportedMethod(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := UIConfig{Routes: []UIRouteConfig{{Path: "/", Handler: "ui_home", Method: "OPTIONS"}}}
	cfgJSON, _ := json.Marshal(cfg)
	cfgRaw := json.RawMessage(cfgJSON)
	ui := PluginUI{ID: 1, PluginName: "testplugin", UIID: "app", FullID: "testplugin_app",
		Name: "Test", UIType: TypeCustomerApp, Shell: ShellMinimal, Config: &cfgRaw, Enabled: true, ValidID: 1}
	err := registerOneUI(gin.New(), ui, nil, &mockCaller{}, &mockRenderer{}, stubAuth(5, "Customer"), slog.Default())
	if err == nil {
		t.Fatal("expected error for unsupported route method, got nil (route would silently become GET)")
	}
}
