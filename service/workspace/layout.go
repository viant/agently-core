package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/viant/agently-core/internal/logx"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"

	identity "github.com/viant/agently-core/protocol/resource"
	"github.com/viant/agently-core/service/policy"
	forgeservice "github.com/viant/agently-core/service/primitiveprovider"
	"github.com/viant/agently-core/service/ui/layoutgate"
	"github.com/viant/agently-core/service/ui/permittedview"
	windowloader "github.com/viant/agently-core/service/ui/window"
	ws "github.com/viant/agently-core/workspace"
	"github.com/viant/agently-core/workspace/config"
	forgetypes "github.com/viant/forge/backend/types"
	"gopkg.in/yaml.v3"
)

// Layout is the workspace-owned navigation shell. Window definitions remain
// owned by Forge's existing workspace/embedded window loaders.
type Layout struct {
	Version                     int                           `json:"version" yaml:"version"`
	ID                          string                        `json:"id" yaml:"id"`
	Topbar                      *LayoutTopbar                 `json:"topbar,omitempty" yaml:"topbar,omitempty"`
	Left                        *LayoutLeft                   `json:"left,omitempty" yaml:"left,omitempty"`
	Right                       *LayoutRight                  `json:"right,omitempty" yaml:"right,omitempty"`
	WindowProviders             []windowloader.RemoteProvider `json:"windowProviders,omitempty" yaml:"windowProviders,omitempty"`
	CatalogRevisions            map[string]string             `json:"-" yaml:"-"`
	Applications                []LayoutApplication           `json:"applications" yaml:"applications"`
	ResourceArchives            []LayoutResourceArchive       `json:"resourceArchives,omitempty" yaml:"resourceArchives,omitempty"`
	ApplicationSources          []LayoutApplicationSource     `json:"-" yaml:"applicationSources,omitempty"`
	IncludeUnlistedApplications bool                          `json:"-" yaml:"includeUnlistedApplications,omitempty"`
}

// LayoutResourceArchive selects optional metadata preloading through an existing
// MCP connection. It carries no transport credentials or access grants.
type LayoutResourceArchive struct {
	Server           string   `json:"server" yaml:"server"`
	ProviderIdentity string   `json:"providerIdentity" yaml:"providerIdentity"`
	Namespace        string   `json:"namespace" yaml:"namespace"`
	Format           string   `json:"format,omitempty" yaml:"format,omitempty"`
	Kinds            []string `json:"kinds,omitempty" yaml:"kinds,omitempty"`
}

type LayoutLeft struct {
	Width      *LayoutWidth      `json:"width,omitempty" yaml:"width,omitempty"`
	Split      *LayoutSplit      `json:"split,omitempty" yaml:"split,omitempty"`
	Navigation *LayoutNavigation `json:"navigation,omitempty" yaml:"navigation,omitempty"`
	History    *LayoutHistory    `json:"history,omitempty" yaml:"history,omitempty"`
}

type LayoutNavigation struct {
	Enabled      *bool                   `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	Presentation string                  `json:"presentation,omitempty" yaml:"presentation,omitempty"`
	Groups       []LayoutNavigationGroup `json:"groups,omitempty" yaml:"groups,omitempty"`
}

// LayoutNavigationGroup orders presentation references without reparenting the
// admitted applications or their menus. It never declares an executable target.
type LayoutNavigationGroup struct {
	ID    string                 `json:"id" yaml:"id"`
	Title string                 `json:"title" yaml:"title"`
	Icon  string                 `json:"icon,omitempty" yaml:"icon,omitempty"`
	Items []LayoutNavigationItem `json:"items" yaml:"items"`
}

type LayoutNavigationItem struct {
	ProviderIdentity string   `json:"providerIdentity,omitempty" yaml:"providerIdentity,omitempty"`
	ApplicationID    string   `json:"applicationId" yaml:"applicationId"`
	MenuPath         []string `json:"menuPath" yaml:"menuPath"`
	Title            string   `json:"title,omitempty" yaml:"title,omitempty"`
}
type LayoutHistory struct {
	Enabled         *bool                    `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	NewConversation *bool                    `json:"newConversation,omitempty" yaml:"newConversation,omitempty"`
	Search          *LayoutHistorySearch     `json:"search,omitempty" yaml:"search,omitempty"`
	List            *LayoutHistoryList       `json:"list,omitempty" yaml:"list,omitempty"`
	Pagination      *LayoutHistoryPagination `json:"pagination,omitempty" yaml:"pagination,omitempty"`
}
type LayoutHistorySearch struct {
	Placeholder   string `json:"placeholder,omitempty" yaml:"placeholder,omitempty"`
	DebounceMs    int    `json:"debounceMs,omitempty" yaml:"debounceMs,omitempty"`
	ShowClear     *bool  `json:"showClear,omitempty" yaml:"showClear,omitempty"`
	EnterToSearch *bool  `json:"enterToSearch,omitempty" yaml:"enterToSearch,omitempty"`
}
type LayoutHistoryList struct {
	Virtualized   *bool  `json:"virtualized,omitempty" yaml:"virtualized,omitempty"`
	EmptyText     string `json:"emptyText,omitempty" yaml:"emptyText,omitempty"`
	NoMatchesText string `json:"noMatchesText,omitempty" yaml:"noMatchesText,omitempty"`
}
type LayoutHistoryPagination struct {
	Mode     string `json:"mode,omitempty" yaml:"mode,omitempty"`
	AutoLoad *bool  `json:"autoLoad,omitempty" yaml:"autoLoad,omitempty"`
}
type LayoutTopbar struct {
	// Items refer to admitted application menus, just like sidebar placements.
	// They carry no executable action or independent authorization.
	Items   []LayoutNavigationItem `json:"items,omitempty" yaml:"items,omitempty"`
	Actions []LayoutMenu           `json:"actions,omitempty" yaml:"actions,omitempty"`
}
type LayoutRight struct {
	Mode string `json:"mode,omitempty" yaml:"mode,omitempty"`
}

type LayoutWidth struct {
	Default         int    `json:"default" yaml:"default"`
	Min             int    `json:"min" yaml:"min"`
	Max             int    `json:"max" yaml:"max"`
	PreferenceScope string `json:"preferenceScope,omitempty" yaml:"preferenceScope,omitempty"`
	PreferenceKey   string `json:"preferenceKey,omitempty" yaml:"preferenceKey,omitempty"`
}

type LayoutSplit struct {
	Initial          float64 `json:"initial" yaml:"initial"`
	Resizable        bool    `json:"resizable" yaml:"resizable"`
	MinSectionHeight int     `json:"minSectionHeight" yaml:"minSectionHeight"`
}

