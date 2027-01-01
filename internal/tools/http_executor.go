package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/rakeranjan/antorc/internal/llm"
)

// HTTPExecutor implements Executor over the AntOrc server's scoped
// `/mcp/tools/{name}` HTTP endpoints using an agent instance's Bearer token.
type HTTPExecutor struct {
	baseURL    string
	token      string
	httpClient *http.Client
}

// NewHTTPExecutor constructs a remote MCP/HTTP tool executor bound to one agent instance token.
func NewHTTPExecutor(baseURL, bearerToken string, httpClient *http.Client) *HTTPExecutor {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &HTTPExecutor{
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:      strings.TrimSpace(bearerToken),
		httpClient: httpClient,
	}
}

// DefinitionsForRole returns the role-scoped AntOrc tool schemas.
func (e *HTTPExecutor) DefinitionsForRole(role string) []llm.ToolDefinition {
	return DefinitionsForRole(role)
}

// DefinitionsForCaller returns tool schemas scoped by role and permissions.
func (e *HTTPExecutor) DefinitionsForCaller(role string, permissions []string) []llm.ToolDefinition {
	return DefinitionsForCaller(role, permissions)
}

// Execute invokes POST /mcp/tools/{name} and decodes the standardized Envelope.
func (e *HTTPExecutor) Execute(ctx context.Context, _ CallerContext, name string, args json.RawMessage) Envelope {
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	endpoint := fmt.Sprintf("%s/mcp/tools/%s", e.baseURL, name)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(args))
	if err != nil {
		return Failure("INTERNAL_ERROR", err.Error(), false, "", nil)
	}
	req.Header.Set("Content-Type", "application/json")
	if e.token != "" {
		req.Header.Set("Authorization", "Bearer "+e.token)
	}

	resp, err := e.httpClient.Do(req)
	if err != nil {
		return Failure("TRANSPORT_ERROR", fmt.Sprintf("request to %s failed: %v", endpoint, err), true, "Verify antorc serve is running.", nil)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return Failure("TRANSPORT_ERROR", err.Error(), true, "", nil)
	}

	var env Envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return Failure("TRANSPORT_ERROR", fmt.Sprintf("HTTP %d invalid JSON envelope: %s", resp.StatusCode, strings.TrimSpace(string(body))), false, "", nil)
	}
	return env
}
