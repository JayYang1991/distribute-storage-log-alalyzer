// General squad tasks reuse durable execution, with their own leader protocol.
(function () {
  const app = window.app;
  const el = id => document.getElementById(id);
  const text = (tag, value) => { const node = document.createElement(tag); node.textContent = value; return node; };
  const button = (label, action) => { const node = text("button", label); node.className = "btn btn-secondary btn-sm"; node.onclick = action; return node; };
  const states = { todo: "待执行", in_progress: "进行中", done: "已交付", failed: "执行失败", blocked: "等待人工处理", cancelled: "已取消" };
  Object.assign(app, {
    squadEditingID: null,
    squadTaskID: null,
    squadTaskTimer: null,
    squadTaskJob: null,
    squadSubmission: null,

    canManageSquadTask(job) {
      if (!job) return false;
      if (job.can_manage === true) return true;
      if (!this.currentUser) return true;
      if (this.currentUser.role === "admin" || this.currentUser.is_admin) return true;
      if (job.owner && this.currentUser.username === job.owner) return true;
      return false;
    },

    formatTaskDuration(job) {
      if (!job) return { text: "-", rawText: "-", isRunning: false, ms: 0 };
      const root = job.issues && job.issues[0];
      const status = job.status || root?.status || "";
      const isRunning = ["in_progress", "running"].includes(status);

      let durationMs = 0;
      if (typeof job.duration_ms === "number" && job.duration_ms > 0) {
        durationMs = job.duration_ms;
      }

      const createdTime = job.created_at ? new Date(job.created_at).getTime() : 0;
      const updatedTime = job.updated_at ? new Date(job.updated_at).getTime() : 0;

      if (isRunning && createdTime > 0) {
        const elapsed = Date.now() - createdTime;
        durationMs = elapsed > 0 ? elapsed : 1;
      } else if (!durationMs && createdTime > 0 && updatedTime >= createdTime) {
        durationMs = updatedTime - createdTime;
      }

      if (durationMs <= 0) {
        return { text: "-", rawText: "-", isRunning, ms: 0 };
      }

      const secTotal = Math.floor(durationMs / 1000);
      let formatted = "";
      if (secTotal < 1) {
        formatted = "< 1秒";
      } else if (secTotal < 60) {
        formatted = `${secTotal}秒`;
      } else if (secTotal < 3600) {
        const min = Math.floor(secTotal / 60);
        const sec = secTotal % 60;
        formatted = sec > 0 ? `${min}分${sec}秒` : `${min}分钟`;
      } else {
        const hr = Math.floor(secTotal / 3600);
        const min = Math.floor((secTotal % 3600) / 60);
        formatted = min > 0 ? `${hr}小时${min}分` : `${hr}小时`;
      }

      return {
        text: isRunning ? `${formatted} (执行中)` : formatted,
        rawText: formatted,
        isRunning,
        ms: durationMs
      };
    },

    async manageSquadTask(job, action) {
      if (!this.canManageSquadTask(job)) return;
      const label = action === "delete" ? "删除" : "停止";
      const isDelete = action === "delete";
      const ok = typeof this.confirmModal === "function"
        ? await this.confirmModal({
            title: `${label}协同任务`,
            message: `确认${label}任务“${this.escapeHtml ? this.escapeHtml(job.title || job.id) : (job.title || job.id)}”？`,
            desc: isDelete ? "删除后无法恢复，关联的报告与执行记录将被清理。" : "停止后正在运行的智能体任务将中断并保留当前阶段状态。",
            type: isDelete ? "danger" : "warning",
            confirmText: `确认${label}`
          })
        : (typeof confirm === "function" ? confirm(`确认${label}任务“${job.title || job.id}”？${action === "delete" ? "删除后无法恢复。" : ""}`) : true);
      if (!ok) return;
      try {
        await this.multiAgentRequest(`jobs/${encodeURIComponent(job.id)}${action === "delete" ? "" : "/cancel"}`, action === "delete" ? "DELETE" : "POST");
        if (typeof this.showNotification === "function") {
          this.showNotification(`任务已${label}`, "success");
        }
        await this.loadSquadTasks();
      } catch (error) {
        const msg = el("ma-squad-task-message");
        if (msg) msg.textContent = label + "失败：" + error.message;
        else if (typeof this.showNotification === "function") {
          this.showNotification(label + "失败：" + error.message, "danger");
        }
      }
    },

    // 兼容层别名：保留对历史全局调用的兼容转发
    async loadGlobalSquadTasks() {
      return this.loadSquadTasks();
    },

    renderGlobalSquadTasks(keepPage = false) {
      return this.filterSquadTasksTable(keepPage);
    },

    changeGlobalSquadPage(delta) {
      return this.changeSquadTasksPage(delta);
    },

    manageGlobalSquadTask(job, action) {
      return this.manageSquadTask(job, action);
    },

    renderSquadAcceptance(job) {
      const contract = job?.kind === "squad" ? job.acceptance : null;
      const card = el("ma-acceptance-card");
      if (card) card.hidden = !contract;

      const quickBtn = el("btn-quick-acceptance");
      const quickText = el("ma-quick-acceptance-text");
      if (quickBtn && quickText) {
        if (contract) {
          quickBtn.style.display = "inline-flex";
          const qTotal = (contract.criteria || []).length;
          const qPassed = (contract.checks || []).filter(item => item.status === "passed").length;
          quickText.textContent = qTotal > 0 ? `${qPassed}/${qTotal} 通过` : "待生成";
          if (contract.status === "passed") {
            quickBtn.style.color = "#10b981";
            quickBtn.style.borderColor = "rgba(16, 185, 129, 0.4)";
          } else if (contract.status === "failed") {
            quickBtn.style.color = "#ef4444";
            quickBtn.style.borderColor = "rgba(239, 68, 68, 0.4)";
          } else {
            quickBtn.style.color = "";
            quickBtn.style.borderColor = "";
          }
        } else {
          quickBtn.style.display = "none";
        }
      }

      this.renderDetailSquadAcceptance(job);
      if (!contract) return;

      const total = (contract.criteria || []).length;
      const passed = (contract.checks || []).filter(item => item.status === "passed").length;
      const failed = (contract.checks || []).filter(item => item.status === "failed").length;

      const labels = { planning: "正在生成标准", pending: "待验收", failed: "存在未通过项", passed: "验收通过" };
      const statusEl = el("ma-acceptance-status");
      if (statusEl) {
        statusEl.textContent = labels[contract.status] || contract.status;
        if (contract.status === "passed") {
          statusEl.style.background = "rgba(16, 185, 129, 0.15)";
          statusEl.style.color = "#059669";
        } else if (contract.status === "failed") {
          statusEl.style.background = "rgba(239, 68, 68, 0.15)";
          statusEl.style.color = "#dc2626";
        } else {
          statusEl.style.background = "rgba(245, 158, 11, 0.15)";
          statusEl.style.color = "#d97706";
        }
      }

      const statsEl = el("ma-acceptance-summary-stats");
      if (statsEl) {
        if (total > 0) {
          statsEl.textContent = `${passed}/${total} 项准则通过${failed > 0 ? ` (${failed} 项未通过)` : ""}`;
        } else {
          statsEl.textContent = "待队长生成准则";
        }
      }

      const isExpanded = Boolean(this.squadAcceptanceExpanded);
      const body = el("ma-acceptance-body");
      if (body) body.style.display = isExpanded ? "block" : "none";
      const icon = el("ma-acceptance-toggle-icon");
      if (icon) icon.textContent = isExpanded ? "▾" : "▸";
      const toggleBtn = el("btn-toggle-acceptance");
      if (toggleBtn) toggleBtn.textContent = isExpanded ? "收起" : "展开详情";

      const list = el("ma-acceptance-items");
      if (list) {
        list.replaceChildren();
        if (!total) {
          list.append(text("p", "队长首次执行将自动生成验收清单，无需额外配置。"));
        } else {
          (contract.criteria || []).forEach(criterion => {
            const check = (contract.checks || []).find(item => item.criterion_id === criterion.id);
            const status = check?.status === "passed" ? "✅ 通过" : check?.status === "failed" ? "❌ 未通过" : "⏳ 待确认";
            const itemCard = document.createElement("div");
            itemCard.className = "card card-body";
            itemCard.style.cssText = "margin-bottom: 8px; padding: 10px 12px; background: rgba(255, 255, 255, 0.03); border: 1px solid var(--border-color); border-radius: 6px;";
            itemCard.append(
              text("strong", `${criterion.id} · ${criterion.description} · ${status}`),
              text("p", "验证方法：" + criterion.verification)
            );
            if (check) itemCard.append(text("p", "验收结论：" + check.reason));
            (check?.evidence_issue_ids || []).forEach(id => itemCard.append(button("查看验收依据", () => {
              this.multiAgentDetailID = id;
              this.multiAgentUserTabSelected = true;
              this.switchMultiAgentInspectorTab("findings", true);
              const ins = el("ma-inspector-panel");
              if (ins) ins.scrollIntoView({ block: "start", behavior: "smooth" });
            })));
            list.append(itemCard);
          });
        }
      }
    },

    toggleSquadAcceptanceCard(force) {
      if (typeof force === "boolean") {
        this.squadAcceptanceExpanded = force;
      } else {
        this.squadAcceptanceExpanded = !this.squadAcceptanceExpanded;
      }
      const isExpanded = this.squadAcceptanceExpanded;
      const body = el("ma-acceptance-body");
      if (body) body.style.display = isExpanded ? "block" : "none";
      const icon = el("ma-acceptance-toggle-icon");
      if (icon) icon.textContent = isExpanded ? "▾" : "▸";
      const toggleBtn = el("btn-toggle-acceptance");
      if (toggleBtn) toggleBtn.textContent = isExpanded ? "收起" : "展开详情";
    },

    scrollToSquadAcceptance() {
      this.toggleSquadAcceptanceCard(true);
      const card = el("ma-acceptance-card");
      if (card) {
        card.hidden = false;
        card.scrollIntoView({ behavior: "smooth", block: "start" });
      }
    },

    renderDetailSquadAcceptance(job) {
      const card = el("ma-squad-detail-acceptance-card");
      if (!card) return;
      const contract = job?.kind === "squad" ? job.acceptance : null;
      if (!contract) {
        card.hidden = true;
        return;
      }
      card.hidden = false;
      const total = (contract.criteria || []).length;
      const passed = (contract.checks || []).filter(item => item.status === "passed").length;
      const failed = (contract.checks || []).filter(item => item.status === "failed").length;

      const labels = { planning: "正在生成标准", pending: "待验收", failed: "存在未通过项", passed: "验收通过" };
      const statusEl = el("ma-detail-acceptance-status");
      if (statusEl) {
        statusEl.textContent = labels[contract.status] || contract.status;
        if (contract.status === "passed") {
          statusEl.style.background = "rgba(16, 185, 129, 0.15)";
          statusEl.style.color = "#059669";
        } else if (contract.status === "failed") {
          statusEl.style.background = "rgba(239, 68, 68, 0.15)";
          statusEl.style.color = "#dc2626";
        } else {
          statusEl.style.background = "rgba(245, 158, 11, 0.15)";
          statusEl.style.color = "#d97706";
        }
      }

      const statsEl = el("ma-detail-acceptance-stats");
      if (statsEl) {
        if (total > 0) {
          statsEl.textContent = `${passed}/${total} 项准则通过${failed > 0 ? ` (${failed} 项未通过)` : ""}`;
        } else {
          statsEl.textContent = "待队长生成准则";
        }
      }

      const list = el("ma-detail-acceptance-items");
      if (list) {
        list.replaceChildren();
        if (!total) {
          list.append(text("p", "队长首次执行将自动生成验收清单。"));
        } else {
          (contract.criteria || []).forEach(criterion => {
            const check = (contract.checks || []).find(item => item.criterion_id === criterion.id);
            const status = check?.status === "passed" ? "✅ 通过" : check?.status === "failed" ? "❌ 未通过" : "⏳ 待确认";
            const itemCard = document.createElement("div");
            itemCard.className = "card card-body";
            itemCard.style.cssText = "margin-bottom: 8px; padding: 10px 12px; background: rgba(255, 255, 255, 0.03); border: 1px solid var(--border-color); border-radius: 6px;";
            itemCard.append(
              text("strong", `${criterion.id} · ${criterion.description} · ${status}`),
              text("p", "验证方法：" + criterion.verification)
            );
            if (check) itemCard.append(text("p", "验收结论：" + check.reason));
            list.append(itemCard);
          });
        }
      }
    },

    toggleDetailSquadAcceptance() {
      const body = el("ma-detail-acceptance-body");
      const icon = el("icon-detail-acceptance-toggle");
      if (!body) return;
      const isHidden = body.style.display === "none";
      body.style.display = isHidden ? "block" : "none";
      if (icon) icon.textContent = isHidden ? "▾" : "▸";
    },

    setMultiAgentWorkbenchMode(isSquad) {
      this.squadWorkbench = Boolean(isSquad);
      this.renderSquadAcceptance(isSquad ? this.multiAgentJob : null);
      // 小队模式仅隐藏黑板卡片等专属组件，不隐藏规则报告、历史查询与新任务发起
      ["btn-quick-bb-hud", "ma-blackboard-card"].forEach(id => { if (el(id)) el(id).hidden = Boolean(isSquad); });
      if (el("diag-tab-btn-rules")) el("diag-tab-btn-rules").hidden = false;
      if (el("ma-history-button")) el("ma-history-button").hidden = false;
      if (el("btn-ma-toggle-new")) el("btn-ma-toggle-new").hidden = false;
      if (el("ma-return-squad-tasks")) el("ma-return-squad-tasks").hidden = !isSquad;
      el("diag-tab-btn-multi-agent").textContent = "🤖 Agent 协同工作台";
      el("ma-current-label").textContent = isSquad ? "当前任务:" : "当前诊断:";
      el("ma-dag-label").textContent = "⚡ 小队阶段因果依赖流 (DAG Topology Flow):";
      el("ma-guidance-title").textContent = isSquad ? "💬 小队讨论与补充说明" : "🧑‍💻 专家在线协同指导（非阻塞 HITL）";
      el("ma-guidance-description").textContent = isSquad ? "讨论会记录到协同对话；运行中的任务会在后续执行中读取。对已结束任务发表评论不会重新执行。" : "运维专家可随时注入现场排查线索或指导建议，系统无缝合并至后续 Agent 思维上下文，不阻塞任务进行。";
      el("ma-guidance-submit").textContent = isSquad ? "发送讨论" : "注入指导";
      el("ma-guidance-input").placeholder = isSquad ? "输入讨论或补充说明" : "输入排查线索或指导建议";
      el("ma-guidance-list").hidden = Boolean(isSquad);
      el("ma-squad-resume-workbench").hidden = !isSquad || !["blocked", "failed"].includes(this.multiAgentJob?.issues?.[0]?.status);
      el("ma-squad-resume-workbench").textContent = this.multiAgentJob?.issues?.[0]?.status === "failed" ? "🔄 重试失败的小队任务" : "用补充说明恢复小队任务";
      const evBtn = document.querySelector('.ma-inspector-tab-btn[data-tab="evidence"]');
      if (evBtn) evBtn.hidden = Boolean(isSquad);
      const findings = document.querySelector('.ma-inspector-tab-btn[data-tab="findings"]');
      if (findings) findings.textContent = isSquad ? "📋 阶段诊断报告与记忆" : "🧠 结论与推演";
      if (isSquad && this.multiAgentJob?.kind === "squad") el("diag-modal-title").textContent = `🤖 小队协作工作台 · ${this.multiAgentJob.squad?.name || "专家小队"}`;
    },

    async openSquadWorkbench(id, preferredMode) {
      clearTimeout(this.squadTaskTimer); clearTimeout(this.multiAgentTimer);
      this.squadTaskID = id;
      this.currentDiagnosisArchiveID = null;
      this.multiAgentJob = null; this.multiAgentFilterAgentID = null; this.multiAgentDetailID = null; this.multiAgentSelectedRunID = null; this.multiAgentUserSelectedRun = false;
      this.multiAgentInspectorTab = "findings"; this.multiAgentUserTabSelected = false;
      this.multiAgentPreferredView = preferredMode || null;
      if (preferredMode === 'report') {
        this.multiAgentWorkbenchView = 'report';
      } else if (preferredMode === 'board') {
        this.multiAgentWorkbenchView = 'board';
      } else if (preferredMode === 'console') {
        this.multiAgentWorkbenchView = 'console';
      }
      const select = el("ma-job-select"); const option = text("option", id); option.value = id; select.replaceChildren(option); select.value = id;
      el("ma-view").value = "board";
      this.setMultiAgentWorkbenchMode(true);
      this.openModal("modal-diagnosis");
      if (preferredMode === 'report') {
        const modal = el("modal-diagnosis");
        if (modal) modal.classList.add("maximized");
        const icon = el("icon-diag-maximize");
        if (icon) icon.textContent = "🗗";
      }
      this.switchDiagnosisTab("multi-agent");
      if (typeof this.switchWorkbenchSubTab === "function") {
        this.switchWorkbenchSubTab("active");
      }
      await this.selectMultiAgentJob(id);
    },

    async returnToSquadTasks() {
      this.closeMultiAgentCenter(); this.closeModal("modal-diagnosis");
      this.switchTab("squad-tasks");
    },

    async refreshMultiAgentWorkbench() {
      if (this.multiAgentJob?.kind === "squad") await this.selectMultiAgentJob(this.multiAgentJob.id);
      else await this.refreshCurrentArchiveDiagnoses();
    },

    captureSquadDiscussionDraft() {
      const input = el("ma-squad-discussion-input");
      if (input?.dataset.draftKey) {
        this.squadDiscussionDrafts ||= {};
        this.squadDiscussionDrafts[input.dataset.draftKey] = input.value;
      }
      this.squadComposerFocus = input && document.activeElement === input ? { key: input.dataset.draftKey, start: input.selectionStart, end: input.selectionEnd } : null;
    },

    openSquadDiscussion(issueID, contextText = "") {
      const job = this.multiAgentJob;
      if (job?.kind !== "squad" || !Array.isArray(job.issues) || !job.issues.some(issue => issue.id === issueID)) return;
      this.captureSquadDiscussionDraft();
      this.multiAgentDetailID = issueID;
      this.multiAgentSelectedRunID = null;
      this.multiAgentUserSelectedRun = false;
      this.switchMultiAgentInspectorTab("thread", true);
      const input = el("ma-squad-discussion-input");
      if (!input) return;
      if (contextText && !input.value.startsWith(contextText)) {
        input.value = contextText + input.value;
        this.squadDiscussionDrafts[input.dataset.draftKey] = input.value;
      }
      input.scrollIntoView({ behavior: "smooth", block: "center" });
      input.focus();
      input.setSelectionRange(input.value.length, input.value.length);
    },

    renderSquadDiscussion(detail, job, issue, messages) {
      const stream = document.createElement("div"); stream.className = "ma-thread-stream";
      if (!messages.length) stream.append(text("p", "暂无讨论。队长分派、成员交付与补充消息会记录在这里。"));
      messages.forEach(msg => {
        const bubble = document.createElement("div"); bubble.className = "ma-thread-bubble " + (msg.kind === "dispatch" ? "request" : "reply");
        const header = document.createElement("div"); header.className = "ma-thread-top";
        const agent = job.config.agents.find(item => item.id === msg.agent_id);
        header.append(text("strong", msg.author ? `👤 ${msg.author}` : (agent?.name || msg.agent_id || "平台")));
        header.append(text("span", `${msg.kind === "dispatch" ? "任务分派" : msg.kind === "result" ? "阶段交付" : "讨论"} · ${new Date(msg.at).toLocaleString()}`));
        const body = text("div", msg.body); body.className = "ma-thread-body"; bubble.append(header, body);
        if (msg.thread_id && msg.thread_id !== issue.id && Array.isArray(job.issues) && job.issues.some(item => item.id === msg.thread_id)) bubble.append(button("查看相关阶段", () => { this.multiAgentDetailID = msg.thread_id; this.multiAgentUserTabSelected = true; this.renderMultiAgentDetail(true); }));
        stream.append(bubble);
      });
      detail.append(stream);
      const label = text("label", "补充讨论"); label.className = "ma-field";
      const input = document.createElement("textarea"); input.id = "ma-squad-discussion-input"; input.className = "form-control"; input.rows = 3; input.maxLength = 4000; input.placeholder = "输入本任务或阶段的讨论、问题与补充说明";
      const key = job.id + ":" + issue.id; this.squadDiscussionDrafts ||= {};
      input.dataset.draftKey = key; input.value = this.squadDiscussionDrafts[key] || "";
      input.oninput = () => { this.squadDiscussionDrafts[key] = input.value; };
      label.append(input); detail.append(label);
      if (this.squadComposerFocus?.key === key) { input.focus(); input.setSelectionRange(this.squadComposerFocus.start, this.squadComposerFocus.end); }
      const send = button("发送讨论", async () => {
        if (!input.value.trim()) return;
        send.disabled = true;
        try {
          await this.multiAgentRequest(`jobs/${encodeURIComponent(job.id)}/human-guidance`, "POST", { issue_id: issue.id, content: input.value.trim() });
          delete this.squadDiscussionDrafts[key]; input.value = "";
          await this.selectMultiAgentJob(job.id);
        } catch (error) { this.showNotification(error.message, "danger"); }
        finally { send.disabled = false; }
      });
      detail.append(send);
    },

    async resumeSquadFromWorkbench() {
      const job = this.multiAgentJob; const input = el("ma-guidance-input");
      if (job?.kind !== "squad") return;
      try {
        await this.multiAgentRequest(`squad-tasks/${encodeURIComponent(job.id)}/retry`, "POST", { guidance: input.value.trim() });
        input.value = ""; await this.selectMultiAgentJob(job.id);
      } catch (error) { this.showNotification(error.message, "danger"); }
    },

    async loadSquadTasksTab() {
      if (typeof this.renderAgentSquads === "function") {
        this.renderAgentSquads();
      }
      if (!this.multiAgentConfig && typeof this.ensureMultiAgentConfig === "function") {
        this.ensureMultiAgentConfig().then(() => {
          if (typeof this.renderAgentSquads === "function") this.renderAgentSquads();
        }).catch(() => {});
      }
      if (typeof this.loadSquadTasks === "function") {
        this.loadSquadTasks();
      }
      if (typeof this.populateSquadTaskArchives === "function") {
        this.populateSquadTaskArchives();
      }
    },

    renderAgentSquads() {
      const cfg = this.multiAgentConfig;
      const list = el("ma-squad-list");
      if (list) list.replaceChildren();
      const squads = cfg?.squads || [];
      const agentName = id => (cfg?.agents || []).find(agent => agent.id === id)?.name || id;

      if (el("ma-kpi-squads-count")) el("ma-kpi-squads-count").textContent = String(squads.length);
      if (el("ma-squad-count-badge")) el("ma-squad-count-badge").textContent = `${squads.length} 支小队`;

      if (!this.multiAgentConfig && typeof this.ensureMultiAgentConfig === "function") {
        this.ensureMultiAgentConfig().then(() => {
          this.renderAgentSquads();
        }).catch(() => {});
      }

      if (!squads.length && list) {
        const empty = document.createElement("div");
        empty.style.gridColumn = "1 / -1";
        empty.style.textAlign = "center";
        empty.style.padding = "36px 16px";
        empty.style.color = "var(--text-muted)";
        empty.textContent = "尚未创建自定义小队。先配置 Agent 专家，再点击右上角“＋ 创建小队”组建协同战队。";
        list.append(empty);
      } else if (list) {
        squads.forEach(squad => {
          const card = document.createElement("div");
          card.className = "ma-squad-card";
          const isDiag = squad.workflow_type === "diagnostic";

          const header = document.createElement("div");
          header.className = "ma-squad-card-header";

          const title = document.createElement("div");
          title.className = "ma-squad-card-title";
          title.textContent = "👥 " + squad.name;
          header.append(title);

          const badge = document.createElement("span");
          badge.className = "badge";
          if (isDiag) {
            badge.style.background = "rgba(14, 165, 233, 0.15)";
            badge.style.color = "#0284c7";
            badge.textContent = "📋 诊断流程";
          } else {
            badge.style.background = "rgba(99, 102, 241, 0.15)";
            badge.style.color = "#818cf8";
            badge.textContent = "👥 通用协作";
          }
          header.append(badge);
          card.append(header);

          const desc = document.createElement("div");
          desc.className = "ma-squad-card-desc";
          desc.textContent = squad.description || (isDiag ? "专业日志诊断小队，严格执行因果与权威物理证据门禁。" : "通用协作小队，支持多角色协同讨论与阶段分工交付。");
          card.append(desc);

          const meta = document.createElement("div");
          meta.className = "ma-squad-card-meta";
          const leaderLabel = document.createElement("span");
          leaderLabel.style.color = "var(--text-muted)";
          leaderLabel.textContent = "👤 队长 (接收者)：";
          const leaderName = document.createElement("strong");
          leaderName.style.color = "#38bdf8";
          leaderName.textContent = agentName(squad.leader_agent_id);
          meta.append(leaderLabel, leaderName);
          card.append(meta);

          const tagCloud = document.createElement("div");
          tagCloud.className = "ma-squad-tag-cloud";
          (squad.member_ids || []).forEach(mId => {
            const pill = document.createElement("span");
            pill.className = "ma-squad-member-pill";
            if (mId === squad.leader_agent_id) {
              pill.style.borderColor = "rgba(56, 189, 248, 0.4)";
              pill.style.background = "rgba(56, 189, 248, 0.1)";
              pill.textContent = "👑 " + agentName(mId);
            } else {
              pill.textContent = agentName(mId);
            }
            tagCloud.append(pill);
          });
          card.append(tagCloud);

          const footer = document.createElement("div");
          footer.className = "ma-squad-card-footer";

          const btnDispatch = button("🚀 派发任务", () => this.openCreateSquadTaskModal(squad.id));
          btnDispatch.className = "btn btn-primary btn-xs";
          btnDispatch.style.padding = "3px 10px";
          btnDispatch.style.fontSize = "11.5px";
          btnDispatch.style.background = "linear-gradient(135deg, #0ea5e9, #6366f1)";
          btnDispatch.style.border = "none";
          btnDispatch.style.color = "#fff";
          footer.append(btnDispatch);

          const canManageDiag = Boolean(this.currentUser?.role === "admin" || this.hasPermission?.("diagnosis:manage"));
          if (canManageDiag) {
            const btnEdit = button("✏️ 编辑", () => this.editAgentSquad(squad.id));
            btnEdit.className = "btn btn-secondary btn-xs";
            btnEdit.style.padding = "3px 8px";
            btnEdit.style.fontSize = "11.5px";
            footer.append(btnEdit);

            const btnRemove = button("🗑️ 移除", async () => {
              const ok = typeof this.confirmModal === "function"
                ? await this.confirmModal({
                    title: "移除专家小队",
                    message: `移除小队“${this.escapeHtml ? this.escapeHtml(squad.name) : squad.name}”？`,
                    desc: "已创建的历史诊断任务将保留原小队快照，移除后无法再选择该小队发起新任务。",
                    type: "danger",
                    confirmText: "确认移除"
                  })
                : (typeof confirm === "function" ? confirm(`移除小队“${squad.name}”？已创建的任务保留原小队快照。`) : true);
              if (!ok) return;
              cfg.squads = squads.filter(item => item.id !== squad.id);
              this.multiAgentConfigDirty = true;
              this.closeAgentSquadEditor();
              await this.publishMultiAgentConfig();
              this.renderAgentSquads();
            });
            btnRemove.className = "btn btn-secondary btn-xs";
            btnRemove.style.padding = "3px 8px";
            btnRemove.style.fontSize = "11.5px";
            footer.append(btnRemove);
          }

          card.append(footer);
          list.append(card);
        });
      }

      const select = el("ma-squad-task-squad");
      if (select) {
        const selected = select.value;
        select.replaceChildren();
        if (!squads.length) {
          const option = text("option", "请先创建并保存小队");
          option.value = "";
          select.append(option);
        }
        squads.forEach(squad => {
          const typeLabel = squad.workflow_type === "diagnostic" ? "📋 诊断" : "👥 通用";
          const option = text("option", `[${typeLabel}] ${squad.name} · 默认接收：${agentName(squad.leader_agent_id)}`);
          option.value = squad.id;
          select.append(option);
        });
        if (squads.some(squad => squad.id === selected)) select.value = selected;
      }
    },

    async openCreateSquadTaskModal(squadId = "") {
      if (!this.multiAgentConfig && typeof this.ensureMultiAgentConfig === "function") {
        try {
          await this.ensureMultiAgentConfig();
          this.renderAgentSquads();
        } catch (_) {}
      }
      this.populateSquadTaskArchives();
      const select = el("ma-squad-task-squad");
      if (select && squadId) {
        select.value = squadId;
      }
      const msg = el("ma-squad-task-message");
      if (msg) msg.textContent = "";
      const startEl = el("ma-squad-task-window-start");
      const endEl = el("ma-squad-task-window-end");
      if (startEl) startEl.value = "";
      if (endEl) endEl.value = "";
      const adv = el("ma-squad-task-time-advanced");
      if (adv) adv.open = false;
      this.inferredSquadTimeWindow = null;
      this.onSquadTaskInput();
      this.openModal("modal-create-squad-task");
      setTimeout(() => {
        const titleInput = el("ma-squad-task-title");
        if (titleInput) titleInput.focus();
      }, 100);
    },

    closeCreateSquadTaskModal() {
      this.closeModal("modal-create-squad-task");
    },

    async editAgentSquad(id) {
      if (!this.multiAgentConfig && typeof this.ensureMultiAgentConfig === "function") {
        try {
          await this.ensureMultiAgentConfig();
        } catch (_) {}
      }
      const cfg = this.multiAgentConfig || { squads: [], agents: [] };
      cfg.squads ||= [];
      cfg.agents ||= [];
      const squad = (cfg.squads || []).find(item => item.id === id);
      this.squadEditingID = squad?.id || null;
      this.openModal("modal-squad-editor");
      const editor = el("ma-squad-editor");
      if (editor) editor.hidden = false;
      const titleEl = el("ma-squad-editor-title");
      if (titleEl) titleEl.textContent = squad ? `编辑专家小队：${squad.name}` : "创建专家小队";
      if (el("ma-squad-name")) el("ma-squad-name").value = squad?.name || "";
      if (el("ma-squad-description")) el("ma-squad-description").value = squad?.description || "";
      if (el("ma-squad-workflow-type")) el("ma-squad-workflow-type").value = squad?.workflow_type || "generic";
      if (el("ma-squad-instructions")) el("ma-squad-instructions").value = squad?.instructions || "";
      if (el("ma-squad-editor-message")) el("ma-squad-editor-message").textContent = "";

      const leader = el("ma-squad-leader");
      if (leader) {
        leader.replaceChildren();
        const agents = cfg.agents || [];
        agents.forEach(agent => {
          const label = `${agent.name || agent.id} (${agent.id})`;
          const option = text("option", label);
          option.value = agent.id;
          leader.append(option);
        });
        if (squad && squad.leader_agent_id) {
          leader.value = squad.leader_agent_id;
        } else if (agents.length > 0) {
          leader.value = agents[0].id;
        }
        this.renderSquadMemberCheckboxes(squad?.member_ids || [], leader.value);
      }
      setTimeout(() => {
        const nameInput = el("ma-squad-name");
        if (nameInput) nameInput.focus();
      }, 50);
    },

    onSquadLeaderChange() {
      const leader = el("ma-squad-leader")?.value;
      const picker = el("ma-squad-member-picker");
      const selected = picker ? Array.from(picker.selectedOptions).map(o => o.value) : [];
      if (leader && !selected.includes(leader)) selected.push(leader);
      this.renderSquadMemberCheckboxes(selected, leader);
    },

    renderSquadMemberCheckboxes(selectedIds, leaderId) {
      const cfg = this.multiAgentConfig;
      const picker = el("ma-squad-member-picker");
      const container = el("ma-squad-members-checkboxes");
      if (picker) picker.replaceChildren();
      if (container) container.replaceChildren();

      const selectedSet = new Set(selectedIds || []);
      if (leaderId) selectedSet.add(leaderId);

      cfg.agents.forEach(agent => {
        const isSelected = selectedSet.has(agent.id);
        const isLeader = agent.id === leaderId;

        if (picker) {
          const opt = text("option", `${agent.name || agent.id} (${agent.id})`);
          opt.value = agent.id;
          opt.selected = isSelected;
          picker.append(opt);
        }

        if (container) {
          const card = document.createElement("label");
          card.className = `ma-checkbox-card ${isSelected ? "checked" : ""}`;
          card.htmlFor = `ma-cb-squad-member-${agent.id}`;

          const cb = document.createElement("input");
          cb.type = "checkbox";
          cb.id = `ma-cb-squad-member-${agent.id}`;
          cb.value = agent.id;
          cb.checked = isSelected;

          const labelSpan = text("span", agent.name || agent.id);
          labelSpan.className = "ma-cb-label";

          const badgeSpan = text("span", isLeader ? "👑 队长" : agent.id);
          badgeSpan.className = "ma-cb-badge";
          if (isLeader) {
            badgeSpan.style.background = "rgba(245, 158, 11, 0.2)";
            badgeSpan.style.color = "#f59e0b";
          }

          cb.onchange = () => {
            if (isLeader && !cb.checked) {
              cb.checked = true;
              return;
            }
            if (cb.checked) card.classList.add("checked");
            else card.classList.remove("checked");
            if (picker) {
              const opt = Array.from(picker.options).find(o => o.value === agent.id);
              if (opt) opt.selected = cb.checked;
            }
          };

          card.append(cb, labelSpan, badgeSpan);
          container.append(card);
        }
      });
    },

    closeAgentSquadEditor() {
      this.closeModal("modal-squad-editor");
      const editor = el("ma-squad-editor");
      if (editor) editor.hidden = true;
      this.squadEditingID = null;
    },

    async saveAgentSquad() {
      if (!this.multiAgentConfig && typeof this.ensureMultiAgentConfig === "function") {
        try {
          await this.ensureMultiAgentConfig();
        } catch (_) {}
      }
      const cfg = this.multiAgentConfig;
      if (!cfg) return;
      cfg.squads ||= [];
      cfg.agents ||= [];
      const leader = el("ma-squad-leader")?.value;
      const name = el("ma-squad-name")?.value?.trim() || "";
      const workflowType = el("ma-squad-workflow-type")?.value || "generic";
      if (!name || !leader) { el("ma-squad-editor-message").textContent = "请填写小队名称，并选择默认接收任务的智能体。"; return; }
      const ids = Array.from(el("ma-squad-member-picker").selectedOptions).map(option => option.value);
      if (!ids.includes(leader)) ids.push(leader);
      const squad = { id: this.squadEditingID || `squad-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`, name, description: el("ma-squad-description").value.trim(), workflow_type: workflowType, instructions: el("ma-squad-instructions").value, member_ids: ids, leader_agent_id: leader };
      cfg.squads ||= []; const index = cfg.squads.findIndex(item => item.id === squad.id);
      if (index >= 0) cfg.squads[index] = squad; else cfg.squads.push(squad);
      this.squadEditingID = squad.id;
      this.multiAgentConfigDirty = true;
      await this.publishMultiAgentConfig();
      if (!this.multiAgentConfigDirty) this.closeAgentSquadEditor();
      else el("ma-squad-editor-message").textContent = "小队尚未保存，请处理下方配置错误。";
      this.renderAgentSquads();
    },

    async populateSquadTaskArchives() {
      const select = el("ma-squad-task-archive");
      if (!select) return;
      const owner = this.currentUser?.username;
      const sequence = (this.squadArchiveLoadSequence || 0) + 1;
      this.squadArchiveLoadSequence = sequence;
      try {
        const response = await this.api("/api/archives", "GET");
        if (!response.ok) throw new Error("无法加载日志归档");
        const data = await response.json();
        if (this.squadArchiveLoadSequence !== sequence || this.currentUser?.username !== owner) return;
        const selected = select.value;
        const archives = (Array.isArray(data) ? data : data.list || data.archives || []).filter(archive => archive.status === "ready");
        const empty = text("option", "不关联归档（通用任务，不下载日志）"); empty.value = "";
        select.replaceChildren(empty);
        archives.forEach(archive => {
          const tagDesc = (Array.isArray(archive.tags) && archive.tags.length > 0) ? `🏷️ [${archive.tags.join(", ")}] ` : "";
          const option = text("option", `${tagDesc}${archive.filename || archive.id} (${archive.id})`);
          option.value = archive.id; select.append(option);
        });
        // Do not silently downgrade a selected archive task to a generic task.
        if (selected && !archives.some(archive => archive.id === selected)) {
          const missing = text("option", `此前选择的归档已不可用：${selected}，请重新选择`); missing.value = selected; select.append(missing);
        }
        select.value = selected || "";
      } catch (error) {
        if (this.squadArchiveLoadSequence === sequence && this.currentUser?.username === owner) el("ma-squad-task-message").textContent = `${error.message}，请刷新归档列表后重试；现有选择已保留。`;
      }
    },

    async createSquadTask() {
      const message = el("ma-squad-task-message");
      if (this.multiAgentConfigDirty) { message.textContent = "请先同步小队和智能体配置。"; return; }
      const winStart = el("ma-squad-task-window-start")?.value?.trim() || "";
      const winEnd = el("ma-squad-task-window-end")?.value?.trim() || "";
      const body = {
        squad_id: el("ma-squad-task-squad").value,
        archive_id: el("ma-squad-task-archive").value,
        title: el("ma-squad-task-title").value.trim(),
        description: el("ma-squad-task-description").value.trim(),
        window_start: winStart,
        window_end: winEnd,
        enable_logkb_pre_triage: Boolean(el("ma-squad-task-logkb-pretriage")?.checked)
      };
      if (!body.squad_id || !body.title) { message.textContent = "请选择小队并填写任务标题。"; return; }
      const squad = (this.multiAgentConfig?.squads || []).find(s => s.id === body.squad_id);
      if (squad && squad.workflow_type === "diagnostic" && !body.archive_id) {
        message.textContent = "专业日志诊断流程小队必须关联具体的日志归档，以便抓取物理证据。";
        return;
      }
      const payload = JSON.stringify(body);
      if (this.squadSubmission?.payload !== payload) this.squadSubmission = { payload, key: `squad-${Date.now()}-${Math.random().toString(36).slice(2)}` };
      el("ma-squad-task-submit").disabled = true;
      try {
        const job = await this.multiAgentRequest("squad-tasks", "POST", body, { headers: { "Idempotency-Key": this.squadSubmission.key } });
        this.squadTaskID = job.id; this.squadSubmission = null;
        message.textContent = "任务已交给默认接收者，由其决定后续分派。";
        el("ma-squad-task-title").value = ""; el("ma-squad-task-description").value = "";
        this.closeModal("modal-create-squad-task");
        if (typeof this.showNotification === "function") {
          this.showNotification("小队协同任务已创建并分派给队长", "success");
        }
        await this.loadSquadTasks();
        await this.openSquadWorkbench(job.id);
      } catch (error) { message.textContent = error.message; }
      finally { el("ma-squad-task-submit").disabled = false; }
    },

    async loadSquadTasks() {
      clearTimeout(this.squadTaskTimer);
      const isVisible = () => {
        const pane = el("pane-squad-tasks");
        if (pane && pane.style.display !== "none" && !pane.hidden) return true;
        const panel = el("ma-panel-squads");
        return Boolean(panel && !panel.hidden && panel.style.display !== "none");
      };
      if (!this.currentUser || !isVisible()) return;
      const owner = this.currentUser.username;
      const sequence = (this.squadLoadSequence || 0) + 1; this.squadLoadSequence = sequence;
      try {
        const jobs = await this.multiAgentRequest("squad-tasks");
        if (!this.currentUser || this.currentUser.username !== owner || this.squadLoadSequence !== sequence || !isVisible()) return;
        this.allSquadJobs = jobs || [];

        const running = (this.allSquadJobs || []).filter(j => j.status === "in_progress").length;
        const done = (this.allSquadJobs || []).filter(j => j.status === "done").length;
        if (el("ma-kpi-tasks-running")) el("ma-kpi-tasks-running").textContent = String(running);
        if (el("ma-kpi-tasks-done")) el("ma-kpi-tasks-done").textContent = String(done);
        if (el("ma-squad-tasks-badge")) el("ma-squad-tasks-badge").textContent = `${this.allSquadJobs.length} 条任务`;

        this.filterSquadTasksTable();

        if (this.squadTaskID) {
          const job = await this.multiAgentRequest(`jobs/${encodeURIComponent(this.squadTaskID)}`);
          if (!this.currentUser || this.currentUser.username !== owner || this.squadLoadSequence !== sequence || !isVisible()) return;
          this.squadTaskJob = job; this.renderSquadTask(job);
        }
        el("ma-squad-task-message").textContent = "";
        if (jobs.some(job => job.status === "in_progress")) {
          this.squadTaskTimer = setTimeout(() => this.loadSquadTasks(), 2000);
        } else if (isVisible()) {
          this.squadTaskTimer = setTimeout(() => this.loadSquadTasks(), 5000);
        }
      } catch (error) { el("ma-squad-task-message").textContent = error.message; }
    },

    filterSquadTasksTable(keepPage = false) {
      const searchEl = el("ma-squad-tasks-search");
      const statusEl = el("ma-squad-tasks-filter-status");
      const query = (searchEl?.value || "").trim().toLowerCase();
      const statusFilter = statusEl?.value || "all";

      const allJobs = this.allSquadJobs || [];
      const filtered = allJobs.filter(job => {
        if (statusFilter !== "all" && job.status !== statusFilter) return false;
        if (query) {
          const tagStr = Array.isArray(job.archive_tags) ? job.archive_tags.join(" ") : (job.archive_tag || "");
          const target = [job.id, job.title, job.description, job.squad?.name, job.archive_id, job.archive_name, tagStr, job.owner].join(" ").toLowerCase();
          if (!target.includes(query)) return false;
        }
        return true;
      });

      this._filteredSquadJobs = filtered;
      const pageSize = this.squadTasksPageSize || 25;
      const totalPages = Math.max(1, Math.ceil(filtered.length / pageSize));
      this.squadTasksPage = keepPage ? Math.max(0, Math.min(this.squadTasksPage || 0, totalPages - 1)) : 0;

      const pageJobs = filtered.slice(this.squadTasksPage * pageSize, (this.squadTasksPage + 1) * pageSize);

      const pageEl = el("ma-squad-tasks-page");
      if (pageEl) {
        pageEl.textContent = `第 ${this.squadTasksPage + 1} / ${totalPages} 页 · 筛选后 ${filtered.length} 个任务`;
      }
      const prevBtn = el("ma-squad-tasks-prev");
      if (prevBtn) prevBtn.disabled = this.squadTasksPage === 0;
      const nextBtn = el("ma-squad-tasks-next");
      if (nextBtn) nextBtn.disabled = this.squadTasksPage >= totalPages - 1;

      const paginationBar = el("ma-squad-tasks-pagination");
      if (paginationBar) {
        paginationBar.style.display = allJobs.length > 0 ? "flex" : "none";
      }

      this.renderSquadTasksTable(pageJobs);
    },

    changeSquadTasksPage(delta) {
      this.squadTasksPage = (this.squadTasksPage || 0) + delta;
      this.filterSquadTasksTable(true);
    },

    changeSquadTasksPageSize(size) {
      this.squadTasksPageSize = parseInt(size, 10) || 25;
      this.squadTasksPage = 0;
      this.filterSquadTasksTable(false);
    },

    renderSquadTasksTable(jobs) {
      const tbody = el("ma-squad-tasks");
      if (!tbody) return;
      tbody.replaceChildren();

      if (!jobs || !jobs.length) {
        const tr = document.createElement("tr");
        const td = document.createElement("td");
        td.colSpan = 8;
        td.style.textAlign = "center";
        td.style.padding = "28px 12px";
        td.style.color = "var(--text-muted)";
        td.textContent = (this.allSquadJobs && this.allSquadJobs.length > 0) ? "没有符合当前筛选条件的小队任务。" : "暂无小队协同任务。您可以点击右上角“🚀 ＋ 新建小队任务”发起协同。";
        tr.append(td);
        tbody.append(tr);
        return;
      }

      jobs.forEach(job => {
        const tr = document.createElement("tr");
        tr.style.borderBottom = "1px solid var(--border-color)";
        tr.style.cursor = "pointer";
        if (this.squadTaskID === job.id) {
          tr.style.background = "rgba(99, 102, 241, 0.08)";
        }
        tr.onclick = async (e) => {
          if (e.target.closest("button, a, select, input, .squad-dropdown-wrap, code")) return;
          this.squadTaskID = job.id;
          document.querySelectorAll("#ma-squad-tasks tr").forEach(r => r.style.background = "");
          tr.style.background = "rgba(99, 102, 241, 0.08)";
          await this.selectSquadTask(job.id);
          const detailEl = el("ma-squad-task-detail");
          if (detailEl) detailEl.scrollIntoView({ behavior: "smooth", block: "start" });
        };

        // 1. Task ID
        const tdId = document.createElement("td");
        tdId.style.padding = "8px 12px";
        tdId.style.verticalAlign = "middle";
        const code = document.createElement("code");
        code.style.fontSize = "11px";
        code.style.background = "rgba(255, 255, 255, 0.06)";
        code.style.padding = "2px 6px";
        code.style.borderRadius = "3px";
        code.style.cursor = "pointer";
        code.title = "点击复制完整 ID: " + job.id;
        code.textContent = job.id.length > 12 ? job.id.slice(0, 12) + "..." : job.id;
        code.onclick = () => {
          if (typeof navigator !== "undefined" && navigator.clipboard) {
            navigator.clipboard.writeText(job.id);
            if (typeof this.showNotification === "function") this.showNotification("任务 ID 已复制", "info");
          }
        };
        tdId.append(code);
        tr.append(tdId);

        // 2. Title & description & owner
        const tdTitle = document.createElement("td");
        tdTitle.style.padding = "8px 12px";
        tdTitle.style.verticalAlign = "middle";
        const titleLink = document.createElement("a");
        titleLink.href = "javascript:void(0)";
        titleLink.style.fontWeight = "600";
        titleLink.style.color = "var(--text-main)";
        titleLink.style.textDecoration = "none";
        titleLink.textContent = job.title || job.symptom || job.id;
        titleLink.onclick = () => this.openSquadWorkbench(job.id);
        tdTitle.append(titleLink);

        const metaRow = document.createElement("div");
        metaRow.style.display = "flex";
        metaRow.style.alignItems = "center";
        metaRow.style.gap = "6px";
        metaRow.style.marginTop = "2px";
        metaRow.style.flexWrap = "wrap";

        const ownerSpan = document.createElement("span");
        ownerSpan.className = "badge";
        ownerSpan.style.fontSize = "10.5px";
        ownerSpan.style.padding = "1px 5px";
        ownerSpan.style.background = "rgba(255, 255, 255, 0.05)";
        ownerSpan.style.color = "var(--text-muted)";
        ownerSpan.textContent = "👤 " + (job.owner || "未知");
        ownerSpan.title = "创建者: " + (job.owner || "未知");
        metaRow.append(ownerSpan);

        if (job.description) {
          const desc = document.createElement("div");
          desc.style.fontSize = "11px";
          desc.style.color = "var(--text-muted)";
          desc.style.maxWidth = "280px";
          desc.style.whiteSpace = "nowrap";
          desc.style.overflow = "hidden";
          desc.style.textOverflow = "ellipsis";
          desc.title = job.description;
          desc.textContent = job.description;
          metaRow.append(desc);
        }
        tdTitle.append(metaRow);
        tr.append(tdTitle);

        // 3. Squad
        const tdSquad = document.createElement("td");
        tdSquad.style.padding = "8px 12px";
        tdSquad.style.verticalAlign = "middle";
        const squadBadge = document.createElement("span");
        squadBadge.className = "badge";
        squadBadge.style.background = "rgba(99, 102, 241, 0.12)";
        squadBadge.style.color = "#818cf8";
        squadBadge.style.fontSize = "11px";
        squadBadge.textContent = "👥 " + (job.squad?.name || "未知小队");
        tdSquad.append(squadBadge);
        tr.append(tdSquad);

        // 4. Archive
        const tdArchive = document.createElement("td");
        tdArchive.style.padding = "8px 12px";
        tdArchive.style.verticalAlign = "middle";
        const meta = this.getArchiveDisplayMeta ? this.getArchiveDisplayMeta(job.archive_id, job) : { isGeneric: !job.archive_id, label: job.archive_id || "🌐 通用任务", primaryTag: "", title: job.archive_id || "通用任务" };
        const arcSpan = document.createElement("span");
        arcSpan.style.fontSize = meta.isGeneric ? "11px" : "11.5px";
        arcSpan.style.color = meta.isGeneric ? "var(--text-muted)" : (meta.primaryTag ? "#38bdf8" : "var(--text-secondary)");
        arcSpan.style.fontWeight = meta.primaryTag ? "500" : "normal";
        arcSpan.title = meta.title;
        const displayLabel = meta.label.length > 24 ? meta.label.slice(0, 24) + "..." : meta.label;
        arcSpan.textContent = displayLabel;
        tdArchive.append(arcSpan);
        tr.append(tdArchive);

        // 5. Status
        const tdStatus = document.createElement("td");
        tdStatus.style.padding = "8px 12px";
        tdStatus.style.verticalAlign = "middle";
        const statusSpan = document.createElement("span");
        statusSpan.className = "badge";
        statusSpan.style.fontSize = "11px";
        if (job.status === "in_progress") {
          statusSpan.style.background = "rgba(16, 185, 129, 0.15)";
          statusSpan.style.color = "#10b981";
          statusSpan.textContent = "🟢 进行中";
        } else if (job.status === "done") {
          statusSpan.style.background = "rgba(14, 165, 233, 0.15)";
          statusSpan.style.color = "#0284c7";
          statusSpan.textContent = "⚪ 已交付";
        } else if (job.status === "todo") {
          statusSpan.style.background = "rgba(168, 85, 247, 0.15)";
          statusSpan.style.color = "#c084fc";
          statusSpan.textContent = "⏳ 待执行";
        } else if (job.status === "failed") {
          statusSpan.style.background = "rgba(239, 68, 68, 0.15)";
          statusSpan.style.color = "#ef4444";
          statusSpan.textContent = "🔴 失败";
        } else if (job.status === "blocked") {
          statusSpan.style.background = "rgba(245, 158, 11, 0.15)";
          statusSpan.style.color = "#f59e0b";
          statusSpan.textContent = "⚠️ 阻塞";
        } else if (job.status === "cancelled") {
          statusSpan.style.background = "rgba(107, 114, 128, 0.15)";
          statusSpan.style.color = "#9ca3af";
          statusSpan.textContent = "⏹️ 已停止";
        } else {
          statusSpan.style.background = "rgba(156, 163, 175, 0.15)";
          statusSpan.style.color = "#9ca3af";
          statusSpan.textContent = states[job.status] || job.status;
        }
        tdStatus.append(statusSpan);
        tr.append(tdStatus);

        // 6. Execution Duration
        const tdDuration = document.createElement("td");
        tdDuration.style.padding = "8px 12px";
        tdDuration.style.verticalAlign = "middle";
        const dur = this.formatTaskDuration(job);
        const durSpan = document.createElement("span");
        durSpan.className = "badge";
        durSpan.style.fontSize = "11px";
        durSpan.style.display = "inline-flex";
        durSpan.style.alignItems = "center";
        durSpan.style.gap = "4px";

        if (dur.isRunning) {
          durSpan.style.background = "rgba(16, 185, 129, 0.12)";
          durSpan.style.color = "#10b981";
          durSpan.style.fontWeight = "500";
        } else if (dur.ms > 0) {
          durSpan.style.background = "rgba(255, 255, 255, 0.06)";
          durSpan.style.color = "var(--text-secondary)";
        } else {
          durSpan.style.background = "transparent";
          durSpan.style.color = "var(--text-muted)";
        }
        durSpan.textContent = dur.text !== "-" ? `⏱️ ${dur.text}` : "-";
        if (dur.ms > 0 && job.created_at) {
          const cTime = new Date(job.created_at).toLocaleString();
          const uTime = job.updated_at ? new Date(job.updated_at).toLocaleString() : "-";
          durSpan.title = dur.isRunning
            ? `任务开始: ${cTime}\n目前运行耗时: ${dur.rawText}`
            : `任务开始: ${cTime}\n完成时间: ${uTime}\n最终执行耗时: ${dur.rawText} (${dur.ms}ms)`;
        }
        tdDuration.append(durSpan);
        tr.append(tdDuration);

        // 7. Created time
        const tdTime = document.createElement("td");
        tdTime.style.padding = "8px 12px";
        tdTime.style.verticalAlign = "middle";
        tdTime.style.fontSize = "11px";
        tdTime.style.color = "var(--text-muted)";
        tdTime.textContent = job.created_at ? new Date(job.created_at).toLocaleString() : "未知";
        tr.append(tdTime);

        // 8. Operations
        const tdOps = document.createElement("td");
        tdOps.style.padding = "8px 12px";
        tdOps.style.verticalAlign = "middle";
        tdOps.style.textAlign = "center";
        const opsWrap = document.createElement("div");
        opsWrap.style.display = "flex";
        opsWrap.style.gap = "6px";
        opsWrap.style.justifyContent = "center";
        opsWrap.style.alignItems = "center";

        const isJobDone = job.status === "done";
        if (isJobDone) {
          const btnReport = button("📑 查看报告", () => this.openSquadWorkbench(job.id, "report"));
          btnReport.className = "btn btn-primary btn-xs";
          btnReport.style.padding = "2px 8px";
          btnReport.style.fontSize = "11px";
          btnReport.style.fontWeight = "600";
          btnReport.title = "直接全屏查阅小队最终交付报告";
          opsWrap.append(btnReport);
        }

        const btnWorkbench = button("看板与讨论", () => this.openSquadWorkbench(job.id, "board"));
        btnWorkbench.className = "btn btn-secondary btn-xs";
        btnWorkbench.style.padding = "2px 8px";
        btnWorkbench.style.fontSize = "11px";
        opsWrap.append(btnWorkbench);

        const btnSummary = button("阶段摘要", async () => {
          this.squadTaskID = job.id;
          await this.loadSquadTasks();
          const detailEl = el("ma-squad-task-detail");
          if (detailEl) detailEl.scrollIntoView({ behavior: "smooth", block: "start" });
        });
        btnSummary.className = "btn btn-secondary btn-xs";
        btnSummary.style.padding = "2px 8px";
        btnSummary.style.fontSize = "11px";
        opsWrap.append(btnSummary);

        // ⋮ 更多操作下拉菜单 (仅具备 can_manage 权限的用户可见)
        if (job.can_manage && this.canManageSquadTask(job)) {
          const dropdownWrap = document.createElement("div");
          dropdownWrap.className = "squad-dropdown-container";

          const btnMore = document.createElement("button");
          btnMore.className = "btn btn-secondary btn-xs";
          btnMore.style.padding = "2px 6px";
          btnMore.style.fontSize = "11px";
          btnMore.title = "更多管理操作";
          btnMore.textContent = "⋮";

          const dropdownMenu = document.createElement("div");
          dropdownMenu.className = "squad-dropdown-menu";

          if (["in_progress", "blocked"].includes(job.status)) {
            const itemStop = document.createElement("button");
            itemStop.className = "squad-dropdown-item";
            itemStop.textContent = "停止任务";
            itemStop.onclick = (e) => {
              if (e && e.stopPropagation) e.stopPropagation();
              dropdownMenu.classList.remove("show");
              this.manageSquadTask(job, "stop");
            };
            dropdownMenu.append(itemStop);
          }

          const itemDelete = document.createElement("button");
          itemDelete.className = "squad-dropdown-item danger";
          itemDelete.textContent = "删除任务";
          itemDelete.onclick = (e) => {
            if (e && e.stopPropagation) e.stopPropagation();
            dropdownMenu.classList.remove("show");
            this.manageSquadTask(job, "delete");
          };
          dropdownMenu.append(itemDelete);

          btnMore.onclick = (e) => {
            if (e && e.stopPropagation) e.stopPropagation();
            const wasShown = dropdownMenu.classList.contains("show");
            if (typeof document !== "undefined" && document.querySelectorAll) {
              document.querySelectorAll(".squad-dropdown-menu.show").forEach(m => m.classList.remove("show"));
            }
            if (!wasShown) {
              dropdownMenu.classList.add("show");
            }
          };

          dropdownWrap.append(btnMore);
          dropdownWrap.append(dropdownMenu);
          opsWrap.append(dropdownWrap);
        }

        tdOps.append(opsWrap);
        tr.append(tdOps);

        tbody.append(tr);
      });
    },

    async selectSquadTask(id) {
      if (!id) return;
      this.squadTaskID = id;
      try {
        const fullJob = await this.multiAgentRequest(`jobs/${encodeURIComponent(id)}`);
        if (fullJob) {
          this.squadTaskJob = fullJob;
          this.renderSquadTask(fullJob);
        }
      } catch (err) {
        console.error("加载小队任务详情失败:", err);
      }
    },

    renderSquadTask(job) {
      if (!job) return;
      this.squadTaskJob = job;
      const root = (Array.isArray(job.issues) && job.issues.length > 0) ? job.issues[0] : { status: job.status || "in_progress" };
      el("ma-squad-task-detail").hidden = false;
      el("ma-squad-task-detail-title").textContent = `${job.squad?.name || "专家小队"} · ${job.symptom || job.title || job.id}`;
      const dur = this.formatTaskDuration(job);
      const durStr = dur.text !== "-" ? ` · ⏱️ 耗时 ${dur.text}` : "";
      const meta = this.getArchiveDisplayMeta ? this.getArchiveDisplayMeta(job.archive_id, job) : { isGeneric: !job.archive_id, label: job.archive_id || "通用任务（无日志归档）" };
      const arcDesc = meta.isGeneric ? "通用任务（无日志归档）" : `关联日志 ${meta.label}`;
      el("ma-squad-task-status").textContent = `${states[root.status] || root.status}${durStr} · 配置版本 ${job.config?.revision ?? "-"} · ${arcDesc} · ${job.id}`;
      if (dur.ms > 0 && job.created_at) {
        el("ma-squad-task-status").title = dur.isRunning
          ? `任务开始: ${new Date(job.created_at).toLocaleString()} | 当前耗时: ${dur.rawText}`
          : `任务开始: ${new Date(job.created_at).toLocaleString()} | 完成耗时: ${dur.rawText} (${dur.ms}ms)`;
      }
      const taskResultEl = el("ma-squad-task-result");
      const contentEl = el("ma-squad-task-result-content");
      const maskEl = el("ma-squad-task-result-mask");
      const toggleBtn = el("btn-toggle-squad-task-expand");
      const rawReport = root.result?.report || root.result?.summary || root.error || "默认接收者正在协调此任务。";

      if (taskResultEl) {
        if (root.error && ["failed", "blocked"].includes(root.status)) {
          taskResultEl.textContent = `【任务异常中断 / 失败原因】\n${root.error}\n\n` + (root.result?.report || root.result?.summary || "");
          taskResultEl.style.color = "#dc2626";
        } else {
          taskResultEl.textContent = rawReport;
          taskResultEl.style.color = "";
        }
      }

      const isLong = (rawReport || "").length > 300 || (rawReport || "").split("\n").length > 8;
      if (contentEl) {
        contentEl.classList.remove("collapsed");
        contentEl.style.maxHeight = "none";
      }
      if (maskEl) maskEl.style.display = "none";
      if (toggleBtn) {
        toggleBtn.style.display = isLong ? "inline-block" : "none";
        toggleBtn.textContent = "折叠收起 ▴";
      }
      el("ma-squad-task-cancel").hidden = !this.canManageSquadTask(job) || !["in_progress", "blocked"].includes(root.status);
      if (el("ma-squad-task-retry")) el("ma-squad-task-retry").hidden = !["failed", "blocked"].includes(root.status);
      el("ma-squad-resume").hidden = !["failed", "blocked"].includes(root.status);

      // 渲染 SRE 实时指挥舱与验收卡片
      this.renderSquadCockpit(job, "");
      this.renderDetailSquadAcceptance(job);

      const stages = el("ma-squad-task-stages"); stages.replaceChildren();
      const agentName = id => job.config?.agents?.find(agent => agent.id === id)?.name || id;
      (job.issues || []).filter(issue => issue.kind !== "root").forEach(issue => {
        const card = document.createElement("details"); card.className = "card card-body";
        const injectedTag = issue.injected_by ? ` · 🏷️ SRE 插单 (${issue.injected_by})` : "";
        card.append(text("summary", `${issue.kind === "squad_leader" ? "队长" : "队员"} · ${agentName(issue.agent_id)} · ${issue.title} · ${states[issue.status] || issue.status}${injectedTag}`));
        card.append(text("p", issue.question || "复核上一阶段结果并决定下一步"));
        if (issue.dependencies?.length) card.append(text("p", "前置阶段：" + issue.dependencies.join("、")));
        if (issue.error && ["failed", "blocked"].includes(issue.status)) {
          const errAlert = document.createElement("div");
          errAlert.style.cssText = "background:rgba(239,68,68,0.1);color:#dc2626;padding:8px 10px;border-radius:4px;margin-bottom:8px;font-size:12px;border:1px solid rgba(239,68,68,0.25);";
          errAlert.textContent = `⚠️ 阶段失败原因：${issue.error}`;
          card.append(errAlert);
        }
        const result = text("pre", issue.result?.report || issue.result?.summary || issue.error || "等待执行结果"); result.style.whiteSpace = "pre-wrap"; card.append(result);
        const actionRow = document.createElement("div"); actionRow.className = "ma-actions"; actionRow.style.marginTop = "8px"; actionRow.style.display = "flex"; actionRow.style.gap = "6px";
        let hasAction = false;
        if (["failed", "blocked"].includes(issue.status)) {
          actionRow.append(button("🔄 重试此阶段", async () => { await this.retrySquadStage(issue.id); }));
          hasAction = true;
        }
        if (["in_progress", "todo"].includes(issue.status) && issue.kind !== "root") {
          const btnSteer = button("⚡ 补充命令/纠偏", () => this.promptSteerStage(issue.id, issue.title, issue.status === "in_progress"));
          btnSteer.className = "btn btn-secondary btn-xs";
          actionRow.append(btnSteer);
          hasAction = true;
        } else if (["done", "blocked", "failed"].includes(issue.status)) {
          const btnFollow = button("➕ 追加追问任务", () => this.promptSteerStage(issue.id, issue.title, false));
          btnFollow.className = "btn btn-secondary btn-xs";
          actionRow.append(btnFollow);
          hasAction = true;
        }
        if (hasAction) {
          card.append(actionRow);
        }
        (job.runs || []).filter(run => run.issue_id === issue.id).forEach(run => {
          const logs = document.createElement("details"); logs.append(text("summary", `执行记录 · ${run.status} · ${run.cleanup_status || "等待回收"}`));
          const output = text("pre", run.output || "暂无控制台输出"); output.style.cssText = "white-space:pre-wrap;max-height:320px;overflow:auto"; logs.append(output); card.append(logs);
        });
        stages.append(card);
      });
    },

    renderSquadCockpit(job, prefix = "") {
      const p = prefix || "";
      const cockpit = el(p + "ma-squad-command-cockpit");
      if (!cockpit) return;
      const isSquad = job && (job.kind === "squad" || Boolean(job.squad));
      if (!isSquad) {
        cockpit.hidden = true;
        cockpit.style.display = "none";
        return;
      }
      const root = job.issues && job.issues[0];
      const taskStatus = root?.status || job.status || "in_progress";
      const isCancelled = taskStatus === "cancelled";
      const canManage = this.canManageSquadTask(job) && !isCancelled;
      const directives = job.squad_directives || [];
      const hasDirectives = directives.length > 0;

      if (!canManage && !hasDirectives) {
        cockpit.hidden = true;
        cockpit.style.display = "none";
        return;
      }
      cockpit.hidden = false;
      cockpit.style.display = "";

      const tabsBar = el(p + "cockpit-tabs-bar");
      if (tabsBar) tabsBar.style.display = canManage ? "inline-flex" : "none";
      const paneDir = el(p + "cockpit-pane-directive");
      const paneInj = el(p + "cockpit-pane-inject");
      if (!canManage) {
        if (paneDir) paneDir.hidden = true;
        if (paneInj) paneInj.hidden = true;
      } else {
        const btnInj = el(p + "btn-cockpit-tab-inject");
        const isInjActive = btnInj && btnInj.classList.contains("active");
        if (isInjActive) {
          if (paneInj) paneInj.hidden = false;
          if (paneDir) paneDir.hidden = true;
        } else {
          if (paneDir) paneDir.hidden = false;
          if (paneInj) paneInj.hidden = true;
        }
      }

      const memberAgents = (job.config?.agents || []).filter(a => (job.squad?.member_ids || []).includes(a.id));
      const reqSelect = el(p + "cockpit-require-agents");
      const excSelect = el(p + "cockpit-exclude-agents");
      const injSelect = el(p + "cockpit-inject-agent");

      // 初始化或更新内部状态存储
      this._cockpitSelections = this._cockpitSelections || {};
      if (!this._cockpitSelections[p]) {
        this._cockpitSelections[p] = {
          require: new Set(),
          exclude: new Set(),
          memberAgents: memberAgents,
        };
      } else {
        this._cockpitSelections[p].memberAgents = memberAgents;
      }
      const selections = this._cockpitSelections[p];

      // 如果隐藏 select 已经有选中值（例如测试桩或既有选择），同步至 Set
      if (reqSelect && reqSelect.selectedOptions && reqSelect.selectedOptions.length) {
        Array.from(reqSelect.selectedOptions).forEach(o => { if (o && o.value) selections.require.add(o.value); });
      }
      if (excSelect && excSelect.selectedOptions && excSelect.selectedOptions.length) {
        Array.from(excSelect.selectedOptions).forEach(o => { if (o && o.value) selections.exclude.add(o.value); });
      }

      // 互斥自愈：若有冲突则以 require 优先，剔除 exclude
      selections.require.forEach(id => {
        if (selections.exclude.has(id)) selections.exclude.delete(id);
      });

      // 同步填充隐藏 select options 供兼容调用
      if (reqSelect && excSelect) {
        const syncHiddenSelect = (sel, selectedSet) => {
          sel.replaceChildren();
          const selectedOpts = [];
          memberAgents.forEach(a => {
            const opt = document.createElement("option");
            opt.value = a.id;
            opt.textContent = `${a.name || a.id} (${a.id})`;
            if (selectedSet.has(a.id)) {
              opt.selected = true;
              selectedOpts.push(opt);
            }
            sel.append(opt);
          });
          sel.selectedOptions = selectedOpts;
        };
        syncHiddenSelect(reqSelect, selections.require);
        syncHiddenSelect(excSelect, selections.exclude);
      }

      // 填充单选插单下拉框 injSelect
      if (injSelect) {
        const oldVal = injSelect.value || (injSelect.selectedOptions && injSelect.selectedOptions[0]?.value);
        injSelect.replaceChildren();
        const injOpts = [];
        memberAgents.forEach(a => {
          if (a.id === job.squad.leader_agent_id) return;
          const opt = document.createElement("option");
          opt.value = a.id;
          opt.textContent = `${a.name || a.id} (${a.id})`;
          if (oldVal === a.id) {
            opt.selected = true;
            injOpts.push(opt);
          }
          injSelect.append(opt);
        });
        injSelect.selectedOptions = injOpts;
      }

      // 渲染 Chip 勾选卡片列表
      this.refreshCockpitChips(p);

      // 渲染指令历史
      const badge = el(p + "ma-squad-directives-badge");
      const historyBox = el(p + "cockpit-directives-history");
      const list = el(p + "cockpit-directives-list");
      if (badge) {
        badge.hidden = directives.length === 0;
        badge.textContent = `${directives.length} 条指令`;
      }
      if (historyBox && list) {
        historyBox.hidden = directives.length === 0;
        list.replaceChildren();
        const escapeHTML = str => (typeof this.escapeHtml === "function" ? this.escapeHtml(str) : String(str || "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;"));
        directives.forEach(d => {
          const item = document.createElement("div");
          item.style.cssText = "font-size: 11.5px; padding: 4px 8px; border-radius: 4px; background: rgba(15, 23, 42, 0.4); display: flex; justify-content: space-between; align-items: center;";
          const statusBadge = d.status === "pending"
            ? '<span class="badge" style="background:#f59e0b;color:#000;">生效中 (待下一轮分派)</span>'
            : '<span class="badge" style="background:#10b981;color:#fff;">已应用</span>';
          let constraints = [];
          if (d.require_agents?.length) constraints.push(`必派: ${d.require_agents.join(",")}`);
          if (d.exclude_agents?.length) constraints.push(`禁派: ${d.exclude_agents.join(",")}`);
          const cStr = constraints.length ? ` [${constraints.join("; ")}]` : "";
          const author = d.author || "SRE";
          const timeStr = d.created_at ? new Date(d.created_at).toLocaleTimeString() : "";
          item.innerHTML = `<span><strong>${escapeHTML(d.directive || "定向分派")}</strong>${cStr} <span style="color:var(--text-muted);font-size:10.5px;">(${escapeHTML(author)}${timeStr ? " · " + timeStr : ""})</span></span> ${statusBadge}`;
          list.append(item);
        });
      }
    },

    refreshCockpitChips(prefix = "") {
      const p = prefix || "";
      const state = this._cockpitSelections && this._cockpitSelections[p];
      if (!state) return;
      const { require: requireSet, exclude: excludeSet, memberAgents } = state;

      const reqGroup = el(p + "cockpit-require-agents-group");
      const excGroup = el(p + "cockpit-exclude-agents-group");

      const renderGroup = (container, type, activeSet, conflictSet) => {
        if (!container) return;
        container.replaceChildren();
        if (!memberAgents || memberAgents.length === 0) {
          const empty = document.createElement("div");
          empty.className = "cockpit-empty-hint";
          empty.textContent = "暂无小队专家成员";
          container.append(empty);
          return;
        }
        memberAgents.forEach(a => {
          const isSel = activeSet.has(a.id);
          const isConflict = conflictSet.has(a.id);
          const chip = document.createElement("div");
          chip.className = `cockpit-chip${isSel ? (type === "require" ? " selected-require" : " selected-exclude") : ""}${isConflict ? " disabled-by-conflict" : ""}`;
          if (typeof chip.setAttribute === "function") {
            chip.setAttribute("role", "checkbox");
            chip.setAttribute("aria-checked", isSel ? "true" : "false");
            chip.setAttribute("data-agent-id", a.id);
          }
          if (isConflict) {
            chip.title = `该专家已在${type === "require" ? "严禁派发" : "强制必选"}中勾选，两项互斥`;
          } else {
            chip.title = `${a.name || a.id} (${a.id}) - 点击${isSel ? "取消" : "勾选"}`;
          }

          const check = document.createElement("span");
          check.className = "cockpit-chip-check";
          check.textContent = isSel ? (type === "require" ? "✓" : "🚫") : "☐";

          const name = document.createElement("span");
          name.className = "cockpit-chip-name";
          name.textContent = a.name || a.id;

          chip.append(check, name);

          if (a.role || a.component) {
            const role = document.createElement("span");
            role.className = "cockpit-chip-role";
            role.textContent = a.role || a.component;
            chip.append(role);
          }

          chip.onclick = (e) => {
            if (e && typeof e.preventDefault === "function") e.preventDefault();
            if (e && typeof e.stopPropagation === "function") e.stopPropagation();
            if (isConflict) return;
            this.toggleCockpitAgent(p, type, a.id);
          };

          container.append(chip);
        });
      };

      if (reqGroup) renderGroup(reqGroup, "require", requireSet, excludeSet);
      if (excGroup) renderGroup(excGroup, "exclude", excludeSet, requireSet);
    },

    toggleCockpitAgent(prefix = "", type, agentId) {
      const p = prefix || "";
      if (!this._cockpitSelections || !this._cockpitSelections[p]) return;
      const { require: requireSet, exclude: excludeSet } = this._cockpitSelections[p];
      const reqSelect = el(p + "cockpit-require-agents");
      const excSelect = el(p + "cockpit-exclude-agents");

      if (type === "require") {
        if (requireSet.has(agentId)) {
          requireSet.delete(agentId);
        } else {
          requireSet.add(agentId);
          if (excludeSet.has(agentId)) {
            excludeSet.delete(agentId);
          }
        }
      } else if (type === "exclude") {
        if (excludeSet.has(agentId)) {
          excludeSet.delete(agentId);
        } else {
          excludeSet.add(agentId);
          if (requireSet.has(agentId)) {
            requireSet.delete(agentId);
          }
        }
      }

      // 同步隐藏 select 供原生逻辑和自动化测试访问
      if (reqSelect) {
        const opts = [];
        Array.from(reqSelect.children || []).forEach(opt => {
          if (opt && opt.value) {
            opt.selected = requireSet.has(opt.value);
            if (opt.selected) opts.push(opt);
          }
        });
        reqSelect.selectedOptions = opts;
      }
      if (excSelect) {
        const opts = [];
        Array.from(excSelect.children || []).forEach(opt => {
          if (opt && opt.value) {
            opt.selected = excludeSet.has(opt.value);
            if (opt.selected) opts.push(opt);
          }
        });
        excSelect.selectedOptions = opts;
      }

      this.refreshCockpitChips(p);
    },

    clearCockpitSelections(prefix = "", type) {
      const p = prefix || "";
      if (!this._cockpitSelections || !this._cockpitSelections[p]) return;
      const { require: requireSet, exclude: excludeSet } = this._cockpitSelections[p];
      const reqSelect = el(p + "cockpit-require-agents");
      const excSelect = el(p + "cockpit-exclude-agents");

      if (!type || type === "require") {
        requireSet.clear();
        if (reqSelect) {
          Array.from(reqSelect.children || []).forEach(opt => { if (opt) opt.selected = false; });
          reqSelect.selectedOptions = [];
        }
      }
      if (!type || type === "exclude") {
        excludeSet.clear();
        if (excSelect) {
          Array.from(excSelect.children || []).forEach(opt => { if (opt) opt.selected = false; });
          excSelect.selectedOptions = [];
        }
      }
      this.refreshCockpitChips(p);
    },

    toggleSquadCockpit(prefix = "") {
      const p = prefix || "";
      const body = el(p + "ma-squad-cockpit-body");
      const icon = el(p + "icon-squad-cockpit-toggle");
      if (!body) return;
      const isHidden = body.hidden;
      body.hidden = !isHidden;
      if (icon) icon.textContent = isHidden ? "收起 ▴" : "展开 ▾";
    },

    activateCockpitAction(tab, prefix = "") {
      const p = prefix || "";
      const body = el(p + "ma-squad-cockpit-body");
      const icon = el(p + "icon-squad-cockpit-toggle");
      const btnTarget = el(p + (tab === "directive" ? "btn-cockpit-tab-directive" : "btn-cockpit-tab-inject"));
      const isAlreadyActive = btnTarget && btnTarget.classList.contains("active");

      if (body) {
        if (!body.hidden && isAlreadyActive) {
          // 已经展开且就是当前激活Tab，则再次点击视为收起
          body.hidden = true;
          if (icon) icon.textContent = "展开 ▾";
          return;
        }
        body.hidden = false;
        if (icon) icon.textContent = "收起 ▴";
      }

      this.switchCockpitTab(tab, prefix);

      // 自动聚焦到输入控件
      setTimeout(() => {
        if (tab === "directive") {
          const textEl = el(p + "cockpit-directive-text");
          if (textEl && typeof textEl.focus === "function") textEl.focus();
        } else {
          const titleEl = el(p + "cockpit-inject-title");
          if (titleEl && typeof titleEl.focus === "function") titleEl.focus();
        }
      }, 50);
    },

    switchCockpitTab(tab, prefix = "") {
      const p = prefix || "";
      const btnDir = el(p + "btn-cockpit-tab-directive");
      const btnInj = el(p + "btn-cockpit-tab-inject");
      const paneDir = el(p + "cockpit-pane-directive");
      const paneInj = el(p + "cockpit-pane-inject");
      if (tab === "directive") {
        btnDir?.classList.add("active");
        btnInj?.classList.remove("active");
        if (paneDir) paneDir.hidden = false;
        if (paneInj) paneInj.hidden = true;
      } else {
        btnInj?.classList.add("active");
        btnDir?.classList.remove("active");
        if (paneInj) paneInj.hidden = false;
        if (paneDir) paneDir.hidden = true;
      }
    },

    async submitLeaderDirective(prefix = "") {
      const p = prefix || "";
      const taskID = this.squadTaskID || this.multiAgentJob?.id;
      if (!taskID) return;
      const textEl = el(p + "cockpit-directive-text");
      const reqSelect = el(p + "cockpit-require-agents");
      const excSelect = el(p + "cockpit-exclude-agents");
      const directive = textEl?.value?.trim() || "";
      const state = this._cockpitSelections && this._cockpitSelections[p];
      const requireAgents = state?.require ? Array.from(state.require) : (reqSelect ? Array.from(reqSelect.selectedOptions || []).map(o => o.value) : []);
      const excludeAgents = state?.exclude ? Array.from(state.exclude) : (excSelect ? Array.from(excSelect.selectedOptions || []).map(o => o.value) : []);

      if (!directive && !requireAgents.length && !excludeAgents.length) {
        if (typeof this.showNotification === "function") {
          this.showNotification("请输入指令说明或选择强制/严禁派发的智能体！", "warning");
        } else {
          alert("请输入指令说明或选择强制/严禁派发的智能体！");
        }
        return;
      }
      try {
        await this.multiAgentRequest(`squad-tasks/${encodeURIComponent(taskID)}/leader-directive`, "POST", {
          directive,
          require_agents: requireAgents,
          exclude_agents: excludeAgents,
        });
        if (textEl) textEl.value = "";
        this.clearCockpitSelections(prefix);
        const body = el(p + "ma-squad-cockpit-body");
        const icon = el(p + "icon-squad-cockpit-toggle");
        if (body) {
          body.hidden = true;
          if (icon) icon.textContent = "展开 ▾";
        }
        if (typeof this.showNotification === "function") {
          this.showNotification("队长调度强指令已下发，下一轮分派将被硬性约束！", "success");
        }
        if (this.multiAgentJob?.id === taskID) {
          await this.selectMultiAgentJob(taskID);
        }
        await this.loadSquadTasks();
      } catch (err) {
        if (typeof this.showNotification === "function") {
          this.showNotification("下发强指令失败: " + err.message, "danger");
        } else {
          alert("下发强指令失败: " + err.message);
        }
      }
    },

    async submitInjectStage(prefix = "") {
      const p = prefix || "";
      const taskID = this.squadTaskID || this.multiAgentJob?.id;
      if (!taskID) return;
      const agentSel = el(p + "cockpit-inject-agent");
      const compEl = el(p + "cockpit-inject-component");
      const titleEl = el(p + "cockpit-inject-title");
      const instEl = el(p + "cockpit-inject-instructions");

      const agentID = agentSel?.value;
      const component = compEl?.value?.trim() || "";
      const title = titleEl?.value?.trim() || "";
      const instructions = instEl?.value?.trim() || "";

      if (!agentID || !title || !instructions) {
        if (typeof this.showNotification === "function") {
          this.showNotification("请选择目标专家角色，并输入任务标题和排查指引！", "warning");
        } else {
          alert("请选择目标专家角色，并输入任务标题和排查指引！");
        }
        return;
      }
      try {
        await this.multiAgentRequest(`squad-tasks/${encodeURIComponent(taskID)}/inject-stage`, "POST", {
          agent_id: agentID,
          component,
          title,
          instructions,
        });
        if (titleEl) titleEl.value = "";
        if (instEl) instEl.value = "";
        const body = el(p + "ma-squad-cockpit-body");
        const icon = el(p + "icon-squad-cockpit-toggle");
        if (body) {
          body.hidden = true;
          if (icon) icon.textContent = "展开 ▾";
        }
        if (typeof this.showNotification === "function") {
          this.showNotification(`已直接挂载并派发专家任务 [${title}]！`, "success");
        }
        if (this.multiAgentJob?.id === taskID) {
          await this.selectMultiAgentJob(taskID);
        }
        await this.loadSquadTasks();
      } catch (err) {
        if (typeof this.showNotification === "function") {
          this.showNotification("人工插单失败: " + err.message, "danger");
        } else {
          alert("人工插单失败: " + err.message);
        }
      }
    },

    async promptSteerStage(stageID, stageTitle, isRunning) {
      const taskID = this.squadTaskID || this.multiAgentJob?.id;
      if (!taskID || !stageID) return;

      const promptTitle = isRunning ? `阶段纠偏与指令注入 [${stageTitle}]` : `追加阶段排查任务 [${stageTitle}]`;
      const promptMessage = isRunning
        ? `请向正在运行的阶段 [${stageTitle}] 注入干预指引：`
        : `请向已完成阶段 [${stageTitle}] 追加新的深入排查指令：`;
      const desc = isRunning
        ? `💡 <strong>抢占说明</strong>：若希望立即中止当前执行并强制重跑，可在指令开头输入 <code>!preempt</code>，或在下一步弹窗中选择【⚡ 抢占重跑】。`
        : `💡 <strong>追问指引</strong>：系统将复用该阶段的上下文，为该专家角色派发追加排查任务并继续跟进。`;

      const input = typeof this.promptModal === "function"
        ? await this.promptModal({
            title: promptTitle,
            message: promptMessage,
            placeholder: "请输入排查思路、重点关注指标或日志分析方向...\n(支持换行，按 Ctrl+Enter 提交)",
            multiline: true,
            desc: desc,
            confirmText: "下一步 / 注入",
          })
        : (typeof prompt === "function" ? prompt(promptMessage) : null);

      if (input === null || !input.trim()) return;

      let guidance = input.trim();
      let preempt = false;

      if (isRunning && guidance.startsWith("!preempt")) {
        preempt = true;
        guidance = guidance.replace(/^!preempt\s*/, "").trim();
      } else if (isRunning) {
        if (typeof this.confirmModal === "function") {
          preempt = await this.confirmModal({
            title: "检测到阶段正在运行中",
            type: "warning",
            message: `阶段 [${stageTitle}] 当前正在执行中，请选择指令注入模式：`,
            desc: `<div style="text-align: left; line-height: 1.6;">` +
                  `• <strong>【⚡ 抢占重跑 (Preempt)】</strong>：立即中止当前执行，重置状态并以新指令重新执行。<br>` +
                  `• <strong>【🌱 温和补充 (Gentle)】</strong>：不中断当前执行，将指引注入为补充在航上下文。` +
                  `</div>`,
            confirmText: "⚡ 抢占重跑",
            cancelText: "🌱 温和补充",
          });
        } else {
          preempt = typeof confirm === "function"
            ? confirm("检测到该阶段当前正在执行中：\n点击【确定】立即中止当前执行并抢占重跑；\n点击【取消】进行温和在航补充注入。")
            : false;
        }
      }

      try {
        await this.multiAgentRequest(`squad-tasks/${encodeURIComponent(taskID)}/stages/${encodeURIComponent(stageID)}/steer`, "POST", {
          guidance,
          preempt,
        });
        if (typeof this.showNotification === "function") {
          this.showNotification(`已成功向阶段注入指令！`, "success");
        }
        if (this.multiAgentJob?.id === taskID) {
          await this.selectMultiAgentJob(taskID);
        }
        await this.loadSquadTasks();
      } catch (err) {
        if (typeof this.showNotification === "function") {
          this.showNotification("阶段指令纠偏失败: " + err.message, "danger");
        } else {
          alert("阶段指令纠偏失败: " + err.message);
        }
      }
    },

    async cancelSquadTask() {
      const taskID = this.squadTaskID || this.multiAgentJob?.id;
      if (!taskID) return;
      try {
        await this.multiAgentRequest(`jobs/${encodeURIComponent(taskID)}/cancel`, "POST", {});
        await this.loadSquadTasks();
      } catch (error) { el("ma-squad-task-message").textContent = error.message; }
    },

    async retrySquadTask() {
      const taskID = this.squadTaskID || this.multiAgentJob?.id;
      if (!taskID) return;
      try {
        this.multiAgentSelectedRunID = null;
        this.multiAgentUserSelectedRun = false;
        await this.multiAgentRequest(`squad-tasks/${encodeURIComponent(taskID)}/retry`, "POST", { guidance: el("ma-squad-resume-guidance")?.value?.trim() || "" });
        if (el("ma-squad-resume-guidance")) el("ma-squad-resume-guidance").value = "";
        await this.loadSquadTasks();
      } catch (error) { el("ma-squad-task-message").textContent = error.message; }
    },

    async retrySquadStage(stageID) {
      const taskID = this.squadTaskID || this.multiAgentJob?.id;
      if (!taskID || !stageID) return;
      try {
        this.multiAgentSelectedRunID = null;
        this.multiAgentUserSelectedRun = false;
        await this.multiAgentRequest(`squad-tasks/${encodeURIComponent(taskID)}/stages/${encodeURIComponent(stageID)}/retry`, "POST", {});
        await this.loadSquadTasks();
      } catch (error) { el("ma-squad-task-message").textContent = error.message; }
    },

    async resumeSquadTask() {
      const taskID = this.squadTaskID || this.multiAgentJob?.id;
      if (!taskID) return;
      try {
        this.multiAgentSelectedRunID = null;
        this.multiAgentUserSelectedRun = false;
        await this.multiAgentRequest(`squad-tasks/${encodeURIComponent(taskID)}/resume`, "POST", { guidance: el("ma-squad-resume-guidance").value.trim() });
        el("ma-squad-resume-guidance").value = "";
        await this.loadSquadTasks();
      } catch (error) { el("ma-squad-task-message").textContent = error.message; }
    },

    openSquadWorkbenchFromDetail() {
      if (!this.squadTaskID) return;
      const currentTask = this.squadTaskJob || (this.squadTasksList || []).find(t => t.id === this.squadTaskID);
      const isJobDone = currentTask?.status === "done";
      const hasReport = Boolean(currentTask?.result?.report || currentTask?.result?.summary || (currentTask?.issues && currentTask.issues.some(i => i.result && (i.result.report || i.result.summary))));
      const targetMode = (isJobDone && hasReport) ? "report" : "board";
      this.openSquadWorkbench(this.squadTaskID, targetMode);
    },

    toggleSquadTaskResultExpand() {
      const content = el("ma-squad-task-result-content");
      const mask = el("ma-squad-task-result-mask");
      const btn = el("btn-toggle-squad-task-expand");
      if (!content) return;
      const isCollapsed = content.classList.contains("collapsed");
      if (isCollapsed) {
        content.classList.remove("collapsed");
        content.style.maxHeight = "none";
        if (mask) mask.style.display = "none";
        if (btn) btn.textContent = "折叠收起 ▴";
      } else {
        content.classList.add("collapsed");
        content.style.maxHeight = "280px";
        if (mask) mask.style.display = "block";
        if (btn) btn.textContent = "展开完整报告 ▾";
      }
    },

    onSquadTaskInput() {
      const startEl = el("ma-squad-task-window-start");
      const endEl = el("ma-squad-task-window-end");
      if ((startEl && startEl.value.trim()) || (endEl && endEl.value.trim())) {
        this.onSquadTaskTimeManualInput();
        return;
      }
      const title = el("ma-squad-task-title")?.value || "";
      const desc = el("ma-squad-task-description")?.value || "";
      const text = (title + " " + desc).trim();
      const badgeText = el("ma-squad-task-time-badge-text");
      const adjustBtn = el("ma-squad-task-time-adjust-btn");
      if (!badgeText) return;

      const inferred = this.inferQuickTimeWindow(text);
      if (inferred) {
        this.inferredSquadTimeWindow = inferred;
        if (inferred.start === inferred.end && inferred.start === "自动识别中...") {
          badgeText.textContent = "💡 识别到自然语言时间线索 (系统将在派发时智能扩窗推导并自动切片)";
          if (adjustBtn) adjustBtn.style.display = "none";
        } else {
          badgeText.textContent = `💡 智能识别时间: ${inferred.start} ~ ${inferred.end} (已自动关联切片)`;
          if (adjustBtn) adjustBtn.style.display = "inline-block";
        }
      } else {
        this.inferredSquadTimeWindow = null;
        badgeText.textContent = "⏱️ 智能推导时间: 未显式指定时，将自动从任务描述推导或由队长规划切片";
        if (adjustBtn) adjustBtn.style.display = "none";
      }
    },

    onSquadTaskTimeManualInput() {
      const start = el("ma-squad-task-window-start")?.value?.trim() || "";
      const end = el("ma-squad-task-window-end")?.value?.trim() || "";
      const badgeText = el("ma-squad-task-time-badge-text");
      const adjustBtn = el("ma-squad-task-time-adjust-btn");
      if (!badgeText) return;
      if (start || end) {
        badgeText.textContent = "🎯 已设定手动时间窗口 (优先级最高，将覆盖自动推导)";
        if (adjustBtn) adjustBtn.style.display = "none";
      } else {
        this.onSquadTaskInput();
      }
    },

    adjustSquadTaskTimeWindow() {
      const adv = el("ma-squad-task-time-advanced");
      if (adv) adv.open = true;
      if (this.inferredSquadTimeWindow && this.inferredSquadTimeWindow.start !== "自动识别中...") {
        const startEl = el("ma-squad-task-window-start");
        const endEl = el("ma-squad-task-window-end");
        if (startEl && !startEl.value) startEl.value = this.inferredSquadTimeWindow.start;
        if (endEl && !endEl.value) endEl.value = this.inferredSquadTimeWindow.end;
      }
      this.onSquadTaskTimeManualInput();
    },

    inferQuickTimeWindow(text) {
      if (!text) return null;
      // 1. 标准 YYYY-MM-DD HH:mm:ss ~ YYYY-MM-DD HH:mm:ss 范围
      const stdRange = /(\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}(?::\d{2})?)\s*(?:至|到|~|-)\s*(\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}(?::\d{2})?)/;
      const mStd = text.match(stdRange);
      if (mStd) {
        const s = mStd[1].length === 16 ? mStd[1] + ":00" : mStd[1];
        const e = mStd[2].length === 16 ? mStd[2] + ":00" : mStd[2];
        return { start: s, end: e };
      }
      // 2. 时分范围 HH:mm ~ HH:mm
      const timeRange = /(\d{1,2}:\d{2}(?::\d{2})?)\s*(?:至|到|~|-)\s*(\d{1,2}:\d{2}(?::\d{2})?)/;
      const mT = text.match(timeRange);
      if (mT) {
        const today = new Date().toISOString().slice(0, 10);
        const formatT = (t) => {
          const parts = t.split(":");
          const hh = parts[0].padStart(2, "0");
          const mm = parts[1].padStart(2, "0");
          const ss = parts[2] ? parts[2].padStart(2, "0") : "00";
          return `${today} ${hh}:${mm}:${ss}`;
        };
        return { start: formatT(mT[1]), end: formatT(mT[2]) };
      }
      // 3. 中文时间线索判断
      const chPattern = /(?:下午|上午|早上|中午|昨晚|今天)?\s*[\d零一二两三四五六七八九十]+点(?:半|一刻|三刻|[\d零一二两三四五六七八九十]+分?)?/;
      const mCh = text.match(chPattern);
      if (mCh) {
        return { start: "自动识别中...", end: "自动识别中..." };
      }
      return null;
    }
  });
})();