// LayoutApplicationScope declares shared UI state keys for an application.
type LayoutApplicationScope struct {
	Keys []string `json:"keys" yaml:"keys"`
}

type LayoutApplication struct {
	AllowStyleOverrides bool                          `json:"allowStyleOverrides,omitempty" yaml:"-"`
	Scope               *LayoutApplicationScope       `json:"scope,omitempty" yaml:"scope,omitempty"`
	ID                  string                        `json:"id" yaml:"id"`
	Title               string                        `json:"title" yaml:"title"`
	Icon                string                        `json:"icon,omitempty" yaml:"icon,omitempty"`
	ClassName           string                        `json:"className,omitempty" yaml:"className,omitempty"`
	StyleResources      []string                      `json:"styleResources,omitempty" yaml:"styleResources,omitempty"`
	ProviderIdentity    string                        `json:"providerIdentity,omitempty" yaml:"-"`
	ResourceNamespace   string                        `json:"resourceNamespace,omitempty" yaml:"-"`
	ResourceConnection  string                        `json:"resourceConnection,omitempty" yaml:"-"`
	Parameters          map[string]any                `json:"parameters,omitempty" yaml:"parameters,omitempty"`
	Authorization       *forgetypes.AuthorizationSpec `json:"authorization,omitempty" yaml:"authorization,omitempty"`
	VisibleWhen         any                           `json:"visibleWhen,omitempty" yaml:"visibleWhen,omitempty"`
	HiddenWhen          any                           `json:"hiddenWhen,omitempty" yaml:"hiddenWhen,omitempty"`
	DisabledWhen        any                           `json:"disabledWhen,omitempty" yaml:"disabledWhen,omitempty"`
	ReadOnlyWhen        any                           `json:"readOnlyWhen,omitempty" yaml:"readOnlyWhen,omitempty"`
	Disabled            bool                          `json:"disabled,omitempty" yaml:"-"`
	ReadOnly            bool                          `json:"readOnly,omitempty" yaml:"-"`
	Menus               []LayoutMenu                  `json:"menus" yaml:"menus"`
	WindowCatalog       *LayoutWindowCatalog          `json:"windowCatalog,omitempty" yaml:"windowCatalog,omitempty"`
}

type LayoutWindowCatalog struct {
	Provider string `json:"provider" yaml:"provider"`
	Group    string `json:"group,omitempty" yaml:"group,omitempty"`
}

type LayoutMenu struct {
	ScopeLabelKey string                        `json:"scopeLabelKey,omitempty" yaml:"scopeLabelKey,omitempty"`
	ID            string                        `json:"id" yaml:"id"`
	Title         string                        `json:"title" yaml:"title"`
	Icon          string                        `json:"icon,omitempty" yaml:"icon,omitempty"`
	IconSvg       map[string]any                `json:"iconSvg,omitempty" yaml:"iconSvg,omitempty"`
	ClassName     string                        `json:"className,omitempty" yaml:"className,omitempty"`
	Parameters    map[string]any                `json:"parameters,omitempty" yaml:"parameters,omitempty"`
	Authorization *forgetypes.AuthorizationSpec `json:"authorization,omitempty" yaml:"authorization,omitempty"`
	VisibleWhen   any                           `json:"visibleWhen,omitempty" yaml:"visibleWhen,omitempty"`
	HiddenWhen    any                           `json:"hiddenWhen,omitempty" yaml:"hiddenWhen,omitempty"`
	DisabledWhen  any                           `json:"disabledWhen,omitempty" yaml:"disabledWhen,omitempty"`
	ReadOnlyWhen  any                           `json:"readOnlyWhen,omitempty" yaml:"readOnlyWhen,omitempty"`
	Disabled      bool                          `json:"disabled,omitempty" yaml:"-"`
	ReadOnly      bool                          `json:"readOnly,omitempty" yaml:"-"`
	Action        *LayoutAction                 `json:"action,omitempty" yaml:"action,omitempty"`
	Children      []LayoutMenu                  `json:"children,omitempty" yaml:"children,omitempty"`
}

type LayoutAction struct {
	providerOwned      bool           // Set only for an admitted owning-provider publication; never decoded from JSON/YAML.
	ProviderIdentity   string         `json:"providerIdentity,omitempty" yaml:"providerIdentity,omitempty"`
	URL                string         `json:"url,omitempty" yaml:"url,omitempty"`
	ResourceURI        string         `json:"resourceUri,omitempty" yaml:"resourceUri,omitempty"`
	Type               string         `json:"type" yaml:"type"`
	Provider           string         `json:"provider,omitempty" yaml:"provider,omitempty"`
	WindowKey          string         `json:"windowKey,omitempty" yaml:"windowKey,omitempty"`
	Parameters         map[string]any `json:"parameters,omitempty" yaml:"parameters,omitempty"`
	ParameterBindings  map[string]any `json:"parameterBindings,omitempty" yaml:"parameterBindings,omitempty"`
	RefreshDataSources []string       `json:"refreshDataSources,omitempty" yaml:"refreshDataSources,omitempty"`
}

type layoutResponse struct {
	UIStyleDiagnostics []string `json:"uiStyleDiagnostics,omitempty"`

	UIStyleSource    string             `json:"uiStyleSource"`
	GlobalStyle      *LayoutGlobalStyle `json:"globalStyle,omitempty"`
	SchemaVersion    int                `json:"schemaVersion"`
	LayoutRevision   string             `json:"layoutRevision"`
	WorkspaceID      string             `json:"workspaceId"`
	CatalogRevisions map[string]string  `json:"catalogRevisions,omitempty"`
	Layout           *Layout            `json:"layout"`
}

// SetLayoutDefault supplies the host application's embedded default.
func (h *MetadataHandler) SetLayoutDefault(data []byte) {
	h.layoutDefault = append([]byte(nil), data...)

}

func (h *MetadataHandler) handleLayout() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		input := &LayoutRequest{ApplicationID: r.URL.Query().Get("applicationId"), ProviderIdentity: r.URL.Query().Get("providerIdentity")}
		if raw := r.URL.Query().Get("parameters"); raw != "" {
			decoder := json.NewDecoder(strings.NewReader(raw))
			decoder.UseNumber()
			if err := decoder.Decode(&input.Parameters); err != nil || decoder.Decode(new(any)) != io.EOF {
				writeMetadataError(w, metadataFailure(http.StatusBadRequest, "invalid layout parameters", nil))
				return
			}
		}
		result, err := h.Layout(r.Context(), input)
		if err != nil {
			writeMetadataError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	}
}

