package workspaceresource_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/viant/agently-core/app/store/native"
	sqlite "github.com/viant/agently-core/internal/service/sqlite"
	wr "github.com/viant/agently-core/internal/store/workspaceresource"
	"github.com/viant/datly/exec"
)

type countedHost struct {
	wr.Native
	probes, reads, writes int
	fail                  error
}

func (h *countedHost) InvokeComponent(ctx context.Context, r exec.ComponentRequest) (any, error) {
	switch r.Target.Route.Path {
	case "/v1/internal/agently/workspace-resource/shape":
		h.probes++
	default:
		if r.Target.Route.Method == "GET" {
			h.reads++
		} else {
			h.writes++
		}
	}
	if h.fail != nil {
		return nil, h.fail
	}
	return h.Native.InvokeComponent(ctx, r)
}

func openFixture(t *testing.T, driver, dsn string) (*sql.DB, *countedHost) {
	t.Helper()
	t.Setenv("AGENTLY_DB_DRIVER", driver)
	t.Setenv("AGENTLY_DB_DSN", dsn)
	t.Setenv("AGENTLY_DB_SECRETS", "")
	db, err := sql.Open(driver, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	host, err := native.New(t.Context(), native.Options{WorkspaceRoot: t.TempDir()})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, host.Shutdown(context.Background())) })
	return db, &countedHost{Native: host}
}

const fourColumns = `CREATE TABLE workspace_resources(kind TEXT NOT NULL,name TEXT NOT NULL,data BLOB NOT NULL,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,PRIMARY KEY(kind,name))`

func TestWorkspaceSchemaUpgrade(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "test.db")
	db, host := openFixture(t, "sqlite", "file:"+path)
	ctx := t.Context()
	_, err := db.ExecContext(ctx, fourColumns)
	require.NoError(t, err)
	old, err := wr.New(ctx, host)
	require.NoError(t, err)
	scope := wr.Key(uuid.NewString())
	seed := upgradeFixture(scope)
	for _, r := range seed {
		require.NoError(t, old.Append(ctx, scope, "skill", r))
	}
	prior, err := old.Get(ctx, scope, "skill", seed[0].ResourceKey, 0, *seed[0].RequestKey)
	require.NoError(t, err)
	require.Equal(t, seed[0], prior)
	require.Equal(t, 1, host.probes)
	dsn, err := sqlite.New(root).WithPath(path).Ensure(ctx)
	require.NoError(t, err)
	upgraded, after := openFixture(t, "sqlite", dsn)
	checkUpgrade(t, upgraded, after, scope, seed)
}

func upgradeFixture(scope string) []*wr.Row {
	rows := make([]*wr.Row, 0, 2)
	for _, suffix := range []string{"first", "second"} {
		k := wr.Key(scope, suffix)
		request := wr.Key("create")
		rows = append(rows, &wr.Row{Data: []byte("definition\x00snapshot"), ResourceKey: k, ResourceUri: "skill://users/sample/" + suffix, Revision: 1, FormatVersion: 1, Title: suffix, Fingerprint: wr.Key(suffix), RequestKey: &request, RequestHash: wr.Key(k)})
	}
	return rows
}

func TestMixedRevisionStorageMySQL(t *testing.T) {
	dsn := os.Getenv("AGENTLY_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires an isolated MySQL fixture")
	}
	db, host := openFixture(t, "mysql", dsn)
	ctx := t.Context()
	var extended int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='workspace_resources' AND column_name='revision'").Scan(&extended))
	if extended == 0 {
		t.Skip("requires schema 45")
	}
	scope := wr.Key(uuid.NewString())
	seed := upgradeFixture(scope)
	// Reproduce the pre-upgrade representation without changing the MySQL schema.
	prefix := "personal:v1:skill:" + scope + ":"
	for _, row := range seed {
		name := fmt.Sprintf("%s%019d", row.ResourceKey, row.Revision)
		meta, err := json.Marshal(row)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, "INSERT INTO workspace_resources (kind,name,data) VALUES (?,?,?),(?,?,?),(?,?,?)",
			prefix+"meta", name, meta, prefix+"body", name, row.Data, prefix+"request", row.ResourceKey+*row.RequestKey, name)
		require.NoError(t, err)
	}
	checkUpgrade(t, db, host, scope, seed)
}

