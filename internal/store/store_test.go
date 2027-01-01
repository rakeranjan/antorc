package store

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/rakeranjan/antorc/internal/tools"
)

func TestMemStoreConcurrentOCCRace(t *testing.T) {
	st := NewMemStore()
	runOCCRaceSuite(t, st)
}

// TestPGStoreConcurrentOCCRace runs when ANTORC_TEST_DSN is provided.
func TestPGStoreConcurrentOCCRace(t *testing.T) {
	dsn := os.Getenv("ANTORC_TEST_DSN")
	if dsn == "" {
		t.Skip("ANTORC_TEST_DSN not set; skipping live PostgreSQL test")
	}
	st, err := NewPGStore(context.Background(), dsn)
	if err != nil {
		t.Fatalf("NewPGStore error: %v", err)
	}
	defer st.Close()
	runOCCRaceSuite(t, st)
}

func runOCCRaceSuite(t *testing.T, st Store) {
	t.Helper()
	ctx := context.Background()

	seed, err := st.ResetDemoDocument(ctx)
	if err != nil {
		t.Fatalf("ResetDemoDocument error: %v", err)
	}

	p1, err := st.ResolveAuth(ctx, seed.DemoTokens["inst_drafter_01"])
	if err != nil {
		t.Fatalf("ResolveAuth drafter error: %v", err)
	}
	p2, err := st.ResolveAuth(ctx, seed.DemoTokens["inst_sec_01"])
	if err != nil {
		t.Fatalf("ResolveAuth reviewer error: %v", err)
	}
	if p1.DocID != "doc_demo_01" || p2.DocID != "doc_demo_01" {
		t.Fatalf("unexpected doc scoping: p1=%+v p2=%+v", p1, p2)
	}

	blk, tErr := st.ReadBlock(ctx, p1.DocID, p1.InstanceID, "blk_2", true)
	if tErr != nil {
		t.Fatalf("ReadBlock error: %+v", tErr)
	}

	r1, rErr := st.RecordRationale(ctx, p1.CallerContext(), p1.DocID, RecordRationaleInput{
		BlockID:   "blk_2",
		Claim:     "Use jittered exponential backoff",
		Reasoning: "Prevent thundering herd",
	})
	if rErr != nil {
		t.Fatalf("RecordRationale 1 error: %+v", rErr)
	}
	r2, rErr := st.RecordRationale(ctx, p2.CallerContext(), p2.DocID, RecordRationaleInput{
		BlockID:   "blk_2",
		Claim:     "Require idempotency key",
		Reasoning: "Zero duplicate side effects",
	})
	if rErr != nil {
		t.Fatalf("RecordRationale 2 error: %+v", rErr)
	}

	type outcome struct {
		who string
		res ProposeEditResult
		err *tools.ToolError
	}
	gate := make(chan struct{})
	ch := make(chan outcome, 2)
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		<-gate
		res, e := st.ProposeEdit(ctx, p1.CallerContext(), p1.DocID, ProposeEditInput{
			BlockID:         "blk_2",
			ExpectedVersion: blk.Version,
			NewContent:      "Exponential backoff with full jitter.",
			RationaleID:     r1.ID,
		})
		ch <- outcome{who: p1.InstanceID, res: res, err: e}
	}()

	go func() {
		defer wg.Done()
		<-gate
		res, e := st.ProposeEdit(ctx, p2.CallerContext(), p2.DocID, ProposeEditInput{
			BlockID:         "blk_2",
			ExpectedVersion: blk.Version,
			NewContent:      "Idempotency keys on every webhook attempt.",
			RationaleID:     r2.ID,
		})
		ch <- outcome{who: p2.InstanceID, res: res, err: e}
	}()

	close(gate)
	wg.Wait()
	close(ch)

	var wins, conflicts int
	var loser outcome
	for o := range ch {
		if o.err == nil {
			wins++
			if o.res.NewVersion != 2 {
				t.Fatalf("expected winner version 2, got %d", o.res.NewVersion)
			}
		} else if o.err.Code == tools.ErrConflictOCC {
			conflicts++
			loser = o
		} else {
			t.Fatalf("unexpected error from %s: %+v", o.who, o.err)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("expected 1 win and 1 CONFLICT_OCC, got wins=%d conflicts=%d", wins, conflicts)
	}

	// Loser retries cleanly at version 2 -> commits version 3.
	retryCaller := p2.CallerContext()
	retryRat := r2.ID
	if loser.who == p1.InstanceID {
		retryCaller = p1.CallerContext()
		retryRat = r1.ID
	}
	latest := loser.err.Details["latest_content"].(string)
	retryRes, retryErr := st.ProposeEdit(ctx, retryCaller, p1.DocID, ProposeEditInput{
		BlockID:         "blk_2",
		ExpectedVersion: 2,
		NewContent:      latest + " + combined fix.",
		RationaleID:     retryRat,
	})
	if retryErr != nil {
		t.Fatalf("expected clean retry at v2, got %+v", retryErr)
	}
	if retryRes.NewVersion != 3 {
		t.Fatalf("expected final version 3, got %d", retryRes.NewVersion)
	}
}

