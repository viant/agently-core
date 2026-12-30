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
	livecontext "github.com/viant/agently-core/protocol/tool/service/ui/context"
	uicontrol "github.com/viant/agently-core/protocol/tool/service/ui/control"
	uidata "github.com/viant/agently-core/protocol/tool/service/ui/datasource"
	uiwindow "github.com/viant/agently-core/protocol/tool/service/ui/window"
	"github.com/viant/agently-core/runtime/requestctx"
	"github.com/viant/agently-core/sdk/api"
	provider "github.com/viant/agently-core/service/primitiveprovider"
	"github.com/viant/forge/backend/types"
)

type publishedCatalog struct {
	provider.WindowDefinitionCatalog
}

func (publishedCatalog) UsesResourceResolution() bool { return true }

func TestPublishedWindowCommandsThroughBridge(t *testing.T) {
	const clientID = "browser"
	const id = "mounted"
	const key = "window://catalog/grid"
	service := provider.NewService(&provider.Config{WindowDefinitions: publishedCatalog{}, NamespaceResolver: func(context.Context) (provider.NamespaceIdentity, error) {
		return provider.NamespaceIdentity{Namespace: "reader", SessionBound: true}, nil
	}})
	server := httptest.NewServer(http.HandlerFunc(service.Hub().ServeHTTPRPC))
	defer server.Close()
	session := ""
	rpc := func(method string, params any) json.RawMessage {
		t.Helper()
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "id": 1, "params": params})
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
		require.Equal(t, http.StatusOK, resp.StatusCode)
		var result struct{ Result, Error json.RawMessage }
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&result))
		require.Empty(t, result.Error, string(result.Error))
		if session == "" {
			session = resp.Header.Get("Mcp-Session-Id")
		}
		require.NotEmpty(t, session)
		return result.Result
	}
	rpc("ui.hello", map[string]any{"clientId": clientID})
	def := &types.Window{Title: "Catalog", ResourceTarget: &types.WindowTarget{Platform: "web"}}
	def.View.Content = &types.Container{ID: "pages", Tabs: &types.Tabs{}, Containers: []types.Container{{ID: "first", Title: "First"}, {ID: "next", Title: "Next"}}}
	variant := &types.WindowResourceVariant{Window: def, DataSources: map[string]json.RawMessage{"items": json.RawMessage(`{}`)}}
	opens := 0
	hash := "first"
	registry := NewPublishedWindowBindings(func(context.Context, string, string, *types.WindowTarget) (*types.WindowResourceVariant, string, error) {
		opens++
		return variant, hash, nil
	}, func(context.Context, *dsproto.DataSource, map[string]interface{}, map[string]any) (*api.FetchDatasourceOutput, error) {
		t.Error("commands must not fetch a datasource")
		return nil, nil
	}, func(context.Context) (string, error) { return "reader", nil })
	service.SetPublishedWindowReader(registry)
	ctx, cancel := context.WithTimeout(requestctx.WithPreferredUIClientID(requestctx.WithConversationID(context.Background(), "thread"), clientID), 10*time.Second)
	defer cancel()
	bind := func() {
		require.NoError(t, registry.Bind(requestctx.WithUIBridgeSessionID(ctx, session), clientID, id, "example", key, hash, variant))
	}
	bind()
	frame := map[string]any{"windowId": id, "windowKey": key, "region": "app.section", "presentation": "hosted", "operationRevision": 17,
		"windowForm": map[string]any{"private": "not exposed"}, "dataSources": map[string]any{"items": map[string]any{}, "undeclared": map[string]any{}},
		"metadata": map[string]any{"view": map[string]any{"tabs": []any{
			map[string]any{"containerId": "pages", "tabId": "first"}, map[string]any{"containerId": "pages", "tabId": "next"}, map[string]any{"containerId": "pages", "tabId": "forged"},
		}}}, "viewState": map[string]any{"tabs": map[string]any{"pages": "first"}}}
	snapshot := func() {
		rpc("ui.snapshot", map[string]any{"clientId": clientID, "data": map[string]any{"conversationId": "thread", "windows": []any{frame}, "selected": map[string]any{"windowId": id}}})
	}
	snapshot()
	windows := uiwindow.New(service)
	list, err := windows.Method("list")
	require.NoError(t, err)
	var items uiwindow.ListOutput
	require.NoError(t, list(ctx, &uiwindow.ListInput{}, &items))
	require.Equal(t, 1, opens)
	require.Len(t, items.Items, 1)
	require.Equal(t, id, items.FocusedWindowID)
	get, err := windows.Method("get")
	require.NoError(t, err)
	var current uiwindow.GetOutput
	require.NoError(t, get(ctx, &uiwindow.GetInput{WindowID: id}, &current))
	require.Nil(t, current.Window.WindowForm)
	require.Equal(t, []string{"items"}, current.DataSourceRefs)
	require.NotNil(t, current.Surface)
	require.Len(t, current.Surface.Tabs, 2)
	require.True(t, current.Surface.Tabs[0].Selected)
	selectTab, err := windows.Method("selectTab")
	require.NoError(t, err)
	tab := func(ctx context.Context, tabID string) error {
		return selectTab(ctx, &uiwindow.SelectTabInput{WindowID: id, TabID: tabID}, &uiwindow.CommandOutput{})
	}
	require.Error(t, tab(ctx, "forged"))
	require.Error(t, tab(requestctx.WithConversationID(ctx, "foreign"), "next"))
	require.Error(t, tab(requestctx.WithUIBridgeSessionID(ctx, "foreign"), "next"))
	require.Error(t, tab(requestctx.WithPreferredUIClientID(ctx, "foreign"), "next"))
	controls := uicontrol.New(service)
	set, err := controls.Method("setValue")
	require.NoError(t, err)
	edit := &uicontrol.SetValueInput{WindowID: id, ControlID: "name", DataSourceRef: "items", Value: "updated"}
	old := uint32(16)
	edit.ExpectedRevision = &old
	require.ErrorContains(t, set(ctx, edit, &uicontrol.CommandOutput{}), "stale")
	edit.ExpectedRevision = nil
	click, err := controls.Method("click")
	require.NoError(t, err)
	clickSave := func(out *uicontrol.CommandOutput) error {
		return click(ctx, &uicontrol.ClickInput{WindowID: id, ControlID: "save"}, out)
	}
	roundTrip := func(method string, run func() error, ok bool, result any) (map[string]any, error) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- run() }()
		raw := rpc("ui.poll", map[string]any{"clientId": clientID, "timeoutMs": 1500})
		var cmd struct {
			Params struct {
				ID, Method string
				Params     map[string]any
			}
		}
		require.NoError(t, json.Unmarshal(raw, &cmd))
		if cmd.Params.ID == "" {
			select {
			case err := <-done:
				t.Fatalf("command missing: %v", err)
			default:
				t.Fatal("command missing")
			}
		}
		require.Equal(t, method, cmd.Params.Method)
		args := cmd.Params.Params
		require.Equal(t, id, args["windowId"])
		require.Equal(t, "", args["conversationId"])
		require.EqualValues(t, 17, args["expectedRevision"])
		rpc("ui.response", map[string]any{"id": cmd.Params.ID, "ok": ok, "result": result, "error": map[bool]string{false: "control disabled"}[ok]})
		return args, <-done
	}
	before := opens
	args, err := roundTrip("ui.window.selectTab", func() error { return tab(ctx, "next") }, true, map[string]any{"operationRevision": 18})
	require.NoError(t, err)
	require.Equal(t, before+2, opens, "one admission and one completion check")
	require.Equal(t, "pages", args["containerId"])
	frame["viewState"] = map[string]any{"tabs": map[string]any{"pages": "next"}}
	snapshot()
	var after uiwindow.GetOutput
	require.NoError(t, get(ctx, &uiwindow.GetInput{WindowID: id}, &after))
	require.True(t, after.Surface.Tabs[1].Selected)
	inspect, err := livecontext.New(service).Method("get")
	require.NoError(t, err)
	for _, input := range []*livecontext.GetInput{{}, {WindowID: id}, {WindowKey: key}} {
		var view livecontext.GetOutput
		require.NoError(t, inspect(ctx, input, &view))
		require.Len(t, view.Windows, 1)
		require.Nil(t, view.Windows[0].Window.WindowForm)
		require.NotNil(t, view.Windows[0].Surface)
		require.Len(t, view.Windows[0].Surface.Tabs, 2)
		require.True(t, view.Windows[0].Surface.Tabs[1].Selected)
	}
	read, err := controls.Method("list")
	require.NoError(t, err)
	var page uicontrol.ReadOutput
	_, err = roundTrip("ui.controls.list", func() error {
		return read(ctx, &uicontrol.ListInput{ReadTarget: uicontrol.ReadTarget{WindowID: id}, Limit: 2}, &page)
	}, true, map[string]any{"controls": []any{map[string]any{"controlId": "name"}}, "total": 1, "limit": 2})
	require.NoError(t, err)
	require.Len(t, page.Controls, 1)
	args, err = roundTrip("ui.control.setValue", func() error { return set(ctx, edit, &uicontrol.CommandOutput{}) }, true, nil)
	require.NoError(t, err)
	require.Equal(t, "updated", args["value"])
	selectRows, err := uidata.New(service).Method("setSelection")
	require.NoError(t, err)
	_, err = roundTrip("ui.datasource.setSelection", func() error {
		return selectRows(ctx, &uidata.SetSelectionInput{WindowID: id, DataSourceRef: "items", Identities: []any{map[string]any{"id": 1}}}, &uidata.SetSelectionOutput{})
	}, true, map[string]any{"selectedIdentities": []any{map[string]any{"id": 1}}})
	require.NoError(t, err)
	var pending uicontrol.CommandOutput
	_, err = roundTrip("ui.control.click", func() error { return clickSave(&pending) }, true, map[string]any{"pendingConfirmation": true, "accepted": false})
	require.NoError(t, err)
	require.True(t, pending.PendingConfirmation)
	require.False(t, *pending.Accepted)
	_, err = roundTrip("ui.control.click", func() error { return clickSave(&uicontrol.CommandOutput{}) }, false, nil)
	require.ErrorContains(t, err, "disabled")
	cancelled, stop := context.WithCancel(ctx)
	stop()
	require.ErrorIs(t, click(cancelled, &uicontrol.ClickInput{WindowID: id, ControlID: "save"}, &uicontrol.CommandOutput{}), context.Canceled)
	edit.DataSourceRef = "undeclared"
	require.ErrorIs(t, set(ctx, edit, &uicontrol.CommandOutput{}), identity.ErrResourceDenied)
	// A different conversation in the same browser cannot inherit a prepared edit.
	live, err := service.InteractiveSnapshots(ctx, clientID, id, key)
	require.NoError(t, err)
	require.Len(t, live, 1)
	scoped, err := service.PublishedCommandContext(ctx, live[0])
	require.NoError(t, err)
	rpc("ui.snapshot", map[string]any{"clientId": clientID, "data": map[string]any{"conversationId": "different", "windows": []any{frame}}})
	command := &provider.UICommandInput{ClientID: clientID, Method: "ui.control.click", Params: map[string]any{
		"windowId": id, "conversationId": "thread", "controlId": "save", "expectedRevision": (*uint32)(nil), "resourceTarget": def.ResourceTarget}}
	_, err = service.UICommand(scoped, command)
	require.ErrorIs(t, err, identity.ErrResourceStale)
	command.Method = "ui.window.setFormData"
	_, err = service.UICommand(scoped, command)
	require.ErrorIs(t, err, identity.ErrResourceDenied)
	snapshot()
	hash = "replacement"
	require.ErrorIs(t, clickSave(&uicontrol.CommandOutput{}), identity.ErrResourceStale)
	bind()
	require.ErrorIs(t, clickSave(&uicontrol.CommandOutput{}), identity.ErrResourceStale)
	require.JSONEq(t, "null", string(rpc("ui.poll", map[string]any{"clientId": clientID, "timeoutMs": 10})))
}
