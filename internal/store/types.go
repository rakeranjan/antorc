package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/rakeranjan/antorc/internal/llm"
	"github.com/rakeranjan/antorc/internal/tools"
)

// Dev demo bearer tokens minted by EnsureDemoSeeded / ResetDemoDocument.
const (
	DemoDrafterToken  = "ant_tok_drafter_demo"
	DemoReviewerToken = "ant_tok_reviewer_demo"
)

// Governance & loop limits.
const (
	DefaultMaxHops           = 3
	DefaultMaxChurn          = 6
	MaxMemoryKeysPerInstance = 20
	MaxMemoryValueBytes      = 4096
)

// AuthPrincipal represents the authenticated (doc_id, instance_id) context
// derived strictly from api_token_hash.
type AuthPrincipal struct {
	InstanceID      string
	AgentID         string
	AgentName       string
	DocID           string
	Role            string
	Permissions     []string
	Status          string
	ReviewMode      string
	TokenCap        *int
	TokensUsed      int
	MaxStepsPerTurn int
	BlockMaxSteps   map[string]int
}

// CallerContext converts an AuthPrincipal to tools.CallerContext.
func (p AuthPrincipal) CallerContext() tools.CallerContext {
	return tools.CallerContext{
		InstanceID:  p.InstanceID,
		AgentName:   p.AgentName,
		Role:        p.Role,
		Permissions: p.Permissions,
	}
}

// Document mirrors the documents table.
type Document struct {
	ID               string    `json:"id"`
	Title            string    `json:"title"`
	Goal             string    `json:"goal"`
	TokenBudgetTotal int       `json:"token_budget_total"`
	TokenBudgetUsed  int       `json:"token_budget_used"`
	Status           string    `json:"status"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// BlockView extends tools.Block with latest diff, dependencies, and churn metadata.
type BlockView struct {
	ID                 string            `json:"id"`
	DocID              string            `json:"doc_id"`
	OrderIndex         int               `json:"order_index"`
	Title              string            `json:"title"`
	BlockType          string            `json:"block_type"`
	Content            string            `json:"content"`
	Version            int               `json:"version"`
	LastAuthorInstID   string            `json:"last_author_instance_id,omitempty"`
	Status             tools.BlockStatus `json:"status"`
	IsConstraint       bool              `json:"is_constraint"`
	DecisionSummary    string            `json:"decision_summary,omitempty"`
	DependsOn          []string          `json:"depends_on,omitempty"`
	DebateRound        int               `json:"debate_round"`
	MaxDebateRounds    int               `json:"max_debate_rounds"`
	ChurnCount         int               `json:"churn_count"`
	RequiredApprovals  int               `json:"required_approvals"`
	LatestDiff         string            `json:"latest_diff,omitempty"`
	UnresolvedComments int               `json:"unresolved_comments"`
	UpdatedAt          time.Time         `json:"updated_at"`
}

// AgentCatalogItem represents a reusable agent template stored in the orchestrator registry.
type AgentCatalogItem struct {
	ID                   string         `json:"id"`
	Name                 string         `json:"name"`
	Role                 string         `json:"role"`
	ExpertiseTags        []string       `json:"expertise_tags"`
	Description          string         `json:"description"`
	Capabilities         []string       `json:"capabilities,omitempty"`
	DefaultModelConfigID string         `json:"default_model_config_id"`
	TransportMode        string         `json:"transport_mode"`
	PushEndpointURL      string         `json:"push_endpoint_url,omitempty"`
	PushAuthSecretRef    string         `json:"push_auth_secret_ref,omitempty"`
	DefaultPermissions   []string       `json:"default_permissions"`
	SystemPrompt         string         `json:"system_prompt"`
	Status               string         `json:"status"`
	Instances            []InstanceView `json:"instances,omitempty"`
	CreatedAt            time.Time      `json:"created_at"`
}

// InstanceView summarizes an onboarded agent_instance bound to a single doc_id.
type InstanceView struct {
	ID                string         `json:"id"`
	AgentID           string         `json:"agent_id"`
	AgentName         string         `json:"agent_name"`
	ModelConfigID     string         `json:"model_config_id"`
	DocID             string         `json:"doc_id"`
	DocTitle          string         `json:"doc_title,omitempty"`
	Role              string         `json:"role"`
	ReviewMode        string         `json:"review_mode"`
	TokenCap          *int           `json:"token_cap,omitempty"`
	TokensUsed        int            `json:"tokens_used"`
	MaxStepsPerTurn   int            `json:"max_steps_per_turn"`
	BlockMaxSteps     map[string]int `json:"block_max_steps,omitempty"`
	Status            string         `json:"status"`
	DevTokenHint      string         `json:"dev_token_hint,omitempty"`
	ResumedFromInstID string         `json:"resumed_from_instance_id,omitempty"`
}

// EventRecord represents one immutable row in the events audit log.
type EventRecord struct {
	ID          int64           `json:"id"`
	DocID       string          `json:"doc_id"`
	BlockID     string          `json:"block_id,omitempty"`
	InstanceID  string          `json:"instance_id,omitempty"`
	EventType   string          `json:"event_type"`
	BaseVersion *int            `json:"base_version,omitempty"`
	Payload     json.RawMessage `json:"payload"`
	TokensUsed  int             `json:"tokens_used"`
	Archived    bool            `json:"archived"`
	CreatedAt   time.Time       `json:"created_at"`
}

// TokenRequestRecord represents a human-governed budget escalation card.
type TokenRequestRecord struct {
	ID              string     `json:"id"`
	DocID           string     `json:"doc_id"`
	InstanceID      string     `json:"instance_id"`
	BlockID         string     `json:"block_id,omitempty"`
	RequestedTokens int        `json:"requested_tokens"`
	GrantedTokens   *int       `json:"granted_tokens,omitempty"`
	Justification   string     `json:"justification"`
	Status          string     `json:"status"`
	HumanNote       string     `json:"human_note,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	ResolvedAt      *time.Time `json:"resolved_at,omitempty"`
}

