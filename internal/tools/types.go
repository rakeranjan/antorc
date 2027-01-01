package tools

import (
	"context"
	"encoding/json"

	"github.com/rakeranjan/antorc/internal/llm"
)

// Standardized AntOrc MCP error codes (Section 6.1).
const (
	ErrConflictOCC          = "CONFLICT_OCC"
	ErrBudgetExhausted      = "BUDGET_EXHAUSTED"
	ErrForbiddenRole        = "FORBIDDEN_ROLE"
	ErrInvalidState         = "INVALID_STATE"
	ErrDeadlockEscalated    = "DEADLOCK_ESCALATED"
	ErrMentionDepthExceeded = "MENTION_DEPTH_EXCEEDED"
	ErrNotFound             = "NOT_FOUND"
	ErrValidation           = "VALIDATION_ERROR"
)

// Envelope is the standardized return payload for all AntOrc tools.
type Envelope struct {
	OK    bool       `json:"ok"`
	Data  any        `json:"data,omitempty"`
	Error *ToolError `json:"error,omitempty"`
}

// ToolError provides machine-parseable recovery metadata when OK is false.
type ToolError struct {
	Code         string         `json:"code"`
	Message      string         `json:"message"`
	Retryable    bool           `json:"retryable"`
	RecoveryHint string         `json:"recovery_hint,omitempty"`
	Details      map[string]any `json:"details,omitempty"`
}

// Success builds an OK tool envelope.
func Success(data any) Envelope {
	return Envelope{OK: true, Data: data}
}

// Failure builds an error tool envelope.
func Failure(code, message string, retryable bool, hint string, details map[string]any) Envelope {
	return Envelope{
		OK: false,
		Error: &ToolError{
			Code:         code,
			Message:      message,
			Retryable:    retryable,
			RecoveryHint: hint,
			Details:      details,
		},
	}
}

// MarshalJSONString serializes an Envelope to compact JSON for tool-call responses.
func (e Envelope) MarshalJSONString() string {
	b, err := json.Marshal(e)
	if err != nil {
		return `{"ok":false,"error":{"code":"INTERNAL_ERROR","message":"failed to encode tool envelope","retryable":false}}`
	}
	return string(b)
}

// CallerContext identifies the agent instance invoking a tool.
type CallerContext struct {
	InstanceID  string
	AgentName   string
	Role        string
	Permissions []string
}

// Executor abstracts tool discovery and execution so Phase 1's in-memory store
// can be swapped cleanly for an MCP client in Phase 2.
type Executor interface {
	DefinitionsForRole(role string) []llm.ToolDefinition
	DefinitionsForCaller(role string, permissions []string) []llm.ToolDefinition
	Execute(ctx context.Context, caller CallerContext, name string, args json.RawMessage) Envelope
}
