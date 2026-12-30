package server

import (
	"context"
	"encoding/json"
	"fmt"
	requestctx "github.com/viant/agently-core/runtime/requestctx"
	"github.com/viant/agently-core/service/browsermcp"
	primitiveprovider "github.com/viant/agently-core/service/primitiveprovider"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	callbackhttp "github.com/viant/agently-core/adapter/http/callback"
	audithttp "github.com/viant/agently-core/adapter/http/conversationaudit"
	reportingrunhttp "github.com/viant/agently-core/adapter/http/reportingrun"
	"github.com/viant/agently-core/app/executor"
	"github.com/viant/agently-core/genai/llm"
	iauth "github.com/viant/agently-core/internal/auth"
	agentmodel "github.com/viant/agently-core/protocol/agent"
	mcpexpose "github.com/viant/agently-core/protocol/mcp/expose"
	identity "github.com/viant/agently-core/protocol/resource"
	"github.com/viant/agently-core/protocol/tool"
	uiresource "github.com/viant/agently-core/protocol/ui/resource"
	"github.com/viant/agently-core/sdk"
	svca2a "github.com/viant/agently-core/service/a2a"
	svcauth "github.com/viant/agently-core/service/auth"
	audit "github.com/viant/agently-core/service/conversationaudit"
	resourcesvc "github.com/viant/agently-core/service/resource"
	userprovider "github.com/viant/agently-core/service/resource/provider/user"
	svcscheduler "github.com/viant/agently-core/service/scheduler"
	"github.com/viant/agently-core/service/ui/permittedview"
	windowloader "github.com/viant/agently-core/service/ui/window"
	svcworkspace "github.com/viant/agently-core/service/workspace"
	"github.com/viant/agently-core/workspace"
	wsconfig "github.com/viant/agently-core/workspace/config"
	mcpschema "github.com/viant/mcp-protocol/schema"
)

type APIOptions struct {
	ConversationAudit          audit.Options
	LayoutDecorator            func(context.Context, *svcworkspace.Layout) error
	PublishedWindowBindings    *sdk.PublishedWindowBindings
	ToolCatalogWarmup          ToolCatalogWarmOptions
	MCPUIResourceReader        sdk.MCPUIResourceReader
	MCPUIResourceContextBinder sdk.MCPUIResourceContextBinder
	Version                    string
	LayoutDefault              []byte
	NativeLayoutSource         *resourcesvc.CapturedLayoutSource
	MenuReader                 svcworkspace.LayoutMenuReader
	Runtime                    *executor.Runtime
	Client                     sdk.Backend
	AgentFinder                agentmodel.Finder
	AgentIDs                   []string
	AuthRuntime                *svcauth.Runtime
	SchedulerService           *svcscheduler.Service
	SchedulerOptions           *sdk.SchedulerOptions
	UIBridgeHandler            http.Handler
	AGUIDemoBackends           []sdk.AGUIDemoBackend
}