// MentionRecord represents a persistent @mention handoff in agent_mentions.
type MentionRecord struct {
	ID             string     `json:"id"`
	DeliveryID     string     `json:"delivery_id,omitempty"`
	DocID          string     `json:"doc_id"`
	BlockID        string     `json:"block_id"`
	EventID        *int64     `json:"event_id,omitempty"`
	FromInstanceID string     `json:"from_instance_id,omitempty"`
	ToInstanceID   string     `json:"to_instance_id"`
	ThreadID       string     `json:"thread_id,omitempty"`
	Reason         string     `json:"reason"`
	ExpectedAction string     `json:"expected_action"`
	Status         string     `json:"status"`
	HopCount       int        `json:"hop_count"`
	ClaimedAt      *time.Time `json:"claimed_at,omitempty"`
	LeaseExpiresAt *time.Time `json:"lease_expires_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
}

// StewardCompactionRecord represents a Doc Steward preview-and-verify compaction card.
type StewardCompactionRecord struct {
	ID              string     `json:"id"`
	DocID           string     `json:"doc_id"`
	BlockID         string     `json:"block_id"`
	InstanceID      string     `json:"instance_id,omitempty"`
	EventIDs        []int64    `json:"event_ids"`
	ProposedSummary string     `json:"proposed_summary"`
	Rationale       string     `json:"rationale,omitempty"`
	Status          string     `json:"status"`
	HumanNote       string     `json:"human_note,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	ResolvedAt      *time.Time `json:"resolved_at,omitempty"`
}

// CommentView extends tools.Comment with archived state for Doc Steward curation.
type CommentView struct {
	ID           string          `json:"id"`
	BlockID      string          `json:"block_id"`
	BaseVersion  int             `json:"base_version"`
	InstanceID   string          `json:"instance_id"`
	Content      string          `json:"content"`
	QuotedAnchor string          `json:"quoted_anchor,omitempty"`
	RationaleID  string          `json:"rationale_id,omitempty"`
	Mentions     []tools.Mention `json:"mentions,omitempty"`
	Resolved     bool            `json:"resolved"`
	Archived     bool            `json:"archived"`
	CreatedAt    time.Time       `json:"created_at"`
}

// DocumentSnapshot is the complete Phase 5 UI cockpit view of a document.
type DocumentSnapshot struct {
	Document          Document                  `json:"document"`
	Blocks            []BlockView               `json:"blocks"`
	Instances         []InstanceView            `json:"instances"`
	Rationales        []tools.Rationale         `json:"rationales"`
	Comments          []CommentView             `json:"comments"`
	Votes             []tools.Vote              `json:"votes"`
	Events            []EventRecord             `json:"events"`
	TokenRequests     []TokenRequestRecord      `json:"token_requests"`
	Mentions          []MentionRecord           `json:"mentions"`
	StewardPreviews   []StewardCompactionRecord `json:"steward_previews"`
	ArchivedEventsNum int                       `json:"archived_events_count"`
}

