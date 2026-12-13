package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/plugin"
)

func TestWebhookAuth_UsesPluginCallerContextAndVerifiesStripe(t *testing.T) {
	WithCleanDB(t)
	db, err := database.GetDB()
	require.NoError(t, err)

	host := plugin.NewProdHostAPI(plugin.WithDB("default", db))
	mgr := plugin.NewManager(host)
	prevMgr := pluginManager
	pluginManager = mgr
	t.Cleanup(func() { pluginManager = prevMgr })

	const pluginName = "test-webhook-plugin"
	const secret = "whsec_test_secret_value"
	ctx := context.WithValue(context.Background(), plugin.PluginCallerKey, pluginName)
	require.NoError(t, host.SecureConfigSet(ctx, pluginName+"_webhook_secret", secret))

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/hook", WebhookAuth(pluginName), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	body := `{"event":"invoice.paid"}`
	signStripe := func(ts int64) string {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(fmt.Sprintf("%d.%s", ts, body)))
		return hex.EncodeToString(mac.Sum(nil))
	}

	t.Run("rejects future timestamp beyond 5 minutes", func(t *testing.T) {
		future := time.Now().Add(10 * time.Minute).Unix()
		req := httptest.NewRequest(http.MethodPost, "/hook", strings.NewReader(body))
		req.Header.Set("Stripe-Signature", fmt.Sprintf("t=%d,v1=%s", future, signStripe(future)))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusForbidden, w.Code)
	})

	t.Run("accepts multiple v1 signatures during key rotation", func(t *testing.T) {
		now := time.Now().Unix()
		req := httptest.NewRequest(http.MethodPost, "/hook", strings.NewReader(body))
		req.Header.Set("Stripe-Signature", fmt.Sprintf("t=%d,v1=%s,v1=0000deadbeef", now, signStripe(now)))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
	})
}
