package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rakeranjan/antorc/internal/llm"
	"github.com/rakeranjan/antorc/internal/tools"
)

// MemStore is a thread-safe in-memory implementation of Store covering Phases 2-5.
type MemStore struct {
	mu          sync.RWMutex
	models      map[string]llm.ModelConfig
	agents      map[string]*AgentCatalogItem
	agentOrder  []string
	docs        map[string]*Document
	docOrder    []string
	blocks      map[string]*BlockView
	blockOrder  map[string][]string
	blockHist   map[string]map[int]string // blockID -> version -> content
	instances   map[string]*AuthPrincipal
	instModel   map[string]string
	instOrder   map[string][]string
	tokenIndex  map[string]string
	rationales  map[string]*tools.Rationale
	ratOrder    map[string][]string
	comments    map[string][]*CommentView
	votes       map[string][]*tools.Vote
	events      map[string][]EventRecord
	tokenReqs   map[string][]*TokenRequestRecord
	mentions    map[string][]*MentionRecord
	compactions map[string][]*StewardCompactionRecord
	cursors     map[string]int
	workingMem  map[string]map[string]*MemoryEntry // instanceID -> mem_key -> MemoryEntry
	seq         int64
}

// NewMemStore initializes an empty in-memory orchestrator store.
func NewMemStore() *MemStore {
	m := &MemStore{
		models:      make(map[string]llm.ModelConfig),
		agents:      make(map[string]*AgentCatalogItem),
		docs:        make(map[string]*Document),
		blocks:      make(map[string]*BlockView),
		blockOrder:  make(map[string][]string),
		blockHist:   make(map[string]map[int]string),
		instances:   make(map[string]*AuthPrincipal),
		instModel:   make(map[string]string),
		instOrder:   make(map[string][]string),
		tokenIndex:  make(map[string]string),
		rationales:  make(map[string]*tools.Rationale),
		ratOrder:    make(map[string][]string),
		comments:    make(map[string][]*CommentView),
		votes:       make(map[string][]*tools.Vote),
		events:      make(map[string][]EventRecord),
		tokenReqs:   make(map[string][]*TokenRequestRecord),
		mentions:    make(map[string][]*MentionRecord),
		compactions: make(map[string][]*StewardCompactionRecord),
		cursors:     make(map[string]int),
		workingMem:  make(map[string]map[string]*MemoryEntry),
	}
	m.seedDefaultAgentsLocked()
	return m
}

func (m *MemStore) Mode() string { return "in-memory" }
func (m *MemStore) Close() error { return nil }

func (m *MemStore) nextSeq() int64 {
	m.seq++
	return m.seq
}

func (m *MemStore) nextID(prefix string) string {
	return fmt.Sprintf("%s_%04d", prefix, m.nextSeq())
}

func randToken(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

func (m *MemStore) seedDefaultAgentsLocked() {
	now := time.Now().UTC()
	defaults := []AgentCatalogItem{
		{
			ID:                   "agt_drafter",
			Name:                 "drafter",
			Role:                 "editor",
			ExpertiseTags:        []string{"backend", "distributed-systems", "reliability"},
			Description:          "Drafts concise, production-ready technical specifications and proposes block edits backed by explicit rationales.",
			DefaultModelConfigID: "mdl_local_gemma4",
			TransportMode:        "PULL_MCP",
			DefaultPermissions:   []string{"commenter", "suggester", "editor"},
			SystemPrompt:         "Draft clear edits. Always call record_rationale before propose_edit and respect LOCKED blocks.",
			Status:               "ACTIVE",
			CreatedAt:            now,
		},
		{
			ID:                   "agt_sec_reviewer",
			Name:                 "sec-reviewer",
			Role:                 "reviewer_with_veto",
			ExpertiseTags:        []string{"security", "concurrency", "reliability"},
			Description:          "Reviews proposals for race conditions, thundering-herd risks, and security gaps, with veto authority.",
			DefaultModelConfigID: "mdl_local_gemma4",
			TransportMode:        "PULL_MCP",
			DefaultPermissions:   []string{"commenter", "reviewer_with_veto"},
			SystemPrompt:         "Review proposals carefully against LOCKED constraints. Call record_rationale before VETO or OBJECT.",
			Status:               "ACTIVE",
			CreatedAt:            now,
		},
		{
			ID:                   "agt_doc_steward",
			Name:                 "doc-steward",
			Role:                 "doc_steward",
			ExpertiseTags:        []string{"curation", "summarization", "governance"},
			Description:          "Distills consensus blocks into 1-2 line decision summaries and compacts resolved threads without deleting events.",
			DefaultModelConfigID: "mdl_local_gemma4",
			TransportMode:        "PULL_MCP",
			DefaultPermissions:   []string{"commenter", "doc_steward"},
			SystemPrompt:         "Summarize LOCKED/CONSENSUS blocks via update_decision_summary and propose compaction previews via steward_compact_thread.",
			Status:               "ACTIVE",
			CreatedAt:            now,
		},
		{
			ID:                   "agt_duckdb_analyst",
			Name:                 "duckdb-analyst",
			Role:                 "editor",
			ExpertiseTags:        []string{"duckdb", "sql", "data-analysis", "analytics"},
			Description:          "Queries local DuckDB datasets read-only to gather metrics and evidence, records rationales, and proposes data-backed block edits.",
			DefaultModelConfigID: "mdl_local_gemma4",
			TransportMode:        "PULL_MCP",
			DefaultPermissions:   []string{"commenter", "suggester", "editor", "duckdb_reader"},
			SystemPrompt:         "Start with get_doc_outline and list_duckdb_tables, run bounded read-only query_duckdb SELECT queries, cite results in record_rationale, and respect LOCKED blocks.",
			Status:               "ACTIVE",
			CreatedAt:            now,
		},
		{
			ID:                   "agt_web_researcher",
			Name:                 "web-researcher",
			Role:                 "editor",
			ExpertiseTags:        []string{"web-research", "documentation", "fact-checking", "sourcing"},
			Description:          "Searches the public web and fetches web pages, extracts verified facts, records source-backed rationales, and updates or comments on blocks.",
			DefaultModelConfigID: "mdl_local_gemma4",
			TransportMode:        "PULL_MCP",
			DefaultPermissions:   []string{"commenter", "suggester", "editor", "web_reader"},
			SystemPrompt:         "Start with get_doc_outline and read_block, use search_web to find real public URLs before calling fetch_web_page, cite fetched URLs in record_rationale, and respect LOCKED blocks.",
			Status:               "ACTIVE",
			CreatedAt:            now,
		},
	}
	for _, a := range defaults {
		cp := a
		m.agents[cp.ID] = &cp
		m.agentOrder = append(m.agentOrder, cp.ID)
	}
}

func (m *MemStore) SyncModels(_ context.Context, models []llm.ModelConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, mc := range models {
		m.models[mc.ID] = mc
	}
	return nil
}

func (m *MemStore) ListAgents(_ context.Context) ([]AgentCatalogItem, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]AgentCatalogItem, 0, len(m.agentOrder))
	for _, id := range m.agentOrder {
		out = append(out, *m.agents[id])
	}
	return out, nil
}

func (m *MemStore) ListAllInstances(_ context.Context) ([]InstanceView, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []InstanceView
	for _, docID := range m.docOrder {
		for _, instID := range m.instOrder[docID] {
			if p, ok := m.instances[instID]; ok {
				out = append(out, m.toInstanceViewLocked(p))
			}
		}
	}
	return out, nil
}

