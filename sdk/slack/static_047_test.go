package slack

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/viant/agently-core/sdk"
)

// All report definitions, rows and labels in this file are independently
// constructed synthetic examples of the public fenced-report contracts.
func static047Fence(t *testing.T, kind string, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return "```" + kind + "\n" + string(raw) + "\n```\n"
}

func static047Start(t *testing.T, id, title string, blocks []any) string {
	t.Helper()
	return static047Fence(t, "forge-report", map[string]any{
		"version": 1, "id": id, "sequence": 1, "mode": "start", "grammar": "report-document-v1", "title": title,
		"datasets": []any{map[string]any{"id": "example-rows"}}, "blocks": blocks,
	})
}

func static047Data(t *testing.T, id string, sequence int, mode string, value any) string {
	t.Helper()
	return static047Fence(t, "forge-data", map[string]any{
		"version": 2, "reportRef": id, "id": "example-rows", "sequence": sequence, "format": "json", "mode": mode, "data": value,
	})
}

func static047Content(t *testing.T, blocks []any, rows any) string {
	t.Helper()
	return static047Start(t, "static-example", "Static example", blocks) +
		static047Data(t, "static-example", 2, "replace", rows) +
		static047Fence(t, "forge-report", map[string]any{"version": 1, "id": "static-example", "sequence": 3, "mode": "commit"})
}

func static047Present(t *testing.T, content string) ResponseOutput {
	t.Helper()
	native := sdk.NormalizeRenderedContent(content)
	if native == nil || len(native.Diagnostics) != 0 {
		t.Fatalf("synthetic input must reach the presenter through valid native assembly: %+v", native)
	}
	for _, report := range native.Reports {
		if report.Status != "committed" {
			t.Fatalf("synthetic report was not committed: %+v", report)
		}
	}
	return present(t, content, ResponseReportText)
}

func TestStatic047TableUsesNativeColumnOrderKeysAndFormats(t *testing.T) {
	blocks := []any{map[string]any{"id": "detail", "kind": "tableBlock", "title": "Details", "datasetRef": "example-rows", "columns": []any{
		map[string]any{"key": "display", "sourceKey": "raw", "displayKey": "caption", "label": "Display", "align": "left"},
		map[string]any{"key": "id", "label": "ID"},
		map[string]any{"key": "ratio", "label": "Ratio", "format": "number5", "align": "center"},
		map[string]any{"key": "amount", "sourceKey": "rawAmount", "displayKey": "absentDisplay", "format": "currency", "align": "right"},
		map[string]any{"key": "flag", "label": "Flag"},
		map[string]any{"key": "nothing", "label": "Null"},
		map[string]any{"key": "missing", "label": "Missing"},
	}}}
	rows := json.RawMessage(`[{"raw":7,"caption":"Visible name","id":9007199254740993,"ratio":0.123456,"rawAmount":1234.5,"flag":true,"nothing":null}]`)
	got := static047Present(t, static047Content(t, blocks, rows))
	want := "[View full response](" + sampleURL + ")\n\n### Static example\n#### Details\n\n" +
		"| Display | ID | Ratio | Amount | Flag | Null | Missing |\n" +
		"| :--- | --- | :---: | ---: | --- | --- | --- |\n" +
		"| Visible name | 9007199254740993 | 0.12346 | $1,234.50 | true | — | — |"
	if got.Text != want || len(got.Diagnostics) != 0 {
		t.Fatalf("native table projection changed:\ngot: %+v\nwant: %s", got, want)
	}
}

