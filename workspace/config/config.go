package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	execconfig "github.com/viant/agently-core/app/executor/config"
	asyncwscfg "github.com/viant/agently-core/protocol/async/wsconfig"
	mcpexpose "github.com/viant/agently-core/protocol/mcp/expose"
	"github.com/viant/agently-core/workspace"
	"gopkg.in/yaml.v3"
)

// Authoritative async defaults. The `default.async` section of the
// workspace `config.yaml` is the single source of truth for these
// values — no other package hard-codes them. Operators override any
// field by setting it in their workspace config.
const (
	defaultAsyncGCInterval    = "5m"
	defaultAsyncGCMaxAge      = "1h"
	defaultAsyncNarratorTimeo = "3s"
	// defaultAsyncNarratorPrompt is the embedded system prompt used by
	// the narrator LLM runner when Narration mode is "llm" and the
	// operator has not set a custom prompt. Consumers read the
	// resolved value via `Defaults.Async.Narrator.Prompt`.
	defaultAsyncNarratorPrompt = "Write one short progress preamble for an in-progress async operation. Respond with only the preamble text. If nothing meaningful changed, return an empty response."
)

// Root represents the root workspace config.yaml in a reusable decoded form.
// Package-specific consumers can decode sections they own from the stored YAML nodes.
type Root struct {
	Connectors    map[string]DatabaseConnector `yaml:"connectors" json:"-"`
	WorkflowNode  yaml.Node                    `yaml:"workflow" json:"-"`
	DefaultNode   yaml.Node                    `yaml:"default"`
	AuthNode      yaml.Node                    `yaml:"auth"`
	MCPServer     *mcpexpose.ServerConfig      `yaml:"mcpServer"`
	Raw           map[string]interface{}       `yaml:",inline"`
	workspaceRoot string
}

// AuthorizationTool returns the MCP tool used by authorization-enabled Forge
// views. The value is workspace-owned so each deployment can select its own
// authorization adapter without coupling agently-core to a product service.
func (r *Root) AuthorizationTool() string {
	if r == nil || r.Raw == nil {
		return ""
	}
	ui := mapLookup(r.Raw, "ui")
	authorization := mapLookup(ui, "authorization")
	value, _ := authorization["tool"].(string)
	return strings.TrimSpace(value)
}

// AuthorizationSettings selects a trusted host-registered adapter. Omitted
// mode preserves the existing MCP behavior.
type AuthorizationSettings struct {
	Mode                 string
	ProviderRef          string
	CapabilityMappingRef string
	LegacyTool           string
}

func (r *Root) UIAuthorizationSettings() AuthorizationSettings {
	if r == nil {
		return AuthorizationSettings{}
	}
	section := mapLookup(mapLookup(r.Raw, "ui"), "authorization")
	return AuthorizationSettings{Mode: stringLookup(section, "mode"), ProviderRef: stringLookup(section, "providerRef"), CapabilityMappingRef: stringLookup(section, "capabilityMappingRef"), LegacyTool: stringLookup(section, "tool")}
}

func (r *Root) PolicyAuthorizationSettings() AuthorizationSettings {
	if r == nil {
		return AuthorizationSettings{}
	}
	section := mapLookup(mapLookup(r.Raw, "policy"), "authorization")
	return AuthorizationSettings{Mode: stringLookup(section, "mode"), ProviderRef: stringLookup(section, "providerRef"), LegacyTool: stringLookup(section, "mcpTool")}
}

func stringLookup(values map[string]interface{}, key string) string {
	value, _ := values[key].(string)
	return strings.TrimSpace(value)
}

// PolicyAuthorizationMCPTool returns the shared MCP tool used by enabled
// policy.authorization operations.
func (r *Root) PolicyAuthorizationMCPTool() string {
	if r == nil || r.Raw == nil {
		return ""
	}
	policy := mapLookup(r.Raw, "policy")
	authorization := mapLookup(policy, "authorization")
	value, _ := authorization["mcpTool"].(string)
	return strings.TrimSpace(value)
}

