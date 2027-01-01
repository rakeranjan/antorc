package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/rakeranjan/antorc/internal/llm"
	"github.com/rakeranjan/antorc/internal/tools"
)

type scriptedProvider struct {
	info      llm.ModelConfig
	responses []llm.ChatResponse
	idx       int
}

func (s *scriptedProvider) ModelInfo() llm.ModelConfig { return s.info }

func (s *scriptedProvider) Chat(_ context.Context, _ llm.ChatRequest) (llm.ChatResponse, error) {
	if s.idx >= len(s.responses) {
		return llm.ChatResponse{
			Content:      "done",
			FinishReason: "stop",
			Usage:        llm.UsageEnvelope{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
		}, nil
	}
	r := s.responses[s.idx]
	s.idx++
	return r, nil
}

func TestRunnerToolLoopAndOCCRecovery(t *testing.T) {
	store := tools.SeedDemoDoc()

	// Pre-bump blk_2 to v2 so the agent's first propose_edit at expected_version=1 hits CONFLICT_OCC.
	preRat := store.Execute(context.Background(), tools.CallerContext{InstanceID: "inst_human", Role: "editor"}, "record_rationale", json.RawMessage(`{"block_id":"blk_2","claim":"seed","reasoning":"seed v2"}`))
	preRatID := preRat.Data.(map[string]any)["rationale_id"].(string)
	_ = store.Execute(context.Background(), tools.CallerContext{InstanceID: "inst_human", Role: "editor"}, "propose_edit", json.RawMessage(`{"block_id":"blk_2","expected_version":1,"new_content":"v2 base","rationale_id":"`+preRatID+`"}`))

	provider := &scriptedProvider{
		info: llm.ModelConfig{ID: "mdl_mock", ModelName: "mock"},
		responses: []llm.ChatResponse{
			{
				ToolCalls: []llm.ToolCall{{
					ID:   "call_1",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "record_rationale",
						Arguments: `{"block_id":"blk_2","claim":"Use async queue","reasoning":"Avoid blocking request worker"}`,
					},
				}},
				Usage: llm.UsageEnvelope{PromptTokens: 100, CompletionTokens: 40, TotalTokens: 140, LatencyMs: 50},
			},
			{
				// Deliberately stale expected_version=1 -> receives CONFLICT_OCC.
				ToolCalls: []llm.ToolCall{{
					ID:   "call_2",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "propose_edit",
						Arguments: `{"block_id":"blk_2","expected_version":1,"new_content":"Async queue + jitter","rationale_id":"rat_002"}`,
					},
				}},
				Usage: llm.UsageEnvelope{PromptTokens: 120, CompletionTokens: 45, TotalTokens: 165, LatencyMs: 60},
			},
			{
				// Retries with expected_version=2 after inspecting CONFLICT_OCC envelope.
				ToolCalls: []llm.ToolCall{{
					ID:   "call_3",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "propose_edit",
						Arguments: `{"block_id":"blk_2","expected_version":2,"new_content":"Async queue + jitter + idempotency","rationale_id":"rat_002"}`,
					},
				}},
				Usage: llm.UsageEnvelope{PromptTokens: 140, CompletionTokens: 50, TotalTokens: 190, LatencyMs: 70},
			},
			{
				Content:      "Updated blk_2 to v3 after resolving OCC conflict.",
				FinishReason: "stop",
				Usage:        llm.UsageEnvelope{PromptTokens: 80, CompletionTokens: 20, TotalTokens: 100, LatencyMs: 30},
			},
		},
	}

	tpl := Template{
		Name:                 "drafter",
		Role:                 "editor",
		ExpertiseTags:        []string{"backend"},
		Description:          "Drafter",
		DefaultModelConfigID: "mdl_mock",
		DefaultPermissions:   []string{"editor", "commenter"},
		SystemPrompt:         "Draft edits carefully.",
	}

	runner := NewRunner(provider, store)
	res, err := runner.RunTurn(context.Background(), tpl, RunConfig{MaxStepsPerTurn: 5}, "Update blk_2")
	if err != nil {
		t.Fatalf("RunTurn error: %v", err)
	}
	if res.StoppedReason != StoppedCompleted {
		t.Fatalf("expected COMPLETED, got %s", res.StoppedReason)
	}
	if res.StepsUsed != 4 || len(res.ToolCalls) != 3 {
		t.Fatalf("unexpected step/tool count: steps=%d tools=%d", res.StepsUsed, len(res.ToolCalls))
	}
	if res.ToolCalls[1].Envelope.OK || res.ToolCalls[1].Envelope.Error.Code != tools.ErrConflictOCC {
		t.Fatalf("expected step 2 to record CONFLICT_OCC, got %+v", res.ToolCalls[1].Envelope)
	}
	if !res.ToolCalls[2].Envelope.OK {
		t.Fatalf("expected step 3 retry to succeed, got %+v", res.ToolCalls[2].Envelope.Error)
	}
	if res.Usage.TotalTokens != 595 {
		t.Fatalf("expected accumulated TotalTokens=595, got %d", res.Usage.TotalTokens)
	}
}

