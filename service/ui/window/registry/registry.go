package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	identity "github.com/viant/agently-core/protocol/resource"
	workspaceproto "github.com/viant/agently-core/protocol/ui/workspace"
	requestctx "github.com/viant/agently-core/runtime/requestctx"
	forgeuisvc "github.com/viant/agently-core/service/primitiveprovider"
	forgetypes "github.com/viant/forge/backend/types"
)

type Registry struct {
	bridge *forgeuisvc.Service
	state  *sharedState
}

const defaultSnapshotFreshness = 15 * time.Second

// Native bridge clients use a 20-second long poll. LastPollAt is recorded when
// the request starts, so freshness must outlive the in-flight poll plus a small
// reconnect margin; otherwise a healthy client is falsely detached near the
// end of every poll and UI commands are rejected intermittently.
const defaultPollFreshness = 30 * time.Second

func New(bridge *forgeuisvc.Service) *Registry {
	return &Registry{bridge: bridge, state: sharedStateFor(bridge)}
}

type Snapshot struct {
	ObservedAt     int64            `json:"ts,omitempty"`
	ConversationID string           `json:"conversationId,omitempty"`
	ClientID       string           `json:"clientId,omitempty"`
	Selected       SnapshotSelected `json:"selected,omitempty"`
	Windows        []WindowSnapshot `json:"windows,omitempty"`
}

type SnapshotSelected struct {
	WindowID string `json:"windowId,omitempty"`
	TabID    string `json:"tabId,omitempty"`
}

type WindowSnapshot struct {
	published          *forgeuisvc.PublishedSnapshot
	OperationRevision  uint32                        `json:"operationRevision,omitempty"`
	SemanticContext    map[string]interface{}        `json:"semanticContext,omitempty"`
	ResourceTarget     *forgetypes.WindowTarget      `json:"resourceTarget,omitempty"`
	Resource           *identity.ResolvedResource    `json:"resource,omitempty"`
	WorkspaceObject    *workspaceproto.Object        `json:"workspaceObject,omitempty"`
	WindowID           string                        `json:"windowId,omitempty"`
	WindowKey          string                        `json:"windowKey,omitempty"`
	WindowTitle        string                        `json:"windowTitle,omitempty"`
	ConversationID     string                        `json:"conversationId,omitempty"`
	Presentation       string                        `json:"presentation,omitempty"`
	Region             string                        `json:"region,omitempty"`
	ParentKey          string                        `json:"parentKey,omitempty"`
	WorkspaceSharePct  int                           `json:"workspaceSharePct,omitempty"`
	WorkspaceMinHeight int                           `json:"workspaceMinHeight,omitempty"`
	Navigation         map[string]string             `json:"navigation,omitempty"`
	MCPUI              map[string]interface{}        `json:"mcpUI,omitempty"`
	CompareContext     map[string]interface{}        `json:"compareContext,omitempty"`
	Parameters         map[string]interface{}        `json:"parameters,omitempty"`
	WindowForm         map[string]interface{}        `json:"windowForm,omitempty"`
	ViewState          map[string]interface{}        `json:"viewState,omitempty"`
	Metadata           map[string]interface{}        `json:"metadata,omitempty"`
	InTab              bool                          `json:"inTab,omitempty"`
	IsModal            bool                          `json:"isModal,omitempty"`
	IsMinimized        bool                          `json:"isMinimized,omitempty"`
	DataSources        map[string]DataSourceSnapshot `json:"dataSources,omitempty"`
}

type DataSourceSnapshot struct {
	DataSourceRef  string                 `json:"dataSourceRef,omitempty"`
	Input          map[string]interface{} `json:"input,omitempty"`
	Filter         map[string]interface{} `json:"filter,omitempty"`
	Control        map[string]interface{} `json:"control,omitempty"`
	Form           map[string]interface{} `json:"form,omitempty"`
	Selection      interface{}            `json:"selection,omitempty"`
	Collection     interface{}            `json:"collection,omitempty"`
	CollectionInfo map[string]interface{} `json:"collectionInfo,omitempty"`
	Metrics        interface{}            `json:"metrics,omitempty"`
	FormStatus     map[string]interface{} `json:"formStatus,omitempty"`
}

type ClientSnapshot struct {
	ClientID   string
	Namespace  string
	Snapshot   *Snapshot
	UpdatedAt  time.Time
	LastPollAt time.Time
	Transport  string
}

