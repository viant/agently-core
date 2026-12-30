package service

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"time"

	identity "github.com/viant/agently-core/protocol/resource"
	"github.com/viant/agently-core/runtime/requestctx"
	"github.com/viant/forge/backend/types"
)

// PublishedWindowReader is implemented by the server's existing binding store.
// It verifies the exact published variant. The mounted controls own actions.
type PublishedWindowReader interface {
	ReadPublishedWindow(context.Context, string, string, string, time.Time) (*types.WindowResourceVariant, bool, error)
}

// SetPublishedWindowReader is called during HTTP host construction.
func (s *Service) SetPublishedWindowReader(reader PublishedWindowReader) {
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	s.publishedReads = reader
}

type PublishedSnapshot struct {
	ConversationID string
	Window         json.RawMessage
	Variant        *types.WindowResourceVariant
	Selected       bool
	binding        publishedBinding
}

// Only a server observation can supply this command scope. Never serialize it.
type publishedBinding struct {
	service            *Service
	reader             PublishedWindowReader
	session            *httpSessionInfo
	sessionID          string
	id, key            string
	conversation       string
	windowConversation string
	observed           time.Time
	revision           *uint32
	target             *types.WindowTarget
	sources            map[string]json.RawMessage
}

func (o *PublishedSnapshot) Namespace() string {
	if o.binding.session == nil {
		return ""
	}
	return o.binding.session.ns
}

type publishedCommandKey struct{}

func (s *Service) PublishedCommandContext(ctx context.Context, o *PublishedSnapshot) (context.Context, error) {
	if o == nil || o.binding.session == nil {
		return nil, identity.ErrResourceDenied
	}
	b := o.binding
	if b.service != s || b.conversation == "" || b.conversation != requestctx.ConversationIDFromContext(ctx) {
		return nil, identity.ErrResourceDenied
	}
	if session := requestctx.UIBridgeSessionIDFromContext(ctx); session != "" && session != b.sessionID {
		return nil, identity.ErrResourceDenied
	}
	return context.WithValue(requestctx.WithUIBridgeSessionID(ctx, b.sessionID), publishedCommandKey{}, &b), nil
}

// ReadPublishedSnapshot consults the receiver of the negotiated HTTP snapshot.
// Only the server knows its session ID. Do not search another user's clients
// or reuse a replaced receiver's snapshot after reconnect.
func (s *Service) ReadPublishedSnapshot(ctx context.Context, clientID, windowID string) (*PublishedSnapshot, bool, error) {
	if windowID == "" {
		return nil, false, nil
	}
	items, handled, err := s.readPublishedSnapshots(ctx, clientID, windowID, "", false)
	if len(items) == 0 || err != nil {
		return nil, handled, err
	}
	return items[0], true, nil
}

// InteractiveSnapshots resolves only the requested instance, or the current
// client's mounted windows for discovery. Never persist these in history.
func (s *Service) InteractiveSnapshots(ctx context.Context, clientID, windowID, windowKey string) ([]*PublishedSnapshot, error) {
	if requestctx.ConversationIDFromContext(ctx) == "" {
		return nil, nil
	}
	if preferred := requestctx.PreferredUIClientIDFromContext(ctx); preferred != "" && preferred != "default" && preferred != clientID {
		return nil, nil
	}
	items, _, err := s.readPublishedSnapshots(ctx, clientID, windowID, windowKey, true)
	return items, err
}

