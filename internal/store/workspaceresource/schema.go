package workspaceresource

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	"github.com/viant/agently-core/internal/datly/workspaceresource/shape"
	"github.com/viant/datly/exec"
	"github.com/viant/datly/spec"
)

type Native interface {
	exec.ComponentInvoker
	ConfiguredDriver(context.Context, string) (string, error)
}

var shapeTarget = exec.ComponentTarget{
	Component: spec.Key{Kind: spec.KindComponent, Scope: reflect.TypeFor[shape.ReaderComponent]().PkgPath(), Name: "reader"},
	Route:     spec.RouteRef{Method: "GET", Path: "/v1/internal/agently/workspace-resource/shape"},
}

// New selects the storage layout once per provider lifetime. Restart after a
// schema upgrade. A failed probe must never select a different write format.
func New(ctx context.Context, host Native) (Store, error) {
	driver, err := host.ConfiguredDriver(ctx, "agently")
	if err != nil {
		return Store{}, fmt.Errorf("workspace resource connector: %w", err)
	}
	var mysql bool
	switch strings.ToLower(driver) {
	case "mysql":
		mysql = true
	case "sqlite", "sqlite3":
	default:
		return Store{}, fmt.Errorf("unsupported workspace resource driver %q", driver)
	}
	input := &shape.Input{}
	input.SetMySQL(mysql)
	value, err := host.InvokeComponent(ctx, exec.ComponentRequest{Target: shapeTarget, Input: input})
	if err != nil {
		return Store{}, fmt.Errorf("inspect workspace resource schema: %w", err)
	}
	output, ok := value.(*shape.Output)
	if !ok || output == nil || len(output.Data) != 1 || output.Data[0] == nil {
		return Store{}, fmt.Errorf("unexpected workspace resource schema result %T", value)
	}
	layout := output.Data[0]
	store := Store{invoker: host, mysql: mysql}
	switch {
	case layout.BaseCount == 4 && layout.ExtendedCount == 0 && layout.UniqueCount == 0:
		store.legacy = true
	case layout.BaseCount == 4 && layout.ExtendedCount == 10 && layout.UniqueCount == 2:
		store.extended = true
		store.legacy = layout.HasLegacy != 0
	default:
		return Store{}, fmt.Errorf("incomplete workspace_resources schema: %d base columns, %d revision columns, %d unique revision indexes", layout.BaseCount, layout.ExtendedCount, layout.UniqueCount)
	}
	return store, nil
}
