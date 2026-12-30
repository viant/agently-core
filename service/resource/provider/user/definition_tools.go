package user

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/google/uuid"
	primitive "github.com/viant/agently-core/protocol/primitive"
	identity "github.com/viant/agently-core/protocol/resource"
	useruri "github.com/viant/agently-core/protocol/resource/user"
	svc "github.com/viant/agently-core/protocol/tool/service"
	"github.com/viant/agently-core/service/auth"
	shared "github.com/viant/forge/backend/resourcehost"
)

// DefinitionTools extends the authenticated my_workspace service. All creates,
// edits and clones use the same MCP authoring path as the reporting service.
type DefinitionTools struct {
	Resources   *Resources
	Preferences func(context.Context) (*auth.WorkspacePreferences, error)
}

type DefinitionRequest struct {
	Action              string          `json:"action" description:"list, get, resolve, copy, create, update, reset or archive"`
	Kind                string          `json:"kind,omitempty" description:"For list or create use skill, playbook (Agent), or workflow."`
	URI                 string          `json:"uri,omitempty" description:"Source URI for get, resolve or copy. Personal URI for update, reset or archive."`
	Provider            string          `json:"provider,omitempty" description:"Source provider from discovery, if needed to disambiguate."`
	Title               *string         `json:"title,omitempty"`
	Definition          json.RawMessage `json:"definition,omitempty" description:"Complete JSON definition for create or update, as an object or its JSON string. Preserve files and references. Edit the profile for a playbook."`
	ExpectedRevision    int64           `json:"expectedRevision,omitempty" description:"Current personal draft revision for update, archive or reset."`
	ExpectedFingerprint string          `json:"expectedFingerprint,omitempty" description:"Source fingerprint for copy, current fingerprint for update."`
	Latest              bool            `json:"latest,omitempty" description:"Reset to the latest authorized source instead of the recorded original."`
	IdempotencyKey      string          `json:"idempotencyKey,omitempty" description:"Stable request ID required for mutations. Reuse only for retries of the identical edit."`
	Cursor              string          `json:"cursor,omitempty"`
}

type DefinitionResponse struct {
	Resource   *primitive.ResourceResult `json:"resource,omitempty"`
	Provider   string                    `json:"provider,omitempty"`
	Title      string                    `json:"title,omitempty"`
	Definition json.RawMessage           `json:"definition,omitempty"`
	Source     *DefinitionSource         `json:"source,omitempty"`
	Items      []primitive.ResourceState `json:"items,omitempty"`
	NextCursor string                    `json:"nextCursor,omitempty"`
}

func (*DefinitionTools) Methods() svc.Signatures {
	return svc.Signatures{{
		Name:        "resource",
		Description: "Manage private skills, Agents (playbooks) and workflows. List personal definitions by kind. Get an exact URI or resolve a source URI for an unqualified request using its personal default. Use the returned URI for execution. Copy a published or personal definition, then update the copy with its revision. Reset keeps its URI and title. Set or clear defaults with my_workspace:update, using the returned source provider, source URI and personal target URI. Saving a definition does not execute it.",
		Input:       reflect.TypeFor[*DefinitionRequest](), Output: reflect.TypeFor[*DefinitionResponse](),
	}}
}

func (s *DefinitionTools) Method(name string) (svc.Executable, error) {
	if name != "resource" {
		return nil, svc.NewMethodNotFoundError(name)
	}
	return func(ctx context.Context, in, out any) error {
		req, ok := in.(*DefinitionRequest)
		if !ok || req == nil {
			return svc.NewInvalidInputError(in)
		}
		res, ok := out.(*DefinitionResponse)
		if !ok || res == nil {
			return svc.NewInvalidOutputError(out)
		}
		return s.manage(ctx, req, res)
	}, nil
}