func (r *Registry) snapshots(ctx context.Context) ([]ClientSnapshot, error) {
	if r == nil || r.bridge == nil {
		return nil, fmt.Errorf("ui bridge not configured")
	}
	entries := r.bridge.Hub().SnapshotEntries()
	result := make([]ClientSnapshot, 0, len(entries))
	for _, entry := range entries {
		raw, err := r.bridge.FilterResourceSnapshot(ctx, entry.Namespace, entry.ClientID, entry.Snapshot)
		if err != nil {
			return nil, err
		}
		var snap Snapshot
		if err := json.Unmarshal(raw, &snap); err != nil {
			continue
		}
		// The UI's advisory contract is independently bounded/redacted at the
		// host boundary before any context/tool consumer receives it.
		for i := range snap.Windows {
			safe := CurrentSemanticContext(&snap.Windows[i])
			snap.Windows[i].SemanticContext = nil
			if safe != nil {
				if encoded, e := json.Marshal(safe); e == nil {
					_ = json.Unmarshal(encoded, &snap.Windows[i].SemanticContext)
				}
			}
		}
		if r.state != nil {
			r.state.ingestSnapshot(entry.Namespace, entry.ClientID, &snap, raw, entry.UpdatedAt)
		}
		if strings.TrimSpace(snap.ClientID) == "" {
			snap.ClientID = strings.TrimSpace(entry.ClientID)
		}
		result = append(result, ClientSnapshot{
			ClientID:   strings.TrimSpace(entry.ClientID),
			Namespace:  strings.TrimSpace(entry.Namespace),
			Snapshot:   &snap,
			UpdatedAt:  entry.UpdatedAt,
			LastPollAt: entry.LastPollAt,
			Transport:  strings.TrimSpace(entry.Transport),
		})
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].LastPollAt.After(result[j].LastPollAt) {
			return true
		}
		if result[j].LastPollAt.After(result[i].LastPollAt) {
			return false
		}
		return result[i].UpdatedAt.After(result[j].UpdatedAt)
	})
	return result, nil
}

func (r *Registry) RecordEvent(ns, clientID string, event UIEvent) {
	if r.canonicalResources() {
		return
	}
	if r == nil || r.state == nil {
		return
	}
	r.state.recordEvent(ns, clientID, event)
}

// RecordConversationEvent stores browser lifecycle events independently of the
// transient live-window snapshot. This keeps recent report context available
// while a client reconnects or refreshes its UI bridge registration.
func (r *Registry) RecordConversationEvent(conversationID string, event UIEvent) UIEvent {
	if r.canonicalResources() {
		return UIEvent{}
	}
	if r == nil || r.state == nil {
		return event
	}
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		return event
	}
	event.ConversationID = conversationID
	return r.state.recordEvent("conversation", conversationID, event)
}

func (r *Registry) ListConversationEvents(conversationID string) []UIEvent {
	if r.canonicalResources() {
		return nil
	}
	if r == nil || r.state == nil {
		return nil
	}
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		return nil
	}
	return r.state.listEvents("conversation", conversationID)
}

// FindAuthorizedConversationWindow resolves an exact window identity previously
// established by a trusted UI command, snapshot, or accepted browser event.
func (r *Registry) FindAuthorizedConversationWindow(conversationID, clientID, windowID, windowKey string) (UIEvent, bool) {
	if r.canonicalResources() {
		return UIEvent{}, false
	}
	if r == nil || r.state == nil {
		return UIEvent{}, false
	}
	return r.state.findAuthorizedWindow(conversationID, clientID, windowID, windowKey)
}