// PolicyAuthorizationEnabled reports whether an authorization operation was
// explicitly enabled by adding its subsection. Empty maps enable an operation.
// starterTask is accepted as a compatibility alias for starterPrompt.
func (r *Root) PolicyAuthorizationEnabled(operation string) bool {
	if r == nil || r.Raw == nil {
		return false
	}
	policy := mapLookup(r.Raw, "policy")
	authorization := mapLookup(policy, "authorization")
	if authorization == nil {
		return false
	}
	keys := []string{strings.TrimSpace(operation)}
	if strings.EqualFold(operation, "starterPrompt") {
		keys = append(keys, "starterTask")
	}
	for _, key := range keys {
		value, ok := authorization[key]
		if !ok || value == nil {
			continue
		}
		if enabled, ok := value.(bool); ok {
			return enabled
		}
		if section, ok := value.(map[string]interface{}); ok {
			if enabled, exists := boolLookup(section, "enabled"); exists {
				return enabled
			}
			return true
		}
	}
	return false
}

// GoalsEnabled reports whether workspace goal features are enabled by policy.
// Missing config defaults to true so existing workspaces retain behavior until
// they explicitly opt out.
func (r *Root) GoalsEnabled() bool {
	if r == nil || r.Raw == nil {
		return true
	}
	features := mapLookup(r.Raw, "features")
	if len(features) == 0 {
		return true
	}
	goals := mapLookup(features, "goals")
	if len(goals) == 0 {
		return true
	}
	value, ok := boolLookup(goals, "enabled")
	if !ok {
		return true
	}
	return value
}

// GoalWakeupsEnabled reports whether scheduler-backed goal wakeups are enabled
// by workspace policy. Missing config defaults to true so existing workspaces
// keep current behavior until they explicitly opt out.
func (r *Root) GoalWakeupsEnabled() bool {
	if r == nil || r.Raw == nil {
		return true
	}
	features := mapLookup(r.Raw, "features")
	if len(features) == 0 {
		return true
	}
	wakeups := mapLookup(features, "wakeups")
	if len(wakeups) == 0 {
		return true
	}
	value, ok := boolLookup(wakeups, "enabled")
	if !ok {
		return true
	}
	return value
}

// GoalWakeupMinDelaySeconds returns the effective minimum delay for autonomous
// goal wakeups. Missing config defaults to 60 seconds.
func (r *Root) GoalWakeupMinDelaySeconds() int {
	return intLookupDefault(r, "wakeups", "minWakeDelaySeconds", 60)
}

// GoalWakeupMaxDelaySeconds returns the effective maximum delay for autonomous
// goal wakeups. Missing config defaults to 3600 seconds.
func (r *Root) GoalWakeupMaxDelaySeconds() int {
	return intLookupDefault(r, "wakeups", "maxWakeDelaySeconds", 3600)
}

// GoalWakeupMaxGlobalWakeupsPerHour returns the effective global wakeup budget
// window. Missing config defaults to 5.
func (r *Root) GoalWakeupMaxGlobalWakeupsPerHour() int {
	return intLookupDefault(r, "wakeups", "maxGlobalWakeupsPerHour", 5)
}

// GoalWakeupMaxConversationWakeups returns the effective per-conversation
// pending wakeup budget. Missing config defaults to 3.
func (r *Root) GoalWakeupMaxConversationWakeups() int {
	return intLookupDefault(r, "wakeups", "maxConversationWakeups", 3)
}

// GoalWakeupMaxGoalWakeups returns the effective per-goal pending wakeup
// budget. Missing config defaults to 2.
func (r *Root) GoalWakeupMaxGoalWakeups() int {
	return intLookupDefault(r, "wakeups", "maxGoalWakeups", 2)
}

// Load reads the workspace config.yaml. Missing config returns (nil, nil).
func Load(root string) (*Root, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return nil, nil
	}
	data, err := os.ReadFile(filepath.Join(root, "config.yaml"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read workspace config: %w", err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("parse workspace config: %w", err)
	}
	expandYAMLEnvTemplates(&document)
	cfg := &Root{}
	if err := document.Decode(cfg); err != nil {
		return nil, fmt.Errorf("decode workspace config: %w", err)
	}
	if err := validateAuthorizationConfigTypes(cfg.Raw); err != nil {
		return nil, err
	}
	cfg.workspaceRoot = root
	return cfg, nil
}

