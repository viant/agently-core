package workspaceresource_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/viant/agently-core/app/store/native"
	"github.com/viant/agently-core/internal/store/workspaceresource"
)

func TestNativeRevisionStorage(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	t.Setenv("AGENTLY_DB_DRIVER", "")
	t.Setenv("AGENTLY_DB_DSN", "")
	t.Setenv("AGENTLY_DB_PATH", "")
	host, err := native.New(ctx, native.Options{WorkspaceRoot: root})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, host.Shutdown(ctx)) })
	store := workspaceresource.Store{Invoker: host}
	scope, key := workspaceresource.Key("owner"), workspaceresource.Key("sample")
	request := workspaceresource.Key("first request")
	row := &workspaceresource.Row{ResourceUri: "playbook://users/owner/sample", ResourceKey: key, Title: "Sample",
		Data: []byte(`{"id":"sample"}`), FormatVersion: 1, Revision: 1, RequestKey: &request, RequestHash: "request"}
	require.NoError(t, store.Append(ctx, scope, "playbook", row))
	got, err := store.Get(ctx, scope, "playbook", key, 0, request)
	require.NoError(t, err)
	require.Equal(t, row, got)
	require.ErrorIs(t, store.Append(ctx, scope, "playbook", row), workspaceresource.ErrConflict)
	got, err = store.Get(ctx, scope, "playbook", key, 0, "")
	require.NoError(t, err)
	require.Equal(t, row, got)
	rows, err := store.List(ctx, scope, "playbook", "", 2)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Empty(t, rows[0].Data)

	// A later write compares against the persisted revision in the authoring
	// service. Both competing writers can calculate the same next revision.
	// The native insert accepts only one and leaves the first revision intact.
	next := *row
	next.Revision = 2
	next.RequestKey = nil
	next.Title = "Updated"
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- store.Append(ctx, scope, "playbook", &next) }()
	}
	first, second := <-done, <-done
	if first != nil {
		first, second = second, first
	}
	require.NoError(t, first)
	require.ErrorIs(t, second, workspaceresource.ErrConflict)
	old, err := store.Get(ctx, scope, "playbook", key, 1, "")
	require.NoError(t, err)
	require.Equal(t, row, old)
	newest, err := store.Get(ctx, scope, "playbook", key, 0, "")
	require.NoError(t, err)
	require.Equal(t, &next, newest)
}
