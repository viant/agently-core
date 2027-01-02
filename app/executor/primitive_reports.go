package executor

import (
	"context"
	"encoding/json"
	"github.com/viant/agently-core/internal/store/workspaceresource"
	mcpcfg "github.com/viant/agently-core/protocol/mcp/config"
	provider "github.com/viant/agently-core/service/resource/provider"
	userprovider "github.com/viant/agently-core/service/resource/provider/user"
	"github.com/viant/agently-core/workspace"
	primitive "github.com/viant/forge/backend/provider/contract"
	mcp "github.com/viant/mcp"
	mcpclient "github.com/viant/mcp/client"

	identity "github.com/viant/agently-core/protocol/resource"
	reporting "github.com/viant/agently-core/service/reporting"
	reportcatalog "github.com/viant/agently-core/service/reporting/catalog"
	resources "github.com/viant/agently-core/service/resource"
)

const userReportsProviderIdentity = "workspace-users"

// Report delivery is assembled independently of local report storage. The
// gateway retains the provider's original pin; managing MCP owns dataset ACLs.
func (b *Builder) configurePrimitiveReports(ctx context.Context, out *Runtime) error {
	if out.Reporting == nil || out.PrimitiveProviders == nil {
		return nil
	}
	// Explicit service delivery remains caller-owned unless canonical report
	// resources were also supplied to the Builder.
	if b.reportingService != nil && b.reportCatalog == nil {
		return nil
	}
	// A custom legacy catalog has no trusted inventory contract. Preserve its
	// reader and executor; gateway presence alone says nothing about reports.
	if b.reportCatalog != nil {
		if _, known := b.reportCatalog.(*reportcatalog.ReportCatalogService); !known || b.reportResourceResolver == nil {
			return nil
		}
	}
	out.Reporting.SetResourceDatasetExecutor(reporting.NewResourceDatasetExecutorWithProvider(out.Registry, out.Reporting.AuthorizeResourceDataset, out.providerReportDatasource, out.ComponentDispatcher))
	catalog := &resources.ReportGatewayCatalog{Gateway: out.PrimitiveProviders, BeginMetadataRead: out.DatasourceReadSequence, Capabilities: func(ctx context.Context, actor identity.VerifiedActor, _ reportcatalog.ReportCatalogCandidate, pin identity.ResolvedResource) (reportcatalog.ReportCapabilities, error) {
		result := reportcatalog.ReportCapabilities{}
		for _, check := range []struct {
			operation string
			allowed   *bool
		}{{"report.retrieve", &result.Open}, {"report.execute", &result.Run}, {"report.export", &result.Export}} {

			*check.allowed = true
		}
		if pin.ProviderIdentity == userReportsProviderIdentity {
			uri, err := identity.ParseResourceURI(pin.URI)
			if err != nil {
				return result, err
			}
			if err = userprovider.Authorize(ctx, actor, uri, "resource.update"); err != nil {
				return result, err
			}
			// The same user provider owns create/update/archive. These flags
			// describe its existing operations; they do not authorize writes.
			result.Edit, result.Duplicate, result.Rename, result.Delete = true, true, true, true
		}
		return result, nil
	}}

	if b.reportResourceService == nil {
		if err := b.configureUserReports(ctx, out, catalog); err != nil {
			return err
		}
	}
	if b.reportCatalog != nil && out.LocalPrimitiveProvider == nil {
		local, ok := b.reportCatalog.(*reportcatalog.ReportCatalogService)
		if !ok || b.reportResourceResolver == nil {
			return nil
		}
		owner := &primitiveReportLocalReader{local: local, resolve: b.reportResourceResolver}
		combined := &primitiveReportLocalCatalog{local: local, remote: catalog, owner: owner}
		out.Reporting.SetReportCatalog(combined)
		out.UIBridge.ConfigureReportCatalog(combined)
		out.Reporting.SetResourceReaderFactory(func(ctx context.Context, operation string) (reporting.ResourceReader, error) {
			remote, err := catalog.Reader(ctx, operation)
			if err != nil {
				return nil, err
			}
			provider, ok := remote.(reporting.ProviderResourceReader)
			if !ok {
				return nil, identity.ErrResourceDenied
			}
			return &primitiveReportLocalReader{local: local, resolve: b.reportResourceResolver, remote: provider, operation: operation}, nil
		})
		return nil
	}
	out.Reporting.SetReportCatalog(catalog)
	out.UIBridge.ConfigureReportCatalog(catalog)
	out.Reporting.SetResourceReaderFactory(catalog.Reader)
	return nil
}