func TestStatic047ScalarsRemainLiteralAndEscaped(t *testing.T) {
	block := map[string]any{"id": "literal", "kind": "tableBlock", "title": "Data|Set\r\nNext", "datasetRef": "example-rows", "columns": []any{
		map[string]any{"key": "text", "label": "Na|me\nHeading"},
		map[string]any{"key": "identifier", "format": "id"},
		map[string]any{"key": "token", "format": "raw"},
		map[string]any{"key": "empty"},
	}}
	rows := []map[string]any{{"text": "a|b\r\nc & <x> [n] *p* _q_ `r` ! ~ \\", "identifier": "00017.00", "token": json.Number("1e+07"), "empty": ""}}
	got := static047Present(t, static047Content(t, []any{block}, rows))
	for _, want := range []string{`#### Data\|Set Next`, `| Na\|me Heading | Identifier | Token | Empty |`, `a\|b c &amp; &lt;x&gt; \[n\] \*p\* \_q\_`, "\\`r\\` \\! \\~ \\\\", `| 00017.00 | 1e+07 |  |`} {
		if !strings.Contains(got.Text, want) {
			t.Fatalf("literal data was altered or treated as authored Markdown; missing %q in %s", want, got.Text)
		}
	}
	if strings.Contains(got.Text, "&#10;") || strings.Contains(got.Text, "&#13;") || len(got.Diagnostics) != 0 {
		t.Fatalf("line breaks were not normalized before escaping: %+v", got)
	}
}

func TestStatic047KPIUsesNativeFieldsAndSameRowSecondary(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block map[string]any
		rows  any
		want  string
	}{
		{"formatted", map[string]any{"title": "Inventory", "valueField": "total", "valueLabel": "Items", "valueFormat": "integer", "suffix": " units", "description": "Example description.", "secondaryField": "change", "secondaryLabel": "Change", "secondaryFormat": "percentFraction"}, json.RawMessage(`[{"total":1200,"change":0.08}]`), "#### Inventory\n\n**Items:** 1,200 units\n\nExample description.\n\n**Change:** 8.0%"},
		{"title_is_label", map[string]any{"title": "Count", "valueField": "total"}, json.RawMessage(`[{"total":42}]`), "**Count:** 42"},
		{"legacy_value_key", map[string]any{"valueKey": "total"}, json.RawMessage(`[{"total":"00042"}]`), "**total:** 00042"},
		{"null_and_missing", map[string]any{"title": "Count", "valueField": "total", "secondaryField": "missing"}, json.RawMessage(`[{"total":null}]`), "**Count:** —\n\n**missing:** —"},
		{"empty_dataset", map[string]any{"title": "Count", "valueField": "total"}, json.RawMessage(`[]`), "**Count:** —"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.block["id"], tc.block["kind"], tc.block["datasetRef"] = "metric", "kpiBlock", "example-rows"
			got := static047Present(t, static047Content(t, []any{tc.block}, tc.rows))
			want := "[View full response](" + sampleURL + ")\n\n### Static example\n" + tc.want
			if got.Text != want || len(got.Diagnostics) != 0 {
				t.Fatalf("unexpected KPI projection: got %+v want %q", got, want)
			}
		})
	}
}

func TestStatic047EmptyTableShowsTitleAndNoData(t *testing.T) {
	block := map[string]any{"id": "detail", "kind": "tableBlock", "title": "Empty result", "datasetRef": "example-rows", "columns": []any{map[string]any{"key": "name"}}}
	got := static047Present(t, static047Content(t, []any{block}, json.RawMessage(`[]`)))
	want := "[View full response](" + sampleURL + ")\n\n### Static example\n#### Empty result\n\nNo data."
	if got.Text != want || len(got.Diagnostics) != 0 {
		t.Fatalf("empty static table changed: got %+v want %q", got, want)
	}
}

