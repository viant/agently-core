package loader

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/viant/afs"
	"github.com/viant/agently-core/protocol/agent"
	meta "github.com/viant/agently-core/workspace/service/meta"
	yml "github.com/viant/agently-core/workspace/service/meta/yml"
	"gopkg.in/yaml.v3"
)

// TestService_Load tests the agent loading functionality
func TestService_Load(t *testing.T) {
	// Set up memory file system
	ctx := context.Background()

	// Test cases
	testCases := []struct {
		name         string
		url          string
		expectedJSON string
		expectedErr  bool
	}{
		{
			name: "Valid agent",
			url:  "tester.yaml",
			expectedJSON: `{
  "id":"agent-123",
  "name":"Database tester Agent",
  "icon":"https://example.com/icon.png",
  "source":{"url":"testdata/tester.yaml"},
  "model":"o1",
  "temperature":0.7,
  "description":"An example agent for demonstration purposes.",
  "knowledge":[{"filter":{"Exclusions":null,"Inclusions":["*.md"],"MaxFileSize":0},"url":"knowledge/"}],
  "resources":[{"uri":"knowledge/","role":"user","allowSemanticMatch":true}],
  "tool":{}
}`,
		},
		{
			name: "Agent with chains",
			url:  "with_chains.yaml",
			expectedJSON: `{
			  "id":"agent-chain-demo",
			  "name":"Chain Demo",
			  "source":{"url":"testdata/with_chains.yaml"},
			  "model":"gpt-4o",
            "followUps":[
                {"on":"succeeded","target":{"agentId":"summarizer"},"mode":"sync","conversation":"link","query":{"text":"Summarize the assistant reply: {{ .Output.Content }}"},"publish":{"role":"assistant"}},
			    {"on":"failed","target":{"agentId":"notifier"},"mode":"sync","conversation":"reuse","when":{"expr":"{{ ne .Output.Content \"\" }}"},"onError":"message"}
			  ]
			}`,
		},
		{
			name: "Agent internal flag",
			url:  "internal.yaml",
			expectedJSON: `{
  "id":"internal-demo",
  "name":"Internal Demo",
  "source":{"url":"testdata/internal.yaml"},
  "internal":true,
  "model":"gpt-4o",
  "tool":{}
}`,
		},
		{
			name:        "Invalid URL",
			url:         "nonexistent.yaml",
			expectedErr: true,
		},
	}

	// Run test cases
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			service := New(WithMetaService(meta.New(afs.New(), "testdata")))
			anAgent, err := service.Load(ctx, tc.url)

			if tc.expectedErr {
				assert.NotNil(t, err)
				return
			}
			expected := &agent.Agent{}
			err = json.Unmarshal([]byte(tc.expectedJSON), expected)
			assert.NoError(t, err)
			if !assert.EqualValues(t, expected, anAgent) {
				actualJSON, err := json.Marshal(anAgent)
				fmt.Println(string(actualJSON), err)
			}
		})
	}
}

func TestService_Load_UIFlags(t *testing.T) {
	ctx := context.Background()
	service := New(WithMetaService(meta.New(afs.New(), "testdata")))

	got, err := service.Load(ctx, "flags.yaml")
	assert.NoError(t, err)

	// All three flags are provided as false in YAML and must be parsed as such
	if assert.NotNil(t, got.ShowExecutionDetails, "ShowExecutionDetails must be set") {
		assert.False(t, *got.ShowExecutionDetails, "ShowExecutionDetails should be false")
	}
	if assert.NotNil(t, got.ShowToolFeed, "ShowToolFeed must be set") {
		assert.False(t, *got.ShowToolFeed, "ShowToolFeed should be false")
	}
	if assert.NotNil(t, got.AutoSummarize, "AutoSummarize must be set") {
		assert.False(t, *got.AutoSummarize, "AutoSummarize should be false")
	}
}

