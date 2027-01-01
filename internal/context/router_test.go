package antctx

import (
	"context"
	"testing"

	"github.com/rakeranjan/antorc/internal/store"
	"github.com/rakeranjan/antorc/internal/tools"
)

func TestRouterOnboardingBlindVsInformedAndAutoUpgrade(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemStore()
	if _, err := st.ResetDemoDocument(ctx); err != nil {
		t.Fatalf("ResetDemoDocument error: %v", err)
	}

	drafter := tools.CallerContext{InstanceID: "inst_drafter_01", Role: "editor", Permissions: []string{"editor"}}
	rat, rErr := st.RecordRationale(ctx, drafter, "doc_demo_01", store.RecordRationaleInput{
		BlockID:   "blk_2",
		Claim:     "Initial rationale",
		Reasoning: "Should be hidden in BLIND mode",
	})
	if rErr != nil {
		t.Fatalf("RecordRationale error: %+v", rErr)
	}

	router := NewRouter(st)

	// 1. Cold start in BLIND mode -> ONBOARDING_PACK with 0 rationales/threads.
	blindPack, err := router.Assemble(ctx, "doc_demo_01", "inst_blind_01", "blk_2", ModeAuto, ReviewBlind)
	if err != nil {
		t.Fatalf("Assemble BLIND error: %v", err)
	}
	if blindPack.ModeUsed != ModeOnboardingPack || blindPack.ReviewMode != ReviewBlind {
		t.Fatalf("expected ONBOARDING_PACK + BLIND, got %+v", blindPack)
	}
	if len(blindPack.Rationales) != 0 {
		t.Fatalf("expected BLIND mode to omit peer rationales, got %d", len(blindPack.Rationales))
	}
	if len(blindPack.HardConstraints) == 0 {
		t.Fatalf("expected hard constraints in ONBOARDING_PACK")
	}

	// 2. Cold start in INFORMED mode includes peer rationales.
	informedPack, err := router.Assemble(ctx, "doc_demo_01", "inst_informed_01", "blk_2", ModeAuto, ReviewInformed)
	if err != nil {
		t.Fatalf("Assemble INFORMED error: %v", err)
	}
	if len(informedPack.Rationales) != 1 {
		t.Fatalf("expected 1 rationale in INFORMED mode, got %d", len(informedPack.Rationales))
	}

	// 3. Simulate read cursor at v1, then advance blk_2 by 4 versions (>3 gap) -> auto-upgrades DELTA to FULL_BLOCK.
	if _, tErr := st.ReadBlock(ctx, "doc_demo_01", "inst_drafter_01", "blk_2", false); tErr != nil {
		t.Fatalf("ReadBlock error: %+v", tErr)
	}
	for v := 1; v <= 4; v++ {
		if _, pErr := st.ProposeEdit(ctx, drafter, "doc_demo_01", store.ProposeEditInput{
			BlockID:         "blk_2",
			ExpectedVersion: v,
			NewContent:      "Line 1\nLine 2\nVersion " + string(rune('0'+v+1)),
			RationaleID:     rat.ID,
		}); pErr != nil {
			t.Fatalf("ProposeEdit v%d error: %+v", v, pErr)
		}
	}

	upgraded, err := router.Assemble(ctx, "doc_demo_01", "inst_drafter_01", "blk_2", ModeAuto, ReviewInformed)
	if err != nil {
		t.Fatalf("Assemble after gap>3 error: %v", err)
	}
	if upgraded.ModeUsed != ModeFullBlock || upgraded.AutoUpgradedFrom != ModeDelta {
		t.Fatalf("expected auto-upgrade DELTA -> FULL_BLOCK when gap>3, got mode=%s from=%s", upgraded.ModeUsed, upgraded.AutoUpgradedFrom)
	}
}

