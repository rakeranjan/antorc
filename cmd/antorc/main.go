package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/rakeranjan/antorc/internal/agent"
	"github.com/rakeranjan/antorc/internal/llm"
	"github.com/rakeranjan/antorc/internal/server"
	"github.com/rakeranjan/antorc/internal/store"
	"github.com/rakeranjan/antorc/internal/tools"
	"gopkg.in/yaml.v3"
)

const (
	defaultModelsPath = "configs/models.yaml"
	defaultAgentsDir  = "configs/agents"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		printUsage()
		return nil
	}

	switch args[0] {
	case "help", "-h", "--help":
		printUsage()
		return nil
	case "models":
		return runModels(args[1:])
	case "ant":
		return runAnt(args[1:])
	case "run":
		return runSingleAgent(args[1:])
	case "demo":
		return runDemo(args[1:])
	case "serve":
		return runServe(args[1:])
	default:
		printUsage()
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func printUsage() {
	fmt.Println(`antorc — Artifact-Centric Multi-Agent Orchestrator (Phase 1 BYO-LLM Core)

Usage:
  antorc models list [--models configs/models.yaml]
  antorc ant list [--agents-dir configs/agents]
  antorc ant create "<description>" [--model mdl_id] [--models configs/models.yaml] [--agents-dir configs/agents] [--yes]
  antorc run --agent <name> --task "<prompt>" [--model mdl_id] [--max-steps 5] [--json]
  antorc demo [--drafter drafter] [--reviewer sec-reviewer] [--model mdl_id] [--server http://localhost:8090] [--json]
  antorc serve [--addr :8090] [--dsn postgres://antorc:antorc@localhost:5431/antorc?sslmode=disable] [--in-memory] [--seed]`)
}

func runModels(args []string) error {
	if len(args) == 0 || args[0] != "list" {
		return errors.New("usage: antorc models list [--models configs/models.yaml]")
	}
	fs := flag.NewFlagSet("models list", flag.ContinueOnError)
	modelsPath := fs.String("models", defaultModelsPath, "path to models.yaml")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	reg, err := llm.LoadRegistry(*modelsPath, nil)
	if err != nil {
		return err
	}

	fmt.Printf("Default model: %s\n\n", reg.DefaultID())
	fmt.Printf("%-18s %-22s %-16s %-7s %-10s %s\n", "ID", "NAME", "MODEL", "TOOLS", "JSON_MODE", "BASE_URL")
	for _, m := range reg.List() {
		fmt.Printf("%-18s %-22s %-16s %-7t %-10t %s\n",
			m.ID, m.Name, m.ModelName,
			m.Capabilities.SupportsToolCalling,
			m.Capabilities.SupportsStructuredOutput,
			m.BaseURL,
		)
	}
	return nil
}

func runAnt(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: antorc ant <list|create> ...")
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("ant list", flag.ContinueOnError)
		agentsDir := fs.String("agents-dir", defaultAgentsDir, "path to agent templates directory")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		templates, err := agent.ListTemplates(*agentsDir)
		if err != nil {
			return err
		}
		if len(templates) == 0 {
			fmt.Printf("No agent templates found in %s\n", *agentsDir)
			return nil
		}
		fmt.Printf("%-24s %-20s %-18s %s\n", "NAME", "ROLE", "MODEL", "TAGS")
		for _, t := range templates {
			fmt.Printf("%-24s %-20s %-18s %s\n", t.Name, t.Role, t.DefaultModelConfigID, strings.Join(t.ExpertiseTags, ","))
		}
		return nil

	case "create":
		fs := flag.NewFlagSet("ant create", flag.ContinueOnError)
		modelsPath := fs.String("models", defaultModelsPath, "path to models.yaml")
		agentsDir := fs.String("agents-dir", defaultAgentsDir, "path to agent templates directory")
		modelID := fs.String("model", "", "model_config_id to use for generation and default binding")
		yes := fs.Bool("yes", false, "save without interactive [y/N] confirmation")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
		if prompt == "" {
			return errors.New(`usage: antorc ant create "<plain-English description>" [--model mdl_id] [--yes]`)
		}

		reg, err := llm.LoadRegistry(*modelsPath, nil)
		if err != nil {
			return err
		}
		provider, err := reg.Get(*modelID)
		if err != nil {
			return err
		}

		gen := agent.NewGenerator(provider)
		tpl, usage, err := gen.Generate(context.Background(), prompt, provider.ModelInfo().ID)
		if err != nil {
			return err
		}

		yamlBytes, err := yaml.Marshal(tpl)
		if err != nil {
			return err
		}
		fmt.Printf("Generated AntTemplate (tokens: %d prompt + %d completion, %dms):\n\n%s\n",
			usage.PromptTokens, usage.CompletionTokens, usage.LatencyMs, string(yamlBytes))

		if !*yes {
			fmt.Printf("Save template to %s/%s.yaml? [y/N]: ", *agentsDir, tpl.Name)
			reader := bufio.NewReader(os.Stdin)
			answer, _ := reader.ReadString('\n')
			answer = strings.ToLower(strings.TrimSpace(answer))
			if answer != "y" && answer != "yes" {
				fmt.Println("Discarded.")
				return nil
			}
		}

		outPath, err := agent.SaveTemplate(*agentsDir, tpl)
		if err != nil {
			return err
		}
		fmt.Printf("Saved %s\n", outPath)
		return nil

	default:
		return fmt.Errorf("unknown ant subcommand %q (expected list or create)", args[0])
	}
}

