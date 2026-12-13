package ldap

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/circuitbreaker"
)

func TestClientCircuitBreaker_ClassifiesAuthAndInfraErrors(t *testing.T) {
	assert.False(t, isLDAPInfraError(nil))
	assert.False(t, isLDAPInfraError(context.Canceled))
	assert.False(t, isLDAPInfraError(ErrInvalidCredentials))
	assert.False(t, isLDAPInfraError(ErrUserNotFound))
	assert.False(t, isLDAPInfraError(ErrAmbiguousUser))
	assert.False(t, isLDAPInfraError(ErrNotAuthorized))
	assert.True(t, isLDAPInfraError(context.DeadlineExceeded))

	// Listen and immediately close so dialing gets ECONNREFUSED fast.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().(*net.TCPAddr)
	require.NoError(t, ln.Close())

	t.Setenv("CIRCUIT_BREAKER_ENABLED", "true")
	t.Setenv("CIRCUIT_BREAKER_FAILURE_THRESHOLD", "2")
	t.Setenv("CIRCUIT_BREAKER_COOLDOWN", "30s")

	client, err := NewClient(&Config{
		Host:    "127.0.0.1",
		Port:    addr.Port,
		Timeout: time.Second,
		BaseDN:  "dc=example,dc=com",
	})
	require.NoError(t, err)

	// Two connection failures trip the breaker.
	_, err = client.Authenticate(context.Background(), "alice", "pw")
	require.Error(t, err)
	assert.NotErrorIs(t, err, circuitbreaker.ErrOpen)

	_, err = client.Authenticate(context.Background(), "alice", "pw")
	require.Error(t, err)
	assert.NotErrorIs(t, err, circuitbreaker.ErrOpen)

	// Third call short-circuits cleanly with circuitbreaker.ErrOpen.
	_, err = client.Authenticate(context.Background(), "alice", "pw")
	require.ErrorIs(t, err, circuitbreaker.ErrOpen)
}
