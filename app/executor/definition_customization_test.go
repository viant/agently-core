package executor_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/viant/agently-core/app/executor"
	iauth "github.com/viant/agently-core/internal/auth"
	agentmodel "github.com/viant/agently-core/protocol/agent"
	primitive "github.com/viant/agently-core/protocol/primitive"
	identity "github.com/viant/agently-core/protocol/resource"
	"github.com/viant/agently-core/protocol/tool"
	"github.com/viant/agently-core/service/auth"
	resources "github.com/viant/agently-core/service/resource"
	"github.com/viant/agently-core/service/resource/provider/user"
	skillservice "github.com/viant/agently-core/service/skill"
	"github.com/viant/agently-core/workspace"
)

type definitionPublisher struct {
	definitions map[string]json.RawMessage
	reads       int
	denied      bool
}

func (p *definitionPublisher) AdmissionKey(ctx context.Context) (string, error) {
	if p.denied || iauth.CanonicalUserID(ctx) != "alice" {
		return "", identity.ErrResourceDenied
	}
	return "test-session", nil
}
func (p *definitionPublisher) Namespaces(ctx context.Context) ([]primitive.NamespaceCapabilities, error) {
	var kinds []primitive.KindSupport
	for kind := range p.definitions {
		kinds = append(kinds, primitive.KindSupport{Kind: kind, Operations: []string{"get", "list"}})
	}
	return []primitive.NamespaceCapabilities{{ProviderIdentity: "publisher", Namespace: "example", Kinds: kinds}}, nil
}
func (p *definitionPublisher) List(context.Context, string, string) ([]primitive.ResourceState, error) {
	return nil, identity.ErrResourceDenied // exact operations must never enumerate the catalog
}
func (p *definitionPublisher) CurrentHash(ctx context.Context, value string) (string, error) {
	if _, err := p.AdmissionKey(ctx); err != nil {
		return "", err
	}
	uri, err := identity.ParseResourceURI(value)
	if err != nil || uri.Name != "review" || p.definitions[uri.Kind] == nil {
		return "", identity.ErrResourceDenied
	}
	return identity.ContentFingerprint(p.definitions[uri.Kind]), nil
}
func (p *definitionPublisher) Get(ctx context.Context, value string) (*primitive.ResourceState, error) {
	hash, err := p.CurrentHash(ctx, value)
	if err != nil {
		return nil, err
	}
	p.reads++
	uri, _ := identity.ParseResourceURI(value)
	return &primitive.ResourceState{URI: value, Kind: uri.Kind, Namespace: uri.Namespace, Name: uri.Name, Title: "Published", FormatVersion: 1, ContentFingerprint: hash, DefinitionBytes: p.definitions[uri.Kind]}, nil
}

