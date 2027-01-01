package llm

import (
	"context"
	"encoding/json"
)

// Provider defines the unified contract for all LLM backends (Ollama, vLLM,
// LiteLLM, OpenAI, or any OpenAI-compatible endpoint).
type Provider interface {
	Chat(ctx context.Context, req ChatRequest) (ChatResponse, error)
	ModelInfo() ModelConfig
}

// Capabilities declares model feature flags so the orchestrator adapts safely
// instead of failing on unsupported parameters.
type Capabilities struct {
	SupportsToolCalling      bool `yaml:"supports_tool_calling" json:"supports_tool_calling"`
	SupportsStructuredOutput bool `yaml:"supports_structured_output" json:"supports_structured_output"`
	SupportsSystemMessage    bool `yaml:"supports_system_message" json:"supports_system_message"`
	MaxContextWindow         int  `yaml:"max_context_window" json:"max_context_window"`
}

// Pricing stores per-1M token rates in USD for unified budget metering.
type Pricing struct {
	Input  float64 `yaml:"input" json:"input"`
	Output float64 `yaml:"output" json:"output"`
}

// ModelConfig mirrors the AntOrc model_configs schema and YAML configuration.
type ModelConfig struct {
	ID              string       `yaml:"id" json:"id"`
	Name            string       `yaml:"name" json:"name"`
	Provider        string       `yaml:"provider" json:"provider"`
	ModelName       string       `yaml:"model_name" json:"model_name"`
	BaseURL         string       `yaml:"base_url" json:"base_url"`
	APIKeyRef       string       `yaml:"api_key_ref" json:"api_key_ref,omitempty"`
	Capabilities    Capabilities `yaml:"capabilities" json:"capabilities"`
	PricingPer1M    Pricing      `yaml:"pricing_per_1m" json:"pricing_per_1m"`
	FallbackModelID string       `yaml:"fallback_model_id" json:"fallback_model_id,omitempty"`
	Status          string       `yaml:"status" json:"status"`
}

// Message represents a single turn in a chat completion request.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	Name       string     `json:"name,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
}

// ToolCall represents a model-requested function invocation.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

// FunctionCall carries the tool name and JSON-encoded arguments.
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolDefinition describes a callable tool in OpenAI function-calling schema.
type ToolDefinition struct {
	Type     string      `json:"type"`
	Function FunctionDef `json:"function"`
}

// FunctionDef defines the metadata and JSON Schema parameters for a tool.
type FunctionDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// ResponseFormat requests structured JSON output from supporting providers.
type ResponseFormat struct {
	Type string `json:"type"`
}

// ChatRequest is the provider-agnostic completion input.
type ChatRequest struct {
	Messages       []Message        `json:"messages"`
	Tools          []ToolDefinition `json:"tools,omitempty"`
	ToolChoice     any              `json:"tool_choice,omitempty"`
	ResponseFormat *ResponseFormat  `json:"response_format,omitempty"`
	Temperature    *float64         `json:"temperature,omitempty"`
	MaxTokens      int              `json:"max_tokens,omitempty"`
}

// UsageEnvelope normalizes token accounting and latency across local and cloud LLMs.
type UsageEnvelope struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	ThinkingTokens   int     `json:"thinking_tokens"`
	TotalTokens      int     `json:"total_tokens"`
	LatencyMs        int64   `json:"latency_ms"`
	EstimatedCost    float64 `json:"estimated_cost_usd"`
}

// Add accumulates another UsageEnvelope into this one.
func (u *UsageEnvelope) Add(other UsageEnvelope) {
	u.PromptTokens += other.PromptTokens
	u.CompletionTokens += other.CompletionTokens
	u.ThinkingTokens += other.ThinkingTokens
	u.TotalTokens += other.TotalTokens
	u.LatencyMs += other.LatencyMs
	u.EstimatedCost += other.EstimatedCost
}

// ChatResponse is the normalized output from an LLMProvider call.
type ChatResponse struct {
	Content          string        `json:"content"`
	ReasoningContent string        `json:"reasoning_content,omitempty"`
	ToolCalls        []ToolCall    `json:"tool_calls,omitempty"`
	FinishReason     string        `json:"finish_reason"`
	Usage            UsageEnvelope `json:"usage"`
	RawModel         string        `json:"raw_model"`
}