func TestStatic047LateInvalidCellOmitsWholeElementAndContinues(t *testing.T) {
	for _, bad := range []any{map[string]any{"nested": "unpresentable cell"}, []any{"unpresentable cell"}} {
		blocks := []any{
			map[string]any{"id": "before", "kind": "markdownBlock", "markdown": "Before valid element."},
			map[string]any{"id": "bad", "kind": "tableBlock", "title": "Omitted table title", "datasetRef": "example-rows", "columns": []any{map[string]any{"key": "unsafe"}}},
			map[string]any{"id": "good", "kind": "tableBlock", "title": "Retained table", "datasetRef": "example-rows", "columns": []any{map[string]any{"key": "safe"}}},
			map[string]any{"id": "metric", "kind": "kpiBlock", "title": "Omitted KPI title", "datasetRef": "example-rows", "valueField": "safe"},
			map[string]any{"id": "after", "kind": "markdownBlock", "markdown": "After valid element."},
		}
		rows := []map[string]any{{"unsafe": "Early cell must also be omitted", "safe": "First retained row"}, {"unsafe": bad, "safe": "Second retained row"}}
		got := static047Present(t, static047Content(t, blocks, rows))
		for _, omitted := range []string{"Omitted table title", "Omitted KPI title", "Early cell must also be omitted", "unpresentable cell"} {
			if strings.Contains(got.Text, omitted) {
				t.Fatalf("failed static element leaked a partial result: %s", got.Text)
			}
		}
		before, table, after := strings.Index(got.Text, "Before valid element."), strings.Index(got.Text, "#### Retained table"), strings.Index(got.Text, "After valid element.")
		if before < 0 || table <= before || after <= table || !strings.Contains(got.Text, "| First retained row |\n| Second retained row |") || strings.Count(got.Text, additionalNotice) != 1 || !reflect.DeepEqual(got.Diagnostics, []string{"interactive_content_not_shown"}) {
			t.Fatalf("valid neighboring elements or a single existing notice were lost: %+v", got)
		}
	}
}

func TestStatic047UnsupportedShapesAreOmittedSafely(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   string
		fields map[string]any
		rows   any
	}{
		{"object_dataset", "tableBlock", nil, json.RawMessage(`{"value":1}`)},
		{"null_dataset", "tableBlock", nil, json.RawMessage(`null`)},
		{"scalar_row", "tableBlock", nil, json.RawMessage(`[{"value":1},2]`)},
		{"null_row", "tableBlock", nil, json.RawMessage(`[{"value":1},null]`)},
		{"malformed_columns", "tableBlock", map[string]any{"columns": "not columns"}, json.RawMessage(`[{"value":1}]`)},
		{"mixed_columns", "tableBlock", map[string]any{"columns": []any{map[string]any{"key": "value"}, false}}, json.RawMessage(`[{"value":1}]`)},
		{"empty_columns", "tableBlock", map[string]any{"columns": []any{}}, json.RawMessage(`[]`)},
		{"nonstring_reference", "tableBlock", map[string]any{"datasetRef": 9}, json.RawMessage(`[{"value":1}]`)},
		{"kpi_multirow", "kpiBlock", nil, json.RawMessage(`[{"value":1},{"value":2}]`)},
		{"kpi_selector", "kpiBlock", map[string]any{"rowSelector": "lastRow"}, json.RawMessage(`[{"value":1}]`)},
		{"kpi_selector_type", "kpiBlock", map[string]any{"rowSelector": map[string]any{"field": "value"}}, json.RawMessage(`[{"value":1}]`)},
		{"secondary_dataset", "kpiBlock", map[string]any{"secondaryDatasetRef": "other-rows"}, json.RawMessage(`[{"value":1}]`)},
		{"secondary_calculation", "kpiBlock", map[string]any{"secondaryCalculation": map[string]any{"kind": "sum"}}, json.RawMessage(`[{"value":1}]`)},
		{"secondary_object", "kpiBlock", map[string]any{"secondaryField": "other"}, json.RawMessage(`[{"value":1,"other":{"nested":2}}]`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block := map[string]any{"id": "bad", "kind": tc.kind, "title": "Omitted static element", "datasetRef": "example-rows", "columns": []any{map[string]any{"key": "value"}}, "valueField": "value"}
			for key, value := range tc.fields {
				block[key] = value
			}
			content := static047Content(t, []any{block, map[string]any{"id": "after", "kind": "markdownBlock", "markdown": "Retained prose."}}, tc.rows)
			got, err := PresentResponse(ResponseInput{Content: content, ConversationURL: sampleURL, Mode: ResponseReportText})
			if err != nil || strings.Contains(got.Text, "Omitted static element") || strings.Contains(got.Text, "nested") || !strings.Contains(got.Text, "Retained prose.") || len(got.Diagnostics) == 0 {
				t.Fatalf("unsupported shape was partially shown or stopped the response: %+v err=%v", got, err)
			}
		})
	}
}

