package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rakeranjan/antorc/internal/llm"
	"github.com/rakeranjan/antorc/internal/store"
	"github.com/rakeranjan/antorc/internal/tools"
)

type handlerRoundTripper struct {
	h http.Handler
}

func (rt handlerRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rt.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

func TestServerUIAndScopedMCPAuthAndOCC(t *testing.T) {
	st := store.NewMemStore()
	if _, err := st.EnsureDemoSeeded(context.Background()); err != nil {
		t.Fatalf("EnsureDemoSeeded error: %v", err)
	}
	srv := New(st)
	h := srv.Handler()

	// 1. Embedded UI HTML & JS served cleanly at root.
	reqUI := httptest.NewRequest(http.MethodGet, "/", nil)
	recUI := httptest.NewRecorder()
	h.ServeHTTP(recUI, reqUI)
	if recUI.Code != http.StatusOK || !strings.Contains(recUI.Body.String(), "AntOrc") {
		t.Fatalf("expected 200 UI HTML, got %d", recUI.Code)
	}

	// 2. Unauthenticated MCP tool call must return 401.
	reqUnauth := httptest.NewRequest(http.MethodPost, "/mcp/tools/get_doc_outline", strings.NewReader(`{}`))
	recUnauth := httptest.NewRecorder()
	h.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing Bearer token, got %d", recUnauth.Code)
	}

	// 3. HTTPExecutor calls server with scoped demo token & performs OCC edit + conflict.
	httpClient := &http.Client{Transport: handlerRoundTripper{h: h}}
	drafterExec := tools.NewHTTPExecutor("http://antorc.local", store.DemoDrafterToken, httpClient)
	reviewerExec := tools.NewHTTPExecutor("http://antorc.local", store.DemoReviewerToken, httpClient)

	outline := drafterExec.Execute(context.Background(), tools.CallerContext{}, "get_doc_outline", json.RawMessage(`{}`))
	if !outline.OK {
		t.Fatalf("get_doc_outline failed: %+v", outline.Error)
	}

	rat := drafterExec.Execute(context.Background(), tools.CallerContext{}, "record_rationale", json.RawMessage(`{"block_id":"blk_2","claim":"Add jitter","reasoning":"Avoid burst"}`))
	if !rat.OK {
		t.Fatalf("record_rationale failed: %+v", rat.Error)
	}
	ratID := rat.Data.(map[string]any)["rationale_id"].(string)

	edit1 := drafterExec.Execute(context.Background(), tools.CallerContext{}, "propose_edit", json.RawMessage(`{"block_id":"blk_2","expected_version":1,"new_content":"Jittered retry v2","rationale_id":"`+ratID+`"}`))
	if !edit1.OK {
		t.Fatalf("propose_edit v1->v2 failed: %+v", edit1.Error)
	}

	// Stale edit from reviewer at expected_version=1 returns HTTP 409 CONFLICT_OCC.
	staleBody := bytes.NewBufferString(`{"block_id":"blk_2","expected_version":1,"new_content":"stale","rationale_id":"` + ratID + `"}`)
	reqConflict := httptest.NewRequest(http.MethodPost, "/mcp/tools/propose_edit", staleBody)
	reqConflict.Header.Set("Authorization", "Bearer "+store.DemoReviewerToken)
	recConflict := httptest.NewRecorder()
	h.ServeHTTP(recConflict, reqConflict)
	if recConflict.Code != http.StatusConflict {
		t.Fatalf("expected HTTP 409 on OCC conflict, got %d (%s)", recConflict.Code, recConflict.Body.String())
	}

	// 4. JSON-RPC 2.0 MCP endpoint works for tools/list and tools/call.
	rpcReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	rpcReq.Header.Set("Authorization", "Bearer "+store.DemoReviewerToken)
	rpcRec := httptest.NewRecorder()
	h.ServeHTTP(rpcRec, rpcReq)
	if rpcRec.Code != http.StatusOK || !strings.Contains(rpcRec.Body.String(), "propose_edit") {
		t.Fatalf("expected MCP tools/list response, got %d %s", rpcRec.Code, rpcRec.Body.String())
	}
	_ = reviewerExec

	// 5. Built-in Demo Race endpoint runs 2 concurrent goroutines and resolves to v3.
	_ = st // Reset and run race cleanly.
	_, _ = st.ResetDemoDocument(context.Background())
	raceReq := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/demo-race", nil)
	raceRec := httptest.NewRecorder()
	h.ServeHTTP(raceRec, raceReq)
	if raceRec.Code != http.StatusOK {
		t.Fatalf("expected 200 from demo-race, got %d: %s", raceRec.Code, raceRec.Body.String())
	}
	var raceOut map[string]any
	if err := json.Unmarshal(raceRec.Body.Bytes(), &raceOut); err != nil {
		t.Fatalf("decode demo-race response: %v", err)
	}
	if int(raceOut["final_version"].(float64)) != 3 {
		t.Fatalf("expected demo-race to reach final_version 3, got %+v", raceOut)
	}
}

