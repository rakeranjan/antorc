package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rakeranjan/antorc/internal/llm"
)

// BlockStatus mirrors the PostgreSQL block_status enum.
type BlockStatus string

const (
	StatusDraft       BlockStatus = "DRAFT"
	StatusUnderReview BlockStatus = "UNDER_REVIEW"
	StatusContested   BlockStatus = "CONTESTED"
	StatusConsensus   BlockStatus = "CONSENSUS"
	StatusEscalated   BlockStatus = "ESCALATED"
	StatusLocked      BlockStatus = "LOCKED"
)

// Block represents an OCC-versioned document section in the Phase 1 mock store.
type Block struct {
	ID                string      `json:"id"`
	Title             string      `json:"title"`
	BlockType         string      `json:"block_type"`
	Content           string      `json:"content"`
	Version           int         `json:"version"`
	LastAuthorInstID  string      `json:"last_author_instance_id,omitempty"`
	Status            BlockStatus `json:"status"`
	IsConstraint      bool        `json:"is_constraint"`
	DecisionSummary   string      `json:"decision_summary,omitempty"`
	DebateRound       int         `json:"debate_round"`
	MaxDebateRounds   int         `json:"max_debate_rounds"`
	RequiredApprovals int         `json:"required_approvals"`
}

// Rationale represents a structured reasoning artifact (thought_rationales).
type Rationale struct {
	ID                   string     `json:"id"`
	BlockID              string     `json:"block_id"`
	InstanceID           string     `json:"instance_id"`
	Claim                string     `json:"claim"`
	Reasoning            string     `json:"reasoning"`
	Evidence             []Evidence `json:"evidence,omitempty"`
	AlternativesRejected []string   `json:"alternatives_rejected,omitempty"`
	Confidence           float64    `json:"confidence"`
	CreatedAt            time.Time  `json:"created_at"`
}

// Evidence links a rationale claim to supporting references.
type Evidence struct {
	Source  string `json:"source"`
	Snippet string `json:"snippet"`
}

// Comment represents an inline critique thread on a block.
type Comment struct {
	ID           string    `json:"id"`
	BlockID      string    `json:"block_id"`
	BaseVersion  int       `json:"base_version"`
	InstanceID   string    `json:"instance_id"`
	Content      string    `json:"content"`
	QuotedAnchor string    `json:"quoted_anchor,omitempty"`
	RationaleID  string    `json:"rationale_id,omitempty"`
	Mentions     []Mention `json:"mentions,omitempty"`
	Resolved     bool      `json:"resolved"`
	CreatedAt    time.Time `json:"created_at"`
}

// Mention represents a structured @mention handoff attached to a comment.
type Mention struct {
	Target         string `json:"target"`
	Reason         string `json:"reason"`
	ExpectedAction string `json:"expected_action"`
}

// Vote represents a version-scoped consensus vote on a block.
type Vote struct {
	BlockID      string    `json:"block_id"`
	BlockVersion int       `json:"block_version"`
	InstanceID   string    `json:"instance_id"`
	Vote         string    `json:"vote"`
	RationaleID  string    `json:"rationale_id,omitempty"`
	Superseded   bool      `json:"superseded"`
	CreatedAt    time.Time `json:"created_at"`
}

// Snapshot captures the state of the in-memory document for inspection and testing.
type Snapshot struct {
	DocID      string      `json:"doc_id"`
	Title      string      `json:"title"`
	Goal       string      `json:"goal"`
	Blocks     []Block     `json:"blocks"`
	Rationales []Rationale `json:"rationales"`
	Comments   []Comment   `json:"comments"`
	Votes      []Vote      `json:"votes"`
}

// MockDocStore is a thread-safe in-memory implementation of AntOrc's Phase 1/2
// collaboration tools with real OCC version checks.
type MockDocStore struct {
	mu         sync.RWMutex
	docID      string
	title      string
	goal       string
	blocks     map[string]*Block
	blockOrder []string
	rationales map[string]*Rationale
	ratOrder   []string
	comments   []*Comment
	votes      []*Vote
	seq        int
}

// NewMockDocStore creates an empty document store.
func NewMockDocStore(docID, title, goal string) *MockDocStore {
	return &MockDocStore{
		docID:      docID,
		title:      title,
		goal:       goal,
		blocks:     make(map[string]*Block),
		rationales: make(map[string]*Rationale),
	}
}

