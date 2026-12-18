package slack

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"

	"github.com/viant/agently-core/sdk"
	"github.com/viant/forge/backend/reporting/fenced"
)

// Conversion is atomic per block: callers append only a complete successful
// result. Presentation limitations never reject or mutate the source report.
func presentStaticBlock(report *sdk.RenderedReportAssembly, source map[string]json.RawMessage) (string, bool) {
	raw, err := json.Marshal(source)
	if err != nil {
		return "", false
	}
	var block map[string]any
	if !decodeStaticJSON(raw, &block) {
		return "", false
	}
	kind := textField(source, "kind")
	var rows []map[string]any
	// Literal badges do not require a datasource. A declared source still
	// uses the same report-owned static dataset path as tables and KPIs.
	if kind != "badgesBlock" || block["datasetRef"] != nil && block["datasetRef"] != "" {
		ref, ok := block["datasetRef"].(string)
		if !ok {
			return "", false
		}
		data := report.DataSources[strings.TrimSpace(ref)]
		if data == nil || data.Format != "" && !strings.EqualFold(data.Format, "json") {
			return "", false
		}
		// The first supported shape is a static JSON array of records. The native
		// assembler has already handled replace/append/patch and source ownership.
		payload := bytes.TrimSpace(data.Payload)
		if len(payload) == 0 || payload[0] != '[' {
			return "", false
		}
		if !decodeStaticJSON(payload, &rows) {
			return "", false
		}
		for _, row := range rows {
			if row == nil {
				return "", false
			}
		}
	}

	if !staticStringFields(block, "datasetRef", "title") {
		return "", false
	}
	if kind == "kpiBlock" && (len(rows) > 1 || unsupportedStaticKPI(block)) {
		return "", false
	}
	filled, err := fenced.FillStaticBlock(block, rows)
	if err != nil {
		return "", false
	}
	content, ok := filled["content"].(map[string]any)
	if !ok {
		return "", false
	}
	if kind == "tableBlock" {
		return staticTable(block, content)
	}
	if kind == "badgesBlock" {
		return staticBadges(block, content)
	}
	return staticKPI(content)
}

func decodeStaticJSON(raw []byte, target any) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	return decoder.Decode(target) == nil && decoder.Decode(new(any)) == io.EOF
}

func unsupportedStaticKPI(block map[string]any) bool {
	if !staticStringFields(block, "valueField", "valueKey", "valueLabel", "valueFormat", "suffix", "description", "secondaryField", "secondaryLabel", "secondaryFormat", "rowSelector", "presentationMode", "bodyTemplate") {
		return true
	}
	mode, _ := block["presentationMode"].(string)
	template, _ := block["bodyTemplate"].(string)
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != "" && mode != "card" || strings.TrimSpace(template) != "" {
		return true
	}
	// These declarations need calculation or an independently resolved source.
	// Never silently substitute a value from the primary row.
	for _, key := range []string{"secondaryDatasetRef", "secondaryCalculation", "secondaryVisibleWhen", "secondaryDisplayKey", "secondaryDisplayValueMap"} {
		if value := block[key]; value != nil && value != "" {
			return true
		}
	}
	selector, ok := block["rowSelector"].(string)
	return block["rowSelector"] != nil && !ok || selector != "" && !strings.EqualFold(selector, "firstrow")
}

func staticTable(block, content map[string]any) (string, bool) {
	// These modes change the meaning of rows or add a separate summary. A flat
	// projection would silently lose part of the element instead of omitting it.
	if block["pivot"] != nil || block["hierarchy"] != nil || block["summaryRow"] != nil {
		return "", false
	}
	declared, ok := block["columns"].([]any)
	columns, resolved := content["columns"].([]map[string]any)
	if !ok || !resolved || len(columns) == 0 || len(columns) != len(declared) {
		return "", false
	}
	var headers, separators []string
	for i, column := range columns {
		definition, ok := declared[i].(map[string]any)
		if !ok || !staticStringFields(definition, "key", "label", "sourceKey", "displayKey", "format", "align") || definition["displayValueMap"] != nil {
			return "", false
		}
		key, ok := column["key"].(string)
		label, labelOK := column["label"].(string)
		if !ok || strings.TrimSpace(key) == "" || !labelOK || strings.TrimSpace(label) == "" {
			return "", false
		}
		format, _ := column["format"].(string)
		if _, supported := fenced.FormatTextValue(nil, format); !supported {
			return "", false
		}
		headers = append(headers, staticLiteral(label))
		separator := "---"
		switch column["align"] {
		case "left":
			separator = ":---"
		case "right":
			separator = "---:"
		case "center":
			separator = ":---:"
		}
		separators = append(separators, separator)
	}
	var lines []string
	if title, _ := block["title"].(string); title != "" {
		lines = append(lines, "#### "+staticLiteral(title), "")
	}
	rows, ok := content["resolvedRows"].([]any)
	if !ok {
		return "", false
	}
	if len(rows) == 0 {
		return strings.Join(append(lines, "No data."), "\n"), true
	}
	lines = append(lines, staticTableRow(headers), staticTableRow(separators))
	for _, value := range rows {
		row, ok := value.(map[string]any)
		if !ok {
			return "", false
		}
		cells, ok := row["cells"].([]any)
		if !ok || len(cells) != len(columns) {
			return "", false
		}
		var texts []string
		for i, raw := range cells {
			cell, ok := raw.(map[string]any)
			if !ok {
				return "", false
			}
			format, _ := columns[i]["format"].(string)
			text, ok := fenced.FormatTextValue(cell["displayValue"], format)
			if !ok {
				return "", false
			}
			texts = append(texts, staticLiteral(text))
		}
		lines = append(lines, staticTableRow(texts))
	}
	return strings.Join(lines, "\n"), true
}

func staticTableRow(cells []string) string { return "| " + strings.Join(cells, " | ") + " |" }

func staticKPI(content map[string]any) (string, bool) {
	field, ok := content["valueField"].(string)
	if !ok || strings.TrimSpace(field) == "" {
		return "", false
	}
	label, _ := content["valueLabel"].(string)
	title, _ := content["title"].(string)
	if label == "" {
		label = title
	}
	if label == "" {
		label = field
	}
	format, _ := content["valueFormat"].(string)
	value, ok := fenced.FormatTextValue(content["value"], format)
	if !ok {
		return "", false
	}
	suffix, _ := content["suffix"].(string)
	lines := []string{"**" + staticLiteral(label) + ":** " + staticLiteral(value+suffix)}
	if title != "" && title != label {
		lines = append([]string{"#### " + staticLiteral(title)}, lines...)
	}
	if description, _ := content["description"].(string); description != "" {
		lines = append(lines, staticLiteral(description))
	}
	if secondary, _ := content["secondaryField"].(string); secondary != "" {
		label, _ := content["secondaryLabel"].(string)
		if label == "" {
			label = secondary
		}
		format, _ := content["secondaryFormat"].(string)
		value, ok := fenced.FormatTextValue(content["secondaryValue"], format)
		if !ok {
			return "", false
		}
		lines = append(lines, "**"+staticLiteral(label)+":** "+staticLiteral(value))
	}
	return strings.Join(lines, "\n\n"), true
}

func staticStringFields(block map[string]any, names ...string) bool {
	for _, name := range names {
		if value := block[name]; value != nil {
			if _, ok := value.(string); !ok {
				return false
			}
		}
	}
	return true
}

func staticLiteral(value string) string {
	value = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(value)
	return strings.ReplaceAll(escapeDisplayName(value), "|", "\\|")
}
