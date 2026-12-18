package slack

import (
	"strings"
	"testing"
)

func TestBadgesReportTextUsesNativeValuesAndOrder(t *testing.T) {
	blocks := []any{map[string]any{"id": "badges", "kind": "badgesBlock", "title": "Checks", "datasetRef": "example-rows", "items": []any{
		map[string]any{"id": "launch", "label": "Launch", "valueField": "launch"},
		map[string]any{"id": "capture", "label": "Capture", "valueField": "capture", "rules": []any{map[string]any{"value": "done", "label": "Captured", "tone": "success"}}},
		map[string]any{"id": "verdict", "label": "Visual verdict", "valueField": "verdict"},
	}}}
	got := static047Present(t, static047Content(t, blocks, []map[string]any{{"launch": "running", "capture": "done", "verdict": "unknown_visual"}, {"launch": "IGNORE_SECOND_ROW"}}))
	previous := -1
	for _, want := range []string{"#### Checks", "- **Launch:** running", "- **Capture:** Captured", "- **Visual verdict:** unknown\\_visual"} {
		at := strings.Index(got.Text, want)
		if at <= previous || strings.Count(got.Text, want) != 1 {
			t.Fatalf("missing or reordered %q: %s", want, got.Text)
		}
		previous = at
	}
	if len(got.Diagnostics) != 0 || strings.Contains(got.Text, "IGNORE_SECOND_ROW") {
		t.Fatalf("unexpected output: %+v", got)
	}
}

func TestLiteralBadgesNeedNoDataset(t *testing.T) {
	block := map[string]any{"id": "literal", "kind": "badgesBlock", "title": "Literal", "items": []any{
		map[string]any{"id": "a", "label": "First *label*", "value": "a|b\nnext"},
		map[string]any{"id": "b", "label": "Missing", "value": nil},
		map[string]any{"id": "c", "label": "Zero", "value": 0},
	}}
	content := static047Fence(t, "forge-report", map[string]any{"version": 1, "id": "literal", "sequence": 1, "mode": "start", "grammar": "report-document-v1", "blocks": []any{block}}) + static047Fence(t, "forge-report", map[string]any{"version": 1, "id": "literal", "sequence": 2, "mode": "commit"})
	got := static047Present(t, content)
	for _, want := range []string{"#### Literal", "First \\*label\\*", "a\\|b next", "**Missing:** —", "**Zero:** 0"} {
		if !strings.Contains(got.Text, want) {
			t.Fatalf("missing %q in %s", want, got.Text)
		}
	}
	if len(got.Diagnostics) != 0 {
		t.Fatalf("unexpected limitation: %+v", got)
	}
}

func TestUnsupportedBadgesOmitWholeBlockAndRetainNeighbors(t *testing.T) {
	for _, extra := range []map[string]any{{"displayKey": "other"}, {"displayValueMap": map[string]any{"x": "Mapped"}}, {"labelMode": "field"}, {"value": map[string]any{"nested": true}}} {
		item := map[string]any{"id": "bad", "label": "OMIT-BADGE", "value": "x"}
		for k, v := range extra {
			item[k] = v
		}
		blocks := []any{map[string]any{"id": "before", "kind": "markdownBlock", "markdown": "Before."}, map[string]any{"id": "badges", "kind": "badgesBlock", "title": "OMIT-TITLE", "items": []any{map[string]any{"id": "good", "label": "OMIT-GOOD", "value": "literal"}, item}}, map[string]any{"id": "after", "kind": "markdownBlock", "markdown": "After."}}
		got := static047Present(t, static047Content(t, blocks, []map[string]any{}))
		if strings.Contains(got.Text, "OMIT-") || !strings.Contains(got.Text, "Before.") || !strings.Contains(got.Text, "After.") || len(got.Diagnostics) == 0 {
			t.Fatalf("atomic omission: %+v", got)
		}
	}
}

func TestBadgesMissingSourceDoesNotBorrowOtherReports(t *testing.T) {
	block := map[string]any{"id": "status", "kind": "badgesBlock", "datasetRef": "example-rows", "title": "MISSING-STATUS", "items": []any{map[string]any{"id": "state", "label": "MISSING-LABEL", "valueField": "state"}}}
	first := static047Start(t, "missing", "Missing", []any{block}) + static047Fence(t, "forge-report", map[string]any{"version": 1, "id": "missing", "sequence": 2, "mode": "commit"})
	good := map[string]any{"id": "status", "kind": "badgesBlock", "datasetRef": "example-rows", "title": "Available status", "items": []any{map[string]any{"id": "state", "label": "State", "valueField": "state"}}}
	got := static047Present(t, first+static047Content(t, []any{good}, []map[string]any{{"state": "ready"}}))
	if strings.Contains(got.Text, "MISSING-") || strings.Count(got.Text, "**State:** ready") != 1 || len(got.Diagnostics) == 0 {
		t.Fatalf("badges source ownership: %+v", got)
	}
	empty := static047Present(t, static047Content(t, []any{good}, []map[string]any{}))
	if !strings.Contains(empty.Text, "**State:** —") || len(empty.Diagnostics) != 0 {
		t.Fatalf("empty dataset changed native badge missing-value semantics: %+v", empty)
	}
}
