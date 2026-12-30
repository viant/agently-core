package user

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/viant/agently-core/internal/store/workspaceresource"
	primitive "github.com/viant/agently-core/protocol/primitive"
	identity "github.com/viant/agently-core/protocol/resource"
	useruri "github.com/viant/agently-core/protocol/resource/user"
	"github.com/viant/agently-core/service/resource/provider"
	shared "github.com/viant/forge/backend/resourcehost"
)

// DefinitionSource is written only by the owner after an authorized source read.
// The immutable snapshot is another revision in the same user scope. Edits
// retain a reference to it instead of duplicating large skill packages.
type DefinitionSource struct {
	Provider         string `json:"provider"`
	URI              string `json:"uri"`
	Revision         string `json:"revision,omitempty"`
	Fingerprint      string `json:"fingerprint"`
	SnapshotURI      string `json:"snapshotUri"`
	SnapshotRevision int64  `json:"snapshotRevision"`
}

func (r *Resources) SetGateway(gateway *shared.Gateway) {
	r.gateway = gateway
}

// The existing blob holds exact definition bytes. A zero byte cannot occur
// in JSON, so older bare definitions and caller-authored fields are unambiguous.
func definitionBytes(row *workspaceresource.Row) []byte {
	data, _, _ := bytes.Cut(row.Data, []byte{0})
	return data
}

func sourceOf(row *workspaceresource.Row) (*DefinitionSource, error) {
	_, raw, ok := bytes.Cut(row.Data, []byte{0})
	if !ok {
		return nil, nil
	}
	var source DefinitionSource
	if json.Unmarshal(raw, &source) != nil || source.Provider == "" || source.Fingerprint == "" || source.SnapshotRevision < 1 {
		return nil, identity.ErrResource
	}
	return &source, nil
}

func (r *Resources) readDefinition(ctx context.Context, ref identity.ResourceRef, owner string) (*shared.Result[json.RawMessage], error) {
	uri, err := identity.ParseResourceURI(ref.URI)
	if err != nil || r.validators[uri.Kind] == nil {
		return nil, identity.ErrResource
	}
	if r.gateway == nil {
		return nil, provider.ErrUnavailable
	}
	connection, err := r.gateway.ConnectionForResource(ctx, uri, owner)
	if err != nil {
		return nil, err
	}
	return shared.Get[json.RawMessage](ctx, r.gateway, connection, ref, nil)
}

func (r *Resources) copySource(ctx context.Context, key target, ref identity.ResourceRef, owner, expected string) ([]byte, *DefinitionSource, string, error) {
	uri, err := identity.ParseResourceURI(ref.URI)
	if err != nil || uri.Kind != key.Kind || uri == key.ResourceURI {
		return nil, nil, "", identity.ErrResource
	}
	if uri.Namespace == useruri.Namespace {
		if owner != "" && owner != r.provider {
			return nil, nil, "", identity.ErrResourceDenied
		}
		if ref.Revision != "" && ref.Revision != identity.WorkingCandidate {
			return nil, nil, "", identity.ErrResourceStale
		}
		sourceKey, err := r.target(ctx, ref.URI)
		if err != nil {
			return nil, nil, "", err
		}
		if sourceKey.Scope != key.Scope {
			return nil, nil, "", identity.ErrResourceDenied
		}
		row, err := r.current(ctx, sourceKey)
		if err != nil {
			return nil, nil, "", err
		}
		if expected != "" && expected != row.Fingerprint {
			return nil, nil, "", identity.ErrResourceStale
		}
		origin, err := sourceOf(row)
		if err != nil {
			return nil, nil, "", err
		}
		if origin == nil {
			origin = &DefinitionSource{Provider: r.provider, URI: ref.URI, Revision: identity.WorkingCandidate, Fingerprint: row.Fingerprint, SnapshotURI: key.String(), SnapshotRevision: 1}
		}
		return definitionBytes(row), origin, row.Title, nil
	}
	got, err := r.readDefinition(ctx, ref, owner)
	if err != nil {
		return nil, nil, "", err
	}
	pin := got.ResolvedResource
	if pin == nil || got.Resource == nil || pin.URI != ref.URI || got.Resource.FormatVersion != 1 {
		return nil, nil, "", identity.ErrResource
	}
	if expected != "" && pin.ContentFingerprint != expected {
		return nil, nil, "", identity.ErrResourceStale
	}
	origin := &DefinitionSource{Provider: pin.ProviderIdentity, URI: pin.URI, Revision: pin.Selector(), Fingerprint: pin.ContentFingerprint, SnapshotURI: key.String(), SnapshotRevision: 1}
	if got.Resource.Revision != "" {
		origin.Revision = got.Resource.Revision
	} else if got.Resource.Stamp > 0 {
		origin.Revision = strconv.FormatInt(got.Resource.Stamp, 10)
	}
	return got.Definition, origin, got.Resource.Title, nil
}

