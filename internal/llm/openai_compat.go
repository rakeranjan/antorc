package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const defaultHTTPTimeout = 300 * time.Second

func llmHTTPTimeout() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("ANTORC_LLM_TIMEOUT_SECONDS")); raw != "" {
		if sec, err := strconv.Atoi(raw); err == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return defaultHTTPTimeout
}

// OpenAICompatClient implements Provider against any OpenAI-compatible
// /v1/chat/completions endpoint (Ollama, vLLM, LM Studio, LiteLLM, OpenAI).
type OpenAICompatClient struct {
	cfg        ModelConfig
	apiKey     string
	httpClient *http.Client
}

// NewOpenAICompatClient constructs a client from a ModelConfig and optional http.Client.
func NewOpenAICompatClient(cfg ModelConfig, httpClient *http.Client) (*OpenAICompatClient, error) {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return nil, fmt.Errorf("model %q: base_url is required", cfg.ID)
	}
	if strings.TrimSpace(cfg.ModelName) == "" {
		return nil, fmt.Errorf("model %q: model_name is required", cfg.ID)
	}
	apiKey, err := resolveAPIKey(cfg.APIKeyRef)
	if err != nil {
		return nil, fmt.Errorf("model %q: %w", cfg.ID, err)
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: llmHTTPTimeout()}
	}
	return &OpenAICompatClient{
		cfg:        cfg,
		apiKey:     apiKey,
		httpClient: httpClient,
	}, nil
}

// ModelInfo returns the ModelConfig bound to this client.
func (c *OpenAICompatClient) ModelInfo() ModelConfig {
	return c.cfg
}

