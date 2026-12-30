package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	identity "github.com/viant/agently-core/protocol/resource"
	"github.com/viant/agently-core/runtime/requestctx"
	"github.com/viant/forge/backend/types"
)

// WindowRequestContext carries only a revalidated server instance pin. A wire
// resource may constrain the request but cannot authorize a different instance.
func (r *Registry) WindowRequestContext(ctx context.Context, namespace, clientID string, window *WindowSnapshot, requested *identity.ResolvedResource, targets ...*types.WindowTarget) (context.Context, error) {
	if window != nil && window.published != nil {
		if requested != nil || namespace != window.published.Namespace() {
			return nil, identity.ErrResourceDenied
		}
		for _, target := range targets {
			if target != nil && !types.SameConsumerWindowTarget(target, window.published.Variant.Window.ResourceTarget) {
				return nil, identity.ErrResourceDenied
			}
		}
		return r.bridge.PublishedCommandContext(ctx, window.published)
	}
	if !r.canonicalResources() {
		if requested != nil {
			return nil, fmt.Errorf("canonical window resource resolution is not configured")
		}
		return ctx, nil
	}
	if window == nil || window.Resource == nil {
		return nil, identity.ErrResourceDenied
	}
	pin, err := r.bridge.WindowResource(ctx, namespace, clientID, window.WindowID, window.WindowKey)
	if err != nil || pin == nil {
		return nil, identity.ErrResourceDenied
	}
	if window.Resource.URI != pin.URI || window.Resource.ResourceCandidate != pin.ResourceCandidate || window.Resource.AuthorityBinding != pin.AuthorityBinding {
		return nil, identity.ErrResourceDenied
	}
	if requested != nil && (requested.URI != pin.URI || requested.ResourceCandidate != pin.ResourceCandidate || requested.AuthorityBinding != pin.AuthorityBinding) {
		return nil, identity.ErrResourceDenied
	}
	privateTarget, err := r.bridge.WindowResourceTarget(ctx, namespace, clientID, window.WindowID, window.WindowKey)
	if err != nil {
		return nil, err
	}
	if !types.SameConsumerWindowTarget(window.ResourceTarget, privateTarget) {
		return nil, identity.ErrResourceDenied
	}
	for _, target := range targets {
		if target != nil && !types.SameConsumerWindowTarget(target, privateTarget) {
			return nil, identity.ErrResourceDenied
		}
	}
	return requestctx.WithWindowTarget(requestctx.WithResolvedResource(ctx, *pin), privateTarget), nil
}

// ReadDataSourceWindow admits only a list or peek. Published observations are
// never entered into command routing, selection state, or window history.
func (r *Registry) ReadDataSourceWindow(ctx context.Context, conversationID, clientID, windowID, key string, requested *identity.ResolvedResource, target *types.WindowTarget, ref string) (string, *WindowSnapshot, error) {
	clientID, windowID, key = strings.TrimSpace(clientID), strings.TrimSpace(windowID), strings.TrimSpace(key)
	win, handled, err := r.readPublishedDataSourceWindow(ctx, conversationID, clientID, windowID, key, requested, target, ref)
	if handled || err != nil {
		return clientID, win, err
	}
	id, namespace, _, win, err := r.FindReadableWindow(ctx, conversationID, clientID, windowID, key)
	if err != nil {
		return "", nil, err
	}
	if _, err = r.WindowRequestContext(ctx, namespace, id, win, requested, target); err != nil {
		return "", nil, err
	}
	return id, win, nil
}

// PublishedDataSourceFields describes the native snapshot fields present on
// admitted sources. No values, field contents or guessed relevance are exposed.
func (r *Registry) PublishedDataSourceFields(ctx context.Context, conversationID, clientID, windowID, key string) (map[string][]string, error) {
	win, _, err := r.readPublishedDataSourceWindow(ctx, conversationID, clientID, windowID, key, nil, nil, "")
	if err != nil || win == nil {
		return nil, err
	}
	fields := make(map[string][]string)
	for ref, ds := range win.DataSources {
		var names []string
		if populatedObservation(ds.Collection) {
			names = append(names, "collection")
		}
		if len(ds.Form) != 0 {
			names = append(names, "form")
		}
		if populatedObservation(ds.Metrics) {
			names = append(names, "metrics")
		}
		// Preserve a successful empty read, an error and stale data separately.
		if ds.Control["loaded"] == true {
			names = append(names, "control.loaded")
		}
		if populatedObservation(ds.Control["error"]) {
			names = append(names, "control.error")
		}
		if ds.Control["stale"] == true {
			names = append(names, "control.stale")
		}
		if len(names) > 0 {
			fields[ref] = names
		}
	}
	return fields, nil
}

func populatedObservation(value any) bool {
	switch item := value.(type) {
	case nil:
		return false
	case map[string]any:
		return len(item) > 0
	case []any:
		return len(item) > 0
	case string:
		return item != ""
	default:
		return true // zero and false are real observations
	}
}

func (r *Registry) readPublishedDataSourceWindow(ctx context.Context, conversationID, clientID, windowID, key string, requested *identity.ResolvedResource, target *types.WindowTarget, ref string) (*WindowSnapshot, bool, error) {
	observed, handled, err := r.bridge.ReadPublishedSnapshot(ctx, clientID, windowID)
	if err != nil || !handled {
		return nil, handled, err
	}
	if preferred := requestctx.PreferredUIClientIDFromContext(ctx); preferred != "" && preferred != "default" && preferred != clientID {
		return nil, true, identity.ErrResourceDenied
	}
	if observed == nil || observed.Variant == nil || observed.Variant.Window == nil || requested != nil {
		return nil, true, identity.ErrResourceDenied
	}
	var win WindowSnapshot
	if err := json.Unmarshal(observed.Window, &win); err != nil {
		return nil, true, fmt.Errorf("decode published window snapshot: %w", err)
	}
	definition := observed.Variant.Window
	if win.WindowID != windowID || key != "" && key != win.WindowKey ||
		target != nil && !types.SameConsumerWindowTarget(target, definition.ResourceTarget) ||
		win.ResourceTarget != nil && !types.SameConsumerWindowTarget(win.ResourceTarget, definition.ResourceTarget) {
		return nil, true, identity.ErrResourceDenied
	}
	// Reuse the conversation rules for both hosted and application-section windows.
	scope := &Snapshot{ConversationID: observed.ConversationID, Windows: []WindowSnapshot{win}}
	if !snapshotBelongsToConversation(scope, conversationID) || !windowVisibleToConversation(win, conversationID) {
		return nil, true, identity.ErrResourceDenied
	}
	allowed := make(map[string]DataSourceSnapshot)
	for id, ds := range win.DataSources {
		if _, ok := observed.Variant.DataSources[id]; !ok || (ref != "" && ref != id) || (ds.DataSourceRef != "" && ds.DataSourceRef != id) {
			continue
		}
		allowed[id] = ds
	}
	// Only server-authored metadata may determine which fields need redaction.
	result := &WindowSnapshot{WindowID: windowID, WindowKey: win.WindowKey, DataSources: allowed}
	if ref != "" {
		result.Metadata, err = publishedReadMetadata(definition)
		if err != nil {
			return nil, true, err
		}
	}
	return result, true, nil
}
