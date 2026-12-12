package workspace

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestCapturedNavigationGroupsPreserveOriginalLayoutOwners(t *testing.T) {
	raw := []byte(`version: 1
id: example
left:
  navigation:
    presentation: sections
    groups:
      - id: review
        title: Review
        icon: lucide:chart-no-axes-column
        items:
          - applicationId: library
            menuPath: [records, list]
            title: Record list
          - providerIdentity: another-publisher
            applicationId: unavailable
            menuPath: [not-admitted]
applications:
  - id: library
    title: Library
    scope: {keys: [recordId]}
    menus:
      - id: records
        title: Records
        children:
          - id: list
            title: Original list
            action:
              type: window
              windowKey: recordList
              parameterBindings:
                RecordId: {from: recordId, optional: true}
`)
	h := &MetadataHandler{}
	if err := h.SetCapturedLayout(t.TempDir(), "example", raw, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	result, err := h.Layout(context.Background(), &LayoutRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Layout.Applications) != 1 || result.Layout.Applications[0].ID != "library" {
		t.Fatal("presentation references changed admitted applications")
	}
	app := result.Layout.Applications[0]
	if app.Scope == nil || len(app.Scope.Keys) != 1 || app.Scope.Keys[0] != "recordId" || app.Menus[0].Children[0].Title != "Original list" {
		t.Fatal("presentation references reparented or relabeled original metadata")
	}
	group := result.Layout.Left.Navigation.Groups[0]
	if len(group.Items) != 2 || group.Items[0].MenuPath[1] != "list" || group.Items[1].ProviderIdentity != "another-publisher" {
		t.Fatal("typed reference transport changed")
	}
	encoded, err := json.Marshal(result)
	if err != nil || !strings.Contains(string(encoded), `"menuPath":["records","list"]`) {
		t.Fatalf("group references missing in native JSON response: %v", err)
	}
	if app.Menus[0].Children[0].Action.ParameterBindings["RecordId"] == nil {
		t.Fatal("original action bindings changed")
	}
}

func TestNavigationGroupConfigurationIsOptionalAndDoesNotResolveAccess(t *testing.T) {
	legacy := &Layout{Version: 1, ID: "example", Left: &LayoutLeft{Navigation: &LayoutNavigation{Presentation: "sections"}}}
	if err := validateLayout(legacy); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(legacy)
	if err != nil || strings.Contains(string(encoded), `"groups"`) {
		t.Fatal("omitted grouping changed legacy response")
	}
	legacy.Left.Navigation.Groups = []LayoutNavigationGroup{{ID: "review", Title: "Review", Items: []LayoutNavigationItem{{ProviderIdentity: "not-connected", ApplicationID: "not-admitted", MenuPath: []string{"not-admitted"}}}}}
	if err := validateLayout(legacy); err != nil {
		t.Fatalf("reference validation must not perform discovery or admission: %v", err)
	}
	if len(legacy.Applications) != 0 {
		t.Fatal("a group reference synthesized an application")
	}
}

func TestNavigationGroupsRejectOnlyMalformedPresentationStructure(t *testing.T) {
	for _, groups := range [][]LayoutNavigationGroup{
		{{Title: "Missing ID"}},
		{{ID: "review", Title: "Review"}, {ID: "review", Title: "Duplicate"}},
		{{ID: "review", Title: "Review", Items: []LayoutNavigationItem{{MenuPath: []string{"records"}}}}},
		{{ID: "review", Title: "Review", Items: []LayoutNavigationItem{{ApplicationID: "library"}}}},
		{{ID: "review", Title: "Review", Items: []LayoutNavigationItem{{ApplicationID: "library", MenuPath: []string{"records", ""}}}}},
	} {
		layout := &Layout{Version: 1, ID: "example", Left: &LayoutLeft{Navigation: &LayoutNavigation{Groups: groups}}}
		if validateLayout(layout) == nil {
			t.Fatalf("accepted malformed group structure: %#v", groups)
		}
	}
}
