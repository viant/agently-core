package sdk

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	dsproto "github.com/viant/agently-core/protocol/datasource"
	identity "github.com/viant/agently-core/protocol/resource"
	uidata "github.com/viant/agently-core/protocol/tool/service/ui/datasource"
	"github.com/viant/agently-core/runtime/requestctx"
	"github.com/viant/agently-core/sdk/api"
	provider "github.com/viant/agently-core/service/primitiveprovider"
	uireg "github.com/viant/agently-core/service/ui/window/registry"
	"github.com/viant/forge/backend/types"
)

func TestPublishedWindowReadRevalidatesBinding(t *testing.T) {
	registry, opens, revoked := cohortTestRegistry(t, func(context.Context, *dsproto.DataSource, map[string]interface{}, map[string]any) (*api.FetchDatasourceOutput, error) {
		t.Fatal("snapshot read called producer")
		return nil, nil
	})
	ctx := cohortTestContext("alice", "session-1")
	read := func(ctx context.Context, client, key string, at time.Time) (bool, error) {
		_, matched, err := registry.ReadPublishedWindow(ctx, client, "window-1", key, at)
		return matched, err
	}
	const key = "window://catalog/connectors"
	now := time.Now()
	for _, other := range []context.Context{cohortTestContext("other", "session-1"), cohortTestContext("alice", "session-2")} {
		found, err := read(other, "client-1", key, now)
		require.NoError(t, err)
		require.False(t, found)
	}
	_, err := read(ctx, "other", key, now)
	require.ErrorIs(t, err, identity.ErrResourceDenied)
	_, err = read(ctx, "client-1", "window://catalog/other", now)
	require.ErrorIs(t, err, identity.ErrResourceDenied)
	_, err = read(ctx, "client-1", key, time.Time{})
	require.ErrorIs(t, err, identity.ErrResourceDenied)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = read(cancelled, "client-1", key, now)
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, *opens)
	found, err := read(ctx, "client-1", key, now)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 1, *opens)
	*revoked = true
	_, err = read(ctx, "client-1", key, now)
	require.ErrorIs(t, err, context.Canceled)
	*revoked = false
	require.NoError(t, registry.Forget(ctx, "window-1", "published-hash"))
	found, err = read(ctx, "client-1", key, now)
	require.NoError(t, err)
	require.False(t, found)
}

