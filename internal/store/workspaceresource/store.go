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

	read "github.com/viant/agently-core/internal/datly/workspaceresource/read"
	write "github.com/viant/agently-core/internal/datly/workspaceresource/write"
	"github.com/viant/datly/exec"
	"github.com/viant/datly/spec"
	"github.com/viant/sqlx/io/errx"
)

var ErrConflict = errors.New("workspace resource revision already exists")

type Row = read.Resource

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
	return output.Data, nil
}

func (s Store) Get(ctx context.Context, scope, kind, key string, revision int64, requestKey string) (*Row, error) {
	input := exactInput(scope, kind, key)
	switch {
	case revision > 0:
		input.SetRevision(revision)
		input.SetByRevision(true)
	case requestKey != "":
		input.SetRequestKey(requestKey)
		input.SetByRequest(true)
	default:
		input.SetHeadOnly(true)
	}
	return s.one(ctx, input)
}

func (s Store) HeadMetadata(ctx context.Context, scope, kind, key string) (*Row, error) {
	input := exactInput(scope, kind, key)
	input.SetHeadOnly(true)
	input.SetMetadataOnly(true)
	return s.one(ctx, input)
}

func exactInput(scope, kind, key string) *read.Input {
	input := &read.Input{}
	input.SetScope(scope)
	input.SetKind(kind)
	input.SetResourceKey(key)
	input.SetByKey(true)
	input.SetLimit(1)
	return input
}

func (s Store) one(ctx context.Context, input *read.Input) (*Row, error) {
	rows, err := s.read(ctx, input)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

func (s Store) List(ctx context.Context, scope, kind, after string, limit int) ([]*Row, error) {
	input := &read.Input{}
	input.SetScope(scope)
	input.SetKind(kind)
	input.SetHeadOnly(true)
	input.SetMetadataOnly(true)
	input.SetLimit(limit)
	input.SetOrderBy("resource_key")
	if after != "" {
		input.SetAfter(after)
		input.SetHasAfter(true)
	}
	return s.read(ctx, input)
}

func (s Store) Append(ctx context.Context, scope, kind string, row *Row) error {
	record := &write.ResourceRevision{}
	name := Key(scope, kind, row.ResourceKey, row.Revision)
	record.SetKind(&kind)
	record.SetName(&name)
	record.SetResourceScope(scope)
	record.SetResourceKey(row.ResourceKey)
	record.SetResourceUri(row.ResourceUri)
	record.SetRevision(row.Revision)
	record.SetFormatVersion(row.FormatVersion)
	record.SetTitle(row.Title)
	record.SetData(row.Data)
	record.SetArchived(row.Archived)
	record.SetFingerprint(row.Fingerprint)
	record.SetRequestKey(row.RequestKey)
	record.SetRequestHash(row.RequestHash)
	input := &write.Input{}
	input.SetRows([]*write.ResourceRevision{record})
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