func validateAuthorizationConfigTypes(raw map[string]interface{}) error {
	for _, section := range []struct {
		name   string
		fields []string
	}{
		{name: "ui", fields: []string{"mode", "providerRef", "capabilityMappingRef", "tool"}},
		{name: "policy", fields: []string{"mode", "providerRef", "mcpTool"}},
	} {
		if rawSection, exists := raw[section.name]; exists && rawSection != nil {
			if _, ok := rawSection.(map[string]interface{}); !ok {
				return fmt.Errorf("%s must be a mapping", section.name)
			}
		}
		parent := mapLookup(raw, section.name)
		if parent == nil {
			continue
		}
		value, exists := parent["authorization"]
		if !exists {
			continue
		}
		authorization, ok := value.(map[string]interface{})
		if !ok {
			return fmt.Errorf("%s.authorization must be a mapping", section.name)
		}
		for _, field := range section.fields {
			if configured, present := authorization[field]; present {
				text, ok := configured.(string)
				if !ok {
					return fmt.Errorf("%s.authorization.%s must be a string", section.name, field)
				}
				if field == "mode" && strings.TrimSpace(text) == "" {
					return fmt.Errorf("%s.authorization.mode must be omitted or nonempty", section.name)
				}
			}
		}
	}
	return nil
}

// expandYAMLEnvTemplates expands shell-style environment references in every
// scalar YAML value. Lowercase application macros (for example
// ${runtimeRoot}, ${workspaceRoot}, and ${user}) are intentionally preserved
// for the component that owns their later resolution.
func expandYAMLEnvTemplates(node *yaml.Node) {
	if node == nil {
		return
	}
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
		node.Value = expandEnvTemplate(node.Value)
		return
	}
	if node.Kind == yaml.MappingNode {
		for i := 1; i < len(node.Content); i += 2 {
			expandYAMLEnvTemplates(node.Content[i])
		}
		return
	}
	for _, child := range node.Content {
		expandYAMLEnvTemplates(child)
	}
}

func expandEnvTemplate(value string) string {
	for {
		start := strings.Index(value, "${")
		if start < 0 {
			return value
		}
		endOffset := strings.Index(value[start+2:], "}")
		if endOffset < 0 {
			return value
		}
		end := start + 2 + endOffset
		expression := value[start+2 : end]
		name, fallback := expression, ""
		if parts := strings.SplitN(expression, ":-", 2); len(parts) == 2 {
			name, fallback = parts[0], parts[1]
		}
		name = strings.TrimSpace(name)
		if !isEnvironmentName(name) {
			// Skip application-owned macros and continue looking after this one.
			rest := expandEnvTemplate(value[end+1:])
			return value[:end+1] + rest
		}
		replacement := strings.TrimSpace(os.Getenv(name))
		if replacement == "" {
			replacement = fallback
		}
		value = value[:start] + replacement + value[end+1:]
	}
}

func isEnvironmentName(value string) bool {
	if value == "" {
		return false
	}
	for i, char := range value {
		if char == '_' || char >= 'A' && char <= 'Z' || i > 0 && char >= '0' && char <= '9' {
			continue
		}
		return false
	}
	return true
}

// ForgeReportingRoot returns the optional singular reporting asset root owned
// by the workspace. An empty value delegates to Forge's default root.
func (r *Root) ForgeReportingRoot() string {
	if r == nil {
		return ""
	}
	forge := mapLookup(r.Raw, "forge")
	reporting := mapLookup(forge, "reporting")
	value, _ := reporting["root"].(string)
	return strings.TrimSpace(value)
}

// DecodeAuth decodes the auth section into the supplied destination.
func (r *Root) DecodeAuth(out interface{}) error {
	if r == nil || out == nil || isZeroNode(&r.AuthNode) {
		return nil
	}
	return r.AuthNode.Decode(out)
}