func TestPhase4And5AgentCreationOnboardingSecondOpinionAndSteward(t *testing.T) {
	st := store.NewMemStore()
	if _, err := st.EnsureDemoSeeded(context.Background()); err != nil {
		t.Fatalf("EnsureDemoSeeded error: %v", err)
	}
	srv := NewWithOptions(st, Options{AgentsDir: t.TempDir()})
	h := srv.Handler()

	// 1. Create a new agent template via POST /api/v1/agents.
	createAgentBody := `{
		"name": "postgres-migration-reviewer",
		"role": "reviewer_with_veto",
		"expertise_tags": ["postgres", "migrations", "locks"],
		"description": "Catches lock timeouts and missing indexes.",
		"default_model_config_id": "mdl_local_qwen",
		"system_prompt": "Call record_rationale before VETO. Respect LOCKED blocks."
	}`
	reqAgt := httptest.NewRequest(http.MethodPost, "/api/v1/agents", strings.NewReader(createAgentBody))
	recAgt := httptest.NewRecorder()
	h.ServeHTTP(recAgt, reqAgt)
	if recAgt.Code != http.StatusCreated {
		t.Fatalf("expected 201 creating agent, got %d: %s", recAgt.Code, recAgt.Body.String())
	}
	var createdAgent store.AgentCatalogItem
	_ = json.Unmarshal(recAgt.Body.Bytes(), &createdAgent)

	// 1b. Update the existing agent via PUT /api/v1/agents/{id}.
	updateBody := `{
		"name": "postgres-migration-reviewer",
		"role": "reviewer_with_veto",
		"expertise_tags": ["postgres", "migrations", "locks", "indexes"],
		"description": "Updated: catches lock timeouts, missing indexes, and table rewrites.",
		"default_model_config_id": "mdl_local_gemma4",
		"system_prompt": "Call record_rationale before VETO. Respect LOCKED blocks."
	}`
	reqUpd := httptest.NewRequest(http.MethodPut, "/api/v1/agents/"+createdAgent.ID, strings.NewReader(updateBody))
	recUpd := httptest.NewRecorder()
	h.ServeHTTP(recUpd, reqUpd)
	if recUpd.Code != http.StatusOK || !strings.Contains(recUpd.Body.String(), "table rewrites") {
		t.Fatalf("expected 200 updating agent, got %d: %s", recUpd.Code, recUpd.Body.String())
	}

	// 2. Roster suggestions include the catalog agents.
	reqRos := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/roster/suggest", nil)
	recRos := httptest.NewRecorder()
	h.ServeHTTP(recRos, reqRos)
	if recRos.Code != http.StatusOK || !strings.Contains(recRos.Body.String(), "postgres-migration-reviewer") {
		t.Fatalf("expected roster suggestion to include created agent, got %d: %s", recRos.Code, recRos.Body.String())
	}

	// 3. Onboard an instance and verify its newly minted bearer token works on /mcp/tools/get_doc_outline.
	reqOb := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/instances", strings.NewReader(`{"agent_id":"postgres-migration-reviewer","model_config_id":"mdl_local_llama","review_mode":"BLIND"}`))
	recOb := httptest.NewRecorder()
	h.ServeHTTP(recOb, reqOb)
	if recOb.Code != http.StatusCreated {
		t.Fatalf("expected 201 onboarding instance, got %d: %s", recOb.Code, recOb.Body.String())
	}
	var obRes store.OnboardedInstanceResult
	_ = json.Unmarshal(recOb.Body.Bytes(), &obRes)
	if obRes.APIToken == "" || obRes.Instance.ReviewMode != "BLIND" {
		t.Fatalf("unexpected onboarded instance result: %+v", obRes)
	}

	reqMcp := httptest.NewRequest(http.MethodPost, "/mcp/tools/get_doc_outline", strings.NewReader(`{}`))
	reqMcp.Header.Set("Authorization", "Bearer "+obRes.APIToken)
	recMcp := httptest.NewRecorder()
	h.ServeHTTP(recMcp, reqMcp)
	if recMcp.Code != http.StatusOK {
		t.Fatalf("expected onboarded token to authenticate on MCP, got %d: %s", recMcp.Code, recMcp.Body.String())
	}

	// 3b. Verify GET /api/v1/agents includes instances with doc_title & instance ID.
	reqAgents := httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil)
	recAgents := httptest.NewRecorder()
	h.ServeHTTP(recAgents, reqAgents)
	if recAgents.Code != http.StatusOK || !strings.Contains(recAgents.Body.String(), "Resilient Webhook Delivery Subsystem") || !strings.Contains(recAgents.Body.String(), obRes.Instance.ID) {
		t.Fatalf("expected GET /api/v1/agents to include instances and doc_title, got %d: %s", recAgents.Code, recAgents.Body.String())
	}

	// 4. Spawn Second Opinion on blk_2.
	reqSO := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/blocks/blk_2/second-opinion", strings.NewReader(`{"model_config_id":"mdl_local_llama"}`))
	recSO := httptest.NewRecorder()
	h.ServeHTTP(recSO, reqSO)
	if recSO.Code != http.StatusCreated {
		t.Fatalf("expected 201 spawning second opinion, got %d: %s", recSO.Code, recSO.Body.String())
	}

	// 5. Inspect adaptive context endpoint.
	reqCtx := httptest.NewRequest(http.MethodGet, "/api/v1/docs/doc_demo_01/blocks/blk_2/context?instance_id="+obRes.Instance.ID+"&mode=AUTO&review_mode=BLIND", nil)
	recCtx := httptest.NewRecorder()
	h.ServeHTTP(recCtx, reqCtx)
	if recCtx.Code != http.StatusOK || !strings.Contains(recCtx.Body.String(), "ONBOARDING_PACK") {
		t.Fatalf("expected ONBOARDING_PACK context response, got %d: %s", recCtx.Code, recCtx.Body.String())
	}

	// 6. Steward compact preview & human lock.
	reqCmp := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/blocks/blk_2/steward-compact", strings.NewReader(`{}`))
	recCmp := httptest.NewRecorder()
	h.ServeHTTP(recCmp, reqCmp)
	if recCmp.Code != http.StatusCreated {
		t.Fatalf("expected 201 creating steward preview, got %d: %s", recCmp.Code, recCmp.Body.String())
	}
	var cmpRec store.StewardCompactionRecord
	_ = json.Unmarshal(recCmp.Body.Bytes(), &cmpRec)

	reqCmpRes := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/steward-compactions/"+cmpRec.ID+"/resolve", strings.NewReader(`{"decision":"APPROVE"}`))
	recCmpRes := httptest.NewRecorder()
	h.ServeHTTP(recCmpRes, reqCmpRes)
	if recCmpRes.Code != http.StatusOK {
		t.Fatalf("expected 200 resolving steward compaction, got %d: %s", recCmpRes.Code, recCmpRes.Body.String())
	}

	reqLock := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/blocks/blk_2/human-action", strings.NewReader(`{"action":"lock"}`))
	recLock := httptest.NewRecorder()
	h.ServeHTTP(recLock, reqLock)
	if recLock.Code != http.StatusOK || !strings.Contains(recLock.Body.String(), `"LOCKED"`) {
		t.Fatalf("expected 200 locking blk_2, got %d: %s", recLock.Code, recLock.Body.String())
	}

	// 7. Replay history endpoint returns chronological steps including agent edits and human actions.
	reqHist := httptest.NewRequest(http.MethodGet, "/api/v1/docs/doc_demo_01/blocks/blk_2/history", nil)
	recHist := httptest.NewRecorder()
	h.ServeHTTP(recHist, reqHist)
	if recHist.Code != http.StatusOK {
		t.Fatalf("expected 200 from block history, got %d: %s", recHist.Code, recHist.Body.String())
	}
	var hist store.BlockHistoryResult
	if err := json.Unmarshal(recHist.Body.Bytes(), &hist); err != nil {
		t.Fatalf("decode block history: %v", err)
	}
	if len(hist.Steps) == 0 || hist.DocTitle != "Resilient Webhook Delivery Subsystem" {
		t.Fatalf("expected non-empty history with doc_title, got %+v", hist)
	}
}

