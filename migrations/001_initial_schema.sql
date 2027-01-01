-- AntOrc v0.1 Complete PostgreSQL Schema (Phases 2-5)
-- Idempotent migration supporting fresh installs and upgrades from Phase 2 volumes.

CREATE EXTENSION IF NOT EXISTS "uuid-ossp";

DO $$ BEGIN
    CREATE TYPE block_status AS ENUM (
        'DRAFT', 'UNDER_REVIEW', 'CONTESTED', 'CONSENSUS', 'ESCALATED', 'LOCKED'
    );
EXCEPTION WHEN duplicate_object THEN NULL;
END $$;

DO $$ BEGIN
    CREATE TYPE agent_instance_status AS ENUM (
        'PENDING', 'ACTIVE', 'PAUSED', 'PAUSED_AWAITING_BUDGET', 'REVOKED'
    );
EXCEPTION WHEN duplicate_object THEN NULL;
END $$;

DO $$ BEGIN
    CREATE TYPE vote_type AS ENUM (
        'APPROVE', 'OBJECT', 'VETO', 'ABSTAIN'
    );
EXCEPTION WHEN duplicate_object THEN NULL;
END $$;

DO $$ BEGIN
    CREATE TYPE mention_status AS ENUM (
        'PENDING', 'DELIVERED', 'CLAIMED', 'RESOLVED', 'BLOCKED_BUDGET', 'ESCALATED_HUMAN'
    );
EXCEPTION WHEN duplicate_object THEN NULL;
END $$;

DO $$ BEGIN
    CREATE TYPE token_request_status AS ENUM (
        'PENDING', 'APPROVED', 'DENIED'
    );
EXCEPTION WHEN duplicate_object THEN NULL;
END $$;

