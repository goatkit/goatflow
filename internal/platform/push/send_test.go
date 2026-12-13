package push

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestValidateEndpoint(t *testing.T) {
	t.Setenv("GOATFLOW_WEBHOOK_ALLOW_PRIVATE_TARGETS", "")

	for _, bad := range []string{
		"",
		"http://fcm.googleapis.com/fcm/send/abc",
		"https://localhost/push",
		"https://127.0.0.1:8080/push",
		"https://169.254.169.254/latest/meta-data/",
		"https://10.0.0.5/internal",
		"https://192.168.1.1/admin",
		"https://[::1]/push",
		"not-a-url",
	} {
		assert.Error(t, ValidateEndpoint(bad), "endpoint %q should be rejected", bad)
	}

	assert.NoError(t, ValidateEndpoint("https://fcm.googleapis.com/fcm/send/abc123"))
}
