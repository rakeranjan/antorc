package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rakeranjan/antorc/internal/agent"
	antctx "github.com/rakeranjan/antorc/internal/context"
	"github.com/rakeranjan/antorc/internal/llm"
	"github.com/rakeranjan/antorc/internal/store"
	"github.com/rakeranjan/antorc/internal/tools"
	"github.com/rakeranjan/antorc/internal/web"
)

// Options configures optional runtime capabilities on Server (models registry & agent YAML dir).
type Options struct {
	Registry  *llm.Registry
	AgentsDir string
}

// Server exposes the Phase 2-5 HTTP/MCP API, SSE event bus, and embedded 3-zone UI.
type Server struct {
	store     store.Store
	router    *antctx.Router
	hub       *SSEHub
	activity  *runTracker
	instMu    sync.Mutex
	instLocks map[string]*sync.Mutex
	registry  *llm.Registry
	agentsDir string
	duckdb    *tools.DuckDBRunner
	web       *tools.WebRunner
	mux       *http.ServeMux
}

// New constructs an HTTP handler wired to the given Store.
func New(st store.Store) *Server {
	return NewWithOptions(st, Options{})
}

// NewWithOptions constructs an HTTP handler with model registry and agent template dir.
func NewWithOptions(st store.Store, opts Options) *Server {
	s := &Server{
		store:     st,
		router:    antctx.NewRouter(st),
		hub:       NewSSEHub(),
		activity:  newRunTracker(),
		instLocks: make(map[string]*sync.Mutex),
		registry:  opts.Registry,
		agentsDir: opts.AgentsDir,
		duckdb:    tools.NewDuckDBRunner(tools.DuckDBConfigFromEnv()),
		web:       tools.NewWebRunner(tools.WebConfigFromEnv(), nil),
		mux:       http.NewServeMux(),
	}
	s.routes()
	return s
}

func (s *Server) instanceLock(instanceID string) *sync.Mutex {
	s.instMu.Lock()
	defer s.instMu.Unlock()
	mu, ok := s.instLocks[instanceID]
	if !ok {
		mu = &sync.Mutex{}
		s.instLocks[instanceID] = mu
	}
	return mu
}

// Handler returns the root http.Handler.
func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealth)

	// Models & Agents Catalog (Ant Architect UI + YAML sync).
	s.mux.HandleFunc("GET /api/v1/models", s.handleListModels)
	s.mux.HandleFunc("GET /api/v1/agents", s.handleListAgents)
	s.mux.HandleFunc("GET /api/v1/agents/overview", s.handleAgentsOverview)
	s.mux.HandleFunc("POST /api/v1/agents", s.handleSaveAgent)
	s.mux.HandleFunc("PUT /api/v1/agents/{agentID}", s.handleSaveAgent)
	s.mux.HandleFunc("POST /api/v1/agents/generate", s.handleGenerateAgent)
	s.mux.Handle("GET /agents", web.AgentsHandler())

	// Documents, Blocks, Onboarding, Roster, Governance & Live Sync.
	s.mux.Handle("GET /docs", web.DocsHandler())
	s.mux.HandleFunc("GET /api/v1/docs", s.handleListDocs)
	s.mux.HandleFunc("GET /api/v1/docs/overview", s.handleDocsOverview)
	s.mux.HandleFunc("POST /api/v1/docs", s.handleCreateDoc)
	s.mux.HandleFunc("POST /api/v1/docs/seed", s.handleSeedDemo)
	s.mux.HandleFunc("GET /api/v1/docs/{docID}", s.handleGetDocSnapshot)
	s.mux.HandleFunc("GET /api/v1/docs/{docID}/export.md", s.handleExportMarkdown)
	s.mux.HandleFunc("PATCH /api/v1/docs/{docID}/budget", s.handleUpdateDocBudget)
	s.mux.HandleFunc("POST /api/v1/docs/{docID}/blocks", s.handleAddBlock)
	s.mux.HandleFunc("DELETE /api/v1/docs/{docID}/blocks/{blockID}", s.handleDeleteBlock)
	s.mux.HandleFunc("GET /api/v1/docs/{docID}/events/stream", s.handleSSEStream)
	s.mux.HandleFunc("GET /api/v1/events/stream", s.handleGlobalSSEStream)
	s.mux.HandleFunc("GET /api/v1/activity", s.handleListActivity)
	s.mux.HandleFunc("POST /api/v1/docs/{docID}/demo-race", s.handleDemoRace)

	// Phase 3 & 4 Cockpit endpoints.
	s.mux.HandleFunc("POST /api/v1/docs/{docID}/roster/suggest", s.handleRosterSuggest)
	s.mux.HandleFunc("POST /api/v1/docs/{docID}/instances", s.handleOnboardInstance)
	s.mux.HandleFunc("PATCH /api/v1/docs/{docID}/instances/{instanceID}", s.handleUpdateInstance)
	s.mux.HandleFunc("GET /api/v1/docs/{docID}/instances/{instanceID}/memory", s.handleGetInstanceMemory)
	s.mux.HandleFunc("DELETE /api/v1/docs/{docID}/instances/{instanceID}/memory", s.handleDeleteInstanceMemory)
	s.mux.HandleFunc("POST /api/v1/docs/{docID}/instances/{instanceID}/run-turn", s.handleRunInstanceTurn)
	s.mux.HandleFunc("POST /api/v1/docs/{docID}/blocks/{blockID}/second-opinion", s.handleSecondOpinion)
	s.mux.HandleFunc("GET /api/v1/docs/{docID}/blocks/{blockID}/context", s.handleBlockContext)
	s.mux.HandleFunc("GET /api/v1/docs/{docID}/blocks/{blockID}/history", s.handleBlockHistory)
	s.mux.HandleFunc("POST /api/v1/docs/{docID}/blocks/{blockID}/human-action", s.handleHumanBlockAction)
	s.mux.HandleFunc("POST /api/v1/docs/{docID}/blocks/{blockID}/comment", s.handleHumanComment)
	s.mux.HandleFunc("POST /api/v1/docs/{docID}/blocks/{blockID}/steward-compact", s.handleStewardCompactPreview)
	s.mux.HandleFunc("POST /api/v1/docs/{docID}/steward-compactions/{compID}/resolve", s.handleResolveCompaction)
	s.mux.HandleFunc("POST /api/v1/docs/{docID}/token-requests/{reqID}/resolve", s.handleResolveTokenRequest)

	// Scoped Agent MCP / Tool endpoints (Bearer token -> (doc_id, instance_id)).
	s.mux.HandleFunc("POST /mcp/tools/{toolName}", s.handleMCPTool)
	s.mux.HandleFunc("POST /api/v1/mcp/tools/{toolName}", s.handleMCPTool)
	s.mux.HandleFunc("POST /mcp", s.handleMCPJSONRPC)

	// Embedded Phase 5 3-zone live UI.
	s.mux.Handle("/", web.Handler())
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"mode": s.store.Mode(),
	})
}