func TestService_Load_ToolExposure(t *testing.T) {
	ctx := context.Background()
	service := New(WithMetaService(meta.New(afs.New(), "testdata")))

	// Minimal, focused assertions: exposure must be set consistently
	t.Run("tool.callExposure alias is parsed", func(t *testing.T) {
		got, err := service.Load(ctx, "tool_callExposure.yaml")
		assert.NoError(t, err)
		if assert.NotNil(t, got) && assert.NotNil(t, got.Tool) {
			assert.EqualValues(t, agent.ToolCallExposure("conversation"), got.ToolCallExposure)
			assert.EqualValues(t, agent.ToolCallExposure("conversation"), got.Tool.CallExposure)
		}
	})

	t.Run("new tool block with toolCallExposure", func(t *testing.T) {
		got, err := service.Load(ctx, "tool_new.yaml")
		assert.NoError(t, err)
		if assert.NotNil(t, got) && assert.NotNil(t, got.Tool) {
			assert.EqualValues(t, agent.ToolCallExposure("conversation"), got.ToolCallExposure)
			assert.EqualValues(t, agent.ToolCallExposure("conversation"), got.Tool.CallExposure)
		}
	})

	t.Run("tool.callexposure (lowercase) is parsed", func(t *testing.T) {
		got, err := service.Load(ctx, "tool_callexposure.yaml")
		assert.NoError(t, err)
		if assert.NotNil(t, got) && assert.NotNil(t, got.Tool) {
			assert.EqualValues(t, agent.ToolCallExposure("conversation"), got.ToolCallExposure)
			assert.EqualValues(t, agent.ToolCallExposure("conversation"), got.Tool.CallExposure)
		}
	})

	t.Run("top-level toolCallExposure mirrors into tool block", func(t *testing.T) {
		got, err := service.Load(ctx, "tool_top.yaml")
		assert.NoError(t, err)
		if assert.NotNil(t, got) && assert.NotNil(t, got.Tool) {
			assert.EqualValues(t, agent.ToolCallExposure("conversation"), got.ToolCallExposure)
			assert.EqualValues(t, agent.ToolCallExposure("conversation"), got.Tool.CallExposure)
		}
	})

	t.Run("tool.allowOverflowHelpers is parsed", func(t *testing.T) {
		got, err := service.Load(ctx, "tool_overflow_helpers.yaml")
		assert.NoError(t, err)
		if assert.NotNil(t, got) && assert.NotNil(t, got.Tool) {
			if assert.NotNil(t, got.Tool.AllowOverflowHelpers) {
				assert.False(t, *got.Tool.AllowOverflowHelpers)
			}
			assert.False(t, got.Tool.OverflowHelpersAllowed())
		}
	})
}

func TestService_Load_ToolBundles(t *testing.T) {
	ctx := context.Background()
	service := New(WithMetaService(meta.New(afs.New(), "testdata")))

	testCases := []struct {
		name            string
		url             string
		expectedBundles []string
		expectedExpo    agent.ToolCallExposure
	}{
		{
			name:            "tool.bundles are parsed from mapping tool block",
			url:             "tool_bundles.yaml",
			expectedBundles: []string{"system/exec", "system/os"},
			expectedExpo:    agent.ToolCallExposure("conversation"),
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := service.Load(ctx, testCase.url)
			require.NoError(t, err)
			require.NotNil(t, got)

			actualBundles := []string(nil)
			if got.Tool.Bundles != nil {
				actualBundles = append([]string(nil), got.Tool.Bundles...)
			}
			assert.EqualValues(t, testCase.expectedBundles, actualBundles)
			assert.EqualValues(t, testCase.expectedExpo, got.Tool.CallExposure)
			assert.EqualValues(t, testCase.expectedExpo, got.ToolCallExposure)
		})
	}
}

func TestService_Load_ResolvesDeclaredAgentIDAcrossHyphenatedDirectory(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	agentDir := filepath.Join(root, "agents", "planner-agent")
	require.NoError(t, os.MkdirAll(agentDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(agentDir, "planner-agent.yaml"), []byte(`
id: planner_agent
name: Planner Agent
modelRef: openai_gpt-5_4
prompt:
  text: "{{ .Task.Query }}"
`), 0o644))

	service := New(WithMetaService(meta.New(afs.New(), root)))
	got, err := service.Load(ctx, "planner_agent")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "planner_agent", got.ID)
	assert.Equal(t, "Planner Agent", got.Name)
}