func TestConsensusDeadlockChurnBudgetMentionsAndSteward(t *testing.T) {
	ctx := context.Background()
	st := NewMemStore()
	seed, err := st.ResetDemoDocument(ctx)
	if err != nil {
		t.Fatalf("ResetDemoDocument error: %v", err)
	}

	pDraft, _ := st.ResolveAuth(ctx, seed.DemoTokens["inst_drafter_01"])
	pRev, _ := st.ResolveAuth(ctx, seed.DemoTokens["inst_sec_01"])

	// 1. Drafter proposes v2, reviewer VETOes -> CONTESTED -> revised v3 -> APPROVE -> CONSENSUS -> human lock -> LOCKED.
	rat1, _ := st.RecordRationale(ctx, pDraft.CallerContext(), pDraft.DocID, RecordRationaleInput{BlockID: "blk_2", Claim: "v2 draft", Reasoning: "Add backoff"})
	if _, e := st.ProposeEdit(ctx, pDraft.CallerContext(), pDraft.DocID, ProposeEditInput{BlockID: "blk_2", ExpectedVersion: 1, NewContent: "v2 content", RationaleID: rat1.ID}); e != nil {
		t.Fatalf("ProposeEdit v2 failed: %+v", e)
	}

	rat2, _ := st.RecordRationale(ctx, pRev.CallerContext(), pRev.DocID, RecordRationaleInput{BlockID: "blk_2", Claim: "Missing idempotency", Reasoning: "Duplicate charges risk"})
	vRes, vErr := st.VoteResolve(ctx, pRev.CallerContext(), pRev.DocID, VoteResolveInput{BlockID: "blk_2", BlockVersion: 2, Vote: "VETO", RationaleID: rat2.ID})
	if vErr != nil || vRes.NewStatus != tools.StatusContested {
		t.Fatalf("expected CONTESTED on VETO, got res=%+v err=%+v", vRes, vErr)
	}

	if _, e := st.ProposeEdit(ctx, pDraft.CallerContext(), pDraft.DocID, ProposeEditInput{BlockID: "blk_2", ExpectedVersion: 2, NewContent: "v3 content with idempotency", RationaleID: rat1.ID}); e != nil {
		t.Fatalf("ProposeEdit v3 failed: %+v", e)
	}
	vRes2, vErr2 := st.VoteResolve(ctx, pRev.CallerContext(), pRev.DocID, VoteResolveInput{BlockID: "blk_2", BlockVersion: 3, Vote: "APPROVE"})
	if vErr2 != nil || vRes2.NewStatus != tools.StatusConsensus {
		t.Fatalf("expected CONSENSUS on APPROVE, got res=%+v err=%+v", vRes2, vErr2)
	}

	// 2. Mention pull claim + hop guard + token request approval flow.
	_, cErr := st.AddComment(ctx, pDraft.CallerContext(), pDraft.DocID, AddCommentInput{
		BlockID:     "blk_2",
		BaseVersion: 3,
		Content:     "Please double check",
		Mentions:    []tools.Mention{{Target: pRev.InstanceID, Reason: "Double check", ExpectedAction: "REVIEW_OR_COMMENT"}},
	})
	if cErr != nil {
		t.Fatalf("AddComment with mention failed: %+v", cErr)
	}
	claimed, mErr := st.ListPendingMentions(ctx, pRev.DocID, pRev.InstanceID, 5)
	if mErr != nil || len(claimed) != 1 || claimed[0].Status != "CLAIMED" {
		t.Fatalf("expected 1 CLAIMED mention, got %+v err=%+v", claimed, mErr)
	}
	if _, rErr := st.ResolveMention(ctx, pRev.DocID, pRev.InstanceID, claimed[0].ID); rErr != nil {
		t.Fatalf("ResolveMention failed: %+v", rErr)
	}

	// 3. Token grant request pauses instance and human approval resumes it.
	tr, tErr := st.RequestTokenGrant(ctx, pRev.CallerContext(), pRev.DocID, RequestTokenGrantInput{
		RequestedTokens: 25000,
		Scope:           "blk_2_review",
		BlockID:         "blk_2",
		Justification:   "Need extra round",
	})
	if tErr != nil || tr.Status != "PENDING" {
		t.Fatalf("RequestTokenGrant failed: %+v err=%+v", tr, tErr)
	}
	if _, authErr := st.ResolveAuth(ctx, seed.DemoTokens["inst_sec_01"]); authErr == nil {
		t.Fatalf("expected paused instance auth to be rejected while PAUSED_AWAITING_BUDGET")
	}
	resolvedTR, err := st.ResolveTokenGrant(ctx, pRev.DocID, tr.ID, ResolveTokenGrantInput{Decision: "APPROVE", GrantedTokens: 10000, HumanNote: "Use advisory locks"})
	if err != nil || resolvedTR.Status != "APPROVED" {
		t.Fatalf("ResolveTokenGrant failed: %v", err)
	}
	if _, authErr := st.ResolveAuth(ctx, seed.DemoTokens["inst_sec_01"]); authErr != nil {
		t.Fatalf("expected resumed instance to authenticate after approval: %v", authErr)
	}

	// 4. Doc Steward compaction archives events without deleting them.
	steward := tools.CallerContext{InstanceID: "doc_steward", Role: "doc_steward", Permissions: []string{"doc_steward"}}
	cmp, cmpErr := st.ProposeStewardCompaction(ctx, steward, pDraft.DocID, StewardCompactInput{
		BlockID:          "blk_2",
		CompactedSummary: "Agreed on jittered backoff + idempotency keys.",
	})
	if cmpErr != nil {
		t.Fatalf("ProposeStewardCompaction failed: %+v", cmpErr)
	}
	if _, err := st.ResolveStewardCompaction(ctx, pDraft.DocID, cmp.ID, "APPROVE", "", ""); err != nil {
		t.Fatalf("ResolveStewardCompaction failed: %v", err)
	}
	snap, _ := st.GetDocumentSnapshot(ctx, pDraft.DocID)
	if snap.ArchivedEventsNum == 0 {
		t.Fatalf("expected archived events > 0 after steward compaction")
	}
}

