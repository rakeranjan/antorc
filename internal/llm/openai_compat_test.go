package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func jsonHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestOpenAICompatClientChatAndThinkExtraction(t *testing.T) {
	var capturedAuth string
	var capturedBody map[string]any

	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			capturedAuth = r.Header.Get("Authorization")
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &capturedBody)
			return jsonHTTPResponse(http.StatusOK, `{
				"model": "qwen-local",
				"choices": [{
					"index": 0,
					"message": {
						"role": "assistant",
						"content": "<think>checking idempotency</think>{\"ok\":true}"
					},
					"finish_reason": "stop"
				}],
				"usage": {
					"prompt_tokens": 120,
					"completion_tokens": 30,
					"total_tokens": 150,
					"completion_tokens_details": {"reasoning_tokens": 12}
				}
			}`), nil
		}),
	}

	t.Setenv("TEST_API_KEY", "secret-token")
	client, err := NewOpenAICompatClient(ModelConfig{
		ID:        "mdl_test",
		Provider:  "openai_compatible",
		ModelName: "qwen-local",
		BaseURL:   "http://localhost:11434/v1/",
		APIKeyRef: "env:TEST_API_KEY",
		Capabilities: Capabilities{
			SupportsToolCalling:      true,
			SupportsStructuredOutput: true,
			SupportsSystemMessage:    true,
			MaxContextWindow:         32768,
		},
		PricingPer1M: Pricing{Input: 1.0, Output: 2.0},
	}, httpClient)
	if err != nil {
		t.Fatalf("NewOpenAICompatClient error: %v", err)
	}

	resp, err := client.Chat(context.Background(), ChatRequest{
		Messages:       []Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "hi"}},
		ResponseFormat: &ResponseFormat{Type: "json_object"},
	})
	if err != nil {
		t.Fatalf("Chat error: %v", err)
	}

	if capturedAuth != "Bearer secret-token" {
		t.Fatalf("expected Bearer auth header, got %q", capturedAuth)
	}
	if _, ok := capturedBody["response_format"]; !ok {
		t.Fatalf("expected response_format to be sent when supported")
	}
	if resp.Content != `{"ok":true}` {
		t.Fatalf("expected clean content without think tags, got %q", resp.Content)
	}
	if resp.ReasoningContent != "checking idempotency" {
		t.Fatalf("expected reasoning content, got %q", resp.ReasoningContent)
	}
	if resp.Usage.PromptTokens != 120 || resp.Usage.CompletionTokens != 30 || resp.Usage.ThinkingTokens != 12 || resp.Usage.TotalTokens != 150 {
		t.Fatalf("unexpected usage envelope: %+v", resp.Usage)
	}
	if resp.Usage.EstimatedCost <= 0 {
		t.Fatalf("expected positive estimated cost, got %f", resp.Usage.EstimatedCost)
	}
}

func TestCapabilityFallbacks(t *testing.T) {
	var capturedBody openAIChatPayload
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &capturedBody)
			return jsonHTTPResponse(http.StatusOK, `{
				"model": "basic-model",
				"choices": [{"index": 0, "message": {"role": "assistant", "content": "{}"}, "finish_reason": "stop"}],
				"usage": {"prompt_tokens": 10, "completion_tokens": 5}
			}`), nil
		}),
	}

	client, err := NewOpenAICompatClient(ModelConfig{
		ID:        "mdl_basic",
		ModelName: "basic-model",
		BaseURL:   "http://localhost:11434/v1",
		Capabilities: Capabilities{
			SupportsToolCalling:      false,
			SupportsStructuredOutput: false,
			SupportsSystemMessage:    false,
		},
	}, httpClient)
	if err != nil {
		t.Fatalf("NewOpenAICompatClient error: %v", err)
	}

	// Tool call must fail fast when unsupported.
	_, err = client.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
		Tools:    []ToolDefinition{{Type: "function", Function: FunctionDef{Name: "t"}}},
	})
	if err == nil {
		t.Fatalf("expected error when calling tools on model without tool calling")
	}

	// System message folded + response_format omitted when unsupported.
	_, err = client.Chat(context.Background(), ChatRequest{
		Messages:       []Message{{Role: "system", Content: "be strict"}, {Role: "user", Content: "return json"}},
		ResponseFormat: &ResponseFormat{Type: "json_object"},
	})
	if err != nil {
		t.Fatalf("unexpected Chat error: %v", err)
	}
	if capturedBody.ResponseFormat != nil {
		t.Fatalf("expected response_format to be omitted")
	}
	if len(capturedBody.Messages) != 1 || capturedBody.Messages[0].Role != "user" {
		t.Fatalf("expected system message folded into user message, got %+v", capturedBody.Messages)
	}
	if !strings.Contains(capturedBody.Messages[0].Content, "be strict") {
		t.Fatalf("expected system prompt text in folded user message")
	}
}

