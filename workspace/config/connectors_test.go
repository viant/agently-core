package config

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/viant/datly/bootstrap/connector"
	_ "modernc.org/sqlite"
)

func TestResolveDatabaseConnector(t *testing.T) {
	root := t.TempDir()
	secret := filepath.Join(root, "credential.json")
	require.NoError(t, os.WriteFile(secret, []byte(`{"Username":"example"}`), 0600))
	t.Setenv("TEST_CONNECTOR_DIR", root)
	t.Setenv("TEST_EMPTY_SECRET", "")
	require.NoError(t, os.WriteFile(filepath.Join(root, "config.yaml"), []byte(`
connectors:
  example:
    driver: sqlite
    dsn: 'file:${TEST_CONNECTOR_DIR}/${Username}.db'
    secrets: ${env.TEST_CONNECTOR_DIR}/credential.json
  missing:
    driver: sqlite
    dsn: 'private-example'
    secrets: ${env.TEST_CONNECTOR_DIR}/unavailable.json
  incomplete: {driver: sqlite}
  empty: {driver: sqlite, dsn: 'private-example', secrets: '${env.TEST_EMPTY_SECRET}'}
`), 0600))
	cfg, err := Load(root)
	require.NoError(t, err)
	require.NotContains(t, cfg.Raw, "connectors")
	require.Equal(t, "${env.TEST_CONNECTOR_DIR}/credential.json", *cfg.Connectors["example"].Secrets)
	public, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(public), "private-example")
	ctx := t.Context()
	c, err := cfg.ResolveConnector(ctx, "example")
	require.NoError(t, err)
	set, err := connector.Open(ctx, []connector.Config{c}, c.Name)
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(root, "example.db"))
	require.NoError(t, os.Remove(secret))
	db, err := set.SQL.Connector(ctx, "example")
	require.NoError(t, err)
	require.Same(t, set.SQL.DB, db)
	require.NoError(t, db.PingContext(ctx))
	require.NoError(t, set.Close())
	require.Error(t, db.PingContext(ctx))
	for _, ref := range []string{"missing", "incomplete", "empty", "unknown", ""} {
		_, err = cfg.ResolveConnector(ctx, ref)
		require.Error(t, err)
		require.NotContains(t, err.Error(), root)
		require.NotContains(t, err.Error(), "private-example")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = cfg.ResolveConnector(canceled, "example")
	require.ErrorIs(t, err, context.Canceled)
}

func TestExplicitPrimaryConnector(t *testing.T) {
	root := &Root{}
	ctx := t.Context()
	t.Setenv("AGENTLY_DB_DRIVER", "mysql")
	t.Setenv("AGENTLY_DB_DSN", "")
	_, err := root.ResolveConnector(ctx, "agently")
	require.Error(t, err)
	secret := filepath.Join(t.TempDir(), "example.json")
	require.NoError(t, os.WriteFile(secret, []byte(`{"Username":"example"}`), 0600))
	t.Setenv("AGENTLY_DB_DSN", "${Username}@tcp(localhost:3306)/example?parseTime=true")
	t.Setenv("AGENTLY_DB_SECRETS", secret)
	c, err := root.ResolveConnector(ctx, "agently")
	require.NoError(t, err)
	require.Equal(t, "mysql", c.Driver)
	require.Equal(t, "example@tcp(localhost:3306)/example?parseTime=true", c.DSN)
	require.Equal(t, 4, c.MaxIdleConns)
	root.Connectors = map[string]DatabaseConnector{"agently": {}}
	_, err = root.ResolveConnector(ctx, "agently")
	require.ErrorContains(t, err, "reserved")
}