func TestPublishedWindowSnapshotReadThroughBridge(t *testing.T) {
	const clientID = "reader-client"
	const windowID = "example-instance"
	const key = "window://catalog/grid"
	service := provider.NewService(&provider.Config{NamespaceResolver: func(context.Context) (provider.NamespaceIdentity, error) {
		return provider.NamespaceIdentity{Namespace: "reader", SessionBound: true}, nil
	}})
	server := httptest.NewServer(http.HandlerFunc(service.Hub().ServeHTTPRPC))
	defer server.Close()
	session := ""
	rpc := func(method string, data any) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": map[string]any{"clientId": clientID, "data": data}})
		require.NoError(t, err)
		req, err := http.NewRequest("POST", server.URL, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
		}
		resp, err := server.Client().Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, 200, resp.StatusCode)
		var response struct {
			Result struct {
				OK bool `json:"ok"`
			} `json:"result"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&response))
		require.True(t, response.Result.OK)
		if session == "" {
			session = resp.Header.Get("Mcp-Session-Id")
		}
		require.NotEmpty(t, session)
	}
	target := &types.WindowTarget{Platform: "web"}
	variant := &types.WindowResourceVariant{Window: &types.Window{ResourceTarget: target}, DataSources: map[string]json.RawMessage{"items": json.RawMessage(`{"id":"items"}`)}}
	for _, name := range []string{"a_empty", "b_table", "c_failed", "empty_success", "zero"} {
		variant.DataSources[name] = json.RawMessage(`{}`)
	}
	hash := "first"
	registry := NewPublishedWindowBindings(func(context.Context, string, string, *types.WindowTarget) (*types.WindowResourceVariant, string, error) {
		return variant, hash, nil
	}, func(context.Context, *dsproto.DataSource, map[string]interface{}, map[string]any) (*api.FetchDatasourceOutput, error) {
		t.Fatal("peek must read the snapshot without fetching rows")
		return nil, nil
	}, func(context.Context) (string, error) { return "reader", nil })
	service.SetPublishedWindowReader(registry)
	tools := uidata.New(service)
	list, err := tools.Method("list")
	require.NoError(t, err)
	peek, err := tools.Method("peek")
	require.NoError(t, err)
	ctx := requestctx.WithPreferredUIClientID(requestctx.WithConversationID(context.Background(), "thread"), clientID)
	rpc("ui.hello", nil)
	bind := func() {
		require.NoError(t, registry.Bind(requestctx.WithUIBridgeSessionID(ctx, session), clientID, windowID, "example", key, hash, variant))
	}
	bind()
	snap := map[string]any{"conversationId": "thread", "windows": []any{map[string]any{"conversationId": "thread", "windowId": windowID, "windowKey": key, "presentation": "hosted", "dataSources": map[string]any{
		"empty_success": map[string]any{"control": map[string]any{"loaded": true}, "collection": []any{}},
		"a_empty":       map[string]any{"metrics": map[string]any{}, "collection": []any{}, "selection": map[string]any{"rowIndex": -1, "selected": []any{}}},
		"c_failed":      map[string]any{"control": map[string]any{"error": map[string]any{"message": "unavailable"}}},
		"b_table":       map[string]any{"collection": []any{map[string]any{"id": 1}}},
		"zero":          map[string]any{"metrics": 0},
		"items":         map[string]any{"metrics": map[string]any{"count": 3, "password": "sensitive"}},
		"undeclared":    map[string]any{"metrics": map[string]any{"total": 5}},
	}}}}
	rpc("ui.snapshot", snap)
	bind() // Unchanged metadata can return a 304 without a fresh snapshot.
	var names uidata.ListOutput
	require.NoError(t, list(ctx, &uidata.ListInput{WindowID: windowID}, &names))
	require.Equal(t, []string{"a_empty", "b_table", "c_failed", "empty_success", "items", "zero"}, names.DataSourceRefs)
	windows := uireg.New(service)
	for i := 0; i < 2; i++ {
		refs, err := windows.PublishedDataSourceFields(ctx, "thread", clientID, windowID, key)
		require.NoError(t, err)
		require.Equal(t, map[string][]string{"items": {"metrics"}, "zero": {"metrics"}, "b_table": {"collection"}, "c_failed": {"control.error"}, "empty_success": {"control.loaded"}}, refs)
	}
	_, err = windows.PublishedDataSourceFields(requestctx.WithPreferredUIClientID(ctx, "another-client"), "thread", clientID, windowID, key)
	require.ErrorIs(t, err, identity.ErrResourceDenied)
	input := &uidata.PeekInput{WindowID: windowID, DataSourceRef: "items"}
	var out uidata.PeekOutput
	require.NoError(t, peek(ctx, input, &out))
	require.NotNil(t, out.Snapshot)
	require.EqualValues(t, 3, out.Snapshot.Metrics.(map[string]any)["count"])
	require.True(t, out.ReadRedacted)
	require.Error(t, peek(ctx, &uidata.PeekInput{WindowID: windowID, DataSourceRef: "undeclared"}, &uidata.PeekOutput{}))
	require.Error(t, peek(requestctx.WithConversationID(ctx, "other"), input, &uidata.PeekOutput{}))
	require.Error(t, peek(requestctx.WithUIBridgeSessionID(ctx, "other"), input, &uidata.PeekOutput{}))
	hash = "second"
	require.ErrorIs(t, peek(ctx, input, &uidata.PeekOutput{}), identity.ErrResourceStale)
	bind()
	require.ErrorIs(t, peek(ctx, input, &uidata.PeekOutput{}), identity.ErrResourceStale)
	rpc("ui.snapshot", snap)
	require.NoError(t, peek(ctx, input, &uidata.PeekOutput{}))
	session = ""
	rpc("ui.hello", nil)
	require.Error(t, peek(ctx, input, &uidata.PeekOutput{}))
}
