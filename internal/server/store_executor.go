package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	antctx "github.com/rakeranjan/antorc/internal/context"
	"github.com/rakeranjan/antorc/internal/llm"
	"github.com/rakeranjan/antorc/internal/store"
	"github.com/rakeranjan/antorc/internal/tools"
)

// storeExecutor adapts a store.Store + ContextRouter + SSEHub into a tools.Executor
// so server-launched built-in agent turns use the exact same MCP tool contract.
type storeExecutor struct {
	srv       *Server
	principal store.AuthPrincipal
}

func (e *storeExecutor) DefinitionsForRole(role string) []llm.ToolDefinition {
	return tools.DefinitionsForRole(role)
}

func (e *storeExecutor) DefinitionsForCaller(role string, permissions []string) []llm.ToolDefinition {
	return tools.DefinitionsForCaller(role, permissions)
}

func (e *storeExecutor) Execute(ctx context.Context, _ tools.CallerContext, name string, args json.RawMessage) tools.Envelope {
	env, _ := e.srv.dispatchTool(ctx, e.principal, name, args)
	return env
}

// dispatchTool executes an authenticated MCP tool call for a single doc-scoped instance.
func (s *Server) dispatchTool(ctx context.Context, principal store.AuthPrincipal, name string, rawArgs json.RawMessage) (tools.Envelope, int) {
	caller := principal.CallerContext()
	docID := principal.DocID

	if s.activity != nil && principal.InstanceID != "" && !s.activity.hasInstance(principal.InstanceID) {
		var argBlock struct {
			BlockID string `json:"block_id"`
		}
		_ = json.Unmarshal(rawArgs, &argBlock)
		mcpRunID := fmt.Sprintf("mcp_%d_%s", time.Now().UnixNano(), principal.InstanceID)
		s.activity.start(ActiveAgentRun{
			RunID:       mcpRunID,
			DocID:       docID,
			InstanceID:  principal.InstanceID,
			AgentName:   principal.AgentName,
			Role:        principal.Role,
			BlockID:     argBlock.BlockID,
			Phase:       "tool_call",
			CurrentTool: name,
			Message:     "Executing MCP tool: " + name,
		})
		s.publishActivity(docID)
		defer func() {
			s.activity.finish(mcpRunID)
			s.publishActivity(docID)
		}()
	}

	switch name {
	case "record_rationale", "propose_edit", "add_comment", "vote_resolve", "steward_compact_thread", "update_decision_summary", "list_duckdb_tables", "query_duckdb", "search_web", "fetch_web_page", "write_memory", "delete_memory":
		if bErr := s.store.CheckBudget(ctx, docID, principal.InstanceID); bErr != nil {
			_, _ = s.store.UpdateInstanceStatus(ctx, docID, principal.InstanceID, "PAUSED_AWAITING_BUDGET")
			s.hub.Publish(docID, "update", map[string]any{"type": "instance.paused_budget", "instance_id": principal.InstanceID})
			return tools.Envelope{OK: false, Error: bErr}, httpStatusForError(bErr)
		}
	}

	switch name {
	case "get_doc_outline":
		var in struct {
			IncludeSummaries *bool `json:"include_summaries"`
		}
		_ = json.Unmarshal(rawArgs, &in)
		inc := true
		if in.IncludeSummaries != nil {
			inc = *in.IncludeSummaries
		}
		res, tErr := s.store.GetDocOutline(ctx, docID, inc)
		return wrapToolOutcome(res, tErr)

	case "read_block":
		var in struct {
			BlockID                  string `json:"block_id"`
			Mode                     string `json:"mode"`
			IncludeUnresolvedThreads *bool  `json:"include_unresolved_threads"`
		}
		if err := json.Unmarshal(rawArgs, &in); err != nil {
			return tools.Failure(tools.ErrValidation, "invalid JSON: "+err.Error(), false, "", nil), 400
		}
		inc := true
		if in.IncludeUnresolvedThreads != nil {
			inc = *in.IncludeUnresolvedThreads
		}
		// Compute adaptive context pack before ReadBlock advances the cursor.
		var pack *antctx.ContextPack
		if s.router != nil {
			mode := in.Mode
			if mode == "" {
				mode = antctx.ModeAuto
			}
			if p, err := s.router.Assemble(ctx, docID, principal.InstanceID, in.BlockID, mode, principal.ReviewMode); err == nil {
				pack = &p
			}
		}
		res, tErr := s.store.ReadBlock(ctx, docID, principal.InstanceID, in.BlockID, inc)
		if tErr == nil && pack != nil {
			res.ContextModeUsed = pack.ModeUsed
			if pack.DeltaDiff != "" {
				res.DiffFromLastSeen = pack.DeltaDiff
			}
			// Only attach full UpstreamContext on standalone/MCP calls; server-managed
			// RunTurn already includes ContextPack in the initial turn prompt.
			isTurnManaged := s.activity != nil && s.activity.hasInstance(principal.InstanceID)
			if !isTurnManaged && (len(pack.HardConstraints) > 0 || len(pack.DependsOnContext) > 0 || len(pack.PriorCompletedBlocks) > 0 || len(pack.OutlineDigest) > 0) {
				res.UpstreamContext = map[string]any{
					"outline_digest":         pack.OutlineDigest,
					"hard_constraints":       pack.HardConstraints,
					"depends_on_context":     pack.DependsOnContext,
					"prior_completed_blocks": pack.PriorCompletedBlocks,
				}
			}
		}
		return wrapToolOutcome(res, tErr)

	case "record_rationale":
		var in store.RecordRationaleInput
		if err := json.Unmarshal(rawArgs, &in); err != nil {
			return tools.Failure(tools.ErrValidation, "invalid JSON: "+err.Error(), false, "", nil), 400
		}
		res, tErr := s.store.RecordRationale(ctx, caller, docID, in)
		if tErr == nil {
			s.hub.Publish(docID, "update", map[string]any{"type": "rationale.created", "block_id": in.BlockID, "rationale_id": res.ID})
		}
		return wrapToolOutcome(map[string]any{"rationale_id": res.ID, "rationale": res}, tErr)

	case "read_block_rationale":
		var in struct {
			BlockID string `json:"block_id"`
			Limit   int    `json:"limit"`
		}
		if err := json.Unmarshal(rawArgs, &in); err != nil {
			return tools.Failure(tools.ErrValidation, "invalid JSON: "+err.Error(), false, "", nil), 400
		}
		res, tErr := s.store.ReadBlockRationales(ctx, docID, in.BlockID, in.Limit)
		return wrapToolOutcome(map[string]any{"block_id": in.BlockID, "rationales": res}, tErr)

	case "propose_edit":
		var in store.ProposeEditInput
		if err := json.Unmarshal(rawArgs, &in); err != nil {
			return tools.Failure(tools.ErrValidation, "invalid JSON: "+err.Error(), false, "", nil), 400
		}
		res, tErr := s.store.ProposeEdit(ctx, caller, docID, in)
		if tErr != nil && (tErr.Code == tools.ErrConflictOCC || tErr.Code == tools.ErrDeadlockEscalated) {
			s.hub.Publish(docID, "update", map[string]any{"type": "block.conflict", "block_id": in.BlockID})
		} else if tErr == nil {
			s.hub.Publish(docID, "update", map[string]any{"type": "block.updated", "block_id": in.BlockID, "version": res.NewVersion})
		}
		return wrapToolOutcome(res, tErr)

	case "add_comment":
		var in store.AddCommentInput
		if err := json.Unmarshal(rawArgs, &in); err != nil {
			return tools.Failure(tools.ErrValidation, "invalid JSON: "+err.Error(), false, "", nil), 400
		}
		res, tErr := s.store.AddComment(ctx, caller, docID, in)
		if tErr == nil || (tErr != nil && tErr.Code == tools.ErrMentionDepthExceeded) {
			s.hub.Publish(docID, "update", map[string]any{"type": "comment.created", "block_id": in.BlockID})
		}
		if tErr == nil && len(in.Mentions) > 0 {
			s.triggerMentionedInstancesAsync(docID, in.BlockID, in.Content, principal.AgentName, principal.InstanceID, in.Mentions)
		}
		return wrapToolOutcome(map[string]any{"comment_id": res.ID, "comment": res}, tErr)

	case "vote_resolve":
		var in store.VoteResolveInput
		if err := json.Unmarshal(rawArgs, &in); err != nil {
			return tools.Failure(tools.ErrValidation, "invalid JSON: "+err.Error(), false, "", nil), 400
		}
		res, tErr := s.store.VoteResolve(ctx, caller, docID, in)
		if tErr == nil {
			s.hub.Publish(docID, "update", map[string]any{"type": "vote.cast", "block_id": in.BlockID, "new_status": res.NewStatus})
		}
		return wrapToolOutcome(res, tErr)

	case "list_pending_mentions":
		var in struct {
			Limit int `json:"limit"`
		}
		_ = json.Unmarshal(rawArgs, &in)
		res, tErr := s.store.ListPendingMentions(ctx, docID, principal.InstanceID, in.Limit)
		return wrapToolOutcome(map[string]any{"mentions": res}, tErr)

	case "resolve_mention":
		var in struct {
			MentionID string `json:"mention_id"`
		}
		if err := json.Unmarshal(rawArgs, &in); err != nil {
			return tools.Failure(tools.ErrValidation, "invalid JSON: "+err.Error(), false, "", nil), 400
		}
		res, tErr := s.store.ResolveMention(ctx, docID, principal.InstanceID, in.MentionID)
		if tErr == nil {
			s.hub.Publish(docID, "update", map[string]any{"type": "mention.resolved", "mention_id": res.ID})
		}
		return wrapToolOutcome(res, tErr)

	case "request_token_grant":
		var in store.RequestTokenGrantInput
		if err := json.Unmarshal(rawArgs, &in); err != nil {
			return tools.Failure(tools.ErrValidation, "invalid JSON: "+err.Error(), false, "", nil), 400
		}
		res, tErr := s.store.RequestTokenGrant(ctx, caller, docID, in)
		if tErr == nil {
			s.hub.Publish(docID, "update", map[string]any{"type": "token_request.created", "request_id": res.ID})
		}
		return wrapToolOutcome(map[string]any{"request_id": res.ID, "status": res.Status, "instance_status": "PAUSED_AWAITING_BUDGET"}, tErr)

	case "steward_compact_thread":
		var in store.StewardCompactInput
		if err := json.Unmarshal(rawArgs, &in); err != nil {
			return tools.Failure(tools.ErrValidation, "invalid JSON: "+err.Error(), false, "", nil), 400
		}
		res, tErr := s.store.ProposeStewardCompaction(ctx, caller, docID, in)
		if tErr == nil {
			s.hub.Publish(docID, "update", map[string]any{"type": "steward_preview.created", "compaction_id": res.ID})
		}
		return wrapToolOutcome(res, tErr)

	case "update_decision_summary":
		var in store.UpdateDecisionSummaryInput
		if err := json.Unmarshal(rawArgs, &in); err != nil {
			return tools.Failure(tools.ErrValidation, "invalid JSON: "+err.Error(), false, "", nil), 400
		}
		res, tErr := s.store.UpdateDecisionSummary(ctx, caller, docID, in)
		if tErr == nil {
			s.hub.Publish(docID, "update", map[string]any{"type": "decision_summary.updated", "block_id": res.ID})
		}
		return wrapToolOutcome(res, tErr)

	case "list_duckdb_tables":
		env := s.duckdb.ListTables(ctx, caller, rawArgs)
		return env, httpStatusForEnvelope(env)

	case "query_duckdb":
		env := s.duckdb.Query(ctx, caller, rawArgs)
		if env.OK {
			s.hub.Publish(docID, "update", map[string]any{"type": "duckdb.queried", "instance_id": caller.InstanceID})
		}
		return env, httpStatusForEnvelope(env)

	case "search_web":
		var argIn struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal(rawArgs, &argIn)
		env := s.web.Search(ctx, caller, rawArgs)
		s.recordWebToolEvent(ctx, docID, principal.InstanceID, "WEB_SEARCH", map[string]any{"query": argIn.Query}, env)
		return env, httpStatusForEnvelope(env)

	case "fetch_web_page":
		var argIn struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(rawArgs, &argIn)
		env := s.web.Fetch(ctx, caller, rawArgs)
		s.recordWebToolEvent(ctx, docID, principal.InstanceID, "WEB_FETCH", map[string]any{"url": argIn.URL}, env)
		return env, httpStatusForEnvelope(env)

	case "read_memory":
		var in struct {
			Key     string `json:"key"`
			BlockID string `json:"block_id"`
		}
		if len(rawArgs) > 0 && string(rawArgs) != "null" {
			_ = json.Unmarshal(rawArgs, &in)
		}
		entries, tErr := s.store.ReadMemory(ctx, docID, principal.InstanceID, in.Key, in.BlockID)
		return wrapToolOutcome(map[string]any{"entries": entries, "count": len(entries)}, tErr)

	case "write_memory":
		var in store.WriteMemoryInput
		if err := json.Unmarshal(rawArgs, &in); err != nil {
			return tools.Failure(tools.ErrValidation, "invalid JSON: "+err.Error(), false, "", nil), 400
		}
		entry, tErr := s.store.WriteMemory(ctx, caller, docID, in)
		if tErr == nil {
			s.hub.Publish(docID, "update", map[string]any{"type": "memory.updated", "instance_id": principal.InstanceID, "key": entry.Key})
		}
		return wrapToolOutcome(entry, tErr)

	case "delete_memory":
		var in struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(rawArgs, &in); err != nil {
			return tools.Failure(tools.ErrValidation, "invalid JSON: "+err.Error(), false, "", nil), 400
		}
		tErr := s.store.DeleteMemory(ctx, docID, principal.InstanceID, in.Key)
		if tErr == nil {
			s.hub.Publish(docID, "update", map[string]any{"type": "memory.deleted", "instance_id": principal.InstanceID, "key": in.Key})
		}
		return wrapToolOutcome(map[string]any{"deleted": in.Key}, tErr)

	default:
		return tools.Failure(tools.ErrValidation, fmt.Sprintf("unknown tool %q", name), false, "", nil), 400
	}
}

func (s *Server) recordWebToolEvent(ctx context.Context, docID, instanceID, eventType string, payload map[string]any, env tools.Envelope) {
	payload["ok"] = env.OK
	if env.OK {
		if m, ok := env.Data.(map[string]any); ok {
			for _, k := range []string{"url", "title", "status", "char_count", "count", "query"} {
				if v, exists := m[k]; exists {
					payload[k] = v
				}
			}
		}
	} else if env.Error != nil {
		payload["error_code"] = env.Error.Code
		payload["error"] = env.Error.Message
	}
	_ = s.store.RecordUsage(ctx, docID, instanceID, "", 0, eventType, payload)
	s.hub.Publish(docID, "update", map[string]any{"type": strings.ToLower(eventType), "instance_id": instanceID})
}