func TestPrivateAgentWorkingMemoryIsolationAndStaleness(t *testing.T) {
	ctx := context.Background()
	st := NewMemStore()
	seed, err := st.ResetDemoDocument(ctx)
	if err != nil {
		t.Fatalf("ResetDemoDocument error: %v", err)
	}

	pDraft, _ := st.ResolveAuth(ctx, seed.DemoTokens["inst_drafter_01"])
	pRev, _ := st.ResolveAuth(ctx, seed.DemoTokens["inst_sec_01"])

	// 1. Drafter writes private working memory linked to blk_2 (at v1).
	entry, wErr := st.WriteMemory(ctx, pDraft.CallerContext(), pDraft.DocID, WriteMemoryInput{
		Key:     "checklist",
		Value:   "Need exponential backoff + jitter",
		BlockID: "blk_2",
	})
	if wErr != nil || entry.BlockVersionAtWrite == nil || *entry.BlockVersionAtWrite != 1 {
		t.Fatalf("WriteMemory failed: entry=%+v err=%+v", entry, wErr)
	}

	// 2. Strict instance_id isolation: reviewer cannot see drafter's working memory.
	revEntries, rErr := st.ReadMemory(ctx, pRev.DocID, pRev.InstanceID, "", "")
	if rErr != nil || len(revEntries) != 0 {
		t.Fatalf("expected strict instance isolation (0 entries for reviewer), got %+v err=%+v", revEntries, rErr)
	}

	// 3. Advancing blk_2 from v1 -> v2 marks drafter's note as stale on next read_memory.
	rat, _ := st.RecordRationale(ctx, pDraft.CallerContext(), pDraft.DocID, RecordRationaleInput{BlockID: "blk_2", Claim: "v2", Reasoning: "test"})
	if _, pErr := st.ProposeEdit(ctx, pDraft.CallerContext(), pDraft.DocID, ProposeEditInput{BlockID: "blk_2", ExpectedVersion: 1, NewContent: "v2 content", RationaleID: rat.ID}); pErr != nil {
		t.Fatalf("ProposeEdit v2 failed: %+v", pErr)
	}

	draftEntries, dErr := st.ReadMemory(ctx, pDraft.DocID, pDraft.InstanceID, "checklist", "")
	if dErr != nil || len(draftEntries) != 1 || !draftEntries[0].IsStale {
		t.Fatalf("expected stale=true after blk_2 advanced to v2, got %+v err=%+v", draftEntries, dErr)
	}

	// 4. DeleteMemory removes key cleanly.
	if delErr := st.DeleteMemory(ctx, pDraft.DocID, pDraft.InstanceID, "checklist"); delErr != nil {
		t.Fatalf("DeleteMemory failed: %+v", delErr)
	}
	after, _ := st.ReadMemory(ctx, pDraft.DocID, pDraft.InstanceID, "", "")
	if len(after) != 0 {
		t.Fatalf("expected 0 entries after DeleteMemory, got %+v", after)
	}
}