func (s *DefinitionTools) manage(ctx context.Context, in *DefinitionRequest, out *DefinitionResponse) error {
	r := s.Resources
	owner, err := CanonicalOwner(ctx)
	if err != nil {
		return err
	}
	kind := in.Kind
	if in.Action != "list" && in.Action != "create" {
		uri, err := identity.ParseResourceURI(in.URI)
		if err != nil {
			return err
		}
		kind = uri.Kind
	}
	if r.validators[kind] == nil {
		return identity.ErrResource
	}
	switch in.Action {
	case "list":
		out.Items, out.NextCursor, err = r.ListMetadataPage(ctx, kind, useruri.Namespace, in.Cursor, 50)
		return err
	case "get", "resolve":
		return s.get(ctx, in, out)
	}
	if in.IdempotencyKey == "" {
		return fmt.Errorf("personal %s requires an idempotencyKey", in.Action)
	}
	if in.Action == "reset" {
		out.Resource, err = r.ResetDefinition(ctx, in.URI, in.ExpectedRevision, in.Latest, in.IdempotencyKey)
		return err
	}
	// The model tool schema advertises RawMessage as a string. Native
	// callers send an object. Unwrap the transport string once, leaving
	// validation, fingerprinting and replay to the owning writer.
	definition := in.Definition
	if (in.Action == "create" || in.Action == "update") && len(definition) > 0 && definition[0] == '"' {
		var text string
		if err := json.Unmarshal(definition, &text); err != nil {
			return fmt.Errorf("decode personal definition: %w", err)
		}
		definition = json.RawMessage(text)
		if !json.Valid(definition) {
			return fmt.Errorf("definition must contain valid JSON: %w", identity.ErrResource)
		}
	}
	writer, err := shared.NewAuthoring(r.gateway, r.provider)
	if err != nil {
		return err
	}
	switch in.Action {
	case "copy", "create":
		id := uuid.NewSHA1(uuid.NameSpaceURL, []byte(owner+"\x00"+in.IdempotencyKey)).String()
		target, err := useruri.NewURI(kind, owner, "copies/"+id)
		if err != nil {
			return err
		}
		title := ""
		if in.Title != nil {
			title = *in.Title
		}
		if in.Action == "copy" {
			if len(in.Definition) != 0 {
				return fmt.Errorf("copy takes the source definition; use update to edit the saved copy")
			}
			out.Resource, err = writer.CloneResource(ctx, primitive.CloneResourceInput{
				Source: identity.ResourceRef{URI: in.URI}, SourceProvider: in.Provider, ExpectedSourceFingerprint: in.ExpectedFingerprint,
				TargetURI: target.String(), Title: title, IdempotencyKey: in.IdempotencyKey,
			})
		} else {
			out.Resource, err = writer.CreateResource(ctx, primitive.CreateResourceInput{
				URI: target.String(), FormatVersion: 1, Title: title,
				Definition: definition, IdempotencyKey: in.IdempotencyKey,
			})
		}
		return err
	case "update":
		out.Resource, err = writer.UpdateDraft(ctx, in.URI, primitive.UpdateDraftInput{
			ExpectedDraftRevision: in.ExpectedRevision, ExpectedContentFingerprint: in.ExpectedFingerprint,
			Title: in.Title, FormatVersion: 1, Definition: definition, IdempotencyKey: in.IdempotencyKey,
		})
	case "archive":
		out.Resource, err = writer.ArchiveResource(ctx, in.URI, primitive.ArchiveResourceInput{ExpectedHeadRevision: in.ExpectedRevision, IdempotencyKey: in.IdempotencyKey})
	default:
		return fmt.Errorf("unknown personal resource action %q", in.Action)
	}
	return err
}

func (s *DefinitionTools) get(ctx context.Context, in *DefinitionRequest, out *DefinitionResponse) error {
	uri, err := identity.ParseResourceURI(in.URI)
	if err != nil {
		return err
	}
	if in.Action == "resolve" && s.Preferences != nil {
		prefs, err := s.Preferences(ctx)
		if err != nil {
			return err
		}
		selected, ambiguous := prefs.PreferredResource(in.URI, in.Provider)
		if ambiguous {
			return fmt.Errorf("multiple personal defaults match this URI, specify its source provider")
		}
		if selected != nil {
			return s.Resources.personalDefinition(ctx, selected.TargetURI, selected, out)
		}
	}
	if uri.Namespace == useruri.Namespace {
		if in.Provider != "" && in.Provider != s.Resources.provider {
			return identity.ErrResourceDenied
		}
		return s.Resources.personalDefinition(ctx, in.URI, nil, out)
	}
	result, err := s.Resources.readDefinition(ctx, identity.ResourceRef{URI: in.URI}, in.Provider)
	if err != nil {
		return err
	}
	out.Resource = &primitive.ResourceResult{URI: in.URI, ContentFingerprint: result.ResolvedResource.ContentFingerprint, Stamp: result.Resource.Stamp}
	out.Provider = result.ResolvedResource.ProviderIdentity
	out.Title = result.Resource.Title
	out.Definition = result.Definition
	return nil
}

func (r *Resources) personalDefinition(ctx context.Context, uri string, expected *auth.WorkspaceResourceDefault, out *DefinitionResponse) error {
	key, err := r.target(ctx, uri)
	if err != nil {
		return err
	}
	row, err := r.current(ctx, key)
	if err != nil {
		return err
	}
	source, err := sourceOf(row)
	if err != nil {
		return err
	}
	if expected != nil && (source == nil || source.URI != expected.SourceURI || source.Provider != expected.SourceProvider) {
		return &auth.WorkspacePreferenceError{Cause: fmt.Errorf("personal definition does not derive from the requested source")}
	}
	out.Resource = receipt(row, false)
	out.Provider = r.provider
	out.Title = row.Title
	out.Definition = definitionBytes(row)
	out.Source = source
	return nil
}

func (r *Resources) ValidatePersonalDefault(ctx context.Context, entry auth.WorkspaceResourceDefault) error {
	return r.personalDefinition(ctx, entry.TargetURI, &entry, &DefinitionResponse{})
}