// LayoutResponse retains the exact version/revision/catalog envelope.
type LayoutResponse = layoutResponse

// LayoutRequest carries transient presentation inputs. Authorization and menu
// source selection remain supplied by the authenticated backend context.
type LayoutRequest struct {
	ApplicationID    string         `json:"applicationId,omitempty"`
	ProviderIdentity string         `json:"providerIdentity,omitempty"`
	Parameters       map[string]any `json:"parameters,omitempty"`
}

func (h *MetadataHandler) Layout(ctx context.Context, request *LayoutRequest) (*LayoutResponse, error) {
	if request != nil {
		ctx = context.WithValue(ctx, layoutMenuParametersKey{}, *request)
	}
	root := ws.Root()
	var data []byte
	var source string
	var layout Layout
	var err error
	if h.capturedLayoutCheck != nil {
		root = h.capturedLayoutRoot
		data, source = h.layoutDefault, h.capturedLayoutSource
		var captured *Layout
		captured, err = h.capturedLayout(ctx)
		if err != nil {
			return nil, metadataFailure(http.StatusServiceUnavailable, "navigation source unavailable", nil)
		}
		layout = *captured
	} else {
		cfg, loadErr := config.Load(root)
		err = loadErr
		if err != nil {
			return nil, metadataFailure(http.StatusInternalServerError, err.Error(), nil)
		}
		ref := "ui/layout.yaml"
		explicit := false
		if cfg != nil {
			if ui, ok := cfg.Raw["ui"].(map[string]any); ok {
				if layout, ok := ui["layout"].(map[string]any); ok {
					if value, ok := layout["ref"].(string); ok && strings.TrimSpace(value) != "" {
						ref, explicit = value, true
					}
				}
			}
		}
		layoutPath, pathErr := ws.ResolveChildPath(root, ref)
		if pathErr != nil {
			return nil, metadataFailure(http.StatusBadRequest, pathErr.Error(), nil)
		}
		data, err = os.ReadFile(layoutPath)
		source = ref
		if os.IsNotExist(err) && !explicit {
			data, err, source = h.layoutDefault, nil, "embedded"
		}
		if err != nil {
			return nil, metadataFailure(http.StatusInternalServerError, "load workspace layout: "+err.Error(), nil)
		}
		if len(data) == 0 {
			return nil, metadataFailure(http.StatusServiceUnavailable, "layout default is unavailable", nil)
		}
		var node yaml.Node
		if err = yaml.Unmarshal(data, &node); err != nil {
			return nil, metadataFailure(http.StatusBadRequest, "invalid layout YAML: "+err.Error(), nil)
		}
		if err = validateLayoutYAML(&node); err != nil {
			return nil, metadataFailure(http.StatusBadRequest, err.Error(), nil)
		}
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		decoder.KnownFields(true)
		if err = decoder.Decode(&layout); err != nil {
			return nil, metadataFailure(http.StatusBadRequest, err.Error(), nil)
		}
		if err = validateLayout(&layout); err != nil {
			return nil, metadataFailure(http.StatusBadRequest, err.Error(), nil)
		}
	}
	var menuRead *LayoutMenuRead
	if h.layoutMenuReader != nil {
		menuRead, err = h.layoutMenuReader(ctx)
		if menuRead != nil && menuRead.Close != nil {
			defer menuRead.Close()
		}
		if err != nil || menuRead == nil || menuRead.Revalidate == nil || menuRead.Revision == "" {
			logLayoutMenuFailure("menu_read", err)
			return nil, metadataFailure(http.StatusServiceUnavailable, "navigation menu unavailable", nil)
		}
		if err = menuRead.Revalidate(ctx); err != nil || ctx.Err() != nil {
			if err == nil {
				err = ctx.Err()
			}
			logLayoutMenuFailure("revalidate", err)
			return nil, metadataFailure(http.StatusServiceUnavailable, "navigation menu unavailable", nil)
		}
		if !menuRead.PreserveApplications {
			var applications []LayoutApplication
			if err = json.Unmarshal(menuRead.Applications, &applications); err != nil || applications == nil {
				logLayoutMenuFailure("menu_decode", err)
				return nil, metadataFailure(http.StatusServiceUnavailable, "navigation menu unavailable", nil)
			}
			if menuRead.ProviderOwnedApplications {
				for i := range applications {
					markProviderOwnedLayoutActions(&applications[i])
				}
			}
			layout.Applications = applications
		}
		if err = validateLayout(&layout); err != nil {
			logLayoutMenuFailure("menu_validate", err)
			return nil, metadataFailure(http.StatusServiceUnavailable, "navigation menu unavailable", nil)
		}
	}
	admission, capabilities := h.layoutRuntimes()
	menuManaged := menuRead != nil && !menuRead.PreserveApplications
	catalog := layoutWindowCatalog(h.windowResourceCatalog, &layout, menuManaged)
	if menuManaged && menuRead.ProviderOwnedApplications {
		catalog = nil
	}
	principal, err := h.layoutPresentationPrincipal(ctx, &layout)
	if err != nil {
		logLayoutMenuFailure("presentation_principal", err)
		return nil, layoutPresentationFailure(err)
	}
	permitted, err := filterLayoutContextWithPrincipal(ctx, &layout, admission, capabilities, principal, catalog)
	if err != nil {
		logx.Debugf("workspace-navigation", "layout presentation failed: %v", err)
		if errors.Is(err, policy.ErrIdentityRejected) {
			return nil, metadataFailure(http.StatusUnauthorized, "authentication required", nil)
		}
		return nil, metadataFailure(http.StatusServiceUnavailable, "layout authorization unavailable", nil)
	}
	if menuRead != nil && permitted.Applications == nil {
		permitted.Applications = make([]LayoutApplication, 0)
	}
	revisionBytes := append(append([]byte(source), 0), data...)
	if h.layoutDecorator != nil {
		if err = h.layoutDecorator(ctx, permitted); err != nil {
			return nil, err
		}
		decorated, marshalErr := json.Marshal(permitted)
		if marshalErr != nil {
			return nil, marshalErr
		}
		revisionBytes = append(append(revisionBytes, 0), decorated...)
	}
	if menuRead != nil {
		revisionBytes = append(append(revisionBytes, 0), menuRead.Revision...)
	}
	if principal != nil {
		revisionBytes = append(append(revisionBytes, 0), principal.AuthorizationVersion...)
	}

	digest := sha256.Sum256(revisionBytes)
	catalogRevisions := permitted.CatalogRevisions
	permitted.CatalogRevisions = nil
	var globalStyle *LayoutGlobalStyle
	var styleDiagnostics []string
	if menuRead != nil {
		globalStyle = menuRead.GlobalStyle
		styleDiagnostics = menuRead.StyleDiagnostics
	}
	styleSource := "local"
	if h.managedStyleMode() {
		styleSource = "managed"
	}
	return &layoutResponse{UIStyleDiagnostics: styleDiagnostics, UIStyleSource: styleSource, GlobalStyle: globalStyle, SchemaVersion: 1, LayoutRevision: hex.EncodeToString(digest[:]), WorkspaceID: root, CatalogRevisions: catalogRevisions, Layout: permitted}, nil
}