// ResolveDefaultsWithFallback merges the workspace default section over the
// supplied fallback and returns decoding or protection validation errors.
func (r *Root) ResolveDefaultsWithFallback(fallback *execconfig.Defaults) (*execconfig.Defaults, error) {
	base := defaultsFallbackBase(fallback)
	if r == nil || isZeroNode(&r.DefaultNode) {
		if err := base.ToolExecutionProtection.Validate(); err != nil {
			return nil, err
		}
		return base, nil
	}
	var cfg execconfig.Defaults
	if err := r.DefaultNode.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("decode workspace default: %w", err)
	}
	if err := r.resolveAgentAutoSelectionPrompt(&cfg); err != nil {
		return nil, err
	}
	mergeDefaults(base, &cfg)
	ensureAsyncDefaults(base)
	if err := base.ToolExecutionProtection.Validate(); err != nil {
		return nil, err
	}
	return base, nil
}

func (r *Root) resolveAgentAutoSelectionPrompt(defaults *execconfig.Defaults) error {
	if defaults == nil || strings.TrimSpace(defaults.AgentAutoSelection.Prompt.URI) == "" {
		return nil
	}
	prompt := defaults.AgentAutoSelection.Prompt
	if !strings.Contains(prompt.URI, "://") && !filepath.IsAbs(prompt.URI) {
		prompt.URI = filepath.Join(r.workspaceRoot, prompt.URI)
	}
	if err := prompt.Init(context.Background()); err != nil {
		return fmt.Errorf("load default.agentAutoSelection.prompt.uri: %w", err)
	}
	defaults.AgentAutoSelection.Prompt = prompt
	return nil
}

func defaultsFallbackBase(fallback *execconfig.Defaults) *execconfig.Defaults {
	base := &execconfig.Defaults{
		AppName:    "Agently",
		AppIconRef: "builtin:viant",
		Model:      "openai_gpt-5.2",
		Embedder:   "openai_text",
		Agent:      "chatter",
		Async: &execconfig.AsyncDefaults{
			GC: &asyncwscfg.GCConfig{
				Interval: defaultAsyncGCInterval,
				MaxAge:   defaultAsyncGCMaxAge,
			},
			Narrator: &asyncwscfg.NarratorConfig{
				LLMTimeout: defaultAsyncNarratorTimeo,
				Prompt:     defaultAsyncNarratorPrompt,
			},
		},
	}
	if fallback != nil {
		*base = *fallback
	}
	ensureAsyncDefaults(base)
	return base
}

// DefaultsWithFallback preserves the legacy non-error-returning behavior for
// compatibility. Production runtime paths use ResolveDefaultsWithFallback.
func (r *Root) DefaultsWithFallback(fallback *execconfig.Defaults) *execconfig.Defaults {
	resolved, err := r.ResolveDefaultsWithFallback(fallback)
	if err == nil {
		return resolved
	}
	return defaultsFallbackBase(fallback)
}

func ensureAsyncDefaults(defaults *execconfig.Defaults) {
	if defaults == nil {
		return
	}
	if defaults.Async == nil {
		defaults.Async = &execconfig.AsyncDefaults{}
	}
	if defaults.Async.GC == nil {
		defaults.Async.GC = &asyncwscfg.GCConfig{}
	}
	if strings.TrimSpace(defaults.Async.GC.Interval) == "" {
		defaults.Async.GC.Interval = defaultAsyncGCInterval
	}
	if strings.TrimSpace(defaults.Async.GC.MaxAge) == "" {
		defaults.Async.GC.MaxAge = defaultAsyncGCMaxAge
	}
	if defaults.Async.Narrator == nil {
		defaults.Async.Narrator = &asyncwscfg.NarratorConfig{}
	}
	if strings.TrimSpace(defaults.Async.Narrator.LLMTimeout) == "" {
		defaults.Async.Narrator.LLMTimeout = defaultAsyncNarratorTimeo
	}
	if strings.TrimSpace(defaults.Async.Narrator.Prompt) == "" {
		defaults.Async.Narrator.Prompt = defaultAsyncNarratorPrompt
	}
}