func TestDuckDBAnalystMCPToolIntegration(t *testing.T) {
	if _, err := exec.LookPath("duckdb"); err != nil {
		t.Skip("duckdb CLI not installed; skipping DuckDB MCP integration test")
	}

	tmpData := t.TempDir()
	dbFile := filepath.Join(tmpData, "orders.duckdb")
	cmd := exec.Command("duckdb", dbFile, "-batch", "-light-mode", "-c", "CREATE TABLE orders (id INT, status VARCHAR, amount_cents INT); INSERT INTO orders VALUES (1, 'paid', 4500), (2, 'failed', 1200);")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed duckdb failed: %v (%s)", err, string(out))
	}

	t.Setenv("ANTORC_DUCKDB_DIR", tmpData)

	st := store.NewMemStore()
	if _, err := st.EnsureDemoSeeded(context.Background()); err != nil {
		t.Fatalf("EnsureDemoSeeded error: %v", err)
	}
	srv := New(st)
	h := srv.Handler()

	// Onboard duckdb-analyst onto doc_demo_01.
	reqOb := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/instances", strings.NewReader(`{"agent_id":"duckdb-analyst","model_config_id":"mdl_local_gemma4"}`))
	recOb := httptest.NewRecorder()
	h.ServeHTTP(recOb, reqOb)
	if recOb.Code != http.StatusCreated {
		t.Fatalf("expected 201 onboarding duckdb-analyst, got %d: %s", recOb.Code, recOb.Body.String())
	}
	var obRes store.OnboardedInstanceResult
	_ = json.Unmarshal(recOb.Body.Bytes(), &obRes)

	// Query DuckDB via scoped MCP endpoint.
	reqQ := httptest.NewRequest(http.MethodPost, "/mcp/tools/query_duckdb", strings.NewReader(`{"sql":"SELECT status, COUNT(*) AS cnt FROM orders GROUP BY status ORDER BY status"}`))
	reqQ.Header.Set("Authorization", "Bearer "+obRes.APIToken)
	recQ := httptest.NewRecorder()
	h.ServeHTTP(recQ, reqQ)
	if recQ.Code != http.StatusOK || !strings.Contains(recQ.Body.String(), `"paid"`) {
		t.Fatalf("expected 200 DuckDB MCP query output, got %d: %s", recQ.Code, recQ.Body.String())
	}
}

func TestPrivateMemoryMCPToolsAndCockpitEndpoints(t *testing.T) {
	st := store.NewMemStore()
	if _, err := st.EnsureDemoSeeded(context.Background()); err != nil {
		t.Fatalf("EnsureDemoSeeded error: %v", err)
	}
	srv := New(st)
	h := srv.Handler()

	// 1. Drafter writes private memory via MCP tool.
	reqW := httptest.NewRequest(http.MethodPost, "/mcp/tools/write_memory", strings.NewReader(`{"key":"schema_cache","value":"orders(id, status)","block_id":"blk_2"}`))
	reqW.Header.Set("Authorization", "Bearer "+store.DemoDrafterToken)
	recW := httptest.NewRecorder()
	h.ServeHTTP(recW, reqW)
	if recW.Code != http.StatusOK || !strings.Contains(recW.Body.String(), "schema_cache") {
		t.Fatalf("expected 200 from write_memory, got %d: %s", recW.Code, recW.Body.String())
	}

	// 2. Reviewer reading own memory sees 0 entries (strictly isolated).
	reqRRev := httptest.NewRequest(http.MethodPost, "/mcp/tools/read_memory", strings.NewReader(`{}`))
	reqRRev.Header.Set("Authorization", "Bearer "+store.DemoReviewerToken)
	recRRev := httptest.NewRecorder()
	h.ServeHTTP(recRRev, reqRRev)
	if recRRev.Code != http.StatusOK || !strings.Contains(recRRev.Body.String(), `"count":0`) {
		t.Fatalf("expected 0 entries for reviewer, got %d: %s", recRRev.Code, recRRev.Body.String())
	}

	// 3. Human UI endpoint lists drafter's memory and clears it cleanly.
	reqUI := httptest.NewRequest(http.MethodGet, "/api/v1/docs/doc_demo_01/instances/inst_drafter_01/memory", nil)
	recUI := httptest.NewRecorder()
	h.ServeHTTP(recUI, reqUI)
	if recUI.Code != http.StatusOK || !strings.Contains(recUI.Body.String(), "orders(id, status)") {
		t.Fatalf("expected UI memory list to contain schema_cache, got %d: %s", recUI.Code, recUI.Body.String())
	}

	reqDel := httptest.NewRequest(http.MethodDelete, "/api/v1/docs/doc_demo_01/instances/inst_drafter_01/memory?key=schema_cache", nil)
	recDel := httptest.NewRecorder()
	h.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting memory key, got %d: %s", recDel.Code, recDel.Body.String())
	}
}