func (s *Server) handleListModels(w http.ResponseWriter, _ *http.Request) {
	if s.registry == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"default_model_id": "mdl_local_gemma4",
			"models": []llm.ModelConfig{
				{ID: "mdl_local_gemma4", Name: "Local Gemma 4 (Ollama)", Provider: "openai_compatible", ModelName: "gemma4:latest", BaseURL: "http://localhost:11434/v1"},
				{ID: "mdl_local_llama", Name: "Local Llama 3.1 (Ollama)", Provider: "openai_compatible", ModelName: "llama3.1:8b", BaseURL: "http://localhost:11434/v1"},
			},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"default_model_id": s.registry.DefaultID(),
		"models":           s.registry.List(),
	})
}

func (s *Server) listSyncedAgents(ctx context.Context) ([]store.AgentCatalogItem, error) {
	items, err := s.store.ListAgents(ctx)
	if err != nil {
		return nil, err
	}
	if s.agentsDir != "" {
		if diskTpls, err := agent.ListTemplates(s.agentsDir); err == nil {
			byName := make(map[string]store.AgentCatalogItem, len(items))
			for _, it := range items {
				byName[it.Name] = it
			}
			for _, t := range diskTpls {
				if _, exists := byName[t.Name]; !exists {
					saved, upErr := s.store.UpsertAgent(ctx, templateToCatalog(t))
					if upErr == nil {
						items = append(items, saved)
					}
				}
			}
		}
	}
	return items, nil
}

func (s *Server) handleListAgents(w http.ResponseWriter, r *http.Request) {
	items, err := s.listSyncedAgents(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	allInstances, _ := s.store.ListAllInstances(r.Context())
	byAgent := make(map[string][]store.InstanceView)
	for _, iv := range allInstances {
		byAgent[iv.AgentID] = append(byAgent[iv.AgentID], iv)
	}
	for i := range items {
		items[i].Instances = byAgent[items[i].ID]
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"agents":    items,
		"instances": allInstances,
	})
}

func (s *Server) handleAgentsOverview(w http.ResponseWriter, r *http.Request) {
	if _, err := s.listSyncedAgents(r.Context()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	overview, err := s.store.GetAgentsOverview(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"agents":      overview.Agents,
		"instances":   overview.Instances,
		"active_runs": s.activity.list(""),
	})
}

func (s *Server) handleSaveAgent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID string `json:"id"`
		agent.Template
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	if pathID := strings.TrimSpace(r.PathValue("agentID")); pathID != "" && in.ID == "" {
		in.ID = pathID
	}
	tpl := in.Template
	if err := tpl.NormalizeAndValidate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if tpl.DefaultModelConfigID == "" && s.registry != nil {
		tpl.DefaultModelConfigID = s.registry.DefaultID()
	}
	if tpl.DefaultModelConfigID == "" {
		tpl.DefaultModelConfigID = "mdl_local_gemma4"
	}

	if s.agentsDir != "" {
		if _, err := agent.SaveTemplate(s.agentsDir, tpl); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
	}
	catItem := templateToCatalog(tpl)
	catItem.ID = strings.TrimSpace(in.ID)
	saved, err := s.store.UpsertAgent(r.Context(), catItem)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	status := http.StatusCreated
	if r.Method == http.MethodPut || catItem.ID != "" {
		status = http.StatusOK
	}
	writeJSON(w, status, saved)
}

func (s *Server) handleGenerateAgent(w http.ResponseWriter, r *http.Request) {
	if s.registry == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "no LLM model registry configured on server"})
		return
	}
	var in struct {
		Prompt        string `json:"prompt"`
		ModelConfigID string `json:"model_config_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	provider, err := s.registry.Get(in.ModelConfigID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	gen := agent.NewGenerator(provider)
	tpl, usage, err := gen.Generate(r.Context(), in.Prompt, provider.ModelInfo().ID)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"template": tpl,
		"usage":    usage,
	})
}

func templateToCatalog(t agent.Template) store.AgentCatalogItem {
	return store.AgentCatalogItem{
		Name:                 t.Name,
		Role:                 t.Role,
		ExpertiseTags:        t.ExpertiseTags,
		Description:          t.Description,
		Capabilities:         t.Capabilities,
		DefaultModelConfigID: t.DefaultModelConfigID,
		TransportMode:        t.TransportMode,
		DefaultPermissions:   t.DefaultPermissions,
		SystemPrompt:         t.SystemPrompt,
		Status:               "ACTIVE",
	}
}

func (s *Server) handleListDocs(w http.ResponseWriter, r *http.Request) {
	docs, err := s.store.ListDocuments(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"docs": docs})
}

func (s *Server) handleDocsOverview(w http.ResponseWriter, r *http.Request) {
	overview, err := s.store.GetDocsOverview(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"docs":        overview.Docs,
		"active_runs": s.activity.list(""),
	})
}

func (s *Server) handleListActivity(w http.ResponseWriter, r *http.Request) {
	docID := strings.TrimSpace(r.URL.Query().Get("doc_id"))
	writeJSON(w, http.StatusOK, map[string]any{
		"active_runs": s.activity.list(docID),
	})
}

func (s *Server) publishActivity(docID string) {
	s.hub.Publish(docID, "agent_activity", map[string]any{
		"doc_id":      docID,
		"active_runs": s.activity.list(""),
	})
}

func (s *Server) handleCreateDoc(w http.ResponseWriter, r *http.Request) {
	var in store.CreateDocInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	doc, err := s.store.CreateDocument(r.Context(), in)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, doc)
}

func (s *Server) handleSeedDemo(w http.ResponseWriter, r *http.Request) {
	res, err := s.store.ResetDemoDocument(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.hub.Publish(res.DocID, "update", map[string]any{"type": "seeded"})
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetDocSnapshot(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	snap, err := s.store.GetDocumentSnapshot(r.Context(), docID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleExportMarkdown(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	snap, err := s.store.GetDocumentSnapshot(r.Context(), docID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}

	var sb strings.Builder
	sb.WriteString("# " + snap.Document.Title + "\n\n")
	if strings.TrimSpace(snap.Document.Goal) != "" {
		sb.WriteString("> **Goal:** " + strings.ReplaceAll(strings.TrimSpace(snap.Document.Goal), "\n", "\n> ") + "\n\n")
	}
	for _, b := range snap.Blocks {
		sb.WriteString(fmt.Sprintf("## %s (`%s` · v%d · %s)\n\n", b.Title, b.ID, b.Version, b.Status))
		if strings.TrimSpace(b.DecisionSummary) != "" {
			sb.WriteString("**Decision Summary:** " + strings.TrimSpace(b.DecisionSummary) + "\n\n")
		}
		sb.WriteString(strings.TrimSpace(b.Content) + "\n\n")
	}

	slug := sanitizeFilename(snap.Document.Title)
	if slug == "" {
		slug = docID
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", slug+".md"))
	_, _ = w.Write([]byte(sb.String()))
}

func sanitizeFilename(name string) string {
	var b strings.Builder
	prevDash := false
	for _, ch := range strings.ToLower(strings.TrimSpace(name)) {
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') {
			b.WriteRune(ch)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}

func (s *Server) handleUpdateDocBudget(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	var in store.UpdateDocBudgetInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	doc, err := s.store.UpdateDocumentBudget(r.Context(), docID, in)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.hub.Publish(docID, "update", map[string]any{"type": "budget.updated", "token_budget_total": doc.TokenBudgetTotal})
	writeJSON(w, http.StatusOK, doc)
}

func (s *Server) handleAddBlock(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	var in store.BlockInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	bv, err := s.store.AddBlock(r.Context(), docID, in)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.hub.Publish(docID, "update", map[string]any{"type": "block.created", "block_id": bv.ID})
	writeJSON(w, http.StatusCreated, bv)
}

func (s *Server) handleDeleteBlock(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	blockID := r.PathValue("blockID")
	if err := s.store.DeleteBlock(r.Context(), docID, blockID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	s.hub.Publish(docID, "update", map[string]any{"type": "block.deleted", "block_id": blockID})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted_block_id": blockID})
}

func (s *Server) handleRosterSuggest(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	snap, err := s.store.GetDocumentSnapshot(r.Context(), docID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	catalog, err := s.store.ListAgents(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	var constraints strings.Builder
	for _, b := range snap.Blocks {
		if b.IsConstraint {
			constraints.WriteString(b.Content + "\n")
		}
	}
	suggestions := agent.SuggestRoster(snap.Document.Goal, constraints.String(), catalog)
	writeJSON(w, http.StatusOK, map[string]any{"suggestions": suggestions})
}

func (s *Server) handleOnboardInstance(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	var in store.OnboardInstanceInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	res, err := s.store.OnboardInstance(r.Context(), docID, in)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.hub.Publish(docID, "update", map[string]any{"type": "instance.onboarded", "instance_id": res.Instance.ID})
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleUpdateInstance(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	instanceID := r.PathValue("instanceID")
	var in struct {
		Status          string `json:"status"`
		TokenCap        *int   `json:"token_cap"`
		ClearCap        bool   `json:"clear_cap"`
		MaxStepsPerTurn *int   `json:"max_steps_per_turn"`
		BlockID         string `json:"block_id"`
		BlockMaxSteps   *int   `json:"block_max_steps"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	var iv store.InstanceView
	var err error
	hasUpdate := false
	if in.ClearCap || in.TokenCap != nil {
		hasUpdate = true
		var capArg *int
		if !in.ClearCap {
			capArg = in.TokenCap
		}
		iv, err = s.store.UpdateInstanceTokenCap(r.Context(), docID, instanceID, capArg)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
	}
	if in.MaxStepsPerTurn != nil || (strings.TrimSpace(in.BlockID) != "" && in.BlockMaxSteps != nil) {
		hasUpdate = true
		iv, err = s.store.UpdateInstanceMaxSteps(r.Context(), docID, instanceID, in.MaxStepsPerTurn, in.BlockID, in.BlockMaxSteps)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
	}
	if strings.TrimSpace(in.Status) != "" {
		hasUpdate = true
		iv, err = s.store.UpdateInstanceStatus(r.Context(), docID, instanceID, in.Status)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
	}
	if !hasUpdate {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "status, token_cap, clear_cap, max_steps_per_turn, or block_max_steps is required"})
		return
	}
	s.hub.Publish(docID, "update", map[string]any{"type": "instance.updated", "instance_id": instanceID})
	writeJSON(w, http.StatusOK, iv)
}

