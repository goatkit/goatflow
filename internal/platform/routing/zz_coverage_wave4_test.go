package routing

import (
	"testing"

	"github.com/gin-gonic/gin"
)

func TestWave4GlobalRegistryAndHandlerRegistration(t *testing.T) {
	old := SetGlobalRegistry(nil)
	_ = old
	if GetGlobalRegistry() != nil {
		t.Error("expected nil registry after reset")
	}
	r := &HandlerRegistry{}
	if got := SetGlobalRegistryForTest(r); got != nil {
		t.Errorf("old registry = %v, want nil", got)
	}
	if GetGlobalRegistry() != r {
		t.Error("global registry not set")
	}
	if got := SetGlobalRegistry(nil); got != r {
		t.Errorf("previous registry not returned: %v", got)
	}
	h := func(c *gin.Context) {}
	RegisterHandler("wave4_test_handler", h)
	if GlobalHandlerMap["wave4_test_handler"] == nil {
		t.Error("handler not registered")
	}
	delete(GlobalHandlerMap, "wave4_test_handler")
}