func TestService_Load_DottedAgentIDWithoutYamlExtension(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	agentDir := filepath.Join(root, "agents")
	require.NoError(t, os.MkdirAll(agentDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(agentDir, "polly.orchestrator.yaml"), []byte(`
id: polly.orchestrator
name: Polly
modelRef: default_reasoning
prompt:
  text: "{{ .Task.Query }}"
`), 0o644))

	service := New(WithMetaService(meta.New(afs.New(), root)))
	got, err := service.Load(ctx, "polly.orchestrator")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "polly.orchestrator", got.ID)
	assert.Equal(t, "Polly", got.Name)
}

func TestService_Load_BootstrapToolCalls(t *testing.T) {
	ctx := context.Background()
	service := New(WithMetaService(meta.New(afs.New(), "testdata")))

	got, err := service.Load(ctx, "bootstrap_tool_calls.yaml")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Len(t, got.Bootstrap.ToolCalls, 1)

	call := got.Bootstrap.ToolCalls[0]
	assert.Equal(t, "agent_directory", call.ID)
	assert.Equal(t, "llm/agents:list", call.Tool)
	assert.Equal(t, false, call.Args["includeInternal"])
	assert.Equal(t, "systemContext", call.Inject.As)
	assert.Equal(t, "agents/directory", call.Inject.Title)
	assert.Equal(t, "internal://llm/agents/list", call.Inject.SourceURI)
	assert.Contains(t, call.Inject.Header, "{{tool}}")
	if assert.NotNil(t, call.Inject.IncludeHeader) {
		assert.True(t, *call.Inject.IncludeHeader)
	}
}

func TestService_Load_Capabilities(t *testing.T) {
	ctx := context.Background()
	service := New(WithMetaService(meta.New(afs.New(), "testdata")))

	t.Run("top-level capabilities are parsed", func(t *testing.T) {
		got, err := service.Load(ctx, "capabilities_model_artifact_generation.yaml")
		require.NoError(t, err)
		require.NotNil(t, got)
		require.NotNil(t, got.Capabilities)
		assert.True(t, got.Capabilities.ModelArtifactGeneration)
	})

	t.Run("explicit opt-out survives loading", func(t *testing.T) {
		var node yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte("modelArtifactGeneration: false"), &node))
		got := &agent.Agent{}
		require.NoError(t, service.parseCapabilitiesBlock((*yml.Node)(node.Content[0]), got))
		require.False(t, got.WantsModelArtifactGeneration())
	})

	t.Run("unsupported capability keys fail fast", func(t *testing.T) {
		got, err := service.Load(ctx, "capabilities_invalid.yaml")
		require.Error(t, err)
		assert.Nil(t, got)
		assert.Contains(t, err.Error(), "unsupported capabilities key")
	})
}

func TestService_Load_InstructionPrompt(t *testing.T) {
	ctx := context.Background()
	service := New(WithMetaService(meta.New(afs.New(), "testdata")))

	got, err := service.Load(ctx, "instruction_prompt.yaml")
	require.NoError(t, err)
	require.NotNil(t, got)

	if assert.NotNil(t, got.InstructionPrompt) {
		assert.Equal(t, "Preferred instruction prompt", got.InstructionPrompt.Text)
	}
	if assert.NotNil(t, got.Instruction) {
		assert.Equal(t, "Legacy instruction alias", got.Instruction.Text)
	}
	if assert.NotNil(t, got.EffectiveInstructionPrompt()) {
		assert.Equal(t, "Preferred instruction prompt", got.EffectiveInstructionPrompt().Text)
	}
}

func TestService_Load_AsyncNarratorPrompt(t *testing.T) {
	ctx := context.Background()
	service := New(WithMetaService(meta.New(afs.New(), "testdata")))

	got, err := service.Load(ctx, "async_narrator_prompt.yaml")
	require.NoError(t, err)
	require.NotNil(t, got)

	want := "You are this agent's async narrator. Keep progress lines terse and\naudit-friendly — no filler, no emoji, no second-person."
	assert.Equal(t, want, got.AsyncNarratorPrompt)
}