// CreateDocInput creates a new document and optional starter blocks.
type CreateDocInput struct {
	Title            string       `json:"title"`
	Goal             string       `json:"goal"`
	TokenBudgetTotal int          `json:"token_budget_total"`
	Blocks           []BlockInput `json:"blocks,omitempty"`
}

// BlockInput defines a block to create inside a document.
type BlockInput struct {
	Title        string   `json:"title"`
	BlockType    string   `json:"block_type"`
	Content      string   `json:"content"`
	IsConstraint bool     `json:"is_constraint"`
	Locked       bool     `json:"locked"`
	DependsOn    []string `json:"depends_on,omitempty"`
}

// UpdateDocBudgetInput adjusts a document's total token budget either by absolute total or delta.
type UpdateDocBudgetInput struct {
	TokenBudgetTotal int `json:"token_budget_total,omitempty"`
	AddTokens        int `json:"add_tokens,omitempty"`
}

// SeedResult reports seeded demo IDs and dev tokens.
type SeedResult struct {
	DocID         string            `json:"doc_id"`
	DemoTokens    map[string]string `json:"demo_tokens"`
	BlocksCount   int               `json:"blocks_count"`
	InstanceCount int               `json:"instance_count"`
}

// OutlineBlock is the lightweight header returned by get_doc_outline.
type OutlineBlock struct {
	ID                 string            `json:"id"`
	Title              string            `json:"title"`
	BlockType          string            `json:"block_type"`
	Version            int               `json:"version"`
	Status             tools.BlockStatus `json:"status"`
	IsConstraint       bool              `json:"is_constraint"`
	DecisionSummary    string            `json:"decision_summary,omitempty"`
	DependsOn          []string          `json:"depends_on,omitempty"`
	UnresolvedComments int               `json:"unresolved_comments"`
}

// OutlineResult is returned by GetDocOutline.
type OutlineResult struct {
	DocID  string         `json:"doc_id"`
	Title  string         `json:"title"`
	Goal   string         `json:"goal"`
	Blocks []OutlineBlock `json:"blocks"`
}

// ReadBlockResult is returned by ReadBlock.
type ReadBlockResult struct {
	BlockID           string            `json:"block_id"`
	Title             string            `json:"title"`
	Version           int               `json:"version"`
	Status            tools.BlockStatus `json:"status"`
	IsConstraint      bool              `json:"is_constraint"`
	ContextModeUsed   string            `json:"context_mode_used"`
	LastSeenVersion   int               `json:"last_seen_version"`
	Content           string            `json:"content"`
	DiffFromLastSeen  string            `json:"diff_from_last_seen,omitempty"`
	UnresolvedThreads []tools.Comment   `json:"unresolved_threads,omitempty"`
	ActiveVotes       []tools.Vote      `json:"active_votes,omitempty"`
	UpstreamContext   any               `json:"upstream_context,omitempty"`
}

// RecordRationaleInput captures arguments for record_rationale.
type RecordRationaleInput struct {
	BlockID              string           `json:"block_id"`
	Claim                string           `json:"claim"`
	Reasoning            string           `json:"reasoning"`
	Evidence             []tools.Evidence `json:"evidence"`
	AlternativesRejected []string         `json:"alternatives_rejected"`
	Confidence           *float64         `json:"confidence"`
}

// ProposeEditInput captures arguments for propose_edit.
type ProposeEditInput struct {
	BlockID         string `json:"block_id"`
	ExpectedVersion int    `json:"expected_version"`
	NewContent      string `json:"new_content"`
	Summary         string `json:"summary"`
	RationaleID     string `json:"rationale_id"`
	SubmitForReview *bool  `json:"submit_for_review"`
}

// ProposeEditResult is returned on a successful OCC CAS update.
type ProposeEditResult struct {
	BlockID    string            `json:"block_id"`
	NewVersion int               `json:"new_version"`
	Status     tools.BlockStatus `json:"status"`
	Diff       string            `json:"diff"`
	Event      EventRecord       `json:"event"`
}

