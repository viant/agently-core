package tool

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	authctx "github.com/viant/agently-core/internal/auth"
	dsproto "github.com/viant/agently-core/protocol/datasource"
	"github.com/viant/agently-core/protocol/mcp/config"
	"github.com/viant/agently-core/service/datasource"
	"github.com/viant/forge/backend/types"
	schema "github.com/viant/mcp-protocol/schema"
	client "github.com/viant/mcp/client"
)

type exactDispatchClient struct {
	discoveryListClient
	listCalls int
	callNames []string
	result    *schema.CallToolResult
}

func (c *exactDispatchClient) ListTools(context.Context, *string, ...client.RequestOption) (*schema.ListToolsResult, error) {
	c.listCalls++
	return nil, errors.New("tool discovery must not run during exact dispatch")
}

func (c *exactDispatchClient) CallTool(_ context.Context, params *schema.CallToolRequestParams, _ ...client.RequestOption) (*schema.CallToolResult, error) {
	c.callNames = append(c.callNames, params.Name)
	if c.result != nil {
		return c.result, nil
	}
	return &schema.CallToolResult{}, nil
}

func TestPublishedDatasourceUsesExactMCPDispatch(t *testing.T) {
	t.Setenv("AGENTLY_MCP_SERVERS", "external")
	remote := &exactDispatchClient{result: &schema.CallToolResult{
		Content: []schema.CallToolResultContentElem{schema.TextContent{Type: "text", Text: `{"items":[{"name":"example"}]}`}},
	}}
	manager := &discoveryManagerStub{
		options: &config.MCPClient{ToolsListVisibility: config.ToolsListVisibilityPrivate},
		getFunc: func(_, server string) (client.Interface, error) {
			require.Equal(t, "external", server)
			return remote, nil
		},
	}
	registry := &Registry{mgr: manager, cache: map[string]*toolCacheEntry{}, discoveryShared: map[string]discoveryIdentity{
		"external|earlier-scope": {userID: "alice", catalogSeen: true},
	}}
	service := datasource.New(datasource.Options{Executor: registry})
	source := &dsproto.DataSource{
		ID:         "items",
		DataSource: types.DataSource{Selectors: &types.Selectors{Data: "items"}},
		Backend:    &dsproto.Backend{Kind: dsproto.BackendMCPTool, Service: "external", Method: "literal.tool"},
	}
	ctx := authctx.WithUserInfo(t.Context(), &authctx.UserInfo{Subject: "alice"})
	for range 2 {
		result, err := service.FetchPublished(ctx, source, nil, nil)
		require.NoError(t, err)
		require.Equal(t, []map[string]interface{}{{"name": "example"}}, result.Rows)
	}
	source.Operations = map[string]*dsproto.Operation{"update": {
		Backend: &dsproto.Backend{Kind: dsproto.BackendMCPTool, Service: "external", Method: "items.update"},
	}}
	_, err := service.OperatePublished(ctx, source, "update", nil, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"literal.tool", "literal.tool", "items.update"}, remote.callNames)
	failed := true
	remote.result = &schema.CallToolResult{IsError: &failed, StructuredContent: map[string]any{"code": 403}}
	_, err = service.FetchPublished(ctx, source, nil, nil)
	var denied *dsproto.UpstreamAuthorizationError
	require.ErrorAs(t, err, &denied)
	require.Equal(t, 403, denied.Status)
	require.Len(t, remote.callNames, 4)
	require.Zero(t, remote.listCalls)
}

func TestExactMCPDispatchDoesNotRediscoverPrivateCatalog(t *testing.T) {
	t.Setenv("AGENTLY_MCP_SERVERS", "external")
	remote := &exactDispatchClient{}
	manager := &discoveryManagerStub{
		options: &config.MCPClient{ToolsListVisibility: config.ToolsListVisibilityPrivate},
		getFunc: func(_, server string) (client.Interface, error) {
			require.Equal(t, "external", server)
			return remote, nil
		},
	}
	r := &Registry{
		mgr:   manager,
		cache: map[string]*toolCacheEntry{},
		discoveryShared: map[string]discoveryIdentity{
			"external|prior-conversation": {userID: "alice", catalogSeen: true},
		},
	}
	ctx := authctx.WithUserInfo(context.Background(), &authctx.UserInfo{Subject: "alice"})
	require.NoError(t, r.PreflightCredential(ctx, "external:literal.tool"))
	for i := 0; i < 2; i++ {
		_, err := r.ExecuteExactJSON(ctx, "external:literal.tool", map[string]interface{}{"term": "example"}, "")
		require.NoError(t, err)
	}
	require.Equal(t, []string{"literal.tool", "literal.tool"}, remote.callNames)
	require.Zero(t, remote.listCalls)
}

