package sdk

import (
	"encoding/json"
	"strings"
	"testing"
)

// Independently authored synthetic progressive-data envelopes exercise native
// assembly before any host, formatter or presentation layer sees the values.
func TestInlineDataPrecision047PreservesAppendAndPatchNumberTokens(t *testing.T) {
	for _, tc := range []struct {
		name, mode, before, incoming string
		wantTokens                   []string
	}{
		{"array_append", "append", `[{"id":9007199254740993,"token":1e+07,"label":"00017"}]`, `[{"id":9007199254740995,"fraction":1.234567890123456789}]`, []string{`"id":9007199254740993`, `"id":9007199254740995`, `"token":1e+07`, `"fraction":1.234567890123456789`, `"label":"00017"`}},
		{"object_patch", "patch", `{"id":9007199254740993,"nested":{"kept":9007199254740995,"remove":"old"}}`, `{"revision":9007199254740997,"nested":{"new":9007199254740999,"remove":null}}`, []string{`"id":9007199254740993`, `"kept":9007199254740995`, `"revision":9007199254740997`, `"new":9007199254740999`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := func(sequence int, mode, payload string) string {
				raw, err := json.Marshal(map[string]any{"version": 2, "reportRef": "precision-example", "id": "example-rows", "sequence": sequence, "format": "json", "mode": mode, "data": json.RawMessage(payload)})
				if err != nil {
					t.Fatal(err)
				}
				return "```forge-data\n" + string(raw) + "\n```\n"
			}
			content := data(1, "replace", tc.before) + data(2, tc.mode, tc.incoming) +
				"```forge-report\n" + `{"version":1,"id":"precision-example","sequence":3,"mode":"start","grammar":"report-document-v1","datasets":[{"id":"example-rows"}],"blocks":[]}` + "\n```\n" +
				"```forge-report\n" + `{"version":1,"id":"precision-example","sequence":4,"mode":"commit"}` + "\n```\n"
			native := NormalizeRenderedContent(content)
			if native == nil || len(native.Diagnostics) != 0 || len(native.Reports) != 1 || native.Reports[0].Status != "committed" {
				t.Fatalf("native assembly rejected the synthetic public transactions: %+v", native)
			}
			source := native.Reports[0].DataSources["example-rows"]
			if source == nil {
				t.Fatal("native assembly omitted the declared datasource")
			}
			payload := string(source.Payload)
			for _, token := range tc.wantTokens {
				if !strings.Contains(payload, token) {
					t.Fatalf("%s changed a numeric or string token: missing %s in %s", tc.mode, token, payload)
				}
			}
			if tc.mode == "patch" && strings.Contains(payload, `"remove"`) {
				t.Fatal("preserving numeric precision changed native merge-patch deletion")
			}
		})
	}
}
