// Package workspaceresource persists owner-scoped definitions through Datly.
package workspaceresource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	read "github.com/viant/agently-core/internal/datly/workspaceresource/read"
	write "github.com/viant/agently-core/internal/datly/workspaceresource/write"
	"github.com/viant/datly/exec"
	"github.com/viant/datly/spec"
	"github.com/viant/sqlx/io/errx"
)

var ErrConflict = errors.New("workspace resource revision already exists")

// Row is the provider contract. Data holds the exact definition and its
// optional source snapshot. Catalog pages only decode the compact metadata.
type Row struct {
	Data          []byte  `json:"-"`
	ResourceUri   string  `json:"uri"`
	ResourceKey   string  `json:"key"`
	Revision      int64   `json:"revision"`
	FormatVersion int64   `json:"formatVersion"`
	Title         string  `json:"title"`
	Archived      int64   `json:"archived"`
	Fingerprint   string  `json:"fingerprint"`
	RequestKey    *string `json:"requestKey,omitempty"`
	RequestHash   string  `json:"requestHash"`
}

type Store struct {
	Invoker exec.ComponentInvoker
}

var readerTarget = exec.ComponentTarget{
	Component: spec.Key{Kind: spec.KindComponent, Scope: reflect.TypeFor[read.ReaderComponent]().PkgPath(), Name: "reader"},
	Route:     spec.RouteRef{Method: "GET", Path: "/v1/internal/agently/workspace-resource"},
}

var writerTarget = exec.ComponentTarget{
	Component: spec.Key{Kind: spec.KindComponent, Scope: reflect.TypeFor[write.WriterComponent]().PkgPath(), Name: "writer"},
	Route:     spec.RouteRef{Method: "POST", Path: "/v1/internal/agently/workspace-resource"},
}

func Key(parts ...any) string {
	raw, _ := json.Marshal(parts)
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func (s Store) read(ctx context.Context, input *read.Input) ([]*Row, error) {
	result, err := s.Invoker.InvokeComponent(ctx, exec.ComponentRequest{Target: readerTarget, Input: input})
	if err != nil {
		return nil, fmt.Errorf("read workspace resource: %w", err)
	}
	output, ok := result.(*read.Output)
	if !ok || output == nil {
		return nil, fmt.Errorf("workspace resource reader returned %T", result)
	}
	rows := make([]*Row, 0, len(output.Data))
	for _, record := range output.Data {
		row := &Row{Data: record.Data}
		if err := json.Unmarshal(record.Metadata, row); err != nil {
			return nil, fmt.Errorf("decode workspace resource metadata: %w", err)
		}
		if revisionName(row.ResourceKey, row.Revision) != record.Name {
			return nil, fmt.Errorf("workspace resource revision identity mismatch")
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// Separate kind prefixes keep each owner and type in one indexed range.
// Fixed-width positive revision numbers sort in numeric order on both engines.
func prefix(scope, kind string) string               { return "personal:v1:" + kind + ":" + scope + ":" }
func revisionName(key string, revision int64) string { return fmt.Sprintf("%s%019d", key, revision) }

func query(scope, kind string, limit int) *read.Input {
	base := prefix(scope, kind)
	input := &read.Input{}
	input.SetKind(base + "meta")
	input.SetBodyKind(base + "body")
	input.SetLimit(limit)
	return input
}

func (s Store) Get(ctx context.Context, scope, kind, key string, revision int64, requestKey string) (*Row, error) {
	input := query(scope, kind, 1)
	switch {
	case revision > 0:
		input.SetExactName(revisionName(key, revision))
		input.SetByRevision(true)
	case requestKey != "":
		input.SetRequestKind(prefix(scope, kind) + "request")
		input.SetRequestName(key + requestKey)
		input.SetByRequest(true)
		// MySQL compares our ASCII key with the binary receipt directly.
		// A CHAR cast would inherit the client collation instead of the table's.
		if driver, ok := s.Invoker.(interface {
			ConfiguredDriver(context.Context, string) (string, error)
		}); ok {
			name, err := driver.ConfiguredDriver(ctx, "agently")
			if err != nil {
				return nil, fmt.Errorf("workspace resource connector: %w", err)
			}
			input.SetBinaryReceipt(strings.EqualFold(name, "mysql"))
		}
	default:
		latest(input, key)
	}
	return s.one(ctx, input)
}

func latest(input *read.Input, key string) {
	input.SetAfter(key)
	input.SetBefore(key + "z")
	input.SetOrderBy("name DESC")
}

func (s Store) HeadMetadata(ctx context.Context, scope, kind, key string) (*Row, error) {
	input := query(scope, kind, 1)
	latest(input, key)
	input.SetMetadataOnly(true)
	return s.one(ctx, input)
}

func (s Store) one(ctx context.Context, input *read.Input) (*Row, error) {
	rows, err := s.read(ctx, input)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

func (s Store) List(ctx context.Context, scope, kind, after string, limit int) ([]*Row, error) {
	input := query(scope, kind, limit)
	input.SetList(true)
	input.SetMetadataOnly(true)
	input.SetOrderBy("name")
	if after != "" {
		after += "z"
	}
	input.SetAfter(after)
	return s.read(ctx, input)
}

func entry(kind, name string, data []byte) *write.ResourceRevision {
	record := &write.ResourceRevision{}
	record.SetKind(&kind)
	record.SetName(&name)
	record.SetData(data)
	return record
}

// One native insert batch reserves both the revision and the optional
// request receipt. A collision on either key must roll back the whole write.
func (s Store) Append(ctx context.Context, scope, kind string, row *Row) error {
	metadata, err := json.Marshal(row)
	if err != nil {
		return fmt.Errorf("encode workspace resource metadata: %w", err)
	}
	base := prefix(scope, kind)
	name := revisionName(row.ResourceKey, row.Revision)
	rows := []*write.ResourceRevision{entry(base+"meta", name, metadata), entry(base+"body", name, row.Data)}
	if row.RequestKey != nil {
		rows = append(rows, entry(base+"request", row.ResourceKey+*row.RequestKey, []byte(name)))
	}
	input := &write.Input{}
	input.SetRows(rows)
	value, err := s.Invoker.InvokeComponent(ctx, exec.ComponentRequest{Target: writerTarget, Input: input})
	if errx.IsDuplicateKey(err) {
		return errors.Join(ErrConflict, err)
	}
	if err != nil {
		return fmt.Errorf("append workspace resource revision: %w", err)
	}
	if _, ok := value.(*write.Output); !ok {
		return fmt.Errorf("workspace resource writer returned %T", value)
	}
	return nil
}
