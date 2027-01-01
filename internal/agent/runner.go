package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/rakeranjan/antorc/internal/llm"
	"github.com/rakeranjan/antorc/internal/tools"
)

const defaultMaxSteps = 8

// StoppedReason explains why a bounded agent turn ended.
const (
	StoppedCompleted       = "COMPLETED"
	StoppedMaxSteps        = "MAX_STEPS_REACHED"
	StoppedBudgetExhausted = "BUDGET_EXHAUSTED"
	StoppedError           = "ERROR"
)

// TurnProgress reports live execution state during RunTurn for UI animations and telemetry.
type TurnProgress struct {
	Phase    string `json:"phase"` // thinking | tool_call | completed | error
	Step     int    `json:"step"`
	MaxSteps int    `json:"max_steps"`
	ToolName string `json:"tool_name,omitempty"`
	BlockID  string `json:"block_id,omitempty"`
	Message  string `json:"message,omitempty"`
}

// RunConfig controls a single bounded agent turn.
type RunConfig struct {
	InstanceID      string
	MaxStepsPerTurn int
	TokenBudget     int
	Temperature     *float64
	OnProgress      func(TurnProgress)
}

// ToolExecutionRecord captures one tool invocation and its standardized envelope.
type ToolExecutionRecord struct {
	Step      int            `json:"step"`
	ToolName  string         `json:"tool_name"`
	Arguments string         `json:"arguments"`
	Envelope  tools.Envelope `json:"envelope"`
}

// TurnResult summarizes the output, tool trace, and metered usage of an agent turn.
type TurnResult struct {
	InstanceID     string                `json:"instance_id"`
	AgentName      string                `json:"agent_name"`
	Role           string                `json:"role"`
	ModelID        string                `json:"model_id"`
	FinalMessage   string                `json:"final_message"`
	ReasoningTrace []string              `json:"reasoning_trace,omitempty"`
	StepsUsed      int                   `json:"steps_used"`
	StoppedReason  string                `json:"stopped_reason"`
	ToolCalls      []ToolExecutionRecord `json:"tool_calls,omitempty"`
	Usage          llm.UsageEnvelope     `json:"usage"`
}

// Runner executes a single-turn bounded tool-calling loop for an agent template.
type Runner struct {
	provider llm.Provider
	executor tools.Executor
}

// NewRunner creates an agent Runner bound to an LLMProvider and ToolExecutor.
func NewRunner(provider llm.Provider, executor tools.Executor) *Runner {
	return &Runner{
		provider: provider,
		executor: executor,
	}
}