// Chat sends a completion request and normalizes response content, tool calls, and token usage.
func (c *OpenAICompatClient) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	if len(req.Tools) > 0 && !c.cfg.Capabilities.SupportsToolCalling {
		return ChatResponse{}, fmt.Errorf("model %q (%s) does not support tool calling", c.cfg.ID, c.cfg.ModelName)
	}

	messages := prepareMessages(req.Messages, c.cfg.Capabilities, req.ResponseFormat)

	payload := openAIChatPayload{
		Model:       c.cfg.ModelName,
		Messages:    messages,
		Tools:       req.Tools,
		ToolChoice:  req.ToolChoice,
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
	}
	if req.ResponseFormat != nil && c.cfg.Capabilities.SupportsStructuredOutput {
		payload.ResponseFormat = req.ResponseFormat
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return ChatResponse{}, fmt.Errorf("marshal chat request: %w", err)
	}

	endpoint := strings.TrimRight(c.cfg.BaseURL, "/") + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return ChatResponse{}, fmt.Errorf("create http request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	start := time.Now()
	resp, err := c.httpClient.Do(httpReq)
	latencyMs := time.Since(start).Milliseconds()
	if err != nil {
		return ChatResponse{}, fmt.Errorf("chat request to %s failed: %w", endpoint, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return ChatResponse{}, fmt.Errorf("read response body: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ChatResponse{}, fmt.Errorf("provider returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var parsed openAIChatResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return ChatResponse{}, fmt.Errorf("decode chat response: %w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return ChatResponse{}, fmt.Errorf("provider error (%s): %s", parsed.Error.Type, parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 {
		return ChatResponse{}, errors.New("provider returned zero choices")
	}

	choice := parsed.Choices[0]
	content, thinkBlock := extractThinkBlock(choice.Message.Content)
	reasoning := firstNonEmpty(choice.Message.ReasoningContent, choice.Message.Reasoning, thinkBlock)

	thinkingTokens := 0
	if parsed.Usage.CompletionTokensDetails != nil {
		thinkingTokens = parsed.Usage.CompletionTokensDetails.ReasoningTokens
	}
	totalTokens := parsed.Usage.TotalTokens
	if totalTokens == 0 {
		totalTokens = parsed.Usage.PromptTokens + parsed.Usage.CompletionTokens
	}

	usage := UsageEnvelope{
		PromptTokens:     parsed.Usage.PromptTokens,
		CompletionTokens: parsed.Usage.CompletionTokens,
		ThinkingTokens:   thinkingTokens,
		TotalTokens:      totalTokens,
		LatencyMs:        latencyMs,
		EstimatedCost:    estimateCost(c.cfg.PricingPer1M, parsed.Usage.PromptTokens, parsed.Usage.CompletionTokens),
	}

	return ChatResponse{
		Content:          content,
		ReasoningContent: reasoning,
		ToolCalls:        choice.Message.ToolCalls,
		FinishReason:     choice.FinishReason,
		Usage:            usage,
		RawModel:         parsed.Model,
	}, nil
}

func resolveAPIKey(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", nil
	}
	if strings.HasPrefix(ref, "env:") {
		envName := strings.TrimPrefix(ref, "env:")
		val := os.Getenv(envName)
		if val == "" {
			return "", fmt.Errorf("environment variable %q (from api_key_ref) is not set", envName)
		}
		return val, nil
	}
	return ref, nil
}

func prepareMessages(in []Message, caps Capabilities, rf *ResponseFormat) []Message {
	msgs := make([]Message, len(in))
	copy(msgs, in)

	if !caps.SupportsSystemMessage {
		var sysParts []string
		filtered := make([]Message, 0, len(msgs))
		for _, m := range msgs {
			if m.Role == "system" {
				if strings.TrimSpace(m.Content) != "" {
					sysParts = append(sysParts, m.Content)
				}
				continue
			}
			filtered = append(filtered, m)
		}
		if len(sysParts) > 0 {
			prefix := strings.Join(sysParts, "\n\n")
			if len(filtered) > 0 && filtered[0].Role == "user" {
				filtered[0].Content = prefix + "\n\n" + filtered[0].Content
			} else {
				filtered = append([]Message{{Role: "user", Content: prefix}}, filtered...)
			}
		}
		msgs = filtered
	}

	// When structured output isn't natively supported, append an explicit JSON reminder.
	if rf != nil && !caps.SupportsStructuredOutput && rf.Type == "json_object" {
		const hint = "\n\nIMPORTANT: Respond with a single valid JSON object only, with no markdown fences or extra commentary."
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == "user" || msgs[i].Role == "system" {
				msgs[i].Content += hint
				break
			}
		}
	}

	return msgs
}

// extractThinkBlock separates <think>...</think> reasoning emitted by local reasoning
// models (e.g., Qwen3, DeepSeek-R1) from the final answer content.
func extractThinkBlock(raw string) (clean string, think string) {
	const openTag = "<think>"
	const closeTag = "</think>"

	start := strings.Index(raw, openTag)
	end := strings.Index(raw, closeTag)
	if start == -1 || end == -1 || end < start {
		return strings.TrimSpace(raw), ""
	}
	think = strings.TrimSpace(raw[start+len(openTag) : end])
	before := strings.TrimSpace(raw[:start])
	after := strings.TrimSpace(raw[end+len(closeTag):])
	switch {
	case before != "" && after != "":
		clean = before + "\n" + after
	case after != "":
		clean = after
	default:
		clean = before
	}
	return clean, think
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func estimateCost(p Pricing, promptTokens, completionTokens int) float64 {
	return (float64(promptTokens)*p.Input + float64(completionTokens)*p.Output) / 1_000_000.0
}

type openAIChatPayload struct {
	Model          string           `json:"model"`
	Messages       []Message        `json:"messages"`
	Tools          []ToolDefinition `json:"tools,omitempty"`
	ToolChoice     any              `json:"tool_choice,omitempty"`
	ResponseFormat *ResponseFormat  `json:"response_format,omitempty"`
	Temperature    *float64         `json:"temperature,omitempty"`
	MaxTokens      int              `json:"max_tokens,omitempty"`
}

type openAIChatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Index   int `json:"index"`
		Message struct {
			Role             string     `json:"role"`
			Content          string     `json:"content"`
			Reasoning        string     `json:"reasoning"`
			ReasoningContent string     `json:"reasoning_content"`
			ToolCalls        []ToolCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens            int `json:"prompt_tokens"`
		CompletionTokens        int `json:"completion_tokens"`
		TotalTokens             int `json:"total_tokens"`
		CompletionTokensDetails *struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}
