package executor_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/viant/agently-core/app/executor"
	iauth "github.com/viant/agently-core/internal/auth"
	"github.com/viant/agently-core/internal/store/workspaceresource"
	agentmodel "github.com/viant/agently-core/protocol/agent"
	primitive "github.com/viant/agently-core/protocol/primitive"
	identity "github.com/viant/agently-core/protocol/resource"
	users "github.com/viant/agently-core/protocol/resource/user"
	resources "github.com/viant/agently-core/service/resource"
	skillservice "github.com/viant/agently-core/service/skill"
	"github.com/viant/agently-core/workspace"
)

func TestPersonalDefinitionsThroughMCPAndDatlyAfterRestart(t *testing.T) {
	root := t.TempDir()
	for _, setting := range []string{"AGENTLY_DB_DSN", "AGENTLY_DB_PATH", "AGENTLY_DB_DRIVER", "AGENTLY_RUNTIME_ROOT", "AGENTLY_STATE_PATH"} {
		t.Setenv(setting, "")
	}
	previous := workspace.Root()
	workspace.SetRoot(root)
	t.Cleanup(func() { workspace.SetRoot(previous) })
	principal := func(user string) context.Context {
		ctx := iauth.WithUserInfo(context.Background(), &iauth.UserInfo{Subject: user + "@example.test"})
		return iauth.WithProvider(iauth.WithCanonicalUserID(ctx, user), "verified-workspace")
	}
	alice, bob := principal("alice"), principal("bob")

	skill, err := json.Marshal(resources.NativeSkillDefinition{
		Document: []byte("---\nname: review\ndescription: Review a sample document.\n---\nReview the sample."),
		Files:    map[string][]byte{"references/checklist.md": []byte("Check the example.")},
	})
	require.NoError(t, err)
	cases := []struct {
		kind string
		raw  json.RawMessage
	}{
		{"playbook", json.RawMessage(`{"id":"review","description":"Review a sample document"}`)},
		{"skill", skill},
		{"workflow", json.RawMessage(`{"schemaVersion":1,"start":"finish","tasks":{"complete":{"kind":"terminal"}},"steps":{"finish":{"task":"complete"}}}`)},
	}

	build := func() *executor.Runtime {
		rt, err := executor.NewBuilder().WithAgentFinder(stubAgentFinder{}).WithModelFinder(stubModelFinder{}).Build(alice)
		require.NoError(t, err)
		return rt
	}
	rt := build()
	t.Cleanup(func() { require.NoError(t, rt.Close(context.Background())) })
	writer, err := resources.NewAuthoring(rt.PrimitiveProviders, "workspace-users")
	require.NoError(t, err)
	read := func(ctx context.Context, uri identity.ResourceURI) (*resources.Result[json.RawMessage], error) {
		conn, err := rt.PrimitiveProviders.ConnectionForResource(ctx, uri, "workspace-users")
		if err != nil {
			return nil, err
		}
		return resources.Get[json.RawMessage](ctx, rt.PrimitiveProviders, conn, identity.ResourceRef{URI: uri.String()}, nil)
	}

	for _, fixture := range cases {
		uri, err := users.NewURI(fixture.kind, "alice", "review")
		require.NoError(t, err)
		input := primitive.CreateResourceInput{URI: uri.String(), FormatVersion: 1,
			Title: "Review", Definition: fixture.raw, IdempotencyKey: "create"}
		created, err := writer.CreateResource(alice, input)
		require.NoError(t, err, fixture.kind)
		require.EqualValues(t, 1, created.DraftRevision)
		replay, err := writer.CreateResource(alice, input)
		require.NoError(t, err)
		require.True(t, replay.Replay)
		_, err = read(bob, uri)
		require.Error(t, err)
		bobURI, err := users.NewURI(fixture.kind, "bob", "review")
		require.NoError(t, err)
		input.URI = bobURI.String()
		_, err = writer.CreateResource(bob, input)
		require.NoError(t, err)
		page, err := resources.ListPage[json.RawMessage](alice, rt.PrimitiveProviders, fixture.kind,
			resources.CatalogQuery{Namespace: "users", Limit: 1})
		require.NoError(t, err)
		require.Len(t, page.Items, 1)
		require.Equal(t, uri.String(), page.Items[0].Resource.URI)
		require.True(t, page.Complete)

		title := "Updated review"
		update := primitive.UpdateDraftInput{Title: &title, ExpectedDraftRevision: 1, FormatVersion: 1, Definition: fixture.raw}
		revised, err := writer.UpdateDraft(alice, uri.String(), update)
		require.NoError(t, err)
		require.EqualValues(t, 2, revised.DraftRevision)
		_, err = writer.UpdateDraft(alice, uri.String(), update)
		require.ErrorContains(t, err, "409", "the original revision is now stale")
	}
	require.FileExists(t, filepath.Join(root, "db", "agently-core.db"))
	require.NoError(t, rt.Close(context.Background()))
	rt = build()

	actor, err := rt.PrimitiveProviders.Actor(alice)
	require.NoError(t, err)
	scope := workspaceresource.Key(root, actor.Issuer, actor.TenantID, actor.AccountID, "verified-workspace", "alice")
	store, err := workspaceresource.New(alice, rt.Native)
	require.NoError(t, err)
	for _, fixture := range cases {
		uri, err := users.NewURI(fixture.kind, "alice", "review")
		require.NoError(t, err)
		current, err := read(alice, uri)
		require.NoError(t, err)
		require.JSONEq(t, string(fixture.raw), string(current.Definition))
		previous, err := store.Get(alice, scope, fixture.kind, workspaceresource.Key(uri.String()), 1, "")
		require.NoError(t, err)
		require.NotNil(t, previous)
		require.Equal(t, "Review", previous.Title)
		require.JSONEq(t, string(fixture.raw), string(previous.Data))
	}
	playbook, err := resources.NewPlaybookReader(rt.PrimitiveProviders).Load(alice, "playbook://users/alice/review")
	require.NoError(t, err)
	require.Equal(t, "review", playbook.ID)
	skillContext := skillservice.WithRuntimeState(alice, rt.Skills, &agentmodel.Agent{Skills: []string{"*"}}, nil)
	raw, err := rt.Registry.Execute(skillContext, "llm/skills:get", map[string]any{
		"uri": "skill://users/alice/review", "path": "references/checklist.md",
	})
	require.NoError(t, err)
	var file skillservice.GetOutput
	require.NoError(t, json.Unmarshal([]byte(raw), &file))
	require.Equal(t, "Check the example.", file.Body)

	workflowURI, err := users.NewURI("workflow", "alice", "review")
	require.NoError(t, err)
	authoring, err := resources.NewAuthoring(rt.PrimitiveProviders, "workspace-users")
	require.NoError(t, err)
	_, err = authoring.ArchiveResource(alice, workflowURI.String(), primitive.ArchiveResourceInput{ExpectedHeadRevision: 2, IdempotencyKey: "archive"})
	require.NoError(t, err)
	_, err = read(alice, workflowURI)
	require.Error(t, err)
}
