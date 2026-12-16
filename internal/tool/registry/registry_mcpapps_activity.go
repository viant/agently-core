package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/viant/agently-core/runtime/mcpapps"
	"github.com/viant/agently-core/runtime/requestctx"
	mcpschema "github.com/viant/mcp-protocol/schema"
)

// The renderer resource comes from the configured tool catalog under the
// effective principal. Response metadata and client JSON cannot select it.
func (r *Registry) resolveMCPAppBinding(ctx context.Context, server, method string, exactQualified bool) (*mcpapps.AppBinding, bool, error) {
	if r.mgr == nil {
		return nil, false, nil
	}
	var tools []mcpschema.Tool
	if r.isInternalServer(server) || r.isPublicToolCatalog(ctx, server) {
		r.mu.RLock()
		if entry := r.cache[server+"/"+method]; entry != nil && entry.mcpDef.Name == method && entry.def.Name == server+"/"+method {
			tools = append(tools, entry.mcpDef)
		}
		r.mu.RUnlock()
	} else if exactQualified {
		// The destination is already explicit. Optional presentation metadata
		// may come from the caller's prepared index, never a new tools/list.
		if _, ok := r.mgr.(toolCatalogSelector); !ok {
			return nil, false, nil
		}
		var err error
		_, tools, err = r.cachedManagerCatalogSelection(ctx, server, []string{method}, true)
		if err != nil {
			return nil, false, err
		}
	} else {
		if !r.hasObservedCatalog(ctx, server) {
			return nil, false, nil
		}
		var err error
		tools, err = r.selectedServerTools(ctx, server, method)
		if err != nil {
			return nil, false, err
		}
	}
	resourceURI := ""
	for _, tool := range tools {
		if tool.Name != method {
			continue
		}
		data, _ := json.Marshal(tool)
		var catalog struct {
			Meta struct {
				UI struct {
					URI string `json:"resourceUri"`
				} `json:"ui"`
			} `json:"_meta"`
		}
		if json.Unmarshal(data, &catalog) == nil {
			resourceURI = catalog.Meta.UI.URI
		}
		break
	}
	if !strings.HasPrefix(resourceURI, "ui://") {
		return nil, false, nil
	}
	// Privacy applies even for ordinary native clients without an AG-UI renderer.
	if !mcpapps.HasActivityEmitter(ctx) || mcpapps.Active(ctx) {
		return nil, true, nil
	}
	options, err := r.mgr.Options(ctx, server)
	if err != nil || options == nil || options.ClientOptions == nil {
		return nil, true, fmt.Errorf("configured MCP app server unavailable")
	}
	hash, err := mcpapps.ServerHash(options.Transport.Type, options.Transport.URL)
	if err != nil {
		// The pinned public renderer identifies HTTP/SSE servers. Other native
		// transports keep their tool behavior and private result separation.
		return nil, true, nil
	}
	turn, ok := requestctx.TurnMetaFromContext(ctx)
	if !ok || turn.ConversationID == "" {
		return nil, true, fmt.Errorf("MCP app requires trusted native turn")
	}
	app := &mcpapps.AppBinding{ThreadID: turn.ConversationID, NativeTurnID: turn.TurnID, InvocationID: requestctx.InvocationIDFromContext(ctx), ServerID: server, ServerHash: hash, ResourceURI: resourceURI}
	return app, true, nil
}

func publishMCPAppActivity(ctx context.Context, app *mcpapps.AppBinding, result *mcpschema.CallToolResult, args map[string]interface{}) error {
	if app == nil || result == nil {
		return nil
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if len(raw) > 4<<20 {
		return fmt.Errorf("MCP Apps host result exceeds 4MiB")
	}
	input, err := json.Marshal(args)
	if err != nil {
		return err
	}
	return mcpapps.EmitActivity(ctx, *app, raw, input)
}