func NewAPIHandler(ctx context.Context, opts APIOptions) (http.Handler, error) {
	if opts.ToolCatalogWarmup.ExcludedServers == nil {
		root := workspace.Root()
		if opts.Runtime.Store != nil {
			root = opts.Runtime.Store.Root()
		}
		cfg, err := wsconfig.Load(root)
		if err != nil {
			return nil, err
		}
		opts.ToolCatalogWarmup.ExcludedServers = cfg.ToolCatalogWarmupExcludedServers()
	}

	metadataVersion := strings.TrimSpace(opts.Version)
	if metadataVersion == "" {
		metadataVersion = "agently-core"
	}
	if opts.AuthRuntime != nil && opts.Runtime.Registry != nil {
		workspaceTools := svcauth.NewWorkspaceTools(opts.AuthRuntime)
		workspaceTools.SetBrowserVisibility = func(ctx context.Context, mutation *svcauth.WorkspaceMutation) (*svcauth.WorkspaceMutationReceipt, error) {
			conversationID := requestctx.ConversationIDFromContext(ctx)
			clientID := requestctx.PreferredUIClientIDFromContext(ctx)
			if opts.Runtime.UIBridge == nil || conversationID == "" || clientID == "" {
				return nil, fmt.Errorf("browser workspace visibility requires an active chat in this browser")
			}
			actor := iauth.User(ctx)
			if actor == nil || strings.TrimSpace(actor.Subject) == "" {
				return nil, fmt.Errorf("browser workspace visibility requires a signed-in user")
			}
			result, err := opts.Runtime.UIBridge.UICommand(ctx, &primitiveprovider.UICommandInput{ClientID: clientID, Method: "ui.workspace.setVisibility", Params: map[string]any{"conversationId": conversationID, "expectedSubject": strings.TrimSpace(actor.Subject), "action": mutation.Action, "applicationId": mutation.ApplicationID, "menuId": mutation.MenuID, "hidden": *mutation.Hidden}})
			if err != nil {
				return nil, fmt.Errorf("browser visibility update: %w", err)
			}
			if result == nil || !result.OK {
				return nil, fmt.Errorf("browser did not save the visibility change")
			}
			var receipt svcauth.WorkspaceMutationReceipt
			if err = json.Unmarshal(result.Result, &receipt); err != nil {
				return nil, fmt.Errorf("invalid browser visibility receipt: %w", err)
			}
			return &receipt, nil
		}
		personal := opts.Runtime.PersonalResources
		if personal != nil {
			workspaceTools.Definitions = &userprovider.DefinitionTools{Resources: personal, Preferences: opts.AuthRuntime.WorkspacePreferences}
		}
		if opts.Runtime.Reporting != nil {
			opts.Runtime.Reporting.SetPersonalWorkspacePreferences(opts.AuthRuntime.WorkspacePreferences)
		}
		if opts.Runtime.Reporting != nil || personal != nil {
			verify := func(ctx context.Context, entry svcauth.WorkspaceResourceDefault) error {
				target, err := identity.ParseResourceURI(entry.TargetURI)
				if err != nil {
					return err
				}
				if target.Kind == "report" && opts.Runtime.Reporting != nil {
					return opts.Runtime.Reporting.ValidatePersonalDefault(ctx, entry)
				}
				if personal == nil {
					return identity.ErrResourceDenied
				}
				return personal.ValidatePersonalDefault(ctx, entry)
			}
			if err := opts.AuthRuntime.SetWorkspaceDefaultVerifier(verify); err != nil {
				return nil, err
			}
		}
		if err := tool.AddInternalService(opts.Runtime.Registry, workspaceTools); err != nil {
			return nil, err
		}
	}
	metadataHandler := svcworkspace.NewMetadataHandler(opts.Runtime.Defaults, opts.Runtime.Store, metadataVersion)
	metadataHandler.SetLayoutDefault(opts.LayoutDefault)
	metadataHandler.SetStarterTaskSources(opts.Runtime.PrimitiveProviders, opts.AuthRuntime.StarterTaskPreferences)
	metadataHandler.SetLayoutDecorator(opts.LayoutDecorator)
	captured := opts.NativeLayoutSource
	if captured == nil {
		captured = opts.Runtime.NativeLayoutSource
	}
	if captured == nil {
		root := workspace.Root()
		if opts.Runtime.Store != nil {
			root = opts.Runtime.Store.Root()
		}
		var err error
		captured, err = resourcesvc.CaptureNativeLayoutSource(ctx, root, opts.LayoutDefault)
		if err != nil {
			return nil, err
		}
	}
	layoutDefault := opts.LayoutDefault
	if captured != nil {
		if err := metadataHandler.SetCapturedLayout(captured.Root, captured.Source, captured.Raw, captured.Check); err != nil {
			return nil, err
		}
		layoutDefault = captured.Raw
	}
	menuReader := opts.MenuReader
	if menuReader == nil && captured != nil {
		var err error
		menuReader, err = svcworkspace.ApplicationMenuReader(opts.Runtime.PrimitiveProviders, captured.Raw)
		if err != nil {
			return nil, err
		}
	}
	defaultManagedNavigation := menuReader == nil && opts.Runtime.NativeLayoutSource != nil && opts.NativeLayoutSource == nil
	if defaultManagedNavigation {
		menuReader = svcworkspace.NewGatewayLayoutMenuReader(opts.Runtime.PrimitiveProviders, []svcworkspace.GatewayMenuSource{{Resource: identity.ResourceRef{URI: "navigation://workspace/layout"}, ProviderIdentity: resourcesvc.InternalProviderIdentity}})
	}
	metadataHandler.SetLayoutMenuReader(menuReader)
	var browserRegistry *browsermcp.Registry
	if opts.Runtime.MCPManager != nil {
		browserRegistry = browsermcp.New(opts.Runtime.MCPManager.BrowserDescriptors, opts.Runtime.MCPManager.BrowserDescriptor)
		metadataHandler.SetBrowserMCPLoader(browserRegistry.Descriptors)
	}
	metadataHandler.SetToolDefinitionsLoader(func(ctx context.Context) ([]svcworkspace.ToolDefinition, error) {
		defs, err := opts.Client.ListToolDefinitions(ctx)
		if err != nil {
			return nil, err
		}
		result := make([]svcworkspace.ToolDefinition, 0, len(defs))
		for _, definition := range defs {
			result = append(result, svcworkspace.ToolDefinition{Name: definition.Name, Description: definition.Description, Parameters: definition.Parameters, Required: definition.Required, OutputSchema: definition.OutputSchema, Cacheable: definition.Cacheable})
		}
		return result, nil
	})
	windowloader.ConfigureRemoteWindowProvider(opts.Runtime.Registry, layoutDefault)
	windowloader.ConfigureRemoteWindowAuthorization(metadataHandler.AuthorizeRemoteWindow)
	metadataHandler.SetReportingCapabilityEnabled(opts.Runtime.Reporting != nil)
	var permittedRuntime *permittedview.Runtime
	if opts.Runtime.PermittedResolver != nil {
		permittedRuntime = permittedview.NewRuntime(opts.Runtime.PermittedResolver)
	}
	metadataHandler.SetAuthorizationRuntimes(opts.Runtime.AuthorizationPolicy, permittedRuntime)
	metadataHandler.SetLayoutPresentationResolver(opts.Runtime.PresentationResolver())
	if opts.Runtime.UIBridge != nil {
		var windows svcworkspace.WindowResourceCatalog = opts.Runtime.UIBridge
		if defaultManagedNavigation && opts.Runtime.PrimitiveWindows != nil {
			windows = svcworkspace.ScopedLayoutWindowCatalog(windows, opts.Runtime.PrimitiveWindows, []resourcesvc.Connection{{Name: "internal", ProviderIdentity: resourcesvc.InternalProviderIdentity}})
		}
		metadataHandler.SetWindowResourceCatalog(windows)
	}
	fileBrowserHandler := svcworkspace.NewFileBrowserHandler()
	a2aSvc := svca2a.New(opts.Runtime.Agent, opts.AgentFinder)
	a2aHandler := svca2a.NewHandler(a2aSvc)

	handlerOpts := []sdk.HandlerOption{
		sdk.WithMetadataHandler(metadataHandler),
		sdk.WithBrowserMCP(browserRegistry),
		sdk.WithFileBrowser(fileBrowserHandler),
		sdk.WithA2AHandler(a2aHandler),
		sdk.WithAGUIDemoBackends(opts.AGUIDemoBackends...),
	}
	if opts.PublishedWindowBindings != nil {
		if opts.Runtime.UIBridge != nil {
			opts.Runtime.UIBridge.SetPublishedWindowReader(opts.PublishedWindowBindings)
		}
		handlerOpts = append(handlerOpts, sdk.WithPublishedWindowBindings(opts.PublishedWindowBindings))
	}
	if opts.MCPUIResourceContextBinder != nil {
		handlerOpts = append(handlerOpts, sdk.WithMCPUIResourceContextBinder(opts.MCPUIResourceContextBinder))
	}
	if opts.MCPUIResourceReader != nil {
		handlerOpts = append(handlerOpts, sdk.WithMCPUIResourceReader(opts.MCPUIResourceReader))
	}
	// Callback dispatcher — mounted only when the runtime built one
	// (requires a tool registry; see executor builder). When auth is
	// enabled on opts.AuthRuntime, svcauth.Protect wraps the entire API
	// mux and rejects unauthenticated /v1/ requests with 401 before they
	// reach this handler. No additional auth guarding is needed here.
	if opts.Runtime != nil && opts.Runtime.CallbackDispatch != nil {
		handlerOpts = append(handlerOpts, sdk.WithCallbackDispatchHandler(
			callbackhttp.NewHandler(opts.Runtime.CallbackDispatch),
		))
	}
	if opts.UIBridgeHandler != nil {
		handlerOpts = append(handlerOpts, sdk.WithUIBridgeHandler(opts.UIBridgeHandler))
	}
	if opts.Runtime.Native != nil && opts.Runtime.Conversation != nil {
		auditService := audit.New(audit.NativeReader{Invoker: opts.Runtime.Native}, opts.ConversationAudit, opts.Runtime.Conversation.GetPayload)
		handlerOpts = append(handlerOpts, sdk.WithConversationAuditHandler(audithttp.New(auditService)))
	}
	if opts.Runtime != nil && opts.Runtime.Defaults != nil &&
		opts.Runtime.Defaults.Reporting.BrowserRunPersistenceEnabled() && opts.Runtime.ReportRuns != nil {
		handlerOpts = append(handlerOpts, sdk.WithReportRunHandler(reportingrunhttp.New(
			opts.Runtime.ReportRuns,
			opts.Runtime.Conversation,
			opts.Runtime.Defaults.Reporting.ConversationAdoptionEnabled(),
		)))
	}
	if opts.SchedulerService != nil && opts.SchedulerOptions != nil && (opts.SchedulerOptions.EnableAPI || opts.SchedulerOptions.EnableWatchdog) {
		handlerOpts = append(handlerOpts, sdk.WithScheduler(opts.SchedulerService, svcscheduler.NewHandler(opts.SchedulerService), opts.SchedulerOptions))
	}
	sdkHandler, err := sdk.NewHandlerWithContext(ctx, opts.Client, handlerOpts...)
	if err != nil {
		return nil, err
	}
	// StartServers returns a *Group that is tied to ctx; when ctx is
	// cancelled the group shuts every per-agent HTTP server down with a
	// bounded deadline. The return value is intentionally discarded here —
	// lifecycle is ctx-driven, not handler-driven.
	_ = svca2a.StartServers(ctx, &svca2a.ServerConfig{
		AgentService:  opts.Runtime.Agent,
		AgentFinder:   opts.AgentFinder,
		AgentIDs:      append([]string(nil), opts.AgentIDs...),
		JWTService:    opts.AuthRuntime.JWTService(),
		TokenProvider: opts.Runtime.TokenProvider,
	})
	var gatewayWarmup warmPrimitiveCatalog
	if opts.Runtime.PrimitiveProviders != nil {
		gatewayWarmup = opts.Runtime.PrimitiveProviders
	}
	sdkHandler = withAuthenticatedToolCatalogWarmup(ctx, sdkHandler, opts.Runtime.Registry, opts.Runtime.MCPManager, opts.ToolCatalogWarmup, gatewayWarmup)
	return svcauth.WithAuthExtensions(sdkHandler, opts.AuthRuntime), nil
}