// RunTurn invokes the LLM up to MaxStepsPerTurn times, executing returned tool calls
// and accumulating token/latency telemetry across all steps.
func (r *Runner) RunTurn(ctx context.Context, tpl Template, cfg RunConfig, taskPrompt string) (TurnResult, error) {
	if err := tpl.NormalizeAndValidate(); err != nil {
		return TurnResult{}, err
	}
	maxSteps := cfg.MaxStepsPerTurn
	if maxSteps <= 0 {
		maxSteps = defaultMaxSteps
	}
	instanceID := strings.TrimSpace(cfg.InstanceID)
	if instanceID == "" {
		instanceID = "inst_" + strings.ReplaceAll(tpl.Name, "-", "_")
	}

	caller := tools.CallerContext{
		InstanceID:  instanceID,
		AgentName:   tpl.Name,
		Role:        tpl.Role,
		Permissions: tpl.DefaultPermissions,
	}

	var toolDefs []llm.ToolDefinition
	if r.executor != nil {
		toolDefs = r.executor.DefinitionsForCaller(tpl.Role, tpl.DefaultPermissions)
	}

	systemMsg := buildSystemPrompt(tpl, instanceID)
	messages := []llm.Message{
		{Role: "system", Content: systemMsg},
		{Role: "user", Content: taskPrompt},
	}

	result := TurnResult{
		InstanceID: instanceID,
		AgentName:  tpl.Name,
		Role:       tpl.Role,
		ModelID:    r.provider.ModelInfo().ID,
	}

	emit := func(p TurnProgress) {
		if cfg.OnProgress != nil {
			cfg.OnProgress(p)
		}
	}

	nudges := 0
	for step := 1; step <= maxSteps; step++ {
		if cfg.TokenBudget > 0 && result.Usage.TotalTokens >= cfg.TokenBudget {
			result.StoppedReason = StoppedBudgetExhausted
			emit(TurnProgress{
				Phase:    "completed",
				Step:     result.StepsUsed,
				MaxSteps: maxSteps,
				Message:  "Budget exhausted",
			})
			return result, nil
		}

		emit(TurnProgress{
			Phase:    "thinking",
			Step:     step,
			MaxSteps: maxSteps,
			Message:  fmt.Sprintf("Step %d/%d: Reasoning with %s...", step, maxSteps, result.ModelID),
		})

		resp, err := r.provider.Chat(ctx, llm.ChatRequest{
			Messages:    messages,
			Tools:       toolDefs,
			Temperature: cfg.Temperature,
		})
		if err != nil {
			result.StoppedReason = StoppedError
			emit(TurnProgress{
				Phase:    "error",
				Step:     step,
				MaxSteps: maxSteps,
				Message:  err.Error(),
			})
			return result, fmt.Errorf("agent %q step %d: %w", tpl.Name, step, err)
		}

		result.StepsUsed = step
		result.Usage.Add(resp.Usage)
		if resp.ReasoningContent != "" {
			result.ReasoningTrace = append(result.ReasoningTrace, resp.ReasoningContent)
		}

		if len(resp.ToolCalls) == 0 {
			if len(toolDefs) > 0 && step < maxSteps && nudges < 2 && looksLikeDeferredToolIntent(resp.Content) {
				nudges++
				emit(TurnProgress{
					Phase:    "thinking",
					Step:     step,
					MaxSteps: maxSteps,
					Message:  "Prompting agent to execute planned tool call...",
				})
				messages = append(messages,
					llm.Message{Role: "assistant", Content: resp.Content},
					llm.Message{Role: "user", Content: "Do not describe what you will do next—invoke the actual tool call now (such as search_web, fetch_web_page, read_block, record_rationale, propose_edit, or add_comment)."},
				)
				continue
			}
			result.FinalMessage = resp.Content
			result.StoppedReason = StoppedCompleted
			emit(TurnProgress{
				Phase:    "completed",
				Step:     step,
				MaxSteps: maxSteps,
				Message:  "Turn completed",
			})
			return result, nil
		}

		messages = append(messages, llm.Message{
			Role:      "assistant",
			Content:   resp.Content,
			ToolCalls: resp.ToolCalls,
		})

		for _, tc := range resp.ToolCalls {
			blockID := extractBlockIDFromArgs(tc.Function.Arguments)
			emit(TurnProgress{
				Phase:    "tool_call",
				Step:     step,
				MaxSteps: maxSteps,
				ToolName: tc.Function.Name,
				BlockID:  blockID,
				Message:  fmt.Sprintf("Step %d/%d: Calling %s", step, maxSteps, tc.Function.Name),
			})

			var env tools.Envelope
			if r.executor == nil {
				env = tools.Failure(tools.ErrValidation, "no tool executor configured", false, "", nil)
			} else {
				args := json.RawMessage(tc.Function.Arguments)
				if len(args) == 0 {
					args = json.RawMessage(`{}`)
				}
				env = r.executor.Execute(ctx, caller, tc.Function.Name, args)
			}

			result.ToolCalls = append(result.ToolCalls, ToolExecutionRecord{
				Step:      step,
				ToolName:  tc.Function.Name,
				Arguments: tc.Function.Arguments,
				Envelope:  env,
			})

			messages = append(messages, llm.Message{
				Role:       "tool",
				Name:       tc.Function.Name,
				ToolCallID: tc.ID,
				Content:    env.MarshalJSONString(),
			})

			if env.Error != nil && env.Error.Code == tools.ErrBudgetExhausted {
				result.StoppedReason = StoppedBudgetExhausted
				emit(TurnProgress{
					Phase:    "completed",
					Step:     step,
					MaxSteps: maxSteps,
					Message:  "Budget exhausted",
				})
				return result, nil
			}
		}

		if cfg.TokenBudget > 0 && result.Usage.TotalTokens >= cfg.TokenBudget {
			result.StoppedReason = StoppedBudgetExhausted
			emit(TurnProgress{
				Phase:    "completed",
				Step:     step,
				MaxSteps: maxSteps,
				Message:  "Budget exhausted",
			})
			return result, nil
		}
	}

	result.StoppedReason = StoppedMaxSteps
	emit(TurnProgress{
		Phase:    "completed",
		Step:     result.StepsUsed,
		MaxSteps: maxSteps,
		Message:  "Max steps reached",
	})
	return result, nil
}

func extractBlockIDFromArgs(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	var m struct {
		BlockID string `json:"block_id"`
	}
	if json.Unmarshal([]byte(raw), &m) == nil {
		return strings.TrimSpace(m.BlockID)
	}
	return ""
}

func buildSystemPrompt(tpl Template, instanceID string) string {
	return fmt.Sprintf(
		"%s\n\nRuntime Context:\n- instance_id: %s\n- role: %s\n- permissions: %s\nImportant: Execute actions by invoking your tools directly—never stop mid-task just to announce what you plan to do next. Only write a final text response after completing your tool calls and saving your work (propose_edit or add_comment).",
		tpl.SystemPrompt,
		instanceID,
		tpl.Role,
		strings.Join(tpl.DefaultPermissions, ", "),
	)
}

func looksLikeDeferredToolIntent(content string) bool {
	low := strings.ToLower(strings.TrimSpace(content))
	if low == "" {
		return true
	}
	intentPhrases := []string{
		"i will now",
		"i'll now",
		"i will start by",
		"i will begin",
		"i will search",
		"i'll search",
		"i will fetch",
		"i will use ",
		"let me search",
		"let me fetch",
		"next, i will",
		"search_web",
		"fetch_web_page",
		"propose_edit",
		"record_rationale",
	}
	for _, phrase := range intentPhrases {
		if strings.Contains(low, phrase) {
			return true
		}
	}
	return false
}
