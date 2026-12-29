package service

import (
	"context"
	"encoding/json"
	"time"

	identity "github.com/viant/agently-core/protocol/resource"
	"github.com/viant/agently-core/runtime/requestctx"
	"github.com/viant/forge/backend/types"
)

// PublishedWindowReader is implemented by the server's existing binding store.
// It authorizes observations only. Command and mutation admission are separate.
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
}

// ReadPublishedSnapshot consults the receiver of the negotiated HTTP snapshot.
// Only the server knows its session ID. Do not search another user's clients
// or reuse a replaced receiver's snapshot after reconnect.
func (s *Service) ReadPublishedSnapshot(ctx context.Context, clientID, windowID string) (*PublishedSnapshot, bool, error) {
	if s == nil || clientID == "" || windowID == "" {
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
	var key string
	var selected json.RawMessage
	for _, raw := range envelope.Windows {
		item, err := decodeWindowIdentity(raw)
		if err != nil {
			return nil, true, err
		}
		if item.WindowID != windowID {
			continue
		}
		if key != "" || item.WindowKey == "" {
			return nil, true, identity.ErrResourceDenied
		}
		key, selected = item.WindowKey, raw
	}
	if key == "" {
		return nil, false, nil
	}
	variant, found, err := reader.ReadPublishedWindow(ctx, clientID, windowID, key, snap.UpdatedAt)
	if err != nil || !found {
		return nil, found, err
	}
	_, live, err := s.nativePresentationSession(ctx)
	if err != nil {
		return nil, true, err
	}
	if live != session {
		return nil, true, identity.ErrResourceDenied
	}
	return &PublishedSnapshot{ConversationID: envelope.ConversationID, Window: selected, Variant: variant}, true, nil
}
