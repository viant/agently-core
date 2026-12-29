package llm

import (
	"errors"
	"fmt"
	"strings"

	asynccfg "github.com/viant/agently-core/protocol/async"
	mcpschema "github.com/viant/mcp-protocol/schema"
)

// ErrToolSchemaRejected indicates that the provider rejected a tool definition
// before execution. Replaying the same request cannot correct the definition.
var ErrToolSchemaRejected = errors.New("model rejected a tool definition")

// ApprovalMode defines how a tool's execution approval is handled.
type ApprovalMode string

const (
	// ApprovalModeNone means no approval — tool executes directly. This is the default.
	ApprovalModeNone   ApprovalMode = "none"
	ApprovalModeQueue  ApprovalMode = "queue"
	ApprovalModePrompt ApprovalMode = "prompt"
)

type ApprovalQueueBehavior string

const (
	ApprovalQueueBehaviorWait   ApprovalQueueBehavior = "wait"
	ApprovalQueueBehaviorDetach ApprovalQueueBehavior = "detach"
)

// ApprovalPrompt configures inline prompt-mode labels.
type ApprovalPrompt struct {
	Message     string `json:"message,omitempty" yaml:"message,omitempty"`
	AcceptLabel string `json:"acceptLabel,omitempty" yaml:"acceptLabel,omitempty"`
	RejectLabel string `json:"rejectLabel,omitempty" yaml:"rejectLabel,omitempty"`
	CancelLabel string `json:"cancelLabel,omitempty" yaml:"cancelLabel,omitempty"`
}

// ApprovalEditableField declares a single user-editable field in the approval UI.
type ApprovalEditableField struct {
	Name                    string `json:"name" yaml:"name"`
	Selector                string `json:"selector,omitempty" yaml:"selector,omitempty"`
	Kind                    string `json:"kind,omitempty" yaml:"kind,omitempty"` // checkbox_list|radio_list|text
	Label                   string `json:"label,omitempty" yaml:"label,omitempty"`
	Description             string `json:"description,omitempty" yaml:"description,omitempty"`
	ItemLabelSelector       string `json:"itemLabelSelector,omitempty" yaml:"itemLabelSelector,omitempty"`
	ItemDescriptionSelector string `json:"itemDescriptionSelector,omitempty" yaml:"itemDescriptionSelector,omitempty"`
	ItemValueSelector       string `json:"itemValueSelector,omitempty" yaml:"itemValueSelector,omitempty"`
	Required                bool   `json:"required,omitempty" yaml:"required,omitempty"`
}

// ApprovalCallback declares a Forge visual element callback.
type ApprovalCallback struct {
	ElementID string `json:"elementId,omitempty" yaml:"elementId,omitempty"`
	Event     string `json:"event,omitempty" yaml:"event,omitempty"`
	Handler   string `json:"handler,omitempty" yaml:"handler,omitempty"`
}

// ApprovalForgeView points to a Forge container for approval rendering.
type ApprovalForgeView struct {
	WindowRef    string              `json:"windowRef,omitempty" yaml:"windowRef,omitempty"`
	ContainerRef string              `json:"containerRef,omitempty" yaml:"containerRef,omitempty"`
	DataSource   string              `json:"dataSource,omitempty" yaml:"dataSource,omitempty"`
	Callbacks    []*ApprovalCallback `json:"callbacks,omitempty" yaml:"callbacks,omitempty"`
}

// ApprovalDecisionAction configures what should happen for a specific queue
// decision such as approve or reject.
type ApprovalDecisionAction struct {
	Execute bool                   `json:"execute,omitempty" yaml:"execute,omitempty"`
	Patch   map[string]interface{} `json:"patch,omitempty" yaml:"patch,omitempty"`
}

// ApprovalUIBinding defines how approval data is extracted from the original tool request.
type ApprovalUIBinding struct {
	TitleSelector   string                   `json:"titleSelector,omitempty" yaml:"titleSelector,omitempty"`
	MessageSelector string                   `json:"messageSelector,omitempty" yaml:"messageSelector,omitempty"`
	DataSelector    string                   `json:"dataSelector,omitempty" yaml:"dataSelector,omitempty"`
	Editable        []*ApprovalEditableField `json:"editable,omitempty" yaml:"editable,omitempty"`
	Forge           *ApprovalForgeView       `json:"forge,omitempty" yaml:"forge,omitempty"`
}