func (s *Server) handleGetInstanceMemory(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	instanceID := r.PathValue("instanceID")
	entries, tErr := s.store.ReadMemory(r.Context(), docID, instanceID, r.URL.Query().Get("key"), r.URL.Query().Get("block_id"))
	if tErr != nil {
		writeJSON(w, httpStatusForError(tErr), map[string]any{"error": tErr.Message})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"doc_id":      docID,
		"instance_id": instanceID,
		"entries":     entries,
	})
}

func (s *Server) handleDeleteInstanceMemory(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	instanceID := r.PathValue("instanceID")
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	if key != "" {
		if tErr := s.store.DeleteMemory(r.Context(), docID, instanceID, key); tErr != nil {
			writeJSON(w, httpStatusForError(tErr), map[string]any{"error": tErr.Message})
			return
		}
	} else {
		if err := s.store.ClearInstanceMemory(r.Context(), docID, instanceID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
	}
	s.hub.Publish(docID, "update", map[string]any{"type": "memory.cleared", "instance_id": instanceID, "key": key})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRunInstanceTurn(w http.ResponseWriter, r *http.Request) {
	if s.registry == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "no LLM model registry configured on server"})
		return
	}
	docID := r.PathValue("docID")
	instanceID := r.PathValue("instanceID")
	var in struct {
		Task     string `json:"task"`
		BlockID  string `json:"block_id"`
		MaxSteps int    `json:"max_steps"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}

	res, status, err := s.executeInstanceTurn(r.Context(), docID, instanceID, in.BlockID, in.Task, in.MaxSteps)
	if err != nil {
		writeJSON(w, status, map[string]any{"error": err.Error(), "result": res})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) executeInstanceTurn(ctx context.Context, docID, instanceID, blockID, customTask string, maxSteps int) (agent.TurnResult, int, error) {
	if s.registry == nil {
		return agent.TurnResult{}, http.StatusBadRequest, fmt.Errorf("no LLM model registry configured on server")
	}

	mu := s.instanceLock(instanceID)
	mu.Lock()
	defer mu.Unlock()

	snap, err := s.store.GetDocumentSnapshot(ctx, docID)
	if err != nil {
		return agent.TurnResult{}, http.StatusNotFound, err
	}
	var inst *store.InstanceView
	for i := range snap.Instances {
		if snap.Instances[i].ID == instanceID {
			inst = &snap.Instances[i]
			break
		}
	}
	if inst == nil {
		return agent.TurnResult{}, http.StatusNotFound, fmt.Errorf("instance %q not found", instanceID)
	}
	if inst.Status != "ACTIVE" {
		return agent.TurnResult{}, http.StatusConflict, fmt.Errorf("instance %q has status %s", inst.ID, inst.Status)
	}

	catalog, _ := s.store.ListAgents(ctx)
	var agtItem *store.AgentCatalogItem
	for i := range catalog {
		if catalog[i].ID == inst.AgentID || catalog[i].Name == inst.AgentName {
			agtItem = &catalog[i]
			break
		}
	}
	if agtItem == nil {
		return agent.TurnResult{}, http.StatusNotFound, fmt.Errorf("agent template not found")
	}

	provider, err := s.registry.Get(inst.ModelConfigID)
	if err != nil {
		return agent.TurnResult{}, http.StatusBadRequest, err
	}

	principal := store.AuthPrincipal{
		InstanceID:  inst.ID,
		AgentID:     inst.AgentID,
		AgentName:   inst.AgentName,
		DocID:       docID,
		Role:        inst.Role,
		Permissions: agtItem.DefaultPermissions,
		Status:      inst.Status,
		ReviewMode:  inst.ReviewMode,
		TokenCap:    inst.TokenCap,
		TokensUsed:  inst.TokensUsed,
	}
	tpl := agent.Template{
		Name:                 agtItem.Name,
		Role:                 inst.Role,
		ExpertiseTags:        agtItem.ExpertiseTags,
		Description:          agtItem.Description,
		DefaultModelConfigID: inst.ModelConfigID,
		TransportMode:        agtItem.TransportMode,
		DefaultPermissions:   agtItem.DefaultPermissions,
		SystemPrompt:         agtItem.SystemPrompt,
	}

	targetBlockID := strings.TrimSpace(blockID)
	var targetBlock *store.BlockView
	for i := range snap.Blocks {
		if snap.Blocks[i].ID == targetBlockID {
			targetBlock = &snap.Blocks[i]
			break
		}
	}
	if targetBlock == nil {
		targetBlockID = pickDefaultTargetBlock(snap, inst.ID)
		for i := range snap.Blocks {
			if snap.Blocks[i].ID == targetBlockID {
				targetBlock = &snap.Blocks[i]
				break
			}
		}
	}

	taskPrompt := strings.TrimSpace(customTask)
	if taskPrompt == "" {
		if targetBlock != nil && !targetBlock.IsConstraint && targetBlock.Status != tools.StatusLocked && targetBlock.Status != tools.StatusConsensus && targetBlock.Status != tools.StatusEscalated {
			taskPrompt = fmt.Sprintf(
				"Your target block is %s (%q, status=%s, version=%d). Execute your role specifically on THIS block (%s): gather evidence if needed (search_web/fetch_web_page/query_duckdb), call record_rationale, and write your concrete findings directly into %s using propose_edit(block_id=%q, expected_version=%d, ...). Prior completed blocks in Context Pack are background context only—never treat another block as completing %s, and do not stop after only reading or commenting when %s needs an edit.",
				targetBlock.ID, targetBlock.Title, targetBlock.Status, targetBlock.Version,
				targetBlock.ID, targetBlock.ID, targetBlock.ID, targetBlock.Version,
				targetBlock.ID, targetBlock.ID,
			)
		} else if targetBlock != nil {
			taskPrompt = fmt.Sprintf(
				"Your target block is %s (%q, status=%s, version=%d, read-only to propose_edit). Inspect the document outline and %s, gather any needed evidence, call record_rationale, and add concrete review findings or vote via add_comment / vote_resolve.",
				targetBlock.ID, targetBlock.Title, targetBlock.Status, targetBlock.Version, targetBlock.ID,
			)
		} else {
			taskPrompt = "Inspect the document outline and target block, execute your role using your tools (search_web/fetch_web_page/query_duckdb if available, record_rationale, and propose_edit on editable blocks or add_comment on LOCKED/CONSENSUS blocks). Do not stop after only reading—complete your research and write concrete findings back to the document."
		}
	}

	var steeringNotes []string
	for _, mnt := range snap.Mentions {
		if mnt.ToInstanceID == inst.ID && mnt.Status != "RESOLVED" {
			steeringNotes = append(steeringNotes, fmt.Sprintf("- Pending @mention (%s) on %s: %s (expected: %s)", mnt.ID, mnt.BlockID, mnt.Reason, mnt.ExpectedAction))
		}
	}
	for _, c := range snap.Comments {
		if !c.Resolved && !c.Archived && (targetBlockID == "" || c.BlockID == targetBlockID) {
			steeringNotes = append(steeringNotes, fmt.Sprintf("- Open comment on %s (%s): %s", c.BlockID, c.InstanceID, c.Content))
		}
	}
	if len(steeringNotes) > 0 {
		taskPrompt = fmt.Sprintf("%s\n\nOpen Mentions & Comments:\n%s", taskPrompt, strings.Join(steeringNotes, "\n"))
	}

	if targetBlockID != "" && s.router != nil {
		if pack, packErr := s.router.Assemble(ctx, docID, inst.ID, targetBlockID, antctx.ModeAuto, inst.ReviewMode); packErr == nil {
			packJSON, _ := json.Marshal(pack)
			taskPrompt = fmt.Sprintf("%s\n\nContext Pack (%s / %s):\n%s", taskPrompt, pack.ModeUsed, pack.ReviewMode, string(packJSON))
		}
	}

	if checkpoint := buildSessionCheckpoint(ctx, s.store, snap, *inst, targetBlockID); checkpoint != "" {
		taskPrompt = fmt.Sprintf("%s\n\n%s", taskPrompt, checkpoint)
	}

	if bErr := s.store.CheckBudget(ctx, docID, inst.ID); bErr != nil {
		_, _ = s.store.UpdateInstanceStatus(ctx, docID, inst.ID, "PAUSED_AWAITING_BUDGET")
		s.hub.Publish(docID, "update", map[string]any{"type": "instance.paused_budget", "instance_id": inst.ID})
		return agent.TurnResult{
			InstanceID:    inst.ID,
			AgentName:     inst.AgentName,
			Role:          inst.Role,
			ModelID:       inst.ModelConfigID,
			StoppedReason: agent.StoppedBudgetExhausted,
		}, http.StatusPaymentRequired, fmt.Errorf("%s", bErr.Message)
	}

	effectiveBudget := snap.Document.TokenBudgetTotal - snap.Document.TokenBudgetUsed
	if inst.TokenCap != nil {
		capRemaining := *inst.TokenCap - inst.TokensUsed
		if capRemaining < effectiveBudget {
			effectiveBudget = capRemaining
		}
	}

	if maxSteps <= 0 {
		if targetBlockID != "" && inst.BlockMaxSteps != nil && inst.BlockMaxSteps[targetBlockID] > 0 {
			maxSteps = inst.BlockMaxSteps[targetBlockID]
		} else if inst.MaxStepsPerTurn > 0 {
			maxSteps = inst.MaxStepsPerTurn
		} else {
			maxSteps = 8
		}
	}
	runID := fmt.Sprintf("run_%d_%s", time.Now().UnixNano(), inst.ID)
	s.activity.start(ActiveAgentRun{
		RunID:      runID,
		DocID:      docID,
		DocTitle:   snap.Document.Title,
		InstanceID: inst.ID,
		AgentName:  inst.AgentName,
		Role:       inst.Role,
		ModelID:    inst.ModelConfigID,
		BlockID:    targetBlockID,
		Phase:      "thinking",
		Step:       1,
		MaxSteps:   maxSteps,
		Message:    fmt.Sprintf("Starting turn on %s...", snap.Document.Title),
	})
	s.publishActivity(docID)
	defer func() {
		s.activity.finish(runID)
		s.publishActivity(docID)
	}()

	runner := agent.NewRunner(provider, &storeExecutor{srv: s, principal: principal})
	res, runErr := runner.RunTurn(ctx, tpl, agent.RunConfig{
		InstanceID:      inst.ID,
		MaxStepsPerTurn: maxSteps,
		TokenBudget:     effectiveBudget,
		OnProgress: func(p agent.TurnProgress) {
			s.activity.update(runID, func(r *ActiveAgentRun) {
				r.Phase = p.Phase
				r.Step = p.Step
				r.MaxSteps = p.MaxSteps
				r.CurrentTool = p.ToolName
				if p.BlockID != "" {
					r.BlockID = p.BlockID
				}
				if p.Message != "" {
					r.Message = p.Message
				}
			})
			s.publishActivity(docID)
		},
	}, taskPrompt)

	if res.Usage.TotalTokens > 0 || runErr != nil {
		payload := map[string]any{
			"stopped_reason": res.StoppedReason,
			"steps_used":     res.StepsUsed,
			"final_message":  res.FinalMessage,
			"reasoning":      res.ReasoningTrace,
		}
		if runErr != nil {
			payload["error"] = runErr.Error()
		}
		_ = s.store.RecordUsage(ctx, docID, inst.ID, targetBlockID, res.Usage.TotalTokens, "THINKING", payload)
		s.hub.Publish(docID, "update", map[string]any{"type": "turn.completed", "instance_id": inst.ID})
	}
	if res.StoppedReason == agent.StoppedBudgetExhausted || s.store.CheckBudget(ctx, docID, inst.ID) != nil {
		_, _ = s.store.UpdateInstanceStatus(ctx, docID, inst.ID, "PAUSED_AWAITING_BUDGET")
		s.hub.Publish(docID, "update", map[string]any{"type": "instance.paused_budget", "instance_id": inst.ID})
	}
	if runErr != nil {
		return res, http.StatusBadGateway, runErr
	}
	return res, http.StatusOK, nil
}

func buildSessionCheckpoint(ctx context.Context, st store.Store, snap store.DocumentSnapshot, inst store.InstanceView, targetBlockID string) string {
	relatedIDs := map[string]bool{inst.ID: true}
	for _, iv := range snap.Instances {
		if iv.ID != inst.ID && iv.AgentID == inst.AgentID && iv.Status == "REVOKED" {
			relatedIDs[iv.ID] = true
		}
	}

	sortedEvents := slices.Clone(snap.Events)
	slices.SortFunc(sortedEvents, func(a, b store.EventRecord) int {
		if a.ID > b.ID {
			return -1
		}
		if a.ID < b.ID {
			return 1
		}
		return 0
	})

	var lastSummary string
	var recentActions []string
	sawHumanEditOnTarget := false
	for _, ev := range sortedEvents {
		if targetBlockID != "" && ev.BlockID != targetBlockID {
			continue
		}
		if ev.EventType == "HUMAN_OVERRIDE" {
			sawHumanEditOnTarget = true
		}
		if !relatedIDs[ev.InstanceID] {
			continue
		}
		var pMap map[string]any
		_ = json.Unmarshal(ev.Payload, &pMap)
		if ev.EventType == "THINKING" {
			// Only carry forward an interrupted THINKING thought on the SAME block when
			// no newer human override invalidated it; never inject a prior COMPLETED
			// summary that tricks the agent into skipping work on a new or reopened block.
			if lastSummary == "" && !sawHumanEditOnTarget {
				fm, _ := pMap["final_message"].(string)
				sr, _ := pMap["stopped_reason"].(string)
				if sr != agent.StoppedCompleted && (strings.TrimSpace(fm) != "" || sr != "") {
					lastSummary = fmt.Sprintf("[%s] %s", sr, strings.TrimSpace(fm))
				}
			}
			continue
		}
		if len(recentActions) < 6 && ev.EventType != "INSTANCE_ONBOARDED" && ev.EventType != "INSTANCE_STATUS_CHANGED" {
			detail, _ := pMap["summary"].(string)
			if detail == "" {
				detail, _ = pMap["claim"].(string)
			}
			if detail == "" {
				detail, _ = pMap["url"].(string)
			}
			if detail == "" {
				detail, _ = pMap["query"].(string)
			}
			recentActions = append(recentActions, fmt.Sprintf("- %s on %s (%s): %s", ev.EventType, ev.BlockID, ev.InstanceID, detail))
		}
	}

	memEntries, _ := st.ReadMemory(ctx, snap.Document.ID, inst.ID, "", "")
	var scopedKeys []string
	for _, m := range memEntries {
		if targetBlockID == "" || m.BlockID == "" || m.BlockID == targetBlockID {
			scopedKeys = append(scopedKeys, m.Key)
		}
	}
	if lastSummary == "" && len(recentActions) == 0 && len(scopedKeys) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("Prior Session Checkpoint (Resume From Here on this target block without repeating completed steps):")
	if lastSummary != "" {
		sb.WriteString("\n- Last Interrupted Thought: " + lastSummary)
	}
	if len(recentActions) > 0 {
		sb.WriteString("\n- Recent Recorded Actions:\n" + strings.Join(recentActions, "\n"))
	}
	if len(scopedKeys) > 0 {
		sb.WriteString("\n- Saved Working Memory Keys (call read_memory to load): " + strings.Join(scopedKeys, ", "))
	}
	return sb.String()
}

func pickDefaultTargetBlock(snap store.DocumentSnapshot, instanceID string) string {
	for _, mnt := range snap.Mentions {
		if mnt.ToInstanceID == instanceID && mnt.Status != "RESOLVED" && mnt.BlockID != "" {
			return mnt.BlockID
		}
	}
	for _, b := range snap.Blocks {
		if !b.IsConstraint && b.Status != tools.StatusLocked && b.Status != tools.StatusConsensus {
			return b.ID
		}
	}
	for _, b := range snap.Blocks {
		if !b.IsConstraint && b.Status != tools.StatusLocked {
			return b.ID
		}
	}
	if len(snap.Blocks) > 0 {
		return snap.Blocks[0].ID
	}
	return ""
}

func (s *Server) handleSecondOpinion(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	blockID := r.PathValue("blockID")
	var in struct {
		BaseInstanceID string `json:"base_instance_id"`
		ModelConfigID  string `json:"model_config_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	if in.BaseInstanceID == "" {
		snap, err := s.store.GetDocumentSnapshot(r.Context(), docID)
		if err == nil && len(snap.Instances) > 0 {
			for _, inst := range snap.Instances {
				if inst.Role == "reviewer_with_veto" {
					in.BaseInstanceID = inst.ID
					break
				}
			}
			if in.BaseInstanceID == "" {
				in.BaseInstanceID = snap.Instances[0].ID
			}
		}
	}
	res, err := s.store.SpawnSecondOpinion(r.Context(), docID, blockID, in.BaseInstanceID, in.ModelConfigID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.hub.Publish(docID, "update", map[string]any{"type": "second_opinion.spawned", "instance_id": res.Instance.ID, "block_id": blockID})
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleBlockContext(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	blockID := r.PathValue("blockID")
	q := r.URL.Query()
	pack, err := s.router.Assemble(r.Context(), docID, q.Get("instance_id"), blockID, q.Get("mode"), q.Get("review_mode"))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, pack)
}

