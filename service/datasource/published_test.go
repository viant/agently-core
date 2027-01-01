package datasource

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	dsproto "github.com/viant/agently-core/protocol/datasource"
	"github.com/viant/agently-core/protocol/primitive/observe"
	"github.com/viant/agently-core/runtime/requestctx"
	contract "github.com/viant/forge/backend/datasource/contract"
	"github.com/viant/forge/backend/types"
	authconfig "github.com/viant/mcp/client/auth/config"
)

type publishedExecutor struct {
	calls   int
	noRetry bool
	name    string
	args    map[string]interface{}
	err     error
}

func (e *publishedExecutor) Execute(ctx context.Context, name string, args map[string]interface{}) (string, error) {
	e.calls++
	e.noRetry = authconfig.NoRetry(ctx)
	e.name = name
	e.args = args
	if e.err != nil {
		return "", e.err
	}
	return `{"items":[{"name":"published"}]}`, nil
}

func TestFetchPublishedMethodVariants(t *testing.T) {
	source := &dsproto.DataSource{
		ID: "items",
		Backend: &dsproto.Backend{
			Kind: dsproto.BackendMCPTool, Service: "catalog", Method: "list",
			Args: map[string]string{"rev": "inputs.Revision"},
			MethodVariants: []contract.MCPMethodVariant{
				{Method: "lookup", When: contract.MCPMethodCondition{Parameter: "Revision", NonEmpty: true}},
				{Method: "preview", When: contract.MCPMethodCondition{Parameter: "Preview", NonEmpty: true}},
			},
		},
		DataSource: types.DataSource{Selectors: &types.Selectors{Data: "items"}},
	}
	for _, tc := range []struct {
		name   string
		inputs map[string]any
		method string
	}{
		{"omitted", nil, "catalog:list"},
		{"empty", map[string]any{"Revision": ""}, "catalog:list"},
		{"zero", map[string]any{"Revision": 0}, "catalog:lookup"},
		{"explicit", map[string]any{"Revision": 5}, "catalog:lookup"},
		{"false", map[string]any{"Preview": false}, "catalog:preview"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := &publishedExecutor{}
			svc := New(Options{Executor: exec})
			got, err := svc.FetchPublished(context.Background(), source, tc.inputs, nil)
			require.NoError(t, err)
			require.Len(t, got.Rows, 1)
			require.Equal(t, tc.method, exec.name)
			require.True(t, exec.noRetry)
			require.Equal(t, 1, exec.calls)
			require.NotContains(t, exec.args, "Revision")
			if rev, ok := tc.inputs["Revision"]; ok {
				require.Equal(t, rev, exec.args["rev"])
			}
			require.Equal(t, "list", source.Backend.Method)
			exec.err = errors.New("producer unavailable")
			got, err = svc.FetchPublished(context.Background(), source, tc.inputs, nil)
			require.ErrorIs(t, err, exec.err)
			require.Nil(t, got)
			require.Equal(t, tc.method, exec.name)
			require.Equal(t, 2, exec.calls)
		})
	}
	exec := &publishedExecutor{}
	svc := New(Options{Executor: exec})
	_, err := svc.FetchPublished(context.Background(), source, map[string]any{"Revision": 0, "Preview": true}, nil)
	require.Error(t, err)
	require.Zero(t, exec.calls)
	source.Backend.MethodVariants[0].Method = source.Backend.Method
	_, err = svc.FetchPublished(context.Background(), source, nil, nil)
	require.Error(t, err)
	require.Zero(t, exec.calls)
}