// ApprovalReviewSeed seeds a requestedSchema path from the original tool args.
type ApprovalReviewSeed struct {
	SchemaPath string `json:"schemaPath,omitempty" yaml:"schemaPath,omitempty"`
	Selector   string `json:"selector,omitempty" yaml:"selector,omitempty"`
}

// ApprovalReviewConfig defines a schema-driven review contract for a tool.
// It is generic transport metadata; business meaning remains workspace-owned.
type ApprovalReviewConfig struct {
	RequestedSchema    map[string]interface{} `json:"requestedSchema,omitempty" yaml:"requestedSchema,omitempty"`
	Seeds              []*ApprovalReviewSeed  `json:"seeds,omitempty" yaml:"seeds,omitempty"`
	XForm              map[string]interface{} `json:"xform,omitempty" yaml:"xform,omitempty"`
	ResponseProjection map[string]interface{} `json:"responseProjection,omitempty" yaml:"responseProjection,omitempty"`
}

// ApprovalConfig configures approval behavior for a bundle rule.
// It replaces the legacy split between llm.ApprovalQueue and protocol/tool.ApprovalQueueConfig.
type ApprovalConfig struct {
	Mode               ApprovalMode                       `json:"mode,omitempty" yaml:"mode,omitempty"`
	TitleSelector      string                             `json:"titleSelector,omitempty" yaml:"titleSelector,omitempty"`
	DataSourceSelector string                             `json:"dataSourceSelector,omitempty" yaml:"dataSourceSelector,omitempty"`
	UIURI              string                             `json:"uiURI,omitempty" yaml:"uiURI,omitempty"`
	AllowUserAuto      bool                               `json:"allowUserAuto,omitempty" yaml:"allowUserAuto,omitempty"`
	Prompt             *ApprovalPrompt                    `json:"prompt,omitempty" yaml:"prompt,omitempty"`
	UI                 *ApprovalUIBinding                 `json:"ui,omitempty" yaml:"ui,omitempty"`
	Review             *ApprovalReviewConfig              `json:"review,omitempty" yaml:"review,omitempty"`
	QueueBehavior      ApprovalQueueBehavior              `json:"queueBehavior,omitempty" yaml:"queueBehavior,omitempty"`
	TimeoutSec         int                                `json:"timeoutSec,omitempty" yaml:"timeoutSec,omitempty"`
	Decisions          map[string]*ApprovalDecisionAction `json:"decisions,omitempty" yaml:"decisions,omitempty"`
	// Enabled is a legacy alias for Mode=queue. Prefer Mode.
	Enabled bool `json:"enabled,omitempty" yaml:"enabled,omitempty"`
}

// IsQueue reports whether this config requires queue-mode approval.
func (a *ApprovalConfig) IsQueue() bool {
	if a == nil {
		return false
	}
	return a.Mode == ApprovalModeQueue || (a.Mode == "" && a.Enabled)
}

// IsPrompt reports whether this config requires prompt-mode approval.
func (a *ApprovalConfig) IsPrompt() bool {
	if a == nil {
		return false
	}
	return a.Mode == ApprovalModePrompt
}

func (a *ApprovalConfig) QueueDetaches() bool {
	if a == nil {
		return false
	}
	return a.EffectiveQueueBehavior() == ApprovalQueueBehaviorDetach
}

func (a *ApprovalConfig) EffectiveQueueBehavior() ApprovalQueueBehavior {
	if a == nil || !a.IsQueue() {
		return ""
	}
	if a.QueueBehavior == "" {
		return ApprovalQueueBehaviorDetach
	}
	return a.QueueBehavior
}

func (a *ApprovalConfig) EffectiveTimeoutSec() int {
	if a == nil || a.TimeoutSec <= 0 {
		return 0
	}
	return a.TimeoutSec
}

// EffectiveTitleSelector returns the title selector from UI binding or the top-level field.
func (a *ApprovalConfig) EffectiveTitleSelector() string {
	if a == nil {
		return ""
	}
	if a.UI != nil && strings.TrimSpace(a.UI.TitleSelector) != "" {
		return strings.TrimSpace(a.UI.TitleSelector)
	}
	return strings.TrimSpace(a.TitleSelector)
}

// ToolTier controls initial model exposure through trusted host rules.
type ToolTier string

const (
	ToolTierCritical ToolTier = "critical"
	ToolTierBase     ToolTier = "base"
	ToolTierOnDemand ToolTier = "onDemand"
)