func TestWorkspaceDefinitionCustomization(t *testing.T) {
	for _, setting := range []string{"AGENTLY_DB_DSN", "AGENTLY_DB_PATH", "AGENTLY_DB_DRIVER", "AGENTLY_RUNTIME_ROOT", "AGENTLY_STATE_PATH"} {
		t.Setenv(setting, "")
	}
	old := workspace.Root()
	root := t.TempDir()
	workspace.SetRoot(root)
	t.Cleanup(func() { workspace.SetRoot(old) })
	principal := func(id string) context.Context {
		ctx := iauth.WithUserInfo(context.Background(), &iauth.UserInfo{Subject: id + "@example.test"})
		return iauth.WithProvider(iauth.WithCanonicalUserID(ctx, id), "verified-workspace")
	}
	alice, bob := principal("alice"), principal("bob")
	publisher := &definitionPublisher{definitions: map[string]json.RawMessage{
		"playbook": json.RawMessage(`{"schemaVersion":1,"profile":{"id":"review","instructions":"Original"}}`),
		"skill":    json.RawMessage(`{"schemaVersion":1,"document":"---\nname: review\ndescription: Review a sample document.\n---\nOriginal","files":{"references/checklist.md":"Check it."}}`),
		"workflow": json.RawMessage(`{"schemaVersion":1,"start":"finish","tasks":{"done":{"kind":"terminal"}},"steps":{"finish":{"task":"done"}}}`),
	}}
	require.NoError(t, os.WriteFile(filepath.Join(root, "config.yaml"), []byte("auth:\n  enabled: true\n  local:\n    enabled: true\n"), 0600))
	build := func() *executor.Runtime {
		rt, err := executor.NewBuilder().WithAgentFinder(stubAgentFinder{}).WithModelFinder(stubModelFinder{}).Build(alice)
		require.NoError(t, err)
		require.NoError(t, rt.PrimitiveProviders.RegisterPublishedMetadataSource(resources.Connection{Name: "example-studio", ProviderIdentity: "publisher"}, []string{"example"}, publisher))
		authority, err := auth.NewRuntime(t.Context(), root, rt.Native)
		require.NoError(t, err)
		require.NotNil(t, authority)
		require.NoError(t, authority.SetWorkspaceDefaultVerifier(rt.PersonalResources.ValidatePersonalDefault))
		svc := auth.NewWorkspaceTools(authority)
		svc.Definitions = &user.DefinitionTools{Resources: rt.PersonalResources, Preferences: authority.WorkspacePreferences}
		require.NoError(t, tool.AddInternalService(rt.Registry, svc))
		return rt
	}
	rt := build()
	users := auth.NewDatlyUserService(rt.Native)
	require.NoError(t, users.Upsert(alice, &auth.User{ID: "alice", Username: "alice", Email: "alice@example.test", Subject: "alice@example.test", Provider: "verified-workspace"}))
	t.Cleanup(func() { require.NoError(t, rt.Close(context.Background())) })
	call := func(args map[string]any) user.DefinitionResponse {
		t.Helper()
		raw, err := rt.Registry.Execute(alice, "my_workspace:resource", args)
		require.NoError(t, err, "%v", args["action"])
		var out user.DefinitionResponse
		require.NoError(t, json.Unmarshal([]byte(raw), &out))
		return out
	}
	copies := map[string]string{}
	for _, kind := range []string{"playbook", "skill", "workflow"} {
		uri := kind + "://example/review"
		copyArgs := map[string]any{"action": "copy", "uri": uri, "provider": "publisher", "title": "My review", "idempotencyKey": "copy-" + kind}
		before := publisher.reads
		copied := call(copyArgs)
		require.NotNil(t, copied.Resource)
		target := copied.Resource.URI
		copies[kind] = target
		require.Equal(t, before+1, publisher.reads)
		publisher.denied = true
		require.True(t, call(copyArgs).Resource.Replay)
		publisher.denied = false
		require.Equal(t, before+1, publisher.reads)
		got := call(map[string]any{"action": "get", "uri": target})
		require.JSONEq(t, string(publisher.definitions[kind]), string(got.Definition))
		require.Equal(t, uri, got.Source.URI)
		require.Equal(t, "My review", got.Title)
		_, err := rt.Registry.Execute(bob, "my_workspace:resource", map[string]any{"action": "get", "uri": target})
		require.Error(t, err)
		var edited map[string]any
		require.NoError(t, json.Unmarshal(got.Definition, &edited))
		switch kind {
		case "playbook":
			edited["profile"].(map[string]any)["instructions"] = "Edited"
		case "skill":
			edited["files"].(map[string]any)["references/checklist.md"] = "Edited"
		case "workflow":
			edited["layout"] = map[string]any{"steps": map[string]any{"finish": map[string]any{"x": 12, "y": 10}}}
		}
		edit := map[string]any{"action": "update", "uri": target, "definition": edited, "expectedRevision": 1, "idempotencyKey": "edit"}
		require.EqualValues(t, 2, call(edit).Resource.DraftRevision)
		edit["idempotencyKey"] = "stale"
		_, err = rt.Registry.Execute(alice, "my_workspace:resource", edit)
		require.Error(t, err)
		pref := auth.WorkspaceResourceDefault{SourceProvider: "publisher", SourceURI: uri, TargetURI: target}
		wrong := pref
		wrong.SourceURI = kind + "://example/other"
		_, err = rt.Registry.Execute(alice, "my_workspace:update", map[string]any{"action": "set_default", "default": wrong})
		require.Error(t, err)
		_, err = rt.Registry.Execute(alice, "my_workspace:update", map[string]any{"action": "set_default", "default": pref})
		require.NoError(t, err)
		require.Equal(t, target, call(map[string]any{"action": "resolve", "uri": uri}).Resource.URI)
		require.Equal(t, uri, call(map[string]any{"action": "get", "uri": uri}).Resource.URI)
	}
	require.NoError(t, rt.Close(context.Background()))
	require.FileExists(t, filepath.Join(root, "db", "agently-core.db"))
	rt = build()
	profile, err := resources.NewPlaybookReader(rt.PrimitiveProviders).Load(alice, copies["playbook"])
	require.NoError(t, err)
	require.Equal(t, "Edited", profile.Instructions)
	ctx := skillservice.WithRuntimeState(alice, rt.Skills, &agentmodel.Agent{Skills: []string{"*"}}, nil)
	file, err := rt.Registry.Execute(ctx, "llm/skills:get", map[string]any{"uri": copies["skill"], "path": "references/checklist.md"})
	require.NoError(t, err)
	require.Contains(t, file, "Edited")
	for kind, target := range copies {
		req := map[string]any{"action": "reset", "uri": target, "expectedRevision": 2, "idempotencyKey": "reset"}
		publisher.denied = true
		require.EqualValues(t, 3, call(req).Resource.DraftRevision)
		require.True(t, call(req).Resource.Replay)
		require.JSONEq(t, string(publisher.definitions[kind]), string(call(map[string]any{"action": "get", "uri": target}).Definition))
		req["latest"] = true
		req["expectedRevision"] = 3
		req["idempotencyKey"] = "adopt"
		_, err = rt.Registry.Execute(alice, "my_workspace:resource", req)
		require.Error(t, err)
		publisher.denied = false
		var revised map[string]any
		require.NoError(t, json.Unmarshal(publisher.definitions[kind], &revised))
		switch kind {
		case "skill":
			revised["files"] = map[string]string{"references/checklist.md": "Publisher revision two"}
		case "playbook":
			revised["profile"].(map[string]any)["instructions"] = "Publisher revision two"
		case "workflow":
			revised["layout"] = map[string]any{"steps": map[string]any{"finish": map[string]any{"x": 99, "y": 99}}}
		}
		publisher.definitions[kind], err = json.Marshal(revised)
		require.NoError(t, err)
		require.EqualValues(t, 4, call(req).Resource.DraftRevision)
		latest := call(map[string]any{"action": "get", "uri": target})
		require.JSONEq(t, string(publisher.definitions[kind]), string(latest.Definition))
		require.Equal(t, "My review", latest.Title)
		require.Equal(t, identity.ContentFingerprint(publisher.definitions[kind]), latest.Source.Fingerprint)
		require.Len(t, call(map[string]any{"action": "list", "kind": kind}).Items, 1)
		archive := map[string]any{"action": "archive", "uri": target, "expectedRevision": 4, "idempotencyKey": "archive"}
		require.EqualValues(t, 5, call(archive).Resource.DraftRevision)
		_, err = rt.Registry.Execute(alice, "my_workspace:resource", map[string]any{"action": "resolve", "uri": latest.Source.URI})
		require.Error(t, err, "an unavailable default must not silently run the original")
		_, err = rt.Registry.Execute(alice, "my_workspace:update", map[string]any{"action": "clear_default", "default": auth.WorkspaceResourceDefault{SourceProvider: "publisher", SourceURI: latest.Source.URI, TargetURI: target}})
		require.NoError(t, err)
		require.Equal(t, latest.Source.URI, call(map[string]any{"action": "resolve", "uri": latest.Source.URI}).Resource.URI)
	}

	// Model callers may send a JSON string per the generated tool schema.
	// Native object retries must reach the same writer and replay receipt.
	create := map[string]any{"action": "create", "kind": "playbook", "title": "My author", "definition": string(publisher.definitions["playbook"]), "idempotencyKey": "create-author"}
	created := call(create)
	require.NotNil(t, created.Resource)
	create["definition"] = publisher.definitions["playbook"]
	require.True(t, call(create).Resource.Replay)
	editBook := map[string]any{"action": "update", "uri": created.Resource.URI, "definition": `{"schemaVersion":1,"profile":{"id":"review","instructions":"Updated"}}`, "expectedRevision": 1, "idempotencyKey": "update-author"}
	require.EqualValues(t, 2, call(editBook).Resource.DraftRevision)
	require.JSONEq(t, editBook["definition"].(string), string(call(map[string]any{"action": "get", "uri": created.Resource.URI}).Definition))
	create["definition"] = "{"
	create["idempotencyKey"] = "invalid-json"
	_, err = rt.Registry.Execute(alice, "my_workspace:resource", create)
	require.ErrorIs(t, err, identity.ErrResource)
}