// InternalServiceList returns configured internal MCP service names when present.
func (r *Root) InternalServiceList() ([]string, bool) {
	if r == nil || r.Raw == nil {
		return nil, false
	}
	out := valuesToServices(r.Raw["internalMCPServices"])
	if hasKey(r.Raw, "internalMCPServices") {
		return out, true
	}
	internal := mapLookup(r.Raw, "internalMCP")
	if len(internal) == 0 {
		internal = mapLookup(r.Raw, "internal_mcp")
	}
	if internal == nil {
		return nil, false
	}
	if _, ok := internal["services"]; !ok {
		return nil, false
	}
	return valuesToServices(internal["services"]), true
}

// ApplyPathDefaults applies runtime/state/db path defaults from workspace config
// when explicit environment overrides are absent.
func ApplyPathDefaults(defaults *execconfig.Defaults) {
	if defaults == nil {
		return
	}
	if strings.TrimSpace(os.Getenv("AGENTLY_RUNTIME_ROOT")) == "" && strings.TrimSpace(defaults.RuntimeRoot) != "" {
		_ = os.Setenv("AGENTLY_RUNTIME_ROOT", defaults.RuntimeRoot)
		workspace.SetRuntimeRoot(defaults.RuntimeRoot)
	}
	if strings.TrimSpace(os.Getenv("AGENTLY_STATE_PATH")) == "" && strings.TrimSpace(defaults.StatePath) != "" {
		_ = os.Setenv("AGENTLY_STATE_PATH", defaults.StatePath)
		workspace.SetStateRoot(defaults.StatePath)
	}
	if strings.TrimSpace(os.Getenv("AGENTLY_DB_PATH")) == "" {
		dbPath := strings.TrimSpace(defaults.DBPath)
		if dbPath == "" {
			dbPath = filepath.Join(workspace.RuntimeRoot(), "db", "agently.db")
		}
		_ = os.Setenv("AGENTLY_DB_PATH", dbPath)
	}
}

func boolLookup(values map[string]interface{}, key string) (bool, bool) {
	if len(values) == 0 {
		return false, false
	}
	for actualKey, actualValue := range values {
		if !strings.EqualFold(strings.TrimSpace(actualKey), strings.TrimSpace(key)) {
			continue
		}
		switch typed := actualValue.(type) {
		case bool:
			return typed, true
		case string:
			switch strings.ToLower(strings.TrimSpace(typed)) {
			case "true", "1", "yes", "y", "on":
				return true, true
			case "false", "0", "no", "n", "off":
				return false, true
			}
		}
	}
	return false, false
}

func intLookupDefault(r *Root, featureKey, fieldKey string, fallback int) int {
	if r == nil || r.Raw == nil {
		return fallback
	}
	features := mapLookup(r.Raw, "features")
	if len(features) == 0 {
		return fallback
	}
	section := mapLookup(features, featureKey)
	if len(section) == 0 {
		return fallback
	}
	for actualKey, actualValue := range section {
		if !strings.EqualFold(strings.TrimSpace(actualKey), strings.TrimSpace(fieldKey)) {
			continue
		}
		switch typed := actualValue.(type) {
		case int:
			return typed
		case int64:
			return int(typed)
		case float64:
			return int(typed)
		case string:
			typed = strings.TrimSpace(typed)
			if typed == "" {
				return fallback
			}
			var parsed int
			if _, err := fmt.Sscanf(typed, "%d", &parsed); err == nil {
				return parsed
			}
		}
	}
	return fallback
}

