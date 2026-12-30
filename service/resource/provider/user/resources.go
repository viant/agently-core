package user

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	iauth "github.com/viant/agently-core/internal/auth"
	"github.com/viant/agently-core/internal/store/workspaceresource"
	primitive "github.com/viant/agently-core/protocol/primitive"
	identity "github.com/viant/agently-core/protocol/resource"
	"github.com/viant/agently-core/service/resource/provider"
	shared "github.com/viant/forge/backend/resourcehost"
)

// Resources adds kind-neutral definitions to the existing user catalog.
// Reports continue to use their current persistence and validation.
type Resources struct {
	*Reports
	gateway    *shared.Gateway
	store      workspaceresource.Store
	provider   string
	workspace  string
	actor      provider.ActorResolver
	validators map[string]provider.LocalResourceValidator
}

func NewResources(reports *Reports, store workspaceresource.Store, providerID, workspace string, actor provider.ActorResolver, validators map[string]provider.LocalResourceValidator) *Resources {
	return &Resources{Reports: reports, store: store, provider: providerID, workspace: workspace,
		actor: actor, validators: maps.Clone(validators)}
}

func (r *Resources) Namespaces() []primitive.NamespaceCapabilities {
	namespace := primitive.NamespaceCapabilities{ProviderIdentity: r.provider, Namespace: "users"}
	if r.Reports != nil {
		namespace.Kinds = r.Reports.Namespaces()[0].Kinds
	}
	for _, kind := range slices.Sorted(maps.Keys(r.validators)) {
		operations := []string{"list", "get", "create", "update", "archive"}
		if r.gateway != nil {
			operations = append(operations, "clone")
		}
		namespace.Kinds = append(namespace.Kinds, primitive.KindSupport{
			Kind: kind, FormatVersions: []int64{1}, Operations: operations,
		})
	}
	return []primitive.NamespaceCapabilities{namespace}
}

func (r *Resources) scope(ctx context.Context, actor identity.VerifiedActor) (owner, scope string, err error) {
	owner, err = CanonicalOwner(ctx)
	if err != nil {
		return "", "", err
	}
	return owner, workspaceresource.Key(r.workspace, actor.Issuer, actor.TenantID, actor.AccountID, iauth.Provider(ctx), owner), nil
}

func (r *Resources) target(ctx context.Context, value string) (target, error) {
	uri, err := identity.ParseResourceURI(value)
	if err != nil || r.validators[uri.Kind] == nil {
		return target{}, identity.ErrResource
	}
	if _, _, err = OwnURI(ctx, uri); err != nil {
		return target{}, err
	}
	actor, err := r.actor(ctx)
	if err != nil {
		return target{}, err
	}
	owner, scope, err := r.scope(ctx, actor)
	return target{ResourceURI: uri, Scope: scope, Owner: owner, Key: workspaceresource.Key(uri.String())}, err
}

type target struct {
	identity.ResourceURI
	Scope string
	Owner string
	Key   string
}

func (r *Resources) ListMetadataPage(ctx context.Context, kind, namespace, cursor string, limit int) ([]primitive.ResourceState, string, error) {
	if kind == "report" && r.Reports != nil {
		return r.Reports.ListMetadataPage(ctx, kind, namespace, cursor, limit)
	}
	if r.validators[kind] == nil || namespace != "" && namespace != "users" {
		return nil, "", nil
	}
	if limit < 1 || (cursor != "" && !validKey(cursor)) {
		return nil, "", identity.ErrResource
	}
	actor, err := r.actor(ctx)
	if err != nil {
		return nil, "", err
	}
	return r.list(ctx, actor, kind, cursor, limit)
}

func validKey(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == 32 && hex.EncodeToString(raw) == value
}