func runSingleAgent(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	modelsPath := fs.String("models", defaultModelsPath, "path to models.yaml")
	agentsDir := fs.String("agents-dir", defaultAgentsDir, "path to agent templates directory")
	agentName := fs.String("agent", "", "agent template name")
	task := fs.String("task", "", "task prompt for the agent turn")
	modelID := fs.String("model", "", "override model_config_id")
	maxSteps := fs.Int("max-steps", 5, "max LLM steps per turn")
	tokenBudget := fs.Int("token-budget", 0, "optional token budget cap for this turn")
	asJSON := fs.Bool("json", false, "output structured JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*agentName) == "" || strings.TrimSpace(*task) == "" {
		return errors.New("usage: antorc run --agent <name> --task \"<prompt>\" [--model mdl_id] [--max-steps 5]")
	}

	reg, err := llm.LoadRegistry(*modelsPath, nil)
	if err != nil {
		return err
	}
	tpl, err := agent.LoadTemplateByName(*agentsDir, *agentName)
	if err != nil {
		return err
	}
	chosenModel := tpl.DefaultModelConfigID
	if *modelID != "" {
		chosenModel = *modelID
	}
	provider, err := reg.Get(chosenModel)
	if err != nil {
		return err
	}

	store := tools.SeedDemoDoc()
	runner := agent.NewRunner(provider, store)
	res, err := runner.RunTurn(context.Background(), tpl, agent.RunConfig{
		MaxStepsPerTurn: *maxSteps,
		TokenBudget:     *tokenBudget,
	}, *task)
	if err != nil {
		return err
	}

	if *asJSON {
		return printJSON(map[string]any{
			"result":   res,
			"snapshot": store.Snapshot(),
		})
	}
	printTurnSummary(res)
	return nil
}

