package process

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnmarshalConfig_YAMLAndJSON_CanonicalYAMLOutput(t *testing.T) {
	jsonBlob := []byte(`{
		"Description": "Escalation workflow",
		"StartActivity": "Activity-1",
		"StartActivityDialog": "ActivityDialog-1",
		"Path": {
			"Activity-1": {
				"Transition-1": {
					"ActivityEntityID": "Activity-2",
					"TransitionAction": ["TransitionAction-1"]
				}
			}
		}
	}`)

	var cfg ProcessConfig
	require.NoError(t, UnmarshalConfig(jsonBlob, &cfg))
	assert.Equal(t, "Escalation workflow", cfg.Description)
	assert.Equal(t, "Activity-1", cfg.StartActivity)
	assert.Equal(t, "ActivityDialog-1", cfg.StartActivityDialog)
	require.Contains(t, cfg.Path, "Activity-1")
	require.Contains(t, cfg.Path["Activity-1"], "Transition-1")
	assert.Equal(t, "Activity-2", cfg.Path["Activity-1"]["Transition-1"].ActivityEntityID)
	assert.Equal(t, OrderedIDList{"TransitionAction-1"}, cfg.Path["Activity-1"]["Transition-1"].TransitionAction)

	// Re-serializing must produce canonical YAML (not JSON).
	yamlOut, err := MarshalConfigYAML(cfg)
	require.NoError(t, err)
	assert.False(t, strings.HasPrefix(strings.TrimSpace(string(yamlOut)), "{"))
	assert.Contains(t, string(yamlOut), "StartActivity: Activity-1")

	var roundtrip ProcessConfig
	require.NoError(t, UnmarshalConfig(yamlOut, &roundtrip))
	assert.Equal(t, cfg, roundtrip)
}

func TestOrderedIDList_SupportsSequenceAndOTRSMap(t *testing.T) {
	var actMapCfg ActivityConfig
	require.NoError(t, UnmarshalConfig([]byte(`
ActivityDialog:
  "2": ActivityDialog-second
  "1": ActivityDialog-first
  "10": ActivityDialog-tenth
`), &actMapCfg))
	assert.Equal(t, OrderedIDList{
		"ActivityDialog-first",
		"ActivityDialog-second",
		"ActivityDialog-tenth",
	}, actMapCfg.ActivityDialog)

	var actSeqCfg ActivityConfig
	require.NoError(t, UnmarshalConfig([]byte(`
ActivityDialog:
  - ActivityDialog-a
  - ActivityDialog-b
`), &actSeqCfg))
	assert.Equal(t, OrderedIDList{"ActivityDialog-a", "ActivityDialog-b"}, actSeqCfg.ActivityDialog)

	var actJSONCfg ActivityConfig
	require.NoError(t, UnmarshalConfig([]byte(`{"ActivityDialog":{"2":"AD-2","1":"AD-1"}}`), &actJSONCfg))
	assert.Equal(t, OrderedIDList{"AD-1", "AD-2"}, actJSONCfg.ActivityDialog)
}

func TestLayoutPosition_FlexInt(t *testing.T) {
	yamlBlob := []byte(`
Activity-1:
  Left: "120"
  Top: "340"
Activity-2:
  Left: 480
  Top: 340
`)
	var layout map[string]LayoutPosition
	require.NoError(t, UnmarshalConfig(yamlBlob, &layout))
	assert.Equal(t, FlexInt(120), layout["Activity-1"].Left)
	assert.Equal(t, FlexInt(340), layout["Activity-1"].Top)
	assert.Equal(t, FlexInt(480), layout["Activity-2"].Left)

	out, err := MarshalConfigYAML(layout)
	require.NoError(t, err)
	assert.False(t, bytes.HasPrefix(bytes.TrimSpace(out), []byte("{")))
}