func TestService_Load_InstructionAliasFallback(t *testing.T) {
	ctx := context.Background()
	service := New(WithMetaService(meta.New(afs.New(), "testdata")))

	got, err := service.Load(ctx, "instruction_alias_only.yaml")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.NotNil(t, got.Instruction)
	require.NotNil(t, got.InstructionPrompt)
	assert.Equal(t, "Use only alias", got.Instruction.Text)
	assert.Equal(t, "Use only alias", got.InstructionPrompt.Text)
	assert.Equal(t, "Use only alias", got.EffectiveInstructionPrompt().Text)
}

func TestService_Load_ToolApprovalQueueOnItemIgnored(t *testing.T) {
	// approvalQueue on agent items is no longer supported; use bundle rules instead.
	// The tool still loads; the approvalQueue key is silently ignored.
	ctx := context.Background()
	service := New(WithMetaService(meta.New(afs.New(), "testdata")))

	got, err := service.Load(ctx, "tool_approval_queue.yaml")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Len(t, got.Tool.Items, 1)
	assert.Equal(t, "mcpform", got.Tool.Items[0].Name)
	assert.Nil(t, got.Tool.Items[0].Approval)
}

func TestService_Load_StarterTasks(t *testing.T) {
	ctx := context.Background()
	service := New(WithMetaService(meta.New(afs.New(), "testdata")))

	got, err := service.Load(ctx, "starter_tasks.yaml")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Len(t, got.StarterTaskCategories, 1)
	assert.Equal(t, "build", got.StarterTaskCategories[0].ID)
	assert.Equal(t, "Build", got.StarterTaskCategories[0].Title)
	assert.Equal(t, "Create or improve something.", got.StarterTaskCategories[0].Description)
	assert.Equal(t, "rocket", got.StarterTaskCategories[0].Icon)
	require.Len(t, got.StarterTasks, 2)

	assert.Equal(t, "analyze-repo", got.StarterTasks[0].ID)
	assert.Equal(t, "build", got.StarterTasks[0].CategoryID)
	assert.Equal(t, "Analyze this repo", got.StarterTasks[0].Title)
	assert.Equal(t, "Analyze this repository.", got.StarterTasks[0].Prompt)
	assert.Equal(t, "Architecture summary and next steps.", got.StarterTasks[0].Description)
	assert.Equal(t, "tree-structure", got.StarterTasks[0].Icon)
	assert.Equal(t, []string{"repo-analysis"}, got.StarterTasks[0].CoverageEvalIDs)

	assert.Equal(t, "write-tests", got.StarterTasks[1].ID)
	assert.Equal(t, "Add missing tests", got.StarterTasks[1].Title)
	assert.Equal(t, "Add focused tests for a weakly covered area.", got.StarterTasks[1].Prompt)
	assert.Equal(t, "Targeted coverage improvements.", got.StarterTasks[1].Description)
	assert.Equal(t, "flask", got.StarterTasks[1].Icon)
	assert.Equal(t, []string{"write-tests"}, got.StarterTasks[1].CoverageEvalIDs)
}