func TestRegistryFallbackChain(t *testing.T) {
	yamlCfg := `
default_model_id: primary
models:
  - id: primary
    name: Primary
    provider: openai_compatible
    model_name: primary-m
    base_url: http://mock/v1
    fallback_model_id: backup
    capabilities:
      supports_tool_calling: true
      supports_structured_output: true
      supports_system_message: true
  - id: backup
    name: Backup
    provider: openai_compatible
    model_name: backup-m
    base_url: http://mock/v1
    capabilities:
      supports_tool_calling: true
      supports_structured_output: true
      supports_system_message: true
`
	calls := 0
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return jsonHTTPResponse(http.StatusServiceUnavailable, `{"error":{"message":"busy"}}`), nil
			}
			return jsonHTTPResponse(http.StatusOK, `{
				"model": "backup-m",
				"choices": [{"index": 0, "message": {"role": "assistant", "content": "ok"}, "finish_reason": "stop"}],
				"usage": {"prompt_tokens": 5, "completion_tokens": 2}
			}`), nil
		}),
	}

	reg, err := ParseRegistry([]byte(yamlCfg), httpClient)
	if err != nil {
		t.Fatalf("ParseRegistry error: %v", err)
	}

	resp, usedID, err := reg.ChatWithFallback(context.Background(), "primary", ChatRequest{
		Messages: []Message{{Role: "user", Content: "ping"}},
	})
	if err != nil {
		t.Fatalf("ChatWithFallback error: %v", err)
	}
	if usedID != "backup" || resp.Content != "ok" {
		t.Fatalf("expected fallback to backup model, got usedID=%q content=%q", usedID, resp.Content)
	}
}

func TestRegistryOllamaBaseURLOverride(t *testing.T) {
	t.Setenv("ANTORC_OLLAMA_BASE_URL", "http://host.docker.internal:11434/v1")
	yamlCfg := `
default_model_id: local
models:
  - id: local
    name: Local
    provider: openai_compatible
    model_name: qwen2.5:14b
    base_url: http://localhost:11434/v1
`
	reg, err := ParseRegistry([]byte(yamlCfg), nil)
	if err != nil {
		t.Fatalf("ParseRegistry error: %v", err)
	}
	cfg, err := reg.GetConfig("local")
	if err != nil {
		t.Fatalf("GetConfig error: %v", err)
	}
	if cfg.BaseURL != "http://host.docker.internal:11434/v1" {
		t.Fatalf("expected overridden BaseURL, got %q", cfg.BaseURL)
	}
}

func TestLLMHTTPTimeoutOverride(t *testing.T) {
	if got := llmHTTPTimeout(); got != defaultHTTPTimeout {
		t.Fatalf("expected default %v, got %v", defaultHTTPTimeout, got)
	}
	t.Setenv("ANTORC_LLM_TIMEOUT_SECONDS", "420")
	if got := llmHTTPTimeout().Seconds(); got != 420 {
		t.Fatalf("expected 420s override, got %v", got)
	}
}
