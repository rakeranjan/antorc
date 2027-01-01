package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/rakeranjan/antorc/internal/llm"
	"github.com/rakeranjan/antorc/internal/tools"
	"github.com/rakeranjan/antorc/migrations"
)

// PGStore implements Store backed by PostgreSQL using 001_initial_schema.sql.
type PGStore struct {
	db *sql.DB
}

// NewPGStore opens a PostgreSQL connection pool, verifies connectivity, and
// applies the idempotent schema migration.
func NewPGStore(ctx context.Context, dsn string) (*PGStore, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	if _, err := db.ExecContext(ctx, migrations.InitialSchemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("apply initial schema migration: %w", err)
	}
	return &PGStore{db: db}, nil
}

func (s *PGStore) Mode() string { return "postgres" }
func (s *PGStore) Close() error { return s.db.Close() }

func randomID(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

func randomToken(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

// SyncModels upserts model_configs from configs/models.yaml so FK references succeed.
func (s *PGStore) SyncModels(ctx context.Context, models []llm.ModelConfig) error {
	for _, m := range models {
		capsJSON, _ := json.Marshal(m.Capabilities)
		priceJSON, _ := json.Marshal(m.PricingPer1M)
		var fallback any = nil
		if strings.TrimSpace(m.FallbackModelID) != "" {
			fallback = m.FallbackModelID
		}
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO model_configs (id, name, provider, model_name, base_url, api_key_ref, capabilities, pricing_per_1m, fallback_model_id, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (id) DO UPDATE SET
			  name = EXCLUDED.name,
			  provider = EXCLUDED.provider,
			  model_name = EXCLUDED.model_name,
			  base_url = EXCLUDED.base_url,
			  capabilities = EXCLUDED.capabilities,
			  pricing_per_1m = EXCLUDED.pricing_per_1m,
			  status = EXCLUDED.status
		`, m.ID, m.Name, m.Provider, m.ModelName, m.BaseURL, nullIfEmpty(m.APIKeyRef), capsJSON, priceJSON, fallback, defaultStr(m.Status, "ACTIVE"))
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *PGStore) ListAgents(ctx context.Context) ([]AgentCatalogItem, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, role, expertise_tags, description, capabilities,
		       COALESCE(default_model_config_id, ''), transport_mode,
		       COALESCE(push_endpoint_url, ''), COALESCE(push_auth_secret_ref, ''),
		       default_permissions, system_prompt, status, created_at
		FROM agents
		ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AgentCatalogItem
	for rows.Next() {
		var a AgentCatalogItem
		var tagsJSON, capsJSON, permsJSON []byte
		if err := rows.Scan(
			&a.ID, &a.Name, &a.Role, &tagsJSON, &a.Description, &capsJSON,
			&a.DefaultModelConfigID, &a.TransportMode,
			&a.PushEndpointURL, &a.PushAuthSecretRef,
			&permsJSON, &a.SystemPrompt, &a.Status, &a.CreatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(tagsJSON, &a.ExpertiseTags)
		_ = json.Unmarshal(capsJSON, &a.Capabilities)
		_ = json.Unmarshal(permsJSON, &a.DefaultPermissions)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PGStore) ListAllInstances(ctx context.Context) ([]InstanceView, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT ai.id, ai.agent_id, a.name, ai.model_config_id, ai.doc_id, d.title, ai.role, ai.review_mode, ai.token_cap, ai.tokens_used, ai.max_steps_per_turn, ai.block_max_steps, ai.status
		FROM agent_instances ai
		JOIN agents a ON a.id = ai.agent_id
		JOIN documents d ON d.id = ai.doc_id
		ORDER BY ai.created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []InstanceView
	for rows.Next() {
		var iv InstanceView
		var tokenCap sql.NullInt64
		var bStepsJSON []byte
		if err := rows.Scan(&iv.ID, &iv.AgentID, &iv.AgentName, &iv.ModelConfigID, &iv.DocID, &iv.DocTitle, &iv.Role, &iv.ReviewMode, &tokenCap, &iv.TokensUsed, &iv.MaxStepsPerTurn, &bStepsJSON, &iv.Status); err != nil {
			return nil, err
		}
		if tokenCap.Valid {
			v := int(tokenCap.Int64)
			iv.TokenCap = &v
		}
		if iv.MaxStepsPerTurn <= 0 {
			iv.MaxStepsPerTurn = 8
		}
		_ = json.Unmarshal(bStepsJSON, &iv.BlockMaxSteps)
		if iv.ID == "inst_drafter_01" {
			iv.DevTokenHint = DemoDrafterToken
		} else if iv.ID == "inst_sec_01" {
			iv.DevTokenHint = DemoReviewerToken
		}
		out = append(out, iv)
	}
	return out, rows.Err()
}

func (s *PGStore) GetAgentsOverview(ctx context.Context) (AgentsOverviewResult, error) {
	agents, err := s.ListAgents(ctx)
	if err != nil {
		return AgentsOverviewResult{}, err
	}
	instances, err := s.ListAllInstances(ctx)
	if err != nil {
		return AgentsOverviewResult{}, err
	}

	blockTitles := make(map[string]string)
	if bRows, bErr := s.db.QueryContext(ctx, `SELECT id, title FROM blocks`); bErr == nil {
		for bRows.Next() {
			var id, title string
			if bRows.Scan(&id, &title) == nil {
				blockTitles[id] = title
			}
		}
		bRows.Close()
	}

	ratLookup := make(map[string]tools.Rationale)
	ratByInst := make(map[string][]tools.Rationale)
	if rRows, rErr := s.db.QueryContext(ctx, `
		SELECT id, block_id, instance_id, claim, reasoning, evidence, alternatives_rejected, confidence, created_at
		FROM thought_rationales
		ORDER BY created_at DESC
	`); rErr == nil {
		for rRows.Next() {
			var r tools.Rationale
			var evJSON, altJSON []byte
			if rRows.Scan(&r.ID, &r.BlockID, &r.InstanceID, &r.Claim, &r.Reasoning, &evJSON, &altJSON, &r.Confidence, &r.CreatedAt) == nil {
				_ = json.Unmarshal(evJSON, &r.Evidence)
				_ = json.Unmarshal(altJSON, &r.AlternativesRejected)
				ratLookup[r.ID] = r
				ratByInst[r.InstanceID] = append(ratByInst[r.InstanceID], r)
			}
		}
		rRows.Close()
	}

	changesByInst := make(map[string][]InstanceChangeRecord)
	thinkingByInst := make(map[string][]ThinkingTraceRecord)
	if eRows, eErr := s.db.QueryContext(ctx, `
		SELECT id, doc_id, COALESCE(block_id, ''), COALESCE(instance_id, ''), event_type, base_version, payload, tokens_used, archived, created_at
		FROM events
		WHERE instance_id IS NOT NULL
		ORDER BY id DESC
		LIMIT 500
	`); eErr == nil {
		for eRows.Next() {
			var ev EventRecord
			var baseVer sql.NullInt64
			if eRows.Scan(&ev.ID, &ev.DocID, &ev.BlockID, &ev.InstanceID, &ev.EventType, &baseVer, &ev.Payload, &ev.TokensUsed, &ev.Archived, &ev.CreatedAt) == nil {
				if baseVer.Valid {
					v := int(baseVer.Int64)
					ev.BaseVersion = &v
				}
				bt := blockTitles[ev.BlockID]
				switch ev.EventType {
				case "THINKING":
					thinkingByInst[ev.InstanceID] = append(thinkingByInst[ev.InstanceID], buildThinkingTraceRecord(ev, bt))
				case "EDIT", "COMMENT", "VOTE", "CONFLICT", "HUMAN_OVERRIDE", "DECISION_SUMMARY_UPDATED", "WEB_SEARCH", "WEB_FETCH":
					changesByInst[ev.InstanceID] = append(changesByInst[ev.InstanceID], buildInstanceChangeRecord(ev, bt, ratLookup))
				}
			}
		}
		eRows.Close()
	}

	views := make([]InstanceActivityView, 0, len(instances))
	for _, iv := range instances {
		mem, _ := s.ReadMemory(ctx, iv.DocID, iv.ID, "", "")
		changes := changesByInst[iv.ID]
		if changes == nil {
			changes = []InstanceChangeRecord{}
		}
		rats := ratByInst[iv.ID]
		if rats == nil {
			rats = []tools.Rationale{}
		}
		thinks := thinkingByInst[iv.ID]
		if thinks == nil {
			thinks = []ThinkingTraceRecord{}
		}
		if mem == nil {
			mem = []MemoryEntry{}
		}
		views = append(views, InstanceActivityView{
			Instance:      iv,
			Changes:       changes,
			Rationales:    rats,
			Thinking:      thinks,
			WorkingMemory: mem,
		})
	}

	return AgentsOverviewResult{
		Agents:    agents,
		Instances: views,
	}, nil
}

func (s *PGStore) UpsertAgent(ctx context.Context, item AgentCatalogItem) (AgentCatalogItem, error) {
	if strings.TrimSpace(item.Name) == "" || strings.TrimSpace(item.Role) == "" {
		return AgentCatalogItem{}, errors.New("agent name and role are required")
	}
	if item.ID == "" {
		_ = s.db.QueryRowContext(ctx, `SELECT id FROM agents WHERE name = $1 LIMIT 1`, item.Name).Scan(&item.ID)
		if item.ID == "" {
			item.ID = "agt_" + strings.ReplaceAll(item.Name, "-", "_")
		}
	}
	if item.TransportMode == "" {
		item.TransportMode = "PULL_MCP"
	}
	if item.Status == "" {
		item.Status = "ACTIVE"
	}
	tagsJSON, _ := json.Marshal(item.ExpertiseTags)
	capsJSON, _ := json.Marshal(item.Capabilities)
	permsJSON, _ := json.Marshal(item.DefaultPermissions)

	var modelArg any = nullIfEmpty(item.DefaultModelConfigID)
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO agents (id, name, role, expertise_tags, description, capabilities, default_model_config_id, transport_mode, push_endpoint_url, push_auth_secret_ref, default_permissions, system_prompt, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT (id) DO UPDATE SET
		  name = EXCLUDED.name,
		  role = EXCLUDED.role,
		  expertise_tags = EXCLUDED.expertise_tags,
		  description = EXCLUDED.description,
		  capabilities = EXCLUDED.capabilities,
		  default_model_config_id = EXCLUDED.default_model_config_id,
		  transport_mode = EXCLUDED.transport_mode,
		  push_endpoint_url = EXCLUDED.push_endpoint_url,
		  push_auth_secret_ref = EXCLUDED.push_auth_secret_ref,
		  default_permissions = EXCLUDED.default_permissions,
		  system_prompt = EXCLUDED.system_prompt,
		  status = EXCLUDED.status
		RETURNING created_at
	`, item.ID, item.Name, item.Role, tagsJSON, item.Description, capsJSON, modelArg, item.TransportMode,
		nullIfEmpty(item.PushEndpointURL), nullIfEmpty(item.PushAuthSecretRef), permsJSON, item.SystemPrompt, item.Status).Scan(&item.CreatedAt)
	return item, err
}

func (s *PGStore) OnboardInstance(ctx context.Context, docID string, in OnboardInstanceInput) (OnboardedInstanceResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return OnboardedInstanceResult{}, err
	}
	defer tx.Rollback()

	var agtID, agtName, agtRole, defaultModel string
	err = tx.QueryRowContext(ctx, `
		SELECT id, name, role, COALESCE(default_model_config_id, '')
		FROM agents WHERE id = $1 OR name = $1 LIMIT 1
	`, in.AgentID).Scan(&agtID, &agtName, &agtRole, &defaultModel)
	if err != nil {
		return OnboardedInstanceResult{}, fmt.Errorf("agent %q not found: %w", in.AgentID, err)
	}

	modelID := strings.TrimSpace(in.ModelConfigID)
	if modelID == "" {
		modelID = defaultModel
	}
	role := strings.TrimSpace(in.Role)
	if role == "" {
		role = agtRole
	}
	reviewMode := strings.ToUpper(strings.TrimSpace(in.ReviewMode))
	if reviewMode != "BLIND" {
		reviewMode = "INFORMED"
	}

	instID := randomID("inst")
	rawTok := randomToken("ant_tok")
	var capArg any = nil
	if in.TokenCap != nil {
		capArg = *in.TokenCap
	}
	maxSteps := 8
	if in.MaxStepsPerTurn != nil && *in.MaxStepsPerTurn > 0 {
		maxSteps = min(*in.MaxStepsPerTurn, 50)
	}

	var prevRevokedID string
	_ = tx.QueryRowContext(ctx, `
		SELECT id FROM agent_instances
		WHERE doc_id = $1 AND agent_id = $2 AND status = 'REVOKED'
		ORDER BY created_at DESC LIMIT 1
	`, docID, agtID).Scan(&prevRevokedID)

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO agent_instances (id, agent_id, model_config_id, doc_id, onboarded_by_human, role, token_cap, max_steps_per_turn, review_mode, status, api_token_hash)
		VALUES ($1, $2, $3, $4, true, $5, $6, $7, $8, 'ACTIVE', $9)
	`, instID, agtID, modelID, docID, role, capArg, maxSteps, reviewMode, HashToken(rawTok)); err != nil {
		return OnboardedInstanceResult{}, err
	}

	if prevRevokedID != "" {
		// Preserve checkpoint across revoke -> re-onboard: carry read cursors & working memory forward.
		_, _ = tx.ExecContext(ctx, `
			INSERT INTO agent_read_cursors (instance_id, block_id, last_seen_version, last_read_at)
			SELECT $1, block_id, last_seen_version, last_read_at
			FROM agent_read_cursors WHERE instance_id = $2
			ON CONFLICT (instance_id, block_id) DO NOTHING
		`, instID, prevRevokedID)
		_, _ = tx.ExecContext(ctx, `
			INSERT INTO agent_working_memory (instance_id, doc_id, mem_key, block_id, value, block_version_at_write, updated_at)
			SELECT $1, doc_id, mem_key, block_id, value, block_version_at_write, updated_at
			FROM agent_working_memory WHERE instance_id = $2
			ON CONFLICT (instance_id, mem_key) DO NOTHING
		`, instID, prevRevokedID)
	}

	evMap := map[string]any{
		"agent_name":      agtName,
		"role":            role,
		"model_config_id": modelID,
		"review_mode":     reviewMode,
	}
	if prevRevokedID != "" {
		evMap["resumed_from_instance_id"] = prevRevokedID
	}
	evPayload, _ := json.Marshal(evMap)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO events (doc_id, instance_id, event_type, payload)
		VALUES ($1, $2, 'INSTANCE_ONBOARDED', $3)
	`, docID, instID, evPayload); err != nil {
		return OnboardedInstanceResult{}, err
	}

	if err := tx.Commit(); err != nil {
		return OnboardedInstanceResult{}, err
	}

	return OnboardedInstanceResult{
		Instance: InstanceView{
			ID:                instID,
			AgentID:           agtID,
			AgentName:         agtName,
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

func (s *PGStore) UpdateInstanceStatus(ctx context.Context, docID, instanceID, status string) (InstanceView, error) {
	status = strings.ToUpper(strings.TrimSpace(status))
	if !slices.Contains([]string{"ACTIVE", "PAUSED", "PAUSED_AWAITING_BUDGET", "REVOKED"}, status) {
		return InstanceView{}, fmt.Errorf("invalid instance status %q", status)
	}
	var iv InstanceView
	var tokenCap sql.NullInt64
	var bStepsJSON []byte
	err := s.db.QueryRowContext(ctx, `
		UPDATE agent_instances ai SET status = $1
		FROM agents a
		WHERE ai.id = $2 AND ai.doc_id = $3 AND a.id = ai.agent_id
		RETURNING ai.id, ai.agent_id, a.name, ai.model_config_id, ai.doc_id, ai.role, ai.review_mode, ai.token_cap, ai.tokens_used, ai.max_steps_per_turn, ai.block_max_steps, ai.status
	`, status, instanceID, docID).Scan(
		&iv.ID, &iv.AgentID, &iv.AgentName, &iv.ModelConfigID, &iv.DocID, &iv.Role, &iv.ReviewMode, &tokenCap, &iv.TokensUsed, &iv.MaxStepsPerTurn, &bStepsJSON, &iv.Status,
	)
	if err != nil {
		return InstanceView{}, err
	}
	if tokenCap.Valid {
		v := int(tokenCap.Int64)
		iv.TokenCap = &v
	}
	_ = json.Unmarshal(bStepsJSON, &iv.BlockMaxSteps)
	payload, _ := json.Marshal(map[string]any{"status": status})
	_, _ = s.db.ExecContext(ctx, `INSERT INTO events (doc_id, instance_id, event_type, payload) VALUES ($1, $2, 'INSTANCE_STATUS_CHANGED', $3)`, docID, instanceID, payload)
	return iv, nil
}

func (s *PGStore) UpdateInstanceTokenCap(ctx context.Context, docID, instanceID string, tokenCap *int) (InstanceView, error) {
	if tokenCap != nil && *tokenCap <= 0 {
		return InstanceView{}, errors.New("token_cap must be positive when provided")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return InstanceView{}, err
	}
	defer tx.Rollback()

	var curUsed int
	var curStatus string
	err = tx.QueryRowContext(ctx, `SELECT tokens_used, status FROM agent_instances WHERE id = $1 AND doc_id = $2 FOR UPDATE`, instanceID, docID).Scan(&curUsed, &curStatus)
	if err != nil {
		return InstanceView{}, err
	}
	if tokenCap != nil && *tokenCap < curUsed {
		return InstanceView{}, fmt.Errorf("token_cap (%d) cannot be less than tokens already used (%d)", *tokenCap, curUsed)
	}
	nextStatus := curStatus
	if curStatus == "PAUSED_AWAITING_BUDGET" && (tokenCap == nil || *tokenCap > curUsed) {
		nextStatus = "ACTIVE"
	}
	var capArg any = nil
	if tokenCap != nil {
		capArg = *tokenCap
	}
	var iv InstanceView
	var outCap sql.NullInt64
	var bStepsJSON []byte
	err = tx.QueryRowContext(ctx, `
		UPDATE agent_instances ai SET token_cap = $1, status = $2
		FROM agents a
		WHERE ai.id = $3 AND ai.doc_id = $4 AND a.id = ai.agent_id
		RETURNING ai.id, ai.agent_id, a.name, ai.model_config_id, ai.doc_id, ai.role, ai.review_mode, ai.token_cap, ai.tokens_used, ai.max_steps_per_turn, ai.block_max_steps, ai.status
	`, capArg, nextStatus, instanceID, docID).Scan(
		&iv.ID, &iv.AgentID, &iv.AgentName, &iv.ModelConfigID, &iv.DocID, &iv.Role, &iv.ReviewMode, &outCap, &iv.TokensUsed, &iv.MaxStepsPerTurn, &bStepsJSON, &iv.Status,
	)
	if err != nil {
		return InstanceView{}, err
	}
	if outCap.Valid {
		v := int(outCap.Int64)
		iv.TokenCap = &v
	}
	_ = json.Unmarshal(bStepsJSON, &iv.BlockMaxSteps)
	payload, _ := json.Marshal(map[string]any{"actor": "human_owner", "token_cap": tokenCap, "status": iv.Status})
	if _, err := tx.ExecContext(ctx, `INSERT INTO events (doc_id, instance_id, event_type, payload) VALUES ($1, $2, 'INSTANCE_CAP_UPDATED', $3)`, docID, instanceID, payload); err != nil {
		return InstanceView{}, err
	}
	if err := tx.Commit(); err != nil {
		return InstanceView{}, err
	}
	return iv, nil
}

func (s *PGStore) UpdateInstanceMaxSteps(ctx context.Context, docID, instanceID string, maxSteps *int, blockID string, blockMaxSteps *int) (InstanceView, error) {
	if maxSteps != nil && (*maxSteps < 1 || *maxSteps > 50) {
		return InstanceView{}, errors.New("max_steps_per_turn must be between 1 and 50")
	}
	if blockMaxSteps != nil && *blockMaxSteps > 50 {
		return InstanceView{}, errors.New("block_max_steps cannot exceed 50")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return InstanceView{}, err
	}
	defer tx.Rollback()

	var curSteps int
	var curBStepsJSON []byte
	if err := tx.QueryRowContext(ctx, `
		SELECT max_steps_per_turn, block_max_steps
		FROM agent_instances WHERE id = $1 AND doc_id = $2 FOR UPDATE
	`, instanceID, docID).Scan(&curSteps, &curBStepsJSON); err != nil {
		return InstanceView{}, err
	}
	if maxSteps != nil {
		curSteps = *maxSteps
	}
	bSteps := make(map[string]int)
	_ = json.Unmarshal(curBStepsJSON, &bSteps)
	blockID = strings.TrimSpace(blockID)
	if blockID != "" && blockMaxSteps != nil {
		if *blockMaxSteps <= 0 {
			delete(bSteps, blockID)
		} else {
			bSteps[blockID] = *blockMaxSteps
		}
	}
	newBStepsJSON, _ := json.Marshal(bSteps)

	var iv InstanceView
	var tokenCap sql.NullInt64
	var outBSteps []byte
	err = tx.QueryRowContext(ctx, `
		UPDATE agent_instances ai SET max_steps_per_turn = $1, block_max_steps = $2
		FROM agents a
		WHERE ai.id = $3 AND ai.doc_id = $4 AND a.id = ai.agent_id
		RETURNING ai.id, ai.agent_id, a.name, ai.model_config_id, ai.doc_id, ai.role, ai.review_mode, ai.token_cap, ai.tokens_used, ai.max_steps_per_turn, ai.block_max_steps, ai.status
	`, curSteps, newBStepsJSON, instanceID, docID).Scan(
		&iv.ID, &iv.AgentID, &iv.AgentName, &iv.ModelConfigID, &iv.DocID, &iv.Role, &iv.ReviewMode, &tokenCap, &iv.TokensUsed, &iv.MaxStepsPerTurn, &outBSteps, &iv.Status,
	)
	if err != nil {
		return InstanceView{}, err
	}
	if tokenCap.Valid {
		v := int(tokenCap.Int64)
		iv.TokenCap = &v
	}
	_ = json.Unmarshal(outBSteps, &iv.BlockMaxSteps)

	payload, _ := json.Marshal(map[string]any{
		"actor":              "human_owner",
		"max_steps_per_turn": iv.MaxStepsPerTurn,
		"block_max_steps":    iv.BlockMaxSteps,
	})
	if _, err := tx.ExecContext(ctx, `INSERT INTO events (doc_id, block_id, instance_id, event_type, payload) VALUES ($1, $2, $3, 'INSTANCE_STEPS_UPDATED', $4)`, docID, nullIfEmpty(blockID), instanceID, payload); err != nil {
		return InstanceView{}, err
	}
	if err := tx.Commit(); err != nil {
		return InstanceView{}, err
	}
	return iv, nil
}

func (s *PGStore) SpawnSecondOpinion(ctx context.Context, docID, blockID, baseInstanceID, modelConfigID string) (OnboardedInstanceResult, error) {
	var agentID, role string
	err := s.db.QueryRowContext(ctx, `
		SELECT agent_id, role FROM agent_instances WHERE id = $1 AND doc_id = $2
	`, baseInstanceID, docID).Scan(&agentID, &role)
	if err != nil {
		return OnboardedInstanceResult{}, fmt.Errorf("base instance %q not found: %w", baseInstanceID, err)
	}
	res, err := s.OnboardInstance(ctx, docID, OnboardInstanceInput{
		AgentID:       agentID,
		ModelConfigID: modelConfigID,
		Role:          role,
		ReviewMode:    "BLIND",
	})
	if err != nil {
		return res, err
	}
	_, _ = s.db.ExecContext(ctx, `
		INSERT INTO agent_mentions (id, delivery_id, doc_id, block_id, from_instance_id, to_instance_id, thread_id, reason, expected_action, status, hop_count)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'SECOND_OPINION', 'PENDING', 1)
	`, randomID("mnt"), randomID("dlv"), docID, blockID, baseInstanceID, res.Instance.ID, "thr_"+blockID+"_second_opinion",
		fmt.Sprintf("Blind second-opinion review on %s using model %s", blockID, res.Instance.ModelConfigID))
	return res, nil
}

// ResolveAuth derives (doc_id, instance_id, role, permissions) strictly from api_token_hash.
func (s *PGStore) ResolveAuth(ctx context.Context, rawToken string) (AuthPrincipal, error) {
	hash := HashToken(rawToken)
	const q = `
		SELECT ai.id, ai.agent_id, a.name, ai.doc_id, ai.role, a.default_permissions, ai.status, ai.review_mode, ai.token_cap, ai.tokens_used
		FROM agent_instances ai
		JOIN agents a ON a.id = ai.agent_id
		WHERE ai.api_token_hash = $1
	`
	var p AuthPrincipal
	var permsJSON []byte
	var tokenCap sql.NullInt64
	err := s.db.QueryRowContext(ctx, q, hash).Scan(
		&p.InstanceID, &p.AgentID, &p.AgentName, &p.DocID, &p.Role, &permsJSON, &p.Status, &p.ReviewMode, &tokenCap, &p.TokensUsed,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return AuthPrincipal{}, errors.New("invalid or unknown API token")
	}
	if err != nil {
		return AuthPrincipal{}, fmt.Errorf("resolve auth: %w", err)
	}
	_ = json.Unmarshal(permsJSON, &p.Permissions)
	if tokenCap.Valid {
		v := int(tokenCap.Int64)
		p.TokenCap = &v
	}
	if p.Status != "ACTIVE" {
		return AuthPrincipal{}, fmt.Errorf("agent instance %q has status %s", p.InstanceID, p.Status)
	}
	return p, nil
}

func (s *PGStore) ListDocuments(ctx context.Context) ([]Document, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, title, goal, token_budget_total, token_budget_used, status, created_at, updated_at
		FROM documents ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var docs []Document
	for rows.Next() {
		var d Document
		if err := rows.Scan(&d.ID, &d.Title, &d.Goal, &d.TokenBudgetTotal, &d.TokenBudgetUsed, &d.Status, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, err
		}
		docs = append(docs, d)
	}
	return docs, rows.Err()
}

func (s *PGStore) GetDocsOverview(ctx context.Context) (DocsOverviewResult, error) {
	docs, err := s.ListDocuments(ctx)
	if err != nil {
		return DocsOverviewResult{}, err
	}
	instances, err := s.ListAllInstances(ctx)
	if err != nil {
		return DocsOverviewResult{}, err
	}

	instByDoc := make(map[string][]InstanceView)
	agentByInst := make(map[string]string, len(instances))
	for _, iv := range instances {
		instByDoc[iv.DocID] = append(instByDoc[iv.DocID], iv)
		agentByInst[iv.ID] = iv.AgentName
	}

	blocksByDoc := make(map[string][]DocBlockSummary)
	bRows, err := s.db.QueryContext(ctx, `
		SELECT b.doc_id, b.id, b.order_index, b.title, b.block_type, b.version, b.status, b.is_constraint,
		       COALESCE(b.last_author_instance_id, ''),
		       COALESCE((SELECT COUNT(*) FROM comments c WHERE c.block_id = b.id AND NOT c.resolved AND NOT c.archived), 0),
		       b.updated_at
		FROM blocks b
		ORDER BY b.doc_id, b.order_index ASC, b.created_at ASC
	`)
	if err != nil {
		return DocsOverviewResult{}, err
	}
	for bRows.Next() {
		var docID string
		var bs DocBlockSummary
		if scanErr := bRows.Scan(&docID, &bs.ID, &bs.OrderIndex, &bs.Title, &bs.BlockType, &bs.Version, &bs.Status, &bs.IsConstraint, &bs.LastAuthorInstID, &bs.UnresolvedComments, &bs.UpdatedAt); scanErr == nil {
			blocksByDoc[docID] = append(blocksByDoc[docID], bs)
		}
	}
	bRows.Close()

	pendingTokenReqs := make(map[string]int)
	if rows, qErr := s.db.QueryContext(ctx, `SELECT doc_id, COUNT(*) FROM token_requests WHERE status = 'PENDING' GROUP BY doc_id`); qErr == nil {
		for rows.Next() {
			var docID string
			var cnt int
			if rows.Scan(&docID, &cnt) == nil {
				pendingTokenReqs[docID] = cnt
			}
		}
		rows.Close()
	}

	pendingStewards := make(map[string]int)
	if rows, qErr := s.db.QueryContext(ctx, `SELECT doc_id, COUNT(*) FROM steward_compactions WHERE status = 'PENDING' GROUP BY doc_id`); qErr == nil {
		for rows.Next() {
			var docID string
			var cnt int
			if rows.Scan(&docID, &cnt) == nil {
				pendingStewards[docID] = cnt
			}
		}
		rows.Close()
	}

	pendingMentions := make(map[string]int)
	if rows, qErr := s.db.QueryContext(ctx, `SELECT doc_id, COUNT(*) FROM agent_mentions WHERE status IN ('PENDING', 'DELIVERED', 'CLAIMED') GROUP BY doc_id`); qErr == nil {
		for rows.Next() {
			var docID string
			var cnt int
			if rows.Scan(&docID, &cnt) == nil {
				pendingMentions[docID] = cnt
			}
		}
		rows.Close()
	}

	totalEvents := make(map[string]int)
	totalEdits := make(map[string]int)
	if rows, qErr := s.db.QueryContext(ctx, `
		SELECT doc_id, COUNT(*), COUNT(*) FILTER (WHERE event_type IN ('EDIT', 'HUMAN_OVERRIDE'))
		FROM events
		GROUP BY doc_id
	`); qErr == nil {
		for rows.Next() {
			var docID string
			var evCnt, edCnt int
			if rows.Scan(&docID, &evCnt, &edCnt) == nil {
				totalEvents[docID] = evCnt
				totalEdits[docID] = edCnt
			}
		}
		rows.Close()
	}

	recentByDoc := make(map[string][]DocRecentEvent)
	if rows, qErr := s.db.QueryContext(ctx, `
		WITH ranked AS (
			SELECT e.id, e.doc_id, COALESCE(e.block_id, '') AS block_id, COALESCE(b.title, '') AS block_title,
			       COALESCE(e.instance_id, '') AS instance_id, e.event_type, e.payload, e.created_at,
			       ROW_NUMBER() OVER (PARTITION BY e.doc_id ORDER BY e.id DESC) AS rn
			FROM events e
			LEFT JOIN blocks b ON b.id = e.block_id
		)
		SELECT id, doc_id, block_id, block_title, instance_id, event_type, payload, created_at
		FROM ranked
		WHERE rn <= 4
		ORDER BY doc_id, id DESC
	`); qErr == nil {
		for rows.Next() {
			var ev EventRecord
			var blockTitle string
			if rows.Scan(&ev.ID, &ev.DocID, &ev.BlockID, &blockTitle, &ev.InstanceID, &ev.EventType, &ev.Payload, &ev.CreatedAt) == nil {
				recentByDoc[ev.DocID] = append(recentByDoc[ev.DocID], buildDocRecentEvent(ev, blockTitle, agentByInst[ev.InstanceID]))
			}
		}
		rows.Close()
	}

	items := make([]DocOverviewItem, 0, len(docs))
	for _, doc := range docs {
		blocks := blocksByDoc[doc.ID]
		if blocks == nil {
			blocks = []DocBlockSummary{}
		}
		insts := instByDoc[doc.ID]
		if insts == nil {
			insts = []InstanceView{}
		}
		recent := recentByDoc[doc.ID]
		if recent == nil {
			recent = []DocRecentEvent{}
		}

		progress := computeDocProgress(blocks)
		progress.PendingTokenRequests = pendingTokenReqs[doc.ID]
		progress.PendingStewardPreviews = pendingStewards[doc.ID]
		progress.PendingMentions = pendingMentions[doc.ID]
		progress.TotalEvents = totalEvents[doc.ID]
		progress.TotalEdits = totalEdits[doc.ID]

		lastAt := doc.UpdatedAt
		if len(recent) > 0 && recent[0].CreatedAt.After(lastAt) {
			lastAt = recent[0].CreatedAt
		}

		items = append(items, DocOverviewItem{
			Document:       doc,
			Progress:       progress,
			Blocks:         blocks,
			Instances:      insts,
			RecentEvents:   recent,
			LastActivityAt: &lastAt,
		})
	}

	return DocsOverviewResult{Docs: items}, nil
}

func (s *PGStore) CreateDocument(ctx context.Context, in CreateDocInput) (Document, error) {
	if strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Goal) == "" {
		return Document{}, errors.New("title and goal are required")
	}
	budget := in.TokenBudgetTotal
	if budget <= 0 {
		budget = 200000
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Document{}, err
	}
	defer tx.Rollback()

	docID := randomID("doc")
	var d Document
	err = tx.QueryRowContext(ctx, `
		INSERT INTO documents (id, title, goal, token_budget_total)
		VALUES ($1, $2, $3, $4)
		RETURNING id, title, goal, token_budget_total, token_budget_used, status, created_at, updated_at
	`, docID, strings.TrimSpace(in.Title), strings.TrimSpace(in.Goal), budget).Scan(
		&d.ID, &d.Title, &d.Goal, &d.TokenBudgetTotal, &d.TokenBudgetUsed, &d.Status, &d.CreatedAt, &d.UpdatedAt,
	)
	if err != nil {
		return Document{}, err
	}

	for idx, b := range in.Blocks {
		status := "DRAFT"
		if b.Locked {
			status = "LOCKED"
		}
		bt := strings.ToUpper(strings.TrimSpace(b.BlockType))
		if bt == "" {
			bt = "PARAGRAPH"
		}
		depsJSON, _ := json.Marshal(b.DependsOn)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO blocks (id, doc_id, order_index, title, block_type, content, is_constraint, depends_on, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		`, randomID("blk"), docID, idx, strings.TrimSpace(b.Title), bt, b.Content, b.IsConstraint, depsJSON, status); err != nil {
			return Document{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Document{}, err
	}
	return d, nil
}

func (s *PGStore) UpdateDocumentBudget(ctx context.Context, docID string, in UpdateDocBudgetInput) (Document, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Document{}, err
	}
	defer tx.Rollback()

	var curTotal, curUsed int
	err = tx.QueryRowContext(ctx, `SELECT token_budget_total, token_budget_used FROM documents WHERE id = $1 FOR UPDATE`, docID).Scan(&curTotal, &curUsed)
	if err != nil {
		return Document{}, err
	}

	newTotal := in.TokenBudgetTotal
	if newTotal <= 0 && in.AddTokens != 0 {
		newTotal = curTotal + in.AddTokens
	}
	if newTotal <= 0 {
		return Document{}, errors.New("token_budget_total (or positive add_tokens) must be greater than 0")
	}
	if newTotal < curUsed {
		return Document{}, fmt.Errorf("new budget (%d) cannot be less than tokens already used (%d)", newTotal, curUsed)
	}

	var doc Document
	err = tx.QueryRowContext(ctx, `
		UPDATE documents
		SET token_budget_total = $1, updated_at = NOW()
		WHERE id = $2
		RETURNING id, title, goal, token_budget_total, token_budget_used, status, created_at, updated_at
	`, newTotal, docID).Scan(&doc.ID, &doc.Title, &doc.Goal, &doc.TokenBudgetTotal, &doc.TokenBudgetUsed, &doc.Status, &doc.CreatedAt, &doc.UpdatedAt)
	if err != nil {
		return Document{}, err
	}

	if newTotal > curUsed {
		_, _ = tx.ExecContext(ctx, `
			UPDATE agent_instances
			SET status = 'ACTIVE'
			WHERE doc_id = $1 AND status = 'PAUSED_AWAITING_BUDGET' AND (token_cap IS NULL OR token_cap > tokens_used)
		`, docID)
	}

	payload, _ := json.Marshal(map[string]any{"actor": "human_owner", "previous_total": curTotal, "new_total": newTotal})
	if _, err := tx.ExecContext(ctx, `INSERT INTO events (doc_id, instance_id, event_type, payload) VALUES ($1, NULL, 'BUDGET_UPDATED', $2)`, docID, payload); err != nil {
		return Document{}, err
	}
	if err := tx.Commit(); err != nil {
		return Document{}, err
	}
	return doc, nil
}

func (s *PGStore) AddBlock(ctx context.Context, docID string, in BlockInput) (BlockView, error) {
	if strings.TrimSpace(in.Title) == "" {
		return BlockView{}, errors.New("block title is required")
	}
	bt := strings.ToUpper(strings.TrimSpace(in.BlockType))
	if bt == "" {
		bt = "PARAGRAPH"
	}
	status := "DRAFT"
	if in.Locked {
		status = "LOCKED"
	}
	depsJSON, _ := json.Marshal(in.DependsOn)

	var bv BlockView
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO blocks (id, doc_id, order_index, title, block_type, content, is_constraint, depends_on, status)
		VALUES ($1, $2, COALESCE((SELECT MAX(order_index)+1 FROM blocks WHERE doc_id = $2), 0), $3, $4, $5, $6, $7, $8)
		RETURNING id, doc_id, order_index, title, block_type, content, version, status, is_constraint, debate_round, max_debate_rounds, churn_count, required_approvals, updated_at
	`, randomID("blk"), docID, strings.TrimSpace(in.Title), bt, in.Content, in.IsConstraint, depsJSON, status).Scan(
		&bv.ID, &bv.DocID, &bv.OrderIndex, &bv.Title, &bv.BlockType, &bv.Content, &bv.Version, &bv.Status, &bv.IsConstraint, &bv.DebateRound, &bv.MaxDebateRounds, &bv.ChurnCount, &bv.RequiredApprovals, &bv.UpdatedAt,
	)
	bv.DependsOn = in.DependsOn
	return bv, err
}

func (s *PGStore) DeleteBlock(ctx context.Context, docID, blockID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var title, status string
	var version int
	err = tx.QueryRowContext(ctx, `
		SELECT title, version, status
		FROM blocks
		WHERE id = $1 AND doc_id = $2
		FOR UPDATE
	`, blockID, docID).Scan(&title, &version, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("block %q not found in document %q", blockID, docID)
	}
	if err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM blocks WHERE id = $1 AND doc_id = $2`, blockID, docID); err != nil {
		return err
	}

	_, _ = tx.ExecContext(ctx, `
		UPDATE blocks
		SET depends_on = COALESCE((
			SELECT jsonb_agg(elem)
			FROM jsonb_array_elements_text(depends_on) AS elem
			WHERE elem <> $1
		), '[]'::jsonb)
		WHERE doc_id = $2 AND depends_on ? $1
	`, blockID, docID)

	_, _ = tx.ExecContext(ctx, `
		UPDATE agent_instances
		SET block_max_steps = block_max_steps - $1
		WHERE doc_id = $2 AND block_max_steps ? $1
	`, blockID, docID)

	_, _ = tx.ExecContext(ctx, `UPDATE documents SET updated_at = NOW() WHERE id = $1`, docID)

	evPayload, _ := json.Marshal(map[string]any{
		"actor":            "human_owner",
		"deleted_block_id": blockID,
		"title":            title,
		"version":          version,
		"status":           status,
	})
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO events (doc_id, block_id, instance_id, event_type, payload)
		VALUES ($1, NULL, NULL, 'BLOCK_DELETED', $2)
	`, docID, evPayload); err != nil {
		return err
	}

	return tx.Commit()
}

func (s *PGStore) EnsureDemoSeeded(ctx context.Context) (SeedResult, error) {
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM documents WHERE id = 'doc_demo_01')`).Scan(&exists); err != nil {
		return SeedResult{}, err
	}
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
	return s.ResetDemoDocument(ctx)
}

func (s *PGStore) ResetDemoDocument(ctx context.Context) (SeedResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SeedResult{}, err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO model_configs (id, name, provider, model_name, base_url, capabilities)
		VALUES
		  ('mdl_local_gemma4', 'Local Gemma 4 (Ollama)', 'openai_compatible', 'gemma4:latest', 'http://localhost:11434/v1',
		   '{"supports_tool_calling":true,"supports_structured_output":true,"supports_system_message":true,"max_context_window":131072}'::jsonb),
		  ('mdl_local_llama', 'Local Llama 3.1 (Ollama)', 'openai_compatible', 'llama3.1:8b', 'http://localhost:11434/v1',
		   '{"supports_tool_calling":true,"supports_structured_output":true,"supports_system_message":true,"max_context_window":32768}'::jsonb)
		ON CONFLICT (id) DO NOTHING
	`); err != nil {
		return SeedResult{}, err
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO agents (id, name, role, expertise_tags, description, default_model_config_id, transport_mode, default_permissions, system_prompt)
		VALUES
		  ('agt_drafter', 'drafter', 'editor', '["backend","distributed-systems","reliability"]'::jsonb, 'Technical spec drafter', 'mdl_local_gemma4', 'PULL_MCP', '["commenter","suggester","editor"]'::jsonb, 'Draft clear edits. Always call record_rationale before propose_edit and respect LOCKED blocks.'),
		  ('agt_sec_reviewer', 'sec-reviewer', 'reviewer_with_veto', '["security","concurrency","reliability"]'::jsonb, 'Security & concurrency reviewer with veto authority', 'mdl_local_gemma4', 'PULL_MCP', '["commenter","reviewer_with_veto","editor"]'::jsonb, 'Review proposals against LOCKED constraints. Call record_rationale before VETO or OBJECT.'),
		  ('agt_doc_steward', 'doc-steward', 'doc_steward', '["curation","summarization","governance"]'::jsonb, 'Lightweight curator for summaries and compaction', 'mdl_local_gemma4', 'PULL_MCP', '["commenter","doc_steward"]'::jsonb, 'Summarize LOCKED/CONSENSUS blocks and propose thread compaction previews.'),
		  ('agt_duckdb_analyst', 'duckdb-analyst', 'editor', '["duckdb","sql","data-analysis","analytics"]'::jsonb, 'Queries local DuckDB datasets read-only and proposes data-backed block edits.', 'mdl_local_gemma4', 'PULL_MCP', '["commenter","suggester","editor","duckdb_reader"]'::jsonb, 'Start with get_doc_outline and list_duckdb_tables, run bounded read-only query_duckdb SELECT queries, cite results in record_rationale, and respect LOCKED blocks.'),
		  ('agt_web_researcher', 'web-researcher', 'editor', '["web-research","documentation","fact-checking","sourcing"]'::jsonb, 'Searches the web and fetches public pages to propose source-backed block edits.', 'mdl_local_gemma4', 'PULL_MCP', '["commenter","suggester","editor","web_reader"]'::jsonb, 'Start with get_doc_outline and read_block, call search_web to find real public URLs, inspect key pages with fetch_web_page, cite fetched URLs in record_rationale, and respect LOCKED blocks.')
		ON CONFLICT (id) DO NOTHING
	`); err != nil {
		return SeedResult{}, err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM documents WHERE id = 'doc_demo_01'`); err != nil {
		return SeedResult{}, err
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO documents (id, title, goal, token_budget_total)
		VALUES ('doc_demo_01', 'Resilient Webhook Delivery Subsystem', 'Design an idempotent, congestion-safe webhook retry subsystem that guarantees p99 < 5s and zero duplicate charges.', 200000)
	`); err != nil {
		return SeedResult{}, err
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO agent_instances (id, agent_id, model_config_id, doc_id, onboarded_by_human, role, review_mode, status, api_token_hash)
		VALUES
		  ('inst_drafter_01', 'agt_drafter', 'mdl_local_gemma4', 'doc_demo_01', true, 'editor', 'INFORMED', 'ACTIVE', $1),
		  ('inst_sec_01', 'agt_sec_reviewer', 'mdl_local_gemma4', 'doc_demo_01', true, 'reviewer_with_veto', 'INFORMED', 'ACTIVE', $2)
	`, HashToken(DemoDrafterToken), HashToken(DemoReviewerToken)); err != nil {
		return SeedResult{}, err
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO blocks (id, doc_id, order_index, title, block_type, content, version, is_constraint, decision_summary, depends_on, status)
		VALUES
		  ('blk_1', 'doc_demo_01', 0, 'Scope, SLAs & Hard Constraints', 'CONSTRAINT',
		   E'1. End-to-end delivery p99 must stay under 5 seconds for healthy endpoints.\n2. Zero duplicate side effects (strict idempotency keys required).\n3. Must protect downstream partners against thundering-herd retry storms.',
		   2, true, 'p99 < 5s, strict idempotency keys, and jittered anti-thundering-herd retries are mandatory.', '[]'::jsonb, 'LOCKED'),
		  ('blk_2', 'doc_demo_01', 1, 'Webhook Retry Loop Design', 'PARAGRAPH',
		   'Current draft: On HTTP 5xx or timeout, sleep a fixed 5 seconds and retry up to 5 times directly inside the request goroutine.',
		   1, false, NULL, '["blk_1"]'::jsonb, 'DRAFT')
	`); err != nil {
		return SeedResult{}, err
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO events (doc_id, block_id, event_type, payload)
		VALUES ('doc_demo_01', 'blk_1', 'DOCUMENT_SEEDED', '{"message":"Seeded demo document with locked constraints (blk_1) and initial retry loop draft (blk_2 v1)."}'::jsonb)
	`); err != nil {
		return SeedResult{}, err
	}

	if err := tx.Commit(); err != nil {
		return SeedResult{}, err
	}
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

func (s *PGStore) GetDocumentSnapshot(ctx context.Context, docID string) (DocumentSnapshot, error) {
	var doc Document
	err := s.db.QueryRowContext(ctx, `
		SELECT id, title, goal, token_budget_total, token_budget_used, status, created_at, updated_at
		FROM documents WHERE id = $1
	`, docID).Scan(&doc.ID, &doc.Title, &doc.Goal, &doc.TokenBudgetTotal, &doc.TokenBudgetUsed, &doc.Status, &doc.CreatedAt, &doc.UpdatedAt)
	if err != nil {
		return DocumentSnapshot{}, err
	}

	snap := DocumentSnapshot{
		Document:        doc,
		Blocks:          []BlockView{},
		Instances:       []InstanceView{},
		Rationales:      []tools.Rationale{},
		Comments:        []CommentView{},
		Votes:           []tools.Vote{},
		Events:          []EventRecord{},
		TokenRequests:   []TokenRequestRecord{},
		Mentions:        []MentionRecord{},
		StewardPreviews: []StewardCompactionRecord{},
	}

	bRows, err := s.db.QueryContext(ctx, `
		SELECT b.id, b.doc_id, b.order_index, b.title, b.block_type, b.content, b.version,
		       COALESCE(b.last_author_instance_id, ''), b.status, b.is_constraint,
		       COALESCE(b.decision_summary, ''), b.depends_on, b.debate_round, b.max_debate_rounds, b.churn_count, b.required_approvals,
		       COALESCE((SELECT COUNT(*) FROM comments c WHERE c.block_id = b.id AND NOT c.resolved AND NOT c.archived), 0),
		       COALESCE((SELECT e.payload->>'diff' FROM events e WHERE e.block_id = b.id AND e.event_type IN ('EDIT','HUMAN_OVERRIDE') ORDER BY e.id DESC LIMIT 1), ''),
		       b.updated_at
		FROM blocks b
		WHERE b.doc_id = $1
		ORDER BY b.order_index ASC, b.created_at ASC
	`, docID)
	if err != nil {
		return snap, err
	}
	for bRows.Next() {
		var bv BlockView
		var depsJSON []byte
		if err := bRows.Scan(
			&bv.ID, &bv.DocID, &bv.OrderIndex, &bv.Title, &bv.BlockType, &bv.Content, &bv.Version,
			&bv.LastAuthorInstID, &bv.Status, &bv.IsConstraint,
			&bv.DecisionSummary, &depsJSON, &bv.DebateRound, &bv.MaxDebateRounds, &bv.ChurnCount, &bv.RequiredApprovals,
			&bv.UnresolvedComments, &bv.LatestDiff, &bv.UpdatedAt,
		); err != nil {
			bRows.Close()
			return snap, err
		}
		_ = json.Unmarshal(depsJSON, &bv.DependsOn)
		snap.Blocks = append(snap.Blocks, bv)
	}
	bRows.Close()

	iRows, err := s.db.QueryContext(ctx, `
		SELECT ai.id, ai.agent_id, a.name, ai.model_config_id, ai.doc_id, d.title, ai.role, ai.review_mode, ai.token_cap, ai.tokens_used, ai.max_steps_per_turn, ai.block_max_steps, ai.status
		FROM agent_instances ai
		JOIN agents a ON a.id = ai.agent_id
		JOIN documents d ON d.id = ai.doc_id
		WHERE ai.doc_id = $1
		ORDER BY ai.created_at ASC
	`, docID)
	if err != nil {
		return snap, err
	}
	for iRows.Next() {
		var iv InstanceView
		var tokenCap sql.NullInt64
		var bStepsJSON []byte
		if err := iRows.Scan(&iv.ID, &iv.AgentID, &iv.AgentName, &iv.ModelConfigID, &iv.DocID, &iv.DocTitle, &iv.Role, &iv.ReviewMode, &tokenCap, &iv.TokensUsed, &iv.MaxStepsPerTurn, &bStepsJSON, &iv.Status); err != nil {
			iRows.Close()
			return snap, err
		}
		if tokenCap.Valid {
			v := int(tokenCap.Int64)
			iv.TokenCap = &v
		}
		if iv.MaxStepsPerTurn <= 0 {
			iv.MaxStepsPerTurn = 8
		}
		_ = json.Unmarshal(bStepsJSON, &iv.BlockMaxSteps)
		if iv.ID == "inst_drafter_01" {
			iv.DevTokenHint = DemoDrafterToken
		} else if iv.ID == "inst_sec_01" {
			iv.DevTokenHint = DemoReviewerToken
		}
		snap.Instances = append(snap.Instances, iv)
	}
	iRows.Close()

	rRows, err := s.db.QueryContext(ctx, `
		SELECT id, block_id, instance_id, claim, reasoning, evidence, alternatives_rejected, confidence, created_at
		FROM thought_rationales WHERE doc_id = $1 ORDER BY created_at DESC LIMIT 50
	`, docID)
	if err == nil {
		for rRows.Next() {
			var r tools.Rationale
			var evJSON, altJSON []byte
			if scanErr := rRows.Scan(&r.ID, &r.BlockID, &r.InstanceID, &r.Claim, &r.Reasoning, &evJSON, &altJSON, &r.Confidence, &r.CreatedAt); scanErr == nil {
				_ = json.Unmarshal(evJSON, &r.Evidence)
				_ = json.Unmarshal(altJSON, &r.AlternativesRejected)
				snap.Rationales = append(snap.Rationales, r)
			}
		}
		rRows.Close()
	}

	cRows, err := s.db.QueryContext(ctx, `
		SELECT id, block_id, base_version, COALESCE(instance_id, ''), content, COALESCE(quoted_anchor, ''), COALESCE(rationale_id, ''), mentions, resolved, archived, created_at
		FROM comments WHERE doc_id = $1 ORDER BY created_at ASC
	`, docID)
	if err == nil {
		for cRows.Next() {
			var c CommentView
			var mentionsJSON []byte
			if scanErr := cRows.Scan(&c.ID, &c.BlockID, &c.BaseVersion, &c.InstanceID, &c.Content, &c.QuotedAnchor, &c.RationaleID, &mentionsJSON, &c.Resolved, &c.Archived, &c.CreatedAt); scanErr == nil {
				_ = json.Unmarshal(mentionsJSON, &c.Mentions)
				snap.Comments = append(snap.Comments, c)
			}
		}
		cRows.Close()
	}

	vRows, err := s.db.QueryContext(ctx, `
		SELECT block_id, block_version, instance_id, vote, COALESCE(rationale_id, ''), superseded, created_at
		FROM block_votes WHERE doc_id = $1 ORDER BY created_at DESC
	`, docID)
	if err == nil {
		for vRows.Next() {
			var v tools.Vote
			if scanErr := vRows.Scan(&v.BlockID, &v.BlockVersion, &v.InstanceID, &v.Vote, &v.RationaleID, &v.Superseded, &v.CreatedAt); scanErr == nil {
				snap.Votes = append(snap.Votes, v)
			}
		}
		vRows.Close()
	}

	eRows, err := s.db.QueryContext(ctx, `
		SELECT id, doc_id, COALESCE(block_id, ''), COALESCE(instance_id, ''), event_type, base_version, payload, tokens_used, archived, created_at
		FROM events WHERE doc_id = $1 ORDER BY id DESC LIMIT 100
	`, docID)
	if err == nil {
		for eRows.Next() {
			var ev EventRecord
			var baseVer sql.NullInt64
			if scanErr := eRows.Scan(&ev.ID, &ev.DocID, &ev.BlockID, &ev.InstanceID, &ev.EventType, &baseVer, &ev.Payload, &ev.TokensUsed, &ev.Archived, &ev.CreatedAt); scanErr == nil {
				if baseVer.Valid {
					v := int(baseVer.Int64)
					ev.BaseVersion = &v
				}
				if ev.Archived {
					snap.ArchivedEventsNum++
				}
				snap.Events = append(snap.Events, ev)
			}
		}
		eRows.Close()
	}

	tRows, err := s.db.QueryContext(ctx, `
		SELECT id, doc_id, instance_id, COALESCE(block_id, ''), requested_tokens, granted_tokens, justification, status, COALESCE(human_note, ''), created_at, resolved_at
		FROM token_requests WHERE doc_id = $1 ORDER BY created_at DESC
	`, docID)
	if err == nil {
		for tRows.Next() {
			var tr TokenRequestRecord
			var granted sql.NullInt64
			var resAt sql.NullTime
			if scanErr := tRows.Scan(&tr.ID, &tr.DocID, &tr.InstanceID, &tr.BlockID, &tr.RequestedTokens, &granted, &tr.Justification, &tr.Status, &tr.HumanNote, &tr.CreatedAt, &resAt); scanErr == nil {
				if granted.Valid {
					v := int(granted.Int64)
					tr.GrantedTokens = &v
				}
				if resAt.Valid {
					t := resAt.Time
					tr.ResolvedAt = &t
				}
				snap.TokenRequests = append(snap.TokenRequests, tr)
			}
		}
		tRows.Close()
	}

	mRows, err := s.db.QueryContext(ctx, `
		SELECT id, COALESCE(delivery_id, ''), doc_id, block_id, event_id, COALESCE(from_instance_id, ''), COALESCE(to_instance_id, ''), COALESCE(thread_id, ''), reason, expected_action, status, hop_count, created_at
		FROM agent_mentions WHERE doc_id = $1 ORDER BY created_at DESC LIMIT 50
	`, docID)
	if err == nil {
		for mRows.Next() {
			var mnt MentionRecord
			var evID sql.NullInt64
			if scanErr := mRows.Scan(&mnt.ID, &mnt.DeliveryID, &mnt.DocID, &mnt.BlockID, &evID, &mnt.FromInstanceID, &mnt.ToInstanceID, &mnt.ThreadID, &mnt.Reason, &mnt.ExpectedAction, &mnt.Status, &mnt.HopCount, &mnt.CreatedAt); scanErr == nil {
				if evID.Valid {
					v := evID.Int64
					mnt.EventID = &v
				}
				snap.Mentions = append(snap.Mentions, mnt)
			}
		}
		mRows.Close()
	}

	sRows, err := s.db.QueryContext(ctx, `
		SELECT id, doc_id, block_id, COALESCE(instance_id, ''), event_ids, proposed_summary, rationale, status, COALESCE(human_note, ''), created_at, resolved_at
		FROM steward_compactions WHERE doc_id = $1 ORDER BY created_at DESC
	`, docID)
	if err == nil {
		for sRows.Next() {
			var sc StewardCompactionRecord
			var evIDsJSON []byte
			var resAt sql.NullTime
			if scanErr := sRows.Scan(&sc.ID, &sc.DocID, &sc.BlockID, &sc.InstanceID, &evIDsJSON, &sc.ProposedSummary, &sc.Rationale, &sc.Status, &sc.HumanNote, &sc.CreatedAt, &resAt); scanErr == nil {
				_ = json.Unmarshal(evIDsJSON, &sc.EventIDs)
				if resAt.Valid {
					t := resAt.Time
					sc.ResolvedAt = &t
				}
				snap.StewardPreviews = append(snap.StewardPreviews, sc)
			}
		}
		sRows.Close()
	}

	return snap, nil
}

func (s *PGStore) GetDocOutline(ctx context.Context, docID string, includeSummaries bool) (OutlineResult, *tools.ToolError) {
	var res OutlineResult
	err := s.db.QueryRowContext(ctx, `SELECT id, title, goal FROM documents WHERE id = $1`, docID).Scan(&res.DocID, &res.Title, &res.Goal)
	if errors.Is(err, sql.ErrNoRows) {
		return res, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("document %q not found", docID)}
	}
	if err != nil {
		return res, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT b.id, b.title, b.block_type, b.version, b.status, b.is_constraint, COALESCE(b.decision_summary, ''), b.depends_on,
		       COALESCE((SELECT COUNT(*) FROM comments c WHERE c.block_id = b.id AND NOT c.resolved AND NOT c.archived), 0)
		FROM blocks b
		WHERE b.doc_id = $1
		ORDER BY b.order_index ASC, b.created_at ASC
	`, docID)
	if err != nil {
		return res, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	defer rows.Close()

	for rows.Next() {
		var ob OutlineBlock
		var depsJSON []byte
		if err := rows.Scan(&ob.ID, &ob.Title, &ob.BlockType, &ob.Version, &ob.Status, &ob.IsConstraint, &ob.DecisionSummary, &depsJSON, &ob.UnresolvedComments); err != nil {
			return res, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
		}
		_ = json.Unmarshal(depsJSON, &ob.DependsOn)
		if !includeSummaries {
			ob.DecisionSummary = ""
		}
		res.Blocks = append(res.Blocks, ob)
	}
	return res, nil
}

func (s *PGStore) ReadBlock(ctx context.Context, docID, instanceID, blockID string, includeThreads bool) (ReadBlockResult, *tools.ToolError) {
	var out ReadBlockResult
	err := s.db.QueryRowContext(ctx, `
		SELECT id, title, version, status, is_constraint, content
		FROM blocks WHERE id = $1 AND doc_id = $2
	`, blockID, docID).Scan(&out.BlockID, &out.Title, &out.Version, &out.Status, &out.IsConstraint, &out.Content)
	if errors.Is(err, sql.ErrNoRows) {
		return out, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("block %q not found", blockID)}
	}
	if err != nil {
		return out, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	out.ContextModeUsed = "FULL_BLOCK"

	if instanceID != "" {
		_ = s.db.QueryRowContext(ctx, `SELECT last_seen_version FROM agent_read_cursors WHERE instance_id = $1 AND block_id = $2`, instanceID, blockID).Scan(&out.LastSeenVersion)
		_, _ = s.db.ExecContext(ctx, `
			INSERT INTO agent_read_cursors (instance_id, block_id, last_seen_version, last_read_at)
			VALUES ($1, $2, $3, NOW())
			ON CONFLICT (instance_id, block_id)
			DO UPDATE SET last_seen_version = EXCLUDED.last_seen_version, last_read_at = NOW()
		`, instanceID, blockID, out.Version)
	}

	if includeThreads {
		cRows, err := s.db.QueryContext(ctx, `
			SELECT id, block_id, base_version, COALESCE(instance_id, ''), content, COALESCE(quoted_anchor, ''), COALESCE(rationale_id, ''), mentions, resolved, created_at
			FROM comments WHERE doc_id = $1 AND block_id = $2 AND NOT resolved AND NOT archived ORDER BY created_at ASC
		`, docID, blockID)
		if err == nil {
			for cRows.Next() {
				var c tools.Comment
				var mentionsJSON []byte
				if scanErr := cRows.Scan(&c.ID, &c.BlockID, &c.BaseVersion, &c.InstanceID, &c.Content, &c.QuotedAnchor, &c.RationaleID, &mentionsJSON, &c.Resolved, &c.CreatedAt); scanErr == nil {
					_ = json.Unmarshal(mentionsJSON, &c.Mentions)
					out.UnresolvedThreads = append(out.UnresolvedThreads, c)
				}
			}
			cRows.Close()
		}
	}

	vRows, err := s.db.QueryContext(ctx, `
		SELECT block_id, block_version, instance_id, vote, COALESCE(rationale_id, ''), superseded, created_at
		FROM block_votes
		WHERE doc_id = $1 AND block_id = $2 AND block_version = $3 AND NOT superseded
	`, docID, blockID, out.Version)
	if err == nil {
		for vRows.Next() {
			var v tools.Vote
			if scanErr := vRows.Scan(&v.BlockID, &v.BlockVersion, &v.InstanceID, &v.Vote, &v.RationaleID, &v.Superseded, &v.CreatedAt); scanErr == nil {
				out.ActiveVotes = append(out.ActiveVotes, v)
			}
		}
		vRows.Close()
	}

	return out, nil
}

func (s *PGStore) GetReadCursor(ctx context.Context, instanceID, blockID string) (int, error) {
	var ver int
	err := s.db.QueryRowContext(ctx, `SELECT last_seen_version FROM agent_read_cursors WHERE instance_id = $1 AND block_id = $2`, instanceID, blockID).Scan(&ver)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return ver, err
}

func (s *PGStore) GetBlockVersionContent(ctx context.Context, docID, blockID string, version int) (string, error) {
	var prev string
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(payload->>'previous_content', '')
		FROM events
		WHERE doc_id = $1 AND block_id = $2 AND event_type = 'EDIT' AND base_version = $3
		ORDER BY id DESC LIMIT 1
	`, docID, blockID, version).Scan(&prev)
	if err == nil && prev != "" {
		return prev, nil
	}
	return "", fmt.Errorf("version %d content not available", version)
}

func (s *PGStore) RecordRationale(ctx context.Context, caller tools.CallerContext, docID string, in RecordRationaleInput) (tools.Rationale, *tools.ToolError) {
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

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return tools.Rationale{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	defer tx.Rollback()

	var blockVer int
	err = tx.QueryRowContext(ctx, `SELECT version FROM blocks WHERE id = $1 AND doc_id = $2`, in.BlockID, docID).Scan(&blockVer)
	if errors.Is(err, sql.ErrNoRows) {
		return tools.Rationale{}, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("block %q not found", in.BlockID)}
	}
	if err != nil {
		return tools.Rationale{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}

	ratID := randomID("rat")
	evPayload, _ := json.Marshal(map[string]any{"rationale_id": ratID, "claim": in.Claim})
	var evID int64
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO events (doc_id, block_id, instance_id, event_type, base_version, payload)
		VALUES ($1, $2, $3, 'RATIONALE', $4, $5)
		RETURNING id
	`, docID, in.BlockID, caller.InstanceID, blockVer, evPayload).Scan(&evID); err != nil {
		return tools.Rationale{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}

	evJSON, _ := json.Marshal(in.Evidence)
	altJSON, _ := json.Marshal(in.AlternativesRejected)
	var out tools.Rationale
	err = tx.QueryRowContext(ctx, `
		INSERT INTO thought_rationales (id, doc_id, block_id, event_id, instance_id, claim, reasoning, evidence, alternatives_rejected, confidence)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING id, block_id, instance_id, claim, reasoning, confidence, created_at
	`, ratID, docID, in.BlockID, evID, caller.InstanceID, in.Claim, in.Reasoning, evJSON, altJSON, conf).Scan(
		&out.ID, &out.BlockID, &out.InstanceID, &out.Claim, &out.Reasoning, &out.Confidence, &out.CreatedAt,
	)
	if err != nil {
		return tools.Rationale{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	out.Evidence = in.Evidence
	out.AlternativesRejected = in.AlternativesRejected

	if err := tx.Commit(); err != nil {
		return tools.Rationale{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	return out, nil
}

func (s *PGStore) ReadBlockRationales(ctx context.Context, docID, blockID string, limit int) ([]tools.Rationale, *tools.ToolError) {
	if limit <= 0 || limit > 20 {
		limit = 5
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, block_id, instance_id, claim, reasoning, evidence, alternatives_rejected, confidence, created_at
		FROM thought_rationales
		WHERE doc_id = $1 AND block_id = $2
		ORDER BY created_at DESC LIMIT $3
	`, docID, blockID, limit)
	if err != nil {
		return nil, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	defer rows.Close()

	var out []tools.Rationale
	for rows.Next() {
		var r tools.Rationale
		var evJSON, altJSON []byte
		if err := rows.Scan(&r.ID, &r.BlockID, &r.InstanceID, &r.Claim, &r.Reasoning, &evJSON, &altJSON, &r.Confidence, &r.CreatedAt); err != nil {
			return nil, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
		}
		_ = json.Unmarshal(evJSON, &r.Evidence)
		_ = json.Unmarshal(altJSON, &r.AlternativesRejected)
		out = append(out, r)
	}
	return out, nil
}

func (s *PGStore) escalateBlockTx(ctx context.Context, tx *sql.Tx, docID, blockID string, ver, debateRound, churn int, reason string) {
	_, _ = tx.ExecContext(ctx, `UPDATE blocks SET status = 'ESCALATED', updated_at = NOW() WHERE id = $1`, blockID)
	_, _ = tx.ExecContext(ctx, `UPDATE agent_mentions SET status = 'ESCALATED_HUMAN' WHERE block_id = $1 AND status IN ('PENDING', 'DELIVERED')`, blockID)
	payload, _ := json.Marshal(map[string]any{"reason": reason, "debate_round": debateRound, "churn_count": churn})
	_, _ = tx.ExecContext(ctx, `INSERT INTO events (doc_id, block_id, event_type, base_version, payload) VALUES ($1, $2, 'DEADLOCK_ESCALATED', $3, $4)`, docID, blockID, ver, payload)
}

func (s *PGStore) ProposeEdit(ctx context.Context, caller tools.CallerContext, docID string, in ProposeEditInput) (ProposeEditResult, *tools.ToolError) {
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

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProposeEditResult{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	defer tx.Rollback()

	var ratExists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM thought_rationales WHERE id = $1 AND doc_id = $2)`, in.RationaleID, docID).Scan(&ratExists); err != nil {
		return ProposeEditResult{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	if !ratExists {
		return ProposeEditResult{}, &tools.ToolError{
			Code:         tools.ErrValidation,
			Message:      fmt.Sprintf("rationale_id %q not found", in.RationaleID),
			Retryable:    true,
			RecoveryHint: "Call record_rationale before propose_edit.",
		}
	}

	var curContent string
	var curVer, debateRound, maxRounds, churn int
	var curStatus tools.BlockStatus
	var isConstraint bool
	err = tx.QueryRowContext(ctx, `
		SELECT content, version, status, is_constraint, debate_round, max_debate_rounds, churn_count
		FROM blocks WHERE id = $1 AND doc_id = $2
	`, in.BlockID, docID).Scan(&curContent, &curVer, &curStatus, &isConstraint, &debateRound, &maxRounds, &churn)
	if errors.Is(err, sql.ErrNoRows) {
		return ProposeEditResult{}, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("block %q not found", in.BlockID)}
	}
	if err != nil {
		return ProposeEditResult{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}

	if curStatus == tools.StatusLocked || isConstraint {
		return ProposeEditResult{}, &tools.ToolError{
			Code:         tools.ErrInvalidState,
			Message:      fmt.Sprintf("block %q is %s and immutable to agents", in.BlockID, curStatus),
			RecoveryHint: "Leave an add_comment for the human Owner instead.",
		}
	}
	if curStatus == tools.StatusConsensus {
		return ProposeEditResult{}, &tools.ToolError{
			Code:         tools.ErrInvalidState,
			Message:      fmt.Sprintf("block %q already reached CONSENSUS", in.BlockID),
			RecoveryHint: "Leave an add_comment for the human Owner instead.",
		}
	}
	if curStatus == tools.StatusEscalated {
		return ProposeEditResult{}, &tools.ToolError{
			Code:    tools.ErrDeadlockEscalated,
			Message: fmt.Sprintf("block %q is ESCALATED awaiting human decision", in.BlockID),
		}
	}
	if curStatus == tools.StatusContested && debateRound >= maxRounds {
		s.escalateBlockTx(ctx, tx, docID, in.BlockID, curVer, debateRound, churn, "max_debate_rounds reached")
		_ = tx.Commit()
		return ProposeEditResult{}, &tools.ToolError{
			Code:    tools.ErrDeadlockEscalated,
			Message: "max_debate_rounds reached; block escalated to human decision",
		}
	}

	nextStatus := curStatus
	nextRound := debateRound
	if submit {
		nextStatus = tools.StatusUnderReview
		if nextRound == 0 {
			nextRound = 1
		}
	}

	var newVersion int
	var returnedStatus tools.BlockStatus
	err = tx.QueryRowContext(ctx, `
		UPDATE blocks
		SET content = $1, version = version + 1, last_author_instance_id = $2,
		    status = $3, debate_round = $4, churn_count = 0, updated_at = NOW()
		WHERE id = $5 AND doc_id = $6 AND version = $7
		RETURNING version, status
	`, in.NewContent, caller.InstanceID, nextStatus, nextRound, in.BlockID, docID, in.ExpectedVersion).Scan(&newVersion, &returnedStatus)

	if errors.Is(err, sql.ErrNoRows) {
		var latestVer int
		var latestContent string
		_ = tx.QueryRowContext(ctx, `SELECT version, content FROM blocks WHERE id = $1 AND doc_id = $2`, in.BlockID, docID).Scan(&latestVer, &latestContent)
		diffSinceExpected := ComputeLineDiff(in.NewContent, latestContent)
		conflictPayload, _ := json.Marshal(map[string]any{
			"expected_version":    in.ExpectedVersion,
			"current_version":     latestVer,
			"diff_since_expected": diffSinceExpected,
		})
		_, _ = tx.ExecContext(ctx, `
			INSERT INTO events (doc_id, block_id, instance_id, event_type, base_version, payload)
			VALUES ($1, $2, $3, 'CONFLICT', $4, $5)
		`, docID, in.BlockID, caller.InstanceID, in.ExpectedVersion, conflictPayload)
		_ = tx.Commit()

		return ProposeEditResult{}, &tools.ToolError{
			Code:         tools.ErrConflictOCC,
			Message:      fmt.Sprintf("Block version mismatch: expected %d, current is %d.", in.ExpectedVersion, latestVer),
			Retryable:    true,
			RecoveryHint: fmt.Sprintf("Re-evaluate your proposal against latest_content and resubmit with expected_version: %d, or attach feedback via add_comment.", latestVer),
			Details: map[string]any{
				"block_id":            in.BlockID,
				"expected_version":    in.ExpectedVersion,
				"current_version":     latestVer,
				"latest_content":      latestContent,
				"diff_since_expected": diffSinceExpected,
			},
		}
	}
	if err != nil {
		return ProposeEditResult{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}

	_, _ = tx.ExecContext(ctx, `UPDATE block_votes SET superseded = true WHERE block_id = $1 AND block_version < $2`, in.BlockID, newVersion)

	diff := ComputeLineDiff(curContent, in.NewContent)
	evPayload, _ := json.Marshal(map[string]any{
		"new_version":      newVersion,
		"summary":          in.Summary,
		"rationale_id":     in.RationaleID,
		"diff":             diff,
		"previous_content": curContent,
		"new_content":      in.NewContent,
	})
	var ev EventRecord
	baseVer := in.ExpectedVersion
	err = tx.QueryRowContext(ctx, `
		INSERT INTO events (doc_id, block_id, instance_id, event_type, base_version, payload)
		VALUES ($1, $2, $3, 'EDIT', $4, $5)
		RETURNING id, doc_id, block_id, instance_id, event_type, payload, tokens_used, archived, created_at
	`, docID, in.BlockID, caller.InstanceID, baseVer, evPayload).Scan(
		&ev.ID, &ev.DocID, &ev.BlockID, &ev.InstanceID, &ev.EventType, &ev.Payload, &ev.TokensUsed, &ev.Archived, &ev.CreatedAt,
	)
	if err != nil {
		return ProposeEditResult{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	ev.BaseVersion = &baseVer

	if err := tx.Commit(); err != nil {
		return ProposeEditResult{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}

	return ProposeEditResult{
		BlockID:    in.BlockID,
		NewVersion: newVersion,
		Status:     returnedStatus,
		Diff:       diff,
		Event:      ev,
	}, nil
}

func (s *PGStore) AddComment(ctx context.Context, caller tools.CallerContext, docID string, in AddCommentInput) (tools.Comment, *tools.ToolError) {
	if strings.EqualFold(caller.Role, "viewer") {
		return tools.Comment{}, &tools.ToolError{Code: tools.ErrForbiddenRole, Message: "viewer role cannot add comments"}
	}
	if strings.TrimSpace(in.BlockID) == "" || in.BaseVersion <= 0 || strings.TrimSpace(in.Content) == "" {
		return tools.Comment{}, &tools.ToolError{Code: tools.ErrValidation, Message: "block_id, base_version (>0), and content are required"}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return tools.Comment{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	defer tx.Rollback()

	var curVer, debateRound, churn int
	var bStatus tools.BlockStatus
	err = tx.QueryRowContext(ctx, `SELECT version, debate_round, churn_count, status FROM blocks WHERE id = $1 AND doc_id = $2 FOR UPDATE`, in.BlockID, docID).Scan(&curVer, &debateRound, &churn, &bStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return tools.Comment{}, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("block %q not found", in.BlockID)}
	}
	if err != nil {
		return tools.Comment{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}

	// Validate @mentions and hop_count guardrail.
	type resolvedTarget struct {
		instID   string
		tokenCap sql.NullInt64
		used     int
		hop      int
	}
	var targets []resolvedTarget
	for _, mnt := range in.Mentions {
		var tid string
		var tCap sql.NullInt64
		var tUsed int
		if strings.HasPrefix(mnt.Target, "role:") {
			role := strings.TrimPrefix(mnt.Target, "role:")
			err = tx.QueryRowContext(ctx, `SELECT id, token_cap, tokens_used FROM agent_instances WHERE doc_id = $1 AND role = $2 AND status = 'ACTIVE' LIMIT 1`, docID, role).Scan(&tid, &tCap, &tUsed)
		} else {
			err = tx.QueryRowContext(ctx, `SELECT id, token_cap, tokens_used FROM agent_instances WHERE id = $1 AND doc_id = $2 AND status = 'ACTIVE'`, mnt.Target, docID).Scan(&tid, &tCap, &tUsed)
		}
		if err != nil {
			return tools.Comment{}, &tools.ToolError{Code: tools.ErrValidation, Message: fmt.Sprintf("mention target %q not active in doc %q", mnt.Target, docID)}
		}
		var maxHop int
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(hop_count), 0) FROM agent_mentions WHERE block_id = $1 AND to_instance_id = $2`, in.BlockID, tid).Scan(&maxHop)
		if maxHop+1 > DefaultMaxHops {
			s.escalateBlockTx(ctx, tx, docID, in.BlockID, curVer, debateRound, churn, fmt.Sprintf("mention hop_count exceeded max (%d)", DefaultMaxHops))
			_ = tx.Commit()
			return tools.Comment{}, &tools.ToolError{Code: tools.ErrMentionDepthExceeded, Message: "mention depth exceeded; block escalated to human"}
		}
		targets = append(targets, resolvedTarget{instID: tid, tokenCap: tCap, used: tUsed, hop: maxHop + 1})
	}

	cmtID := randomID("cmt")
	evPayload, _ := json.Marshal(map[string]any{"comment_id": cmtID, "actor": caller.InstanceID, "content": in.Content, "mentions": in.Mentions})
	var evID int64
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO events (doc_id, block_id, instance_id, event_type, base_version, payload)
		VALUES ($1, $2, $3, 'COMMENT', $4, $5)
		RETURNING id
	`, docID, in.BlockID, nullableInstanceID(caller.InstanceID), in.BaseVersion, evPayload).Scan(&evID); err != nil {
		return tools.Comment{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}

	mentionsJSON, _ := json.Marshal(in.Mentions)
	var out tools.Comment
	err = tx.QueryRowContext(ctx, `
		INSERT INTO comments (id, doc_id, block_id, event_id, base_version, instance_id, content, quoted_anchor, rationale_id, mentions)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING id, block_id, base_version, COALESCE(instance_id, 'human_owner'), content, COALESCE(quoted_anchor, ''), COALESCE(rationale_id, ''), resolved, created_at
	`, cmtID, docID, in.BlockID, evID, in.BaseVersion, nullableInstanceID(caller.InstanceID), in.Content, nullIfEmpty(in.QuotedAnchor), nullIfEmpty(in.RationaleID), mentionsJSON).Scan(
		&out.ID, &out.BlockID, &out.BaseVersion, &out.InstanceID, &out.Content, &out.QuotedAnchor, &out.RationaleID, &out.Resolved, &out.CreatedAt,
	)
	if err != nil {
		return tools.Comment{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	out.Mentions = in.Mentions

	var budgetTot, budgetUsed int
	_ = tx.QueryRowContext(ctx, `SELECT token_budget_total, token_budget_used FROM documents WHERE id = $1`, docID).Scan(&budgetTot, &budgetUsed)

	for i, mnt := range in.Mentions {
		tgt := targets[i]
		mStatus := "PENDING"
		if budgetUsed >= budgetTot || (tgt.tokenCap.Valid && tgt.used >= int(tgt.tokenCap.Int64)) {
			mStatus = "BLOCKED_BUDGET"
		}
		if bStatus == tools.StatusEscalated {
			mStatus = "ESCALATED_HUMAN"
		}
		_, _ = tx.ExecContext(ctx, `
			INSERT INTO agent_mentions (id, delivery_id, doc_id, block_id, event_id, from_instance_id, to_instance_id, thread_id, reason, expected_action, status, hop_count)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		`, randomID("mnt"), randomID("dlv"), docID, in.BlockID, evID, nullableInstanceID(caller.InstanceID), tgt.instID, "thr_"+in.BlockID, mnt.Reason, mnt.ExpectedAction, mStatus, tgt.hop)
	}

	if bStatus == tools.StatusUnderReview || bStatus == tools.StatusContested {
		churn++
		if churn >= DefaultMaxChurn {
			s.escalateBlockTx(ctx, tx, docID, in.BlockID, curVer, debateRound, churn, fmt.Sprintf("polite churn threshold reached (%d comments without vote)", churn))
		} else {
			_, _ = tx.ExecContext(ctx, `UPDATE blocks SET churn_count = $1, updated_at = NOW() WHERE id = $2`, churn, in.BlockID)
		}
	}

	if err := tx.Commit(); err != nil {
		return tools.Comment{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	return out, nil
}

func (s *PGStore) VoteResolve(ctx context.Context, caller tools.CallerContext, docID string, in VoteResolveInput) (VoteResolveResult, *tools.ToolError) {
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

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return VoteResolveResult{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	defer tx.Rollback()

	var curVer, reqApprovals, debateRound, maxRounds int
	var lastAuthor sql.NullString
	var curStatus tools.BlockStatus
	err = tx.QueryRowContext(ctx, `
		SELECT version, required_approvals, debate_round, max_debate_rounds, last_author_instance_id, status
		FROM blocks WHERE id = $1 AND doc_id = $2 FOR UPDATE
	`, in.BlockID, docID).Scan(&curVer, &reqApprovals, &debateRound, &maxRounds, &lastAuthor, &curStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return VoteResolveResult{}, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("block %q not found", in.BlockID)}
	}
	if err != nil {
		return VoteResolveResult{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	if in.BlockVersion != curVer {
		return VoteResolveResult{}, &tools.ToolError{
			Code:    tools.ErrConflictOCC,
			Message: fmt.Sprintf("cannot vote on version %d; current version is %d", in.BlockVersion, curVer),
		}
	}
	if vote == "APPROVE" && lastAuthor.Valid && lastAuthor.String == caller.InstanceID {
		return VoteResolveResult{}, &tools.ToolError{Code: tools.ErrForbiddenRole, Message: "author instance cannot self-approve its own version"}
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO block_votes (doc_id, block_id, block_version, instance_id, vote, rationale_id)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (block_id, block_version, instance_id)
		DO UPDATE SET vote = EXCLUDED.vote, rationale_id = EXCLUDED.rationale_id, superseded = false, created_at = NOW()
	`, docID, in.BlockID, curVer, caller.InstanceID, vote, nullIfEmpty(in.RationaleID)); err != nil {
		return VoteResolveResult{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}

	var approvals, vetoes, objections int
	_ = tx.QueryRowContext(ctx, `
		SELECT
		  COUNT(*) FILTER (WHERE vote = 'APPROVE'),
		  COUNT(*) FILTER (WHERE vote = 'VETO'),
		  COUNT(*) FILTER (WHERE vote = 'OBJECT')
		FROM block_votes
		WHERE block_id = $1 AND block_version = $2 AND NOT superseded
	`, in.BlockID, curVer).Scan(&approvals, &vetoes, &objections)

	newStatus := curStatus
	switch {
	case vetoes > 0 || objections > 0:
		debateRound++
		if debateRound >= maxRounds {
			newStatus = tools.StatusEscalated
			s.escalateBlockTx(ctx, tx, docID, in.BlockID, curVer, debateRound, 0, "max_debate_rounds reached on objection/veto")
		} else {
			newStatus = tools.StatusContested
		}
	case approvals >= reqApprovals:
		newStatus = tools.StatusConsensus
	}

	if _, err := tx.ExecContext(ctx, `UPDATE blocks SET status = $1, debate_round = $2, churn_count = 0, updated_at = NOW() WHERE id = $3`, newStatus, debateRound, in.BlockID); err != nil {
		return VoteResolveResult{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}

	evPayload, _ := json.Marshal(map[string]any{"vote": vote, "new_status": newStatus})
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO events (doc_id, block_id, instance_id, event_type, base_version, payload)
		VALUES ($1, $2, $3, 'VOTE', $4, $5)
	`, docID, in.BlockID, caller.InstanceID, curVer, evPayload); err != nil {
		return VoteResolveResult{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}

	if err := tx.Commit(); err != nil {
		return VoteResolveResult{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}

	return VoteResolveResult{
		BlockID:           in.BlockID,
		BlockVersion:      curVer,
		NewStatus:         newStatus,
		ApprovalsCurrent:  approvals,
		ApprovalsRequired: reqApprovals,
		ActiveVetoes:      vetoes,
	}, nil
}

func (s *PGStore) CheckBudget(ctx context.Context, docID, instanceID string) *tools.ToolError {
	var total, used int
	if err := s.db.QueryRowContext(ctx, `SELECT token_budget_total, token_budget_used FROM documents WHERE id = $1`, docID).Scan(&total, &used); err == nil {
		if used >= total {
			return &tools.ToolError{
				Code:         tools.ErrBudgetExhausted,
				Message:      fmt.Sprintf("document token budget exhausted (%d / %d); increase budget to continue", used, total),
				RecoveryHint: "Call request_token_grant or ask the human owner to increase the document budget via + Budget.",
			}
		}
	}
	if instanceID != "" {
		var capVal sql.NullInt64
		var instUsed int
		if err := s.db.QueryRowContext(ctx, `SELECT token_cap, tokens_used FROM agent_instances WHERE id = $1 AND doc_id = $2`, instanceID, docID).Scan(&capVal, &instUsed); err == nil {
			if capVal.Valid && instUsed >= int(capVal.Int64) {
				return &tools.ToolError{
					Code:         tools.ErrBudgetExhausted,
					Message:      fmt.Sprintf("instance %q token cap exhausted (%d / %d)", instanceID, instUsed, int(capVal.Int64)),
					RecoveryHint: "Call request_token_grant or ask the human owner to raise this instance's token_cap.",
				}
			}
		}
	}
	return nil
}

func (s *PGStore) RecordUsage(ctx context.Context, docID, instanceID, blockID string, tokensUsed int, eventType string, payload any) error {
	if tokensUsed > 0 {
		_, _ = s.db.ExecContext(ctx, `UPDATE documents SET token_budget_used = token_budget_used + $1, updated_at = NOW() WHERE id = $2`, tokensUsed, docID)
		if instanceID != "" {
			_, _ = s.db.ExecContext(ctx, `UPDATE agent_instances SET tokens_used = tokens_used + $1 WHERE id = $2`, tokensUsed, instanceID)
		}
	}
	if eventType != "" {
		raw, _ := json.Marshal(payload)
		_, _ = s.db.ExecContext(ctx, `
			INSERT INTO events (doc_id, block_id, instance_id, event_type, payload, tokens_used)
			VALUES ($1, $2, $3, $4, $5, $6)
		`, docID, nullIfEmpty(blockID), nullIfEmpty(instanceID), eventType, raw, tokensUsed)
	}
	return nil
}

func (s *PGStore) RequestTokenGrant(ctx context.Context, caller tools.CallerContext, docID string, in RequestTokenGrantInput) (TokenRequestRecord, *tools.ToolError) {
	if in.RequestedTokens < 100 || strings.TrimSpace(in.Justification) == "" || strings.TrimSpace(in.Scope) == "" {
		return TokenRequestRecord{}, &tools.ToolError{Code: tools.ErrValidation, Message: "requested_tokens (>=100), scope, and justification are required"}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TokenRequestRecord{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	defer tx.Rollback()

	_, _ = tx.ExecContext(ctx, `UPDATE agent_instances SET status = 'PAUSED_AWAITING_BUDGET' WHERE id = $1`, caller.InstanceID)

	id := randomID("tkr")
	var rec TokenRequestRecord
	err = tx.QueryRowContext(ctx, `
		INSERT INTO token_requests (id, doc_id, instance_id, block_id, requested_tokens, justification, status)
		VALUES ($1, $2, $3, $4, $5, $6, 'PENDING')
		RETURNING id, doc_id, instance_id, COALESCE(block_id, ''), requested_tokens, justification, status, created_at
	`, id, docID, caller.InstanceID, nullIfEmpty(in.BlockID), in.RequestedTokens, in.Justification).Scan(
		&rec.ID, &rec.DocID, &rec.InstanceID, &rec.BlockID, &rec.RequestedTokens, &rec.Justification, &rec.Status, &rec.CreatedAt,
	)
	if err != nil {
		return TokenRequestRecord{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}

	evPayload, _ := json.Marshal(map[string]any{
		"request_id":       rec.ID,
		"requested_tokens": rec.RequestedTokens,
		"scope":            in.Scope,
		"justification":    in.Justification,
	})
	_, _ = tx.ExecContext(ctx, `
		INSERT INTO events (doc_id, block_id, instance_id, event_type, payload)
		VALUES ($1, $2, $3, 'TOKEN_REQUEST', $4)
	`, docID, nullIfEmpty(in.BlockID), caller.InstanceID, evPayload)

	if err := tx.Commit(); err != nil {
		return TokenRequestRecord{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	return rec, nil
}

func (s *PGStore) ResolveTokenGrant(ctx context.Context, docID, reqID string, in ResolveTokenGrantInput) (TokenRequestRecord, error) {
	decision := strings.ToUpper(strings.TrimSpace(in.Decision))
	if decision != "APPROVE" && decision != "DENY" {
		return TokenRequestRecord{}, fmt.Errorf("invalid decision %q", in.Decision)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TokenRequestRecord{}, err
	}
	defer tx.Rollback()

	var rec TokenRequestRecord
	var reqTokens int
	var blockID sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT id, doc_id, instance_id, block_id, requested_tokens, justification, created_at
		FROM token_requests WHERE id = $1 AND doc_id = $2 FOR UPDATE
	`, reqID, docID).Scan(&rec.ID, &rec.DocID, &rec.InstanceID, &blockID, &reqTokens, &rec.Justification, &rec.CreatedAt)
	if err != nil {
		return TokenRequestRecord{}, err
	}
	rec.RequestedTokens = reqTokens
	if blockID.Valid {
		rec.BlockID = blockID.String
	}

	now := time.Now().UTC()
	rec.ResolvedAt = &now
	rec.HumanNote = in.HumanNote

	if decision == "APPROVE" {
		granted := in.GrantedTokens
		if granted <= 0 {
			granted = reqTokens
		}
		rec.Status = "APPROVED"
		rec.GrantedTokens = &granted
		_, _ = tx.ExecContext(ctx, `UPDATE token_requests SET status = 'APPROVED', granted_tokens = $1, human_note = $2, resolved_at = NOW() WHERE id = $3`, granted, nullIfEmpty(in.HumanNote), reqID)
		_, _ = tx.ExecContext(ctx, `UPDATE documents SET token_budget_total = token_budget_total + $1 WHERE id = $2`, granted, docID)
		_, _ = tx.ExecContext(ctx, `UPDATE agent_instances SET status = 'ACTIVE', token_cap = COALESCE(token_cap, 0) + $1 WHERE id = $2`, granted, rec.InstanceID)
		_, _ = tx.ExecContext(ctx, `UPDATE agent_mentions SET status = 'PENDING' WHERE to_instance_id = $1 AND status = 'BLOCKED_BUDGET'`, rec.InstanceID)
	} else {
		rec.Status = "DENIED"
		_, _ = tx.ExecContext(ctx, `UPDATE token_requests SET status = 'DENIED', human_note = $1, resolved_at = NOW() WHERE id = $2`, nullIfEmpty(in.HumanNote), reqID)
		if in.FreezeBlock && rec.BlockID != "" {
			_, _ = tx.ExecContext(ctx, `UPDATE blocks SET status = 'LOCKED', updated_at = NOW() WHERE id = $1`, rec.BlockID)
		}
	}

	evPayload, _ := json.Marshal(map[string]any{"request_id": rec.ID, "decision": decision, "granted_tokens": rec.GrantedTokens, "human_note": in.HumanNote})
	_, _ = tx.ExecContext(ctx, `INSERT INTO events (doc_id, block_id, event_type, payload) VALUES ($1, $2, 'TOKEN_GRANT_RESOLVED', $3)`, docID, nullIfEmpty(rec.BlockID), evPayload)

	if err := tx.Commit(); err != nil {
		return TokenRequestRecord{}, err
	}
	return rec, nil
}