func TestRouterPropagatesCompletedBlockContributionsAndRationalesToFutureBlocks(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemStore()
	if _, err := st.ResetDemoDocument(ctx); err != nil {
		t.Fatalf("ResetDemoDocument error: %v", err)
	}

	drafter := tools.CallerContext{InstanceID: "inst_drafter_01", AgentName: "drafter", Role: "editor", Permissions: []string{"editor"}}
	reviewer := tools.CallerContext{InstanceID: "inst_sec_01", AgentName: "sec-reviewer", Role: "reviewer_with_veto", Permissions: []string{"reviewer_with_veto"}}

	rat, rErr := st.RecordRationale(ctx, drafter, "doc_demo_01", store.RecordRationaleInput{
		BlockID:   "blk_2",
		Claim:     "Adopt jittered exponential backoff",
		Reasoning: "Prevents synchronized retry spikes across tenants.",
	})
	if rErr != nil {
		t.Fatalf("RecordRationale error: %+v", rErr)
	}
	if _, pErr := st.ProposeEdit(ctx, drafter, "doc_demo_01", store.ProposeEditInput{
		BlockID:         "blk_2",
		ExpectedVersion: 1,
		NewContent:      "Use async workers + full jitter.",
		Summary:         "Async retry design",
		RationaleID:     rat.ID,
	}); pErr != nil {
		t.Fatalf("ProposeEdit error: %+v", pErr)
	}
	if _, vErr := st.VoteResolve(ctx, reviewer, "doc_demo_01", store.VoteResolveInput{
		BlockID:      "blk_2",
		BlockVersion: 2,
		Vote:         "APPROVE",
	}); vErr != nil {
		t.Fatalf("VoteResolve error: %+v", vErr)
	}

	// Add two continuation blocks: blkA explicitly depends_on blk_2; blkB relies on auto-prior propagation.
	blkA, err := st.AddBlock(ctx, "doc_demo_01", store.BlockInput{
		Title:     "Continuation Linked",
		Content:   "Follow-up draft",
		DependsOn: []string{"blk_2"},
	})
	if err != nil {
		t.Fatalf("AddBlock linked error: %v", err)
	}
	blkB, err := st.AddBlock(ctx, "doc_demo_01", store.BlockInput{
		Title:   "Continuation Sequential",
		Content: "Sequential follow-up",
	})
	if err != nil {
		t.Fatalf("AddBlock sequential error: %v", err)
	}

	router := NewRouter(st)

	packA, err := router.Assemble(ctx, "doc_demo_01", "inst_drafter_01", blkA.ID, ModeAuto, ReviewInformed)
	if err != nil {
		t.Fatalf("Assemble blkA error: %v", err)
	}
	if len(packA.DependsOnContext) != 1 || packA.DependsOnContext[0].BlockID != "blk_2" {
		t.Fatalf("expected blk_2 in DependsOnContext, got %+v", packA.DependsOnContext)
	}
	dep := packA.DependsOnContext[0]
	if dep.Status != tools.StatusConsensus || len(dep.Rationales) != 1 || len(dep.Contributors) < 2 {
		t.Fatalf("expected status=CONSENSUS, 1 rationale, and >=2 contributors (drafter + reviewer), got %+v", dep)
	}

	packB, err := router.Assemble(ctx, "doc_demo_01", "inst_drafter_01", blkB.ID, ModeAuto, ReviewInformed)
	if err != nil {
		t.Fatalf("Assemble blkB error: %v", err)
	}
	if len(packB.PriorCompletedBlocks) != 1 || packB.PriorCompletedBlocks[0].BlockID != "blk_2" {
		t.Fatalf("expected blk_2 in PriorCompletedBlocks when not explicitly linked, got %+v", packB.PriorCompletedBlocks)
	}
	if len(packB.PriorCompletedBlocks[0].Contributors) < 2 || len(packB.PriorCompletedBlocks[0].Rationales) != 1 {
		t.Fatalf("expected contributors and rationales on PriorCompletedBlocks, got %+v", packB.PriorCompletedBlocks[0])
	}
}