// SeedDemoDoc initializes a realistic two-block engineering spec for Phase 1 demos.
func SeedDemoDoc() *MockDocStore {
	s := NewMockDocStore(
		"doc_demo_01",
		"Resilient Webhook Delivery Subsystem",
		"Design an idempotent, congestion-safe webhook retry subsystem that guarantees p99 < 5s and zero duplicate charges.",
	)
	s.AddBlock(Block{
		ID:                "blk_1",
		Title:             "Scope, SLAs & Hard Constraints",
		BlockType:         "CONSTRAINT",
		Content:           "1. End-to-end delivery p99 must stay under 5 seconds for healthy endpoints.\n2. Zero duplicate side effects (strict idempotency keys required).\n3. Must protect downstream partners against thundering-herd retry storms.",
		Version:           2,
		Status:            StatusLocked,
		IsConstraint:      true,
		DecisionSummary:   "p99 < 5s, strict idempotency keys, and jittered anti-thundering-herd retries are mandatory.",
		RequiredApprovals: 1,
	})
	s.AddBlock(Block{
		ID:                "blk_2",
		Title:             "Webhook Retry Loop Design",
		BlockType:         "PARAGRAPH",
		Content:           "Current draft: On HTTP 5xx or timeout, sleep a fixed 5 seconds and retry up to 5 times directly inside the request goroutine.",
		Version:           1,
		Status:            StatusDraft,
		IsConstraint:      false,
		MaxDebateRounds:   3,
		RequiredApprovals: 1,
	})
	return s
}

// AddBlock inserts or replaces a block in deterministic order.
func (s *MockDocStore) AddBlock(b Block) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b.Version <= 0 {
		b.Version = 1
	}
	if b.MaxDebateRounds <= 0 {
		b.MaxDebateRounds = 3
	}
	if b.RequiredApprovals <= 0 {
		b.RequiredApprovals = 1
	}
	if _, exists := s.blocks[b.ID]; !exists {
		s.blockOrder = append(s.blockOrder, b.ID)
	}
	cp := b
	s.blocks[b.ID] = &cp
}

// Snapshot returns a deep copy of the document state.
func (s *MockDocStore) Snapshot() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := Snapshot{
		DocID:      s.docID,
		Title:      s.title,
		Goal:       s.goal,
		Blocks:     make([]Block, 0, len(s.blockOrder)),
		Rationales: make([]Rationale, 0, len(s.ratOrder)),
		Comments:   make([]Comment, 0, len(s.comments)),
		Votes:      make([]Vote, 0, len(s.votes)),
	}
	for _, id := range s.blockOrder {
		out.Blocks = append(out.Blocks, *s.blocks[id])
	}
	for _, id := range s.ratOrder {
		out.Rationales = append(out.Rationales, *s.rationales[id])
	}
	for _, c := range s.comments {
		out.Comments = append(out.Comments, *c)
	}
	for _, v := range s.votes {
		out.Votes = append(out.Votes, *v)
	}
	return out
}

// DefinitionsForRole returns the MCP-aligned tool schemas exposed to an agent role.
func DefinitionsForRole(role string) []llm.ToolDefinition {
	return DefinitionsForCaller(role, nil)
}

// DefinitionsForCaller returns tool schemas scoped by both role and explicit permissions
// (such as duckdb_reader for read-only DuckDB queries).
func DefinitionsForCaller(role string, permissions []string) []llm.ToolDefinition {
	all := allToolDefinitions()
	var defs []llm.ToolDefinition
	switch role {
	case "viewer":
		defs = filterTools(all, "get_doc_outline", "read_block", "read_block_rationale", "list_pending_mentions", "request_token_grant", "read_memory")
	case "commenter":
		defs = filterTools(all, "get_doc_outline", "read_block", "record_rationale", "read_block_rationale", "add_comment", "vote_resolve", "list_pending_mentions", "resolve_mention", "request_token_grant", "read_memory", "write_memory", "delete_memory")
	case "doc_steward":
		defs = filterTools(all, "get_doc_outline", "read_block", "read_block_rationale", "add_comment", "list_pending_mentions", "resolve_mention", "request_token_grant", "steward_compact_thread", "update_decision_summary", "read_memory", "write_memory", "delete_memory")
	default:
		defs = all
	}
	if slices.Contains(permissions, "duckdb_reader") {
		defs = append(defs, DuckDBToolDefinitions()...)
	}
	if slices.Contains(permissions, "web_reader") {
		defs = append(defs, WebToolDefinitions()...)
	}
	return defs
}

