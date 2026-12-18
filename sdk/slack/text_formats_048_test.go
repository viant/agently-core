package slack

import (
	"encoding/json"
	"testing"
)

// Independently authored static reports verify formatting through the public
// response presenter and native report/data assembly, rather than calling a
// formatter or reproducing its rounding algorithm in the test.
func TestTextFormats048NativeTableAndKPI(t *testing.T) {
	for _, tc := range []struct {
		name, format string
		value        any
		want         string
	}{
		{"currency2", "currency2", json.Number("1234.5"), "$1,234.50"},
		{"percentFraction2", "percentFraction2", json.Number("0.125"), "12.50%"},
		{"number0_rounds_half", "number0", json.Number("1234.5"), "1,235"},
		{"number1_keeps_one_decimal", "number1", json.Number("1234"), "1,234.0"},
		{"number2_trims_optional_decimal", "number2", json.Number("1234.5"), "1,234.5"},
		{"number2_rounds", "number2", json.Number("1234.567"), "1,234.57"},
		{"number_groups_integer", "number", json.Number("901214"), "901,214"},
		{"number_keeps_max_three_decimals", "number", json.Number("1234.56789"), "1,234.568"},
		{"number5_keeps_max_five_decimals", "number5", json.Number("1234.5678912"), "1,234.56789"},
		{"number5_trims_optional_decimals", "number5", json.Number("1234.5"), "1,234.5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertTextFormat048(t, tc.format, tc.value, tc.want)
		})
	}
}

func TestTextFormats048PreserveKnownScalarsAndLiteralIdentifiers(t *testing.T) {
	for _, tc := range []struct {
		name, format string
		value        any
		want         string
	}{
		{"numeric_string", "currency2", "1234.5", "$1,234.50"},
		{"ordinary_text", "number2", "Pending", "Pending"},
		{"true", "number2", true, "true"},
		{"false", "percentFraction2", false, "false"},
		{"null_formatted", "currency2", nil, "—"},
		{"null_literal", "raw", nil, "—"},
		{"unformatted_large_identifier", "", json.Number("9007199254740993"), "9007199254740993"},
		{"large_text_identifier", "id", "9007199254740993", "9007199254740993"},
		{"identifier_leading_zeros", "id", "00017.00", "00017.00"},
		{"text_leading_zeros", "text", "00123", "00123"},
		{"raw_number_token", "raw", json.Number("1e+07"), "1e+07"},
		{"plain_numeric_text", "plain", "00123", "00123"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertTextFormat048(t, tc.format, tc.value, tc.want)
		})
	}
}

func assertTextFormat048(t *testing.T, format string, value any, wantValue string) {
	t.Helper()
	blocks := []any{
		map[string]any{"id": "detail", "kind": "tableBlock", "title": "Formatted values", "datasetRef": "example-rows", "columns": []any{
			map[string]any{"key": "prefix", "label": "Row"}, map[string]any{"key": "value", "label": "Value", "format": format},
		}},
		map[string]any{"id": "metric", "kind": "kpiBlock", "title": "Formatted metric", "valueLabel": "Formatted metric", "datasetRef": "example-rows", "valueField": "value", "valueFormat": format,
			"secondaryField": "other", "secondaryLabel": "Compared", "secondaryFormat": format},
	}
	got := static047Present(t, static047Content(t, blocks, []map[string]any{{"prefix": "ROW048", "value": value, "other": value}}))
	want := "[View full response](" + sampleURL + ")\n\n### Static example\n#### Formatted values\n\n" +
		"| Row | Value |\n| --- | --- |\n| ROW048 | " + wantValue + " |\n\n" +
		"**Formatted metric:** " + wantValue + "\n\n**Compared:** " + wantValue
	if got.Text != want || len(got.Diagnostics) != 0 {
		t.Fatalf("format %q changed a static scalar, lost a table/KPI value or produced a limitation: got %+v want %q", format, got, want)
	}
}

func TestTextFormats048EmptyTablesAcceptKnownFormatCapability(t *testing.T) {
	for _, format := range []string{"currency2", "percentFraction2", "number0", "number1", "number2", "number", "number5"} {
		t.Run(format, func(t *testing.T) {
			block := map[string]any{"id": "detail", "kind": "tableBlock", "title": "Empty formatted table", "datasetRef": "example-rows", "columns": []any{map[string]any{"key": "value", "format": format}}}
			got := static047Present(t, static047Content(t, []any{block}, []map[string]any{}))
			want := "[View full response](" + sampleURL + ")\n\n### Static example\n#### Empty formatted table\n\nNo data."
			if got.Text != want || len(got.Diagnostics) != 0 {
				t.Fatalf("empty table could not establish known format %q: got %+v want %q", format, got, want)
			}
		})
	}
}
