// General squad tasks reuse durable execution, with their own leader protocol.
(function () {
  const app = window.app;
  const el = id => document.getElementById(id);
  const text = (tag, value) => { const node = document.createElement(tag); node.textContent = value; return node; };
  const button = (label, action) => { const node = text("button", label); node.className = "btn btn-secondary btn-sm"; node.onclick = action; return node; };
  const states = { todo: "待执行", queued: "排队中", in_progress: "进行中", done: "已交付", failed: "执行失败", blocked: "等待人工处理", cancelled: "已取消" };
  Object.assign(app, {
    squadEditingID: null,
    squadTaskID: null,
    squadTaskTimer: null,
    squadDurationTickTimer: null,
    squadTaskJob: null,
    squadSubmission: null,
    squadTasksSubview: "tasks",
    squadComposerMode: "discuss",
    squadContextDrawerOpen: false,
    squadContextDrawerTab: "acceptance",
    squadDagRibbonExpanded: false,
    squadFoldIntermediateHandoffs: false,
    _squadTasksFingerprint: "",
    _squadSteerContext: null,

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
      const emptyBox = el("ma-drawer-acceptance-empty");
      if (emptyBox) emptyBox.hidden = Boolean(contract);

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
            const quoteBtn = document.createElement("button");
            quoteBtn.type = "button";
            quoteBtn.className = "ma-drawer-quote-btn";
            quoteBtn.style.marginTop = "6px";
            quoteBtn.textContent = "💬 引用追问";
            quoteBtn.onclick = () => {
              this.quoteSquadContextToComposer(`验收标准 ${criterion.id} (${criterion.description}): `);
            };
            itemCard.append(quoteBtn);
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
      if (el("ma-squad-context-drawer-backdrop")) {
        this.openSquadContextDrawer("acceptance");
        return;
      }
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

    isSoloJob(job) {
      return Boolean(job && (job.kind === "solo" || job.execution_mode === "direct"));
    },

    setMultiAgentWorkbenchMode(isSquad) {
      const job = this.multiAgentJob;
      const isSolo = Boolean(isSquad && this.isSoloJob(job));
      this.squadWorkbench = Boolean(isSquad);
      this.renderSquadAcceptance(isSquad && !isSolo ? job : null);
      // 小队模式隐藏旧版黑板与独立引导卡片，改由紧凑态势条 + 右侧抽屉 + 底部统一指令栏承载
      ["btn-quick-bb-hud", "ma-blackboard-card", "ma-guidance-card"].forEach(id => {
        const node = el(id);
        if (node) node.hidden = Boolean(isSquad);
      });
      const modal = el("modal-diagnosis");
      if (modal?.classList?.toggle) {
        modal.classList.toggle("ma-modal-squad-workbench", Boolean(isSquad));
        modal.classList.toggle("ma-modal-squad-standalone", Boolean(isSquad && !this.currentDiagnosisArchiveID));
        modal.classList.toggle("ma-modal-solo-workbench", Boolean(isSolo));
      }
      const drawerTriggers = el("ma-squad-drawer-triggers");
      if (drawerTriggers) drawerTriggers.hidden = !isSquad || isSolo;
      const dagToggle = el("btn-toggle-squad-dag");
      if (dagToggle?.classList?.toggle) {
        dagToggle.classList.toggle("active", Boolean(this.squadDagRibbonExpanded));
      }
      if (el("diag-tab-btn-rules")) el("diag-tab-btn-rules").hidden = Boolean(isSquad && !this.currentDiagnosisArchiveID);
      if (el("ma-history-button")) el("ma-history-button").hidden = Boolean(isSolo);
      if (el("ma-subtab-btn-history")) {
        el("ma-subtab-btn-history").hidden = Boolean(isSolo);
        el("ma-subtab-btn-history").style.display = isSolo ? "none" : "inline-flex";
      }
      if (el("ma-workbench-view-switcher")) {
        el("ma-workbench-view-switcher").hidden = Boolean(isSolo);
        el("ma-workbench-view-switcher").style.display = isSolo ? "none" : "";
      }
      if (el("btn-ma-toggle-new")) el("btn-ma-toggle-new").hidden = false;
      if (el("ma-return-squad-tasks")) el("ma-return-squad-tasks").hidden = !isSquad;
      if (el("diag-tab-btn-multi-agent")) el("diag-tab-btn-multi-agent").textContent = isSolo ? "⚡ 独立专家工作台" : "🤖 Agent 协同工作台";
      if (el("diag-modal-title")) {
        if (isSolo) {
          const soloAgentName = (job?.config?.agents || this.multiAgentConfig?.agents || []).find(a => a.id === job?.direct_agent_id)?.name || job?.direct_agent_id || "独立专家";
          el("diag-modal-title").textContent = `⚡ 独立专家对话工作台 · ${soloAgentName}`;
        } else if (isSquad && this.multiAgentJob?.kind === "squad") {
          el("diag-modal-title").textContent = `🤖 小队协作工作台 · ${this.multiAgentJob.squad?.name || "专家小队"}`;
        }
      }
      if (el("ma-current-label")) el("ma-current-label").textContent = isSquad ? "当前任务:" : "当前诊断:";
      if (el("ma-dag-label")) el("ma-dag-label").textContent = "⚡ 小队阶段因果依赖流 (DAG Topology Flow):";
      if (el("ma-guidance-title")) el("ma-guidance-title").textContent = isSquad ? "💬 小队讨论与补充说明" : "🧑‍💻 专家在线协同指导（非阻塞 HITL）";
      if (el("ma-guidance-description")) el("ma-guidance-description").textContent = isSquad ? "讨论会记录到协同对话；运行中的任务会在后续执行中读取。对已结束任务发表评论不会重新执行。" : "运维专家可随时注入现场排查线索或指导建议，系统无缝合并至后续 Agent 思维上下文，不阻塞任务进行。";
      if (el("ma-guidance-submit")) el("ma-guidance-submit").textContent = isSquad ? "发送讨论" : "注入指导";
      if (el("ma-guidance-input")) el("ma-guidance-input").placeholder = isSquad ? "输入讨论或补充说明" : "输入排查线索或指导建议";
      if (el("ma-guidance-list")) el("ma-guidance-list").hidden = Boolean(isSquad);
      if (el("ma-squad-resume-workbench")) {
        el("ma-squad-resume-workbench").hidden = !isSquad || !["blocked", "failed"].includes(this.multiAgentJob?.issues?.[0]?.status);
        const isFailed = this.multiAgentJob?.issues?.[0]?.status === "failed";
        el("ma-squad-resume-workbench").textContent = isSolo
          ? (isFailed ? "🔄 重试独立任务" : "⚡ 补充指令并继续")
          : (isFailed ? "🔄 重试失败的小队任务" : "用补充说明恢复小队任务");
      }
      const wbBqMount = el("ma-workbench-blocking-questions");
      if (wbBqMount && typeof this.renderBlockingQuestionsCard === "function") {
        const rootIssue = this.multiAgentJob?.issues?.[0];
        if (isSquad && rootIssue?.status === "blocked") {
          this.renderBlockingQuestionsCard(wbBqMount, this.multiAgentJob, rootIssue.result || null, {
            onSubmitted: () => { if (this.multiAgentJob?.id) this.openSquadWorkbench(this.multiAgentJob.id); }
          });
        } else {
          wbBqMount.innerHTML = "";
          if (wbBqMount.style) wbBqMount.style.display = "none";
        }
      }
      const canvasGrid = el("ma-canvas-grid") || (typeof document.querySelector === "function" ? document.querySelector(".ma-canvas-grid") : null);
      if (canvasGrid?.classList?.toggle) {
        canvasGrid.classList.toggle("ma-canvas-master-detail", Boolean(isSquad));
      }
      const composer = el("ma-squad-unified-composer");
      if (composer) {
        composer.hidden = !isSquad || isSolo;
        if (isSquad) this.syncUnifiedSquadComposerState();
      }
      const evBtn = document.querySelector('.ma-inspector-tab-btn[data-tab="evidence"]');
      if (evBtn) evBtn.hidden = Boolean(isSquad);
      const findings = document.querySelector('.ma-inspector-tab-btn[data-tab="findings"]');
      if (findings) findings.textContent = isSquad ? "📋 阶段诊断报告与记忆" : "🧠 结论与推演";
      if (isSquad && this.multiAgentJob?.kind === "squad" && el("diag-modal-title")) {
        el("diag-modal-title").textContent = `🤖 小队协作工作台 · ${this.multiAgentJob.squad?.name || "专家小队"}`;
      }
    },

    setSquadComposerMode(mode = "discuss") {
      const normalized = ["discuss", "directive", "inject"].includes(mode) ? mode : "discuss";
      const body = el("wb-ma-squad-cockpit-body");
      const cockpit = el("wb-ma-squad-command-cockpit");
      const icon = el("wb-icon-squad-cockpit-toggle");
      const popoverTitle = el("wb-cockpit-popover-title");
      const prevMode = this.squadComposerMode || "discuss";

      let nextMode = normalized;
      if (normalized !== "discuss" && prevMode === normalized && body && !body.hidden) {
        nextMode = "discuss";
      }

      if (prevMode === "discuss" && nextMode !== "discuss") {
        this.captureSquadDiscussionDraft();
      } else if (prevMode === "directive" && nextMode !== "directive") {
        const dt = el("wb-cockpit-directive-text");
        const composerInput = el("ma-squad-composer-input");
        if (dt && composerInput) dt.value = composerInput.value;
      } else if (prevMode === "inject" && nextMode !== "inject") {
        const ii = el("wb-cockpit-inject-instructions");
        const composerInput = el("ma-squad-composer-input");
        if (ii && composerInput) ii.value = composerInput.value;
      }

      this.squadComposerMode = nextMode;

      if (nextMode === "discuss") {
        if (body) body.hidden = true;
        if (icon) icon.textContent = "展开 ▾";
        if (cockpit?.classList?.add) cockpit.classList.add("is-collapsed");
        const currentIssue = (this.multiAgentJob?.issues || []).find(i => i.id === this.multiAgentDetailID) || this.multiAgentJob?.issues?.[0];
        if (this.multiAgentJob?.kind === "squad" && currentIssue) {
          this.syncUnifiedSquadComposerDraft(this.multiAgentJob, currentIssue);
        }
        this.syncUnifiedSquadComposerState();
        const input = el("ma-squad-composer-input");
        if (input && typeof input.focus === "function") input.focus();
        return;
      }

      if (cockpit) {
        cockpit.hidden = false;
        if (cockpit.style) cockpit.style.display = "";
        if (cockpit.classList?.remove) cockpit.classList.remove("is-collapsed");
      }
      if (body) body.hidden = false;
      if (icon) icon.textContent = "收起 ▴";
      if (typeof this.switchCockpitTab === "function") {
        this.switchCockpitTab(nextMode, "wb-");
      }
      if (popoverTitle) {
        popoverTitle.textContent = nextMode === "directive"
          ? "🎯 约束队长下一轮分派（勾选必派 / 禁派专家，下方输入强指令）"
          : "⚡ 立即向专家插单（选择目标专家与标题，下方输入排查指引）";
      }
      this.syncUnifiedSquadComposerState();
      const input = el("ma-squad-composer-input");
      if (nextMode === "directive") {
        if (input) {
          input.value = el("wb-cockpit-directive-text")?.value || "";
          if (typeof input.focus === "function") input.focus();
        }
      } else if (nextMode === "inject") {
        if (input) {
          input.value = el("wb-cockpit-inject-instructions")?.value || "";
        }
        const titleEl = el("wb-cockpit-inject-title");
        if (titleEl && typeof titleEl.focus === "function") titleEl.focus();
      }
    },

    syncUnifiedSquadComposerState() {
      const mode = this.squadComposerMode || "discuss";
      const btnDiscuss = el("btn-composer-mode-discuss");
      const btnDirective = el("btn-composer-mode-directive");
      const btnInject = el("btn-composer-mode-inject");
      const job = this.multiAgentJob;
      const rootStatus = job?.issues?.[0]?.status || job?.status || "";
      const canManage = !job || (this.canManageSquadTask(job) && rootStatus !== "cancelled");

      if (btnDiscuss?.classList?.toggle) btnDiscuss.classList.toggle("active", mode === "discuss");
      if (btnDirective) {
        btnDirective.hidden = !canManage;
        if (btnDirective.classList?.toggle) btnDirective.classList.toggle("active", mode === "directive");
      }
      if (btnInject) {
        btnInject.hidden = !canManage;
        if (btnInject.classList?.toggle) btnInject.classList.toggle("active", mode === "inject");
      }

      const input = el("ma-squad-composer-input");
      const submit = el("ma-squad-composer-submit");
      const hint = el("ma-squad-composer-hint");
      const needsResume = ["blocked", "failed"].includes(rootStatus);
      const selectedIssue = (job?.issues || []).find(i => i.id === this.multiAgentDetailID);

      if (mode === "directive") {
        if (hint) hint.textContent = "勾选上方必派/禁派专家后，直接输入下一轮强指令并发送";
        if (input) input.placeholder = "输入下一轮对队长的调度强指令（Enter 直接下发）...";
        if (submit) submit.textContent = "🚀 下发强指令";
      } else if (mode === "inject") {
        if (hint) hint.textContent = "选好上方目标专家与标题后，直接输入排查指引并立即插单";
        if (input) input.placeholder = "输入具体排查指引与命令（Enter 立即插单）...";
        if (submit) submit.textContent = "⚡ 立即插单";
      } else if (needsResume) {
        if (hint) hint.textContent = "当前任务受阻/失败：发送说明将直接恢复小队继续执行";
        if (input) input.placeholder = "输入补充排查说明或修复建议，发送并恢复小队执行...";
        if (submit) submit.textContent = rootStatus === "failed" ? "重试并发送" : "恢复执行";
      } else {
        const stageLabel = selectedIssue?.title ? `阶段「${selectedIssue.title}」` : "协同对话";
        if (hint) hint.textContent = `发送至${stageLabel}，运行中任务会在后续阶段读取`;
        if (input) input.placeholder = "输入现场线索、追问或补充说明（Enter 发送）...";
        if (submit) submit.textContent = "发送讨论";
      }
    },

    async submitUnifiedSquadComposer() {
      const job = this.multiAgentJob;
      if (!job || job.kind !== "squad") return;
      const mode = this.squadComposerMode || "discuss";
      const input = el("ma-squad-composer-input");
      const content = input?.value?.trim() || "";

      if (mode === "directive") {
        const wbDirective = el("wb-cockpit-directive-text");
        if (wbDirective) wbDirective.value = content;
        const ok = await this.submitLeaderDirective("wb-");
        if (ok) {
          if (input) input.value = "";
          this.setSquadComposerMode("discuss");
        }
        return;
      }
      if (mode === "inject") {
        const wbInst = el("wb-cockpit-inject-instructions");
        if (wbInst) wbInst.value = content;
        const ok = await this.submitInjectStage("wb-");
        if (ok) {
          if (input) input.value = "";
          this.setSquadComposerMode("discuss");
        }
        return;
      }

      if (!content) return;
      const rootStatus = job.issues?.[0]?.status || job.status || "";
      const submitBtn = el("ma-squad-composer-submit");
      if (submitBtn) submitBtn.disabled = true;
      const targetIssueID = this.multiAgentDetailID || job.issues?.[0]?.id || "root";
      const key = input?.dataset?.draftKey || (job.id + ":" + targetIssueID);
      try {
        if (["blocked", "failed"].includes(rootStatus)) {
          await this.multiAgentRequest(`squad-tasks/${encodeURIComponent(job.id)}/resume`, "POST", { guidance: content });
          if (typeof this.showNotification === "function") {
            this.showNotification("已提交补充说明并恢复小队执行", "success");
          }
        } else {
          await this.multiAgentRequest(`jobs/${encodeURIComponent(job.id)}/human-guidance`, "POST", { issue_id: targetIssueID, content });
          if (typeof this.showNotification === "function") {
            this.showNotification("讨论已记录；运行中的任务会在后续阶段读取。", "success");
          }
        }
        if (this.squadDiscussionDrafts && key) delete this.squadDiscussionDrafts[key];
        if (input) {
          input.value = "";
          this.onSquadComposerInput();
        }
        await this.selectMultiAgentJob(job.id);
      } catch (error) {
        if (typeof this.showNotification === "function") {
          this.showNotification(error.message, "danger");
        }
      } finally {
        if (submitBtn) submitBtn.disabled = false;
      }
    },

    async openSquadWorkbench(id, preferredMode) {
      clearTimeout(this.squadTaskTimer); clearTimeout(this.multiAgentTimer);
      this.squadTaskID = id;
      this.currentDiagnosisArchiveID = null;
      this.multiAgentJob = null; this.multiAgentFilterAgentID = null; this.multiAgentDetailID = null; this.multiAgentSelectedRunID = null; this.multiAgentUserSelectedRun = false;
      this.multiAgentInspectorTab = "findings"; this.multiAgentUserTabSelected = false;
      this.squadDagRibbonExpanded = false;
      this.squadComposerMode = "discuss";
      this.maInspectorOpen = false;
      this.maInspectorExpanded = false;
      this.closeSquadContextDrawer();
      const wbBody = el("wb-ma-squad-cockpit-body");
      if (wbBody) wbBody.hidden = true;
      const wbCockpit = el("wb-ma-squad-command-cockpit");
      if (wbCockpit?.classList?.add) wbCockpit.classList.add("is-collapsed");
      this.multiAgentPreferredView = preferredMode || null;
      if (preferredMode === 'report') {
        this.multiAgentWorkbenchView = 'report';
      } else if (preferredMode === 'board') {
        this.multiAgentWorkbenchView = 'board';
      } else if (preferredMode === 'console') {
        this.multiAgentWorkbenchView = 'console';
      }
      const select = el("ma-job-select"); const option = text("option", id); option.value = id; select.replaceChildren(option); select.value = id;
      if (el("ma-view")) el("ma-view").value = "tree";
      this.setMultiAgentWorkbenchMode(true);
      if (typeof this.toggleNewDiagnosisForm === "function") {
        this.toggleNewDiagnosisForm(false);
      }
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
      this._squadTasksFingerprint = null;
      this.closeMultiAgentCenter(); this.closeModal("modal-diagnosis");
      this.switchTab("squad-tasks");
    },

    async refreshMultiAgentWorkbench() {
      if (this.multiAgentJob?.kind === "squad" || this.multiAgentJob?.kind === "solo") await this.selectMultiAgentJob(this.multiAgentJob.id);
      else await this.refreshCurrentArchiveDiagnoses();
    },

    quoteSquadContextToComposer(quoteText) {
      if (typeof this.closeSquadContextDrawer === "function") {
        this.closeSquadContextDrawer();
      }
      if (typeof this.openMultiAgentInspector === "function") {
        this.openMultiAgentInspector(this.multiAgentDetailID || this.multiAgentJob?.issues?.[0]?.id);
      }
      if (typeof this.setSquadComposerMode === "function") {
        this.setSquadComposerMode("discuss");
      }
      const input = el("ma-squad-composer-input");
      if (input) {
        const prefix = String(quoteText || "").trim();
        if (prefix) {
          const cur = (input.value || "").trim();
          input.value = cur ? `${cur}\n${prefix} ` : `${prefix} `;
        }
        if (typeof this.onSquadComposerInput === "function") {
          this.onSquadComposerInput();
        }
        if (typeof input.focus === "function") input.focus();
      }
    },

    onSquadComposerInput() {
      const input = el("ma-squad-composer-input");
      if (input) {
        if (input.style) {
          input.style.height = "auto";
          const nextH = Math.min(108, Math.max(34, input.scrollHeight || 34));
          input.style.height = `${nextH}px`;
        }
        const countEl = el("ma-composer-char-count");
        if (countEl) {
          const len = (input.value || "").length;
          countEl.hidden = len < 2800;
          if (len >= 2800) countEl.textContent = `${len}/4000`;
        }
      }
      if ((this.squadComposerMode || "discuss") !== "discuss") return;
      if (input?.dataset?.draftKey) {
        this.squadDiscussionDrafts ||= {};
        this.squadDiscussionDrafts[input.dataset.draftKey] = input.value;
      }
    },

    syncUnifiedSquadComposerDraft(job, issue) {
      if (!job || job.kind !== "squad" || !issue) return;
      if ((this.squadComposerMode || "discuss") !== "discuss") return;
      const input = el("ma-squad-composer-input");
      if (!input) return;
      const key = job.id + ":" + issue.id;
      this.squadDiscussionDrafts ||= {};
      input.dataset ||= {};
      input.dataset.draftKey = key;
      input.value = this.squadDiscussionDrafts[key] || "";
      if (this.squadComposerFocus?.key === key) {
        if (typeof input.focus === "function") input.focus();
        if (typeof input.setSelectionRange === "function") {
          input.setSelectionRange(this.squadComposerFocus.start, this.squadComposerFocus.end);
        }
      }
    },

    captureSquadDiscussionDraft() {
      if ((this.squadComposerMode || "discuss") !== "discuss") {
        this.squadComposerFocus = null;
        return;
      }
      const input = el("ma-squad-composer-input");
      if (input?.dataset?.draftKey) {
        this.squadDiscussionDrafts ||= {};
        this.squadDiscussionDrafts[input.dataset.draftKey] = input.value;
      }
      this.squadComposerFocus = input && typeof document !== "undefined" && document.activeElement === input
        ? { key: input.dataset.draftKey, start: input.selectionStart, end: input.selectionEnd }
        : null;
    },

    openSquadDiscussion(issueID, contextText = "") {
      const job = this.multiAgentJob;
      if (job?.kind !== "squad" || !Array.isArray(job.issues) || !job.issues.some(issue => issue.id === issueID)) return;
      this.captureSquadDiscussionDraft();
      this.multiAgentDetailID = issueID;
      this.multiAgentSelectedRunID = null;
      this.multiAgentUserSelectedRun = false;
      if (typeof this.setSquadComposerMode === "function") {
        this.setSquadComposerMode("discuss");
      }
      this.switchMultiAgentInspectorTab("thread", true);
      const input = el("ma-squad-composer-input");
      if (!input) return;
      const issue = job.issues.find(item => item.id === issueID);
      this.syncUnifiedSquadComposerDraft(job, issue);
      if (contextText && !input.value.startsWith(contextText)) {
        input.value = contextText + input.value;
        this.squadDiscussionDrafts ||= {};
        if (input.dataset?.draftKey) this.squadDiscussionDrafts[input.dataset.draftKey] = input.value;
      }
      if (typeof input.scrollIntoView === "function") input.scrollIntoView({ behavior: "smooth", block: "center" });
      if (typeof input.focus === "function") input.focus();
      if (typeof input.setSelectionRange === "function") input.setSelectionRange(input.value.length, input.value.length);
    },

    renderSquadDiscussion(detail, job, issue, messages) {
      const stream = document.createElement("div"); stream.className = "ma-thread-stream";
      if (!messages.length) stream.append(text("p", "暂无讨论。队长分派、成员交付与下方补充线索会记录在这里。"));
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
      this.syncUnifiedSquadComposerDraft(job, issue);
      this.syncUnifiedSquadComposerState();
    },

    openSquadContextDrawer(tab = "acceptance", focusSectionId = "") {
      const backdrop = el("ma-squad-context-drawer-backdrop");
      this.squadContextDrawerOpen = true;
      if (backdrop) backdrop.hidden = false;
      this.switchSquadContextDrawerTab(tab);
      if (tab === "acceptance") {
        this.toggleSquadAcceptanceCard(true);
      }
      this.renderSquadContextDrawerMeta(this.multiAgentJob);
      if (focusSectionId) {
        const target = el(focusSectionId);
        if (target && !target.hidden) {
          if (typeof target.scrollIntoView === "function") {
            target.scrollIntoView({ behavior: "smooth", block: "nearest" });
          }
          if (target.classList?.add) {
            target.classList.add("ma-drawer-section-highlight");
            setTimeout(() => {
              target.classList?.remove?.("ma-drawer-section-highlight");
            }, 1600);
          }
        }
      }
    },

    switchSquadContextDrawerTab(tab = "acceptance") {
      const validTab = ["acceptance", "logkb", "directives"].includes(tab) ? tab : "acceptance";
      this.squadContextDrawerTab = validTab;
      const tabs = ["acceptance", "logkb", "directives"];
      tabs.forEach(name => {
        const tabBtn = el("btn-drawer-tab-" + name);
        const pane = el("ma-drawer-pane-" + name);
        const isActive = name === validTab;
        if (tabBtn) {
          if (tabBtn.classList?.toggle) tabBtn.classList.toggle("active", isActive);
          if (typeof tabBtn.setAttribute === "function") tabBtn.setAttribute("aria-selected", isActive ? "true" : "false");
        }
        if (pane) pane.hidden = !isActive;
      });
      const triggerMap = {
        acceptance: "btn-quick-acceptance",
        logkb: "btn-squad-drawer-logkb",
        directives: "btn-squad-drawer-directives"
      };
      Object.entries(triggerMap).forEach(([name, btnID]) => {
        const triggerBtn = el(btnID);
        if (triggerBtn?.classList?.toggle) {
          triggerBtn.classList.toggle("active", Boolean(this.squadContextDrawerOpen && name === validTab));
        }
      });
    },

    closeSquadContextDrawer() {
      this.squadContextDrawerOpen = false;
      const backdrop = el("ma-squad-context-drawer-backdrop");
      if (backdrop) backdrop.hidden = true;
      ["btn-quick-acceptance", "btn-squad-drawer-logkb", "btn-squad-drawer-directives"].forEach(id => {
        const triggerBtn = el(id);
        if (triggerBtn?.classList?.remove) triggerBtn.classList.remove("active");
      });
    },

    toggleSquadDagRibbon(force) {
      const next = typeof force === "boolean" ? force : !this.squadDagRibbonExpanded;
      this.squadDagRibbonExpanded = next;
      const btn = el("btn-toggle-squad-dag");
      if (btn?.classList?.toggle) btn.classList.toggle("active", next);
      const ribbon = el("ma-dag-ribbon");
      if (ribbon) {
        const canShow = Boolean(this.multiAgentJob?.issues?.length) && this.multiAgentWorkbenchView === "board";
        ribbon.style.display = (canShow && next) ? "block" : "none";
      }
    },

    renderSquadContextDrawerMeta(job) {
      const directivesList = el("ma-drawer-directives-list");
      const directivesEmpty = el("ma-drawer-directives-empty");
      const auditMeta = el("ma-drawer-audit-meta");
      const countBadge = el("ma-drawer-directives-count");
      const newDirBtn = el("btn-drawer-new-directive");
      const directives = Array.isArray(job?.squad_directives) ? job.squad_directives : [];
      const root = job?.issues?.[0];
      const taskStatus = root?.status || job?.status || "";
      const canManage = Boolean(job) && this.canManageSquadTask(job) && taskStatus !== "cancelled";

      if (countBadge) {
        countBadge.hidden = directives.length === 0;
        countBadge.textContent = String(directives.length);
      }
      if (newDirBtn) {
        newDirBtn.hidden = !canManage;
      }

      if (directivesList) {
        directivesList.replaceChildren();
        if (directivesEmpty) directivesEmpty.hidden = directives.length > 0;
        directives.forEach(d => {
          const item = document.createElement("div");
          item.className = "ma-drawer-directive-item";

          const left = document.createElement("div");
          left.style.cssText = "min-width: 0; flex: 1;";
          const titleLine = document.createElement("div");
          titleLine.style.cssText = "font-weight: 600; color: var(--text-primary); word-break: break-word;";
          const constraints = [];
          if (d.require_agents?.length) constraints.push(`必派: ${d.require_agents.join(", ")}`);
          if (d.exclude_agents?.length) constraints.push(`禁派: ${d.exclude_agents.join(", ")}`);
          const cStr = constraints.length ? ` [${constraints.join("; ")}]` : "";
          titleLine.textContent = `${d.directive || "定向分派"}${cStr}`;

          const metaLine = document.createElement("div");
          metaLine.style.cssText = "font-size: 11px; color: var(--text-muted); margin-top: 2px;";
          const author = d.author || "SRE";
          const timeStr = d.created_at ? new Date(d.created_at).toLocaleTimeString() : "";
          metaLine.textContent = `${author}${timeStr ? " · " + timeStr : ""}`;
          left.append(titleLine, metaLine);

          const statusBadge = document.createElement("span");
          statusBadge.className = "ma-badge-pill";
          if (d.status === "pending") {
            statusBadge.style.background = "rgba(245, 158, 11, 0.16)";
            statusBadge.style.color = "#d97706";
            statusBadge.textContent = "生效中";
          } else {
            statusBadge.style.background = "rgba(16, 185, 129, 0.16)";
            statusBadge.style.color = "#059669";
            statusBadge.textContent = "已应用";
          }

          item.append(left, statusBadge);
          directivesList.append(item);
        });
      }

      if (auditMeta) {
        auditMeta.replaceChildren();
        const runs = Array.isArray(job?.runs) ? job.runs : [];
        const allCleaned = runs.length > 0 && runs.every(r => r.cleanup_status === "cleaned");
        const sanitationText = runs.length === 0 ? "尚无执行记录" : (allCleaned ? "100% 已安全回收" : "运行中 / 清理中");
        const dur = typeof this.formatTaskDuration === "function" ? this.formatTaskDuration(job) : { text: "-" };
        const archiveText = job?.archive_id ? job.archive_id : "全局小队任务 (无绑定归档)";
        const pairs = [
          { label: "任务 ID", value: job?.id || "-" },
          { label: "宿主隔离", value: sanitationText },
          { label: "运行轮次", value: `${runs.length} 次` },
          { label: "总耗时", value: dur.text || "-" },
          { label: "关联归档", value: archiveText },
          { label: "执行小队", value: job?.squad?.name || "-" }
        ];
        pairs.forEach(pair => {
          const box = document.createElement("div");
          box.className = "ma-drawer-kv-item";
          const lbl = document.createElement("div");
          lbl.className = "ma-drawer-kv-label";
          lbl.textContent = pair.label;
          const val = document.createElement("div");
          val.className = "ma-drawer-kv-value";
          val.textContent = pair.value;
          box.append(lbl, val);
          auditMeta.append(box);
        });
      }

      const timingSection = el("ma-drawer-timing-section");
      const timingMount = el("ma-drawer-timing-breakdown");
      if (timingMount && typeof this.renderTimingBreakdownCard === "function") {
        const hasTiming = this.renderTimingBreakdownCard(timingMount, job?.timing_breakdown);
        if (timingSection) timingSection.hidden = !hasTiming;
      } else if (timingSection) {
        timingSection.hidden = true;
      }

      const artSection = el("ma-drawer-artifacts-section");
      const artMount = el("ma-drawer-artifacts-list");
      if (artMount && typeof this.renderTaskArtifactsCard === "function") {
        const hasArts = this.renderTaskArtifactsCard(artMount, job, { hideHeader: true });
        if (artSection) artSection.hidden = !hasArts;
      } else if (artSection) {
        artSection.hidden = true;
      }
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
          if (squad.visibility === "private" || squad.visibility === "restricted") {
            const visBadge = document.createElement("span");
            const allowedCount = Array.isArray(squad.allowed_users) ? squad.allowed_users.length : 0;
            visBadge.className = `mc-vis-badge ${squad.visibility === "private" ? "is-private" : "is-restricted"}`;
            visBadge.textContent = squad.visibility === "private" ? "🔒 私有" : `🔐 受限 (${allowedCount}人)`;
            header.append(visBadge);
          }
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
          const profileMap = new Map();
          (Array.isArray(squad.member_profiles) ? squad.member_profiles : []).forEach(p => {
            if (p && p.agent_id) profileMap.set(p.agent_id, p);
          });
          (squad.member_ids || []).forEach(mId => {
            const pill = document.createElement("span");
            pill.className = "ma-squad-member-pill";
            const prof = profileMap.get(mId);
            const roleLabel = prof && prof.role ? `[${prof.role}] ` : "";
            if (mId === squad.leader_agent_id) {
              pill.style.borderColor = "rgba(56, 189, 248, 0.4)";
              pill.style.background = "rgba(56, 189, 248, 0.1)";
              pill.textContent = "👑 " + roleLabel + agentName(mId);
            } else {
              pill.textContent = roleLabel + agentName(mId);
            }
            tagCloud.append(pill);
          });
          const effectiveReporterID = (() => {
            const mode = squad.report_delivery_mode || "inherit";
            if (mode === "disabled") return "";
            if (mode === "custom") return squad.report_delivery?.enabled ? (squad.report_delivery.reporter_agent_id || "") : "";
            const gDeliv = this.multiAgentConfig?.report_policy?.squad_delivery;
            return gDeliv?.enabled ? (gDeliv.reporter_agent_id || "") : "";
          })();
          if (effectiveReporterID) {
            const rPill = document.createElement("span");
            rPill.className = "ma-squad-member-pill";
            rPill.style.borderStyle = "dashed";
            rPill.style.borderColor = "rgba(16, 185, 129, 0.5)";
            rPill.style.background = "rgba(16, 185, 129, 0.08)";
            rPill.title = "诊断完成后运行一次；不参与取证、不占成员并发";
            rPill.textContent = "📝 报告员：" + agentName(effectiveReporterID);
            tagCloud.append(rPill);
          }
          card.append(tagCloud);
          const policyBadges = [];
          const dp = squad.dispatch_policy || {};
          const bpCount = Array.isArray(squad.stage_blueprints) ? squad.stage_blueprints.length : 0;
          const ruleCount = Array.isArray(squad.routing_rules) ? squad.routing_rules.length : 0;
          const criteriaCount = Array.isArray(dp.default_criteria) ? dp.default_criteria.length : 0;
          if (dp.mode === "blueprint_seed") policyBadges.push(`🗺️ 蓝图起跑 (${bpCount}阶段)`);
          else if (dp.mode === "blueprint_strict") policyBadges.push(`🔒 严格蓝图 (${bpCount}阶段)`);
          if (ruleCount > 0) policyBadges.push(`🧭 ${ruleCount}条路由`);
          if (dp.require_independent_review) policyBadges.push("🛡️ 独立复核");
          if (criteriaCount > 0) policyBadges.push(`✅ ${criteriaCount}条固定标准`);
          if (policyBadges.length > 0) {
            const pbWrap = document.createElement("div");
            pbWrap.className = "ma-squad-policy-badges";
            policyBadges.forEach(label => {
              const sp = text("span", label);
              sp.className = "ma-squad-policy-badge";
              pbWrap.append(sp);
            });
            card.append(pbWrap);
          }
          if (Array.isArray(squad.skill_ids) && squad.skill_ids.length) {
            const skCloud = document.createElement("div");
            skCloud.className = "ma-skill-badges";
            squad.skill_ids.forEach(sid => {
              const sk = (cfg.skills || []).find(item => item.id === sid);
              const sp = text("span", `🧩 ${sk?.name || sid}`);
              sp.className = "ma-skill-badge";
              skCloud.append(sp);
            });
            card.append(skCloud);
          }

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
      const archiveLoadPromise = this.populateSquadTaskArchives();
      const select = el("ma-squad-task-squad");
      if (select && squadId) {
        select.value = squadId;
      }
      this.onSquadTaskSquadChange();
      const msg = el("ma-squad-task-message");
      if (msg) msg.textContent = "";
      const startEl = el("ma-squad-task-window-start");
      const endEl = el("ma-squad-task-window-end");
      if (startEl) startEl.value = "";
      if (endEl) endEl.value = "";
      const adv = el("ma-squad-task-time-advanced");
      if (adv) adv.open = false;
      if (typeof this.renderExtraSkillChoices === "function") {
        this.renderExtraSkillChoices("ma-squad-task-extra-skills", "ma-squad-task-extra-skills-checkboxes", "ma-squad-task-extra-skills-count", []);
      }
      const skWrap = el("ma-squad-task-skills-wrap");
      if (skWrap) skWrap.open = false;
      const ovWrap = el("ma-squad-task-dispatch-overrides-wrap");
      if (ovWrap) ovWrap.open = false;
      if (el("ma-squad-task-dispatch-mode")) el("ma-squad-task-dispatch-mode").value = "";
      if (el("ma-squad-task-stage-preset")) el("ma-squad-task-stage-preset").value = "";
      if (el("ma-squad-task-target-components")) el("ma-squad-task-target-components").value = "";
      this.inferredSquadTimeWindow = null;
      this.onSquadTaskInput();
      if (typeof this.updateSquadTaskOverridesBadge === "function") this.updateSquadTaskOverridesBadge();
      this.openModal("modal-create-squad-task");
      setTimeout(() => {
        const titleInput = el("ma-squad-task-title");
        if (titleInput) titleInput.focus();
      }, 100);
      await archiveLoadPromise;
    },

    async openCreateSoloTaskModal(agentId = "") {
      if (!this.multiAgentConfig && typeof this.ensureMultiAgentConfig === "function") {
        try {
          await this.ensureMultiAgentConfig();
        } catch (_) {}
      }
      const select = el("ma-solo-task-agent");
      if (select) {
        const prev = agentId || select.value || "";
        select.replaceChildren();
        const agents = this.multiAgentConfig?.agents || [];
        if (!agents.length) {
          const emptyOpt = text("option", "暂无可用专家智能体，请先在 AI 配置中心添加");
          emptyOpt.value = "";
          select.append(emptyOpt);
        } else {
          agents.forEach(agent => {
            const skillCount = Array.isArray(agent.skill_ids) ? agent.skill_ids.length : 0;
            const label = skillCount > 0 ? `${agent.name || agent.id} (${skillCount}项技能)` : (agent.name || agent.id);
            const option = text("option", label);
            option.value = agent.id;
            select.append(option);
          });
          select.value = agents.some(a => a.id === prev) ? prev : agents[0].id;
        }
      }
      const msg = el("ma-solo-task-message");
      if (msg) msg.textContent = "";
      const titleEl = el("ma-solo-task-title");
      const descEl = el("ma-solo-task-description");
      if (titleEl && !agentId) titleEl.value = "";
      if (descEl && !agentId) descEl.value = "";
      this.openModal("modal-create-solo-task");
      setTimeout(() => {
        if (titleEl) titleEl.focus();
      }, 100);
    },

    closeCreateSoloTaskModal() {
      this.closeModal("modal-create-solo-task");
    },

    updateSquadTaskOverridesBadge() {
      const badge = el("ma-squad-task-overrides-badge");
      if (!badge) return;
      let count = 0;
      if (el("ma-squad-task-dispatch-mode")?.value) count += 1;
      if (el("ma-squad-task-stage-preset")?.value) count += 1;
      if (String(el("ma-squad-task-target-components")?.value || "").trim()) count += 1;
      const reqBox = el("ma-squad-task-require-agents");
      if (reqBox && typeof reqBox.querySelectorAll === "function") {
        reqBox.querySelectorAll("input").forEach(cb => { if (cb.checked) count += 1; });
      }
      const exBox = el("ma-squad-task-exclude-agents");
      if (exBox && typeof exBox.querySelectorAll === "function") {
        exBox.querySelectorAll("input").forEach(cb => { if (cb.checked) count += 1; });
      }
      if (count > 0) {
        badge.textContent = `已设置 ${count} 项覆盖`;
        badge.classList?.add?.("is-configured");
      } else {
        badge.textContent = "跟随小队默认";
        badge.classList?.remove?.("is-configured");
      }
    },

    onSquadTaskSquadChange() {
      const squadID = el("ma-squad-task-squad")?.value || "";
      const squad = (this.multiAgentConfig?.squads || []).find(s => s.id === squadID);
      const hint = el("ma-squad-task-archive-req-hint");
      if (hint) {
        if (squad && squad.workflow_type === "diagnostic") {
          hint.textContent = "* 诊断流程小队必选（用于物理日志证据核验）";
          hint.style.color = "var(--danger-color, #ef4444)";
          hint.style.fontWeight = "600";
        } else {
          hint.textContent = "(诊断流程小队必选，通用协作小队可选)";
          hint.style.color = "var(--text-muted)";
          hint.style.fontWeight = "normal";
        }
      }
      const presetSel = el("ma-squad-task-stage-preset");
      if (presetSel) {
        presetSel.replaceChildren();
        const groups = new Set();
        (Array.isArray(squad?.stage_blueprints) ? squad.stage_blueprints : []).forEach(bp => {
          const g = String(bp?.group || "").trim();
          if (g) groups.add(g);
        });
        const hasAnyBlueprint = Array.isArray(squad?.stage_blueprints) && squad.stage_blueprints.length > 0;
        const optDefault = text("option", hasAnyBlueprint ? "默认 / 由规则决定" : "默认 / 由规则决定（当前小队未配置蓝图）");
        optDefault.value = "";
        const optNone = text("option", "不使用蓝图");
        optNone.value = "none";
        presetSel.append(optDefault, optNone);
        groups.forEach(g => {
          const opt = text("option", `蓝图分组：${g}`);
          opt.value = g;
          presetSel.append(opt);
        });
        presetSel.value = "";
      }
      const agents = this.multiAgentConfig?.agents || [];
      const agentLabel = id => {
        const found = agents.find(a => a.id === id);
        return found?.name || id;
      };
      const renderMemberPickers = (containerId, prefix, oppositePrefix) => {
        const box = el(containerId);
        if (!box) return;
        box.replaceChildren();
        (Array.isArray(squad?.member_ids) ? squad.member_ids : []).forEach(mid => {
          const lbl = document.createElement("label");
          lbl.className = "ma-checkbox-card";
          lbl.id = `${prefix}-card-${mid}`;
          lbl.style.margin = "0";
          const cb = document.createElement("input");
          cb.type = "checkbox";
          cb.id = `${prefix}-${mid}`;
          cb.value = mid;
          cb.onchange = () => {
            if (cb.checked) {
              lbl.classList.add("checked");
              const oppCb = el(`${oppositePrefix}-${mid}`);
              const oppLbl = el(`${oppositePrefix}-card-${mid}`);
              if (oppCb && oppCb.checked) {
                oppCb.checked = false;
                if (oppLbl?.classList?.remove) oppLbl.classList.remove("checked");
              }
            } else {
              lbl.classList.remove("checked");
            }
            this.updateSquadTaskOverridesBadge();
          };
          const sp = text("span", agentLabel(mid));
          sp.className = "ma-cb-label";
          lbl.append(cb, sp);
          box.append(lbl);
        });
      };
      renderMemberPickers("ma-squad-task-require-agents", "ma-cb-req-agent", "ma-cb-ex-agent");
      renderMemberPickers("ma-squad-task-exclude-agents", "ma-cb-ex-agent", "ma-cb-req-agent");
      this.updateSquadTaskOverridesBadge();
    },

    async cloneSquadTask(job) {
      if (!job) return;
      if (this.isSoloJob(job)) {
        await this.openCreateSoloTaskModal(job.direct_agent_id || "");
        const titleEl = el("ma-solo-task-title");
        if (titleEl) {
          const baseTitle = job.title || job.symptom || "";
          titleEl.value = baseTitle.startsWith("(复用) ") ? baseTitle : `(复用) ${baseTitle}`;
        }
        const descEl = el("ma-solo-task-description");
        if (descEl) descEl.value = job.description || job.task_description || "";
        return;
      }
      await this.openCreateSquadTaskModal(job.squad?.id || "");
      this.onSquadTaskSquadChange();
      const archiveEl = el("ma-squad-task-archive");
      if (archiveEl && job.archive_id) {
        archiveEl.value = job.archive_id;
      }
      const titleEl = el("ma-squad-task-title");
      if (titleEl) {
        const baseTitle = job.title || job.symptom || "";
        titleEl.value = baseTitle.startsWith("(复用) ") ? baseTitle : `(复用) ${baseTitle}`;
      }
      const descEl = el("ma-squad-task-description");
      if (descEl) descEl.value = job.description || job.task_description || "";
      const logkbEl = el("ma-squad-task-logkb-pretriage");
      if (logkbEl) logkbEl.checked = Boolean(job.enable_logkb_pre_triage);
      const startEl = el("ma-squad-task-window-start");
      const endEl = el("ma-squad-task-window-end");
      if (startEl) startEl.value = job.window_start || "";
      if (endEl) endEl.value = job.window_end || "";
      const adv = el("ma-squad-task-time-advanced");
      if (adv) adv.open = Boolean(job.window_start || job.window_end);
      this.onSquadTaskInput();
    },

    closeSquadTaskDetailPreview() {
      const detail = el("ma-squad-task-detail");
      if (detail) detail.hidden = true;
    },

    switchSquadTasksSubview(view = "tasks") {
      const allowed = ["tasks", "squads", "autopilots", "inbox", "analytics", "mcp"];
      const target = allowed.includes(view) ? view : "tasks";
      this.squadTasksSubview = target;
      const paneMap = {
        tasks: "ma-squad-subview-tasks",
        squads: "ma-squad-subview-squads",
        autopilots: "ma-squad-subview-autopilots",
        inbox: "ma-squad-subview-inbox",
        analytics: "ma-squad-subview-analytics",
        mcp: "ma-squad-subview-mcp"
      };
      const btnMap = {
        tasks: "btn-squad-subview-tasks",
        squads: "btn-squad-subview-squads",
        autopilots: "btn-squad-subview-autopilots",
        inbox: "btn-squad-subview-inbox",
        analytics: "btn-squad-subview-analytics",
        mcp: "btn-squad-subview-mcp"
      };
      allowed.forEach(key => {
        const pane = el(paneMap[key]);
        if (pane) pane.style.display = key === target ? "" : "none";
        const btn = el(btnMap[key]);
        if (btn?.classList?.toggle) {
          btn.classList.toggle("active", key === target);
          if (typeof btn.setAttribute === "function") btn.setAttribute("aria-selected", key === target ? "true" : "false");
        }
      });
      const kpiSquads = el("ma-kpi-card-squads");
      if (kpiSquads?.classList?.toggle) {
        kpiSquads.classList.toggle("active", target === "squads");
      }
      if (target === "squads" && typeof this.renderAgentSquads === "function") {
        this.renderAgentSquads();
      } else if (target === "autopilots" && typeof this.loadAutopilots === "function") {
        this.loadAutopilots();
      } else if (target === "inbox" && typeof this.loadInbox === "function") {
        this.loadInbox();
      } else if (target === "analytics" && typeof this.loadUsageAnalytics === "function") {
        this.loadUsageAnalytics();
      } else if (target === "mcp" && typeof this.loadMCPConnectInfo === "function") {
        this.loadMCPConnectInfo();
      }
      const contextHints = {
        tasks: "日常作业：跟进正在运行的 AI 任务，优先处理标有「待你确认」的阻塞项。",
        inbox: "日常作业：集中查看任务交付、阻塞澄清请求、巡检告警与讨论 @提及。",
        squads: "编排与自动化：管理专家小队花名册、默认队长、技能挂载与固化验收流程。",
        autopilots: "编排与自动化：通过 Cron 定时计划或 Webhook 自动唤醒小队/专家执行巡检。",
        analytics: "洞察与接入：按时间范围与维度分析 Token 消耗、耗时趋势及估算成本。",
        mcp: "洞察与接入：将平台工具与资源通过 MCP 协议接入 Claude Code、Codex CLI 与 Cursor。"
      };
      const hintEl = el("ma-squad-subview-context-hint");
      if (hintEl) hintEl.textContent = contextHints[target] || contextHints.tasks;
      const breadcrumbLabels = {
        tasks: "任务中心",
        inbox: "收件箱",
        squads: "小队编排",
        autopilots: "自动化巡检",
        analytics: "用量与分析",
        mcp: "MCP 接入"
      };
      if (this.activeTab === "squad-tasks" && typeof this.setPageBreadcrumb === "function") {
        this.setPageBreadcrumb([breadcrumbLabels[target] || "任务中心"]);
      }
    },

    refreshCurrentSquadSubview() {
      const target = this.squadTasksSubview || "tasks";
      if (target === "squads" && typeof this.renderAgentSquads === "function") {
        return this.renderAgentSquads();
      }
      if (target === "autopilots" && typeof this.loadAutopilots === "function") {
        return this.loadAutopilots();
      }
      if (target === "inbox" && typeof this.loadInbox === "function") {
        return this.loadInbox();
      }
      if (target === "analytics" && typeof this.loadUsageAnalytics === "function") {
        return this.loadUsageAnalytics();
      }
      if (target === "mcp" && typeof this.loadMCPConnectInfo === "function") {
        return this.loadMCPConnectInfo();
      }
      return this.loadSquadTasks();
    },

    toggleSquadKpiFilter(status) {
      const statusEl = el("ma-squad-tasks-filter-status");
      if (!statusEl) return;
      statusEl.value = statusEl.value === status ? "all" : status;
      this.switchSquadTasksSubview("tasks");
      this.filterSquadTasksTable();
    },

    formatRelativeTime(isoStr) {
      if (!isoStr) return "未知";
      const time = new Date(isoStr).getTime();
      if (!Number.isFinite(time) || time <= 0) return "未知";
      const diffSec = Math.floor((Date.now() - time) / 1000);
      if (diffSec < 60) return "刚刚";
      if (diffSec < 3600) return `${Math.floor(diffSec / 60)}分钟前`;
      if (diffSec < 86400) return `${Math.floor(diffSec / 3600)}小时前`;
      if (diffSec < 7 * 86400) return `${Math.floor(diffSec / 86400)}天前`;
      const d = new Date(time);
      const pad = n => String(n).padStart(2, "0");
      return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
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
      this.squadDraftProfiles = Array.isArray(squad?.member_profiles) ? squad.member_profiles.map(p => ({ ...p, capabilities: Array.isArray(p.capabilities) ? [...p.capabilities] : [] })) : [];
      const dp = squad?.dispatch_policy || {};
      this.squadDraftDefaultCriteria = Array.isArray(dp.default_criteria) ? dp.default_criteria.map(c => ({ ...c })) : [];
      this.squadDraftRoutingRules = Array.isArray(squad?.routing_rules) ? squad.routing_rules.map(r => ({
        ...r,
        keywords: Array.isArray(r.keywords) ? [...r.keywords] : [],
        archive_tags: Array.isArray(r.archive_tags) ? [...r.archive_tags] : [],
        target_agent_ids: Array.isArray(r.target_agent_ids) ? [...r.target_agent_ids] : [],
        target_components: Array.isArray(r.target_components) ? [...r.target_components] : [],
        exclude_agent_ids: Array.isArray(r.exclude_agent_ids) ? [...r.exclude_agent_ids] : []
      })) : [];
      this.squadDraftBlueprints = Array.isArray(squad?.stage_blueprints) ? squad.stage_blueprints.map(bp => ({
        ...bp,
        depends_on: Array.isArray(bp.depends_on) ? [...bp.depends_on] : []
      })) : [];

      this.openModal("modal-squad-editor");
      const editor = el("ma-squad-editor");
      if (editor) editor.hidden = false;
      const titleEl = el("ma-squad-editor-title");
      if (titleEl) titleEl.textContent = squad ? `编辑专家小队：${squad.name}` : "创建专家小队";
      if (el("ma-squad-name")) el("ma-squad-name").value = squad?.name || "";
      if (el("ma-squad-description")) el("ma-squad-description").value = squad?.description || "";
      if (el("ma-squad-workflow-type")) el("ma-squad-workflow-type").value = squad?.workflow_type || "generic";
      if (el("ma-squad-instructions")) el("ma-squad-instructions").value = squad?.instructions || "";
      if (el("ma-squad-report-template")) el("ma-squad-report-template").value = squad?.report_template || "";
      const delivMode = squad?.report_delivery_mode || "inherit";
      if (el("ma-squad-report-delivery-mode")) el("ma-squad-report-delivery-mode").value = delivMode;
      const delivMount = el("ma-squad-delivery-custom-mount");
      if (delivMount && typeof this.renderReportDeliveryPanel === "function") {
        this.renderReportDeliveryPanel(delivMount, "ma-sq-deliv", squad?.report_delivery || null, this.multiAgentConfig?.agents || [], { leaderAgentID: squad?.leader_agent_id || "", onChange: "" });
        delivMount.style.display = delivMode === "custom" ? "block" : "none";
      }
      const schedPol = squad?.scheduling_policy || {};
      if (el("ma-squad-enable-incremental-review")) el("ma-squad-enable-incremental-review").checked = Boolean(schedPol.enable_incremental_review);
      if (el("ma-squad-enable-early-stop")) el("ma-squad-enable-early-stop").checked = Boolean(schedPol.enable_early_stop);
      if (el("ma-squad-enable-fast-path-solo")) el("ma-squad-enable-fast-path-solo").checked = Boolean(schedPol.enable_fast_path_solo);
      if (el("ma-squad-enable-template-reuse")) el("ma-squad-enable-template-reuse").checked = Boolean(schedPol.enable_template_reuse);
      if (el("ma-squad-max-concurrent-members")) el("ma-squad-max-concurrent-members").value = Number(squad?.max_concurrent_members || 0);
      if (el("ma-squad-max-concurrent-jobs")) el("ma-squad-max-concurrent-jobs").value = Number(squad?.max_concurrent_jobs || 0);
      if (el("ma-squad-dispatch-mode")) el("ma-squad-dispatch-mode").value = dp.mode || "leader_free";
      if (el("ma-squad-routing-strategy")) el("ma-squad-routing-strategy").value = dp.routing_strategy || "llm";
      if (el("ma-squad-max-rounds")) el("ma-squad-max-rounds").value = Number(dp.max_rounds || 0);
      if (el("ma-squad-max-assignments-per-round")) el("ma-squad-max-assignments-per-round").value = Number(dp.max_assignments_per_round || 0);
      if (el("ma-squad-max-total-stages")) el("ma-squad-max-total-stages").value = Number(dp.max_total_stages || 0);
      if (el("ma-squad-allow-dynamic-invite")) el("ma-squad-allow-dynamic-invite").checked = dp.allow_dynamic_invite !== false;
      if (el("ma-squad-require-independent-review")) el("ma-squad-require-independent-review").checked = Boolean(dp.require_independent_review);
      const previewResult = el("ma-squad-preview-result");
      if (previewResult) { previewResult.hidden = true; previewResult.replaceChildren(); }
      if (el("ma-squad-visibility")) el("ma-squad-visibility").value = squad?.visibility || "workspace";
      if (el("ma-squad-allowed-users")) el("ma-squad-allowed-users").value = Array.isArray(squad?.allowed_users) ? squad.allowed_users.join(", ") : "";
      if (typeof this.onVisibilitySelectChange === "function") this.onVisibilitySelectChange("ma-squad");
      if (el("ma-squad-editor-message")) el("ma-squad-editor-message").textContent = "";

      const leader = el("ma-squad-leader");
      let leaderID = "";
      let initialMemberIDs = Array.isArray(squad?.member_ids) ? [...squad.member_ids] : [];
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
        leaderID = leader.value;
        this.renderSquadMemberCheckboxes(initialMemberIDs, leaderID);
        if (leaderID && !initialMemberIDs.includes(leaderID)) initialMemberIDs.push(leaderID);
      }
      this.renderSquadMemberProfilesEditor(initialMemberIDs, leaderID);
      this.renderSquadDefaultCriteriaEditor();
      this.renderSquadRoutingRulesEditor();
      this.renderSquadBlueprintsEditor();
      this.updateSquadDispatchModeHint();
      this.updateSquadConfigSectionBadges();
      if (typeof this.renderSquadSkillCheckboxes === "function") {
        this.renderSquadSkillCheckboxes(squad?.skill_ids || []);
      }
      setTimeout(() => {
        const nameInput = el("ma-squad-name");
        if (nameInput) nameInput.focus();
      }, 50);
    },

    onSquadDispatchPolicyChange() {
      this.updateSquadDispatchModeHint();
      this.updateSquadConfigSectionBadges();
    },

    updateSquadDispatchModeHint() {
      const box = el("ma-squad-dispatch-mode-hint");
      if (!box) return;
      const mode = el("ma-squad-dispatch-mode")?.value || "leader_free";
      const strategy = el("ma-squad-routing-strategy")?.value || "llm";
      const bpCount = Array.isArray(this.squadDraftBlueprints) ? this.squadDraftBlueprints.length : 0;
      const ruleCount = Array.isArray(this.squadDraftRoutingRules)
        ? this.squadDraftRoutingRules.filter(r => r && r.enabled !== false).length
        : 0;
      const modeDesc = {
        leader_free: "由队长根据目标与规则自主拆解并分派成员。",
        blueprint_seed: "任务启动时先铺设预设蓝图阶段，后续允许队长按发现动态增补。",
        blueprint_strict: "严格按预设蓝图 DAG 顺序执行，队长仅负责复核与结案。"
      }[mode] || "";
      const stratDesc = {
        llm: "路由交由 LLM 结合成员职责综合决策。",
        rules_first: "优先强制应用命中的条件路由规则，其余部分由 LLM 补全。",
        rules_only: "严格限定在命中的条件路由规则范围内分派。"
      }[strategy] || "";
      let warn = "";
      if ((mode === "blueprint_seed" || mode === "blueprint_strict") && bpCount === 0) {
        warn = " ⚠️ 当前未配置任何「预设阶段流水线蓝图」，请先在下方添加阶段或切回 leader_free。";
      } else if ((strategy === "rules_first" || strategy === "rules_only") && ruleCount === 0) {
        warn = " ⚠️ 当前无启用的「条件路由规则」，策略将难以命中约束。";
      }
      box.textContent = `${modeDesc} ${stratDesc}${warn}`;
      if (box.classList?.toggle) {
        box.classList.toggle("is-warn", Boolean(warn));
      }
    },

    updateSquadConfigSectionBadges() {
      const setBadge = (id, label, configured) => {
        const node = el(id);
        if (!node) return;
        node.textContent = label;
        if (node.classList?.toggle) node.classList.toggle("is-configured", Boolean(configured));
      };
      const picker = el("ma-squad-member-picker");
      const leaderId = el("ma-squad-leader")?.value || "";
      const memberIds = picker ? Array.from(picker.selectedOptions || []).map(o => o.value) : [];
      if (leaderId && !memberIds.includes(leaderId)) memberIds.push(leaderId);
      const profCount = Array.isArray(this.squadDraftProfiles) ? this.squadDraftProfiles.filter(p => p && p.agent_id).length : 0;
      setBadge("ma-squad-member-profiles-badge", profCount > 0 ? `已自定义 ${profCount}/${Math.max(memberIds.length, profCount)} 人` : "未自定义", profCount > 0);

      const mode = el("ma-squad-dispatch-mode")?.value || "leader_free";
      const strategy = el("ma-squad-routing-strategy")?.value || "llm";
      const critCount = Array.isArray(this.squadDraftDefaultCriteria) ? this.squadDraftDefaultCriteria.length : 0;
      const modeLblMap = { leader_free: "自由编排", blueprint_seed: "蓝图起跑", blueprint_strict: "严格蓝图" };
      const dpParts = [];
      if (mode !== "leader_free") dpParts.push(modeLblMap[mode] || mode);
      if (strategy !== "llm") dpParts.push(strategy === "rules_first" ? "规则优先" : "仅按规则");
      if (critCount > 0) dpParts.push(`${critCount} 条固定标准`);
      const dpExtra = (Number(el("ma-squad-max-rounds")?.value || 0) > 0) ||
        (Number(el("ma-squad-max-assignments-per-round")?.value || 0) > 0) ||
        (Number(el("ma-squad-max-total-stages")?.value || 0) > 0) ||
        (el("ma-squad-allow-dynamic-invite") && !el("ma-squad-allow-dynamic-invite").checked) ||
        Boolean(el("ma-squad-require-independent-review")?.checked);
      if (dpParts.length === 0 && dpExtra) dpParts.push("已自定义护栏");
      setBadge("ma-squad-dispatch-policy-badge", dpParts.length ? dpParts.join(" · ") : "默认自由编排", dpParts.length > 0);

      const rules = Array.isArray(this.squadDraftRoutingRules) ? this.squadDraftRoutingRules : [];
      const enRules = rules.filter(r => r && r.enabled !== false).length;
      setBadge("ma-squad-routing-rules-badge", rules.length ? `${enRules} 条启用 / 共 ${rules.length} 条` : "未配置", rules.length > 0);

      const bps = Array.isArray(this.squadDraftBlueprints) ? this.squadDraftBlueprints : [];
      const bpGroups = new Set(bps.map(bp => String(bp?.group || "").trim() || "默认"));
      setBadge("ma-squad-blueprints-badge", bps.length ? `${bps.length} 个阶段 · ${bpGroups.size} 个分组` : "未配置", bps.length > 0);

      const prevRes = el("ma-squad-preview-result");
      setBadge("ma-squad-preview-badge", prevRes && !prevRes.hidden ? "已预览" : "Dry-Run", Boolean(prevRes && !prevRes.hidden));
    },

    onSquadReportDeliveryModeChange() {
      const mode = String(el("ma-squad-report-delivery-mode")?.value || "inherit");
      const mount = el("ma-squad-delivery-custom-mount");
      if (mount) {
        mount.style.display = mode === "custom" ? "block" : "none";
        const leaderID = String(el("ma-squad-leader")?.value || "");
        mount.dataset.leaderAgentId = leaderID;
        if (typeof this.updateReportDeliveryHints === "function") {
          this.updateReportDeliveryHints("ma-sq-deliv");
        }
      }
    },

    onSquadLeaderChange() {
      const leader = el("ma-squad-leader")?.value;
      const picker = el("ma-squad-member-picker");
      const selected = picker ? Array.from(picker.selectedOptions).map(o => o.value) : [];
      if (leader && !selected.includes(leader)) selected.push(leader);
      this.squadDraftProfiles = this.collectSquadMemberProfiles(selected);
      this.squadDraftRoutingRules = this.collectSquadRoutingRules();
      this.squadDraftBlueprints = this.collectSquadBlueprints();
      this.renderSquadMemberCheckboxes(selected, leader);
      this.renderSquadMemberProfilesEditor(selected, leader);
      this.renderSquadRoutingRulesEditor();
      this.renderSquadBlueprintsEditor();
      this.updateSquadConfigSectionBadges();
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
              const currentIds = Array.from(picker.selectedOptions).map(o => o.value);
              if (leaderId && !currentIds.includes(leaderId)) currentIds.push(leaderId);
              this.squadDraftProfiles = this.collectSquadMemberProfiles(currentIds);
              this.squadDraftRoutingRules = this.collectSquadRoutingRules();
              this.squadDraftBlueprints = this.collectSquadBlueprints();
              this.renderSquadMemberProfilesEditor(currentIds, leaderId);
              this.renderSquadRoutingRulesEditor();
              this.renderSquadBlueprintsEditor();
              this.updateSquadConfigSectionBadges();
            }
          };

          card.append(cb, labelSpan, badgeSpan);
          container.append(card);
        }
      });
    },

    parseSquadCSV(raw) {
      return String(raw || "").split(/[,，]/).map(s => s.trim()).filter(Boolean);
    },

    renderSquadMemberProfilesEditor(memberIds, leaderId) {
      const container = el("ma-squad-member-profiles-list");
      if (!container) return;
      container.replaceChildren();
      const ids = Array.from(new Set(memberIds || []));
      if (leaderId && !ids.includes(leaderId)) ids.unshift(leaderId);
      const agents = this.multiAgentConfig?.agents || [];
      const agentName = id => agents.find(a => a.id === id)?.name || id;
      const existing = new Map();
      (Array.isArray(this.squadDraftProfiles) ? this.squadDraftProfiles : []).forEach(p => {
        if (p && p.agent_id) existing.set(p.agent_id, p);
      });
      if (!ids.length) {
        container.append(text("div", "请先勾选小队成员。"));
        return;
      }
      ids.forEach(aid => {
        const p = existing.get(aid) || { agent_id: aid };
        const card = document.createElement("div");
        card.className = "ma-squad-config-item";
        if (card.dataset) card.dataset.agentId = aid;

        const head = document.createElement("div");
        head.className = "ma-squad-config-item-head";
        head.append(text("span", `${aid === leaderId ? "👑 " : "👤 "}${agentName(aid)} (${aid})`));
        card.append(head);

        const grid = document.createElement("div");
        grid.className = "ma-squad-config-grid";

        const roleLabel = document.createElement("label");
        roleLabel.className = "ma-squad-config-field";
        roleLabel.append(text("span", "小队内角色"));
        const roleInput = document.createElement("input");
        roleInput.className = "form-control";
        roleInput.id = `ma-sq-prof-role-${aid}`;
        roleInput.placeholder = "如：主排查 / 复核专家";
        roleInput.value = p.role || "";
        roleInput.oninput = () => { this.squadDraftProfiles = this.collectSquadMemberProfiles(ids); };
        roleLabel.append(roleInput);

        const modeLabel = document.createElement("label");
        modeLabel.className = "ma-squad-config-field";
        modeLabel.append(text("span", "调度模式"));
        const modeSel = document.createElement("select");
        modeSel.className = "form-control";
        modeSel.id = `ma-sq-prof-mode-${aid}`;
        [["auto", "自动 (auto)"], ["required", "必派 (required)"], ["standby", "候补 (standby)"], ["reviewer", "复核者 (reviewer)"]].forEach(([val, lbl]) => {
          const opt = text("option", lbl);
          opt.value = val;
          modeSel.append(opt);
        });
        modeSel.value = p.dispatch_mode || "auto";
        modeSel.onchange = () => { this.squadDraftProfiles = this.collectSquadMemberProfiles(ids); };
        modeLabel.append(modeSel);

        const prioLabel = document.createElement("label");
        prioLabel.className = "ma-squad-config-field";
        prioLabel.append(text("span", "优先级 (0..100)"));
        const prioInput = document.createElement("input");
        prioInput.type = "number";
        prioInput.min = "0";
        prioInput.max = "100";
        prioInput.className = "form-control";
        prioInput.id = `ma-sq-prof-prio-${aid}`;
        prioInput.value = String(Number(p.priority || 0));
        prioInput.oninput = () => { this.squadDraftProfiles = this.collectSquadMemberProfiles(ids); };
        prioLabel.append(prioInput);

        const maxLabel = document.createElement("label");
        maxLabel.className = "ma-squad-config-field";
        maxLabel.append(text("span", "单任务次数上限 (0=不限)"));
        const maxInput = document.createElement("input");
        maxInput.type = "number";
        maxInput.min = "0";
        maxInput.max = "32";
        maxInput.className = "form-control";
        maxInput.id = `ma-sq-prof-max-${aid}`;
        maxInput.value = String(Number(p.max_tasks_per_job || 0));
        maxInput.oninput = () => { this.squadDraftProfiles = this.collectSquadMemberProfiles(ids); };
        maxLabel.append(maxInput);

        const fbLabel = document.createElement("label");
        fbLabel.className = "ma-squad-config-field";
        fbLabel.append(text("span", "小队内备选成员"));
        const fbSel = document.createElement("select");
        fbSel.className = "form-control";
        fbSel.id = `ma-sq-prof-fb-${aid}`;
        const emptyOpt = text("option", "无备选");
        emptyOpt.value = "";
        fbSel.append(emptyOpt);
        ids.filter(other => other !== aid).forEach(other => {
          const opt = text("option", `${agentName(other)} (${other})`);
          opt.value = other;
          fbSel.append(opt);
        });
        fbSel.value = p.fallback_agent_id && p.fallback_agent_id !== aid ? p.fallback_agent_id : "";
        fbSel.onchange = () => { this.squadDraftProfiles = this.collectSquadMemberProfiles(ids); };
        fbLabel.append(fbSel);

        const capLabel = document.createElement("label");
        capLabel.className = "ma-squad-config-field";
        capLabel.append(text("span", "能力标签（逗号分隔）"));
        const capInput = document.createElement("input");
        capInput.className = "form-control";
        capInput.id = `ma-sq-prof-caps-${aid}`;
        capInput.placeholder = "如：osd, io, latency";
        capInput.value = Array.isArray(p.capabilities) ? p.capabilities.join(", ") : "";
        capInput.oninput = () => { this.squadDraftProfiles = this.collectSquadMemberProfiles(ids); };
        capLabel.append(capInput);

        grid.append(roleLabel, modeLabel, prioLabel, maxLabel, fbLabel, capLabel);
        card.append(grid);

        const respLabel = document.createElement("label");
        respLabel.className = "ma-squad-config-field";
        respLabel.append(text("span", "小队内专属职责补充（可选）"));
        const respInput = document.createElement("textarea");
        respInput.rows = 2;
        respInput.className = "form-control";
        respInput.id = `ma-sq-prof-resp-${aid}`;
        respInput.placeholder = "仅在本小队内注入给队长分派参考的职责边界说明";
        respInput.value = p.responsibility || "";
        respInput.oninput = () => { this.squadDraftProfiles = this.collectSquadMemberProfiles(ids); };
        respLabel.append(respInput);
        card.append(respLabel);

        container.append(card);
      });
    },

    collectSquadMemberProfiles(memberIds) {
      const ids = Array.from(new Set(memberIds || []));
      const prevMap = new Map();
      (Array.isArray(this.squadDraftProfiles) ? this.squadDraftProfiles : []).forEach(p => {
        if (p && p.agent_id) prevMap.set(p.agent_id, p);
      });
      const out = [];
      ids.forEach(aid => {
        const roleEl = el(`ma-sq-prof-role-${aid}`);
        const prev = prevMap.get(aid) || {};
        const role = roleEl ? roleEl.value.trim() : (prev.role || "");
        const modeEl = el(`ma-sq-prof-mode-${aid}`);
        const dispatchMode = modeEl ? modeEl.value : (prev.dispatch_mode || "");
        const prioEl = el(`ma-sq-prof-prio-${aid}`);
        const priority = prioEl ? Math.max(0, Math.min(100, parseInt(prioEl.value || "0", 10) || 0)) : Number(prev.priority || 0);
        const maxEl = el(`ma-sq-prof-max-${aid}`);
        const maxTasks = maxEl ? Math.max(0, Math.min(32, parseInt(maxEl.value || "0", 10) || 0)) : Number(prev.max_tasks_per_job || 0);
        const fbEl = el(`ma-sq-prof-fb-${aid}`);
        const fb = fbEl ? fbEl.value : (prev.fallback_agent_id || "");
        const capEl = el(`ma-sq-prof-caps-${aid}`);
        const caps = capEl ? this.parseSquadCSV(capEl.value) : (Array.isArray(prev.capabilities) ? prev.capabilities : []);
        const respEl = el(`ma-sq-prof-resp-${aid}`);
        const resp = respEl ? respEl.value.trim() : (prev.responsibility || "");
        const hasValue = role || resp || caps.length || (dispatchMode && dispatchMode !== "auto") || priority > 0 || maxTasks > 0 || fb;
        if (hasValue) {
          const item = { agent_id: aid };
          if (role) item.role = role;
          if (resp) item.responsibility = resp;
          if (caps.length) item.capabilities = caps;
          if (dispatchMode && dispatchMode !== "auto") item.dispatch_mode = dispatchMode;
          if (priority > 0) item.priority = priority;
          if (fb && fb !== aid && ids.includes(fb)) item.fallback_agent_id = fb;
          if (maxTasks > 0) item.max_tasks_per_job = maxTasks;
          out.push(item);
        }
      });
      return out;
    },

    renderSquadDefaultCriteriaEditor() {
      const container = el("ma-squad-default-criteria-list");
      if (!container) return;
      container.replaceChildren();
      const list = Array.isArray(this.squadDraftDefaultCriteria) ? this.squadDraftDefaultCriteria : [];
      if (!list.length) {
        const empty = text("div", "未配置固定验收标准（任务首轮由队长动态规划）。");
        empty.style.fontSize = "11.5px";
        empty.style.color = "var(--text-muted)";
        container.append(empty);
        this.updateSquadConfigSectionBadges();
        return;
      }
      list.forEach((c, idx) => {
        const card = document.createElement("div");
        card.className = "ma-squad-config-item";
        const head = document.createElement("div");
        head.className = "ma-squad-config-item-head";
        head.append(text("span", `标准 #${idx + 1}`));
        const delBtn = button("移除", () => {
          this.squadDraftDefaultCriteria = this.collectSquadDefaultCriteria();
          this.squadDraftDefaultCriteria.splice(idx, 1);
          this.renderSquadDefaultCriteriaEditor();
        });
        delBtn.className = "btn btn-secondary btn-xs";
        head.append(delBtn);
        card.append(head);

        const grid = document.createElement("div");
        grid.className = "ma-squad-config-grid";

        const idLbl = document.createElement("label");
        idLbl.className = "ma-squad-config-field";
        idLbl.append(text("span", "ID（如 C1）"));
        const idIn = document.createElement("input");
        idIn.className = "form-control";
        idIn.id = `ma-sq-crit-id-${idx}`;
        idIn.value = c.id || `C${idx + 1}`;
        idIn.oninput = () => { this.squadDraftDefaultCriteria[idx].id = idIn.value.trim(); };
        idLbl.append(idIn);

        const descLbl = document.createElement("label");
        descLbl.className = "ma-squad-config-field";
        descLbl.append(text("span", "可观察目标"));
        const descIn = document.createElement("input");
        descIn.className = "form-control";
        descIn.id = `ma-sq-crit-desc-${idx}`;
        descIn.value = c.description || "";
        descIn.oninput = () => { this.squadDraftDefaultCriteria[idx].description = descIn.value; };
        descLbl.append(descIn);

        const verLbl = document.createElement("label");
        verLbl.className = "ma-squad-config-field";
        verLbl.append(text("span", "验证方法"));
        const verIn = document.createElement("input");
        verIn.className = "form-control";
        verIn.id = `ma-sq-crit-ver-${idx}`;
        verIn.value = c.verification || "";
        verIn.oninput = () => { this.squadDraftDefaultCriteria[idx].verification = verIn.value; };
        verLbl.append(verIn);

        grid.append(idLbl, descLbl, verLbl);
        card.append(grid);
        container.append(card);
      });
      this.updateSquadConfigSectionBadges();
    },

    addSquadDefaultCriterion() {
      this.squadDraftDefaultCriteria = this.collectSquadDefaultCriteria();
      if (this.squadDraftDefaultCriteria.length >= 12) return;
      const next = this.squadDraftDefaultCriteria.length + 1;
      this.squadDraftDefaultCriteria.push({ id: `C${next}`, description: "", verification: "" });
      this.renderSquadDefaultCriteriaEditor();
    },

    collectSquadDefaultCriteria() {
      const list = Array.isArray(this.squadDraftDefaultCriteria) ? this.squadDraftDefaultCriteria : [];
      return list.map((c, idx) => {
        const idEl = el(`ma-sq-crit-id-${idx}`);
        const descEl = el(`ma-sq-crit-desc-${idx}`);
        const verEl = el(`ma-sq-crit-ver-${idx}`);
        return {
          id: (idEl ? idEl.value : (c.id || "")).trim(),
          description: (descEl ? descEl.value : (c.description || "")).trim(),
          verification: (verEl ? verEl.value : (c.verification || "")).trim()
        };
      });
    },

    renderSquadRoutingRulesEditor() {
      const container = el("ma-squad-routing-rules-list");
      if (!container) return;
      container.replaceChildren();
      const list = Array.isArray(this.squadDraftRoutingRules) ? this.squadDraftRoutingRules : [];
      if (!list.length) {
        const empty = text("div", "暂无条件路由规则。");
        empty.style.fontSize = "11.5px";
        empty.style.color = "var(--text-muted)";
        container.append(empty);
        this.updateSquadDispatchModeHint();
        this.updateSquadConfigSectionBadges();
        return;
      }

      const picker = el("ma-squad-member-picker");
      const leaderId = el("ma-squad-leader")?.value || "";
      const memberIds = Array.from(new Set(
        (picker ? Array.from(picker.selectedOptions || []).map(o => o.value) : [])
          .concat(leaderId ? [leaderId] : [])
          .filter(Boolean)
      ));
      const agents = this.multiAgentConfig?.agents || [];
      const agentName = id => agents.find(a => a.id === id)?.name || id;
      const bpGroups = Array.from(new Set(
        (Array.isArray(this.squadDraftBlueprints) ? this.squadDraftBlueprints : [])
          .map(bp => String(bp?.group || "").trim())
          .filter(Boolean)
      ));

      list.forEach((r, idx) => {
        const card = document.createElement("div");
        card.className = "ma-squad-config-item";
        const head = document.createElement("div");
        head.className = "ma-squad-config-item-head";
        head.append(text("span", `规则 #${idx + 1}: ${r.name || r.id || "未命名"}`));
        const delBtn = button("移除", () => {
          this.squadDraftRoutingRules = this.collectSquadRoutingRules();
          this.squadDraftRoutingRules.splice(idx, 1);
          this.renderSquadRoutingRulesEditor();
        });
        delBtn.className = "btn btn-secondary btn-xs";
        head.append(delBtn);
        card.append(head);

        const mkFieldPair = (labelTxt, id, val, type = "text", placeholder = "") => {
          const lbl = document.createElement("label");
          lbl.className = "ma-squad-config-field";
          lbl.append(text("span", labelTxt));
          const inp = document.createElement("input");
          inp.type = type;
          inp.className = "form-control";
          inp.id = id;
          inp.placeholder = placeholder;
          inp.value = val ?? "";
          lbl.append(inp);
          return { lbl, inp };
        };
        const mkField = (labelTxt, id, val, type = "text", placeholder = "") => mkFieldPair(labelTxt, id, val, type, placeholder).lbl;

        const mkToggle = (labelTxt, id, checked, titleTxt = "", onToggle = null) => {
          const lbl = document.createElement("label");
          lbl.className = "ma-squad-config-toggle";
          if (titleTxt) lbl.title = titleTxt;
          const inp = document.createElement("input");
          inp.type = "checkbox";
          inp.id = id;
          inp.checked = Boolean(checked);
          inp.onchange = () => {
            if (typeof onToggle === "function") onToggle(Boolean(inp.checked));
          };
          lbl.append(inp, text("span", labelTxt));
          return lbl;
        };

        const sub0 = document.createElement("div");
        sub0.className = "ma-squad-config-subhead";
        sub0.textContent = "基础信息与开关";
        const g1 = document.createElement("div");
        g1.className = "ma-squad-config-grid";
        g1.append(
          mkField("规则名称", `ma-sq-rule-name-${idx}`, r.name || ""),
          mkField("优先级（越大越优先）", `ma-sq-rule-prio-${idx}`, Number(r.priority || 0), "number"),
          mkField("规则 ID", `ma-sq-rule-id-${idx}`, r.id || `rule-${idx + 1}`)
        );
        const toggleRow = document.createElement("div");
        toggleRow.className = "ma-squad-config-toggle-row";
        toggleRow.append(
          mkToggle("启用规则", `ma-sq-rule-en-${idx}`, r.enabled !== false, "关闭后本规则不参与路由评估", checked => {
            if (this.squadDraftRoutingRules[idx]) this.squadDraftRoutingRules[idx].enabled = checked;
            this.updateSquadDispatchModeHint();
            this.updateSquadConfigSectionBadges();
          }),
          mkToggle("强约束 (Enforce)", `ma-sq-rule-enforce-${idx}`, Boolean(r.enforce), "命中后作为硬约束强制应用目标/排除成员"),
          mkToggle("强制直降 Solo", `ma-sq-rule-solo-${idx}`, Boolean(r.force_fast_path_solo), "命中后跳过多成员协作，直降为单专家快速通道")
        );

        const sub1 = document.createElement("div");
        sub1.className = "ma-squad-config-subhead";
        sub1.textContent = "① 触发条件（满足任一或组合匹配）";
        const g2 = document.createElement("div");
        g2.className = "ma-squad-config-grid";
        g2.append(
          mkField("关键词（逗号分隔）", `ma-sq-rule-kw-${idx}`, Array.isArray(r.keywords) ? r.keywords.join(", ") : "", "text", "如：osd, timeout"),
          mkField("正则（RE2）", `ma-sq-rule-rx-${idx}`, r.regex || "", "text", "可选正则匹配"),
          mkField("归档标签（逗号分隔）", `ma-sq-rule-tags-${idx}`, Array.isArray(r.archive_tags) ? r.archive_tags.join(", ") : "", "text", "如：ceph, prod")
        );

        const sub2 = document.createElement("div");
        sub2.className = "ma-squad-config-subhead";
        sub2.textContent = "② 命中后执行动作（点击下方标签快速勾选）";

        const targetsPair = mkFieldPair("目标成员 ID（逗号分隔）", `ma-sq-rule-targets-${idx}`, Array.isArray(r.target_agent_ids) ? r.target_agent_ids.join(", ") : "");
        const excludesPair = mkFieldPair("排除成员 ID（逗号分隔）", `ma-sq-rule-excludes-${idx}`, Array.isArray(r.exclude_agent_ids) ? r.exclude_agent_ids.join(", ") : "");
        const compsLbl = mkField("目标组件（逗号分隔）", `ma-sq-rule-comps-${idx}`, Array.isArray(r.target_components) ? r.target_components.join(", ") : "");
        const presetPair = mkFieldPair("切换蓝图分组", `ma-sq-rule-preset-${idx}`, r.stage_preset_id || "", "text", "可选分组名");

        const targetsLbl = targetsPair.lbl;
        const excludesLbl = excludesPair.lbl;
        const presetLbl = presetPair.lbl;
        const targetInput = targetsPair.inp;
        const excludeInput = excludesPair.inp;
        const presetInput = presetPair.inp;

        const syncChipStates = (tChips, eChips) => {
          const tSet = new Set(this.parseSquadCSV(targetInput ? targetInput.value : ""));
          const eSet = new Set(this.parseSquadCSV(excludeInput ? excludeInput.value : ""));
          tChips.forEach(({ id, btn }) => {
            if (btn.classList?.toggle) btn.classList.toggle("is-selected", tSet.has(id));
          });
          eChips.forEach(({ id, btn }) => {
            if (btn.classList?.toggle) btn.classList.toggle("is-excluded", eSet.has(id));
          });
        };

        if (memberIds.length > 0) {
          const tPicker = document.createElement("div");
          tPicker.className = "ma-squad-chip-picker";
          const ePicker = document.createElement("div");
          ePicker.className = "ma-squad-chip-picker";
          const tChips = [];
          const eChips = [];

          memberIds.forEach(aid => {
            const labelStr = `${agentName(aid)} (${aid})`;
            const tBtn = document.createElement("button");
            tBtn.type = "button";
            tBtn.className = "ma-squad-pick-chip";
            tBtn.textContent = labelStr;
            tBtn.onclick = () => {
              const cur = new Set(this.parseSquadCSV(targetInput ? targetInput.value : ""));
              const opp = new Set(this.parseSquadCSV(excludeInput ? excludeInput.value : ""));
              if (cur.has(aid)) cur.delete(aid);
              else {
                cur.add(aid);
                opp.delete(aid);
              }
              if (targetInput) targetInput.value = Array.from(cur).join(", ");
              if (excludeInput) excludeInput.value = Array.from(opp).join(", ");
              syncChipStates(tChips, eChips);
            };
            tChips.push({ id: aid, btn: tBtn });
            tPicker.append(tBtn);

            const eBtn = document.createElement("button");
            eBtn.type = "button";
            eBtn.className = "ma-squad-pick-chip";
            eBtn.textContent = labelStr;
            eBtn.onclick = () => {
              const cur = new Set(this.parseSquadCSV(excludeInput ? excludeInput.value : ""));
              const opp = new Set(this.parseSquadCSV(targetInput ? targetInput.value : ""));
              if (cur.has(aid)) cur.delete(aid);
              else {
                cur.add(aid);
                opp.delete(aid);
              }
              if (excludeInput) excludeInput.value = Array.from(cur).join(", ");
              if (targetInput) targetInput.value = Array.from(opp).join(", ");
              syncChipStates(tChips, eChips);
            };
            eChips.push({ id: aid, btn: eBtn });
            ePicker.append(eBtn);
          });

          if (targetInput) targetInput.oninput = () => syncChipStates(tChips, eChips);
          if (excludeInput) excludeInput.oninput = () => syncChipStates(tChips, eChips);
          targetsLbl.append(tPicker);
          excludesLbl.append(ePicker);
          syncChipStates(tChips, eChips);
        }

        if (bpGroups.length > 0 && presetInput) {
          const gPicker = document.createElement("div");
          gPicker.className = "ma-squad-chip-picker";
          const gChips = [];
          const syncGroupChips = () => {
            const val = presetInput.value.trim();
            gChips.forEach(({ g, btn }) => {
              if (btn.classList?.toggle) btn.classList.toggle("is-selected", val === g);
            });
          };
          bpGroups.forEach(g => {
            const gBtn = document.createElement("button");
            gBtn.type = "button";
            gBtn.className = "ma-squad-pick-chip";
            gBtn.textContent = g;
            gBtn.onclick = () => {
              presetInput.value = presetInput.value.trim() === g ? "" : g;
              syncGroupChips();
            };
            gChips.push({ g, btn: gBtn });
            gPicker.append(gBtn);
          });
          presetInput.oninput = syncGroupChips;
          presetLbl.append(gPicker);
          syncGroupChips();
        }

        const g3 = document.createElement("div");
        g3.className = "ma-squad-config-grid";
        g3.append(targetsLbl, excludesLbl, compsLbl, presetLbl);
        const extra = mkField("命中补充指引（可选）", `ma-sq-rule-extra-${idx}`, r.extra_instructions || "");
        card.append(sub0, g1, toggleRow, sub1, g2, sub2, g3, extra);
        container.append(card);
      });
      this.updateSquadDispatchModeHint();
      this.updateSquadConfigSectionBadges();
    },

    addSquadRoutingRule() {
      this.squadDraftRoutingRules = this.collectSquadRoutingRules();
      if (this.squadDraftRoutingRules.length >= 32) return;
      const next = this.squadDraftRoutingRules.length + 1;
      this.squadDraftRoutingRules.push({
        id: `rule-${next}`,
        name: `路由规则 ${next}`,
        enabled: true,
        priority: 10,
        keywords: [],
        archive_tags: [],
        target_agent_ids: [],
        target_components: [],
        exclude_agent_ids: [],
        enforce: false,
        force_fast_path_solo: false
      });
      this.renderSquadRoutingRulesEditor();
    },

    collectSquadRoutingRules() {
      const list = Array.isArray(this.squadDraftRoutingRules) ? this.squadDraftRoutingRules : [];
      return list.map((r, idx) => {
        const idEl = el(`ma-sq-rule-id-${idx}`);
        const nameEl = el(`ma-sq-rule-name-${idx}`);
        const prioEl = el(`ma-sq-rule-prio-${idx}`);
        const enEl = el(`ma-sq-rule-en-${idx}`);
        const kwEl = el(`ma-sq-rule-kw-${idx}`);
        const rxEl = el(`ma-sq-rule-rx-${idx}`);
        const tagsEl = el(`ma-sq-rule-tags-${idx}`);
        const presetEl = el(`ma-sq-rule-preset-${idx}`);
        const targetsEl = el(`ma-sq-rule-targets-${idx}`);
        const excludesEl = el(`ma-sq-rule-excludes-${idx}`);
        const compsEl = el(`ma-sq-rule-comps-${idx}`);
        const enforceEl = el(`ma-sq-rule-enforce-${idx}`);
        const soloEl = el(`ma-sq-rule-solo-${idx}`);
        const extraEl = el(`ma-sq-rule-extra-${idx}`);
        const out = {
          id: (idEl ? idEl.value : (r.id || "")).trim(),
          name: (nameEl ? nameEl.value : (r.name || "")).trim(),
          enabled: enEl ? Boolean(enEl.checked) : Boolean(r.enabled),
          priority: prioEl ? (parseInt(prioEl.value || "0", 10) || 0) : Number(r.priority || 0)
        };
        const kw = kwEl ? this.parseSquadCSV(kwEl.value) : (r.keywords || []);
        const rx = (rxEl ? rxEl.value : (r.regex || "")).trim();
        const tags = tagsEl ? this.parseSquadCSV(tagsEl.value) : (r.archive_tags || []);
        const targets = targetsEl ? this.parseSquadCSV(targetsEl.value) : (r.target_agent_ids || []);
        const excludes = excludesEl ? this.parseSquadCSV(excludesEl.value) : (r.exclude_agent_ids || []);
        const comps = compsEl ? this.parseSquadCSV(compsEl.value) : (r.target_components || []);
        const preset = (presetEl ? presetEl.value : (r.stage_preset_id || "")).trim();
        const extra = (extraEl ? extraEl.value : (r.extra_instructions || "")).trim();
        if (kw.length) out.keywords = kw;
        if (rx) out.regex = rx;
        if (tags.length) out.archive_tags = tags;
        if (targets.length) out.target_agent_ids = targets;
        if (excludes.length) out.exclude_agent_ids = excludes;
        if (comps.length) out.target_components = comps;
        if (preset) out.stage_preset_id = preset;
        if (enforceEl ? Boolean(enforceEl.checked) : Boolean(r.enforce)) out.enforce = true;
        if (soloEl ? Boolean(soloEl.checked) : Boolean(r.force_fast_path_solo)) out.force_fast_path_solo = true;
        if (extra) out.extra_instructions = extra;
        return out;
      });
    },

    renderSquadBlueprintsEditor() {
      const container = el("ma-squad-blueprints-list");
      if (!container) return;
      container.replaceChildren();
      const list = Array.isArray(this.squadDraftBlueprints) ? this.squadDraftBlueprints : [];
      if (!list.length) {
        const empty = text("div", "暂无预设阶段蓝图。");
        empty.style.fontSize = "11.5px";
        empty.style.color = "var(--text-muted)";
        container.append(empty);
        this.updateSquadDispatchModeHint();
        this.updateSquadConfigSectionBadges();
        return;
      }
      const picker = el("ma-squad-member-picker");
      const memberIds = picker ? Array.from(picker.selectedOptions || []).map(o => o.value) : [];
      const agents = this.multiAgentConfig?.agents || [];
      const agentOptions = memberIds.length ? memberIds : agents.map(a => a.id);

      list.forEach((bp, idx) => {
        const card = document.createElement("div");
        card.className = "ma-squad-config-item";
        const head = document.createElement("div");
        head.className = "ma-squad-config-item-head";
        head.append(text("span", `阶段 #${idx + 1}: ${bp.id || "stage"}`));
        const delBtn = button("移除", () => {
          this.squadDraftBlueprints = this.collectSquadBlueprints();
          this.squadDraftBlueprints.splice(idx, 1);
          this.renderSquadBlueprintsEditor();
          this.squadDraftRoutingRules = this.collectSquadRoutingRules();
          this.renderSquadRoutingRulesEditor();
        });
        delBtn.className = "btn btn-secondary btn-xs";
        head.append(delBtn);
        card.append(head);

        const g1 = document.createElement("div");
        g1.className = "ma-squad-config-grid";

        const mkField = (labelTxt, elNode) => {
          const lbl = document.createElement("label");
          lbl.className = "ma-squad-config-field";
          lbl.append(text("span", labelTxt), elNode);
          return lbl;
        };

        const idIn = document.createElement("input");
        idIn.className = "form-control";
        idIn.id = `ma-sq-bp-id-${idx}`;
        idIn.value = bp.id || `stage-${idx + 1}`;
        idIn.oninput = () => {
          if (this.squadDraftBlueprints[idx]) this.squadDraftBlueprints[idx].id = idIn.value.trim();
        };

        const grpIn = document.createElement("input");
        grpIn.className = "form-control";
        grpIn.id = `ma-sq-bp-grp-${idx}`;
        grpIn.placeholder = "留空=默认分组";
        grpIn.value = bp.group || "";
        grpIn.oninput = () => {
          if (this.squadDraftBlueprints[idx]) this.squadDraftBlueprints[idx].group = grpIn.value.trim();
          this.updateSquadConfigSectionBadges();
        };

        const titleIn = document.createElement("input");
        titleIn.className = "form-control";
        titleIn.id = `ma-sq-bp-title-${idx}`;
        titleIn.value = bp.title || "";

        const agentSel = document.createElement("select");
        agentSel.className = "form-control";
        agentSel.id = `ma-sq-bp-agent-${idx}`;
        agentOptions.forEach(aid => {
          const found = agents.find(a => a.id === aid);
          const opt = text("option", `${found?.name || aid} (${aid})`);
          opt.value = aid;
          agentSel.append(opt);
        });
        if (bp.agent_id && !agentOptions.includes(bp.agent_id)) {
          const opt = text("option", bp.agent_id);
          opt.value = bp.agent_id;
          agentSel.append(opt);
        }
        agentSel.value = bp.agent_id || agentOptions[0] || "";

        const compIn = document.createElement("input");
        compIn.className = "form-control";
        compIn.id = `ma-sq-bp-comp-${idx}`;
        compIn.placeholder = "可选组件名";
        compIn.value = bp.component || "";

        const depsIn = document.createElement("input");
        depsIn.className = "form-control";
        depsIn.id = `ma-sq-bp-deps-${idx}`;
        depsIn.placeholder = "同组阶段 ID（逗号分隔）";
        depsIn.value = Array.isArray(bp.depends_on) ? bp.depends_on.join(", ") : "";
        const depsField = mkField("前置依赖 ID", depsIn);

        const curGroup = String(bp.group || "").trim();
        const curStageId = String(bp.id || "").trim();
        const peerStageIds = list
          .filter((other, oIdx) => oIdx !== idx && String(other?.group || "").trim() === curGroup)
          .map(other => String(other?.id || "").trim())
          .filter(sid => sid && sid !== curStageId);
        if (peerStageIds.length > 0) {
          const depPicker = document.createElement("div");
          depPicker.className = "ma-squad-chip-picker";
          const depChips = [];
          const syncDepChips = () => {
            const dSet = new Set(this.parseSquadCSV(depsIn.value));
            depChips.forEach(({ sid, btn }) => {
              if (btn.classList?.toggle) btn.classList.toggle("is-selected", dSet.has(sid));
            });
          };
          peerStageIds.forEach(sid => {
            const btn = document.createElement("button");
            btn.type = "button";
            btn.className = "ma-squad-pick-chip";
            btn.textContent = sid;
            btn.onclick = () => {
              const cur = new Set(this.parseSquadCSV(depsIn.value));
              if (cur.has(sid)) cur.delete(sid);
              else cur.add(sid);
              depsIn.value = Array.from(cur).join(", ");
              syncDepChips();
            };
            depChips.push({ sid, btn });
            depPicker.append(btn);
          });
          depsIn.oninput = syncDepChips;
          depsField.append(depPicker);
          syncDepChips();
        }

        const optLbl = document.createElement("label");
        optLbl.className = "ma-squad-config-toggle";
        optLbl.title = "勾选后该阶段失败不会阻塞主流程结案";
        const optIn = document.createElement("input");
        optIn.type = "checkbox";
        optIn.id = `ma-sq-bp-opt-${idx}`;
        optIn.checked = Boolean(bp.optional);
        optLbl.append(optIn, text("span", "可选阶段（失败不阻塞主流程）"));
        const optRow = document.createElement("div");
        optRow.className = "ma-squad-config-toggle-row";
        optRow.append(optLbl);

        g1.append(
          mkField("阶段 ID", idIn),
          mkField("分组 (Group)", grpIn),
          mkField("阶段标题", titleIn),
          mkField("执行成员", agentSel),
          mkField("组件", compIn),
          depsField
        );

        const instIn = document.createElement("textarea");
        instIn.rows = 2;
        instIn.className = "form-control";
        instIn.id = `ma-sq-bp-inst-${idx}`;
        instIn.placeholder = "阶段执行指令（支持 {{title}} / {{description}} / {{archive_id}}）";
        instIn.value = bp.instructions || "";

        card.append(g1, optRow, mkField("阶段指令模板", instIn));
        container.append(card);
      });
      this.updateSquadDispatchModeHint();
      this.updateSquadConfigSectionBadges();
    },

    addSquadBlueprintStage() {
      this.squadDraftBlueprints = this.collectSquadBlueprints();
      if (this.squadDraftBlueprints.length >= 32) return;
      const picker = el("ma-squad-member-picker");
      const firstMember = picker && picker.selectedOptions && picker.selectedOptions[0] ? picker.selectedOptions[0].value : (el("ma-squad-leader")?.value || "");
      const next = this.squadDraftBlueprints.length + 1;
      this.squadDraftBlueprints.push({
        id: `stage-${next}`,
        group: "",
        title: `阶段 ${next}`,
        agent_id: firstMember,
        component: "",
        instructions: "请基于任务 {{title}} 开展分析并输出完整证据与结论。",
        depends_on: [],
        optional: false
      });
      this.renderSquadBlueprintsEditor();
    },

    collectSquadBlueprints() {
      const list = Array.isArray(this.squadDraftBlueprints) ? this.squadDraftBlueprints : [];
      return list.map((bp, idx) => {
        const idEl = el(`ma-sq-bp-id-${idx}`);
        const grpEl = el(`ma-sq-bp-grp-${idx}`);
        const titleEl = el(`ma-sq-bp-title-${idx}`);
        const agentEl = el(`ma-sq-bp-agent-${idx}`);
        const compEl = el(`ma-sq-bp-comp-${idx}`);
        const depsEl = el(`ma-sq-bp-deps-${idx}`);
        const optEl = el(`ma-sq-bp-opt-${idx}`);
        const instEl = el(`ma-sq-bp-inst-${idx}`);
        const deps = depsEl ? this.parseSquadCSV(depsEl.value) : (bp.depends_on || []);
        const grp = (grpEl ? grpEl.value : (bp.group || "")).trim();
        const comp = (compEl ? compEl.value : (bp.component || "")).trim();
        const item = {
          id: (idEl ? idEl.value : (bp.id || "")).trim(),
          title: (titleEl ? titleEl.value : (bp.title || "")).trim(),
          agent_id: (agentEl ? agentEl.value : (bp.agent_id || "")).trim(),
          instructions: (instEl ? instEl.value : (bp.instructions || "")).trim()
        };
        if (grp) item.group = grp;
        if (comp) item.component = comp;
        if (deps.length) item.depends_on = deps;
        if (optEl ? Boolean(optEl.checked) : Boolean(bp.optional)) item.optional = true;
        return item;
      });
    },

    buildSquadDraftFromEditor() {
      const leader = el("ma-squad-leader")?.value || "";
      const name = el("ma-squad-name")?.value?.trim() || "";
      const workflowType = el("ma-squad-workflow-type")?.value || "generic";
      const picker = el("ma-squad-member-picker");
      const ids = picker ? Array.from(picker.selectedOptions || []).map(option => option.value) : [];
      if (leader && !ids.includes(leader)) ids.push(leader);
      const squadSkillSelect = el("ma-squad-skills");
      const squadSkillIDs = squadSkillSelect ? Array.from(squadSkillSelect.selectedOptions || []).map(o => o.value) : [];
      const squadVisibility = el("ma-squad-visibility")?.value || "workspace";
      const squadAllowedRaw = el("ma-squad-allowed-users")?.value || "";
      const squadAllowedUsers = squadAllowedRaw.split(",").map(s => s.trim()).filter(Boolean);
      const schedulingPolicy = {
        enable_incremental_review: Boolean(el("ma-squad-enable-incremental-review")?.checked),
        enable_early_stop: Boolean(el("ma-squad-enable-early-stop")?.checked),
        enable_fast_path_solo: Boolean(el("ma-squad-enable-fast-path-solo")?.checked),
        enable_template_reuse: Boolean(el("ma-squad-enable-template-reuse")?.checked)
      };
      const maxConcurrentMembers = Math.max(0, Math.min(128, parseInt(el("ma-squad-max-concurrent-members")?.value || "0", 10) || 0));
      const maxConcurrentJobs = Math.max(0, Math.min(128, parseInt(el("ma-squad-max-concurrent-jobs")?.value || "0", 10) || 0));

      const memberProfiles = this.collectSquadMemberProfiles(ids);
      const defaultCriteria = this.collectSquadDefaultCriteria();
      const routingRules = this.collectSquadRoutingRules();
      const stageBlueprints = this.collectSquadBlueprints();

      const dpMode = el("ma-squad-dispatch-mode")?.value || "leader_free";
      const dpStrategy = el("ma-squad-routing-strategy")?.value || "llm";
      const dpMaxRounds = Math.max(0, Math.min(32, parseInt(el("ma-squad-max-rounds")?.value || "0", 10) || 0));
      const dpMaxAssign = Math.max(0, Math.min(32, parseInt(el("ma-squad-max-assignments-per-round")?.value || "0", 10) || 0));
      const dpMaxStages = Math.max(0, Math.min(128, parseInt(el("ma-squad-max-total-stages")?.value || "0", 10) || 0));
      const allowInviteEl = el("ma-squad-allow-dynamic-invite");
      const dpAllowInvite = allowInviteEl ? Boolean(allowInviteEl.checked) : true;
      const dpReqReview = Boolean(el("ma-squad-require-independent-review")?.checked);

      const reportDelivMode = String(el("ma-squad-report-delivery-mode")?.value || "inherit").trim();
      const squad = {
        id: this.squadEditingID || `squad-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`,
        name,
        description: el("ma-squad-description")?.value?.trim() || "",
        workflow_type: workflowType,
        instructions: el("ma-squad-instructions")?.value || "",
        report_template: String(el("ma-squad-report-template")?.value || "").trim(),
        report_delivery_mode: reportDelivMode,
        member_ids: ids,
        leader_agent_id: leader,
        skill_ids: squadSkillIDs,
        scheduling_policy: schedulingPolicy,
        max_concurrent_members: maxConcurrentMembers,
        max_concurrent_jobs: maxConcurrentJobs,
        visibility: squadVisibility,
        allowed_users: squadVisibility === "restricted" ? squadAllowedUsers : []
      };
      if (reportDelivMode === "custom" && typeof this.readReportDeliveryPanel === "function") {
        const sqDeliv = this.readReportDeliveryPanel("ma-sq-deliv");
        if (sqDeliv) {
          if (sqDeliv.enabled && !sqDeliv.reporter_agent_id) {
            if (el("ma-squad-editor-message")) el("ma-squad-editor-message").textContent = "已启用本小队专职报告员，请选择报告撰写智能体。";
            return;
          }
          squad.report_delivery = sqDeliv;
        }
      }
      if (memberProfiles.length) squad.member_profiles = memberProfiles;
      if (routingRules.length) squad.routing_rules = routingRules;
      if (stageBlueprints.length) squad.stage_blueprints = stageBlueprints;
      const hasDispatchPolicy = dpMode !== "leader_free" || dpStrategy !== "llm" || dpMaxRounds > 0 || dpMaxAssign > 0 || dpMaxStages > 0 || !dpAllowInvite || dpReqReview || defaultCriteria.length > 0;
      if (hasDispatchPolicy) {
        const dpObj = {};
        if (dpMode && dpMode !== "leader_free") dpObj.mode = dpMode;
        if (dpStrategy && dpStrategy !== "llm") dpObj.routing_strategy = dpStrategy;
        if (dpMaxRounds > 0) dpObj.max_rounds = dpMaxRounds;
        if (dpMaxAssign > 0) dpObj.max_assignments_per_round = dpMaxAssign;
        if (dpMaxStages > 0) dpObj.max_total_stages = dpMaxStages;
        if (!dpAllowInvite) dpObj.allow_dynamic_invite = false;
        if (dpReqReview) dpObj.require_independent_review = true;
        if (defaultCriteria.length) dpObj.default_criteria = defaultCriteria;
        squad.dispatch_policy = dpObj;
      }
      return squad;
    },

    async previewSquadDispatch() {
      const box = el("ma-squad-preview-result");
      if (!box) return;
      box.hidden = false;
      box.replaceChildren(text("div", "正在运行路由模拟预览..."));
      const squadDraft = this.buildSquadDraftFromEditor();
      const targetId = encodeURIComponent(this.squadEditingID || "draft");
      const reqBody = {
        title: el("ma-squad-preview-title")?.value?.trim() || "示例任务",
        description: el("ma-squad-preview-desc")?.value?.trim() || "",
        archive_tags: this.parseSquadCSV(el("ma-squad-preview-tags")?.value || ""),
        squad_draft: squadDraft
      };
      try {
        const resp = await this.multiAgentRequest(`squads/${targetId}/preview-dispatch`, "POST", reqBody);
        box.replaceChildren();
        if (!resp || resp.valid === false || resp.ok === false) {
          const errLine = text("div", `❌ 配置校验失败：${resp?.error || "未知错误"}`);
          errLine.className = "ma-squad-config-err";
          box.append(errLine);
          return;
        }
        const dec = resp.decision || {};
        box.append(text("div", `生效模式：${dec.effective_mode || "leader_free"} ｜ 路由策略：${dec.routing_strategy || "llm"}`));
        if (resp.fast_path && resp.fast_path.enabled) {
          box.append(text("div", `⚡ 快速通道直降 Solo：${resp.fast_path.agent_id}${resp.fast_path.component ? ` (${resp.fast_path.component})` : ""} — ${resp.fast_path.reason || ""}`));
        }
        const rules = Array.isArray(dec.matched_rules) ? dec.matched_rules : [];
        if (rules.length) {
          box.append(text("div", `命中规则 (${rules.length})：${rules.map(r => `${r.name || r.rule_id} [${(r.matched_reasons || []).join(", ")}]`).join("；")}`));
        } else {
          box.append(text("div", "命中规则：无"));
        }
        if (Array.isArray(dec.required_agents) && dec.required_agents.length) {
          box.append(text("div", `必派成员：${dec.required_agents.join(", ")}`));
        }
        if (Array.isArray(dec.excluded_agents) && dec.excluded_agents.length) {
          box.append(text("div", `排除成员：${dec.excluded_agents.join(", ")}`));
        }
        if (Array.isArray(dec.seeded_stages) && dec.seeded_stages.length) {
          box.append(text("div", `预置蓝图阶段 (${dec.seeded_stages.length})：${dec.seeded_stages.map(s => `${s.id}(${s.agent_id}${Array.isArray(s.depends_on) && s.depends_on.length ? `<-${s.depends_on.join("+")}` : ""})`).join(" → ")}`));
        }
        (Array.isArray(dec.warnings) ? dec.warnings : []).forEach(w => {
          const wEl = text("div", `⚠️ ${w}`);
          wEl.className = "ma-squad-config-warn";
          box.append(wEl);
        });
      } catch (err) {
        box.replaceChildren();
        const errLine = text("div", `❌ 预览失败：${err.message || err}`);
        errLine.className = "ma-squad-config-err";
        box.append(errLine);
      } finally {
        this.updateSquadConfigSectionBadges();
      }
    },

    closeAgentSquadEditor() {
      this.closeModal("modal-squad-editor");
      const editor = el("ma-squad-editor");
      if (editor) editor.hidden = true;
      this.squadEditingID = null;
    },

    renderSquadSkillCheckboxes(selectedIds) {
      const cfg = this.multiAgentConfig || { skills: [] };
      const select = el("ma-squad-skills");
      const container = el("ma-squad-skills-checkboxes");
      if (select) select.replaceChildren();
      if (container) container.replaceChildren();
      const selectedSet = new Set(selectedIds || []);
      (cfg.skills || []).forEach(sk => {
        const isSelected = selectedSet.has(sk.id);
        if (select) {
          const opt = text("option", `${sk.name || sk.id} (${sk.id})`);
          opt.value = sk.id;
          opt.selected = isSelected;
          select.append(opt);
        }
        if (container) {
          const card = document.createElement("label");
          card.className = `ma-checkbox-card ${isSelected ? "checked" : ""}`;
          card.htmlFor = `ma-cb-squad-skill-${sk.id}`;
          const cb = document.createElement("input");
          cb.type = "checkbox";
          cb.id = `ma-cb-squad-skill-${sk.id}`;
          cb.value = sk.id;
          cb.checked = isSelected;
          cb.onchange = () => {
            if (cb.checked) card.classList.add("checked");
            else card.classList.remove("checked");
            if (select) {
              const opt = Array.from(select.options).find(o => o.value === sk.id);
              if (opt) opt.selected = cb.checked;
            }
          };
          const labelSpan = text("span", sk.name || sk.id);
          labelSpan.className = "ma-cb-label";
          const badgeSpan = text("span", sk.id);
          badgeSpan.className = "ma-cb-badge";
          card.append(cb, labelSpan, badgeSpan);
          container.append(card);
        }
      });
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
      const squad = this.buildSquadDraftFromEditor();
      if (!squad.name || !squad.leader_agent_id) { el("ma-squad-editor-message").textContent = "请填写小队名称，并选择默认接收任务的智能体。"; return; }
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
          const remarkDesc = (archive.remark || "").trim();
          const tagDesc = (Array.isArray(archive.tags) && archive.tags.length > 0) ? `🏷️ [${archive.tags.join(", ")}] ` : "";
          const label = remarkDesc
            ? `${tagDesc}📝 ${remarkDesc} (${archive.id})`
            : `${tagDesc}${archive.filename || archive.id} (${archive.id})`;
          const option = text("option", label);
          const titleParts = [];
          if (remarkDesc) titleParts.push(`备注: ${remarkDesc}`);
          if (Array.isArray(archive.tags) && archive.tags.length > 0) titleParts.push(`标签: ${archive.tags.join(", ")}`);
          if (archive.filename) titleParts.push(`包名: ${archive.filename}`);
          titleParts.push(`ID: ${archive.id}`);
          option.title = titleParts.join(" | ");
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
        kind: "squad",
        squad_id: el("ma-squad-task-squad").value,
        archive_id: el("ma-squad-task-archive").value,
        title: el("ma-squad-task-title").value.trim(),
        description: el("ma-squad-task-description").value.trim(),
        window_start: winStart,
        window_end: winEnd,
        enable_logkb_pre_triage: Boolean(el("ma-squad-task-logkb-pretriage")?.checked)
      };
      const extraSkillSel = el("ma-squad-task-extra-skills");
      const extraSkillIDs = extraSkillSel ? Array.from(extraSkillSel.selectedOptions || []).map(o => o.value).filter(Boolean) : [];
      if (extraSkillIDs.length) body.extra_skill_ids = extraSkillIDs;
      const ovMode = el("ma-squad-task-dispatch-mode")?.value?.trim() || "";
      const ovPreset = el("ma-squad-task-stage-preset")?.value?.trim() || "";
      const ovCompsRaw = el("ma-squad-task-target-components")?.value || "";
      const ovComps = typeof this.parseSquadCSV === "function" ? this.parseSquadCSV(ovCompsRaw) : String(ovCompsRaw).split(",").map(s => s.trim()).filter(Boolean);
      const readCheckedValues = containerId => {
        const box = el(containerId);
        if (!box || typeof box.querySelectorAll !== "function") return [];
        return Array.from(box.querySelectorAll("input") || []).filter(n => n && n.checked && n.value).map(n => n.value);
      };
      const ovReqAgents = readCheckedValues("ma-squad-task-require-agents");
      const ovExAgents = readCheckedValues("ma-squad-task-exclude-agents");
      if (ovMode) body.dispatch_mode = ovMode;
      if (ovPreset) body.stage_preset_id = ovPreset;
      if (ovReqAgents.length) body.require_agents = ovReqAgents;
      if (ovExAgents.length) body.exclude_agents = ovExAgents;
      if (ovComps.length) body.target_components = ovComps;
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

    async createSoloTask() {
      const message = el("ma-solo-task-message");
      if (this.multiAgentConfigDirty) { if (message) message.textContent = "请先同步智能体配置。"; return; }
      const body = {
        kind: "solo",
        direct_agent_id: el("ma-solo-task-agent")?.value || "",
        title: el("ma-solo-task-title")?.value?.trim() || "",
        description: el("ma-solo-task-description")?.value?.trim() || ""
      };
      if (!body.direct_agent_id || !body.title) {
        if (message) message.textContent = "请选择目标专家并填写任务标题。";
        return;
      }
      const payload = JSON.stringify(body);
      if (this.soloSubmission?.payload !== payload) this.soloSubmission = { payload, key: `solo-${Date.now()}-${Math.random().toString(36).slice(2)}` };
      const submitBtn = el("ma-solo-task-submit");
      if (submitBtn) submitBtn.disabled = true;
      try {
        const job = await this.multiAgentRequest("squad-tasks", "POST", body, { headers: { "Idempotency-Key": this.soloSubmission.key } });
        this.squadTaskID = job.id; this.soloSubmission = null;
        if (message) message.textContent = "独立专家任务已下发执行。";
        if (el("ma-solo-task-title")) el("ma-solo-task-title").value = "";
        if (el("ma-solo-task-description")) el("ma-solo-task-description").value = "";
        this.closeModal("modal-create-solo-task");
        if (typeof this.showNotification === "function") {
          this.showNotification("独立专家任务已创建并下发执行", "success");
        }
        await this.loadSquadTasks();
        await this.openSquadWorkbench(job.id, "console");
      } catch (error) { if (message) message.textContent = error.message; }
      finally { if (submitBtn) submitBtn.disabled = false; }
    },

    stopSquadDurationTicker() {
      if (this.squadDurationTickTimer && typeof clearInterval === "function") {
        clearInterval(this.squadDurationTickTimer);
      }
      this.squadDurationTickTimer = null;
    },

    tickRunningSquadDurations() {
      if (typeof document === "undefined" || typeof document.querySelectorAll !== "function") return;
      const nodes = document.querySelectorAll("[data-squad-running-duration]");
      if (!nodes || !nodes.length) return;
      nodes.forEach(node => {
        const createdAt = node.dataset?.createdAt || node.getAttribute?.("data-created-at") || "";
        if (!createdAt) return;
        const dur = this.formatTaskDuration({ status: "in_progress", created_at: createdAt });
        if (dur && dur.text !== "-") {
          node.textContent = `⏱️ ${dur.text}`;
        }
      });
    },

    computeSquadTasksFingerprint(jobs) {
      const searchVal = el("ma-squad-tasks-search")?.value || "";
      const statusVal = el("ma-squad-tasks-filter-status")?.value || "all";
      const squadVal = el("ma-squad-tasks-filter-squad")?.value || "all";
      const mineVal = Boolean(el("ma-squad-tasks-filter-mine")?.checked);
      const listKey = (jobs || []).map(j => {
        const sp = j.stage_progress || {};
        const acc = j.acceptance_summary || {};
        const tb = j.timing_breakdown || {};
        return [j.id, j.status, j.updated_at || "", sp.done || 0, sp.total || 0, j.active_stage_title || "", acc.passed || 0, acc.failed || 0, acc.total || 0, tb.dominant_phase || "", tb.queue_wait_ms || 0, tb.inference_ms || 0, tb.tool_ms || 0, tb.retry_overhead_ms || 0].join(":");
      }).join("|");
      return [searchVal, statusVal, squadVal, mineVal ? "1" : "0", this.squadTasksPage || 0, this.squadTasksPageSize || 25, this.squadTaskID || "", listKey].join("::");
    },

    syncSquadFilterDropdown(jobs) {
      const squadSelect = el("ma-squad-tasks-filter-squad");
      if (!squadSelect || typeof squadSelect.replaceChildren !== "function") return;
      const currentVal = squadSelect.value || "all";
      const seen = new Map();
      (this.multiAgentConfig?.squads || []).forEach(s => {
        if (s?.id) seen.set(s.id, s.name || s.id);
      });
      (jobs || []).forEach(j => {
        const key = j.squad?.id || j.squad?.name;
        if (key && !seen.has(key)) seen.set(key, j.squad?.name || key);
      });
      const allOpt = text("option", "全部执行主体");
      allOpt.value = "all";
      const soloOpt = text("option", "⚡ 独立专家任务");
      soloOpt.value = "__solo__";
      const opts = [allOpt, soloOpt];
      seen.forEach((name, id) => {
        const opt = text("option", `👥 ${name}`);
        opt.value = id;
        opts.push(opt);
      });
      squadSelect.replaceChildren(...opts);
      squadSelect.value = (currentVal === "__solo__" || seen.has(currentVal)) ? currentVal : "all";
    },

    async loadSquadTasks() {
      clearTimeout(this.squadTaskTimer);
      const isVisible = () => {
        const pane = el("pane-squad-tasks");
        if (pane && pane.style.display !== "none" && !pane.hidden) return true;
        const panel = el("ma-panel-squads");
        return Boolean(panel && !panel.hidden && panel.style.display !== "none");
      };
      if (!this.currentUser || !isVisible()) {
        this.stopSquadDurationTicker();
        return;
      }
      const owner = this.currentUser.username;
      const sequence = (this.squadLoadSequence || 0) + 1; this.squadLoadSequence = sequence;
      try {
        const jobs = await this.multiAgentRequest("squad-tasks");
        if (!this.currentUser || this.currentUser.username !== owner || this.squadLoadSequence !== sequence || !isVisible()) return;
        this.allSquadJobs = jobs || [];

        const running = (this.allSquadJobs || []).filter(j => j.status === "in_progress").length;
        const queued = (this.allSquadJobs || []).filter(j => j.status === "queued").length;
        const attention = (this.allSquadJobs || []).filter(j => j.status === "blocked" || j.status === "failed").length;
        const done = (this.allSquadJobs || []).filter(j => j.status === "done").length;
        if (el("ma-kpi-tasks-running")) el("ma-kpi-tasks-running").textContent = String(running);
        if (el("ma-kpi-tasks-attention")) el("ma-kpi-tasks-attention").textContent = String(attention);
        if (el("ma-kpi-card-attention")?.classList?.toggle) el("ma-kpi-card-attention").classList.toggle("has-alert", attention > 0);
        if (el("ma-kpi-tasks-done")) el("ma-kpi-tasks-done").textContent = String(done);
        if (el("ma-squad-tasks-badge")) el("ma-squad-tasks-badge").textContent = queued > 0 ? `${this.allSquadJobs.length} 条任务（${queued} 排队中）` : `${this.allSquadJobs.length} 条任务`;
        const navSquadBadge = el("nav-squad-attention-badge");
        if (navSquadBadge) {
          navSquadBadge.textContent = String(attention);
          if (navSquadBadge.style) navSquadBadge.style.display = attention > 0 ? "" : "none";
          navSquadBadge.title = attention > 0 ? `当前有 ${attention} 个任务等待确认或执行失败` : "";
        }

        this.syncSquadFilterDropdown(this.allSquadJobs);

        const nextFingerprint = this.computeSquadTasksFingerprint(this.allSquadJobs);
        const hasOpenDropdown = typeof document !== "undefined" && typeof document.querySelectorAll === "function" && document.querySelectorAll(".squad-dropdown-menu.show").length > 0;
        const tbody = el("ma-squad-tasks");
        if (!hasOpenDropdown && (nextFingerprint !== this._squadTasksFingerprint || !tbody?.children?.length)) {
          this.filterSquadTasksTable(true);
        } else {
          this.tickRunningSquadDurations();
        }

        if (this.squadTaskID && el("ma-squad-task-detail") && !el("ma-squad-task-detail").hidden) {
          const job = await this.multiAgentRequest(`jobs/${encodeURIComponent(this.squadTaskID)}`);
          if (!this.currentUser || this.currentUser.username !== owner || this.squadLoadSequence !== sequence || !isVisible()) return;
          this.squadTaskJob = job; this.renderSquadTask(job);
        }
        el("ma-squad-task-message").textContent = "";
        if (running > 0 || queued > 0) {
          if (running > 0 && !this.squadDurationTickTimer && typeof setInterval === "function") {
            this.squadDurationTickTimer = setInterval(() => {
              if (!isVisible()) {
                this.stopSquadDurationTicker();
                return;
              }
              this.tickRunningSquadDurations();
            }, 1000);
          } else if (running === 0) {
            this.stopSquadDurationTicker();
          }
          this.squadTaskTimer = setTimeout(() => this.loadSquadTasks(), 2000);
        } else {
          this.stopSquadDurationTicker();
          if (isVisible()) {
            this.squadTaskTimer = setTimeout(() => this.loadSquadTasks(), 5000);
          }
        }
      } catch (error) { el("ma-squad-task-message").textContent = error.message; }
    },

    filterSquadTasksTable(keepPage = false) {
      const searchEl = el("ma-squad-tasks-search");
      const statusEl = el("ma-squad-tasks-filter-status");
      const squadEl = el("ma-squad-tasks-filter-squad");
      const mineEl = el("ma-squad-tasks-filter-mine");
      const query = (searchEl?.value || "").trim().toLowerCase();
      const statusFilter = statusEl?.value || "all";
      const squadFilter = squadEl?.value || "all";
      const mineOnly = Boolean(mineEl?.checked);
      const currentUsername = this.currentUser?.username || "";

      const kpiRunning = el("ma-kpi-card-running");
      const kpiAttention = el("ma-kpi-card-attention");
      const kpiDone = el("ma-kpi-card-done");
      if (kpiRunning?.classList?.toggle) kpiRunning.classList.toggle("active", statusFilter === "in_progress");
      if (kpiAttention?.classList?.toggle) kpiAttention.classList.toggle("active", statusFilter === "attention");
      if (kpiDone?.classList?.toggle) kpiDone.classList.toggle("active", statusFilter === "done");

      const allJobs = this.allSquadJobs || [];
      const filtered = allJobs.filter(job => {
        if (statusFilter === "attention") {
          if (!["blocked", "failed"].includes(job.status)) return false;
        } else if (statusFilter !== "all" && job.status !== statusFilter) {
          return false;
        }
        if (squadFilter === "__solo__") {
          if (!this.isSoloJob(job)) return false;
        } else if (squadFilter !== "all") {
          const jobSquadKey = job.squad?.id || job.squad?.name || "";
          if (jobSquadKey !== squadFilter && job.squad?.name !== squadFilter) return false;
        }
        if (mineOnly && currentUsername && job.owner !== currentUsername) {
          return false;
        }
        if (query) {
          const tagStr = Array.isArray(job.archive_tags) ? job.archive_tags.join(" ") : (job.archive_tag || "");
          const target = [job.id, job.title, job.description, job.squad?.name, job.archive_id, job.archive_name, job.archive_remark, tagStr, job.owner, job.active_stage_title].join(" ").toLowerCase();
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

      this._squadTasksFingerprint = this.computeSquadTasksFingerprint(allJobs);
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
        if (["blocked", "failed"].includes(job.status)) {
          tr.className = "squad-row-attention";
        }
        if (this.squadTaskID === job.id) {
          tr.style.background = "rgba(99, 102, 241, 0.08)";
        }
        tr.onclick = async (e) => {
          if (e?.target?.closest && e.target.closest("button, a, select, input, .squad-dropdown-container, code")) return;
          this.squadTaskID = job.id;
          const preferredMode = this.isSoloJob(job) ? "console" : (job.status === "done" ? "report" : "board");
          await this.openSquadWorkbench(job.id, preferredMode);
        };

        // 1. Status & Stage Progress (首屏第一视觉锚点)
        const tdStatus = document.createElement("td");
        tdStatus.style.padding = "8px 12px";
        tdStatus.style.verticalAlign = "middle";
        const statusCell = document.createElement("div");
        statusCell.className = "squad-status-cell";

        const statusSpan = document.createElement("span");
        if (job.status === "in_progress") {
          statusSpan.className = "squad-status-pill is-running";
          const dot = document.createElement("span");
          dot.className = "squad-pulse-dot";
          statusSpan.append(dot, text("span", "进行中"));
        } else if (job.status === "done") {
          statusSpan.className = "squad-status-pill is-done";
          statusSpan.textContent = "✅ 已交付";
        } else if (job.status === "todo") {
          statusSpan.className = "squad-status-pill is-todo";
          statusSpan.textContent = "⏳ 待执行";
        } else if (job.status === "queued") {
          statusSpan.className = "squad-status-pill is-queued";
          statusSpan.title = "系统达到并发上限，任务正在公平等待队列中";
          statusSpan.textContent = "📥 排队中";
        } else if (job.status === "failed") {
          statusSpan.className = "squad-status-pill is-failed";
          statusSpan.textContent = "🔴 执行失败";
        } else if (job.status === "blocked") {
          statusSpan.className = "squad-status-pill is-blocked";
          statusSpan.title = "Agent 正在等待您回答澄清问题或提供补充，点击即可处理并恢复";
          const dot = document.createElement("span");
          dot.className = "squad-waiting-dot";
          statusSpan.append(dot, text("span", "等待介入 · 待你确认"));
        } else if (job.status === "cancelled") {
          statusSpan.className = "squad-status-pill is-cancelled";
          statusSpan.textContent = "⏹️ 已停止";
        } else {
          statusSpan.className = "squad-status-pill is-cancelled";
          statusSpan.textContent = states[job.status] || job.status || "未知";
        }
        statusCell.append(statusSpan);

        const sp = job.stage_progress;
        if (sp && sp.total > 0) {
          const progWrap = document.createElement("div");
          progWrap.className = "squad-stage-progress";
          const progRow = document.createElement("div");
          progRow.className = "squad-stage-progress-row";
          const bar = document.createElement("div");
          bar.className = "squad-stage-bar";
          const fill = document.createElement("div");
          const pct = Math.max(0, Math.min(100, Math.round(((sp.done || 0) / sp.total) * 100)));
          fill.className = `squad-stage-bar-fill${job.status === "done" ? " is-done" : (["blocked", "failed"].includes(job.status) ? " is-alert" : "")}`;
          fill.style.width = `${pct}%`;
          bar.append(fill);
          const countTxt = text("span", `${sp.done || 0}/${sp.total} 阶段`);
          progRow.append(bar, countTxt);
          progWrap.append(progRow);

          if (job.active_stage_title) {
            const activeHint = text("div", job.active_stage_title);
            activeHint.className = "squad-active-stage-hint";
            activeHint.title = `当前活跃阶段：${job.active_stage_title}`;
            progWrap.append(activeHint);
          }
          statusCell.append(progWrap);
        }
        tdStatus.append(statusCell);
        tr.append(tdStatus);

        // 2. Title, Short ID Copy Pill, Owner & Description
        const tdTitle = document.createElement("td");
        tdTitle.style.padding = "8px 12px";
        tdTitle.style.verticalAlign = "middle";
        const titleLink = document.createElement("a");
        titleLink.href = "javascript:void(0)";
        titleLink.style.fontWeight = "600";
        titleLink.style.color = "var(--text-main)";
        titleLink.style.textDecoration = "none";
        titleLink.textContent = job.title || job.symptom || job.id;
        titleLink.onclick = () => this.openSquadWorkbench(job.id, this.isSoloJob(job) ? "console" : (job.status === "done" ? "report" : "board"));
        tdTitle.append(titleLink);
        if (job.autopilot_id) {
          const apBadge = text("span", "⏱️ 巡检");
          apBadge.className = "mc-pill mc-pill-cron";
          apBadge.style.marginLeft = "6px";
          apBadge.title = `由自动化巡检触发 (${job.trigger_source || "autopilot"})`;
          tdTitle.append(apBadge);
        }

        const metaRow = document.createElement("div");
        metaRow.style.display = "flex";
        metaRow.style.alignItems = "center";
        metaRow.style.gap = "6px";
        metaRow.style.marginTop = "3px";
        metaRow.style.flexWrap = "wrap";

        const code = document.createElement("code");
        code.style.fontSize = "10.5px";
        code.style.background = "rgba(148, 163, 184, 0.12)";
        code.style.color = "var(--text-muted)";
        code.style.padding = "1px 5px";
        code.style.borderRadius = "3px";
        code.style.cursor = "pointer";
        code.title = "点击复制完整任务 ID: " + job.id;
        code.textContent = job.id.length > 12 ? job.id.slice(0, 12) + "..." : job.id;
        code.onclick = () => {
          if (typeof navigator !== "undefined" && navigator.clipboard) {
            navigator.clipboard.writeText(job.id);
            if (typeof this.showNotification === "function") this.showNotification("任务 ID 已复制", "info");
          }
        };
        metaRow.append(code);

        const ownerSpan = document.createElement("span");
        ownerSpan.className = "badge";
        ownerSpan.style.fontSize = "10.5px";
        ownerSpan.style.padding = "1px 5px";
        ownerSpan.style.background = "rgba(148, 163, 184, 0.1)";
        ownerSpan.style.color = "var(--text-muted)";
        ownerSpan.textContent = "👤 " + (job.owner || "未知");
        ownerSpan.title = "创建者: " + (job.owner || "未知");
        metaRow.append(ownerSpan);

        if (job.description) {
          const desc = document.createElement("div");
          desc.style.fontSize = "11px";
          desc.style.color = "var(--text-muted)";
          desc.style.maxWidth = "260px";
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
        squadBadge.style.fontSize = "11px";
        if (this.isSoloJob(job)) {
          const expertName = (this.multiAgentConfig?.agents || []).find(a => a.id === job.direct_agent_id)?.name || job.direct_agent_id || "指定专家";
          squadBadge.style.background = "rgba(14, 165, 233, 0.14)";
          squadBadge.style.color = "#0ea5e9";
          squadBadge.textContent = `⚡ 独立专家 · ${expertName}`;
          squadBadge.title = `独立专家任务 (${job.direct_agent_id || ""})`;
          tdSquad.append(squadBadge);
          const turnCount = Number(job.solo_turn_count || (Array.isArray(job.solo_turns) ? job.solo_turns.length : 0) || job.stage_progress?.total || 1);
          if (turnCount > 0) {
            const turnPill = document.createElement("span");
            turnPill.className = "badge ma-solo-turn-badge";
            turnPill.style.marginLeft = "6px";
            turnPill.textContent = turnCount > 1 ? `💬 ${turnCount} 轮对话` : "💬 第 1 轮";
            turnPill.title = `独立专家多轮对话（共 ${turnCount} 轮）`;
            tdSquad.append(turnPill);
          }
        } else {
          squadBadge.style.background = "rgba(99, 102, 241, 0.12)";
          squadBadge.style.color = "#818cf8";
          squadBadge.textContent = "👥 " + (job.squad?.name || "未知小队");
          tdSquad.append(squadBadge);
        }
        tr.append(tdSquad);

        // 4. Archive (保留第 4 列位置与 arcSpan 首子节点契约)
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

        // 5. Acceptance Summary
        const tdAcceptance = document.createElement("td");
        tdAcceptance.style.padding = "8px 12px";
        tdAcceptance.style.verticalAlign = "middle";
        const acc = job.acceptance_summary;
        const accSpan = document.createElement("span");
        accSpan.className = "badge";
        accSpan.style.fontSize = "11px";
        if (this.isSoloJob(job)) {
          accSpan.style.background = "rgba(14, 165, 233, 0.12)";
          accSpan.style.color = "#0ea5e9";
          accSpan.textContent = "⚡ 独立交付";
          accSpan.title = "独立专家任务：无需小队协同与验收流程";
        } else if (acc && acc.total > 0) {
          if (acc.status === "passed" || (acc.passed === acc.total && !acc.failed)) {
            accSpan.style.background = "rgba(16, 185, 129, 0.14)";
            accSpan.style.color = "#10b981";
            accSpan.textContent = `✅ ${acc.passed}/${acc.total}`;
          } else if (acc.failed > 0 || acc.status === "failed") {
            accSpan.style.background = "rgba(239, 68, 68, 0.14)";
            accSpan.style.color = "#ef4444";
            accSpan.textContent = `❌ ${acc.passed}/${acc.total}`;
          } else {
            accSpan.style.background = "rgba(245, 158, 11, 0.14)";
            accSpan.style.color = "#f59e0b";
            accSpan.textContent = `⏳ ${acc.passed}/${acc.total}`;
          }
          accSpan.title = `验收准则通过 ${acc.passed}/${acc.total}${acc.failed ? `（${acc.failed} 项未通过）` : ""}`;
        } else {
          accSpan.style.background = "transparent";
          accSpan.style.color = "var(--text-muted)";
          accSpan.textContent = acc?.status === "planning" ? "生成中" : "-";
        }
        tdAcceptance.append(accSpan);
        tr.append(tdAcceptance);

        // 6. Execution Duration (保留第 6 列位置与 durSpan 契约)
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
          durSpan.style.background = "rgba(14, 165, 233, 0.12)";
          durSpan.style.color = "#0ea5e9";
          durSpan.style.fontWeight = "500";
          if (job.created_at) {
            if (durSpan.dataset) {
              durSpan.dataset.squadRunningDuration = "1";
              durSpan.dataset.createdAt = job.created_at;
            }
            if (typeof durSpan.setAttribute === "function") {
              durSpan.setAttribute("data-squad-running-duration", "1");
              durSpan.setAttribute("data-created-at", job.created_at);
            }
          }
        } else if (dur.ms > 0) {
          durSpan.style.background = "rgba(148, 163, 184, 0.1)";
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
        if (job.timing_breakdown && typeof this.buildTimingTooltipText === "function") {
          const tbTip = this.buildTimingTooltipText(job.timing_breakdown);
          if (tbTip) {
            durSpan.title = durSpan.title ? `${durSpan.title}\n\n${tbTip}` : tbTip;
          }
        }
        tdDuration.append(durSpan);
        if (job.timing_breakdown && typeof this.buildTimingMiniBar === "function") {
          const mini = this.buildTimingMiniBar(job.timing_breakdown);
          if (mini) tdDuration.append(mini);
        }
        tr.append(tdDuration);

        // 7. Created time (相对时间 + 精确时间悬浮提示)
        const tdTime = document.createElement("td");
        tdTime.style.padding = "8px 12px";
        tdTime.style.verticalAlign = "middle";
        tdTime.style.fontSize = "11.5px";
        tdTime.style.color = "var(--text-muted)";
        tdTime.textContent = this.formatRelativeTime(job.created_at);
        if (job.created_at) {
          tdTime.title = new Date(job.created_at).toLocaleString();
        }
        tr.append(tdTime);

        // 8. Operations (单一状态感知主 CTA + ⋮ 更多菜单)
        const tdOps = document.createElement("td");
        tdOps.style.padding = "8px 12px";
        tdOps.style.verticalAlign = "middle";
        tdOps.style.textAlign = "center";
        const opsWrap = document.createElement("div");
        opsWrap.style.display = "flex";
        opsWrap.style.gap = "6px";
        opsWrap.style.justifyContent = "center";
        opsWrap.style.alignItems = "center";

        const isSoloRow = this.isSoloJob(job);
        let primaryLabel = isSoloRow ? "💬 查看对话" : "🧭 进入工作台";
        let primaryMode = isSoloRow ? "console" : "board";
        let primaryClass = "btn btn-secondary btn-xs";
        if (job.status === "done") {
          primaryLabel = isSoloRow ? "💬 进入对话" : "📑 查看报告";
          primaryMode = isSoloRow ? "console" : "report";
          primaryClass = "btn btn-primary btn-xs";
        } else if (["blocked", "failed"].includes(job.status)) {
          primaryLabel = isSoloRow ? "⚡ 继续对话" : "⚡ 立即处理";
          primaryMode = isSoloRow ? "console" : "board";
          primaryClass = "btn btn-warning btn-xs";
        }
        const btnPrimary = button(primaryLabel, () => this.openSquadWorkbench(job.id, primaryMode));
        btnPrimary.className = primaryClass;
        btnPrimary.style.padding = "3px 9px";
        btnPrimary.style.fontSize = "11px";
        btnPrimary.style.fontWeight = "600";
        opsWrap.append(btnPrimary);

        const dropdownWrap = document.createElement("div");
        dropdownWrap.className = "squad-dropdown-container";

        const btnMore = document.createElement("button");
        btnMore.className = "btn btn-secondary btn-xs";
        btnMore.style.padding = "3px 7px";
        btnMore.style.fontSize = "11px";
        btnMore.title = "更多操作";
        btnMore.textContent = "⋮";

        const dropdownMenu = document.createElement("div");
        dropdownMenu.className = "squad-dropdown-menu";

        const addMenuItem = (labelText, onClick, isDanger = false) => {
          const item = document.createElement("button");
          item.className = isDanger ? "squad-dropdown-item danger" : "squad-dropdown-item";
          item.textContent = labelText;
          item.onclick = (e) => {
            if (e && e.stopPropagation) e.stopPropagation();
            dropdownMenu.classList.remove("show");
            onClick();
          };
          dropdownMenu.append(item);
        };

        addMenuItem(isSoloRow ? "💬 进入多轮对话" : "🧭 协同看板", () => this.openSquadWorkbench(job.id, isSoloRow ? "console" : "board"));
        addMenuItem("📋 阶段摘要", async () => {
          this.squadTaskID = job.id;
          await this.selectSquadTask(job.id);
          const detailEl = el("ma-squad-task-detail");
          if (detailEl && typeof detailEl.scrollIntoView === "function") {
            detailEl.scrollIntoView({ behavior: "smooth", block: "start" });
          }
        });
        addMenuItem("🔁 复用参数新建", () => this.cloneSquadTask(job));
        addMenuItem("📋 复制任务 ID", () => {
          if (typeof navigator !== "undefined" && navigator.clipboard) {
            navigator.clipboard.writeText(job.id);
            if (typeof this.showNotification === "function") this.showNotification("任务 ID 已复制", "info");
          }
        });

        if (job.can_manage && this.canManageSquadTask(job)) {
          if (["in_progress", "blocked"].includes(job.status)) {
            addMenuItem("停止任务", () => this.manageSquadTask(job, "stop"));
          }
          addMenuItem("删除任务", () => this.manageSquadTask(job, "delete"), true);
        }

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

    toggleSquadHandoffFold() {
      this.squadFoldIntermediateHandoffs = !this.squadFoldIntermediateHandoffs;
      if (this.squadTaskJob) {
        this.renderSquadTask(this.squadTaskJob);
      }
    },

    renderSquadTask(job) {
      if (!job) return;
      this.squadTaskJob = job;
      const root = (Array.isArray(job.issues) && job.issues.length > 0) ? job.issues[0] : { status: job.status || "in_progress" };
      el("ma-squad-task-detail").hidden = false;
      const isSolo = this.isSoloJob(job);
      el("ma-squad-task-detail-title").textContent = `${isSolo ? "⚡ 独立专家" : (job.squad?.name || "专家小队")} · ${job.symptom || job.title || job.id}`;
      const dur = this.formatTaskDuration(job);
      const durStr = dur.text !== "-" ? ` · ⏱️ 耗时 ${dur.text}` : "";
      const meta = this.getArchiveDisplayMeta ? this.getArchiveDisplayMeta(job.archive_id, job) : { isGeneric: !job.archive_id, label: job.archive_id || "通用任务（无日志归档）" };
      const arcDesc = meta.isGeneric ? "通用任务（无日志归档）" : `关联日志 ${meta.label}`;
      const agentName = id => job.config?.agents?.find(agent => agent.id === id)?.name || id;
      const modeDesc = isSolo ? ` · ⚡ 独立专家(${agentName(job.direct_agent_id)})` : "";
      el("ma-squad-task-status").textContent = `${states[root.status] || root.status}${durStr}${modeDesc} · 配置版本 ${job.config?.revision ?? "-"} · ${arcDesc} · ${job.id}`;
      if (dur.ms > 0 && job.created_at) {
        el("ma-squad-task-status").title = dur.isRunning
          ? `任务开始: ${new Date(job.created_at).toLocaleString()} | 当前耗时: ${dur.rawText}`
          : `任务开始: ${new Date(job.created_at).toLocaleString()} | 完成耗时: ${dur.rawText} (${dur.ms}ms)`;
      }
      const detailTimingEl = el("ma-squad-task-timing");
      if (detailTimingEl && typeof this.renderTimingBreakdownCard === "function") {
        this.renderTimingBreakdownCard(detailTimingEl, job.timing_breakdown);
      }
      const detailArtifactsEl = el("ma-squad-task-artifacts");
      if (detailArtifactsEl && typeof this.renderTaskArtifactsCard === "function") {
        this.renderTaskArtifactsCard(detailArtifactsEl, job);
      }
      const taskResultEl = el("ma-squad-task-result");
      const contentEl = el("ma-squad-task-result-content");
      const maskEl = el("ma-squad-task-result-mask");
      const toggleBtn = el("btn-toggle-squad-task-expand");
      const rawReport = root.result?.report || root.result?.summary || root.error || (isSolo ? "指定专家正在独立执行此任务。" : "默认接收者正在协调此任务。");

      if (taskResultEl) {
        if (root.error && ["failed", "blocked"].includes(root.status)) {
          const bodyMd = root.result?.report || root.result?.summary || "";
          const errBanner = `<div style="color:#dc2626; font-weight:600; margin-bottom:${bodyMd ? "10px" : "0"}; white-space:pre-wrap;">【任务异常中断 / 失败原因】\n${this.escapeSoloHtml(root.error)}</div>`;
          taskResultEl.innerHTML = errBanner + (bodyMd ? this.renderSoloDeliverableHtml(bodyMd) : "");
          taskResultEl.style.color = "";
        } else {
          taskResultEl.innerHTML = this.renderSoloDeliverableHtml(rawReport);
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
      if (el("ma-squad-task-rerun-reporter")) el("ma-squad-task-rerun-reporter").hidden = !(root.status === "done" && this.canManageSquadTask(job));
      if (el("ma-squad-task-retry")) el("ma-squad-task-retry").hidden = !["failed", "blocked"].includes(root.status);
      if (el("ma-squad-task-escalate")) el("ma-squad-task-escalate").hidden = !(isSolo && this.canManageSquadTask(job));
      el("ma-squad-resume").hidden = isSolo || !["failed", "blocked"].includes(root.status);
      const bqMount = el("ma-squad-blocking-questions");
      if (bqMount && typeof this.renderBlockingQuestionsCard === "function") {
        if (root.status === "blocked") {
          this.renderBlockingQuestionsCard(bqMount, job, root.result || null, {
            onSubmitted: () => { if (typeof this.loadSquadTasks === "function") this.loadSquadTasks(); }
          });
        } else {
          bqMount.innerHTML = "";
          if (bqMount.style) bqMount.style.display = "none";
        }
      }

      const soloChatPanel = el("ma-solo-chat-panel");
      const resultBox = el("ma-squad-task-result-box");
      if (soloChatPanel) {
        soloChatPanel.hidden = !isSolo;
        soloChatPanel.style.display = isSolo ? "flex" : "none";
      }
      if (resultBox) {
        resultBox.hidden = isSolo;
        resultBox.style.display = isSolo ? "none" : "";
      }

      // 渲染 SRE 实时指挥舱与验收卡片
      this.renderSquadCockpit(job, "");
      this.renderDetailSquadAcceptance(job);

      const stages = el("ma-squad-task-stages"); stages.replaceChildren();
      if (isSolo) {
        stages.hidden = true;
        this.renderSoloChatPanel(job, "ma-solo");
        return;
      }
      stages.hidden = false;
      const nonRootIssues = (job.issues || []).filter(issue => issue.kind !== "root");
      const foldableSet = new Set();
      for (let i = 1; i < nonRootIssues.length - 1; i++) {
        if (nonRootIssues[i].status === "done") {
          foldableSet.add(nonRootIssues[i].id);
        }
      }
      const foldableCount = foldableSet.size;
      const shouldFold = Boolean(this.squadFoldIntermediateHandoffs) && foldableCount >= 2;
      if (foldableCount >= 2) {
        const foldBar = document.createElement("div");
        foldBar.className = "mc-handoff-fold-bar";
        foldBar.append(text("span", shouldFold
          ? `已折叠 ${foldableCount} 个中间已完成交接阶段（保留首尾与活跃/异常阶段）`
          : `共 ${nonRootIssues.length} 个阶段，含 ${foldableCount} 个中间已完成阶段可折叠`));
        const foldBtn = button(shouldFold
          ? `展开全部 ${nonRootIssues.length} 个阶段`
          : `折叠中间已完成阶段 (${foldableCount})`, () => this.toggleSquadHandoffFold());
        foldBtn.className = "btn btn-secondary btn-xs";
        foldBar.append(foldBtn);
        stages.append(foldBar);
      }
      let insertedFoldPlaceholder = false;
      nonRootIssues.forEach(issue => {
        if (shouldFold && foldableSet.has(issue.id)) {
          if (!insertedFoldPlaceholder) {
            const foldedNote = document.createElement("div");
            foldedNote.className = "mc-handoff-folded-summary";
            foldedNote.textContent = `⋯ 已折叠 ${foldableCount} 个已完成的中间交接阶段`;
            stages.append(foldedNote);
            insertedFoldPlaceholder = true;
          }
          return;
        }
        const card = document.createElement("details"); card.className = "card card-body";
        const injectedTag = issue.injected_by ? ` · 🏷️ SRE 插单 (${issue.injected_by})` : "";
        const roleLabel = issue.kind === "squad_leader" ? "队长" : (issue.kind === "reporter" ? "📝 报告员" : "队员");
        card.append(text("summary", `${roleLabel} · ${agentName(issue.agent_id)} · ${issue.title} · ${states[issue.status] || issue.status}${injectedTag}`));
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
          if (typeof this.buildRunTimingStrip === "function") {
            const strip = this.buildRunTimingStrip(run);
            if (strip) logs.append(strip);
          }
          const output = text("pre", run.output || "暂无控制台输出"); output.style.cssText = "white-space:pre-wrap;max-height:320px;overflow:auto"; logs.append(output); card.append(logs);
        });
        stages.append(card);
      });
    },

    renderSquadCockpit(job, prefix = "") {
      const p = prefix || "";
      const cockpit = el(p + "ma-squad-command-cockpit");
      if (!cockpit) return;
      const isSquad = job && (job.kind === "squad" || Boolean(job.squad)) && !this.isSoloJob(job);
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

      if (p === "wb-") {
        if (typeof this.renderSquadContextDrawerMeta === "function") {
          this.renderSquadContextDrawerMeta(job);
        }
        if (typeof this.syncUnifiedSquadComposerState === "function") {
          this.syncUnifiedSquadComposerState();
        }
      }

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
      if (p === "wb-") {
        const wbBody = el("wb-ma-squad-cockpit-body");
        if (cockpit?.classList?.toggle && wbBody) {
          cockpit.classList.toggle("is-collapsed", Boolean(wbBody.hidden));
        }
        if (typeof this.renderSquadContextDrawerMeta === "function") {
          this.renderSquadContextDrawerMeta(job);
        }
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
      if (!taskID) return false;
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
        return false;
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
        const cockpit = el(p + "ma-squad-command-cockpit");
        if (body) {
          body.hidden = true;
          if (icon) icon.textContent = "展开 ▾";
        }
        if (cockpit?.classList?.add) cockpit.classList.add("is-collapsed");
        if (typeof this.showNotification === "function") {
          this.showNotification("队长调度强指令已下发，下一轮分派将被硬性约束！", "success");
        }
        if (this.multiAgentJob?.id === taskID && typeof this.selectMultiAgentJob === "function") {
          await this.selectMultiAgentJob(taskID);
        }
        if (typeof this.loadSquadTasks === "function") {
          await this.loadSquadTasks();
        }
        return true;
      } catch (err) {
        if (typeof this.showNotification === "function") {
          this.showNotification("下发强指令失败: " + err.message, "danger");
        } else {
          alert("下发强指令失败: " + err.message);
        }
        return false;
      }
    },

    async submitInjectStage(prefix = "") {
      const p = prefix || "";
      const taskID = this.squadTaskID || this.multiAgentJob?.id;
      if (!taskID) return false;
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
        return false;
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
        const cockpit = el(p + "ma-squad-command-cockpit");
        if (body) {
          body.hidden = true;
          if (icon) icon.textContent = "展开 ▾";
        }
        if (cockpit?.classList?.add) cockpit.classList.add("is-collapsed");
        if (typeof this.showNotification === "function") {
          this.showNotification(`已直接挂载并派发专家任务 [${title}]！`, "success");
        }
        if (this.multiAgentJob?.id === taskID && typeof this.selectMultiAgentJob === "function") {
          await this.selectMultiAgentJob(taskID);
        }
        if (typeof this.loadSquadTasks === "function") {
          await this.loadSquadTasks();
        }
        return true;
      } catch (err) {
        if (typeof this.showNotification === "function") {
          this.showNotification("人工插单失败: " + err.message, "danger");
        } else {
          alert("人工插单失败: " + err.message);
        }
        return false;
      }
    },

    closeSquadSteerModal() {
      this._squadSteerContext = null;
      if (typeof this.closeModal === "function") {
        this.closeModal("modal-squad-steer-stage");
      }
    },

    async submitSquadSteerModal() {
      const ctx = this._squadSteerContext;
      if (!ctx) return;
      const guidanceEl = el("ma-steer-stage-guidance");
      const guidance = guidanceEl?.value?.trim() || "";
      if (!guidance) {
        if (typeof this.showNotification === "function") {
          this.showNotification("请输入排查指引或追问内容！", "warning");
        }
        return;
      }
      const preemptRadio = el("ma-steer-mode-preempt");
      const preempt = Boolean(ctx.isRunning && preemptRadio?.checked);
      const submitBtn = el("ma-steer-stage-submit");
      if (submitBtn) submitBtn.disabled = true;
      try {
        await this.multiAgentRequest(`squad-tasks/${encodeURIComponent(ctx.taskID)}/stages/${encodeURIComponent(ctx.stageID)}/steer`, "POST", {
          guidance,
          preempt,
        });
        this.closeSquadSteerModal();
        if (typeof this.showNotification === "function") {
          this.showNotification("已成功向阶段注入指令！", "success");
        }
        if (this.multiAgentJob?.id === ctx.taskID) {
          await this.selectMultiAgentJob(ctx.taskID);
        }
        await this.loadSquadTasks();
      } catch (err) {
        if (typeof this.showNotification === "function") {
          this.showNotification("阶段指令纠偏失败: " + err.message, "danger");
        }
      } finally {
        if (submitBtn) submitBtn.disabled = false;
      }
    },

    async promptSteerStage(stageID, stageTitle, isRunning) {
      const taskID = this.squadTaskID || this.multiAgentJob?.id;
      if (!taskID || !stageID) return;

      const steerModal = el("modal-squad-steer-stage");
      const steerInput = el("ma-steer-stage-guidance");
      const hasSingleStepModal = Boolean(
        steerModal &&
        steerInput &&
        (steerModal.dataset?.singleStepSteer === "1" || steerModal.getAttribute?.("data-single-step-steer") === "1") &&
        typeof this.openModal === "function"
      );
      if (hasSingleStepModal) {
        this._squadSteerContext = { taskID, stageID, stageTitle, isRunning: Boolean(isRunning) };
        const titleEl = el("ma-steer-stage-modal-title");
        const descEl = el("ma-steer-stage-modal-desc");
        const modeGroup = el("ma-steer-stage-mode-group");
        const gentleRadio = el("ma-steer-mode-gentle");
        const preemptRadio = el("ma-steer-mode-preempt");
        if (titleEl) titleEl.textContent = isRunning ? `⚡ 阶段纠偏与指令注入 [${stageTitle}]` : `➕ 追加阶段排查任务 [${stageTitle}]`;
        if (descEl) {
          descEl.textContent = isRunning
            ? `向正在运行的阶段 [${stageTitle}] 注入干预指引，可单步选择温和在航补充或抢占重跑。`
            : `系统将复用该阶段上下文，为 [${stageTitle}] 派发追加排查任务。`;
        }
        if (modeGroup) modeGroup.hidden = !isRunning;
        if (gentleRadio) gentleRadio.checked = true;
        if (preemptRadio) preemptRadio.checked = false;
        steerInput.value = "";
        this.openModal("modal-squad-steer-stage");
        setTimeout(() => {
          if (typeof steerInput.focus === "function") steerInput.focus();
        }, 50);
        return;
      }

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

    async rerunSquadTaskReporter() {
      const taskID = this.squadTaskID || this.multiAgentJob?.id;
      if (!taskID || typeof this.rerunJobReporter !== "function") return;
      await this.rerunJobReporter(taskID, "", el("ma-squad-task-rerun-reporter"));
    },

    async escalateSquadTask(jobId = "") {
      const taskID = jobId || this.squadTaskID || this.squadTaskJob?.id || this.multiAgentJob?.id;
      if (!taskID) return;
      const btn = el("ma-squad-task-escalate");
      if (btn) btn.disabled = true;
      try {
        const escalated = await this.multiAgentRequest(`squad-tasks/${encodeURIComponent(taskID)}/escalate`, "POST", {});
        if (typeof this.showNotification === "function") {
          this.showNotification("已升级为标准小队协同任务，队长将统筹规划与验收", "success");
        }
        await this.loadSquadTasks();
        if (escalated?.id) {
          await this.openSquadWorkbench(escalated.id);
        }
      } catch (error) {
        if (el("ma-squad-task-message")) el("ma-squad-task-message").textContent = error.message;
        if (typeof this.showNotification === "function") {
          this.showNotification(error.message, "danger");
        }
      } finally {
        if (btn) btn.disabled = false;
      }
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
      if (this.isSoloJob(currentTask)) {
        this.openSquadWorkbench(this.squadTaskID, "console");
        return;
      }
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
    },

    escapeSoloHtml(str) {
      if (typeof this.escapeHtml === "function") return this.escapeHtml(str || "");
      return String(str || "")
        .replace(/&/g, "&amp;")
        .replace(/</g, "&lt;")
        .replace(/>/g, "&gt;")
        .replace(/"/g, "&quot;")
        .replace(/'/g, "&#39;");
    },

    formatSoloTime(ts) {
      if (!ts) return "";
      const d = new Date(ts);
      if (isNaN(d.getTime())) return "";
      return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
    },

    getSoloConversationTurns(job) {
      if (!job) return [];
      const runs = Array.isArray(job.runs) ? job.runs : [];
      const issues = Array.isArray(job.issues) ? job.issues : [];
      const root = issues[0] || null;
      const issueByID = new Map();
      issues.forEach(i => { if (i && i.id) issueByID.set(i.id, i); });
      const termStatusMap = { done: "done", failed: "failed", blocked: "failed", cancelled: "cancelled" };
      const findRunForTurn = (issueID, runID) => {
        if (runID) {
          const exact = runs.find(r => r.id === runID);
          if (exact) return exact;
        }
        if (!issueID) return null;
        const matched = runs.filter(r => r.issue_id === issueID);
        return matched.length > 0 ? matched[matched.length - 1] : null;
      };
      if (Array.isArray(job.solo_turns) && job.solo_turns.length > 0) {
        return job.solo_turns.map((turn, idx) => {
          const issue = issueByID.get(turn.issue_id) || null;
          let status = turn.status || "done";
          let error = turn.error || "";
          if (status === "queued" || status === "running") {
            if (issue && termStatusMap[issue.status]) {
              status = termStatusMap[issue.status];
              if (!error && (status === "failed" || status === "cancelled")) {
                error = issue.error || root?.error || ((issue.phase === "job_timeout" || issue.phase === "turn_timeout") ? "本轮任务执行超时已终止" : "本轮任务已被系统终止");
              }
            } else if (root && termStatusMap[root.status]) {
              status = termStatusMap[root.status];
              if (!error && (status === "failed" || status === "cancelled")) {
                error = issue?.error || root.error || "任务已终止，请查看调度诊断明细";
              }
            }
          }
          const summary = turn.summary || issue?.result?.summary || "";
          const report = turn.report || issue?.result?.report || "";
          return {
            turn: turn.turn || idx + 1,
            session_gen: turn.session_gen || 0,
            issue_id: turn.issue_id || "",
            issue_status: issue?.status || "",
            issue_phase: issue?.phase || "",
            agent_id: issue?.agent_id || job.direct_agent_id || "",
            run_id: turn.run_id || "",
            author: turn.author || job.owner || "user",
            prompt: turn.prompt || "",
            summary,
            report,
            status,
            error,
            session_reset: Boolean(turn.session_reset),
            created_at: turn.created_at || "",
            completed_at: turn.completed_at || "",
            run: findRunForTurn(turn.issue_id, turn.run_id),
          };
        });
      }
      const nonRoot = issues.filter(i => i.kind !== "root");
      if (nonRoot.length === 0) {
        if (!root) return [];
        return [{
          turn: 1,
          session_gen: job.solo_session_gen || 0,
          issue_id: root.id || "",
          issue_status: root.status || "",
          issue_phase: root.phase || "",
          agent_id: root.agent_id || job.direct_agent_id || "",
          run_id: "",
          author: job.owner || "user",
          prompt: job.task_description || job.symptom || job.title || "",
          summary: root.result?.summary || "",
          report: root.result?.report || "",
          status: root.status === "todo" ? "queued" : (root.status === "in_progress" ? "running" : (termStatusMap[root.status] || root.status || "done")),
          error: root.error || "",
          session_reset: false,
          created_at: job.created_at || "",
          completed_at: job.updated_at || "",
          run: runs[runs.length - 1] || null,
        }];
      }
      return nonRoot.map((iss, idx) => {
        const stMap = { todo: "queued", in_progress: "running", done: "done", blocked: "failed", failed: "failed", cancelled: "cancelled" };
        const run = findRunForTurn(iss.id, "");
        const mappedStatus = stMap[iss.status] || iss.status || "done";
        const mappedErr = iss.error || ((mappedStatus === "failed" || mappedStatus === "cancelled") ? (root?.error || "") : "");
        return {
          turn: iss.solo_turn || idx + 1,
          session_gen: iss.solo_session_gen || 0,
          issue_id: iss.id || "",
          issue_status: iss.status || "",
          issue_phase: iss.phase || "",
          agent_id: iss.agent_id || job.direct_agent_id || "",
          run_id: run?.id || "",
          author: job.owner || "user",
          prompt: iss.question || job.task_description || iss.title || "",
          summary: iss.result?.summary || "",
          report: iss.result?.report || "",
          status: mappedStatus,
          error: mappedErr,
          session_reset: false,
          created_at: iss.queued_at || iss.started_at || job.created_at || "",
          completed_at: run?.completed_at || "",
          run,
        };
      });
    },

    buildSoloTurnDiagnosticTrace(job, turn, isLatestTurn = false) {
      const root = Array.isArray(job?.issues) ? job.issues[0] : null;
      const rootID = root?.id || "";
      const problems = Array.isArray(job?.problems) ? job.problems : [];
      const events = Array.isArray(job?.events) ? job.events : [];

      const matchedProblems = problems.filter(p =>
        (turn.issue_id && p.issue_id === turn.issue_id) ||
        (isLatestTurn && (!p.issue_id || (rootID && p.issue_id === rootID)))
      );
      const matchedEvents = events.filter(ev => {
        if (turn.issue_id && ev.issue_id === turn.issue_id) return true;
        if (isLatestTurn && (!ev.issue_id || (rootID && ev.issue_id === rootID))) {
          return /^(job\.timeout|job\.failed|solo\.(turn_timeout|queue_timeout|stalled|blocked)|problem\.reported|run\.)/.test(ev.type || "");
        }
        return false;
      });

      const lines = [
        `[调度状态] Job=${job?.id || "-"} | Issue=${turn.issue_id || "-"} | Turn=#${turn.turn} | Status=${turn.status || "-"} | Phase=${turn.issue_phase || root?.phase || "-"} | Agent=${turn.agent_id || job?.direct_agent_id || "-"}`
      ];
      matchedProblems.forEach(p => {
        const ts = this.formatSoloTime(p.at);
        lines.push(`[问题告警${ts ? " " + ts : ""}] (${p.severity || "warning"}/${p.code || "-"}) ${p.message || ""}`);
      });
      matchedEvents.slice(-20).forEach(ev => {
        const ts = this.formatSoloTime(ev.at);
        lines.push(`[调度事件${ts ? " " + ts : ""}] (${ev.type || "-"}) ${ev.detail || ""}`);
      });
      if (turn.error) {
        lines.push(`[失败/中止原因] ${turn.error}`);
      } else if (isLatestTurn && root?.error && (turn.status === "failed" || turn.status === "cancelled")) {
        lines.push(`[失败/中止原因] ${root.error}`);
      }
      const matchedCount = matchedProblems.length + matchedEvents.length;
      const hasSignals = Boolean(matchedCount > 0 || turn.error || turn.status === "failed" || turn.status === "cancelled");
      return { hasSignals, matchedCount, text: lines.join("\n") };
    },

    isSoloTurnRunning(job) {
      if (!job) return false;
      const turns = this.getSoloConversationTurns(job);
      if (turns.some(t => ["queued", "running"].includes(t.status))) return true;
      return Boolean((job.issues || []).some(i => i.kind !== "root" && ["todo", "in_progress"].includes(i.status)));
    },

    onSoloTraceToggle(key, isOpen) {
      if (!this._soloTraceOpenMap) this._soloTraceOpenMap = {};
      this._soloTraceOpenMap[key] = Boolean(isOpen);
    },

    renderSoloDeliverableHtml(rawText) {
      const content = String(rawText || "");
      if (typeof this.formatMarkdown === "function") {
        return this.formatMarkdown(content);
      }
      if (typeof this.renderMarkdown === "function") {
        return this.renderMarkdown(content);
      }
      return `<pre style="white-space:pre-wrap;margin:0;">${this.escapeSoloHtml(content)}</pre>`;
    },

    renderSoloConversationHTML(job, prefix = "ma-solo") {
      const turns = this.getSoloConversationTurns(job);
      if (!turns.length) {
        return '<div class="ma-hint" style="padding: 16px; text-align: center;">暂无对话轮次记录，请在下方输入问题开始交流。</div>';
      }
      const agentName = (job.config?.agents || this.multiAgentConfig?.agents || []).find(a => a.id === job.direct_agent_id)?.name || job.direct_agent_id || "独立专家";
      const openMap = this._soloTraceOpenMap || {};
      const statusTextMap = {
        queued: "⏳ 排队等待执行器认领",
        running: "⚡ 专家执行推演中",
        done: "✅ 已交付",
        failed: "❌ 执行失败 / 阻塞",
        cancelled: "⏹️ 已停止",
      };
      return turns.map((turn, idx) => {
        const parts = [];
        if (idx > 0 && turn.session_reset) {
          parts.push(`<div class="ma-solo-session-divider">🔄 已开启全新会话上下文（第 ${Number(turn.session_gen || 0) + 1} 代）</div>`);
        }
        const timeStr = this.formatSoloTime(turn.created_at);
        parts.push(`<div class="ma-solo-turn" data-solo-turn="${turn.turn}">`);
        parts.push(
          `<div class="ma-solo-user-bubble">` +
          `<div class="ma-solo-user-header"><span>👤 ${this.escapeSoloHtml(turn.author || "user")} · 第 ${turn.turn} 轮</span><span>${this.escapeSoloHtml(timeStr)}</span></div>` +
          `<div class="ma-solo-user-text">${this.escapeSoloHtml(turn.prompt)}</div>` +
          `</div>`
        );

        const traceKey = `${prefix}:${job.id}:${turn.turn}:${turn.issue_id}`;
        const isActive = ["queued", "running"].includes(turn.status);
        const traceOpen = Object.prototype.hasOwnProperty.call(openMap, traceKey) ? Boolean(openMap[traceKey]) : (isActive || turn.status === "failed");
        const cleanOutput = typeof this.stripAnsiSequences === "function"
          ? this.stripAnsiSequences(turn.run?.output || "")
          : String(turn.run?.output || "");
        const diag = this.buildSoloTurnDiagnosticTrace(job, turn, idx === turns.length - 1);
        let tracePreview = "";
        if (cleanOutput.trim()) {
          tracePreview = this.escapeSoloHtml(cleanOutput);
          if (diag.hasSignals && (turn.status === "failed" || turn.status === "cancelled")) {
            tracePreview += "\n\n" + this.escapeSoloHtml(diag.text);
          }
        } else if (isActive) {
          tracePreview = diag.matchedCount > 0
            ? this.escapeSoloHtml("⏳ 正在等待宿主机执行器认领与实时日志回传...\n\n" + diag.text)
            : "⏳ 正在等待宿主机执行器认领与实时日志回传（尚未产生终端输出）...";
        } else if (diag.hasSignals) {
          tracePreview = this.escapeSoloHtml(diag.text);
        } else {
          tracePreview = "本轮无额外终端 trace 输出";
        }
        parts.push(
          `<details class="ma-solo-trace-details"${traceOpen ? " open" : ""} ontoggle="app.onSoloTraceToggle('${this.escapeSoloHtml(traceKey)}', this.open)">` +
          `<summary>🖥️ 执行过程与终端输出 · ${this.escapeSoloHtml(statusTextMap[turn.status] || turn.status)}</summary>` +
          `<pre class="ma-solo-trace-output">${tracePreview}</pre>` +
          `</details>`
        );

        const deliverable = turn.report || turn.summary || "";
        const isErr = turn.status === "failed" || turn.status === "cancelled";
        const bodyHtml = deliverable
          ? this.renderSoloDeliverableHtml(deliverable)
          : (isActive
            ? '<span style="color:var(--text-muted);">专家正在分析与生成回复，完成后将自动呈现...</span>'
            : (turn.error ? `<span style="color:#ef4444;">⚠️ ${this.escapeSoloHtml(turn.error)}</span>` : '<span style="color:var(--text-muted);">暂无文本回复</span>'));
        const errBanner = (isErr && turn.error && deliverable)
          ? `<div style="color:#ef4444;font-size:12px;margin-bottom:6px;">⚠️ ${this.escapeSoloHtml(turn.error)}</div>`
          : "";
        const copyBtn = deliverable
          ? `<button type="button" class="btn btn-secondary btn-xs" onclick="app.copySoloTurnReport(${turn.turn})" style="padding:1px 7px;font-size:11px;">📋 复制本轮结果</button>`
          : "";
        parts.push(
          `<div class="ma-solo-assistant-card${isErr ? " is-error" : ""}">` +
          `<div class="ma-solo-assistant-header">` +
          `<span>⚡ ${this.escapeSoloHtml(agentName)} · 第 ${turn.turn} 轮回复 <small style="color:var(--text-muted);">(${this.escapeSoloHtml(statusTextMap[turn.status] || turn.status)})</small></span>` +
          `${copyBtn}` +
          `</div>` +
          `${errBanner}` +
          `<div class="ma-solo-assistant-body">${bodyHtml}</div>` +
          `</div>`
        );
        parts.push("</div>");
        return parts.join("");
      }).join("");
    },

    scrollToSoloArtifacts() {
      const target = el("ma-wb-solo-artifacts");
      if (target && !target.hidden) {
        if (typeof target.scrollIntoView === "function") {
          target.scrollIntoView({ behavior: "smooth", block: "nearest" });
        }
        if (target.classList && typeof target.classList.add === "function") {
          target.classList.add("ma-drawer-section-highlight");
          setTimeout(() => {
            if (target.classList && typeof target.classList.remove === "function") {
              target.classList.remove("ma-drawer-section-highlight");
            }
          }, 1600);
        }
      }
    },

    renderSoloChatPanel(job, prefix = "ma-solo") {
      if (!job || !this.isSoloJob(job)) return;
      const metaEl = el(`${prefix}-chat-meta`);
      const threadEl = el(`${prefix}-chat-thread`);
      const turnsEl = prefix === "ma-wb-solo" ? (el(`${prefix}-chat-turns`) || threadEl) : threadEl;
      const sendBtn = el(`${prefix}-send-btn`);
      const stopBtn = el(`${prefix}-stop-turn-btn`);
      const inputEl = el(`${prefix}-composer-input`);
      const turns = this.getSoloConversationTurns(job);
      const running = this.isSoloTurnRunning(job);
      const canManage = typeof this.canManageSquadTask === "function" ? this.canManageSquadTask(job) : true;
      const agentName = (job.config?.agents || this.multiAgentConfig?.agents || []).find(a => a.id === job.direct_agent_id)?.name || job.direct_agent_id || "独立专家";
      const sessionGen = Number(job.solo_session_gen || 0);
      const rootStatus = job.issues?.[0]?.status || job.status || "";
      const finalizedArtifacts = (job.artifacts || []).filter(a => a && (a.status === "finalized" || a.status === "verified"));

      if (metaEl) {
        const sessionLabel = sessionGen > 0 ? `🔗 延续会话上下文 (Gen #${sessionGen + 1})` : "🔗 延续会话上下文";
        const rootError = job.issues?.[0]?.error || "";
        const warnBadge = (!running && (rootStatus === "failed" || rootStatus === "blocked"))
          ? `<span class="ma-solo-status-warn" style="color:#f59e0b;font-size:11px;font-weight:600;" title="${this.escapeSoloHtml(rootError)}">⚠️ ${rootStatus === "blocked" ? "待重发/人工介入" : "上轮已终止 · 可直接追问"}</span>`
          : "";
        const artifactJumpBadge = (prefix === "ma-wb-solo" && finalizedArtifacts.length > 0)
          ? `<button type="button" class="ma-solo-artifacts-jump-badge" onclick="app.scrollToSoloArtifacts()" title="跳转至回复下方的生成附件与下载列表">📎 附件 ${finalizedArtifacts.length}</button>`
          : "";
        metaEl.innerHTML =
          `<strong>⚡ ${this.escapeSoloHtml(agentName)}</strong>` +
          `<span class="ma-solo-turn-badge">💬 共 ${turns.length} 轮对话</span>` +
          `<span class="ma-solo-session-badge">${sessionLabel}</span>` +
          artifactJumpBadge +
          warnBadge +
          (job.archive_id || job.archive_name
            ? (() => {
                const arcMeta = this.getArchiveDisplayMeta ? this.getArchiveDisplayMeta(job.archive_id, job) : null;
                const arcText = arcMeta ? arcMeta.label : (job.archive_remark || job.archive_name || job.archive_id);
                const arcTitle = arcMeta ? arcMeta.title : (job.archive_name || job.archive_id || "");
                return `<span title="${this.escapeSoloHtml(arcTitle)}">📁 ${this.escapeSoloHtml(arcText)}</span>`;
              })()
            : "");
      }
      if (prefix === "ma-wb-solo" && typeof this.renderTaskArtifactsCard === "function") {
        const soloArtEl = el("ma-wb-solo-artifacts");
        if (soloArtEl) this.renderTaskArtifactsCard(soloArtEl, job);
      }
      if (threadEl && turnsEl) {
        const prevCount = Number(threadEl.dataset?.turnCount || 0);
        const nearBottom = (threadEl.scrollHeight - threadEl.scrollTop - threadEl.clientHeight) < 80;
        turnsEl.innerHTML = this.renderSoloConversationHTML(job, prefix);
        if (threadEl.dataset) threadEl.dataset.turnCount = String(turns.length);
        if ((prevCount > 0 && turns.length > prevCount) || (running && nearBottom)) {
          threadEl.scrollTop = threadEl.scrollHeight;
        } else if (prevCount === 0 && !running) {
          threadEl.scrollTop = 0;
        }
      }
      if (stopBtn) {
        stopBtn.hidden = !(running && canManage);
        stopBtn.style.display = (running && canManage) ? "inline-flex" : "none";
      }
      if (sendBtn) {
        const isBlockedCancel = !running && rootStatus === "cancelled" && turns.length === 0;
        sendBtn.disabled = running || !canManage || isBlockedCancel;
        sendBtn.textContent = running ? "⏳ 专家回复中..." : "➤ 发送追问";
      }
      if (inputEl && !canManage) {
        inputEl.disabled = true;
      } else if (inputEl) {
        inputEl.disabled = false;
      }
    },

    fillSoloQuickPrompt(prefix, promptText) {
      const inputEl = el(`${prefix}-composer-input`);
      if (!inputEl) return;
      inputEl.value = promptText || "";
      if (typeof inputEl.focus === "function") inputEl.focus();
    },

    onSoloComposerKeydown(event, prefix) {
      if (event && event.key === "Enter" && (event.ctrlKey || event.metaKey)) {
        if (typeof event.preventDefault === "function") event.preventDefault();
        this.submitSoloTurn(prefix);
      }
    },

    getActiveSoloJob() {
      if (this.isSoloJob(this.multiAgentJob) && el("modal-diagnosis")?.classList?.contains?.("active")) {
        return this.multiAgentJob;
      }
      if (this.isSoloJob(this.squadTaskJob)) return this.squadTaskJob;
      if (this.isSoloJob(this.multiAgentJob)) return this.multiAgentJob;
      return null;
    },

    async submitSoloTurn(prefix = "ma-solo") {
      const job = prefix === "ma-wb-solo"
        ? (this.multiAgentJob || this.squadTaskJob)
        : (this.squadTaskJob || this.multiAgentJob);
      if (!job || !job.id) return;
      const inputEl = el(`${prefix}-composer-input`);
      const resetEl = el(`${prefix}-reset-session`);
      const sendBtn = el(`${prefix}-send-btn`);
      const message = (inputEl?.value || "").trim();
      const resetSession = Boolean(resetEl?.checked);
      if (!message && !["failed", "blocked", "cancelled"].includes(job.issues?.[0]?.status || job.status)) {
        if (typeof this.showNotification === "function") this.showNotification("请输入追问内容后再发送", "warning");
        inputEl?.focus?.();
        return;
      }
      if (sendBtn) sendBtn.disabled = true;
      try {
        const res = await this.multiAgentRequest(`squad-tasks/${encodeURIComponent(job.id)}/solo-turn`, "POST", {
          message,
          reset_session: resetSession,
        });
        if (inputEl) inputEl.value = "";
        if (resetEl) resetEl.checked = false;
        const updatedJob = res?.job || await this.multiAgentRequest(`jobs/${encodeURIComponent(job.id)}`);
        if (updatedJob) {
          if (this.squadTaskJob?.id === updatedJob.id) this.renderSquadTask(updatedJob);
          if (this.multiAgentJob?.id === updatedJob.id) {
            this.multiAgentJob = updatedJob;
            if (typeof this.renderMultiAgentJob === "function") this.renderMultiAgentJob();
          }
        }
        if (typeof this.loadSquadTasks === "function") this.loadSquadTasks();
        if (typeof this.selectMultiAgentJob === "function" && this.multiAgentJob?.id === job.id) {
          this.selectMultiAgentJob(job.id);
        }
      } catch (err) {
        if (typeof this.showNotification === "function") this.showNotification(`发送追问失败: ${err.message}`, "error");
      } finally {
        if (sendBtn) sendBtn.disabled = this.isSoloTurnRunning(this.squadTaskJob || this.multiAgentJob);
      }
    },

    async cancelSoloActiveTurn() {
      const job = this.getActiveSoloJob() || this.squadTaskJob || this.multiAgentJob;
      if (!job || !job.id) return;
      try {
        const res = await this.multiAgentRequest(`squad-tasks/${encodeURIComponent(job.id)}/solo-cancel-turn`, "POST", {});
        const updatedJob = res?.job || await this.multiAgentRequest(`jobs/${encodeURIComponent(job.id)}`);
        if (updatedJob) {
          if (this.squadTaskJob?.id === updatedJob.id) this.renderSquadTask(updatedJob);
          if (this.multiAgentJob?.id === updatedJob.id) {
            this.multiAgentJob = updatedJob;
            if (typeof this.renderMultiAgentJob === "function") this.renderMultiAgentJob();
          }
        }
        if (typeof this.loadSquadTasks === "function") this.loadSquadTasks();
        if (typeof this.showNotification === "function") this.showNotification("已停止当前轮次执行", "info");
      } catch (err) {
        if (typeof this.showNotification === "function") this.showNotification(`停止当前轮次失败: ${err.message}`, "error");
      }
    },

    copySoloTurnReport(turnNumber) {
      const job = this.getActiveSoloJob() || this.squadTaskJob || this.multiAgentJob;
      if (!job) return;
      const turn = this.getSoloConversationTurns(job).find(t => t.turn === turnNumber);
      const textToCopy = turn?.report || turn?.summary || "";
      if (!textToCopy) return;
      if (typeof navigator !== "undefined" && navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
        navigator.clipboard.writeText(textToCopy);
        if (typeof this.showNotification === "function") this.showNotification(`已复制第 ${turnNumber} 轮回复内容`, "info");
      }
    },

    toggleSoloRawInspector() {
      this.soloRawInspectorOpen = !this.soloRawInspectorOpen;
      if (typeof this.applyWorkbenchViewMode === "function") {
        this.applyWorkbenchViewMode();
      }
    }
  });

  if (typeof document !== "undefined" && typeof document.addEventListener === "function") {
    document.addEventListener("keydown", (event) => {
      if (event && event.key === "Escape" && app.squadContextDrawerOpen && typeof app.closeSquadContextDrawer === "function") {
        app.closeSquadContextDrawer();
      }
    });
  }
})();