func TestAgentsObservatoryPageAndOverviewAPI(t *testing.T) {
	st := store.NewMemStore()
	if _, err := st.EnsureDemoSeeded(context.Background()); err != nil {
		t.Fatalf("EnsureDemoSeeded error: %v", err)
	}
	srv := New(st)
	h := srv.Handler()

	// Trigger a real edit + rationale via demo-race so overview has changes & thinking behind changes.
	raceReq := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/demo-race", nil)
	raceRec := httptest.NewRecorder()
	h.ServeHTTP(raceRec, raceReq)
	if raceRec.Code != http.StatusOK {
		t.Fatalf("demo-race failed: %d %s", raceRec.Code, raceRec.Body.String())
	}

	// 1. Dedicated /agents HTML page serves cleanly.
	reqPage := httptest.NewRequest(http.MethodGet, "/agents", nil)
	recPage := httptest.NewRecorder()
	h.ServeHTTP(recPage, reqPage)
	if recPage.Code != http.StatusOK || !strings.Contains(recPage.Body.String(), "Agents Observatory") {
		t.Fatalf("expected 200 /agents HTML page, got %d", recPage.Code)
	}

	// 2. /api/v1/agents/overview includes instances, doc_title, changes, and rationale_claim/reasoning.
	reqOv := httptest.NewRequest(http.MethodGet, "/api/v1/agents/overview", nil)
	recOv := httptest.NewRecorder()
	h.ServeHTTP(recOv, reqOv)
	if recOv.Code != http.StatusOK {
		t.Fatalf("expected 200 /api/v1/agents/overview, got %d: %s", recOv.Code, recOv.Body.String())
	}
	var ov store.AgentsOverviewResult
	if err := json.Unmarshal(recOv.Body.Bytes(), &ov); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	if len(ov.Agents) == 0 || len(ov.Instances) < 2 {
		t.Fatalf("expected agents and >=2 instances, got agents=%d instances=%d", len(ov.Agents), len(ov.Instances))
	}
	foundChangeWithThinking := false
	for _, iv := range ov.Instances {
		if iv.Instance.DocTitle != "Resilient Webhook Delivery Subsystem" {
			t.Fatalf("expected doc_title on instance %s, got %q", iv.Instance.ID, iv.Instance.DocTitle)
		}
		for _, ch := range iv.Changes {
			if ch.EventType == "EDIT" && ch.Diff != "" && ch.RationaleClaim != "" {
				foundChangeWithThinking = true
			}
		}
	}
	if !foundChangeWithThinking {
		t.Fatalf("expected at least one EDIT change paired with diff and rationale_claim in overview")
	}
}

func TestDocsOverviewPageAndLiveActivityAPI(t *testing.T) {
	st := store.NewMemStore()
	if _, err := st.EnsureDemoSeeded(context.Background()); err != nil {
		t.Fatalf("EnsureDemoSeeded error: %v", err)
	}
	srv := New(st)
	h := srv.Handler()

	// 1. Dedicated /docs HTML page serves cleanly.
	reqPage := httptest.NewRequest(http.MethodGet, "/docs", nil)
	recPage := httptest.NewRecorder()
	h.ServeHTTP(recPage, reqPage)
	if recPage.Code != http.StatusOK || !strings.Contains(recPage.Body.String(), "Documents") {
		t.Fatalf("expected 200 /docs HTML page, got %d", recPage.Code)
	}

	// 2. Register a synthetic active run and verify /api/v1/docs/overview & /api/v1/activity report it.
	srv.activity.start(ActiveAgentRun{
		RunID:       "run_test_1",
		DocID:       "doc_demo_01",
		DocTitle:    "Resilient Webhook Delivery Subsystem",
		InstanceID:  "inst_drafter_01",
		AgentName:   "drafter",
		Role:        "editor",
		BlockID:     "blk_2",
		Phase:       "tool_call",
		Step:        2,
		MaxSteps:    5,
		CurrentTool: "propose_edit",
		Message:     "Editing blk_2",
	})

	reqOv := httptest.NewRequest(http.MethodGet, "/api/v1/docs/overview", nil)
	recOv := httptest.NewRecorder()
	h.ServeHTTP(recOv, reqOv)
	if recOv.Code != http.StatusOK {
		t.Fatalf("expected 200 /api/v1/docs/overview, got %d: %s", recOv.Code, recOv.Body.String())
	}
	var ovOut struct {
		Docs       []store.DocOverviewItem `json:"docs"`
		ActiveRuns []ActiveAgentRun        `json:"active_runs"`
	}
	if err := json.Unmarshal(recOv.Body.Bytes(), &ovOut); err != nil {
		t.Fatalf("decode docs overview: %v", err)
	}
	if len(ovOut.Docs) != 1 || ovOut.Docs[0].Progress.TotalBlocks != 2 {
		t.Fatalf("unexpected docs overview: %+v", ovOut.Docs)
	}
	if len(ovOut.ActiveRuns) != 1 || ovOut.ActiveRuns[0].CurrentTool != "propose_edit" {
		t.Fatalf("expected active run in docs overview, got %+v", ovOut.ActiveRuns)
	}

	reqAct := httptest.NewRequest(http.MethodGet, "/api/v1/activity?doc_id=doc_demo_01", nil)
	recAct := httptest.NewRecorder()
	h.ServeHTTP(recAct, reqAct)
	if recAct.Code != http.StatusOK || !strings.Contains(recAct.Body.String(), "inst_drafter_01") {
		t.Fatalf("expected active run in /api/v1/activity, got %d: %s", recAct.Code, recAct.Body.String())
	}

	srv.activity.finish("run_test_1")
	if got := srv.activity.list(""); len(got) != 0 {
		t.Fatalf("expected 0 active runs after finish, got %+v", got)
	}
}