func (r *Resources) list(ctx context.Context, actor identity.VerifiedActor, kind, cursor string, limit int) ([]primitive.ResourceState, string, error) {
	owner, scope, err := r.scope(ctx, actor)
	if err != nil {
		return nil, "", err
	}
	rows, err := r.store.List(ctx, scope, kind, cursor, limit+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = rows[limit-1].ResourceKey
	}
	items := make([]primitive.ResourceState, 0, len(rows))
	for _, row := range rows {
		uri, err := identity.ParseResourceURI(row.ResourceUri)
		if err != nil || uri.Kind != kind {
			return nil, "", identity.ErrResource
		}
		if _, _, err = OwnURI(ctx, uri); err != nil {
			return nil, "", err
		}
		items = append(items, primitive.ResourceState{URI: row.ResourceUri, Name: uri.Name, Kind: kind, Namespace: uri.Namespace,
			OwnerID: owner, Title: row.Title, FormatVersion: row.FormatVersion, Lifecycle: identity.WorkingCandidate,
			Revision: identity.WorkingCandidate, RowEtag: row.Revision, DraftRevision: row.Revision, ContentFingerprint: row.Fingerprint})
	}
	return items, next, nil
}

func (r *Resources) List(ctx context.Context, actor identity.VerifiedActor, kind, namespace string) ([]provider.LocalResourceBinding, error) {
	if kind == "report" && r.Reports != nil {
		return r.Reports.List(ctx, actor, kind, namespace)
	}
	if r.validators[kind] == nil || namespace != "" && namespace != "users" {
		return nil, nil
	}
	var bindings []provider.LocalResourceBinding
	cursor := ""
	for {
		items, next, err := r.list(ctx, actor, kind, cursor, 100)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			uri, _ := identity.ParseResourceURI(item.URI)
			bindings = append(bindings, r.binding(uri, item.OwnerID, item.Title, item.FormatVersion, "", nil))
		}
		if next == "" {
			return bindings, nil
		}
		cursor = next
	}
}

func (r *Resources) Lookup(ctx context.Context, actor identity.VerifiedActor, uri identity.ResourceURI) (provider.LocalResourceBinding, error) {
	if uri.Kind == "report" && r.Reports != nil {
		return r.Reports.Lookup(ctx, actor, uri)
	}
	if _, _, err := OwnURI(ctx, uri); err != nil {
		return provider.LocalResourceBinding{}, err
	}
	owner, scope, err := r.scope(ctx, actor)
	if err != nil {
		return provider.LocalResourceBinding{}, err
	}
	row, err := r.current(ctx, target{ResourceURI: uri, Scope: scope, Owner: owner, Key: workspaceresource.Key(uri.String())})
	if err != nil {
		return provider.LocalResourceBinding{}, err
	}
	return r.binding(uri, owner, row.Title, row.FormatVersion, scope, row), nil
}

func (r *Resources) binding(uri identity.ResourceURI, owner, title string, version int64, loadedScope string, loaded *workspaceresource.Row) provider.LocalResourceBinding {
	return provider.LocalResourceBinding{URI: uri.String(), OwnerID: owner, Title: title, FormatVersion: version,
		Resolver: func(ctx context.Context, actor identity.VerifiedActor, operation string) (*identity.ResourceResolver, error) {
			if err := Authorize(ctx, actor, uri, operation); err != nil {
				return nil, err
			}
			_, scope, err := r.scope(ctx, actor)
			if err != nil {
				return nil, err
			}
			key := target{ResourceURI: uri, Scope: scope, Owner: owner, Key: workspaceresource.Key(uri.String())}

			return &identity.ResourceResolver{ProviderIdentity: r.provider,
				Source: &identity.LocalResource{URI: uri, Load: func(ctx context.Context) (json.RawMessage, error) {
					if loaded != nil {
						if scope != loadedScope {
							return nil, identity.ErrResourceDenied
						}
						return definitionBytes(loaded), nil
					}
					row, err := r.current(ctx, key)
					if err != nil {
						return nil, err
					}
					return definitionBytes(row), nil
				}},
				Policy: ownedWorkingPolicy{userReportWorkingPolicy{uri: uri.String(), actor: actor}, scope},
			}, nil
		},
	}
}

type ownedWorkingPolicy struct {
	userReportWorkingPolicy
	scope string
}

func (p ownedWorkingPolicy) SelectRevision(ctx context.Context, ref identity.ResourceRef, candidates []identity.ResourceCandidate) (identity.ResourceDecision, error) {
	decision, err := p.userReportWorkingPolicy.SelectRevision(ctx, ref, candidates)
	if err == nil {
		decision.AuthorityBinding = "user:" + workspaceresource.Key(decision.AuthorityBinding, p.scope, p.actor.IdentityRevision)
	}
	return decision, err
}