// AddCommentInput captures arguments for add_comment.
type AddCommentInput struct {
	BlockID      string          `json:"block_id"`
	BaseVersion  int             `json:"base_version"`
	Content      string          `json:"content"`
	QuotedAnchor string          `json:"quoted_anchor"`
	RationaleID  string          `json:"rationale_id"`
	Mentions     []tools.Mention `json:"mentions"`
}

// VoteResolveInput captures arguments for vote_resolve.
type VoteResolveInput struct {
	BlockID      string `json:"block_id"`
	BlockVersion int    `json:"block_version"`
	Vote         string `json:"vote"`
	RationaleID  string `json:"rationale_id"`
}

// VoteResolveResult summarizes the block consensus state after voting.
type VoteResolveResult struct {
	BlockID           string            `json:"block_id"`
	BlockVersion      int               `json:"block_version"`
	NewStatus         tools.BlockStatus `json:"new_status"`
	ApprovalsCurrent  int               `json:"approvals_current"`
	ApprovalsRequired int               `json:"approvals_required"`
	ActiveVetoes      int               `json:"active_vetoes"`
}

// OnboardInstanceInput spawns a 1:1 doc-bound agent instance.
type OnboardInstanceInput struct {
	AgentID         string `json:"agent_id"`
	ModelConfigID   string `json:"model_config_id"`
	Role            string `json:"role,omitempty"`
	ReviewMode      string `json:"review_mode,omitempty"`
	TokenCap        *int   `json:"token_cap,omitempty"`
	MaxStepsPerTurn *int   `json:"max_steps_per_turn,omitempty"`
}

// OnboardedInstanceResult returns the spawned instance and its one-time raw bearer token.
type OnboardedInstanceResult struct {
	Instance InstanceView `json:"instance"`
	APIToken string       `json:"api_token"`
}

// RequestTokenGrantInput captures arguments for request_token_grant.
type RequestTokenGrantInput struct {
	RequestedTokens int    `json:"requested_tokens"`
	Scope           string `json:"scope"`
	BlockID         string `json:"block_id,omitempty"`
	Justification   string `json:"justification"`
}

// ResolveTokenGrantInput captures human approval/denial on a token request.
type ResolveTokenGrantInput struct {
	Decision      string `json:"decision"` // APPROVE | DENY
	GrantedTokens int    `json:"granted_tokens,omitempty"`
	HumanNote     string `json:"human_note,omitempty"`
	FreezeBlock   bool   `json:"freeze_block,omitempty"`
}

// StewardCompactInput captures arguments for steward_compact_thread.
type StewardCompactInput struct {
	BlockID          string  `json:"block_id"`
	EventIDs         []int64 `json:"event_ids"`
	CompactedSummary string  `json:"compacted_summary"`
	Rationale        string  `json:"rationale,omitempty"`
}

// UpdateDecisionSummaryInput captures arguments for update_decision_summary.
type UpdateDecisionSummaryInput struct {
	BlockID         string `json:"block_id"`
	DecisionSummary string `json:"decision_summary"`
	IsConstraint    *bool  `json:"is_constraint,omitempty"`
}

// HumanBlockActionInput captures human supervisor actions on a block.
type HumanBlockActionInput struct {
	Action       string `json:"action"` // accept | lock | unlock | grant_rounds | dismiss_veto | override_edit
	ExtraRounds  int    `json:"extra_rounds,omitempty"`
	Hint         string `json:"hint,omitempty"`
	NewContent   string `json:"new_content,omitempty"`
	IsConstraint *bool  `json:"is_constraint,omitempty"`
	LockAfter    bool   `json:"lock_after,omitempty"`
}

// BlockHistoryStep represents one chronological step in a block's time-travel replay.
type BlockHistoryStep struct {
	Step               int             `json:"step"`
	EventID            int64           `json:"event_id"`
	EventType          string          `json:"event_type"`
	ActorKind          string          `json:"actor_kind"` // agent | human | system
	InstanceID         string          `json:"instance_id,omitempty"`
	AgentName          string          `json:"agent_name,omitempty"`
	Version            int             `json:"version"`
	Content            string          `json:"content"`
	Diff               string          `json:"diff,omitempty"`
	Summary            string          `json:"summary,omitempty"`
	RationaleClaim     string          `json:"rationale_claim,omitempty"`
	RationaleReasoning string          `json:"rationale_reasoning,omitempty"`
	Payload            json.RawMessage `json:"payload,omitempty"`
	CreatedAt          time.Time       `json:"created_at"`
}