func TestService_Load_Intake_Orchestrator(t *testing.T) {
	ctx := context.Background()
	service := New(WithMetaService(meta.New(afs.New(), "testdata")))

	got, err := service.Load(ctx, "intake_analyst.yaml")
	require.NoError(t, err)
	require.NotNil(t, got)

	cfg := got.Intake
	assert.True(t, cfg.Enabled)
	assert.Contains(t, cfg.Prompt.Text, "show the most 3 impactful deal ids in the last 2 days")
	assert.Equal(t, "haiku", cfg.Model)
	assert.Equal(t, 400, cfg.MaxTokens)
	assert.InDelta(t, 0.85, cfg.ConfidenceThreshold, 0.001)
	assert.True(t, cfg.PlannerEnabled)
	assert.Equal(t, "planner_agent", cfg.PlannerAgentID)
	assert.InDelta(t, 0.7, cfg.PlannerFallbackThreshold, 0.001)
	assert.True(t, cfg.PlannerOnValidatorFailure)
	assert.True(t, cfg.PlannerOnCreativeRequest)
	assert.Equal(t, "clarify", cfg.PlannerSecondFailurePolicy)
	assert.Equal(t, []string{"creative", "exploratory"}, cfg.PlannerTriggerPhrases)
	assert.True(t, cfg.TriggerOnTopicShift)
	assert.InDelta(t, 0.65, cfg.TopicShiftThreshold, 0.001)
	assert.Equal(t, 15, cfg.TimeoutSec)
	assert.True(t, cfg.HasScope("profile"))
	assert.True(t, cfg.HasScope("tools"))
	assert.True(t, cfg.HasScope("template"))
	assert.True(t, cfg.HasScope("title"))
	assert.False(t, cfg.HasScope("unknown"))
}

func TestService_Load_IntakePromptObject(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	agentDir := filepath.Join(root, "agents", "primary")
	require.NoError(t, os.MkdirAll(agentDir, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "intake"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(agentDir, "primary.yaml"), []byte(`
id: primary
name: Primary
modelRef: gpt-4o
intake:
  enabled: true
  prompt:
    uri: intake/intake.tmpl
  scope: [intent]
  routingGuides:
    - routing://example/records
`), 0o644))

	service := New(WithMetaService(meta.New(afs.New(), root)))
	got, err := service.Load(ctx, "primary")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "intake/intake.tmpl", got.Intake.Prompt.URI)
	assert.Empty(t, got.Intake.Prompt.Text)
	assert.Equal(t, []string{"routing://example/records"}, got.Intake.RoutingGuides)
}