func NewExposedMCPServer(ctx context.Context, rt *executor.Runtime, cfg *mcpexpose.ServerConfig, authRuntime *svcauth.Runtime) (*http.Server, error) {
	if cfg == nil {
		return nil, fmt.Errorf("MCP server config required")
	}
	var server *http.Server
	if rt.LocalPrimitiveProvider != nil && len(cfg.ToolPatterns()) == 0 && len(cfg.SkillItems) == 0 {
		server = &http.Server{Addr: cfg.ListenAddr(), Handler: http.NotFoundHandler()}
	} else {
		var err error
		server, err = mcpexpose.NewHTTPServer(ctx, &runtimeExecutorAdapter{rt: rt, skillItems: cfg.SkillItems}, cfg)
		if err != nil {
			return nil, err
		}
	}
	server.Handler = svcauth.WithAuthProtection(server.Handler, authRuntime)
	if rt.LocalPrimitiveProvider != nil {
		local, err := resourcesvc.NewMCPHandler(rt.LocalPrimitiveProvider, func(next http.Handler) http.Handler { return svcauth.WithAuthProtection(next, authRuntime) })
		if err != nil {
			return nil, err
		}
		mux := http.NewServeMux()
		mux.Handle("/primitives/", http.StripPrefix("/primitives", local))
		mux.Handle("/", server.Handler)
		server.Handler = mux
	}
	// Bound header read and idle keep-alive so slow / abandoned connections
	// cannot accumulate goroutines. Body read/write deadlines stay zero
	// because MCP streamable handlers are long-lived by design.
	if server.ReadHeaderTimeout == 0 {
		server.ReadHeaderTimeout = 30 * time.Second
	}
	if server.IdleTimeout == 0 {
		server.IdleTimeout = 120 * time.Second
	}
	return server, nil
}