func TestHumanMentionAutoWakesBuiltInAgentTurn(t *testing.T) {
	st := store.NewMemStore()
	if _, err := st.EnsureDemoSeeded(context.Background()); err != nil {
		t.Fatalf("EnsureDemoSeeded error: %v", err)
	}

	var calls atomic.Int32
	mockClient := &http.Client{
		Transport: handlerRoundTripper{
			h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if n == 1 {
					_, _ = w.Write([]byte(`{
						"model":"mock-gemma",
						"choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"add_comment","arguments":"{\"block_id\":\"blk_2\",\"base_version\":1,\"content\":\"Auto-triggered reply from drafter!\"}"}}]},"finish_reason":"tool_calls"}],
						"usage":{"prompt_tokens":20,"completion_tokens":10,"total_tokens":30}
					}`))
					return
				}
				_, _ = w.Write([]byte(`{
					"model":"mock-gemma",
					"choices":[{"index":0,"message":{"role":"assistant","content":"Done replying to mention."},"finish_reason":"stop"}],
					"usage":{"prompt_tokens":25,"completion_tokens":8,"total_tokens":33}
				}`))
			}),
		},
	}

	reg, err := llm.ParseRegistry([]byte(`
default_model_id: mdl_local_gemma4
models:
  - id: mdl_local_gemma4
    name: Mock Gemma
    provider: openai_compatible
    model_name: mock-gemma
    base_url: http://mock-llm.local/v1
    capabilities:
      supports_tool_calling: true
      supports_system_message: true
`), mockClient)
	if err != nil {
		t.Fatalf("ParseRegistry error: %v", err)
	}

	srv := NewWithOptions(st, Options{Registry: reg})
	h := srv.Handler()

	// Send human comment with inline @drafter tag (no manual Run Turn click).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/blocks/blk_2/comment", strings.NewReader(`{"content":"@drafter please verify backoff limits"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 comment response, got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		ID                 string   `json:"id"`
		TriggeredInstances []string `json:"triggered_instances"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode comment response: %v", err)
	}
	if len(out.TriggeredInstances) != 1 || out.TriggeredInstances[0] != "inst_drafter_01" {
		t.Fatalf("expected inst_drafter_01 to auto-trigger, got %+v", out)
	}

	deadline := time.Now().Add(3 * time.Second)
	replied := false
	for time.Now().Before(deadline) {
		snap, _ := st.GetDocumentSnapshot(context.Background(), "doc_demo_01")
		for _, c := range snap.Comments {
			if c.InstanceID == "inst_drafter_01" && strings.Contains(c.Content, "Auto-triggered reply from drafter!") {
				replied = true
				break
			}
		}
		if replied {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !replied {
		t.Fatalf("expected drafter to reply automatically after @mention")
	}
}

func TestDocBudgetAndInstanceCapUpdates(t *testing.T) {
	st := store.NewMemStore()
	if _, err := st.EnsureDemoSeeded(context.Background()); err != nil {
		t.Fatalf("EnsureDemoSeeded error: %v", err)
	}
	srv := New(st)
	h := srv.Handler()

	// 1. Add tokens to doc budget via PATCH /api/v1/docs/{docID}/budget.
	reqAdd := httptest.NewRequest(http.MethodPatch, "/api/v1/docs/doc_demo_01/budget", strings.NewReader(`{"add_tokens":100000}`))
	recAdd := httptest.NewRecorder()
	h.ServeHTTP(recAdd, reqAdd)
	if recAdd.Code != http.StatusOK {
		t.Fatalf("expected 200 adding tokens, got %d: %s", recAdd.Code, recAdd.Body.String())
	}
	var docAfter store.Document
	if err := json.Unmarshal(recAdd.Body.Bytes(), &docAfter); err != nil {
		t.Fatalf("decode budget response: %v", err)
	}
	if docAfter.TokenBudgetTotal != 300000 {
		t.Fatalf("expected budget 300000 after +100000, got %d", docAfter.TokenBudgetTotal)
	}

	// 2. Set instance token_cap and then clear it via PATCH /api/v1/docs/{docID}/instances/{instanceID}.
	reqCap := httptest.NewRequest(http.MethodPatch, "/api/v1/docs/doc_demo_01/instances/inst_drafter_01", strings.NewReader(`{"token_cap":75000}`))
	recCap := httptest.NewRecorder()
	h.ServeHTTP(recCap, reqCap)
	if recCap.Code != http.StatusOK {
		t.Fatalf("expected 200 setting token_cap, got %d: %s", recCap.Code, recCap.Body.String())
	}
	var iv store.InstanceView
	_ = json.Unmarshal(recCap.Body.Bytes(), &iv)
	if iv.TokenCap == nil || *iv.TokenCap != 75000 {
		t.Fatalf("expected token_cap=75000, got %+v", iv.TokenCap)
	}

	reqClr := httptest.NewRequest(http.MethodPatch, "/api/v1/docs/doc_demo_01/instances/inst_drafter_01", strings.NewReader(`{"clear_cap":true}`))
	recClr := httptest.NewRecorder()
	h.ServeHTTP(recClr, reqClr)
	if recClr.Code != http.StatusOK {
		t.Fatalf("expected 200 clearing token_cap, got %d: %s", recClr.Code, recClr.Body.String())
	}
	var ivCleared store.InstanceView
	_ = json.Unmarshal(recClr.Body.Bytes(), &ivCleared)
	if ivCleared.TokenCap != nil {
		t.Fatalf("expected nil token_cap after clear_cap, got %+v", ivCleared.TokenCap)
	}
}

func TestExportMarkdownAndRendererServed(t *testing.T) {
	st := store.NewMemStore()
	if _, err := st.EnsureDemoSeeded(context.Background()); err != nil {
		t.Fatalf("EnsureDemoSeeded error: %v", err)
	}
	srv := New(st)
	h := srv.Handler()

	reqMD := httptest.NewRequest(http.MethodGet, "/api/v1/docs/doc_demo_01/export.md", nil)
	recMD := httptest.NewRecorder()
	h.ServeHTTP(recMD, reqMD)
	if recMD.Code != http.StatusOK {
		t.Fatalf("expected 200 export.md, got %d: %s", recMD.Code, recMD.Body.String())
	}
	if ct := recMD.Header().Get("Content-Type"); !strings.Contains(ct, "text/markdown") {
		t.Fatalf("expected text/markdown Content-Type, got %q", ct)
	}
	body := recMD.Body.String()
	if !strings.Contains(body, "# Resilient Webhook Delivery Subsystem") || !strings.Contains(body, "## Scope, SLAs & Hard Constraints") {
		t.Fatalf("unexpected exported markdown:\n%s", body)
	}

	reqJS := httptest.NewRequest(http.MethodGet, "/markdown.js", nil)
	recJS := httptest.NewRecorder()
	h.ServeHTTP(recJS, reqJS)
	if recJS.Code != http.StatusOK || !strings.Contains(recJS.Body.String(), "AntOrcMD") {
		t.Fatalf("expected /markdown.js to be served, got %d", recJS.Code)
	}
}

func TestStrictBudgetEnforcementAndRevokeCheckpointCarryForward(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemStore()
	if _, err := st.EnsureDemoSeeded(ctx); err != nil {
		t.Fatalf("EnsureDemoSeeded error: %v", err)
	}

	var seenPrompts []string
	var llmCalls atomic.Int32
	mockClient := &http.Client{
		Transport: handlerRoundTripper{
			h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				llmCalls.Add(1)
				var reqBody struct {
					Messages []llm.Message `json:"messages"`
				}
				_ = json.NewDecoder(r.Body).Decode(&reqBody)
				for _, m := range reqBody.Messages {
					if m.Role == "user" {
						seenPrompts = append(seenPrompts, m.Content)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{
					"model":"mock-gemma",
					"choices":[{"index":0,"message":{"role":"assistant","content":"Completed phase 1 analysis."},"finish_reason":"stop"}],
					"usage":{"prompt_tokens":20,"completion_tokens":10,"total_tokens":30}
				}`))
			}),
		},
	}

	reg, err := llm.ParseRegistry([]byte(`
default_model_id: mdl_local_gemma4
models:
  - id: mdl_local_gemma4
    name: Mock Gemma
    provider: openai_compatible
    model_name: mock-gemma
    base_url: http://mock-llm.local/v1
    capabilities:
      supports_tool_calling: true
      supports_system_message: true
`), mockClient)
	if err != nil {
		t.Fatalf("ParseRegistry error: %v", err)
	}

	srv := NewWithOptions(st, Options{Registry: reg})
	h := srv.Handler()

	// 1. Exhaust document budget completely.
	_ = st.RecordUsage(ctx, "doc_demo_01", "inst_drafter_01", "blk_2", 200000, "THINKING", map[string]any{"final_message": "Previous progress saved"})
	callsBefore := llmCalls.Load()

	// Attempting to run-turn when budget is exhausted must return 402 and NOT invoke the LLM.
	reqRun := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/instances/inst_drafter_01/run-turn", strings.NewReader(`{"block_id":"blk_2"}`))
	recRun := httptest.NewRecorder()
	h.ServeHTTP(recRun, reqRun)
	if recRun.Code != http.StatusPaymentRequired {
		t.Fatalf("expected 402 when doc budget exhausted, got %d: %s", recRun.Code, recRun.Body.String())
	}
	if llmCalls.Load() != callsBefore {
		t.Fatalf("expected zero LLM calls after budget exhausted")
	}

	// Instance should now be PAUSED_AWAITING_BUDGET; raising budget reactivates it.
	snapPaused, _ := st.GetDocumentSnapshot(ctx, "doc_demo_01")
	var foundPaused bool
	for _, iv := range snapPaused.Instances {
		if iv.ID == "inst_drafter_01" && iv.Status == "PAUSED_AWAITING_BUDGET" {
			foundPaused = true
		}
	}
	if !foundPaused {
		t.Fatalf("expected inst_drafter_01 to pause to PAUSED_AWAITING_BUDGET")
	}

	reqRaise := httptest.NewRequest(http.MethodPatch, "/api/v1/docs/doc_demo_01/budget", strings.NewReader(`{"add_tokens":50000}`))
	recRaise := httptest.NewRecorder()
	h.ServeHTTP(recRaise, reqRaise)
	if recRaise.Code != http.StatusOK {
		t.Fatalf("expected 200 raising budget, got %d: %s", recRaise.Code, recRaise.Body.String())
	}
	snapResumed, _ := st.GetDocumentSnapshot(ctx, "doc_demo_01")
	for _, iv := range snapResumed.Instances {
		if iv.ID == "inst_drafter_01" && iv.Status != "ACTIVE" {
			t.Fatalf("expected inst_drafter_01 to reactivate after budget increase, got %s", iv.Status)
		}
	}

	// 2. Write working memory + read cursor on inst_drafter_01, then REVOKE it and onboard replacement.
	_, _ = st.ReadBlock(ctx, "doc_demo_01", "inst_drafter_01", "blk_2", false)
	_, _ = st.WriteMemory(ctx, tools.CallerContext{InstanceID: "inst_drafter_01", Role: "editor"}, "doc_demo_01", store.WriteMemoryInput{
		Key:     "checkpoint_note",
		Value:   "Stopped after verifying jitter policy",
		BlockID: "blk_2",
	})
	if _, err := st.UpdateInstanceStatus(ctx, "doc_demo_01", "inst_drafter_01", "REVOKED"); err != nil {
		t.Fatalf("revoke error: %v", err)
	}

	newInst, err := st.OnboardInstance(ctx, "doc_demo_01", store.OnboardInstanceInput{
		AgentID:       "agt_drafter",
		ModelConfigID: "mdl_local_gemma4",
	})
	if err != nil {
		t.Fatalf("OnboardInstance replacement error: %v", err)
	}
	if newInst.Instance.ResumedFromInstID != "inst_drafter_01" {
		t.Fatalf("expected resumed_from_instance_id=inst_drafter_01, got %q", newInst.Instance.ResumedFromInstID)
	}
	carriedMem, mErr := st.ReadMemory(ctx, "doc_demo_01", newInst.Instance.ID, "checkpoint_note", "")
	if mErr != nil || len(carriedMem) != 1 || carriedMem[0].Value != "Stopped after verifying jitter policy" {
		t.Fatalf("expected working memory carried forward to replacement instance, got %+v err=%+v", carriedMem, mErr)
	}

	// Run a turn on the replacement instance and verify Prior Session Checkpoint is included.
	reqNewTurn := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/instances/"+newInst.Instance.ID+"/run-turn", strings.NewReader(`{"block_id":"blk_2"}`))
	recNewTurn := httptest.NewRecorder()
	h.ServeHTTP(recNewTurn, reqNewTurn)
	if recNewTurn.Code != http.StatusOK {
		t.Fatalf("expected 200 on resumed turn, got %d: %s", recNewTurn.Code, recNewTurn.Body.String())
	}
	if len(seenPrompts) == 0 || !strings.Contains(seenPrompts[len(seenPrompts)-1], "Prior Session Checkpoint") || !strings.Contains(seenPrompts[len(seenPrompts)-1], "checkpoint_note") {
		t.Fatalf("expected Prior Session Checkpoint with checkpoint_note in taskPrompt, got: %+v", seenPrompts)
	}
}