func runDemo(args []string) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	modelsPath := fs.String("models", defaultModelsPath, "path to models.yaml")
	agentsDir := fs.String("agents-dir", defaultAgentsDir, "path to agent templates directory")
	drafterName := fs.String("drafter", "drafter", "drafter agent template name")
	reviewerName := fs.String("reviewer", "sec-reviewer", "reviewer agent template name")
	modelID := fs.String("model", "", "override model_config_id for both agents")
	serverURL := fs.String("server", "", "optional antorc serve base URL (e.g. http://localhost:8090) to collaborate live in UI/Postgres")
	drafterToken := fs.String("token-drafter", store.DemoDrafterToken, "Bearer token for drafter when --server is set")
	reviewerToken := fs.String("token-reviewer", store.DemoReviewerToken, "Bearer token for reviewer when --server is set")
	maxSteps := fs.Int("max-steps", 5, "max steps per agent turn")
	asJSON := fs.Bool("json", false, "output full structured JSON report")
	if err := fs.Parse(args); err != nil {
		return err
	}

	reg, err := llm.LoadRegistry(*modelsPath, nil)
	if err != nil {
		return err
	}
	drafterTpl, err := agent.LoadTemplateByName(*agentsDir, *drafterName)
	if err != nil {
		return err
	}
	reviewerTpl, err := agent.LoadTemplateByName(*agentsDir, *reviewerName)
	if err != nil {
		return err
	}

	drafterModel := drafterTpl.DefaultModelConfigID
	reviewerModel := reviewerTpl.DefaultModelConfigID
	if *modelID != "" {
		drafterModel = *modelID
		reviewerModel = *modelID
	}
	drafterProvider, err := reg.Get(drafterModel)
	if err != nil {
		return err
	}
	reviewerProvider, err := reg.Get(reviewerModel)
	if err != nil {
		return err
	}

	var localStore *tools.MockDocStore
	var drafterExec tools.Executor
	var reviewerExec tools.Executor
	if strings.TrimSpace(*serverURL) != "" {
		drafterExec = tools.NewHTTPExecutor(*serverURL, *drafterToken, nil)
		reviewerExec = tools.NewHTTPExecutor(*serverURL, *reviewerToken, nil)
	} else {
		localStore = tools.SeedDemoDoc()
		drafterExec = localStore
		reviewerExec = localStore
	}
	ctx := context.Background()

	drafterRunner := agent.NewRunner(drafterProvider, drafterExec)
	drafterTask := "Inspect the document outline and blocks. Improve blk_2 (Webhook Retry Loop Design) so it satisfies the LOCKED constraints in blk_1 (exponential backoff with jitter, async worker queue, idempotency keys). Record your rationale first, then propose_edit on blk_2."
	drafterRes, err := drafterRunner.RunTurn(ctx, drafterTpl, agent.RunConfig{
		InstanceID:      "inst_drafter_01",
		MaxStepsPerTurn: *maxSteps,
	}, drafterTask)
	if err != nil {
		return fmt.Errorf("drafter turn failed: %w", err)
	}

	reviewerRunner := agent.NewRunner(reviewerProvider, reviewerExec)
	reviewerTask := "Inspect the document outline, blk_1 constraints, blk_2 content, and recorded rationales for blk_2. Evaluate whether blk_2 is safe against duplicate side effects and thundering herds, add an inline comment, and cast a vote via vote_resolve."
	reviewerRes, err := reviewerRunner.RunTurn(ctx, reviewerTpl, agent.RunConfig{
		InstanceID:      "inst_sec_01",
		MaxStepsPerTurn: *maxSteps,
	}, reviewerTask)
	if err != nil {
		return fmt.Errorf("reviewer turn failed: %w", err)
	}

	totalUsage := drafterRes.Usage
	totalUsage.Add(reviewerRes.Usage)

	if *asJSON {
		out := map[string]any{
			"turns":       []agent.TurnResult{drafterRes, reviewerRes},
			"total_usage": totalUsage,
		}
		if localStore != nil {
			out["doc_state"] = localStore.Snapshot()
		}
		return printJSON(out)
	}

	printTurnSummary(drafterRes)
	fmt.Println()
	printTurnSummary(reviewerRes)
	fmt.Printf("\n=== Phase 1 Demo Totals ===\nTotal Tokens: %d (prompt=%d, completion=%d, thinking=%d) | Latency=%dms | EstCost=$%.6f\n",
		totalUsage.TotalTokens, totalUsage.PromptTokens, totalUsage.CompletionTokens, totalUsage.ThinkingTokens, totalUsage.LatencyMs, totalUsage.EstimatedCost)
	if localStore != nil {
		snap := localStore.Snapshot()
		for _, b := range snap.Blocks {
			fmt.Printf("- %s (%s): v%d [%s]\n", b.ID, b.Title, b.Version, b.Status)
		}
	}
	return nil
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", envOrDefault("PORT_ADDR", ":8090"), "HTTP listen address")
	dsn := fs.String("dsn", os.Getenv("DATABASE_URL"), "PostgreSQL connection string (defaults to local docker-compose postgres if not --in-memory)")
	inMemory := fs.Bool("in-memory", false, "run with in-memory OCC store instead of PostgreSQL")
	seed := fs.Bool("seed", true, "ensure demo document and dev tokens are seeded on startup")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var st store.Store
	if *inMemory {
		st = store.NewMemStore()
	} else {
		pgDSN := strings.TrimSpace(*dsn)
		if pgDSN == "" {
			pgDSN = "postgres://antorc:antorc@localhost:5431/antorc?sslmode=disable"
		}
		pg, err := store.NewPGStore(ctx, pgDSN)
		if err != nil {
			return fmt.Errorf("%w (start Postgres via `docker compose up -d` or pass `--in-memory`)", err)
		}
		st = pg
	}
	defer st.Close()

	if *seed {
		if _, err := st.EnsureDemoSeeded(ctx); err != nil {
			return fmt.Errorf("seed demo doc: %w", err)
		}
	}

	var opts server.Options
	opts.AgentsDir = defaultAgentsDir
	if reg, err := llm.LoadRegistry(defaultModelsPath, nil); err == nil {
		opts.Registry = reg
		_ = st.SyncModels(ctx, reg.List())
	}

	srv := server.NewWithOptions(st, opts)
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	displayHost := *addr
	if strings.HasPrefix(displayHost, ":") {
		displayHost = "localhost" + displayHost
	}
	fmt.Printf("AntOrc Phase 2 server listening on http://%s (store=%s)\n", displayHost, st.Mode())
	if *seed {
		fmt.Printf("Demo doc: doc_demo_01 | tokens: drafter=%s reviewer=%s\n", store.DemoDrafterToken, store.DemoReviewerToken)
	}

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutdownCtx)
	case err := <-errCh:
		return err
	}
}

func envOrDefault(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func printTurnSummary(res agent.TurnResult) {
	fmt.Printf("=== %s (%s | model=%s | %s in %d steps) ===\n",
		res.InstanceID, res.Role, res.ModelID, res.StoppedReason, res.StepsUsed)
	for _, tc := range res.ToolCalls {
		status := "ok"
		if !tc.Envelope.OK && tc.Envelope.Error != nil {
			status = "err:" + tc.Envelope.Error.Code
		}
		fmt.Printf("  [step %d] %s -> %s\n", tc.Step, tc.ToolName, status)
	}
	if res.FinalMessage != "" {
		fmt.Printf("Response: %s\n", res.FinalMessage)
	}
	fmt.Printf("Tokens: total=%d (prompt=%d, completion=%d, thinking=%d) | latency=%dms\n",
		res.Usage.TotalTokens, res.Usage.PromptTokens, res.Usage.CompletionTokens, res.Usage.ThinkingTokens, res.Usage.LatencyMs)
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