func mergeDefaults(dst, src *execconfig.Defaults) {
	if dst == nil || src == nil {
		return
	}
	if strings.TrimSpace(src.Agent) != "" {
		dst.Agent = strings.TrimSpace(src.Agent)
	}
	if strings.TrimSpace(src.AppName) != "" {
		dst.AppName = strings.TrimSpace(src.AppName)
	}
	if strings.TrimSpace(src.AppIconRef) != "" {
		dst.AppIconRef = strings.TrimSpace(src.AppIconRef)
	}
	if len(src.Skills.Roots) > 0 {
		dst.Skills.Roots = append([]string(nil), src.Skills.Roots...)
	}
	if strings.TrimSpace(src.Skills.Model) != "" {
		dst.Skills.Model = strings.TrimSpace(src.Skills.Model)
	}
	if strings.TrimSpace(src.Model) != "" {
		dst.Model = strings.TrimSpace(src.Model)
	}
	if strings.TrimSpace(src.Embedder) != "" {
		dst.Embedder = strings.TrimSpace(src.Embedder)
	}
	if strings.TrimSpace(src.RuntimeRoot) != "" {
		dst.RuntimeRoot = strings.TrimSpace(src.RuntimeRoot)
	}
	if strings.TrimSpace(src.StatePath) != "" {
		dst.StatePath = strings.TrimSpace(src.StatePath)
	}
	if strings.TrimSpace(src.DBPath) != "" {
		dst.DBPath = strings.TrimSpace(src.DBPath)
	}
	if strings.TrimSpace(src.SummaryModel) != "" {
		dst.SummaryModel = strings.TrimSpace(src.SummaryModel)
	}
	if strings.TrimSpace(src.SummaryPrompt) != "" {
		dst.SummaryPrompt = strings.TrimSpace(src.SummaryPrompt)
	}
	if src.SummaryLastN > 0 {
		dst.SummaryLastN = src.SummaryLastN
	}
	if strings.TrimSpace(src.AgentAutoSelection.Model) != "" {
		dst.AgentAutoSelection.Model = strings.TrimSpace(src.AgentAutoSelection.Model)
	}
	if strings.TrimSpace(src.AgentAutoSelection.Prompt.Text) != "" || strings.TrimSpace(src.AgentAutoSelection.Prompt.URI) != "" {
		dst.AgentAutoSelection.Prompt = src.AgentAutoSelection.Prompt
	}
	if strings.TrimSpace(src.AgentAutoSelection.OutputKey) != "" {
		dst.AgentAutoSelection.OutputKey = strings.TrimSpace(src.AgentAutoSelection.OutputKey)
	}
	if src.AgentAutoSelection.TimeoutSec > 0 {
		dst.AgentAutoSelection.TimeoutSec = src.AgentAutoSelection.TimeoutSec
	}
	if src.ToolAutoSelection.Enabled {
		dst.ToolAutoSelection.Enabled = true
	}
	if src.Reporting.Enabled {
		dst.Reporting.Enabled = true
	}
	if src.Reporting.ResourceDatasetConcurrency > 0 {
		dst.Reporting.ResourceDatasetConcurrency = src.Reporting.ResourceDatasetConcurrency
	}
	if src.Reporting.QueueIntervalMs > 0 {
		dst.Reporting.QueueIntervalMs = src.Reporting.QueueIntervalMs
	}
	if src.Reporting.QueueBatchLimit > 0 {
		dst.Reporting.QueueBatchLimit = src.Reporting.QueueBatchLimit
	}
	if strings.TrimSpace(src.Reporting.Store.Backend) != "" {
		dst.Reporting.Store.Backend = strings.TrimSpace(src.Reporting.Store.Backend)
	}
	if strings.TrimSpace(src.Reporting.Store.ConnectorRef) != "" {
		dst.Reporting.Store.ConnectorRef = strings.TrimSpace(src.Reporting.Store.ConnectorRef)
	}
	if strings.TrimSpace(src.Reporting.TransitionalWithUI.Admission) != "" {
		dst.Reporting.TransitionalWithUI.Admission = strings.TrimSpace(src.Reporting.TransitionalWithUI.Admission)
	}
	if strings.TrimSpace(src.Reporting.TransitionalWithUI.Persistence) != "" {
		dst.Reporting.TransitionalWithUI.Persistence = strings.TrimSpace(src.Reporting.TransitionalWithUI.Persistence)
	}
	if strings.TrimSpace(src.Reporting.TransitionalWithUI.ExportFromRun) != "" {
		dst.Reporting.TransitionalWithUI.ExportFromRun = strings.TrimSpace(src.Reporting.TransitionalWithUI.ExportFromRun)
	}
	if strings.TrimSpace(src.Reporting.TransitionalWithUI.Orchestration) != "" {
		dst.Reporting.TransitionalWithUI.Orchestration = strings.TrimSpace(src.Reporting.TransitionalWithUI.Orchestration)
	}
	if strings.TrimSpace(src.Reporting.TransitionalWithUI.ConversationAdoption) != "" {
		dst.Reporting.TransitionalWithUI.ConversationAdoption = strings.TrimSpace(src.Reporting.TransitionalWithUI.ConversationAdoption)
	}
	if strings.TrimSpace(src.ToolAutoSelection.Model) != "" {
		dst.ToolAutoSelection.Model = strings.TrimSpace(src.ToolAutoSelection.Model)
	}
	if strings.TrimSpace(src.ToolAutoSelection.Prompt) != "" {
		dst.ToolAutoSelection.Prompt = strings.TrimSpace(src.ToolAutoSelection.Prompt)
	}
	if strings.TrimSpace(src.ToolAutoSelection.OutputKey) != "" {
		dst.ToolAutoSelection.OutputKey = strings.TrimSpace(src.ToolAutoSelection.OutputKey)
	}
	if src.ToolAutoSelection.MaxBundles > 0 {
		dst.ToolAutoSelection.MaxBundles = src.ToolAutoSelection.MaxBundles
	}
	if src.ToolAutoSelection.TimeoutSec > 0 {
		dst.ToolAutoSelection.TimeoutSec = src.ToolAutoSelection.TimeoutSec
	}
	if strings.TrimSpace(src.CapabilityPrompt) != "" {
		dst.CapabilityPrompt = strings.TrimSpace(src.CapabilityPrompt)
	}
	if src.PreviewSettings.Limit > 0 {
		dst.PreviewSettings.Limit = src.PreviewSettings.Limit
	}
	if src.PreviewSettings.AgedLimit > 0 {
		dst.PreviewSettings.AgedLimit = src.PreviewSettings.AgedLimit
	}
	if src.PreviewSettings.AgedAfterSteps > 0 {
		dst.PreviewSettings.AgedAfterSteps = src.PreviewSettings.AgedAfterSteps
	}
	if src.PreviewSettings.ToolResultLimit > 0 {
		dst.PreviewSettings.ToolResultLimit = src.PreviewSettings.ToolResultLimit
	}
	if src.PreviewSettings.SummarizeChunk > 0 {
		dst.PreviewSettings.SummarizeChunk = src.PreviewSettings.SummarizeChunk
	}
	if src.PreviewSettings.MatchChunk > 0 {
		dst.PreviewSettings.MatchChunk = src.PreviewSettings.MatchChunk
	}
	if strings.TrimSpace(src.PreviewSettings.SummaryModel) != "" {
		dst.PreviewSettings.SummaryModel = strings.TrimSpace(src.PreviewSettings.SummaryModel)
	}
	if strings.TrimSpace(src.PreviewSettings.EmbeddingModel) != "" {
		dst.PreviewSettings.EmbeddingModel = strings.TrimSpace(src.PreviewSettings.EmbeddingModel)
	}
	if strings.TrimSpace(src.PreviewSettings.SystemGuidePath) != "" {
		dst.PreviewSettings.SystemGuidePath = strings.TrimSpace(src.PreviewSettings.SystemGuidePath)
	}
	if src.PreviewSettings.SummaryThresholdBytes > 0 {
		dst.PreviewSettings.SummaryThresholdBytes = src.PreviewSettings.SummaryThresholdBytes
	}
	if src.Projection.Relevance != nil {
		dst.Projection.Relevance = src.Projection.Relevance
	}
	if src.Projection.ToolCallSupersession != nil {
		dst.Projection.ToolCallSupersession = src.Projection.ToolCallSupersession
	}
	if src.Projection.ScreenshotRetention != nil {
		dst.Projection.ScreenshotRetention = src.Projection.ScreenshotRetention
	}
	if src.ToolCallMaxResults > 0 {
		dst.ToolCallMaxResults = src.ToolCallMaxResults
	}
	if src.ToolCallTimeoutSec > 0 {
		dst.ToolCallTimeoutSec = src.ToolCallTimeoutSec
	}
	if src.ElicitationTimeoutSec > 0 {
		dst.ElicitationTimeoutSec = src.ElicitationTimeoutSec
	}
	if src.HasToolExecutionProtection() {
		dst.ToolExecutionProtection = src.ToolExecutionProtection
	}
	if src.ToolApproval.Mode != "" {
		dst.ToolApproval = src.ToolApproval
	}
	if src.Match.MaxFiles > 0 {
		dst.Match.MaxFiles = src.Match.MaxFiles
	}
	if len(src.Resources.Locations) > 0 ||
		len(src.Resources.Roots) > 0 ||
		len(src.Resources.Upstreams) > 0 ||
		src.Resources.UpstreamStore != nil ||
		strings.TrimSpace(src.Resources.IndexPath) != "" ||
		strings.TrimSpace(src.Resources.SnapshotPath) != "" ||
		strings.TrimSpace(src.Resources.TrimPath) != "" ||
		len(src.Resources.SummaryFiles) > 0 ||
		src.Resources.DescribeMCP ||
		src.Resources.UpstreamSyncConcurrency > 0 ||
		src.Resources.MatchConcurrency > 0 ||
		src.Resources.IndexAsync != nil {
		dst.Resources = src.Resources
	}
	mergeAsyncDefaults(dst, src.Async)
}