func TestService_Load_IntakeActivationRules(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	agentDir := filepath.Join(root, "agents", "primary")
	require.NoError(t, os.MkdirAll(agentDir, 0o755))
	intakeDir := filepath.Join(root, "intake")
	require.NoError(t, os.MkdirAll(intakeDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(intakeDir, "activation_rules.yaml"), []byte(`
- id: open_order_windows
  match:
    patterns:
      - '^show me order\\s+(.+)$'
    extractors:
      ids:
        type: regex_all
        source: "$1"
        pattern: '\d+'
  prompting:
    suggestedProfileId: workspace_console
  action:
    tool: ui/view:open
    input:
      timeoutMs: 600000
    foreach: ids
    item:
      id: order
      parameters:
        RecordId:
          - "$item:int"
  response:
    assistantText: The requested orders are now open.
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(agentDir, "primary.yaml"), []byte(`
id: primary
name: Primary
modelRef: gpt-4o
intake:
  enabled: true
  activationRules: $import(../../intake/activation_rules.yaml)
`), 0o644))

	service := New(WithMetaService(meta.New(afs.New(), root)))
	got, err := service.Load(ctx, "primary")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Len(t, got.Intake.ActivationRules, 1)
	rule := got.Intake.ActivationRules[0]
	assert.Equal(t, "open_order_windows", rule.ID)
	assert.Equal(t, "workspace_console", rule.Prompting.SuggestedProfileID)
	assert.Equal(t, "ui/view:open", rule.Action.Tool)
	assert.Equal(t, "ids", rule.Action.Foreach)
	assert.Equal(t, "The requested orders are now open.", rule.Response.AssistantText)
	require.Contains(t, rule.Match.Extractors, "ids")
	assert.Equal(t, "regex_all", rule.Match.Extractors["ids"].Type)
}

func TestService_Load_Intake_Worker(t *testing.T) {
	ctx := context.Background()
	service := New(WithMetaService(meta.New(afs.New(), "testdata")))

	got, err := service.Load(ctx, "intake_worker.yaml")
	require.NoError(t, err)
	require.NotNil(t, got)

	cfg := got.Intake
	assert.True(t, cfg.Enabled)
	assert.Equal(t, "haiku", cfg.Model)
	assert.Equal(t, 200, cfg.MaxTokens)
	assert.True(t, cfg.HasScope("title"))
	assert.True(t, cfg.HasScope("context"))
	assert.True(t, cfg.HasScope("entities"))
	assert.True(t, cfg.HasScope("intent"))
	assert.False(t, cfg.HasScope("profile"))
	assert.False(t, cfg.HasScope("tools"))
}

func TestService_Load_Intake_ToolConfig(t *testing.T) {
	ctx := context.Background()
	service := New(WithMetaService(meta.New(afs.New(), "testdata")))

	got, err := service.Load(ctx, "intake_tool.yaml")
	require.NoError(t, err)
	require.NotNil(t, got)

	assert.True(t, got.Intake.Enabled)
	assert.Equal(t, []string{"system/exec"}, got.Intake.Tool.Bundles)
	require.Len(t, got.Intake.Tool.Items, 1)
	assert.Equal(t, "resources/read", got.Intake.Tool.Items[0].Name)
	require.NotNil(t, got.Intake.ModelDirectAction)
	assert.Equal(t, []string{"resources/read"}, got.Intake.ModelDirectAction.AllowedTools)
	assert.Equal(t, "workspace_ui", got.Intake.ModelDirectAction.RequiredProfileID)
	assert.InDelta(t, 0.9, got.Intake.ModelDirectAction.MinConfidence, 0.001)
	assert.Equal(t, 30, got.Intake.ModelDirectAction.TimeoutSec)
}

func TestService_Load_PromptBundles(t *testing.T) {
	ctx := context.Background()
	service := New(WithMetaService(meta.New(afs.New(), "testdata")))

	got, err := service.Load(ctx, "prompt_bundles.yaml")
	require.NoError(t, err)
	require.NotNil(t, got)

	// template bundles still work
	assert.Equal(t, []string{"analytics-templates"}, got.Template.Bundles)

	// prompts.bundles is a direct allow-list of profile IDs
	assert.Equal(t, []string{"inventory_diagnosis", "performance_analysis"}, got.Prompts.Bundles)
}

func TestParseResourceEntry_SystemFlag(t *testing.T) {
	makeNode := func(doc string) *yml.Node {
		var root yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(doc), &root))
		require.Greater(t, len(root.Content), 0)
		return (*yml.Node)(root.Content[0])
	}

	t.Run("system true sets role", func(t *testing.T) {
		node := makeNode(`uri: workspace://foo
system: true`)
		res, err := parseResourceEntry(node)
		assert.NoError(t, err)
		if assert.NotNil(t, res) {
			assert.Equal(t, "system", res.Role)
		}
	})

	t.Run("system false keeps user role", func(t *testing.T) {
		node := makeNode(`uri: workspace://bar
role: user
system: false`)
		res, err := parseResourceEntry(node)
		assert.NoError(t, err)
		if assert.NotNil(t, res) {
			assert.Equal(t, "user", res.Role)
		}
	})

	t.Run("conflicting role and system raises error", func(t *testing.T) {
		node := makeNode(`uri: workspace://baz
role: user
system: true`)
		_, err := parseResourceEntry(node)
		assert.Error(t, err)
	})
}

func TestParseResourceEntry_MCPShorthand(t *testing.T) {
	makeNode := func(doc string) *yml.Node {
		var root yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(doc), &root))
		require.Greater(t, len(root.Content), 0)
		return (*yml.Node)(root.Content[0])
	}

	t.Run("mcp shorthand defaults roots", func(t *testing.T) {
		node := makeNode(`mcp: github
system: true`)
		res, err := parseResourceEntry(node)
		assert.NoError(t, err)
		if assert.NotNil(t, res) {
			assert.Equal(t, "github", res.MCP)
			assert.Empty(t, res.Roots)
			assert.Equal(t, "system", res.Role)
			assert.Empty(t, res.URI)
		}
	})

	t.Run("mcp shorthand with roots list", func(t *testing.T) {
		node := makeNode(`mcp: github
roots:
  - mediator
  - mcp:github://github.vianttech.com/viant/mdp
role: user`)
		res, err := parseResourceEntry(node)
		assert.NoError(t, err)
		if assert.NotNil(t, res) {
			assert.Equal(t, "github", res.MCP)
			assert.Equal(t, []string{"mediator", "mcp:github://github.vianttech.com/viant/mdp"}, res.Roots)
			assert.Equal(t, "user", res.Role)
			assert.Empty(t, res.URI)
		}
	})

	t.Run("mcp shorthand conflicts with uri", func(t *testing.T) {
		node := makeNode(`mcp: github
uri: workspace://foo`)
		_, err := parseResourceEntry(node)
		assert.Error(t, err)
	})
}

func TestParseResourceEntry_ScalarURI(t *testing.T) {
	makeNode := func(doc string) *yml.Node {
		var root yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(doc), &root))
		require.Greater(t, len(root.Content), 0)
		return (*yml.Node)(root.Content[0])
	}

	node := makeNode(`knowledge/targeting-tree/overview.md`)
	res, err := parseResourceEntry(node)
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, "knowledge/targeting-tree/overview.md", res.URI)
	assert.Equal(t, "user", res.Role)
}