func validateLayoutYAML(node *yaml.Node) error {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.MappingNode {
		seen := map[string]bool{}
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i].Value
			if seen[key] {
				return fmt.Errorf("duplicate layout key %q at line %d", key, node.Content[i].Line)
			}
			seen[key] = true
		}
	}
	for _, child := range node.Content {
		if err := validateLayoutYAML(child); err != nil {
			return err
		}
	}
	return nil
}

func validateNavigationItems(group string, items []LayoutNavigationItem) error {
	for _, item := range items {
		if item.ApplicationID == "" || len(item.MenuPath) == 0 {
			return fmt.Errorf("navigation group %s requires application and menu path references", group)
		}
		for _, id := range item.MenuPath {
			if id == "" {
				return fmt.Errorf("navigation group %s has an empty menu path segment", group)
			}
		}
	}
	return nil
}

func validateLayout(layout *Layout) error {
	if layout.Version != 1 || strings.TrimSpace(layout.ID) == "" {
		return fmt.Errorf("layout requires version 1 and id")
	}
	if layout.Right != nil && layout.Right.Mode != "" && layout.Right.Mode != "existing" {
		return fmt.Errorf("unsupported right layout mode %q", layout.Right.Mode)
	}
	if layout.Left != nil {
		if navigation := layout.Left.Navigation; navigation != nil && navigation.Presentation != "" && navigation.Presentation != "sections" {
			return fmt.Errorf("unsupported navigation presentation %q", navigation.Presentation)
		}
		if navigation := layout.Left.Navigation; navigation != nil {
			groups := map[string]bool{}
			for _, group := range navigation.Groups {
				if group.ID == "" || group.Title == "" || groups[group.ID] {
					return fmt.Errorf("invalid or duplicate navigation group %q", group.ID)
				}
				groups[group.ID] = true
				if err := validateNavigationItems(group.ID, group.Items); err != nil {
					return err
				}
			}
		}
		if width := layout.Left.Width; width != nil && (width.Min < 64 || width.Max < width.Min || width.Default < width.Min || width.Default > width.Max) {
			return fmt.Errorf("invalid sidebar width limits")
		}
		if width := layout.Left.Width; width != nil && width.PreferenceScope != "" && width.PreferenceScope != "global" && width.PreferenceScope != "workspace" {
			return fmt.Errorf("unsupported width preference scope")
		}
		if width := layout.Left.Width; width != nil && width.PreferenceScope == "global" && strings.TrimSpace(width.PreferenceKey) == "" {
			return fmt.Errorf("global width preference requires a key")
		}
		if history := layout.Left.History; history != nil {
			if history.Search != nil && (history.Search.DebounceMs < 0 || history.Search.DebounceMs > 2000) {
				return fmt.Errorf("invalid history search debounce")
			}
			if history.Pagination != nil && history.Pagination.Mode != "" && history.Pagination.Mode != "pages" && history.Pagination.Mode != "continuous" {
				return fmt.Errorf("unsupported history pagination mode")
			}
		}
		if split := layout.Left.Split; split != nil && (split.Initial <= 0 || split.Initial >= 1 || split.MinSectionHeight < 80) {
			return fmt.Errorf("invalid sidebar split")
		}
	}
	apps := map[string]bool{}
	providers := map[string]bool{}
	for _, provider := range layout.WindowProviders {
		if provider.ID == "" || providers[provider.ID] || provider.ID == "workspace" || provider.Type != "mcp" {
			return fmt.Errorf("invalid or duplicate window provider %q", provider.ID)
		}
		providers[provider.ID] = true
	}
	if layout.Topbar != nil {
		if err := validateNavigationItems("topbar", layout.Topbar.Items); err != nil {
			return err
		}
		if err := validateMenus(layout.Topbar.Actions, map[string]bool{}, providers); err != nil {
			return fmt.Errorf("topbar: %w", err)
		}
		for _, action := range layout.Topbar.Actions {
			if action.Action == nil {
				return fmt.Errorf("topbar action %s must open a destination", action.ID)
			}
		}
	}
	for _, app := range layout.Applications {
		if app.ID == "" || app.Title == "" || apps[app.ID] {
			return fmt.Errorf("invalid or duplicate application %q", app.ID)
		}
		apps[app.ID] = true
		if err := validateLayoutParameters(app.Parameters); err != nil {
			return fmt.Errorf("application %s parameters: %w", app.ID, err)
		}
		if app.WindowCatalog != nil && !providers[app.WindowCatalog.Provider] {
			return fmt.Errorf("application %s references unknown window provider", app.ID)
		}
		if app.Authorization != nil && app.Authorization.Resource != nil {
			return fmt.Errorf("application %s: entity authorization requires a resource binding", app.ID)
		}
		if err := validateCondition(app.VisibleWhen); err != nil {
			return fmt.Errorf("application %s: %w", app.ID, err)
		}
		for _, condition := range []any{app.HiddenWhen, app.DisabledWhen, app.ReadOnlyWhen} {
			if err := validateCondition(condition); err != nil {
				return fmt.Errorf("application %s: %w", app.ID, err)
			}
		}
		ids := map[string]bool{}
		if err := validateMenus(app.Menus, ids, providers); err != nil {
			return fmt.Errorf("application %s: %w", app.ID, err)
		}
	}
	return nil
}

