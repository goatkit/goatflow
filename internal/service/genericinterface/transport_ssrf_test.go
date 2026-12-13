package genericinterface

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
)

func TestTransports_BlockLoopbackAndMetadataSSRF(t *testing.T) {
	t.Setenv("GOATFLOW_WEBHOOK_ALLOW_PRIVATE_TARGETS", "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	rest := NewRESTTransport()
	_, err := rest.Execute(context.Background(), models.TransportHTTPConfig{Host: srv.URL}, &Request{Operation: "ping", Method: "GET"})
	require.Error(t, err)

	err = rest.TestConnection(context.Background(), models.TransportHTTPConfig{Host: srv.URL})
	require.Error(t, err)

	soap := NewSOAPTransport()
	_, err = soap.Execute(context.Background(), models.TransportHTTPConfig{Host: srv.URL}, &Request{Operation: "Ping"})
	require.Error(t, err)

	err = soap.TestConnection(context.Background(), models.TransportHTTPConfig{Host: srv.URL})
	require.Error(t, err)

	_, err = rest.Execute(context.Background(), models.TransportHTTPConfig{Host: "http://169.254.169.254"}, &Request{Operation: "latest", Method: "GET"})
	require.Error(t, err)
}

func TestRESTTransport_SubstitutePlaceholdersPathEscapes(t *testing.T) {
	rt := NewRESTTransport()
	got := rt.substitutePlaceholders("/users/:id/profile", map[string]interface{}{
		"id": "../../admin?debug=1",
	})
	assert.Equal(t, "/users/..%2F..%2Fadmin%3Fdebug=1/profile", got)
}