func TestStatic047DatasourcesStayWithinTheirReport(t *testing.T) {
	block := map[string]any{"id": "detail", "kind": "tableBlock", "title": "First table", "datasetRef": "example-rows", "columns": []any{map[string]any{"key": "value"}}}
	first := static047Start(t, "first-example", "First report", []any{block}) + static047Data(t, "first-example", 2, "replace", []map[string]any{{"value": "First report row"}}) +
		static047Fence(t, "forge-report", map[string]any{"version": 1, "id": "first-example", "sequence": 3, "mode": "commit"})
	secondBlock := map[string]any{"id": "detail", "kind": "tableBlock", "title": "Missing table source", "datasetRef": "example-rows", "columns": []any{map[string]any{"key": "value"}}}
	second := static047Start(t, "second-example", "Second report", []any{secondBlock, map[string]any{"id": "after", "kind": "markdownBlock", "markdown": "Second report prose."}}) +
		static047Fence(t, "forge-report", map[string]any{"version": 1, "id": "second-example", "sequence": 2, "mode": "commit"})
	for _, standalone := range []bool{false, true} {
		input := ResponseInput{Content: first + second, ConversationURL: sampleURL, Mode: ResponseReportText}
		if standalone {
			input.Content = second
			input.StandaloneMessages = []*sdk.TurnMessageState{{MessageID: "example-note", Content: first}}
		}
		got, err := PresentResponse(input)
		secondIndex := strings.Index(got.Text, "### Second report")
		if err != nil || secondIndex < 0 || strings.Count(got.Text, "| First report row |") != 1 || strings.Contains(got.Text[secondIndex:], "First report row") || strings.Contains(got.Text, "Missing table source") || !strings.Contains(got.Text, "Second report prose.") || strings.Count(got.Text, additionalNotice) != 1 {
			t.Fatalf("datasource leaked across report or message ownership: %+v err=%v", got, err)
		}
	}
}

func TestStatic047NativeAppendPatchPreserveLiteralNumbers(t *testing.T) {
	block := map[string]any{"id": "detail", "kind": "tableBlock", "title": "Old table title", "datasetRef": "example-rows", "columns": []any{map[string]any{"key": "count"}, map[string]any{"key": "name"}}}
	content := static047Start(t, "static-example", "Static example", []any{block}) +
		static047Data(t, "static-example", 2, "replace", json.RawMessage(`[{"name":"Initial","count":9007199254740993}]`)) +
		static047Data(t, "static-example", 3, "append", json.RawMessage(`[{"name":"Appended","count":9007199254740995}]`)) +
		static047Fence(t, "forge-report", map[string]any{"version": 1, "id": "static-example", "sequence": 4, "mode": "append", "blocks": []any{map[string]any{"id": "after", "kind": "markdownBlock", "markdown": "Appended authored block."}}}) +
		static047Fence(t, "forge-report", map[string]any{"version": 1, "id": "static-example", "sequence": 5, "mode": "patch", "blocks": []any{map[string]any{"id": "detail", "title": "Updated table", "columns": []any{map[string]any{"key": "name"}, map[string]any{"key": "count"}}}}}) +
		static047Fence(t, "forge-report", map[string]any{"version": 1, "id": "static-example", "sequence": 6, "mode": "commit"})
	native := sdk.NormalizeRenderedContent(content)
	if native == nil || len(native.Reports) != 1 || native.Reports[0].DataSources["example-rows"] == nil {
		t.Fatal("native assembly lost the declared datasource")
	}
	payload := string(native.Reports[0].DataSources["example-rows"].Payload)
	if !strings.Contains(payload, "9007199254740993") || !strings.Contains(payload, "9007199254740995") {
		t.Fatalf("native datasource append rounded literal number tokens before presentation: %s", payload)
	}
	got := static047Present(t, content)
	if !strings.Contains(got.Text, "#### Updated table\n\n| Name | Count |\n| --- | --- |\n| Initial | 9007199254740993 |\n| Appended | 9007199254740995 |") || strings.Contains(got.Text, "Old table title") || !strings.Contains(got.Text, "Appended authored block.") || len(got.Diagnostics) != 0 {
		t.Fatalf("presentation did not use exact final native assembly: %+v", got)
	}
}

