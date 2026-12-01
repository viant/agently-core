package agent

import (
	"encoding/json"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
	"testing"
)

func TestArtifactGenerationDefaultsAndExplicitOptOut(t *testing.T) {
	for _, tc := range []struct {
		source  string
		enabled bool
	}{
		{"{}", true},
		{`{"capabilities":{}}`, true},
		{`{"capabilities":{"modelArtifactGeneration":false}}`, false},
		{`{"capabilities":{"modelArtifactGeneration":true}}`, true},
	} {
		t.Run(tc.source, func(t *testing.T) {
			var a Agent
			require.NoError(t, json.Unmarshal([]byte(tc.source), &a))
			require.Equal(t, tc.enabled, a.WantsModelArtifactGeneration())
			data, err := json.Marshal(a)
			require.NoError(t, err)
			var restored Agent
			require.NoError(t, json.Unmarshal(data, &restored))
			require.Equal(t, tc.enabled, restored.WantsModelArtifactGeneration())
			var y Agent
			require.NoError(t, yaml.Unmarshal([]byte(tc.source), &y))
			require.Equal(t, tc.enabled, y.WantsModelArtifactGeneration())
		})
	}
}
