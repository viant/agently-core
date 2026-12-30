package dbconfig

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/viant/datly/bootstrap/connector"
)

// Environment reads the explicit primary connection. Only the Core store
// provisions an implicit primary SQLite database when no DSN is present.
func Environment() (driver, dsn, secrets string) {
	return strings.TrimSpace(os.Getenv("AGENTLY_DB_DRIVER")), strings.TrimSpace(os.Getenv("AGENTLY_DB_DSN")), strings.TrimSpace(os.Getenv("AGENTLY_DB_SECRETS"))
}

// Resolve applies the same Scy and pool settings to primary and named stores.
func Resolve(ctx context.Context, name, driver, dsn, secrets string) (connector.Config, error) {
	driver, dsn = strings.TrimSpace(driver), strings.TrimSpace(dsn)
	if driver == "" || dsn == "" {
		return connector.Config{}, fmt.Errorf("database connector %q requires driver and dsn", name)
	}
	expanded, resource, err := ExpandDSN(ctx, dsn, secrets)
	if ctx.Err() != nil {
		return connector.Config{}, ctx.Err()
	}
	if err != nil {
		return connector.Config{}, &secretError{name, err}
	}
	if secrets != "" && (resource == nil || strings.TrimSpace(expanded) == "") {
		return connector.Config{}, fmt.Errorf("database connector %q could not resolve credentials", name)
	}
	result := connector.Config{Name: name, Driver: driver, DSN: expanded}
	if strings.EqualFold(driver, "mysql") {
		result.ConnMaxLifetimeMs = int((55 * time.Minute) / time.Millisecond)
		result.ConnMaxIdleTimeMs = int((5 * time.Minute) / time.Millisecond)
		result.MaxIdleConns = 4
	} else if strings.EqualFold(driver, "sqlite3") || strings.EqualFold(driver, "sqlite") {
		result.MaxOpenConns = 2
		result.MaxIdleConns = 2
	}
	return result, nil
}

// The wrapped provider error can contain secret URLs or raw resource data.
type secretError struct {
	name  string
	cause error
}

func (e *secretError) Error() string {
	return fmt.Sprintf("database connector %q failed to load Scy credentials", e.name)
}
func (e *secretError) Unwrap() error { return e.cause }
