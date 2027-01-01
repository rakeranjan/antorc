package antctx

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/rakeranjan/antorc/internal/store"
	"github.com/rakeranjan/antorc/internal/tools"
)

// Context modes from Section 3.8.
const (
	ModeAuto           = "AUTO"
	ModeDelta          = "DELTA"
	ModeFullBlock      = "FULL_BLOCK"
	ModeOnboardingPack = "ONBOARDING_PACK"
)

// Review modes for multi-model second opinions.
const (
	ReviewBlind    = "BLIND"
	ReviewInformed = "INFORMED"
)

// ContributorSummary records an agent or human contribution on an upstream block.
type ContributorSummary struct {
	InstanceID string   `json:"instance_id"`
	AgentName  string   `json:"agent_name,omitempty"`
	Role       string   `json:"role,omitempty"`
	Actions    []string `json:"actions"`
}

// DependencyContext bundles changed constraint/dependency diffs, contributors, and rationales.
type DependencyContext struct {
	BlockID         string               `json:"block_id"`
	Title           string               `json:"title"`
	Status          tools.BlockStatus    `json:"status,omitempty"`
	Version         int                  `json:"version"`
	DecisionSummary string               `json:"decision_summary,omitempty"`
	Content         string               `json:"content"`
	Contributors    []ContributorSummary `json:"contributors,omitempty"`
	Rationales      []tools.Rationale    `json:"rationales,omitempty"`
}

// ContextPack is the minimal, self-contained briefing assembled for an agent turn.
type ContextPack struct {
	ModeUsed             string              `json:"mode_used"`
	ReviewMode           string              `json:"review_mode"`
	AutoUpgradedFrom     string              `json:"auto_upgraded_from,omitempty"`
	DocGoal              string              `json:"doc_goal"`
	OutlineDigest        []string            `json:"outline_digest,omitempty"`
	HardConstraints      []DependencyContext `json:"hard_constraints,omitempty"`
	TargetBlockID        string              `json:"target_block_id"`
	TargetTitle          string              `json:"target_title"`
	TargetVersion        int                 `json:"target_version"`
	TargetStatus         tools.BlockStatus   `json:"target_status"`
	Content              string              `json:"content,omitempty"`
	DeltaDiff            string              `json:"delta_diff,omitempty"`
	DependsOnContext     []DependencyContext `json:"depends_on_context,omitempty"`
	PriorCompletedBlocks []DependencyContext `json:"prior_completed_blocks,omitempty"`
	Rationales           []tools.Rationale   `json:"rationales,omitempty"`
	UnresolvedThreads    []store.CommentView `json:"unresolved_threads,omitempty"`
}

// Router assembles DELTA, FULL_BLOCK, or ONBOARDING_PACK briefings with
// Blind vs. Informed isolation and automatic DELTA->FULL_BLOCK fallback.
type Router struct {
	store store.Store
}

// NewRouter creates a Context Router backed by store.Store.
func NewRouter(st store.Store) *Router {
	return &Router{store: st}
}

