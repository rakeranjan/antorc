(() => {
  const state = {
    docs: [],
    models: [],
    agents: [],
    allInstances: [],
    activeDocId: null,
    selectedBlockId: null,
    snapshot: null,
    activeRuns: [],
    eventSource: null,
    editingBlockId: null,
    editingDraft: null,
    commentingBlockId: null,
    commentDraft: "",
    commentMentions: new Set(),
    pendingDeleteBlockId: null,
    editingAgentId: null,
    rawBlockIds: new Set(),
  };

  const els = {
    modeBadge: document.getElementById("mode-badge"),
    docSelect: document.getElementById("doc-select"),
    docGoal: document.getElementById("doc-goal"),
    budgetText: document.getElementById("budget-text"),
    budgetFill: document.getElementById("budget-fill"),
    activityPill: document.getElementById("live-activity-pill"),
    activityText: document.getElementById("live-activity-text"),
    liveRunsBanner: document.getElementById("live-runs-banner"),
    sseBadge: document.getElementById("sse-badge"),
    sseLabel: document.getElementById("sse-label"),
    outlineList: document.getElementById("outline-list"),
    instanceList: document.getElementById("instance-list"),
    blocksContainer: document.getElementById("blocks-container"),
    approvalCards: document.getElementById("approval-cards"),
    votesList: document.getElementById("votes-list"),
    rationalesList: document.getElementById("rationales-list"),
    commentsList: document.getElementById("comments-list"),
    eventsList: document.getElementById("events-list"),
    eventCount: document.getElementById("event-count"),
    threadsFilter: document.getElementById("threads-filter"),
    statusBanner: document.getElementById("status-banner"),
    steerForm: document.getElementById("steer-form"),
    steerBlock: document.getElementById("steer-block"),
    steerMention: document.getElementById("steer-mention"),
    steerText: document.getElementById("steer-text"),
    btnSeed: document.getElementById("btn-seed"),
    btnRace: document.getElementById("btn-race"),
    btnNewBlock: document.getElementById("btn-new-block"),
    btnAddBlockBelow: document.getElementById("btn-add-block-below"),
    newBlockForm: document.getElementById("new-block-form"),
    nbTitle: document.getElementById("nb-title"),
    nbType: document.getElementById("nb-type"),
    nbContent: document.getElementById("nb-content"),
    nbDependsList: document.getElementById("nb-depends-list"),
    nbConstraint: document.getElementById("nb-constraint"),
    nbCancel: document.getElementById("nb-cancel"),
    nbSave: document.getElementById("nb-save"),
    btnCreateAnt: document.getElementById("btn-create-ant"),
    btnOnboardAnt: document.getElementById("btn-onboard-ant"),
    btnNewDoc: document.getElementById("btn-new-doc"),
  };

  async function api(path, opts = {}) {
    const res = await fetch(path, {
      headers: { "Content-Type": "application/json", ...(opts.headers || {}) },
      ...opts,
    });
    const data = await res.json();
    if (!res.ok) throw new Error(data.error?.message || data.error || res.statusText);
    return data;
  }

  function showBanner(html) {
    els.statusBanner.classList.remove("hidden");
    els.statusBanner.innerHTML = html;
  }

  async function init() {
    try {
      const health = await api("/healthz");
      els.modeBadge.textContent = health.mode || "ready";
    } catch {
      els.modeBadge.textContent = "offline";
    }
    await Promise.all([loadModelsAndAgents(), loadDocs(), loadActivity()]);
    bindUI();
    setInterval(() => {
      if (state.activeRuns.length > 0) {
        renderLiveActivity();
      }
    }, 1000);
  }

  async function loadActivity() {
    try {
      const data = await api("/api/v1/activity");
      state.activeRuns = data.active_runs || [];
      renderLiveActivity();
    } catch {
      // ignore initial activity fetch failure
    }
  }

  async function loadModelsAndAgents() {
    try {
      const mData = await api("/api/v1/models");
      state.models = mData.models || [];
    } catch {
      state.models = [];
    }
    try {
      const aData = await api("/api/v1/agents");
      state.agents = aData.agents || [];
      state.allInstances = aData.instances || [];
    } catch {
      state.agents = [];
      state.allInstances = [];
    }
    populateModelAndAgentSelects();
    renderAgentsCatalog();
  }

  function renderAgentsCatalog() {
    const countEl = document.getElementById("agents-count");
    const listEl = document.getElementById("agents-catalog-list");
    if (!listEl) return;
    if (countEl) countEl.textContent = String(state.agents.length);

    if (!state.agents.length) {
      listEl.innerHTML = `<div class="help-text">No agent templates yet. Click + New Agent to create one.</div>`;
      return;
    }

    listEl.innerHTML = state.agents.map((a) => {
      const tags = (a.expertise_tags || []).map((t) => `<span class="pill pill-muted">${escapeHTML(t)}</span>`).join(" ");
      const hasDuckDB = (a.default_permissions || []).includes("duckdb_reader");
      const hasWeb = (a.default_permissions || []).includes("web_reader");
      const insts = a.instances || [];
      const instHTML = insts.length
        ? `<div style="margin-top:8px;border-top:1px solid var(--border);padding-top:6px;">
             <div class="help-text" style="margin-bottom:4px;"><strong>Instances (${insts.length}):</strong></div>
             ${insts.map((iv) => `
               <div class="instance-sub" style="display:flex;justify-content:space-between;align-items:center;gap:6px;margin-bottom:4px;">
                 <span>
                   <code>${escapeHTML(iv.id)}</code> ·
                   <button class="btn-link" data-jump-doc="${escapeHTML(iv.doc_id)}" title="Open document">${escapeHTML(iv.doc_title || iv.doc_id)}</button>
                   (${escapeHTML(iv.doc_id)}) · ${escapeHTML(iv.model_config_id)} · tok=${iv.tokens_used || 0}
                 </span>
                 <span class="pill pill-${iv.status}">${escapeHTML(iv.status)}</span>
               </div>
             `).join("")}
           </div>`
        : `<div class="help-text" style="margin-top:6px;">No active instances yet.</div>`;
      return `
        <div class="feed-card">
          <div class="feed-head">
            <span><strong>${escapeHTML(a.name)}</strong></span>
            <span class="pill pill-ACTIVE">${escapeHTML(a.role)}</span>
          </div>
          <div class="feed-body">${escapeHTML(a.description)}</div>
          <div class="help-text">model: <code>${escapeHTML(a.default_model_config_id || "-")}</code>${hasDuckDB ? " · 🦆 duckdb_reader" : ""}${hasWeb ? " · 🌐 web_reader" : ""}</div>
          <div class="action-group" style="margin-top:6px;">${tags}</div>
          ${instHTML}
          <div class="approval-actions">
            <button class="btn btn-secondary btn-xs" data-view-agent="${escapeHTML(a.id)}">View / Edit</button>
            <button class="btn btn-primary btn-xs" data-quick-onboard="${escapeHTML(a.id)}">Onboard</button>
          </div>
        </div>
      `;
    }).join("");

    listEl.querySelectorAll("[data-jump-doc]").forEach((btn) => {
      btn.onclick = async () => {
        const docId = btn.getAttribute("data-jump-doc");
        if (!docId) return;
        state.activeDocId = docId;
        state.selectedBlockId = null;
        els.docSelect.value = docId;
        await loadSnapshot(docId);
        connectSSE(docId);
      };
    });

    listEl.querySelectorAll("[data-view-agent]").forEach((btn) => {
      btn.onclick = () => {
        const agt = state.agents.find((x) => x.id === btn.getAttribute("data-view-agent"));
        if (agt) openAgentModal(agt);
      };
    });

    listEl.querySelectorAll("[data-quick-onboard]").forEach((btn) => {
      btn.onclick = async () => {
        const agtId = btn.getAttribute("data-quick-onboard");
        document.getElementById("ob-result").textContent = "";
        await loadModelsAndAgents();
        document.getElementById("ob-agent").value = agtId;
        const agt = state.agents.find((x) => x.id === agtId);
        if (agt && agt.default_model_config_id) {
          document.getElementById("ob-model").value = agt.default_model_config_id;
        }
        openModal("modal-onboard");
        await refreshRoster();
      };
    });
  }

  function openAgentModal(existing) {
    document.getElementById("ca-status").textContent = "";
    const titleEl = document.getElementById("ca-modal-title");
    const nameEl = document.getElementById("ca-name");
    const roleEl = document.getElementById("ca-role");
    const tagsEl = document.getElementById("ca-tags");
    const modelEl = document.getElementById("ca-model");
    const descEl = document.getElementById("ca-desc");
    const sysEl = document.getElementById("ca-sys");
    const duckEl = document.getElementById("ca-duckdb");
    const webEl = document.getElementById("ca-web");
    const saveBtn = document.getElementById("ca-save");

    if (existing) {
      state.editingAgentId = existing.id;
      titleEl.textContent = `View / Edit Agent: ${existing.name}`;
      nameEl.value = existing.name || "";
      nameEl.readOnly = true;
      roleEl.value = existing.role || "editor";
      tagsEl.value = (existing.expertise_tags || []).join(", ");
      if (existing.default_model_config_id) modelEl.value = existing.default_model_config_id;
      descEl.value = existing.description || "";
      sysEl.value = existing.system_prompt || "";
      duckEl.checked = (existing.default_permissions || []).includes("duckdb_reader");
      webEl.checked = (existing.default_permissions || []).includes("web_reader");
      saveBtn.textContent = "Save Changes";
    } else {
      state.editingAgentId = null;
      titleEl.textContent = "Create Agent Template (Ant Architect)";
      nameEl.value = "";
      nameEl.readOnly = false;
      roleEl.value = "editor";
      tagsEl.value = "";
      descEl.value = "";
      sysEl.value = "";
      duckEl.checked = false;
      webEl.checked = false;
      saveBtn.textContent = "Save to Catalog";
    }
    openModal("modal-create-ant");
  }

  function populateModelAndAgentSelects() {
    const modelOpts = state.models
      .map((m) => `<option value="${escapeHTML(m.id)}">${escapeHTML(m.id)} (${escapeHTML(m.model_name)})</option>`)
      .join("");
    ["ca-gen-model", "ca-model", "ob-model"].forEach((id) => {
      const el = document.getElementById(id);
      if (el) el.innerHTML = modelOpts;
    });
    const obAgent = document.getElementById("ob-agent");
    if (obAgent) {
      obAgent.innerHTML = state.agents
        .map((a) => `<option value="${escapeHTML(a.id)}">${escapeHTML(a.name)} [${escapeHTML(a.role)}]</option>`)
        .join("");
    }
  }

  async function loadDocs() {
    const data = await api("/api/v1/docs");
    state.docs = data.docs || [];
    els.docSelect.innerHTML = "";

    if (state.docs.length === 0) {
      await api("/api/v1/docs/seed", { method: "POST" });
      return loadDocs();
    }

    for (const d of state.docs) {
      const opt = document.createElement("option");
      opt.value = d.id;
      opt.textContent = `${d.title} (${d.id})`;
      els.docSelect.appendChild(opt);
    }

    const params = new URLSearchParams(window.location.search);
    const requestedDoc = params.get("doc");
    const requestedBlock = params.get("block");
    if (requestedDoc && state.docs.some((d) => d.id === requestedDoc)) {
      state.activeDocId = requestedDoc;
    } else if (!state.activeDocId || !state.docs.some((d) => d.id === requestedDoc)) {
      state.activeDocId = state.docs[0].id;
    }
    if (requestedBlock) {
      state.selectedBlockId = requestedBlock;
    }
    els.docSelect.value = state.activeDocId;
    await loadSnapshot(state.activeDocId);
    connectSSE(state.activeDocId);
  }

  async function loadSnapshot(docId) {
    const snap = await api(`/api/v1/docs/${encodeURIComponent(docId)}`);
    state.snapshot = snap;
    await loadModelsAndAgents();
    render();
  }

  function connectSSE(docId) {
    if (state.eventSource) {
      state.eventSource.close();
      state.eventSource = null;
    }
    const es = new EventSource(`/api/v1/docs/${encodeURIComponent(docId)}/events/stream`);
    state.eventSource = es;

    es.onopen = () => {
      els.sseBadge.className = "sse-pill online";
      els.sseLabel.textContent = "Live";
    };
    es.onerror = () => {
      els.sseBadge.className = "sse-pill offline";
      els.sseLabel.textContent = "Reconnecting";
    };
    es.addEventListener("update", async () => {
      if (state.activeDocId === docId) {
        await loadSnapshot(docId);
      }
    });
    es.addEventListener("agent_activity", (ev) => {
      try {
        const data = JSON.parse(ev.data || "{}");
        if (Array.isArray(data.active_runs)) {
          state.activeRuns = data.active_runs;
          render();
        }
      } catch {
        // ignore malformed event
      }
    });
  }

  function renderLiveActivity() {
    const allRuns = state.activeRuns || [];
    const docRuns = allRuns.filter((r) => !state.activeDocId || r.doc_id === state.activeDocId);

    if (els.activityPill && els.activityText) {
      if (!allRuns.length) {
        els.activityPill.className = "activity-pill idle";
        els.activityText.textContent = "Agents idle";
      } else {
        const first = docRuns[0] || allRuns[0];
        const detail = first.current_tool
          ? `${first.agent_name} (${first.current_tool})`
          : `${first.agent_name} (${first.phase || "working"})`;
        els.activityPill.className = "activity-pill working";
        els.activityText.textContent = allRuns.length === 1
          ? `Working: ${detail}`
          : `${allRuns.length} working · ${detail}`;
      }
    }

    if (els.liveRunsBanner) {
      if (!docRuns.length) {
        els.liveRunsBanner.classList.add("hidden");
        els.liveRunsBanner.innerHTML = "";
      } else {
        els.liveRunsBanner.classList.remove("hidden");
        els.liveRunsBanner.innerHTML = docRuns.map((r) => `
          <div class="live-run-card is-working">
            <div class="live-run-head">
              <span class="work-badge"><span class="work-spinner"></span> ${escapeHTML(r.agent_name)} WORKING</span>
              <span class="pill pill-muted">${escapeHTML(r.max_steps ? `Step ${r.step || 1}/${r.max_steps}` : (r.phase || "active"))} · ${escapeHTML(formatElapsed(r.started_at))}</span>
            </div>
            <div class="live-run-msg">
              <code>${escapeHTML(r.instance_id)}</code>${r.block_id ? ` on <code>${escapeHTML(r.block_id)}</code>` : ""}:
              ${r.current_tool ? `<code>${escapeHTML(r.current_tool)}</code> — ` : ""}${escapeHTML(r.message || "Executing...")}
            </div>
            <div class="work-progress-bar"><div class="work-progress-bar-fill"></div></div>
          </div>
        `).join("");
      }
    }
  }

  function render() {
    const snap = state.snapshot;
    if (!snap) return;
    renderLiveActivity();

    const doc = snap.document;
    els.docGoal.textContent = `Goal: ${doc.goal}`;
    const pct = doc.token_budget_total > 0 ? Math.min(100, Math.round((doc.token_budget_used / doc.token_budget_total) * 100)) : 0;
    const budgetExceeded = doc.token_budget_used >= doc.token_budget_total;
    els.budgetText.textContent = `${fmtNum(doc.token_budget_used)} / ${fmtNum(doc.token_budget_total)}`;
    els.budgetFill.style.width = `${pct}%`;
    els.budgetFill.style.background = budgetExceeded ? "var(--red)" : "";

    renderOutline(snap.blocks);
    renderInstances(snap.instances, budgetExceeded);
    renderBlocks(snap.blocks);
    renderApprovalCards(snap);
    renderThreads(snap);
    renderEvents(snap.events);
    renderSteerOptions(snap);
  }

  function renderOutline(blocks) {
    els.outlineList.innerHTML = "";
    const workingBlockSet = new Set(
      (state.activeRuns || [])
        .filter((r) => r.doc_id === state.activeDocId && r.block_id)
        .map((r) => r.block_id),
    );
    for (const b of blocks) {
      const div = document.createElement("div");
      const isBlkWorking = workingBlockSet.has(b.id);
      div.className = `outline-item ${state.selectedBlockId === b.id ? "selected" : ""} ${isBlkWorking ? "is-working" : ""}`;
      div.onclick = () => {
        state.selectedBlockId = state.selectedBlockId === b.id ? null : b.id;
        render();
      };
      div.innerHTML = `
        <div class="outline-title">
          <span>${isBlkWorking ? `<span class="work-dot" title="Agent working on this section" style="margin-right:5px;"></span>` : ""}${b.is_constraint ? "🔒 " : ""}${escapeHTML(b.title)}</span>
          <span class="pill pill-${b.status}">v${b.version}</span>
        </div>
        <div class="outline-meta">
          <span>${escapeHTML(b.id)}</span>
          <span>·</span>
          <span>${b.status}</span>
          ${b.unresolved_comments > 0 ? `<span>· ${b.unresolved_comments} cmt</span>` : ""}
        </div>
      `;
      els.outlineList.appendChild(div);
    }
  }

  function renderInstances(instances, budgetExceeded = false) {
    els.instanceList.innerHTML = "";
    if (!instances.length) {
      els.instanceList.innerHTML = `<div class="help-text">No onboarded instances. Click + Onboard Ant.</div>`;
      return;
    }
    const activeByInst = {};
    for (const r of state.activeRuns || []) {
      if (r.doc_id === state.activeDocId) {
        activeByInst[r.instance_id] = r;
      }
    }
    for (const inst of instances) {
      const activeRun = activeByInst[inst.id];
      const isWorking = Boolean(activeRun);
      const div = document.createElement("div");
      div.className = `instance-item ${isWorking ? "is-working" : ""}`;
      const toggleStatus = inst.status === "ACTIVE" ? "PAUSED" : "ACTIVE";
      const toggleLabel = inst.status === "ACTIVE" ? "Pause" : (inst.status === "REVOKED" ? "Reactivate" : "Resume");
      const capExceeded = inst.token_cap && inst.tokens_used >= inst.token_cap;
      const runDisabled = isWorking || inst.status !== "ACTIVE" || budgetExceeded || capExceeded;
      const runTitle = budgetExceeded
        ? "Document token budget exhausted — increase via + Budget"
        : capExceeded
          ? "Instance token cap exhausted"
          : (inst.status !== "ACTIVE" ? `Instance is ${inst.status}` : "");
      const blockStepCount = Object.keys(inst.block_max_steps || {}).length;
      const stepSummary = blockStepCount > 0
        ? `steps=${inst.max_steps_per_turn || 8} (+${blockStepCount} blk)`
        : `steps=${inst.max_steps_per_turn || 8}`;
      div.innerHTML = `
        <div class="instance-head">
          <span>${escapeHTML(inst.agent_name)} (${escapeHTML(inst.id)})</span>
          <span class="pill pill-${isWorking ? "WORKING" : inst.status}">${isWorking ? `<span class="work-spinner"></span> WORKING` : escapeHTML(inst.status)}</span>
        </div>
        <div class="instance-sub">role=${escapeHTML(inst.role)} · model=${escapeHTML(inst.model_config_id)} · ${escapeHTML(inst.review_mode || "INFORMED")} · ${escapeHTML(stepSummary)} · tok=${inst.tokens_used || 0}${inst.token_cap ? `/${inst.token_cap}` : ""}</div>
        ${inst.dev_token_hint ? `<div class="instance-sub">token: ${escapeHTML(inst.dev_token_hint)}</div>` : ""}
        ${isWorking ? `
          <div class="agent-live-line">
            <span class="eq-bars" aria-hidden="true"><span></span><span></span><span></span></span>
            <span>${activeRun.max_steps ? `Step ${activeRun.step || 1}/${activeRun.max_steps} · ` : ""}${activeRun.current_tool ? `${escapeHTML(activeRun.current_tool)} · ` : ""}${escapeHTML(activeRun.message || "Running...")}</span>
          </div>
          <div class="work-progress-bar"><div class="work-progress-bar-fill"></div></div>
        ` : ""}
        <div class="instance-actions">
          <button class="btn btn-primary btn-xs" data-run-inst="${escapeHTML(inst.id)}" ${runDisabled ? "disabled" : ""} title="${escapeHTML(runTitle)}">${isWorking ? "Working..." : (budgetExceeded || capExceeded ? "Budget Exhausted" : "Run Turn")}</button>
          <button class="btn btn-secondary btn-xs" data-steps-inst="${escapeHTML(inst.id)}">Steps</button>
          <button class="btn btn-secondary btn-xs" data-mem-inst="${escapeHTML(inst.id)}" data-mem-name="${escapeHTML(inst.agent_name)}">Memory</button>
          <button class="btn btn-secondary btn-xs" data-toggle-inst="${escapeHTML(inst.id)}" data-next-status="${toggleStatus}">${toggleLabel}</button>
          ${inst.status !== "REVOKED" ? `<button class="btn btn-danger btn-xs" data-revoke-inst="${escapeHTML(inst.id)}">Revoke</button>` : ""}
        </div>
      `;
      els.instanceList.appendChild(div);
    }

    els.instanceList.querySelectorAll("[data-run-inst]").forEach((btn) => {
      btn.onclick = async () => {
        const id = btn.getAttribute("data-run-inst");
        const blocks = state.snapshot?.blocks || [];
        const fallbackBlock = blocks.find((b) => !b.is_constraint && b.status !== "LOCKED" && b.status !== "CONSENSUS")
          || blocks.find((b) => !b.is_constraint && b.status !== "LOCKED")
          || blocks[0];
        const targetBlockId = (state.selectedBlockId && blocks.some((b) => b.id === state.selectedBlockId))
          ? state.selectedBlockId
          : (fallbackBlock ? fallbackBlock.id : "");
        btn.disabled = true;
        btn.textContent = "Running...";
        try {
          const res = await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/instances/${encodeURIComponent(id)}/run-turn`, {
            method: "POST",
            body: JSON.stringify({ block_id: targetBlockId }),
          });
          const toolsUsed = (res.tool_calls || []).map((tc) => tc.tool_name).filter(Boolean);
          const toolsSummary = toolsUsed.length ? ` · tools: ${escapeHTML(toolsUsed.join(", "))}` : "";
          const msgPreview = res.final_message ? `<div class="feed-body md-body" style="margin-top:6px;">${renderMD(res.final_message)}</div>` : "";
          showBanner(`<strong>${escapeHTML(id)} Turn Complete:</strong> ${escapeHTML(res.stopped_reason)} in ${res.steps_used} steps (${res.usage?.total_tokens || 0} tokens${toolsSummary}).${msgPreview}`);
          await loadSnapshot(state.activeDocId);
        } catch (err) {
          showBanner(`<strong>Run Turn Notice (${escapeHTML(id)}):</strong> ${escapeHTML(err.message)} (ensure Ollama is running locally)`);
        } finally {
          btn.disabled = false;
          btn.textContent = "Run Turn";
        }
      };
    });

    els.instanceList.querySelectorAll("[data-toggle-inst]").forEach((btn) => {
      btn.onclick = async () => {
        const id = btn.getAttribute("data-toggle-inst");
        const nextStatus = btn.getAttribute("data-next-status");
        await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/instances/${encodeURIComponent(id)}`, {
          method: "PATCH",
          body: JSON.stringify({ status: nextStatus }),
        });
        await loadSnapshot(state.activeDocId);
      };
    });

    els.instanceList.querySelectorAll("[data-revoke-inst]").forEach((btn) => {
      btn.onclick = async () => {
        const id = btn.getAttribute("data-revoke-inst");
        await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/instances/${encodeURIComponent(id)}`, {
          method: "PATCH",
          body: JSON.stringify({ status: "REVOKED" }),
        });
        await loadSnapshot(state.activeDocId);
      };
    });

    els.instanceList.querySelectorAll("[data-steps-inst]").forEach((btn) => {
      btn.onclick = () => {
        openStepsModal(btn.getAttribute("data-steps-inst"));
      };
    });

    els.instanceList.querySelectorAll("[data-mem-inst]").forEach((btn) => {
      btn.onclick = async () => {
        await openMemoryModal(btn.getAttribute("data-mem-inst"), btn.getAttribute("data-mem-name"));
      };
    });
  }

  let activeMemoryInstanceId = null;
  let activeMemoryAgentName = "";

  async function openMemoryModal(instanceId, agentName) {
    activeMemoryInstanceId = instanceId;
    activeMemoryAgentName = agentName || instanceId;
    document.getElementById("mem-title").textContent = `Working Memory: ${activeMemoryAgentName} (${instanceId})`;
    openModal("modal-memory");
    await refreshMemoryModal();
  }

  async function refreshMemoryModal() {
    if (!state.activeDocId || !activeMemoryInstanceId) return;
    const listEl = document.getElementById("mem-list");
    listEl.innerHTML = `<div class="help-text">Loading...</div>`;
    try {
      const data = await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/instances/${encodeURIComponent(activeMemoryInstanceId)}/memory`);
      const entries = data.entries || [];
      if (!entries.length) {
        listEl.innerHTML = `<div class="help-text">No working memory keys stored for this instance yet.</div>`;
        return;
      }
      listEl.innerHTML = entries.map((e) => {
        const staleBadge = e.is_stale
          ? `<span class="pill pill-CONTESTED">stale: wrote @ v${e.block_version_at_write}, now v${e.current_block_version}</span>`
          : (e.block_id ? `<span class="pill pill-muted">${escapeHTML(e.block_id)} @ v${e.block_version_at_write}</span>` : `<span class="pill pill-muted">doc-wide</span>`);
        return `
          <div class="feed-card ${e.is_stale ? "conflict" : ""}">
            <div class="feed-head">
              <span><strong>${escapeHTML(e.key)}</strong> ${staleBadge}</span>
              <span>${escapeHTML(fmtDateTime(e.updated_at))} <button class="btn btn-danger btn-xs" data-del-mem="${escapeHTML(e.key)}">Delete</button></span>
            </div>
            <pre class="feed-body" style="font-family:var(--mono);font-size:11.5px;margin:4px 0 0 0;">${escapeHTML(e.value)}</pre>
          </div>
        `;
      }).join("");

      listEl.querySelectorAll("[data-del-mem]").forEach((btn) => {
        btn.onclick = async () => {
          const k = btn.getAttribute("data-del-mem");
          await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/instances/${encodeURIComponent(activeMemoryInstanceId)}/memory?key=${encodeURIComponent(k)}`, {
            method: "DELETE",
          });
          await refreshMemoryModal();
        };
      });
    } catch (err) {
      listEl.innerHTML = `<div class="help-text">Failed to load memory: ${escapeHTML(err.message)}</div>`;
    }
  }

  document.getElementById("mem-clear-all").onclick = async () => {
    if (!state.activeDocId || !activeMemoryInstanceId) return;
    await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/instances/${encodeURIComponent(activeMemoryInstanceId)}/memory`, {
      method: "DELETE",
    });
    await refreshMemoryModal();
  };

  function renderBlocks(blocks) {
    let activeEditSel = null;
    if (state.editingBlockId) {
      const existingTa = document.getElementById(`edit-box-${state.editingBlockId}`);
      if (existingTa) {
        state.editingDraft = existingTa.value;
        if (document.activeElement === existingTa) {
          activeEditSel = { start: existingTa.selectionStart, end: existingTa.selectionEnd };
        }
      }
    }
    let activeCmtSel = null;
    if (state.commentingBlockId) {
      const existingCmt = document.getElementById(`blk-cmt-box-${state.commentingBlockId}`);
      if (existingCmt) {
        state.commentDraft = existingCmt.value;
        if (document.activeElement === existingCmt) {
          activeCmtSel = { start: existingCmt.selectionStart, end: existingCmt.selectionEnd };
        }
      }
    }

    els.blocksContainer.innerHTML = "";
    const activeByBlock = {};
    for (const r of state.activeRuns || []) {
      if (r.doc_id === state.activeDocId && r.block_id) {
        (activeByBlock[r.block_id] = activeByBlock[r.block_id] || []).push(r);
      }
    }
    const activeInsts = (state.snapshot?.instances || []).filter((i) => i.status === "ACTIVE");
    const roleCounts = {};
    for (const inst of activeInsts) {
      roleCounts[inst.role] = (roleCounts[inst.role] || 0) + 1;
    }
    const activeRoles = Object.keys(roleCounts);

    for (const b of blocks) {
      const card = document.createElement("article");
      const locked = b.status === "LOCKED" || b.is_constraint;
      const workingHere = activeByBlock[b.id] || [];
      card.className = `block-card ${locked ? "locked" : ""} ${state.selectedBlockId === b.id ? "selected" : ""} ${workingHere.length ? "block-working" : ""}`;
      card.onclick = (e) => {
        if (state.editingBlockId === b.id || state.commentingBlockId === b.id || e.target.closest("textarea, input, button, a, select, label")) {
          return;
        }
        if (state.selectedBlockId !== b.id) {
          state.selectedBlockId = b.id;
          render();
        }
      };

      const isEditing = state.editingBlockId === b.id;
      const isCommenting = state.commentingBlockId === b.id;
      const isRaw = state.rawBlockIds.has(b.id);
      const editVal = isEditing ? (state.editingDraft !== null ? state.editingDraft : b.content) : "";
      const diffHTML = b.latest_diff ? renderDiff(b.latest_diff) : "";
      const summaryHTML = b.decision_summary ? `<div class="block-summary"><strong>Decision Summary:</strong> <span class="md-body">${renderMD(b.decision_summary)}</span></div>` : "";
      const depsHTML = b.depends_on && b.depends_on.length ? `<span class="pill pill-muted">depends: ${escapeHTML(b.depends_on.join(","))}</span>` : "";
      const workingBadges = workingHere.map((r) => `<span class="work-badge"><span class="work-spinner"></span> ${escapeHTML(r.agent_name)}${r.current_tool ? `: ${escapeHTML(r.current_tool)}` : " working"}</span>`).join("");

      const blockComments = (state.snapshot?.comments || []).filter((c) => c.block_id === b.id && !c.archived);
      let commentComposerHTML = "";
      if (isCommenting) {
        const previewHTML = blockComments.length
          ? `<div class="block-comments-preview">
               ${blockComments.map((c) => `
                 <div class="block-comment-item">
                   <div class="feed-head">
                     <span><strong>${escapeHTML(formatActor(c.instance_id || "human_owner"))}</strong> · v${c.base_version}</span>
                     <span>${escapeHTML(fmtDateTime(c.created_at))}</span>
                   </div>
                   <div class="feed-body md-body">${renderMD(c.content)}</div>
                 </div>
               `).join("")}
             </div>`
          : "";
        const groupChips = [];
        if (activeInsts.length > 0) {
          groupChips.push(`<button type="button" class="tag-chip ${state.commentMentions.has("all") ? "selected" : ""}" data-tag-target="all">@all (${activeInsts.length} ants)</button>`);
        }
        for (const role of activeRoles) {
          const val = `role:${role}`;
          groupChips.push(`<button type="button" class="tag-chip ${state.commentMentions.has(val) ? "selected" : ""}" data-tag-target="${escapeHTML(val)}">@role:${escapeHTML(role)} (${roleCounts[role]})</button>`);
        }
        const instChips = activeInsts.map((inst) => `
          <button type="button" class="tag-chip ${state.commentMentions.has(inst.id) ? "selected" : ""}" data-tag-target="${escapeHTML(inst.id)}">@${escapeHTML(inst.agent_name)} (${escapeHTML(inst.id)})</button>
        `);
        const tagsHTML = (groupChips.length || instChips.length)
          ? `<div class="field-label" style="margin-bottom:4px;">Tag Agent or Group</div><div class="tag-picker">${groupChips.join("")}${instChips.join("")}</div>`
          : `<div class="help-text" style="margin-bottom:6px;">No active agents onboarded to tag yet (you can still post a human comment).</div>`;

        commentComposerHTML = `
          <div class="block-comment-box" id="blk-cmt-panel-${escapeHTML(b.id)}">
            ${previewHTML}
            ${tagsHTML}
            <textarea id="blk-cmt-box-${escapeHTML(b.id)}" class="textarea-input" rows="3" placeholder="Comment directly on ${escapeHTML(b.title)}... (pick tags above or type @agent, @role:editor, @all)">${escapeHTML(state.commentDraft || "")}</textarea>
            <div class="row-actions">
              <span id="blk-cmt-status-${escapeHTML(b.id)}" class="help-text" style="margin:0;"></span>
              <div class="action-group">
                <button type="button" class="btn btn-secondary btn-xs" data-cancel-blk-cmt="${escapeHTML(b.id)}">Cancel</button>
                <button type="button" class="btn btn-primary btn-xs" data-post-blk-cmt="${escapeHTML(b.id)}">Post Comment</button>
              </div>
            </div>
          </div>
        `;
      }

      card.innerHTML = `
        <div class="block-head">
          <div class="block-title">${b.is_constraint ? "🔒 " : ""}${escapeHTML(b.title)}</div>
          <div class="block-badges">
            ${workingBadges}
            ${depsHTML}
            <span class="pill pill-muted">${escapeHTML(b.id)} · v${b.version}</span>
            <span class="pill pill-${b.status}">${escapeHTML(b.status)}</span>
          </div>
        </div>
        ${summaryHTML}
        ${isEditing ? `
          <textarea id="edit-box-${escapeHTML(b.id)}" class="textarea-input" rows="8">${escapeHTML(editVal)}</textarea>
          <div class="action-group" style="margin-bottom:8px;">
            <button class="btn btn-primary btn-xs" data-save-edit="${escapeHTML(b.id)}">Save Override</button>
            <button class="btn btn-secondary btn-xs" data-cancel-edit="${escapeHTML(b.id)}">Cancel</button>
          </div>
        ` : isRaw
          ? `<pre class="block-content">${escapeHTML(b.content)}</pre>`
          : `<div class="block-content md-body">${renderMD(b.content)}</div>`}
        ${diffHTML}
        <div class="block-actions">
          <div class="block-meta">
            ${escapeHTML(b.block_type)}${b.last_author_instance_id ? ` · Author: ${escapeHTML(formatActor(b.last_author_instance_id))}` : ""} · R${b.debate_round}/${b.max_debate_rounds} · Churn ${b.churn_count || 0}${b.updated_at ? ` · Updated: ${escapeHTML(fmtDateTime(b.updated_at))}` : ""}
          </div>
          <div class="action-group">
            ${b.status === "LOCKED"
              ? `<button class="btn btn-secondary btn-xs" data-action="unlock" data-blk="${escapeHTML(b.id)}">Unlock</button>`
              : b.status === "CONSENSUS"
                ? `<button class="btn btn-primary btn-xs" data-action="lock" data-blk="${escapeHTML(b.id)}">Lock</button>
                   <button class="btn btn-secondary btn-xs" data-action="unlock" data-blk="${escapeHTML(b.id)}">Reopen Draft</button>`
                : `<button class="btn btn-primary btn-xs" data-action="accept" data-blk="${escapeHTML(b.id)}">Accept</button>
                   <button class="btn btn-secondary btn-xs" data-action="lock" data-blk="${escapeHTML(b.id)}">Accept &amp; Lock</button>`}
            ${(b.status === "CONTESTED" || b.status === "ESCALATED")
              ? `<button class="btn btn-secondary btn-xs" data-action="grant_rounds" data-blk="${escapeHTML(b.id)}">+1 Round</button>
                 <button class="btn btn-secondary btn-xs" data-action="dismiss_veto" data-blk="${escapeHTML(b.id)}">Dismiss Veto</button>`
              : ""}
            <button class="btn btn-secondary btn-xs" data-comment-blk="${escapeHTML(b.id)}">${isCommenting ? "Close Comment" : `Comment${blockComments.length ? ` (${blockComments.length})` : ""}`}</button>
            <button class="btn btn-secondary btn-xs" data-add-below="${escapeHTML(b.id)}">+ Add Below</button>
            <button class="btn btn-secondary btn-xs" data-edit-blk="${escapeHTML(b.id)}">Edit</button>
            <button class="btn btn-secondary btn-xs" data-toggle-raw="${escapeHTML(b.id)}">${isRaw ? "MD View" : "Raw MD"}</button>
            <button class="btn btn-secondary btn-xs" data-second-opinion="${escapeHTML(b.id)}">2nd Opinion</button>
            <button class="btn btn-secondary btn-xs" data-steward-compact="${escapeHTML(b.id)}">Steward Compact</button>
            <button class="btn btn-secondary btn-xs" data-replay-blk="${escapeHTML(b.id)}">Replay</button>
            <button class="btn btn-secondary btn-xs" data-ctx-blk="${escapeHTML(b.id)}">Context</button>
            <button class="btn btn-danger btn-xs" data-delete-blk="${escapeHTML(b.id)}">Delete</button>
          </div>
        </div>
        ${commentComposerHTML}
      `;
      els.blocksContainer.appendChild(card);
    }

    // Wire block action buttons (stopPropagation prevents toggling selection).
    els.blocksContainer.querySelectorAll("[data-action]").forEach((btn) => {
      btn.onclick = async (e) => {
        e.stopPropagation();
        const blk = btn.getAttribute("data-blk");
        const action = btn.getAttribute("data-action");
        try {
          await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/blocks/${encodeURIComponent(blk)}/human-action`, {
            method: "POST",
            body: JSON.stringify({ action, extra_rounds: 1 }),
          });
          await loadSnapshot(state.activeDocId);
        } catch (err) {
          showBanner(`<strong>Action Failed (${escapeHTML(action)}):</strong> ${escapeHTML(err.message)}`);
        }
      };
    });

    if (state.editingBlockId) {
      const ta = document.getElementById(`edit-box-${state.editingBlockId}`);
      if (ta) {
        ta.onclick = (e) => e.stopPropagation();
        ta.onmousedown = (e) => e.stopPropagation();
        ta.oninput = () => {
          state.editingDraft = ta.value;
        };
        if (activeEditSel) {
          ta.focus();
          ta.setSelectionRange(activeEditSel.start, activeEditSel.end);
        }
      }
    }

    els.blocksContainer.querySelectorAll("[data-toggle-raw]").forEach((btn) => {
      btn.onclick = (e) => {
        e.stopPropagation();
        const blkId = btn.getAttribute("data-toggle-raw");
        if (state.rawBlockIds.has(blkId)) state.rawBlockIds.delete(blkId);
        else state.rawBlockIds.add(blkId);
        render();
      };
    });

    els.blocksContainer.querySelectorAll("[data-add-below]").forEach((btn) => {
      btn.onclick = (e) => {
        e.stopPropagation();
        openNewBlockForm(btn.getAttribute("data-add-below"));
      };
    });

    els.blocksContainer.querySelectorAll("[data-edit-blk]").forEach((btn) => {
      btn.onclick = (e) => {
        e.stopPropagation();
        const blkId = btn.getAttribute("data-edit-blk");
        const targetBlk = blocks.find((x) => x.id === blkId);
        state.selectedBlockId = blkId;
        state.editingBlockId = blkId;
        state.editingDraft = targetBlk ? targetBlk.content : "";
        render();
        const ta = document.getElementById(`edit-box-${blkId}`);
        if (ta) ta.focus();
      };
    });
    els.blocksContainer.querySelectorAll("[data-cancel-edit]").forEach((btn) => {
      btn.onclick = (e) => {
        e.stopPropagation();
        state.editingBlockId = null;
        state.editingDraft = null;
        render();
      };
    });
    els.blocksContainer.querySelectorAll("[data-save-edit]").forEach((btn) => {
      btn.onclick = async (e) => {
        e.stopPropagation();
        const blk = btn.getAttribute("data-save-edit");
        const newContent = document.getElementById(`edit-box-${blk}`).value;
        try {
          await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/blocks/${encodeURIComponent(blk)}/human-action`, {
            method: "POST",
            body: JSON.stringify({ action: "override_edit", new_content: newContent }),
          });
          state.editingBlockId = null;
          state.editingDraft = null;
          await loadSnapshot(state.activeDocId);
        } catch (err) {
          showBanner(`<strong>Override Edit Failed:</strong> ${escapeHTML(err.message)}`);
        }
      };
    });

    els.blocksContainer.querySelectorAll("[data-second-opinion]").forEach((btn) => {
      btn.onclick = async (e) => {
        e.stopPropagation();
        const blk = btn.getAttribute("data-second-opinion");
        const altModel = (state.models.find((m) => m.id !== "mdl_local_gemma4") || state.models[0] || {}).id || "mdl_local_gemma4";
        const res = await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/blocks/${encodeURIComponent(blk)}/second-opinion`, {
          method: "POST",
          body: JSON.stringify({ model_config_id: altModel }),
        });
        showBanner(`<strong>Blind Second Opinion Spawned:</strong> <code>${escapeHTML(res.instance.id)}</code> on model <code>${escapeHTML(res.instance.model_config_id)}</code> (token: <code>${escapeHTML(res.api_token)}</code>)`);
        await loadSnapshot(state.activeDocId);
      };
    });

    els.blocksContainer.querySelectorAll("[data-steward-compact]").forEach((btn) => {
      btn.onclick = async (e) => {
        e.stopPropagation();
        const blk = btn.getAttribute("data-steward-compact");
        await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/blocks/${encodeURIComponent(blk)}/steward-compact`, {
          method: "POST",
          body: JSON.stringify({}),
        });
        await loadSnapshot(state.activeDocId);
      };
    });

    els.blocksContainer.querySelectorAll("[data-replay-blk]").forEach((btn) => {
      btn.onclick = async (e) => {
        e.stopPropagation();
        await openReplayModal(btn.getAttribute("data-replay-blk"));
      };
    });

    els.blocksContainer.querySelectorAll("[data-ctx-blk]").forEach((btn) => {
      btn.onclick = async (e) => {
        e.stopPropagation();
        const blk = btn.getAttribute("data-ctx-blk");
        const instId = (state.snapshot.instances[0] || {}).id || "";
        const pack = await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/blocks/${encodeURIComponent(blk)}/context?instance_id=${encodeURIComponent(instId)}&mode=AUTO`);
        showBanner(`<strong>Adaptive Context (${escapeHTML(pack.mode_used)} / ${escapeHTML(pack.review_mode)})${pack.auto_upgraded_from ? ` [upgraded from ${escapeHTML(pack.auto_upgraded_from)}]` : ""}:</strong> ${pack.hard_constraints?.length || 0} constraints, ${pack.depends_on_context?.length || 0} linked dependencies, ${pack.prior_completed_blocks?.length || 0} prior completed blocks, ${pack.rationales?.length || 0} target rationales.`);
      };
    });

    els.blocksContainer.querySelectorAll("[data-delete-blk]").forEach((btn) => {
      btn.onclick = (e) => {
        e.stopPropagation();
        const blkId = btn.getAttribute("data-delete-blk");
        const targetBlk = blocks.find((x) => x.id === blkId);
        if (!targetBlk) return;
        state.pendingDeleteBlockId = blkId;
        document.getElementById("del-blk-summary").innerHTML = `Delete block <strong>${escapeHTML(targetBlk.title)}</strong> (<code>${escapeHTML(targetBlk.id)}</code> · v${targetBlk.version} · ${escapeHTML(targetBlk.status)})?`;
        const warnEl = document.getElementById("del-blk-warning");
        warnEl.textContent = (targetBlk.status === "LOCKED" || targetBlk.is_constraint)
          ? "Warning: This block is LOCKED / marked as a hard constraint. Deleting it will permanently remove its content, comments, votes, and rationales."
          : "This permanently removes the block along with its comments, votes, and rationales.";
        document.getElementById("del-blk-status").textContent = "";
        openModal("modal-delete-block");
      };
    });

    els.blocksContainer.querySelectorAll("[data-comment-blk]").forEach((btn) => {
      btn.onclick = (e) => {
        e.stopPropagation();
        const blkId = btn.getAttribute("data-comment-blk");
        if (state.commentingBlockId === blkId) {
          state.commentingBlockId = null;
          state.commentDraft = "";
          state.commentMentions.clear();
        } else {
          state.selectedBlockId = blkId;
          state.commentingBlockId = blkId;
          state.commentDraft = "";
          state.commentMentions.clear();
        }
        render();
        const cmtTa = document.getElementById(`blk-cmt-box-${blkId}`);
        if (cmtTa) cmtTa.focus();
      };
    });

    if (state.commentingBlockId) {
      const cmtPanel = document.getElementById(`blk-cmt-panel-${state.commentingBlockId}`);
      if (cmtPanel) {
        cmtPanel.onclick = (e) => e.stopPropagation();
        cmtPanel.onmousedown = (e) => e.stopPropagation();
      }
      const cmtTa = document.getElementById(`blk-cmt-box-${state.commentingBlockId}`);
      if (cmtTa) {
        cmtTa.onclick = (e) => e.stopPropagation();
        cmtTa.onmousedown = (e) => e.stopPropagation();
        cmtTa.oninput = () => {
          state.commentDraft = cmtTa.value;
        };
        if (activeCmtSel) {
          cmtTa.focus();
          cmtTa.setSelectionRange(activeCmtSel.start, activeCmtSel.end);
        }
      }
      els.blocksContainer.querySelectorAll("[data-tag-target]").forEach((chip) => {
        chip.onclick = (e) => {
          e.stopPropagation();
          const tgt = chip.getAttribute("data-tag-target");
          if (state.commentMentions.has(tgt)) state.commentMentions.delete(tgt);
          else state.commentMentions.add(tgt);
          render();
        };
      });
      els.blocksContainer.querySelectorAll("[data-cancel-blk-cmt]").forEach((btn) => {
        btn.onclick = (e) => {
          e.stopPropagation();
          state.commentingBlockId = null;
          state.commentDraft = "";
          state.commentMentions.clear();
          render();
        };
      });
      els.blocksContainer.querySelectorAll("[data-post-blk-cmt]").forEach((btn) => {
        btn.onclick = async (e) => {
          e.stopPropagation();
          const blkId = btn.getAttribute("data-post-blk-cmt");
          const ta = document.getElementById(`blk-cmt-box-${blkId}`);
          const content = (ta?.value || "").trim();
          const statusEl = document.getElementById(`blk-cmt-status-${blkId}`);
          if (!content) {
            if (statusEl) statusEl.textContent = "Enter a comment first.";
            if (ta) ta.focus();
            return;
          }
          const mentions = Array.from(state.commentMentions).map((target) => ({
            target,
            reason: content,
            expected_action: "REVIEW_OR_COMMENT",
          }));
          btn.disabled = true;
          btn.textContent = "Posting...";
          try {
            const res = await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/blocks/${encodeURIComponent(blkId)}/comment`, {
              method: "POST",
              body: JSON.stringify({ content, mentions }),
            });
            state.commentingBlockId = null;
            state.commentDraft = "";
            state.commentMentions.clear();
            if (res.triggered_instances && res.triggered_instances.length) {
              const names = res.triggered_instances.map((id) => formatActor(id)).join(", ");
              showBanner(`<strong>Notified &amp; Started:</strong> ${escapeHTML(names)} ${res.triggered_instances.length === 1 ? "is" : "are"} responding to your tag on <code>${escapeHTML(blkId)}</code>.`);
            } else {
              showBanner(`<strong>Comment Posted:</strong> Added comment on <code>${escapeHTML(blkId)}</code>.`);
            }
            await Promise.all([loadSnapshot(state.activeDocId), loadActivity()]);
          } catch (err) {
            if (statusEl) statusEl.textContent = `Failed: ${err.message}`;
            btn.disabled = false;
            btn.textContent = "Post Comment";
          }
        };
      });
    }
  }

  function renderApprovalCards(snap) {
    const cards = [];

    for (const tr of (snap.token_requests || []).filter((r) => r.status === "PENDING")) {
      cards.push(`
        <div class="approval-card">
          <div class="approval-title">⚠ Token Request (${escapeHTML(formatActor(tr.instance_id))} asks +${fmtNum(tr.requested_tokens)})</div>
          <div class="help-text">${escapeHTML(fmtDateTime(tr.created_at))}</div>
          <div>${escapeHTML(tr.justification)}</div>
          <div class="approval-actions">
            <button class="btn btn-primary btn-xs" data-tr-approve="${escapeHTML(tr.id)}">Approve</button>
            <button class="btn btn-secondary btn-xs" data-tr-hint="${escapeHTML(tr.id)}">Approve w/ Hint</button>
            <button class="btn btn-danger btn-xs" data-tr-deny="${escapeHTML(tr.id)}">Deny</button>
          </div>
        </div>
      `);
    }

    for (const sp of (snap.steward_previews || []).filter((s) => s.status === "PENDING")) {
      cards.push(`
        <div class="approval-card steward">
          <div class="approval-title">🧹 Doc Steward Compaction Preview (${escapeHTML(sp.block_id)})</div>
          <div><strong>Proposed Summary:</strong> ${escapeHTML(sp.proposed_summary)}</div>
          <div class="help-text">${escapeHTML(sp.rationale)} (${(sp.event_ids || []).length} events) · ${escapeHTML(fmtDateTime(sp.created_at))}</div>
          <div class="approval-actions">
            <button class="btn btn-primary btn-xs" data-sp-approve="${escapeHTML(sp.id)}">Approve &amp; Compact</button>
            <button class="btn btn-secondary btn-xs" data-sp-reject="${escapeHTML(sp.id)}">Keep Raw</button>
          </div>
        </div>
      `);
    }

    for (const b of snap.blocks.filter((blk) => blk.status === "ESCALATED")) {
      cards.push(`
        <div class="approval-card escalated">
          <div class="approval-title">🚨 Escalated Block: ${escapeHTML(b.title)} (${escapeHTML(b.id)})</div>
          <div>Deadlock / churn limit reached (Round ${b.debate_round}/${b.max_debate_rounds}, Churn ${b.churn_count}).</div>
          <div class="approval-actions">
            <button class="btn btn-primary btn-xs" data-esc-lock="${escapeHTML(b.id)}">Accept &amp; Lock</button>
            <button class="btn btn-secondary btn-xs" data-esc-round="${escapeHTML(b.id)}">+1 Round w/ Hint</button>
          </div>
        </div>
      `);
    }

    els.approvalCards.innerHTML = cards.join("");

    els.approvalCards.querySelectorAll("[data-tr-approve]").forEach((btn) => {
      btn.onclick = async () => {
        await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/token-requests/${encodeURIComponent(btn.getAttribute("data-tr-approve"))}/resolve`, {
          method: "POST",
          body: JSON.stringify({ decision: "APPROVE" }),
        });
        await loadSnapshot(state.activeDocId);
      };
    });
    els.approvalCards.querySelectorAll("[data-tr-hint]").forEach((btn) => {
      btn.onclick = async () => {
        const hint = window.prompt("Optional guidance hint for the agent:", "Keep response concise and focus on idempotency.");
        if (hint === null) return;
        await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/token-requests/${encodeURIComponent(btn.getAttribute("data-tr-hint"))}/resolve`, {
          method: "POST",
          body: JSON.stringify({ decision: "APPROVE", human_note: hint }),
        });
        await loadSnapshot(state.activeDocId);
      };
    });
    els.approvalCards.querySelectorAll("[data-tr-deny]").forEach((btn) => {
      btn.onclick = async () => {
        await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/token-requests/${encodeURIComponent(btn.getAttribute("data-tr-deny"))}/resolve`, {
          method: "POST",
          body: JSON.stringify({ decision: "DENY", freeze_block: true }),
        });
        await loadSnapshot(state.activeDocId);
      };
    });
    els.approvalCards.querySelectorAll("[data-sp-approve]").forEach((btn) => {
      btn.onclick = async () => {
        await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/steward-compactions/${encodeURIComponent(btn.getAttribute("data-sp-approve"))}/resolve`, {
          method: "POST",
          body: JSON.stringify({ decision: "APPROVE" }),
        });
        await loadSnapshot(state.activeDocId);
      };
    });
    els.approvalCards.querySelectorAll("[data-sp-reject]").forEach((btn) => {
      btn.onclick = async () => {
        await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/steward-compactions/${encodeURIComponent(btn.getAttribute("data-sp-reject"))}/resolve`, {
          method: "POST",
          body: JSON.stringify({ decision: "REJECT" }),
        });
        await loadSnapshot(state.activeDocId);
      };
    });
    els.approvalCards.querySelectorAll("[data-esc-lock]").forEach((btn) => {
      btn.onclick = async () => {
        await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/blocks/${encodeURIComponent(btn.getAttribute("data-esc-lock"))}/human-action`, {
          method: "POST",
          body: JSON.stringify({ action: "lock" }),
        });
        await loadSnapshot(state.activeDocId);
      };
    });
    els.approvalCards.querySelectorAll("[data-esc-round]").forEach((btn) => {
      btn.onclick = async () => {
        const hint = window.prompt("Provide human steering hint for the extra debate round:", "Use Postgres advisory locks + jittered backoff.");
        if (hint === null) return;
        await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/blocks/${encodeURIComponent(btn.getAttribute("data-esc-round"))}/human-action`, {
          method: "POST",
          body: JSON.stringify({ action: "grant_rounds", extra_rounds: 1, hint }),
        });
        await loadSnapshot(state.activeDocId);
      };
    });
  }

  function renderDiff(diffText) {
    const lines = diffText.split("\n").map((line) => {
      if (line.startsWith("+ ")) return `<div class="diff-add">${escapeHTML(line)}</div>`;
      if (line.startsWith("- ")) return `<div class="diff-del">${escapeHTML(line)}</div>`;
      return `<div>${escapeHTML(line)}</div>`;
    });
    return `<div class="diff-box">${lines.join("")}</div>`;
  }

  function formatActor(instanceId) {
    if (!instanceId) return "system";
    if (instanceId === "human_owner" || instanceId === "human") return "human_owner";
    const snapInst = (state.snapshot?.instances || []).find((i) => i.id === instanceId);
    const anyInst = snapInst || state.allInstances.find((i) => i.id === instanceId);
    if (anyInst && anyInst.agent_name) {
      return `${anyInst.agent_name} (${instanceId})`;
    }
    return instanceId;
  }

  function formatDocLabel(docId) {
    if (state.snapshot && state.snapshot.document && state.snapshot.document.id === docId) {
      return `${state.snapshot.document.title} (${docId})`;
    }
    const d = state.docs.find((x) => x.id === docId);
    if (d) return `${d.title} (${docId})`;
    return docId || "-";
  }

  function renderThreads(snap) {
    const bid = state.selectedBlockId;
    const rationales = snap.rationales || [];
    const comments = (snap.comments || []).filter((c) => !c.archived);
    const votes = (snap.votes || []).filter((v) => !v.superseded);
    const docLabel = formatDocLabel(snap.document.id);

    els.threadsFilter.innerHTML = bid
      ? `<span>Filtered to <strong>${escapeHTML(bid)}</strong></span> <button class="btn-link" id="clear-filter">Show all</button>`
      : `<span>${rationales.length} rationales · ${comments.length} active comments · ${snap.archived_events_count || 0} archived</span>`;
    const clearBtn = document.getElementById("clear-filter");
    if (clearBtn) {
      clearBtn.onclick = (e) => {
        e.stopPropagation();
        state.selectedBlockId = null;
        render();
      };
    }

    const fVotes = bid ? votes.filter((v) => v.block_id === bid) : votes;
    const fRats = bid ? rationales.filter((r) => r.block_id === bid) : rationales;
    const fCmts = bid ? comments.filter((c) => c.block_id === bid) : comments;

    els.votesList.innerHTML = fVotes.map((v) => `
      <div class="feed-card">
        <div class="feed-head"><span><strong>Vote: ${escapeHTML(v.vote)}</strong></span><span>${escapeHTML(fmtDateTime(v.created_at))}</span></div>
        <div class="help-text">${escapeHTML(v.block_id)} v${v.block_version} · ${escapeHTML(formatActor(v.instance_id))} · Doc: ${escapeHTML(docLabel)}</div>
      </div>
    `).join("");

    els.rationalesList.innerHTML = fRats.map((r) => `
      <div class="feed-card">
        <div class="feed-head">
          <span><strong>Rationale</strong> · ${escapeHTML(r.id)} (${escapeHTML(r.block_id)})</span>
          <span>${escapeHTML(fmtDateTime(r.created_at))}</span>
        </div>
        <div class="help-text" style="margin-bottom:4px;">
          <strong>Agent:</strong> ${escapeHTML(formatActor(r.instance_id))} · <strong>Doc:</strong> ${escapeHTML(docLabel)}
        </div>
        <div class="feed-title">${escapeHTML(r.claim)}</div>
        <div class="feed-body md-body">${renderMD(r.reasoning)}</div>
      </div>
    `).join("");

    els.commentsList.innerHTML = fCmts.map((c) => `
      <div class="feed-card">
        <div class="feed-head"><span><strong>Comment</strong> · ${escapeHTML(formatActor(c.instance_id || "human_owner"))}</span><span>${escapeHTML(fmtDateTime(c.created_at))}</span></div>
        <div class="help-text" style="margin-bottom:4px;">${escapeHTML(c.block_id)} @ v${c.base_version} · Doc: ${escapeHTML(docLabel)}</div>
        <div class="feed-body md-body">${renderMD(c.content)}</div>
      </div>
    `).join("");
  }

  function renderEvents(events) {
    els.eventCount.textContent = String(events.length);
    const docLabel = state.snapshot ? formatDocLabel(state.snapshot.document.id) : "-";
    els.eventsList.innerHTML = events.map((ev) => {
      const cls = ev.event_type === "CONFLICT" || ev.event_type === "DEADLOCK_ESCALATED"
        ? "conflict"
        : ev.event_type === "EDIT" ? "edit" : "";
      const archCls = ev.archived ? "archived" : "";
      let payloadStr = "";
      try {
        payloadStr = typeof ev.payload === "string" ? ev.payload : JSON.stringify(ev.payload, null, 2);
      } catch {
        payloadStr = String(ev.payload || "");
      }
      return `
        <div class="feed-card ${cls} ${archCls}">
          <div class="feed-head">
            <span><strong>#${ev.id} ${escapeHTML(ev.event_type)}</strong>${ev.archived ? " (archived)" : ""} · ${escapeHTML(ev.block_id || "-")}</span>
            <span>${escapeHTML(fmtDateTime(ev.created_at))}</span>
          </div>
          <div class="help-text" style="margin-bottom:4px;">
            <strong>Agent:</strong> ${escapeHTML(formatActor(ev.instance_id))} · <strong>Doc:</strong> ${escapeHTML(ev.doc_id ? formatDocLabel(ev.doc_id) : docLabel)}
          </div>
          <pre class="feed-body" style="font-family:var(--mono);font-size:11px;margin:0;">${escapeHTML(payloadStr)}</pre>
        </div>
      `;
    }).join("");
  }

  function renderSteerOptions(snap) {
    const curBlk = els.steerBlock.value;
    els.steerBlock.innerHTML = snap.blocks
      .map((b) => `<option value="${escapeHTML(b.id)}">${escapeHTML(b.id)}: ${escapeHTML(b.title)}</option>`)
      .join("");
    if (state.selectedBlockId && snap.blocks.some((b) => b.id === state.selectedBlockId)) {
      els.steerBlock.value = state.selectedBlockId;
    } else if (curBlk && snap.blocks.some((b) => b.id === curBlk)) {
      els.steerBlock.value = curBlk;
    }

    const curMnt = els.steerMention.value;
    const activeInsts = snap.instances.filter((i) => i.status === "ACTIVE");
    const roleCounts = {};
    for (const i of activeInsts) {
      roleCounts[i.role] = (roleCounts[i.role] || 0) + 1;
    }
    const groupOpts = [];
    if (activeInsts.length > 0) {
      groupOpts.push(`<option value="all">@all — All Active Ants (${activeInsts.length})</option>`);
    }
    for (const role of Object.keys(roleCounts)) {
      groupOpts.push(`<option value="role:${escapeHTML(role)}">@role:${escapeHTML(role)} (${roleCounts[role]} ant${roleCounts[role] === 1 ? "" : "s"})</option>`);
    }
    els.steerMention.innerHTML = `<option value="">No @mention</option>` +
      groupOpts.join("") +
      activeInsts
        .map((i) => `<option value="${escapeHTML(i.id)}">@${escapeHTML(i.agent_name)} (${escapeHTML(i.id)})</option>`)
        .join("");
    if (curMnt) els.steerMention.value = curMnt;
  }

  function openModal(id) { document.getElementById(id).classList.remove("hidden"); }
  function closeModal(id) { document.getElementById(id).classList.add("hidden"); }

  async function refreshRoster() {
    if (!state.activeDocId) return;
    const list = document.getElementById("ob-roster-list");
    list.innerHTML = `<div class="help-text">Matching agents...</div>`;
    try {
      const data = await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/roster/suggest`, { method: "POST" });
      const items = data.suggestions || [];
      list.innerHTML = items.map((s) => `
        <div class="roster-card">
          <div>
            <strong>${escapeHTML(s.name)}</strong> [${escapeHTML(s.role)}] · cap=${fmtNum(s.suggested_token_cap)}
            <div class="help-text">${escapeHTML(s.reason)}</div>
          </div>
          <button class="btn btn-secondary btn-xs" data-pick-roster="${escapeHTML(s.agent_id)}" data-pick-model="${escapeHTML(s.model_config_id)}" data-pick-cap="${s.suggested_token_cap}">Select</button>
        </div>
      `).join("");
      list.querySelectorAll("[data-pick-roster]").forEach((btn) => {
        btn.onclick = () => {
          document.getElementById("ob-agent").value = btn.getAttribute("data-pick-roster");
          const mdl = btn.getAttribute("data-pick-model");
          if (mdl) document.getElementById("ob-model").value = mdl;
          document.getElementById("ob-cap").value = btn.getAttribute("data-pick-cap");
        };
      });
    } catch (err) {
      list.innerHTML = `<div class="help-text">${escapeHTML(err.message)}</div>`;
    }
  }

  const replay = {
    steps: [],
    idx: 0,
    timer: null,
  };

  function stopReplayTimer() {
    if (replay.timer) {
      clearInterval(replay.timer);
      replay.timer = null;
    }
    const playBtn = document.getElementById("rp-play");
    if (playBtn) playBtn.textContent = "▶ Play";
  }

  async function openReplayModal(blockId) {
    stopReplayTimer();
    const hist = await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/blocks/${encodeURIComponent(blockId)}/history`);
    replay.steps = hist.steps || [];
    replay.idx = 0;

    document.getElementById("rp-title").textContent = `Replay: ${hist.title} (${hist.block_id}) — ${hist.doc_title}`;
    const slider = document.getElementById("rp-slider");
    slider.min = "0";
    slider.max = String(Math.max(0, replay.steps.length - 1));
    slider.value = "0";

    openModal("modal-replay");
    renderReplayStep();
  }

  function renderReplayStep() {
    const view = document.getElementById("rp-step-view");
    const counter = document.getElementById("rp-counter");
    const slider = document.getElementById("rp-slider");
    if (!replay.steps.length) {
      counter.textContent = "0 steps";
      view.innerHTML = `<div class="help-text">No events recorded for this section yet.</div>`;
      return;
    }

    const s = replay.steps[replay.idx];
    slider.value = String(replay.idx);
    counter.textContent = `Step ${replay.idx + 1} / ${replay.steps.length} (v${s.version})`;

    const actorBadge = s.actor_kind === "human"
      ? `<span class="pill pill-UNDER_REVIEW">Human: ${escapeHTML(s.agent_name || "human_owner")}</span>`
      : s.actor_kind === "agent"
        ? `<span class="pill pill-ACTIVE">Agent: ${escapeHTML(s.agent_name)} (${escapeHTML(s.instance_id)})</span>`
        : `<span class="pill pill-muted">System</span>`;

    const ratHTML = s.rationale_claim
      ? `<div class="block-summary" style="margin-top:8px;"><strong>Rationale:</strong> ${escapeHTML(s.rationale_claim)}<div class="feed-body md-body" style="margin-top:4px;">${renderMD(s.rationale_reasoning || "")}</div></div>`
      : "";

    const diffHTML = s.diff ? `<div style="margin-top:10px;"><div class="field-label">Change Diff</div>${renderDiff(s.diff)}</div>` : "";
    let payloadPretty = "";
    if (!s.diff && s.payload) {
      try {
        payloadPretty = typeof s.payload === "string" ? s.payload : JSON.stringify(s.payload, null, 2);
      } catch {
        payloadPretty = String(s.payload);
      }
    }

    view.innerHTML = `
      <div class="feed-card ${s.event_type === "CONFLICT" ? "conflict" : s.event_type === "EDIT" ? "edit" : ""}">
        <div class="feed-head">
          <span>${actorBadge} <span class="pill pill-muted">${escapeHTML(s.event_type)}</span></span>
          <span>${escapeHTML(fmtDateTime(s.created_at))}</span>
        </div>
        ${s.summary ? `<div class="feed-title">${escapeHTML(s.summary)}</div>` : ""}
        ${ratHTML}
        <div style="margin-top:8px;">
          <div class="field-label">Section Content at Step ${s.step} (v${s.version})</div>
          <div class="block-content md-body" style="background:#fff;border:1px solid var(--border);padding:10px;border-radius:7px;">${renderMD(s.content || "")}</div>
        </div>
        ${diffHTML}
        ${payloadPretty ? `<div style="margin-top:8px;"><div class="field-label">Event Details</div><pre class="feed-body" style="font-family:var(--mono);font-size:11px;margin:0;">${escapeHTML(payloadPretty)}</pre></div>` : ""}
      </div>
    `;
  }

  function bindUI() {
    document.querySelectorAll(".modal-close").forEach((btn) => {
      btn.onclick = () => {
        if (btn.getAttribute("data-close") === "modal-replay") stopReplayTimer();
        closeModal(btn.getAttribute("data-close"));
      };
    });

    document.getElementById("rp-prev").onclick = () => {
      stopReplayTimer();
      if (replay.idx > 0) {
        replay.idx--;
        renderReplayStep();
      }
    };
    document.getElementById("rp-next").onclick = () => {
      stopReplayTimer();
      if (replay.idx < replay.steps.length - 1) {
        replay.idx++;
        renderReplayStep();
      }
    };
    document.getElementById("rp-slider").oninput = (e) => {
      stopReplayTimer();
      replay.idx = parseInt(e.target.value, 10) || 0;
      renderReplayStep();
    };
    document.getElementById("rp-play").onclick = () => {
      if (replay.timer) {
        stopReplayTimer();
        return;
      }
      if (!replay.steps.length) return;
      if (replay.idx >= replay.steps.length - 1) replay.idx = 0;
      document.getElementById("rp-play").textContent = "⏸ Pause";
      renderReplayStep();
      replay.timer = setInterval(() => {
        if (replay.idx < replay.steps.length - 1) {
          replay.idx++;
          renderReplayStep();
        } else {
          stopReplayTimer();
        }
      }, 1200);
    };

    els.docSelect.onchange = async () => {
      state.activeDocId = els.docSelect.value;
      state.selectedBlockId = null;
      state.editingBlockId = null;
      state.editingDraft = null;
      await loadSnapshot(state.activeDocId);
      connectSSE(state.activeDocId);
    };

    document.querySelectorAll(".tab").forEach((btn) => {
      btn.onclick = () => {
        document.querySelectorAll(".tab").forEach((t) => t.classList.remove("active"));
        document.querySelectorAll(".tab-pane").forEach((p) => p.classList.remove("active"));
        btn.classList.add("active");
        document.getElementById(`tab-${btn.dataset.tab}`).classList.add("active");
      };
    });

    els.btnSeed.onclick = async () => {
      els.statusBanner.classList.add("hidden");
      state.editingBlockId = null;
      state.editingDraft = null;
      await api("/api/v1/docs/seed", { method: "POST" });
      state.activeDocId = "doc_demo_01";
      await loadDocs();
    };

    els.btnRace.onclick = async () => {
      if (!state.activeDocId) return;
      els.btnRace.disabled = true;
      try {
        const res = await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/demo-race`, { method: "POST" });
        showBanner(`<strong>Concurrent OCC Race Result:</strong> ${escapeHTML(res.summary)} (winner: <code>${escapeHTML(res.winner_instance)}</code>, conflict-retrier: <code>${escapeHTML(res.retrier_instance)}</code> → final <code>v${res.final_version}</code>)`);
        await loadSnapshot(state.activeDocId);
      } catch (err) {
        showBanner(`Race notice: ${escapeHTML(err.message)}`);
      } finally {
        els.btnRace.disabled = false;
      }
    };

    function openNewBlockForm(preselectBlockId = "") {
      const blocks = state.snapshot?.blocks || [];
      const defaultChecked = new Set();
      if (preselectBlockId) {
        defaultChecked.add(preselectBlockId);
      } else {
        for (const b of blocks) {
          if (b.status === "LOCKED" || b.status === "CONSENSUS") {
            defaultChecked.add(b.id);
          }
        }
      }
      if (els.nbDependsList) {
        els.nbDependsList.innerHTML = blocks.length
          ? blocks.map((b) => `
              <label class="dep-check">
                <input type="checkbox" value="${escapeHTML(b.id)}" ${defaultChecked.has(b.id) ? "checked" : ""} />
                <span>${b.is_constraint ? "🔒 " : ""}${escapeHTML(b.title)}</span>
                <span class="pill pill-${escapeHTML(b.status)}">${escapeHTML(b.status)}</span>
              </label>
            `).join("")
          : `<span class="help-text">No prior blocks yet.</span>`;
      }
      els.newBlockForm.classList.remove("hidden");
      els.newBlockForm.scrollIntoView({ behavior: "smooth", block: "nearest" });
      els.nbTitle.focus();
    }

    els.btnNewBlock.onclick = () => openNewBlockForm("");
    if (els.btnAddBlockBelow) els.btnAddBlockBelow.onclick = () => openNewBlockForm("");
    els.nbCancel.onclick = () => els.newBlockForm.classList.add("hidden");
    els.nbSave.onclick = async () => {
      if (!state.activeDocId) return;
      const title = els.nbTitle.value.trim();
      const content = els.nbContent.value.trim();
      if (!title) {
        showBanner("<strong>Notice:</strong> Please enter a section title.");
        els.nbTitle.focus();
        return;
      }
      const dependsOn = els.nbDependsList
        ? Array.from(els.nbDependsList.querySelectorAll("input[type=checkbox]:checked")).map((cb) => cb.value)
        : [];
      const isConstraint = els.nbConstraint.checked;
      const blockType = isConstraint ? "CONSTRAINT" : (els.nbType ? els.nbType.value : "PARAGRAPH");
      try {
        const created = await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/blocks`, {
          method: "POST",
          body: JSON.stringify({
            title,
            content,
            block_type: blockType,
            is_constraint: isConstraint,
            locked: isConstraint,
            depends_on: dependsOn,
          }),
        });
        els.nbTitle.value = "";
        els.nbContent.value = "";
        if (els.nbType) els.nbType.value = "PARAGRAPH";
        els.nbConstraint.checked = false;
        els.newBlockForm.classList.add("hidden");
        state.selectedBlockId = created.id;
        await loadSnapshot(state.activeDocId);
        showBanner(`<strong>Added continuation block:</strong> ${escapeHTML(created.title)} (<code>${escapeHTML(created.id)}</code>)${dependsOn.length ? ` linked to ${escapeHTML(dependsOn.join(", "))}` : ""}.`);
      } catch (err) {
        showBanner(`<strong>Create Block Failed:</strong> ${escapeHTML(err.message)}`);
      }
    };

    // Steering comment form.
    els.steerForm.onsubmit = async (e) => {
      e.preventDefault();
      if (!state.activeDocId) return;
      const blockId = els.steerBlock.value;
      const content = els.steerText.value.trim();
      if (!blockId || !content) return;
      const mentionTarget = els.steerMention.value;
      const mentions = mentionTarget ? [{ target: mentionTarget, reason: content, expected_action: "REVIEW_OR_COMMENT" }] : [];
      try {
        const res = await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/blocks/${encodeURIComponent(blockId)}/comment`, {
          method: "POST",
          body: JSON.stringify({ content, mentions }),
        });
        els.steerText.value = "";
        if (res.triggered_instances && res.triggered_instances.length) {
          const names = res.triggered_instances.map((id) => formatActor(id)).join(", ");
          showBanner(`<strong>Notified &amp; Started:</strong> ${escapeHTML(names)} is automatically responding to your @tag on <code>${escapeHTML(blockId)}</code>.`);
        }
        await Promise.all([loadSnapshot(state.activeDocId), loadActivity()]);
      } catch (err) {
        showBanner(`<strong>Comment Failed:</strong> ${escapeHTML(err.message)}`);
      }
    };

    // Create / Edit Ant Modal + Ant Architect generator.
    els.btnCreateAnt.onclick = () => openAgentModal(null);
    const tabCreateBtn = document.getElementById("btn-tab-create-ant");
    if (tabCreateBtn) tabCreateBtn.onclick = () => openAgentModal(null);
    document.getElementById("ca-generate").onclick = async () => {
      const prompt = document.getElementById("ca-prompt").value.trim();
      const modelId = document.getElementById("ca-gen-model").value;
      const statusEl = document.getElementById("ca-status");
      if (!prompt) return;
      statusEl.textContent = "Generating AntTemplate via Ant Architect...";
      try {
        const res = await api("/api/v1/agents/generate", {
          method: "POST",
          body: JSON.stringify({ prompt, model_config_id: modelId }),
        });
        const t = res.template;
        document.getElementById("ca-name").value = t.name || "";
        document.getElementById("ca-role").value = t.role || "commenter";
        document.getElementById("ca-tags").value = (t.expertise_tags || []).join(", ");
        document.getElementById("ca-model").value = t.default_model_config_id || modelId;
        document.getElementById("ca-desc").value = t.description || "";
        document.getElementById("ca-sys").value = t.system_prompt || "";
        statusEl.textContent = `Drafted via ${modelId} (${res.usage?.total_tokens || 0} tokens). Review & click Save to Catalog.`;
      } catch (err) {
        statusEl.textContent = `LLM generation failed (${err.message}). You can still fill the fields manually and save.`;
      }
    };
    document.getElementById("ca-save").onclick = async () => {
      const tags = document.getElementById("ca-tags").value.split(",").map((s) => s.trim()).filter(Boolean);
      const role = document.getElementById("ca-role").value;
      const perms = [role];
      if (role !== "viewer") perms.push("commenter");
      if (document.getElementById("ca-duckdb").checked) perms.push("duckdb_reader");
      if (document.getElementById("ca-web").checked) perms.push("web_reader");
      const body = {
        id: state.editingAgentId || "",
        name: document.getElementById("ca-name").value.trim(),
        role,
        expertise_tags: tags,
        default_model_config_id: document.getElementById("ca-model").value,
        description: document.getElementById("ca-desc").value.trim(),
        default_permissions: Array.from(new Set(perms)),
        system_prompt: document.getElementById("ca-sys").value.trim(),
      };
      try {
        const method = state.editingAgentId ? "PUT" : "POST";
        const path = state.editingAgentId
          ? `/api/v1/agents/${encodeURIComponent(state.editingAgentId)}`
          : "/api/v1/agents";
        const saved = await api(path, { method, body: JSON.stringify(body) });
        await loadModelsAndAgents();
        closeModal("modal-create-ant");
        showBanner(`<strong>Saved Agent Template:</strong> <code>${escapeHTML(saved.name)}</code> [${escapeHTML(saved.role)}] updated in catalog.`);
      } catch (err) {
        document.getElementById("ca-status").textContent = `Save failed: ${err.message}`;
      }
    };

    // Onboard Ant Modal.
    els.btnOnboardAnt.onclick = async () => {
      document.getElementById("ob-result").textContent = "";
      await loadModelsAndAgents();
      openModal("modal-onboard");
      await refreshRoster();
    };
    document.getElementById("ob-refresh-roster").onclick = refreshRoster;
    document.getElementById("ob-submit").onclick = async () => {
      const capVal = parseInt(document.getElementById("ob-cap").value, 10);
      const stepsVal = parseInt(document.getElementById("ob-max-steps").value, 10);
      const body = {
        agent_id: document.getElementById("ob-agent").value,
        model_config_id: document.getElementById("ob-model").value,
        role: document.getElementById("ob-role").value,
        review_mode: document.getElementById("ob-review-mode").value,
        token_cap: Number.isFinite(capVal) && capVal > 0 ? capVal : null,
        max_steps_per_turn: Number.isFinite(stepsVal) && stepsVal > 0 ? stepsVal : 8,
      };
      try {
        const res = await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/instances`, {
          method: "POST",
          body: JSON.stringify(body),
        });
        document.getElementById("ob-result").innerHTML = `Onboarded <strong>${escapeHTML(res.instance.id)}</strong> (${escapeHTML(res.instance.review_mode)}) — API Token: <code>${escapeHTML(res.api_token)}</code>`;
        await loadSnapshot(state.activeDocId);
      } catch (err) {
        document.getElementById("ob-result").textContent = `Onboard failed: ${err.message}`;
      }
    };

    // New Doc & Export Markdown.
    const exportMdBtn = document.getElementById("btn-export-md");
    if (exportMdBtn) {
      exportMdBtn.onclick = () => {
        if (!state.activeDocId) return;
        window.location.href = `/api/v1/docs/${encodeURIComponent(state.activeDocId)}/export.md`;
      };
    }
    els.btnNewDoc.onclick = () => openModal("modal-new-doc");
    document.getElementById("nd-save").onclick = async () => {
      const title = document.getElementById("nd-title").value.trim();
      const goal = document.getElementById("nd-goal").value.trim();
      const budget = parseInt(document.getElementById("nd-budget").value, 10) || 200000;
      if (!title || !goal) return;
      const doc = await api("/api/v1/docs", {
        method: "POST",
        body: JSON.stringify({
          title,
          goal,
          token_budget_total: budget,
          blocks: [
            { title: "Problem Statement & Constraints", block_type: "CONSTRAINT", content: goal, is_constraint: true, locked: true },
            { title: "Initial Architecture Draft", block_type: "PARAGRAPH", content: "Draft pending...", is_constraint: false, locked: false },
          ],
        }),
      });
      state.activeDocId = doc.id;
      closeModal("modal-new-doc");
      await loadDocs();
    };

    // Token Budget Controls Modal.
    async function refreshBudgetModal() {
      const snap = state.snapshot;
      if (!snap) return;
      const doc = snap.document;
      const remaining = Math.max(0, doc.token_budget_total - doc.token_budget_used);
      document.getElementById("bg-summary").innerHTML = `Document <strong>${escapeHTML(doc.title)}</strong>: used <strong>${fmtNum(doc.token_budget_used)}</strong> of <strong>${fmtNum(doc.token_budget_total)}</strong> tokens (${fmtNum(remaining)} remaining).`;
      document.getElementById("bg-total").value = String(doc.token_budget_total);
      document.getElementById("bg-status").textContent = "";

      const instWrap = document.getElementById("bg-instances");
      const insts = snap.instances || [];
      if (!insts.length) {
        instWrap.innerHTML = `<div class="help-text">No agent instances on this document.</div>`;
        return;
      }
      instWrap.innerHTML = insts.map((iv) => `
        <div class="feed-card">
          <div class="feed-head">
            <span><strong>${escapeHTML(iv.agent_name)}</strong> (<code>${escapeHTML(iv.id)}</code>)</span>
            <span class="pill pill-${escapeHTML(iv.status)}">${escapeHTML(iv.status)}</span>
          </div>
          <div class="inline-row" style="margin-bottom:0;margin-top:6px;">
            <span class="help-text" style="margin:0;white-space:nowrap;">used ${fmtNum(iv.tokens_used || 0)} /</span>
            <input type="number" class="text-input" data-cap-input="${escapeHTML(iv.id)}" value="${iv.token_cap || ""}" placeholder="unlimited" style="margin-bottom:0;max-width:140px;" />
            <button class="btn btn-secondary btn-xs" data-cap-save="${escapeHTML(iv.id)}">Set Cap</button>
            <button class="btn btn-secondary btn-xs" data-cap-clear="${escapeHTML(iv.id)}">Unlimited</button>
          </div>
        </div>
      `).join("");

      instWrap.querySelectorAll("[data-cap-save]").forEach((btn) => {
        btn.onclick = async () => {
          const instId = btn.getAttribute("data-cap-save");
          const input = instWrap.querySelector(`[data-cap-input="${instId}"]`);
          const val = parseInt(input?.value || "", 10);
          if (!Number.isFinite(val) || val <= 0) {
            document.getElementById("bg-status").textContent = "Enter a positive token cap or click Unlimited.";
            return;
          }
          try {
            await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/instances/${encodeURIComponent(instId)}`, {
              method: "PATCH",
              body: JSON.stringify({ token_cap: val }),
            });
            await loadSnapshot(state.activeDocId);
            await refreshBudgetModal();
            document.getElementById("bg-status").textContent = `Updated cap for ${instId} to ${fmtNum(val)}.`;
          } catch (err) {
            document.getElementById("bg-status").textContent = `Cap update failed: ${err.message}`;
          }
        };
      });

      instWrap.querySelectorAll("[data-cap-clear]").forEach((btn) => {
        btn.onclick = async () => {
          const instId = btn.getAttribute("data-cap-clear");
          try {
            await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/instances/${encodeURIComponent(instId)}`, {
              method: "PATCH",
              body: JSON.stringify({ clear_cap: true }),
            });
            await loadSnapshot(state.activeDocId);
            await refreshBudgetModal();
            document.getElementById("bg-status").textContent = `Removed token cap for ${instId} (unlimited within doc budget).`;
          } catch (err) {
            document.getElementById("bg-status").textContent = `Clear cap failed: ${err.message}`;
          }
        };
      });
    }

    function openBudgetModal() {
      if (!state.snapshot) return;
      openModal("modal-budget");
      refreshBudgetModal();
    }

    const editBudgetBtn = document.getElementById("btn-edit-budget");
    if (editBudgetBtn) editBudgetBtn.onclick = openBudgetModal;
    const budgetWrapEl = document.getElementById("budget-wrap");
    if (budgetWrapEl) budgetWrapEl.onclick = openBudgetModal;

    document.querySelectorAll("[data-add-budget]").forEach((btn) => {
      btn.onclick = async () => {
        const delta = parseInt(btn.getAttribute("data-add-budget"), 10);
        if (!state.activeDocId || !Number.isFinite(delta)) return;
        try {
          const updated = await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/budget`, {
            method: "PATCH",
            body: JSON.stringify({ add_tokens: delta }),
          });
          await loadSnapshot(state.activeDocId);
          await refreshBudgetModal();
          document.getElementById("bg-status").textContent = `Added +${fmtNum(delta)} tokens. New budget: ${fmtNum(updated.token_budget_total)}.`;
        } catch (err) {
          document.getElementById("bg-status").textContent = `Update failed: ${err.message}`;
        }
      };
    });

    document.getElementById("bg-save").onclick = async () => {
      const total = parseInt(document.getElementById("bg-total").value, 10);
      if (!state.activeDocId || !Number.isFinite(total) || total <= 0) {
        document.getElementById("bg-status").textContent = "Enter a valid positive token budget.";
        return;
      }
      try {
        const updated = await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/budget`, {
          method: "PATCH",
          body: JSON.stringify({ token_budget_total: total }),
        });
        await loadSnapshot(state.activeDocId);
        await refreshBudgetModal();
        document.getElementById("bg-status").textContent = `Updated budget to ${fmtNum(updated.token_budget_total)} tokens.`;
      } catch (err) {
        document.getElementById("bg-status").textContent = `Update failed: ${err.message}`;
      }
    };

    // Max Steps per Turn (Agent & Per-Block) Modal.
    let activeStepsInstId = null;

    function refreshStepsModal() {
      const snap = state.snapshot;
      if (!snap || !activeStepsInstId) return;
      const inst = (snap.instances || []).find((i) => i.id === activeStepsInstId);
      if (!inst) return;
      document.getElementById("st-title").textContent = `Max Steps: ${inst.agent_name} (${inst.id})`;
      document.getElementById("st-default").value = String(inst.max_steps_per_turn || 8);

      const blkSel = document.getElementById("st-block");
      const prevBlk = blkSel.value;
      blkSel.innerHTML = (snap.blocks || [])
        .map((b) => `<option value="${escapeHTML(b.id)}">${escapeHTML(b.title)} (${escapeHTML(b.id)})</option>`)
        .join("");
      if (state.selectedBlockId && (snap.blocks || []).some((b) => b.id === state.selectedBlockId)) {
        blkSel.value = state.selectedBlockId;
      } else if (prevBlk && (snap.blocks || []).some((b) => b.id === prevBlk)) {
        blkSel.value = prevBlk;
      }
      const overrides = inst.block_max_steps || {};
      const selOverride = overrides[blkSel.value];
      document.getElementById("st-block-steps").value = selOverride ? String(selOverride) : "";

      const listEl = document.getElementById("st-overrides-list");
      const keys = Object.keys(overrides);
      if (!keys.length) {
        listEl.innerHTML = `<div class="help-text">No per-block overrides set (using default ${inst.max_steps_per_turn || 8} steps).</div>`;
      } else {
        listEl.innerHTML = keys.map((bid) => {
          const blk = (snap.blocks || []).find((x) => x.id === bid);
          return `
            <div class="feed-card" style="display:flex;justify-content:space-between;align-items:center;gap:8px;">
              <span><strong>${escapeHTML(blk ? blk.title : bid)}</strong> (<code>${escapeHTML(bid)}</code>): <strong>${overrides[bid]} steps</strong></span>
              <button class="btn btn-danger btn-xs" data-del-step-blk="${escapeHTML(bid)}">Clear</button>
            </div>
          `;
        }).join("");
        listEl.querySelectorAll("[data-del-step-blk]").forEach((btn) => {
          btn.onclick = async () => {
            await saveStepsUpdate({ block_id: btn.getAttribute("data-del-step-blk"), block_max_steps: 0 }, "Cleared block override.");
          };
        });
      }
    }

    async function saveStepsUpdate(body, successMsg) {
      if (!state.activeDocId || !activeStepsInstId) return;
      try {
        await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/instances/${encodeURIComponent(activeStepsInstId)}`, {
          method: "PATCH",
          body: JSON.stringify(body),
        });
        await loadSnapshot(state.activeDocId);
        refreshStepsModal();
        document.getElementById("st-status").textContent = successMsg;
      } catch (err) {
        document.getElementById("st-status").textContent = `Update failed: ${err.message}`;
      }
    }

    window.openStepsModal = (instId) => {
      activeStepsInstId = instId;
      document.getElementById("st-status").textContent = "";
      refreshStepsModal();
      openModal("modal-steps");
    };

    document.getElementById("st-block").onchange = () => {
      if (!state.snapshot || !activeStepsInstId) return;
      const inst = (state.snapshot.instances || []).find((i) => i.id === activeStepsInstId);
      const val = (inst?.block_max_steps || {})[document.getElementById("st-block").value];
      document.getElementById("st-block-steps").value = val ? String(val) : "";
    };

    document.querySelectorAll("[data-preset-steps]").forEach((btn) => {
      btn.onclick = () => {
        const val = parseInt(btn.getAttribute("data-preset-steps"), 10);
        document.getElementById("st-default").value = String(val);
        saveStepsUpdate({ max_steps_per_turn: val }, `Default max steps set to ${val}.`);
      };
    });

    document.getElementById("st-save-default").onclick = () => {
      const val = parseInt(document.getElementById("st-default").value, 10);
      if (!Number.isFinite(val) || val < 1 || val > 50) {
        document.getElementById("st-status").textContent = "Enter a number between 1 and 50.";
        return;
      }
      saveStepsUpdate({ max_steps_per_turn: val }, `Default max steps set to ${val}.`);
    };

    document.getElementById("st-save-block").onclick = () => {
      const blockId = document.getElementById("st-block").value;
      const val = parseInt(document.getElementById("st-block-steps").value, 10);
      if (!blockId || !Number.isFinite(val) || val < 1 || val > 50) {
        document.getElementById("st-status").textContent = "Select a block and enter steps between 1 and 50.";
        return;
      }
      saveStepsUpdate({ block_id: blockId, block_max_steps: val }, `Set ${blockId} override to ${val} steps.`);
    };

    document.getElementById("st-clear-block").onclick = () => {
      const blockId = document.getElementById("st-block").value;
      if (!blockId) return;
      saveStepsUpdate({ block_id: blockId, block_max_steps: 0 }, `Cleared override for ${blockId}.`);
    };

    document.getElementById("del-blk-confirm").onclick = async () => {
      const blockId = state.pendingDeleteBlockId;
      if (!state.activeDocId || !blockId) return;
      const confirmBtn = document.getElementById("del-blk-confirm");
      const statusEl = document.getElementById("del-blk-status");
      confirmBtn.disabled = true;
      confirmBtn.textContent = "Deleting...";
      try {
        await api(`/api/v1/docs/${encodeURIComponent(state.activeDocId)}/blocks/${encodeURIComponent(blockId)}`, {
          method: "DELETE",
        });
        if (state.selectedBlockId === blockId) state.selectedBlockId = null;
        if (state.editingBlockId === blockId) {
          state.editingBlockId = null;
          state.editingDraft = null;
        }
        if (state.commentingBlockId === blockId) {
          state.commentingBlockId = null;
          state.commentDraft = "";
          state.commentMentions.clear();
        }
        state.pendingDeleteBlockId = null;
        closeModal("modal-delete-block");
        await loadSnapshot(state.activeDocId);
        showBanner(`<strong>Deleted Block:</strong> Removed <code>${escapeHTML(blockId)}</code>.`);
      } catch (err) {
        if (statusEl) statusEl.textContent = `Delete failed: ${err.message}`;
      } finally {
        confirmBtn.disabled = false;
        confirmBtn.textContent = "Delete Block";
      }
    };
  }

  function formatElapsed(iso) {
    if (!iso) return "now";
    const ms = Math.max(0, Date.now() - new Date(iso).getTime());
    const sec = Math.floor(ms / 1000);
    if (sec < 60) return `${sec}s`;
    return `${Math.floor(sec / 60)}m ${sec % 60}s`;
  }

  function fmtNum(n) {
    if (!n) return "0";
    if (n >= 1000) return `${Math.round(n / 100) / 10}k`;
    return String(n);
  }

  function fmtDateTime(iso) {
    if (!iso) return "-";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return String(iso);
    return d.toLocaleString([], {
      year: "numeric",
      month: "short",
      day: "numeric",
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
    });
  }

  function renderMD(raw) {
    if (window.AntOrcMD) return window.AntOrcMD.render(raw);
    return `<pre class="block-content">${escapeHTML(raw)}</pre>`;
  }

  function escapeHTML(str) {
    return String(str ?? "")
      .replaceAll("&", "&amp;")
      .replaceAll("<", "&lt;")
      .replaceAll(">", "&gt;")
      .replaceAll('"', "&quot;");
  }

  init();
})();