func (s *Server) handleBlockHistory(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	blockID := r.PathValue("blockID")
	hist, err := s.store.GetBlockHistory(r.Context(), docID, blockID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, hist)
}

func (s *Server) handleHumanBlockAction(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	blockID := r.PathValue("blockID")
	var in store.HumanBlockActionInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	bv, err := s.store.HumanBlockAction(r.Context(), docID, blockID, in)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.hub.Publish(docID, "update", map[string]any{"type": "human.action", "block_id": blockID, "action": in.Action})
	writeJSON(w, http.StatusOK, bv)
}

func (s *Server) handleHumanComment(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	blockID := r.PathValue("blockID")
	var in struct {
		Content  string          `json:"content"`
		Mentions []tools.Mention `json:"mentions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	snap, err := s.store.GetDocumentSnapshot(r.Context(), docID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	var blk *store.BlockView
	for i := range snap.Blocks {
		if snap.Blocks[i].ID == blockID {
			blk = &snap.Blocks[i]
			break
		}
	}
	if blk == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": fmt.Sprintf("block %q not found", blockID)})
		return
	}

	resolvedMentions := resolveInlineMentions(snap, in.Content, in.Mentions)
	humanCaller := tools.CallerContext{InstanceID: "human_owner", AgentName: "human_owner", Role: "editor", Permissions: []string{"editor", "commenter"}}
	cmt, cErr := s.store.AddComment(r.Context(), humanCaller, docID, store.AddCommentInput{
		BlockID:     blockID,
		BaseVersion: blk.Version,
		Content:     in.Content,
		Mentions:    resolvedMentions,
	})
	if cErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": cErr.Message})
		return
	}
	s.hub.Publish(docID, "update", map[string]any{"type": "comment.created", "block_id": blockID})
	triggered := s.triggerMentionedInstancesAsync(docID, blockID, in.Content, "human_owner", "", resolvedMentions)
	writeJSON(w, http.StatusCreated, struct {
		tools.Comment
		TriggeredInstances []string `json:"triggered_instances,omitempty"`
	}{
		Comment:            cmt,
		TriggeredInstances: triggered,
	})
}

func resolveInlineMentions(snap store.DocumentSnapshot, content string, explicit []tools.Mention) []tools.Mention {
	var out []tools.Mention
	seen := make(map[string]struct{})

	addInstance := func(inst store.InstanceView, reason, expectedAction string) {
		key := strings.ToLower(inst.ID)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		if strings.TrimSpace(reason) == "" {
			reason = content
		}
		if strings.TrimSpace(expectedAction) == "" {
			expectedAction = "REVIEW_OR_COMMENT"
		}
		out = append(out, tools.Mention{
			Target:         inst.ID,
			Reason:         reason,
			ExpectedAction: expectedAction,
		})
	}

	expandTarget := func(rawTarget, reason, expectedAction string, keepUnmatched bool) {
		target := strings.TrimSpace(strings.TrimPrefix(rawTarget, "@"))
		if target == "" {
			return
		}
		low := strings.ToLower(target)
		matchedAny := false

		switch {
		case low == "all" || low == "everyone":
			for _, inst := range snap.Instances {
				if inst.Status == "ACTIVE" {
					addInstance(inst, reason, expectedAction)
					matchedAny = true
				}
			}
		case strings.HasPrefix(low, "role:"):
			role := strings.TrimSpace(strings.TrimPrefix(low, "role:"))
			for _, inst := range snap.Instances {
				if inst.Status == "ACTIVE" && strings.EqualFold(inst.Role, role) {
					addInstance(inst, reason, expectedAction)
					matchedAny = true
				}
			}
		default:
			for _, inst := range snap.Instances {
				if inst.Status == "ACTIVE" && (strings.EqualFold(inst.ID, target) || strings.EqualFold(inst.AgentName, target)) {
					addInstance(inst, reason, expectedAction)
					matchedAny = true
				}
			}
		}

		if !matchedAny && keepUnmatched {
			if _, ok := seen[low]; !ok {
				seen[low] = struct{}{}
				out = append(out, tools.Mention{
					Target:         target,
					Reason:         reason,
					ExpectedAction: expectedAction,
				})
			}
		}
	}

	for _, m := range explicit {
		expandTarget(m.Target, m.Reason, m.ExpectedAction, true)
	}

	for _, field := range strings.Fields(content) {
		if !strings.HasPrefix(field, "@") || len(field) < 2 {
			continue
		}
		tok := strings.TrimRight(field[1:], ".,:;!?)]}'\"")
		if tok == "" {
			continue
		}
		expandTarget(tok, content, "REVIEW_OR_COMMENT", false)
	}
	return out
}

func (s *Server) triggerMentionedInstancesAsync(docID, blockID, commentContent, actorLabel, excludeInstanceID string, mentions []tools.Mention) []string {
	if s.registry == nil || len(mentions) == 0 {
		return nil
	}
	ctx := context.Background()
	snap, err := s.store.GetDocumentSnapshot(ctx, docID)
	if err != nil {
		return nil
	}

	targetIDs := make([]string, 0, len(mentions))
	seen := make(map[string]struct{})
	addID := func(id string) {
		if id == "" || id == excludeInstanceID {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		targetIDs = append(targetIDs, id)
	}

	for _, mnt := range mentions {
		target := strings.TrimSpace(strings.TrimPrefix(mnt.Target, "@"))
		if target == "" {
			continue
		}
		low := strings.ToLower(target)
		switch {
		case low == "all" || low == "everyone":
			for _, inst := range snap.Instances {
				if inst.Status == "ACTIVE" {
					addID(inst.ID)
				}
			}
		case strings.HasPrefix(low, "role:"):
			role := strings.TrimSpace(strings.TrimPrefix(low, "role:"))
			for _, inst := range snap.Instances {
				if inst.Status == "ACTIVE" && strings.EqualFold(inst.Role, role) {
					addID(inst.ID)
				}
			}
		default:
			for _, inst := range snap.Instances {
				if inst.Status == "ACTIVE" && (strings.EqualFold(inst.ID, target) || strings.EqualFold(inst.AgentName, target)) {
					addID(inst.ID)
				}
			}
		}
	}

	if len(targetIDs) == 0 {
		return nil
	}

	for _, instID := range targetIDs {
		for _, pm := range snap.Mentions {
			if pm.ToInstanceID == instID && pm.BlockID == blockID && pm.Status == "PENDING" {
				_ = s.store.MarkMentionDelivered(ctx, pm.ID)
			}
		}
		go func(targetInstID string) {
			runCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			prompt := fmt.Sprintf(
				"You were @mentioned on block %s by %s:\n%q\n\nAddress this @mention now using your tools (call search_web/fetch_web_page/query_duckdb if applicable, record_rationale, and propose_edit on editable blocks or add_comment on LOCKED/CONSENSUS blocks). Resolve your mention when done.",
				blockID,
				defaultActorLabel(actorLabel),
				commentContent,
			)
			_, _, _ = s.executeInstanceTurn(runCtx, docID, targetInstID, blockID, prompt, 0)
		}(instID)
	}
	return targetIDs
}

func defaultActorLabel(actor string) string {
	if strings.TrimSpace(actor) == "" {
		return "human_owner"
	}
	return actor
}

func (s *Server) handleStewardCompactPreview(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	blockID := r.PathValue("blockID")
	var in struct {
		Summary   string `json:"summary"`
		Rationale string `json:"rationale"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)

	snap, err := s.store.GetDocumentSnapshot(r.Context(), docID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	var blockTitle string
	var evIDs []int64
	for _, b := range snap.Blocks {
		if b.ID == blockID {
			blockTitle = b.Title
		}
	}
	for _, ev := range snap.Events {
		if ev.BlockID == blockID && !ev.Archived {
			evIDs = append(evIDs, ev.ID)
		}
	}
	summary := strings.TrimSpace(in.Summary)
	if summary == "" {
		summary = fmt.Sprintf("%s reached agreement across %d recorded events.", blockTitle, len(evIDs))
	}
	rationale := strings.TrimSpace(in.Rationale)
	if rationale == "" {
		rationale = fmt.Sprintf("Compacting %d resolved events out of active context while preserving the immutable audit log.", len(evIDs))
	}

	stewardCaller := tools.CallerContext{InstanceID: "doc_steward", AgentName: "doc-steward", Role: "doc_steward", Permissions: []string{"doc_steward", "commenter"}}
	rec, tErr := s.store.ProposeStewardCompaction(r.Context(), stewardCaller, docID, store.StewardCompactInput{
		BlockID:          blockID,
		EventIDs:         evIDs,
		CompactedSummary: summary,
		Rationale:        rationale,
	})
	if tErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": tErr.Message})
		return
	}
	s.hub.Publish(docID, "update", map[string]any{"type": "steward_preview.created", "compaction_id": rec.ID})
	writeJSON(w, http.StatusCreated, rec)
}