func (r *Registry) ListEvents(conversationID, clientID, windowID, windowKey string, limit int, sinceSeq int64) []UIEvent {
	if r.canonicalResources() {
		return nil
	}
	events, _ := r.ListEventsContext(context.Background(), conversationID, clientID, windowID, windowKey, limit, sinceSeq)
	return events
}
func (r *Registry) ListEventsContext(ctx context.Context, conversationID, clientID, windowID, windowKey string, limit int, sinceSeq int64) ([]UIEvent, error) {
	if r == nil || r.state == nil {
		return nil, nil
	}
	clientID = strings.TrimSpace(clientID)
	windowID = strings.TrimSpace(windowID)
	windowKey = strings.TrimSpace(windowKey)
	conversationID = strings.TrimSpace(conversationID)
	if limit <= 0 {
		limit = 10
	}
	items, err := r.ListReadableByConversation(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	var out []UIEvent
	for _, event := range r.state.listEvents("conversation", conversationID) {
		if sinceSeq > 0 && event.Seq <= sinceSeq {
			continue
		}
		if clientID != "" && strings.TrimSpace(event.ClientID) != clientID {
			continue
		}
		if windowID != "" && strings.TrimSpace(event.WindowID) != windowID {
			continue
		}
		if windowID == "" && windowKey != "" && strings.TrimSpace(event.WindowKey) != windowKey {
			continue
		}
		out = append(out, event)
	}
	for _, item := range items {
		if clientID != "" && strings.TrimSpace(item.ClientID) != clientID {
			continue
		}
		events := r.state.listEvents(item.Namespace, item.ClientID)
		for _, event := range events {
			if sinceSeq > 0 && event.Seq <= sinceSeq {
				continue
			}
			if conversationID != "" && strings.TrimSpace(event.ConversationID) != conversationID {
				continue
			}
			if windowID != "" && strings.TrimSpace(event.WindowID) != windowID {
				continue
			}
			if windowID == "" && windowKey != "" && strings.TrimSpace(event.WindowKey) != windowKey {
				continue
			}
			out = append(out, event)
		}
	}
	if len(out) == 0 && clientID != "" {
		if windowID != "" {
			for _, item := range items {
				if strings.TrimSpace(item.ClientID) == clientID || item.Snapshot == nil {
					continue
				}
				if !snapshotHasWindowID(item.Snapshot, conversationID, windowID) {
					continue
				}
				for _, event := range r.state.listEvents(item.Namespace, item.ClientID) {
					if sinceSeq > 0 && event.Seq <= sinceSeq {
						continue
					}
					if conversationID != "" && strings.TrimSpace(event.ConversationID) != conversationID {
						continue
					}
					if strings.TrimSpace(event.WindowID) != windowID {
						continue
					}
					out = append(out, event)
				}
			}
		}
	}
	if len(out) == 0 && clientID != "" {
		for _, event := range r.state.listEvents("", clientID) {
			if sinceSeq > 0 && event.Seq <= sinceSeq {
				continue
			}
			if conversationID != "" && strings.TrimSpace(event.ConversationID) != conversationID {
				continue
			}
			if windowID != "" && strings.TrimSpace(event.WindowID) != windowID {
				continue
			}
			if windowID == "" && windowKey != "" && strings.TrimSpace(event.WindowKey) != windowKey {
				continue
			}
			out = append(out, event)
		}
	}
	if r.canonicalResources() {
		filtered := make([]UIEvent, 0, len(out))
		for _, event := range out {
			allowed, err := r.admitEvent(ctx, event)
			if err != nil {
				return nil, err
			}
			if allowed {
				filtered = append(filtered, event)
			}
		}
		out = filtered
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Seq < out[j].Seq
	})
	if len(out) > limit {
		out = append([]UIEvent(nil), out[len(out)-limit:]...)
	}
	return out, nil
}

func snapshotHasWindowID(snap *Snapshot, conversationID, windowID string) bool {
	filtered := filterSnapshotForConversation(snap, conversationID)
	if filtered == nil {
		return false
	}
	for i := range filtered.Windows {
		if strings.TrimSpace(filtered.Windows[i].WindowID) == windowID {
			return true
		}
	}
	return false
}

func isFreshSnapshot(item ClientSnapshot, now time.Time) bool {
	if item.Snapshot == nil {
		return false
	}
	if item.UpdatedAt.IsZero() {
		return false
	}
	return now.Sub(item.UpdatedAt) <= defaultSnapshotFreshness
}

func isServiceableClient(item ClientSnapshot, now time.Time) bool {
	if strings.EqualFold(strings.TrimSpace(item.Transport), "ws") {
		return true
	}
	if item.LastPollAt.IsZero() {
		return false
	}
	return now.Sub(item.LastPollAt) <= defaultPollFreshness
}

func isReadableClient(item ClientSnapshot, now time.Time) bool {
	_ = now
	return item.Snapshot != nil && !item.UpdatedAt.IsZero()
}

func isAttachedClient(item ClientSnapshot, now time.Time) bool {
	if item.Snapshot == nil {
		return false
	}
	// Snapshot publication is content-addressed: an unchanged visible UI does
	// not continuously republish its snapshot. A current transport heartbeat is
	// therefore equally strong evidence that the client remains attached.
	return isFreshSnapshot(item, now) || isServiceableClient(item, now)
}