func TestStatic047CSVIsOmittedWithoutExposingData(t *testing.T) {
	block := map[string]any{"id": "detail", "kind": "tableBlock", "title": "Omitted CSV table", "datasetRef": "example-rows", "columns": []any{map[string]any{"key": "value"}}}
	content := static047Start(t, "static-example", "Static example", []any{block, map[string]any{"id": "after", "kind": "markdownBlock", "markdown": "Retained prose."}}) +
		static047Fence(t, "forge-data", map[string]any{"version": 2, "reportRef": "static-example", "id": "example-rows", "sequence": 2, "format": "csv", "mode": "replace", "data": "value\nUnpresented CSV row\n"}) +
		static047Fence(t, "forge-report", map[string]any{"version": 1, "id": "static-example", "sequence": 3, "mode": "commit"})
	got := static047Present(t, content)
	if strings.Contains(got.Text, "Omitted CSV table") || strings.Contains(got.Text, "Unpresented CSV row") || !strings.Contains(got.Text, "Retained prose.") || strings.Count(got.Text, additionalNotice) != 1 || !reflect.DeepEqual(got.Diagnostics, []string{"interactive_content_not_shown"}) {
		t.Fatalf("unsupported CSV data was partially rendered or lost its single notice: %+v", got)
	}
}

func TestStatic047OtherModesAndCanonicalInputsStayUnchanged(t *testing.T) {
	blocks := []any{map[string]any{"id": "summary", "kind": "markdownBlock", "markdown": "Authored summary."}, map[string]any{"id": "detail", "kind": "tableBlock", "title": "Static table", "datasetRef": "example-rows", "columns": []any{map[string]any{"key": "value"}}}}
	content := static047Content(t, blocks, []map[string]any{{"value": "Static row"}})
	for _, mode := range []ResponseMode{"", ResponseRaw, ResponseCLICompatible, ResponseSummary, ResponseNormalizedSummary, ResponseReportText} {
		input := ResponseInput{Content: content, ConversationURL: sampleURL, Mode: mode, StandaloneMessages: []*sdk.TurnMessageState{{MessageID: "plain-note", Content: "Standalone note.", RenderedContent: sdk.NormalizeRenderedContent(content)}}}
		before, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		got, err := PresentResponse(input)
		if err != nil {
			t.Fatal(err)
		}
		after, err := json.Marshal(input)
		if err != nil || string(before) != string(after) {
			t.Fatalf("%s presentation mutated canonical messages or rendered metadata", mode)
		}
		if mode == "" || mode == ResponseRaw {
			if !strings.HasSuffix(got.Text, content) || len(got.Diagnostics) != 0 {
				t.Fatalf("raw mode changed: %+v", got)
			}
			continue
		}
		if !strings.Contains(got.Text, "Authored summary.") || strings.Contains(got.Text, "```forge-") || strings.Contains(got.Text, "Static row") != (mode == ResponseReportText) {
			t.Fatalf("static projection changed an unrelated response mode %s: %+v", mode, got)
		}
	}
}