-- 1. Documents (Projects)
CREATE TABLE IF NOT EXISTS documents (
    id TEXT PRIMARY KEY DEFAULT 'doc_' || substr(md5(random()::text), 1, 12),
    title TEXT NOT NULL,
    goal TEXT NOT NULL,
    token_budget_total INT NOT NULL DEFAULT 200000,
    token_budget_used INT NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT 'ACTIVE',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- 2. Model Configs
CREATE TABLE IF NOT EXISTS model_configs (
    id TEXT PRIMARY KEY DEFAULT 'mdl_' || substr(md5(random()::text), 1, 12),
    name TEXT NOT NULL,
    provider TEXT NOT NULL,
    model_name TEXT NOT NULL,
    base_url TEXT NOT NULL,
    api_key_ref TEXT,
    capabilities JSONB NOT NULL DEFAULT '{}'::jsonb,
    pricing_per_1m JSONB NOT NULL DEFAULT '{"input": 0.0, "output": 0.0}'::jsonb,
    fallback_model_id TEXT REFERENCES model_configs(id),
    status TEXT NOT NULL DEFAULT 'ACTIVE',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- 3. Agents (Templates)
CREATE TABLE IF NOT EXISTS agents (
    id TEXT PRIMARY KEY DEFAULT 'agt_' || substr(md5(random()::text), 1, 12),
    name TEXT NOT NULL,
    role TEXT NOT NULL,
    expertise_tags JSONB NOT NULL DEFAULT '[]'::jsonb,
    description TEXT NOT NULL,
    capabilities JSONB NOT NULL DEFAULT '[]'::jsonb,
    default_model_config_id TEXT REFERENCES model_configs(id),
    transport_mode TEXT NOT NULL DEFAULT 'PULL_MCP',
    push_endpoint_url TEXT,
    push_auth_secret_ref TEXT,
    push_timeout_ms INT NOT NULL DEFAULT 5000,
    push_retry_max INT NOT NULL DEFAULT 3,
    default_permissions JSONB NOT NULL DEFAULT '["commenter"]'::jsonb,
    system_prompt TEXT NOT NULL DEFAULT '',
    created_by_human BOOLEAN NOT NULL DEFAULT true,
    status TEXT NOT NULL DEFAULT 'ACTIVE',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_push_endpoint CHECK (
        transport_mode NOT IN ('PUSH_WEBHOOK', 'PUSH_SSE', 'PUSH_WS')
        OR push_endpoint_url IS NOT NULL
    )
);
ALTER TABLE agents ADD COLUMN IF NOT EXISTS system_prompt TEXT NOT NULL DEFAULT '';

-- 4. Agent Instances (Single-Project Runtimes)
CREATE TABLE IF NOT EXISTS agent_instances (
    id TEXT PRIMARY KEY DEFAULT 'inst_' || substr(md5(random()::text), 1, 12),
    agent_id TEXT NOT NULL REFERENCES agents(id),
    model_config_id TEXT NOT NULL REFERENCES model_configs(id),
    doc_id TEXT NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
    onboarded_by_human BOOLEAN NOT NULL DEFAULT false,
    role TEXT NOT NULL,
    allowed_blocks JSONB DEFAULT NULL,
    token_cap INT DEFAULT NULL,
    tokens_used INT NOT NULL DEFAULT 0,
    max_steps_per_turn INT NOT NULL DEFAULT 8,
    block_max_steps JSONB NOT NULL DEFAULT '{}'::jsonb,
    review_mode TEXT NOT NULL DEFAULT 'INFORMED',
    push_endpoint_override TEXT DEFAULT NULL,
    status agent_instance_status NOT NULL DEFAULT 'PENDING',
    api_token_hash TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_instance_doc UNIQUE (id, doc_id),
    CONSTRAINT uq_api_token_hash UNIQUE (api_token_hash)
);
ALTER TABLE agent_instances ADD COLUMN IF NOT EXISTS tokens_used INT NOT NULL DEFAULT 0;
ALTER TABLE agent_instances ADD COLUMN IF NOT EXISTS review_mode TEXT NOT NULL DEFAULT 'INFORMED';
ALTER TABLE agent_instances ADD COLUMN IF NOT EXISTS max_steps_per_turn INT NOT NULL DEFAULT 8;
ALTER TABLE agent_instances ADD COLUMN IF NOT EXISTS block_max_steps JSONB NOT NULL DEFAULT '{}'::jsonb;

-- 5. Blocks (OCC Target)
CREATE TABLE IF NOT EXISTS blocks (
    id TEXT PRIMARY KEY DEFAULT 'blk_' || substr(md5(random()::text), 1, 12),
    doc_id TEXT NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
    parent_id TEXT REFERENCES blocks(id) ON DELETE SET NULL,
    order_index INT NOT NULL DEFAULT 0,
    title TEXT NOT NULL DEFAULT '',
    block_type TEXT NOT NULL DEFAULT 'PARAGRAPH',
    content TEXT NOT NULL DEFAULT '',
    version INT NOT NULL DEFAULT 1,
    last_author_instance_id TEXT REFERENCES agent_instances(id) ON DELETE SET NULL,
    debate_round INT NOT NULL DEFAULT 0,
    max_debate_rounds INT NOT NULL DEFAULT 3,
    required_approvals INT NOT NULL DEFAULT 1,
    is_constraint BOOLEAN NOT NULL DEFAULT false,
    decision_summary TEXT DEFAULT NULL,
    depends_on JSONB NOT NULL DEFAULT '[]'::jsonb,
    churn_count INT NOT NULL DEFAULT 0,
    status block_status NOT NULL DEFAULT 'DRAFT',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
ALTER TABLE blocks ADD COLUMN IF NOT EXISTS depends_on JSONB NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE blocks ADD COLUMN IF NOT EXISTS churn_count INT NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS idx_blocks_doc_order ON blocks(doc_id, order_index);

-- 6. Events (Immutable Audit Log)
CREATE TABLE IF NOT EXISTS events (
    id BIGSERIAL PRIMARY KEY,
    doc_id TEXT NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
    block_id TEXT REFERENCES blocks(id) ON DELETE SET NULL,
    instance_id TEXT REFERENCES agent_instances(id) ON DELETE SET NULL,
    event_type TEXT NOT NULL,
    base_version INT DEFAULT NULL,
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    tokens_used INT NOT NULL DEFAULT 0,
    archived BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
ALTER TABLE events ADD COLUMN IF NOT EXISTS archived BOOLEAN NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS idx_events_doc_block ON events(doc_id, block_id, id DESC);

-- 7. Thought Rationales
CREATE TABLE IF NOT EXISTS thought_rationales (
    id TEXT PRIMARY KEY DEFAULT 'rat_' || substr(md5(random()::text), 1, 12),
    doc_id TEXT NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
    block_id TEXT NOT NULL REFERENCES blocks(id) ON DELETE CASCADE,
    event_id BIGINT REFERENCES events(id) ON DELETE SET NULL,
    instance_id TEXT NOT NULL REFERENCES agent_instances(id),
    claim VARCHAR(280) NOT NULL,
    reasoning TEXT NOT NULL,
    evidence JSONB NOT NULL DEFAULT '[]'::jsonb,
    alternatives_rejected JSONB NOT NULL DEFAULT '[]'::jsonb,
    confidence NUMERIC(3,2) NOT NULL DEFAULT 1.0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_rationales_block ON thought_rationales(doc_id, block_id, created_at DESC);

-- 8. Comments
CREATE TABLE IF NOT EXISTS comments (
    id TEXT PRIMARY KEY DEFAULT 'cmt_' || substr(md5(random()::text), 1, 12),
    doc_id TEXT NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
    block_id TEXT NOT NULL REFERENCES blocks(id) ON DELETE CASCADE,
    event_id BIGINT REFERENCES events(id) ON DELETE SET NULL,
    base_version INT NOT NULL,
    instance_id TEXT REFERENCES agent_instances(id) ON DELETE SET NULL,
    content TEXT NOT NULL,
    quoted_anchor TEXT DEFAULT NULL,
    rationale_id TEXT REFERENCES thought_rationales(id) ON DELETE SET NULL,
    mentions JSONB NOT NULL DEFAULT '[]'::jsonb,
    resolved BOOLEAN NOT NULL DEFAULT false,
    archived BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
ALTER TABLE comments ADD COLUMN IF NOT EXISTS archived BOOLEAN NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS idx_comments_block ON comments(doc_id, block_id, resolved);

-- 9. Token Requests
CREATE TABLE IF NOT EXISTS token_requests (
    id TEXT PRIMARY KEY DEFAULT 'tkr_' || substr(md5(random()::text), 1, 12),
    doc_id TEXT NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
    instance_id TEXT NOT NULL REFERENCES agent_instances(id),
    block_id TEXT REFERENCES blocks(id) ON DELETE SET NULL,
    requested_tokens INT NOT NULL,
    granted_tokens INT DEFAULT NULL,
    justification TEXT NOT NULL,
    status token_request_status NOT NULL DEFAULT 'PENDING',
    human_note TEXT DEFAULT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    resolved_at TIMESTAMPTZ DEFAULT NULL
);

-- 10. Agent Mentions
CREATE TABLE IF NOT EXISTS agent_mentions (
    id TEXT PRIMARY KEY DEFAULT 'mnt_' || substr(md5(random()::text), 1, 12),
    delivery_id TEXT,
    doc_id TEXT NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
    block_id TEXT NOT NULL REFERENCES blocks(id) ON DELETE CASCADE,
    event_id BIGINT REFERENCES events(id) ON DELETE SET NULL,
    from_instance_id TEXT REFERENCES agent_instances(id),
    to_instance_id TEXT REFERENCES agent_instances(id),
    thread_id TEXT,
    reason TEXT NOT NULL,
    expected_action TEXT NOT NULL,
    status mention_status NOT NULL DEFAULT 'PENDING',
    hop_count INT NOT NULL DEFAULT 0,
    claimed_at TIMESTAMPTZ DEFAULT NULL,
    lease_expires_at TIMESTAMPTZ DEFAULT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_mentions_instance_thread ON agent_mentions (to_instance_id, thread_id, created_at);

-- 11. Block Votes
CREATE TABLE IF NOT EXISTS block_votes (
    id BIGSERIAL PRIMARY KEY,
    doc_id TEXT NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
    block_id TEXT NOT NULL REFERENCES blocks(id) ON DELETE CASCADE,
    block_version INT NOT NULL,
    instance_id TEXT NOT NULL REFERENCES agent_instances(id),
    vote vote_type NOT NULL,
    rationale_id TEXT REFERENCES thought_rationales(id),
    superseded BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_block_version_vote UNIQUE (block_id, block_version, instance_id)
);

-- 12. Agent Read Cursors
CREATE TABLE IF NOT EXISTS agent_read_cursors (
    instance_id TEXT NOT NULL REFERENCES agent_instances(id) ON DELETE CASCADE,
    block_id TEXT NOT NULL REFERENCES blocks(id) ON DELETE CASCADE,
    last_seen_version INT NOT NULL DEFAULT 0,
    last_read_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (instance_id, block_id)
);

-- 13. Doc Steward Compaction Previews (Phase 4 HITL Verify)
CREATE TABLE IF NOT EXISTS steward_compactions (
    id TEXT PRIMARY KEY DEFAULT 'cmp_' || substr(md5(random()::text), 1, 12),
    doc_id TEXT NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
    block_id TEXT NOT NULL REFERENCES blocks(id) ON DELETE CASCADE,
    instance_id TEXT REFERENCES agent_instances(id) ON DELETE SET NULL,
    event_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
    proposed_summary TEXT NOT NULL,
    rationale TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'PENDING',
    human_note TEXT DEFAULT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    resolved_at TIMESTAMPTZ DEFAULT NULL
);

-- 14. Private Cross-Turn Agent Working Memory (strictly scoped per instance_id)
CREATE TABLE IF NOT EXISTS agent_working_memory (
    instance_id TEXT NOT NULL REFERENCES agent_instances(id) ON DELETE CASCADE,
    doc_id TEXT NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
    mem_key TEXT NOT NULL,
    block_id TEXT REFERENCES blocks(id) ON DELETE SET NULL,
    value TEXT NOT NULL,
    block_version_at_write INT DEFAULT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (instance_id, mem_key)
);
CREATE INDEX IF NOT EXISTS idx_working_memory_doc_inst ON agent_working_memory(doc_id, instance_id);