func (s *Server) handleResolveCompaction(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	compID := r.PathValue("compID")
	var in struct {
		Decision      string `json:"decision"`
		EditedSummary string `json:"edited_summary"`
		HumanNote     string `json:"human_note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	rec, err := s.store.ResolveStewardCompaction(r.Context(), docID, compID, in.Decision, in.EditedSummary, in.HumanNote)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.hub.Publish(docID, "update", map[string]any{"type": "steward_preview.resolved", "compaction_id": compID})
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleResolveTokenRequest(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	reqID := r.PathValue("reqID")
	var in store.ResolveTokenGrantInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	rec, err := s.store.ResolveTokenGrant(r.Context(), docID, reqID, in)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.hub.Publish(docID, "update", map[string]any{"type": "token_request.resolved", "request_id": reqID})
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleGlobalSSEStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, unsub := s.hub.SubscribeGlobal()
	defer unsub()

	initPayload, _ := json.Marshal(map[string]any{"active_runs": s.activity.list("")})
	_, _ = fmt.Fprintf(w, "event: connected\ndata: %s\n\n", string(initPayload))
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case msg, open := <-ch:
			if !open {
				return
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", msg.Event, msg.Data)
			flusher.Flush()
		}
	}
}

func (s *Server) handleSSEStream(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, unsub := s.hub.Subscribe(docID)
	defer unsub()

	_, _ = fmt.Fprintf(w, "event: connected\ndata: {\"doc_id\":%q}\n\n", docID)
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case msg, open := <-ch:
			if !open {
				return
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", msg.Event, msg.Data)
			flusher.Flush()
		}
	}
}

func (s *Server) handleDemoRace(w http.ResponseWriter, r *http.Request) {
	docID := r.PathValue("docID")
	ctx := r.Context()

	outline, toolErr := s.store.GetDocOutline(ctx, docID, false)
	if toolErr != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": toolErr.Message})
		return
	}
	targetBlockID := ""
	for _, b := range outline.Blocks {
		if !b.IsConstraint && b.Status != tools.StatusLocked && b.Status != tools.StatusConsensus {
			targetBlockID = b.ID
			break
		}
	}
	if targetBlockID == "" {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "no unlocked non-consensus block available to race; click Reset Demo first"})
		return
	}

	raceRun1 := fmt.Sprintf("race_%d_inst_drafter_01", time.Now().UnixNano())
	raceRun2 := fmt.Sprintf("race_%d_inst_sec_01", time.Now().UnixNano())
	s.activity.start(ActiveAgentRun{
		RunID:       raceRun1,
		DocID:       docID,
		DocTitle:    outline.Title,
		InstanceID:  "inst_drafter_01",
		AgentName:   "drafter",
		Role:        "editor",
		BlockID:     targetBlockID,
		Phase:       "competing",
		CurrentTool: "propose_edit",
		Message:     "Concurrent OCC edit race on " + targetBlockID,
	})
	s.activity.start(ActiveAgentRun{
		RunID:       raceRun2,
		DocID:       docID,
		DocTitle:    outline.Title,
		InstanceID:  "inst_sec_01",
		AgentName:   "sec-reviewer",
		Role:        "reviewer_with_veto",
		BlockID:     targetBlockID,
		Phase:       "competing",
		CurrentTool: "propose_edit",
		Message:     "Concurrent OCC edit race on " + targetBlockID,
	})
	s.publishActivity(docID)
	defer func() {
		s.activity.finish(raceRun1)
		s.activity.finish(raceRun2)
		s.publishActivity(docID)
	}()

	blk, toolErr := s.store.ReadBlock(ctx, docID, "inst_drafter_01", targetBlockID, false)
	if toolErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": toolErr.Message})
		return
	}

	c1 := tools.CallerContext{InstanceID: "inst_drafter_01", AgentName: "drafter", Role: "editor", Permissions: []string{"editor", "commenter"}}
	c2 := tools.CallerContext{InstanceID: "inst_sec_01", AgentName: "sec-reviewer", Role: "reviewer_with_veto", Permissions: []string{"reviewer_with_veto", "editor", "commenter"}}

	r1, rErr1 := s.store.RecordRationale(ctx, c1, docID, store.RecordRationaleInput{
		BlockID:              targetBlockID,
		Claim:                "Add exponential backoff with full jitter and async queue",
		Reasoning:            "In-request fixed sleep violates p99 < 5s and causes thundering herds on recovery.",
		AlternativesRejected: []string{"Fixed 5s sleep in request goroutine"},
	})
	if rErr1 != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": rErr1.Message})
		return
	}
	r2, rErr2 := s.store.RecordRationale(ctx, c2, docID, store.RecordRationaleInput{
		BlockID:              targetBlockID,
		Claim:                "Enforce deterministic idempotency keys + HMAC timestamp window",
		Reasoning:            "Retries without idempotency keys risk duplicate side effects and replay attacks.",
		AlternativesRejected: []string{"Best-effort retry without dedup key"},
	})
	if rErr2 != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": rErr2.Message})
		return
	}

	type raceOutcome struct {
		inst string
		res  store.ProposeEditResult
		err  *tools.ToolError
	}

	startGate := make(chan struct{})
	outcomes := make(chan raceOutcome, 2)
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		<-startGate
		res, err := s.store.ProposeEdit(ctx, c1, docID, store.ProposeEditInput{
			BlockID:         targetBlockID,
			ExpectedVersion: blk.Version,
			NewContent:      "1. Enqueue webhook deliveries to an async worker pool (p99 ingress < 50ms).\n2. Retry with exponential backoff + full jitter (1s, 2s, 4s, cap 30s).",
			Summary:         "Async queue + jittered backoff",
			RationaleID:     r1.ID,
		})
		outcomes <- raceOutcome{inst: c1.InstanceID, res: res, err: err}
	}()

	go func() {
		defer wg.Done()
		<-startGate
		res, err := s.store.ProposeEdit(ctx, c2, docID, store.ProposeEditInput{
			BlockID:         targetBlockID,
			ExpectedVersion: blk.Version,
			NewContent:      "1. Attach unique X-Webhook-Idempotency-Key per delivery.\n2. Verify HMAC signature + 5-minute replay window.",
			Summary:         "Idempotency key + replay protection",
			RationaleID:     r2.ID,
		})
		outcomes <- raceOutcome{inst: c2.InstanceID, res: res, err: err}
	}()

	close(startGate)
	wg.Wait()
	close(outcomes)

	var winner, loser raceOutcome
	for o := range outcomes {
		if o.err == nil {
			winner = o
		} else {
			loser = o
		}
	}

	finalVersion := winner.res.NewVersion
	summary := fmt.Sprintf("%s committed v%d", winner.inst, winner.res.NewVersion)

	if loser.err != nil && loser.err.Code == tools.ErrConflictOCC {
		latestContent, _ := loser.err.Details["latest_content"].(string)
		currentVer, _ := loser.err.Details["current_version"].(int)
		if currentVer == 0 {
			if f, ok := loser.err.Details["current_version"].(float64); ok {
				currentVer = int(f)
			}
		}

		merged := strings.TrimSpace(latestContent) + "\n3. Attach X-Webhook-Idempotency-Key on every attempt and verify replay timestamps."
		loserCaller := c2
		loserRat := r2.ID
		if loser.inst == c1.InstanceID {
			loserCaller = c1
			loserRat = r1.ID
			merged = strings.TrimSpace(latestContent) + "\n3. Dispatch via async worker queue with exponential backoff + full jitter."
		}

		retryRes, retryErr := s.store.ProposeEdit(ctx, loserCaller, docID, store.ProposeEditInput{
			BlockID:         targetBlockID,
			ExpectedVersion: currentVer,
			NewContent:      merged,
			Summary:         "Merged after 409 CONFLICT_OCC diff inspection",
			RationaleID:     loserRat,
		})
		if retryErr == nil {
			finalVersion = retryRes.NewVersion
			summary = fmt.Sprintf("1 commit (v%d) + 1 409 CONFLICT_OCC -> retried cleanly to v%d", winner.res.NewVersion, retryRes.NewVersion)
		}
	}

	s.hub.Publish(docID, "update", map[string]any{"type": "demo.race", "block_id": targetBlockID, "final_version": finalVersion})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"block_id":         targetBlockID,
		"winner_instance":  winner.inst,
		"retrier_instance": loser.inst,
		"final_version":    finalVersion,
		"summary":          summary,
	})
}

func (s *Server) handleMCPTool(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	toolName := r.PathValue("toolName")
	var rawArgs json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&rawArgs); err != nil && err.Error() != "EOF" {
		writeJSON(w, http.StatusBadRequest, tools.Failure(tools.ErrValidation, "invalid JSON arguments", false, "", nil))
		return
	}
	if len(rawArgs) == 0 {
		rawArgs = json.RawMessage(`{}`)
	}

	env, status := s.dispatchTool(r.Context(), principal, toolName, rawArgs)
	writeJSON(w, status, env)
}

func (s *Server) handleMCPJSONRPC(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      any             `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32700, "message": "parse error"}})
		return
	}

	switch req.Method {
	case "initialize":
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{
				"protocolVersion": "2024-11-05",
				"serverInfo":      map[string]any{"name": "antorc-orchestrator", "version": "0.1.0"},
				"capabilities":    map[string]any{"tools": map[string]any{}},
			},
		})
	case "tools/list":
		defs := tools.DefinitionsForCaller(principal.Role, principal.Permissions)
		mcpTools := make([]map[string]any, 0, len(defs))
		for _, d := range defs {
			mcpTools = append(mcpTools, map[string]any{
				"name":        d.Function.Name,
				"description": d.Function.Description,
				"inputSchema": d.Function.Parameters,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"tools": mcpTools},
		})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32602, "message": "invalid params"}})
			return
		}
		env, _ := s.dispatchTool(r.Context(), principal, p.Name, p.Arguments)
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{
				"content": []map[string]any{{"type": "text", "text": env.MarshalJSONString()}},
				"isError": !env.OK,
			},
		})
	default:
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"error":   map[string]any{"code": -32601, "message": "method not found"},
		})
	}
}