func (r *Resources) current(ctx context.Context, key target) (*workspaceresource.Row, error) {
	row, err := r.store.Get(ctx, key.Scope, key.Kind, key.Key, 0, "")
	if err != nil {
		return nil, err
	}
	return checkedCurrent(row, key)
}

func checkedCurrent(row *workspaceresource.Row, key target) (*workspaceresource.Row, error) {
	if row == nil || row.Archived != 0 {
		return nil, provider.ErrCatalogNotFound
	}
	if row.ResourceUri != key.String() {
		return nil, provider.ErrCatalogCollision
	}
	return row, nil
}

func (r *Resources) GetResource(ctx context.Context, value string) (*primitive.ResourceDescriptor, error) {
	if uri, _ := identity.ParseResourceURI(value); uri.Kind == "report" && r.Reports != nil {
		return r.Reports.GetResource(ctx, value)
	}
	key, err := r.target(ctx, value)
	if err != nil {
		return nil, err
	}
	row, err := r.store.HeadMetadata(ctx, key.Scope, key.Kind, key.Key)
	if err != nil {
		return nil, err
	}
	row, err = checkedCurrent(row, key)
	if err != nil {
		return nil, err
	}
	return &primitive.ResourceDescriptor{ResourceResult: *receipt(row, false), ResourceKind: key.Kind,
		Namespace: key.Namespace, Name: key.Name, OwnerID: key.Owner, Title: row.Title, Lifecycle: identity.WorkingCandidate}, nil
}

func (r *Resources) CreateResource(ctx context.Context, input primitive.CreateResourceInput) (*primitive.ResourceResult, error) {
	if uri, _ := identity.ParseResourceURI(input.URI); uri.Kind == "report" && r.Reports != nil {
		return r.Reports.CreateResource(ctx, input)
	}
	if input.WorkspaceID != "" || input.GroupID != "" || input.ACLMode != "" || len(input.SourceManifest) != 0 {
		return nil, identity.ErrResource
	}
	key, err := r.target(ctx, input.URI)
	if err != nil {
		return nil, err
	}
	if err = r.validate(key.Kind, input.FormatVersion, input.Definition); err != nil {
		return nil, err
	}
	hash := workspaceresource.Key("create", input)
	row := &workspaceresource.Row{Revision: 1, FormatVersion: input.FormatVersion, Title: input.Title, Data: input.Definition}
	return r.append(ctx, key, row, input.IdempotencyKey, hash, nil)
}

func (r *Resources) UpdateDraft(ctx context.Context, value string, input primitive.UpdateDraftInput) (*primitive.ResourceResult, error) {
	if uri, _ := identity.ParseResourceURI(value); uri.Kind == "report" && r.Reports != nil {
		return r.Reports.UpdateDraft(ctx, value, input)
	}
	if len(input.SourceManifest) != 0 || input.ExpectedDraftRevision < 1 {
		return nil, identity.ErrResource
	}
	key, err := r.target(ctx, value)
	if err != nil {
		return nil, err
	}
	if err = r.validate(key.Kind, input.FormatVersion, input.Definition); err != nil {
		return nil, err
	}
	hash := workspaceresource.Key("update", input)
	if existing, err := r.replay(ctx, key, input.IdempotencyKey, hash); err != nil || existing != nil {
		return existing, err
	}
	row, err := r.current(ctx, key)
	if err != nil {
		return nil, err
	}
	if input.ExpectedDraftRevision != row.Revision ||
		input.ExpectedRowEtag != 0 && input.ExpectedRowEtag != row.Revision ||
		input.ExpectedContentFingerprint != "" && input.ExpectedContentFingerprint != row.Fingerprint {
		return nil, identity.ErrResourceStale
	}
	origin, err := sourceOf(row)
	if err != nil {
		return nil, err
	}
	row.Revision++
	row.FormatVersion = input.FormatVersion
	row.Data = input.Definition
	if input.Title != nil {
		row.Title = *input.Title
	}
	return r.append(ctx, key, row, input.IdempotencyKey, hash, origin)
}