func validateMenus(menus []LayoutMenu, seen map[string]bool, providers map[string]bool) error {
	for _, menu := range menus {
		if menu.ID == "" || menu.Title == "" || seen[menu.ID] {
			return fmt.Errorf("invalid or duplicate menu %q", menu.ID)
		}
		seen[menu.ID] = true
		if err := validateLayoutParameters(menu.Parameters); err != nil {
			return fmt.Errorf("menu %s parameters: %w", menu.ID, err)
		}
		if menu.Authorization != nil && menu.Authorization.Resource != nil {
			return fmt.Errorf("menu %s: entity authorization requires a resource binding", menu.ID)
		}
		if err := validateCondition(menu.VisibleWhen); err != nil {
			return fmt.Errorf("menu %s: %w", menu.ID, err)
		}
		for _, condition := range []any{menu.HiddenWhen, menu.DisabledWhen, menu.ReadOnlyWhen} {
			if err := validateCondition(condition); err != nil {
				return fmt.Errorf("menu %s: %w", menu.ID, err)
			}
		}
		if (menu.Action == nil) == (len(menu.Children) == 0) && !(menu.Disabled && menu.Action == nil && len(menu.Children) == 0) {
			return fmt.Errorf("menu %s requires either action or children", menu.ID)
		}
		if menu.Action != nil && menu.Action.Type != "window" && menu.Action.Type != "url" && menu.Action.Type != "report" {
			return fmt.Errorf("menu %s has unsupported action", menu.ID)
		}
		if menu.Action != nil && menu.Action.Type == "window" && !validLayoutWindowKey(layoutActionDestination(menu.Action)) {
			return fmt.Errorf("menu %s has invalid window key", menu.ID)
		}
		if menu.Action != nil {
			action := menu.Action
			if action.Type == "url" {
				if !validLayoutURL(action.URL) || action.WindowKey != "" || action.ResourceURI != "" || action.Provider != "" || len(action.Parameters) > 0 || len(action.RefreshDataSources) > 0 {
					return fmt.Errorf("menu %s has invalid URL action", menu.ID)
				}
			} else if action.Type == "report" {
				uri, err := identity.ParseResourceURI(action.ResourceURI)
				if err != nil || uri.Kind != "report" || action.URL != "" || action.WindowKey != "" || action.Provider != "" || len(action.RefreshDataSources) > 0 {
					return fmt.Errorf("menu %s has invalid report destination", menu.ID)
				}
			} else if action.URL != "" || (action.ResourceURI != "" && (!strings.HasPrefix(action.ResourceURI, "window://") || action.WindowKey != "" || action.Provider != "")) {
				return fmt.Errorf("menu %s has conflicting window destinations", menu.ID)
			}
			if err := validateLayoutParameters(menu.Action.Parameters); err != nil {
				return fmt.Errorf("menu %s action parameters: %w", menu.ID, err)
			}
			if err := validateLayoutParameters(menu.Action.ParameterBindings); err != nil {
				return fmt.Errorf("menu %s action parameter bindings: %w", menu.ID, err)
			}
		}
		// A nil provider map validates a published document's shape before it
		// enters the typed cache. The composed layout supplies the actual map.
		if providers != nil && menu.Action != nil && menu.Action.Provider != "" && menu.Action.Provider != "workspace" && !providers[menu.Action.Provider] {
			return fmt.Errorf("menu %s references unknown provider", menu.ID)
		}
		// Descendants have their own parent path; duplicate IDs are sibling-local.
		if err := validateMenus(menu.Children, map[string]bool{}, providers); err != nil {
			return err
		}
	}
	return nil
}

func validateLayoutParameters(value any) error {
	if value == nil {
		return nil
	}
	switch actual := value.(type) {
	case map[string]any:
		for _, item := range actual {
			if err := validateLayoutParameters(item); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range actual {
			if err := validateLayoutParameters(item); err != nil {
				return err
			}
		}
	case int:
		if actual > 9007199254740991 || actual < -9007199254740991 {
			return fmt.Errorf("integer is outside JavaScript safe range")
		}
	case int64:
		if actual > 9007199254740991 || actual < -9007199254740991 {
			return fmt.Errorf("integer is outside JavaScript safe range")
		}
	case float64:
		if math.IsNaN(actual) || math.IsInf(actual, 0) {
			return fmt.Errorf("nonfinite number")
		}
	case string, bool:
	default:
		return fmt.Errorf("parameter has unsupported type %T", value)
	}
	return nil
}

func validateCondition(value any) error {
	if value == nil {
		return nil
	}
	condition, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("condition must be an object")
	}
	if len(condition) == 1 {
		for _, op := range []string{"all", "any"} {
			if entries, ok := condition[op]; ok {
				list, ok := entries.([]any)
				if !ok || len(list) == 0 {
					return fmt.Errorf("%s requires nonempty array", op)
				}
				for _, entry := range list {
					if err := validateCondition(entry); err != nil {
						return err
					}
				}
				return nil
			}
		}
		if entry, ok := condition["not"]; ok {
			return validateCondition(entry)
		}
	}
	if condition["source"] != "authorization" {
		return fmt.Errorf("condition source must be authorization")
	}
	field, hasField := condition["field"].(string)
	selector, hasSelector := condition["selector"].(string)
	if hasField == hasSelector || strings.TrimSpace(field+selector) == "" {
		return fmt.Errorf("condition requires exactly one field or selector")
	}
	count := 0
	for key, value := range condition {
		switch key {
		case "source", "field", "selector":
		case "equals", "notEquals", "contains":
			count++
		case "in":
			if _, ok := value.([]any); !ok {
				return fmt.Errorf("in requires array")
			}
			count++
		case "empty", "notEmpty", "exists":
			if _, ok := value.(bool); !ok {
				return fmt.Errorf("%s requires boolean", key)
			}
			count++
		default:
			return fmt.Errorf("unknown condition operator %q", key)
		}
	}
	if count != 1 {
		return fmt.Errorf("condition requires exactly one operator")
	}
	return nil
}

func filterLayout(r *http.Request, layout *Layout) (*Layout, error) {
	return filterLayoutWithRuntimes(r, layout, policy.DefaultRuntime(), permittedview.DefaultRuntime())
}

func filterLayoutContext(ctx context.Context, layout *Layout) (*Layout, error) {
	return filterLayoutContextWithRuntimes(ctx, layout, policy.DefaultRuntime(), permittedview.DefaultRuntime())
}

func filterLayoutWithRuntimes(r *http.Request, layout *Layout, admission *policy.Runtime, capabilities *permittedview.Runtime) (*Layout, error) {
	return filterLayoutContextWithRuntimes(r.Context(), layout, admission, capabilities)
}

func filterLayoutContextWithRuntimes(ctx context.Context, layout *Layout, admission *policy.Runtime, capabilities *permittedview.Runtime, catalogs ...WindowResourceCatalog) (filtered *Layout, resultErr error) {
	return filterLayoutContextWithPrincipal(ctx, layout, admission, capabilities, nil, catalogs...)
}

