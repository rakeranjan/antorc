package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/rakeranjan/antorc/internal/llm"
)

const antArchitectSystemPrompt = `You are the Ant Architect inside AntOrc.
Your job is to convert a user's plain-English request into a valid AntTemplate JSON object.
Rules:
- "name": lowercase kebab-case slug (e.g., "postgres-migration-reviewer").
- "role": MUST be one of: viewer, commenter, suggester, editor, reviewer_with_veto, doc_steward, roster_agent.
- "expertise_tags": 3-6 concise lowercase tags used later by the Roster Ant for matching.
- "description": 1-2 crisp sentences describing what this ant brings to the table.
- "default_permissions": subset matching the role (e.g., ["commenter", "reviewer_with_veto"]).
- "system_prompt": Write clear, actionable, AntOrc-aware instructions:
  * Mention using record_rationale before propose_edit or OBJECT/VETO votes.
  * Tell it to respect LOCKED constraint blocks (is_constraint = true).
  * Keep it concrete and domain-specific (no fluff).
- Output ONLY valid JSON matching the AntTemplate schema.`

// Generator uses an LLMProvider and the Ant Architect meta-prompt to draft
// validated AntTemplate definitions from natural-language descriptions.
type Generator struct {
	provider llm.Provider
}

// NewGenerator constructs an Ant Architect generator.
func NewGenerator(provider llm.Provider) *Generator {
	return &Generator{provider: provider}
}

// Generate converts a plain-English agent request into a validated Template,
// performing up to one automatic validation-repair turn if the model returns
// malformed JSON or invalid enum values.
func (g *Generator) Generate(ctx context.Context, description string, defaultModelID string) (Template, llm.UsageEnvelope, error) {
	description = strings.TrimSpace(description)
	if description == "" {
		return Template{}, llm.UsageEnvelope{}, fmt.Errorf("agent description prompt cannot be empty")
	}
	if strings.TrimSpace(defaultModelID) == "" {
		defaultModelID = g.provider.ModelInfo().ID
	}

	temp := 0.2
	messages := []llm.Message{
		{Role: "system", Content: antArchitectSystemPrompt},
		{Role: "user", Content: fmt.Sprintf("Create an AntTemplate JSON object for this request:\n%s", description)},
	}

	var totalUsage llm.UsageEnvelope
	var lastErr error

	for attempt := 0; attempt < 2; attempt++ {
		resp, err := g.provider.Chat(ctx, llm.ChatRequest{
			Messages:       messages,
			ResponseFormat: &llm.ResponseFormat{Type: "json_object"},
			Temperature:    &temp,
		})
		if err != nil {
			return Template{}, totalUsage, fmt.Errorf("ant architect llm call failed: %w", err)
		}
		totalUsage.Add(resp.Usage)

		tpl, parseErr := parseAndValidateTemplate(resp.Content, defaultModelID)
		if parseErr == nil {
			return tpl, totalUsage, nil
		}
		lastErr = parseErr

		// One repair attempt feeding the exact schema/validation failure back to the model.
		messages = append(messages,
			llm.Message{Role: "assistant", Content: resp.Content},
			llm.Message{Role: "user", Content: fmt.Sprintf("Your JSON output failed validation: %v. Fix it and return ONLY a single valid JSON object.", parseErr)},
		)
	}

	return Template{}, totalUsage, fmt.Errorf("ant architect failed to produce a valid template: %w", lastErr)
}

func parseAndValidateTemplate(raw, defaultModelID string) (Template, error) {
	cleaned := extractJSONObject(raw)
	var tpl Template
	if err := json.Unmarshal([]byte(cleaned), &tpl); err != nil {
		return Template{}, fmt.Errorf("invalid JSON: %w", err)
	}
	if tpl.DefaultModelConfigID == "" {
		tpl.DefaultModelConfigID = defaultModelID
	}
	if err := tpl.NormalizeAndValidate(); err != nil {
		return Template{}, err
	}
	return tpl, nil
}

func extractJSONObject(raw string) string {
	s := strings.TrimSpace(raw)
	// Strip markdown code fences if a local model wrapped the JSON anyway.
	if strings.HasPrefix(s, "```") {
		lines := strings.Split(s, "\n")
		if len(lines) >= 2 {
			lines = lines[1:]
			if len(lines) > 0 && strings.HasPrefix(strings.TrimSpace(lines[len(lines)-1]), "```") {
				lines = lines[:len(lines)-1]
			}
			s = strings.Join(lines, "\n")
		}
	}
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start != -1 && end > start {
		return s[start : end+1]
	}
	return strings.TrimSpace(s)
}