func TestRunnerRespectsMaxStepsAndBudget(t *testing.T) {
	store := tools.SeedDemoDoc()
	loopingCall := llm.ChatResponse{
		ToolCalls: []llm.ToolCall{{
			ID:       "c1",
			Type:     "function",
			Function: llm.FunctionCall{Name: "get_doc_outline", Arguments: `{}`},
		}},
		Usage: llm.UsageEnvelope{PromptTokens: 50, CompletionTokens: 10, TotalTokens: 60},
	}

	tpl := Template{
		Name:                 "looper",
		Role:                 "viewer",
		ExpertiseTags:        []string{"read"},
		Description:          "Viewer",
		DefaultModelConfigID: "mdl_mock",
		SystemPrompt:         "Read outline.",
	}

	// MaxStepsPerTurn cutoff.
	p1 := &scriptedProvider{info: llm.ModelConfig{ID: "mdl_mock"}, responses: []llm.ChatResponse{loopingCall, loopingCall, loopingCall}}
	res1, err := NewRunner(p1, store).RunTurn(context.Background(), tpl, RunConfig{MaxStepsPerTurn: 2}, "inspect")
	if err != nil {
		t.Fatalf("RunTurn error: %v", err)
	}
	if res1.StoppedReason != StoppedMaxSteps || res1.StepsUsed != 2 {
		t.Fatalf("expected MAX_STEPS_REACHED at step 2, got %s at %d", res1.StoppedReason, res1.StepsUsed)
	}

	// TokenBudget cutoff.
	p2 := &scriptedProvider{info: llm.ModelConfig{ID: "mdl_mock"}, responses: []llm.ChatResponse{loopingCall, loopingCall}}
	res2, err := NewRunner(p2, store).RunTurn(context.Background(), tpl, RunConfig{MaxStepsPerTurn: 5, TokenBudget: 60}, "inspect")
	if err != nil {
		t.Fatalf("RunTurn error: %v", err)
	}
	if res2.StoppedReason != StoppedBudgetExhausted {
		t.Fatalf("expected BUDGET_EXHAUSTED, got %s", res2.StoppedReason)
	}
}

func TestAntArchitectGeneratorRepairAndRoundtrip(t *testing.T) {
	provider := &scriptedProvider{
		info: llm.ModelConfig{ID: "mdl_local_qwen"},
		responses: []llm.ChatResponse{
			// First response has invalid role "superadmin" -> triggers 1 automatic repair turn.
			{
				Content: "```json\n{\"name\":\"pg-reviewer\",\"role\":\"superadmin\",\"expertise_tags\":[\"postgres\"],\"description\":\"Reviews migrations.\",\"system_prompt\":\"Check locks.\"}\n```",
				Usage:   llm.UsageEnvelope{PromptTokens: 40, CompletionTokens: 25, TotalTokens: 65},
			},
			{
				Content: `{"name":"pg-reviewer","role":"reviewer_with_veto","expertise_tags":["postgres","migrations","locks"],"description":"Reviews Postgres migrations for lock timeouts and missing indexes.","default_permissions":["commenter","reviewer_with_veto"],"system_prompt":"Call record_rationale before VETO. Respect LOCKED blocks."}`,
				Usage:   llm.UsageEnvelope{PromptTokens: 70, CompletionTokens: 45, TotalTokens: 115},
			},
		},
	}

	gen := NewGenerator(provider)
	tpl, usage, err := gen.Generate(context.Background(), "I need a strict Postgres migration reviewer", "")
	if err != nil {
		t.Fatalf("Generate error: %v", err)
	}
	if tpl.Name != "pg-reviewer" || tpl.Role != "reviewer_with_veto" || tpl.DefaultModelConfigID != "mdl_local_qwen" {
		t.Fatalf("unexpected generated template: %+v", tpl)
	}
	if usage.TotalTokens != 180 {
		t.Fatalf("expected combined repair usage 180, got %d", usage.TotalTokens)
	}

	tmpDir := t.TempDir()
	savedPath, err := SaveTemplate(tmpDir, tpl)
	if err != nil {
		t.Fatalf("SaveTemplate error: %v", err)
	}
	loaded, err := LoadTemplateByName(tmpDir, "pg-reviewer")
	if err != nil {
		t.Fatalf("LoadTemplateByName error: %v (path=%s)", err, savedPath)
	}
	if loaded.SystemPrompt != tpl.SystemPrompt {
		t.Fatalf("roundtrip mismatch: %+v != %+v", loaded, tpl)
	}
}