// mergeAsyncDefaults overlays any fields set on src onto dst.Async, so a
// partial workspace override (e.g. only `async.gc.interval`) preserves
// the remaining baseline values (`gc.maxAge`, `narrator.llmTimeout`).
func mergeAsyncDefaults(dst *execconfig.Defaults, src *execconfig.AsyncDefaults) {
	if dst == nil || src == nil {
		return
	}
	if dst.Async == nil {
		dst.Async = &execconfig.AsyncDefaults{}
	}
	if src.GC != nil {
		if dst.Async.GC == nil {
			dst.Async.GC = &asyncwscfg.GCConfig{}
		}
		if v := strings.TrimSpace(src.GC.Interval); v != "" {
			dst.Async.GC.Interval = v
		}
		if v := strings.TrimSpace(src.GC.MaxAge); v != "" {
			dst.Async.GC.MaxAge = v
		}
	}
	if src.Narrator != nil {
		if dst.Async.Narrator == nil {
			dst.Async.Narrator = &asyncwscfg.NarratorConfig{}
		}
		if v := strings.TrimSpace(src.Narrator.LLMTimeout); v != "" {
			dst.Async.Narrator.LLMTimeout = v
		}
		if v := strings.TrimSpace(src.Narrator.Prompt); v != "" {
			dst.Async.Narrator.Prompt = v
		}
	}
}

