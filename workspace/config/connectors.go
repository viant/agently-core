package config

import (
	"context"
	"fmt"
	"strings"

	"github.com/viant/agently-core/internal/dbconfig"
	"github.com/viant/datly/bootstrap/connector"
)

// DatabaseConnector belongs to trusted workspace startup configuration.
// The map key is the connector name. Secrets is an encoded Scy resource.
type DatabaseConnector struct {
	Driver  string  `yaml:"driver"`
	DSN     string  `yaml:"dsn" json:"-"`
	Secrets *string `yaml:"secrets" json:"-"`
}

// ResolveConnector prepares only the selected connector at startup. The
// returned DSN may contain credentials. Pass it directly to Datly, never log it.
func (r *Root) ResolveConnector(ctx context.Context, name string) (connector.Config, error) {
	if err := ctx.Err(); err != nil {
		return connector.Config{}, err
	}
	name = strings.TrimSpace(name)
	var entry DatabaseConnector
	var found bool
	if r != nil {
		entry, found = r.Connectors[name]
	}
	if name == "agently" {
		if found {
			return connector.Config{}, fmt.Errorf("database connector %q is reserved for AGENTLY_DB_*", name)
		}
		driver, dsn, secrets := dbconfig.Environment()
		return dbconfig.Resolve(ctx, name, driver, dsn, secrets)
	}
	if name == "" || !found {
		return connector.Config{}, fmt.Errorf("database connector %q is not configured", name)
	}
	var secrets string
	if entry.Secrets != nil {
		secrets = strings.TrimSpace(*entry.Secrets)
		if secrets == "" {
			return connector.Config{}, fmt.Errorf("database connector %q has an empty secrets reference", name)
		}
	}
	return dbconfig.Resolve(ctx, name, entry.Driver, entry.DSN, secrets)
}