// configureUserReports registers an owning source through the same in-memory
// MCP protocol as workspace YAML. The reporting consumer receives only its
// generic gateway authoring facade; it never gets a direct store write path.
func (b *Builder) configureUserReports(ctx context.Context, out *Runtime, catalog *resources.ReportGatewayCatalog) error {
	const name = userReportsProviderIdentity
	source, err := userprovider.NewReports(out.Reporting.Store(), name, out.Reporting.ResourceReaderFor)
	if err != nil {
		return err
	}
	catalog.PreparePage = source.PrepareCatalogPage
	source.SetDefinitionValidator(out.Reporting.ValidateDefinition)
	if err := registerUserPrimitiveProvider(ctx, out, source); err != nil {
		return err
	}
	writer, err := resources.NewAuthoring(out.PrimitiveProviders, name)
	if err != nil {
		return err
	}
	out.Reporting.SetReportResourceService(writer)
	return nil
}

func registerUserPrimitiveProvider(ctx context.Context, out *Runtime, reports *userprovider.Reports) error {
	const name = userReportsProviderIdentity
	var catalog provider.LocalCatalog = reports
	var authoring primitive.ResourceAuthoring = reports
	validators := map[string]provider.LocalResourceValidator{}
	if reports != nil {
		validators["report"] = resources.ValidateReportEnvelope
	}
	if out.Native != nil {
		definitions := map[string]provider.LocalResourceValidator{
			"playbook":             resources.ValidateIntentDefinition,
			"skill":                resources.ValidateNativeSkillDefinition,
			primitive.WorkflowKind: validateWorkspaceWorkflow,
		}
		store, err := workspaceresource.New(ctx, out.Native)
		if err != nil {
			return err
		}
		source := userprovider.NewResources(reports, store, name, workspace.Root(), out.PrimitiveProviders.Actor, definitions)
		source.SetGateway(out.PrimitiveProviders)
		out.PersonalResources = source
		catalog, authoring = source, source
		for kind, validate := range definitions {
			validators[kind] = validate
		}
	}
	local, err := provider.NewLocalProvider(provider.LocalConfig{
		ProviderIdentity: name, Actor: out.PrimitiveProviders.Actor, Verify: out.PrimitiveProviders.Verify,
		Catalog: catalog, Authoring: authoring, Authorize: userprovider.Authorize,
		Validators: validators,
	})
	if err != nil {
		return err
	}
	return out.MCPManager.RegisterLocal(context.Background(), name, &mcpcfg.MCPClient{
		ClientOptions: &mcp.ClientOptions{}, PrimitiveProviderIdentity: name, PrimitiveNamespaces: []string{"users"},
	}, func(context.Context) (mcpclient.Interface, error) { return provider.NewLocalMCPClient(local) })
}

// Core checks the workflow draft carrier. The workflow producer validates the
// graph when publishing or admitting it for execution.
func validateWorkspaceWorkflow(version int64, raw json.RawMessage) error {
	var draft struct {
		SchemaVersion int64                      `json:"schemaVersion"`
		Start         string                     `json:"start"`
		Tasks         map[string]json.RawMessage `json:"tasks"`
		Steps         map[string]json.RawMessage `json:"steps"`
	}
	if version != 1 || json.Unmarshal(raw, &draft) != nil || draft.SchemaVersion != version ||
		draft.Start == "" || len(draft.Tasks) == 0 || len(draft.Steps) == 0 {
		return identity.ErrResource
	}
	return nil
}
