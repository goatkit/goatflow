package webhook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// post must not buffer an unbounded endpoint response into the delivery log.
func TestPostTruncatesOversizedResponseBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 64<<10)))
	}))
	defer srv.Close()
	d := &Dispatcher{client: srv.Client()}
	res := d.post(context.Background(), &Webhook{ID: 1, URL: srv.URL, TimeoutSeconds: 5}, "s", &Delivery{ID: 1, Payload: "{}"}, false)
	require.Equal(t, StatusDelivered, res.status)
	assert.Len(t, res.response, maxResponseBodyBytes)
	assert.Equal(t, strings.Repeat("x", maxResponseBodyBytes), res.response)
}