func TestRunnerProgressCallbacks(t *testing.T) {
	store := tools.SeedDemoDoc()
	provider := &scriptedProvider{
		info: llm.ModelConfig{ID: "mdl_mock", ModelName: "mock"},
		responses: []llm.ChatResponse{
			{
				ToolCalls: []llm.ToolCall{{
					ID:   "call_1",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "read_block",
						Arguments: `{"block_id":"blk_2"}`,
					},
				}},
				Usage: llm.UsageEnvelope{PromptTokens: 20, CompletionTokens: 10, TotalTokens: 30},
			},
			{
				Content:      "Inspected blk_2.",
				FinishReason: "stop",
				Usage:        llm.UsageEnvelope{PromptTokens: 25, CompletionTokens: 10, TotalTokens: 35},
			},
		},
	}
	tpl := Template{
		Name:                 "drafter",
		Role:                 "editor",
		ExpertiseTags:        []string{"backend"},
		Description:          "Drafter",
		DefaultModelConfigID: "mdl_mock",
		DefaultPermissions:   []string{"editor"},
		SystemPrompt:         "Inspect doc.",
	}

	var events []TurnProgress
	res, err := NewRunner(provider, store).RunTurn(context.Background(), tpl, RunConfig{
		MaxStepsPerTurn: 3,
		OnProgress: func(p TurnProgress) {
			events = append(events, p)
		},
	}, "Inspect blk_2")
	if err != nil {
		t.Fatalf("RunTurn error: %v", err)
	}
	if res.StoppedReason != StoppedCompleted {
		t.Fatalf("expected COMPLETED, got %s", res.StoppedReason)
	}
	if len(events) != 4 {
		t.Fatalf("expected 4 progress events (thinking, tool_call, thinking, completed), got %d: %+v", len(events), events)
	}
	if events[0].Phase != "thinking" || events[1].Phase != "tool_call" || events[1].ToolName != "read_block" || events[1].BlockID != "blk_2" || events[3].Phase != "completed" {
		t.Fatalf("unexpected progress sequence: %+v", events)
	}
}

func TestRunnerNudgesDeferredToolIntent(t *testing.T) {
	store := tools.SeedDemoDoc()
	provider := &scriptedProvider{
		info: llm.ModelConfig{ID: "mdl_mock", ModelName: "mock"},
		responses: []llm.ChatResponse{
			{
				// Step 1 narrates intent instead of issuing a tool call.
				Content:      "I will now inspect the block outline and search_web for details.",
				FinishReason: "stop",
				Usage:        llm.UsageEnvelope{PromptTokens: 20, CompletionTokens: 15, TotalTokens: 35},
			},
			{
				// Step 2 after nudge actually calls read_block.
				ToolCalls: []llm.ToolCall{{
					ID:   "call_1",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "read_block",
						Arguments: `{"block_id":"blk_2"}`,
					},
				}},
				Usage: llm.UsageEnvelope{PromptTokens: 30, CompletionTokens: 15, TotalTokens: 45},
			},
			{
				Content:      "Completed inspection of blk_2.",
				FinishReason: "stop",
				Usage:        llm.UsageEnvelope{PromptTokens: 35, CompletionTokens: 10, TotalTokens: 45},
			},
		},
	}

	tpl := Template{
		Name:                 "web-researcher",
		Role:                 "editor",
		ExpertiseTags:        []string{"web-research"},
		Description:          "Researcher",
		DefaultModelConfigID: "mdl_mock",
		DefaultPermissions:   []string{"editor", "web_reader"},
		SystemPrompt:         "Research carefully.",
	}

	res, err := NewRunner(provider, store).RunTurn(context.Background(), tpl, RunConfig{MaxStepsPerTurn: 5}, "Research topic")
	if err != nil {
		t.Fatalf("RunTurn error: %v", err)
	}
	if res.StoppedReason != StoppedCompleted || len(res.ToolCalls) != 1 || res.ToolCalls[0].ToolName != "read_block" {
		t.Fatalf("expected nudge to trigger tool call and complete, got %+v", res)
	}
}
