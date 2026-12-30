package executor_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/viant/agently-core/app/executor"
	cfg "github.com/viant/agently-core/protocol/mcp/config"
	"github.com/viant/agently-core/workspace"
	"github.com/viant/mcp"
	"github.com/viant/mcp/client"
)

func TestLocalMCPRegistrationLifecycle(t *testing.T) {
	prev := workspace.Root()
	workspace.SetRoot(t.TempDir())
	t.Cleanup(func() { workspace.SetRoot(prev) })
	for _, name := range []string{"AGENTLY_DB_DSN", "AGENTLY_DB_DRIVER", "AGENTLY_DB_PATH", "AGENTLY_STATE_PATH", "AGENTLY_RUNTIME_ROOT"} {
		t.Setenv(name, "")
	}
	failure := errors.New("fixture registration failed")
	for _, fail := range []bool{false, true} {
		var closed []string
		b := executor.NewBuilder().WithAgentFinder(stubAgentFinder{}).WithModelFinder(stubModelFinder{}).WithSkipRegistryInitialize(true)
		b.WithLocalMCPRegistration(func(ctx context.Context, rt *executor.Runtime) (func(context.Context) error, error) {
			err := rt.MCPManager.RegisterLocal(ctx, "sample", &cfg.MCPClient{ClientOptions: &mcp.ClientOptions{}, PrimitiveProviderIdentity: "sample"}, func(context.Context) (client.Interface, error) {
				return nil, errors.New("unexpected client initialization")
			})
			return func(context.Context) error { closed = append(closed, "first"); return nil }, err
		})
		b.WithLocalMCPRegistration(func(ctx context.Context, rt *executor.Runtime) (func(context.Context) error, error) {
			require.True(t, rt.MCPManager.IsLocalClient("sample"))
			closeLocal := func(context.Context) error { closed = append(closed, "second"); return nil }
			if fail {
				return closeLocal, failure
			}
			return closeLocal, nil
		})
		rt, err := b.Build(t.Context())
		if fail {
			require.ErrorIs(t, err, failure)
		} else {
			require.NoError(t, err)
			require.Empty(t, closed)
			require.NoError(t, rt.Close(t.Context()))
			require.NoError(t, rt.Close(t.Context()))
		}
		require.Equal(t, []string{"second", "first"}, closed)
	}
}