func TestFetchPublishedConcurrentMethodSelection(t *testing.T) {
	backend := &dsproto.Backend{
		Kind: dsproto.BackendMCPTool, Service: "catalog", Method: "list",
		MethodVariants: []contract.MCPMethodVariant{
			{Method: "lookup", When: contract.MCPMethodCondition{Parameter: "Revision", NonEmpty: true}},
		},
	}
	source := &dsproto.DataSource{ID: "items", Backend: backend}
	var calls atomic.Int32
	svc := New(Options{Executor: deliveryExecutor(func(ctx context.Context, name string, args map[string]any) (string, error) {
		calls.Add(1)
		want := "catalog:list"
		if _, ok := args["Revision"]; ok {
			want = "catalog:lookup"
		}
		assert.Equal(t, want, name)
		assert.True(t, authconfig.NoRetry(ctx))
		return "[]", nil
	})})
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			input := map[string]any{}
			if i%2 == 0 {
				input["Revision"] = i
			}
			_, err := svc.FetchPublished(t.Context(), source, input, nil)
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	require.EqualValues(t, 16, calls.Load())
	require.Same(t, backend, source.Backend)
	require.Equal(t, "list", backend.Method)
}
func TestFetchPublishedExecutesOneToolWithoutMetadataLookup(t *testing.T) {
	executor := &publishedExecutor{}
	service := New(Options{Executor: executor, ReadContext: func(context.Context) (context.Context, error) {
		t.Fatal("metadata read on published fetch")
		return nil, nil
	}})
	source := &dsproto.DataSource{ID: "connectors", DataSource: types.DataSource{Selectors: &types.Selectors{Data: "items"}}, Backend: &dsproto.Backend{Kind: dsproto.BackendMCPTool, Service: "studio", Method: "sdk.connectors.list"}}
	counts := map[observe.Phase]int{}
	ctx := observe.WithObserver(context.Background(), observe.ObserverFunc(func(e observe.Event) { counts[e.Phase]++ }))
	result, err := service.FetchPublished(ctx, source, map[string]interface{}{"limit": 25}, nil)
	require.False(t, executor.noRetry)
	if err != nil || len(result.Rows) != 1 || result.Rows[0]["name"] != "published" || executor.calls != 1 || executor.name != "studio:sdk.connectors.list" {
		t.Fatalf("published fetch: %+v %v executor=%+v", result, err, executor)
	}
	if counts["datasource.published.total"] != 1 || counts["datasource.published.backend"] != 1 {
		t.Fatalf("published timing phases: %+v", counts)
	}
}
func TestFetchPublishedMCPLeavesBusinessDecisionToProducer(t *testing.T) {
	executor := &publishedExecutor{}
	consumerChecks := 0
	service := New(Options{Executor: executor, Authorize: func(context.Context, string, map[string]interface{}) error {
		consumerChecks++
		return errors.New("consumer would deny business data")
	}})
	source := &dsproto.DataSource{ID: "orders", DataSource: types.DataSource{Selectors: &types.Selectors{Data: "items"}}, Backend: &dsproto.Backend{Kind: dsproto.BackendMCPTool, Service: "catalog", Method: "AdvancedReportingRun"}}
	result, err := service.FetchPublished(context.Background(), source, nil, nil)
	if err != nil || len(result.Rows) != 1 || consumerChecks != 0 || executor.calls != 1 {
		t.Fatalf("producer-authorized fetch: result=%+v err=%v consumer=%d calls=%d", result, err, consumerChecks, executor.calls)
	}
	executor.err = errors.New("producer denied")
	result, err = service.FetchPublished(context.Background(), source, nil, nil)
	if err == nil || result != nil || consumerChecks != 0 || executor.calls != 2 {
		t.Fatalf("producer denial was not final: result=%+v err=%v consumer=%d calls=%d", result, err, consumerChecks, executor.calls)
	}
}
func TestFetchPublishedInlineStateNeverCallsTool(t *testing.T) {
	executor := &publishedExecutor{}
	service := New(Options{Executor: executor})
	source := &dsproto.DataSource{ID: "filter", Backend: &dsproto.Backend{Kind: dsproto.BackendInline, Rows: []map[string]interface{}{{"draft": "local"}}}}
	result, err := service.FetchPublished(context.Background(), source, nil, nil)
	if err != nil || len(result.Rows) != 1 || executor.calls != 0 {
		t.Fatalf("inline fetch: %+v %v calls=%d", result, err, executor.calls)
	}
}

func TestFetchPublishedGroupedCalls(t *testing.T) {
	var calls atomic.Int32
	var fail atomic.Bool
	failure := errors.New("reader unavailable")
	service := New(Options{
		ReadContext: func(context.Context) (context.Context, error) { t.Fatal("metadata lookup"); return nil, nil },
		Authorize:   func(context.Context, string, map[string]any) error { t.Fatal("local producer check"); return nil },
		Executor: deliveryExecutor(func(ctx context.Context, name string, args map[string]any) (string, error) {
			calls.Add(1)
			if requestctx.WindowParametersFromContext(ctx)["page"] != "a" || args["limit"] != 3 {
				return "", errors.New("missing context or pinned input")
			}
			if fail.Load() && name == "catalog:second" {
				return "", failure
			}
			return `{"data":[{"value":"` + name + `"}]}`, nil
		}),
	})
	ds := &dsproto.DataSource{ID: "entries", Backend: &dsproto.Backend{Kind: dsproto.BackendMCPTools,
		Pinned: map[string]any{"limit": 3},
		Calls: []dsproto.MCPCall{
			{Service: "catalog", Method: "first", Args: map[string]string{"limit": "inputs.limit"}, FieldMap: map[string]string{"title": "value"}},
			{Service: "catalog", Method: "second", Args: map[string]string{"limit": "inputs.limit"}, FieldMap: map[string]string{"title": "value"}},
		}}}
	fetch := func() (*dsproto.FetchResult, error) {
		return service.FetchPublished(context.Background(), ds, map[string]any{"limit": 9}, map[string]any{"page": "a"})
	}
	result, err := fetch()
	require.NoError(t, err)
	require.Equal(t, []map[string]any{{"title": "catalog:first"}, {"title": "catalog:second"}}, result.Rows)
	require.Nil(t, result.Cache)
	fail.Store(true)
	result, err = fetch()
	require.ErrorIs(t, err, failure)
	require.Nil(t, result)
	require.EqualValues(t, 4, calls.Load())
}