func checkUpgrade(t *testing.T, db *sql.DB, host *countedHost, scope string, seed []*wr.Row) {
	t.Helper()
	ctx := t.Context()
	store, err := wr.New(ctx, host)
	require.NoError(t, err)
	first := seed[0]
	key := first.ResourceKey
	got, err := store.Get(ctx, scope, "skill", key, 0, "")
	require.NoError(t, err)
	require.Equal(t, first, got)
	require.ErrorIs(t, store.Append(ctx, scope, "skill", first), wr.ErrConflict)
	next := *first
	next.Revision = 2
	next.RequestKey = nil
	next.Title = "Updated – 日本語"
	next.Data = []byte("new\x00source")
	require.NoError(t, store.Append(ctx, scope, "skill", &next))
	got, err = store.Get(ctx, scope, "skill", key, 0, "")
	require.NoError(t, err)
	require.Equal(t, &next, got)
	got, err = store.Get(ctx, scope, "skill", key, 0, *first.RequestKey)
	require.NoError(t, err)
	require.Equal(t, first, got)
	got, err = store.Get(ctx, scope, "skill", key, 1, "")
	require.NoError(t, err)
	require.Equal(t, first, got)
	meta, err := store.HeadMetadata(ctx, scope, "skill", key)
	require.NoError(t, err)
	require.Equal(t, next.Title, meta.Title)
	require.Empty(t, meta.Data)
	var titles []string
	after := ""
	reads := host.reads
	for i := 0; i < 3; i++ {
		rows, err := store.List(ctx, scope, "skill", after, 1)
		require.NoError(t, err)
		if i == 2 {
			require.Empty(t, rows)
			break
		}
		require.Len(t, rows, 1)
		require.Empty(t, rows[0].Data)
		titles = append(titles, rows[0].Title)
		after = rows[0].ResourceKey
	}
	require.Equal(t, reads+3, host.reads)
	require.ElementsMatch(t, []string{next.Title, seed[1].Title}, titles)
	archived := next
	archived.Revision++
	archived.Archived = 1
	request := wr.Key("archive")
	archived.RequestKey = &request
	require.NoError(t, store.Append(ctx, scope, "skill", &archived))
	rows, err := store.List(ctx, scope, "skill", "", 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, seed[1].ResourceKey, rows[0].ResourceKey)
	replay, err := store.Get(ctx, scope, "skill", key, 0, request)
	require.NoError(t, err)
	require.Equal(t, &archived, replay)
	var physical, receipts int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*),COUNT(request_key) FROM workspace_resources WHERE resource_scope=? AND kind=? AND resource_key=?", scope, "skill", key).Scan(&physical, &receipts))
	require.Equal(t, 2, physical)
	require.Equal(t, 1, receipts)
	var legacy int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM workspace_resources WHERE kind LIKE ?", "personal:v1:skill:"+scope+":%").Scan(&legacy))
	require.Equal(t, 6, legacy)
	require.Equal(t, 1, host.probes)
	require.Equal(t, 2, host.writes)
}

func TestWorkspaceSchemaFailsClosed(t *testing.T) {
	db, host := openFixture(t, "sqlite", "file:"+filepath.Join(t.TempDir(), "partial.db"))
	ctx := t.Context()
	_, err := db.ExecContext(ctx, fourColumns+"; ALTER TABLE workspace_resources ADD COLUMN resource_scope TEXT")
	require.NoError(t, err)
	_, err = wr.New(ctx, host)
	require.ErrorContains(t, err, "incomplete workspace_resources")
	for _, failure := range []error{context.Canceled, context.DeadlineExceeded, errors.New("storage unavailable")} {
		host.fail = failure
		_, err = wr.New(ctx, host)
		require.ErrorIs(t, err, failure)
	}
	require.Zero(t, host.writes)
}

func TestNativeOnlyConnectorReuse(t *testing.T) {
	ctx := t.Context()
	dsn, err := sqlite.New(t.TempDir()).Ensure(ctx)
	require.NoError(t, err)
	db, host := openFixture(t, "sqlite", dsn)
	store, err := wr.New(ctx, host)
	require.NoError(t, err)
	scope := wr.Key(uuid.NewString())
	row := upgradeFixture(scope)[0]
	for _, kind := range []string{"skill", "workflow", "playbook"} {
		row.ResourceUri = kind + "://users/sample/first"
		require.NoError(t, store.Append(ctx, scope, kind, row))
		for i := 0; i < 3; i++ {
			head, err := store.HeadMetadata(ctx, scope, kind, row.ResourceKey)
			require.NoError(t, err)
			require.Equal(t, row.ResourceUri, head.ResourceUri)
			require.Empty(t, head.Data)
		}
	}
	require.Equal(t, 1, host.probes)
	require.Equal(t, 3, host.writes)
	require.Equal(t, 9, host.reads)
	var physical, typed int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*), COUNT(resource_scope) FROM workspace_resources").Scan(&physical, &typed))
	require.Equal(t, 3, physical)
	require.Equal(t, 3, typed)
	_, err = db.ExecContext(ctx, "DROP INDEX workspace_resources_request")
	require.NoError(t, err)
	_, err = wr.New(ctx, host)
	require.ErrorContains(t, err, "incomplete workspace_resources")
}