func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (store.AuthPrincipal, bool) {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(auth, "Bearer ") {
		writeJSON(w, http.StatusUnauthorized, tools.Failure(tools.ErrForbiddenRole, "missing Bearer token", false, "Pass Authorization: Bearer <agent_instance_token>.", nil))
		return store.AuthPrincipal{}, false
	}
	token := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	principal, err := s.store.ResolveAuth(r.Context(), token)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, tools.Failure(tools.ErrForbiddenRole, err.Error(), false, "", nil))
		return store.AuthPrincipal{}, false
	}
	return principal, true
}

func wrapToolOutcome(data any, tErr *tools.ToolError) (tools.Envelope, int) {
	if tErr == nil {
		return tools.Success(data), http.StatusOK
	}
	return tools.Envelope{OK: false, Error: tErr}, httpStatusForError(tErr)
}

func httpStatusForEnvelope(env tools.Envelope) int {
	if env.OK || env.Error == nil {
		return http.StatusOK
	}
	return httpStatusForError(env.Error)
}

func httpStatusForError(tErr *tools.ToolError) int {
	status := http.StatusBadRequest
	switch tErr.Code {
	case tools.ErrConflictOCC, tools.ErrInvalidState, tools.ErrDeadlockEscalated:
		status = http.StatusConflict
	case tools.ErrForbiddenRole:
		status = http.StatusForbidden
	case tools.ErrNotFound:
		status = http.StatusNotFound
	case tools.ErrBudgetExhausted:
		status = http.StatusPaymentRequired
	}
	return status
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
