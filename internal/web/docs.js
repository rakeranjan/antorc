(() => {
  const state = {
    docs: [],
    activeRuns: [],
    search: "",
    filter: "ALL",
    eventSource: null,
  };

  const els = {
    kpis: document.getElementById("docs-kpis"),
    livePanel: document.getElementById("live-runs-panel"),
    liveCount: document.getElementById("live-runs-count"),
    liveList: document.getElementById("live-runs-list"),
    docsList: document.getElementById("docs-list"),
    docsCount: document.getElementById("docs-count"),
    search: document.getElementById("docs-search"),
    filter: document.getElementById("docs-filter"),
    banner: document.getElementById("docs-banner"),
    sseBadge: document.getElementById("sse-badge"),
    sseLabel: document.getElementById("sse-label"),
    activityPill: document.getElementById("live-activity-pill"),
    activityText: document.getElementById("live-activity-text"),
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
    const data = await api("/api/v1/docs/overview");
    state.docs = data.docs || [];
    state.activeRuns = data.active_runs || [];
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
      els.sseBadge.className = "sse-pill online";
      els.sseLabel.textContent = "Live";
    };
    es.onerror = () => {
      els.sseBadge.className = "sse-pill offline";
      els.sseLabel.textContent = "Reconnecting";
    };
    es.addEventListener("connected", (ev) => {
      try {
        const data = JSON.parse(ev.data || "{}");
        if (Array.isArray(data.active_runs)) {
          state.activeRuns = data.active_runs;
          renderActivityOnly();
        }
      } catch {
        // ignore malformed payload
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

  function renderActivityOnly() {
    renderTopActivityPill();
    renderLiveRunsPanel();
  }

  function render() {
    renderTopActivityPill();
    renderKPIs();
    renderLiveRunsPanel();
    renderDocs();
  }

  function renderTopActivityPill() {
    const runs = state.activeRuns || [];
    if (!runs.length) {
      els.activityPill.className = "activity-pill idle";
      els.activityText.textContent = "Agents idle";
      return;
    }
    const first = runs[0];
    const detail = first.current_tool
      ? `${first.agent_name} (${first.current_tool})`
      : `${first.agent_name} (${first.phase || "working"})`;
    els.activityPill.className = "activity-pill working";
    els.activityText.textContent = runs.length === 1
      ? `Working: ${detail}`
      : `${runs.length} agents working · ${detail}`;
  }

  function renderKPIs() {
    const totalDocs = state.docs.length;
    let totalBlocks = 0;
    let finalizedBlocks = 0;
    let attentionCount = 0;
    let activeInstances = 0;

    for (const d of state.docs) {
      const p = d.progress || {};
      totalBlocks += p.total_blocks || 0;
      finalizedBlocks += p.finalized_blocks || 0;
      attentionCount += (p.pending_token_requests || 0) + (p.pending_steward_previews || 0) + (p.contested_blocks || 0) + (p.escalated_blocks || 0);
      activeInstances += (d.instances || []).filter((i) => i.status === "ACTIVE").length;
    }
    const overallPct = totalBlocks > 0 ? Math.round((finalizedBlocks / totalBlocks) * 100) : 0;
    const workingNow = state.activeRuns.length;

    els.kpis.innerHTML = `
      <div class="kpi-card">
        <div class="kpi-label">Documents</div>
        <div class="kpi-value">${totalDocs}</div>
        <div class="kpi-sub">${activeInstances} active agent instance${activeInstances === 1 ? "" : "s"}</div>
      </div>
      <div class="kpi-card">
        <div class="kpi-label">Section Completion</div>
        <div class="kpi-value">${overallPct}%</div>
        <div class="kpi-sub">${finalizedBlocks} / ${totalBlocks} sections finalized</div>
      </div>
      <div class="kpi-card ${workingNow > 0 ? "is-working" : ""}">
        <div class="kpi-label">Working Right Now</div>
        <div class="kpi-value">
          ${workingNow > 0 ? `<span class="work-dot" aria-hidden="true"></span>` : ""}${workingNow}
        </div>
        <div class="kpi-sub">${workingNow > 0 ? "Live execution in progress" : "No active turns right now"}</div>
      </div>
      <div class="kpi-card ${attentionCount > 0 ? "kpi-warn" : ""}">
        <div class="kpi-label">Needs Attention</div>
        <div class="kpi-value">${attentionCount}</div>
        <div class="kpi-sub">Pending approvals, vetoes, or escalations</div>
      </div>
    `;
  }

  function renderLiveRunsPanel() {
    const runs = state.activeRuns || [];
    if (!runs.length) {
      els.livePanel.classList.add("hidden");
      els.liveList.innerHTML = "";
      return;
    }
    els.livePanel.classList.remove("hidden");
    els.liveCount.textContent = `${runs.length} working`;
    els.liveList.innerHTML = runs.map((r) => {
      const stepLabel = r.max_steps ? `Step ${r.step || 1}/${r.max_steps}` : (r.phase || "working");
      const elapsed = formatElapsed(r.started_at);
      return `
        <div class="live-run-card is-working">
          <div class="live-run-head">
            <span class="work-badge"><span class="work-spinner"></span> WORKING</span>
            <span class="pill pill-muted">${escapeHTML(stepLabel)} · ${escapeHTML(elapsed)}</span>
          </div>
          <div class="live-run-title">
            <strong>${escapeHTML(r.agent_name)}</strong>
            <span class="help-text">(${escapeHTML(r.instance_id)})</span>
          </div>
          <div class="help-text">
            Doc: <a class="btn-link" href="/?doc=${encodeURIComponent(r.doc_id)}${r.block_id ? `&block=${encodeURIComponent(r.block_id)}` : ""}">${escapeHTML(r.doc_title || r.doc_id)}</a>
            ${r.block_id ? ` · Section: <code>${escapeHTML(r.block_id)}</code>` : ""}
          </div>
          <div class="live-run-msg">
            ${r.current_tool ? `<code>${escapeHTML(r.current_tool)}</code> — ` : ""}${escapeHTML(r.message || "Executing...")}
          </div>
          <div class="work-progress-bar"><div class="work-progress-bar-fill"></div></div>
        </div>
      `;
    }).join("");
  }

  function renderDocs() {
    const q = state.search.toLowerCase().trim();
    const runsByDoc = {};
    for (const r of state.activeRuns) {
      (runsByDoc[r.doc_id] = runsByDoc[r.doc_id] || []).push(r);
    }

    const filtered = state.docs.filter((item) => {
      const doc = item.document;
      const p = item.progress || {};
      const docRuns = runsByDoc[doc.id] || [];
      const attention = (p.pending_token_requests || 0) + (p.pending_steward_previews || 0) + (p.contested_blocks || 0) + (p.escalated_blocks || 0);

      if (state.filter === "WORKING" && docRuns.length === 0) return false;
      if (state.filter === "ATTENTION" && attention === 0) return false;
      if (state.filter === "IN_PROGRESS" && p.total_blocks > 0 && p.finalized_blocks === p.total_blocks) return false;
      if (state.filter === "COMPLETED" && (p.total_blocks === 0 || p.finalized_blocks < p.total_blocks)) return false;

      if (!q) return true;
      const hay = [
        doc.id,
        doc.title,
        doc.goal,
        doc.status,
        ...(item.blocks || []).map((b) => `${b.id} ${b.title} ${b.status}`),
        ...(item.instances || []).map((i) => `${i.id} ${i.agent_name} ${i.role} ${i.model_config_id}`),
      ].join(" ").toLowerCase();
      return hay.includes(q);
    });

    els.docsCount.textContent = `${filtered.length} doc${filtered.length === 1 ? "" : "s"}`;
    if (!filtered.length) {
      els.docsList.innerHTML = `<div class="card"><div class="help-text">No documents match the current filter.</div></div>`;
      return;
    }

    els.docsList.innerHTML = filtered.map((item) => renderDocCard(item, runsByDoc[item.document.id] || [])).join("");

    els.docsList.querySelectorAll("[data-budget-doc]").forEach((btn) => {
      btn.onclick = async () => {
        const docId = btn.getAttribute("data-budget-doc");
        const curTotal = parseInt(btn.getAttribute("data-budget-total") || "200000", 10);
        const input = window.prompt(`Increase or set total token budget for ${docId} (current: ${curTotal}):`, String(curTotal + 100000));
        if (input === null) return;
        const val = parseInt(input.trim(), 10);
        if (!Number.isFinite(val) || val <= 0) {
          showBanner(`<strong>Budget Update Cancelled:</strong> Enter a valid positive number.`);
          return;
        }
        try {
          const updated = await api(`/api/v1/docs/${encodeURIComponent(docId)}/budget`, {
            method: "PATCH",
            body: JSON.stringify({ token_budget_total: val }),
          });
          showBanner(`<strong>Budget Updated (${escapeHTML(docId)}):</strong> New total is ${fmtNum(updated.token_budget_total)} tokens.`);
          await loadAll();
        } catch (err) {
          showBanner(`<strong>Budget Update Failed:</strong> ${escapeHTML(err.message)}`);
        }
      };
    });

    els.docsList.querySelectorAll("[data-reactivate-doc]").forEach((btn) => {
      btn.onclick = async () => {
        const docId = btn.getAttribute("data-reactivate-doc");
        const instId = btn.getAttribute("data-reactivate-inst");
        await api(`/api/v1/docs/${encodeURIComponent(docId)}/instances/${encodeURIComponent(instId)}`, {
          method: "PATCH",
          body: JSON.stringify({ status: "ACTIVE" }),
        });
        showBanner(`<strong>Reactivated ${escapeHTML(instId)} on ${escapeHTML(docId)}:</strong> Resuming with full history &amp; checkpoint.`);
        await loadAll();
      };
    });

    els.docsList.querySelectorAll("[data-run-doc]").forEach((btn) => {
      btn.onclick = async () => {
        const docId = btn.getAttribute("data-run-doc");
        const instId = btn.getAttribute("data-run-inst");
        btn.disabled = true;
        btn.textContent = "Working...";
        try {
          const res = await api(`/api/v1/docs/${encodeURIComponent(docId)}/instances/${encodeURIComponent(instId)}/run-turn`, {
            method: "POST",
            body: JSON.stringify({}),
          });
          showBanner(`<strong>${escapeHTML(instId)} on ${escapeHTML(docId)}:</strong> ${escapeHTML(res.stopped_reason)} in ${res.steps_used} steps (${res.usage?.total_tokens || 0} tokens).`);
          await loadAll();
        } catch (err) {
          showBanner(`<strong>Run Turn Notice (${escapeHTML(instId)}):</strong> ${escapeHTML(err.message)}`);
        } finally {
          btn.disabled = false;
          btn.textContent = "Run Turn";
        }
      };
    });
  }

  function renderDocCard(item, docRuns) {
    const doc = item.document;
    const p = item.progress || {};
    const blocks = item.blocks || [];
    const instances = item.instances || [];
    const recent = item.recent_events || [];

    const runByInst = {};
    const runByBlock = {};
    for (const r of docRuns) {
      runByInst[r.instance_id] = r;
      if (r.block_id) runByBlock[r.block_id] = r;
    }

    const total = p.total_blocks || 0;
    const segPct = (n) => (total > 0 ? ((n / total) * 100).toFixed(2) : "0");
    const budgetPct = doc.token_budget_total > 0 ? Math.min(100, Math.round((doc.token_budget_used / doc.token_budget_total) * 100)) : 0;

    const attentionBadges = [];
    if (p.escalated_blocks > 0) attentionBadges.push(`<span class="pill pill-ESCALATED">${p.escalated_blocks} Escalated</span>`);
    if (p.contested_blocks > 0) attentionBadges.push(`<span class="pill pill-CONTESTED">${p.contested_blocks} Contested</span>`);
    if (p.pending_token_requests > 0) attentionBadges.push(`<span class="pill pill-PAUSED_AWAITING_BUDGET">${p.pending_token_requests} Token Req</span>`);
    if (p.pending_steward_previews > 0) attentionBadges.push(`<span class="pill pill-UNDER_REVIEW">${p.pending_steward_previews} Steward Preview</span>`);
    if (p.unresolved_comments > 0) attentionBadges.push(`<span class="pill pill-muted">${p.unresolved_comments} Open Comments</span>`);

    const blocksHTML = blocks.length
      ? blocks.map((b) => {
          const activeOnBlock = runByBlock[b.id];
          return `
            <a href="/?doc=${encodeURIComponent(doc.id)}&block=${encodeURIComponent(b.id)}"
               class="doc-block-chip ${activeOnBlock ? "is-working" : ""}"
               title="Open ${escapeHTML(b.title)} in Canvas">
              <span>${b.is_constraint ? "🔒 " : ""}${escapeHTML(b.title)}</span>
              <span class="pill pill-muted">v${b.version}</span>
              <span class="pill pill-${escapeHTML(b.status)}">${escapeHTML(b.status)}</span>
              ${activeOnBlock ? `<span class="work-badge"><span class="work-spinner"></span> ${escapeHTML(activeOnBlock.agent_name)}</span>` : ""}
              ${b.unresolved_comments > 0 ? `<span class="pill pill-muted">${b.unresolved_comments} cmt</span>` : ""}
            </a>
          `;
        }).join("")
      : `<div class="help-text">No sections added yet.</div>`;

    const instancesHTML = instances.length
      ? instances.map((iv) => {
          const activeRun = runByInst[iv.id];
          const isWorking = Boolean(activeRun);
          return `
            <div class="doc-agent-row ${isWorking ? "is-working" : ""}">
              <div class="doc-agent-info">
                <div class="doc-agent-name">
                  <strong>${escapeHTML(iv.agent_name)}</strong>
                  <code>${escapeHTML(iv.id)}</code>
                  <span class="pill pill-muted">${escapeHTML(iv.role)}</span>
                  <span class="pill pill-${isWorking ? "WORKING" : escapeHTML(iv.status)}">
                    ${isWorking ? `<span class="work-spinner"></span> WORKING` : escapeHTML(iv.status)}
                  </span>
                </div>
                <div class="help-text">
                  model: <code>${escapeHTML(iv.model_config_id)}</code> · mode: ${escapeHTML(iv.review_mode || "INFORMED")} · steps: ${iv.max_steps_per_turn || 8} · tok: ${fmtNum(iv.tokens_used || 0)}${iv.token_cap ? ` / ${fmtNum(iv.token_cap)}` : ""}
                </div>
                ${isWorking ? `
                  <div class="agent-live-line">
                    <span class="eq-bars" aria-hidden="true"><span></span><span></span><span></span></span>
                    <span>
                      ${activeRun.max_steps ? `Step ${activeRun.step || 1}/${activeRun.max_steps} · ` : ""}
                      ${activeRun.current_tool ? `<code>${escapeHTML(activeRun.current_tool)}</code> · ` : ""}
                      ${escapeHTML(activeRun.message || "Working...")}
                    </span>
                  </div>
                ` : ""}
              </div>
              <div class="action-group">
                ${iv.status === "ACTIVE" ? `
                  <button class="btn btn-primary btn-xs" data-run-doc="${escapeHTML(doc.id)}" data-run-inst="${escapeHTML(iv.id)}" ${isWorking ? "disabled" : ""}>
                    ${isWorking ? "Working..." : "Run Turn"}
                  </button>
                ` : `
                  <button class="btn btn-secondary btn-xs" data-reactivate-doc="${escapeHTML(doc.id)}" data-reactivate-inst="${escapeHTML(iv.id)}">
                    ${iv.status === "REVOKED" ? "Reactivate" : "Resume"}
                  </button>
                `}
                <a href="/agents" class="btn btn-secondary btn-xs" style="text-decoration:none;">Observe</a>
              </div>
            </div>
          `;
        }).join("")
      : `<div class="help-text">No agents assigned to this document yet. <a class="btn-link" href="/?doc=${encodeURIComponent(doc.id)}">Onboard on Canvas</a></div>`;

    const recentHTML = recent.length
      ? recent.map((ev) => `
          <div class="doc-recent-item">
            <span>
              <strong>${escapeHTML(ev.event_type)}</strong>
              ${ev.agent_name || ev.instance_id ? ` · ${escapeHTML(ev.agent_name || ev.instance_id)}` : ""}
              ${ev.block_title || ev.block_id ? ` on <em>${escapeHTML(ev.block_title || ev.block_id)}</em>` : ""}
              ${ev.summary ? ` — ${escapeHTML(ev.summary)}` : ""}
            </span>
            <span class="help-text" style="margin:0;white-space:nowrap;">${escapeHTML(fmtDateTime(ev.created_at))}</span>
          </div>
        `).join("")
      : `<div class="help-text">No events recorded yet.</div>`;

    return `
      <article class="card doc-card ${docRuns.length > 0 ? "is-working" : ""}">
        <div class="block-head" style="margin-bottom:8px;">
          <div>
            <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;">
              <h3 style="margin:0;font-size:16px;">${escapeHTML(doc.title)}</h3>
              <span class="pill pill-muted">${escapeHTML(doc.id)}</span>
              <span class="pill pill-${escapeHTML(doc.status)}">${escapeHTML(doc.status)}</span>
              ${docRuns.length > 0 ? `<span class="work-badge"><span class="work-spinner"></span> ${docRuns.length} agent${docRuns.length === 1 ? "" : "s"} working</span>` : ""}
            </div>
            <div class="help-text" style="margin-top:4px;">${escapeHTML(doc.goal)}</div>
          </div>
          <div class="action-group">
            <a href="/api/v1/docs/${encodeURIComponent(doc.id)}/export.md" class="btn btn-secondary btn-sm" style="text-decoration:none;" title="Download document as Markdown (.md)">Export .md</a>
            <button class="btn btn-secondary btn-sm" data-budget-doc="${escapeHTML(doc.id)}" data-budget-total="${doc.token_budget_total}">+ Budget</button>
            <a href="/?doc=${encodeURIComponent(doc.id)}" class="btn btn-primary btn-sm" style="text-decoration:none;">Open in Canvas</a>
          </div>
        </div>

        <div class="doc-meta-strip">
          <span>Created: ${escapeHTML(fmtDateTime(doc.created_at))}</span>
          <span>·</span>
          <span>Last Activity: ${escapeHTML(fmtDateTime(item.last_activity_at || doc.updated_at))}</span>
          <span>·</span>
          <span>Edits: <strong>${p.total_edits || 0}</strong></span>
          <span>·</span>
          <span>Events: <strong>${p.total_events || 0}</strong></span>
          <span>·</span>
          <span>Budget: <strong>${fmtNum(doc.token_budget_used)} / ${fmtNum(doc.token_budget_total)}</strong> (${budgetPct}%)</span>
        </div>

        <!-- Segmented Section Progress Bar -->
        <div class="doc-progress-section">
          <div class="doc-progress-head">
            <span><strong>Section Progress:</strong> ${p.finalized_blocks || 0} / ${total} finalized (${p.completion_pct || 0}%)</span>
            <span class="help-text" style="margin:0;">
              Locked ${p.locked_blocks || 0} · Consensus ${p.consensus_blocks || 0} · Review ${p.under_review_blocks || 0} · Draft ${p.draft_blocks || 0}${(p.contested_blocks || 0) > 0 ? ` · Contested ${p.contested_blocks}` : ""}${(p.escalated_blocks || 0) > 0 ? ` · Escalated ${p.escalated_blocks}` : ""}
            </span>
          </div>
          <div class="seg-bar" role="progressbar" aria-valuenow="${p.completion_pct || 0}" aria-valuemin="0" aria-valuemax="100">
            <div class="seg seg-LOCKED" style="width:${segPct(p.locked_blocks || 0)}%" title="Locked: ${p.locked_blocks || 0}"></div>
            <div class="seg seg-CONSENSUS" style="width:${segPct(p.consensus_blocks || 0)}%" title="Consensus: ${p.consensus_blocks || 0}"></div>
            <div class="seg seg-UNDER_REVIEW" style="width:${segPct(p.under_review_blocks || 0)}%" title="Under Review: ${p.under_review_blocks || 0}"></div>
            <div class="seg seg-DRAFT" style="width:${segPct(p.draft_blocks || 0)}%" title="Draft: ${p.draft_blocks || 0}"></div>
            <div class="seg seg-CONTESTED" style="width:${segPct(p.contested_blocks || 0)}%" title="Contested: ${p.contested_blocks || 0}"></div>
            <div class="seg seg-ESCALATED" style="width:${segPct(p.escalated_blocks || 0)}%" title="Escalated: ${p.escalated_blocks || 0}"></div>
          </div>
          ${attentionBadges.length ? `<div class="action-group" style="margin-top:8px;">${attentionBadges.join("")}</div>` : ""}
        </div>

        <div class="obs-grid" style="margin-top:12px;">
          <div>
            <div class="field-label">Sections (${blocks.length})</div>
            <div class="doc-blocks-wrap">${blocksHTML}</div>
          </div>
          <div>
            <div class="field-label">Agents Working on This Doc (${instances.length})</div>
            <div class="feed-list" style="margin-bottom:0;">${instancesHTML}</div>
          </div>
        </div>

        <div style="margin-top:12px;border-top:1px solid var(--border);padding-top:10px;">
          <div class="field-label">Recent Activity</div>
          <div class="doc-recent-list">${recentHTML}</div>
        </div>
      </article>
    `;
  }

  function formatElapsed(iso) {
    if (!iso) return "now";
    const ms = Math.max(0, Date.now() - new Date(iso).getTime());
    const sec = Math.floor(ms / 1000);
    if (sec < 60) return `${sec}s`;
    const min = Math.floor(sec / 60);
    return `${min}m ${sec % 60}s`;
  }

  function fmtDateTime(iso) {
    if (!iso) return "-";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return String(iso);
    return d.toLocaleString(undefined, {
      year: "numeric",
      month: "short",
      day: "numeric",
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
    });
  }

  function fmtNum(n) {
    if (n >= 1000) return `${(n / 1000).toFixed(1)}k`;
    return String(n || 0);
  }

  function escapeHTML(str) {
    return String(str ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  function openModal(id) {
    document.getElementById(id).classList.remove("hidden");
  }

  function closeModal(id) {
    document.getElementById(id).classList.add("hidden");
  }

  function bindUI() {
    els.search.oninput = () => {
      state.search = els.search.value;
      renderDocs();
    };
    els.filter.onchange = () => {
      state.filter = els.filter.value;
      renderDocs();
    };
    document.getElementById("btn-refresh").onclick = () => loadAll();
    document.getElementById("btn-new-doc").onclick = () => openModal("modal-new-doc");

    document.querySelectorAll(".modal-close").forEach((btn) => {
      btn.onclick = () => closeModal(btn.getAttribute("data-close"));
    });

    document.getElementById("nd-save").onclick = async () => {
      const title = document.getElementById("nd-title").value.trim();
      const goal = document.getElementById("nd-goal").value.trim();
      const budget = parseInt(document.getElementById("nd-budget").value, 10) || 200000;
      if (!title || !goal) {
        alert("Title and goal are required.");
        return;
      }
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
      closeModal("modal-new-doc");
      document.getElementById("nd-title").value = "";
      document.getElementById("nd-goal").value = "";
      showBanner(`<strong>Created document:</strong> ${escapeHTML(doc.title)} (<code>${escapeHTML(doc.id)}</code>)`);
      await loadAll();
    };

    // Update elapsed timers every second while agents are running.
    setInterval(() => {
      if (state.activeRuns.length > 0) {
        renderLiveRunsPanel();
      }
    }, 1000);
  }

  bindUI();
  loadAll();
  connectGlobalSSE();
})();