func (r *Resources) cloneDefinition(ctx context.Context, input primitive.CloneResourceInput) (*primitive.ResourceResult, error) {
	if input.TargetWorkspaceID != "" || r.gateway == nil {
		return nil, identity.ErrResource
	}
	key, err := r.target(ctx, input.TargetURI)
	if err != nil {
		return nil, err
	}
	hash := workspaceresource.Key("clone", input)
	if prior, err := r.replay(ctx, key, input.IdempotencyKey, hash); err != nil || prior != nil {
		return prior, err
	}
	data, origin, title, err := r.copySource(ctx, key, input.Source, input.SourceProvider, input.ExpectedSourceFingerprint)
	if err != nil {
		return nil, fmt.Errorf("copy %s source: %w", key.Kind, err)
	}
	if input.Title != "" {
		title = input.Title
	}
	if err = r.validators[key.Kind](1, data); err != nil {
		return nil, err
	}
	row := &workspaceresource.Row{Revision: 1, FormatVersion: 1, Data: data, Title: title}
	return r.append(ctx, key, row, input.IdempotencyKey, hash, origin)
}

// ResetDefinition uses the original immutable revision or explicitly adopts
// the currently authorized source. Both use the same conditional append as edits.
func (r *Resources) ResetDefinition(ctx context.Context, value string, expected int64, latest bool, request string) (*primitive.ResourceResult, error) {
	key, err := r.target(ctx, value)
	if err != nil {
		return nil, err
	}
	hash := workspaceresource.Key("reset", expected, latest)
	if prior, err := r.replay(ctx, key, request, hash); err != nil || prior != nil {
		return prior, err
	}
	row, err := r.current(ctx, key)
	if err != nil {
		return nil, err
	}
	if expected != row.Revision {
		return nil, identity.ErrResourceStale
	}
	origin, err := sourceOf(row)
	if err != nil {
		return nil, err
	}
	if origin == nil {
		return nil, fmt.Errorf("no recorded source for %s: %w", key.Kind, errors.ErrUnsupported)
	}
	if latest {
		row.Data, origin, _, err = r.copySource(ctx, key, identity.ResourceRef{URI: origin.URI}, origin.Provider, "")
		if err != nil {
			return nil, fmt.Errorf("resolve latest %s: %w", key.Kind, err)
		}
		origin.SnapshotRevision = row.Revision + 1
	} else {
		snapshot, err := r.target(ctx, origin.SnapshotURI)
		if err != nil {
			return nil, err
		}
		if snapshot.Scope != key.Scope || snapshot.Kind != key.Kind {
			return nil, identity.ErrResourceDenied
		}
		saved, err := r.store.Get(ctx, key.Scope, key.Kind, snapshot.Key, origin.SnapshotRevision, "")
		if err != nil {
			return nil, err
		}
		if saved == nil || saved.ResourceUri != origin.SnapshotURI || saved.Archived != 0 || identity.ContentFingerprint(definitionBytes(saved)) != origin.Fingerprint {
			return nil, identity.ErrResourceStale
		}
		row.Data = definitionBytes(saved)
	}
	if err = r.validators[key.Kind](row.FormatVersion, row.Data); err != nil {
		return nil, err
	}
	row.Revision++
	return r.append(ctx, key, row, request, hash, origin)
}