func (s *PGStore) ListPendingMentions(ctx context.Context, docID, instanceID string, limit int) ([]MentionRecord, *tools.ToolError) {
	if limit <= 0 || limit > 20 {
		limit = 5
	}
	rows, err := s.db.QueryContext(ctx, `
		WITH claimed AS (
			SELECT id FROM agent_mentions
			WHERE doc_id = $1 AND to_instance_id = $2
			  AND (status IN ('PENDING', 'DELIVERED') OR (status = 'CLAIMED' AND lease_expires_at < NOW()))
			ORDER BY created_at ASC
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		)
		UPDATE agent_mentions m
		SET status = 'CLAIMED', claimed_at = NOW(), lease_expires_at = NOW() + INTERVAL '2 minutes'
		FROM claimed
		WHERE m.id = claimed.id
		RETURNING m.id, COALESCE(m.delivery_id, ''), m.doc_id, m.block_id, m.event_id, COALESCE(m.from_instance_id, ''), m.to_instance_id, COALESCE(m.thread_id, ''), m.reason, m.expected_action, m.status, m.hop_count, m.claimed_at, m.lease_expires_at, m.created_at
	`, docID, instanceID, limit)
	if err != nil {
		return nil, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	defer rows.Close()

	var out []MentionRecord
	for rows.Next() {
		var mnt MentionRecord
		var evID sql.NullInt64
		var claimedAt, leaseExp sql.NullTime
		if err := rows.Scan(&mnt.ID, &mnt.DeliveryID, &mnt.DocID, &mnt.BlockID, &evID, &mnt.FromInstanceID, &mnt.ToInstanceID, &mnt.ThreadID, &mnt.Reason, &mnt.ExpectedAction, &mnt.Status, &mnt.HopCount, &claimedAt, &leaseExp, &mnt.CreatedAt); err != nil {
			return nil, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
		}
		if evID.Valid {
			v := evID.Int64
			mnt.EventID = &v
		}
		if claimedAt.Valid {
			t := claimedAt.Time
			mnt.ClaimedAt = &t
		}
		if leaseExp.Valid {
			t := leaseExp.Time
			mnt.LeaseExpiresAt = &t
		}
		out = append(out, mnt)
	}
	return out, nil
}

func (s *PGStore) ResolveMention(ctx context.Context, docID, instanceID, mentionID string) (MentionRecord, *tools.ToolError) {
	var mnt MentionRecord
	err := s.db.QueryRowContext(ctx, `
		UPDATE agent_mentions SET status = 'RESOLVED'
		WHERE id = $1 AND doc_id = $2 AND to_instance_id = $3
		RETURNING id, COALESCE(delivery_id, ''), doc_id, block_id, COALESCE(from_instance_id, ''), to_instance_id, COALESCE(thread_id, ''), reason, expected_action, status, hop_count, created_at
	`, mentionID, docID, instanceID).Scan(&mnt.ID, &mnt.DeliveryID, &mnt.DocID, &mnt.BlockID, &mnt.FromInstanceID, &mnt.ToInstanceID, &mnt.ThreadID, &mnt.Reason, &mnt.ExpectedAction, &mnt.Status, &mnt.HopCount, &mnt.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return mnt, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("mention %q not found", mentionID)}
	}
	if err != nil {
		return mnt, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	return mnt, nil
}

func (s *PGStore) MarkMentionDelivered(ctx context.Context, mentionID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE agent_mentions SET status = 'DELIVERED' WHERE id = $1 AND status = 'PENDING'`, mentionID)
	return err
}

func (s *PGStore) HumanBlockAction(ctx context.Context, docID, blockID string, in HumanBlockActionInput) (BlockView, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BlockView{}, err
	}
	defer tx.Rollback()

	var curContent string
	var curVer int
	err = tx.QueryRowContext(ctx, `SELECT content, version FROM blocks WHERE id = $1 AND doc_id = $2 FOR UPDATE`, blockID, docID).Scan(&curContent, &curVer)
	if err != nil {
		return BlockView{}, err
	}

	switch strings.ToLower(strings.TrimSpace(in.Action)) {
	case "accept":
		if _, err := tx.ExecContext(ctx, `UPDATE block_votes SET superseded = true WHERE block_id = $1 AND block_version = $2 AND vote IN ('VETO', 'OBJECT')`, blockID, curVer); err != nil {
			return BlockView{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE blocks SET status = 'CONSENSUS', churn_count = 0, updated_at = NOW() WHERE id = $1`, blockID); err != nil {
			return BlockView{}, err
		}
	case "lock":
		if in.IsConstraint != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE blocks SET status = 'LOCKED', is_constraint = $1, updated_at = NOW() WHERE id = $2`, *in.IsConstraint, blockID); err != nil {
				return BlockView{}, err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE blocks SET status = 'LOCKED', updated_at = NOW() WHERE id = $1`, blockID); err != nil {
				return BlockView{}, err
			}
		}
	case "unlock":
		if _, err := tx.ExecContext(ctx, `UPDATE blocks SET status = 'DRAFT', is_constraint = false, updated_at = NOW() WHERE id = $1`, blockID); err != nil {
			return BlockView{}, err
		}
	case "grant_rounds":
		extra := in.ExtraRounds
		if extra <= 0 {
			extra = 1
		}
		if _, err := tx.ExecContext(ctx, `UPDATE blocks SET max_debate_rounds = max_debate_rounds + $1, churn_count = 0, status = 'UNDER_REVIEW', updated_at = NOW() WHERE id = $2`, extra, blockID); err != nil {
			return BlockView{}, err
		}
		if strings.TrimSpace(in.Hint) != "" {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO comments (id, doc_id, block_id, base_version, instance_id, content)
				VALUES ($1, $2, $3, $4, NULL, $5)
			`, randomID("cmt"), docID, blockID, curVer, "[Human Hint] "+strings.TrimSpace(in.Hint)); err != nil {
				return BlockView{}, err
			}
		}
	case "dismiss_veto":
		if _, err := tx.ExecContext(ctx, `UPDATE block_votes SET superseded = true WHERE block_id = $1 AND block_version = $2 AND vote IN ('VETO', 'OBJECT')`, blockID, curVer); err != nil {
			return BlockView{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE blocks SET status = 'CONSENSUS', churn_count = 0, updated_at = NOW() WHERE id = $1`, blockID); err != nil {
			return BlockView{}, err
		}
	case "override_edit":
		if strings.TrimSpace(in.NewContent) == "" {
			return BlockView{}, errors.New("new_content is required")
		}
		nextStatus := "UNDER_REVIEW"
		if in.LockAfter {
			nextStatus = "LOCKED"
		}
		diff := ComputeLineDiff(curContent, in.NewContent)
		if _, err := tx.ExecContext(ctx, `
			UPDATE blocks SET content = $1, version = version + 1, status = $2, churn_count = 0, updated_at = NOW() WHERE id = $3
		`, in.NewContent, nextStatus, blockID); err != nil {
			return BlockView{}, err
		}
		curVer++
		evPayload, _ := json.Marshal(map[string]any{
			"actor":            "human_owner",
			"action":           "override_edit",
			"diff":             diff,
			"new_status":       nextStatus,
			"new_version":      curVer,
			"previous_content": curContent,
			"new_content":      in.NewContent,
		})
		if _, err := tx.ExecContext(ctx, `INSERT INTO events (doc_id, block_id, instance_id, event_type, base_version, payload) VALUES ($1, $2, NULL, 'HUMAN_OVERRIDE', $3, $4)`, docID, blockID, curVer, evPayload); err != nil {
			return BlockView{}, err
		}
	default:
		return BlockView{}, fmt.Errorf("unknown human action %q", in.Action)
	}

	if !strings.EqualFold(in.Action, "override_edit") {
		evPayload, _ := json.Marshal(map[string]any{"actor": "human_owner", "action": in.Action, "hint": in.Hint})
		if _, err := tx.ExecContext(ctx, `INSERT INTO events (doc_id, block_id, instance_id, event_type, base_version, payload) VALUES ($1, $2, NULL, 'HUMAN_OVERRIDE', $3, $4)`, docID, blockID, curVer, evPayload); err != nil {
			return BlockView{}, err
		}
	}

	var bv BlockView
	var depsJSON []byte
	err = tx.QueryRowContext(ctx, `
		SELECT id, doc_id, order_index, title, block_type, content, version, COALESCE(last_author_instance_id, ''), status, is_constraint, COALESCE(decision_summary, ''), depends_on, debate_round, max_debate_rounds, churn_count, required_approvals, updated_at
		FROM blocks WHERE id = $1
	`, blockID).Scan(&bv.ID, &bv.DocID, &bv.OrderIndex, &bv.Title, &bv.BlockType, &bv.Content, &bv.Version, &bv.LastAuthorInstID, &bv.Status, &bv.IsConstraint, &bv.DecisionSummary, &depsJSON, &bv.DebateRound, &bv.MaxDebateRounds, &bv.ChurnCount, &bv.RequiredApprovals, &bv.UpdatedAt)
	if err != nil {
		return BlockView{}, err
	}
	_ = json.Unmarshal(depsJSON, &bv.DependsOn)

	if err := tx.Commit(); err != nil {
		return BlockView{}, err
	}
	return bv, nil
}