func TestExactNamespaceMCPDispatchPreservesResourceIdentity(t *testing.T) {
	const server = "mcp://catalog/nested/connection"
	t.Setenv("AGENTLY_MCP_SERVERS", server)
	remote := &exactDispatchClient{}
	manager := &discoveryManagerStub{
		options: &config.MCPClient{ToolsListVisibility: config.ToolsListVisibilityPrivate},
		getFunc: func(_, actual string) (client.Interface, error) {
			require.Equal(t, server, actual)
			return remote, nil
		},
	}
	r := &Registry{mgr: manager, cache: map[string]*toolCacheEntry{}, discoveryShared: map[string]discoveryIdentity{
		server + "|prior-conversation": {userID: "alice", catalogSeen: true},
	}}
	ctx := authctx.WithUserInfo(context.Background(), &authctx.UserInfo{Subject: "alice"})
	for _, method := range []string{"literal.tool", "nested/tool:operation"} {
		name := server + ":" + method
		require.NoError(t, r.PreflightCredential(ctx, name))
		_, err := r.ExecuteExactJSON(ctx, name, map[string]interface{}{"unchanged": true}, "")
		require.NoError(t, err)
		_, err = r.Execute(ctx, name, nil)
		require.NoError(t, err)
	}
	require.Equal(t, []string{"literal.tool", "literal.tool", "nested/tool:operation", "nested/tool:operation"}, remote.callNames)
	require.Zero(t, remote.listCalls, "exact namespace routing must reuse the existing catalog")
}

func TestPublishedDatasourceClientRecovery(t *testing.T) {
	t.Setenv("AGENTLY_MCP_SERVERS", "external")
	for _, tc := range []struct {
		name             string
		failure          error
		action           bool
		gets, reconnects int
	}{
		{"retired lease", errors.New("mcp manager: client is closed"), false, 2, 0},
		{"broken stream", errors.New("stream error: INTERNAL_ERROR"), false, 1, 1},
		{"operation", errors.New("stream error: INTERNAL_ERROR"), true, 1, 0},
		{"cancellation", context.Canceled, false, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed := &scriptedCallClient{err: tc.failure}
			fresh := &exactDispatchClient{result: textToolResult(`{"items":[{"id":1}]}`)}
			gets := 0
			manager := &discoveryManagerStub{options: &config.MCPClient{ToolsListVisibility: config.ToolsListVisibilityPrivate},
				getFunc: func(_, server string) (client.Interface, error) {
					gets++
					if gets == 1 {
						return failed, nil
					}
					return fresh, nil
				},
				reconnectFunc: func(_, server string) (client.Interface, error) { return fresh, nil },
			}
			registry := &Registry{mgr: manager, cache: map[string]*toolCacheEntry{}}
			service := datasource.New(datasource.Options{Executor: registry})
			source := &dsproto.DataSource{ID: "items", DataSource: types.DataSource{Selectors: &types.Selectors{Data: "items"}}, Backend: &dsproto.Backend{Kind: dsproto.BackendMCPTool, Service: "external", Method: "literal.tool"}}
			if tc.action {
				source.Operations = map[string]*dsproto.Operation{"update": {Backend: source.Backend}}
				_, err := service.OperatePublished(t.Context(), source, "update", nil, nil)
				require.ErrorIs(t, err, tc.failure)
				require.True(t, failed.options.NoRetry)
			} else {
				out, err := service.FetchPublished(t.Context(), source, nil, nil)
				if tc.failure == context.Canceled {
					require.ErrorIs(t, err, context.Canceled)
				} else {
					require.NoError(t, err)
					require.Len(t, out.Rows, 1)
					require.Equal(t, []string{"literal.tool"}, fresh.callNames)
				}
			}
			require.Len(t, manager.getCalls, tc.gets)
			require.Len(t, manager.reconnectCalls, tc.reconnects)
			require.Zero(t, fresh.listCalls)
		})
	}
}