func TestParseResourcesBlock_AcceptsScalarSequenceEntries(t *testing.T) {
	var root yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(`
resources:
  - knowledge/targeting-tree/overview.md
  - knowledge/targeting-tree/operations.md
`), &root))
	require.Greater(t, len(root.Content), 0)
	doc := (*yml.Node)(root.Content[0])

	var resourcesNode *yml.Node
	_ = doc.Pairs(func(key string, v *yml.Node) error {
		if key == "resources" {
			resourcesNode = v
		}
		return nil
	})
	require.NotNil(t, resourcesNode)

	agentCfg := &agent.Agent{}
	svc := &Service{}
	require.NoError(t, svc.parseResourcesBlock(resourcesNode, agentCfg))
	require.Len(t, agentCfg.Resources, 2)
	assert.Equal(t, "knowledge/targeting-tree/overview.md", agentCfg.Resources[0].URI)
	assert.Equal(t, "knowledge/targeting-tree/operations.md", agentCfg.Resources[1].URI)
}

func TestParseResourceEntry_MetadataExtractor(t *testing.T) {
	var root yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(`
id: docs
uri: knowledge/docs/
refreshIntervalSeconds: 3600
metadata:
  extractor: yaml-frontmatter
  fields:
    document.title: title
    source.url: sourceUrl
`), &root))
	res, err := parseResourceEntry((*yml.Node)(root.Content[0]))
	require.NoError(t, err)
	require.Equal(t, "yaml-frontmatter", res.Metadata.Extractor)
	require.Equal(t, "title", res.Metadata.Fields["document.title"])
	require.Equal(t, "sourceUrl", res.Metadata.Fields["source.url"])
	require.Equal(t, 3600, res.RefreshIntervalSeconds)
}

func TestParseKnowledge_MinScoreAndMaxFiles(t *testing.T) {
	makeNode := func(doc string) *yml.Node {
		var root yaml.Node
		require.NoError(t, yaml.Unmarshal([]byte(doc), &root))
		require.Greater(t, len(root.Content), 0)
		return (*yml.Node)(root.Content[0])
	}

	node := makeNode(`url: knowledge/
inclusionMode: match
maxFiles: 7
minScore: 0.83
filter:
  inclusions: ["*.md"]
  maxFileSize: 4096`)

	kn, err := parseKnowledge(node)
	require.NoError(t, err)
	require.NotNil(t, kn)
	assert.Equal(t, "knowledge/", kn.URL)
	assert.Equal(t, "match", kn.InclusionMode)
	assert.Equal(t, 7, kn.MaxFiles)
	if assert.NotNil(t, kn.MinScore) {
		assert.InDelta(t, 0.83, *kn.MinScore, 0.0001)
	}
	if assert.NotNil(t, kn.Filter) {
		assert.Equal(t, []string{"*.md"}, kn.Filter.Inclusions)
		assert.Equal(t, 4096, kn.Filter.MaxFileSize)
	}
}