func (r *Resources) ArchiveResource(ctx context.Context, value string, input primitive.ArchiveResourceInput) (*primitive.ResourceResult, error) {
	if uri, _ := identity.ParseResourceURI(value); uri.Kind == "report" && r.Reports != nil {
		return r.Reports.ArchiveResource(ctx, value, input)
	}
	key, err := r.target(ctx, value)
	if err != nil {
		return nil, err
	}
	hash := workspaceresource.Key("archive", input)
	if existing, err := r.replay(ctx, key, input.IdempotencyKey, hash); err != nil || existing != nil {
		return existing, err
	}
	row, err := r.current(ctx, key)
	if err != nil {
		return nil, err
	}
	if input.ExpectedHeadRevision != row.Revision {
		return nil, identity.ErrResourceStale
	}
	row.Revision++
	row.Archived = 1
	row.Data = []byte("{}")
	return r.append(ctx, key, row, input.IdempotencyKey, hash, nil)
}

func (r *Resources) CloneResource(ctx context.Context, input primitive.CloneResourceInput) (*primitive.ResourceResult, error) {
	if uri, _ := identity.ParseResourceURI(input.TargetURI); uri.Kind == "report" && r.Reports != nil {
		return r.Reports.CloneResource(ctx, input)
	}
	return r.cloneDefinition(ctx, input)
}

func (*Resources) StampResource(context.Context, string, primitive.StampResourceInput) (*primitive.ResourceResult, error) {
	return nil, errors.ErrUnsupported
}

func (r *Resources) validate(kind string, version int64, data json.RawMessage) error {
	// The shared MCP provider owns kind-specific payload validation. Apply the
	// storage bound before expanding the immutable revision row.
	if version != 1 || len(data) == 0 || len(data) > (1<<24)-1 || bytes.IndexByte(data, 0) >= 0 || r.validators[kind] == nil {
		return identity.ErrResource
	}
	return nil
}

func receipt(row *workspaceresource.Row, replay bool) *primitive.ResourceResult {
	return &primitive.ResourceResult{URI: row.ResourceUri, DraftRevision: row.Revision, RowEtag: row.Revision,
		ContentFingerprint: row.Fingerprint, Replay: replay}
}

func (r *Resources) replay(ctx context.Context, key target, request, hash string) (*primitive.ResourceResult, error) {
	if len(request) > 512 {
		return nil, identity.ErrResource
	}
	if request == "" {
		return nil, nil
	}
	row, err := r.store.Get(ctx, key.Scope, key.Kind, key.Key, 0, workspaceresource.Key(request))
	if err != nil || row == nil {
		return nil, err
	}
	if row.ResourceUri != key.String() || row.RequestHash != hash {
		return nil, identity.ErrResourceStale
	}
	return receipt(row, true), nil
}

func (r *Resources) append(ctx context.Context, key target, row *workspaceresource.Row, request, hash string, origin *DefinitionSource) (*primitive.ResourceResult, error) {
	if len(request) > 512 {
		return nil, identity.ErrResource
	}
	row.ResourceUri, row.ResourceKey = key.String(), key.Key
	row.Fingerprint = identity.ContentFingerprint(row.Data)
	if origin != nil {
		meta, err := json.Marshal(origin)
		if err != nil {
			return nil, err
		}
		data := make([]byte, 0, len(row.Data)+1+len(meta))
		data = append(data, row.Data...)
		data = append(data, 0)
		row.Data = append(data, meta...)
	}
	if len(row.Data) > (1<<24)-1 {
		return nil, identity.ErrResource
	}
	row.RequestKey, row.RequestHash = nil, hash
	if request != "" {
		requestKey := workspaceresource.Key(request)
		row.RequestKey = &requestKey
	}
	if err := r.store.Append(ctx, key.Scope, key.Kind, row); err != nil {
		if !errors.Is(err, workspaceresource.ErrConflict) {
			return nil, err
		}
		if existing, replayErr := r.replay(ctx, key, request, hash); replayErr != nil || existing != nil {
			return existing, replayErr
		}
		return nil, errors.Join(identity.ErrResourceStale, err)
	}
	return receipt(row, false), nil
}