// BlockHistoryResult contains the ordered replay timeline for a single block.
type BlockHistoryResult struct {
	DocID    string             `json:"doc_id"`
	DocTitle string             `json:"doc_title"`
	BlockID  string             `json:"block_id"`
	Title    string             `json:"title"`
	Steps    []BlockHistoryStep `json:"steps"`
}

// MemoryEntry represents one private working-memory key scoped strictly to an instance_id.
type MemoryEntry struct {
	InstanceID          string    `json:"instance_id"`
	DocID               string    `json:"doc_id"`
	Key                 string    `json:"key"`
	BlockID             string    `json:"block_id,omitempty"`
	Value               string    `json:"value"`
	BlockVersionAtWrite *int      `json:"block_version_at_write,omitempty"`
	CurrentBlockVersion *int      `json:"current_block_version,omitempty"`
	IsStale             bool      `json:"is_stale,omitempty"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// WriteMemoryInput captures arguments for write_memory.
type WriteMemoryInput struct {
	Key     string `json:"key"`
	Value   string `json:"value"`
	BlockID string `json:"block_id,omitempty"`
}

// InstanceChangeRecord captures one change or collaboration action made by an instance
// paired with the linked rationale (thinking behind the change).
type InstanceChangeRecord struct {
	EventID            int64           `json:"event_id"`
	EventType          string          `json:"event_type"`
	BlockID            string          `json:"block_id,omitempty"`
	BlockTitle         string          `json:"block_title,omitempty"`
	BaseVersion        *int            `json:"base_version,omitempty"`
	NewVersion         *int            `json:"new_version,omitempty"`
	Summary            string          `json:"summary,omitempty"`
	Diff               string          `json:"diff,omitempty"`
	RationaleID        string          `json:"rationale_id,omitempty"`
	RationaleClaim     string          `json:"rationale_claim,omitempty"`
	RationaleReasoning string          `json:"rationale_reasoning,omitempty"`
	Alternatives       []string        `json:"alternatives_rejected,omitempty"`
	Confidence         *float64        `json:"confidence,omitempty"`
	Payload            json.RawMessage `json:"payload,omitempty"`
	TokensUsed         int             `json:"tokens_used"`
	CreatedAt          time.Time       `json:"created_at"`
}

// ThinkingTraceRecord captures a THINKING audit event from an agent turn.
type ThinkingTraceRecord struct {
	EventID       int64     `json:"event_id"`
	BlockID       string    `json:"block_id,omitempty"`
	BlockTitle    string    `json:"block_title,omitempty"`
	StoppedReason string    `json:"stopped_reason,omitempty"`
	StepsUsed     int       `json:"steps_used,omitempty"`
	FinalMessage  string    `json:"final_message,omitempty"`
	Reasoning     []string  `json:"reasoning,omitempty"`
	TokensUsed    int       `json:"tokens_used"`
	CreatedAt     time.Time `json:"created_at"`
}

// InstanceActivityView combines an instance's doc binding with its changes,
// thinking traces, rationales, and private working memory for the /agents page.
type InstanceActivityView struct {
	Instance      InstanceView           `json:"instance"`
	Changes       []InstanceChangeRecord `json:"changes"`
	Rationales    []tools.Rationale      `json:"rationales"`
	Thinking      []ThinkingTraceRecord  `json:"thinking"`
	WorkingMemory []MemoryEntry          `json:"working_memory"`
}

// AgentsOverviewResult is returned by GET /api/v1/agents/overview.
type AgentsOverviewResult struct {
	Agents    []AgentCatalogItem     `json:"agents"`
	Instances []InstanceActivityView `json:"instances"`
}

// DocBlockSummary is a compact section status card used in the Docs Overview page.
type DocBlockSummary struct {
	ID                 string            `json:"id"`
	OrderIndex         int               `json:"order_index"`
	Title              string            `json:"title"`
	BlockType          string            `json:"block_type"`
	Version            int               `json:"version"`
	Status             tools.BlockStatus `json:"status"`
	IsConstraint       bool              `json:"is_constraint"`
	LastAuthorInstID   string            `json:"last_author_instance_id,omitempty"`
	UnresolvedComments int               `json:"unresolved_comments"`
	UpdatedAt          time.Time         `json:"updated_at"`
}

// DocProgress summarizes section completion and governance health for one document.
type DocProgress struct {
	TotalBlocks            int `json:"total_blocks"`
	LockedBlocks           int `json:"locked_blocks"`
	ConsensusBlocks        int `json:"consensus_blocks"`
	UnderReviewBlocks      int `json:"under_review_blocks"`
	DraftBlocks            int `json:"draft_blocks"`
	ContestedBlocks        int `json:"contested_blocks"`
	EscalatedBlocks        int `json:"escalated_blocks"`
	FinalizedBlocks        int `json:"finalized_blocks"`
	CompletionPct          int `json:"completion_pct"`
	UnresolvedComments     int `json:"unresolved_comments"`
	PendingTokenRequests   int `json:"pending_token_requests"`
	PendingStewardPreviews int `json:"pending_steward_previews"`
	PendingMentions        int `json:"pending_mentions"`
	TotalEvents            int `json:"total_events"`
	TotalEdits             int `json:"total_edits"`
}

// DocRecentEvent is a lightweight activity entry rendered on a Docs Overview card.
type DocRecentEvent struct {
	EventID    int64     `json:"event_id"`
	EventType  string    `json:"event_type"`
	BlockID    string    `json:"block_id,omitempty"`
	BlockTitle string    `json:"block_title,omitempty"`
	InstanceID string    `json:"instance_id,omitempty"`
	AgentName  string    `json:"agent_name,omitempty"`
	Summary    string    `json:"summary,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// DocOverviewItem combines a Document with its section progress, assigned agents, and recent activity.
type DocOverviewItem struct {
	Document       Document          `json:"document"`
	Progress       DocProgress       `json:"progress"`
	Blocks         []DocBlockSummary `json:"blocks"`
	Instances      []InstanceView    `json:"instances"`
	RecentEvents   []DocRecentEvent  `json:"recent_events"`
	LastActivityAt *time.Time        `json:"last_activity_at,omitempty"`
}

// DocsOverviewResult is returned by GET /api/v1/docs/overview.
type DocsOverviewResult struct {
	Docs []DocOverviewItem `json:"docs"`
}

// Store defines the complete persistence contract across Phases 2-5.
type Store interface {
	Mode() string
	Close() error

	ResolveAuth(ctx context.Context, rawToken string) (AuthPrincipal, error)
	ListDocuments(ctx context.Context) ([]Document, error)
	GetDocsOverview(ctx context.Context) (DocsOverviewResult, error)
	CreateDocument(ctx context.Context, in CreateDocInput) (Document, error)
	UpdateDocumentBudget(ctx context.Context, docID string, in UpdateDocBudgetInput) (Document, error)
	AddBlock(ctx context.Context, docID string, in BlockInput) (BlockView, error)
	DeleteBlock(ctx context.Context, docID, blockID string) error

	// Model & Agent Catalog + Onboarding (Phases 3-5)
	SyncModels(ctx context.Context, models []llm.ModelConfig) error
	ListAgents(ctx context.Context) ([]AgentCatalogItem, error)
	ListAllInstances(ctx context.Context) ([]InstanceView, error)
	GetAgentsOverview(ctx context.Context) (AgentsOverviewResult, error)
	UpsertAgent(ctx context.Context, item AgentCatalogItem) (AgentCatalogItem, error)
	OnboardInstance(ctx context.Context, docID string, in OnboardInstanceInput) (OnboardedInstanceResult, error)
	UpdateInstanceStatus(ctx context.Context, docID, instanceID, status string) (InstanceView, error)
	UpdateInstanceTokenCap(ctx context.Context, docID, instanceID string, tokenCap *int) (InstanceView, error)
	UpdateInstanceMaxSteps(ctx context.Context, docID, instanceID string, maxSteps *int, blockID string, blockMaxSteps *int) (InstanceView, error)
	SpawnSecondOpinion(ctx context.Context, docID, blockID, baseInstanceID, modelConfigID string) (OnboardedInstanceResult, error)

	EnsureDemoSeeded(ctx context.Context) (SeedResult, error)
	ResetDemoDocument(ctx context.Context) (SeedResult, error)
	GetDocumentSnapshot(ctx context.Context, docID string) (DocumentSnapshot, error)
	GetBlockHistory(ctx context.Context, docID, blockID string) (BlockHistoryResult, error)

	// Core Collaboration & OCC
	GetDocOutline(ctx context.Context, docID string, includeSummaries bool) (OutlineResult, *tools.ToolError)
	ReadBlock(ctx context.Context, docID, instanceID, blockID string, includeThreads bool) (ReadBlockResult, *tools.ToolError)
	GetReadCursor(ctx context.Context, instanceID, blockID string) (int, error)
	GetBlockVersionContent(ctx context.Context, docID, blockID string, version int) (string, error)
	RecordRationale(ctx context.Context, caller tools.CallerContext, docID string, in RecordRationaleInput) (tools.Rationale, *tools.ToolError)
	ReadBlockRationales(ctx context.Context, docID, blockID string, limit int) ([]tools.Rationale, *tools.ToolError)
	ProposeEdit(ctx context.Context, caller tools.CallerContext, docID string, in ProposeEditInput) (ProposeEditResult, *tools.ToolError)
	AddComment(ctx context.Context, caller tools.CallerContext, docID string, in AddCommentInput) (tools.Comment, *tools.ToolError)
	VoteResolve(ctx context.Context, caller tools.CallerContext, docID string, in VoteResolveInput) (VoteResolveResult, *tools.ToolError)

	// Phase 3: Token Budgets, Mentions & Human Governance
	CheckBudget(ctx context.Context, docID, instanceID string) *tools.ToolError
	RecordUsage(ctx context.Context, docID, instanceID, blockID string, tokensUsed int, eventType string, payload any) error
	RequestTokenGrant(ctx context.Context, caller tools.CallerContext, docID string, in RequestTokenGrantInput) (TokenRequestRecord, *tools.ToolError)
	ResolveTokenGrant(ctx context.Context, docID, reqID string, in ResolveTokenGrantInput) (TokenRequestRecord, error)
	ListPendingMentions(ctx context.Context, docID, instanceID string, limit int) ([]MentionRecord, *tools.ToolError)
	ResolveMention(ctx context.Context, docID, instanceID, mentionID string) (MentionRecord, *tools.ToolError)
	MarkMentionDelivered(ctx context.Context, mentionID string) error
	HumanBlockAction(ctx context.Context, docID, blockID string, in HumanBlockActionInput) (BlockView, error)

	// Phase 4: Doc Steward (Preview & Verify)
	ProposeStewardCompaction(ctx context.Context, caller tools.CallerContext, docID string, in StewardCompactInput) (StewardCompactionRecord, *tools.ToolError)
	ResolveStewardCompaction(ctx context.Context, docID, compID, decision, editedSummary, humanNote string) (StewardCompactionRecord, error)
	UpdateDecisionSummary(ctx context.Context, caller tools.CallerContext, docID string, in UpdateDecisionSummaryInput) (BlockView, *tools.ToolError)

	// Private Cross-Turn Working Memory (strictly per instance_id, tool-pulled)
	WriteMemory(ctx context.Context, caller tools.CallerContext, docID string, in WriteMemoryInput) (MemoryEntry, *tools.ToolError)
	ReadMemory(ctx context.Context, docID, instanceID, key, blockID string) ([]MemoryEntry, *tools.ToolError)
	DeleteMemory(ctx context.Context, docID, instanceID, key string) *tools.ToolError
	ClearInstanceMemory(ctx context.Context, docID, instanceID string) error
}

// HashToken returns the SHA-256 hex digest stored in agent_instances.api_token_hash.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return hex.EncodeToString(sum[:])
}