func filterLayoutContextWithPrincipal(ctx context.Context, layout *Layout, admission *policy.Runtime, capabilities *permittedview.Runtime, principal *permittedview.Snapshot, catalogs ...WindowResourceCatalog) (filtered *Layout, resultErr error) {
	var catalog WindowResourceCatalog
	if len(catalogs) > 0 && catalogs[0] != nil && catalogs[0].UsesWindowResourceResolution() {
		catalog = catalogs[0]
		scoped, finish, err := forgeservice.BeginMetadataReadScope(ctx, catalog.MetadataScope())
		if err != nil {
			return nil, err
		}
		ctx = scoped
		defer func() {
			if err := forgeservice.FinishMetadataReadScope(finish, resultErr); err != nil {
				filtered, resultErr = nil, err
			}
		}()
	}
	result := *layout
	result.Applications = nil
	result.WindowProviders = nil
	result.CatalogRevisions = map[string]string{}
	providers := map[string]bool{}
	for _, provider := range layout.WindowProviders {
		providers[provider.ID] = true
	}
	type preparedApp struct {
		app      LayoutApplication
		snapshot *permittedview.Snapshot
	}
	var prepared []preparedApp
	for _, app := range layout.Applications {
		allowed, snapshot, err := resolveNodeContextWithRuntime(ctx, app.Authorization, app.VisibleWhen, principal, capabilities)
		if err != nil {
			return nil, err
		}
		if snapshot == nil && (app.HiddenWhen != nil || app.DisabledWhen != nil || app.ReadOnlyWhen != nil) {
			return nil, fmt.Errorf("application %s: authorization condition has no snapshot", app.ID)
		}
		if allowed && app.HiddenWhen != nil {
			allowed = !evalSnapshotCondition(app.HiddenWhen, snapshot)
		}
		if !allowed {
			continue
		}
		app.Disabled = app.Disabled || app.DisabledWhen != nil && evalSnapshotCondition(app.DisabledWhen, snapshot)
		app.ReadOnly = app.ReadOnlyWhen != nil && evalSnapshotCondition(app.ReadOnlyWhen, snapshot)
		if app.WindowCatalog != nil {
			entries, catalogErr := windowloader.ListRemoteWindows(ctx, app.WindowCatalog.Provider, app.ID, app.WindowCatalog.Group)
			if catalogErr != nil {
				return nil, catalogErr
			}
			result.CatalogRevisions[app.ID+":"+app.WindowCatalog.Provider+":"+app.WindowCatalog.Group] = entries.Revision
			groupTitles := map[string]string{}
			for _, entry := range entries.Groups {
				groupTitles[entry.ID] = entry.Title
			}
			groups := map[string][]LayoutMenu{}
			for _, entry := range entries.Windows {
				for _, condition := range []any{entry.VisibleWhen, entry.HiddenWhen, entry.DisabledWhen, entry.ReadOnlyWhen} {
					if err := validateCondition(condition); err != nil {
						return nil, fmt.Errorf("remote window %s: %w", entry.Key, err)
					}
				}
				item := LayoutMenu{ID: "catalog:" + entry.Key, Title: entry.Title, Icon: entry.Icon, Authorization: entry.Authorization, VisibleWhen: entry.VisibleWhen, HiddenWhen: entry.HiddenWhen, DisabledWhen: entry.DisabledWhen, ReadOnlyWhen: entry.ReadOnlyWhen, Action: &LayoutAction{Type: "window", Provider: app.WindowCatalog.Provider, WindowKey: entry.Key, Parameters: entry.Parameters}}
				if entry.GroupID == "" || app.WindowCatalog.Group != "" {
					app.Menus = append(app.Menus, item)
					continue
				}
				if groupTitles[entry.GroupID] == "" {
					return nil, fmt.Errorf("remote window %s references unknown group", entry.Key)
				}
				groups[entry.GroupID] = append(groups[entry.GroupID], item)
			}
			for _, group := range entries.Groups {
				if children := groups[group.ID]; len(children) > 0 {
					app.Menus = append(app.Menus, LayoutMenu{ID: "catalog:group:" + group.ID, Title: group.Title, Children: children})
				}
			}
		}
		if err := validateMenus(app.Menus, map[string]bool{}, providers); err != nil {
			return nil, err
		}
		prepared = append(prepared, preparedApp{app: app, snapshot: snapshot})
	}
	var allowedWindows map[string]bool
	exactWindowIDs := false
	if catalog != nil {
		exactWindowIDs = true
		var err error
		allowedWindows, err = catalogWindowIDs(ctx, catalog)
		if err != nil {
			return nil, err
		}
		candidates := []policy.Candidate{}
		seen := map[string]bool{}
		for _, preparedApp := range prepared {
			collectLayoutWindowCandidates(preparedApp.app.Menus, &candidates, seen, true)
		}
		if layout.Topbar != nil {
			collectLayoutWindowCandidates(layout.Topbar.Actions, &candidates, seen, true)
		}
		if err := addVisibleLayoutAliases(ctx, catalog, allowedWindows, candidates); err != nil {
			return nil, err
		}
	} else if runtime := admission; runtime != nil && runtime.IsEnabled(policy.OperationWindowView) {
		exactWindowIDs = runtime.ExactIDs
		candidates := []policy.Candidate{}
		seen := map[string]bool{}
		for _, preparedApp := range prepared {
			collectLayoutWindowCandidates(preparedApp.app.Menus, &candidates, seen, exactWindowIDs)
		}
		if layout.Topbar != nil {
			collectLayoutWindowCandidates(layout.Topbar.Actions, &candidates, seen, exactWindowIDs)
		}
		allowedWindows = map[string]bool{}
		if len(candidates) > 0 {
			allowed, err := runtime.Filter(ctx, policy.OperationWindowView, "", candidates, nil)
			if errors.Is(err, policy.ErrIdentityRejected) {
				return nil, err
			}
			if errors.Is(err, policy.ErrDenied) {
				allowed = nil
			} else if err != nil {
				return nil, err
			}
			for _, candidate := range allowed {
				allowedWindows[layoutPolicyKey(candidate.ID, exactWindowIDs)] = true
			}
		}
	}
	for _, preparedApp := range prepared {
		app, snapshot := preparedApp.app, preparedApp.snapshot
		var err error
		app.Menus, err = filterMenusContextWithRuntime(ctx, app.Menus, snapshot, app.Disabled, app.ReadOnly, allowedWindows, exactWindowIDs, capabilities)
		if err != nil {
			return nil, err
		}
		if len(app.Menus) > 0 {
			app.Authorization, app.VisibleWhen, app.HiddenWhen, app.DisabledWhen, app.ReadOnlyWhen, app.WindowCatalog = nil, nil, nil, nil, nil, nil
			result.Applications = append(result.Applications, app)
		}
	}
	if layout.Topbar != nil {
		topbar := *layout.Topbar
		var err error
		topbar.Actions, err = filterMenusContextWithRuntime(ctx, layout.Topbar.Actions, principal, false, false, allowedWindows, exactWindowIDs, capabilities)
		if err != nil {
			return nil, err
		}
		result.Topbar = &topbar
	}
	return &result, nil
}