func isZeroNode(node *yaml.Node) bool {
	return node == nil || node.Kind == 0
}

func hasKey(source map[string]interface{}, key string) bool {
	if source == nil {
		return false
	}
	_, ok := source[key]
	return ok
}

func mapLookup(source map[string]interface{}, key string) map[string]interface{} {
	value, ok := source[key]
	if !ok || value == nil {
		return nil
	}
	result, _ := value.(map[string]interface{})
	return result
}

func valuesToServices(value interface{}) []string {
	switch actual := value.(type) {
	case []interface{}:
		out := make([]string, 0, len(actual))
		for _, item := range actual {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				out = append(out, text)
			}
		}
		return out
	case []string:
		return actual
	case string:
		if strings.TrimSpace(actual) == "" {
			return nil
		}
		parts := strings.Split(actual, ",")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			if text := strings.TrimSpace(part); text != "" {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}

// Composer configures selector availability in workspace composers.
type Composer struct {
	Placeholder         string `json:"placeholder,omitempty"`
	AllowAgentSelection bool   `json:"allowAgentSelection"`
	AllowModelSelection bool   `json:"allowModelSelection"`
}

func (r *Root) Composer() Composer {
	result := Composer{AllowAgentSelection: true, AllowModelSelection: true}
	if r == nil {
		return result
	}
	section := mapLookup(mapLookup(r.Raw, "ui"), "composer")
	result.Placeholder, _ = section["placeholder"].(string)
	if value, ok := boolLookup(section, "allowAgentSelection"); ok {
		result.AllowAgentSelection = value
	}
	if value, ok := boolLookup(section, "allowModelSelection"); ok {
		result.AllowModelSelection = value
	}
	return result
}