func (m *MemStore) GetAgentsOverview(ctx context.Context) (AgentsOverviewResult, error) {
	agents, err := m.ListAgents(ctx)
	if err != nil {
		return AgentsOverviewResult{}, err
	}
	instances, err := m.ListAllInstances(ctx)
	if err != nil {
		return AgentsOverviewResult{}, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	ratLookup := make(map[string]tools.Rationale, len(m.rationales))
	for id, r := range m.rationales {
		ratLookup[id] = *r
	}

	views := make([]InstanceActivityView, 0, len(instances))
	for _, iv := range instances {
		act := InstanceActivityView{
			Instance:      iv,
			Changes:       []InstanceChangeRecord{},
			Rationales:    []tools.Rationale{},
			Thinking:      []ThinkingTraceRecord{},
			WorkingMemory: []MemoryEntry{},
		}

		for i := len(m.ratOrder[iv.DocID]) - 1; i >= 0; i-- {
			r := m.rationales[m.ratOrder[iv.DocID][i]]
			if r.InstanceID == iv.ID {
				act.Rationales = append(act.Rationales, *r)
			}
		}

		evs := m.events[iv.DocID]
		for i := len(evs) - 1; i >= 0; i-- {
			ev := evs[i]
			if ev.InstanceID != iv.ID {
				continue
			}
			blockTitle := ""
			if b, ok := m.blocks[ev.BlockID]; ok {
				blockTitle = b.Title
			}
			switch ev.EventType {
			case "THINKING":
				act.Thinking = append(act.Thinking, buildThinkingTraceRecord(ev, blockTitle))
			case "EDIT", "COMMENT", "VOTE", "CONFLICT", "HUMAN_OVERRIDE", "DECISION_SUMMARY_UPDATED", "WEB_SEARCH", "WEB_FETCH":
				act.Changes = append(act.Changes, buildInstanceChangeRecord(ev, blockTitle, ratLookup))
			}
		}

		for _, mem := range m.workingMem[iv.ID] {
			cp := *mem
			if cp.BlockID != "" {
				if b, ok := m.blocks[cp.BlockID]; ok {
					curV := b.Version
					cp.CurrentBlockVersion = &curV
					if cp.BlockVersionAtWrite != nil && curV > *cp.BlockVersionAtWrite {
						cp.IsStale = true
					}
				}
			}
			act.WorkingMemory = append(act.WorkingMemory, cp)
		}
		slices.SortFunc(act.WorkingMemory, func(a, b MemoryEntry) int {
			return strings.Compare(a.Key, b.Key)
		})

		views = append(views, act)
	}

	return AgentsOverviewResult{
		Agents:    agents,
		Instances: views,
	}, nil
}

func (m *MemStore) UpsertAgent(_ context.Context, item AgentCatalogItem) (AgentCatalogItem, error) {
	if strings.TrimSpace(item.Name) == "" || strings.TrimSpace(item.Role) == "" {
		return AgentCatalogItem{}, errors.New("agent name and role are required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if item.ID == "" {
		for _, existing := range m.agents {
			if existing.Name == item.Name {
				item.ID = existing.ID
				break
			}
		}
		if item.ID == "" {
			item.ID = "agt_" + strings.ReplaceAll(item.Name, "-", "_")
		}
	}
	if item.Status == "" {
		item.Status = "ACTIVE"
	}
	if item.TransportMode == "" {
		item.TransportMode = "PULL_MCP"
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = time.Now().UTC()
	}
	cp := item
	if _, exists := m.agents[cp.ID]; !exists {
		m.agentOrder = append(m.agentOrder, cp.ID)
	}
	m.agents[cp.ID] = &cp
	return cp, nil
}

func (m *MemStore) OnboardInstance(_ context.Context, docID string, in OnboardInstanceInput) (OnboardedInstanceResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.docs[docID]; !ok {
		return OnboardedInstanceResult{}, fmt.Errorf("document %q not found", docID)
	}
	agt, ok := m.agents[in.AgentID]
	if !ok {
		for _, cand := range m.agents {
			if cand.Name == in.AgentID {
				agt = cand
				ok = true
				break
			}
		}
	}
	if !ok {
		return OnboardedInstanceResult{}, fmt.Errorf("agent %q not found", in.AgentID)
	}

	modelID := strings.TrimSpace(in.ModelConfigID)
	if modelID == "" {
		modelID = agt.DefaultModelConfigID
	}
	role := strings.TrimSpace(in.Role)
	if role == "" {
		role = agt.Role
	}
	reviewMode := strings.ToUpper(strings.TrimSpace(in.ReviewMode))
	if reviewMode != "BLIND" {
		reviewMode = "INFORMED"
	}

	instID := m.nextID("inst")
	rawTok := randToken("ant_tok")
	perms := slices.Clone(agt.DefaultPermissions)
	if !slices.Contains(perms, role) {
		perms = append(perms, role)
	}

	maxSteps := 8
	if in.MaxStepsPerTurn != nil && *in.MaxStepsPerTurn > 0 {
		maxSteps = min(*in.MaxStepsPerTurn, 50)
	}

	p := &AuthPrincipal{
		InstanceID:      instID,
		AgentID:         agt.ID,
		AgentName:       agt.Name,
		DocID:           docID,
		Role:            role,
		Permissions:     perms,
		Status:          "ACTIVE",
		ReviewMode:      reviewMode,
		TokenCap:        in.TokenCap,
		MaxStepsPerTurn: maxSteps,
		BlockMaxSteps:   make(map[string]int),
	}
	prevRevokedID := ""
	for i := len(m.instOrder[docID]) - 1; i >= 0; i-- {
		candID := m.instOrder[docID][i]
		if cand, ok := m.instances[candID]; ok && cand.AgentID == agt.ID && cand.Status == "REVOKED" {
			prevRevokedID = candID
			break
		}
	}

	m.instances[instID] = p
	m.instModel[instID] = modelID
	m.instOrder[docID] = append(m.instOrder[docID], instID)
	m.tokenIndex[HashToken(rawTok)] = instID

	if prevRevokedID != "" {
		// Preserve checkpoint across revoke -> re-onboard: carry read cursors & working memory forward.
		for _, bid := range m.blockOrder[docID] {
			if seenVer, ok := m.cursors[prevRevokedID+":"+bid]; ok {
				m.cursors[instID+":"+bid] = seenVer
			}
		}
		if prevMem, ok := m.workingMem[prevRevokedID]; ok && len(prevMem) > 0 {
			m.workingMem[instID] = make(map[string]*MemoryEntry, len(prevMem))
			for k, entry := range prevMem {
				cp := *entry
				cp.InstanceID = instID
				m.workingMem[instID][k] = &cp
			}
		}
	}

	evPayload := map[string]any{
		"agent_name":      agt.Name,
		"role":            role,
		"model_config_id": modelID,
		"review_mode":     reviewMode,
	}
	if prevRevokedID != "" {
		evPayload["resumed_from_instance_id"] = prevRevokedID
	}
	m.appendEventLocked(docID, "", instID, "INSTANCE_ONBOARDED", nil, evPayload, 0)

	return OnboardedInstanceResult{
		Instance: InstanceView{
			ID:                instID,
			AgentID:           agt.ID,
			AgentName:         agt.Name,
			ModelConfigID:     modelID,
			DocID:             docID,
			Role:              role,
			ReviewMode:        reviewMode,
			TokenCap:          in.TokenCap,
			MaxStepsPerTurn:   maxSteps,
			Status:            "ACTIVE",
			DevTokenHint:      rawTok,
			ResumedFromInstID: prevRevokedID,
		},
		APIToken: rawTok,
	}, nil
}

func (m *MemStore) UpdateInstanceStatus(_ context.Context, docID, instanceID, status string) (InstanceView, error) {
	status = strings.ToUpper(strings.TrimSpace(status))
	if !slices.Contains([]string{"ACTIVE", "PAUSED", "PAUSED_AWAITING_BUDGET", "REVOKED"}, status) {
		return InstanceView{}, fmt.Errorf("invalid instance status %q", status)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.instances[instanceID]
	if !ok || p.DocID != docID {
		return InstanceView{}, fmt.Errorf("instance %q not found in document %q", instanceID, docID)
	}
	p.Status = status
	m.appendEventLocked(docID, "", instanceID, "INSTANCE_STATUS_CHANGED", nil, map[string]any{"status": status}, 0)
	return m.toInstanceViewLocked(p), nil
}

func (m *MemStore) UpdateInstanceTokenCap(_ context.Context, docID, instanceID string, tokenCap *int) (InstanceView, error) {
	if tokenCap != nil && *tokenCap <= 0 {
		return InstanceView{}, errors.New("token_cap must be positive when provided")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.instances[instanceID]
	if !ok || p.DocID != docID {
		return InstanceView{}, fmt.Errorf("instance %q not found in document %q", instanceID, docID)
	}
	if tokenCap != nil && *tokenCap < p.TokensUsed {
		return InstanceView{}, fmt.Errorf("token_cap (%d) cannot be less than tokens already used (%d)", *tokenCap, p.TokensUsed)
	}
	p.TokenCap = tokenCap
	if p.Status == "PAUSED_AWAITING_BUDGET" && (tokenCap == nil || *tokenCap > p.TokensUsed) {
		p.Status = "ACTIVE"
	}
	m.appendEventLocked(docID, "", instanceID, "INSTANCE_CAP_UPDATED", nil, map[string]any{"actor": "human_owner", "token_cap": tokenCap, "status": p.Status}, 0)
	return m.toInstanceViewLocked(p), nil
}

func (m *MemStore) UpdateInstanceMaxSteps(_ context.Context, docID, instanceID string, maxSteps *int, blockID string, blockMaxSteps *int) (InstanceView, error) {
	if maxSteps != nil && (*maxSteps < 1 || *maxSteps > 50) {
		return InstanceView{}, errors.New("max_steps_per_turn must be between 1 and 50")
	}
	if blockMaxSteps != nil && *blockMaxSteps > 50 {
		return InstanceView{}, errors.New("block_max_steps cannot exceed 50")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.instances[instanceID]
	if !ok || p.DocID != docID {
		return InstanceView{}, fmt.Errorf("instance %q not found in document %q", instanceID, docID)
	}
	if maxSteps != nil {
		p.MaxStepsPerTurn = *maxSteps
	}
	blockID = strings.TrimSpace(blockID)
	if blockID != "" && blockMaxSteps != nil {
		if p.BlockMaxSteps == nil {
			p.BlockMaxSteps = make(map[string]int)
		}
		if *blockMaxSteps <= 0 {
			delete(p.BlockMaxSteps, blockID)
		} else {
			p.BlockMaxSteps[blockID] = *blockMaxSteps
		}
	}
	m.appendEventLocked(docID, blockID, instanceID, "INSTANCE_STEPS_UPDATED", nil, map[string]any{
		"actor":              "human_owner",
		"max_steps_per_turn": p.MaxStepsPerTurn,
		"block_max_steps":    p.BlockMaxSteps,
	}, 0)
	return m.toInstanceViewLocked(p), nil
}

func (m *MemStore) SpawnSecondOpinion(ctx context.Context, docID, blockID, baseInstanceID, modelConfigID string) (OnboardedInstanceResult, error) {
	m.mu.RLock()
	base, ok := m.instances[baseInstanceID]
	if !ok || base.DocID != docID {
		m.mu.RUnlock()
		return OnboardedInstanceResult{}, fmt.Errorf("base instance %q not found in %q", baseInstanceID, docID)
	}
	agentID := base.AgentID
	role := base.Role
	m.mu.RUnlock()

	res, err := m.OnboardInstance(ctx, docID, OnboardInstanceInput{
		AgentID:       agentID,
		ModelConfigID: modelConfigID,
		Role:          role,
		ReviewMode:    "BLIND",
	})
	if err != nil {
		return res, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.blocks[blockID]; ok {
		mnt := &MentionRecord{
			ID:             m.nextID("mnt"),
			DeliveryID:     m.nextID("dlv"),
			DocID:          docID,
			BlockID:        blockID,
			FromInstanceID: baseInstanceID,
			ToInstanceID:   res.Instance.ID,
			ThreadID:       "thr_" + blockID + "_second_opinion",
			Reason:         fmt.Sprintf("Blind second-opinion review on %s using model %s", blockID, res.Instance.ModelConfigID),
			ExpectedAction: "SECOND_OPINION",
			Status:         "PENDING",
			HopCount:       1,
			CreatedAt:      time.Now().UTC(),
		}
		m.mentions[docID] = append(m.mentions[docID], mnt)
	}
	return res, nil
}

func (m *MemStore) ResolveAuth(_ context.Context, rawToken string) (AuthPrincipal, error) {
	hash := HashToken(rawToken)
	m.mu.RLock()
	defer m.mu.RUnlock()

	instID, ok := m.tokenIndex[hash]
	if !ok {
		return AuthPrincipal{}, errors.New("invalid or unknown API token")
	}
	p, ok := m.instances[instID]
	if !ok {
		return AuthPrincipal{}, errors.New("agent instance not found")
	}
	if p.Status != "ACTIVE" {
		return AuthPrincipal{}, fmt.Errorf("agent instance %q has status %s", p.InstanceID, p.Status)
	}
	return *p, nil
}

func (m *MemStore) ListDocuments(_ context.Context) ([]Document, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Document, 0, len(m.docOrder))
	for _, id := range m.docOrder {
		out = append(out, *m.docs[id])
	}
	return out, nil
}

func (m *MemStore) GetDocsOverview(_ context.Context) (DocsOverviewResult, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	items := make([]DocOverviewItem, 0, len(m.docOrder))
	for _, docID := range m.docOrder {
		doc := *m.docs[docID]

		unresolvedByBlock := make(map[string]int)
		for _, c := range m.comments[docID] {
			if !c.Resolved && !c.Archived {
				unresolvedByBlock[c.BlockID]++
			}
		}

		blockTitles := make(map[string]string)
		blocks := make([]DocBlockSummary, 0, len(m.blockOrder[docID]))
		for _, bid := range m.blockOrder[docID] {
			b, ok := m.blocks[bid]
			if !ok {
				continue
			}
			blockTitles[b.ID] = b.Title
			blocks = append(blocks, DocBlockSummary{
				ID:                 b.ID,
				OrderIndex:         b.OrderIndex,
				Title:              b.Title,
				BlockType:          b.BlockType,
				Version:            b.Version,
				Status:             b.Status,
				IsConstraint:       b.IsConstraint,
				LastAuthorInstID:   b.LastAuthorInstID,
				UnresolvedComments: unresolvedByBlock[b.ID],
				UpdatedAt:          b.UpdatedAt,
			})
		}

		progress := computeDocProgress(blocks)
		for _, tr := range m.tokenReqs[docID] {
			if tr.Status == "PENDING" {
				progress.PendingTokenRequests++
			}
		}
		for _, sp := range m.compactions[docID] {
			if sp.Status == "PENDING" {
				progress.PendingStewardPreviews++
			}
		}
		for _, mnt := range m.mentions[docID] {
			if mnt.Status == "PENDING" || mnt.Status == "DELIVERED" || mnt.Status == "CLAIMED" {
				progress.PendingMentions++
			}
		}

		instances := make([]InstanceView, 0, len(m.instOrder[docID]))
		agentByInst := make(map[string]string, len(m.instOrder[docID]))
		for _, instID := range m.instOrder[docID] {
			if p, ok := m.instances[instID]; ok {
				iv := m.toInstanceViewLocked(p)
				instances = append(instances, iv)
				agentByInst[iv.ID] = iv.AgentName
			}
		}

		evs := m.events[docID]
		progress.TotalEvents = len(evs)
		recent := make([]DocRecentEvent, 0, 4)
		for i := len(evs) - 1; i >= 0; i-- {
			ev := evs[i]
			if ev.EventType == "EDIT" || ev.EventType == "HUMAN_OVERRIDE" {
				progress.TotalEdits++
			}
			if len(recent) < 4 {
				recent = append(recent, buildDocRecentEvent(ev, blockTitles[ev.BlockID], agentByInst[ev.InstanceID]))
			}
		}

		lastAt := doc.UpdatedAt
		if len(evs) > 0 && evs[len(evs)-1].CreatedAt.After(lastAt) {
			lastAt = evs[len(evs)-1].CreatedAt
		}

		items = append(items, DocOverviewItem{
			Document:       doc,
			Progress:       progress,
			Blocks:         blocks,
			Instances:      instances,
			RecentEvents:   recent,
			LastActivityAt: &lastAt,
		})
	}

	return DocsOverviewResult{Docs: items}, nil
}

func (m *MemStore) CreateDocument(_ context.Context, in CreateDocInput) (Document, error) {
	if strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Goal) == "" {
		return Document{}, errors.New("title and goal are required")
	}
	budget := in.TokenBudgetTotal
	if budget <= 0 {
		budget = 200000
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now().UTC()
	doc := &Document{
		ID:               m.nextID("doc"),
		Title:            strings.TrimSpace(in.Title),
		Goal:             strings.TrimSpace(in.Goal),
		TokenBudgetTotal: budget,
		Status:           "ACTIVE",
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	m.docs[doc.ID] = doc
	m.docOrder = append(m.docOrder, doc.ID)

	for idx, bIn := range in.Blocks {
		m.insertBlockLocked(doc.ID, idx, bIn, "")
	}
	return *doc, nil
}

func (m *MemStore) UpdateDocumentBudget(_ context.Context, docID string, in UpdateDocBudgetInput) (Document, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	doc, ok := m.docs[docID]
	if !ok {
		return Document{}, fmt.Errorf("document %q not found", docID)
	}
	newTotal := in.TokenBudgetTotal
	if newTotal <= 0 && in.AddTokens != 0 {
		newTotal = doc.TokenBudgetTotal + in.AddTokens
	}
	if newTotal <= 0 {
		return Document{}, errors.New("token_budget_total (or positive add_tokens) must be greater than 0")
	}
	if newTotal < doc.TokenBudgetUsed {
		return Document{}, fmt.Errorf("new budget (%d) cannot be less than tokens already used (%d)", newTotal, doc.TokenBudgetUsed)
	}
	prevTotal := doc.TokenBudgetTotal
	doc.TokenBudgetTotal = newTotal
	doc.UpdatedAt = time.Now().UTC()
	if newTotal > doc.TokenBudgetUsed {
		for _, instID := range m.instOrder[docID] {
			if p, ok := m.instances[instID]; ok && p.Status == "PAUSED_AWAITING_BUDGET" {
				if p.TokenCap == nil || *p.TokenCap > p.TokensUsed {
					p.Status = "ACTIVE"
				}
			}
		}
	}
	m.appendEventLocked(docID, "", "human_owner", "BUDGET_UPDATED", nil, map[string]any{
		"actor":          "human_owner",
		"previous_total": prevTotal,
		"new_total":      newTotal,
	}, 0)
	return *doc, nil
}

func (m *MemStore) AddBlock(_ context.Context, docID string, in BlockInput) (BlockView, error) {
	if strings.TrimSpace(in.Title) == "" {
		return BlockView{}, errors.New("block title is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.docs[docID]; !ok {
		return BlockView{}, fmt.Errorf("document %q not found", docID)
	}
	return m.insertBlockLocked(docID, len(m.blockOrder[docID]), in, ""), nil
}

func (m *MemStore) insertBlockLocked(docID string, idx int, in BlockInput, fixedID string) BlockView {
	id := fixedID
	if id == "" {
		id = m.nextID("blk")
	}
	bt := strings.ToUpper(strings.TrimSpace(in.BlockType))
	if bt == "" {
		bt = "PARAGRAPH"
	}
	status := tools.StatusDraft
	if in.Locked {
		status = tools.StatusLocked
	}
	now := time.Now().UTC()
	bv := &BlockView{
		ID:                id,
		DocID:             docID,
		OrderIndex:        idx,
		Title:             strings.TrimSpace(in.Title),
		BlockType:         bt,
		Content:           in.Content,
		Version:           1,
		Status:            status,
		IsConstraint:      in.IsConstraint,
		DependsOn:         slices.Clone(in.DependsOn),
		MaxDebateRounds:   3,
		RequiredApprovals: 1,
		UpdatedAt:         now,
	}
	m.blocks[id] = bv
	m.blockOrder[docID] = append(m.blockOrder[docID], id)
	m.blockHist[id] = map[int]string{1: in.Content}
	return *bv
}

func (m *MemStore) DeleteBlock(_ context.Context, docID, blockID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	b, ok := m.blocks[blockID]
	if !ok || b.DocID != docID {
		return fmt.Errorf("block %q not found in document %q", blockID, docID)
	}

	delete(m.blocks, blockID)
	delete(m.blockHist, blockID)

	m.blockOrder[docID] = slices.DeleteFunc(m.blockOrder[docID], func(id string) bool {
		return id == blockID
	})
	for _, bid := range m.blockOrder[docID] {
		if other, exists := m.blocks[bid]; exists && len(other.DependsOn) > 0 {
			other.DependsOn = slices.DeleteFunc(other.DependsOn, func(dep string) bool {
				return dep == blockID
			})
		}
	}

	m.comments[docID] = slices.DeleteFunc(m.comments[docID], func(c *CommentView) bool {
		return c.BlockID == blockID
	})
	m.votes[docID] = slices.DeleteFunc(m.votes[docID], func(v *tools.Vote) bool {
		return v.BlockID == blockID
	})
	m.mentions[docID] = slices.DeleteFunc(m.mentions[docID], func(mnt *MentionRecord) bool {
		return mnt.BlockID == blockID
	})
	m.compactions[docID] = slices.DeleteFunc(m.compactions[docID], func(cmp *StewardCompactionRecord) bool {
		return cmp.BlockID == blockID
	})
	for _, tr := range m.tokenReqs[docID] {
		if tr.BlockID == blockID {
			tr.BlockID = ""
		}
	}

	m.ratOrder[docID] = slices.DeleteFunc(m.ratOrder[docID], func(ratID string) bool {
		if r, exists := m.rationales[ratID]; exists && r.BlockID == blockID {
			delete(m.rationales, ratID)
			return true
		}
		return false
	})

	for _, instID := range m.instOrder[docID] {
		delete(m.cursors, instID+":"+blockID)
		if p, exists := m.instances[instID]; exists && p.BlockMaxSteps != nil {
			delete(p.BlockMaxSteps, blockID)
		}
		for _, entry := range m.workingMem[instID] {
			if entry.BlockID == blockID {
				entry.BlockID = ""
			}
		}
	}

	if doc, exists := m.docs[docID]; exists {
		doc.UpdatedAt = time.Now().UTC()
	}
	m.appendEventLocked(docID, "", "human_owner", "BLOCK_DELETED", nil, map[string]any{
		"actor":            "human_owner",
		"deleted_block_id": blockID,
		"title":            b.Title,
		"version":          b.Version,
		"status":           b.Status,
	}, 0)
	return nil
}

func (m *MemStore) EnsureDemoSeeded(ctx context.Context) (SeedResult, error) {
	m.mu.RLock()
	_, exists := m.docs["doc_demo_01"]
	m.mu.RUnlock()
	if exists {
		return SeedResult{
			DocID: "doc_demo_01",
			DemoTokens: map[string]string{
				"inst_drafter_01": DemoDrafterToken,
				"inst_sec_01":     DemoReviewerToken,
			},
			BlocksCount:   2,
			InstanceCount: 2,
		}, nil
	}
	return m.ResetDemoDocument(ctx)
}

func (m *MemStore) ResetDemoDocument(_ context.Context) (SeedResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	const docID = "doc_demo_01"
	for _, blkID := range m.blockOrder[docID] {
		delete(m.blocks, blkID)
		delete(m.blockHist, blkID)
	}
	delete(m.blockOrder, docID)
	for _, ratID := range m.ratOrder[docID] {
		delete(m.rationales, ratID)
	}
	delete(m.ratOrder, docID)
	delete(m.comments, docID)
	delete(m.votes, docID)
	delete(m.events, docID)
	delete(m.tokenReqs, docID)
	delete(m.mentions, docID)
	delete(m.compactions, docID)

	for _, instID := range m.instOrder[docID] {
		delete(m.instances, instID)
		delete(m.instModel, instID)
		delete(m.workingMem, instID)
	}
	delete(m.instOrder, docID)

	now := time.Now().UTC()
	if !slices.Contains(m.docOrder, docID) {
		m.docOrder = append(m.docOrder, docID)
	}
	m.docs[docID] = &Document{
		ID:               docID,
		Title:            "Resilient Webhook Delivery Subsystem",
		Goal:             "Design an idempotent, congestion-safe webhook retry subsystem that guarantees p99 < 5s and zero duplicate charges.",
		TokenBudgetTotal: 200000,
		Status:           "ACTIVE",
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	b1 := &BlockView{
		ID:                "blk_1",
		DocID:             docID,
		OrderIndex:        0,
		Title:             "Scope, SLAs & Hard Constraints",
		BlockType:         "CONSTRAINT",
		Content:           "1. End-to-end delivery p99 must stay under 5 seconds for healthy endpoints.\n2. Zero duplicate side effects (strict idempotency keys required).\n3. Must protect downstream partners against thundering-herd retry storms.",
		Version:           2,
		Status:            tools.StatusLocked,
		IsConstraint:      true,
		DecisionSummary:   "p99 < 5s, strict idempotency keys, and jittered anti-thundering-herd retries are mandatory.",
		MaxDebateRounds:   3,
		RequiredApprovals: 1,
		UpdatedAt:         now,
	}
	b2 := &BlockView{
		ID:                "blk_2",
		DocID:             docID,
		OrderIndex:        1,
		Title:             "Webhook Retry Loop Design",
		BlockType:         "PARAGRAPH",
		Content:           "Current draft: On HTTP 5xx or timeout, sleep a fixed 5 seconds and retry up to 5 times directly inside the request goroutine.",
		Version:           1,
		Status:            tools.StatusDraft,
		IsConstraint:      false,
		DependsOn:         []string{"blk_1"},
		MaxDebateRounds:   3,
		RequiredApprovals: 1,
		UpdatedAt:         now,
	}
	m.blocks[b1.ID] = b1
	m.blocks[b2.ID] = b2
	m.blockOrder[docID] = []string{"blk_1", "blk_2"}
	m.blockHist[b1.ID] = map[int]string{2: b1.Content}
	m.blockHist[b2.ID] = map[int]string{1: b2.Content}

	drafter := &AuthPrincipal{
		InstanceID:  "inst_drafter_01",
		AgentID:     "agt_drafter",
		AgentName:   "drafter",
		DocID:       docID,
		Role:        "editor",
		Permissions: []string{"commenter", "suggester", "editor"},
		Status:      "ACTIVE",
		ReviewMode:  "INFORMED",
	}
	reviewer := &AuthPrincipal{
		InstanceID:  "inst_sec_01",
		AgentID:     "agt_sec_reviewer",
		AgentName:   "sec-reviewer",
		DocID:       docID,
		Role:        "reviewer_with_veto",
		Permissions: []string{"commenter", "reviewer_with_veto", "editor"},
		Status:      "ACTIVE",
		ReviewMode:  "INFORMED",
	}
	m.instances[drafter.InstanceID] = drafter
	m.instances[reviewer.InstanceID] = reviewer
	m.instModel[drafter.InstanceID] = "mdl_local_gemma4"
	m.instModel[reviewer.InstanceID] = "mdl_local_gemma4"
	m.instOrder[docID] = []string{drafter.InstanceID, reviewer.InstanceID}
	m.tokenIndex[HashToken(DemoDrafterToken)] = drafter.InstanceID
	m.tokenIndex[HashToken(DemoReviewerToken)] = reviewer.InstanceID

	m.appendEventLocked(docID, "blk_1", "", "DOCUMENT_SEEDED", nil, map[string]any{
		"message": "Seeded demo document with locked constraints (blk_1) and initial retry loop draft (blk_2 v1).",
	}, 0)

	return SeedResult{
		DocID: docID,
		DemoTokens: map[string]string{
			"inst_drafter_01": DemoDrafterToken,
			"inst_sec_01":     DemoReviewerToken,
		},
		BlocksCount:   2,
		InstanceCount: 2,
	}, nil
}

func (m *MemStore) appendEventLocked(docID, blockID, instanceID, eventType string, baseVersion *int, payload any, tokensUsed int) EventRecord {
	raw, _ := json.Marshal(payload)
	ev := EventRecord{
		ID:          m.nextSeq(),
		DocID:       docID,
		BlockID:     blockID,
		InstanceID:  instanceID,
		EventType:   eventType,
		BaseVersion: baseVersion,
		Payload:     raw,
		TokensUsed:  tokensUsed,
		CreatedAt:   time.Now().UTC(),
	}
	m.events[docID] = append(m.events[docID], ev)
	return ev
}

func (m *MemStore) toInstanceViewLocked(p *AuthPrincipal) InstanceView {
	hint := ""
	if p.InstanceID == "inst_drafter_01" {
		hint = DemoDrafterToken
	} else if p.InstanceID == "inst_sec_01" {
		hint = DemoReviewerToken
	}
	docTitle := ""
	if doc, ok := m.docs[p.DocID]; ok {
		docTitle = doc.Title
	}
	maxSteps := p.MaxStepsPerTurn
	if maxSteps <= 0 {
		maxSteps = 8
	}
	var bSteps map[string]int
	if len(p.BlockMaxSteps) > 0 {
		bSteps = make(map[string]int, len(p.BlockMaxSteps))
		for k, v := range p.BlockMaxSteps {
			bSteps[k] = v
		}
	}
	return InstanceView{
		ID:              p.InstanceID,
		AgentID:         p.AgentID,
		AgentName:       p.AgentName,
		ModelConfigID:   m.instModel[p.InstanceID],
		DocID:           p.DocID,
		DocTitle:        docTitle,
		Role:            p.Role,
		ReviewMode:      p.ReviewMode,
		TokenCap:        p.TokenCap,
		TokensUsed:      p.TokensUsed,
		MaxStepsPerTurn: maxSteps,
		BlockMaxSteps:   bSteps,
		Status:          p.Status,
		DevTokenHint:    hint,
	}
}

func (m *MemStore) GetDocumentSnapshot(_ context.Context, docID string) (DocumentSnapshot, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	doc, ok := m.docs[docID]
	if !ok {
		return DocumentSnapshot{}, fmt.Errorf("document %q not found", docID)
	}

	blocks := make([]BlockView, 0, len(m.blockOrder[docID]))
	for _, id := range m.blockOrder[docID] {
		bv := *m.blocks[id]
		unresolved := 0
		for _, c := range m.comments[docID] {
			if c.BlockID == bv.ID && !c.Resolved && !c.Archived {
				unresolved++
			}
		}
		bv.UnresolvedComments = unresolved
		blocks = append(blocks, bv)
	}

	insts := make([]InstanceView, 0, len(m.instOrder[docID]))
	for _, id := range m.instOrder[docID] {
		insts = append(insts, m.toInstanceViewLocked(m.instances[id]))
	}

	rats := make([]tools.Rationale, 0, len(m.ratOrder[docID]))
	for i := len(m.ratOrder[docID]) - 1; i >= 0; i-- {
		rats = append(rats, *m.rationales[m.ratOrder[docID][i]])
	}

	cmts := make([]CommentView, 0, len(m.comments[docID]))
	for _, c := range m.comments[docID] {
		cmts = append(cmts, *c)
	}

	votes := make([]tools.Vote, 0, len(m.votes[docID]))
	for _, v := range m.votes[docID] {
		votes = append(votes, *v)
	}

	evs := make([]EventRecord, len(m.events[docID]))
	copy(evs, m.events[docID])
	slices.Reverse(evs)
	archivedCount := 0
	for _, ev := range evs {
		if ev.Archived {
			archivedCount++
		}
	}

	tReqs := make([]TokenRequestRecord, 0, len(m.tokenReqs[docID]))
	for i := len(m.tokenReqs[docID]) - 1; i >= 0; i-- {
		tReqs = append(tReqs, *m.tokenReqs[docID][i])
	}

	mnts := make([]MentionRecord, 0, len(m.mentions[docID]))
	for i := len(m.mentions[docID]) - 1; i >= 0; i-- {
		mnts = append(mnts, *m.mentions[docID][i])
	}

	cmps := make([]StewardCompactionRecord, 0, len(m.compactions[docID]))
	for i := len(m.compactions[docID]) - 1; i >= 0; i-- {
		cmps = append(cmps, *m.compactions[docID][i])
	}

	return DocumentSnapshot{
		Document:          *doc,
		Blocks:            blocks,
		Instances:         insts,
		Rationales:        rats,
		Comments:          cmts,
		Votes:             votes,
		Events:            evs,
		TokenRequests:     tReqs,
		Mentions:          mnts,
		StewardPreviews:   cmps,
		ArchivedEventsNum: archivedCount,
	}, nil
}

func (m *MemStore) GetDocOutline(_ context.Context, docID string, includeSummaries bool) (OutlineResult, *tools.ToolError) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	doc, ok := m.docs[docID]
	if !ok {
		return OutlineResult{}, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("document %q not found", docID)}
	}
	items := make([]OutlineBlock, 0, len(m.blockOrder[docID]))
	for _, id := range m.blockOrder[docID] {
		b := m.blocks[id]
		unresolved := 0
		for _, c := range m.comments[docID] {
			if c.BlockID == b.ID && !c.Resolved && !c.Archived {
				unresolved++
			}
		}
		summary := ""
		if includeSummaries {
			summary = b.DecisionSummary
		}
		items = append(items, OutlineBlock{
			ID:                 b.ID,
			Title:              b.Title,
			BlockType:          b.BlockType,
			Version:            b.Version,
			Status:             b.Status,
			IsConstraint:       b.IsConstraint,
			DecisionSummary:    summary,
			DependsOn:          b.DependsOn,
			UnresolvedComments: unresolved,
		})
	}
	return OutlineResult{
		DocID:  doc.ID,
		Title:  doc.Title,
		Goal:   doc.Goal,
		Blocks: items,
	}, nil
}

func (m *MemStore) ReadBlock(_ context.Context, docID, instanceID, blockID string, includeThreads bool) (ReadBlockResult, *tools.ToolError) {
	m.mu.Lock()
	defer m.mu.Unlock()

	b, ok := m.blocks[blockID]
	if !ok || b.DocID != docID {
		return ReadBlockResult{}, &tools.ToolError{
			Code:         tools.ErrNotFound,
			Message:      fmt.Sprintf("block %q not found in document %q", blockID, docID),
			RecoveryHint: "Call get_doc_outline to list valid block IDs.",
		}
	}

	lastSeen := 0
	if instanceID != "" {
		lastSeen = m.cursors[instanceID+":"+blockID]
		m.cursors[instanceID+":"+blockID] = b.Version
	}

	var diffFromLast string
	if lastSeen > 0 && lastSeen < b.Version {
		if oldText, ok := m.blockHist[b.ID][lastSeen]; ok {
			diffFromLast = ComputeLineDiff(oldText, b.Content)
		}
	}

	var threads []tools.Comment
	if includeThreads {
		for _, c := range m.comments[docID] {
			if c.BlockID == b.ID && !c.Resolved && !c.Archived {
				threads = append(threads, tools.Comment{
					ID:           c.ID,
					BlockID:      c.BlockID,
					BaseVersion:  c.BaseVersion,
					InstanceID:   c.InstanceID,
					Content:      c.Content,
					QuotedAnchor: c.QuotedAnchor,
					RationaleID:  c.RationaleID,
					Mentions:     c.Mentions,
					Resolved:     c.Resolved,
					CreatedAt:    c.CreatedAt,
				})
			}
		}
	}

	var activeVotes []tools.Vote
	for _, v := range m.votes[docID] {
		if v.BlockID == b.ID && v.BlockVersion == b.Version && !v.Superseded {
			activeVotes = append(activeVotes, *v)
		}
	}

	return ReadBlockResult{
		BlockID:           b.ID,
		Title:             b.Title,
		Version:           b.Version,
		Status:            b.Status,
		IsConstraint:      b.IsConstraint,
		ContextModeUsed:   "FULL_BLOCK",
		LastSeenVersion:   lastSeen,
		Content:           b.Content,
		DiffFromLastSeen:  diffFromLast,
		UnresolvedThreads: threads,
		ActiveVotes:       activeVotes,
	}, nil
}

func (m *MemStore) GetReadCursor(_ context.Context, instanceID, blockID string) (int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cursors[instanceID+":"+blockID], nil
}

func (m *MemStore) GetBlockVersionContent(_ context.Context, docID, blockID string, version int) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	b, ok := m.blocks[blockID]
	if !ok || b.DocID != docID {
		return "", fmt.Errorf("block %q not found", blockID)
	}
	if txt, ok := m.blockHist[blockID][version]; ok {
		return txt, nil
	}
	return "", fmt.Errorf("version %d not archived for block %q", version, blockID)
}

func (m *MemStore) RecordRationale(_ context.Context, caller tools.CallerContext, docID string, in RecordRationaleInput) (tools.Rationale, *tools.ToolError) {
	if strings.TrimSpace(in.BlockID) == "" || strings.TrimSpace(in.Claim) == "" || strings.TrimSpace(in.Reasoning) == "" {
		return tools.Rationale{}, &tools.ToolError{Code: tools.ErrValidation, Message: "block_id, claim, and reasoning are required"}
	}
	if len(in.Claim) > 280 {
		return tools.Rationale{}, &tools.ToolError{Code: tools.ErrValidation, Message: "claim exceeds 280 characters"}
	}
	conf := 0.85
	if in.Confidence != nil {
		conf = *in.Confidence
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	b, ok := m.blocks[in.BlockID]
	if !ok || b.DocID != docID {
		return tools.Rationale{}, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("block %q not found", in.BlockID)}
	}

	rat := &tools.Rationale{
		ID:                   m.nextID("rat"),
		BlockID:              in.BlockID,
		InstanceID:           caller.InstanceID,
		Claim:                in.Claim,
		Reasoning:            in.Reasoning,
		Evidence:             in.Evidence,
		AlternativesRejected: in.AlternativesRejected,
		Confidence:           conf,
		CreatedAt:            time.Now().UTC(),
	}
	m.rationales[rat.ID] = rat
	m.ratOrder[docID] = append(m.ratOrder[docID], rat.ID)
	m.appendEventLocked(docID, in.BlockID, caller.InstanceID, "RATIONALE", &b.Version, map[string]any{
		"rationale_id": rat.ID,
		"claim":        rat.Claim,
	}, 0)

	return *rat, nil
}

func (m *MemStore) ReadBlockRationales(_ context.Context, docID, blockID string, limit int) ([]tools.Rationale, *tools.ToolError) {
	if limit <= 0 || limit > 20 {
		limit = 5
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	b, ok := m.blocks[blockID]
	if !ok || b.DocID != docID {
		return nil, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("block %q not found", blockID)}
	}
	order := m.ratOrder[docID]
	out := make([]tools.Rationale, 0, limit)
	for i := len(order) - 1; i >= 0 && len(out) < limit; i-- {
		r := m.rationales[order[i]]
		if r.BlockID == blockID {
			out = append(out, *r)
		}
	}
	return out, nil
}

func (m *MemStore) escalateBlockLocked(docID string, b *BlockView, reason string) {
	b.Status = tools.StatusEscalated
	for _, mnt := range m.mentions[docID] {
		if mnt.BlockID == b.ID && (mnt.Status == "PENDING" || mnt.Status == "DELIVERED") {
			mnt.Status = "ESCALATED_HUMAN"
		}
	}
	m.appendEventLocked(docID, b.ID, "", "DEADLOCK_ESCALATED", &b.Version, map[string]any{
		"reason":       reason,
		"debate_round": b.DebateRound,
		"churn_count":  b.ChurnCount,
	}, 0)
}

func (m *MemStore) ProposeEdit(_ context.Context, caller tools.CallerContext, docID string, in ProposeEditInput) (ProposeEditResult, *tools.ToolError) {
	if !hasAnyRole(caller, "editor", "suggester") {
		return ProposeEditResult{}, &tools.ToolError{
			Code:         tools.ErrForbiddenRole,
			Message:      fmt.Sprintf("role %q cannot call propose_edit", caller.Role),
			RecoveryHint: "Use add_comment or vote_resolve instead.",
		}
	}
	if strings.TrimSpace(in.BlockID) == "" || in.ExpectedVersion <= 0 || strings.TrimSpace(in.NewContent) == "" || strings.TrimSpace(in.RationaleID) == "" {
		return ProposeEditResult{}, &tools.ToolError{
			Code:         tools.ErrValidation,
			Message:      "block_id, expected_version (>0), new_content, and rationale_id are required",
			RecoveryHint: "Call record_rationale first, then pass rationale_id and expected_version.",
		}
	}

	submit := true
	if in.SubmitForReview != nil {
		submit = *in.SubmitForReview
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	b, ok := m.blocks[in.BlockID]
	if !ok || b.DocID != docID {
		return ProposeEditResult{}, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("block %q not found", in.BlockID)}
	}
	if _, ok := m.rationales[in.RationaleID]; !ok {
		return ProposeEditResult{}, &tools.ToolError{
			Code:         tools.ErrValidation,
			Message:      fmt.Sprintf("rationale_id %q not found", in.RationaleID),
			Retryable:    true,
			RecoveryHint: "Call record_rationale before propose_edit.",
		}
	}
	if b.Status == tools.StatusLocked || b.IsConstraint {
		return ProposeEditResult{}, &tools.ToolError{
			Code:         tools.ErrInvalidState,
			Message:      fmt.Sprintf("block %q is %s and immutable to agents", b.ID, b.Status),
			RecoveryHint: "Leave an add_comment for the human Owner instead.",
		}
	}
	if b.Status == tools.StatusConsensus {
		return ProposeEditResult{}, &tools.ToolError{
			Code:         tools.ErrInvalidState,
			Message:      fmt.Sprintf("block %q already reached CONSENSUS", b.ID),
			RecoveryHint: "Leave an add_comment for the human Owner instead.",
		}
	}
	if b.Status == tools.StatusEscalated {
		return ProposeEditResult{}, &tools.ToolError{
			Code:    tools.ErrDeadlockEscalated,
			Message: fmt.Sprintf("block %q is ESCALATED awaiting human decision", b.ID),
		}
	}

	if b.Version != in.ExpectedVersion {
		diff := ComputeLineDiff(in.NewContent, b.Content)
		exp := in.ExpectedVersion
		m.appendEventLocked(docID, b.ID, caller.InstanceID, "CONFLICT", &exp, map[string]any{
			"expected_version":    in.ExpectedVersion,
			"current_version":     b.Version,
			"diff_since_expected": diff,
		}, 0)
		return ProposeEditResult{}, &tools.ToolError{
			Code:         tools.ErrConflictOCC,
			Message:      fmt.Sprintf("Block version mismatch: expected %d, current is %d.", in.ExpectedVersion, b.Version),
			Retryable:    true,
			RecoveryHint: fmt.Sprintf("Re-evaluate your proposal against latest_content and resubmit with expected_version: %d, or attach feedback via add_comment.", b.Version),
			Details: map[string]any{
				"block_id":            b.ID,
				"expected_version":    in.ExpectedVersion,
				"current_version":     b.Version,
				"latest_content":      b.Content,
				"diff_since_expected": diff,
			},
		}
	}

	if b.Status == tools.StatusContested && b.DebateRound >= b.MaxDebateRounds {
		m.escalateBlockLocked(docID, b, "max_debate_rounds reached")
		return ProposeEditResult{}, &tools.ToolError{
			Code:    tools.ErrDeadlockEscalated,
			Message: "max_debate_rounds reached; block escalated to human decision",
		}
	}

	diff := ComputeLineDiff(b.Content, in.NewContent)
	oldVer := b.Version
	b.Content = in.NewContent
	b.Version++
	b.LastAuthorInstID = caller.InstanceID
	b.LatestDiff = diff
	b.ChurnCount = 0
	b.UpdatedAt = time.Now().UTC()
	if m.blockHist[b.ID] == nil {
		m.blockHist[b.ID] = make(map[int]string)
	}
	m.blockHist[b.ID][b.Version] = b.Content

	if submit {
		b.Status = tools.StatusUnderReview
		if b.DebateRound == 0 {
			b.DebateRound = 1
		}
	}

	for _, v := range m.votes[docID] {
		if v.BlockID == b.ID && v.BlockVersion < b.Version {
			v.Superseded = true
		}
	}

	ev := m.appendEventLocked(docID, b.ID, caller.InstanceID, "EDIT", &oldVer, map[string]any{
		"new_version":      b.Version,
		"summary":          in.Summary,
		"rationale_id":     in.RationaleID,
		"diff":             diff,
		"previous_content": m.blockHist[b.ID][oldVer],
		"new_content":      in.NewContent,
	}, 0)

	return ProposeEditResult{
		BlockID:    b.ID,
		NewVersion: b.Version,
		Status:     b.Status,
		Diff:       diff,
		Event:      ev,
	}, nil
}

func (m *MemStore) AddComment(_ context.Context, caller tools.CallerContext, docID string, in AddCommentInput) (tools.Comment, *tools.ToolError) {
	if strings.EqualFold(caller.Role, "viewer") {
		return tools.Comment{}, &tools.ToolError{Code: tools.ErrForbiddenRole, Message: "viewer role cannot add comments"}
	}
	if strings.TrimSpace(in.BlockID) == "" || in.BaseVersion <= 0 || strings.TrimSpace(in.Content) == "" {
		return tools.Comment{}, &tools.ToolError{Code: tools.ErrValidation, Message: "block_id, base_version (>0), and content are required"}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	doc := m.docs[docID]
	b, ok := m.blocks[in.BlockID]
	if !ok || b.DocID != docID {
		return tools.Comment{}, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("block %q not found", in.BlockID)}
	}
	if in.RationaleID != "" {
		if _, ok := m.rationales[in.RationaleID]; !ok {
			return tools.Comment{}, &tools.ToolError{Code: tools.ErrValidation, Message: fmt.Sprintf("rationale_id %q not found", in.RationaleID), Retryable: true}
		}
	}

	// Validate @mentions against active 1:1 instances and hop_count guardrail.
	for _, mnt := range in.Mentions {
		target, ok := m.resolveTargetInstanceLocked(docID, mnt.Target)
		if !ok {
			return tools.Comment{}, &tools.ToolError{
				Code:    tools.ErrValidation,
				Message: fmt.Sprintf("mention target %q is not an active instance in document %q", mnt.Target, docID),
			}
		}
		prevHops := m.maxThreadHopsLocked(docID, b.ID, target.InstanceID)
		if prevHops+1 > DefaultMaxHops {
			m.escalateBlockLocked(docID, b, fmt.Sprintf("mention hop_count exceeded max (%d)", DefaultMaxHops))
			return tools.Comment{}, &tools.ToolError{
				Code:    tools.ErrMentionDepthExceeded,
				Message: fmt.Sprintf("mention depth exceeded max hops (%d); block escalated to human", DefaultMaxHops),
			}
		}
	}

	c := &CommentView{
		ID:           m.nextID("cmt"),
		BlockID:      in.BlockID,
		BaseVersion:  in.BaseVersion,
		InstanceID:   caller.InstanceID,
		Content:      in.Content,
		QuotedAnchor: in.QuotedAnchor,
		RationaleID:  in.RationaleID,
		Mentions:     in.Mentions,
		CreatedAt:    time.Now().UTC(),
	}
	m.comments[docID] = append(m.comments[docID], c)
	ev := m.appendEventLocked(docID, in.BlockID, caller.InstanceID, "COMMENT", &in.BaseVersion, map[string]any{
		"comment_id": c.ID,
		"content":    c.Content,
		"mentions":   c.Mentions,
	}, 0)

	// Create persistent agent_mentions rows.
	budgetExhausted := doc != nil && doc.TokenBudgetUsed >= doc.TokenBudgetTotal
	for _, mnt := range in.Mentions {
		target, _ := m.resolveTargetInstanceLocked(docID, mnt.Target)
		prevHops := m.maxThreadHopsLocked(docID, b.ID, target.InstanceID)
		status := "PENDING"
		if budgetExhausted || (target.TokenCap != nil && target.TokensUsed >= *target.TokenCap) {
			status = "BLOCKED_BUDGET"
		}
		if b.Status == tools.StatusEscalated {
			status = "ESCALATED_HUMAN"
		}
		evID := ev.ID
		m.mentions[docID] = append(m.mentions[docID], &MentionRecord{
			ID:             m.nextID("mnt"),
			DeliveryID:     m.nextID("dlv"),
			DocID:          docID,
			BlockID:        b.ID,
			EventID:        &evID,
			FromInstanceID: caller.InstanceID,
			ToInstanceID:   target.InstanceID,
			ThreadID:       "thr_" + b.ID,
			Reason:         mnt.Reason,
			ExpectedAction: mnt.ExpectedAction,
			Status:         status,
			HopCount:       prevHops + 1,
			CreatedAt:      time.Now().UTC(),
		})
	}

	// Infinite polite churn guard.
	if b.Status == tools.StatusUnderReview || b.Status == tools.StatusContested {
		b.ChurnCount++
		if b.ChurnCount >= DefaultMaxChurn {
			m.escalateBlockLocked(docID, b, fmt.Sprintf("polite churn threshold reached (%d comments without vote)", b.ChurnCount))
		}
	}

	return tools.Comment{
		ID:           c.ID,
		BlockID:      c.BlockID,
		BaseVersion:  c.BaseVersion,
		InstanceID:   c.InstanceID,
		Content:      c.Content,
		QuotedAnchor: c.QuotedAnchor,
		RationaleID:  c.RationaleID,
		Mentions:     c.Mentions,
		Resolved:     c.Resolved,
		CreatedAt:    c.CreatedAt,
	}, nil
}

func (m *MemStore) resolveTargetInstanceLocked(docID, target string) (*AuthPrincipal, bool) {
	if p, ok := m.instances[target]; ok && p.DocID == docID && p.Status == "ACTIVE" {
		return p, true
	}
	if strings.HasPrefix(target, "role:") {
		role := strings.TrimPrefix(target, "role:")
		for _, id := range m.instOrder[docID] {
			p := m.instances[id]
			if p.Status == "ACTIVE" && strings.EqualFold(p.Role, role) {
				return p, true
			}
		}
	}
	return nil, false
}

func (m *MemStore) maxThreadHopsLocked(docID, blockID, instID string) int {
	maxHop := 0
	for _, mnt := range m.mentions[docID] {
		if mnt.BlockID == blockID && mnt.ToInstanceID == instID && mnt.HopCount > maxHop {
			maxHop = mnt.HopCount
		}
	}
	return maxHop
}

func (m *MemStore) VoteResolve(_ context.Context, caller tools.CallerContext, docID string, in VoteResolveInput) (VoteResolveResult, *tools.ToolError) {
	if strings.EqualFold(caller.Role, "viewer") {
		return VoteResolveResult{}, &tools.ToolError{Code: tools.ErrForbiddenRole, Message: "viewer role cannot vote"}
	}
	vote := strings.ToUpper(strings.TrimSpace(in.Vote))
	if !slices.Contains([]string{"APPROVE", "OBJECT", "VETO", "ABSTAIN"}, vote) {
		return VoteResolveResult{}, &tools.ToolError{Code: tools.ErrValidation, Message: fmt.Sprintf("invalid vote %q", in.Vote)}
	}
	if vote == "VETO" && !hasAnyRole(caller, "reviewer_with_veto") {
		return VoteResolveResult{}, &tools.ToolError{Code: tools.ErrForbiddenRole, Message: fmt.Sprintf("role %q cannot cast VETO", caller.Role)}
	}
	if (vote == "OBJECT" || vote == "VETO") && strings.TrimSpace(in.RationaleID) == "" {
		return VoteResolveResult{}, &tools.ToolError{Code: tools.ErrValidation, Message: "rationale_id is required for OBJECT/VETO", Retryable: true}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	b, ok := m.blocks[in.BlockID]
	if !ok || b.DocID != docID {
		return VoteResolveResult{}, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("block %q not found", in.BlockID)}
	}
	if in.BlockVersion != b.Version {
		return VoteResolveResult{}, &tools.ToolError{
			Code:    tools.ErrConflictOCC,
			Message: fmt.Sprintf("cannot vote on version %d; current version is %d", in.BlockVersion, b.Version),
		}
	}
	if vote == "APPROVE" && b.LastAuthorInstID != "" && b.LastAuthorInstID == caller.InstanceID {
		return VoteResolveResult{}, &tools.ToolError{Code: tools.ErrForbiddenRole, Message: "author instance cannot self-approve its own version"}
	}

	updated := false
	for _, v := range m.votes[docID] {
		if v.BlockID == b.ID && v.BlockVersion == b.Version && v.InstanceID == caller.InstanceID && !v.Superseded {
			v.Vote = vote
			v.RationaleID = in.RationaleID
			v.CreatedAt = time.Now().UTC()
			updated = true
			break
		}
	}
	if !updated {
		m.votes[docID] = append(m.votes[docID], &tools.Vote{
			BlockID:      b.ID,
			BlockVersion: b.Version,
			InstanceID:   caller.InstanceID,
			Vote:         vote,
			RationaleID:  in.RationaleID,
			CreatedAt:    time.Now().UTC(),
		})
	}

	approvals, vetoes, objections := 0, 0, 0
	for _, v := range m.votes[docID] {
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
	b.ChurnCount = 0
	switch {
	case vetoes > 0 || objections > 0:
		b.DebateRound++
		if b.DebateRound >= b.MaxDebateRounds {
			m.escalateBlockLocked(docID, b, "max_debate_rounds reached on objection/veto")
		} else {
			b.Status = tools.StatusContested
		}
	case approvals >= b.RequiredApprovals:
		b.Status = tools.StatusConsensus
	}

	m.appendEventLocked(docID, b.ID, caller.InstanceID, "VOTE", &b.Version, map[string]any{
		"vote":       vote,
		"new_status": b.Status,
	}, 0)

	return VoteResolveResult{
		BlockID:           b.ID,
		BlockVersion:      b.Version,
		NewStatus:         b.Status,
		ApprovalsCurrent:  approvals,
		ApprovalsRequired: b.RequiredApprovals,
		ActiveVetoes:      vetoes,
	}, nil
}

func (m *MemStore) CheckBudget(_ context.Context, docID, instanceID string) *tools.ToolError {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if doc, ok := m.docs[docID]; ok && doc.TokenBudgetUsed >= doc.TokenBudgetTotal {
		return &tools.ToolError{
			Code:         tools.ErrBudgetExhausted,
			Message:      fmt.Sprintf("document token budget exhausted (%d / %d); increase budget to continue", doc.TokenBudgetUsed, doc.TokenBudgetTotal),
			RecoveryHint: "Call request_token_grant or ask the human owner to increase the document budget via + Budget.",
		}
	}
	if instanceID != "" {
		if p, ok := m.instances[instanceID]; ok && p.TokenCap != nil && p.TokensUsed >= *p.TokenCap {
			return &tools.ToolError{
				Code:         tools.ErrBudgetExhausted,
				Message:      fmt.Sprintf("instance %q token cap exhausted (%d / %d)", instanceID, p.TokensUsed, *p.TokenCap),
				RecoveryHint: "Call request_token_grant or ask the human owner to raise this instance's token_cap.",
			}
		}
	}
	return nil
}

func (m *MemStore) RecordUsage(_ context.Context, docID, instanceID, blockID string, tokensUsed int, eventType string, payload any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if doc, ok := m.docs[docID]; ok && tokensUsed > 0 {
		doc.TokenBudgetUsed += tokensUsed
		doc.UpdatedAt = time.Now().UTC()
	}
	if inst, ok := m.instances[instanceID]; ok && tokensUsed > 0 {
		inst.TokensUsed += tokensUsed
	}
	if eventType != "" {
		m.appendEventLocked(docID, blockID, instanceID, eventType, nil, payload, tokensUsed)
	}
	return nil
}

func (m *MemStore) RequestTokenGrant(_ context.Context, caller tools.CallerContext, docID string, in RequestTokenGrantInput) (TokenRequestRecord, *tools.ToolError) {
	if in.RequestedTokens < 100 || strings.TrimSpace(in.Justification) == "" || strings.TrimSpace(in.Scope) == "" {
		return TokenRequestRecord{}, &tools.ToolError{
			Code:    tools.ErrValidation,
			Message: "requested_tokens (>=100), scope, and justification are required",
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if inst, ok := m.instances[caller.InstanceID]; ok {
		inst.Status = "PAUSED_AWAITING_BUDGET"
	}
	rec := &TokenRequestRecord{
		ID:              m.nextID("tkr"),
		DocID:           docID,
		InstanceID:      caller.InstanceID,
		BlockID:         in.BlockID,
		RequestedTokens: in.RequestedTokens,
		Justification:   in.Justification,
		Status:          "PENDING",
		CreatedAt:       time.Now().UTC(),
	}
	m.tokenReqs[docID] = append(m.tokenReqs[docID], rec)
	m.appendEventLocked(docID, in.BlockID, caller.InstanceID, "TOKEN_REQUEST", nil, map[string]any{
		"request_id":       rec.ID,
		"requested_tokens": rec.RequestedTokens,
		"scope":            in.Scope,
		"justification":    in.Justification,
	}, 0)
	return *rec, nil
}

func (m *MemStore) ResolveTokenGrant(_ context.Context, docID, reqID string, in ResolveTokenGrantInput) (TokenRequestRecord, error) {
	decision := strings.ToUpper(strings.TrimSpace(in.Decision))
	if decision != "APPROVE" && decision != "DENY" {
		return TokenRequestRecord{}, fmt.Errorf("invalid decision %q (expected APPROVE or DENY)", in.Decision)
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	var target *TokenRequestRecord
	for _, r := range m.tokenReqs[docID] {
		if r.ID == reqID {
			target = r
			break
		}
	}
	if target == nil {
		return TokenRequestRecord{}, fmt.Errorf("token request %q not found", reqID)
	}

	now := time.Now().UTC()
	target.ResolvedAt = &now
	target.HumanNote = in.HumanNote

	if decision == "APPROVE" {
		granted := in.GrantedTokens
		if granted <= 0 {
			granted = target.RequestedTokens
		}
		target.Status = "APPROVED"
		target.GrantedTokens = &granted
		if doc, ok := m.docs[docID]; ok {
			doc.TokenBudgetTotal += granted
		}
		if inst, ok := m.instances[target.InstanceID]; ok {
			inst.Status = "ACTIVE"
			if inst.TokenCap != nil {
				*inst.TokenCap += granted
			}
		}
		for _, mnt := range m.mentions[docID] {
			if mnt.ToInstanceID == target.InstanceID && mnt.Status == "BLOCKED_BUDGET" {
				mnt.Status = "PENDING"
			}
		}
	} else {
		target.Status = "DENIED"
		if in.FreezeBlock && target.BlockID != "" {
			if b, ok := m.blocks[target.BlockID]; ok {
				b.Status = tools.StatusLocked
			}
		}
	}

	m.appendEventLocked(docID, target.BlockID, "human", "TOKEN_GRANT_RESOLVED", nil, map[string]any{
		"request_id":     target.ID,
		"decision":       decision,
		"granted_tokens": target.GrantedTokens,
		"human_note":     in.HumanNote,
	}, 0)

	return *target, nil
}

func (m *MemStore) ListPendingMentions(_ context.Context, docID, instanceID string, limit int) ([]MentionRecord, *tools.ToolError) {
	if limit <= 0 || limit > 20 {
		limit = 5
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now().UTC()
	leaseExp := now.Add(2 * time.Minute)
	var claimed []MentionRecord
	for _, mnt := range m.mentions[docID] {
		if mnt.ToInstanceID != instanceID {
			continue
		}
		leaseExpired := mnt.Status == "CLAIMED" && mnt.LeaseExpiresAt != nil && now.After(*mnt.LeaseExpiresAt)
		if mnt.Status == "PENDING" || mnt.Status == "DELIVERED" || leaseExpired {
			mnt.Status = "CLAIMED"
			mnt.ClaimedAt = &now
			mnt.LeaseExpiresAt = &leaseExp
			claimed = append(claimed, *mnt)
			if len(claimed) >= limit {
				break
			}
		}
	}
	return claimed, nil
}

func (m *MemStore) ResolveMention(_ context.Context, docID, instanceID, mentionID string) (MentionRecord, *tools.ToolError) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, mnt := range m.mentions[docID] {
		if mnt.ID == mentionID && mnt.ToInstanceID == instanceID {
			mnt.Status = "RESOLVED"
			return *mnt, nil
		}
	}
	return MentionRecord{}, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("mention %q not found", mentionID)}
}

func (m *MemStore) MarkMentionDelivered(_ context.Context, mentionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, list := range m.mentions {
		for _, mnt := range list {
			if mnt.ID == mentionID && mnt.Status == "PENDING" {
				mnt.Status = "DELIVERED"
				return nil
			}
		}
	}
	return nil
}

func (m *MemStore) HumanBlockAction(_ context.Context, docID, blockID string, in HumanBlockActionInput) (BlockView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	b, ok := m.blocks[blockID]
	if !ok || b.DocID != docID {
		return BlockView{}, fmt.Errorf("block %q not found", blockID)
	}

	switch strings.ToLower(strings.TrimSpace(in.Action)) {
	case "accept":
		for _, v := range m.votes[docID] {
			if v.BlockID == b.ID && v.BlockVersion == b.Version && (v.Vote == "VETO" || v.Vote == "OBJECT") {
				v.Superseded = true
			}
		}
		b.Status = tools.StatusConsensus
		b.ChurnCount = 0
	case "lock":
		b.Status = tools.StatusLocked
		if in.IsConstraint != nil {
			b.IsConstraint = *in.IsConstraint
		}
	case "unlock":
		b.Status = tools.StatusDraft
		b.IsConstraint = false
	case "grant_rounds":
		extra := in.ExtraRounds
		if extra <= 0 {
			extra = 1
		}
		b.MaxDebateRounds += extra
		b.ChurnCount = 0
		b.Status = tools.StatusUnderReview
		if strings.TrimSpace(in.Hint) != "" {
			m.comments[docID] = append(m.comments[docID], &CommentView{
				ID:          m.nextID("cmt"),
				BlockID:     b.ID,
				BaseVersion: b.Version,
				InstanceID:  "human_owner",
				Content:     "[Human Hint] " + strings.TrimSpace(in.Hint),
				CreatedAt:   time.Now().UTC(),
			})
		}
	case "dismiss_veto":
		for _, v := range m.votes[docID] {
			if v.BlockID == b.ID && v.BlockVersion == b.Version && (v.Vote == "VETO" || v.Vote == "OBJECT") {
				v.Superseded = true
			}
		}
		b.Status = tools.StatusConsensus
		b.ChurnCount = 0
	case "override_edit":
		if strings.TrimSpace(in.NewContent) == "" {
			return BlockView{}, errors.New("new_content is required for override_edit")
		}
		prevContent := b.Content
		b.LatestDiff = ComputeLineDiff(prevContent, in.NewContent)
		b.Content = in.NewContent
		b.Version++
		b.LastAuthorInstID = "human_owner"
		b.ChurnCount = 0
		if m.blockHist[b.ID] == nil {
			m.blockHist[b.ID] = make(map[int]string)
		}
		m.blockHist[b.ID][b.Version] = b.Content
		if in.LockAfter {
			b.Status = tools.StatusLocked
		} else {
			b.Status = tools.StatusUnderReview
		}
		b.UpdatedAt = time.Now().UTC()
		m.appendEventLocked(docID, b.ID, "human_owner", "HUMAN_OVERRIDE", &b.Version, map[string]any{
			"action":           in.Action,
			"new_status":       b.Status,
			"diff":             b.LatestDiff,
			"previous_content": prevContent,
			"new_content":      b.Content,
		}, 0)
		return *b, nil
	default:
		return BlockView{}, fmt.Errorf("unknown human action %q", in.Action)
	}

	b.UpdatedAt = time.Now().UTC()
	m.appendEventLocked(docID, b.ID, "human_owner", "HUMAN_OVERRIDE", &b.Version, map[string]any{
		"action":     in.Action,
		"new_status": b.Status,
		"hint":       in.Hint,
	}, 0)
	return *b, nil
}

func (m *MemStore) GetBlockHistory(_ context.Context, docID, blockID string) (BlockHistoryResult, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	doc, ok := m.docs[docID]
	if !ok {
		return BlockHistoryResult{}, fmt.Errorf("document %q not found", docID)
	}
	b, ok := m.blocks[blockID]
	if !ok || b.DocID != docID {
		return BlockHistoryResult{}, fmt.Errorf("block %q not found", blockID)
	}

	res := BlockHistoryResult{
		DocID:    doc.ID,
		DocTitle: doc.Title,
		BlockID:  b.ID,
		Title:    b.Title,
	}

	runningContent := m.blockHist[b.ID][1]
	if runningContent == "" {
		runningContent = b.Content
	}
	runningVer := 1
	stepNum := 0

	// Seed step 0 if first event is not an EDIT from v1.
	for _, ev := range m.events[docID] {
		if ev.BlockID != blockID {
			continue
		}
		stepNum++
		var pMap map[string]any
		_ = json.Unmarshal(ev.Payload, &pMap)

		if ev.EventType == "EDIT" || (ev.EventType == "HUMAN_OVERRIDE" && pMap["action"] == "override_edit") {
			if nc, ok := pMap["new_content"].(string); ok && nc != "" {
				runningContent = nc
			}
			if nv, ok := pMap["new_version"].(float64); ok && nv > 0 {
				runningVer = int(nv)
			} else {
				runningVer++
			}
		}
		if curTxt, ok := m.blockHist[b.ID][runningVer]; ok && curTxt != "" && (ev.EventType == "EDIT" || (ev.EventType == "HUMAN_OVERRIDE" && pMap["action"] == "override_edit")) {
			runningContent = curTxt
		}

		actorKind, agentName := classifyActor(ev.InstanceID, func(id string) string {
			if p, ok := m.instances[id]; ok {
				return p.AgentName
			}
			return ""
		})

		step := BlockHistoryStep{
			Step:       stepNum,
			EventID:    ev.ID,
			EventType:  ev.EventType,
			ActorKind:  actorKind,
			InstanceID: ev.InstanceID,
			AgentName:  agentName,
			Version:    runningVer,
			Content:    runningContent,
			Payload:    ev.Payload,
			CreatedAt:  ev.CreatedAt,
		}
		if diff, ok := pMap["diff"].(string); ok {
			step.Diff = diff
		}
		if sum, ok := pMap["summary"].(string); ok {
			step.Summary = sum
		}
		if ratID, ok := pMap["rationale_id"].(string); ok && ratID != "" {
			if r, ok := m.rationales[ratID]; ok {
				step.RationaleClaim = r.Claim
				step.RationaleReasoning = r.Reasoning
			}
		}
		res.Steps = append(res.Steps, step)
	}

	if len(res.Steps) == 0 {
		res.Steps = append(res.Steps, BlockHistoryStep{
			Step:      1,
			EventType: "SNAPSHOT",
			ActorKind: "system",
			AgentName: "system",
			Version:   b.Version,
			Content:   b.Content,
			CreatedAt: b.UpdatedAt,
		})
	}
	return res, nil
}

func classifyActor(instanceID string, lookup func(string) string) (kind string, name string) {
	switch {
	case instanceID == "" || instanceID == "system":
		return "system", "system"
	case instanceID == "human_owner" || instanceID == "human":
		return "human", "human_owner"
	default:
		if n := lookup(instanceID); n != "" {
			return "agent", n
		}
		return "agent", instanceID
	}
}

func (m *MemStore) ProposeStewardCompaction(_ context.Context, caller tools.CallerContext, docID string, in StewardCompactInput) (StewardCompactionRecord, *tools.ToolError) {
	if !hasAnyRole(caller, "doc_steward", "editor") {
		return StewardCompactionRecord{}, &tools.ToolError{Code: tools.ErrForbiddenRole, Message: "only doc_steward or human editor can propose compaction"}
	}
	if strings.TrimSpace(in.BlockID) == "" || strings.TrimSpace(in.CompactedSummary) == "" {
		return StewardCompactionRecord{}, &tools.ToolError{Code: tools.ErrValidation, Message: "block_id and compacted_summary are required"}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.blocks[in.BlockID]; !ok {
		return StewardCompactionRecord{}, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("block %q not found", in.BlockID)}
	}

	evIDs := slices.Clone(in.EventIDs)
	if len(evIDs) == 0 {
		for _, ev := range m.events[docID] {
			if ev.BlockID == in.BlockID && !ev.Archived {
				evIDs = append(evIDs, ev.ID)
			}
		}
	}

	rec := &StewardCompactionRecord{
		ID:              m.nextID("cmp"),
		DocID:           docID,
		BlockID:         in.BlockID,
		InstanceID:      caller.InstanceID,
		EventIDs:        evIDs,
		ProposedSummary: in.CompactedSummary,
		Rationale:       in.Rationale,
		Status:          "PENDING",
		CreatedAt:       time.Now().UTC(),
	}
	m.compactions[docID] = append(m.compactions[docID], rec)
	m.appendEventLocked(docID, in.BlockID, caller.InstanceID, "STEWARD_COMPACTION_PREVIEW", nil, map[string]any{
		"compaction_id":    rec.ID,
		"proposed_summary": rec.ProposedSummary,
		"event_count":      len(evIDs),
	}, 0)
	return *rec, nil
}

func (m *MemStore) ResolveStewardCompaction(_ context.Context, docID, compID, decision, editedSummary, humanNote string) (StewardCompactionRecord, error) {
	decision = strings.ToUpper(strings.TrimSpace(decision))
	if decision != "APPROVE" && decision != "REJECT" {
		return StewardCompactionRecord{}, fmt.Errorf("invalid decision %q", decision)
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	var rec *StewardCompactionRecord
	for _, c := range m.compactions[docID] {
		if c.ID == compID {
			rec = c
			break
		}
	}
	if rec == nil {
		return StewardCompactionRecord{}, fmt.Errorf("steward compaction %q not found", compID)
	}

	now := time.Now().UTC()
	rec.ResolvedAt = &now
	rec.HumanNote = humanNote
	if strings.TrimSpace(editedSummary) != "" {
		rec.ProposedSummary = strings.TrimSpace(editedSummary)
	}

	if decision == "APPROVE" {
		rec.Status = "APPROVED"
		// Archive events without ever deleting from the immutable audit log.
		for i := range m.events[docID] {
			if slices.Contains(rec.EventIDs, m.events[docID][i].ID) {
				m.events[docID][i].Archived = true
			}
		}
		for _, cmt := range m.comments[docID] {
			if cmt.BlockID == rec.BlockID {
				cmt.Resolved = true
				cmt.Archived = true
			}
		}
		if b, ok := m.blocks[rec.BlockID]; ok {
			b.DecisionSummary = rec.ProposedSummary
		}
		m.appendEventLocked(docID, rec.BlockID, "human_owner", "STEWARD_COMPACTION", nil, map[string]any{
			"compaction_id":    rec.ID,
			"archived_events":  rec.EventIDs,
			"decision_summary": rec.ProposedSummary,
		}, 0)
	} else {
		rec.Status = "REJECTED"
	}
	return *rec, nil
}

func (m *MemStore) UpdateDecisionSummary(_ context.Context, caller tools.CallerContext, docID string, in UpdateDecisionSummaryInput) (BlockView, *tools.ToolError) {
	if !hasAnyRole(caller, "doc_steward", "editor") {
		return BlockView{}, &tools.ToolError{Code: tools.ErrForbiddenRole, Message: "only doc_steward or human editor can update decision_summary"}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.blocks[in.BlockID]
	if !ok || b.DocID != docID {
		return BlockView{}, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("block %q not found", in.BlockID)}
	}
	b.DecisionSummary = strings.TrimSpace(in.DecisionSummary)
	if in.IsConstraint != nil {
		b.IsConstraint = *in.IsConstraint
	}
	b.UpdatedAt = time.Now().UTC()
	m.appendEventLocked(docID, b.ID, caller.InstanceID, "DECISION_SUMMARY_UPDATED", &b.Version, map[string]any{
		"decision_summary": b.DecisionSummary,
	}, 0)
	return *b, nil
}

func (m *MemStore) WriteMemory(_ context.Context, caller tools.CallerContext, docID string, in WriteMemoryInput) (MemoryEntry, *tools.ToolError) {
	if strings.EqualFold(caller.Role, "viewer") {
		return MemoryEntry{}, &tools.ToolError{Code: tools.ErrForbiddenRole, Message: "viewer role cannot write working memory"}
	}
	key := strings.TrimSpace(in.Key)
	if key == "" || len(key) > 128 {
		return MemoryEntry{}, &tools.ToolError{Code: tools.ErrValidation, Message: "key is required (1..128 chars)"}
	}
	if len(in.Value) > MaxMemoryValueBytes {
		return MemoryEntry{}, &tools.ToolError{Code: tools.ErrValidation, Message: fmt.Sprintf("memory value exceeds %d bytes", MaxMemoryValueBytes)}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.workingMem[caller.InstanceID] == nil {
		m.workingMem[caller.InstanceID] = make(map[string]*MemoryEntry)
	}
	bucket := m.workingMem[caller.InstanceID]
	if _, exists := bucket[key]; !exists && len(bucket) >= MaxMemoryKeysPerInstance {
		return MemoryEntry{}, &tools.ToolError{
			Code:         tools.ErrValidation,
			Message:      fmt.Sprintf("working memory limit (%d keys) reached for %s", MaxMemoryKeysPerInstance, caller.InstanceID),
			RecoveryHint: "Delete an obsolete key via delete_memory before writing a new key.",
		}
	}

	var blockVer *int
	blockID := strings.TrimSpace(in.BlockID)
	if blockID != "" {
		b, ok := m.blocks[blockID]
		if !ok || b.DocID != docID {
			return MemoryEntry{}, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("block %q not found", blockID)}
		}
		v := b.Version
		blockVer = &v
	}

	entry := &MemoryEntry{
		InstanceID:          caller.InstanceID,
		DocID:               docID,
		Key:                 key,
		BlockID:             blockID,
		Value:               in.Value,
		BlockVersionAtWrite: blockVer,
		CurrentBlockVersion: blockVer,
		UpdatedAt:           time.Now().UTC(),
	}
	bucket[key] = entry
	m.appendEventLocked(docID, blockID, caller.InstanceID, "MEMORY_UPDATED", blockVer, map[string]any{
		"key":    key,
		"action": "upsert",
	}, 0)
	return *entry, nil
}

func (m *MemStore) ReadMemory(_ context.Context, docID, instanceID, key, blockID string) ([]MemoryEntry, *tools.ToolError) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	bucket := m.workingMem[instanceID]
	if len(bucket) == 0 {
		return []MemoryEntry{}, nil
	}
	key = strings.TrimSpace(key)
	blockID = strings.TrimSpace(blockID)

	var out []MemoryEntry
	for k, e := range bucket {
		if e.DocID != docID {
			continue
		}
		if key != "" && k != key {
			continue
		}
		if blockID != "" && e.BlockID != blockID {
			continue
		}
		cp := *e
		if cp.BlockID != "" {
			if b, ok := m.blocks[cp.BlockID]; ok {
				curV := b.Version
				cp.CurrentBlockVersion = &curV
				if cp.BlockVersionAtWrite != nil && curV > *cp.BlockVersionAtWrite {
					cp.IsStale = true
				}
			}
		}
		out = append(out, cp)
	}
	slices.SortFunc(out, func(a, b MemoryEntry) int {
		return strings.Compare(a.Key, b.Key)
	})
	return out, nil
}

func (m *MemStore) DeleteMemory(_ context.Context, docID, instanceID, key string) *tools.ToolError {
	key = strings.TrimSpace(key)
	if key == "" {
		return &tools.ToolError{Code: tools.ErrValidation, Message: "key is required"}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	bucket := m.workingMem[instanceID]
	if bucket == nil {
		return &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("memory key %q not found", key)}
	}
	e, ok := bucket[key]
	if !ok || e.DocID != docID {
		return &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("memory key %q not found", key)}
	}
	delete(bucket, key)
	return nil
}

func (m *MemStore) ClearInstanceMemory(_ context.Context, docID, instanceID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	bucket := m.workingMem[instanceID]
	for k, e := range bucket {
		if e.DocID == docID {
			delete(bucket, k)
		}
	}
	return nil
}