// DefinitionsForRole implements Executor.
func (s *MockDocStore) DefinitionsForRole(role string) []llm.ToolDefinition {
	return DefinitionsForRole(role)
}

// DefinitionsForCaller implements Executor.
func (s *MockDocStore) DefinitionsForCaller(role string, permissions []string) []llm.ToolDefinition {
	return DefinitionsForCaller(role, permissions)
}

// Execute dispatches a tool call against the in-memory store.
func (s *MockDocStore) Execute(ctx context.Context, caller CallerContext, name string, args json.RawMessage) Envelope {
	switch name {
	case "get_doc_outline":
		return s.getDocOutline(args)
	case "read_block":
		return s.readBlock(args)
	case "record_rationale":
		return s.recordRationale(caller, args)
	case "read_block_rationale":
		return s.readBlockRationale(args)
	case "propose_edit":
		return s.proposeEdit(caller, args)
	case "add_comment":
		return s.addComment(caller, args)
	case "vote_resolve":
		return s.voteResolve(caller, args)
	case "list_duckdb_tables":
		return NewDuckDBRunner(DuckDBConfigFromEnv()).ListTables(context.Background(), caller, args)
	case "query_duckdb":
		return NewDuckDBRunner(DuckDBConfigFromEnv()).Query(context.Background(), caller, args)
	case "search_web":
		return NewWebRunner(WebConfigFromEnv(), nil).Search(ctx, caller, args)
	case "fetch_web_page":
		return NewWebRunner(WebConfigFromEnv(), nil).Fetch(ctx, caller, args)
	default:
		return Failure(ErrValidation, fmt.Sprintf("unknown tool %q", name), false, "Call one of the tools declared in your tool definitions.", nil)
	}
}

func (s *MockDocStore) nextID(prefix string) string {
	s.seq++
	return fmt.Sprintf("%s_%03d", prefix, s.seq)
}