func TestFetchPublishedSeededRows(t *testing.T) {
	ds := &dsproto.DataSource{ID: "entries", Backend: &dsproto.Backend{Kind: dsproto.BackendMCPFanout, Fanout: &dsproto.MCPFanout{
		Seed:          dsproto.MCPCall{Service: "directory", Method: "visible", Args: map[string]string{"id": "inputs.requested"}},
		ItemsSelector: "data",
		Call:          dsproto.MCPCall{Service: "catalog", Method: "list", Args: map[string]string{"scope.ids.0": "item.id"}},
		ResultRows:    "data", FieldMap: map[string]string{"label": "result.label", "owner": "item.id"},
	}}}
	for _, tc := range []struct {
		name, seed     string
		err, wantErr   error
		cancel         bool
		children, rows int
	}{
		{name: "visible", seed: `{"data":[{"id":7}]}`, children: 1, rows: 2},
		{name: "empty", seed: `{"data":[]}`},
		{name: "denied", err: &dsproto.UpstreamAuthorizationError{Status: 403}, wantErr: dsproto.ErrDatasourceDenied},
		{name: "timeout", err: context.DeadlineExceeded, wantErr: context.DeadlineExceeded},
		{name: "cancel after seed", seed: `{"data":[{"id":7}]}`, cancel: true, wantErr: context.Canceled},
		{name: "missing identity", seed: `{"data":[{}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var seeds, children atomic.Int32
			service := New(Options{Executor: deliveryExecutor(func(_ context.Context, name string, args map[string]any) (string, error) {
				if name == "directory:visible" {
					seeds.Add(1)
					if args["id"] != 7 {
						return "", errors.New("unexpected selection")
					}
					if tc.cancel {
						cancel()
					}
					return tc.seed, tc.err
				}
				children.Add(1)
				if name != "catalog:list" {
					return "", errors.New("unexpected method")
				}
				if !assert.Equal(t, map[string]any{"scope": map[string]any{"ids": []any{float64(7)}}}, args) {
					return "", errors.New("unexpected child input")
				}
				return `{"data":[{"label":"one","extra":1},{"label":"two"}]}`, nil
			})})
			result, err := service.FetchPublished(ctx, ds, map[string]any{"requested": 7, "scope.ids.0": 42, "item.id": 42}, nil)
			require.EqualValues(t, 1, seeds.Load())
			require.EqualValues(t, tc.children, children.Load())
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				require.Nil(t, result)
				return
			}
			if tc.name == "missing identity" {
				require.ErrorContains(t, err, "seed binding")
				require.Nil(t, result)
				return
			}
			require.NoError(t, err)
			require.Len(t, result.Rows, tc.rows)
			if tc.rows > 0 {
				require.Equal(t, []map[string]any{{"owner": float64(7), "label": "one"}, {"owner": float64(7), "label": "two"}}, result.Rows)
			}
		})
	}
}

func TestFetchPublishedKeyedFanoutIsolatedByDescriptor(t *testing.T) {
	service := New(Options{Executor: deliveryExecutor(func(ctx context.Context, name string, _ map[string]any) (string, error) {
		if name == "directory:visible" {
			return `{"data":[{"id":"a"}]}`, nil
		}
		if name != "catalog:"+requestctx.WindowParametersFromContext(ctx)["revision"].(string) {
			return "", errors.New("wrong descriptor")
		}
		return `{"index":{"a":{"name":"` + name + `"}}}`, nil
	})})
	for _, version := range []string{"first", "second"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			source := &dsproto.DataSource{ID: "same", Backend: &dsproto.Backend{Kind: dsproto.BackendMCPFanout, Fanout: &dsproto.MCPFanout{
				Seed: dsproto.MCPCall{Service: "directory", Method: "visible"}, ItemsSelector: "data",
				Call:      dsproto.MCPCall{Service: "catalog", Method: version},
				ResultMap: "index", ResultKey: "item.id", FieldMap: map[string]string{"title": "result.name"},
			}}}
			result, err := service.FetchPublished(context.Background(), source, nil, map[string]any{"revision": version})
			require.NoError(t, err)
			require.Equal(t, []map[string]any{{"title": "catalog:" + version}}, result.Rows)
		})
	}
}
