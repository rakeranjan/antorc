package tools

import (
	"context"
	"encoding/json"
	"testing"
)

func TestMockDocStoreOCCAndConsensus(t *testing.T) {
	store := SeedDemoDoc()
	ctx := context.Background()

	drafter := CallerContext{InstanceID: "inst_drafter_01", AgentName: "drafter", Role: "editor", Permissions: []string{"editor", "commenter"}}
	reviewer := CallerContext{InstanceID: "inst_sec_01", AgentName: "sec-reviewer", Role: "reviewer_with_veto", Permissions: []string{"reviewer_with_veto", "commenter"}}

	// 1. Editing LOCKED constraint block must fail.
	ratEnv := store.Execute(ctx, drafter, "record_rationale", json.RawMessage(`{"block_id":"blk_2","claim":"Add jittered backoff","reasoning":"Avoid thundering herd"}`))
	if !ratEnv.OK {
		t.Fatalf("record_rationale failed: %+v", ratEnv.Error)
	}
	ratID := ratEnv.Data.(map[string]any)["rationale_id"].(string)

	lockedEdit := store.Execute(ctx, drafter, "propose_edit", json.RawMessage(`{"block_id":"blk_1","expected_version":2,"new_content":"overwrite","rationale_id":"`+ratID+`"}`))
	if lockedEdit.OK || lockedEdit.Error.Code != ErrInvalidState {
		t.Fatalf("expected INVALID_STATE on LOCKED block, got %+v", lockedEdit)
	}

	// 2. First edit at expected_version=1 succeeds (v1 -> v2).
	edit1 := store.Execute(ctx, drafter, "propose_edit", json.RawMessage(`{"block_id":"blk_2","expected_version":1,"new_content":"Exponential backoff with full jitter + idempotency key.","rationale_id":"`+ratID+`"}`))
	if !edit1.OK {
		t.Fatalf("expected first propose_edit to succeed, got %+v", edit1.Error)
	}

	// 3. Stale edit at expected_version=1 triggers CONFLICT_OCC with current_version=2.
	staleEdit := store.Execute(ctx, drafter, "propose_edit", json.RawMessage(`{"block_id":"blk_2","expected_version":1,"new_content":"Stale overwrite","rationale_id":"`+ratID+`"}`))
	if staleEdit.OK || staleEdit.Error == nil || staleEdit.Error.Code != ErrConflictOCC {
		t.Fatalf("expected CONFLICT_OCC on stale edit, got %+v", staleEdit)
	}
	if staleEdit.Error.Details["current_version"] != 2 {
		t.Fatalf("expected current_version=2 in conflict details, got %+v", staleEdit.Error.Details)
	}

	// 4. Author cannot self-approve v2.
	selfVote := store.Execute(ctx, drafter, "vote_resolve", json.RawMessage(`{"block_id":"blk_2","block_version":2,"vote":"APPROVE"}`))
	if selfVote.OK || selfVote.Error.Code != ErrForbiddenRole {
		t.Fatalf("expected FORBIDDEN_ROLE on author self-approval, got %+v", selfVote)
	}

	// 5. Reviewer VETO without rationale_id fails; with rationale_id transitions to CONTESTED.
	badVeto := store.Execute(ctx, reviewer, "vote_resolve", json.RawMessage(`{"block_id":"blk_2","block_version":2,"vote":"VETO"}`))
	if badVeto.OK || badVeto.Error.Code != ErrValidation {
		t.Fatalf("expected VALIDATION_ERROR for VETO without rationale_id, got %+v", badVeto)
	}

	revRat := store.Execute(ctx, reviewer, "record_rationale", json.RawMessage(`{"block_id":"blk_2","claim":"Needs async queue","reasoning":"In-request sleep violates p99 < 5s"}`))
	revRatID := revRat.Data.(map[string]any)["rationale_id"].(string)

	veto := store.Execute(ctx, reviewer, "vote_resolve", json.RawMessage(`{"block_id":"blk_2","block_version":2,"vote":"VETO","rationale_id":"`+revRatID+`"}`))
	if !veto.OK {
		t.Fatalf("expected VETO to succeed, got %+v", veto.Error)
	}
	if veto.Data.(map[string]any)["new_status"] != StatusContested {
		t.Fatalf("expected CONTESTED after VETO, got %+v", veto.Data)
	}

	// 6. Revised edit v2 -> v3 supersedes old veto and allows APPROVE -> CONSENSUS.
	edit2 := store.Execute(ctx, drafter, "propose_edit", json.RawMessage(`{"block_id":"blk_2","expected_version":2,"new_content":"Async queue + exponential backoff with full jitter + idempotency key.","rationale_id":"`+ratID+`"}`))
	if !edit2.OK {
		t.Fatalf("expected revised edit to succeed, got %+v", edit2.Error)
	}
	approve := store.Execute(ctx, reviewer, "vote_resolve", json.RawMessage(`{"block_id":"blk_2","block_version":3,"vote":"APPROVE"}`))
	if !approve.OK {
		t.Fatalf("expected APPROVE to succeed, got %+v", approve.Error)
	}
	if approve.Data.(map[string]any)["new_status"] != StatusConsensus {
		t.Fatalf("expected CONSENSUS after APPROVE, got %+v", approve.Data)
	}
}
