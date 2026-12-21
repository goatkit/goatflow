package plugin

import (
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecodeDBArgs(t *testing.T) {
	rawYAML := "---\nName: Test\nPattern: '^[a-z]+\\\\d+$'\n"
	encoded := base64.StdEncoding.EncodeToString([]byte(rawYAML))

	out, err := decodeDBArgs([]any{
		"Process-1",
		map[string]any{"_bytes_b64": encoded},
		42,
		map[string]any{"_bytes_b64": encoded, "extra": "ignored"},
	})
	require.NoError(t, err)
	require.Len(t, out, 4)
	assert.Equal(t, "Process-1", out[0])
	assert.Equal(t, []byte(rawYAML), out[1])
	assert.Equal(t, 42, out[2])
	assert.IsType(t, map[string]any{}, out[3])

	_, err = decodeDBArgs([]any{map[string]any{"_bytes_b64": "!!!not-base64!!!"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "_bytes_b64")
}