// Assemble builds a ContextPack for (docID, instanceID, blockID).
func (r *Router) Assemble(ctx context.Context, docID, instanceID, blockID, requestedMode, reviewMode string) (ContextPack, error) {
	snap, err := r.store.GetDocumentSnapshot(ctx, docID)
	if err != nil {
		return ContextPack{}, err
	}

	var target *store.BlockView
	blockByID := make(map[string]store.BlockView, len(snap.Blocks))
	for i := range snap.Blocks {
		b := snap.Blocks[i]
		blockByID[b.ID] = b
		if b.ID == blockID {
			target = &b
		}
	}
	if target == nil {
		return ContextPack{}, errBlockNotFound(blockID)
	}

	rm := strings.ToUpper(strings.TrimSpace(reviewMode))
	if rm != ReviewBlind {
		rm = ReviewInformed
	}

	reqMode := strings.ToUpper(strings.TrimSpace(requestedMode))
	if reqMode == "" {
		reqMode = ModeAuto
	}

	lastSeen := 0
	if instanceID != "" {
		lastSeen, _ = r.store.GetReadCursor(ctx, instanceID, blockID)
	}

	pack := ContextPack{
		ReviewMode:    rm,
		DocGoal:       snap.Document.Goal,
		TargetBlockID: target.ID,
		TargetTitle:   target.Title,
		TargetVersion: target.Version,
		TargetStatus:  target.Status,
	}

	const (
		maxUpstreamRationales = 3
		maxPriorContentRunes  = 2500
	)
	contribByBlock := buildContributorsByBlock(snap)
	buildDepCtx := func(b store.BlockView, compactPrior bool) DependencyContext {
		content := b.Content
		if compactPrior {
			runes := []rune(content)
			if len(runes) > maxPriorContentRunes {
				content = string(runes[:maxPriorContentRunes]) + "\n... [truncated; call read_block for full text]"
			}
		}
		dc := DependencyContext{
			BlockID:         b.ID,
			Title:           b.Title,
			Status:          b.Status,
			Version:         b.Version,
			DecisionSummary: b.DecisionSummary,
			Content:         content,
		}
		if rm != ReviewBlind {
			dc.Contributors = contribByBlock[b.ID]
			var rats []tools.Rationale
			for _, rat := range snap.Rationales {
				if rat.BlockID == b.ID {
					rats = append(rats, rat)
				}
			}
			slices.SortFunc(rats, func(a, b tools.Rationale) int {
				if a.CreatedAt.After(b.CreatedAt) {
					return -1
				}
				if a.CreatedAt.Before(b.CreatedAt) {
					return 1
				}
				return 0
			})
			if len(rats) > maxUpstreamRationales {
				rats = rats[:maxUpstreamRationales]
			}
			dc.Rationales = rats
		}
		return dc
	}

	included := make(map[string]bool)
	// Always include locked constraints & decision digest for orientation.
	for _, b := range snap.Blocks {
		if b.IsConstraint && b.Status == tools.StatusLocked {
			pack.HardConstraints = append(pack.HardConstraints, buildDepCtx(b, false))
			included[b.ID] = true
		}
		if b.DecisionSummary != "" && (b.Status == tools.StatusConsensus || b.Status == tools.StatusLocked) {
			pack.OutlineDigest = append(pack.OutlineDigest, b.ID+" ("+b.Title+"): "+b.DecisionSummary)
		}
	}

	// Attach explicitly linked dependency blocks with full contributions and rationales.
	for _, depID := range target.DependsOn {
		if dep, ok := blockByID[depID]; ok {
			pack.DependsOnContext = append(pack.DependsOnContext, buildDepCtx(dep, false))
			included[dep.ID] = true
		}
	}

	// Also attach preceding completed (LOCKED / CONSENSUS) blocks not already included
	// so continuation sections always inherit upstream findings, agents, and rationales.
	for _, b := range snap.Blocks {
		if b.ID == target.ID || included[b.ID] || b.OrderIndex >= target.OrderIndex {
			continue
		}
		if b.Status == tools.StatusLocked || b.Status == tools.StatusConsensus {
			pack.PriorCompletedBlocks = append(pack.PriorCompletedBlocks, buildDepCtx(b, true))
			included[b.ID] = true
		}
	}

	// Blind Review Mode omits peer rationales and unresolved threads so a second
	// opinion agent does not anchor on the first agent's bias.
	if rm != ReviewBlind {
		for _, rat := range snap.Rationales {
			if rat.BlockID == target.ID {
				pack.Rationales = append(pack.Rationales, rat)
			}
		}
		for _, cmt := range snap.Comments {
			if cmt.BlockID == target.ID && !cmt.Resolved && !cmt.Archived {
				pack.UnresolvedThreads = append(pack.UnresolvedThreads, cmt)
			}
		}
	}

	// Decide mode: Cold start -> ONBOARDING_PACK; else DELTA with auto-upgrade rule.
	if reqMode == ModeOnboardingPack || (reqMode == ModeAuto && lastSeen == 0) {
		pack.ModeUsed = ModeOnboardingPack
		pack.Content = target.Content
		return pack, nil
	}

	if reqMode == ModeFullBlock {
		pack.ModeUsed = ModeFullBlock
		pack.Content = target.Content
		return pack, nil
	}

	// Attempt DELTA mode.
	gap := target.Version - lastSeen
	if gap <= 0 {
		pack.ModeUsed = ModeDelta
		pack.DeltaDiff = "(no changes since last_seen_version)"
		return pack, nil
	}

	oldContent, histErr := r.store.GetBlockVersionContent(ctx, docID, target.ID, lastSeen)
	diff := target.LatestDiff
	if histErr == nil {
		diff = store.ComputeLineDiff(oldContent, target.Content)
	}

	// Section 3.8 Auto-Upgrade Rule:
	// Fallback from DELTA to FULL_BLOCK if version gap > 3 or savings < ~30%.
	savingsTooSmall := len(target.Content) > 0 && len(diff) >= int(float64(len(target.Content))*0.70)
	if gap > 3 || diff == "" || savingsTooSmall {
		pack.ModeUsed = ModeFullBlock
		pack.AutoUpgradedFrom = ModeDelta
		pack.Content = target.Content
		return pack, nil
	}

	pack.ModeUsed = ModeDelta
	pack.DeltaDiff = diff
	return pack, nil
}

