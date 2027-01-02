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
	"github.com/viant/agently-core/internal/datly/workspaceresource/revision"
	write "github.com/viant/agently-core/internal/datly/workspaceresource/write"
	"github.com/viant/datly/exec"
	"github.com/viant/datly/spec"
	"github.com/viant/sqlx/io/errx"
)

var ErrConflict = errors.New("workspace resource revision already exists")

// Row is the provider contract. Data holds the exact definition and its
// optional source snapshot. Only pre-upgrade records use JSON metadata.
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

// Store is immutable after the provider starts. An upgraded database can
// read legacy rows alongside indexed revisions without rewriting any history.
type Store struct {
	invoker  exec.ComponentInvoker
	extended bool // write typed revisions
	legacy   bool // include split records in reads
	mysql    bool
}

var readerTarget = exec.ComponentTarget{
	Component: spec.Key{Kind: spec.KindComponent, Scope: reflect.TypeFor[read.ReaderComponent]().PkgPath(), Name: "reader"},
	Route:     spec.RouteRef{Method: "GET", Path: "/v1/internal/agently/workspace-resource"},
}

var writerTarget = exec.ComponentTarget{
	Component: spec.Key{Kind: spec.KindComponent, Scope: reflect.TypeFor[write.WriterComponent]().PkgPath(), Name: "writer"},
	Route:     spec.RouteRef{Method: "POST", Path: "/v1/internal/agently/workspace-resource"},
}

var revisionTarget = exec.ComponentTarget{
	Component: spec.Key{Kind: spec.KindComponent, Scope: reflect.TypeFor[revision.WriterComponent]().PkgPath(), Name: "writer"},
	Route:     spec.RouteRef{Method: "POST", Path: "/v1/internal/agently/workspace-resource/revision"},
}

func Key(parts ...any) string {
	raw, _ := json.Marshal(parts)
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func (s Store) read(ctx context.Context, input *read.Input) ([]*Row, error) {
	result, err := s.invoker.InvokeComponent(ctx, exec.ComponentRequest{Target: readerTarget, Input: input})
	if err != nil {
		return nil, fmt.Errorf("read workspace resource: %w", err)
	}
	output, ok := result.(*read.Output)
	if !ok || output == nil {
		return nil, fmt.Errorf("workspace resource reader returned %T", result)
	}
	rows := make([]*Row, 0, len(output.Data))
	for _, record := range output.Data {
		if input.Extended && len(record.Metadata) == 0 {
			if record.Revision < 1 || record.Name != Key(input.Scope, input.ResourceKind, record.ResourceKey, record.Revision) {
				return nil, fmt.Errorf("workspace resource revision identity mismatch")
			}
			rows = append(rows, &Row{Data: record.Data, ResourceUri: record.ResourceUri, ResourceKey: record.ResourceKey,
				Revision: record.Revision, FormatVersion: record.FormatVersion, Title: record.Title, Archived: record.Archived,
				Fingerprint: record.Fingerprint, RequestKey: record.RequestKey, RequestHash: record.RequestHash})
			continue
		}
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

func (s Store) query(scope, kind, key string, limit int) *read.Input {
	base := prefix(scope, kind)
	input := &read.Input{}
	input.SetExtended(s.extended)
	input.SetNativeOnly(!s.legacy)
	input.SetScope(scope)
	input.SetResourceKind(kind)
	input.SetResourceKey(key)
	input.SetKind(base + "meta")
	input.SetBodyKind(base + "body")
	input.SetLimit(limit)
	return input
}

func (s Store) Get(ctx context.Context, scope, kind, key string, revision int64, requestKey string) (*Row, error) {
	input := s.query(scope, kind, key, 1)
	switch {
	case revision > 0:
		input.SetExactName(revisionName(key, revision))
		input.SetByRevision(true)
		input.SetRevision(revision)
	case requestKey != "":
		input.SetRequestKind(prefix(scope, kind) + "request")
		input.SetRequestName(key + requestKey)
		input.SetByRequest(true)
		input.SetRequestKey(requestKey)
		// MySQL compares our ASCII key with the binary receipt directly.
		// A CHAR cast would inherit the client collation instead of the table's.
		input.SetBinaryReceipt(s.mysql)
	default:
		s.latest(input, key)
	}
	return s.one(ctx, input)
}

func (s Store) latest(input *read.Input, key string) {
	if s.legacy {
		input.SetAfter(key)
		input.SetBefore(key + "z")
		if s.extended {
			// Each branch has at most one head. Select the newer of the two.
			input.SetOrderBy("revision DESC")
		}
	}
}

func (s Store) HeadMetadata(ctx context.Context, scope, kind, key string) (*Row, error) {
	input := s.query(scope, kind, key, 1)
	s.latest(input, key)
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
	input := s.query(scope, kind, "", limit)
	input.SetList(true)
	input.SetMetadataOnly(true)
	if s.extended {
		input.SetOrderBy("resource_key")
	} else {
		input.SetOrderBy("name")
	}
	if s.legacy && after != "" {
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

func (s Store) Append(ctx context.Context, scope, kind string, row *Row) error {
	target := writerTarget
	var input any
	if s.extended {
		if s.legacy && row.Revision == 1 {
			if err := s.checkLegacyCreate(ctx, scope, kind, row.ResourceKey); err != nil {
				return err
			}
		}
		target = revisionTarget
		input = revisionInput(scope, kind, row)
	} else {
		legacy, err := legacyInput(scope, kind, row)
		if err != nil {
			return err
		}
		input = legacy
	}
	value, err := s.invoker.InvokeComponent(ctx, exec.ComponentRequest{Target: target, Input: input})
	if errx.IsDuplicateKey(err) {
		return errors.Join(ErrConflict, err)
	}
	if err != nil {
		return fmt.Errorf("append workspace resource revision: %w", err)
	}
	_, legacyOK := value.(*write.Output)
	_, revisionOK := value.(*revision.Output)
	if s.extended && !revisionOK || !s.extended && !legacyOK {
		return fmt.Errorf("workspace resource writer returned %T", value)
	}
	return nil
}

// A v44 creation has no key in either new unique index. Preserve
// create-only semantics and let the provider resolve an earlier receipt.
func (s Store) checkLegacyCreate(ctx context.Context, scope, kind, key string) error {
	check := s.query(scope, kind, key, 1)
	check.SetExtended(false)
	check.SetByRevision(true)
	check.SetExactName(revisionName(key, 1))
	check.SetMetadataOnly(true)
	existing, err := s.one(ctx, check)
	if err != nil {
		return err
	}
	if existing != nil {
		return ErrConflict
	}
	return nil
}

func revisionInput(scope, kind string, row *Row) *revision.Input {
	record := &revision.ResourceRevision{}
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
	input := &revision.Input{}
	input.SetRows([]*revision.ResourceRevision{record})
	return input
}

// A v44 insert reserves metadata, payload and the optional receipt atomically.
func legacyInput(scope, kind string, row *Row) (*write.Input, error) {
	metadata, err := json.Marshal(row)
	if err != nil {
		return nil, fmt.Errorf("encode workspace resource metadata: %w", err)
	}
	base := prefix(scope, kind)
	name := revisionName(row.ResourceKey, row.Revision)
	rows := []*write.ResourceRevision{entry(base+"meta", name, metadata), entry(base+"body", name, row.Data)}
	if row.RequestKey != nil {
		rows = append(rows, entry(base+"request", row.ResourceKey+*row.RequestKey, []byte(name)))
	}
	input := &write.Input{}
	input.SetRows(rows)
	return input, nil
}