// ComputeLineDiff produces a clean line-level unified-style diff string.
func ComputeLineDiff(before, after string) string {
	oldLines := strings.Split(strings.TrimSpace(before), "\n")
	newLines := strings.Split(strings.TrimSpace(after), "\n")
	var sb strings.Builder
	for _, l := range oldLines {
		if l == "" && len(oldLines) == 1 {
			continue
		}
		if !slices.Contains(newLines, l) {
			sb.WriteString("- " + l + "\n")
		}
	}
	for _, l := range newLines {
		if l == "" && len(newLines) == 1 {
			continue
		}
		if !slices.Contains(oldLines, l) {
			sb.WriteString("+ " + l + "\n")
		}
	}
	return strings.TrimSpace(sb.String())
}

func hasAnyRole(caller tools.CallerContext, roles ...string) bool {
	for _, r := range roles {
		if strings.EqualFold(caller.Role, r) || slices.Contains(caller.Permissions, r) {
			return true
		}
	}
	return false
}

func buildInstanceChangeRecord(ev EventRecord, blockTitle string, ratLookup map[string]tools.Rationale) InstanceChangeRecord {
	rec := InstanceChangeRecord{
		EventID:     ev.ID,
		EventType:   ev.EventType,
		BlockID:     ev.BlockID,
		BlockTitle:  blockTitle,
		BaseVersion: ev.BaseVersion,
		Payload:     ev.Payload,
		TokensUsed:  ev.TokensUsed,
		CreatedAt:   ev.CreatedAt,
	}
	var pMap map[string]any
	if json.Unmarshal(ev.Payload, &pMap) == nil {
		if d, ok := pMap["diff"].(string); ok {
			rec.Diff = d
		}
		if s, ok := pMap["summary"].(string); ok {
			rec.Summary = s
		}
		if nv, ok := pMap["new_version"].(float64); ok && nv > 0 {
			v := int(nv)
			rec.NewVersion = &v
		}
		if ratID, ok := pMap["rationale_id"].(string); ok && ratID != "" {
			rec.RationaleID = ratID
			if rat, ok := ratLookup[ratID]; ok {
				rec.RationaleClaim = rat.Claim
				rec.RationaleReasoning = rat.Reasoning
				rec.Alternatives = rat.AlternativesRejected
				c := rat.Confidence
				rec.Confidence = &c
			}
		}
	}
	return rec
}