func buildContributorsByBlock(snap store.DocumentSnapshot) map[string][]ContributorSummary {
	instInfo := make(map[string]store.InstanceView, len(snap.Instances))
	for _, iv := range snap.Instances {
		instInfo[iv.ID] = iv
	}

	type acc struct {
		summary ContributorSummary
		seenAct map[string]bool
	}
	byBlock := make(map[string]map[string]*acc)
	orderByBlock := make(map[string][]string)

	record := func(blockID, instID, action string) {
		if blockID == "" || instID == "" || action == "" {
			return
		}
		if byBlock[blockID] == nil {
			byBlock[blockID] = make(map[string]*acc)
		}
		a, ok := byBlock[blockID][instID]
		if !ok {
			cs := ContributorSummary{InstanceID: instID}
			if iv, exists := instInfo[instID]; exists {
				cs.AgentName = iv.AgentName
				cs.Role = iv.Role
			} else if instID == "human_owner" {
				cs.AgentName = "human_owner"
				cs.Role = "owner"
			}
			a = &acc{summary: cs, seenAct: make(map[string]bool)}
			byBlock[blockID][instID] = a
			orderByBlock[blockID] = append(orderByBlock[blockID], instID)
		}
		if !a.seenAct[action] {
			a.seenAct[action] = true
			a.summary.Actions = append(a.summary.Actions, action)
		}
	}

	for _, ev := range snap.Events {
		if ev.BlockID == "" {
			continue
		}
		var pMap map[string]any
		_ = json.Unmarshal(ev.Payload, &pMap)
		actor := ev.InstanceID
		if actor == "" {
			if a, ok := pMap["actor"].(string); ok {
				actor = a
			}
		}
		switch ev.EventType {
		case "EDIT":
			desc := "EDIT"
			if nv, ok := pMap["new_version"].(float64); ok && nv > 0 {
				desc = "EDIT v" + itoaSimple(int(nv))
			}
			if s, ok := pMap["summary"].(string); ok && strings.TrimSpace(s) != "" {
				desc += ": " + strings.TrimSpace(s)
			}
			record(ev.BlockID, actor, desc)
		case "HUMAN_OVERRIDE":
			act, _ := pMap["action"].(string)
			record(ev.BlockID, actor, "HUMAN_"+strings.ToUpper(act))
		case "DECISION_SUMMARY_UPDATED":
			record(ev.BlockID, actor, "DECISION_SUMMARY_UPDATED")
		}
	}
	for _, v := range snap.Votes {
		if !v.Superseded {
			record(v.BlockID, v.InstanceID, "VOTE "+v.Vote+" (v"+itoaSimple(v.BlockVersion)+")")
		}
	}
	for _, r := range snap.Rationales {
		record(r.BlockID, r.InstanceID, "RATIONALE: "+r.Claim)
	}
	for _, b := range snap.Blocks {
		if b.LastAuthorInstID != "" {
			record(b.ID, b.LastAuthorInstID, "LAST_AUTHOR (v"+itoaSimple(b.Version)+")")
		}
	}

	out := make(map[string][]ContributorSummary, len(byBlock))
	for blockID, instIDs := range orderByBlock {
		list := make([]ContributorSummary, 0, len(instIDs))
		for _, id := range instIDs {
			list = append(list, byBlock[blockID][id].summary)
		}
		out[blockID] = list
	}
	return out
}

func itoaSimple(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

type blockNotFoundErr string

func (e blockNotFoundErr) Error() string { return "block not found: " + string(e) }

func errBlockNotFound(id string) error { return blockNotFoundErr(id) }

var _ = slices.Contains[[]string, string]