func isMainChatWindow(win WindowSnapshot) bool {
	return strings.TrimSpace(win.WindowID) == "chat/new" || strings.TrimSpace(win.WindowKey) == "chat/new"
}

func windowVisibleToConversation(win WindowSnapshot, conversationID string) bool {
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		return true
	}
	if isMainChatWindow(win) {
		return true
	}
	if strings.TrimSpace(win.ConversationID) == conversationID {
		return true
	}
	// Application-section destinations are independent workspace windows. Their
	// hosted presentation controls layout; it does not give them conversation
	// ownership. The enclosing snapshot still has to belong to this conversation.
	if strings.TrimSpace(win.ConversationID) == "" && strings.TrimSpace(win.Region) == "app.section" {
		return true
	}
	if strings.TrimSpace(win.Presentation) != "hosted" {
		return true
	}
	return false
}

func snapshotBelongsToConversation(snapshot *Snapshot, conversationID string) bool {
	if snapshot == nil {
		return false
	}
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		return true
	}
	if strings.TrimSpace(snapshot.ConversationID) == conversationID {
		return true
	}
	for _, win := range snapshot.Windows {
		if strings.TrimSpace(win.ConversationID) == conversationID {
			return true
		}
	}
	return false
}

func filterSnapshotForConversation(snapshot *Snapshot, conversationID string) *Snapshot {
	if snapshot == nil {
		return nil
	}
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		return snapshot
	}
	filtered := make([]WindowSnapshot, 0, len(snapshot.Windows))
	for _, win := range snapshot.Windows {
		if windowVisibleToConversation(win, conversationID) {
			filtered = append(filtered, win)
		}
	}
	selected := snapshot.Selected
	if strings.TrimSpace(selected.WindowID) != "" {
		matched := false
		for _, win := range filtered {
			if strings.TrimSpace(win.WindowID) == strings.TrimSpace(selected.WindowID) {
				matched = true
				break
			}
		}
		if !matched {
			selected.WindowID = ""
		}
	}
	return &Snapshot{
		ObservedAt:     snapshot.ObservedAt,
		ConversationID: snapshot.ConversationID,
		ClientID:       snapshot.ClientID,
		Selected:       selected,
		Windows:        filtered,
	}
}

func (r *Registry) ListByConversation(ctx context.Context, conversationID string) ([]ClientSnapshot, error) {
	return r.listByConversation(ctx, conversationID, true)
}

// ListAttachedByConversation returns clients with either a fresh snapshot or
// a current transport heartbeat. Commands can be queued after a fresh
// snapshot between polls, while unchanged clients remain attached through
// their heartbeat without having to republish identical state.
func (r *Registry) ListAttachedByConversation(ctx context.Context, conversationID string) ([]ClientSnapshot, error) {
	items, err := r.listByConversation(ctx, conversationID, false)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	result := make([]ClientSnapshot, 0, len(items))
	for _, item := range items {
		if isAttachedClient(item, now) {
			result = append(result, item)
		}
	}
	return result, nil
}

func (r *Registry) ListReadableByConversation(ctx context.Context, conversationID string) ([]ClientSnapshot, error) {
	return r.listByConversation(ctx, conversationID, false)
}