func (tier ToolTier) Validate() error {
	switch tier {
	case "", ToolTierCritical, ToolTierBase, ToolTierOnDemand:
		return nil
	}
	return fmt.Errorf("invalid tool tier %q", tier)
}

// Merge retains critical requirements and otherwise chooses the more restrictive
// on-demand declaration. An unspecified tier preserves legacy base behavior.
func (tier ToolTier) Merge(other ToolTier) ToolTier {
	if tier == ToolTierCritical || other == ToolTierCritical {
		return ToolTierCritical
	}
	if tier == ToolTierOnDemand || other == ToolTierOnDemand {
		return ToolTierOnDemand
	}
	if tier == ToolTierBase || other == ToolTierBase {
		return ToolTierBase
	}
	return ""
}

// Tool represents a tool that can be used by an LLM.
// Name supports exact match or wildcard patterns (e.g. system/exec:*).
// Approval and Exclude are meaningful in bundle rule context.
// Definition is meaningful for inline agent item specs.
type Tool struct {
	Tier ToolTier `json:"tier,omitempty" yaml:"tier,omitempty"`
	// AlwaysInclude retains matching authorized schemas during intake narrowing.
	// This is trusted bundle/agent configuration, never producer MCP metadata.
	AlwaysInclude bool `json:"alwaysInclude,omitempty" yaml:"alwaysInclude,omitempty"`
	// Name is the tool identifier or match pattern. Replaces the legacy Pattern and Ref fields.
	Name string `json:"name,omitempty" yaml:"name,omitempty"`
	// Approval configures approval behavior for this tool rule. Used in bundle context.
	Approval *ApprovalConfig `json:"approval,omitempty" yaml:"approval,omitempty"`
	// Async configures async behavior for this tool rule. Used in bundle context.
	Async *asynccfg.Config `json:"async,omitempty" yaml:"async,omitempty"`
	// Exclude subtracts sub-patterns from the match set. Used in bundle context.
	Exclude []string `json:"exclude,omitempty" yaml:"exclude,omitempty"`
	// Type is the tool type. Defaults to "function". Set to "code_interpreter" for OpenAI built-ins.
	Type string `json:"type,omitempty" yaml:"type,omitempty"`
	// Definition is the full function spec. Used for inline tool definitions in agent items.
	Definition ToolDefinition `json:"definition,omitempty" yaml:"definition,omitempty"`
}

// ToolDefinition represents a function that can be called by an LLM.
// It follows the OpenAPI specification for defining functions.
type ToolDefinition struct {
	// Discovery provenance is assigned by the host from resolved MCP configuration,
	// never tool metadata. It is excluded from provider/MCP schemas and config.
	DiscoveryNamespace     string `json:"-" yaml:"-"`
	SourceMCPServer        string `json:"-" yaml:"-"`
	SourceResourceURI      string `json:"-" yaml:"-"`
	SourceProviderIdentity string `json:"-" yaml:"-"`

	Tier ToolTier `json:"-" yaml:"-"`
	// AlwaysInclude is resolved host rule metadata, excluded from schema/config decoding.
	AlwaysInclude bool `json:"-" yaml:"-"`
	// Name is the name of the function to be called.
	Name string `json:"name" yaml:"name"`

	// Description is a description of what the function does.
	Description string `json:"description,omitempty" yaml:"description,omitempty"`

	// Parameters is a JSON Schema object that defines the input parameters the function accepts.
	// This follows the OpenAPI schema specification.
	Parameters map[string]interface{} `json:"parameters,omitempty" yaml:"parameters,omitempty"`

	// Required is a list of required parameters.
	Required []string `json:"required,omitempty" yaml:"required"`

	OutputSchema map[string]interface{} `json:"output_schema,omitempty" yaml:"output_schema,omitempty"` // Output schema for the function

	Strict bool `json:"strict,omitempty" yaml:"strict,omitempty"`

	// Cacheable marks this tool's output as eligible for supersession during
	// prompt-history construction. When true, older outputs for the same tool
	// call signature may be hidden in favour of newer ones. This is metadata
	// only — it does not imply response caching or memoized execution.
	Cacheable bool `json:"cacheable,omitempty" yaml:"cacheable,omitempty"`
}

// NewFunctionTool creates a new Tool representing a callable function.
func NewFunctionTool(definition ToolDefinition) Tool {
	return Tool{
		Type:       "function",
		Definition: definition,
	}
}

