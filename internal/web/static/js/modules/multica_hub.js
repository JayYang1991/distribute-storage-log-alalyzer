// Multica-aligned hub: Autopilots (Cron/Webhook), Inbox notifications,
// Interactive blocking questions, Usage & Analytics, and Visibility helpers.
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

  const relativeTime = isoStr => {
    if (!isoStr) return "";
    if (typeof app.formatRelativeTime === "function") return app.formatRelativeTime(isoStr);
    const t = new Date(isoStr).getTime();
    if (!Number.isFinite(t) || t <= 0) return "";
    const diff = Math.floor((Date.now() - t) / 1000);
    if (diff < 60) return "刚刚";
    if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`;
    if (diff < 86400) return `${Math.floor(diff / 3600)} 小时前`;
    return `${Math.floor(diff / 86400)} 天前`;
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

  const copyTextSafe = async (value, successMsg) => {
    try {
      if (typeof navigator !== "undefined" && navigator.clipboard && navigator.clipboard.writeText) {
        await navigator.clipboard.writeText(value);
        if (typeof app.showNotification === "function") app.showNotification(successMsg, "success");
        return;
      }
    } catch (_) {}
    if (typeof prompt === "function") prompt("请复制：", value);
  };

  Object.assign(app, {
    autopilots: [],
    autopilotEditingID: null,
    autopilotFilter: "all",
    inboxItems: [],
    inboxFilter: "all",
    inboxUnreadCount: 0,
    inboxAttentionCount: 0,
    inboxPreferences: { include_stage_handoffs: false },
    analyticsData: null,
    analyticsChartMode: "jobs",
    analyticsQueueDetailOpen: false,

    // ================= Visibility Progressive Disclosure =================
    onVisibilitySelectChange(prefix) {
      const vis = el(`${prefix}-visibility`)?.value || "workspace";
      const row = el(`${prefix}-allowed-users-row`);
      if (row && row.style) row.style.display = vis === "restricted" ? "" : "none";
      const hint = el(`${prefix}-visibility-hint`);
      if (hint) {
        const subject = prefix === "ma-squad" ? "该小队" : "该 Agent";
        if (vis === "private") {
          hint.textContent = `仅创建者与管理员可查看和使用${subject}，普通用户不会在列表中看到它。`;
        } else if (vis === "restricted") {
          hint.textContent = `仅创建者、管理员及下方指定的用户名可查看并使用${subject}。`;
        } else {
          hint.textContent = `所有已登录的非访客用户均可查看并使用${subject}。`;
        }
      }
    },

    // ================= Cron Preview & Template Helpers =================
    describeCronExpression(expr) {
      const raw = String(expr || "").trim();
      if (!raw) return "";
      const lower = raw.toLowerCase();
      if (lower === "@hourly") return "每小时整点执行一次";
      if (lower === "@daily" || lower === "@midnight") return "每天 00:00 执行";
      if (lower === "@weekly") return "每周日 00:00 执行";
      const parts = raw.split(/\s+/);
      if (parts.length !== 5) return "格式提示：需要 5 个字段（分 时 日 月 周）或使用 @hourly/@daily/@weekly";
      const [m, h, dom, mon, dow] = parts;
      if (m === "*" && h === "*" && dom === "*" && mon === "*" && dow === "*") return "每分钟执行一次";
      if (m.startsWith("*/") && h === "*" && dom === "*" && mon === "*" && dow === "*") return `每 ${m.slice(2)} 分钟执行一次`;
      if (/^\d+$/.test(m) && h === "*" && dom === "*" && mon === "*" && dow === "*") return `每小时第 ${m.padStart(2, "0")} 分执行`;
      if (/^\d+$/.test(m) && /^\d+$/.test(h) && dom === "*" && mon === "*") {
        const hhmm = `${h.padStart(2, "0")}:${m.padStart(2, "0")}`;
        if (dow === "*") return `每天 ${hhmm} 执行`;
        if (dow === "1-5") return `每个工作日 (周一至周五) ${hhmm} 执行`;
        if (dow === "0" || dow === "7") return `每周日 ${hhmm} 执行`;
        return `每周 [${dow}] 的 ${hhmm} 执行`;
      }
      return `自定义计划：分=${m} 时=${h} 日=${dom} 月=${mon} 周=${dow}`;
    },

    updateAutopilotCronPreview() {
      const preview = el("ap-cron-preview");
      if (!preview) return;
      const expr = (el("ap-cron")?.value || "").trim();
      const tz = (el("ap-timezone")?.value || "UTC").trim() || "UTC";
      const desc = this.describeCronExpression(expr);
      if (!desc) {
        preview.textContent = "";
        if (preview.style) preview.style.display = "none";
        return;
      }
      preview.textContent = `🗓️ ${desc} (${tz})`;
      if (preview.style) preview.style.display = "inline-flex";
    },

    insertAutopilotTitleVar(token) {
      const input = el("ap-title-template");
      if (!input) return;
      input.value = `${input.value || ""}${input.value && !input.value.endsWith(" ") ? " " : ""}${token}`;
      if (typeof input.focus === "function") input.focus();
    },

    copyRevealedAutopilotSecret() {
      const secret = el("ap-secret-value")?.textContent || "";
      if (secret) copyTextSafe(secret, "已复制 Webhook 密钥");
    },

    copyRotatedAutopilotSecret() {
      const secret = el("ap-rotated-secret-value")?.textContent || "";
      if (secret) copyTextSafe(secret, "已复制新 Webhook 密钥");
    },

    // ================= Autopilots =================
    setAutopilotFilter(filter) {
      this.autopilotFilter = filter || "all";
      const sel = el("ma-autopilots-filter");
      if (sel) sel.value = this.autopilotFilter;
      ["all", "enabled", "webhook", "failed"].forEach(k => {
        const card = el(`ap-kpi-card-${k}`);
        if (card?.classList?.toggle) card.classList.toggle("active", k === this.autopilotFilter);
      });
      this.renderAutopilots();
    },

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
        if (emptyEl && emptyEl.style) emptyEl.style.display = "none";
        if (container) container.innerHTML = `<div class="mc-empty-state" style="color: var(--danger);">加载自动化巡检失败：${esc(err.message)}</div>`;
      }
    },

    renderAutopilots() {
      const container = el("ma-autopilots-list");
      const emptyEl = el("ma-autopilots-empty");
      if (!container) return;
      const all = Array.isArray(this.autopilots) ? this.autopilots : [];

      const totalCount = all.length;
      const enabledCount = all.filter(a => a.enabled).length;
      const webhookCount = all.filter(a => a.webhook_enabled).length;
      const failedCount = all.filter(a => (Number(a.failure_count) || 0) > 0 || a.last_status === "failed").length;
      if (el("ap-kpi-total")) el("ap-kpi-total").textContent = String(totalCount);
      if (el("ap-kpi-enabled")) el("ap-kpi-enabled").textContent = String(enabledCount);
      if (el("ap-kpi-webhook")) el("ap-kpi-webhook").textContent = String(webhookCount);
      if (el("ap-kpi-failed")) el("ap-kpi-failed").textContent = String(failedCount);

      const filter = this.autopilotFilter || "all";
      const q = (el("ma-autopilots-search")?.value || "").trim().toLowerCase();
      const list = all.filter(ap => {
        if (filter === "enabled" && !ap.enabled) return false;
        if (filter === "paused" && ap.enabled) return false;
        if (filter === "webhook" && !ap.webhook_enabled) return false;
        if (filter === "failed" && !((Number(ap.failure_count) || 0) > 0 || ap.last_status === "failed")) return false;
        if (q) {
          const hay = `${ap.name || ""} ${ap.description || ""} ${ap.squad_id || ""} ${ap.agent_id || ""} ${ap.schedule_cron || ""}`.toLowerCase();
          if (!hay.includes(q)) return false;
        }
        return true;
      });

      if (list.length === 0) {
        container.innerHTML = "";
        if (emptyEl && emptyEl.style) emptyEl.style.display = "flex";
        return;
      }
      if (emptyEl && emptyEl.style) emptyEl.style.display = "none";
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
          ? `⚡ 独立专家: ${ap.agent_id || "-"}`
          : `👥 小队: ${ap.squad_id || "-"}`;
        const triggerBadges = [];
        if (ap.schedule_cron) triggerBadges.push(`<span class="mc-pill mc-pill-cron" title="${esc(this.describeCronExpression(ap.schedule_cron))}">⏰ ${esc(ap.schedule_cron)} · ${esc(ap.timezone || "UTC")}</span>`);
        if (ap.webhook_enabled) triggerBadges.push(`<span class="mc-pill mc-pill-webhook">🔗 Webhook</span>`);
        const nextStr = ap.next_run_at && !ap.next_run_at.startsWith("0001-")
          ? new Date(ap.next_run_at).toLocaleString()
          : (ap.enabled ? "事件触发" : "已暂停");
        const lastStatus = ap.last_status ? (statusLabels[ap.last_status] || ap.last_status) : "尚未执行";
        const cardMod = !ap.enabled ? "is-paused" : (ap.last_status === "failed" ? "has-failures" : "");
        const lastClass = ap.last_status === "failed" ? "color: var(--danger);" : (ap.last_status === "done" ? "color: var(--success);" : "");
        return `
          <div class="mc-autopilot-card ${cardMod}">
            <div class="mc-autopilot-header">
              <div style="min-width: 0; flex: 1;">
                <div class="mc-autopilot-title">
                  <span class="mc-status-dot ${ap.enabled ? "online" : "offline"}"></span>
                  <strong>${esc(ap.name)}</strong>
                  <span class="mc-pill ${ap.enabled ? "mc-pill-success" : ""}">${ap.enabled ? "已启用" : "已暂停"}</span>
                </div>
                ${ap.description ? `<div class="mc-autopilot-desc">${esc(ap.description)}</div>` : ""}
              </div>
              <button type="button" class="btn btn-primary btn-xs" onclick="app.triggerAutopilotNow('${esc(ap.id)}')">▶ 立即运行</button>
            </div>
            <div class="mc-autopilot-meta">
              <span class="mc-pill">${esc(targetLabel)}</span>
              ${triggerBadges.join("")}
            </div>
            <div class="mc-ap-stats">
              <div class="mc-ap-stat-cell">
                <div class="mc-ap-stat-label">下次计划</div>
                <div class="mc-ap-stat-val" title="${esc(nextStr)}">${esc(nextStr)}</div>
              </div>
              <div class="mc-ap-stat-cell">
                <div class="mc-ap-stat-label">累计触发 / 失败</div>
                <div class="mc-ap-stat-val">${Number(ap.run_count) || 0} / <span style="${(Number(ap.failure_count) || 0) > 0 ? "color: var(--danger);" : ""}">${Number(ap.failure_count) || 0}</span></div>
              </div>
              <div class="mc-ap-stat-cell">
                <div class="mc-ap-stat-label">最近状态</div>
                <div class="mc-ap-stat-val" style="${lastClass}">${esc(lastStatus)}</div>
              </div>
            </div>
            ${ap.webhook_enabled ? `
              <div class="mc-webhook-row">
                <code class="mc-webhook-code" title="${esc(ap.webhook_path || `/api/diagnosis/autopilot-webhooks/${ap.id}`)}">${esc(ap.webhook_path || `/api/diagnosis/autopilot-webhooks/${ap.id}`)}</code>
                <button type="button" class="btn btn-secondary btn-xs" onclick="app.copyAutopilotWebhookInfo('${esc(ap.id)}')">复制 URL</button>
                <button type="button" class="btn btn-secondary btn-xs" onclick="app.copyAutopilotCurl('${esc(ap.id)}')">复制 curl</button>
                <button type="button" class="btn btn-secondary btn-xs" onclick="app.rotateAutopilotSecret('${esc(ap.id)}')">轮换密钥</button>
              </div>
            ` : ""}
            <div class="mc-autopilot-actions">
              <div style="display: flex; gap: 6px; flex-wrap: wrap;">
                <button type="button" class="btn btn-secondary btn-xs" onclick="app.toggleAutopilotEnabled('${esc(ap.id)}', ${ap.enabled ? "false" : "true"})">${ap.enabled ? "⏸ 暂停" : "▶ 启用"}</button>
                <button type="button" class="btn btn-secondary btn-xs" onclick="app.openAutopilotRunsModal('${esc(ap.id)}')">📜 历史</button>
                <button type="button" class="btn btn-secondary btn-xs" onclick="app.openAutopilotModal('${esc(ap.id)}')">✏️ 编辑</button>
              </div>
              <button type="button" class="btn btn-secondary btn-xs mc-btn-danger-ghost" onclick="app.deleteAutopilot('${esc(ap.id)}')">删除</button>
            </div>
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
      this.updateAutopilotCronPreview();
      if (typeof this.openModal === "function") this.openModal("modal-autopilot-editor");
    },

    closeAutopilotModal() {
      if (typeof this.closeModal === "function") this.closeModal("modal-autopilot-editor");
    },

    onAutopilotTargetKindChange() {
      const kind = el("ap-target-kind")?.value || "squad";
      const squadRow = el("ap-squad-row");
      const agentRow = el("ap-agent-row");
      if (squadRow && squadRow.style) squadRow.style.display = kind === "squad" ? "" : "none";
      if (agentRow && agentRow.style) agentRow.style.display = kind === "solo" ? "" : "none";
    },

    onAutopilotArchiveModeChange() {
      const mode = el("ap-archive-mode")?.value || "";
      const arcRow = el("ap-archive-id-row");
      if (arcRow && arcRow.style) arcRow.style.display = mode === "fixed" ? "" : "none";
    },

    applyAutopilotCronPreset(expr) {
      const input = el("ap-cron");
      if (input) input.value = expr;
      this.updateAutopilotCronPreview();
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
          const code = el("ap-rotated-secret-value");
          if (code && typeof this.openModal === "function") {
            code.textContent = res.webhook_secret;
            this.openModal("modal-autopilot-secret");
          } else if (typeof prompt === "function") {
            prompt("请立即复制新的 Webhook 密钥（仅显示一次）：", res.webhook_secret);
          }
        }
        await this.loadAutopilots();
      } catch (err) {
        if (typeof this.showNotification === "function") this.showNotification(`轮换密钥失败：${err.message}`, "danger");
      }
    },

    copyAutopilotWebhookInfo(id) {
      const origin = (typeof window !== "undefined" && window.location && window.location.origin) ? window.location.origin : "";
      copyTextSafe(`${origin}/api/diagnosis/autopilot-webhooks/${id}`, "已复制 Webhook URL");
    },

    copyAutopilotCurl(id) {
      const origin = (typeof window !== "undefined" && window.location && window.location.origin) ? window.location.origin : "";
      const cmd = `curl -X POST "${origin}/api/diagnosis/autopilot-webhooks/${id}" -H "X-Autopilot-Secret: <SECRET>" -H "Content-Type: application/json" -d '{"event":"alert"}'`;
      copyTextSafe(cmd, "已复制 curl 调用模板");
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
            <td><span class="mc-pill ${r.status === "done" ? "mc-pill-success" : (r.status === "failed" ? "mc-pill-danger" : (r.status === "blocked" ? "mc-pill-warning" : ""))}">${esc(r.status)}</span></td>
            <td>${r.job_id ? `<a href="javascript:void(0)" onclick="app.closeModal('modal-autopilot-runs'); app.openSquadWorkbench('${esc(r.job_id)}')">${esc(r.job_id)}</a>` : "-"}</td>
            <td>${r.duration_ms ? esc(formatDurationShort(r.duration_ms)) : (r.error ? `<span style="color: var(--danger);">${esc(r.error)}</span>` : "-")}</td>
          </tr>
        `).join("");
      } catch (err) {
        if (tbody) tbody.innerHTML = `<tr><td colspan="5" class="ma-empty" style="color: var(--danger);">加载失败：${esc(err.message)}</td></tr>`;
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
        if (topBadge.style) topBadge.style.display = this.inboxUnreadCount > 0 ? "inline-block" : "none";
      }
      const pulse = el("inbox-top-pulse");
      if (pulse && pulse.style) {
        pulse.style.display = this.inboxAttentionCount > 0 ? "inline-block" : "none";
      }
      const subBadge = el("ma-inbox-unread-badge");
      if (subBadge) {
        subBadge.textContent = this.inboxUnreadCount > 0 ? `${this.inboxUnreadCount} 未读` : "0 未读";
        subBadge.className = this.inboxAttentionCount > 0 ? "badge badge-warning" : "badge";
      }
      const countUnread = el("ma-inbox-count-unread");
      if (countUnread) countUnread.textContent = String(this.inboxUnreadCount);
      const countAtt = el("ma-inbox-count-attention");
      if (countAtt) countAtt.textContent = String(this.inboxAttentionCount);
    },

    async loadInboxSummary() {
      if (!this.token || !this.currentUser || this.currentUser.role === "guest") {
        const ind = el("inbox-top-indicator");
        if (ind && ind.style) ind.style.display = "none";
        return;
      }
      const ind = el("inbox-top-indicator");
      if (ind && ind.style) ind.style.display = "flex";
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
        if (listEl) listEl.innerHTML = `<div class="mc-empty-state" style="color: var(--danger);">加载收件箱失败：${esc(err.message)}</div>`;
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
        if (emptyEl && emptyEl.style) emptyEl.style.display = "flex";
        return;
      }
      if (emptyEl && emptyEl.style) emptyEl.style.display = "none";
      const kindMeta = {
        task_done: { icon: "✅", label: "任务交付", cls: "mc-pill-success" },
        autopilot_done: { icon: "✅", label: "巡检交付", cls: "mc-pill-cron" },
        task_blocked: { icon: "❓", label: "阻塞待确认", cls: "mc-pill-warning" },
        task_failed: { icon: "🔴", label: "执行失败", cls: "mc-pill-danger" },
        autopilot_failed: { icon: "🚨", label: "巡检失败", cls: "mc-pill-danger" },
        mention: { icon: "💬", label: "@提及", cls: "mc-pill-webhook" },
        stage_handoff: { icon: "🔄", label: "阶段交接", cls: "" }
      };
      listEl.innerHTML = items.map(it => {
        const meta = kindMeta[it.kind] || { icon: "📬", label: "通知", cls: "" };
        const tsRel = relativeTime(it.created_at);
        const tsAbs = it.created_at ? new Date(it.created_at).toLocaleString() : "";
        const qMountId = `inb-bq-${esc(it.id)}`;
        return `
          <div class="mc-inbox-item ${it.read ? "is-read" : "is-unread"} sev-${esc(it.severity || "info")}">
            <div class="mc-inbox-head">
              <div class="mc-inbox-title">
                ${!it.read ? `<span class="mc-unread-dot" title="未读"></span>` : ""}
                <span class="mc-pill ${meta.cls}">${meta.icon} ${meta.label}</span>
                <strong>${esc(it.title)}</strong>
              </div>
              <span class="mc-meta-text" title="${esc(tsAbs)}">${esc(tsRel || tsAbs)}</span>
            </div>
            ${it.summary ? `<div class="mc-inbox-summary">${esc(it.summary)}</div>` : ""}
            ${Array.isArray(it.blocking_questions) && it.blocking_questions.length > 0 && it.job_id ? `<div id="${qMountId}" class="mc-bq-mount"></div>` : ""}
            <div class="mc-inbox-actions">
              <div style="display: flex; gap: 6px; flex-wrap: wrap;">
                ${it.job_id ? `<button type="button" class="btn btn-primary btn-xs" onclick="app.openInboxTask('${esc(it.id)}')">打开任务工作台</button>` : ""}
                <button type="button" class="btn btn-secondary btn-xs" onclick="app.markInboxItemRead('${esc(it.id)}', ${it.read ? "false" : "true"})">${it.read ? "标为未读" : "标为已读"}</button>
                <button type="button" class="btn btn-secondary btn-xs" onclick="app.archiveInboxItem('${esc(it.id)}', ${it.archived ? "false" : "true"})">${it.archived ? "取消归档" : "归档"}</button>
              </div>
              <button type="button" class="btn btn-secondary btn-xs mc-btn-danger-ghost" onclick="app.deleteInboxItem('${esc(it.id)}')">删除</button>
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
          <div class="mc-bq-header">
            <span>❓ 智能体请求人工澄清（共 ${questions.length} 题）</span>
            <span class="mc-pill mc-pill-warning">提交后自动恢复执行</span>
          </div>
          ${questions.map((q, idx) => {
            const opts = Array.isArray(q.options) ? q.options : [];
            const inputType = q.multi_select ? "checkbox" : "radio";
            const modeTag = opts.length === 0 ? "填空" : (q.multi_select ? "多选" : "单选");
            return `
              <div class="mc-bq-item" data-qid="${esc(q.id || `Q${idx + 1}`)}" data-prompt="${esc(q.prompt)}">
                <div class="mc-bq-prompt-row">
                  <div class="mc-bq-prompt">${idx + 1}. ${esc(q.prompt)}</div>
                  <span class="mc-bq-type-tag">${modeTag}</span>
                </div>
                ${opts.length > 0 ? `<div class="mc-bq-options">
                  ${opts.map((opt, oi) => `
                    <label class="mc-bq-option">
                      <input type="${inputType}" name="${prefix}-q-${idx}" value="${esc(opt)}" ${oi === 0 && !q.multi_select ? "checked" : ""}>
                      <span>${esc(opt)}</span>
                    </label>
                  `).join("")}
                </div>` : ""}
                ${(q.allow_custom || opts.length === 0) ? `
                  <input type="text" class="form-control form-control-sm mc-bq-custom" data-qid="${esc(q.id || `Q${idx + 1}`)}" placeholder="${opts.length > 0 ? "补充说明（选填）" : "请输入你的答复..."}">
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
    toggleAnalyticsQueueDetail() {
      this.analyticsQueueDetailOpen = !this.analyticsQueueDetailOpen;
      if (this.analyticsData) {
        this.renderUsageAnalytics();
      } else {
        this.renderAnalyticsQueueDetail({});
      }
    },

    renderAnalyticsQueueDetail(sc) {
      const panel = el("ma-analytics-queue-detail");
      if (!panel) return;
      if (!this.analyticsQueueDetailOpen) {
        panel.hidden = true;
        return;
      }
      panel.hidden = false;
      const items = Array.isArray(sc?.queued_items) ? sc.queued_items : [];
      const reasonMeta = {
        agent_cap: "Agent 并发上限",
        squad_cap: "小队并发上限",
        autopilot_cap: "巡检并发上限",
        waiting_claim: "等待拉取"
      };
      if (items.length === 0) {
        panel.innerHTML = `<div class="mc-queue-detail-header"><strong>实时排队明细</strong><span>当前无排队阶段</span></div>`;
        return;
      }
      const rows = items.map(item => {
        const reason = item.reason || "waiting_claim";
        const label = reasonMeta[reason] || reason;
        return `
          <tr>
            <td>${esc(item.job_title || item.job_id || "-")}</td>
            <td>${esc(item.issue_title || item.issue_id || "-")}</td>
            <td>${esc(item.agent_name || item.agent_id || "-")}</td>
            <td>${esc(item.runtime_id || "任意可用端")}</td>
            <td>${esc(formatDurationShort(item.wait_ms))}</td>
            <td><span class="mc-queue-reason-badge mc-queue-reason-${esc(reason)}">${esc(label)}</span></td>
          </tr>
        `;
      }).join("");
      panel.innerHTML = `
        <div class="mc-queue-detail-header">
          <strong>🚦 实时排队明细 (${items.length} 项)</strong>
          <button type="button" class="btn btn-secondary btn-xs" onclick="app.toggleAnalyticsQueueDetail()">收起</button>
        </div>
        <div style="overflow-x: auto;">
          <table class="data-table" style="width: 100%; font-size: 12px;">
            <thead>
              <tr>
                <th>任务</th>
                <th>阶段</th>
                <th>Agent</th>
                <th>运行端</th>
                <th>已等待</th>
                <th>限流原因</th>
              </tr>
            </thead>
            <tbody>${rows}</tbody>
          </table>
        </div>
      `;
    },

    setAnalyticsChartMode(mode) {
      this.analyticsChartMode = mode === "tokens" ? "tokens" : "jobs";
      const btnJobs = el("ma-analytics-chart-mode-jobs");
      const btnTokens = el("ma-analytics-chart-mode-tokens");
      if (btnJobs?.classList?.toggle) btnJobs.classList.toggle("active", this.analyticsChartMode === "jobs");
      if (btnTokens?.classList?.toggle) btnTokens.classList.toggle("active", this.analyticsChartMode === "tokens");
      const legend = el("ma-analytics-chart-legend");
      if (legend) {
        legend.innerHTML = this.analyticsChartMode === "tokens"
          ? `<span><i class="mc-legend-dot" style="background: var(--info);"></i>每日 Token 消耗</span>`
          : `<span><i class="mc-legend-dot" style="background: var(--primary); opacity: 0.4;"></i>总计</span><span><i class="mc-legend-dot" style="background: var(--success);"></i>成功</span><span><i class="mc-legend-dot" style="background: var(--danger);"></i>失败</span>`;
      }
      if (this.analyticsData) {
        const chartEl = el("ma-analytics-trend-chart");
        if (chartEl) chartEl.innerHTML = this.renderAnalyticsTrendSvg(this.analyticsData.daily_series);
      }
    },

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
        if (container) container.innerHTML = `<div class="mc-empty-state" style="color: var(--danger);">加载用量统计失败：${esc(err.message)}</div>`;
      }
    },

    renderAnalyticsTrendSvg(series) {
      const pts = Array.isArray(series) ? series : [];
      if (pts.length === 0) {
        return `<div class="mc-empty-state" style="padding: 26px 0;">所选时间范围内暂无任务数据</div>`;
      }
      const mode = this.analyticsChartMode === "tokens" ? "tokens" : "jobs";
      const width = 760;
      const height = 190;
      const padL = 48;
      const padR = 16;
      const padT = 16;
      const padB = 28;
      const innerW = width - padL - padR;
      const innerH = height - padT - padB;
      const maxVal = mode === "tokens"
        ? Math.max(1, ...pts.map(p => Number(p.total_tokens) || 0))
        : Math.max(1, ...pts.map(p => Number(p.jobs) || 0));
      const barW = Math.max(6, Math.min(36, Math.floor(innerW / pts.length) - 4));
      const step = innerW / pts.length;
      const midY = padT + Math.round(innerH / 2);
      const bars = pts.map((p, idx) => {
        const x = padL + idx * step + (step - barW) / 2;
        const label = String(p.date || "").slice(5);
        const xLabel = pts.length <= 16 || idx % Math.ceil(pts.length / 10) === 0
          ? `<text x="${x + barW / 2}" y="${height - 8}" text-anchor="middle" font-size="10" fill="var(--text-muted)">${esc(label)}</text>`
          : "";
        if (mode === "tokens") {
          const tok = Number(p.total_tokens) || 0;
          const h = Math.round((tok / maxVal) * innerH);
          const y = padT + innerH - h;
          return `<g><title>${esc(p.date)}: Tokens ${formatNum(tok)}, 任务 ${Number(p.jobs) || 0}</title><rect x="${x}" y="${y}" width="${barW}" height="${h}" rx="3" fill="var(--info)" opacity="0.85"></rect>${xLabel}</g>`;
        }
        const total = Number(p.jobs) || 0;
        const done = Number(p.done) || 0;
        const failed = Number(p.failed) || 0;
        const hTotal = Math.round((total / maxVal) * innerH);
        const hDone = Math.round((done / maxVal) * innerH);
        const hFail = Math.round((failed / maxVal) * innerH);
        const yTotal = padT + innerH - hTotal;
        return `
          <g>
            <title>${esc(p.date)}: 总计 ${total}, 成功 ${done}, 失败 ${failed}, Tokens ${formatNum(p.total_tokens)}</title>
            <rect x="${x}" y="${yTotal}" width="${barW}" height="${hTotal}" rx="3" fill="var(--primary)" opacity="0.32"></rect>
            ${hDone > 0 ? `<rect x="${x}" y="${padT + innerH - hDone}" width="${barW}" height="${hDone}" rx="2" fill="var(--success)"></rect>` : ""}
            ${hFail > 0 ? `<rect x="${x}" y="${padT + innerH - hDone - hFail}" width="${barW}" height="${hFail}" rx="2" fill="var(--danger)"></rect>` : ""}
            ${xLabel}
          </g>
        `;
      }).join("");
      const fmtAxis = v => mode === "tokens" ? formatNum(v) : String(Math.round(v));
      return `
        <svg viewBox="0 0 ${width} ${height}" class="mc-analytics-svg" role="img" aria-label="每日趋势图">
          <line x1="${padL}" y1="${padT}" x2="${width - padR}" y2="${padT}" stroke="var(--chart-grid)" stroke-dasharray="3 3"></line>
          <line x1="${padL}" y1="${midY}" x2="${width - padR}" y2="${midY}" stroke="var(--chart-grid)" stroke-dasharray="3 3"></line>
          <line x1="${padL}" y1="${padT + innerH}" x2="${width - padR}" y2="${padT + innerH}" stroke="var(--chart-axis)" stroke-width="1"></line>
          <text x="${padL - 6}" y="${padT + 8}" text-anchor="end" font-size="10" fill="var(--text-muted)">${fmtAxis(maxVal)}</text>
          <text x="${padL - 6}" y="${midY + 3}" text-anchor="end" font-size="10" fill="var(--text-dim)">${fmtAxis(maxVal / 2)}</text>
          <text x="${padL - 6}" y="${padT + innerH}" text-anchor="end" font-size="10" fill="var(--text-muted)">0</text>
          ${bars}
        </svg>
      `;
    },

    renderUsageAnalytics() {
      const data = this.analyticsData;
      if (!data) return;
      const sum = data.summary || {};
      const totalJobs = Number(sum.total_jobs) || 0;
      const manualJobs = Number(sum.manual_jobs) || 0;
      const apJobs = Number(sum.autopilot_jobs) || 0;
      const totalTokens = Number(sum.total_tokens) || 0;
      const promptTokens = Number(sum.prompt_tokens) || 0;
      const compTokens = Number(sum.completion_tokens) || 0;
      const promptPct = totalTokens > 0 ? Math.round((promptTokens / totalTokens) * 100) : 0;
      const successPct = Math.max(0, Math.min(100, Number(sum.success_rate) || 0));

      const grid = el("ma-analytics-summary-grid");
      if (grid) {
        grid.innerHTML = `
          <div class="mc-kpi accent-primary">
            <div class="mc-kpi-top"><span class="mc-kpi-label">总任务数</span><span>📋</span></div>
            <div class="mc-kpi-val">${totalJobs}</div>
            <div class="mc-kpi-sub">${sum.total_runs || 0} 次运行 · 阻塞 ${sum.blocked_jobs || 0}</div>
          </div>
          <div class="mc-kpi accent-success">
            <div class="mc-kpi-top"><span class="mc-kpi-label">终态成功率</span><span>✅</span></div>
            <div class="mc-kpi-val" style="color: var(--success);">${successPct.toFixed(1)}%</div>
            <div class="mc-mini-bar"><div class="mc-mini-bar-seg" style="width:${successPct}%; background: var(--success);"></div></div>
            <div class="mc-kpi-sub">交付 ${sum.done_jobs || 0} · 失败 ${sum.failed_jobs || 0}</div>
          </div>
          <div class="mc-kpi accent-info">
            <div class="mc-kpi-top"><span class="mc-kpi-label">Token 总消耗</span><span>🧠</span></div>
            <div class="mc-kpi-val" style="color: var(--info);">${formatNum(totalTokens)}</div>
            <div class="mc-mini-bar" title="输入 ${promptPct}% / 输出 ${100 - promptPct}%">
              <div class="mc-mini-bar-seg" style="width:${promptPct}%; background: var(--primary);"></div>
              <div class="mc-mini-bar-seg" style="width:${totalTokens > 0 ? (100 - promptPct) : 0}%; background: var(--info);"></div>
            </div>
            <div class="mc-kpi-sub">输入 ${formatNum(promptTokens)} · 输出 ${formatNum(compTokens)}</div>
          </div>
          <div class="mc-kpi accent-warning">
            <div class="mc-kpi-top"><span class="mc-kpi-label">估算成本 (USD)</span><span>💰</span></div>
            <div class="mc-kpi-val" style="color: var(--warning);">$${Number(sum.estimated_cost_usd || 0).toFixed(4)}</div>
            <div class="mc-kpi-sub">基于默认单价估算</div>
          </div>
          <div class="mc-kpi accent-primary">
            <div class="mc-kpi-top"><span class="mc-kpi-label">平均 / P95 耗时</span><span>⏱️</span></div>
            <div class="mc-kpi-val" style="font-size: 18px;">${formatDurationShort(sum.avg_job_duration_ms)}</div>
            <div class="mc-kpi-sub">P95: ${formatDurationShort(sum.p95_job_duration_ms)} · Run 均 ${formatDurationShort(sum.avg_run_duration_ms)}</div>
          </div>
        `;
      }

      const schedGrid = el("ma-analytics-scheduling-grid");
      if (schedGrid) {
        const sc = data.scheduling || {};
        const depth = Number(sc.live_queue_depth) || 0;
        const leases = Number(sc.lease_expirations) || 0;
        const resumed = Number(sc.session_resumed_runs) || 0;
        const isOpen = Boolean(this.analyticsQueueDetailOpen);
        schedGrid.innerHTML = `
          <div class="mc-kpi accent-info mc-kpi-clickable" role="button" tabindex="0" aria-expanded="${isOpen ? "true" : "false"}" onclick="app.toggleAnalyticsQueueDetail()">
            <div class="mc-kpi-top"><span class="mc-kpi-label">实时排队深度</span><span>🚦</span></div>
            <div class="mc-kpi-val">${depth}</div>
            <div class="mc-kpi-sub">活跃待领阶段数 · 点击${isOpen ? "收起" : "下钻"}</div>
          </div>
          <div class="mc-kpi accent-primary">
            <div class="mc-kpi-top"><span class="mc-kpi-label">排队等待 P50 / P95</span><span>⏳</span></div>
            <div class="mc-kpi-val" style="font-size: 18px;">${formatDurationShort(sc.queue_wait_p50_ms)}</div>
            <div class="mc-kpi-sub">P95: ${formatDurationShort(sc.queue_wait_p95_ms)} · 均 ${formatDurationShort(sc.queue_wait_avg_ms)}</div>
          </div>
          <div class="mc-kpi ${leases > 0 ? "accent-warning" : "accent-success"}">
            <div class="mc-kpi-top"><span class="mc-kpi-label">租约过期回收</span><span>♻️</span></div>
            <div class="mc-kpi-val">${leases}</div>
            <div class="mc-kpi-sub">超时重排 Run 次数</div>
          </div>
          <div class="mc-kpi accent-warning">
            <div class="mc-kpi-top"><span class="mc-kpi-label">屏障空等均耗 / P95</span><span>🧱</span></div>
            <div class="mc-kpi-val" style="font-size: 18px;">${formatDurationShort(sc.barrier_wait_avg_ms)}</div>
            <div class="mc-kpi-sub">P95: ${formatDurationShort(sc.barrier_wait_p95_ms)}</div>
          </div>
          <div class="mc-kpi accent-success">
            <div class="mc-kpi-top"><span class="mc-kpi-label">会话续接命中</span><span>🔁</span></div>
            <div class="mc-kpi-val">${resumed}</div>
            <div class="mc-kpi-sub">跨 Run 复用 CLI Session</div>
          </div>
        `;
        this.renderAnalyticsQueueDetail(sc);
      }

      const splitEl = el("ma-analytics-trigger-split");
      if (splitEl) {
        const manualPct = totalJobs > 0 ? Math.round((manualJobs / totalJobs) * 100) : 0;
        const apPct = totalJobs > 0 ? 100 - manualPct : 0;
        splitEl.innerHTML = `
          <div class="mc-split-labels">
            <span>来源分布：<strong>手动发起 ${manualJobs} (${manualPct}%)</strong></span>
            <span><strong>自动巡检 ${apJobs} (${apPct}%)</strong></span>
          </div>
          <div class="mc-mini-bar" style="height: 7px;">
            <div class="mc-mini-bar-seg" style="width: ${manualPct}%; background: var(--primary);"></div>
            <div class="mc-mini-bar-seg" style="width: ${apPct}%; background: var(--info);"></div>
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
        const maxTok = Math.max(1, ...rows.map(r => Number(r.total_tokens) || 0));
        tbody.innerHTML = rows.map(r => {
          const tok = Number(r.total_tokens) || 0;
          const pct = Math.round((tok / maxTok) * 100);
          return `
            <tr>
              <td><strong>${esc(r.label || r.key)}</strong></td>
              <td>${r.runs || 0}${r.failed_runs ? ` <span style="color: var(--danger);">(${r.failed_runs} 败)</span>` : ""}</td>
              <td>
                <div class="mc-share-wrap">
                  <div class="mc-share-bar"><div class="mc-share-fill" style="width:${pct}%;"></div></div>
                  <span style="font-size: 11.5px;">${formatNum(tok)}</span>
                </div>
              </td>
              <td>${formatDurationShort(r.avg_duration_ms)}</td>
              <td>$${Number(r.estimated_cost_usd || 0).toFixed(4)}</td>
            </tr>
          `;
        }).join("");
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
    },

    // ================= Offline-Safe Mermaid Diagram Renderer & Lightbox =================
    _mermaidLightboxState: { source: "", zoom: 100 },

    renderMermaidToSVG(rawSource) {
      const src = String(rawSource || "").replace(/\r\n/g, "\n").trim();
      if (!src) return null;
      const lines = src.split("\n").map(l => l.trim()).filter(l => l && !l.startsWith("%%"));
      if (!lines.length) return null;
      const header = lines[0];

      const flowRe = new RegExp("^(?:flowchart|graph)\\s+(TD|TB|BT|LR|RL)\\b", "i");
      const seqRe = new RegExp("^sequenceDiagram\\b", "i");
      if (seqRe.test(header)) {
        return this._renderMermaidSequenceSVG(lines.slice(1));
      }
      if (flowRe.test(header)) {
        const dir = header.split(/\s+/)[1].toUpperCase();
        return this._renderMermaidFlowchartSVG(lines.slice(1), dir === "LR" || dir === "RL");
      }
      return null;
    },

    _renderMermaidFlowchartSVG(lines, horizontal) {
      const nodes = new Map();
      const order = [];
      const edges = [];
      const ensureNode = (rawId, label, shape) => {
        const id = String(rawId || "").trim();
        if (!id) return null;
        if (!nodes.has(id)) {
          nodes.set(id, { id, label: label || id, shape: shape || "rect", col: 0, row: 0 });
          order.push(id);
        } else if (label) {
          const n = nodes.get(id);
          n.label = label;
          if (shape) n.shape = shape;
        }
        return nodes.get(id);
      };
      const parseNodeToken = tok => {
        const t = String(tok || "").trim();
        let m = t.match(/^([A-Za-z0-9_.-]+)\s*\(\[([^\]]+)\]\)$/);
        if (m) return ensureNode(m[1], m[2].trim(), "stadium");
        m = t.match(/^([A-Za-z0-9_.-]+)\s*\[([^\]]+)\]$/);
        if (m) return ensureNode(m[1], m[2].trim(), "rect");
        m = t.match(/^([A-Za-z0-9_.-]+)\s*\(([^)]+)\)$/);
        if (m) return ensureNode(m[1], m[2].trim(), "round");
        m = t.match(/^([A-Za-z0-9_.-]+)\s*\{([^}]+)\}$/);
        if (m) return ensureNode(m[1], m[2].trim(), "diamond");
        m = t.match(/^([A-Za-z0-9_.-]+)$/);
        if (m) return ensureNode(m[1], null, null);
        return null;
      };
      const skipRe = new RegExp("^(?:subgraph|end|style|classDef|class|linkStyle)\\b", "i");
      const edgeRe = new RegExp("^(.+?)\\s*(-->|-\\.->|==>)(?:\\|([^|]+)\\|)?\\s*(.+)$");
      for (const line of lines) {
        if (skipRe.test(line)) continue;
        const em = line.match(edgeRe);
        if (em) {
          const from = parseNodeToken(em[1]);
          const to = parseNodeToken(em[4]);
          if (from && to) {
            edges.push({ from: from.id, to: to.id, style: em[2], label: (em[3] || "").trim() });
          }
        } else {
          parseNodeToken(line);
        }
      }
      if (order.length === 0) return null;

      // Longest-path topological layering (bounded to survive cycles).
      const depth = new Map(order.map(id => [id, 0]));
      for (let pass = 0; pass < Math.min(order.length, 12); pass++) {
        let changed = false;
        for (const e of edges) {
          if (e.from === e.to) continue;
          const next = (depth.get(e.from) || 0) + 1;
          if (next > (depth.get(e.to) || 0) && next <= order.length) {
            depth.set(e.to, next);
            changed = true;
          }
        }
        if (!changed) break;
      }
      const layers = new Map();
      let maxLayer = 0;
      let maxPerLayer = 1;
      for (const id of order) {
        const l = depth.get(id) || 0;
        if (!layers.has(l)) layers.set(l, []);
        layers.get(l).push(id);
        maxLayer = Math.max(maxLayer, l);
        maxPerLayer = Math.max(maxPerLayer, layers.get(l).length);
      }

      const nodeW = 152;
      const nodeH = 44;
      const gapX = horizontal ? 64 : 36;
      const gapY = horizontal ? 28 : 54;
      const pad = 24;
      const coords = new Map();
      for (const [layer, ids] of layers.entries()) {
        ids.forEach((id, idx) => {
          const offset = (maxPerLayer - ids.length) / 2;
          const x = horizontal ? pad + layer * (nodeW + gapX) : pad + (idx + offset) * (nodeW + gapX);
          const y = horizontal ? pad + (idx + offset) * (nodeH + gapY) : pad + layer * (nodeH + gapY);
          coords.set(id, { x, y, cx: x + nodeW / 2, cy: y + nodeH / 2 });
        });
      }
      const width = horizontal
        ? pad * 2 + (maxLayer + 1) * nodeW + maxLayer * gapX
        : pad * 2 + maxPerLayer * nodeW + Math.max(0, maxPerLayer - 1) * gapX;
      const height = horizontal
        ? pad * 2 + maxPerLayer * nodeH + Math.max(0, maxPerLayer - 1) * gapY
        : pad * 2 + (maxLayer + 1) * nodeH + maxLayer * gapY;

      const markerId = `mc-arrow-${Math.abs(order.join("|").length * 31 + edges.length)}`;
      const edgeSvg = edges.map(e => {
        const a = coords.get(e.from);
        const b = coords.get(e.to);
        if (!a || !b) return "";
        const x1 = horizontal ? a.x + nodeW : a.cx;
        const y1 = horizontal ? a.cy : a.y + nodeH;
        const x2 = horizontal ? b.x : b.cx;
        const y2 = horizontal ? b.cy : b.y;
        const dash = e.style === "-.->" ? ' stroke-dasharray="5,4"' : "";
        const sw = e.style === "==>" ? "2.4" : "1.5";
        const mx = (x1 + x2) / 2;
        const my = (y1 + y2) / 2;
        const lbl = e.label
          ? `<rect x="${mx - 28}" y="${my - 9}" width="56" height="17" rx="4" fill="var(--bg-card, #1e293b)" stroke="var(--border-color, #334155)" stroke-width="0.8"/><text x="${mx}" y="${my + 3}" text-anchor="middle" font-size="10" fill="var(--text-muted, #94a3b8)">${esc(e.label.slice(0, 14))}</text>`
          : "";
        return `<line x1="${x1}" y1="${y1}" x2="${x2}" y2="${y2}" stroke="var(--primary, #38bdf8)" stroke-width="${sw}"${dash} marker-end="url(#${markerId})"/>${lbl}`;
      }).join("");

      const nodeSvg = order.map(id => {
        const n = nodes.get(id);
        const c = coords.get(id);
        const text = esc(n.label.length > 20 ? `${n.label.slice(0, 19)}…` : n.label);
        if (n.shape === "diamond") {
          const pts = `${c.cx},${c.y} ${c.x + nodeW},${c.cy} ${c.cx},${c.y + nodeH} ${c.x},${c.cy}`;
          return `<g><polygon points="${pts}" fill="var(--bg-subtle, #0f172a)" stroke="var(--primary, #38bdf8)" stroke-width="1.4"/><text x="${c.cx}" y="${c.cy + 4}" text-anchor="middle" font-size="11.5" font-weight="600" fill="var(--text-main, #e2e8f0)">${text}</text></g>`;
        }
        const rx = n.shape === "stadium" ? nodeH / 2 : (n.shape === "round" ? 12 : 6);
        return `<g><rect x="${c.x}" y="${c.y}" width="${nodeW}" height="${nodeH}" rx="${rx}" fill="var(--bg-subtle, #0f172a)" stroke="var(--border-color, #334155)" stroke-width="1.3"/><text x="${c.cx}" y="${c.cy + 4}" text-anchor="middle" font-size="12" font-weight="500" fill="var(--text-main, #e2e8f0)">${text}</text></g>`;
      }).join("");

      return `<svg class="mc-mermaid-svg" viewBox="0 0 ${width} ${height}" width="100%" style="max-width:${width}px;" role="img" aria-label="Mermaid flowchart"><defs><marker id="${markerId}" markerWidth="8" markerHeight="8" refX="7" refY="4" orient="auto"><path d="M0,0 L8,4 L0,8 Z" fill="var(--primary, #38bdf8)"/></marker></defs>${edgeSvg}${nodeSvg}</svg>`;
    },

    _renderMermaidSequenceSVG(lines) {
      const participants = [];
      const pSet = new Set();
      const ensureP = name => {
        const clean = String(name || "").trim();
        if (!clean || pSet.has(clean)) return;
        pSet.add(clean);
        participants.push(clean);
      };
      const events = [];
      for (const line of lines) {
        let m = line.match(/^(?:participant|actor)\s+([A-Za-z0-9_.-]+)(?:\s+as\s+(.+))?$/i);
        if (m) {
          ensureP(m[1]);
          continue;
        }
        m = line.match(/^([A-Za-z0-9_.-]+)\s*(-->>|->>|-->|->)\s*([A-Za-z0-9_.-]+)\s*:\s*(.*)$/);
        if (m) {
          ensureP(m[1]);
          ensureP(m[3]);
          events.push({ kind: "msg", from: m[1], to: m[3], dashed: m[2].startsWith("--"), text: m[4].trim() });
          continue;
        }
        m = line.match(/^Note\s+(?:over|left of|right of)\s+([^:]+):\s*(.*)$/i);
        if (m) {
          events.push({ kind: "note", target: m[1].split(",")[0].trim(), text: m[2].trim() });
        }
      }
      if (!participants.length || !events.length) return null;

      const colW = 150;
      const padX = 30;
      const topY = 20;
      const boxH = 34;
      const rowH = 44;
      const width = padX * 2 + participants.length * colW;
      const height = topY + boxH + 24 + events.length * rowH + 24;
      const xOf = id => padX + participants.indexOf(id) * colW + colW / 2;
      const markerId = `mc-seq-arrow-${participants.length}-${events.length}`;

      const lifelines = participants.map(p => {
        const x = xOf(p);
        return `<line x1="${x}" y1="${topY + boxH}" x2="${x}" y2="${height - 16}" stroke="var(--border-color, #475569)" stroke-dasharray="4,4" stroke-width="1"/><rect x="${x - 56}" y="${topY}" width="112" height="${boxH}" rx="6" fill="var(--bg-subtle, #0f172a)" stroke="var(--primary, #38bdf8)" stroke-width="1.2"/><text x="${x}" y="${topY + 21}" text-anchor="middle" font-size="12" font-weight="600" fill="var(--text-main, #e2e8f0)">${esc(p.slice(0, 14))}</text>`;
      }).join("");

      const msgs = events.map((ev, idx) => {
        const y = topY + boxH + 34 + idx * rowH;
        if (ev.kind === "note") {
          const x = xOf(ev.target) || width / 2;
          return `<rect x="${x - 74}" y="${y - 16}" width="148" height="24" rx="4" fill="var(--bg-card, #1e293b)" stroke="var(--warning, #f59e0b)" stroke-width="1"/><text x="${x}" y="${y}" text-anchor="middle" font-size="11" fill="var(--text-main, #e2e8f0)">${esc(ev.text.slice(0, 22))}</text>`;
        }
        const x1 = xOf(ev.from);
        const x2 = xOf(ev.to);
        const dash = ev.dashed ? ' stroke-dasharray="5,4"' : "";
        const mx = (x1 + x2) / 2;
        return `<line x1="${x1}" y1="${y}" x2="${x2}" y2="${y}" stroke="var(--primary, #38bdf8)" stroke-width="1.5"${dash} marker-end="url(#${markerId})"/><text x="${mx}" y="${y - 7}" text-anchor="middle" font-size="11" fill="var(--text-main, #e2e8f0)">${esc(ev.text.slice(0, 32))}</text>`;
      }).join("");

      return `<svg class="mc-mermaid-svg" viewBox="0 0 ${width} ${height}" width="100%" style="max-width:${width}px;" role="img" aria-label="Mermaid sequence diagram"><defs><marker id="${markerId}" markerWidth="8" markerHeight="8" refX="7" refY="4" orient="auto"><path d="M0,0 L8,4 L0,8 Z" fill="var(--primary, #38bdf8)"/></marker></defs>${lifelines}${msgs}</svg>`;
    },

    openMermaidLightbox(encodedSource) {
      let src = "";
      try { src = decodeURIComponent(String(encodedSource || "")); } catch (_) { src = String(encodedSource || ""); }
      this._mermaidLightboxState = { source: src, zoom: 100 };
      const body = el("mc-mermaid-lightbox-body");
      const zoomLabel = el("mc-mermaid-zoom-label");
      if (zoomLabel) zoomLabel.textContent = "100%";
      if (body) {
        const svg = this.renderMermaidToSVG(src);
        body.innerHTML = svg
          ? `<div class="mc-mermaid-lightbox-stage" id="mc-mermaid-lightbox-stage" style="transform: scale(1); transform-origin: center top;">${svg}</div>`
          : `<pre class="mc-code-block">${esc(src)}</pre>`;
      }
      if (typeof this.openModal === "function") this.openModal("modal-mermaid-lightbox");
    },

    zoomMermaidLightbox(delta) {
      const next = delta === 0 ? 100 : Math.min(250, Math.max(50, (this._mermaidLightboxState.zoom || 100) + delta));
      this._mermaidLightboxState.zoom = next;
      const stage = el("mc-mermaid-lightbox-stage");
      if (stage && stage.style) stage.style.transform = `scale(${next / 100})`;
      const label = el("mc-mermaid-zoom-label");
      if (label) label.textContent = `${next}%`;
    },

    copyMermaidLightboxSource() {
      return copyTextSafe(this._mermaidLightboxState.source || "", "已复制 Mermaid 源码");
    },

    closeMermaidLightbox() {
      if (typeof this.closeModal === "function") this.closeModal("modal-mermaid-lightbox");
    },

    // ================= MCP Connect Center =================
    mcpTools: [],
    mcpResources: [],
    mcpMeta: null,
    mcpSelectedClient: "claude",

    selectMCPClientTab(key) {
      const allowed = ["claude", "codex", "cursor", "cli"];
      const target = allowed.includes(key) ? key : "claude";
      this.mcpSelectedClient = target;
      allowed.forEach(k => {
        const card = el(`mc-mcp-card-${k}`);
        if (card && card.style) card.style.display = k === target ? "" : "none";
        const tab = el(`mc-mcp-client-tab-${k}`);
        if (tab) {
          if (tab.classList && typeof tab.classList.toggle === "function") {
            tab.classList.toggle("active", k === target);
          }
          if (typeof tab.setAttribute === "function") {
            tab.setAttribute("aria-selected", k === target ? "true" : "false");
          }
        }
      });
    },

    openMCPTokenManager() {
      if (typeof this.switchTab === "function") {
        this.switchTab("users");
      }
      if (typeof this.showNotification === "function") {
        this.showNotification("已跳转至「用户与存储空间」，请在个人 API Token 区域创建或复制令牌。", "info");
      }
    },

    async testMCPHandshake() {
      const statusEl = el("mc-mcp-handshake-status");
      const btn = el("btn-mcp-test-handshake");
      if (btn) btn.disabled = true;
      if (statusEl) statusEl.textContent = "正在执行 initialize 与 ping 握手检测...";
      const started = Date.now();
      try {
        const headers = authHeaders(true);
        const initResp = await fetch("/api/mcp", {
          method: "POST",
          headers,
          body: JSON.stringify({ jsonrpc: "2.0", id: 101, method: "initialize" })
        });
        if (!initResp.ok) throw new Error(`HTTP ${initResp.status}`);
        const initData = await initResp.json();
        const pingResp = await fetch("/api/mcp", {
          method: "POST",
          headers,
          body: JSON.stringify({ jsonrpc: "2.0", id: 102, method: "ping" })
        });
        if (!pingResp.ok) throw new Error(`ping HTTP ${pingResp.status}`);
        const latency = Math.max(1, Date.now() - started);
        const proto = initData?.result?.protocolVersion || "2025-03-26";
        if (statusEl) {
          statusEl.textContent = `✅ 握手成功 · 协议 ${proto} · ${this.mcpTools.length || 0} 个工具 · ${latency}ms`;
          if (statusEl.style) statusEl.style.color = "var(--success, #10b981)";
        }
      } catch (err) {
        if (statusEl) {
          statusEl.textContent = `❌ 握手失败：${err.message}`;
          if (statusEl.style) statusEl.style.color = "var(--danger, #ef4444)";
        }
      } finally {
        if (btn) btn.disabled = false;
      }
    },

    async loadMCPConnectInfo() {
      const endpoint = `${window.location.origin}/api/mcp`;
      const endpointEl = el("mc-mcp-endpoint-url");
      if (endpointEl) endpointEl.textContent = endpoint;
      this.selectMCPClientTab(this.mcpSelectedClient || "claude");
      this.renderMCPConnectSnippets(endpoint);
      if (typeof this.loadChatGatewayConfig === "function") {
        this.loadChatGatewayConfig();
      }
      try {
        const headers = authHeaders(true);
        const [listResp, resResp] = await Promise.all([
          fetch("/api/mcp", { method: "POST", headers, body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/list" }) }),
          fetch("/api/mcp", { method: "POST", headers, body: JSON.stringify({ jsonrpc: "2.0", id: 2, method: "resources/list" }) })
        ]);
        const listData = await listResp.json();
        const resData = await resResp.json();
        this.mcpTools = listData?.result?.tools || [];
        this.mcpResources = resData?.result?.resources || [];
        this.renderMCPConnectPanel();
      } catch (err) {
        const tbody = el("mc-mcp-tools-tbody");
        if (tbody) tbody.innerHTML = `<tr><td colspan="3" class="ma-empty">加载 MCP 工具清单失败：${esc(err.message)}</td></tr>`;
      }
    },

    renderMCPConnectSnippets(endpoint) {
      const url = endpoint || `${window.location.origin}/api/mcp`;
      const previewToken = (el("mc-mcp-token-preview")?.value || "").trim() || "<YOUR_PERSONAL_API_TOKEN>";
      const authHeader = `Bearer ${previewToken}`;
      const claudeCfg = JSON.stringify({
        mcpServers: {
          "dist-log-analyzer": {
            type: "http",
            url,
            headers: { Authorization: authHeader }
          }
        }
      }, null, 2);
      const codexCfg = `[mcp_servers.dist_log_analyzer]\nurl = "${url}"\nhttp_headers = { Authorization = "${authHeader}" }`;
      const cursorCfg = JSON.stringify({
        mcpServers: {
          "dist-log-analyzer": {
            url,
            headers: { Authorization: authHeader }
          }
        }
      }, null, 2);
      const cliCfg = JSON.stringify({
        mcpServers: {
          "dist-log-analyzer": {
            command: "agent-cli",
            args: ["mcp", "--manager-url", window.location.origin, "--api-token", previewToken]
          }
        }
      }, null, 2);
      if (el("mc-mcp-snippet-claude")) el("mc-mcp-snippet-claude").textContent = claudeCfg;
      if (el("mc-mcp-snippet-codex")) el("mc-mcp-snippet-codex").textContent = codexCfg;
      if (el("mc-mcp-snippet-cursor")) el("mc-mcp-snippet-cursor").textContent = cursorCfg;
      if (el("mc-mcp-snippet-cli")) el("mc-mcp-snippet-cli").textContent = cliCfg;
      this._mcpSnippets = { claude: claudeCfg, codex: codexCfg, cursor: cursorCfg, cli: cliCfg, url };
    },

    copyMCPSnippet(kind) {
      const val = this._mcpSnippets?.[kind] || "";
      return copyTextSafe(val, "已复制 MCP 配置片段");
    },

    renderMCPConnectPanel() {
      const badge = el("mc-mcp-tools-count-badge");
      if (badge) badge.textContent = `${this.mcpTools.length} 个工具`;
      const tbody = el("mc-mcp-tools-tbody");
      if (tbody) {
        if (!this.mcpTools.length) {
          tbody.innerHTML = `<tr><td colspan="3" class="ma-empty">暂无可用 MCP 工具</td></tr>`;
        } else {
          tbody.innerHTML = this.mcpTools.map(t => {
            const req = Array.isArray(t.inputSchema?.required) ? t.inputSchema.required.join(", ") : "-";
            return `<tr><td><code>${esc(t.name)}</code></td><td>${esc(t.description || "")}</td><td><span class="badge">${esc(req || "无必填")}</span></td></tr>`;
          }).join("");
        }
      }
      const resEl = el("mc-mcp-resources-list");
      if (resEl) {
        resEl.innerHTML = (this.mcpResources || []).map(r => `<span class="mc-var-chip" title="${esc(r.name)}">${esc(r.uri)}</span>`).join(" ");
      }
    },

    chatGatewayConfig: null,
    _chatGatewaySnippets: null,

    async loadChatGatewayConfig() {
      const origin = (typeof window !== "undefined" && window.location && window.location.origin) ? window.location.origin : "";
      const endpointEl = el("mc-chat-gw-endpoint-url");
      if (endpointEl) endpointEl.textContent = `${origin}/api/chat/v1/inbound`;

      const statusBadge = el("mc-chat-gw-status-badge");
      const sourceBadge = el("mc-chat-gw-source-badge");
      const readonlyTip = el("mc-chat-gw-readonly-tip");
      const formWrap = el("mc-chat-gw-form-wrap");
      const msgEl = el("mc-chat-gw-save-msg");
      if (msgEl) msgEl.style.display = "none";

      if (this.currentUser && this.currentUser.role !== "admin") {
        if (readonlyTip) readonlyTip.style.display = "block";
        if (formWrap) formWrap.style.display = "none";
        if (statusBadge) {
          statusBadge.className = "badge badge-muted";
          statusBadge.textContent = "仅管理员可管理";
        }
        if (sourceBadge) sourceBadge.style.display = "none";
        return;
      }

      if (readonlyTip) readonlyTip.style.display = "none";
      if (formWrap) formWrap.style.display = "flex";

      try {
        const res = await fetch("/api/chat/config", { method: "GET", headers: authHeaders(false) });
        if (res.status === 403) {
          if (readonlyTip) readonlyTip.style.display = "block";
          if (formWrap) formWrap.style.display = "none";
          if (statusBadge) {
            statusBadge.className = "badge badge-muted";
            statusBadge.textContent = "仅管理员可管理";
          }
          if (sourceBadge) sourceBadge.style.display = "none";
          return;
        }
        if (!res.ok) {
          const txt = await res.text();
          throw new Error(txt || `HTTP ${res.status}`);
        }
        const cfg = await res.json();
        this.chatGatewayConfig = cfg;
        this.renderChatGatewayConfig(cfg);
      } catch (err) {
        if (statusBadge) {
          statusBadge.className = "badge badge-danger";
          statusBadge.textContent = "加载失败";
        }
        this.showChatGatewayMessage(`加载 IM 聊天网关配置失败：${err.message}`, true);
      }
    },

    renderChatGatewayConfig(cfg) {
      if (!cfg) return;
      const statusBadge = el("mc-chat-gw-status-badge");
      const sourceBadge = el("mc-chat-gw-source-badge");
      const envBanner = el("mc-chat-gw-env-banner");
      const secretMasked = el("mc-chat-gw-secret-masked");
      const secretInput = el("mc-chat-gw-secret");
      const enabledCb = el("mc-chat-gw-enabled");
      const pubUrlInput = el("mc-chat-gw-public-url");
      const effUrlTip = el("mc-chat-gw-effective-url-tip");
      const maxActiveInput = el("mc-chat-gw-max-active");
      const maxGroupUploadsInput = el("mc-chat-gw-max-group-uploads");
      const maxGroupTasksInput = el("mc-chat-gw-max-group-tasks");
      const draftTTLInput = el("mc-chat-gw-draft-ttl");
      const confirmCb = el("mc-chat-gw-confirm-squad");

      if (statusBadge) {
        if (cfg.active) {
          statusBadge.className = "badge badge-success";
          statusBadge.textContent = "已启用并生效";
        } else if (cfg.enabled && !cfg.secret_configured) {
          statusBadge.className = "badge badge-warning";
          statusBadge.textContent = "缺少密钥";
        } else if (!cfg.secret_configured) {
          statusBadge.className = "badge badge-muted";
          statusBadge.textContent = "未配置";
        } else {
          statusBadge.className = "badge badge-muted";
          statusBadge.textContent = "已禁用";
        }
      }

      const sourceLabels = {
        env: "来源：环境变量",
        database: "来源：界面配置（已持久化）",
        config: "来源：config.json",
        none: ""
      };
      if (sourceBadge) {
        const label = sourceLabels[cfg.secret_source] || "";
        if (label) {
          sourceBadge.textContent = label;
          sourceBadge.style.display = "inline-block";
          sourceBadge.className = cfg.secret_source === "env" ? "badge badge-warning" : "badge badge-info";
        } else {
          sourceBadge.style.display = "none";
        }
      }

      if (envBanner) {
        const overrides = [];
        if (cfg.env_secret_override) overrides.push("CHAT_GATEWAY_SECRET");
        if (cfg.env_public_web_url_override) overrides.push("CHAT_GATEWAY_PUBLIC_WEB_URL");
        if (overrides.length > 0) {
          envBanner.style.display = "block";
          envBanner.textContent = `⚠️ 检测到服务端环境变量 ${overrides.join("、")}，环境变量优先级高于界面配置。若需由界面接管，请移除对应环境变量并重启 Manager。`;
        } else {
          envBanner.style.display = "none";
        }
      }

      if (secretMasked) {
        secretMasked.textContent = cfg.secret_configured ? `已配置：${cfg.secret_masked || "••••"}` : "未设置";
      }
      if (secretInput && !secretInput.dataset?.preserveFresh) {
        secretInput.value = "";
      }
      if (enabledCb) enabledCb.checked = Boolean(cfg.enabled);
      if (pubUrlInput) pubUrlInput.value = cfg.public_web_url || "";
      if (effUrlTip) {
        effUrlTip.textContent = cfg.effective_public_web_url
          ? `当前实际生效跳转地址：${cfg.effective_public_web_url}`
          : "留空时将自动使用 Manager 节点地址作为群消息跳转链接。";
      }
      if (maxActiveInput) maxActiveInput.value = String(cfg.max_active_tasks_per_user || 2);
      if (maxGroupUploadsInput) maxGroupUploadsInput.value = String(cfg.max_active_uploads_per_group ?? 1);
      if (maxGroupTasksInput) maxGroupTasksInput.value = String(cfg.max_active_tasks_per_group ?? 1);
      if (draftTTLInput) draftTTLInput.value = String(cfg.draft_ttl_minutes || 15);
      if (confirmCb) confirmCb.checked = Boolean(cfg.require_confirm_for_squad);
      const grpCtxCb = el("mc-chat-gw-group-context");
      if (grpCtxCb) grpCtxCb.checked = cfg.group_context_enabled !== false;
      const ctxWinInput = el("mc-chat-gw-context-window");
      if (ctxWinInput) ctxWinInput.value = String(cfg.context_window_minutes || 120);
      const maxUploadInput = el("mc-chat-gw-max-upload-mb");
      if (maxUploadInput) maxUploadInput.value = String(cfg.max_upload_size_mb || 2048);
      const precheckCb = el("mc-chat-gw-precheck-alerts");
      if (precheckCb) precheckCb.checked = cfg.auto_push_precheck_alerts !== false;
      const allowedInput = el("mc-chat-gw-allowed-groups");
      if (allowedInput) {
        allowedInput.value = Array.isArray(cfg.allowed_groups) ? cfg.allowed_groups.join(", ") : "";
      }
      const groupArcModeSelect = el("mc-chat-gw-group-archive-mode");
      if (groupArcModeSelect) {
        const gm = String(cfg.group_archive_mode || "single_append").trim();
        groupArcModeSelect.value = (gm === "allowlist_append" || gm === "legacy_per_message") ? gm : "single_append";
      }
      const groupAppendGroupsInput = el("mc-chat-gw-group-append-groups");
      if (groupAppendGroupsInput) {
        groupAppendGroupsInput.value = Array.isArray(cfg.group_append_groups) ? cfg.group_append_groups.join(", ") : "";
      }
      const directRequireTagCb = el("mc-chat-gw-direct-require-tag");
      if (directRequireTagCb) directRequireTagCb.checked = cfg.direct_require_tag !== false;
      const groupMaxSizeInput = el("mc-chat-gw-group-max-size-gb");
      if (groupMaxSizeInput) groupMaxSizeInput.value = String(cfg.group_archive_max_size_gb || 0);
      const groupMaxAppendsInput = el("mc-chat-gw-group-max-appends");
      if (groupMaxAppendsInput) groupMaxAppendsInput.value = String(cfg.group_archive_max_appends || 0);
      if (typeof this.onChatGatewayGroupArchiveModeChange === "function") {
        this.onChatGatewayGroupArchiveModeChange();
      }
      const normalizeMode = (m) => (m === "executor_mcp" || m === "llm_gateway_mcp") ? m : "builtin";
      const modeSelect = el("mc-chat-gw-routing-mode");
      if (modeSelect) modeSelect.value = normalizeMode(cfg.routing_mode);

      const aiDisabledTip = el("mc-chat-gw-ai-disabled-tip");
      if (aiDisabledTip) {
        aiDisabledTip.style.display = cfg.gateway_ai_enabled === false ? "block" : "none";
      }
      const modelIdSelect = el("mc-chat-gw-model-id");
      if (modelIdSelect) {
        const models = Array.isArray(cfg.available_gateway_models) ? cfg.available_gateway_models : [];
        const savedModelId = String(cfg.gateway_model_id || "").trim();
        const opts = [`<option value="">跟随系统 / 发起用户默认激活模型</option>`];
        let foundSaved = savedModelId === "";
        for (const m of models) {
          const mid = String(m.id || "").trim();
          if (!mid) continue;
          if (mid === savedModelId) foundSaved = true;
          const label = [m.name || m.model || mid, m.model && m.name ? `(${m.model})` : "", m.group ? `[${m.group}]` : "", m.enabled === false ? "（已禁用）" : ""].filter(Boolean).join(" ");
          opts.push(`<option value="${esc(mid)}">${esc(label)}</option>`);
        }
        if (savedModelId && !foundSaved) {
          opts.push(`<option value="${esc(savedModelId)}">${esc(savedModelId)}（当前未在全局档案中找到）</option>`);
        }
        modelIdSelect.innerHTML = opts.join("");
        modelIdSelect.value = savedModelId;
      }
      const modelGroupSelect = el("mc-chat-gw-model-group");
      if (modelGroupSelect) {
        const groups = Array.isArray(cfg.available_gateway_groups) ? cfg.available_gateway_groups : [];
        const savedGroup = String(cfg.gateway_model_group || "").trim();
        const opts = [`<option value="">不指定分组（按单模型或默认选路）</option>`];
        let foundSaved = savedGroup === "";
        for (const g of groups) {
          const gv = String(g || "").trim();
          if (!gv) continue;
          if (gv === savedGroup) foundSaved = true;
          opts.push(`<option value="${esc(gv)}">${esc(gv)}</option>`);
        }
        if (savedGroup && !foundSaved) {
          opts.push(`<option value="${esc(savedGroup)}">${esc(savedGroup)}（当前无匹配启用档案）</option>`);
        }
        modelGroupSelect.innerHTML = opts.join("");
        modelGroupSelect.value = savedGroup;
      }
      const maxStepsInput = el("mc-chat-gw-max-steps");
      if (maxStepsInput) maxStepsInput.value = String(cfg.gateway_max_steps || 8);
      const protoSelect = el("mc-chat-gw-tool-protocol");
      if (protoSelect) {
        const proto = String(cfg.gateway_tool_protocol || "auto").trim();
        protoSelect.value = (proto === "native_tools" || proto === "react_json") ? proto : "auto";
      }

      const rtIdInput = el("mc-chat-gw-executor-runtime-id");
      if (rtIdInput) rtIdInput.value = cfg.executor_runtime_id || "";
      const rtGrpInput = el("mc-chat-gw-executor-runtime-group");
      if (rtGrpInput) rtGrpInput.value = cfg.executor_runtime_group || "";
      const execIdInput = el("mc-chat-gw-executor-id");
      if (execIdInput) execIdInput.value = cfg.executor_id || "";
      const execTimeoutInput = el("mc-chat-gw-executor-timeout");
      if (execTimeoutInput) execTimeoutInput.value = String(cfg.executor_timeout_sec || 180);
      const execFallbackCb = el("mc-chat-gw-executor-fallback");
      if (execFallbackCb) execFallbackCb.checked = cfg.executor_fallback_to_builtin !== false;
      const customPromptInput = el("mc-chat-gw-custom-prompt");
      if (customPromptInput) customPromptInput.value = cfg.custom_system_prompt || "";
      const allowedToolsInput = el("mc-chat-gw-allowed-mcp-tools");
      if (allowedToolsInput) {
        allowedToolsInput.value = Array.isArray(cfg.allowed_mcp_tools) ? cfg.allowed_mcp_tools.join(", ") : "";
      }
      const corePreview = el("mc-chat-gw-core-prompt-preview");
      if (corePreview) corePreview.textContent = cfg.immutable_core_prompt_preview || "";
      const defaultUploadPipe = el("mc-chat-gw-default-upload-pipeline");
      if (defaultUploadPipe) defaultUploadPipe.value = cfg.default_upload_pipeline || "none";
      const pipeSquad = el("mc-chat-gw-pipeline-squad-id");
      if (pipeSquad) pipeSquad.value = cfg.default_pipeline_squad_id || "";
      const pipeAgent = el("mc-chat-gw-pipeline-agent-id");
      if (pipeAgent) pipeAgent.value = cfg.default_pipeline_agent_id || "";
      const pipeUpTo = el("mc-chat-gw-pipeline-upload-timeout");
      if (pipeUpTo) pipeUpTo.value = String(cfg.pipeline_upload_timeout_sec || 900);
      const pipeRepTo = el("mc-chat-gw-pipeline-report-timeout");
      if (pipeRepTo) pipeRepTo.value = String(cfg.pipeline_report_timeout_sec || 600);
      const pipeDiagTo = el("mc-chat-gw-pipeline-diagnose-timeout");
      if (pipeDiagTo) pipeDiagTo.value = String(cfg.pipeline_diagnose_timeout_sec || 43200);
      const pipeWhHosts = el("mc-chat-gw-pipeline-webhook-hosts");
      if (pipeWhHosts) {
        pipeWhHosts.value = Array.isArray(cfg.pipeline_webhook_allowed_hosts) ? cfg.pipeline_webhook_allowed_hosts.join(", ") : "";
      }
      this.onChatGatewayRoutingModeChange();
      this.onChatGatewayPipelinePolicyChange();
      this.updateChatGatewayTimeoutHints();
      this.loadChatPipelines();

      this.renderChatGatewaySnippets();
    },

    formatChatDurationHint(sec) {
      const n = Number(sec);
      if (!Number.isFinite(n) || n <= 0) return "";
      if (n < 60) return `≈ ${Math.round(n)} 秒`;
      if (n < 3600) {
        const m = Math.round((n / 60) * 10) / 10;
        return `≈ ${m} 分钟`;
      }
      const h = Math.round((n / 3600) * 10) / 10;
      return `≈ ${h} 小时`;
    },

    updateChatGatewayTimeoutHints() {
      const pairs = [
        ["mc-chat-gw-executor-timeout", "mc-chat-gw-executor-timeout-hint"],
        ["mc-chat-gw-pipeline-upload-timeout", "mc-chat-gw-pipeline-upload-timeout-hint"],
        ["mc-chat-gw-pipeline-report-timeout", "mc-chat-gw-pipeline-report-timeout-hint"],
        ["mc-chat-gw-pipeline-diagnose-timeout", "mc-chat-gw-pipeline-diagnose-timeout-hint"]
      ];
      for (const [inputId, hintId] of pairs) {
        const hintEl = el(hintId);
        const inp = el(inputId);
        if (hintEl && inp) {
          hintEl.textContent = this.formatChatDurationHint(inp.value);
        }
      }
    },

    onChatGatewayGroupArchiveModeChange() {
      const mode = (el("mc-chat-gw-group-archive-mode")?.value || "single_append").trim();
      const wrap = el("mc-chat-gw-group-append-groups-wrap");
      const badge = el("mc-chat-gw-group-archive-badge");
      if (wrap) wrap.style.display = mode === "allowlist_append" ? "block" : "none";
      if (badge) {
        const map = {
          single_append: ["群单包追加（全部群默认）", "var(--success, #10b981)"],
          allowlist_append: ["群单包追加（仅白名单）", "var(--primary, #3b82f6)"],
          legacy_per_message: ["每次消息独立建包", "var(--text-muted)"]
        };
        const [label, color] = map[mode] || map.single_append;
        badge.textContent = label;
        badge.style.color = color;
      }
    },

    onChatGatewayPipelinePolicyChange() {
      const policy = (el("mc-chat-gw-default-upload-pipeline")?.value || "none").trim();
      const sqWrap = el("mc-chat-gw-pipeline-squad-wrap");
      const agWrap = el("mc-chat-gw-pipeline-agent-wrap");
      const badge = el("mc-chat-gw-pipeline-policy-badge");
      if (sqWrap) sqWrap.style.display = policy === "auto_squad" ? "block" : "none";
      if (agWrap) agWrap.style.display = policy === "auto_solo" ? "block" : "none";
      if (badge) {
        const map = {
          none: ["仅上传", "var(--text-muted)"],
          auto_report: ["自动回传报告", "var(--primary, #3b82f6)"],
          auto_solo: ["自动 Solo 诊断", "var(--warning, #f59e0b)"],
          auto_squad: ["自动小队诊断", "var(--success, #10b981)"]
        };
        const [label, color] = map[policy] || map.none;
        badge.textContent = label;
        badge.style.color = color;
      }
    },

    async loadChatPipelines() {
      const container = el("mc-chat-gw-pipelines-list");
      if (!container) return;
      try {
        const res = await fetch("/api/chat/pipelines?limit=10", { headers: authHeaders(false) });
        if (!res.ok) {
          container.textContent = `加载流水线记录失败（HTTP ${res.status}）`;
          return;
        }
        const data = await res.json();
        const list = Array.isArray(data?.pipelines) ? data.pipelines : [];
        if (list.length === 0) {
          container.innerHTML = `<span style="color: var(--text-muted);">暂无流水线运行记录。</span>`;
          return;
        }
        const statusColor = (st) => {
          if (st === "succeeded") return "var(--success, #10b981)";
          if (st === "failed" || st === "timed_out") return "var(--danger, #ef4444)";
          if (st === "cancelled") return "var(--text-muted)";
          return "var(--primary, #3b82f6)";
        };
        const terminal = (st) => st === "succeeded" || st === "failed" || st === "timed_out" || st === "cancelled";
        const rows = list.map((p) => {
          const steps = Array.isArray(p.steps) ? p.steps : [];
          const stepDots = steps.map((s) => {
            const icon = s.status === "succeeded" ? "✅" : s.status === "skipped" ? "⏭" : (s.status === "failed" || s.status === "timed_out") ? "❌" : s.status === "cancelled" ? "🚫" : "⏳";
            return `<span title="${esc(s.label || s.type)} (${esc(s.status)})">${icon}</span>`;
          }).join(" ");
          const arcTxt = Array.isArray(p.archive_ids) && p.archive_ids.length > 0 ? p.archive_ids[0] : "-";
          const cancelBtn = terminal(p.status)
            ? ""
            : `<button type="button" class="btn btn-secondary btn-xs" style="color: var(--danger);" onclick="app.cancelChatPipelineFromUI('${esc(p.id)}')">取消</button>`;
          return `<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;padding:6px 8px;border-radius:6px;background:var(--bg-card);border:1px solid var(--border-color);margin-bottom:6px;flex-wrap:wrap;">
            <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;min-width:0;">
              <code style="font-size:11px;">${esc(p.id)}</code>
              <span style="font-size:11px;font-weight:600;color:${statusColor(p.status)};">${esc(p.status)}</span>
              <span style="font-size:11px;color:var(--text-muted);">${esc(p.preset || "custom")}</span>
              <span style="font-size:11px;">${stepDots}</span>
              <span style="font-size:11px;color:var(--text-muted);">归档: ${esc(arcTxt)}</span>
            </div>
            <div style="display:flex;align-items:center;gap:6px;">
              ${p.last_error ? `<span title="${esc(p.last_error)}" style="font-size:11px;color:var(--danger);max-width:180px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;">${esc(p.last_error)}</span>` : ""}
              ${cancelBtn}
            </div>
          </div>`;
        });
        container.innerHTML = rows.join("");
      } catch (err) {
        container.textContent = `加载流水线记录失败：${err?.message || err}`;
      }
    },

    async cancelChatPipelineFromUI(pipelineID) {
      if (!pipelineID) return;
      try {
        const res = await fetch(`/api/chat/pipelines/${encodeURIComponent(pipelineID)}/cancel`, {
          method: "POST",
          headers: authHeaders(false)
        });
        if (!res.ok) {
          this.showChatGatewayMessage(`取消流水线失败：HTTP ${res.status}`, true);
          return;
        }
        this.showChatGatewayMessage(`已取消流水线 ${pipelineID}。`, false);
        await this.loadChatPipelines();
      } catch (err) {
        this.showChatGatewayMessage(`取消流水线异常：${err?.message || err}`, true);
      }
    },

    onChatGatewayRoutingModeChange() {
      const mode = el("mc-chat-gw-routing-mode")?.value || "builtin";
      const llmSection = el("mc-chat-gw-llm-section");
      if (llmSection) {
        llmSection.style.display = mode === "llm_gateway_mcp" ? "block" : "none";
      }
      const execSection = el("mc-chat-gw-executor-section");
      if (execSection) {
        execSection.style.display = mode === "executor_mcp" ? "block" : "none";
      }
      const sharedSection = el("mc-chat-gw-agent-shared-section");
      if (sharedSection) {
        sharedSection.style.display = (mode === "llm_gateway_mcp" || mode === "executor_mcp") ? "block" : "none";
      }
    },

    showChatGatewayMessage(textMsg, isError = false) {
      const msgEl = el("mc-chat-gw-save-msg");
      if (!msgEl) return;
      msgEl.textContent = textMsg;
      msgEl.style.display = "block";
      msgEl.style.color = isError ? "var(--danger)" : "var(--success)";
      msgEl.style.background = isError ? "rgba(239, 68, 68, 0.08)" : "rgba(16, 185, 129, 0.08)";
      msgEl.style.border = isError ? "1px solid rgba(239, 68, 68, 0.25)" : "1px solid rgba(16, 185, 129, 0.25)";
    },

    toggleChatGatewaySecretVisibility() {
      const input = el("mc-chat-gw-secret");
      const btn = el("btn-chat-gw-toggle-secret");
      if (!input) return;
      const show = input.type === "password";
      input.type = show ? "text" : "password";
      if (btn) btn.textContent = show ? "🙈" : "👁";
    },

    generateChatGatewaySecret() {
      let secret = "";
      if (typeof crypto !== "undefined" && typeof crypto.getRandomValues === "function") {
        const bytes = new Uint8Array(24);
        crypto.getRandomValues(bytes);
        secret = Array.from(bytes, b => b.toString(16).padStart(2, "0")).join("");
      } else {
        secret = `${Date.now().toString(16)}${Math.random().toString(16).slice(2)}${Math.random().toString(16).slice(2)}`;
      }
      const input = el("mc-chat-gw-secret");
      if (input) {
        input.value = secret;
        input.type = "text";
        if (input.dataset) input.dataset.preserveFresh = "1";
      }
      const btn = el("btn-chat-gw-toggle-secret");
      if (btn) btn.textContent = "🙈";
      const enabledCb = el("mc-chat-gw-enabled");
      if (enabledCb) enabledCb.checked = true;
      this.renderChatGatewaySnippets();
      this.showChatGatewayMessage("已生成新密钥并自动勾选启用，请点击「保存并立即生效」，并将该密钥配置到桥接端。", false);
      return secret;
    },

    copyChatGatewaySecret() {
      const val = (el("mc-chat-gw-secret")?.value || "").trim();
      if (!val) {
        if (typeof this.showNotification === "function") {
          this.showNotification("输入框为空（已保存的密钥不会明文回显），请先输入或点击生成新密钥", "warning");
        }
        return;
      }
      return copyTextSafe(val, "已复制 IM 聊天网关密钥");
    },

    async saveChatGatewayConfig() {
      const btn = el("btn-chat-gw-save");
      const enabled = Boolean(el("mc-chat-gw-enabled")?.checked);
      const secretInput = el("mc-chat-gw-secret");
      const secret = (secretInput?.value || "").trim();
      const publicWebURL = (el("mc-chat-gw-public-url")?.value || "").trim();
      const maxActive = Number(el("mc-chat-gw-max-active")?.value || 2);
      const rawMaxGroupUploads = el("mc-chat-gw-max-group-uploads")?.value;
      const maxGroupUploads = rawMaxGroupUploads === "" || rawMaxGroupUploads == null ? 1 : Number(rawMaxGroupUploads);
      const rawMaxGroupTasks = el("mc-chat-gw-max-group-tasks")?.value;
      const maxGroupTasks = rawMaxGroupTasks === "" || rawMaxGroupTasks == null ? 1 : Number(rawMaxGroupTasks);
      const draftTTL = Number(el("mc-chat-gw-draft-ttl")?.value || 15);
      const requireConfirm = Boolean(el("mc-chat-gw-confirm-squad")?.checked);
      const groupContextEnabled = el("mc-chat-gw-group-context") ? Boolean(el("mc-chat-gw-group-context").checked) : true;
      const contextWindowMinutes = Number(el("mc-chat-gw-context-window")?.value || 120);
      const maxUploadSizeMB = Number(el("mc-chat-gw-max-upload-mb")?.value || 2048);
      const autoPushPrecheckAlerts = el("mc-chat-gw-precheck-alerts") ? Boolean(el("mc-chat-gw-precheck-alerts").checked) : true;
      const rawAllowedGroups = (el("mc-chat-gw-allowed-groups")?.value || "");
      const allowedGroups = rawAllowedGroups.split(/[,，\s]+/).map(s => s.trim()).filter(Boolean);
      const rawGroupArchiveMode = (el("mc-chat-gw-group-archive-mode")?.value || "single_append").trim();
      const groupArchiveMode = (rawGroupArchiveMode === "allowlist_append" || rawGroupArchiveMode === "legacy_per_message") ? rawGroupArchiveMode : "single_append";
      const rawGroupAppendGroups = (el("mc-chat-gw-group-append-groups")?.value || "");
      const groupAppendGroups = rawGroupAppendGroups.split(/[,，\s]+/).map(s => s.trim()).filter(Boolean);
      const directRequireTag = el("mc-chat-gw-direct-require-tag") ? Boolean(el("mc-chat-gw-direct-require-tag").checked) : true;
      const rawGroupMaxSizeGB = Number(el("mc-chat-gw-group-max-size-gb")?.value || 0);
      const groupArchiveMaxSizeGB = Number.isFinite(rawGroupMaxSizeGB) && rawGroupMaxSizeGB > 0 ? Math.min(1024, Math.floor(rawGroupMaxSizeGB)) : 0;
      const rawGroupMaxAppends = Number(el("mc-chat-gw-group-max-appends")?.value || 0);
      const groupArchiveMaxAppends = Number.isFinite(rawGroupMaxAppends) && rawGroupMaxAppends > 0 ? Math.min(1000, Math.floor(rawGroupMaxAppends)) : 0;

      const rawMode = (el("mc-chat-gw-routing-mode")?.value || "builtin");
      const routingMode = (rawMode === "executor_mcp" || rawMode === "llm_gateway_mcp") ? rawMode : "builtin";
      const gatewayModelID = (el("mc-chat-gw-model-id")?.value || "").trim();
      const gatewayModelGroup = (el("mc-chat-gw-model-group")?.value || "").trim();
      const rawMaxSteps = Number(el("mc-chat-gw-max-steps")?.value || 8);
      const gatewayMaxSteps = Number.isFinite(rawMaxSteps) && rawMaxSteps > 0 ? Math.min(16, Math.max(2, Math.floor(rawMaxSteps))) : 8;
      const rawProto = (el("mc-chat-gw-tool-protocol")?.value || "auto").trim();
      const gatewayToolProtocol = (rawProto === "native_tools" || rawProto === "react_json") ? rawProto : "auto";
      const executorRuntimeID = (el("mc-chat-gw-executor-runtime-id")?.value || "").trim();
      const executorRuntimeGroup = (el("mc-chat-gw-executor-runtime-group")?.value || "").trim();
      const executorID = (el("mc-chat-gw-executor-id")?.value || "").trim();
      const executorTimeoutSec = Number(el("mc-chat-gw-executor-timeout")?.value || 180);
      const executorFallbackToBuiltin = el("mc-chat-gw-executor-fallback") ? Boolean(el("mc-chat-gw-executor-fallback").checked) : true;
      const customSystemPrompt = (el("mc-chat-gw-custom-prompt")?.value || "").trim();
      const rawAllowedTools = (el("mc-chat-gw-allowed-mcp-tools")?.value || "");
      const allowedMCPTools = rawAllowedTools.split(/[,，\s]+/).map(s => s.trim()).filter(Boolean);

      if (enabled && !secret && !this.chatGatewayConfig?.secret_configured) {
        this.showChatGatewayMessage("请先输入或点击「🎲 生成」设置共享密钥后再启用。", true);
        return;
      }
      if (routingMode === "executor_mcp" && !executorRuntimeID && !executorRuntimeGroup) {
        this.showChatGatewayMessage("启用 executor_mcp 路由模式时，请至少填写执行器运行端 ID 或执行器分组。", true);
        return;
      }

      const defaultUploadPipeline = (el("mc-chat-gw-default-upload-pipeline")?.value || "none").trim();
      const defaultPipelineSquadID = (el("mc-chat-gw-pipeline-squad-id")?.value || "").trim();
      const defaultPipelineAgentID = (el("mc-chat-gw-pipeline-agent-id")?.value || "").trim();
      if (defaultUploadPipeline === "auto_squad" && !defaultPipelineSquadID) {
        this.showChatGatewayMessage("启用 auto_squad 默认流水线时，请填写默认流水线小队 ID。", true);
        return;
      }
      if (defaultUploadPipeline === "auto_solo" && !defaultPipelineAgentID) {
        this.showChatGatewayMessage("启用 auto_solo 默认流水线时，请填写默认流水线 Agent ID。", true);
        return;
      }
      const pipelineUploadTimeoutSec = Number(el("mc-chat-gw-pipeline-upload-timeout")?.value || 900);
      const pipelineReportTimeoutSec = Number(el("mc-chat-gw-pipeline-report-timeout")?.value || 600);
      const pipelineDiagnoseTimeoutSec = Number(el("mc-chat-gw-pipeline-diagnose-timeout")?.value || 43200);
      const rawWebhookHosts = (el("mc-chat-gw-pipeline-webhook-hosts")?.value || "");
      const pipelineWebhookAllowedHosts = rawWebhookHosts.split(/[,，\s]+/).map(s => s.trim()).filter(Boolean);

      const payload = {
        enabled,
        public_web_url: publicWebURL,
        max_active_tasks_per_user: Number.isFinite(maxActive) && maxActive > 0 ? Math.floor(maxActive) : 2,
        max_active_uploads_per_group: Number.isFinite(maxGroupUploads) && maxGroupUploads >= 0 ? Math.floor(maxGroupUploads) : 1,
        max_active_tasks_per_group: Number.isFinite(maxGroupTasks) && maxGroupTasks >= 0 ? Math.floor(maxGroupTasks) : 1,
        draft_ttl_minutes: Number.isFinite(draftTTL) && draftTTL > 0 ? Math.floor(draftTTL) : 15,
        require_confirm_for_squad: requireConfirm,
        group_context_enabled: groupContextEnabled,
        context_window_minutes: Number.isFinite(contextWindowMinutes) && contextWindowMinutes > 0 ? Math.floor(contextWindowMinutes) : 120,
        max_upload_size_mb: Number.isFinite(maxUploadSizeMB) && maxUploadSizeMB > 0 ? Math.floor(maxUploadSizeMB) : 2048,
        auto_push_precheck_alerts: autoPushPrecheckAlerts,
        allowed_groups: allowedGroups,
        group_archive_mode: groupArchiveMode,
        group_append_groups: groupAppendGroups,
        direct_require_tag: directRequireTag,
        group_archive_max_size_gb: groupArchiveMaxSizeGB,
        group_archive_max_appends: groupArchiveMaxAppends,
        routing_mode: routingMode,
        gateway_model_id: gatewayModelID,
        gateway_model_group: gatewayModelGroup,
        gateway_max_steps: gatewayMaxSteps,
        gateway_tool_protocol: gatewayToolProtocol,
        executor_runtime_id: executorRuntimeID,
        executor_runtime_group: executorRuntimeGroup,
        executor_id: executorID,
        executor_timeout_sec: Number.isFinite(executorTimeoutSec) && executorTimeoutSec > 0 ? Math.floor(executorTimeoutSec) : 180,
        executor_fallback_to_builtin: executorFallbackToBuiltin,
        custom_system_prompt: customSystemPrompt,
        allowed_mcp_tools: allowedMCPTools,
        default_upload_pipeline: defaultUploadPipeline,
        default_pipeline_squad_id: defaultPipelineSquadID,
        default_pipeline_agent_id: defaultPipelineAgentID,
        pipeline_upload_timeout_sec: Number.isFinite(pipelineUploadTimeoutSec) && pipelineUploadTimeoutSec > 0 ? Math.floor(pipelineUploadTimeoutSec) : 900,
        pipeline_report_timeout_sec: Number.isFinite(pipelineReportTimeoutSec) && pipelineReportTimeoutSec > 0 ? Math.floor(pipelineReportTimeoutSec) : 600,
        pipeline_diagnose_timeout_sec: Number.isFinite(pipelineDiagnoseTimeoutSec) && pipelineDiagnoseTimeoutSec > 0 ? Math.floor(pipelineDiagnoseTimeoutSec) : 43200,
        pipeline_webhook_allowed_hosts: pipelineWebhookAllowedHosts
      };
      if (secret) payload.secret = secret;

      if (btn) btn.disabled = true;
      try {
        const res = await fetch("/api/chat/config", {
          method: "PUT",
          headers: authHeaders(true),
          body: JSON.stringify(payload)
        });
        if (!res.ok) {
          const txt = await res.text();
          throw new Error(txt || `HTTP ${res.status}`);
        }
        const saved = await res.json();
        this.chatGatewayConfig = saved;
        if (secretInput?.dataset) delete secretInput.dataset.preserveFresh;
        this.renderChatGatewayConfig(saved);
        if (secret && secretInput) {
          secretInput.value = "";
          secretInput.type = "password";
          const toggleBtn = el("btn-chat-gw-toggle-secret");
          if (toggleBtn) toggleBtn.textContent = "👁";
        }
        this.showChatGatewayMessage(saved.active ? "✅ 配置已保存并立即生效，/api/chat/v1/* 已就绪。" : "✅ 配置已保存（当前网关未处于启用状态）。", false);
        if (typeof this.showNotification === "function") {
          this.showNotification("IM 聊天网关配置已保存", "success");
        }
      } catch (err) {
        this.showChatGatewayMessage(`保存失败：${err.message}`, true);
      } finally {
        if (btn) btn.disabled = false;
      }
    },

    async simulateChatGatewayRoute() {
      const btn = el("btn-chat-gw-simulate");
      const outEl = el("mc-chat-gw-sim-result");
      const text = (el("mc-chat-gw-sim-text")?.value || "").trim();
      if (!text) {
        if (outEl) {
          outEl.style.display = "block";
          outEl.innerHTML = `<span style="color: var(--warning);">请输入要测试的模拟群消息。</span>`;
        }
        return;
      }
      const rawMode = (el("mc-chat-gw-routing-mode")?.value || "builtin");
      const routingMode = (rawMode === "executor_mcp" || rawMode === "llm_gateway_mcp") ? rawMode : "builtin";
      const rawMaxSteps = Number(el("mc-chat-gw-max-steps")?.value || 8);
      const rawProto = (el("mc-chat-gw-tool-protocol")?.value || "auto").trim();
      const rawTools = (el("mc-chat-gw-allowed-mcp-tools")?.value || "");
      const payload = {
        text,
        routing_mode: routingMode,
        gateway_model_id: (el("mc-chat-gw-model-id")?.value || "").trim(),
        gateway_model_group: (el("mc-chat-gw-model-group")?.value || "").trim(),
        gateway_max_steps: Number.isFinite(rawMaxSteps) && rawMaxSteps > 0 ? Math.min(16, Math.max(2, Math.floor(rawMaxSteps))) : 8,
        gateway_tool_protocol: (rawProto === "native_tools" || rawProto === "react_json") ? rawProto : "auto",
        executor_runtime_id: (el("mc-chat-gw-executor-runtime-id")?.value || "").trim(),
        executor_runtime_group: (el("mc-chat-gw-executor-runtime-group")?.value || "").trim(),
        executor_id: (el("mc-chat-gw-executor-id")?.value || "").trim(),
        custom_system_prompt: (el("mc-chat-gw-custom-prompt")?.value || "").trim(),
        allowed_mcp_tools: rawTools.split(/[,，\s]+/).map(s => s.trim()).filter(Boolean)
      };
      if (btn) btn.disabled = true;
      try {
        const res = await fetch("/api/chat/simulate", {
          method: "POST",
          headers: authHeaders(true),
          body: JSON.stringify(payload)
        });
        if (!res.ok) {
          const txt = await res.text();
          throw new Error(txt || `HTTP ${res.status}`);
        }
        const data = await res.json();
        if (outEl) {
          const toolsList = Array.isArray(data.allowed_mcp_tools) ? data.allowed_mcp_tools : [];
          const gwModels = Array.isArray(data.gateway_models) ? data.gateway_models : [];
          let readyBadge = "";
          if (data.effective_routing_mode === "llm_gateway_mcp") {
            readyBadge = data.gateway_ready
              ? `<span class="badge badge-success" style="font-size: 11px;">大模型网关就绪</span>`
              : `<span class="badge badge-warning" style="font-size: 11px;">大模型网关未就绪</span>`;
          } else if (data.effective_routing_mode === "executor_mcp") {
            readyBadge = data.executor_ready
              ? `<span class="badge badge-success" style="font-size: 11px;">执行器在线</span>`
              : `<span class="badge badge-warning" style="font-size: 11px;">执行器未就绪</span>`;
          }
          const gwModelsHTML = (data.effective_routing_mode === "llm_gateway_mcp" && gwModels.length > 0)
            ? `<div style="margin-bottom:4px;"><strong>匹配模型档案（${gwModels.length}）：</strong>${gwModels.map(m => esc([m.name || m.model || m.id, m.group ? `[${m.group}]` : ""].filter(Boolean).join(" "))).join("、")}</div>`
            : "";
          outEl.style.display = "block";
          outEl.innerHTML = [
            `<div style="display:flex;gap:6px;flex-wrap:wrap;align-items:center;margin-bottom:4px;">`,
            `<strong>路由阶段：</strong><code>${esc(data.stage || "-")}</code>`,
            `<span class="badge badge-info" style="font-size: 11px;">模式：${esc(data.effective_routing_mode || "builtin")}</span>`,
            data.l0_matched ? `<span class="badge badge-success" style="font-size: 11px;">L0 命中：${esc(data.l0_action || "-")}</span>` : "",
            readyBadge,
            `</div>`,
            `<div style="margin-bottom:4px;"><strong>模拟结论：</strong>${esc(data.simulated_reply || "")}</div>`,
            `<div style="margin-bottom:4px;color:var(--text-muted);"><strong>状态详情：</strong>${esc(data.executor_status_detail || "")}</div>`,
            gwModelsHTML,
            `<div style="margin-bottom:4px;"><strong>可见 MCP 工具（${toolsList.length}）：</strong>${esc(toolsList.join(", ") || "无")}</div>`,
            `<details><summary style="cursor:pointer;color:var(--text-muted);">查看编译后的双层 System / User Prompt</summary>`,
            `<pre class="mc-code-block" style="font-size:11px;margin-top:4px;max-height:160px;overflow:auto;">${esc(data.compiled_system_prompt || "")}</pre>`,
            `<pre class="mc-code-block" style="font-size:11px;margin-top:4px;max-height:120px;overflow:auto;">${esc(data.compiled_user_prompt || "")}</pre>`,
            `</details>`
          ].join("");
        }
      } catch (err) {
        if (outEl) {
          outEl.style.display = "block";
          outEl.innerHTML = `<span style="color: var(--danger);">仿真失败：${esc(err.message)}</span>`;
        }
      } finally {
        if (btn) btn.disabled = false;
      }
    },

    renderChatGatewaySnippets() {
      const origin = (typeof window !== "undefined" && window.location && window.location.origin) ? window.location.origin : "http://127.0.0.1:8080";
      const secretVal = (el("mc-chat-gw-secret")?.value || "").trim() || "<YOUR_CHAT_GATEWAY_SECRET>";
      const bridgeCmd = `export CHAT_GATEWAY_SECRET="${secretVal}"\nagent-cli chat-bridge \\\n  --manager-url ${origin} \\\n  --adapter-mode stdio \\\n  --adapter-cmd python3 \\\n  --adapter-arg /path/to/your_im_adapter.py \\\n  --channel internal-im`;
      const curlCmd = `curl -i -X POST ${origin}/api/chat/v1/inbound \\\n  -H "Content-Type: application/json" \\\n  -H "X-Chat-Gateway-Secret: ${secretVal}" \\\n  -d '{"group_id":"test","message_id":"m1","sender_id":"admin","text":"ping","mentioned":false}'`;
      if (el("mc-chat-gw-snippet-bridge")) el("mc-chat-gw-snippet-bridge").textContent = bridgeCmd;
      if (el("mc-chat-gw-snippet-curl")) el("mc-chat-gw-snippet-curl").textContent = curlCmd;
      this._chatGatewaySnippets = { bridge: bridgeCmd, curl: curlCmd };
    },

    copyChatGatewaySnippet(kind) {
      const val = this._chatGatewaySnippets?.[kind] || "";
      return copyTextSafe(val, "已复制 Chat Gateway 命令片段");
    }
  });
})();