func TestGetDocsOverviewProgressAndAgents(t *testing.T) {
	ctx := context.Background()
	st := NewMemStore()
	if _, err := st.ResetDemoDocument(ctx); err != nil {
		t.Fatalf("ResetDemoDocument error: %v", err)
	}

	ov, err := st.GetDocsOverview(ctx)
	if err != nil {
		t.Fatalf("GetDocsOverview error: %v", err)
	}
	if len(ov.Docs) != 1 {
		t.Fatalf("expected 1 seeded doc in overview, got %d", len(ov.Docs))
	}
	d := ov.Docs[0]
	if d.Document.ID != "doc_demo_01" {
		t.Fatalf("expected doc_demo_01, got %s", d.Document.ID)
	}
	if d.Progress.TotalBlocks != 2 || d.Progress.LockedBlocks != 1 || d.Progress.CompletionPct != 50 {
		t.Fatalf("unexpected demo doc progress: %+v", d.Progress)
	}
	if len(d.Instances) < 2 {
		t.Fatalf("expected >=2 instances on demo doc, got %d", len(d.Instances))
	}
	if d.LastActivityAt == nil {
		t.Fatalf("expected last_activity_at to be populated")
	}
}

func TestHumanBlockAcceptWithoutLockAndLock(t *testing.T) {
	ctx := context.Background()
	st := NewMemStore()
	if _, err := st.ResetDemoDocument(ctx); err != nil {
		t.Fatalf("ResetDemoDocument error: %v", err)
	}

	accepted, err := st.HumanBlockAction(ctx, "doc_demo_01", "blk_2", HumanBlockActionInput{Action: "accept"})
	if err != nil {
		t.Fatalf("HumanBlockAction accept error: %v", err)
	}
	if accepted.Status != tools.StatusConsensus || accepted.IsConstraint {
		t.Fatalf("expected CONSENSUS without constraint lock, got status=%s is_constraint=%v", accepted.Status, accepted.IsConstraint)
	}

	locked, err := st.HumanBlockAction(ctx, "doc_demo_01", "blk_2", HumanBlockActionInput{Action: "lock"})
	if err != nil {
		t.Fatalf("HumanBlockAction lock error: %v", err)
	}
	if locked.Status != tools.StatusLocked {
		t.Fatalf("expected LOCKED after lock action, got %s", locked.Status)
	}
}

func TestDeleteBlockCleansStateAndRecordsEvent(t *testing.T) {
	ctx := context.Background()
	st := NewMemStore()
	if _, err := st.ResetDemoDocument(ctx); err != nil {
		t.Fatalf("ResetDemoDocument error: %v", err)
	}

	if err := st.DeleteBlock(ctx, "doc_demo_01", "blk_2"); err != nil {
		t.Fatalf("DeleteBlock failed: %v", err)
	}
	if err := st.DeleteBlock(ctx, "doc_demo_01", "blk_2"); err == nil {
		t.Fatalf("expected error deleting non-existent block")
	}

	snap, err := st.GetDocumentSnapshot(ctx, "doc_demo_01")
	if err != nil {
		t.Fatalf("GetDocumentSnapshot failed: %v", err)
	}
	if len(snap.Blocks) != 1 || snap.Blocks[0].ID != "blk_1" {
		t.Fatalf("expected only blk_1 to remain, got %+v", snap.Blocks)
	}
	foundDeleted := false
	for _, ev := range snap.Events {
		if ev.EventType == "BLOCK_DELETED" {
			foundDeleted = true
			break
		}
	}
	if !foundDeleted {
		t.Fatalf("expected BLOCK_DELETED audit event")
	}
}