func (r *Registry) listByConversation(ctx context.Context, conversationID string, requireServiceable bool) ([]ClientSnapshot, error) {
	conversationID = strings.TrimSpace(conversationID)
	items, err := r.snapshots(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if conversationID == "" {
		result := make([]ClientSnapshot, 0, len(items))
		for _, item := range items {
			if requireServiceable {
				if isAttachedClient(item, now) && isServiceableClient(item, now) {
					result = append(result, item)
				}
				continue
			}
			if isReadableClient(item, now) {
				result = append(result, item)
			}
		}
		return result, nil
	}
	result := make([]ClientSnapshot, 0, len(items))
	for _, item := range items {
		if requireServiceable {
			if !isAttachedClient(item, now) {
				continue
			}
			if !isServiceableClient(item, now) {
				continue
			}
		} else if !isReadableClient(item, now) {
			continue
		}
		if snapshotBelongsToConversation(item.Snapshot, conversationID) {
			filteredSnapshot := filterSnapshotForConversation(item.Snapshot, conversationID)
			if filteredSnapshot == nil {
				continue
			}
			item.Snapshot = filteredSnapshot
			result = append(result, item)
		}
	}
	return result, nil
}

func (r *Registry) FindClient(ctx context.Context, clientID string) (*ClientSnapshot, error) {
	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		return nil, fmt.Errorf("clientId is required")
	}
	items, err := r.snapshots(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for _, item := range items {
		if !isFreshSnapshot(item, now) {
			continue
		}
		if !isServiceableClient(item, now) {
			continue
		}
		if item.ClientID == clientID {
			copyItem := item
			return &copyItem, nil
		}
	}
	return nil, fmt.Errorf("client not found")
}

func (r *Registry) FindWindow(ctx context.Context, conversationID, clientID, windowID, windowKey string) (string, string, *Snapshot, *WindowSnapshot, error) {
	return r.findWindow(ctx, conversationID, clientID, windowID, windowKey, true)
}

func (r *Registry) FindReadableWindow(ctx context.Context, conversationID, clientID, windowID, windowKey string) (string, string, *Snapshot, *WindowSnapshot, error) {
	return r.findWindow(ctx, conversationID, clientID, windowID, windowKey, false)
}

func (r *Registry) findWindow(ctx context.Context, conversationID, clientID, windowID, windowKey string, requireServiceable bool) (string, string, *Snapshot, *WindowSnapshot, error) {
	windowID = strings.TrimSpace(windowID)
	windowKey = strings.TrimSpace(windowKey)
	if windowID == "" && windowKey == "" {
		return "", "", nil, nil, fmt.Errorf("windowId or windowKey is required")
	}
	items, err := r.listByConversation(ctx, conversationID, requireServiceable)
	if err != nil {
		return "", "", nil, nil, err
	}
	allItems := items
	preferredClientID := strings.TrimSpace(clientID)
	if preferredClientID != "" {
		filtered := make([]ClientSnapshot, 0, len(items))
		for _, item := range items {
			if item.ClientID == preferredClientID {
				filtered = append(filtered, item)
			}
		}
		items = filtered
	}
	if r.canonicalResources() && windowID == "" && windowKey != "" {
		matches := 0
		for _, item := range items {
			if item.Snapshot == nil {
				continue
			}
			for _, win := range item.Snapshot.Windows {
				if win.WindowKey == windowKey {
					matches++
				}
			}
		}
		if matches > 1 {
			return "", "", nil, nil, fmt.Errorf("windowKey is ambiguous; use the resolved windowId")
		}
	}
	if clientID, namespace, snap, win, ok := findWindowInClientSnapshots(items, conversationID, windowID, windowKey); ok {
		return clientID, namespace, snap, win, nil
	}
	if preferredClientID != "" && windowID != "" {
		if clientID, namespace, snap, win, ok := findWindowInClientSnapshots(allItems, conversationID, windowID, ""); ok {
			return clientID, namespace, snap, win, nil
		}
	}
	if windowID != "" && r.state != nil {
		if eventClientID, eventNamespace, event, ok := r.state.findRecentWindowEvent(conversationID, preferredClientID, windowID, defaultWindowEventFreshness); ok {
			if r.canonicalResources() {
				allowed, err := r.admitEvent(ctx, event)
				if err != nil || !allowed {
					return "", "", nil, nil, fmt.Errorf("window not found")
				}
				eventNamespace = event.Namespace
			}
			return eventClientID, eventNamespace, nil, &WindowSnapshot{
				Resource:       event.Resource,
				WindowID:       strings.TrimSpace(event.WindowID),
				WindowKey:      firstNonEmpty(strings.TrimSpace(event.WindowKey), windowKey),
				ConversationID: strings.TrimSpace(event.ConversationID),
			}, nil
		}
	}
	return "", "", nil, nil, fmt.Errorf("window not found")
}

func findWindowInClientSnapshots(items []ClientSnapshot, conversationID, windowID, windowKey string) (string, string, *Snapshot, *WindowSnapshot, bool) {
	for _, item := range items {
		if item.Snapshot == nil {
			continue
		}
		filteredSnapshot := filterSnapshotForConversation(item.Snapshot, conversationID)
		if filteredSnapshot == nil {
			continue
		}
		for i := range filteredSnapshot.Windows {
			win := &filteredSnapshot.Windows[i]
			if windowID != "" && strings.TrimSpace(win.WindowID) == windowID {
				return item.ClientID, item.Namespace, filteredSnapshot, win, true
			}
			if windowID == "" && windowKey != "" && strings.TrimSpace(win.WindowKey) == windowKey {
				return item.ClientID, item.Namespace, filteredSnapshot, win, true
			}
		}
	}
	return "", "", nil, nil, false
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (r *Registry) canonicalResources() bool {
	return r != nil && r.bridge != nil && r.bridge.UsesWindowResourceResolution()
}
func (r *Registry) admitEvent(ctx context.Context, event UIEvent) (bool, error) {
	if !r.canonicalResources() {
		return true, nil
	}
	if conversationOnlyEvent(event) {
		owner, err := r.bridge.UIIdentity(ctx)
		return err == nil && event.Namespace == owner.Namespace && event.ConversationID == requestctx.ConversationIDFromContext(ctx), err
	}
	if event.Resource == nil || event.Namespace == "" || event.WindowID == "" || event.ClientID == "" {
		return false, nil
	}
	current, err := r.bridge.WindowResource(ctx, event.Namespace, event.ClientID, event.WindowID, event.WindowKey)
	if errors.Is(err, identity.ErrResourceDenied) || errors.Is(err, identity.ErrResourceStale) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("window resource authority unavailable")
	}
	if current == nil || current.URI != event.Resource.URI || current.ResourceCandidate != event.Resource.ResourceCandidate || current.AuthorityBinding != event.Resource.AuthorityBinding || !identity.MetadataExpiryValid(event.Resource.ValidUntil, time.Now()) {
		return false, nil
	}
	return true, nil
}
func (r *Registry) RecordEventContext(ctx context.Context, namespace, clientID string, event UIEvent) (UIEvent, error) {
	if r == nil || r.state == nil {
		return UIEvent{}, fmt.Errorf("ui event registry unavailable")
	}
	if r.canonicalResources() {
		pin, err := r.bridge.WindowResource(ctx, namespace, clientID, event.WindowID, event.WindowKey)
		if err != nil {
			return UIEvent{}, fmt.Errorf("window resource unavailable")
		}
		event.Namespace = namespace
		event.Resource = pin
	}
	return r.state.recordEvent(namespace, clientID, event), nil
}
func (r *Registry) RecordConversationEventContext(ctx context.Context, conversationID, namespace string, event UIEvent) (UIEvent, error) {
	if r == nil || r.state == nil || strings.TrimSpace(conversationID) == "" {
		return UIEvent{}, fmt.Errorf("ui conversation event unavailable")
	}
	event.ConversationID = conversationID
	if r.canonicalResources() && conversationOnlyEvent(event) {
		if requestctx.ConversationIDFromContext(ctx) != conversationID {
			return UIEvent{}, fmt.Errorf("conversation scope unavailable")
		}
		owner, err := r.bridge.UIIdentity(ctx)
		if err != nil {
			return UIEvent{}, err
		}
		event.Namespace = owner.Namespace
	} else if r.canonicalResources() {
		pin, err := r.bridge.WindowResource(ctx, namespace, event.ClientID, event.WindowID, event.WindowKey)
		if err != nil {
			return UIEvent{}, fmt.Errorf("window resource unavailable")
		}
		event.Namespace = namespace
		event.Resource = pin
	}
	return r.state.recordEvent("conversation", conversationID, event), nil
}
func (r *Registry) ListConversationEventsContext(ctx context.Context, conversationID string) ([]UIEvent, error) {
	if r == nil || r.state == nil {
		return nil, nil
	}
	var result []UIEvent
	for _, event := range r.state.listEvents("conversation", conversationID) {
		allowed, err := r.admitEvent(ctx, event)
		if err != nil {
			return nil, err
		}
		if allowed {
			result = append(result, event)
		}
	}
	return result, nil
}
func (r *Registry) FindAuthorizedConversationWindowContext(ctx context.Context, conversationID, clientID, windowID, windowKey string) (UIEvent, bool) {
	if r == nil || r.state == nil {
		return UIEvent{}, false
	}
	event, ok := r.state.findAuthorizedWindow(conversationID, clientID, windowID, windowKey)
	if !ok {
		return UIEvent{}, false
	}
	allowed, err := r.admitEvent(ctx, event)
	if err != nil || !allowed {
		return UIEvent{}, false
	}
	return event, true
}

func conversationOnlyEvent(event UIEvent) bool {
	return event.ConversationID != "" && event.Resource == nil && event.ClientID == "" && event.WindowID == "" && event.WindowKey == ""
}
