package agent

import (
	"context"
	"strings"

	"github.com/viant/agently-core/genai/llm"
	toolmatcher "github.com/viant/agently-core/internal/tool/matcher"
	"github.com/viant/agently-core/protocol/mcpname"
	runtimediscovery "github.com/viant/agently-core/runtime/discovery"
	"github.com/viant/agently-core/runtime/toolselection"
	agenttool "github.com/viant/agently-core/service/agent/tool"
)

type selectedSourceResolutionKey struct{}
type automaticToolPolicyKey struct{}

// Automatic/default bundle policies match the authorized candidate catalog.
// Explicit workflow/runtime requirements and valid complete selections still
// resolve their schemas through the source; unrelated discovery cannot gate them.
func (s *Service) resolveTurnToolDefinitions(ctx context.Context, input *QueryInput, control agenttool.Selection) ([]llm.ToolDefinition, []llm.ToolDefinition, error) {
	selection := intakeSelection(input)
	catalogCtx := ctx
	// A completed observation in this turn already went through discovery.
	// Reuse principal-scoped metadata for the advisory list only. Required
	// and explicitly activated sources still resolve against the live source.
	if history, _ := ctx.Value(toolSelectionHistoryKey{}).(*toolSelectionHistory); history != nil && history.workspaceRead {
		catalogCtx = runtimediscovery.MergeMode(ctx, runtimediscovery.Mode{CachedCatalog: true})
	}
	candidates, err := s.discoverableToolDefinitions(catalogCtx, input)
	if err != nil {
		return nil, nil, err
	}
	available := map[string]bool{}
	for _, definition := range candidates {
		available[mcpname.Canonical(definition.Name)] = true
	}
	var selectedNames []string
	if selection != nil {
		valid := true
		for _, name := range selection.Names {
			name = strings.TrimSpace(name)
			if strings.ContainsAny(name, "*?[]") || !available[mcpname.Canonical(name)] {
				valid = false
				break
			}
		}
		if valid {
			selectedNames = append(selectedNames, selection.Names...)
		}
	}
	profile, err := s.selectedPromptProfileAny(ctx, input)
	if err != nil {
		return nil, nil, err
	}
	if state, ok := toolselection.FromContext(ctx); ok {
		for _, name := range state.SelectedNames() {
			if available[mcpname.Canonical(name)] {
				selectedNames = append(selectedNames, name)
			}
		}
	}
	required := agenttool.Merge(agenttool.FromPromptProfile(profile), runtimeToolRequirements(input), agenttool.Selection{Tools: selectedNames})
	strictCtx := runtimediscovery.MergeMode(ctx, runtimediscovery.Mode{ToolSurface: true, Required: true})
	strictCtx = context.WithValue(strictCtx, selectedSourceResolutionKey{}, true)
	explicit, err := s.resolveStructuredToolDefinitions(strictCtx, required)
	if err != nil {
		return nil, nil, err
	}
	// Fresh required definitions take precedence over advisory catalog copies.
	candidates = dedupeDefinitions(append(explicit, candidates...))
	// Only promote reads already available to this principal. Never persist a
	// window hint as a selection in conversation or tool history.
	if input != nil && intakeToolSelectionHint(input) == nil && profile == nil &&
		len(input.ToolsAllowed) == 0 && len(input.ToolBundles) == 0 &&
		available[mcpname.Canonical(workspacePeekTool)] && available[mcpname.Canonical(workspaceListTool)] {
		if err := s.prepareWorkspaceReads(ctx, input); err != nil {
			return nil, nil, err
		}
		if len(bindingWorkspaceRefs(ctx)) > 0 {
			selectedNames = append(selectedNames, workspacePeekTool, workspaceListTool)
		}
	}
	// Exact promotion also applies policies owned by unselected discovery bundles.
	promoted, err := s.promoteDiscoveredTools(ctx, nil, candidates, selectedNames)
	if err != nil {
		return nil, nil, err
	}
	candidates = dedupeDefinitions(append(promoted, candidates...))
	matched, err := s.resolveStructuredToolDefinitionsWithMatcher(context.WithValue(ctx, automaticToolPolicyKey{}, true), control, func(_ context.Context, pattern string) ([]*llm.ToolDefinition, error) {
		var result []*llm.ToolDefinition
		for i := range candidates {
			if toolmatcher.Match(pattern, candidates[i].Name) {
				result = append(result, &candidates[i])
			}
		}
		return result, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return dedupeDefinitions(append(append(matched, promoted...), explicit...)), candidates, nil
}
