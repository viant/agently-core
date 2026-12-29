package openai

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/viant/agently-core/genai/llm"
)

func TestFunctionBoundsOnWire(t *testing.T) {
	const safe = 1<<53 - 1
	for _, tc := range []struct {
		name     string
		min, max any
	}{
		{"integer", int64(math.MinInt64), int64(math.MaxInt64)},
		{"decoded", float64(math.MinInt64), float64(math.MaxInt64)},
		{"exact", json.Number("-9223372036854775808"), json.Number("9223372036854775807")},
		{"unsigned", int64(-1 << 60), uint64(math.MaxUint64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leaf := map[string]any{"type": "integer", "minimum": tc.min, "maximum": tc.max}
			schema := map[string]any{"type": "object", "properties": map[string]any{
				"items":   map[string]any{"type": "array", "maxItems": 50, "items": map[string]any{"anyOf": []any{leaf, map[string]any{"type": "string"}, map[string]any{"type": "null"}}}},
				"maximum": map[string]any{"type": "integer", "maximum": safe, "minimum": -safe},
				"ratio":   map[string]any{"type": "number", "minimum": 0.125, "exclusiveMaximum": 3},
			}, "required": []string{"items"}}
			before, err := json.Marshal(schema)
			require.NoError(t, err)
			request := &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("check")}, Options: &llm.Options{Tools: []llm.Tool{llm.NewFunctionTool(llm.ToolDefinition{Name: "lookup", Parameters: schema})}}}
			for _, responses := range []bool{true, false} {
				client := NewClient("test", "gpt-test", WithContextContinuation(&responses))
				req, err := client.prepareChatRequest(request)
				require.NoError(t, err)
				var body []byte
				if responses {
					body, err = client.marshalResponsesApiRequestBody(req)
				} else {
					body, err = client.marshalChatCompletionApiRequestBody(req)
				}
				require.NoError(t, err)
				var payload struct{ Tools []map[string]any }
				require.NoError(t, json.Unmarshal(body, &payload))
				require.Len(t, payload.Tools, 1)
				fn := payload.Tools[0]
				if !responses {
					fn = fn["function"].(map[string]any)
				}
				props := fn["parameters"].(map[string]any)["properties"].(map[string]any)
				items := props["items"].(map[string]any)
				union := items["items"].(map[string]any)["anyOf"].([]any)
				require.Equal(t, []any{map[string]any{"type": "integer", "minimum": float64(-safe), "maximum": float64(safe)}, map[string]any{"type": "string"}, map[string]any{"type": "null"}}, union)
				require.EqualValues(t, 50, items["maxItems"])
				require.Equal(t, map[string]any{"type": "integer", "maximum": float64(safe), "minimum": float64(-safe)}, props["maximum"])
				require.Equal(t, map[string]any{"type": "number", "minimum": 0.125, "exclusiveMaximum": float64(3)}, props["ratio"])
				after, err := json.Marshal(schema)
				require.NoError(t, err)
				require.Equal(t, before, after)
			}
		})
	}
}

func TestToolSchemaBoundsPreserveInstanceData(t *testing.T) {
	value := map[string]any{"maximum": int64(math.MaxInt64)}
	def := map[string]any{"type": "integer", "exclusiveMaximum": uint64(math.MaxUint64), "exclusiveMinimum": int64(math.MinInt64)}
	schema := map[string]any{
		"$defs":   map[string]map[string]any{"entry": {"oneOf": []map[string]any{def}}},
		"default": value, "const": value, "enum": []any{value}, "examples": []any{value},
		"properties": map[string]any{"minimum": map[string]any{"type": "integer", "minimum": -42, "maximum": 0}},
	}
	out, changed := toolParameterSchema(schema)
	require.True(t, changed)
	branch := out["$defs"].(map[string]map[string]any)["entry"]["oneOf"].([]map[string]any)[0]
	require.Equal(t, maxToolInteger, branch["exclusiveMaximum"])
	require.Equal(t, -maxToolInteger, branch["exclusiveMinimum"])
	require.Equal(t, uint64(math.MaxUint64), def["exclusiveMaximum"])
	for _, k := range []string{"default", "const", "enum", "examples", "properties"} {
		require.Equal(t, schema[k], out[k])
	}
	_, changed = toolParameterSchema(out)
	require.False(t, changed)
}