func TestInstanceMaxStepsDefaultAndPerBlockOverride(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemStore()
	if _, err := st.EnsureDemoSeeded(ctx); err != nil {
		t.Fatalf("EnsureDemoSeeded error: %v", err)
	}

	// Mock LLM that keeps calling read_block until MAX_STEPS_REACHED.
	mockClient := &http.Client{
		Transport: handlerRoundTripper{
			h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{
					"model":"mock-gemma",
					"choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"call_loop","type":"function","function":{"name":"read_block","arguments":"{\"block_id\":\"blk_2\"}"}}]},"finish_reason":"tool_calls"}],
					"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}
				}`))
			}),
		},
	}
	reg, err := llm.ParseRegistry([]byte(`
default_model_id: mdl_local_gemma4
models:
  - id: mdl_local_gemma4
    name: Mock Gemma
    provider: openai_compatible
    model_name: mock-gemma
    base_url: http://mock-llm.local/v1
    capabilities:
      supports_tool_calling: true
      supports_system_message: true
`), mockClient)
	if err != nil {
		t.Fatalf("ParseRegistry error: %v", err)
	}

	srv := NewWithOptions(st, Options{Registry: reg})
	h := srv.Handler()

	// 1. Set default max_steps_per_turn=3 and per-block override blk_2=11.
	reqPatch := httptest.NewRequest(http.MethodPatch, "/api/v1/docs/doc_demo_01/instances/inst_drafter_01", strings.NewReader(`{"max_steps_per_turn":3,"block_id":"blk_2","block_max_steps":11}`))
	recPatch := httptest.NewRecorder()
	h.ServeHTTP(recPatch, reqPatch)
	if recPatch.Code != http.StatusOK {
		t.Fatalf("expected 200 updating steps, got %d: %s", recPatch.Code, recPatch.Body.String())
	}
	var iv store.InstanceView
	_ = json.Unmarshal(recPatch.Body.Bytes(), &iv)
	if iv.MaxStepsPerTurn != 3 || iv.BlockMaxSteps["blk_2"] != 11 {
		t.Fatalf("unexpected instance step settings: %+v", iv)
	}

	// 2. Running turn on blk_2 with no explicit max_steps uses block_max_steps=11.
	reqBlk2 := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/instances/inst_drafter_01/run-turn", strings.NewReader(`{"block_id":"blk_2"}`))
	recBlk2 := httptest.NewRecorder()
	h.ServeHTTP(recBlk2, reqBlk2)
	if recBlk2.Code != http.StatusOK {
		t.Fatalf("expected 200 run-turn blk_2, got %d: %s", recBlk2.Code, recBlk2.Body.String())
	}
	var res2 map[string]any
	_ = json.Unmarshal(recBlk2.Body.Bytes(), &res2)
	if int(res2["steps_used"].(float64)) != 11 || res2["stopped_reason"] != "MAX_STEPS_REACHED" {
		t.Fatalf("expected 11 steps on blk_2, got %+v", res2)
	}

	// 3. Running turn on blk_1 (no override) falls back to instance max_steps_per_turn=3.
	reqBlk1 := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/instances/inst_drafter_01/run-turn", strings.NewReader(`{"block_id":"blk_1"}`))
	recBlk1 := httptest.NewRecorder()
	h.ServeHTTP(recBlk1, reqBlk1)
	if recBlk1.Code != http.StatusOK {
		t.Fatalf("expected 200 run-turn blk_1, got %d: %s", recBlk1.Code, recBlk1.Body.String())
	}
	var res1 map[string]any
	_ = json.Unmarshal(recBlk1.Body.Bytes(), &res1)
	if int(res1["steps_used"].(float64)) != 3 || res1["stopped_reason"] != "MAX_STEPS_REACHED" {
		t.Fatalf("expected 3 steps on blk_1, got %+v", res1)
	}
}

func TestHumanBlockDeleteAndGroupCommentMentions(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemStore()
	if _, err := st.EnsureDemoSeeded(ctx); err != nil {
		t.Fatalf("EnsureDemoSeeded error: %v", err)
	}

	mockClient := &http.Client{
		Transport: handlerRoundTripper{
			h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{
					"model":"mock-gemma",
					"choices":[{"index":0,"message":{"role":"assistant","content":"Acknowledged."},"finish_reason":"stop"}],
					"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}
				}`))
			}),
		},
	}
	reg, err := llm.ParseRegistry([]byte(`
default_model_id: mdl_local_gemma4
models:
  - id: mdl_local_gemma4
    name: Mock Gemma
    provider: openai_compatible
    model_name: mock-gemma
    base_url: http://mock-llm.local/v1
    capabilities:
      supports_tool_calling: true
      supports_system_message: true
`), mockClient)
	if err != nil {
		t.Fatalf("ParseRegistry error: %v", err)
	}

	srv := NewWithOptions(st, Options{Registry: reg})
	h := srv.Handler()

	// 1. Human comment directly on blk_2 tagging @all (group mention across both active instances).
	reqAll := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/blocks/blk_2/comment", strings.NewReader(`{"content":"Please review @all"}`))
	recAll := httptest.NewRecorder()
	h.ServeHTTP(recAll, reqAll)
	if recAll.Code != http.StatusCreated {
		t.Fatalf("expected 201 on group comment, got %d: %s", recAll.Code, recAll.Body.String())
	}
	var cmtResp struct {
		tools.Comment
		TriggeredInstances []string `json:"triggered_instances"`
	}
	_ = json.Unmarshal(recAll.Body.Bytes(), &cmtResp)
	if len(cmtResp.TriggeredInstances) != 2 {
		t.Fatalf("expected @all to trigger 2 active instances, got %+v", cmtResp.TriggeredInstances)
	}

	// 2. Explicit multi-target mention including role:reviewer_with_veto and inst_drafter_01.
	reqMulti := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/blocks/blk_2/comment", strings.NewReader(`{
		"content":"Checking role + explicit selection",
		"mentions":[
			{"target":"role:reviewer_with_veto","reason":"security check","expected_action":"REVIEW_OR_COMMENT"},
			{"target":"inst_drafter_01","reason":"draft check","expected_action":"REVIEW_OR_COMMENT"}
		]
	}`))
	recMulti := httptest.NewRecorder()
	h.ServeHTTP(recMulti, reqMulti)
	if recMulti.Code != http.StatusCreated {
		t.Fatalf("expected 201 on multi-target comment, got %d: %s", recMulti.Code, recMulti.Body.String())
	}
	var multiResp struct {
		TriggeredInstances []string `json:"triggered_instances"`
	}
	_ = json.Unmarshal(recMulti.Body.Bytes(), &multiResp)
	if len(multiResp.TriggeredInstances) != 2 {
		t.Fatalf("expected 2 triggered instances for multi-target mention, got %+v", multiResp.TriggeredInstances)
	}

	// Give background goroutines a moment to finish cleanly before deleting blk_2.
	time.Sleep(50 * time.Millisecond)

	// 3. Delete blk_2 via DELETE /api/v1/docs/doc_demo_01/blocks/blk_2.
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/v1/docs/doc_demo_01/blocks/blk_2", nil)
	recDel := httptest.NewRecorder()
	h.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting blk_2, got %d: %s", recDel.Code, recDel.Body.String())
	}
	// Second delete must return 404.
	reqDel2 := httptest.NewRequest(http.MethodDelete, "/api/v1/docs/doc_demo_01/blocks/blk_2", nil)
	recDel2 := httptest.NewRecorder()
	h.ServeHTTP(recDel2, reqDel2)
	if recDel2.Code != http.StatusNotFound {
		t.Fatalf("expected 404 deleting already-removed block, got %d", recDel2.Code)
	}
}

func TestCheckpointDoesNotLeakCompletedSummaryToNewBlock(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemStore()
	if _, err := st.EnsureDemoSeeded(ctx); err != nil {
		t.Fatalf("EnsureDemoSeeded error: %v", err)
	}

	// Simulate an earlier COMPLETED THINKING event on blk_2.
	_ = st.RecordUsage(ctx, "doc_demo_01", "inst_drafter_01", "blk_2", 1200, "THINKING", map[string]any{
		"stopped_reason": "COMPLETED",
		"final_message":  "OLD_BLOCK_DONE_DO_NOT_LEAK",
	})

	// Add a brand-new DRAFT block (blk_0003).
	newBlk, err := st.AddBlock(ctx, "doc_demo_01", store.BlockInput{
		Title:     "Peer Comparison",
		BlockType: "PARAGRAPH",
		Content:   "Compare against peer competitors.",
	})
	if err != nil {
		t.Fatalf("AddBlock failed: %v", err)
	}

	var capturedPrompt string
	mockClient := &http.Client{
		Transport: handlerRoundTripper{
			h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var reqBody struct {
					Messages []llm.Message `json:"messages"`
				}
				_ = json.NewDecoder(r.Body).Decode(&reqBody)
				for _, m := range reqBody.Messages {
					if m.Role == "user" {
						capturedPrompt += m.Content + "\n"
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{
					"model":"mock-gemma",
					"choices":[{"index":0,"message":{"role":"assistant","content":"Done."},"finish_reason":"stop"}],
					"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}
				}`))
			}),
		},
	}
	reg, err := llm.ParseRegistry([]byte(`
default_model_id: mdl_local_gemma4
models:
  - id: mdl_local_gemma4
    name: Mock Gemma
    provider: openai_compatible
    model_name: mock-gemma
    base_url: http://mock-llm.local/v1
    capabilities:
      supports_tool_calling: true
      supports_system_message: true
`), mockClient)
	if err != nil {
		t.Fatalf("ParseRegistry error: %v", err)
	}

	srv := NewWithOptions(st, Options{Registry: reg})
	h := srv.Handler()

	reqTurn := httptest.NewRequest(http.MethodPost, "/api/v1/docs/doc_demo_01/instances/inst_drafter_01/run-turn", strings.NewReader(`{"block_id":"`+newBlk.ID+`"}`))
	recTurn := httptest.NewRecorder()
	h.ServeHTTP(recTurn, reqTurn)
	if recTurn.Code != http.StatusOK {
		t.Fatalf("expected 200 running turn on new block, got %d: %s", recTurn.Code, recTurn.Body.String())
	}

	if strings.Contains(capturedPrompt, "OLD_BLOCK_DONE_DO_NOT_LEAK") {
		t.Fatalf("unexpected leaked COMPLETED summary from blk_2 into new block prompt: %s", capturedPrompt)
	}
	if !strings.Contains(capturedPrompt, `propose_edit(block_id="`+newBlk.ID+`"`) {
		t.Fatalf("expected prompt to direct propose_edit at %s, got: %s", newBlk.ID, capturedPrompt)
	}
}