func DiscoverWorkspaceAgentIDs(workspaceRoot string) []string {
	root := filepath.Join(strings.TrimSpace(workspaceRoot), "agents")
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	seen := map[string]struct{}{}
	var ids []string
	for _, entry := range entries {
		name := strings.TrimSpace(entry.Name())
		if name == "" {
			continue
		}
		if entry.IsDir() {
			if _, ok := seen[name]; ok {
				continue
			}
			seen[name] = struct{}{}
			ids = append(ids, name)
			continue
		}
		if filepath.Ext(name) != ".yaml" {
			continue
		}
		id := strings.TrimSuffix(name, filepath.Ext(name))
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids
}

type runtimeExecutorAdapter struct {
	rt         *executor.Runtime
	skillItems []string
}

type registryLLMCore struct {
	reg tool.Registry
}

func (a *runtimeExecutorAdapter) LLMCore() mcpexpose.LLMCore {
	return &registryLLMCore{reg: a.rt.Registry}
}

func (a *runtimeExecutorAdapter) ExecuteTool(ctx context.Context, name string, args map[string]interface{}, _ int) (interface{}, error) {
	return a.rt.Registry.Execute(ctx, name, args)
}

func (a *runtimeExecutorAdapter) ListResources(ctx context.Context) ([]mcpschema.Resource, error) {
	return uiresource.ListWorkspaceResources(ctx)
}

func (a *runtimeExecutorAdapter) ReadResource(ctx context.Context, uri string) (*mcpschema.ReadResourceResult, error) {
	if strings.HasPrefix(uri, "skill://") {
		skills, err := a.localSkills(ctx)
		if err != nil {
			return nil, err
		}
		for _, s := range skills {
			if s.Contains(uri) {
				result, jerr := s.ReadResource(ctx, &mcpschema.ReadResourceRequest{Params: mcpschema.ReadResourceRequestParams{Uri: uri}})
				if jerr != nil {
					return nil, jerr
				}
				return result, nil
			}
		}
		return nil, fmt.Errorf("skill unavailable")
	}
	return uiresource.ReadWorkspaceResource(ctx, uri)
}

func (r *registryLLMCore) ToolDefinitions() []llm.ToolDefinition {
	return r.reg.Definitions()
}

func (r *registryLLMCore) ToolDefinitionsWithContext(ctx context.Context) []llm.ToolDefinition {
	if lister, ok := r.reg.(tool.ContextDefinitionLister); ok {
		return lister.DefinitionsWithContext(ctx)
	}
	return r.reg.Definitions()
}