func layoutWindowKey(action *LayoutAction) string {
	if action == nil {
		return ""
	}
	if action.Provider != "" && action.Provider != "workspace" {
		return windowloader.RemoteWindowKey(action.Provider, action.WindowKey)
	}
	return layoutActionDestination(action)
}

func layoutPolicyKey(id string, exact bool) string {
	if exact {
		return id
	}
	return strings.ToLower(id)
}

func collectLayoutWindowCandidates(menus []LayoutMenu, candidates *[]policy.Candidate, seen map[string]bool, exact bool) {
	for _, menu := range menus {
		if menu.Action != nil && menu.Action.Type == "window" && !menu.Action.providerOwned {
			key := layoutWindowKey(menu.Action)
			if normalized := layoutPolicyKey(key, exact); key != "" && !seen[normalized] {
				seen[normalized] = true
				*candidates = append(*candidates, policy.Candidate{ID: key, Kind: "window", Metadata: map[string]any{"title": menu.Title}})
			}
		}
		collectLayoutWindowCandidates(menu.Children, candidates, seen, exact)
	}
}

func filterMenus(r *http.Request, menus []LayoutMenu, inherited *permittedview.Snapshot, inheritedDisabled, inheritedReadOnly bool, allowedWindows map[string]bool, exact bool) ([]LayoutMenu, error) {
	return filterMenusWithRuntime(r, menus, inherited, inheritedDisabled, inheritedReadOnly, allowedWindows, exact, permittedview.DefaultRuntime())
}

func filterMenusWithRuntime(r *http.Request, menus []LayoutMenu, inherited *permittedview.Snapshot, inheritedDisabled, inheritedReadOnly bool, allowedWindows map[string]bool, exact bool, runtime *permittedview.Runtime) ([]LayoutMenu, error) {
	return filterMenusContextWithRuntime(r.Context(), menus, inherited, inheritedDisabled, inheritedReadOnly, allowedWindows, exact, runtime)
}

func filterMenusContext(ctx context.Context, menus []LayoutMenu, inherited *permittedview.Snapshot, inheritedDisabled, inheritedReadOnly bool, allowedWindows map[string]bool) ([]LayoutMenu, error) {
	return filterMenusContextWithRuntime(ctx, menus, inherited, inheritedDisabled, inheritedReadOnly, allowedWindows, false, permittedview.DefaultRuntime())
}

func filterMenusContextWithRuntime(ctx context.Context, menus []LayoutMenu, inherited *permittedview.Snapshot, inheritedDisabled, inheritedReadOnly bool, allowedWindows map[string]bool, exact bool, runtime *permittedview.Runtime) ([]LayoutMenu, error) {
	var result []LayoutMenu
	for _, menu := range menus {
		allowed, snapshot, err := resolveNodeContextWithRuntime(ctx, menu.Authorization, menu.VisibleWhen, inherited, runtime)
		if errors.Is(err, layoutgate.ErrFactsUnavailable) && menu.Action != nil && menu.Action.providerOwned {
			// A published menu item with unresolved visibility stays hidden.
			// Other independently admitted windows remain available.
			continue
		}
		if err != nil {
			return nil, err
		}
		if snapshot == nil && (menu.HiddenWhen != nil || menu.DisabledWhen != nil || menu.ReadOnlyWhen != nil) {
			return nil, fmt.Errorf("menu %s: authorization condition has no snapshot", menu.ID)
		}
		if !allowed {
			continue
		}
		if menu.HiddenWhen != nil && evalSnapshotCondition(menu.HiddenWhen, snapshot) {
			continue
		}
		menu.Disabled = menu.Disabled || inheritedDisabled || (menu.DisabledWhen != nil && evalSnapshotCondition(menu.DisabledWhen, snapshot))
		menu.ReadOnly = inheritedReadOnly || (menu.ReadOnlyWhen != nil && evalSnapshotCondition(menu.ReadOnlyWhen, snapshot))
		if len(menu.Children) > 0 {
			menu.Children, err = filterMenusContextWithRuntime(ctx, menu.Children, snapshot, menu.Disabled, menu.ReadOnly, allowedWindows, exact, runtime)
			if err != nil {
				return nil, err
			}
			if len(menu.Children) == 0 {
				continue
			}
		}
		if menu.Action != nil && menu.Action.Type == "window" && !menu.Action.providerOwned && allowedWindows != nil && !allowedWindows[layoutPolicyKey(layoutWindowKey(menu.Action), exact)] {
			continue
		}
		menu.Authorization, menu.VisibleWhen, menu.HiddenWhen, menu.DisabledWhen, menu.ReadOnlyWhen = nil, nil, nil, nil, nil
		result = append(result, menu)
	}
	return result, nil
}

func evalSnapshotCondition(condition any, snapshot *permittedview.Snapshot) bool {
	if snapshot == nil {
		return false
	}
	allowed, err := permittedview.EvaluateAuthorizationCondition(condition, snapshot, nil)
	return err == nil && allowed
}

func resolveNode(r *http.Request, spec *forgetypes.AuthorizationSpec, condition any, inherited *permittedview.Snapshot) (bool, *permittedview.Snapshot, error) {
	return resolveNodeWithRuntime(r, spec, condition, inherited, permittedview.DefaultRuntime())
}

func resolveNodeWithRuntime(r *http.Request, spec *forgetypes.AuthorizationSpec, condition any, inherited *permittedview.Snapshot, runtime *permittedview.Runtime) (bool, *permittedview.Snapshot, error) {
	return resolveNodeContextWithRuntime(r.Context(), spec, condition, inherited, runtime)
}

func resolveNodeContext(ctx context.Context, spec *forgetypes.AuthorizationSpec, condition any, inherited *permittedview.Snapshot) (bool, *permittedview.Snapshot, error) {
	return resolveNodeContextWithRuntime(ctx, spec, condition, inherited, permittedview.DefaultRuntime())
}

func resolveNodeContextWithRuntime(ctx context.Context, spec *forgetypes.AuthorizationSpec, condition any, inherited *permittedview.Snapshot, runtime *permittedview.Runtime) (bool, *permittedview.Snapshot, error) {
	return layoutgate.ResolveNode(ctx, spec, condition, inherited, runtime)
}