// Normalize ensures provider-agnostic schema validity:
// - parameters is always a JSON object with type=object and properties=object
// - output_schema is always a JSON object with type=object and properties=object
func (d *ToolDefinition) Normalize() {
	// Parameters
	if d.Parameters == nil {
		d.Parameters = map[string]interface{}{}
	}
	if _, ok := d.Parameters["type"]; !ok || d.Parameters["type"] == nil {
		d.Parameters["type"] = "object"
	}
	if props, ok := d.Parameters["properties"]; !ok || props == nil {
		d.Parameters["properties"] = map[string]interface{}{}
	} else {
		if _, ok := props.(map[string]interface{}); !ok {
			// Coerce known variants
			switch m := props.(type) {
			case map[string]map[string]interface{}:
				coerced := make(map[string]interface{}, len(m))
				for k, v := range m {
					coerced[k] = v
				}
				d.Parameters["properties"] = coerced
			case mcpschema.ToolInputSchemaProperties:
				coerced := make(map[string]interface{}, len(m))
				for k, v := range m {
					coerced[k] = v
				}
				d.Parameters["properties"] = coerced
			default:
				d.Parameters["properties"] = map[string]interface{}{}
			}
		}
	}
	if len(d.Required) > 0 {
		req := make([]interface{}, 0, len(d.Required))
		for _, item := range d.Required {
			if v := strings.TrimSpace(item); v != "" {
				req = append(req, v)
			}
		}
		if len(req) > 0 {
			d.Parameters["required"] = req
		}
	}
	// OutputSchema
	if d.OutputSchema == nil {
		d.OutputSchema = map[string]interface{}{}
	}
	if _, ok := d.OutputSchema["type"]; !ok || d.OutputSchema["type"] == nil {
		d.OutputSchema["type"] = "object"
	}
	if oprops, ok := d.OutputSchema["properties"]; !ok || oprops == nil {
		d.OutputSchema["properties"] = map[string]interface{}{}
	} else {
		if _, ok := oprops.(map[string]interface{}); !ok {
			switch m := oprops.(type) {
			case map[string]map[string]interface{}:
				coerced := make(map[string]interface{}, len(m))
				for k, v := range m {
					coerced[k] = v
				}
				d.OutputSchema["properties"] = coerced
			default:
				d.OutputSchema["properties"] = map[string]interface{}{}
			}
		}
	}
}

// ToolChoice represents a choice of tool to use.
// It can be "none", "auto", or a specific tool.
type ToolChoice struct {
	// Type is the type of the tool choice. It can be "none", "auto", or "function".
	Type string `json:"type"`

	// Function is the function to call if Type is "function".
	Function *ToolChoiceFunction `json:"function,omitempty"`
}

// ToolChoiceFunction represents a function to call in a tool choice.
type ToolChoiceFunction struct {
	// Name is the name of the function to call.
	Name string `json:"name"`
}

// NewAutoToolChoice creates a new ToolChoice with "auto" type.
func NewAutoToolChoice() ToolChoice {
	return ToolChoice{
		Type: "auto",
	}
}

// NewNoneToolChoice creates a new ToolChoice with "none" type.
func NewNoneToolChoice() ToolChoice {
	return ToolChoice{
		Type: "none",
	}
}

// NewFunctionToolChoice creates a new ToolChoice with "function" type and the given function name.
func NewFunctionToolChoice(name string) ToolChoice {
	return ToolChoice{
		Type: "function",
		Function: &ToolChoiceFunction{
			Name: name,
		},
	}
}

// ToolDefinitionFromMcpTool convert mcp tool into llm tool
func ToolDefinitionFromMcpTool(tool *mcpschema.Tool) *ToolDefinition {
	description := ""
	if tool.Description != nil {
		description = *tool.Description
	}
	def := ToolDefinition{
		Name:        tool.Name,
		Description: description,
		Parameters: map[string]interface{}{
			"type":       "object",
			"properties": map[string]interface{}{},
		},
		OutputSchema: map[string]interface{}{
			"type":       "object",
			"properties": map[string]interface{}{},
		},
	}
	def.Parameters["properties"] = tool.InputSchema.Properties
	def.Required = tool.InputSchema.Required
	if tool.OutputSchema != nil {
		def.OutputSchema["properties"] = tool.OutputSchema.Properties
	}
	return &def
}