func static047ExpectOmittedElement(t *testing.T, block map[string]any, rows any) {
	t.Helper()
	blocks := []any{
		map[string]any{"id": "before", "kind": "markdownBlock", "markdown": "Before the retained elements."},
		block,
		map[string]any{"id": "retained", "kind": "kpiBlock", "title": "Surviving metric", "valueLabel": "Surviving metric", "datasetRef": "example-rows", "valueField": "safe"},
		map[string]any{"id": "after", "kind": "markdownBlock", "markdown": "After the retained elements."},
	}
	got := static047Present(t, static047Content(t, blocks, rows))
	before := strings.Index(got.Text, "Before the retained elements.")
	metric := strings.Index(got.Text, "**Surviving metric:**")
	after := strings.Index(got.Text, "After the retained elements.")
	if before < 0 || metric <= before || after <= metric || strings.Count(got.Text, "**Surviving metric:**") != 1 {
		t.Fatalf("omitting one element lost or reordered its supported neighbors: %+v", got)
	}
	if strings.Contains(got.Text, "OMITTED") {
		t.Fatalf("unsupported element leaked its heading, label or partial content: %+v", got)
	}
	if strings.Count(got.Text, additionalNotice) != 1 || !reflect.DeepEqual(got.Diagnostics, []string{"interactive_content_not_shown"}) {
		t.Fatalf("expected exactly one existing limitation notice: %+v", got)
	}
}

func TestStatic047UnsupportedFormatsAreOmittedAtomically(t *testing.T) {
	for _, format := range []string{"date", "datetime", "dimensions"} {
		for _, shape := range []string{"table", "empty_table", "primary_kpi", "secondary_kpi"} {
			// Table formats are open strings; date is also a declared KPI format.
			if format != "date" && (shape == "primary_kpi" || shape == "secondary_kpi") {
				continue
			}
			t.Run(format+"/"+shape, func(t *testing.T) {
				block := map[string]any{"id": "omitted", "title": "OMITTEDTITLE", "datasetRef": "example-rows"}
				rows := []map[string]any{{"prefix": "OMITTEDPREFIX", "value": 0.125, "other": 0.25, "safe": "Retained value"}}
				if format == "date" {
					rows[0]["value"], rows[0]["other"] = "2026-01-15", "2026-01-16"
				} else if format == "datetime" {
					rows[0]["value"], rows[0]["other"] = "2026-01-15T09:30:00Z", "2026-01-16T10:00:00Z"
				} else {
					rows[0]["value"], rows[0]["other"] = "640x480", "320x240"
				}
				switch shape {
				case "table", "empty_table":
					block["kind"] = "tableBlock"
					block["columns"] = []any{map[string]any{"key": "prefix", "label": "OMITTEDFIRSTCOLUMN"}, map[string]any{"key": "value", "label": "Value", "format": format}}
					if shape == "empty_table" {
						rows = []map[string]any{}
					}
				case "primary_kpi":
					block["kind"], block["valueField"], block["valueLabel"] = "kpiBlock", "value", "OMITTEDPRIMARY"
					block["valueFormat"] = format
				case "secondary_kpi":
					block["kind"], block["valueField"], block["valueLabel"] = "kpiBlock", "value", "OMITTEDPRIMARY"
					block["secondaryField"], block["secondaryLabel"], block["secondaryFormat"] = "other", "OMITTEDSECONDARY", format
				}
				static047ExpectOmittedElement(t, block, rows)
			})
		}
	}
}

func TestStatic047SupportedFormatsRemainPresent(t *testing.T) {
	for _, format := range []string{"", "text", "id", "raw", "plain", "currency", "percent", "percentFraction", "integer", "compact", "compactNumber", "number", "number5"} {
		t.Run(format, func(t *testing.T) {
			blocks := []any{
				map[string]any{"id": "detail", "kind": "tableBlock", "title": "Supported table", "datasetRef": "example-rows", "columns": []any{
					map[string]any{"key": "name", "label": "Name"}, map[string]any{"key": "value", "label": "Value", "format": format},
				}},
				map[string]any{"id": "metric", "kind": "kpiBlock", "title": "Supported metric", "valueLabel": "Supported metric", "datasetRef": "example-rows", "valueField": "value", "valueFormat": format,
					"secondaryField": "other", "secondaryLabel": "Supported secondary", "secondaryFormat": format},
			}
			got := static047Present(t, static047Content(t, blocks, []map[string]any{{"name": "Retained row", "value": 42, "other": 7}}))
			for _, want := range []string{"#### Supported table", "| Retained row |", "**Supported metric:**", "**Supported secondary:**"} {
				if strings.Count(got.Text, want) != 1 {
					t.Fatalf("supported format %q lost or duplicated %q: %+v", format, want, got)
				}
			}
			if len(got.Diagnostics) != 0 || strings.Contains(got.Text, additionalNotice) {
				t.Fatalf("supported format %q introduced a limitation notice: %+v", format, got)
			}
		})
	}
}