func (s *Service) readPublishedSnapshots(ctx context.Context, clientID, windowID, windowKey string, interactive bool) ([]*PublishedSnapshot, bool, error) {
	if s == nil || clientID == "" {
		return nil, false, nil
	}
	s.resourceMu.Lock()
	reader := s.publishedReads
	s.resourceMu.Unlock()
	if reader == nil {
		return nil, false, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, true, err
	}
	owner, err := s.ns.Identity(ctx)
	if err != nil {
		return nil, true, err
	}
	s.hub.mu.RLock()
	snap := s.hub.snapshots[owner.Namespace][clientID]
	s.hub.mu.RUnlock()
	if snap.sessionID == "" {
		return nil, false, nil
	}
	if requested := requestctx.UIBridgeSessionIDFromContext(ctx); requested != "" && requested != snap.sessionID {
		return nil, true, identity.ErrResourceDenied
	}
	ctx = requestctx.WithUIBridgeSessionID(ctx, snap.sessionID)
	_, session, err := s.nativePresentationSession(ctx)
	if err != nil {
		return nil, true, err
	}
	if session.clientID != clientID || session.ns != owner.Namespace {
		return nil, true, identity.ErrResourceDenied
	}
	envelope, err := decodeWindowEnvelope(snap.Data)
	if err != nil {
		return nil, true, err
	}
	conversation := requestctx.ConversationIDFromContext(ctx)
	var results []*PublishedSnapshot
	for i, item := range envelope.identities {
		raw := envelope.Windows[i]
		if windowID != "" && item.WindowID != windowID || windowID == "" && windowKey != "" && item.WindowKey != windowKey {
			continue
		}
		if item.WindowKey == "" {
			if windowID != "" {
				return nil, true, identity.ErrResourceDenied
			}
			continue
		}
		if interactive && !item.belongsTo(conversation, envelope.ConversationID) {
			continue
		}
		variant, found, err := reader.ReadPublishedWindow(ctx, clientID, item.WindowID, item.WindowKey, snap.UpdatedAt)
		if err != nil {
			if windowID == "" && windowKey == "" && (errors.Is(err, identity.ErrResourceDenied) || errors.Is(err, identity.ErrResourceStale)) {
				continue
			}
			return nil, true, err
		}
		if !found {
			continue
		}
		if variant == nil || variant.Window == nil {
			return nil, true, identity.ErrResourceDenied
		}
		o := &PublishedSnapshot{ConversationID: envelope.ConversationID, Window: raw, Variant: variant, Selected: envelope.Selected.WindowID == item.WindowID}
		if interactive {
			o.binding = publishedBinding{
				service: s, reader: reader, session: session, sessionID: snap.sessionID,
				id: item.WindowID, key: item.WindowKey, observed: snap.UpdatedAt,
				conversation: conversation, windowConversation: item.ConversationID,
				revision: item.OperationRevision, target: types.ConsumerWindowTarget(variant.Window.ResourceTarget),
				sources: variant.DataSources,
			}
		}
		results = append(results, o)
	}
	if len(results) == 0 {
		return nil, false, nil
	}
	_, live, err := s.nativePresentationSession(ctx)
	if err != nil {
		return nil, true, err
	}
	if live != session {
		return nil, true, identity.ErrResourceDenied
	}
	return results, true, nil
}

func (frame windowIdentity) belongsTo(conversation, envelope string) bool {
	return frame.ConversationID == conversation || frame.ConversationID == "" && frame.Region == "app.section" && envelope == conversation
}

func (b *publishedBinding) command(ctx context.Context, s *Service, ns string, in *UICommandInput) (*UICommandInput, error) {
	switch in.Method {
	case "ui.window.selectTab", "ui.controls.list", "ui.control.click", "ui.control.setValue", "ui.control.focus", "ui.datasource.setSelection", "ui.workspace.refreshCapabilities":
	default:
		return nil, identity.ErrResourceDenied
	}
	params, ok := in.Params.(map[string]any)
	if !ok || b.service != s || b.session.ns != ns || b.session.clientID != in.ClientID || params["windowId"] != b.id ||
		requestctx.ConversationIDFromContext(ctx) != b.conversation || requestctx.UIBridgeSessionIDFromContext(ctx) != b.sessionID ||
		(params["conversationId"] != b.conversation && params["conversationId"] != b.windowConversation) {
		return nil, identity.ErrResourceDenied
	}
	if ref, _ := params["dataSourceRef"].(string); ref != "" {
		if _, ok := b.sources[ref]; !ok {
			return nil, identity.ErrResourceDenied
		}
	}
	target, ok := params["resourceTarget"].(*types.WindowTarget)
	if !ok || !types.SameWindowTarget(target, b.target) {
		return nil, identity.ErrResourceDenied
	}
	if b.revision == nil {
		return nil, identity.ErrResourceStale
	}
	rev, ok := params["expectedRevision"].(*uint32)
	if !ok || rev != nil && *rev != *b.revision {
		return nil, identity.ErrResourceStale
	}
	// The active chat can change while an application section remains mounted
	// with the same revision. Never retarget an in-flight command to that chat.
	latest, ok := s.hub.snapshotEntry(ns, in.ClientID)
	if !ok {
		return nil, identity.ErrResourceStale
	}
	if !latest.UpdatedAt.Equal(b.observed) {
		envelope, err := decodeWindowEnvelope(latest.Snapshot)
		if err != nil {
			return nil, err
		}
		current := false
		for _, frame := range envelope.identities {
			if frame.WindowID == b.id && frame.WindowKey == b.key && frame.ConversationID == b.windowConversation &&
				frame.OperationRevision != nil && *frame.OperationRevision == *b.revision && frame.belongsTo(b.conversation, envelope.ConversationID) {
				current = true
				break
			}
		}
		if !current {
			return nil, identity.ErrResourceStale
		}
	}
	// The envelope owns an application section. Forge compares the mounted
	// frame's own conversation and operation revision at the point of use.
	cmd := *in
	wire := maps.Clone(params)
	wire["conversationId"] = b.windowConversation
	wire["resourceTarget"] = b.target
	wire["expectedRevision"] = *b.revision
	cmd.Params = wire
	return &cmd, nil
}

func (b *publishedBinding) verifyCompletion(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, live, err := b.service.nativePresentationSession(ctx)
	if err != nil {
		return err
	}
	if live != b.session {
		return identity.ErrResourceDenied
	}
	_, found, err := b.reader.ReadPublishedWindow(ctx, b.session.clientID, b.id, b.key, b.observed)
	if err != nil {
		return err
	}
	if !found {
		return identity.ErrResourceStale
	}
	return nil
}