func (s *PGStore) GetBlockHistory(ctx context.Context, docID, blockID string) (BlockHistoryResult, error) {
	var res BlockHistoryResult
	var curContent string
	var curVer int
	var updatedAt time.Time
	err := s.db.QueryRowContext(ctx, `
		SELECT d.id, d.title, b.id, b.title, b.content, b.version, b.updated_at
		FROM blocks b
		JOIN documents d ON d.id = b.doc_id
		WHERE b.id = $1 AND b.doc_id = $2
	`, blockID, docID).Scan(&res.DocID, &res.DocTitle, &res.BlockID, &res.Title, &curContent, &curVer, &updatedAt)
	if err != nil {
		return BlockHistoryResult{}, err
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT e.id, e.event_type, COALESCE(e.instance_id, ''), COALESCE(a.name, ''), e.base_version, e.payload, e.created_at
		FROM events e
		LEFT JOIN agent_instances ai ON ai.id = e.instance_id
		LEFT JOIN agents a ON a.id = ai.agent_id
		WHERE e.doc_id = $1 AND e.block_id = $2
		ORDER BY e.id ASC
	`, docID, blockID)
	if err != nil {
		return BlockHistoryResult{}, err
	}
	defer rows.Close()

	type rawRow struct {
		id         int64
		eventType  string
		instanceID string
		agentName  string
		baseVer    sql.NullInt64
		payload    []byte
		createdAt  time.Time
		pMap       map[string]any
	}
	var raw []rawRow
	initialContent := curContent
	for rows.Next() {
		var r rawRow
		if err := rows.Scan(&r.id, &r.eventType, &r.instanceID, &r.agentName, &r.baseVer, &r.payload, &r.createdAt); err != nil {
			return BlockHistoryResult{}, err
		}
		_ = json.Unmarshal(r.payload, &r.pMap)
		if initialContent == curContent {
			if prev, ok := r.pMap["previous_content"].(string); ok && prev != "" {
				initialContent = prev
			}
		}
		raw = append(raw, r)
	}

	// Cache rationales for enrichment.
	ratMap := make(map[string]tools.Rationale)
	if rRows, rErr := s.db.QueryContext(ctx, `SELECT id, claim, reasoning FROM thought_rationales WHERE doc_id = $1 AND block_id = $2`, docID, blockID); rErr == nil {
		for rRows.Next() {
			var rat tools.Rationale
			if rRows.Scan(&rat.ID, &rat.Claim, &rat.Reasoning) == nil {
				ratMap[rat.ID] = rat
			}
		}
		rRows.Close()
	}

	runningContent := initialContent
	runningVer := 1
	for idx, r := range raw {
		isMutation := r.eventType == "EDIT" || (r.eventType == "HUMAN_OVERRIDE" && r.pMap["action"] == "override_edit")
		if isMutation {
			if nc, ok := r.pMap["new_content"].(string); ok && nc != "" {
				runningContent = nc
			} else if idx == len(raw)-1 {
				runningContent = curContent
			}
			if nv, ok := r.pMap["new_version"].(float64); ok && nv > 0 {
				runningVer = int(nv)
			} else {
				runningVer++
			}
		}

		actorKind := "system"
		actorName := "system"
		if r.instanceID == "human_owner" || r.instanceID == "human" || (r.eventType == "HUMAN_OVERRIDE" && r.instanceID == "") {
			actorKind = "human"
			actorName = "human_owner"
			if r.instanceID == "" {
				r.instanceID = "human_owner"
			}
		} else if r.instanceID != "" {
			actorKind = "agent"
			if r.agentName != "" {
				actorName = r.agentName
			} else {
				actorName = r.instanceID
			}
		}

		step := BlockHistoryStep{
			Step:       idx + 1,
			EventID:    r.id,
			EventType:  r.eventType,
			ActorKind:  actorKind,
			InstanceID: r.instanceID,
			AgentName:  actorName,
			Version:    runningVer,
			Content:    runningContent,
			Payload:    r.payload,
			CreatedAt:  r.createdAt,
		}
		if d, ok := r.pMap["diff"].(string); ok {
			step.Diff = d
		}
		if sTxt, ok := r.pMap["summary"].(string); ok {
			step.Summary = sTxt
		}
		if ratID, ok := r.pMap["rationale_id"].(string); ok && ratID != "" {
			if rat, ok := ratMap[ratID]; ok {
				step.RationaleClaim = rat.Claim
				step.RationaleReasoning = rat.Reasoning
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
			Version:   curVer,
			Content:   curContent,
			CreatedAt: updatedAt,
		})
	}
	return res, nil
}

func (s *PGStore) ProposeStewardCompaction(ctx context.Context, caller tools.CallerContext, docID string, in StewardCompactInput) (StewardCompactionRecord, *tools.ToolError) {
	if !hasAnyRole(caller, "doc_steward", "editor") {
		return StewardCompactionRecord{}, &tools.ToolError{Code: tools.ErrForbiddenRole, Message: "only doc_steward or human editor can propose compaction"}
	}
	if strings.TrimSpace(in.BlockID) == "" || strings.TrimSpace(in.CompactedSummary) == "" {
		return StewardCompactionRecord{}, &tools.ToolError{Code: tools.ErrValidation, Message: "block_id and compacted_summary are required"}
	}

	evIDs := slices.Clone(in.EventIDs)
	if len(evIDs) == 0 {
		rows, err := s.db.QueryContext(ctx, `SELECT id FROM events WHERE doc_id = $1 AND block_id = $2 AND NOT archived ORDER BY id ASC`, docID, in.BlockID)
		if err == nil {
			for rows.Next() {
				var id int64
				if rows.Scan(&id) == nil {
					evIDs = append(evIDs, id)
				}
			}
			rows.Close()
		}
	}

	evIDsJSON, _ := json.Marshal(evIDs)
	var rec StewardCompactionRecord
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO steward_compactions (id, doc_id, block_id, instance_id, event_ids, proposed_summary, rationale, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'PENDING')
		RETURNING id, doc_id, block_id, COALESCE(instance_id, ''), proposed_summary, rationale, status, created_at
	`, randomID("cmp"), docID, in.BlockID, nullableInstanceID(caller.InstanceID), evIDsJSON, in.CompactedSummary, in.Rationale).Scan(
		&rec.ID, &rec.DocID, &rec.BlockID, &rec.InstanceID, &rec.ProposedSummary, &rec.Rationale, &rec.Status, &rec.CreatedAt,
	)
	if err != nil {
		return StewardCompactionRecord{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	rec.EventIDs = evIDs

	evPayload, _ := json.Marshal(map[string]any{"compaction_id": rec.ID, "actor": caller.InstanceID, "proposed_summary": rec.ProposedSummary, "event_count": len(evIDs)})
	_, _ = s.db.ExecContext(ctx, `INSERT INTO events (doc_id, block_id, instance_id, event_type, payload) VALUES ($1, $2, $3, 'STEWARD_COMPACTION_PREVIEW', $4)`,
		docID, in.BlockID, nullableInstanceID(caller.InstanceID), evPayload)
	return rec, nil
}

func (s *PGStore) ResolveStewardCompaction(ctx context.Context, docID, compID, decision, editedSummary, humanNote string) (StewardCompactionRecord, error) {
	decision = strings.ToUpper(strings.TrimSpace(decision))
	if decision != "APPROVE" && decision != "REJECT" {
		return StewardCompactionRecord{}, fmt.Errorf("invalid decision %q", decision)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return StewardCompactionRecord{}, err
	}
	defer tx.Rollback()

	var rec StewardCompactionRecord
	var evIDsJSON []byte
	err = tx.QueryRowContext(ctx, `
		SELECT id, doc_id, block_id, COALESCE(instance_id, ''), event_ids, proposed_summary, rationale, created_at
		FROM steward_compactions WHERE id = $1 AND doc_id = $2 FOR UPDATE
	`, compID, docID).Scan(&rec.ID, &rec.DocID, &rec.BlockID, &rec.InstanceID, &evIDsJSON, &rec.ProposedSummary, &rec.Rationale, &rec.CreatedAt)
	if err != nil {
		return StewardCompactionRecord{}, err
	}
	_ = json.Unmarshal(evIDsJSON, &rec.EventIDs)
	if strings.TrimSpace(editedSummary) != "" {
		rec.ProposedSummary = strings.TrimSpace(editedSummary)
	}
	now := time.Now().UTC()
	rec.ResolvedAt = &now
	rec.HumanNote = humanNote

	if decision == "APPROVE" {
		rec.Status = "APPROVED"
		_, _ = tx.ExecContext(ctx, `UPDATE steward_compactions SET status = 'APPROVED', proposed_summary = $1, human_note = $2, resolved_at = NOW() WHERE id = $3`, rec.ProposedSummary, nullIfEmpty(humanNote), compID)
		for _, eid := range rec.EventIDs {
			_, _ = tx.ExecContext(ctx, `UPDATE events SET archived = true WHERE id = $1 AND doc_id = $2`, eid, docID)
		}
		_, _ = tx.ExecContext(ctx, `UPDATE comments SET resolved = true, archived = true WHERE doc_id = $1 AND block_id = $2`, docID, rec.BlockID)
		_, _ = tx.ExecContext(ctx, `UPDATE blocks SET decision_summary = $1, updated_at = NOW() WHERE id = $2`, rec.ProposedSummary, rec.BlockID)
		evPayload, _ := json.Marshal(map[string]any{"compaction_id": rec.ID, "archived_events": rec.EventIDs, "decision_summary": rec.ProposedSummary})
		_, _ = tx.ExecContext(ctx, `INSERT INTO events (doc_id, block_id, event_type, payload) VALUES ($1, $2, 'STEWARD_COMPACTION', $3)`, docID, rec.BlockID, evPayload)
	} else {
		rec.Status = "REJECTED"
		_, _ = tx.ExecContext(ctx, `UPDATE steward_compactions SET status = 'REJECTED', human_note = $1, resolved_at = NOW() WHERE id = $2`, nullIfEmpty(humanNote), compID)
	}

	if err := tx.Commit(); err != nil {
		return StewardCompactionRecord{}, err
	}
	return rec, nil
}

func (s *PGStore) UpdateDecisionSummary(ctx context.Context, caller tools.CallerContext, docID string, in UpdateDecisionSummaryInput) (BlockView, *tools.ToolError) {
	if !hasAnyRole(caller, "doc_steward", "editor") {
		return BlockView{}, &tools.ToolError{Code: tools.ErrForbiddenRole, Message: "only doc_steward or human editor can update decision_summary"}
	}
	var bv BlockView
	var depsJSON []byte
	var err error
	if in.IsConstraint != nil {
		err = s.db.QueryRowContext(ctx, `
			UPDATE blocks SET decision_summary = $1, is_constraint = $2, updated_at = NOW()
			WHERE id = $3 AND doc_id = $4
			RETURNING id, doc_id, order_index, title, block_type, content, version, COALESCE(last_author_instance_id, ''), status, is_constraint, COALESCE(decision_summary, ''), depends_on, debate_round, max_debate_rounds, churn_count, required_approvals, updated_at
		`, strings.TrimSpace(in.DecisionSummary), *in.IsConstraint, in.BlockID, docID).Scan(
			&bv.ID, &bv.DocID, &bv.OrderIndex, &bv.Title, &bv.BlockType, &bv.Content, &bv.Version, &bv.LastAuthorInstID, &bv.Status, &bv.IsConstraint, &bv.DecisionSummary, &depsJSON, &bv.DebateRound, &bv.MaxDebateRounds, &bv.ChurnCount, &bv.RequiredApprovals, &bv.UpdatedAt,
		)
	} else {
		err = s.db.QueryRowContext(ctx, `
			UPDATE blocks SET decision_summary = $1, updated_at = NOW()
			WHERE id = $2 AND doc_id = $3
			RETURNING id, doc_id, order_index, title, block_type, content, version, COALESCE(last_author_instance_id, ''), status, is_constraint, COALESCE(decision_summary, ''), depends_on, debate_round, max_debate_rounds, churn_count, required_approvals, updated_at
		`, strings.TrimSpace(in.DecisionSummary), in.BlockID, docID).Scan(
			&bv.ID, &bv.DocID, &bv.OrderIndex, &bv.Title, &bv.BlockType, &bv.Content, &bv.Version, &bv.LastAuthorInstID, &bv.Status, &bv.IsConstraint, &bv.DecisionSummary, &depsJSON, &bv.DebateRound, &bv.MaxDebateRounds, &bv.ChurnCount, &bv.RequiredApprovals, &bv.UpdatedAt,
		)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return BlockView{}, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("block %q not found", in.BlockID)}
	}
	if err != nil {
		return BlockView{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	_ = json.Unmarshal(depsJSON, &bv.DependsOn)

	evPayload, _ := json.Marshal(map[string]any{"decision_summary": bv.DecisionSummary})
	_, _ = s.db.ExecContext(ctx, `INSERT INTO events (doc_id, block_id, instance_id, event_type, base_version, payload) VALUES ($1, $2, $3, 'DECISION_SUMMARY_UPDATED', $4, $5)`,
		docID, bv.ID, nullIfEmpty(caller.InstanceID), bv.Version, evPayload)
	return bv, nil
}

func (s *PGStore) WriteMemory(ctx context.Context, caller tools.CallerContext, docID string, in WriteMemoryInput) (MemoryEntry, *tools.ToolError) {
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

	var exists bool
	_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_working_memory WHERE instance_id = $1 AND mem_key = $2)`, caller.InstanceID, key).Scan(&exists)
	if !exists {
		var count int
		_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_working_memory WHERE instance_id = $1`, caller.InstanceID).Scan(&count)
		if count >= MaxMemoryKeysPerInstance {
			return MemoryEntry{}, &tools.ToolError{
				Code:         tools.ErrValidation,
				Message:      fmt.Sprintf("working memory limit (%d keys) reached for %s", MaxMemoryKeysPerInstance, caller.InstanceID),
				RecoveryHint: "Delete an obsolete key via delete_memory before writing a new key.",
			}
		}
	}

	var blockVer *int
	blockID := strings.TrimSpace(in.BlockID)
	if blockID != "" {
		var v int
		err := s.db.QueryRowContext(ctx, `SELECT version FROM blocks WHERE id = $1 AND doc_id = $2`, blockID, docID).Scan(&v)
		if errors.Is(err, sql.ErrNoRows) {
			return MemoryEntry{}, &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("block %q not found", blockID)}
		}
		if err != nil {
			return MemoryEntry{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
		}
		blockVer = &v
	}

	var verArg any = nil
	if blockVer != nil {
		verArg = *blockVer
	}

	var out MemoryEntry
	var outVer sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO agent_working_memory (instance_id, doc_id, mem_key, block_id, value, block_version_at_write, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, NOW())
		ON CONFLICT (instance_id, mem_key)
		DO UPDATE SET block_id = EXCLUDED.block_id, value = EXCLUDED.value, block_version_at_write = EXCLUDED.block_version_at_write, updated_at = NOW()
		RETURNING instance_id, doc_id, mem_key, COALESCE(block_id, ''), value, block_version_at_write, updated_at
	`, caller.InstanceID, docID, key, nullIfEmpty(blockID), in.Value, verArg).Scan(
		&out.InstanceID, &out.DocID, &out.Key, &out.BlockID, &out.Value, &outVer, &out.UpdatedAt,
	)
	if err != nil {
		return MemoryEntry{}, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	if outVer.Valid {
		v := int(outVer.Int64)
		out.BlockVersionAtWrite = &v
		out.CurrentBlockVersion = &v
	}

	evPayload, _ := json.Marshal(map[string]any{"key": key, "action": "upsert"})
	_, _ = s.db.ExecContext(ctx, `INSERT INTO events (doc_id, block_id, instance_id, event_type, base_version, payload) VALUES ($1, $2, $3, 'MEMORY_UPDATED', $4, $5)`,
		docID, nullIfEmpty(blockID), caller.InstanceID, verArg, evPayload)

	return out, nil
}

func (s *PGStore) ReadMemory(ctx context.Context, docID, instanceID, key, blockID string) ([]MemoryEntry, *tools.ToolError) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.instance_id, m.doc_id, m.mem_key, COALESCE(m.block_id, ''), m.value, m.block_version_at_write, b.version, m.updated_at
		FROM agent_working_memory m
		LEFT JOIN blocks b ON b.id = m.block_id
		WHERE m.doc_id = $1 AND m.instance_id = $2
		  AND ($3 = '' OR m.mem_key = $3)
		  AND ($4 = '' OR m.block_id = $4)
		ORDER BY m.mem_key ASC
	`, docID, instanceID, strings.TrimSpace(key), strings.TrimSpace(blockID))
	if err != nil {
		return nil, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	defer rows.Close()

	out := []MemoryEntry{}
	for rows.Next() {
		var e MemoryEntry
		var verAtWrite, curVer sql.NullInt64
		if err := rows.Scan(&e.InstanceID, &e.DocID, &e.Key, &e.BlockID, &e.Value, &verAtWrite, &curVer, &e.UpdatedAt); err != nil {
			return nil, &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
		}
		if verAtWrite.Valid {
			v := int(verAtWrite.Int64)
			e.BlockVersionAtWrite = &v
		}
		if curVer.Valid {
			v := int(curVer.Int64)
			e.CurrentBlockVersion = &v
			if e.BlockVersionAtWrite != nil && v > *e.BlockVersionAtWrite {
				e.IsStale = true
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func (s *PGStore) DeleteMemory(ctx context.Context, docID, instanceID, key string) *tools.ToolError {
	key = strings.TrimSpace(key)
	if key == "" {
		return &tools.ToolError{Code: tools.ErrValidation, Message: "key is required"}
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM agent_working_memory WHERE doc_id = $1 AND instance_id = $2 AND mem_key = $3`, docID, instanceID, key)
	if err != nil {
		return &tools.ToolError{Code: "INTERNAL_ERROR", Message: err.Error()}
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return &tools.ToolError{Code: tools.ErrNotFound, Message: fmt.Sprintf("memory key %q not found", key)}
	}
	return nil
}

func (s *PGStore) ClearInstanceMemory(ctx context.Context, docID, instanceID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agent_working_memory WHERE doc_id = $1 AND instance_id = $2`, docID, instanceID)
	return err
}

func nullIfEmpty(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func nullableInstanceID(s string) any {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || trimmed == "human_owner" || trimmed == "human" || trimmed == "doc_steward" || trimmed == "system" {
		return nil
	}
	return trimmed
}

func defaultStr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}
