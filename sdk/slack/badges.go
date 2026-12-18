package slack

import (
	"encoding/json"
	"strings"
)

// Forge owns badge value selection, rules and formatting. This presenter only
// serializes the resolved display text and keeps omissions atomic per block.
func staticBadges(block, content map[string]any) (string, bool) {
	declared, ok := block["items"].([]any)
	items, resolved := content["items"].([]any)
	if !ok || !resolved || len(declared) != len(items) {
		return "", false
	}
	var lines []string
	if title, _ := content["title"].(string); title != "" {
		lines = append(lines, "#### "+staticLiteral(title))
	}
	for i, raw := range items {
		definition, ok := declared[i].(map[string]any)
		item, filled := raw.(map[string]any)
		if !ok || !filled || !staticStringFields(definition, "label", "valueField", "displayValue", "format", "displayKey", "labelMode") {
			return "", false
		}
		if definition["displayValueMap"] != nil || definition["displayKey"] != nil && definition["displayKey"] != "" || definition["labelMode"] != nil && definition["labelMode"] != "" && definition["labelMode"] != "manual" {
			return "", false
		}
		switch item["value"].(type) {
		case nil, string, bool, json.Number, float64, int, int64:
		default:
			return "", false
		}
		value, ok := item["displayValue"].(string)
		if !ok {
			return "", false
		}
		label, _ := item["label"].(string)
		line := "- "
		if label != "" {
			line += "**" + staticLiteral(label) + ":** "
		}
		lines = append(lines, line+staticLiteral(value))
	}
	return strings.Join(lines, "\n\n"), true
}
