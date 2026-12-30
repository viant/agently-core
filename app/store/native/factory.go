// Package native opens the linked Datly 1.0 runtime for application callers.
package native

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/viant/agently-core/internal/datly/host"
	"github.com/viant/agently-core/internal/dbconfig"
	sqlitesvc "github.com/viant/agently-core/internal/service/sqlite"
	"github.com/viant/bindly/locator"
	"github.com/viant/datly/bootstrap/connector"
	"github.com/viant/datly/standalone"
	"github.com/viant/datly/standalone/config"
	xauth "github.com/viant/xdatly/auth"
)

// Options binds one application lifetime to one connector pool. SourceRoot is
// retained for caller compatibility; linked bootstrap needs no source checkout.
// The caller supplies trusted providers and owns the returned server shutdown.
type Options struct {
	SourceRoot           string
	WorkspaceRoot        string
	Connectors           []connector.Config
	Providers            []locator.Provider
	DefaultAuthenticator xauth.Authenticator
}

// New reads the application's database configuration and opens one stock Datly
// runtime. No application persistence SQL or component registration lives here.
func New(ctx context.Context, options Options) (*standalone.Server, error) {
	if ctx == nil {
		return nil, fmt.Errorf("native Datly context is required")
	}
	connectors := options.Connectors
	var bootstrap *config.Packages
	if len(connectors) == 0 {
		config, err := connectorFromEnvironment(ctx, options.WorkspaceRoot)
		if err != nil {
			return nil, err
		}
		connectors = []connector.Config{config}
		// The managed Core database uses Datly's linked package index. Datly
		// selects its own warmup, async and cache components; ordinary readers
		// remain lazy. Explicit connectors may provide only metadata.
		bootstrap = host.DefaultBootstrap()
	}
	providers := AccessProviders()
	providers = append(providers, options.Providers...)
	return host.New(ctx, standalone.Options{
		Config: &config.Config{
			Connector:   "agently",
			Connectors:  connectors,
			GoBootstrap: bootstrap,
		},
		Providers:            providers,
		DefaultAuthenticator: options.DefaultAuthenticator,
	})
}

func connectorFromEnvironment(ctx context.Context, workspaceRoot string) (connector.Config, error) {
	driver, dsn, secrets := dbconfig.Environment()
	if driver == "" {
		driver = "sqlite"
	}
	if dsn == "" {
		path := strings.TrimSpace(os.Getenv("AGENTLY_DB_PATH"))
		if path == "" && strings.TrimSpace(workspaceRoot) == "" {
			return connector.Config{}, fmt.Errorf("AGENTLY_DB_DSN, AGENTLY_DB_PATH, or workspace root is required")
		}
		sqlite := sqlitesvc.New(workspaceRoot)
		if path != "" {
			sqlite = sqlite.WithPath(path)
		}
		var err error
		if dsn, err = sqlite.Ensure(ctx); err != nil {
			return connector.Config{}, err
		}
		// Keep the application's original SQLite driver and its provisioned
		// pragmas. Translate them only when the caller explicitly chose sqlite3.
		if strings.EqualFold(driver, "sqlite3") {
			dsn, err = sqlite3DSN(dsn)
			if err != nil {
				return connector.Config{}, err
			}
		}
	}
	return dbconfig.Resolve(ctx, "agently", driver, dsn, secrets)
}

func sqlite3DSN(dsn string) (string, error) {
	parsed, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("invalid provisioned SQLite DSN: %w", err)
	}
	values := parsed.Query()
	values.Del("_pragma")
	values.Set("_foreign_keys", "on")
	values.Set("_busy_timeout", "5000")
	values.Set("_journal_mode", "WAL")
	values.Set("_synchronous", "NORMAL")
	parsed.RawQuery = values.Encode()
	return parsed.String(), nil
}