func (s *MockDocStore) getDocOutline(args json.RawMessage) Envelope {
	var in struct {
		IncludeSummaries *bool `json:"include_summaries"`
	}
	if len(args) > 0 && string(args) != "null" {
		if err := json.Unmarshal(args, &in); err != nil {
			return Failure(ErrValidation, "invalid arguments: "+err.Error(), false, "", nil)
		}
	}
	includeSummaries := true
	if in.IncludeSummaries != nil {
		includeSummaries = *in.IncludeSummaries
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	type outlineBlock struct {
		ID                 string      `json:"id"`
		Title              string      `json:"title"`
		BlockType          string      `json:"block_type"`
		Version            int         `json:"version"`
		Status             BlockStatus `json:"status"`
		IsConstraint       bool        `json:"is_constraint"`
		DecisionSummary    string      `json:"decision_summary,omitempty"`
		UnresolvedComments int         `json:"unresolved_comments"`
	}
	items := make([]outlineBlock, 0, len(s.blockOrder))
	for _, id := range s.blockOrder {
		b := s.blocks[id]
		unresolved := 0
		for _, c := range s.comments {
			if c.BlockID == b.ID && !c.Resolved {
				unresolved++
			}
		}
		summary := ""
		if includeSummaries {
			summary = b.DecisionSummary
		}
		items = append(items, outlineBlock{
			ID:                 b.ID,
			Title:              b.Title,
			BlockType:          b.BlockType,
			Version:            b.Version,
			Status:             b.Status,
			IsConstraint:       b.IsConstraint,
			DecisionSummary:    summary,
			UnresolvedComments: unresolved,
		})
	}
	return Success(map[string]any{
		"doc_id": s.docID,
		"title":  s.title,
		"goal":   s.goal,
		"blocks": items,
	})
}

func (s *MockDocStore) readBlock(args json.RawMessage) Envelope {
	var in struct {
		BlockID                  string `json:"block_id"`
		Mode                     string `json:"mode"`
		IncludeUnresolvedThreads *bool  `json:"include_unresolved_threads"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return Failure(ErrValidation, "invalid arguments: "+err.Error(), false, "", nil)
	}
	if strings.TrimSpace(in.BlockID) == "" {
		return Failure(ErrValidation, "block_id is required", false, "", nil)
	}
	includeThreads := true
	if in.IncludeUnresolvedThreads != nil {
		includeThreads = *in.IncludeUnresolvedThreads
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	b, ok := s.blocks[in.BlockID]
	if !ok {
		return Failure(ErrNotFound, fmt.Sprintf("block %q not found", in.BlockID), false, "Call get_doc_outline to list valid block IDs.", nil)
	}

	var threads []Comment
	if includeThreads {
		for _, c := range s.comments {
			if c.BlockID == b.ID && !c.Resolved {
				threads = append(threads, *c)
			}
		}
	}

	var activeVotes []Vote
	for _, v := range s.votes {
		if v.BlockID == b.ID && v.BlockVersion == b.Version && !v.Superseded {
			activeVotes = append(activeVotes, *v)
		}
	}

	return Success(map[string]any{
		"block_id":           b.ID,
		"title":              b.Title,
		"version":            b.Version,
		"status":             b.Status,
		"is_constraint":      b.IsConstraint,
		"context_mode_used":  "FULL_BLOCK",
		"content":            b.Content,
		"unresolved_threads": threads,
		"active_votes":       activeVotes,
	})
}

func (s *MockDocStore) recordRationale(caller CallerContext, args json.RawMessage) Envelope {
	var in struct {
		BlockID              string     `json:"block_id"`
		Claim                string     `json:"claim"`
		Reasoning            string     `json:"reasoning"`
		Evidence             []Evidence `json:"evidence"`
		AlternativesRejected []string   `json:"alternatives_rejected"`
		Confidence           *float64   `json:"confidence"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return Failure(ErrValidation, "invalid arguments: "+err.Error(), false, "", nil)
	}
	if strings.TrimSpace(in.BlockID) == "" || strings.TrimSpace(in.Claim) == "" || strings.TrimSpace(in.Reasoning) == "" {
		return Failure(ErrValidation, "block_id, claim, and reasoning are required", false, "", nil)
	}
	if len(in.Claim) > 280 {
		return Failure(ErrValidation, "claim exceeds 280 characters", false, "Shorten claim to <= 280 characters.", nil)
	}

	confidence := 0.85
	if in.Confidence != nil {
		confidence = *in.Confidence
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.blocks[in.BlockID]; !ok {
		return Failure(ErrNotFound, fmt.Sprintf("block %q not found", in.BlockID), false, "Call get_doc_outline first.", nil)
	}
	id := s.nextID("rat")
	rat := &Rationale{
		ID:                   id,
		BlockID:              in.BlockID,
		InstanceID:           caller.InstanceID,
		Claim:                in.Claim,
		Reasoning:            in.Reasoning,
		Evidence:             in.Evidence,
		AlternativesRejected: in.AlternativesRejected,
		Confidence:           confidence,
		CreatedAt:            time.Now().UTC(),
	}
	s.rationales[id] = rat
	s.ratOrder = append(s.ratOrder, id)

	return Success(map[string]any{
		"rationale_id": id,
	})
}

func (s *MockDocStore) readBlockRationale(args json.RawMessage) Envelope {
	var in struct {
		BlockID string `json:"block_id"`
		Limit   int    `json:"limit"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return Failure(ErrValidation, "invalid arguments: "+err.Error(), false, "", nil)
	}
	if strings.TrimSpace(in.BlockID) == "" {
		return Failure(ErrValidation, "block_id is required", false, "", nil)
	}
	limit := in.Limit
	if limit <= 0 || limit > 20 {
		limit = 5
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	if _, ok := s.blocks[in.BlockID]; !ok {
		return Failure(ErrNotFound, fmt.Sprintf("block %q not found", in.BlockID), false, "", nil)
	}
	matched := make([]Rationale, 0, limit)
	for i := len(s.ratOrder) - 1; i >= 0 && len(matched) < limit; i-- {
		r := s.rationales[s.ratOrder[i]]
		if r.BlockID == in.BlockID {
			matched = append(matched, *r)
		}
	}
	return Success(map[string]any{
		"block_id":   in.BlockID,
		"rationales": matched,
	})
}

func (s *MockDocStore) proposeEdit(caller CallerContext, args json.RawMessage) Envelope {
	if !hasAnyRole(caller, "editor", "suggester") {
		return Failure(ErrForbiddenRole, fmt.Sprintf("role %q cannot call propose_edit", caller.Role), false, "Use add_comment or vote_resolve instead.", nil)
	}

	var in struct {
		BlockID         string `json:"block_id"`
		ExpectedVersion int    `json:"expected_version"`
		NewContent      string `json:"new_content"`
		Summary         string `json:"summary"`
		RationaleID     string `json:"rationale_id"`
		SubmitForReview *bool  `json:"submit_for_review"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return Failure(ErrValidation, "invalid arguments: "+err.Error(), false, "", nil)
	}
	if strings.TrimSpace(in.BlockID) == "" || in.ExpectedVersion <= 0 || strings.TrimSpace(in.NewContent) == "" || strings.TrimSpace(in.RationaleID) == "" {
		return Failure(ErrValidation, "block_id, expected_version (>0), new_content, and rationale_id are required", false, "Call record_rationale first, then pass rationale_id and expected_version.", nil)
	}

	submit := true
	if in.SubmitForReview != nil {
		submit = *in.SubmitForReview
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	b, ok := s.blocks[in.BlockID]
	if !ok {
		return Failure(ErrNotFound, fmt.Sprintf("block %q not found", in.BlockID), false, "", nil)
	}
	if _, ok := s.rationales[in.RationaleID]; !ok {
		return Failure(ErrValidation, fmt.Sprintf("rationale_id %q not found", in.RationaleID), true, "Call record_rationale before propose_edit.", nil)
	}
	if b.Status == StatusLocked || b.IsConstraint {
		return Failure(ErrInvalidState, fmt.Sprintf("block %q is %s and immutable to agents", b.ID, b.Status), false, "Leave an add_comment for the human Owner instead of editing a LOCKED block.", nil)
	}
	if b.Status == StatusConsensus {
		return Failure(ErrInvalidState, fmt.Sprintf("block %q already reached CONSENSUS", b.ID), false, "Leave a comment for the human Owner instead of mutating a consensus block.", nil)
	}
	if b.Status == StatusEscalated {
		return Failure(ErrDeadlockEscalated, fmt.Sprintf("block %q is ESCALATED and paused awaiting human intervention", b.ID), false, "Stop editing and wait for human resolution.", nil)
	}

	// OCC Compare-And-Swap check.
	if b.Version != in.ExpectedVersion {
		return Failure(
			ErrConflictOCC,
			fmt.Sprintf("Block version mismatch: expected %d, current is %d.", in.ExpectedVersion, b.Version),
			true,
			fmt.Sprintf("Re-evaluate your proposal against latest_content and resubmit with expected_version: %d, or attach feedback via add_comment.", b.Version),
			map[string]any{
				"block_id":            b.ID,
				"expected_version":    in.ExpectedVersion,
				"current_version":     b.Version,
				"latest_content":      b.Content,
				"diff_since_expected": simpleLineDiff(in.NewContent, b.Content),
			},
		)
	}

	if b.Status == StatusContested && b.DebateRound >= b.MaxDebateRounds {
		b.Status = StatusEscalated
		return Failure(ErrDeadlockEscalated, "max_debate_rounds reached; block transitioned to ESCALATED", false, "Wait for human decision.", nil)
	}

	oldContent := b.Content
	b.Content = in.NewContent
	b.Version++
	b.LastAuthorInstID = caller.InstanceID
	if submit {
		b.Status = StatusUnderReview
		if b.DebateRound == 0 {
			b.DebateRound = 1
		}
	}

	// Mark prior version votes as superseded.
	for _, v := range s.votes {
		if v.BlockID == b.ID && v.BlockVersion < b.Version {
			v.Superseded = true
		}
	}

	return Success(map[string]any{
		"block_id":    b.ID,
		"new_version": b.Version,
		"status":      b.Status,
		"diff":        simpleLineDiff(oldContent, b.Content),
	})
}

func (s *MockDocStore) addComment(caller CallerContext, args json.RawMessage) Envelope {
	if hasExactRole(caller, "viewer") {
		return Failure(ErrForbiddenRole, "viewer role cannot add comments", false, "", nil)
	}

	var in struct {
		BlockID      string    `json:"block_id"`
		BaseVersion  int       `json:"base_version"`
		Content      string    `json:"content"`
		QuotedAnchor string    `json:"quoted_anchor"`
		RationaleID  string    `json:"rationale_id"`
		Mentions     []Mention `json:"mentions"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return Failure(ErrValidation, "invalid arguments: "+err.Error(), false, "", nil)
	}
	if strings.TrimSpace(in.BlockID) == "" || in.BaseVersion <= 0 || strings.TrimSpace(in.Content) == "" {
		return Failure(ErrValidation, "block_id, base_version (>0), and content are required", false, "", nil)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.blocks[in.BlockID]; !ok {
		return Failure(ErrNotFound, fmt.Sprintf("block %q not found", in.BlockID), false, "", nil)
	}
	if in.RationaleID != "" {
		if _, ok := s.rationales[in.RationaleID]; !ok {
			return Failure(ErrValidation, fmt.Sprintf("rationale_id %q not found", in.RationaleID), true, "", nil)
		}
	}

	id := s.nextID("cmt")
	c := &Comment{
		ID:           id,
		BlockID:      in.BlockID,
		BaseVersion:  in.BaseVersion,
		InstanceID:   caller.InstanceID,
		Content:      in.Content,
		QuotedAnchor: in.QuotedAnchor,
		RationaleID:  in.RationaleID,
		Mentions:     in.Mentions,
		CreatedAt:    time.Now().UTC(),
	}
	s.comments = append(s.comments, c)

	return Success(map[string]any{
		"comment_id": id,
		"block_id":   in.BlockID,
	})
}

func (s *MockDocStore) voteResolve(caller CallerContext, args json.RawMessage) Envelope {
	if hasExactRole(caller, "viewer") {
		return Failure(ErrForbiddenRole, "viewer role cannot vote", false, "", nil)
	}

	var in struct {
		BlockID      string `json:"block_id"`
		BlockVersion int    `json:"block_version"`
		Vote         string `json:"vote"`
		RationaleID  string `json:"rationale_id"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return Failure(ErrValidation, "invalid arguments: "+err.Error(), false, "", nil)
	}
	vote := strings.ToUpper(strings.TrimSpace(in.Vote))
	if !slices.Contains([]string{"APPROVE", "OBJECT", "VETO", "ABSTAIN"}, vote) {
		return Failure(ErrValidation, fmt.Sprintf("invalid vote %q; must be APPROVE, OBJECT, VETO, or ABSTAIN", in.Vote), false, "", nil)
	}
	if vote == "VETO" && !hasAnyRole(caller, "reviewer_with_veto") {
		return Failure(ErrForbiddenRole, fmt.Sprintf("role %q cannot cast VETO", caller.Role), false, "Cast OBJECT instead.", nil)
	}
	if (vote == "OBJECT" || vote == "VETO") && strings.TrimSpace(in.RationaleID) == "" {
		return Failure(ErrValidation, "rationale_id is required when voting OBJECT or VETO", true, "Call record_rationale first, then pass rationale_id.", nil)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	b, ok := s.blocks[in.BlockID]
	if !ok {
		return Failure(ErrNotFound, fmt.Sprintf("block %q not found", in.BlockID), false, "", nil)
	}
	if in.RationaleID != "" {
		if _, ok := s.rationales[in.RationaleID]; !ok {
			return Failure(ErrValidation, fmt.Sprintf("rationale_id %q not found", in.RationaleID), true, "", nil)
		}
	}
	if in.BlockVersion != b.Version {
		return Failure(ErrConflictOCC, fmt.Sprintf("cannot vote on version %d; current version is %d", in.BlockVersion, b.Version), true, fmt.Sprintf("Call read_block and vote on version %d.", b.Version), map[string]any{
			"current_version": b.Version,
		})
	}
	if vote == "APPROVE" && b.LastAuthorInstID != "" && b.LastAuthorInstID == caller.InstanceID {
		return Failure(ErrForbiddenRole, "author instance cannot self-approve its own version", false, "Request a peer reviewer to vote.", nil)
	}

	// Upsert vote for (block_id, block_version, instance_id).
	updated := false
	for _, v := range s.votes {
		if v.BlockID == b.ID && v.BlockVersion == b.Version && v.InstanceID == caller.InstanceID && !v.Superseded {
			v.Vote = vote
			v.RationaleID = in.RationaleID
			v.CreatedAt = time.Now().UTC()
			updated = true
			break
		}
	}
	if !updated {
		s.votes = append(s.votes, &Vote{
			BlockID:      b.ID,
			BlockVersion: b.Version,
			InstanceID:   caller.InstanceID,
			Vote:         vote,
			RationaleID:  in.RationaleID,
			CreatedAt:    time.Now().UTC(),
		})
	}

	approvals := 0
	vetoes := 0
	objections := 0
	for _, v := range s.votes {
		if v.BlockID == b.ID && v.BlockVersion == b.Version && !v.Superseded {
			switch v.Vote {
			case "APPROVE":
				approvals++
			case "VETO":
				vetoes++
			case "OBJECT":
				objections++
			}
		}
	}

	switch {
	case vetoes > 0 || objections > 0:
		b.Status = StatusContested
		b.DebateRound++
	case approvals >= b.RequiredApprovals:
		b.Status = StatusConsensus
	default:
		if b.Status == StatusDraft {
			b.Status = StatusUnderReview
		}
	}

	return Success(map[string]any{
		"block_id":           b.ID,
		"block_version":      b.Version,
		"new_status":         b.Status,
		"approvals_current":  approvals,
		"approvals_required": b.RequiredApprovals,
		"active_vetoes":      vetoes,
	})
}

func hasExactRole(caller CallerContext, role string) bool {
	return strings.EqualFold(caller.Role, role)
}

func hasAnyRole(caller CallerContext, roles ...string) bool {
	for _, r := range roles {
		if strings.EqualFold(caller.Role, r) || slices.Contains(caller.Permissions, r) {
			return true
		}
	}
	return false
}

func simpleLineDiff(before, after string) string {
	oldLines := strings.Split(strings.TrimSpace(before), "\n")
	newLines := strings.Split(strings.TrimSpace(after), "\n")
	var sb strings.Builder
	for _, l := range oldLines {
		if !slices.Contains(newLines, l) {
			sb.WriteString("- " + l + "\n")
		}
	}
	for _, l := range newLines {
		if !slices.Contains(oldLines, l) {
			sb.WriteString("+ " + l + "\n")
		}
	}
	return strings.TrimSpace(sb.String())
}

func filterTools(all []llm.ToolDefinition, allowed ...string) []llm.ToolDefinition {
	out := make([]llm.ToolDefinition, 0, len(allowed))
	for _, t := range all {
		if slices.Contains(allowed, t.Function.Name) {
			out = append(out, t)
		}
	}
	return out
}

func allToolDefinitions() []llm.ToolDefinition {
	return []llm.ToolDefinition{
		toolDef("get_doc_outline", "Return a lightweight map of all document blocks, versions, and statuses.", `{
			"type": "object",
			"properties": {
				"include_summaries": {"type": "boolean", "description": "Include decision_summary per block (default true)"}
			}
		}`),
		toolDef("read_block", "Read full canonical block content, current version, unresolved comment threads, and active votes.", `{
			"type": "object",
			"required": ["block_id"],
			"properties": {
				"block_id": {"type": "string"},
				"mode": {"type": "string", "enum": ["AUTO", "DELTA", "FULL_BLOCK"]},
				"include_unresolved_threads": {"type": "boolean"}
			}
		}`),
		toolDef("record_rationale", "Record structured reasoning (claim, reasoning, evidence, rejected alternatives) before editing or objecting.", `{
			"type": "object",
			"required": ["block_id", "claim", "reasoning"],
			"properties": {
				"block_id": {"type": "string"},
				"claim": {"type": "string", "description": "Concise claim (max 280 chars)"},
				"reasoning": {"type": "string"},
				"evidence": {
					"type": "array",
					"items": {
						"type": "object",
						"properties": {"source": {"type": "string"}, "snippet": {"type": "string"}}
					}
				},
				"alternatives_rejected": {"type": "array", "items": {"type": "string"}},
				"confidence": {"type": "number"}
			}
		}`),
		toolDef("read_block_rationale", "Read distilled peer rationales recorded for a block.", `{
			"type": "object",
			"required": ["block_id"],
			"properties": {
				"block_id": {"type": "string"},
				"limit": {"type": "integer"}
			}
		}`),
		toolDef("propose_edit", "Submit an OCC-checked edit to a block using expected_version and rationale_id.", `{
			"type": "object",
			"required": ["block_id", "expected_version", "new_content", "rationale_id"],
			"properties": {
				"block_id": {"type": "string"},
				"expected_version": {"type": "integer"},
				"new_content": {"type": "string"},
				"summary": {"type": "string"},
				"rationale_id": {"type": "string"},
				"submit_for_review": {"type": "boolean"}
			}
		}`),
		toolDef("add_comment", "Attach an inline comment to a block and optionally @mention another agent instance.", `{
			"type": "object",
			"required": ["block_id", "base_version", "content"],
			"properties": {
				"block_id": {"type": "string"},
				"base_version": {"type": "integer"},
				"content": {"type": "string"},
				"quoted_anchor": {"type": "string"},
				"rationale_id": {"type": "string"},
				"mentions": {
					"type": "array",
					"items": {
						"type": "object",
						"required": ["target", "reason", "expected_action"],
						"properties": {
							"target": {"type": "string"},
							"reason": {"type": "string"},
							"expected_action": {"type": "string", "enum": ["REVIEW_OR_COMMENT", "AMEND", "APPROVE", "SECOND_OPINION"]}
						}
					}
				}
			}
		}`),
		toolDef("vote_resolve", "Cast a version-scoped consensus vote (APPROVE, OBJECT, VETO, ABSTAIN). OBJECT and VETO require rationale_id.", `{
			"type": "object",
			"required": ["block_id", "block_version", "vote"],
			"properties": {
				"block_id": {"type": "string"},
				"block_version": {"type": "integer"},
				"vote": {"type": "string", "enum": ["APPROVE", "OBJECT", "VETO", "ABSTAIN"]},
				"rationale_id": {"type": "string"}
			}
		}`),
		toolDef("list_pending_mentions", "Pull-mode inbox check returning CLAIMED mentions with an atomic lease lock.", `{
			"type": "object",
			"properties": {
				"limit": {"type": "integer"}
			}
		}`),
		toolDef("resolve_mention", "Mark a claimed mention as RESOLVED after handling it.", `{
			"type": "object",
			"required": ["mention_id"],
			"properties": {
				"mention_id": {"type": "string"}
			}
		}`),
		toolDef("request_token_grant", "Pause the instance in PAUSED_AWAITING_BUDGET and request additional tokens from the human Owner.", `{
			"type": "object",
			"required": ["requested_tokens", "scope", "justification"],
			"properties": {
				"requested_tokens": {"type": "integer"},
				"scope": {"type": "string"},
				"block_id": {"type": "string"},
				"justification": {"type": "string"}
			}
		}`),
		toolDef("steward_compact_thread", "Propose a Doc Steward preview card to archive resolved events out of active context (never deletes events).", `{
			"type": "object",
			"required": ["block_id", "compacted_summary"],
			"properties": {
				"block_id": {"type": "string"},
				"event_ids": {"type": "array", "items": {"type": "integer"}},
				"compacted_summary": {"type": "string"},
				"rationale": {"type": "string"}
			}
		}`),
		toolDef("update_decision_summary", "Update the 1-2 line decision_summary used in outline_digest and ONBOARDING_PACK briefings.", `{
			"type": "object",
			"required": ["block_id", "decision_summary"],
			"properties": {
				"block_id": {"type": "string"},
				"decision_summary": {"type": "string"},
				"is_constraint": {"type": "boolean"}
			}
		}`),
		toolDef("read_memory", "Read your private cross-turn working memory for this agent instance (strictly tool-pulled).", `{
			"type": "object",
			"properties": {
				"key": {"type": "string", "description": "Specific memory key to read (omit to list all keys and values)"},
				"block_id": {"type": "string", "description": "Optional block_id filter"}
			}
		}`),
		toolDef("write_memory", "Persist a concise note in your private instance working memory across turns (max 20 keys, 4096 bytes each).", `{
			"type": "object",
			"required": ["key", "value"],
			"properties": {
				"key": {"type": "string"},
				"value": {"type": "string"},
				"block_id": {"type": "string", "description": "Optional block_id to track version staleness"}
			}
		}`),
		toolDef("delete_memory", "Delete an obsolete key from your private instance working memory.", `{
			"type": "object",
			"required": ["key"],
			"properties": {
				"key": {"type": "string"}
			}
		}`),
	}
}

func toolDef(name, description, paramsJSON string) llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDef{
			Name:        name,
			Description: description,
			Parameters:  json.RawMessage(paramsJSON),
		},
	}
}