func (h *MetadataHandler) handleRemoteDatasource() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		providerID, key, id := r.PathValue("provider"), r.PathValue("key"), r.PathValue("id")
		if providerID == "" || key == "" || id == "" {
			http.Error(w, "invalid datasource path", http.StatusBadRequest)
			return
		}
		windowKey := windowloader.RemoteWindowKey(providerID, key)
		runtime := h.authorizationPolicy
		if runtime == nil && h.legacyDefaults {
			runtime = policy.DefaultRuntime()
		}
		if runtime != nil && runtime.IsEnabled(policy.OperationWindowView) {
			if err := runtime.Authorize(r.Context(), policy.OperationWindowView, strings.TrimSpace(r.URL.Query().Get("conversationId")), policy.Candidate{ID: windowKey, Kind: "window"}, nil); err != nil {
				if errors.Is(err, policy.ErrIdentityRejected) {
					http.Error(w, "authentication required", http.StatusUnauthorized)
				} else if errors.Is(err, policy.ErrDenied) {
					http.Error(w, "datasource not found", http.StatusNotFound)
				} else {
					http.Error(w, "authorization unavailable", http.StatusServiceUnavailable)
				}
				return
			}
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "read datasource inputs", http.StatusBadRequest)
			return
		}
		inputs := map[string]interface{}{}
		if len(body) > 0 {
			if err := json.Unmarshal(body, &inputs); err != nil {
				http.Error(w, "invalid datasource inputs", http.StatusBadRequest)
				return
			}
		}
		result, err := windowloader.FetchRemoteDatasourceAtRevision(r.Context(), providerID, key, id, r.URL.Query().Get("definitionRevision"), inputs)
		if err != nil {
			if errors.Is(err, policy.ErrIdentityRejected) {
				http.Error(w, "authentication required", http.StatusUnauthorized)
				return
			}
			if errors.Is(err, policy.ErrDenied) {
				http.Error(w, "datasource not found", http.StatusNotFound)
				return
			}
			http.Error(w, "remote datasource unavailable: "+err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": result.Rows, "rows": result.Rows, "dataInfo": result.DataInfo})
	}
}

// AuthorizeRemoteWindow applies the workspace-authored application gate on
// direct, restored, and datasource-triggered remote definition loads.
func (h *MetadataHandler) AuthorizeRemoteWindow(ctx context.Context, providerID, key string) error {
	var layout Layout
	if h.capturedLayoutCheck != nil {
		captured, err := h.capturedLayout(ctx)
		if err != nil {
			return err
		}
		layout = *captured
	} else {
		root := ws.Root()
		cfg, err := config.Load(root)
		if err != nil {
			return err
		}
		ref, explicit := "ui/layout.yaml", false
		if cfg != nil {
			if ui, ok := cfg.Raw["ui"].(map[string]any); ok {
				if layout, ok := ui["layout"].(map[string]any); ok {
					if value, ok := layout["ref"].(string); ok && strings.TrimSpace(value) != "" {
						ref, explicit = value, true
					}
				}
			}
		}
		layoutPath, err := ws.ResolveChildPath(root, ref)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(layoutPath)
		if os.IsNotExist(err) && !explicit {
			data, err = h.layoutDefault, nil
		}
		if err != nil {
			return err
		}
		var node yaml.Node
		if err := yaml.Unmarshal(data, &node); err != nil {
			return err
		}
		if err := validateLayoutYAML(&node); err != nil {
			return err
		}
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		decoder.KnownFields(true)
		if err := decoder.Decode(&layout); err != nil {
			return err
		}
		if err := validateLayout(&layout); err != nil {
			return err
		}
	}
	for _, app := range layout.Applications {
		if !appUsesRemoteWindow(app, providerID, key) {
			continue
		}
		runtime := h.permittedRuntime
		if runtime == nil && h.legacyDefaults {
			runtime = permittedview.DefaultRuntime()
		}
		allowed, snapshot, err := resolveNodeContextWithRuntime(ctx, app.Authorization, app.VisibleWhen, nil, runtime)
		if err != nil {
			return err
		}
		if allowed && app.HiddenWhen != nil {
			allowed = !evalSnapshotCondition(app.HiddenWhen, snapshot)
		}
		if allowed {
			return nil
		}
	}
	return policy.ErrDenied
}

func appUsesRemoteWindow(app LayoutApplication, providerID, key string) bool {
	if app.WindowCatalog != nil && app.WindowCatalog.Provider == providerID {
		return true
	}
	var visit func([]LayoutMenu) bool
	visit = func(menus []LayoutMenu) bool {
		for _, menu := range menus {
			if menu.Action != nil && menu.Action.Provider == providerID && menu.Action.WindowKey == key {
				return true
			}
			if visit(menu.Children) {
				return true
			}
		}
		return false
	}
	return visit(app.Menus)
}

func (h *MetadataHandler) layoutRuntimes() (*policy.Runtime, *permittedview.Runtime) {
	admission, capabilities := h.authorizationPolicy, h.permittedRuntime
	if h.legacyDefaults {
		if admission == nil {
			admission = policy.DefaultRuntime()
		}
		if capabilities == nil {
			capabilities = permittedview.DefaultRuntime()
		}
	}
	return admission, capabilities
}

// Canonical window URIs use the same host resolution path as windowKey.
func layoutActionDestination(action *LayoutAction) string {
	if action.ResourceURI != "" {
		return action.ResourceURI
	}
	return action.WindowKey
}

func validLayoutURL(raw string) bool {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\\\r\n\t") {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil || parsed.Hostname() == "" || parsed.Opaque != "" {
		return false
	}
	if parsed.Scheme == "https" {
		return true
	}
	host := parsed.Hostname()
	ip := net.ParseIP(host)
	return parsed.Scheme == "http" && (host == "localhost" || ip != nil && ip.IsLoopback())
}

// A navigation publication establishes routing/visibility only for its own
// canonical destinations. Host controls and foreign-owner destinations keep
// their existing local presentation policy; resource reads remain MCP-owned.
func markProviderOwnedLayoutActions(app *LayoutApplication) {
	if app.ProviderIdentity == "" || app.ResourceNamespace == "" {
		return
	}
	var visit func([]LayoutMenu)
	visit = func(menus []LayoutMenu) {
		for i := range menus {
			action := menus[i].Action
			if action != nil && action.Type == "window" && action.ProviderIdentity == app.ProviderIdentity {
				uri, err := identity.ParseResourceURI(action.ResourceURI)
				if err == nil && uri.Kind == "window" && uri.Namespace == app.ResourceNamespace {
					action.providerOwned = true
				}
			}
			visit(menus[i].Children)
		}
	}
	visit(app.Menus)
}
