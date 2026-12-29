package openai

import (
	"encoding/json"
	"maps"
	"slices"
)

// JSON implementations agree on integers in this range (RFC 8259 §6).
// A binary64 round trip can otherwise turn a valid int64 upper bound into
// a number outside int64. Narrow only the model's advertised range. The
// original schema, tool arguments and validation remain owned by the tool.
const maxToolInteger int64 = 1<<53 - 1

func toolBound(v any, upper bool) (any, bool) {
	var n float64
	switch value := v.(type) {
	case json.Number:
		var err error
		n, err = value.Float64()
		if err != nil {
			return v, false
		}
	case float64:
		n = value
	case float32:
		n = float64(value)
	case int:
		n = float64(value)
	case int64:
		n = float64(value)
	case uint:
		n = float64(value)
	case uint64:
		n = float64(value)
	default:
		return v, false
	}
	if upper && n > float64(maxToolInteger) {
		return maxToolInteger, true
	}
	if !upper && n < -float64(maxToolInteger) {
		return -maxToolInteger, true
	}
	return v, false
}

// Visit schema positions only. Instance data in enum, const, examples and
// default can contain arbitrary properties named "maximum" or "minimum".
// Unchanged branches are shared with the immutable input definition.
func toolParameterSchema(src map[string]any) (map[string]any, bool) {
	var dst map[string]any
	for key, value := range src {
		var next any
		var changed bool
		switch key {
		case "maximum", "exclusiveMaximum":
			next, changed = toolBound(value, true)
		case "minimum", "exclusiveMinimum":
			next, changed = toolBound(value, false)
		case "properties", "patternProperties", "$defs", "definitions", "dependentSchemas", "dependencies":
			switch group := value.(type) {
			case map[string]any:
				next, changed = toolSchemaMap(group)
			case map[string]map[string]any:
				next, changed = toolSchemaMap(group)
			}
		case "items", "additionalItems", "additionalProperties", "unevaluatedProperties", "unevaluatedItems", "contains", "propertyNames", "not", "if", "then", "else", "contentSchema", "anyOf", "oneOf", "allOf", "prefixItems":
			switch child := value.(type) {
			case map[string]any:
				next, changed = toolParameterSchema(child)
			case []any:
				next, changed = toolSchemaList(child)
			case []map[string]any:
				next, changed = toolSchemaList(child)
			}
		}
		if changed {
			if dst == nil {
				dst = maps.Clone(src)
			}
			dst[key] = next
		}
	}
	if dst == nil {
		return src, false
	}
	return dst, true
}

func toolSchemaMap[T any](src map[string]T) (map[string]T, bool) {
	var dst map[string]T
	for k, value := range src {
		if child, ok := any(value).(map[string]any); ok {
			if next, changed := toolParameterSchema(child); changed {
				if dst == nil {
					dst = maps.Clone(src)
				}
				dst[k] = any(next).(T)
			}
		}
	}
	if dst == nil {
		return src, false
	}
	return dst, true
}

func toolSchemaList[T any](src []T) ([]T, bool) {
	var dst []T
	for i, value := range src {
		if child, ok := any(value).(map[string]any); ok {
			if next, changed := toolParameterSchema(child); changed {
				if dst == nil {
					dst = slices.Clone(src)
				}
				dst[i] = any(next).(T)
			}
		}
	}
	if dst == nil {
		return src, false
	}
	return dst, true
}
