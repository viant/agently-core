package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	identity "github.com/viant/agently-core/protocol/resource"
	"github.com/viant/agently-core/runtime/requestctx"
	provider "github.com/viant/agently-core/service/primitiveprovider"
	"github.com/viant/forge/backend/types"
)

// Only the interactive tools see these ephemeral observations. In particular
// they must not be ingested into the conversation's durable window state.
func (r *Registry) ListInteractiveWindows(ctx context.Context, conversation, client, windowID, windowKey string, includeSurface bool) ([]ClientSnapshot, error) {
	items, err := r.ListReadableByConversation(ctx, conversation)
	if err != nil {
		return nil, err
	}
	if client == "" {
		client = requestctx.PreferredUIClientIDFromContext(ctx)
	}
	observations, err := r.bridge.InteractiveSnapshots(ctx, client, strings.TrimSpace(windowID), strings.TrimSpace(windowKey))
	if err != nil {
		return nil, err
	}
	if len(observations) == 0 {
		return items, nil
	}
	ns := observations[0].Namespace()
	i := slices.IndexFunc(items, func(item ClientSnapshot) bool { return item.ClientID == client && item.Namespace == ns })
	if i < 0 {
		i = len(items)
		items = append(items, ClientSnapshot{ClientID: client, Namespace: ns, Snapshot: &Snapshot{ClientID: client, ConversationID: conversation}})
	}
	snap := items[i].Snapshot
	existing := make(map[string]bool, len(snap.Windows))
	for _, win := range snap.Windows {
		existing[win.WindowID] = true
	}
	for _, o := range observations {
		win, err := publishedWindow(o, includeSurface)
		if err != nil {
			return nil, err
		}
		if o.Selected {
			snap.Selected.WindowID = win.WindowID
		}
		if !existing[win.WindowID] {
			snap.Windows = append(snap.Windows, *win)
		}
	}
	return items, nil
}

// FindInteractiveWindow resolves only the active, authorized instance. Legacy
// windows retain the existing attached-client requirement for commands.
func (r *Registry) FindInteractiveWindow(ctx context.Context, conversation, client, id, key string, readable bool) (string, string, *Snapshot, *WindowSnapshot, error) {
	id, key = strings.TrimSpace(id), strings.TrimSpace(key)
	if client != "" && (id != "" || key != "") && conversation != "" && conversation == requestctx.ConversationIDFromContext(ctx) {
		observations, err := r.bridge.InteractiveSnapshots(ctx, client, id, key)
		if err != nil {
			return "", "", nil, nil, err
		}
		var match *WindowSnapshot
		var source *provider.PublishedSnapshot
		for _, o := range observations {
			win, err := publishedWindow(o, readable)
			if err != nil {
				return "", "", nil, nil, err
			}
			if key != "" && key != win.WindowKey {
				if id != "" {
					return "", "", nil, nil, identity.ErrResourceDenied
				}
				continue
			}
			if match != nil {
				return "", "", nil, nil, fmt.Errorf("ambiguous window key; specify windowId")
			}
			match, source = win, o
		}
		if match != nil {
			snap := &Snapshot{ClientID: client, ConversationID: conversation}
			if source.Selected {
				snap.Selected.WindowID = match.WindowID
			}
			return client, source.Namespace(), snap, match, nil
		}
	}
	return r.findWindow(ctx, conversation, client, id, key, !readable)
}

// Project identifiers and current selection only. Do not deserialize collections,
// form values or browser-supplied definitions for a window command.
func publishedWindow(o *provider.PublishedSnapshot, surface bool) (*WindowSnapshot, error) {
	var frame struct {
		WindowID, WindowKey  string
		ConversationID       string
		Presentation, Region string
		OperationRevision    uint32
		ResourceTarget       *types.WindowTarget
		DataSources          map[string]struct{}
		ViewState            struct{ Tabs map[string]string }
		Metadata             struct {
			View struct {
				Tabs []struct{ ContainerID, TabID string }
			}
		}
	}
	if err := json.Unmarshal(o.Window, &frame); err != nil {
		return nil, fmt.Errorf("decode mounted window: %w", err)
	}
	definition := o.Variant.Window
	if frame.ResourceTarget != nil && !types.SameConsumerWindowTarget(frame.ResourceTarget, definition.ResourceTarget) {
		return nil, identity.ErrResourceDenied
	}
	win := &WindowSnapshot{
		published: o, WindowID: frame.WindowID, WindowKey: frame.WindowKey, WindowTitle: definition.Title,
		Region: frame.Region, Presentation: frame.Presentation, ConversationID: frame.ConversationID,
		OperationRevision: frame.OperationRevision, ResourceTarget: types.ConsumerWindowTarget(definition.ResourceTarget),
		DataSources: map[string]DataSourceSnapshot{},
	}
	for ref := range frame.DataSources {
		if _, ok := o.Variant.DataSources[ref]; ok {
			win.DataSources[ref] = DataSourceSnapshot{DataSourceRef: ref}
		}
	}
	if !surface || len(frame.Metadata.View.Tabs) == 0 {
		return win, nil
	}
	live := make(map[[2]string]bool)
	for _, tab := range frame.Metadata.View.Tabs {
		live[[2]string{tab.ContainerID, tab.TabID}] = true
	}
	var tabs []any
	selected := make(map[string]any)
	var visit func(*types.Container)
	visit = func(c *types.Container) {
		if c == nil {
			return
		}
		for i := range c.Containers {
			child := &c.Containers[i]
			if c.Tabs != nil && live[[2]string{c.ID, child.ID}] {
				tabs = append(tabs, map[string]any{"containerId": c.ID, "tabId": child.ID, "title": child.Title})
				if frame.ViewState.Tabs[c.ID] == child.ID {
					selected[c.ID] = child.ID
				}
			}
			visit(child)
		}
	}
	visit(definition.View.Content)
	win.Metadata = map[string]any{"view": map[string]any{"tabs": tabs}}
	win.ViewState = map[string]any{"tabs": selected}
	return win, nil
}

// ControlReadMetadata provides the same authored redaction policy used by
// datasource peek. Keep it separate from the public window summary.
func (w *WindowSnapshot) ControlReadMetadata() (map[string]any, error) {
	if w.published == nil {
		return w.Metadata, nil
	}
	return publishedReadMetadata(w.published.Variant.Window)
}

func publishedReadMetadata(definition *types.Window) (map[string]any, error) {
	encoded, err := json.Marshal(types.ConsumerWindow(definition))
	if err != nil {
		return nil, err
	}
	var metadata map[string]any
	if err = json.Unmarshal(encoded, &metadata); err != nil {
		return nil, err
	}
	return metadata, nil
}
