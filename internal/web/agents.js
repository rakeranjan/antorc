(() => {
  const state = {
    agents: [],
    instances: [],
    models: [],
    activeRuns: [],
    selectedAgentId: null,
    editingAgentId: null,
    search: "",
    eventSource: null,
  };

  const els = {
    tplCount: document.getElementById("tpl-count"),
    tplList: document.getElementById("agent-templates-list"),
    instList: document.getElementById("instances-activity-list"),
    instHeading: document.getElementById("instances-heading"),
    instCount: document.getElementById("instances-count"),
    search: document.getElementById("agents-search"),
    banner: document.getElementById("agents-banner"),
    sseBadge: document.getElementById("sse-badge"),
    sseLabel: document.getElementById("sse-label"),
    activityPill: document.getElementById("live-activity-pill"),
    activityText: document.getElementById("live-activity-text"),
    liveRunsBanner: document.getElementById("live-runs-banner"),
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
    els.banner.classList.remove("hidden");
    els.banner.innerHTML = html;
  }

  async function loadAll() {
    const [overview, modelsData] = await Promise.all([
      api("/api/v1/agents/overview"),
      api("/api/v1/models").catch(() => ({ models: [] })),
    ]);
    state.agents = overview.agents || [];
    state.instances = overview.instances || [];
    state.activeRuns = overview.active_runs || [];
    state.models = modelsData.models || [];
    populateModelSelects();
    render();
  }

  function connectGlobalSSE() {
    if (state.eventSource) {
      state.eventSource.close();
      state.eventSource = null;
    }
    const es = new EventSource("/api/v1/events/stream");
    state.eventSource = es;

    es.onopen = () => {
      if (els.sseBadge) els.sseBadge.className = "sse-pill online";
      if (els.sseLabel) els.sseLabel.textContent = "Live";
    };
    es.onerror = () => {
      if (els.sseBadge) els.sseBadge.className = "sse-pill offline";
      if (els.sseLabel) els.sseLabel.textContent = "Reconnecting";
    };
    es.addEventListener("connected", (ev) => {
      try {
        const data = JSON.parse(ev.data || "{}");
        if (Array.isArray(data.active_runs)) {
          state.activeRuns = data.active_runs;
          renderLiveActivity();
        }
      } catch {
        // ignore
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
        // ignore
      }
    });
    es.addEventListener("update", async () => {
      await loadAll();
    });
  }

  function populateModelSelects() {
    const opts = state.models
      .map((m) => `<option value="${escapeHTML(m.id)}">${escapeHTML(m.id)} (${escapeHTML(m.model_name)})</option>`)
      .join("");
    ["ca-gen-model", "ca-model"].forEach((id) => {
      const el = document.getElementById(id);
      if (el) el.innerHTML = opts;
    });
  }

  function renderLiveActivity() {
    const runs = state.activeRuns || [];
    if (els.activityPill && els.activityText) {
      if (!runs.length) {
        els.activityPill.className = "activity-pill idle";
        els.activityText.textContent = "Agents idle";
      } else {
        const first = runs[0];
        const detail = first.current_tool
          ? `${first.agent_name} (${first.current_tool})`
          : `${first.agent_name} (${first.phase || "working"})`;
        els.activityPill.className = "activity-pill working";
        els.activityText.textContent = runs.length === 1
          ? `Working: ${detail}`
          : `${runs.length} working · ${detail}`;
      }
    }
    if (els.liveRunsBanner) {
      if (!runs.length) {
        els.liveRunsBanner.classList.add("hidden");
        els.liveRunsBanner.innerHTML = "";
      } else {
        els.liveRunsBanner.classList.remove("hidden");
        els.liveRunsBanner.innerHTML = runs.map((r) => `
          <div class="live-run-card is-working">
            <div class="live-run-head">
              <span class="work-badge"><span class="work-spinner"></span> ${escapeHTML(r.agent_name)} WORKING</span>
              <span class="pill pill-muted">${escapeHTML(r.max_steps ? `Step ${r.step || 1}/${r.max_steps}` : (r.phase || "active"))} · ${escapeHTML(formatElapsed(r.started_at))}</span>
            </div>
            <div class="live-run-msg">
              <code>${escapeHTML(r.instance_id)}</code> on <a href="/?doc=${encodeURIComponent(r.doc_id)}${r.block_id ? `&block=${encodeURIComponent(r.block_id)}` : ""}" class="btn-link">${escapeHTML(r.doc_title || r.doc_id)}</a>:
              ${r.current_tool ? `<code>${escapeHTML(r.current_tool)}</code> — ` : ""}${escapeHTML(r.message || "Executing...")}
            </div>
            <div class="work-progress-bar"><div class="work-progress-bar-fill"></div></div>
          </div>
        `).join("");
      }
    }
  }

  function render() {
    renderLiveActivity();
    renderTemplates();
    renderInstances();
  }

  function renderTemplates() {
    els.tplCount.textContent = String(state.agents.length);
    const countsByAgent = {};
    for (const item of state.instances) {
      countsByAgent[item.instance.agent_id] = (countsByAgent[item.instance.agent_id] || 0) + 1;
    }

    els.tplList.innerHTML = state.agents.map((a) => {
      const activeCls = state.selectedAgentId === a.id ? "selected" : "";
      const instCount = countsByAgent[a.id] || 0;
      const hasDuckDB = (a.default_permissions || []).includes("duckdb_reader");
      const hasWeb = (a.default_permissions || []).includes("web_reader");
      const tags = (a.expertise_tags || []).map((t) => `<span class="pill pill-muted">${escapeHTML(t)}</span>`).join(" ");
      return `
        <div class="feed-card agent-tpl-card ${activeCls}" data-select-agent="${escapeHTML(a.id)}" style="cursor:pointer;">
          <div class="feed-head">
            <span><strong>${escapeHTML(a.name)}</strong></span>
            <span class="pill pill-ACTIVE">${escapeHTML(a.role)}</span>
          </div>
          <div class="feed-body">${escapeHTML(a.description)}</div>
          <div class="help-text">model: <code>${escapeHTML(a.default_model_config_id || "-")}</code> · instances: <strong>${instCount}</strong>${hasDuckDB ? " · 🦆" : ""}${hasWeb ? " · 🌐" : ""}</div>
          <div class="action-group" style="margin-top:6px;">${tags}</div>
          <div class="approval-actions">
            <button class="btn btn-secondary btn-xs" data-edit-agent="${escapeHTML(a.id)}">View / Edit</button>
          </div>
        </div>
      `;
    }).join("");

    els.tplList.querySelectorAll("[data-select-agent]").forEach((card) => {
      card.onclick = () => {
        const id = card.getAttribute("data-select-agent");
        state.selectedAgentId = state.selectedAgentId === id ? null : id;
        render();
      };
    });

    els.tplList.querySelectorAll("[data-edit-agent]").forEach((btn) => {
      btn.onclick = (e) => {
        e.stopPropagation();
        const agt = state.agents.find((x) => x.id === btn.getAttribute("data-edit-agent"));
        if (agt) openAgentModal(agt);
      };
    });
  }

  function renderInstances() {
    const q = state.search.toLowerCase().trim();
    const filtered = state.instances.filter((item) => {
      const iv = item.instance;
      if (state.selectedAgentId && iv.agent_id !== state.selectedAgentId) return false;
      if (!q) return true;
      const hay = [
        iv.id, iv.agent_name, iv.doc_id, iv.doc_title, iv.role, iv.model_config_id,
        ...item.changes.map((c) => `${c.block_title} ${c.summary} ${c.diff} ${c.rationale_claim} ${c.rationale_reasoning}`),
        ...item.rationales.map((r) => `${r.claim} ${r.reasoning}`),
      ].join(" ").toLowerCase();
      return hay.includes(q);
    });

    const selectedAgent = state.agents.find((a) => a.id === state.selectedAgentId);
    els.instHeading.textContent = selectedAgent
      ? `INSTANCES FOR ${selectedAgent.name.toUpperCase()}`
      : "ALL AGENT INSTANCES, DOCS, CHANGES & THINKING";
    els.instCount.textContent = `${filtered.length} instance${filtered.length === 1 ? "" : "s"}`;

    if (!filtered.length) {
      els.instList.innerHTML = `<div class="card"><div class="help-text">No matching agent instances found. Onboard an agent on the Canvas page first.</div></div>`;
      return;
    }

    els.instList.innerHTML = filtered.map((item) => renderInstanceCard(item)).join("");

    els.instList.querySelectorAll("[data-run-inst]").forEach((btn) => {
      btn.onclick = async () => {
        const docId = btn.getAttribute("data-doc-id");
        const instId = btn.getAttribute("data-run-inst");
        btn.disabled = true;
        btn.textContent = "Running...";
        try {
          const res = await api(`/api/v1/docs/${encodeURIComponent(docId)}/instances/${encodeURIComponent(instId)}/run-turn`, {
            method: "POST",
            body: JSON.stringify({}),
          });
          showBanner(`<strong>${escapeHTML(instId)} Turn Complete:</strong> ${escapeHTML(res.stopped_reason)} in ${res.steps_used} steps (${res.usage?.total_tokens || 0} tokens).`);
          await loadAll();
        } catch (err) {
          showBanner(`<strong>Run Turn Notice (${escapeHTML(instId)}):</strong> ${escapeHTML(err.message)}`);
        } finally {
          btn.disabled = false;
          btn.textContent = "Run Turn";
        }
      };
    });

    els.instList.querySelectorAll("[data-steps-inst]").forEach((btn) => {
      btn.onclick = async () => {
        const docId = btn.getAttribute("data-doc-id");
        const instId = btn.getAttribute("data-steps-inst");
        const curSteps = btn.getAttribute("data-cur-steps") || "8";
        const valStr = window.prompt(`Default Max Steps per Turn for ${instId} (1-50):`, curSteps);
        if (valStr === null) return;
        const val = parseInt(valStr.trim(), 10);
        if (!Number.isFinite(val) || val < 1 || val > 50) {
          showBanner(`<strong>Steps Update Notice:</strong> Enter a number between 1 and 50.`);
          return;
        }
        await api(`/api/v1/docs/${encodeURIComponent(docId)}/instances/${encodeURIComponent(instId)}`, {
          method: "PATCH",
          body: JSON.stringify({ max_steps_per_turn: val }),
        });
        showBanner(`<strong>Updated ${escapeHTML(instId)}:</strong> Default max steps per turn is now ${val}.`);
        await loadAll();
      };
    });

    els.instList.querySelectorAll("[data-reactivate-inst]").forEach((btn) => {
      btn.onclick = async () => {
        const docId = btn.getAttribute("data-doc-id");
        const instId = btn.getAttribute("data-reactivate-inst");
        await api(`/api/v1/docs/${encodeURIComponent(docId)}/instances/${encodeURIComponent(instId)}`, {
          method: "PATCH",
          body: JSON.stringify({ status: "ACTIVE" }),
        });
        showBanner(`<strong>Reactivated ${escapeHTML(instId)}:</strong> History and checkpoint preserved.`);
        await loadAll();
      };
    });

    els.instList.querySelectorAll("[data-del-mem-inst]").forEach((btn) => {
      btn.onclick = async () => {
        const docId = btn.getAttribute("data-del-mem-doc");
        const instId = btn.getAttribute("data-del-mem-inst");
        const key = btn.getAttribute("data-del-mem-key");
        await api(`/api/v1/docs/${encodeURIComponent(docId)}/instances/${encodeURIComponent(instId)}/memory?key=${encodeURIComponent(key)}`, {
          method: "DELETE",
        });
        await loadAll();
      };
    });
  }

  function renderInstanceCard(item) {
    const iv = item.instance;
    const changes = item.changes || [];
    const thinking = item.thinking || [];
    const rats = item.rationales || [];
    const mems = item.working_memory || [];

    const changesHTML = changes.length
      ? changes.map((c) => {
          const verLabel = c.new_version ? `v${c.base_version || c.new_version - 1} → v${c.new_version}` : (c.base_version ? `v${c.base_version}` : "");
          const diffHTML = c.diff ? renderDiff(c.diff) : "";
          const whyHTML = (c.rationale_claim || c.rationale_reasoning)
            ? `<div class="thinking-callout">
                 <div class="field-label">Thinking Behind This Change (${escapeHTML(c.rationale_id || "rationale")})</div>
                 <div><strong>${escapeHTML(c.rationale_claim || "")}</strong></div>
                 <div class="help-text">${escapeHTML(c.rationale_reasoning || "")}</div>
                 ${c.alternatives && c.alternatives.length ? `<div class="help-text">Rejected alternatives: ${escapeHTML(c.alternatives.join("; "))}</div>` : ""}
               </div>`
            : "";
          let payloadPreview = "";
          if (!c.diff && c.payload) {
            try {
              payloadPreview = typeof c.payload === "string" ? c.payload : JSON.stringify(c.payload, null, 2);
            } catch {
              payloadPreview = String(c.payload);
            }
          }
          return `
            <div class="feed-card ${c.event_type === "CONFLICT" ? "conflict" : c.event_type === "EDIT" ? "edit" : ""}">
              <div class="feed-head">
                <span><strong>${escapeHTML(c.event_type)}</strong> · ${escapeHTML(c.block_title || c.block_id || "-")} ${verLabel ? `(${escapeHTML(verLabel)})` : ""}</span>
                <span>${escapeHTML(fmtDateTime(c.created_at))}</span>
              </div>
              ${c.summary ? `<div class="feed-title">${escapeHTML(c.summary)}</div>` : ""}
              ${diffHTML}
              ${whyHTML}
              ${payloadPreview ? `<pre class="feed-body" style="font-family:var(--mono);font-size:11px;margin-top:6px;">${escapeHTML(payloadPreview)}</pre>` : ""}
            </div>
          `;
        }).join("")
      : `<div class="help-text">No document changes recorded by this instance yet.</div>`;

    const thinkingHTML = (thinking.length || rats.length)
      ? [
          ...thinking.map((t) => `
            <div class="feed-card">
              <div class="feed-head">
                <span><strong>THINKING TURN</strong> · ${escapeHTML(t.stopped_reason || "COMPLETED")} (${t.steps_used || 0} steps, ${t.tokens_used || 0} tok)</span>
                <span>${escapeHTML(fmtDateTime(t.created_at))}</span>
              </div>
              ${t.final_message ? `<div class="feed-body md-body">${renderMD(t.final_message)}</div>` : ""}
              ${t.reasoning && t.reasoning.length ? `<pre class="diff-box" style="margin-top:6px;">${escapeHTML(t.reasoning.join("\n---\n"))}</pre>` : ""}
            </div>
          `),
          ...rats.map((r) => `
            <div class="feed-card">
              <div class="feed-head">
                <span><strong>RATIONALE (${escapeHTML(r.id)})</strong> · ${escapeHTML(r.block_id)} (conf=${r.confidence})</span>
                <span>${escapeHTML(fmtDateTime(r.created_at))}</span>
              </div>
              <div class="feed-title">${escapeHTML(r.claim)}</div>
              <div class="feed-body md-body">${renderMD(r.reasoning)}</div>
            </div>
          `),
        ].join("")
      : `<div class="help-text">No thinking traces or rationales recorded yet.</div>`;

    const memoryHTML = mems.length
      ? mems.map((m) => `
          <div class="feed-card ${m.is_stale ? "conflict" : ""}">
            <div class="feed-head">
              <span><strong>${escapeHTML(m.key)}</strong> ${m.block_id ? `(${escapeHTML(m.block_id)} @ v${m.block_version_at_write})` : "(doc-wide)"}${m.is_stale ? ` · STALE (now v${m.current_block_version})` : ""}</span>
              <span>${escapeHTML(fmtDateTime(m.updated_at))} <button class="btn btn-danger btn-xs" data-del-mem-inst="${escapeHTML(iv.id)}" data-del-mem-doc="${escapeHTML(iv.doc_id)}" data-del-mem-key="${escapeHTML(m.key)}">Delete</button></span>
            </div>
            <pre class="feed-body" style="font-family:var(--mono);font-size:11px;margin:0;">${escapeHTML(m.value)}</pre>
          </div>
        `).join("")
      : `<div class="help-text">No private working memory stored.</div>`;

    const activeRun = (state.activeRuns || []).find((r) => r.instance_id === iv.id);
    const isWorking = Boolean(activeRun);

    return `
      <article class="block-card ${isWorking ? "is-working" : ""}">
        <div class="block-head">
          <div>
            <div class="block-title">${escapeHTML(iv.agent_name)} <span class="pill pill-muted">${escapeHTML(iv.id)}</span></div>
            <div class="help-text">
              Working on Doc: <a href="/?doc=${encodeURIComponent(iv.doc_id)}" class="btn-link">${escapeHTML(iv.doc_title || iv.doc_id)}</a>
              <code>(${escapeHTML(iv.doc_id)})</code> · role=<code>${escapeHTML(iv.role)}</code> · model=<code>${escapeHTML(iv.model_config_id)}</code> · mode=${escapeHTML(iv.review_mode)} · steps=${iv.max_steps_per_turn || 8}${Object.keys(iv.block_max_steps || {}).length ? ` (${escapeHTML(Object.entries(iv.block_max_steps).map(([k, v]) => `${k}:${v}`).join(", "))})` : ""} · tokens=${iv.tokens_used || 0}
            </div>
          </div>
          <div class="block-badges">
            <span class="pill pill-${isWorking ? "WORKING" : iv.status}">${isWorking ? `<span class="work-spinner"></span> WORKING` : escapeHTML(iv.status)}</span>
            <button class="btn btn-secondary btn-xs" data-steps-inst="${escapeHTML(iv.id)}" data-doc-id="${escapeHTML(iv.doc_id)}" data-cur-steps="${iv.max_steps_per_turn || 8}">Steps</button>
            ${iv.status === "ACTIVE"
              ? `<button class="btn btn-primary btn-xs" data-run-inst="${escapeHTML(iv.id)}" data-doc-id="${escapeHTML(iv.doc_id)}" ${isWorking ? "disabled" : ""}>${isWorking ? "Working..." : "Run Turn"}</button>`
              : `<button class="btn btn-secondary btn-xs" data-reactivate-inst="${escapeHTML(iv.id)}" data-doc-id="${escapeHTML(iv.doc_id)}">${iv.status === "REVOKED" ? "Reactivate" : "Resume"}</button>`}
            <a href="/?doc=${encodeURIComponent(iv.doc_id)}" class="btn btn-secondary btn-xs" style="text-decoration:none;">Open in Canvas →</a>
          </div>
        </div>
        ${isWorking ? `
          <div class="agent-live-line" style="margin-bottom:8px;">
            <span class="eq-bars" aria-hidden="true"><span></span><span></span><span></span></span>
            <span>${activeRun.max_steps ? `Step ${activeRun.step || 1}/${activeRun.max_steps} · ` : ""}${activeRun.current_tool ? `<code>${escapeHTML(activeRun.current_tool)}</code> · ` : ""}${escapeHTML(activeRun.message || "Working...")}</span>
          </div>
          <div class="work-progress-bar" style="margin-bottom:10px;"><div class="work-progress-bar-fill"></div></div>
        ` : ""}

        <div class="obs-grid">
          <div>
            <div class="field-label">What It Changed &amp; Thinking Behind Changes (${changes.length})</div>
            <div class="feed-list">${changesHTML}</div>
          </div>
          <div>
            <div class="field-label">Thinking Traces &amp; Rationales (${thinking.length + rats.length})</div>
            <div class="feed-list">${thinkingHTML}</div>
            <div class="field-label" style="margin-top:10px;">Private Working Memory (${mems.length})</div>
            <div class="feed-list">${memoryHTML}</div>
          </div>
        </div>
      </article>
    `;
  }

  function renderDiff(diffText) {
    const lines = diffText.split("\n").map((line) => {
      if (line.startsWith("+ ")) return `<div class="diff-add">${escapeHTML(line)}</div>`;
      if (line.startsWith("- ")) return `<div class="diff-del">${escapeHTML(line)}</div>`;
      return `<div>${escapeHTML(line)}</div>`;
    });
    return `<div class="diff-box">${lines.join("")}</div>`;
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
    document.getElementById("modal-create-ant").classList.remove("hidden");
  }

  function bindUI() {
    els.search.oninput = () => {
      state.search = els.search.value;
      renderInstances();
    };
    document.getElementById("btn-show-all-agents").onclick = () => {
      state.selectedAgentId = null;
      render();
    };
    document.getElementById("btn-refresh").onclick = loadAll;
    document.getElementById("btn-create-ant").onclick = () => openAgentModal(null);
    document.querySelectorAll(".modal-close").forEach((btn) => {
      btn.onclick = () => document.getElementById(btn.getAttribute("data-close")).classList.add("hidden");
    });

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
        statusEl.textContent = `Drafted via ${modelId} (${res.usage?.total_tokens || 0} tokens). Review & Save.`;
      } catch (err) {
        statusEl.textContent = `LLM generation failed (${err.message}). Fill fields manually and save.`;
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
        const path = state.editingAgentId ? `/api/v1/agents/${encodeURIComponent(state.editingAgentId)}` : "/api/v1/agents";
        const saved = await api(path, { method, body: JSON.stringify(body) });
        document.getElementById("modal-create-ant").classList.add("hidden");
        showBanner(`<strong>Saved Agent:</strong> <code>${escapeHTML(saved.name)}</code> [${escapeHTML(saved.role)}]`);
        await loadAll();
      } catch (err) {
        document.getElementById("ca-status").textContent = `Save failed: ${err.message}`;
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
    return escapeHTML(raw);
  }

  function escapeHTML(str) {
    return String(str ?? "")
      .replaceAll("&", "&amp;")
      .replaceAll("<", "&lt;")
      .replaceAll(">", "&gt;")
      .replaceAll('"', "&quot;");
    setInterval(() => {
      if (state.activeRuns.length > 0) {
        renderLiveActivity();
      }
    }, 1000);
  }

  bindUI();
  loadAll();
  connectGlobalSSE();
})();
