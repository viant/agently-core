package workspaceresource_test

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/viant/agently-core/app/store/native"
	"github.com/viant/agently-core/internal/store/workspaceresource"
)

func TestNativeRevisionStorage(t *testing.T) {
	exerciseRevisions(t, "", "")
}

func TestNativeRevisionStorageMySQL(t *testing.T) {
	dsn := os.Getenv("AGENTLY_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("AGENTLY_TEST_MYSQL_DSN is not set")
	}
	exerciseRevisions(t, "mysql", dsn)
}

func exerciseRevisions(t *testing.T, driver, dsn string) {
	ctx := t.Context()
	root := t.TempDir()
	t.Setenv("AGENTLY_DB_DRIVER", driver)
	t.Setenv("AGENTLY_DB_DSN", dsn)
	t.Setenv("AGENTLY_DB_PATH", "")
	host, err := native.New(ctx, native.Options{WorkspaceRoot: root})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, host.Shutdown(context.Background())) })
	store, err := workspaceresource.New(ctx, host)
	require.NoError(t, err)
	scope, key := workspaceresource.Key(uuid.NewString()), workspaceresource.Key("sample")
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
	// The duplicate is on the final request row, not on the revision.
	// Failure must leave neither a payload nor a metadata row for revision 3.
	retry := next
	retry.Revision = 3
	retry.RequestKey = &request
	require.ErrorIs(t, store.Append(ctx, scope, "playbook", &retry), workspaceresource.ErrConflict)
	absent, err := store.Get(ctx, scope, "playbook", key, 3, "")
	require.NoError(t, err)
	require.Nil(t, absent)
	retry.RequestKey = nil
	retry.Archived = 1
	require.NoError(t, store.Append(ctx, scope, "playbook", &retry))
	replay, err := store.Get(ctx, scope, "playbook", key, 0, request)
	require.NoError(t, err)
	require.Equal(t, row, replay)
	rows, err = store.List(ctx, scope, "playbook", "", 2)
	require.NoError(t, err)
	require.Empty(t, rows)
	for _, k := range []string{"a", "b", "c"} {
		item := *row
		item.ResourceKey = workspaceresource.Key(k)
		item.Title = k
		require.NoError(t, store.Append(ctx, scope, "playbook", &item))
	}
	page, err := store.List(ctx, scope, "playbook", "", 2)
	require.NoError(t, err)
	require.Len(t, page, 2)
	last, err := store.List(ctx, scope, "playbook", page[1].ResourceKey, 2)
	require.NoError(t, err)
	require.Len(t, last, 1)
	require.ElementsMatch(t, []string{"a", "b", "c"}, []string{page[0].Title, page[1].Title, last[0].Title})
	for _, other := range [][2]string{{scope, "workflow"}, {workspaceresource.Key("peer"), "playbook"}} {
		rows, err = store.List(ctx, other[0], other[1], "", 10)
		require.NoError(t, err)
		require.Empty(t, rows)
	}
}
