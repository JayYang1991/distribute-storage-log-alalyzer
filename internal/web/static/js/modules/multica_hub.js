// Multica-aligned hub: Autopilots (Cron/Webhook), Inbox notifications,
// Interactive blocking questions, and Usage & Analytics dashboard.
(function () {
  const app = window.app;
  const el = id => document.getElementById(id);
  const esc = value => String(value == null ? "" : value)
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");

  const formatNum = n => {
    const num = Number(n) || 0;
    if (num >= 1000000) return `${(num / 1000000).toFixed(2)}M`;
    if (num >= 1000) return `${(num / 1000).toFixed(1)}K`;
    return String(num);
  };

  const formatDurationShort = ms => {
    const val = Number(ms) || 0;
    if (val <= 0) return "-";
    if (val < 1000) return `${val}ms`;
    const sec = Math.round(val / 1000);
    if (sec < 60) return `${sec}s`;
    const min = Math.floor(sec / 60);
    const remSec = sec % 60;
    if (min < 60) return remSec ? `${min}m ${remSec}s` : `${min}m`;
    const hr = Math.floor(min / 60);
    return `${hr}h ${min % 60}m`;
  };

  const authHeaders = (jsonBody = false) => {
    const headers = {};
    if (app.token) headers["Authorization"] = `Bearer ${app.token}`;
    if (jsonBody) headers["Content-Type"] = "application/json";
    return headers;
  };

  const apiFetch = async (path, options = {}) => {
    const hasBody = options.body !== undefined;
    const resp = await fetch(`/api/diagnosis/${path}`, {
      ...options,
      headers: {
        ...authHeaders(hasBody),
        ...(options.headers || {})
      },
      body: hasBody ? (typeof options.body === "string" ? options.body : JSON.stringify(options.body)) : undefined
    });
    const text = await resp.text();
    let data = null;
    try { data = text ? JSON.parse(text) : null; } catch (_) { data = text; }
    if (!resp.ok) {
      const msg = (data && typeof data === "object" && (data.error || data.message)) ? (data.error || data.message) : (text || `HTTP ${resp.status}`);
      throw new Error(msg);
    }
    return data;
  };

  Object.assign(app, {
    autopilots: [],
    autopilotEditingID: null,
    inboxItems: [],
    inboxFilter: "all",
    inboxUnreadCount: 0,
    inboxAttentionCount: 0,
    inboxPreferences: { include_stage_handoffs: false },
    analyticsData: null,

    // ================= Autopilots =================
    async loadAutopilots() {
      const container = el("ma-autopilots-list");
      const emptyEl = el("ma-autopilots-empty");
      try {
        const list = await apiFetch("autopilots", { method: "GET" });
        this.autopilots = Array.isArray(list) ? list : [];
        const badge = el("ma-autopilot-count-badge");
        if (badge) badge.textContent = `${this.autopilots.length} 条巡检`;
        this.renderAutopilots();
      } catch (err) {
        if (emptyEl) emptyEl.style.display = "none";
        if (container) container.innerHTML = `<div class="ma-empty" style="color: var(--danger-color, #ef4444);">加载自动化巡检失败：${esc(err.message)}</div>`;
      }
    },

    renderAutopilots() {
      const container = el("ma-autopilots-list");
      const emptyEl = el("ma-autopilots-empty");
      if (!container) return;
      const list = Array.isArray(this.autopilots) ? this.autopilots : [];
      if (list.length === 0) {
        container.innerHTML = "";
        if (emptyEl) emptyEl.style.display = "block";
        return;
      }
      if (emptyEl) emptyEl.style.display = "none";
      const statusLabels = {
        running: "执行中",
        done: "已交付",
        failed: "失败",
        blocked: "阻塞待确认",
        cancelled: "已取消",
        skipped: "并发跳过"
      };
      container.innerHTML = list.map(ap => {
        const targetLabel = ap.target_kind === "solo"
          ? `独立专家: ${ap.agent_id || "-"}`
          : `小队: ${ap.squad_id || "-"}`;
        const triggerBadges = [];
        if (ap.schedule_cron) triggerBadges.push(`<span class="mc-pill mc-pill-cron">⏰ ${esc(ap.schedule_cron)} (${esc(ap.timezone || "UTC")})</span>`);
        if (ap.webhook_enabled) triggerBadges.push(`<span class="mc-pill mc-pill-webhook">🔗 Webhook 已启用</span>`);
        const nextStr = ap.next_run_at && !ap.next_run_at.startsWith("0001-")
          ? new Date(ap.next_run_at).toLocaleString()
          : "-";
        const lastStatus = ap.last_status ? (statusLabels[ap.last_status] || ap.last_status) : "尚未执行";
        return `
          <div class="card mc-autopilot-card ${ap.enabled ? "" : "is-paused"}">
            <div class="mc-autopilot-header">
              <div style="min-width: 0;">
                <div class="mc-autopilot-title">
                  <span class="mc-status-dot ${ap.enabled ? "online" : "offline"}"></span>
                  <strong>${esc(ap.name)}</strong>
                  <span class="badge ${ap.enabled ? "badge-success" : "badge-secondary"}" style="font-size: 11px;">${ap.enabled ? "已启用" : "已暂停"}</span>
                </div>
                ${ap.description ? `<div class="mc-autopilot-desc">${esc(ap.description)}</div>` : ""}
              </div>
              <div class="mc-autopilot-actions">
                <button type="button" class="btn btn-primary btn-xs" onclick="app.triggerAutopilotNow('${esc(ap.id)}')">▶ 立即运行</button>
                <button type="button" class="btn btn-secondary btn-xs" onclick="app.toggleAutopilotEnabled('${esc(ap.id)}', ${ap.enabled ? "false" : "true"})">${ap.enabled ? "⏸ 暂停" : "▶ 启用"}</button>
                <button type="button" class="btn btn-secondary btn-xs" onclick="app.openAutopilotRunsModal('${esc(ap.id)}')">📜 历史</button>
                <button type="button" class="btn btn-secondary btn-xs" onclick="app.openAutopilotModal('${esc(ap.id)}')">编辑</button>
                <button type="button" class="btn btn-secondary btn-xs" style="color: var(--danger-color, #ef4444);" onclick="app.deleteAutopilot('${esc(ap.id)}')">删除</button>
              </div>
            </div>
            <div class="mc-autopilot-meta">
              <span class="mc-pill">${esc(targetLabel)}</span>
              ${triggerBadges.join("")}
              <span class="mc-meta-text">下次计划: <strong>${esc(nextStr)}</strong></span>
              <span class="mc-meta-text">累计触发: <strong>${Number(ap.run_count) || 0}</strong> (失败 ${Number(ap.failure_count) || 0})</span>
              <span class="mc-meta-text">最近状态: <strong>${esc(lastStatus)}</strong></span>
            </div>
            ${ap.webhook_enabled ? `
              <div class="mc-webhook-row">
                <span style="font-size: 11.5px; color: var(--text-muted);">Webhook 路径:</span>
                <code class="mc-webhook-code">${esc(ap.webhook_path || `/api/diagnosis/autopilot-webhooks/${ap.id}`)}</code>
                <button type="button" class="btn btn-secondary btn-xs" onclick="app.copyAutopilotWebhookInfo('${esc(ap.id)}')">复制 URL</button>
                <button type="button" class="btn btn-secondary btn-xs" onclick="app.rotateAutopilotSecret('${esc(ap.id)}')">轮换密钥</button>
              </div>
            ` : ""}
          </div>
        `;
      }).join("");
    },

    async openAutopilotModal(id) {
      if (!this.multiAgentConfig && typeof this.ensureMultiAgentConfig === "function") {
        try { await this.ensureMultiAgentConfig(); } catch (_) {}
      }
      const cfg = this.multiAgentConfig || { squads: [], agents: [] };
      const ap = id ? (this.autopilots || []).find(item => item.id === id) : null;
      this.autopilotEditingID = ap ? ap.id : null;

      const squadSel = el("ap-squad-id");
      if (squadSel) {
        squadSel.innerHTML = (cfg.squads || []).map(sq => `<option value="${esc(sq.id)}">${esc(sq.name || sq.id)} (${esc(sq.id)})</option>`).join("");
      }
      const agentSel = el("ap-agent-id");
      if (agentSel) {
        agentSel.innerHTML = (cfg.agents || []).map(ag => `<option value="${esc(ag.id)}">${esc(ag.name || ag.id)} (${esc(ag.id)})</option>`).join("");
      }
      const arcSel = el("ap-archive-id");
      if (arcSel && Array.isArray(this.archives)) {
        arcSel.innerHTML = this.archives
          .filter(a => a.status === "ready")
          .map(a => `<option value="${esc(a.id)}">${esc(a.filename || a.id)}</option>`)
          .join("");
      }

      if (el("ap-editor-title")) el("ap-editor-title").textContent = ap ? `编辑自动化巡检：${ap.name}` : "新建自动化巡检";
      if (el("ap-name")) el("ap-name").value = ap?.name || "";
      if (el("ap-description")) el("ap-description").value = ap?.description || "";
      if (el("ap-target-kind")) el("ap-target-kind").value = ap?.target_kind || "squad";
      if (squadSel && ap?.squad_id) squadSel.value = ap.squad_id;
      if (agentSel && ap?.agent_id) agentSel.value = ap.agent_id;
      if (el("ap-archive-mode")) el("ap-archive-mode").value = ap?.archive_mode || "";
      if (arcSel && ap?.archive_id) arcSel.value = ap.archive_id;
      if (el("ap-title-template")) el("ap-title-template").value = ap?.title_template || "[巡检] {{autopilot}} ({{datetime}})";
      if (el("ap-runbook")) el("ap-runbook").value = ap?.runbook || "";
      if (el("ap-cron")) el("ap-cron").value = ap?.schedule_cron || "";
      if (el("ap-timezone")) el("ap-timezone").value = ap?.timezone || "Asia/Shanghai";
      if (el("ap-max-concurrent")) el("ap-max-concurrent").value = ap?.max_concurrent_runs || 1;
      if (el("ap-priority")) el("ap-priority").value = ap?.priority || 0;
      if (el("ap-webhook-enabled")) el("ap-webhook-enabled").checked = Boolean(ap?.webhook_enabled);
      if (el("ap-enabled")) el("ap-enabled").checked = ap ? Boolean(ap.enabled) : true;
      if (el("ap-editor-message")) el("ap-editor-message").textContent = "";
      if (el("ap-secret-reveal")) el("ap-secret-reveal").hidden = true;

      this.onAutopilotTargetKindChange();
      this.onAutopilotArchiveModeChange();
      if (typeof this.openModal === "function") this.openModal("modal-autopilot-editor");
    },

    closeAutopilotModal() {
      if (typeof this.closeModal === "function") this.closeModal("modal-autopilot-editor");
    },

    onAutopilotTargetKindChange() {
      const kind = el("ap-target-kind")?.value || "squad";
      const squadRow = el("ap-squad-row");
      const agentRow = el("ap-agent-row");
      if (squadRow) squadRow.style.display = kind === "squad" ? "" : "none";
      if (agentRow) agentRow.style.display = kind === "solo" ? "" : "none";
    },

    onAutopilotArchiveModeChange() {
      const mode = el("ap-archive-mode")?.value || "";
      const arcRow = el("ap-archive-id-row");
      if (arcRow) arcRow.style.display = mode === "fixed" ? "" : "none";
    },

    applyAutopilotCronPreset(expr) {
      const input = el("ap-cron");
      if (input) input.value = expr;
    },

    async saveAutopilot() {
      const msgEl = el("ap-editor-message");
      const name = (el("ap-name")?.value || "").trim();
      const targetKind = el("ap-target-kind")?.value || "squad";
      const squadID = el("ap-squad-id")?.value || "";
      const agentID = el("ap-agent-id")?.value || "";
      const archiveMode = el("ap-archive-mode")?.value || "";
      const archiveID = el("ap-archive-id")?.value || "";
      const runbook = (el("ap-runbook")?.value || "").trim();
      const scheduleCron = (el("ap-cron")?.value || "").trim();
      const webhookEnabled = Boolean(el("ap-webhook-enabled")?.checked);

      if (!name) {
        if (msgEl) msgEl.textContent = "请填写巡检名称";
        return;
      }
      if (!runbook) {
        if (msgEl) msgEl.textContent = "请填写执行手册 (Runbook)";
        return;
      }
      if (!scheduleCron && !webhookEnabled) {
        if (msgEl) msgEl.textContent = "请至少填写 Cron 计划或启用 Webhook 触发";
        return;
      }

      const payload = {
        name,
        description: (el("ap-description")?.value || "").trim(),
        enabled: Boolean(el("ap-enabled")?.checked),
        target_kind: targetKind,
        squad_id: targetKind === "squad" ? squadID : "",
        agent_id: targetKind === "solo" ? agentID : "",
        archive_mode: archiveMode,
        archive_id: archiveMode === "fixed" ? archiveID : "",
        title_template: (el("ap-title-template")?.value || "").trim(),
        runbook,
        priority: parseInt(el("ap-priority")?.value || "0", 10) || 0,
        schedule_cron: scheduleCron,
        timezone: (el("ap-timezone")?.value || "UTC").trim() || "UTC",
        webhook_enabled: webhookEnabled,
        execution_mode: "create_task",
        max_concurrent_runs: parseInt(el("ap-max-concurrent")?.value || "1", 10) || 1
      };

      try {
        const path = this.autopilotEditingID ? `autopilots/${encodeURIComponent(this.autopilotEditingID)}` : "autopilots";
        const method = this.autopilotEditingID ? "PUT" : "POST";
        const saved = await apiFetch(path, { method, body: payload });
        if (saved && saved.webhook_secret) {
          const reveal = el("ap-secret-reveal");
          const code = el("ap-secret-value");
          if (code) code.textContent = saved.webhook_secret;
          if (reveal) reveal.hidden = false;
          if (msgEl) msgEl.textContent = "";
          if (typeof this.showNotification === "function") {
            this.showNotification("已保存！请立即复制并妥善保存一次性 Webhook 密钥。", "warning");
          }
        } else {
          this.closeAutopilotModal();
          if (typeof this.showNotification === "function") this.showNotification("自动化巡检已保存", "success");
        }
        await this.loadAutopilots();
      } catch (err) {
        if (msgEl) msgEl.textContent = err.message;
      }
    },

    async toggleAutopilotEnabled(id, enabled) {
      try {
        await apiFetch(`autopilots/${encodeURIComponent(id)}/toggle`, { method: "POST", body: { enabled: Boolean(enabled) } });
        if (typeof this.showNotification === "function") this.showNotification(enabled ? "巡检已启用" : "巡检已暂停", "success");
        await this.loadAutopilots();
      } catch (err) {
        if (typeof this.showNotification === "function") this.showNotification(`操作失败：${err.message}`, "danger");
      }
    },

    async triggerAutopilotNow(id) {
      try {
        const res = await apiFetch(`autopilots/${encodeURIComponent(id)}/trigger`, { method: "POST", body: { payload: "" } });
        if (typeof this.showNotification === "function") {
          this.showNotification(`已触发巡检任务 ${res?.job?.id || ""}`, "success");
        }
        await this.loadAutopilots();
        if (typeof this.loadSquadTasks === "function") this.loadSquadTasks();
      } catch (err) {
        if (typeof this.showNotification === "function") this.showNotification(`触发失败：${err.message}`, "warning");
      }
    },

    async deleteAutopilot(id) {
      if (typeof confirm === "function" && !confirm("确认删除该自动化巡检及其历史记录？")) return;
      try {
        await apiFetch(`autopilots/${encodeURIComponent(id)}`, { method: "DELETE" });
        if (typeof this.showNotification === "function") this.showNotification("已删除自动化巡检", "success");
        await this.loadAutopilots();
      } catch (err) {
        if (typeof this.showNotification === "function") this.showNotification(`删除失败：${err.message}`, "danger");
      }
    },

    async rotateAutopilotSecret(id) {
      if (typeof confirm === "function" && !confirm("轮换后旧 Webhook 密钥将立即失效，确认继续？")) return;
      try {
        const res = await apiFetch(`autopilots/${encodeURIComponent(id)}/rotate-secret`, { method: "POST" });
        if (res && res.webhook_secret) {
          if (typeof prompt === "function") {
            prompt("请立即复制新的 Webhook 密钥（仅显示一次）：", res.webhook_secret);
          } else if (typeof this.showNotification === "function") {
            this.showNotification(`新密钥已生成：${res.webhook_secret}`, "warning");
          }
        }
        await this.loadAutopilots();
      } catch (err) {
        if (typeof this.showNotification === "function") this.showNotification(`轮换密钥失败：${err.message}`, "danger");
      }
    },

    async copyAutopilotWebhookInfo(id) {
      const origin = (typeof window !== "undefined" && window.location && window.location.origin) ? window.location.origin : "";
      const fullURL = `${origin}/api/diagnosis/autopilot-webhooks/${id}`;
      try {
        if (typeof navigator !== "undefined" && navigator.clipboard && navigator.clipboard.writeText) {
          await navigator.clipboard.writeText(fullURL);
          if (typeof this.showNotification === "function") this.showNotification("已复制 Webhook URL", "success");
          return;
        }
      } catch (_) {}
      if (typeof prompt === "function") prompt("Webhook URL：", fullURL);
    },

    async openAutopilotRunsModal(id) {
      const tbody = el("ap-runs-tbody");
      const titleEl = el("ap-runs-title");
      const ap = (this.autopilots || []).find(item => item.id === id);
      if (titleEl) titleEl.textContent = `巡检执行历史：${ap ? ap.name : id}`;
      if (tbody) tbody.innerHTML = `<tr><td colspan="5" class="ma-empty">加载中...</td></tr>`;
      if (typeof this.openModal === "function") this.openModal("modal-autopilot-runs");
      try {
        const runs = await apiFetch(`autopilots/${encodeURIComponent(id)}/runs?limit=50`, { method: "GET" });
        if (!tbody) return;
        if (!Array.isArray(runs) || runs.length === 0) {
          tbody.innerHTML = `<tr><td colspan="5" class="ma-empty">暂无触发记录</td></tr>`;
          return;
        }
        tbody.innerHTML = runs.map(r => `
          <tr>
            <td>${esc(r.started_at ? new Date(r.started_at).toLocaleString() : "-")}</td>
            <td><span class="mc-pill">${esc(r.trigger_source || "-")}</span></td>
            <td><span class="badge ${r.status === "done" ? "badge-success" : (r.status === "failed" ? "badge-danger" : "badge-secondary")}">${esc(r.status)}</span></td>
            <td>${r.job_id ? `<a href="javascript:void(0)" onclick="app.closeModal('modal-autopilot-runs'); app.openSquadWorkbench('${esc(r.job_id)}')">${esc(r.job_id)}</a>` : "-"}</td>
            <td>${r.duration_ms ? esc(formatDurationShort(r.duration_ms)) : (r.error ? `<span style="color: var(--danger-color, #ef4444);">${esc(r.error)}</span>` : "-")}</td>
          </tr>
        `).join("");
      } catch (err) {
        if (tbody) tbody.innerHTML = `<tr><td colspan="5" class="ma-empty" style="color: var(--danger-color, #ef4444);">加载失败：${esc(err.message)}</td></tr>`;
      }
    },

    // ================= Inbox =================
    openInboxFromTopBar() {
      if (typeof this.switchTab === "function") this.switchTab("squad-tasks");
      if (typeof this.switchSquadTasksSubview === "function") this.switchSquadTasksSubview("inbox");
    },

    updateInboxBadges(unread, attention) {
      this.inboxUnreadCount = Number(unread) || 0;
      this.inboxAttentionCount = Number(attention) || 0;
      const topBadge = el("inbox-top-badge");
      if (topBadge) {
        topBadge.textContent = String(this.inboxUnreadCount);
        topBadge.style.display = this.inboxUnreadCount > 0 ? "inline-block" : "none";
      }
      const subBadge = el("ma-inbox-unread-badge");
      if (subBadge) {
        subBadge.textContent = this.inboxUnreadCount > 0 ? `${this.inboxUnreadCount} 未读` : "0 未读";
        subBadge.className = this.inboxAttentionCount > 0 ? "badge badge-warning" : "badge";
      }
    },

    async loadInboxSummary() {
      if (!this.token || !this.currentUser || this.currentUser.role === "guest") {
        const ind = el("inbox-top-indicator");
        if (ind) ind.style.display = "none";
        return;
      }
      const ind = el("inbox-top-indicator");
      if (ind) ind.style.display = "flex";
      try {
        const sum = await apiFetch("inbox/summary", { method: "GET" });
        this.updateInboxBadges(sum?.unread, sum?.attention);
      } catch (_) {}
    },

    async loadInbox(filter) {
      if (filter) this.inboxFilter = filter;
      const activeFilter = this.inboxFilter || "all";
      const listEl = el("ma-inbox-list");
      try {
        const res = await apiFetch(`inbox?status=${encodeURIComponent(activeFilter)}&limit=100`, { method: "GET" });
        this.inboxItems = Array.isArray(res?.items) ? res.items : [];
        if (res?.preferences) this.inboxPreferences = res.preferences;
        const prefCheck = el("ma-inbox-pref-handoffs");
        if (prefCheck) prefCheck.checked = Boolean(this.inboxPreferences?.include_stage_handoffs);
        this.updateInboxBadges(res?.unread, res?.attention);
        this.renderInbox();
      } catch (err) {
        if (listEl) listEl.innerHTML = `<div class="ma-empty" style="color: var(--danger-color, #ef4444);">加载收件箱失败：${esc(err.message)}</div>`;
      }
    },

    setInboxFilter(filter) {
      this.inboxFilter = filter || "all";
      ["all", "unread", "attention", "archived"].forEach(key => {
        const btn = el(`ma-inbox-filter-${key}`);
        if (btn && btn.classList && btn.classList.toggle) {
          btn.classList.toggle("active", key === this.inboxFilter);
        }
      });
      this.loadInbox(this.inboxFilter);
    },

    renderInbox() {
      const listEl = el("ma-inbox-list");
      const emptyEl = el("ma-inbox-empty");
      if (!listEl) return;
      const items = Array.isArray(this.inboxItems) ? this.inboxItems : [];
      if (items.length === 0) {
        listEl.innerHTML = "";
        if (emptyEl) emptyEl.style.display = "block";
        return;
      }
      if (emptyEl) emptyEl.style.display = "none";
      const kindIcons = {
        task_done: "✅",
        autopilot_done: "✅",
        task_blocked: "❓",
        task_failed: "🔴",
        autopilot_failed: "🚨",
        mention: "💬",
        stage_handoff: "🔄"
      };
      listEl.innerHTML = items.map(it => {
        const icon = kindIcons[it.kind] || "📬";
        const ts = it.created_at ? new Date(it.created_at).toLocaleString() : "";
        const qMountId = `inb-bq-${esc(it.id)}`;
        return `
          <div class="card mc-inbox-item ${it.read ? "is-read" : "is-unread"} sev-${esc(it.severity || "info")}">
            <div class="mc-inbox-head">
              <div class="mc-inbox-title">
                <span class="mc-inbox-icon">${icon}</span>
                <strong>${esc(it.title)}</strong>
                ${!it.read ? `<span class="badge badge-primary" style="font-size: 10px;">未读</span>` : ""}
              </div>
              <span class="mc-meta-text">${esc(ts)}</span>
            </div>
            ${it.summary ? `<div class="mc-inbox-summary">${esc(it.summary)}</div>` : ""}
            ${Array.isArray(it.blocking_questions) && it.blocking_questions.length > 0 && it.job_id ? `<div id="${qMountId}" class="mc-bq-mount"></div>` : ""}
            <div class="mc-inbox-actions">
              ${it.job_id ? `<button type="button" class="btn btn-primary btn-xs" onclick="app.openInboxTask('${esc(it.id)}')">打开任务工作台</button>` : ""}
              <button type="button" class="btn btn-secondary btn-xs" onclick="app.markInboxItemRead('${esc(it.id)}', ${it.read ? "false" : "true"})">${it.read ? "标为未读" : "标为已读"}</button>
              <button type="button" class="btn btn-secondary btn-xs" onclick="app.archiveInboxItem('${esc(it.id)}', ${it.archived ? "false" : "true"})">${it.archived ? "取消归档" : "归档"}</button>
              <button type="button" class="btn btn-secondary btn-xs" style="color: var(--danger-color, #ef4444);" onclick="app.deleteInboxItem('${esc(it.id)}')">删除</button>
            </div>
          </div>
        `;
      }).join("");

      items.forEach(it => {
        if (Array.isArray(it.blocking_questions) && it.blocking_questions.length > 0 && it.job_id) {
          const mount = el(`inb-bq-${it.id}`);
          if (mount) {
            this.renderBlockingQuestionsCard(mount, { id: it.job_id }, { blocking_questions: it.blocking_questions }, {
              inboxItemId: it.id,
              onSubmitted: () => this.loadInbox(this.inboxFilter)
            });
          }
        }
      });
    },

    async openInboxTask(itemId) {
      const it = (this.inboxItems || []).find(item => item.id === itemId);
      if (!it || !it.job_id) return;
      if (!it.read) {
        await this.markInboxItemRead(it.id, true);
      }
      if (typeof this.openSquadWorkbench === "function") {
        this.openSquadWorkbench(it.job_id);
      }
    },

    async markInboxItemRead(id, read) {
      try {
        await apiFetch(`inbox/${encodeURIComponent(id)}/read`, { method: "POST", body: { read: Boolean(read) } });
        await this.loadInbox(this.inboxFilter);
      } catch (err) {
        if (typeof this.showNotification === "function") this.showNotification(`操作失败：${err.message}`, "danger");
      }
    },

    async markAllInboxRead() {
      try {
        await apiFetch("inbox/mark-all-read", { method: "POST" });
        await this.loadInbox(this.inboxFilter);
        if (typeof this.showNotification === "function") this.showNotification("已全部标为已读", "success");
      } catch (err) {
        if (typeof this.showNotification === "function") this.showNotification(`操作失败：${err.message}`, "danger");
      }
    },

    async archiveInboxItem(id, archived) {
      try {
        await apiFetch(`inbox/${encodeURIComponent(id)}/archive`, { method: "POST", body: { archived: Boolean(archived) } });
        await this.loadInbox(this.inboxFilter);
      } catch (err) {
        if (typeof this.showNotification === "function") this.showNotification(`操作失败：${err.message}`, "danger");
      }
    },

    async deleteInboxItem(id) {
      try {
        await apiFetch(`inbox/${encodeURIComponent(id)}`, { method: "DELETE" });
        await this.loadInbox(this.inboxFilter);
      } catch (err) {
        if (typeof this.showNotification === "function") this.showNotification(`删除失败：${err.message}`, "danger");
      }
    },

    async toggleInboxStageHandoffs(enabled) {
      try {
        const res = await apiFetch("inbox/preferences", { method: "PUT", body: { include_stage_handoffs: Boolean(enabled) } });
        this.inboxPreferences = res || { include_stage_handoffs: Boolean(enabled) };
        if (typeof this.showNotification === "function") {
          this.showNotification(enabled ? "已开启阶段交接通知" : "已关闭阶段交接通知（仅发送最终交付与阻塞/提及）", "success");
        }
      } catch (err) {
        if (typeof this.showNotification === "function") this.showNotification(`更新偏好失败：${err.message}`, "danger");
      }
    },

    // ================= Interactive Blocking Questions =================
    renderBlockingQuestionsCard(containerEl, job, resultOrIssue, options = {}) {
      if (!containerEl) return;
      const questions = (resultOrIssue && Array.isArray(resultOrIssue.blocking_questions))
        ? resultOrIssue.blocking_questions
        : ((job && job.issues && job.issues[0] && job.issues[0].result && Array.isArray(job.issues[0].result.blocking_questions))
          ? job.issues[0].result.blocking_questions
          : []);
      if (!job || !job.id || questions.length === 0) {
        containerEl.innerHTML = "";
        if (containerEl.style) containerEl.style.display = "none";
        return;
      }
      if (containerEl.style) containerEl.style.display = "block";
      const prefix = `bq-${esc(job.id)}-${esc(options.inboxItemId || "wb")}`;
      containerEl.innerHTML = `
        <div class="mc-bq-card" data-job-id="${esc(job.id)}">
          <div class="mc-bq-header">❓ 智能体请求人工澄清（请选择或补充后一键恢复）</div>
          ${questions.map((q, idx) => {
            const opts = Array.isArray(q.options) ? q.options : [];
            const inputType = q.multi_select ? "checkbox" : "radio";
            return `
              <div class="mc-bq-item" data-qid="${esc(q.id || `Q${idx + 1}`)}" data-prompt="${esc(q.prompt)}">
                <div class="mc-bq-prompt">${idx + 1}. ${esc(q.prompt)}</div>
                ${opts.length > 0 ? `<div class="mc-bq-options">
                  ${opts.map((opt, oi) => `
                    <label class="mc-bq-option">
                      <input type="${inputType}" name="${prefix}-q-${idx}" value="${esc(opt)}" ${oi === 0 && !q.multi_select ? "checked" : ""}>
                      <span>${esc(opt)}</span>
                    </label>
                  `).join("")}
                </div>` : ""}
                ${(q.allow_custom || opts.length === 0) ? `
                  <input type="text" class="form-control form-control-sm mc-bq-custom" data-qid="${esc(q.id || `Q${idx + 1}`)}" placeholder="自定义补充说明（选填）">
                ` : ""}
              </div>
            `;
          }).join("")}
          <div class="mc-bq-footer">
            <button type="button" class="btn btn-primary btn-xs" id="${prefix}-submit">✅ 提交回答并恢复任务</button>
          </div>
        </div>
      `;

      const submitBtn = el(`${prefix}-submit`);
      if (submitBtn) {
        submitBtn.onclick = () => this.submitBlockingQuestionAnswers(job.id, containerEl, options.inboxItemId || "", options.onSubmitted);
      }
    },

    async submitBlockingQuestionAnswers(jobId, containerEl, inboxItemId, onSubmitted) {
      if (!containerEl) return;
      const items = containerEl.querySelectorAll ? containerEl.querySelectorAll(".mc-bq-item") : [];
      const answers = [];
      Array.from(items).forEach(node => {
        const qid = node.getAttribute ? (node.getAttribute("data-qid") || "") : "";
        const prompt = node.getAttribute ? (node.getAttribute("data-prompt") || "") : "";
        const values = [];
        const checked = node.querySelectorAll ? node.querySelectorAll("input[type='radio']:checked, input[type='checkbox']:checked") : [];
        Array.from(checked).forEach(inp => {
          if (inp.value) values.push(inp.value);
        });
        const customInput = node.querySelector ? node.querySelector(".mc-bq-custom") : null;
        if (customInput && customInput.value && customInput.value.trim()) {
          values.push(customInput.value.trim());
        }
        if (values.length > 0) {
          answers.push({ id: qid, prompt, values });
        }
      });
      if (answers.length === 0) {
        if (typeof this.showNotification === "function") this.showNotification("请至少回答一个问题后再提交", "warning");
        return;
      }
      try {
        await apiFetch(`squad-tasks/${encodeURIComponent(jobId)}/resume`, {
          method: "POST",
          body: { guidance: "", answers }
        });
        if (inboxItemId) {
          try { await apiFetch(`inbox/${encodeURIComponent(inboxItemId)}/read`, { method: "POST", body: { read: true } }); } catch (_) {}
        }
        if (typeof this.showNotification === "function") this.showNotification("已提交回答，任务已恢复执行", "success");
        if (typeof onSubmitted === "function") onSubmitted();
      } catch (err) {
        if (typeof this.showNotification === "function") this.showNotification(`提交回答失败：${err.message}`, "danger");
      }
    },

    // ================= Usage & Analytics =================
    async loadUsageAnalytics() {
      const range = el("ma-analytics-range")?.value || "30d";
      const scope = el("ma-analytics-scope")?.value || "all";
      const trigger = el("ma-analytics-trigger")?.value || "all";
      const query = `analytics?range=${encodeURIComponent(range)}&scope=${encodeURIComponent(scope)}&trigger=${encodeURIComponent(trigger)}`;
      try {
        this.analyticsData = await apiFetch(query, { method: "GET" });
        this.renderUsageAnalytics();
      } catch (err) {
        const container = el("ma-analytics-summary-grid");
        if (container) container.innerHTML = `<div class="ma-empty" style="color: var(--danger-color, #ef4444);">加载用量统计失败：${esc(err.message)}</div>`;
      }
    },

    renderAnalyticsTrendSvg(series) {
      const pts = Array.isArray(series) ? series : [];
      if (pts.length === 0) {
        return `<div class="ma-empty" style="padding: 28px 0;">所选时间范围内暂无任务数据</div>`;
      }
      const width = 760;
      const height = 180;
      const padL = 40;
      const padR = 16;
      const padT = 16;
      const padB = 28;
      const innerW = width - padL - padR;
      const innerH = height - padT - padB;
      const maxJobs = Math.max(1, ...pts.map(p => Number(p.jobs) || 0));
      const barW = Math.max(6, Math.min(36, Math.floor(innerW / pts.length) - 4));
      const step = innerW / pts.length;
      const bars = pts.map((p, idx) => {
        const total = Number(p.jobs) || 0;
        const done = Number(p.done) || 0;
        const failed = Number(p.failed) || 0;
        const x = padL + idx * step + (step - barW) / 2;
        const hTotal = Math.round((total / maxJobs) * innerH);
        const hDone = Math.round((done / maxJobs) * innerH);
        const hFail = Math.round((failed / maxJobs) * innerH);
        const yTotal = padT + innerH - hTotal;
        const label = String(p.date || "").slice(5);
        return `
          <g>
            <title>${esc(p.date)}: 总计 ${total}, 成功 ${done}, 失败 ${failed}, Tokens ${formatNum(p.total_tokens)}</title>
            <rect x="${x}" y="${yTotal}" width="${barW}" height="${hTotal}" rx="3" fill="var(--primary, #6366f1)" opacity="0.28"></rect>
            ${hDone > 0 ? `<rect x="${x}" y="${padT + innerH - hDone}" width="${barW}" height="${hDone}" rx="2" fill="#10b981"></rect>` : ""}
            ${hFail > 0 ? `<rect x="${x}" y="${padT + innerH - hDone - hFail}" width="${barW}" height="${hFail}" rx="2" fill="#ef4444"></rect>` : ""}
            ${pts.length <= 16 || idx % Math.ceil(pts.length / 10) === 0 ? `<text x="${x + barW / 2}" y="${height - 8}" text-anchor="middle" font-size="10" fill="var(--text-muted, #94a3b8)">${esc(label)}</text>` : ""}
          </g>
        `;
      }).join("");
      return `
        <svg viewBox="0 0 ${width} ${height}" class="mc-analytics-svg" role="img" aria-label="每日任务与交付趋势图">
          <line x1="${padL}" y1="${padT + innerH}" x2="${width - padR}" y2="${padT + innerH}" stroke="var(--border-color, #334155)" stroke-width="1"></line>
          <text x="${padL - 6}" y="${padT + 8}" text-anchor="end" font-size="10" fill="var(--text-muted, #94a3b8)">${maxJobs}</text>
          <text x="${padL - 6}" y="${padT + innerH}" text-anchor="end" font-size="10" fill="var(--text-muted, #94a3b8)">0</text>
          ${bars}
        </svg>
      `;
    },

    renderUsageAnalytics() {
      const data = this.analyticsData;
      if (!data) return;
      const sum = data.summary || {};
      const grid = el("ma-analytics-summary-grid");
      if (grid) {
        grid.innerHTML = `
          <div class="card card-body mc-kpi">
            <div class="mc-kpi-label">总任务数</div>
            <div class="mc-kpi-val">${sum.total_jobs || 0}</div>
            <div class="mc-kpi-sub">手动 ${sum.manual_jobs || 0} · 巡检 ${sum.autopilot_jobs || 0}</div>
          </div>
          <div class="card card-body mc-kpi">
            <div class="mc-kpi-label">终态成功率</div>
            <div class="mc-kpi-val" style="color: #10b981;">${Number(sum.success_rate || 0).toFixed(1)}%</div>
            <div class="mc-kpi-sub">交付 ${sum.done_jobs || 0} · 失败 ${sum.failed_jobs || 0} · 阻塞 ${sum.blocked_jobs || 0}</div>
          </div>
          <div class="card card-body mc-kpi">
            <div class="mc-kpi-label">Token 总消耗</div>
            <div class="mc-kpi-val" style="color: #6366f1;">${formatNum(sum.total_tokens || 0)}</div>
            <div class="mc-kpi-sub">输入 ${formatNum(sum.prompt_tokens || 0)} · 输出 ${formatNum(sum.completion_tokens || 0)}</div>
          </div>
          <div class="card card-body mc-kpi">
            <div class="mc-kpi-label">估算成本 (USD)</div>
            <div class="mc-kpi-val" style="color: #f59e0b;">$${Number(sum.estimated_cost_usd || 0).toFixed(4)}</div>
            <div class="mc-kpi-sub">${sum.total_runs || 0} 次运行 · 均耗时 ${formatDurationShort(sum.avg_job_duration_ms)}</div>
          </div>
        `;
      }
      const noteEl = el("ma-analytics-pricing-note");
      if (noteEl && data.pricing_note) noteEl.textContent = data.pricing_note;

      const chartEl = el("ma-analytics-trend-chart");
      if (chartEl) chartEl.innerHTML = this.renderAnalyticsTrendSvg(data.daily_series);

      const renderRows = (tbodyId, rows) => {
        const tbody = el(tbodyId);
        if (!tbody) return;
        if (!Array.isArray(rows) || rows.length === 0) {
          tbody.innerHTML = `<tr><td colspan="5" class="ma-empty">暂无数据</td></tr>`;
          return;
        }
        tbody.innerHTML = rows.map(r => `
          <tr>
            <td><strong>${esc(r.label || r.key)}</strong></td>
            <td>${r.runs || 0} (失败 ${r.failed_runs || 0})</td>
            <td>${formatNum(r.total_tokens || 0)}</td>
            <td>${formatDurationShort(r.avg_duration_ms)}</td>
            <td>$${Number(r.estimated_cost_usd || 0).toFixed(4)}</td>
          </tr>
        `).join("");
      };
      renderRows("ma-analytics-by-agent", data.by_agent);
      renderRows("ma-analytics-by-squad", data.by_squad);
      renderRows("ma-analytics-by-runtime", data.by_runtime);
    },

    exportUsageAnalyticsCSV() {
      const range = el("ma-analytics-range")?.value || "30d";
      const scope = el("ma-analytics-scope")?.value || "all";
      const trigger = el("ma-analytics-trigger")?.value || "all";
      const url = `/api/diagnosis/analytics?range=${encodeURIComponent(range)}&scope=${encodeURIComponent(scope)}&trigger=${encodeURIComponent(trigger)}&format=csv`;
      fetch(url, { headers: authHeaders(false) })
        .then(r => {
          if (!r.ok) throw new Error(`HTTP ${r.status}`);
          return r.blob();
        })
        .then(blob => {
          const href = URL.createObjectURL(blob);
          const a = document.createElement("a");
          a.href = href;
          a.download = `ai-usage-analytics-${range}.csv`;
          document.body.appendChild(a);
          a.click();
          a.remove();
          setTimeout(() => URL.revokeObjectURL(href), 2000);
        })
        .catch(err => {
          if (typeof this.showNotification === "function") this.showNotification(`导出 CSV 失败：${err.message}`, "danger");
        });
    }
  });
})();