func TestStatic047KPIBodyPresentationIsOmittedAtomically(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields map[string]any
	}{
		{"body", map[string]any{"presentationMode": "body"}},
		{"both", map[string]any{"presentationMode": "both"}},
		{"template", map[string]any{"bodyTemplate": "OMITTEDTEMPLATE: ${row.note}"}},
		{"card_with_template", map[string]any{"presentationMode": "card", "bodyTemplate": "OMITTEDTEMPLATE: ${row.note}"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block := map[string]any{"id": "omitted", "kind": "kpiBlock", "title": "OMITTEDTITLE", "valueLabel": "OMITTEDPRIMARY", "datasetRef": "example-rows", "valueField": "value", "bodyFormat": "markdown"}
			for key, value := range tc.fields {
				block[key] = value
			}
			static047ExpectOmittedElement(t, block, []map[string]any{{"value": 42, "note": "OMITTEDNOTE", "safe": "Retained value"}})
		})
	}
}

func TestStatic047CardKPIWithEmptyTemplateRemainsPresent(t *testing.T) {
	for _, fields := range []map[string]any{nil, {"presentationMode": "card"}, {"presentationMode": "card", "bodyFormat": "markdown", "bodyTemplate": ""}} {
		block := map[string]any{"id": "metric", "kind": "kpiBlock", "title": "Supported metric", "valueLabel": "Supported metric", "datasetRef": "example-rows", "valueField": "value"}
		for key, value := range fields {
			block[key] = value
		}
		got := static047Present(t, static047Content(t, []any{block}, []map[string]any{{"value": 42}}))
		if strings.Count(got.Text, "**Supported metric:** 42") != 1 || len(got.Diagnostics) != 0 {
			t.Fatalf("ordinary card KPI or empty template was omitted: fields=%v output=%+v", fields, got)
		}
	}
}

func TestStatic047TransformedTablesAreOmittedAtomically(t *testing.T) {
	for name, declaration := range map[string]any{
		"pivot":      map[string]any{"rowFields": []string{"prefix"}, "columnField": "category", "columnDomain": "observed", "values": []any{map[string]any{"field": "value", "label": "Value", "aggregate": "sum"}}},
		"hierarchy":  map[string]any{"keyField": "id", "parentField": "parent", "labelField": "prefix", "totals": map[string]any{"mode": "producer"}},
		"summaryRow": map[string]any{"datasetRef": "example-rows", "label": "OMITTEDSUMMARY"},
	} {
		t.Run(name, func(t *testing.T) {
			block := map[string]any{"id": "omitted", "kind": "tableBlock", "title": "OMITTEDTITLE", "datasetRef": "example-rows", "columns": []any{
				map[string]any{"key": "prefix", "label": "OMITTEDCOLUMN"}, map[string]any{"key": "value", "label": "Value"},
				map[string]any{"key": "id", "label": "ID"}, map[string]any{"key": "parent", "label": "Parent"}, map[string]any{"key": "category", "label": "Category"},
			}, name: declaration}
			static047ExpectOmittedElement(t, block, []map[string]any{{"id": "row1", "parent": nil, "prefix": "OMITTEDPREFIX", "category": "Current", "value": 42, "safe": "Retained value"}})
		})
	}
}