func buildThinkingTraceRecord(ev EventRecord, blockTitle string) ThinkingTraceRecord {
	tr := ThinkingTraceRecord{
		EventID:    ev.ID,
		BlockID:    ev.BlockID,
		BlockTitle: blockTitle,
		TokensUsed: ev.TokensUsed,
		CreatedAt:  ev.CreatedAt,
	}
	var pMap map[string]any
	if json.Unmarshal(ev.Payload, &pMap) == nil {
		if sr, ok := pMap["stopped_reason"].(string); ok {
			tr.StoppedReason = sr
		}
		if su, ok := pMap["steps_used"].(float64); ok {
			tr.StepsUsed = int(su)
		}
		if fm, ok := pMap["final_message"].(string); ok {
			tr.FinalMessage = fm
		}
		if rawR, ok := pMap["reasoning"].([]any); ok {
			for _, item := range rawR {
				if s, ok := item.(string); ok && s != "" {
					tr.Reasoning = append(tr.Reasoning, s)
				}
			}
		}
	}
	return tr
}

func computeDocProgress(blocks []DocBlockSummary) DocProgress {
	var p DocProgress
	p.TotalBlocks = len(blocks)
	for _, b := range blocks {
		p.UnresolvedComments += b.UnresolvedComments
		switch b.Status {
		case tools.StatusLocked:
			p.LockedBlocks++
		case tools.StatusConsensus:
			p.ConsensusBlocks++
		case tools.StatusUnderReview:
			p.UnderReviewBlocks++
		case tools.StatusContested:
			p.ContestedBlocks++
		case tools.StatusEscalated:
			p.EscalatedBlocks++
		default:
			p.DraftBlocks++
		}
	}
	p.FinalizedBlocks = p.LockedBlocks + p.ConsensusBlocks
	if p.TotalBlocks > 0 {
		p.CompletionPct = (p.FinalizedBlocks * 100) / p.TotalBlocks
	}
	return p
}

func buildDocRecentEvent(ev EventRecord, blockTitle, agentName string) DocRecentEvent {
	out := DocRecentEvent{
		EventID:    ev.ID,
		EventType:  ev.EventType,
		BlockID:    ev.BlockID,
		BlockTitle: blockTitle,
		InstanceID: ev.InstanceID,
		AgentName:  agentName,
		CreatedAt:  ev.CreatedAt,
	}
	var pMap map[string]any
	if json.Unmarshal(ev.Payload, &pMap) == nil {
		for _, k := range []string{"summary", "claim", "final_message", "action", "vote", "stopped_reason"} {
			if s, ok := pMap[k].(string); ok && strings.TrimSpace(s) != "" {
				out.Summary = strings.TrimSpace(s)
				break
			}
		}
	}
	return out
}
