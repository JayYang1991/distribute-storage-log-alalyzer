// Durable diagnostic issue center. Model/log content is always rendered as text.
(function () {
  const app = window.app;


  const el = (id) => document.getElementById(id);
  const text = (tag, value) => { const node = document.createElement(tag); node.textContent = value; return node; };
  const states = { todo: "待开始", in_progress: "进行中", blocked: "阻塞", in_review: "待 SRE 审阅", done: "已完成", failed: "失败，需人工处理", cancelled: "已取消" };
  const button = (label, action) => { const node = text("button", label); node.className = "btn btn-secondary btn-sm"; node.onclick = action; return node; };
  Object.assign(app, {
    renderContextOperationVerification(container, job, issue) {
      if (job.report_hierarchy) container.append(text("p", `分层报告索引：版本 ${job.report_hierarchy.generation} · ${job.report_hierarchy.groups.length} 个分组；摘要仅作导航，验收引用原始阶段报告。`));
      if (job.inference_budget) {
        const b = job.inference_budget;
        container.append(text("p", `任务累计预留：${b.calls || 0} 次调用 · 输入 ${b.input_tokens || 0} · 输出 ${b.output_tokens || 0} Token · 成本 ${b.cost_microusd || 0} 微美元${b.unknown_cost ? "（成本不完整）" : ""}${b.estimated ? " · Token 含估算" : ""}${b.opaque ? " · 包含不可观测的原生/代理调用" : ""}`));
      }
      if (issue.recovery) container.append(text("p", `平台恢复状态：${issue.recovery.state} · ${issue.recovery.action} · 第 ${issue.recovery.generation} 代`));
      const button = document.createElement("button");
      button.className = "btn btn-secondary btn-xs";
      button.textContent = "查看操作回执与人工核验";
      const panel = document.createElement("div");
      container.append(button, panel);
      const load = async () => {
        panel.replaceChildren();
        try {
          const data = await this.multiAgentRequest(`operations/${job.id}`, "GET");
          const operations = (data.operations || []).filter(op => issue.kind === "root" || op.issue_id === issue.id);
          if (!operations.length) { panel.append(text("p", "暂无需要持久化的状态操作")); return; }
          operations.forEach(op => {
            const row = document.createElement("div");
            row.className = "ma-audit-card";
            row.append(text("p", `${op.tool} · ${op.state} · ${op.key}`));
            row.append(text("pre", op.request || ""));
            if (op.result_ref) {
              const view = document.createElement("button");
              view.className = "btn btn-secondary btn-xs"; view.textContent = "读取持久化结果";
              view.onclick = async () => {
                try { const result = await this.multiAgentRequest(`operations/${job.id}?issue_id=${encodeURIComponent(op.issue_id)}&result_ref=${encodeURIComponent(op.result_ref)}`, "GET"); row.append(text("pre", result.content || "")); }
                catch (error) { this.showNotification(error.message, "danger"); }
              }; row.append(view);
            }
            (op.resolutions || []).forEach(record => row.append(text("p", `管理员 ${record.actor} 核验为 ${record.outcome}：${record.reason}`)));
            if (["executing", "uncertain"].includes(op.state)) {
              row.append(text("p", "执行结果不确定，禁止自动重放；请先停止执行并核验外部结果。人工记录不等于平台自动验证。"));
              if (this.currentUser?.role === "admin") {
                ["not_executed", "completed"].forEach(outcome => {
                  const resolve = document.createElement("button"); resolve.className = "btn btn-secondary btn-xs";
                  resolve.textContent = outcome === "completed" ? "记录已核验完成" : "记录未执行，允许重试";
                  resolve.disabled = (job.runs || []).some(run => run.issue_id === op.issue_id && run.status === "running");
                  resolve.onclick = async () => {
                    let body = null;
                    if (typeof this.showManualVerificationModal === "function") {
                      const payload = await this.showManualVerificationModal({ op, outcome });
                      if (!payload) return;
                      body = Object.assign({ key: op.key }, payload);
                    } else {
                      const reason = typeof this.promptModal === "function"
                        ? await this.promptModal({ title: "人工核验", message: "请填写实际核验方法和依据；不要将模型推测作为执行证明。" })
                        : (window.prompt ? window.prompt("请填写实际核验方法和依据；不要将模型推测作为执行证明。") : "");
                      if (!reason?.trim()) return;
                      body = { key: op.key, outcome, reason: reason.trim() };
                      if (outcome === "completed") {
                        const ref = typeof this.promptModal === "function"
                          ? await this.promptModal({ title: "同阶段结果引用", message: "已检查的同阶段结果引用（没有原始回执可留空）：", defaultValue: op.result_ref || "" })
                          : (window.prompt ? window.prompt("已检查的同阶段结果引用（没有原始回执可留空）", op.result_ref || "") : "");
                        if (ref === null) return;
                        body.result_ref = ref.trim();
                        if (!body.result_ref) {
                          const observed = typeof this.promptModal === "function"
                            ? await this.promptModal({ title: "观察结果", message: "请填写实际观察到的外部执行结果。" })
                            : (window.prompt ? window.prompt("请填写实际观察到的外部执行结果。") : "");
                          if (!observed?.trim()) return;
                          body.proof = { source: "administrator inspection", observed_result: observed.trim() };
                        }
                      }
                      const ok = typeof this.confirmModal === "function"
                        ? await this.confirmModal({ title: "核验确认", message: "确认已核验操作实际结果？此记录会影响后续是否允许重试，并写入审计日志。", type: "warning" })
                        : (window.confirm ? window.confirm("确认已核验操作实际结果？此记录会影响后续是否允许重试，并写入审计日志。") : true);
                      if (!ok) return;
                    }
                    try { await this.multiAgentRequest(`operations/${job.id}`, "POST", body); await load(); }
                    catch (error) { this.showNotification(error.message, "danger"); }
                  }; row.append(resolve);
                });
              }
            }
            panel.append(row);
          });
        } catch (error) { panel.append(text("p", error.message)); }
      };
      button.onclick = load;
    },

  getDiagnosisContextStatus(issue) {
    if (Number(issue.unverified_operations) > 0) return `有 ${Number(issue.unverified_operations)} 项操作待核验`;
    if (issue.phase === "inference_budget_exhausted") return "推理预算耗尽，已暂停";
    const phases = { context_checkpoint_resume: "正在从检查点恢复", context_resuming: "正在恢复执行", context_recovered: "已恢复继续执行", context_recovery_failed: "恢复失败，已暂停", context_compaction: "正在整理历史", context_recovery: "正在恢复上下文", native_context_recovery: "正在重建会话" };
    if (issue.status === "in_progress" && phases[issue.phase]) return phases[issue.phase];
    const recovered = Math.max(0, Number(issue.context_recoveries) || 0);
    const compacted = Math.max(0, Number(issue.context_compactions) || 0);
    return recovered || compacted ? `已恢复 ${recovered} 次 · 整理历史 ${compacted} 次` : "";
  },
    canManageMultiAgentJob(job) {
      const user = this.currentUser;
      return Boolean(job && user && (user.role === "admin" || (user.username && user.username === job.owner)));
    },

    updateMultiAgentJobControls(job) {
      const canManage = this.canManageMultiAgentJob(job);
      const status = job?.issues?.[0]?.status;
      const canStop = canManage && (status === "in_progress" || (job.kind === "squad" && status === "blocked"));
      const cancelBtn = el("ma-cancel");
      if (cancelBtn) {
        cancelBtn.textContent = "停止任务";
        cancelBtn.disabled = !canStop;
        cancelBtn.style.display = canStop ? "inline-block" : "none";
      }
      const rerunReporterBtn = el("btn-ma-rerun-reporter");
      if (rerunReporterBtn) {
        const canRerunReporter = canManage && status === "done";
        rerunReporterBtn.disabled = !canRerunReporter;
        rerunReporterBtn.style.display = canRerunReporter ? "inline-flex" : "none";
      }
      const deleteBtn = el("btn-ma-delete-job");
      if (deleteBtn) { deleteBtn.disabled = !canManage; deleteBtn.hidden = !canManage; }
    },

    multiAgentJob: null,
    multiAgentJobsList: [],
    multiAgentTimer: null,
    multiAgentDetailID: null,
    multiAgentConfig: null,
    multiAgentConfigDirty: false,
    multiAgentEditingID: null,
    multiAgentDesignResult: null,
    multiAgentDesignRequest: null,
    multiAgentDesignSnapshot: null,
    multiAgentEditingSkillID: null,
    multiAgentSkillDesignResult: null,
    multiAgentSkillDesignRequest: null,
    multiAgentSkillDesignSnapshot: null,
    multiAgentSkillTelemetry: {},
    multiAgentSkillActiveFile: "SKILL.md",
    multiAgentSkillRawVisible: true,
    multiAgentRuntimeSyncPollTimer: null,
    multiAgentRuntimeSyncPollCount: 0,
    multiAgentRuntimes: [],
    multiAgentInspectorTab: "thread",
    multiAgentUserTabSelected: false,
    currentPeekEvidenceID: null,
    multiAgentFilterAgentID: null,
    multiAgentEvidenceFilter: "all",
    multiAgentSelectedRunID: null,
    multiAgentUserSelectedRun: false,
    multiAgentWorkbenchView: "board",
    multiAgentPreferredView: null,
    multiAgentTerminalFullscreen: false,
    multiAgentTerminalFilter: "",

    getMultiAgentFinalDeliverable(job) {
      if (!job) return null;
      // 1. 若 job 顶层已有最终报告结构
      if (job.result && (job.result.report || job.result.summary || job.result.verdict)) {
        return {
          id: job.issues?.find(i => i.kind === "synthesis" || i.kind === "squad_leader")?.id || (job.issues && job.issues[0]?.id) || "root",
          result: job.result,
          status: job.status || "done",
          title: job.title || "最终诊断报告",
          isSyntheticRoot: true
        };
      }
      if (!job.issues || !job.issues.length) return null;

      // 2. 存在 kind === "synthesis" 且有交付结果的 Issue（多 Agent 根因综合）
      const synth = job.issues.find(i => i.kind === "synthesis" && i.result && (i.result.report || i.result.summary || i.result.verdict));
      if (synth) return synth;

      // 3. 存在 kind === "squad_leader" 且有交付结果的 Issue（小队长汇总交付）
      const leaderIssues = job.issues.filter(i => (i.kind === "squad_leader" || i.phase === "coordination" || (job.squad?.leader_agent_id && i.agent_id === job.squad.leader_agent_id)) && i.result && (i.result.report || i.result.summary));
      if (leaderIssues.length > 0) return leaderIssues.slice(-1)[0];

      // 4. 存在 root issue 且有交付结果
      const rootIssue = job.issues.find(i => i.kind === "root" && i.result && (i.result.report || i.result.summary));
      if (rootIssue) return rootIssue;

      // 5. 任意已完成并产出交付报告的阶段 Issue（倒序优先获取最新结论）
      const anyWithReport = job.issues.slice().reverse().find(i => i.result && (i.result.report || i.result.summary));
      if (anyWithReport) return anyWithReport;

      return null;
    },

    applyWorkbenchViewMode() {
      const isSolo = typeof this.isSoloJob === "function"
        ? this.isSoloJob(this.multiAgentJob)
        : Boolean(this.multiAgentJob && (this.multiAgentJob.kind === "solo" || this.multiAgentJob.execution_mode === "direct"));
      let mode = this.multiAgentWorkbenchView || (isSolo ? "console" : "board");
      const finalDeliverable = this.getMultiAgentFinalDeliverable ? this.getMultiAgentFinalDeliverable(this.multiAgentJob) : null;
      const isJobDone = this.multiAgentJob?.status === "done" || this.multiAgentJob?.issues?.[0]?.status === "done";
      const hasDeliverableReport = Boolean(finalDeliverable && finalDeliverable.result && (finalDeliverable.result.report || finalDeliverable.result.summary));
      const hasJobReports = Boolean(this.multiAgentJob?.log_analyses?.length || Object.keys(this.multiAgentJob?.materializations || {}).length);

      // 独立专家工作台采用纯对话式流式工作区，不展示交付报告模式
      if (isSolo) {
        mode = "console";
        this.multiAgentWorkbenchView = "console";
      }

      // 智能纠偏：若当前被设为 report 模式，但任务未完成且根本不存在任何交付报告/分析输出，自动纠偏为看板或控制台
      if (mode === "report" && !hasDeliverableReport && !isJobDone && !hasJobReports) {
        mode = isSolo ? "console" : "board";
        this.multiAgentWorkbenchView = mode;
      }

      const viewSwitcher = el("ma-workbench-view-switcher");
      const btnReport = el("btn-ma-view-report");
      const btnBoard = el("btn-ma-view-board");
      const btnConsole = el("btn-ma-view-console");
      const btnSubHistory = el("ma-subtab-btn-history");
      const paneSubHistory = el("ma-subpane-history");
      if (viewSwitcher) {
        viewSwitcher.hidden = isSolo;
        viewSwitcher.style.display = isSolo ? "none" : "";
      }
      if (btnReport) {
        btnReport.hidden = isSolo;
        btnReport.style.display = isSolo ? "none" : "";
        btnReport.classList.toggle("active", !isSolo && mode === "report");
        btnReport.textContent = "📑 诊断报告";
      }
      if (btnBoard) {
        btnBoard.classList.toggle("active", !isSolo && mode === "board");
        btnBoard.style.display = isSolo ? "none" : "";
      }
      if (btnConsole) {
        btnConsole.classList.toggle("active", !isSolo && mode === "console");
        btnConsole.style.display = isSolo ? "none" : (mode === "console" ? "inline-flex" : "none");
        btnConsole.textContent = "🖥️ 控制台";
      }
      if (btnSubHistory) {
        btnSubHistory.hidden = isSolo;
        btnSubHistory.style.display = isSolo ? "none" : "inline-flex";
      }
      if (paneSubHistory && isSolo) {
        paneSubHistory.style.display = "none";
      }

      const btnToggleReport = el("btn-toggle-report-mode");
      if (btnToggleReport) {
        btnToggleReport.textContent = mode === "report" ? "🧭 切换至看板" : "📑 全屏报告";
      }

      const wbSoloChat = el("ma-wb-solo-chat-panel");
      if (wbSoloChat) {
        const showWbChat = Boolean(isSolo && mode === "console");
        wbSoloChat.hidden = !showWbChat;
        wbSoloChat.style.display = showWbChat ? "flex" : "none";
        if (showWbChat && typeof this.renderSoloChatPanel === "function" && this.multiAgentJob) {
          this.renderSoloChatPanel(this.multiAgentJob, "ma-wb-solo");
        }
      }

      const panelReport = el("ma-final-diagnosis-panel");
      const statusStrip = el("ma-squad-status-strip");
      const completedBanner = el("ma-squad-completed-banner");
      const dagRibbon = el("ma-dag-ribbon");
      const squadRibbon = el("ma-squad-ribbon");
      const metricsRibbon = el("ma-metrics-ribbon");
      const canvasGrid = document.querySelector(".ma-canvas-grid");
      const blackboardCard = el("ma-blackboard-card");
      const acceptanceCard = el("ma-acceptance-card");
      const issuesPanel = el("ma-issues-panel");
      const inspectorPanel = el("ma-inspector-panel");
      const guidanceCard = el("ma-guidance-card");
      const logDataProcess = el("ma-log-data-process");
      const isSquad = this.multiAgentJob?.kind === "squad";

      const modal = el("modal-diagnosis");
      if (modal) {
        modal.classList.toggle("ma-modal-report-mode", mode === "report");
        modal.classList.toggle("ma-modal-squad-workbench", Boolean(isSquad));
        modal.classList.toggle("ma-modal-squad-standalone", Boolean(isSquad && !this.currentDiagnosisArchiveID));
        modal.classList.toggle("ma-modal-solo-workbench", Boolean(isSolo));
        modal.classList.toggle("ma-modal-solo-raw-open", Boolean(isSolo && this.soloRawInspectorOpen));
        if (mode === "report") {
          modal.classList.add("maximized");
          const icon = el("icon-diag-maximize");
          if (icon) icon.textContent = "🗗";
        }
      }

      if (mode === "report") {
        if (typeof this.initReportScrollTopWatcher === "function") {
          this.initReportScrollTopWatcher();
        }
        if (panelReport) {
          panelReport.style.display = "block";
          panelReport.classList.add("ma-final-report-immersive");
        }
        if (statusStrip) statusStrip.style.display = "none";
        if (completedBanner) completedBanner.hidden = true;
        if (typeof this.closeSquadContextDrawer === "function") this.closeSquadContextDrawer();
        if (dagRibbon) dagRibbon.style.display = "none";
        if (squadRibbon) squadRibbon.style.display = "none";
        if (metricsRibbon) metricsRibbon.style.display = "none";
        if (canvasGrid) canvasGrid.style.display = "none";
        if (blackboardCard) blackboardCard.style.display = "none";
        if (acceptanceCard) acceptanceCard.style.display = "none";
        if (guidanceCard) guidanceCard.style.display = "none";
        if (logDataProcess && (this.multiAgentJob?.log_analyses?.length || Object.keys(this.multiAgentJob?.materializations || {}).length)) {
          logDataProcess.hidden = false;
        }
      } else if (mode === "console") {
        if (panelReport) {
          panelReport.style.display = "none";
          panelReport.classList.remove("ma-final-report-immersive");
        }
        if (statusStrip) statusStrip.style.display = "none";
        if (completedBanner) completedBanner.hidden = true;
        if (typeof this.closeSquadContextDrawer === "function") this.closeSquadContextDrawer();
        if (dagRibbon) dagRibbon.style.display = "none";
        if (squadRibbon) squadRibbon.style.display = "none";
        if (metricsRibbon) metricsRibbon.style.display = "none";
        const showRawSoloCanvas = !isSolo || Boolean(this.soloRawInspectorOpen);
        if (canvasGrid) {
          canvasGrid.style.display = showRawSoloCanvas ? "" : "none";
          canvasGrid.style.gridTemplateColumns = "1fr";
          canvasGrid.classList?.add?.("ma-canvas-console-mode");
        }
        const btnRawInsp = el("btn-wb-solo-raw-inspector");
        if (btnRawInsp) {
          btnRawInsp.textContent = this.soloRawInspectorOpen ? "🔼 收起原始明细" : "🖥️ 原始执行明细";
        }
        if (issuesPanel) issuesPanel.style.display = "none";
        if (inspectorPanel) {
          inspectorPanel.style.display = "flex";
          inspectorPanel.style.width = "100%";
        }
        if (blackboardCard) blackboardCard.style.display = "none";
        if (acceptanceCard) acceptanceCard.style.display = "none";
        if (guidanceCard) guidanceCard.style.display = (isSquad || isSolo) ? "none" : "";
        if (this.multiAgentInspectorTab !== "terminal") {
          this.switchMultiAgentInspectorTab("terminal", true);
        }
      } else { // "board"
        if (statusStrip) statusStrip.style.display = "";
        if (panelReport) {
          panelReport.classList.remove("ma-final-report-immersive");
          if (isSquad || !this.currentFinalDiagnosisIssueID) {
            panelReport.style.display = "none";
          }
        }
        if (completedBanner) {
          completedBanner.hidden = !(isSquad && isJobDone && hasDeliverableReport);
        }
        if (dagRibbon && this.multiAgentJob?.issues?.length) {
          if (isSquad) {
            dagRibbon.style.display = this.squadDagRibbonExpanded ? "block" : "none";
          } else {
            dagRibbon.style.display = "";
          }
        }
        if (squadRibbon && isSquad) squadRibbon.style.display = "";
        if (metricsRibbon) metricsRibbon.style.display = "";
        if (canvasGrid) {
          canvasGrid.style.display = "";
          canvasGrid.style.gridTemplateColumns = "";
          canvasGrid.classList?.remove?.("ma-canvas-console-mode");
          canvasGrid.classList?.toggle?.("is-inspector-open", Boolean(this.maInspectorOpen));
        }
        if (issuesPanel) issuesPanel.style.display = "";
        if (inspectorPanel) {
          inspectorPanel.style.display = "";
          inspectorPanel.style.width = "";
        }
        if (blackboardCard) blackboardCard.style.display = "";
        if (acceptanceCard && isSquad) acceptanceCard.style.display = "";
        if (guidanceCard) guidanceCard.style.display = (isSquad || isSolo) ? "none" : "";
      }
    },

    getReportFontSize() {
      if (typeof localStorage !== "undefined" && localStorage && typeof localStorage.getItem === "function") {
        const stored = parseFloat(localStorage.getItem("diag_report_font_size"));
        if (!isNaN(stored) && stored >= 11 && stored <= 22) return stored;
      }
      return 13.5;
    },

    getReportTOCOpen() {
      if (typeof localStorage !== "undefined" && localStorage && typeof localStorage.getItem === "function") {
        return localStorage.getItem("diag_report_toc_open") !== "false";
      }
      return true;
    },

    adjustReportFontSize(delta) {
      const current = this.reportFontSize || this.getReportFontSize();
      let next = Math.round((current + delta * 1.5) * 10) / 10;
      if (next < 12) next = 12;
      if (next > 18) next = 18;
      this.reportFontSize = next;
      if (typeof localStorage !== "undefined" && localStorage && typeof localStorage.setItem === "function") {
        localStorage.setItem("diag_report_font_size", String(next));
      }
      const markdowns = document.querySelectorAll(".ma-final-report-markdown, .ma-squad-task-markdown");
      markdowns.forEach(m => {
        if (m.style && typeof m.style.setProperty === "function") {
          m.style.setProperty("--report-font-size", `${next}px`);
        }
        m.style.fontSize = `${next}px`;
      });
    },

    toggleReportTOC(force) {
      const aside = el("ma-report-toc-container");
      const btn = el("btn-toggle-report-toc");
      const currentOpen = aside ? aside.style.display !== "none" : this.getReportTOCOpen();
      const targetOpen = force !== undefined ? force : !currentOpen;
      this.reportTOCOpen = targetOpen;
      if (typeof localStorage !== "undefined" && localStorage && typeof localStorage.setItem === "function") {
        localStorage.setItem("diag_report_toc_open", targetOpen ? "true" : "false");
      }
      if (aside) {
        aside.style.display = targetOpen ? "block" : "none";
      }
      if (btn) {
        btn.classList.toggle("active", targetOpen);
      }
    },

    applyReportReaderSettings() {
      this.adjustReportFontSize(0);
      const tocOpen = this.reportTOCOpen !== undefined ? this.reportTOCOpen : this.getReportTOCOpen();
      this.toggleReportTOC(tocOpen);
    },

    buildReportTOC(container, tocAsideEl) {
      if (!tocAsideEl || !container) return;
      if (typeof tocAsideEl.replaceChildren === "function") {
        tocAsideEl.replaceChildren();
      } else {
        tocAsideEl.innerHTML = "";
      }

      const header = document.createElement("div");
      header.className = "ma-report-toc-header";
      header.innerHTML = `<span>📋 目录大纲</span><span style="font-size:10px; cursor:pointer;" onclick="app.toggleReportTOC(false)" title="收起目录">✖</span>`;
      tocAsideEl.append(header);

      const list = document.createElement("ul");
      list.className = "ma-report-toc-list";

      const findOne = (cls) => {
        if (!container) return null;
        if (typeof container.querySelector === "function") return container.querySelector(`.${cls}`);
        if (typeof container.querySelectorAll === "function") {
          const res = container.querySelectorAll(`.${cls}`);
          return (res && res.length) ? res[0] : null;
        }
        if (Array.isArray(container.children)) {
          return container.children.find(c => (c.className || "").includes(cls)) || null;
        }
        return null;
      };

      const findAllHeadings = () => {
        if (!container) return [];
        if (typeof container.querySelectorAll === "function") {
          const res = container.querySelectorAll("h1, h2, h3, h4, h5");
          if (Array.isArray(res)) return res;
          if (res && typeof res.forEach === "function") return Array.from(res);
        }
        if (Array.isArray(container.children)) {
          const validTags = ["h1", "h2", "h3", "h4", "h5"];
          const res = [];
          const recurse = (node) => {
            if (!node) return;
            if (node.tag && validTags.includes(node.tag.toLowerCase())) res.push(node);
            (node.children || []).forEach(recurse);
          };
          recurse(container);
          return res;
        }
        return [];
      };

      const sections = [];
      const summaryCallout = findOne("ma-final-summary-callout");
      if (summaryCallout) {
        if (!summaryCallout.id) summaryCallout.id = "report-sec-summary";
        sections.push({ id: summaryCallout.id, title: "🎯 核心根因与结论", level: 1 });
      }

      const headings = findAllHeadings();
      headings.forEach((h, idx) => {
        if (!h.id) h.id = `report-sec-head-${idx}`;
        const tagName = (h.tagName || h.tag || "h2").toLowerCase();
        const level = parseInt(tagName.substring(1), 10) || 2;
        sections.push({ id: h.id, title: (h.textContent || "").trim(), level: Math.min(level, 3) });
      });

      const actionsCard = findOne("ma-report-actions-card");
      if (actionsCard) {
        if (!actionsCard.id) actionsCard.id = "report-sec-actions";
        sections.push({ id: actionsCard.id, title: "🛠️ 专家建议排障动作", level: 1 });
      }

      const checksCard = findOne("ma-report-checks-card");
      if (checksCard) {
        if (!checksCard.id) checksCard.id = "report-sec-checks";
        sections.push({ id: checksCard.id, title: "📋 验收准则核验记录", level: 1 });
      }

      const evDetails = findOne("ma-report-evidence-card");
      if (evDetails) {
        if (!evDetails.id) evDetails.id = "report-sec-evidence";
        sections.push({ id: evDetails.id, title: "🔍 权威日志证据固化", level: 1 });
      }

      const logDataPanel = typeof el === "function" ? el("ma-log-data-process") : (typeof document !== "undefined" ? document.getElementById("ma-log-data-process") : null);
      if (logDataPanel && !logDataPanel.hidden && logDataPanel.style?.display !== "none") {
        sections.push({ id: "ma-log-data-process", title: "📎 大文件数据与分析过程", level: 1 });
      }

      if (sections.length === 0) {
        const emptyItem = document.createElement("li");
        emptyItem.className = "ma-report-toc-item";
        emptyItem.style.color = "var(--text-dim)";
        emptyItem.textContent = "暂无章节大纲";
        list.append(emptyItem);
      } else {
        sections.forEach(sec => {
          const item = document.createElement("li");
          item.className = `ma-report-toc-item level-${sec.level}`;
          item.textContent = sec.title;
          item.title = sec.title;
          item.onclick = (e) => {
            if (e && e.stopPropagation) e.stopPropagation();
            const target = document.getElementById(sec.id);
            if (!target) return;
            const scrollContainer = typeof el === "function" ? el("ma-report-scroll-container") : (typeof document !== "undefined" ? document.getElementById("ma-report-scroll-container") : null);
            const isReportMode = this.multiAgentWorkbenchView === "report";
            if (isReportMode && scrollContainer && typeof scrollContainer.scrollTo === "function" && typeof target.getBoundingClientRect === "function" && typeof scrollContainer.getBoundingClientRect === "function") {
              const cRect = scrollContainer.getBoundingClientRect();
              const tRect = target.getBoundingClientRect();
              const top = tRect.top - cRect.top + (scrollContainer.scrollTop || 0) - 8;
              scrollContainer.scrollTo({ top: Math.max(0, top), behavior: "smooth" });
            } else if (typeof target.scrollIntoView === "function") {
              target.scrollIntoView({ behavior: "smooth", block: "start" });
            }
            list.querySelectorAll(".ma-report-toc-item").forEach(it => it.classList.remove("active"));
            item.classList.add("active");
          };
          list.append(item);
        });
      }

      tocAsideEl.append(list);
    },

    switchMultiAgentWorkbenchView(mode) {
      this.multiAgentWorkbenchView = mode;
      this.applyWorkbenchViewMode();
      if (mode === "report" && this.multiAgentJob) {
        this.renderMultiAgentFinalDiagnosis(this.multiAgentJob);
      } else if (mode === "console") {
        this.renderMultiAgentDetail(true);
      }
    },

    toggleReportViewFull() {
      const isSolo = typeof this.isSoloJob === "function"
        ? this.isSoloJob(this.multiAgentJob)
        : Boolean(this.multiAgentJob && (this.multiAgentJob.kind === "solo" || this.multiAgentJob.execution_mode === "direct"));
      const target = this.multiAgentWorkbenchView === "report" ? (isSolo ? "console" : "board") : "report";
      this.switchMultiAgentWorkbenchView(target);
    },

    toggleTerminalFullscreen(container, btn) {
      this.multiAgentTerminalFullscreen = !this.multiAgentTerminalFullscreen;
      const termBlock = container || document.querySelector(".ma-terminal-block");
      const toggleBtn = btn || el("btn-toggle-terminal-fullscreen");
      if (termBlock) {
        termBlock.classList.toggle("fullscreen", this.multiAgentTerminalFullscreen);
      }
      if (toggleBtn) {
        toggleBtn.textContent = this.multiAgentTerminalFullscreen ? "⛶ 还原" : "⛶ 最大化";
        toggleBtn.title = this.multiAgentTerminalFullscreen ? "还原协同工作台分栏布局" : "铺满工作区查看实时控制台与推演日志";
      }
    },

    stripAnsiSequences(text) {
      return String(text || "").replace(/\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b/g, "");
    },

    buildNoRunDiagnosticText(job, issue) {
      const root = Array.isArray(job?.issues) ? job.issues[0] : null;
      const rootID = root?.id || "";
      const agentID = issue?.agent_id || job?.direct_agent_id || "-";
      const lines = [
        "================ 平台调度与生命周期诊断 (No Active Run) ================",
        `Job ID   : ${job?.id || "-"} (Kind: ${job?.kind || "-"})`,
        `Issue ID : ${issue?.id || "-"} (Kind: ${issue?.kind || "-"}, Agent: ${agentID})`,
        `当前状态 : Status=${issue?.status || "-"} | Phase=${issue?.phase || "-"} (Root: ${root?.status || "-"}/${root?.phase || "-"})`,
      ];
      const errMsg = issue?.error || root?.error || "";
      if (errMsg) {
        lines.push(`错误原因 : ${errMsg}`);
      }
      const problems = (Array.isArray(job?.problems) ? job.problems : []).filter(p =>
        (issue?.id && p.issue_id === issue.id) || !p.issue_id || (rootID && p.issue_id === rootID)
      );
      if (problems.length > 0) {
        lines.push("", "--- [调度问题与告警 (Problems)] ---");
        problems.forEach(p => {
          const ts = p.at ? new Date(p.at).toLocaleTimeString() : "";
          lines.push(`[${ts || "-"}] [${p.severity || "warning"}/${p.code || "-"}] ${p.message || ""}`);
        });
      }
      const events = (Array.isArray(job?.events) ? job.events : []).filter(ev =>
        (issue?.id && ev.issue_id === issue.id) ||
        !ev.issue_id ||
        (rootID && ev.issue_id === rootID)
      );
      if (events.length > 0) {
        lines.push("", "--- [近期调度事件时间线 (Events)] ---");
        events.slice(-25).forEach(ev => {
          const ts = ev.at ? new Date(ev.at).toLocaleTimeString() : "";
          lines.push(`[${ts || "-"}] (${ev.type || "-"}) ${ev.detail || ""}`);
        });
      }
      lines.push("", "--- [排查指引] ---");
      if (issue?.status === "todo" || issue?.phase === "queued") {
        lines.push("当前轮次已进入调度队列，尚未被宿主机执行器 (agent-cli) 认领。请检查宿主机在线状态、执行器能力审批或上述问题告警。");
      } else {
        lines.push("当前节点在执行器启动 Run 实例前已终止或受阻，未产生宿主机终端流；请根据上方错误原因、告警与调度事件定位并重新下发。");
      }
      return lines.join("\n");
    },

    applyTerminalFilter(preEl, fullText) {
      if (!preEl) return;
      const cleanText = this.stripAnsiSequences(fullText);
      const filter = this.multiAgentTerminalFilter;
      if (!filter) {
        preEl.textContent = cleanText;
        return;
      }
      const lines = cleanText.split("\n");
      const filtered = lines.filter(line => line.toLowerCase().includes(filter));
      preEl.textContent = filtered.length > 0
        ? `[🔍 已筛选匹配行 (共 ${filtered.length} / ${lines.length} 行，关键词: "${filter}")]:\n\n` + filtered.join("\n")
        : `[🔍 未找到匹配关键词 "${filter}" 的日志行，共检索 ${lines.length} 行]`;
    },

    getMultiRoundJourney(job, issue) {
      if (!job || !issue) return [];
      // 1. 小队队长角色 (squad_leader): 聚合所有队长阶段按时序排列为多轮
      if (issue.kind === "squad_leader") {
        const leaderIssues = (job.issues || []).filter(i => i.kind === "squad_leader");
        return leaderIssues.map((li, idx) => {
          const runs = (job.runs || []).filter(r => r.issue_id === li.id);
          let actionTag = "plan";
          let stageLabel = `R${idx + 1}: 验收规划 (Plan)`;
          if (idx === 0) {
            actionTag = "plan";
            stageLabel = "R1: 验收规划 (Plan)";
          } else if (idx === leaderIssues.length - 1 && (job.status === "done" || (li.dependencies && li.dependencies.length > 0))) {
            actionTag = "complete";
            stageLabel = `R${idx + 1}: 验收交付 (Complete)`;
          } else {
            actionTag = "dispatch";
            stageLabel = `R${idx + 1}: 任务分派 (Dispatch)`;
          }
          return {
            round: idx + 1,
            issueId: li.id,
            issue: li,
            title: li.title,
            actionTag: actionTag,
            stageLabel: stageLabel,
            status: li.status,
            runs: runs
          };
        });
      }
      // 2. 小队根任务 (root): 展示小队主要工作流阶段
      if (job.kind === "squad" && issue.kind === "root") {
        const mainStages = (job.issues || []).filter(i => i.kind !== "root");
        return mainStages.map((si, idx) => {
          const runs = (job.runs || []).filter(r => r.issue_id === si.id);
          const role = si.kind === "squad_leader" ? "队长" : "队员";
          const agentName = (job.config?.agents?.find(a => a.id === si.agent_id)?.name || si.agent_id);
          return {
            round: idx + 1,
            issueId: si.id,
            issue: si,
            title: si.title,
            actionTag: si.kind === "squad_leader" ? "leader" : "member",
            stageLabel: `R${idx + 1}: [${role}·${agentName}] ${si.title}`,
            status: si.status,
            runs: runs
          };
        });
      }
      // 3. 普通专家任务: 单阶段
      const runs = (job.runs || []).filter(r => r.issue_id === issue.id);
      return [{
        round: 1,
        issueId: issue.id,
        issue: issue,
        title: issue.title,
        actionTag: "task",
        stageLabel: `R1: ${issue.title}`,
        status: issue.status,
        runs: runs
      }];
    },

    switchMultiAgentInspectorTab(tab, userInitiated = true) {
      if (userInitiated) {
        this.multiAgentUserTabSelected = true;
      }
      this.multiAgentInspectorTab = tab || "thread";
      const tabs = document.querySelectorAll(".ma-inspector-tab-btn");
      tabs.forEach(btn => {
        btn.classList.toggle("active", btn.dataset.tab === this.multiAgentInspectorTab);
      });
      this.renderMultiAgentDetail(true);
    },

    async multiAgentRequest(path, method = "GET", body = null, options = {}) {
      const { onDesignEvent, onDesignProgress, ...requestOptions } = options;
      const response = await this.api("/api/diagnosis/" + path + (onDesignEvent || onDesignProgress ? "?stream=1" : ""), method, body, requestOptions);
      if (!response.ok) {
        const detail = await response.text();
        let msg = detail;
        let retryAfterSec = 0;
        if (response.status === 409 && path === "config") {
          msg = "配置已被其他窗口或管理员更新，未覆盖远端修改。当前草稿已保留；请先复制未保存内容，刷新页面读取最新配置后重新应用。";
        } else if (response.status === 429) {
          const retryRaw = response.headers?.get?.("Retry-After");
          const parsed = retryRaw ? parseInt(retryRaw, 10) : 0;
          retryAfterSec = Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
          const cleanDetail = String(detail || "").trim();
          const suffix = cleanDetail ? `（${cleanDetail}）` : "";
          msg = retryAfterSec > 0
            ? `系统当前并发任务已达容量上限，请约 ${retryAfterSec} 秒后重试${suffix}`
            : `系统当前并发任务已达容量上限，请稍后重试${suffix}`;
        }
        const error = new Error(msg);
        error.status = response.status;
        if (retryAfterSec > 0) error.retryAfterSec = retryAfterSec;
        throw error;
      }
      if (!onDesignEvent && !onDesignProgress) return response.json();
      const reader = response.body.getReader();
      const decoder = new TextDecoder();
      let buffer = "";
      let result;
      const consume = line => {
        if (!line.trim()) return;
        const event = JSON.parse(line);
        if (event.type === "step" && onDesignEvent) onDesignEvent(event.data);
        if (event.type === "progress" && onDesignProgress) onDesignProgress(event.data);
        if (event.type === "error") throw new Error(event.data);
        if (event.type === "result") result = event.data;
      };
      try {
        while (true) {
          const chunk = await reader.read();
          buffer += decoder.decode(chunk.value, { stream: !chunk.done });
          const lines = buffer.split("\n");
          buffer = lines.pop();
          lines.forEach(consume);
          if (chunk.done) break;
        }
        if (buffer.trim()) consume(buffer);
        if (!result) throw new Error("生成与审核过程连接中断，未收到最终结果；草稿未通过本次审核。");
        return result;
      } finally {
        // Also cancel a reader when the server emits a terminal error.
        await reader.cancel().catch(() => {});
        reader.releaseLock();
      }
    },

    resetMultiAgentDesignProcess(kind, starting = false) {
      const prefix = "ma-" + kind + "-design-process";
      const panel = el(prefix);
      panel.hidden = !starting;
      panel.open = false;
      el(prefix + "-steps").replaceChildren();
      el(prefix + "-summary").textContent = "生成与审核详细过程" + (starting ? " · 等待专家调用" : "");
    },

    renderMultiAgentDesignStep(kind, step) {
      const prefix = "ma-" + kind + "-design-process";
      const container = el(prefix + "-steps");
      let detail = Array.from(container.children).find(node => node.dataset.stepId === String(step.id));
      if (!detail) {
        detail = document.createElement("details");
        detail.className = "ma-design-step";
        detail.dataset.stepId = String(step.id);
        detail.append(document.createElement("summary"));
        for (const title of ["系统提示词（实际发送）", "用户提示词与上下文（实际发送）", "模型返回正文", "执行错误"]) {
          const section = document.createElement("details");
          const heading = document.createElement("summary");
          heading.textContent = title;
          section.append(heading, document.createElement("pre"));
          detail.append(section);
        }
        container.append(detail);
      }
      const status = step.status === "running" ? "执行中" : step.status === "failed" ? "调用失败" : "调用完成";
      const modelSuffix = step.model ? ` · 模型 ${step.model}` : "";
      detail.children[0].textContent = `第 ${step.round} 轮 · ${step.assistant_name}（${step.assistant_id}${modelSuffix}）· ${status} · ${step.started_at}${step.status === "running" ? "" : ` · ${step.duration_ms} ms`}`;
      const values = [step.system_prompt, step.user_prompt, step.response || (step.status === "running" ? "等待模型返回…" : "无返回正文"), step.error];
      values.forEach((value, index) => {
        detail.children[index + 1].children[1].textContent = value || "";
        detail.children[index + 1].hidden = index === 3 && !value;
      });
      el(prefix).hidden = false;
      el(prefix + "-summary").textContent = `生成与审核详细过程 · ${container.children.length} 次专家调用 · 最近：${status}`;
      if (step.status === "running") {
        this.renderMultiAgentDesignLiveProgress(kind, {
          round: step.round,
          assistant_name: step.assistant_name,
          chars: 0,
          elapsed_ms: 0,
          status: "专家思考中…",
        });
      }
    },

    renderMultiAgentDesignLiveProgress(kind, progress) {
      const box = el(`ma-${kind}-design-live-progress`);
      if (!box) return;
      if (!progress) {
        box.hidden = true;
        box.replaceChildren();
        return;
      }
      box.hidden = false;
      const sec = progress.elapsed_ms ? `${(progress.elapsed_ms / 1000).toFixed(1)}s` : "0.0s";
      const charsInfo = progress.chars > 0 ? ` · 已接收 ${progress.chars} 字符` : "";
      const left = text("span", `第 ${progress.round || 1} 轮 · ${progress.assistant_name || "专家"} · ${progress.status || "实时输出中"}${charsInfo}`);
      const right = text("span", `耗时 ${sec}`);
      box.replaceChildren(left, right);
    },

    switchMultiAgentDesignPreviewTab(kind, tabName) {
      const tabsBar = el(`ma-${kind}-design-preview-tabs`);
      if (tabsBar) {
        Array.from(tabsBar.children || []).forEach(btn => {
          const active = btn.dataset?.tab === tabName;
          if (btn.classList) btn.classList.toggle("active", active);
        });
      }
      for (const name of ["overview", "files", "diff", "raw"]) {
        const panel = el(`ma-${kind}-design-tab-${name}`);
        if (panel) panel.hidden = (name !== tabName);
      }
    },

    computeDesignLineDiff(beforeText, afterText) {
      const a = String(beforeText || "").split("\n");
      const b = String(afterText || "").split("\n");
      const lines = [];
      let i = 0;
      let j = 0;
      while (i < a.length || j < b.length) {
        if (i < a.length && j < b.length && a[i] === b[j]) {
          lines.push({ type: "eq", text: "  " + a[i] });
          i++;
          j++;
        } else if (j < b.length && (i >= a.length || a.slice(i, i + 4).indexOf(b[j]) === -1)) {
          lines.push({ type: "add", text: "+ " + b[j] });
          j++;
        } else {
          lines.push({ type: "del", text: "- " + a[i] });
          i++;
        }
      }
      return lines;
    },

    renderDesignDiffPanel(container, beforeText, afterText, emptyHint) {
      if (!container) return;
      container.replaceChildren();
      if (!String(beforeText || "").trim()) {
        const hint = text("p", emptyHint || "当前为新建模式，暂无历史内容对比。");
        hint.className = "ma-hint";
        container.append(hint);
        return;
      }
      const diffBox = document.createElement("div");
      diffBox.className = "ma-design-diff";
      const diffLines = this.computeDesignLineDiff(beforeText, afterText);
      const changed = diffLines.some(item => item.type !== "eq");
      if (!changed) {
        diffBox.append(text("div", "与当前表单内容完全一致，无新增或删改行。"));
      } else {
        diffLines.forEach(item => {
          const row = text("div", item.text);
          row.className = "ma-diff-line" + (item.type === "add" ? " is-add" : item.type === "del" ? " is-del" : "");
          diffBox.append(row);
        });
      }
      container.append(diffBox);
    },

    renderDesignTokenBadge(kind, result) {
      const badge = el(`ma-${kind}-design-token-badge`);
      if (!badge) return;
      const est = result?.token_estimate;
      const warnings = result?.preflight_warnings || [];
      if (!est && warnings.length === 0) {
        badge.hidden = true;
        return;
      }
      badge.hidden = false;
      const parts = [];
      if (est) {
        parts.push(`核心 ~${est.core_tokens || 0} Tokens (${est.core_bytes || 0}B)`);
        parts.push(`全量内联 ~${est.inline_tokens || 0} Tokens (${est.inline_bytes || 0}B)`);
        if (est.remaining_budget_bytes) {
          parts.push(`库剩余预算 ${est.remaining_budget_bytes}B`);
        }
      }
      if (result?.repair_count > 0) {
        parts.push(`静态自愈 ${result.repair_count} 次`);
      }
      const warnMsgs = [...warnings];
      if (est?.advisory && !warnMsgs.includes(est.advisory)) warnMsgs.unshift(est.advisory);
      if (badge.classList) badge.classList.toggle("is-warn", warnMsgs.length > 0);
      badge.textContent = parts.join(" · ") + (warnMsgs.length ? `\n⚠️ ${warnMsgs.join("；")}` : "");
    },

    renderDesignRubricFindings(kind, review) {
      const container = el(`ma-${kind}-design-findings`);
      if (!container) return;
      container.replaceChildren();
      const findings = review?.findings || [];
      if (findings.length === 0) {
        container.hidden = true;
        return;
      }
      container.hidden = false;
      const labelMap = { blocker: "阻断", warning: "提醒", suggestion: "建议" };
      findings.forEach(item => {
        const row = document.createElement("div");
        row.className = "ma-finding-item";
        const sev = ["blocker", "warning", "suggestion"].includes(item.severity) ? item.severity : "blocker";
        const pill = text("span", `${labelMap[sev]}${item.id ? " · " + item.id : ""}`);
        pill.className = `ma-finding-pill ma-finding-pill--${sev}`;
        const msg = text("span", item.issue + (item.suggestion ? `（建议：${item.suggestion}）` : ""));
        row.append(pill, msg);
        container.append(row);
      });
    },

    renderSkillDesignPreviewPanels(result, baselineDraft) {
      const draft = result.draft || {};
      const overview = el("ma-skill-design-tab-overview");
      if (overview) {
        const card = document.createElement("div");
        card.className = "ma-design-overview-card";
        card.append(text("strong", `${draft.name || ""} (${draft.id || ""})`));
        card.append(text("div", `适用场景：${draft.description || "未填写"}`));
        const pre = text("pre", draft.content || "");
        card.append(pre);
        overview.replaceChildren(card);
      }
      const filesPanel = el("ma-skill-design-tab-files");
      if (filesPanel) {
        filesPanel.replaceChildren();
        const entries = Object.entries(draft.files || {});
        if (entries.length === 0) {
          const empty = text("p", "无附属文件。");
          empty.className = "ma-hint";
          filesPanel.append(empty);
        } else {
          const pills = document.createElement("div");
          pills.className = "ma-design-file-pills";
          const card = document.createElement("div");
          card.className = "ma-design-overview-card";
          const viewer = text("pre", entries[0][1] || "");
          entries.forEach(([fileName, content], idx) => {
            const btn = text("button", fileName);
            btn.type = "button";
            btn.className = `btn btn-xs ma-design-tab-btn${idx === 0 ? " active" : ""}`;
            btn.onclick = () => {
              Array.from(pills.children).forEach(b => b.classList?.toggle("active", b === btn));
              viewer.textContent = content || "";
            };
            pills.append(btn);
          });
          card.append(viewer);
          filesPanel.append(pills, card);
        }
      }
      const beforeText = baselineDraft
        ? `${baselineDraft.name || ""}\n${baselineDraft.description || ""}\n\n${baselineDraft.content || ""}`
        : "";
      const afterText = `${draft.name || ""}\n${draft.description || ""}\n\n${draft.content || ""}`;
      this.renderDesignDiffPanel(el("ma-skill-design-tab-diff"), beforeText, afterText, "当前为新建 Skill，暂无已有版本可供对比。");
      this.renderDesignTokenBadge("skill", result);
      this.renderDesignRubricFindings("skill", result.review);
      this.renderDesignDryRunChecks("skill", result.review);
      this.renderSkillRecommendedAgents(draft);
      this.switchMultiAgentDesignPreviewTab("skill", "overview");
    },

    renderAgentDesignPreviewPanels(result, baselineDraft) {
      const draft = result.draft || {};
      const skillNames = (draft.skill_ids || []).map(id => this.multiAgentConfig.skills?.find(skill => skill.id === id)?.name || id);
      const overview = el("ma-agent-design-tab-overview");
      if (overview) {
        const card = document.createElement("div");
        card.className = "ma-design-overview-card";
        card.append(text("strong", draft.name || "未命名专家"));
        card.append(text("div", `关联技能：${skillNames.join("、") || "无"}`));
        card.append(text("pre", draft.instructions || ""));
        if (draft.knowledge) {
          card.append(text("strong", "参考知识"));
          card.append(text("pre", draft.knowledge));
        }
        overview.replaceChildren(card);
      }
      const beforeText = baselineDraft
        ? `${baselineDraft.name || ""}\n\n${baselineDraft.instructions || ""}\n\n参考知识：\n${baselineDraft.knowledge || ""}`
        : "";
      const afterText = `${draft.name || ""}\n\n${draft.instructions || ""}\n\n参考知识：\n${draft.knowledge || ""}`;
      this.renderDesignDiffPanel(el("ma-agent-design-tab-diff"), beforeText, afterText, "当前为新建 Agent，暂无已有配置可供对比。");
      this.renderDesignTokenBadge("agent", result);
      this.renderDesignRubricFindings("agent", result.review);
      this.renderDesignDryRunChecks("agent", result.review);
      this.renderAgentSuggestedSkills(draft);
      this.switchMultiAgentDesignPreviewTab("agent", "overview");
    },

    populateMultiAgentDesignAdvancedOptions(kind) {
      const modelSelect = el(`ma-${kind}-design-reviewer-model`);
      if (modelSelect) {
        const currentVal = modelSelect.value;
        modelSelect.replaceChildren();
        const defOpt = text("option", "跟随当前默认模型");
        defOpt.value = "";
        modelSelect.append(defOpt);
        const cfg = this._effectiveAIConfigData || this._aiConfigData || {};
        (cfg.models || []).forEach(m => {
          if (m.enabled === false) return;
          const opt = text("option", `${m.name || m.model || m.id} (${m.model || m.id})`);
          opt.value = m.id;
          modelSelect.append(opt);
        });
        if (currentVal) modelSelect.value = currentVal;
      }
      const archiveSelect = el(`ma-${kind}-design-archive-id`);
      if (archiveSelect) {
        const currentArc = archiveSelect.value;
        archiveSelect.replaceChildren();
        const defOpt = text("option", "不关联归档");
        defOpt.value = "";
        archiveSelect.append(defOpt);
        const archives = this.archives || this._archives || [];
        archives.forEach(arc => {
          if (!arc || !arc.id) return;
          const opt = text("option", arc.filename || arc.id);
          opt.value = arc.id;
          archiveSelect.append(opt);
        });
        if (currentArc) archiveSelect.value = currentArc;
      }
      if (kind === "skill") {
        const creatorSelect = el("ma-skill-design-creator-agent");
        if (creatorSelect) {
          const prevVal = creatorSelect.value;
          creatorSelect.replaceChildren();
          const remoteAgents = (this.multiAgentConfig?.agents || []).filter(
            agent => agent && agent.id && agent.executor === "remote"
          );
          if (remoteAgents.length === 0) {
            const emptyOpt = text("option", "暂无绑定远程执行器的专家");
            emptyOpt.value = "";
            creatorSelect.append(emptyOpt);
            creatorSelect.value = "";
            creatorSelect.disabled = true;
          } else {
            creatorSelect.disabled = false;
            remoteAgents.forEach(agent => {
              const info = this._describeExpertExecutor(agent);
              const opt = text("option", `${agent.name || agent.id}（${info.shortLabel}）`);
              opt.value = agent.id;
              creatorSelect.append(opt);
            });
            if (prevVal && remoteAgents.some(a => a.id === prevVal)) {
              creatorSelect.value = prevVal;
            } else {
              const firstOnline = remoteAgents.find(a => this._describeExpertExecutor(a).onlineCount > 0);
              creatorSelect.value = (firstOnline || remoteAgents[0]).id;
            }
          }
          this.onSkillDesignCreatorChange(true);
        }
      }
    },

    _describeExpertExecutor(agent) {
      if (!agent || agent.executor !== "remote") {
        return {
          shortLabel: "不可用（需远程执行器）",
          onlineCount: 0,
          detail: "已移除内置 Manager 创建 Skill 方式，请先创建并选择绑定远程执行器的专家智能体。",
        };
      }
      const runtimes = this.multiAgentRuntimes || [];
      let matched = [];
      if (agent.runtime_group) {
        matched = runtimes.filter(rt => Array.isArray(rt?.groups) ? rt.groups.includes(agent.runtime_group) : (typeof this.getRuntimeGroups === "function" && this.getRuntimeGroups(rt).includes(agent.runtime_group)));
      } else if (Array.isArray(agent.runtime_ids) && agent.runtime_ids.length) {
        matched = runtimes.filter(rt => agent.runtime_ids.includes(rt?.id));
      } else {
        matched = runtimes.slice();
      }
      const onlineCount = matched.filter(rt => rt && rt.online !== false && rt.approved !== false && rt.model_proxy !== false).length;
      const envDesc = agent.runtime_group
        ? `组:${agent.runtime_group}`
        : ((agent.runtime_ids || []).map(id => runtimes.find(rt => rt?.id === id)?.name || id).join("、") || "在线远程节点");
      const execDesc = agent.executor_id || "默认执行器";
      const statusText = matched.length ? (onlineCount > 0 ? `在线 ${onlineCount}/${matched.length}` : "当前无可用在线节点") : "待检测在线状态";
      return {
        shortLabel: `远程:${execDesc} · ${statusText}`,
        onlineCount,
        detail: `将通过远程执行环境「${envDesc}」的执行器「${execDesc}」（${statusText}）代为编写与审核 Skill，完成后按共享范围写入共享技能库。`,
      };
    },

    onSkillDesignCreatorChange(preserveAutoPublish = false) {
      const creatorSelect = el("ma-skill-design-creator-agent");
      const hintEl = el("ma-skill-design-creator-hint");
      const autoEl = el("ma-skill-design-auto-publish");
      const noRemoteBox = el("ma-skill-design-no-remote-actions");
      const creatorID = creatorSelect?.value || "";
      const agent = creatorID ? (this.multiAgentConfig?.agents || []).find(a => a && a.id === creatorID && a.executor === "remote") : null;
      if (hintEl) {
        if (agent) {
          hintEl.textContent = this._describeExpertExecutor(agent).detail;
        } else {
          hintEl.textContent = "未检测到绑定远程执行器的专家。已移除内置 Manager 创建 Skill 方式，请先在「执行器与环境」接入客户端并绑定远程专家。";
        }
      }
      if (noRemoteBox) {
        noRemoteBox.hidden = Boolean(agent);
        if (noRemoteBox.style) noRemoteBox.style.display = agent ? "none" : "flex";
      }
      if (!preserveAutoPublish && agent && !this.multiAgentEditingSkillID && !this._skillAutoPublishUserTouched && autoEl) {
        autoEl.checked = true;
      }
      this.updateSkillDesignPublishUI(false);
    },

    updateSkillDesignPublishUI(fromUserToggle = false) {
      if (fromUserToggle) this._skillAutoPublishUserTouched = true;
      const autoEl = el("ma-skill-design-auto-publish");
      const shareSel = el("ma-skill-design-share-mode");
      const genBtn = el("ma-skill-design-generate");
      const creatorID = el("ma-skill-design-creator-agent")?.value || "";
      const hasValidRemote = Boolean(creatorID && (this.multiAgentConfig?.agents || []).some(a => a && a.id === creatorID && a.executor === "remote"));
      const autoPublish = Boolean(autoEl?.checked);
      if (shareSel) shareSel.disabled = !autoPublish;
      if (genBtn && !this.multiAgentSkillDesignRequest) {
        genBtn.disabled = !hasValidRemote;
        if (autoPublish) genBtn.textContent = "🚀 由专家生成并发布共享 Skill";
        else genBtn.textContent = "由专家生成 Skill";
      }
    },

    openSkillCreationForAgent(agentID) {
      const agent = (this.multiAgentConfig?.agents || []).find(a => a && a.id === agentID);
      if (agent && agent.executor !== "remote") {
        if (typeof this.showNotification === "function") {
          this.showNotification("已移除内置 Manager 创建 Skill 方式，请选择绑定远程执行器的专家。", "warning");
        }
        return;
      }
      this.editMultiAgentSkill("");
      this._skillAutoPublishUserTouched = false;
      const creatorSelect = el("ma-skill-design-creator-agent");
      if (creatorSelect && agentID) creatorSelect.value = agentID;
      const autoEl = el("ma-skill-design-auto-publish");
      if (autoEl) autoEl.checked = true;
      const shareSel = el("ma-skill-design-share-mode");
      if (shareSel) shareSel.value = "global";
      this.onSkillDesignCreatorChange(true);
      this.populateSkillAutoBuildCreators(agentID);
      setTimeout(() => {
        const stepsEl = el("ma-skill-build-steps");
        const descEl = el("ma-skill-design-description");
        const target = (stepsEl && !el("ma-skill-mode-autobuild")?.hidden) ? stepsEl : descEl;
        if (target) target.focus?.();
      }, 60);
    },

    _runtimeSupportsSkillBuild(rt) {
      const caps = rt?.host_capability?.protocol_versions;
      if (!Array.isArray(caps) || caps.length === 0) return true;
      return caps.includes("skill_build_v1");
    },

    _describeSkillBuildExpert(agent) {
      const base = this._describeExpertExecutor(agent);
      if (!agent || agent.executor !== "remote") {
        return { ...base, canBuild: false, supportsSkillBuild: false };
      }
      const runtimes = this.multiAgentRuntimes || [];
      let matched = [];
      if (agent.runtime_group) {
        matched = runtimes.filter(rt => Array.isArray(rt?.groups) ? rt.groups.includes(agent.runtime_group) : (typeof this.getRuntimeGroups === "function" && this.getRuntimeGroups(rt).includes(agent.runtime_group)));
      } else if (Array.isArray(agent.runtime_ids) && agent.runtime_ids.length) {
        matched = runtimes.filter(rt => agent.runtime_ids.includes(rt?.id));
      } else {
        matched = runtimes.slice();
      }
      const online = matched.filter(rt => rt && rt.online !== false && rt.approved !== false && rt.model_proxy !== false);
      const capable = online.filter(rt => this._runtimeSupportsSkillBuild(rt));
      const supportsSkillBuild = online.length === 0 || capable.length > 0;
      const canBuild = base.onlineCount > 0 && supportsSkillBuild;
      let detail = base.detail;
      if (online.length > 0 && !supportsSkillBuild) {
        detail = "该专家绑定的在线 agent-cli 版本暂不支持工作区自动打包构建 (skill_build_v1)，请先升级客户端。";
      }
      return { ...base, canBuild, supportsSkillBuild, detail };
    },

    _clearSkillBuildPollTimer() {
      if (this._skillBuildPollTimer) {
        clearTimeout(this._skillBuildPollTimer);
        this._skillBuildPollTimer = null;
      }
    },

    switchSkillEditorMode(mode) {
      const normalized = mode === "manual" ? "manual" : "autobuild";
      this._skillEditorMode = normalized;
      const autoPanel = el("ma-skill-mode-autobuild");
      const manualPanel = el("ma-skill-mode-manual");
      const tabAuto = el("ma-skill-mode-tab-autobuild");
      const tabManual = el("ma-skill-mode-tab-manual");
      const saveBtn = el("ma-skill-save-btn");
      if (autoPanel) autoPanel.hidden = normalized !== "autobuild";
      if (manualPanel) manualPanel.hidden = normalized !== "manual";
      if (tabAuto) tabAuto.className = "ma-skill-mode-tab" + (normalized === "autobuild" ? " active" : "");
      if (tabManual) tabManual.className = "ma-skill-mode-tab" + (normalized === "manual" ? " active" : "");
      if (saveBtn) saveBtn.hidden = normalized !== "manual";
    },

    populateSkillAutoBuildCreators(preferredAgentID) {
      const sel = el("ma-skill-build-creator-agent");
      if (!sel) return;
      const prevVal = preferredAgentID || sel.value;
      sel.replaceChildren();
      const remoteAgents = (this.multiAgentConfig?.agents || []).filter(
        agent => agent && agent.id && agent.executor === "remote"
      );
      if (remoteAgents.length === 0) {
        const emptyOpt = text("option", "暂无绑定远程执行器的专家");
        emptyOpt.value = "";
        sel.append(emptyOpt);
        sel.value = "";
        sel.disabled = true;
      } else {
        sel.disabled = false;
        remoteAgents.forEach(agent => {
          const info = this._describeSkillBuildExpert(agent);
          const opt = text("option", `${agent.name || agent.id}（${info.shortLabel}）`);
          opt.value = agent.id;
          sel.append(opt);
        });
        if (prevVal && remoteAgents.some(a => a.id === prevVal)) {
          sel.value = prevVal;
        } else {
          const firstCapable = remoteAgents.find(a => this._describeSkillBuildExpert(a).canBuild);
          const firstOnline = remoteAgents.find(a => this._describeExpertExecutor(a).onlineCount > 0);
          sel.value = (firstCapable || firstOnline || remoteAgents[0]).id;
        }
      }
      this.onSkillAutoBuildCreatorChange();
    },

    onSkillAutoBuildCreatorChange() {
      const sel = el("ma-skill-build-creator-agent");
      const hintEl = el("ma-skill-build-creator-hint");
      const noRemoteBox = el("ma-skill-build-no-remote-actions");
      const startBtn = el("ma-skill-build-start-btn");
      const agentID = sel?.value || "";
      const agent = agentID ? (this.multiAgentConfig?.agents || []).find(a => a && a.id === agentID && a.executor === "remote") : null;
      if (!agent) {
        if (hintEl) hintEl.textContent = "已移除内置 Manager 创建方式，请先在「执行器与环境」接入客户端并配置绑定远程执行器的专家智能体。";
        if (noRemoteBox) {
          noRemoteBox.hidden = false;
          if (noRemoteBox.style) noRemoteBox.style.display = "flex";
        }
        if (startBtn && !this._skillBuildActiveRequestID) startBtn.disabled = true;
        return;
      }
      const info = this._describeSkillBuildExpert(agent);
      if (hintEl) hintEl.textContent = info.detail;
      if (noRemoteBox) {
        noRemoteBox.hidden = true;
        if (noRemoteBox.style) noRemoteBox.style.display = "none";
      }
      if (startBtn && !this._skillBuildActiveRequestID) {
        startBtn.disabled = !info.supportsSkillBuild;
        startBtn.title = info.supportsSkillBuild ? "" : info.detail;
      }
    },

    resetSkillAutoBuild(clearInputs = false) {
      this._clearSkillBuildPollTimer();
      this._skillBuildActiveRequestID = null;
      this._skillBuildLastData = null;
      if (clearInputs) {
        if (el("ma-skill-build-steps")) el("ma-skill-build-steps").value = "";
        if (el("ma-skill-build-skill-id")) el("ma-skill-build-skill-id").value = "";
        if (el("ma-skill-build-share-mode")) el("ma-skill-build-share-mode").value = "global";
        if (el("ma-skill-build-timeout")) el("ma-skill-build-timeout").value = "300";
      }
      const startBtn = el("ma-skill-build-start-btn");
      const stopBtn = el("ma-skill-build-stop-btn");
      const prog = el("ma-skill-build-progress");
      const status = el("ma-skill-build-status");
      const term = el("ma-skill-build-terminal");
      const resBox = el("ma-skill-build-result");
      if (startBtn) {
        startBtn.disabled = false;
        startBtn.textContent = "🚀 生成 SKILL.md、脚本并自动打包上传";
      }
      if (stopBtn) {
        stopBtn.hidden = true;
        stopBtn.disabled = false;
      }
      if (prog) prog.hidden = true;
      if (status) status.textContent = "";
      if (term) term.textContent = "";
      if (resBox) {
        resBox.hidden = true;
        resBox.className = "ma-skill-build-result-card";
        resBox.replaceChildren();
      }
      this._updateSkillBuildStepper("idle");
    },

    _updateSkillBuildStepper(stage) {
      const stages = ["queued", "generating", "packaging", "published"];
      const idxMap = { queued: 0, generating: 1, packaging: 2, uploading: 2, published: 4 };
      const isErr = stage === "failed" || stage === "timeout" || stage === "canceled" || stage === "blocked_by_security";
      const curIdx = idxMap[stage] ?? -1;
      stages.forEach((s, i) => {
        const node = el(`ma-skill-build-step-${s}`);
        if (!node) return;
        let cls = "ma-skill-build-step";
        if (stage === "published") {
          cls += " is-done";
        } else if (stage === "blocked_by_security" && i < 3) {
          cls += " is-done";
        } else if (stage === "blocked_by_security" && i === 3) {
          cls += " is-error";
        } else if (isErr && i === 3) {
          cls += " is-error";
        } else if (!isErr && curIdx >= 0) {
          if (i < curIdx) cls += " is-done";
          else if (i === curIdx) cls += " is-active";
        }
        node.className = cls;
      });
    },

    async copySkillAutoBuildLog() {
      const content = el("ma-skill-build-terminal")?.textContent || "";
      if (!content) return;
      try {
        const nav = typeof navigator !== "undefined" ? navigator : null;
        if (nav && nav.clipboard && nav.clipboard.writeText) {
          await nav.clipboard.writeText(content);
        }
        if (typeof this.showNotification === "function") {
          this.showNotification("构建日志已复制到剪贴板", "success");
        }
      } catch (_) {}
    },

    async startSkillAutoBuild() {
      if (this._skillBuildActiveRequestID) return;
      const sel = el("ma-skill-build-creator-agent");
      const creatorID = sel?.value || "";
      const steps = (el("ma-skill-build-steps")?.value || "").trim();
      const skillID = (el("ma-skill-build-skill-id")?.value || "").trim();
      const shareMode = el("ma-skill-build-share-mode")?.value || "global";
      const timeoutSec = Number(el("ma-skill-build-timeout")?.value || 300);
      const statusEl = el("ma-skill-build-status");
      const prog = el("ma-skill-build-progress");
      const resBox = el("ma-skill-build-result");
      const startBtn = el("ma-skill-build-start-btn");
      const stopBtn = el("ma-skill-build-stop-btn");
      const term = el("ma-skill-build-terminal");

      if (!creatorID) {
        if (prog) prog.hidden = false;
        if (statusEl) statusEl.textContent = "请先选择一位绑定远程执行器的专家。";
        return;
      }
      if (!steps) {
        if (prog) prog.hidden = false;
        if (statusEl) statusEl.textContent = "请先描述 Skill 的主要步骤。";
        return;
      }

      this._clearSkillBuildPollTimer();
      if (resBox) { resBox.hidden = true; resBox.replaceChildren(); }
      if (prog) prog.hidden = false;
      if (term) term.textContent = "正在向宿主机工作区下发构建任务...\n";
      if (statusEl) statusEl.textContent = "⏳ 正在下发任务到专家绑定的远程执行器...";
      if (startBtn) { startBtn.disabled = true; startBtn.textContent = "⏳ 构建中..."; }
      if (stopBtn) { stopBtn.hidden = false; stopBtn.disabled = false; }
      this._updateSkillBuildStepper("queued");

      try {
        const resp = await this.multiAgentRequest("skills/auto-build", "POST", {
          creator_agent_id: creatorID,
          steps,
          skill_id: skillID || undefined,
          share_mode: shareMode,
          timeout_sec: timeoutSec,
        });
        const reqID = resp?.request_id || resp?.build?.request_id || "";
        this._skillBuildActiveRequestID = reqID;
        if (resp?.build) {
          this._skillBuildLastData = resp.build;
          this._updateSkillBuildStepper(resp.build.status || "queued");
        }
        if (reqID) {
          this.pollSkillAutoBuild(reqID, 0);
        }
      } catch (err) {
        this._skillBuildActiveRequestID = null;
        if (startBtn) { startBtn.disabled = false; startBtn.textContent = "🚀 生成 SKILL.md、脚本并自动打包上传"; }
        if (stopBtn) stopBtn.hidden = true;
        this._updateSkillBuildStepper("failed");
        if (statusEl) statusEl.textContent = `❌ 启动构建失败：${err.message || err}`;
      }
    },

    pollSkillAutoBuild(requestID, attempt = 0) {
      this._clearSkillBuildPollTimer();
      if (this._skillBuildActiveRequestID !== requestID) return;
      if (attempt >= 800) {
        this._skillBuildActiveRequestID = null;
        const startBtn = el("ma-skill-build-start-btn");
        const stopBtn = el("ma-skill-build-stop-btn");
        if (startBtn) { startBtn.disabled = false; startBtn.textContent = "🚀 生成 SKILL.md、脚本并自动打包上传"; }
        if (stopBtn) stopBtn.hidden = true;
        if (el("ma-skill-build-status")) el("ma-skill-build-status").textContent = "⚠️ 等待构建结果超时，请刷新技能库确认状态。";
        return;
      }
      this._skillBuildPollTimer = setTimeout(async () => {
        this._skillBuildPollTimer = null;
        if (this._skillBuildActiveRequestID !== requestID) return;
        try {
          const data = await this.multiAgentRequest(`skills/auto-build/${encodeURIComponent(requestID)}`, "GET");
          if (this._skillBuildActiveRequestID !== requestID) return;
          const build = data?.build;
          if (build) {
            this._skillBuildLastData = build;
            this._updateSkillBuildStepper(build.status);
            const term = el("ma-skill-build-terminal");
            if (term && build.live_output) term.textContent = build.live_output;
            const statusEl = el("ma-skill-build-status");
            const durStr = build.duration_ms ? `${(build.duration_ms / 1000).toFixed(1)}s` : "";
            const runningLabels = {
              queued: "⏳ 等待宿主机节点认领工作区任务...",
              generating: `⚙️ 执行器 ${build.executor_id || ""} 正在工作区生成 SKILL.md 与配套脚本${durStr ? ` (${durStr})` : ""}...`,
              packaging: "📦 正在收集生成文件并打包为标准 Skill Zip...",
              uploading: "☁️ 正在上传 Zip 包至技能库并执行静态安全体检...",
            };
            if (runningLabels[build.status]) {
              if (statusEl) statusEl.textContent = runningLabels[build.status];
              this.pollSkillAutoBuild(requestID, attempt + 1);
              return;
            }
            // Terminal state reached.
            this._skillBuildActiveRequestID = null;
            const startBtn = el("ma-skill-build-start-btn");
            const stopBtn = el("ma-skill-build-stop-btn");
            if (startBtn) { startBtn.disabled = false; startBtn.textContent = "🚀 生成 SKILL.md、脚本并自动打包上传"; }
            if (stopBtn) { stopBtn.hidden = true; stopBtn.disabled = false; }
            this._renderSkillAutoBuildResult(build);
            return;
          }
        } catch (_) {
          // Transient poll failure; retry within budget.
        }
        this.pollSkillAutoBuild(requestID, attempt + 1);
      }, 800);
    },

    _renderSkillAutoBuildResult(build) {
      const statusEl = el("ma-skill-build-status");
      const resBox = el("ma-skill-build-result");
      if (!resBox || !build) return;
      resBox.replaceChildren();
      resBox.hidden = false;

      if (build.status === "published" && build.saved_skill) {
        const saved = build.saved_skill;
        resBox.className = "ma-skill-build-result-card is-published";
        if (statusEl) statusEl.textContent = `✅ 已自动生成、打包并通过安全体检，成功入库：${saved.name} (${saved.id} v${saved.version || 1})`;
        const cfg = this.multiAgentConfig;
        if (cfg) {
          cfg.skills ||= [];
          const existIdx = cfg.skills.findIndex(item => item.id === saved.id);
          if (existIdx >= 0) cfg.skills[existIdx] = saved;
          else cfg.skills.push(saved);
          if (Array.isArray(build.shared_agent_ids) && build.shared_agent_ids.length) {
            const boundSet = new Set(build.shared_agent_ids);
            (cfg.agents || []).forEach(ag => {
              if (boundSet.has(ag.id)) {
                ag.skill_ids = Array.isArray(ag.skill_ids) ? ag.skill_ids : [];
                if (!ag.skill_ids.includes(saved.id)) ag.skill_ids.push(saved.id);
              }
            });
          }
        }
        if (typeof this.renderMultiAgentSkills === "function") this.renderMultiAgentSkills();
        if (typeof this.showNotification === "function") {
          this.showNotification(`已自动生成并入库 Skill「${saved.name}」（${(build.files || []).length || (Object.keys(saved.files || {}).length + 1)} 个文件）`, "success");
        }
        const shaShort = build.zip_sha256 ? build.zip_sha256.slice(0, 12) : "—";
        resBox.append(text("strong", `✅ 技能已入库：${saved.name} (${saved.id} · v${saved.version || 1})`));
        resBox.append(text("div", `Zip 包：${saved.id}.zip · ${build.zip_bytes || 0} 字节 · SHA256: ${shaShort} · 耗时 ${this._formatExecutorTestDuration ? this._formatExecutorTestDuration(build.duration_ms || 0) : `${build.duration_ms || 0}ms`}`));
        this._appendSkillBuildFileList(resBox, build.files, saved);
        const actions = document.createElement("div");
        actions.className = "ma-design-toolbar";
        actions.style.cssText = "margin-top: 6px;";
        const openBtn = button("📂 在工作台查看 / 微调", () => this.openSkillAutoBuildInWorkbench(saved, "SKILL.md"));
        openBtn.id = "ma-skill-build-open-workbench-btn";
        openBtn.className = "btn btn-primary btn-xs";
        const expBtn = button("📦 导出 Zip", () => this.exportSkillZip?.(saved.id));
        expBtn.className = "btn btn-secondary btn-xs";
        const nextBtn = button("✨ 继续创建下一个", () => this.resetSkillAutoBuild(true));
        nextBtn.className = "btn btn-secondary btn-xs";
        actions.append(openBtn, expBtn, nextBtn);
        resBox.append(actions);
        return;
      }

      if (build.status === "blocked_by_security") {
        resBox.className = "ma-skill-build-result-card is-blocked";
        if (statusEl) statusEl.textContent = `⚠️ ${build.error || "静态安全检查未通过，已保留生成文件供人工修订"}`;
        resBox.append(text("strong", "⚠️ 安全体检拦截（未自动入库，已保留全部生成文件）"));
        if (build.static_check?.findings?.length) {
          build.static_check.findings.forEach(f => {
            resBox.append(text("div", `[${f.severity === "blocker" ? "阻断" : "警告"}] ${f.path ? `(${f.path}) ` : ""}${f.message}`));
          });
        }
        if (build.draft_skill) {
          this._appendSkillBuildFileList(resBox, build.files, build.draft_skill);
          const fixBtn = button("📂 载入工作台人工修订", () => this.openSkillAutoBuildInWorkbench(build.draft_skill, build.static_check?.findings?.[0]?.path || "SKILL.md"));
          fixBtn.id = "ma-skill-build-load-draft-btn";
          fixBtn.className = "btn btn-warning btn-xs";
          resBox.append(fixBtn);
        }
        return;
      }

      resBox.className = "ma-skill-build-result-card is-failed";
      const label = build.status === "canceled" ? "⏹ 构建已取消" : (build.status === "timeout" ? "⏱ 构建超时" : "❌ 构建失败");
      if (statusEl) statusEl.textContent = `${label}：${build.error || "未知错误"}`;
      resBox.append(text("strong", `${label}：${build.error || "请检查执行器日志并重试"}`));
    },

    _appendSkillBuildFileList(container, fileEntries, skillObj) {
      const list = Array.isArray(fileEntries) && fileEntries.length
        ? fileEntries
        : [
            { path: "SKILL.md", bytes: (skillObj?.content || "").length },
            ...Object.entries(skillObj?.files || {}).map(([p, c]) => ({ path: p, bytes: String(c || "").length, executable: p.startsWith("scripts/") })),
          ];
      if (!list.length) return;
      const wrap = document.createElement("div");
      wrap.className = "ma-skill-build-file-list";
      list.forEach(entry => {
        const row = document.createElement("div");
        row.className = "ma-skill-build-file-row";
        const icon = entry.path === "SKILL.md" ? "📝" : (entry.path.startsWith("scripts/") ? "⚙️" : "📄");
        const left = text("span", `${icon} ${entry.path}${entry.executable ? " (可执行)" : ""}`);
        const right = document.createElement("div");
        right.style.cssText = "display:flex;align-items:center;gap:8px;";
        right.append(text("span", `${entry.bytes || 0} B`));
        if (skillObj) {
          const viewBtn = button("查看", () => this.openSkillAutoBuildInWorkbench(skillObj, entry.path));
          viewBtn.className = "btn btn-secondary btn-xs";
          right.append(viewBtn);
        }
        row.append(left, right);
        wrap.append(row);
      });
      container.append(wrap);
    },

    openSkillAutoBuildInWorkbench(skillObj, initialFile) {
      if (!skillObj) return;
      const isSaved = Boolean(skillObj.version && (this.multiAgentConfig?.skills || []).some(s => s.id === skillObj.id));
      this.multiAgentEditingSkillID = isSaved ? skillObj.id : null;
      if (el("ma-skill-id")) {
        el("ma-skill-id").value = skillObj.id || "";
        el("ma-skill-id").disabled = isSaved;
      }
      if (el("ma-skill-name")) el("ma-skill-name").value = skillObj.name || skillObj.id || "";
      if (el("ma-skill-description")) el("ma-skill-description").value = skillObj.description || "";
      if (el("ma-skill-content")) el("ma-skill-content").value = skillObj.content || "";
      if (el("ma-skill-files")) el("ma-skill-files").value = JSON.stringify(skillObj.files || {}, null, 2);
      if (el("ma-skill-status")) el("ma-skill-status").value = skillObj.status || "published";
      if (el("ma-skill-compatibility")) el("ma-skill-compatibility").value = skillObj.compatibility || "all";
      if (el("ma-skill-global-shared")) el("ma-skill-global-shared").checked = Boolean(skillObj.global_shared);
      if (el("ma-skill-tags")) el("ma-skill-tags").value = (skillObj.tags || []).join(", ");
      if (el("ma-skill-components")) el("ma-skill-components").value = (skillObj.components || []).join(", ");
      if (el("ma-skill-requires-bins")) el("ma-skill-requires-bins").value = (skillObj.requires_bins || []).join(", ");
      if (el("ma-skill-requires-tools")) el("ma-skill-requires-tools").value = (skillObj.requires_tools || []).join(", ");
      this.multiAgentSkillActiveFile = initialFile || "SKILL.md";
      if (typeof this.renderSkillFileWorkbench === "function") this.renderSkillFileWorkbench();
      this.switchSkillEditorMode("manual");
    },

    async cancelSkillAutoBuild() {
      const reqID = this._skillBuildActiveRequestID;
      if (!reqID) return;
      const stopBtn = el("ma-skill-build-stop-btn");
      if (stopBtn) stopBtn.disabled = true;
      try {
        const resp = await this.multiAgentRequest(`skills/auto-build/${encodeURIComponent(reqID)}/cancel`, "POST");
        this._clearSkillBuildPollTimer();
        this._skillBuildActiveRequestID = null;
        const startBtn = el("ma-skill-build-start-btn");
        if (startBtn) { startBtn.disabled = false; startBtn.textContent = "🚀 生成 SKILL.md、脚本并自动打包上传"; }
        if (stopBtn) { stopBtn.hidden = true; stopBtn.disabled = false; }
        this._updateSkillBuildStepper("canceled");
        this._renderSkillAutoBuildResult(resp?.build || { status: "canceled", error: "构建任务已被用户手动取消" });
      } catch (err) {
        if (stopBtn) stopBtn.disabled = false;
        if (el("ma-skill-build-status")) el("ma-skill-build-status").textContent = `取消构建失败：${err.message || err}`;
      }
    },

    collectMultiAgentDesignAdvancedOptions(kind) {
      const payload = {};
      const modelSelect = el(`ma-${kind}-design-reviewer-model`);
      if (modelSelect && modelSelect.value) {
        payload.reviewer_model_id = modelSelect.value;
      }
      const tempMode = el(`ma-${kind}-design-temp-mode`)?.value;
      if (tempMode === "diff") {
        payload.designer_temperature = 0.45;
        payload.reviewer_temperature = 0.1;
      }
      const archiveID = el(`ma-${kind}-design-archive-id`)?.value;
      if (archiveID) payload.archive_id = archiveID;
      const sampleLog = el(`ma-${kind}-design-sample-log`)?.value?.trim();
      if (sampleLog) payload.sample_log = sampleLog;
      const dryRunEl = el(`ma-${kind}-design-dry-run`);
      if (dryRunEl && dryRunEl.checked) payload.enable_dry_run = true;
      if (kind === "skill") {
        const creatorID = el("ma-skill-design-creator-agent")?.value;
        if (creatorID) payload.creator_agent_id = creatorID;
        if (el("ma-skill-design-auto-publish")?.checked) {
          payload.auto_publish = true;
          payload.share_mode = el("ma-skill-design-share-mode")?.value || "global";
          if (payload.share_mode === "selected") {
            const agentSel = el("ma-skill-agents");
            payload.share_agent_ids = agentSel ? Array.from(agentSel.selectedOptions || []).map(o => o.value).filter(Boolean) : [];
          }
        }
      }
      return payload;
    },

    renderDesignDryRunChecks(kind, review) {
      const container = el(`ma-${kind}-design-dryrun`);
      if (!container) return;
      container.replaceChildren();
      const checks = review?.dry_run_checks || [];
      if (checks.length === 0) {
        container.hidden = true;
        return;
      }
      container.hidden = false;
      checks.forEach(item => {
        const row = document.createElement("div");
        row.className = "ma-finding-item";
        const isRisk = item.verdict === "risk";
        const pill = text("span", isRisk ? "干跑风险" : "干跑通过");
        pill.className = `ma-finding-pill ${isRisk ? "ma-finding-pill--warning" : "ma-finding-pill--suggestion"}`;
        const msg = text("span", `${item.scenario}：${item.note}`);
        row.append(pill, msg);
        container.append(row);
      });
    },

    renderAgentSuggestedSkills(draft) {
      const box = el("ma-agent-design-suggested-skills");
      if (!box) return;
      box.replaceChildren();
      const specs = draft?.suggested_new_skills || [];
      if (specs.length === 0) {
        box.hidden = true;
        return;
      }
      box.hidden = false;
      box.append(text("strong", "建议补充的新共享技能（缺失专项能力）："));
      specs.forEach(spec => {
        const row = document.createElement("div");
        row.className = "ma-design-linked-item";
        const info = text("span", `${spec.name} — ${spec.goal}${spec.reason ? `（${spec.reason}）` : ""}`);
        const btn = text("button", "一键 AI 生成此 Skill");
        btn.type = "button";
        btn.className = "btn btn-secondary btn-xs";
        btn.onclick = () => this.launchLinkedSkillDesignFromAgent(spec);
        row.append(info, btn);
        box.append(row);
      });
    },

    launchLinkedSkillDesignFromAgent(spec) {
      if (!spec) return;
      this._pendingSkillLinkForAgent = true;
      const skillModal = el("modal-skill-editor");
      if (skillModal && skillModal.style) skillModal.style.zIndex = "1120";
      this.editMultiAgentSkill("");
      const descEl = el("ma-skill-design-description");
      if (descEl) {
        descEl.value = `技能名称：${spec.name}\n目标：${spec.goal}${spec.reason ? `\n背景：${spec.reason}` : ""}`;
        descEl.focus?.();
      }
    },

    renderSkillRecommendedAgents(draft) {
      const box = el("ma-skill-design-recommended-agents");
      if (!box) return;
      box.replaceChildren();
      const recIDs = draft?.recommended_agent_ids || [];
      if (recIDs.length === 0) {
        box.hidden = true;
        return;
      }
      box.hidden = false;
      const names = recIDs.map(id => this.multiAgentConfig?.agents?.find(a => a.id === id)?.name || id);
      const row = document.createElement("div");
      row.className = "ma-design-linked-item";
      row.append(text("span", `推荐分享给 Agent：${names.join("、")}`));
      const btn = text("button", "一键勾选推荐 Agent");
      btn.type = "button";
      btn.className = "btn btn-secondary btn-xs";
      btn.onclick = () => this.applyRecommendedSkillAgents();
      row.append(btn);
      box.append(row);
    },

    applyRecommendedSkillAgents() {
      const recIDs = new Set(this.multiAgentSkillDesignResult?.draft?.recommended_agent_ids || []);
      if (recIDs.size === 0) return;
      const select = el("ma-skill-agents");
      if (select) {
        Array.from(select.options || []).forEach(opt => {
          if (recIDs.has(opt.value)) opt.selected = true;
        });
      }
      recIDs.forEach(id => {
        const cb = el(`ma-cb-skill-agent-${id}`);
        if (cb) {
          cb.checked = true;
          if (cb.parentElement?.classList) cb.parentElement.classList.add("checked");
        }
      });
      el("ma-skill-design-status").textContent = "已勾选推荐的 Agent（保留原有已选 Agent）。";
    },

    async openMultiAgentCenter(archiveID) {
      const targetID = archiveID || this.currentDiagnosisArchiveID || this.currentArchiveId;
      if (targetID) {
        return this.viewDiagnosis(targetID);
      }
      return this.navigateMultiAgentTab("multi-agent-admin");
    },

    navigateMultiAgentTab(tab) {
      // The workflow dialog must release the page when opening task progress.
      document.querySelectorAll(".modal-overlay.active").forEach(modal => this.closeModal(modal.id));
      if (tab === "skills" || tab === "runtimes") {
        return this.switchTab(tab);
      }
      this.activeAICenterSubTab = tab;
      this.activeRulesSubTab = tab;
      return this.switchTab("ai-center");
    },

    isMultiAgentCenterVisible() {
      const modal = el("modal-diagnosis");
      return modal && modal.classList.contains("active") && this.activeDiagnosisSubTab === "multi-agent";
    },

    closeMultiAgentCenter() {
      clearTimeout(this.multiAgentTimer);
      this.multiAgentTimer = null;
      if (this._maElapsedTimer) {
        clearInterval(this._maElapsedTimer);
        this._maElapsedTimer = null;
      }
      if (typeof this.closeSquadContextDrawer === "function") {
        this.closeSquadContextDrawer();
      }
    },

    printFinalDiagnosisReport() {
      if (typeof window !== "undefined" && typeof window.print === "function") {
        window.print();
      }
    },

    scrollReportToTop() {
      const container = el("ma-report-scroll-container");
      if (container && typeof container.scrollTo === "function") {
        container.scrollTo({ top: 0, behavior: "smooth" });
      }
    },

    initReportScrollTopWatcher() {
      const container = el("ma-report-scroll-container");
      const btn = el("btn-report-scroll-top");
      if (!container || !btn || typeof container.addEventListener !== "function" || container.dataset?.scrollTopBound === "1") return;
      if (container.dataset) container.dataset.scrollTopBound = "1";
      container.addEventListener("scroll", () => {
        btn.hidden = (container.scrollTop || 0) < 240;
      });
    },

    applyDiagnosisSymptomTemplate(key) {
      const input = el("wf-ai-symptom-input");
      if (!input) return;
      const templates = {
        disk: "【磁盘/OSD 慢盘排查】部分存储节点出现 I/O 延迟突增、OSD 写入超时或慢请求告警，请定位异常磁盘/节点并核验队列深度与硬件错误日志。",
        network: "【网络丢包与链路抖动】集群节点间出现 RPC 超时、心跳丢失或 TCP 重传激增，请排查网卡丢包、链路拥塞及跨机架网络异常。",
        metadata: "【元数据与锁竞争】元数据服务响应缓慢、请求排队或事务锁等待时间过长，请定位热点目录/对象及阻塞调用链。",
        inspect: "【综合日志巡检】请对当前日志归档进行全面健康巡检，识别高频 ERROR/WARN 模式、潜在隐患及资源瓶颈并输出优先级建议。"
      };
      const tpl = templates[key];
      if (!tpl) return;
      input.value = tpl;
      if (typeof input.focus === "function") input.focus();
    },

    applyDiagnosisTimePreset(minutes) {
      const startEl = el("ma-window-start");
      const endEl = el("ma-window-end");
      if (!startEl || !endEl) return;
      if (!minutes || minutes <= 0) {
        startEl.value = "";
        endEl.value = "";
        this.validateDiagnosisTimeWindow();
        return;
      }
      const pad = (n) => String(n).padStart(2, "0");
      const fmt = (d) => `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
      const end = new Date();
      const start = new Date(end.getTime() - minutes * 60 * 1000);
      startEl.value = fmt(start);
      endEl.value = fmt(end);
      this.validateDiagnosisTimeWindow();
    },

    validateDiagnosisTimeWindow() {
      const startEl = el("ma-window-start");
      const endEl = el("ma-window-end");
      const errEl = el("ma-window-time-error");
      const startVal = (startEl?.value || "").trim();
      const endVal = (endEl?.value || "").trim();

      if (!startVal || !endVal) {
        if (startEl) {
          startEl.style.borderColor = "";
          startEl.style.boxShadow = "";
        }
        if (endEl) {
          endEl.style.borderColor = "";
          endEl.style.boxShadow = "";
        }
        if (errEl) errEl.style.display = "none";
        return true;
      }

      const sNorm = startVal.replace(/\//g, "-");
      const eNorm = endVal.replace(/\//g, "-");
      const sTime = new Date(sNorm).getTime();
      const eTime = new Date(eNorm).getTime();

      let isInvalid = false;
      if (!isNaN(sTime) && !isNaN(eTime)) {
        isInvalid = sTime > eTime;
      } else {
        isInvalid = sNorm > eNorm;
      }

      if (isInvalid) {
        if (startEl) {
          startEl.style.borderColor = "#ef4444";
          startEl.style.boxShadow = "0 0 0 1px #ef4444";
        }
        if (endEl) {
          endEl.style.borderColor = "#ef4444";
          endEl.style.boxShadow = "0 0 0 1px #ef4444";
        }
        if (errEl) {
          errEl.style.display = "block";
          errEl.textContent = "⚠️ 日志时间窗口起始时间不能大于结束时间，请调整后再启动诊断";
        }
        return false;
      }

      if (startEl) {
        startEl.style.borderColor = "";
        startEl.style.boxShadow = "";
      }
      if (endEl) {
        endEl.style.borderColor = "";
        endEl.style.boxShadow = "";
      }
      if (errEl) errEl.style.display = "none";
      return true;
    },

    async detectAndFillArchiveTimeWindow(targetArchiveID) {
      const archiveID = targetArchiveID || this.currentDiagnosisArchiveID || this.currentArchiveId || (this.sreDiagnosisContext && this.sreDiagnosisContext.archiveID);
      if (!archiveID) return;

      const startEl = el("ma-window-start");
      const endEl = el("ma-window-end");
      if (!startEl || !endEl) return;

      // 如果两个输入框都已由用户手动填写过，则不覆盖
      if (startEl.value.trim() && endEl.value.trim() && startEl.dataset.autoFilled !== "true") {
        this.validateDiagnosisTimeWindow();
        return;
      }

      // 1. 尝试从当前内存中的诊断报告事件中提取时间极速预填
      try {
        const rep = this.currentDiagnosisReport || (this.report && this.report.archive_id === archiveID ? this.report : null);
        if (rep && rep.events && rep.events.length > 0) {
          const validTimestamps = rep.events.map(e => (e.timestamp || "").trim()).filter(Boolean).sort();
          if (validTimestamps.length > 0) {
            if (!startEl.value.trim() || startEl.dataset.autoFilled === "true") {
              startEl.value = validTimestamps[0];
              startEl.dataset.autoFilled = "true";
            }
            if (!endEl.value.trim() || endEl.dataset.autoFilled === "true") {
              endEl.value = validTimestamps[validTimestamps.length - 1];
              endEl.dataset.autoFilled = "true";
            }
            this.validateDiagnosisTimeWindow();
          }
        }
      } catch (_) {}

      // 2. 异步请求后端归档包全局时间跨度探测端点 (融合规则事件与物理日志文件首尾时间)
      try {
        const res = await this.api(`/api/archives/${encodeURIComponent(archiveID)}/file-timerange`);
        if (res && res.ok) {
          const data = await res.json();
          if (data && (data.start_time || data.end_time)) {
            if (data.start_time && (!startEl.value.trim() || startEl.dataset.autoFilled === "true")) {
              startEl.value = data.start_time;
              startEl.dataset.autoFilled = "true";
            }
            if (data.end_time && (!endEl.value.trim() || endEl.dataset.autoFilled === "true")) {
              endEl.value = data.end_time;
              endEl.dataset.autoFilled = "true";
            }
            this.validateDiagnosisTimeWindow();
          }
        }
      } catch (err) {
        console.warn("[MultiAgent] 探测日志包时间跨度异常:", err);
      }
    },

    updateNewDiagnosisArchiveBanner() {
      const banner = el("ma-new-archive-banner");
      const nameEl = el("ma-new-archive-name");
      const idEl = el("ma-new-archive-id");
      const tagEl = el("ma-new-archive-tag");
      if (!banner) return;
      const archiveID = this.currentDiagnosisArchiveID || this.currentArchiveId || (this.sreDiagnosisContext && this.sreDiagnosisContext.archiveID) || (this.workflowAIContext && this.workflowAIContext.archiveID) || "";
      if (archiveID) {
        const meta = (typeof this.getArchiveDisplayMeta === "function") ? this.getArchiveDisplayMeta(archiveID) : null;
        banner.style.background = "rgba(14, 165, 233, 0.08)";
        banner.style.border = "1px solid rgba(14, 165, 233, 0.25)";
        if (nameEl) nameEl.textContent = (meta && meta.remark) ? `📝 ${meta.remark}` : ((meta && meta.primaryTag) ? `🏷️ ${meta.primaryTag}` : (meta?.filename || this.currentArchiveName || archiveID));
        if (idEl) idEl.textContent = `(${archiveID})`;
        if (tagEl) {
          tagEl.textContent = (meta && meta.remark) ? `备注已关联` : ((meta && meta.primaryTag) ? `标签: ${meta.primaryTag}` : "已自动绑定该归档");
          tagEl.style.color = "#0284c7";
          tagEl.style.background = "rgba(14, 165, 233, 0.15)";
        }
      } else {
        banner.style.background = "rgba(148, 163, 184, 0.08)";
        banner.style.border = "1px solid rgba(148, 163, 184, 0.2)";
        if (nameEl) nameEl.textContent = "无归档关联";
        if (idEl) idEl.textContent = "";
        if (tagEl) {
          tagEl.textContent = "通用协同模式";
          tagEl.style.color = "var(--text-muted)";
          tagEl.style.background = "rgba(148, 163, 184, 0.15)";
        }
      }
    },

    toggleNewDiagnosisForm(forceState) {
      const card = el("ma-new-diagnosis-card");
      if (!card) return;
      const show = forceState !== undefined ? Boolean(forceState) : (card.style.display === "none");
      card.style.display = show ? "block" : "none";
      const btn = el("btn-ma-toggle-new");
      if (btn) btn.textContent = show ? "✖ 收起新任务" : "🚀 发起新诊断";
      if (show) {
        this.populateSquadDispatchOptions();
        this.detectAndFillArchiveTimeWindow();
        this.updateNewDiagnosisArchiveBanner();
        el("wf-ai-symptom-input")?.focus();
      }
    },

    toggleIssuesPanel(forceState) {
      const body = el("ma-issues-body");
      if (!body) return;
      const isHidden = body.style.display === "none";
      const targetState = forceState !== undefined ? Boolean(forceState) : isHidden;
      body.style.display = targetState ? "block" : "none";
      const icon = el("ma-issues-toggle-icon");
      if (icon) icon.textContent = targetState ? "▾" : "▸";
      const btn = el("btn-toggle-issues-panel");
      if (btn) btn.textContent = targetState ? "收起看板" : "展开看板";
      const canvasGrid = el("ma-canvas-grid") || (typeof document.querySelector === "function" ? document.querySelector(".ma-canvas-grid") : null);
      if (canvasGrid?.classList?.toggle) {
        canvasGrid.classList.toggle("is-issues-collapsed", !targetState);
      }
    },

    initWorkbenchSplitResizer() {
      const resizer = el("ma-split-resizer");
      const canvasGrid = el("ma-canvas-grid") || (typeof document.querySelector === "function" ? document.querySelector(".ma-canvas-grid") : null);
      if (!resizer || !canvasGrid || typeof resizer.addEventListener !== "function" || resizer.dataset?.bound === "1") return;
      if (resizer.dataset) resizer.dataset.bound = "1";

      if (typeof localStorage !== "undefined" && localStorage && typeof localStorage.getItem === "function") {
        const saved = localStorage.getItem("ma_split_left_width");
        if (saved && /^\d+px$/.test(saved) && canvasGrid.style?.setProperty) {
          canvasGrid.style.setProperty("--ma-split-left-width", saved);
        }
      }

      resizer.addEventListener("dblclick", () => {
        if (canvasGrid.style?.removeProperty) {
          canvasGrid.style.removeProperty("--ma-split-left-width");
        }
        if (typeof localStorage !== "undefined" && localStorage && typeof localStorage.removeItem === "function") {
          localStorage.removeItem("ma_split_left_width");
        }
      });

      resizer.addEventListener("mousedown", (e) => {
        e.preventDefault();
        const rect = typeof canvasGrid.getBoundingClientRect === "function" ? canvasGrid.getBoundingClientRect() : null;
        if (!rect || !rect.width) return;
        resizer.classList?.add?.("dragging");
        const onMove = (moveEvent) => {
          const minW = 240;
          const maxW = Math.max(minW, Math.round(rect.width * 0.58));
          const raw = Math.round(moveEvent.clientX - rect.left);
          const clamped = Math.max(minW, Math.min(maxW, raw));
          const val = `${clamped}px`;
          if (canvasGrid.style?.setProperty) {
            canvasGrid.style.setProperty("--ma-split-left-width", val);
          }
          if (typeof localStorage !== "undefined" && localStorage && typeof localStorage.setItem === "function") {
            localStorage.setItem("ma_split_left_width", val);
          }
        };
        const onUp = () => {
          resizer.classList?.remove?.("dragging");
          document.removeEventListener("mousemove", onMove);
          document.removeEventListener("mouseup", onUp);
        };
        document.addEventListener("mousemove", onMove);
        document.addEventListener("mouseup", onUp);
      });
    },

    openMultiAgentInspector(issueId, targetTab) {
      if (issueId) {
        this.multiAgentDetailID = issueId;
        this.multiAgentSelectedRunID = null;
        this.multiAgentUserSelectedRun = false;
      }
      if (targetTab) {
        this.multiAgentInspectorTab = targetTab;
        this.multiAgentUserTabSelected = true;
      }
      this.maInspectorOpen = true;
      const grid = el("ma-canvas-grid") || (typeof document.querySelector === "function" ? document.querySelector(".ma-canvas-grid") : null);
      if (grid?.classList?.add) {
        grid.classList.add("is-inspector-open");
      }
      this.syncInspectorStepButtons();
      if (typeof this.updateMultiAgentDAGRibbonActive === "function") {
        this.updateMultiAgentDAGRibbonActive();
      }
      if (targetTab && typeof this.switchMultiAgentInspectorTab === "function") {
        this.switchMultiAgentInspectorTab(targetTab, true);
      } else {
        this.renderMultiAgentDetail(true);
      }
    },

    setMultiAgentIssuesView(view) {
      const target = view === "board" ? "board" : "tree";
      const select = el("ma-view");
      if (select) select.value = target;
      if (typeof document.querySelectorAll === "function") {
        document.querySelectorAll(".ma-view-seg-btn").forEach(btn => {
          btn.classList?.toggle?.("active", btn.dataset?.view === target);
        });
      }
      this.renderMultiAgentJob();
    },

    onIssuesFilterChange() {
      this.multiAgentIssuesKeyword = (el("ma-issues-filter-input")?.value || "").trim().toLowerCase();
      this.renderMultiAgentJob();
    },

    setIssuesStatusFilter(status) {
      this.multiAgentIssuesStatusFilter = status || "all";
      if (typeof document.querySelectorAll === "function") {
        document.querySelectorAll(".ma-issues-filter-pill").forEach(btn => {
          btn.classList?.toggle?.("active", btn.dataset?.filter === this.multiAgentIssuesStatusFilter);
        });
      }
      this.renderMultiAgentJob();
    },

    closeMultiAgentInspector() {
      this.maInspectorOpen = false;
      this.maInspectorExpanded = false;
      const grid = el("ma-canvas-grid") || (typeof document.querySelector === "function" ? document.querySelector(".ma-canvas-grid") : null);
      if (grid?.classList?.remove) {
        grid.classList.remove("is-inspector-open", "is-inspector-expanded");
      }
      const expandBtn = el("btn-ma-expand-inspector");
      if (expandBtn) expandBtn.textContent = "⛶ 全屏";
    },

    toggleMultiAgentInspectorExpand() {
      this.maInspectorExpanded = !this.maInspectorExpanded;
      const grid = el("ma-canvas-grid") || (typeof document.querySelector === "function" ? document.querySelector(".ma-canvas-grid") : null);
      if (grid?.classList?.toggle) {
        grid.classList.toggle("is-inspector-expanded", this.maInspectorExpanded);
      }
      const expandBtn = el("btn-ma-expand-inspector");
      if (expandBtn) expandBtn.textContent = this.maInspectorExpanded ? "⛶ 还原" : "⛶ 全屏";
    },

    syncInspectorStepButtons() {
      const issues = this.multiAgentJob?.issues || [];
      const idx = issues.findIndex(i => i.id === this.multiAgentDetailID);
      const prevBtn = el("btn-ma-prev-issue");
      const nextBtn = el("btn-ma-next-issue");
      const counterEl = el("ma-inspector-step-counter");
      if (prevBtn) prevBtn.disabled = idx <= 0;
      if (nextBtn) nextBtn.disabled = idx < 0 || idx >= issues.length - 1;
      if (counterEl) {
        counterEl.textContent = issues.length ? `${idx >= 0 ? idx + 1 : 0} / ${issues.length}` : "0 / 0";
      }
    },

    stepMultiAgentIssue(delta) {
      const issues = this.multiAgentJob?.issues || [];
      if (!issues.length) return;
      const idx = issues.findIndex(i => i.id === this.multiAgentDetailID);
      const nextIdx = idx < 0 ? 0 : Math.max(0, Math.min(issues.length - 1, idx + delta));
      const target = issues[nextIdx];
      if (!target || target.id === this.multiAgentDetailID) return;
      this.openMultiAgentInspector(target.id);
    },

    openSquadInspectorForRoot() {
      const rootId = this.multiAgentDetailID || this.multiAgentJob?.issues?.[0]?.id;
      this.openMultiAgentInspector(rootId);
    },

    initWorkbenchKeyboardShortcuts() {
      if (this._maKeyShortcutsBound || typeof document === "undefined" || typeof document.addEventListener !== "function") return;
      this._maKeyShortcutsBound = true;
      document.addEventListener("keydown", (e) => {
        const modal = el("modal-diagnosis");
        if (!modal || !modal.classList?.contains?.("active")) return;
        if (e.key === "Escape" && this.maInspectorOpen) {
          const drawerBackdrop = el("ma-squad-context-drawer-backdrop");
          if (!drawerBackdrop || drawerBackdrop.hidden) {
            e.preventDefault();
            this.closeMultiAgentInspector();
            return;
          }
        }
        const target = e.target;
        const tag = target?.tagName ? target.tagName.toUpperCase() : "";
        if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || target?.isContentEditable) return;
        if (e.ctrlKey || e.metaKey || e.altKey) return;

        if (e.key === "j" || e.key === "k") {
          const issues = this.multiAgentJob?.issues || [];
          if (!issues.length) return;
          const idx = issues.findIndex(i => i.id === this.multiAgentDetailID);
          const nextIdx = e.key === "j"
            ? (idx < 0 ? 0 : Math.min(issues.length - 1, idx + 1))
            : (idx <= 0 ? 0 : idx - 1);
          if (issues[nextIdx] && issues[nextIdx].id !== this.multiAgentDetailID) {
            e.preventDefault();
            this.multiAgentDetailID = issues[nextIdx].id;
            this.multiAgentSelectedRunID = null;
            this.renderMultiAgentJob();
            if (this.maInspectorOpen && typeof this.syncInspectorStepButtons === "function") {
              this.syncInspectorStepButtons();
            }
          }
        } else if (["1", "2", "3", "4", "5"].includes(e.key)) {
          const tabs = Array.from(document.querySelectorAll(".ma-inspector-tab-btn")).filter(b => !b.hidden && b.style?.display !== "none");
          const tabBtn = tabs[Number(e.key) - 1];
          const tabName = tabBtn?.dataset?.tab;
          if (tabName) {
            e.preventDefault();
            this.switchMultiAgentInspectorTab(tabName, true);
          }
        }
      });
    },

    toggleBlackboardCard(forceState) {
      const body = el("ma-blackboard-body");
      if (!body) return;
      const isHidden = body.style.display === "none";
      const targetState = forceState !== undefined ? Boolean(forceState) : isHidden;
      body.style.display = targetState ? "block" : "none";
      const icon = el("ma-blackboard-toggle-icon");
      if (icon) icon.textContent = targetState ? "▾" : "▸";
      const btn = el("btn-toggle-blackboard");
      if (btn) btn.textContent = targetState ? "收起" : "展开";
    },

    toggleBlackboardSection(section, forceState) {
      const content = el(`ma-blackboard-${section}`);
      if (!content) return;
      const isHidden = content.style.display === "none";
      const targetState = forceState !== undefined ? Boolean(forceState) : isHidden;
      content.style.display = targetState ? "flex" : "none";
      const icon = el(`ma-bb-${section}-toggle-icon`);
      if (icon) icon.textContent = targetState ? "▾" : "▸";
      const btn = el(`btn-toggle-bb-${section}`);
      if (btn) btn.textContent = targetState ? "收起" : "展开";
    },

    toggleGuidanceCard(forceState) {
      const body = el("ma-guidance-body");
      if (!body) return;
      const isHidden = body.style.display === "none";
      const targetState = forceState !== undefined ? Boolean(forceState) : isHidden;
      body.style.display = targetState ? "block" : "none";
      const icon = el("ma-guidance-toggle-icon");
      if (icon) icon.textContent = targetState ? "▾" : "▸";
      const btn = el("btn-toggle-guidance");
      if (btn) btn.textContent = targetState ? "收起" : "展开";
    },

    scrollToBlackboard() {
      this.toggleBlackboardCard(true);
      this.toggleBlackboardSection("events", true);
      this.toggleBlackboardSection("hypotheses", true);
      const card = el("ma-blackboard-card");
      if (card) {
        card.scrollIntoView({ behavior: "smooth", block: "start" });
      }
    },

    injectContextualGuidance(contextText) {
      if (this.multiAgentJob?.kind === "squad") {
        this.openSquadDiscussion(this.multiAgentDetailID, contextText);
        return;
      }
      this.toggleGuidanceCard(true);
      const input = el("ma-guidance-input");
      if (input) {
        input.value = contextText || "";
        const card = el("ma-guidance-card");
        if (card) {
          card.scrollIntoView({ behavior: "smooth", block: "center" });
        }
        input.focus();
        input.setSelectionRange(input.value.length, input.value.length);
      }
    },

    peekDiagnosisEvidence(evID) {
      if (!evID) return;
      this.currentPeekEvidenceID = evID;
      const job = this.multiAgentJob;
      let ev = (job?.evidence || []).find(e => e.id === evID);
      if (!ev && job?.issues) {
        for (const iss of job.issues) {
          const found = (iss.result?.evidence || []).find(e => e.id === evID);
          if (found) { ev = found; break; }
        }
      }
      if (!ev) {
        ev = {
          id: evID,
          component: "SRE",
          file: "(未定位到具体文件路径)",
          start_line: 0,
          content: `未在当前任务缓存中找到证据条目 ${evID} 的文本快照。请在右侧检查器的“权威证据”面板中刷新查看。`
        };
      }

      const titleEl = el("peek-evidence-title");
      if (titleEl) titleEl.textContent = `权威证据快照 #${ev.id}`;
      const idEl = el("peek-evidence-id");
      if (idEl) idEl.textContent = ev.id;
      const compEl = el("peek-evidence-component");
      if (compEl) compEl.textContent = ev.component || "SRE / 全局";
      const badgeEl = el("peek-evidence-component-badge");
      if (badgeEl) badgeEl.textContent = ev.component || "SRE";
      const fileEl = el("peek-evidence-file");
      if (fileEl) fileEl.textContent = ev.file || "(未绑定具体文件)";
      const lineEl = el("peek-evidence-line");
      if (lineEl) lineEl.textContent = ev.start_line ? `第 ${ev.start_line}${ev.end_line ? ` - ${ev.end_line}` : ""} 行` : "N/A";
      const contentEl = el("peek-evidence-content");
      if (contentEl) contentEl.textContent = ev.content || ev.summary || "(无原始日志快照内容)";

      this.openModal("modal-diagnosis-evidence-peek");
    },

    goToEvidenceTabFromPeek() {
      this.closeModal("modal-diagnosis-evidence-peek");
      this.switchMultiAgentInspectorTab("evidence", true);
      const targetPill = document.querySelector(`.ma-evidence-card[data-evidence-id="${this.currentPeekEvidenceID}"]`);
      if (targetPill) {
        targetPill.scrollIntoView({ behavior: "smooth", block: "center" });
      }
    },

    renderMultiAgentDAGRibbon(job) {
      if (typeof this.renderSquadLogKBPreTriage === "function") {
        this.renderSquadLogKBPreTriage(job);
      }
      const ribbon = el("ma-dag-ribbon");
      if (!ribbon) return;
      if (!job || !job.issues || !job.issues.length || this.multiAgentWorkbenchView === "report" || this.multiAgentWorkbenchView === "console") {
        ribbon.style.display = "none";
        return;
      }
      if (job.kind === "squad") {
        ribbon.style.display = this.squadDagRibbonExpanded ? "block" : "none";
      } else {
        ribbon.style.display = "block";
      }

      const total = job.issues.length;
      const done = job.issues.filter(i => ["done", "blocked", "failed", "cancelled"].includes(i.status)).length;
      const running = job.issues.filter(i => i.status === "in_progress").length;
      const sumEl = el("ma-dag-flow-summary");
      if (sumEl) sumEl.textContent = `${total} 个编排任务节点 · ${done} 完成 · ${running} 进行中`;

      const nodesContainer = el("ma-dag-nodes");
      if (!nodesContainer) return;
      nodesContainer.replaceChildren();

      // Topological sorting: root -> component / verification -> synthesis
      const rootIssues = job.issues.filter(i => i.kind === "root" || (!i.parent_id && i.kind !== "synthesis"));
      const midIssues = job.issues.filter(i => i.kind !== "root" && i.kind !== "synthesis" && (i.parent_id || rootIssues.every(r => r.id !== i.id)));
      const synthIssues = job.issues.filter(i => i.kind === "synthesis");
      const orderedIssues = [...rootIssues, ...midIssues, ...synthIssues];

      orderedIssues.forEach((issue, idx) => {
        if (idx > 0) {
          const arrow = document.createElement("span");
          arrow.className = "ma-dag-arrow";
          arrow.textContent = "➔";
          nodesContainer.append(arrow);
        }

        const node = document.createElement("div");
        const stateCls = issue.status === "in_progress" ? " is-running" : (["in_review", "done"].includes(issue.status) ? " is-done" : "");
        node.className = "ma-dag-node" + (issue.id === this.multiAgentDetailID ? " active" : "") + stateCls;
        node.dataset.issueId = issue.id;

        // Choose appropriate icon
        let icon = "🧩";
        const aid = (issue.agent_id || "").toLowerCase();
        const tit = (issue.title || "").toLowerCase();
        if (issue.kind === "synthesis") {
          icon = "🎯";
        } else if (issue.kind === "root") {
          icon = job.kind === "squad" ? "📋" : "🚨";
        } else if (issue.kind === "verification") {
          icon = "🤝";
        } else if (aid.includes("storage") || tit.includes("存储") || tit.includes("io") || tit.includes("disk")) {
          icon = "💾";
        } else if (aid.includes("net") || tit.includes("网络") || tit.includes("rpc") || tit.includes("tcp")) {
          icon = "🌐";
        } else if (aid.includes("meta") || tit.includes("元数据") || tit.includes("mds")) {
          icon = "📑";
        } else if (aid.includes("os") || tit.includes("系统") || tit.includes("内核")) {
          icon = "🖥️";
        }

        // Status text and style
        let statusHtml = '<span style="color:var(--text-dim);">待处理</span>';
        if (issue.status === "in_progress") {
          statusHtml = job.kind === "squad" ? '<span style="color:#10b981;font-weight:600;">🟢 执行中</span>' : '<span style="color:#10b981; font-weight:600;">🟢 分析中</span>';
        } else if (["in_review", "done"].includes(issue.status)) {
          statusHtml = issue.unverified ? '<span style="color:#f59e0b;">⚠️ 缺口</span>' : '<span style="color:#10b981;">✅ 完成</span>';
        } else if (issue.status === "blocked") {
          statusHtml = '<span style="color:#ef4444; font-weight:600;">🔴 阻塞</span>';
        } else if (issue.phase === "waiting_verification") {
          statusHtml = '<span style="color:#8b5cf6;">🟣 互证中</span>';
        }

        const agent = job.config?.agents?.find(a => a.id === issue.agent_id);
        const agentName = agent?.name || issue.agent_id || "专家";

        // 依赖流展示：主显阶段名称（issue.title），辅以角色弱化角标，彻底去除冗余 issue.id
        const stageTitle = issue.title || agentName || "阶段任务";
        const iconNode = text("span", icon);
        const nameNode = document.createElement("span");
        nameNode.className = "ma-dag-node-text";
        nameNode.style.cssText = "display:inline-flex;align-items:center;gap:6px;font-weight:600;white-space:nowrap;";

        const titleSpan = text("span", stageTitle);
        titleSpan.style.cssText = "color:var(--text-primary);max-width:260px;overflow:hidden;text-overflow:ellipsis;";
        nameNode.append(titleSpan);

        if (agentName && agentName !== stageTitle && agentName !== "专家") {
          const roleBadge = text("span", agentName);
          roleBadge.style.cssText = "font-size:10.5px;font-weight:normal;color:var(--text-dim);background:rgba(0,0,0,0.05);padding:1px 5px;border-radius:3px;";
          nameNode.append(roleBadge);
        }
        nameNode.title = `${stageTitle} · ${agentName} (#${issue.id})`;
        const statusNode = document.createElement("span"); statusNode.innerHTML = statusHtml;
        node.append(iconNode, nameNode, statusNode);
        node.onclick = () => {
          this.multiAgentDetailID = issue.id;
          this.multiAgentSelectedRunID = null;
          this.multiAgentUserSelectedRun = false;
          // 若为已结束/已出交付结果的阶段，直达阶段诊断报告 Tab；否则重置自适应聚集
          if (issue.status === "done" || (issue.result && (issue.result.report || issue.result.summary))) {
            this.multiAgentInspectorTab = "findings";
            this.multiAgentUserTabSelected = true;
          } else {
            this.multiAgentUserTabSelected = false;
          }
          document.querySelectorAll(".ma-issue-card").forEach(c => c.classList.toggle("selected", c.dataset.issueId === issue.id));
          if (typeof this.openMultiAgentInspector === "function") {
            this.openMultiAgentInspector(issue.id);
          } else {
            this.updateMultiAgentDAGRibbonActive();
            this.renderMultiAgentDetail(true);
          }
          const targetCard = document.querySelector(`.ma-issue-card[data-issue-id="${issue.id}"]`);
          if (targetCard) targetCard.scrollIntoView({ behavior: "smooth", block: "nearest" });
        };

        nodesContainer.append(node);
      });

      const focusNode = typeof nodesContainer.querySelector === "function"
        ? (nodesContainer.querySelector(".ma-dag-node.active") || nodesContainer.querySelector(".ma-dag-node.is-running"))
        : null;
      if (focusNode && typeof focusNode.scrollIntoView === "function") {
        focusNode.scrollIntoView({ inline: "center", block: "nearest", behavior: "smooth" });
      }
    },

    updateMultiAgentDAGRibbonActive() {
      const currentID = this.multiAgentDetailID;
      document.querySelectorAll(".ma-dag-node").forEach(node => {
        node.classList.toggle("active", node.dataset.issueId === currentID);
      });
    },

    async refreshCurrentArchiveDiagnoses() {
      const archiveID = this.currentDiagnosisArchiveID || this.currentArchiveId;
      if (archiveID) {
        await this.loadArchiveMultiAgentHistory(archiveID);
      }
    },

    setMultiAgentMessage(msg, isError = false) {
      const p = el("ma-message");
      if (!p) return;
      if (!msg) {
        p.textContent = "";
        p.style.display = "none";
        return;
      }
      p.textContent = msg;
      p.style.display = "block";
      p.style.color = isError ? "var(--danger)" : "var(--text-muted)";
      p.style.background = isError ? "rgba(239, 68, 68, 0.1)" : "rgba(148, 163, 184, 0.08)";
    },

    switchWorkbenchSubTab(subTab = "active") {
      const isSolo = typeof this.isSoloJob === "function"
        ? this.isSoloJob(this.multiAgentJob)
        : Boolean(this.multiAgentJob && (this.multiAgentJob.kind === "solo" || this.multiAgentJob.execution_mode === "direct"));
      if (isSolo && subTab === "history") {
        subTab = "active";
      }
      this.workbenchSubTab = subTab;
      const isHistory = !isSolo && subTab === "history";
      const btnActive = el("ma-subtab-btn-active");
      const btnHistory = el("ma-subtab-btn-history");
      const paneActive = el("ma-subpane-active");
      const paneHistory = el("ma-subpane-history");

      if (btnActive) {
        btnActive.classList.toggle("btn-primary", !isHistory);
        btnActive.classList.toggle("btn-secondary", isHistory);
        if (typeof btnActive.setAttribute === "function") btnActive.setAttribute("aria-selected", String(!isHistory));
      }
      if (btnHistory) {
        btnHistory.classList.toggle("btn-primary", isHistory);
        btnHistory.classList.toggle("btn-secondary", !isHistory);
        if (typeof btnHistory.setAttribute === "function") btnHistory.setAttribute("aria-selected", String(isHistory));
      }
      if (paneActive) paneActive.style.display = isHistory ? "none" : "flex";
      if (paneHistory) paneHistory.style.display = isHistory ? "flex" : "none";

      if (isHistory) {
        this.renderMultiAgentHistoryTable();
      }
    },

    onDispatchTargetChange() {
      const target = el("ma-dispatch-target")?.value || "";
      const tipEl = el("ma-dispatch-mode-tip");
      const hintEl = el("ma-dispatch-symptom-hint");
      const btnStart = el("btn-start-sre-diagnosis");
      const symptomTitle = el("ma-symptom-label-text");
      const iconEl = el("ma-symptom-label-icon");

      if (!target) {
        if (tipEl) tipEl.textContent = "⚠️ 请先配置小队";
        if (hintEl) hintEl.textContent = "(尚未创建执行小队，请在小队配置中创建)";
        if (btnStart) {
          btnStart.textContent = "请先创建小队";
          btnStart.disabled = true;
        }
        return;
      }

      if (btnStart) btnStart.disabled = false;
      const squadId = target.replace(/^squad_/, "");
      const squad = (this.multiAgentConfig?.squads || []).find(s => s.id === squadId);
      const isDiag = squad?.workflow_type === "diagnostic";
      const sName = squad ? squad.name : squadId;

      if (isDiag) {
        if (tipEl) tipEl.textContent = `📋 专业日志诊断流程: ${sName}`;
        if (hintEl) hintEl.textContent = `(启用反幻觉物理证据门禁、因果时序审查与自动分诊，由 ${sName} 队长规划闭环)`;
        if (btnStart) btnStart.textContent = "🚀 发起诊断任务";
        if (symptomTitle) symptomTitle.textContent = "故障现象描述 / 诊断目标";
        if (iconEl) iconEl.textContent = "🚨";
      } else {
        if (tipEl) tipEl.textContent = `👥 通用协作流程: ${sName}`;
        if (hintEl) hintEl.textContent = `(任务将派发给 ${sName} 的队长，由其固化验收标准、分解任务并协调队员执行)`;
        if (btnStart) btnStart.textContent = "🚀 派发小队任务";
        if (symptomTitle) symptomTitle.textContent = "任务目标与交付要求";
        if (iconEl) iconEl.textContent = "🎯";
      }
    },

    async populateSquadDispatchOptions() {
      const select = el("ma-dispatch-target");
      if (!select) return;
      if (!this.multiAgentConfig && typeof this.ensureMultiAgentConfig === "function") {
        try {
          await this.ensureMultiAgentConfig();
        } catch (_) {}
      }
      const currentVal = select.value;
      select.replaceChildren();

      const squads = this.multiAgentConfig?.squads || [];
      if (!squads.length) {
        const opt = text("option", "尚未配置小队（请先在小队与任务设置中创建小队）");
        opt.value = "";
        select.append(opt);
      } else {
        squads.forEach(sq => {
          const isDiag = sq.workflow_type === "diagnostic";
          const typeBadge = isDiag ? "📋 诊断" : "👥 通用";
          const leaderStr = sq.leader_agent_id || sq.leader_id || "默认接收者";
          const opt = text("option", `[${typeBadge}] ${sq.name} · 队长: ${leaderStr}`);
          opt.value = `squad_${sq.id}`;
          select.append(opt);
        });
      }
      if (currentVal && Array.from(select.options).some(o => o.value === currentVal)) {
        select.value = currentVal;
      } else if (select.options.length && select.options[0].value) {
        // Default to first diagnostic squad, or the first squad
        const diagOpt = Array.from(select.options).find(o => o.text.includes("📋 诊断"));
        select.value = diagOpt ? diagOpt.value : select.options[0].value;
      }
      this.onDispatchTargetChange();
    },

    quickFilterMultiAgentHistory(kind, val) {
      const typeEl = el("ma-history-filter-type");
      const statusEl = el("ma-history-filter-status");
      if (kind === "reset") {
        if (typeEl) typeEl.value = "all";
        if (statusEl) statusEl.value = "all";
      } else if (kind === "status" && statusEl) {
        statusEl.value = statusEl.value === val ? "all" : val;
      } else if (kind === "type" && typeEl) {
        typeEl.value = typeEl.value === val ? "all" : val;
      }
      this.filterMultiAgentHistoryTable();
    },

    showWorkbenchShortcutsHelp() {
      if (typeof this.showNotification === "function") {
        this.showNotification("工作台快捷键：J / K 上下切换任务 · 1~5 切换详情页签 · Enter 发送指令 (Shift+Enter 换行) · Esc 关闭抽屉", "info");
      }
    },

    filterMultiAgentHistoryTable() {
      const searchKey = (el("ma-history-search-input")?.value || "").trim().toLowerCase();
      const filterType = el("ma-history-filter-type")?.value || "all";
      const filterStatus = el("ma-history-filter-status")?.value || "all";

      const allJobs = this.multiAgentAllJobsList || [];
      this.multiAgentJobsList = allJobs.filter(job => {
        // 1. 类型筛选
        if (filterType === "diagnosis" && job.kind === "squad") return false;
        if (filterType === "squad" && job.kind !== "squad") return false;

        // 2. 状态筛选
        if (filterStatus !== "all" && job.status !== filterStatus) return false;

        // 3. 关键字搜索
        if (searchKey) {
          const id = (job.id || "").toLowerCase();
          const title = (job.title || job.symptom || "").toLowerCase();
          const squadName = (job.squad?.name || "").toLowerCase();
          if (!id.includes(searchKey) && !title.includes(searchKey) && !squadName.includes(searchKey)) {
            return false;
          }
        }
        return true;
      });

      this.renderMultiAgentHistoryTable();
    },

    switchToNewDiagnosis() {
      if (typeof this.switchDiagnosisTab === "function") {
        this.switchDiagnosisTab("multi-agent");
      }
      this.switchWorkbenchSubTab("active");
      if (this.multiAgentWorkbenchView === "report" && typeof this.switchMultiAgentWorkbenchView === "function") {
        this.switchMultiAgentWorkbenchView("board");
      } else {
        this.multiAgentWorkbenchView = "board";
        const modal = el("modal-diagnosis");
        if (modal?.classList?.remove) modal.classList.remove("ma-modal-report-mode");
      }
      this.populateSquadDispatchOptions();
      this.toggleNewDiagnosisForm(true);
      this.detectAndFillArchiveTimeWindow();
      el("wf-ai-symptom-input")?.focus();
    },

    async openJobInWorkbench(id) {
      if (typeof this.switchDiagnosisTab === "function") {
        this.switchDiagnosisTab("multi-agent");
      }
      this.switchWorkbenchSubTab("active");
      await this.selectMultiAgentJob(id);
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

    updateMultiAgentCurrentJobBar(job) {
      const statusPill = el("ma-current-job-status-pill");
      const descEl = el("ma-current-job-desc");
      const timeEl = el("ma-current-job-time");
      if (!job) {
        if (this._maElapsedTimer) {
          clearInterval(this._maElapsedTimer);
          this._maElapsedTimer = null;
        }
        if (statusPill) {
          statusPill.classList?.remove?.("is-running-pulse");
          statusPill.textContent = "未选择任务";
          statusPill.style.background = "rgba(148, 163, 184, 0.15)";
          statusPill.style.color = "var(--text-muted)";
        }
        if (descEl) {
          descEl.textContent = "暂无诊断任务，请发起新诊断或从历史列表选择";
          descEl.title = "";
        }
        if (timeEl) timeEl.textContent = "";
        return;
      }
      const st = (job.issues && job.issues.length ? job.issues[0].status : (job.status || "todo"));
      const label = states[st] || st;
      if (statusPill) {
        let bg = "rgba(148, 163, 184, 0.15)";
        let fg = "var(--text-muted)";
        if (st === "in_progress") { bg = "rgba(14, 165, 233, 0.2)"; fg = "#38bdf8"; }
        else if (st === "done") { bg = "rgba(34, 197, 94, 0.2)"; fg = "#4ade80"; }
        else if (st === "failed") { bg = "rgba(239, 68, 68, 0.2)"; fg = "#f87171"; }
        else if (st === "blocked") { bg = "rgba(245, 158, 11, 0.2)"; fg = "#fbbf24"; }
        else if (st === "in_review") { bg = "rgba(168, 85, 247, 0.2)"; fg = "#c084fc"; }
        statusPill.classList?.toggle?.("is-running-pulse", st === "in_progress");
        statusPill.textContent = (st === "in_progress" ? "🔄 " : (st === "done" ? "✅ " : "")) + label;
        statusPill.style.background = bg;
        statusPill.style.color = fg;
      }
      if (descEl) {
        const textStr = job.symptom || job.title || "无故障现象描述";
        descEl.textContent = textStr;
        descEl.title = `${textStr} (${job.id})`;
      }
      if (this._maElapsedTimer) {
        clearInterval(this._maElapsedTimer);
        this._maElapsedTimer = null;
      }
      if (timeEl) {
        const timeStr = job.created_at ? new Date(job.created_at).toLocaleString() : "";
        const meta = (typeof this.getArchiveDisplayMeta === "function") ? this.getArchiveDisplayMeta(job.archive_id, job) : { isGeneric: !job.archive_id, label: job.archive_id, title: job.archive_id };
        const arcDisplay = (meta && meta.remark) ? `📝 ${meta.remark}` : ((meta && meta.primaryTag) ? `🏷️ ${meta.primaryTag}` : (meta ? (meta.filename || meta.id) : job.archive_id));
        const arcInfo = job.archive_id ? ` · 📦 关联归档: ${arcDisplay}` : " · 📦 关联归档: 全局小队任务 (无绑定归档)";
        let flowName = "专家协作小队";
        if (job.kind === "squad") {
          const isDiag = job.squad?.workflow_type === "diagnostic";
          flowName = isDiag ? `专家诊断小队 (${job.squad?.name || "诊断小队"})` : `专家协作小队 (${job.squad?.name || "协作小队"})`;
        } else {
          flowName = "历史兼容诊断";
        }
        const flowInfo = ` · ⚡ 流程: ${flowName}`;
        const dur = this.formatTaskDuration(job);
        const renderTimeText = (liveClock) => {
          const durInfo = liveClock ? ` · ⏱️ 已运行 ${liveClock}` : (dur.text !== "-" ? ` · ⏱️ ${dur.text}` : "");
          timeEl.textContent = `· ID: ${job.id}${arcInfo}${flowInfo}${durInfo} ${timeStr ? "· " + timeStr : ""}`;
        };
        if (st === "in_progress" && job.created_at && typeof setInterval === "function") {
          const startMs = new Date(job.created_at).getTime();
          if (!isNaN(startMs)) {
            const updateElapsed = () => {
              const sec = Math.max(0, Math.floor((Date.now() - startMs) / 1000));
              const m = String(Math.floor(sec / 60)).padStart(2, "0");
              const s = String(sec % 60).padStart(2, "0");
              const h = Math.floor(sec / 3600);
              const clock = h > 0 ? `${h}:${String(Math.floor((sec % 3600) / 60)).padStart(2, "0")}:${s}` : `${m}:${s}`;
              renderTimeText(clock);
            };
            updateElapsed();
            this._maElapsedTimer = setInterval(() => {
              if (!this.multiAgentJob || this.multiAgentJob.id !== job.id) {
                clearInterval(this._maElapsedTimer);
                this._maElapsedTimer = null;
                return;
              }
              updateElapsed();
            }, 1000);
          } else {
            renderTimeText(null);
          }
        } else {
          renderTimeText(null);
        }
        timeEl.title = `任务 ID: ${job.id} | ${meta.title || ("归档: " + (job.archive_id || "全局小队任务"))} | 流程: ${flowName}${dur.text !== "-" ? " | 耗时: " + dur.text : ""}${timeStr ? " | 创建时间: " + timeStr : ""}`;
      }
    },

    renderMultiAgentHistoryTable() {
      const tbody = el("ma-history-tbody");
      const emptyCard = el("ma-history-empty");
      const table = el("ma-history-table");
      const badgeTotal = el("ma-history-badge-total");
      const badgeRunning = el("ma-history-badge-running");
      const badgeDone = el("ma-history-badge-done");
      const badgeSquads = el("ma-history-badge-squads");
      const navBadge = el("ma-nav-history-count");

      const archiveID = this.currentDiagnosisArchiveID || this.currentArchiveId;
      const allJobs = this.multiAgentAllJobsList || [];
      const jobs = this.multiAgentJobsList || [];
      const statsJobs = archiveID ? jobs : allJobs;
      const totalAll = statsJobs.length;
      let runningCount = 0;
      let doneCount = 0;
      let squadCount = 0;

      statsJobs.forEach(j => {
        if (j.status === "in_progress") runningCount++;
        else if (j.status === "done") doneCount++;
        if (j.kind === "squad") squadCount++;
      });

      if (badgeTotal) badgeTotal.textContent = `共 ${totalAll} 条`;
      if (navBadge) navBadge.textContent = String(totalAll);
      if (badgeRunning) {
        badgeRunning.textContent = `${runningCount} 进行中`;
        badgeRunning.style.display = runningCount > 0 ? "inline-block" : "none";
      }
      if (badgeDone) {
        badgeDone.textContent = `${doneCount} 已完成`;
        badgeDone.style.display = doneCount > 0 ? "inline-block" : "none";
      }
      if (badgeSquads) {
        badgeSquads.textContent = `${squadCount} 小队任务`;
        badgeSquads.style.display = squadCount > 0 ? "inline-block" : "none";
      }

      if (!tbody) return;
      tbody.replaceChildren();

      if (jobs.length === 0) {
        if (table) table.style.display = "none";
        if (emptyCard) emptyCard.style.display = "block";
        return;
      }

      if (table) table.style.display = "table";
      if (emptyCard) emptyCard.style.display = "none";

      jobs.forEach(job => {
        const tr = document.createElement("tr");
        tr.className = "expandable-row";
        tr.id = `ma-job-row-${job.id}`;
        tr.style.borderBottom = "1px solid var(--border-color)";
        tr.title = "点击整行可展开/收起子任务推进与详细验收结论";
        tr.onclick = (e) => {
          if (e.target.closest("button, a, input, select, .dropdown-menu, .badge[onclick]")) return;
          this.toggleJobDrawer(job.id);
        };
        const isSquad = job.kind === "squad";

        // 1. 任务 ID (含折叠触发器)
        const tdID = document.createElement("td");
        tdID.style.padding = "10px 14px";
        const idWrap = document.createElement("div");
        idWrap.style.cssText = "display: flex; align-items: center; gap: 5px;";

        const expandBtn = document.createElement("span");
        expandBtn.className = "expand-trigger-btn";
        expandBtn.id = `expand-icon-job-${job.id}`;
        expandBtn.textContent = "▶";
        expandBtn.title = "展开详细任务阶段与验收结论";
        idWrap.append(expandBtn);

        const code = document.createElement("code");
        code.style.cssText = "font-size: 11px; padding: 2px 6px; background: rgba(99, 102, 241, 0.1); color: #818cf8; border-radius: 4px; user-select: all;";
        code.textContent = job.id.length > 12 ? job.id.slice(0, 12) + "..." : job.id;
        code.title = `任务唯一标识: ${job.id}`;
        idWrap.append(code);
        tdID.append(idWrap);
        tr.append(tdID);

        // 2. 执行主体 (SRE 或 指定小队)
        const tdExecutor = document.createElement("td");
        tdExecutor.style.padding = "10px 14px";
        const execBadge = document.createElement("span");
        execBadge.className = "ma-badge-pill";
        if (isSquad) {
          const isDiag = job.squad?.workflow_type === "diagnostic";
          const icon = isDiag ? "📋" : "👥";
          execBadge.style.cssText = isDiag ? "font-size: 11px; background: rgba(14, 165, 233, 0.15); color: #38bdf8; font-weight: 500;" : "font-size: 11px; background: rgba(168, 85, 247, 0.15); color: #c084fc; font-weight: 500;";
          execBadge.textContent = `${icon} ${job.squad?.name || (isDiag ? "诊断小队" : "协作小队")}`;
          execBadge.title = `小队 ID: ${job.squad?.id || "-"} · ${isDiag ? "专业日志诊断流程" : "通用协作流程"}`;
        } else {
          execBadge.style.cssText = "font-size: 11px; background: rgba(99, 102, 241, 0.15); color: #818cf8; font-weight: 500;";
          execBadge.textContent = "📋 历史诊断";
          execBadge.title = "历史协同诊断任务";
        }
        tdExecutor.append(execBadge);
        tr.append(tdExecutor);

        // 3. 故障现象 / 任务描述
        const tdTitle = document.createElement("td");
        tdTitle.style.padding = "10px 14px";
        const titleLink = document.createElement("a");
        titleLink.href = "javascript:void(0)";
        titleLink.style.cssText = "font-weight: 600; color: var(--text-primary); text-decoration: none; cursor: pointer; display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; line-height: 1.4;";
        titleLink.textContent = job.title || job.symptom || "无任务描述";
        titleLink.title = `点击直接载入工作台: ${job.title || job.symptom || job.id}`;
        titleLink.onclick = () => {
          if (isSquad) this.openSquadWorkbench(job.id);
          else this.openJobInWorkbench(job.id);
        };
        tdTitle.append(titleLink);
        tr.append(tdTitle);

        // 4. 状态 Badge
        const tdStatus = document.createElement("td");
        tdStatus.style.padding = "10px 14px";
        const statusSpan = document.createElement("span");
        statusSpan.className = "ma-badge-pill";
        statusSpan.style.fontSize = "11px";
        const st = job.status || "todo";
        let bg = "rgba(148, 163, 184, 0.15)";
        let fg = "var(--text-muted)";
        if (st === "in_progress") { bg = "rgba(14, 165, 233, 0.2)"; fg = "#38bdf8"; }
        else if (st === "done") { bg = "rgba(34, 197, 94, 0.2)"; fg = "#4ade80"; }
        else if (st === "failed") { bg = "rgba(239, 68, 68, 0.2)"; fg = "#f87171"; }
        else if (st === "blocked") { bg = "rgba(245, 158, 11, 0.2)"; fg = "#fbbf24"; }
        statusSpan.style.background = bg;
        statusSpan.style.color = fg;
        statusSpan.textContent = (st === "in_progress" ? "🔄 " : (st === "done" ? "✅ " : "")) + (states[st] || st);
        tdStatus.append(statusSpan);
        tr.append(tdStatus);

        // 5. 优先级 (大屏展示，笔记本小屏自动隐藏)
        const tdPri = document.createElement("td");
        tdPri.className = "col-priority-low";
        tdPri.style.padding = "10px 14px";
        const priLabels = ["普通", "较高", "高", "紧急"];
        const priColors = ["var(--text-dim)", "#38bdf8", "#fbbf24", "#f87171"];
        const priVal = job.priority || 0;
        const priSpan = document.createElement("span");
        priSpan.style.cssText = `font-size: 11px; font-weight: 500; color: ${priColors[priVal] || priColors[0]};`;
        priSpan.textContent = priLabels[priVal] || "普通";
        tdPri.append(priSpan);
        tr.append(tdPri);

        // 6. 子任务 / 阶段 (大屏展示，笔记本小屏自动隐藏)
        const tdIssues = document.createElement("td");
        tdIssues.className = "col-priority-low";
        tdIssues.style.padding = "10px 14px";
        const issueCount = job.issue_count !== undefined ? job.issue_count : (job.issues ? job.issues.length : 1);
        tdIssues.textContent = isSquad ? `${job.phase || "阶段协同"}` : `${issueCount} 个子任务`;
        tdIssues.style.fontSize = "12px";
        tdIssues.style.color = "var(--text-muted)";
        tr.append(tdIssues);

        // 7. 异常 / 警示 / 验收 (大屏展示，笔记本小屏自动隐藏)
        const tdProblems = document.createElement("td");
        tdProblems.className = "col-priority-low";
        tdProblems.style.padding = "10px 14px";
        if (isSquad) {
          const accSpan = document.createElement("span");
          accSpan.style.cssText = "font-size: 11px; color: #38bdf8;";
          accSpan.textContent = "📋 验收闭环";
          tdProblems.append(accSpan);
        } else {
          const probCount = job.problem_count || 0;
          const unvCount = job.unverified_count || 0;
          if (probCount > 0 || unvCount > 0) {
            const probBadge = document.createElement("span");
            probBadge.className = "ma-badge-pill";
            probBadge.style.cssText = "font-size: 11px; background: rgba(245, 158, 11, 0.15); color: #fbbf24;";
            probBadge.textContent = `⚠️ 告警 ${probCount}${unvCount ? " / 未验证 " + unvCount : ""}`;
            tdProblems.append(probBadge);
          } else {
            const okSpan = document.createElement("span");
            okSpan.style.cssText = "font-size: 12px; color: #4ade80;";
            okSpan.textContent = "✔️ 正常";
            tdProblems.append(okSpan);
          }
        }
        tr.append(tdProblems);

        // 8. 执行耗时
        const tdDuration = document.createElement("td");
        tdDuration.style.padding = "10px 14px";
        const dur = this.formatTaskDuration(job);
        const durBadge = document.createElement("span");
        durBadge.className = "ma-badge-pill";
        durBadge.style.fontSize = "11px";
        if (dur.isRunning) {
          durBadge.style.background = "rgba(16, 185, 129, 0.15)";
          durBadge.style.color = "#10b981";
          durBadge.style.fontWeight = "500";
        } else if (dur.ms > 0) {
          durBadge.style.background = "rgba(255, 255, 255, 0.06)";
          durBadge.style.color = "var(--text-secondary)";
        } else {
          durBadge.style.background = "transparent";
          durBadge.style.color = "var(--text-muted)";
        }
        durBadge.textContent = dur.text !== "-" ? `⏱️ ${dur.text}` : "-";
        if (dur.ms > 0 && job.created_at) {
          const cTime = new Date(job.created_at).toLocaleString();
          const uTime = job.updated_at ? new Date(job.updated_at).toLocaleString() : "-";
          durBadge.title = dur.isRunning
            ? `任务开始: ${cTime}\n目前运行耗时: ${dur.rawText}`
            : `任务开始: ${cTime}\n完成时间: ${uTime}\n最终执行耗时: ${dur.rawText} (${dur.ms}ms)`;
        }
        tdDuration.append(durBadge);
        tr.append(tdDuration);

        // 9. 创建时间 (大屏展示，笔记本小屏自动隐藏)
        const tdTime = document.createElement("td");
        tdTime.className = "col-priority-low";
        tdTime.style.padding = "10px 14px";
        tdTime.style.fontSize = "12px";
        tdTime.style.color = "var(--text-dim)";
        tdTime.textContent = job.created_at ? new Date(job.created_at).toLocaleString() : "-";
        tr.append(tdTime);

        // 10. 操作按钮
        const tdActions = document.createElement("td");
        tdActions.style.padding = "10px 14px";
        tdActions.style.textAlign = "center";
        const actWrap = document.createElement("div");
        actWrap.style.cssText = "display: flex; gap: 6px; justify-content: center; align-items: center;";

        const btnOpen = document.createElement("button");
        btnOpen.type = "button";
        btnOpen.className = "btn btn-primary btn-xs";
        btnOpen.style.cssText = "padding: 3px 8px; font-size: 11px; display: inline-flex; align-items: center; gap: 3px;";
        btnOpen.textContent = "🔍 载入工作台";
        btnOpen.title = "在 Agent 协同工作台中载入并查看推演细节";
        btnOpen.onclick = () => {
          if (isSquad) this.openSquadWorkbench(job.id);
          else this.openJobInWorkbench(job.id);
        };
        actWrap.append(btnOpen);

        const btnDel = document.createElement("button");
        btnDel.type = "button";
        btnDel.className = "btn btn-danger btn-xs";
        btnDel.style.cssText = "padding: 3px 8px; font-size: 11px; display: inline-flex; align-items: center; gap: 3px;";
        btnDel.textContent = "🗑️ 删除";
        btnDel.title = "彻底删除此记录";
        btnDel.onclick = () => this.deleteMultiAgentJobByID(job.id, job.title || job.symptom || job.id);
        if (this.canManageMultiAgentJob(job)) actWrap.append(btnDel);

        tdActions.append(actWrap);
        tr.append(tdActions);

        tbody.append(tr);
      });
    },

    toggleJobDrawer(jobId) {
      let drawer = document.getElementById(`ma-job-drawer-${jobId}`);
      const icon = document.getElementById(`expand-icon-job-${jobId}`);
      const row = document.getElementById(`ma-job-row-${jobId}`);
      if (!drawer && row) {
        const job = (this.multiAgentJobsList || []).find(j => j.id === jobId) || (this.multiAgentAllJobsList || []).find(j => j.id === jobId);
        if (job) {
          const isSquad = job.kind === "squad";
          const issueCount = job.issue_count !== undefined ? job.issue_count : (job.issues ? job.issues.length : 1);
          const dur = typeof this.formatTaskDuration === "function" ? this.formatTaskDuration(job) : { text: "-", rawText: "-" };
          const escapeHtml = (s) => (typeof this.escape === "function" ? this.escape(s) : (typeof this.escapeHtml === "function" ? this.escapeHtml(s) : String(s || "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")));
          const meta = (typeof this.getArchiveDisplayMeta === "function") ? this.getArchiveDisplayMeta(job.archive_id, job) : { label: job.archive_id, title: job.archive_id };
          drawer = document.createElement("tr");
          drawer.className = "row-detail-drawer";
          drawer.id = `ma-job-drawer-${job.id}`;
          drawer.style.display = "none";
          drawer.innerHTML = `
            <td colspan="6">
              <div class="drawer-content-box">
                <div class="drawer-grid">
                  <div>
                    <h6 style="color: #38bdf8; font-size: 12px; margin: 0 0 6px 0; font-weight: 600;">📋 任务目标与执行详情</h6>
                    <div style="font-size: 12px; color: var(--text-primary); line-height: 1.6; background: rgba(0,0,0,0.25); padding: 8px 12px; border-radius: 4px; border: 1px solid rgba(255,255,255,0.06); word-break: break-all;">
                      ${escapeHtml(job.title || job.symptom || '无详细描述')}
                    </div>
                    <div style="margin-top: 8px; font-size: 11px; color: var(--text-muted); display: flex; gap: 12px; flex-wrap: wrap;">
                      <span>任务唯一ID: <code>${escapeHtml(job.id)}</code></span>
                      <span>创建时间: ${job.created_at ? new Date(job.created_at).toLocaleString() : '-'}</span>
                      ${job.archive_id ? `<span title="${escapeHtml(meta.title)}">关联日志: <code>${escapeHtml(meta.label)}</code></span>` : ''}
                    </div>
                  </div>
                  <div>
                    <h6 style="color: #4ade80; font-size: 12px; margin: 0 0 6px 0; font-weight: 600;">📊 子任务推进与验收状态</h6>
                    <div style="background: rgba(0,0,0,0.25); padding: 8px 12px; border-radius: 4px; border: 1px solid rgba(255,255,255,0.06); font-size: 11.5px; color: var(--text-secondary); line-height: 1.6;">
                      <div>阶段/子任务: <strong>${isSquad ? (job.phase || '阶段协同') : (issueCount + ' 项子任务')}</strong></div>
                      <div>验收闭环与异常: <strong>${isSquad ? '全量协议校验闭环' : ((job.problem_count || 0) + ' 告警 / ' + (job.unverified_count || 0) + ' 未验证')}</strong></div>
                      <div>总计执行耗时: <strong>${dur.rawText || dur.text}</strong></div>
                    </div>
                  </div>
                </div>
              </div>
            </td>
          `;
          if (typeof row.after === "function") {
            row.after(drawer);
          } else if (row.parentNode && typeof row.parentNode.insertBefore === "function") {
            row.parentNode.insertBefore(drawer, row.nextSibling);
          }
        }
      }
      if (!drawer) return;
      const isHidden = drawer.style.display === "none";
      drawer.style.display = isHidden ? "table-row" : "none";
      if (row) row.classList.toggle("expanded", isHidden);
      if (icon) icon.textContent = isHidden ? "▼" : "▶";
    },

    async loadArchiveMultiAgentHistory(archiveID, showNewForm = false) {
      if (!archiveID) archiveID = this.currentDiagnosisArchiveID || this.currentArchiveId;
      this.updateNewDiagnosisArchiveBanner();
      try {
        this.setMultiAgentMessage("正在加载诊断历史与小队任务记录...");
        
        // 并发拉取诊断任务与小队任务
        const promises = [];
        if (archiveID) {
          promises.push(this.multiAgentRequest(`jobs?archive_id=${encodeURIComponent(archiveID)}`).catch(e => {
            console.warn("加载诊断任务失败:", e);
            return [];
          }));
        } else {
          promises.push(Promise.resolve([]));
        }

        const squadPath = archiveID ? `squad-tasks?archive_id=${encodeURIComponent(archiveID)}` : "squad-tasks";
        promises.push(this.multiAgentRequest(squadPath).catch(e => {
          return [];
        }));

        const [diagJobs, squadJobs] = await Promise.all(promises);

        const formattedDiag = (Array.isArray(diagJobs) ? diagJobs : []).map(j => ({
          ...j,
          kind: "diagnosis"
        }));

        const formattedSquad = (Array.isArray(squadJobs) ? squadJobs : []).map(st => ({
          ...st,
          kind: "squad",
          title: st.title || st.symptom || "小队任务",
          symptom: st.title || st.symptom || "小队任务",
          status: st.status || "todo",
          priority: st.priority || 0,
          issue_count: 1
        }));

        // 合并并按任务 ID 去重，按创建时间倒序
        const jobMap = new Map();
        [...formattedDiag, ...formattedSquad].forEach(j => {
          if (j && j.id && !jobMap.has(j.id)) {
            jobMap.set(j.id, j);
          }
        });
        const allJobs = Array.from(jobMap.values()).sort((a, b) => {
          return new Date(b.created_at || 0) - new Date(a.created_at || 0);
        });

        this.multiAgentAllJobsList = allJobs;
        // Layer 2 严格按归档隔离：若指定了 archiveID，则当前列表只允许包含与该归档绑定的任务
        this.multiAgentJobsList = archiveID ? allJobs.filter(j => j.archive_id === archiveID) : allJobs;

        const select = el("ma-job-select");
        const deleteBtn = el("btn-ma-delete-job");
        if (select) {
          select.replaceChildren();
          if (!this.multiAgentJobsList.length) {
            const emptyLabel = archiveID ? "当前日志包暂无任务记录" : "暂无任务记录";
            const opt = text("option", emptyLabel);
            opt.value = "";
            select.append(opt);
          } else {
            this.multiAgentJobsList.forEach(job => {
              const isDiag = job.kind === "squad" && job.squad?.workflow_type === "diagnostic";
              const prefix = isDiag ? "📋 [诊断] " : job.kind === "squad" ? "👥 [小队] " : "📋 [任务] ";
              const opt = text("option", `${prefix}${job.title || job.id} (${job.id})`);
              opt.value = job.id;
              select.append(opt);
            });
          }
        }

        // 渲染历史面板表格
        this.renderMultiAgentHistoryTable();

        if (!this.multiAgentJobsList || this.multiAgentJobsList.length === 0) {
          if (deleteBtn) deleteBtn.disabled = true;
          this.multiAgentJob = null;
          this.multiAgentPreferredView = null;
          this.multiAgentWorkbenchView = "board";
          const modal = el("modal-diagnosis");
          if (modal?.classList?.remove) {
            modal.classList.remove("ma-modal-report-mode");
          }
          this.renderMultiAgentJob();
          const emptyTip = archiveID
            ? "当前日志包暂无 Agent 诊断任务记录。您可以在下方输入故障现象或排查目标，发起多 Agent 协同诊断。"
            : "当前暂无任务记录。请在上方选择小队并输入故障现象或目标，发起小队任务。";
          this.setMultiAgentMessage(emptyTip);
          this.toggleNewDiagnosisForm(true);
          return;
        }

        let targetJobID = "";
        // Layer 3 任务选择算法：仅在当前归档任务池中复用或选取，彻底杜绝跨归档偷取其他日志包任务
        if (this.multiAgentJob && (!archiveID || this.multiAgentJob.archive_id === archiveID) && this.multiAgentJobsList.some(j => j.id === this.multiAgentJob.id)) {
          targetJobID = this.multiAgentJob.id;
        } else {
          const runningJob = this.multiAgentJobsList.find(j => j.status === "in_progress" || j.status === "todo");
          if (runningJob) {
            targetJobID = runningJob.id;
          } else {
            targetJobID = this.multiAgentJobsList[0].id;
          }
        }

        if (select) select.value = targetJobID;
        if (!targetJobID) {
          this.updateMultiAgentJobControls(null);
        }
        if (showNewForm) {
          this.multiAgentPreferredView = "board";
          this.multiAgentWorkbenchView = "board";
          const modal = el("modal-diagnosis");
          if (modal?.classList?.remove) modal.classList.remove("ma-modal-report-mode");
          this.toggleNewDiagnosisForm(true);
        } else {
          this.toggleNewDiagnosisForm(false);
        }
        await this.selectMultiAgentJob(targetJobID);
        this.setMultiAgentMessage("");
      } catch (error) {
        this.setMultiAgentMessage("加载诊断历史失败: " + error.message, true);
      }
    },

    async deleteMultiAgentJobByID(jobID, title) {
      if (!jobID) return;
      const job = this.multiAgentJob?.id === jobID ? this.multiAgentJob : (this.multiAgentAllJobsList || []).find(item => item.id === jobID);
      if (!this.canManageMultiAgentJob(job)) {
        this.showNotification("仅管理员和任务创建者可以删除任务。", "warning");
        return;
      }
      const ok = typeof this.confirmModal === "function"
        ? await this.confirmModal({
            title: "彻底删除协同任务",
            message: `确定要彻底删除该记录【${this.escapeHtml ? this.escapeHtml(title || jobID) : (title || jobID)}】吗？`,
            desc: "删除后数据不可恢复，关联的推理快照与审计日志将被同步移除。",
            type: "danger",
            confirmText: "彻底删除"
          })
        : (typeof confirm === "function" ? confirm(`确定要彻底删除该记录【${title || jobID}】吗？删除后数据不可恢复。`) : true);
      if (!ok) {
        return;
      }
      try {
        await this.multiAgentRequest(`jobs/${encodeURIComponent(jobID)}`, "DELETE");
        if (this.showToast) {
          this.showToast("记录已彻底删除", "success");
        } else {
          alert("记录已彻底删除");
        }
        if (this.multiAgentJob && this.multiAgentJob.id === jobID) {
          this.multiAgentJob = null;
          this.renderMultiAgentJob();
        }
        await this.loadArchiveMultiAgentHistory(this.currentDiagnosisArchiveID || this.currentArchiveId);
      } catch (err) {
        if (this.showToast) {
          this.showToast("删除记录失败: " + err.message, "danger");
        } else {
          alert("删除记录失败: " + err.message);
        }
      }
    },

    async deleteCurrentMultiAgentJob() {
      const job = this.multiAgentJob;
      if (!job || !job.id) return;
      return this.deleteMultiAgentJobByID(job.id, job.symptom || job.title);
    },

    async createMultiAgentDiagnosis() {
      if (!this.validateDiagnosisTimeWindow()) {
        const msg = "日志时间窗口起始时间不能大于结束时间，请调整后再启动诊断";
        if (this.showToast) this.showToast(msg, "danger");
        else alert(msg);
        el("ma-window-start")?.focus();
        return;
      }
      const symptom = (el("wf-ai-symptom-input")?.value || "").trim();
      if (!symptom) {
        if (this.showToast) this.showToast("请输入故障现象描述或任务目标后再启动", "warning");
        else alert("请输入故障现象描述或任务目标后再启动");
        return;
      }
      const dispatchTarget = el("ma-dispatch-target")?.value || "";
      if (!dispatchTarget && !(this.multiAgentConfig?.squads || []).length) {
        const msg = "尚未创建执行小队，请先在 AI 任务中心创建小队";
        if (this.showToast) this.showToast(msg, "warning");
        else alert(msg);
        return;
      }
      const squadId = (dispatchTarget || `squad_${this.multiAgentConfig.squads[0].id}`).replace(/^squad_/, "");
      const squad = (this.multiAgentConfig?.squads || []).find(s => s.id === squadId);
      const isDiag = squad?.workflow_type === "diagnostic";
      const btnStart = el("btn-start-sre-diagnosis");
      const origBtnText = btnStart ? btnStart.textContent : (isDiag ? "🚀 发起诊断任务" : "🚀 派发小队任务");
      const archiveID = this.currentDiagnosisArchiveID || this.currentArchiveId || (this.sreDiagnosisContext && this.sreDiagnosisContext.archiveID) || (this.workflowAIContext && this.workflowAIContext.archiveID) || "";

      if (isDiag && !archiveID) {
        const msg = "专业日志诊断小队必须关联具体的日志归档，以便抓取物理证据通过门禁";
        if (this.showToast) this.showToast(msg, "warning");
        else alert(msg);
        return;
      }

      if (this.multiAgentCreating) return;
      this.multiAgentCreating = true;
      if (btnStart) {
        btnStart.disabled = true;
        btnStart.textContent = "⏳ 派发任务中...";
      }
      try {
        const body = {
          squad_id: squadId,
          archive_id: archiveID,
          window_start: (el("ma-window-start")?.value || "").trim(),
          window_end: (el("ma-window-end")?.value || "").trim(),
          title: symptom.length > 50 ? symptom.slice(0, 50) + "..." : symptom,
          description: symptom,
          priority: Number(el("ma-priority")?.value || 0)
        };
        const extraSel = el("ma-diag-extra-skills");
        const extraSkillIDs = extraSel ? Array.from(extraSel.selectedOptions || []).map(o => o.value).filter(Boolean) : [];
        if (extraSkillIDs.length) body.extra_skill_ids = extraSkillIDs;
        const key = `squad-${Date.now()}-${Math.random().toString(36).slice(2)}`;
        const job = await this.multiAgentRequest("squad-tasks", "POST", body, { headers: { "Idempotency-Key": key } });
        const successMsg = isDiag ? "诊断任务已成功派发至小队，队长正在执行分诊并建立门禁标准" : "任务已成功派发至小队，队长正在规划阶段与验收标准";
        if (this.showToast) this.showToast(successMsg, "success");
        else alert(successMsg);
        this.toggleNewDiagnosisForm(false);
        this.switchWorkbenchSubTab("active");
        await this.openSquadWorkbench(job.id);
        await this.loadArchiveMultiAgentHistory(archiveID);
      } catch (error) {
        if (this.showToast) this.showToast("派发小队任务失败: " + error.message, "danger");
        else alert("派发小队任务失败: " + error.message);
      } finally {
        this.multiAgentCreating = false;
        if (btnStart) {
          btnStart.disabled = false;
          btnStart.textContent = origBtnText;
        }
      }
    },

    async loadMultiAgentJobs() {
      try {
        const jobs = await this.multiAgentRequest("jobs");
        const selected = this.multiAgentJob?.id || "";
        const select = el("ma-job-select"); select.replaceChildren(text("option", "选择诊断任务")); select.firstChild.value = "";
        jobs.forEach(job => { const option = text("option", `${job.title} · ${states[job.status] || job.status}${job.problem_count ? " · 异常 " + job.problem_count + " / 未验证 " + (job.unverified_count || 0) : ""} · ${job.id}`); option.value = job.id; select.append(option); });
        if (jobs.some(job => job.id === selected)) { select.value = selected; await this.selectMultiAgentJob(selected); }
        el("ma-message").textContent = jobs.length ? "切换页签后后台任务继续执行；可从任务列表恢复查看。" : "暂无诊断任务。请从日志包的业务流窗口发起多 Agent 后台诊断。";
      } catch (error) { el("ma-message").textContent = error.message; }
    },

    async selectMultiAgentJob(id, isPoll = false) {
      clearTimeout(this.multiAgentTimer);
      const user = this.currentUser;
      const reqEpoch = (this._maSelectJobEpoch || 0) + 1;
      this._maSelectJobEpoch = reqEpoch;
      const select = el("ma-job-select");
      if (select) select.value = id || "";
      if (!isPoll) {
        this.updateMultiAgentJobControls(null);
      }
      if (!id) {
        this.multiAgentJob = null;
        this.renderMultiAgentJob();
        this.setMultiAgentMessage("");
        return;
      }
      try {
        const job = await this.multiAgentRequest("jobs/" + encodeURIComponent(id));
        if (!job || !Array.isArray(job.issues)) return;
        if (this.currentUser !== user) return;
        if (this._maSelectJobEpoch !== reqEpoch) return;
        const prevJob = this.multiAgentJob;
        if (prevJob?.id === job.id && prevJob.revision > job.revision) return;

        // Layer 4 归档作用域守卫：若当前工作台绑定了特定归档，且目标任务不属于此归档（含无 archive_id 的通用任务），拦截挂载与渲染
        // 独立小队工作台（从 AI 任务中心直达具体任务，currentDiagnosisArchiveID 为空）不受浏览页残留 currentArchiveId 误拦
        const isStandaloneSquad = Boolean(this.squadWorkbench && !this.currentDiagnosisArchiveID);
        const expectedArchiveID = isStandaloneSquad ? "" : (this.currentDiagnosisArchiveID || this.currentArchiveId);
        if (expectedArchiveID && job.archive_id !== expectedArchiveID) {
          console.warn(`[ScopeGuard] 拦截跨归档任务挂载: currentArchive=${expectedArchiveID}, targetJob=${job.id}, jobArchive=${job.archive_id || "(none)"}`);
          this.multiAgentJob = null;
          this.renderMultiAgentJob();
          return;
        }

        if (select) {
          const opts = Array.from(select.options || []);
          if (!opts.some(opt => opt.value === id)) {
            const isSoloJob = typeof this.isSoloJob === "function"
              ? this.isSoloJob(job)
              : Boolean(job.kind === "solo" || job.execution_mode === "direct");
            const prefix = isSoloJob ? "👤 [专家] " : job.kind === "squad" ? "👥 [小队] " : "📋 [任务] ";
            const opt = text("option", `${prefix}${job.title || job.symptom || job.id} (${job.id})`);
            opt.value = id;
            select.append(opt);
          }
          select.value = id;
        }

        if ((isStandaloneSquad || Boolean(this.shareToken)) && !isPoll && typeof this.toggleNewDiagnosisForm === "function") {
          this.toggleNewDiagnosisForm(false);
        }

        this.multiAgentJob = job;
        this.updateMultiAgentJobControls(job);

        if (!isPoll) {
          const finalDeliverable = this.getMultiAgentFinalDeliverable ? this.getMultiAgentFinalDeliverable(job) : null;
          const hasDeliverableReport = Boolean(finalDeliverable && finalDeliverable.result && (finalDeliverable.result.report || finalDeliverable.result.summary));
          if (this.multiAgentPreferredView) {
            this.multiAgentWorkbenchView = this.multiAgentPreferredView;
            this.multiAgentPreferredView = null;
          } else if (job.status === "done" && hasDeliverableReport) {
            this.multiAgentWorkbenchView = "report";
          } else if (!this.multiAgentWorkbenchView) {
            this.multiAgentWorkbenchView = "board";
          }
        }

        const prevIssues = (prevJob && prevJob.issues) || [];
        const currIssues = (job && job.issues) || [];
        const prevRuns = (prevJob && prevJob.runs) || [];
        const currRuns = (job && job.runs) || [];
        const prevProblems = (prevJob && prevJob.problems) || [];
        const currProblems = (job && job.problems) || [];

        const structuralChanged = !prevJob || prevJob.id !== job.id ||
          (prevJob.messages || []).length !== (job.messages || []).length ||
          (prevJob.human_guidance || []).length !== (job.human_guidance || []).length ||
          prevJob.status !== job.status ||
          prevIssues.length !== currIssues.length ||
          prevProblems.length !== currProblems.length ||
          prevRuns.length !== currRuns.length ||
          prevRuns.some((run, idx) => run.status !== currRuns[idx]?.status) ||
          prevIssues.some((issue, idx) => issue.status !== currIssues[idx]?.status || issue.phase !== currIssues[idx]?.phase);

        if (structuralChanged || !el("ma-issues") || !el("ma-issues").childElementCount) {
          this.renderMultiAgentJob();
        } else {
          this.updateMultiAgentLiveProgress();
        }

        // Successfully loaded and rendered job: clear any loading/error message
        this.setMultiAgentMessage("");

        const isRunning = currIssues.length > 0 && currIssues[0].status === "in_progress";
        if (isRunning && this.isMultiAgentCenterVisible()) {
          const hasRunning = currRuns.some(run => run.status === "running");
          const interval = hasRunning ? 1500 : 3000;
          this.multiAgentTimer = setTimeout(() => this.selectMultiAgentJob(id, true), interval);
        }
      } catch (error) {
        this.setMultiAgentMessage("加载诊断任务失败: " + error.message, true);
      }
    },

    getAgentAvatar(agentId, role) {
      const s = (String(agentId) + " " + String(role || "")).toLowerCase();
      if (s.includes("sre") || s.includes("synthesis") || s.includes("leader")) return "👑";
      if (s.includes("storage") || s.includes("disk") || s.includes("osd")) return "💾";
      if (s.includes("os") || s.includes("system") || s.includes("kernel")) return "🐧";
      if (s.includes("network") || s.includes("net") || s.includes("nic")) return "🌐";
      if (s.includes("database") || s.includes("db") || s.includes("sql")) return "🗄️";
      return "🤖";
    },

    updateMultiAgentLiveProgress() {
      const job = this.multiAgentJob;
      if (!job) return;
      this.renderMultiAgentMetricsRibbon(job);

      const issue = job.issues.find(item => item.id === this.multiAgentDetailID);
      if (issue) {
        const isSquadRoot = job.kind === "squad" && issue.kind === "root";
        const runs = isSquadRoot ? (job.runs || []) : (job.runs || []).filter(run => run.issue_id === issue.id);
        let activeRun = null;
        if (this.multiAgentUserSelectedRun && this.multiAgentSelectedRunID) {
          activeRun = runs.find(run => run.id === this.multiAgentSelectedRunID);
        }
        if (!activeRun) {
          activeRun = runs.find(run => run.status === "running") || runs.slice(-1)[0];
        }
        if (!activeRun && (issue.kind === "root" || issue.phase === "triage" || issue.triage_output)) {
          let triageOut = issue.triage_output;
          if (!triageOut) {
            if (job.kind === "squad") {
              triageOut = `\n================================================================================\n[SQUAD WORKFLOW / 小队任务全局总览] ${job.squad?.name || "小队"} (队长: ${job.squad?.leader_agent_id || "leader"})\n[MISSION] ${job.symptom || issue.title}\n--------------------------------------------------------------------------------\n[DISPATCHED PROMPT / 下发提示词与上下文]\n--- [TASK PROMPT / 任务提示词] ---\n【任务总体目标】：\n${job.symptom || issue.title}\n\n【任务详细描述与排查要求】：\n${job.task_description || issue.question || "任务已下发至小队，队长正在规划阶段或协调推进"}\n--------------------------------------------------------------------------------\n[EXECUTOR OUTPUT START]\n【阶段进展】：\n小队任务已受理，等待小队长进行规划拆解与验收标准固化。\n[EXECUTOR OUTPUT END]\n================================================================================\n`;
            } else {
              triageOut = `\n================================================================================\n[SRE TRIAGE / 第一步任务分发编排] SRE 智能总指挥 (Agent: ${issue.agent_id || "sre"})\n[PHASE] 分布式系统多 Agent 故障分诊、领域专家唤醒与因果依赖拓扑编排\n--------------------------------------------------------------------------------\n[DISPATCHED PROMPT / 下发提示词与上下文]\n--- [SYSTEM PROMPT / 角色设定] ---\n你是负责分布式存储集群的顶级 SRE 专家兼诊断总指挥（Incident Commander）。\n你的核心职责是：针对用户上报的故障现象，调用大模型分析识别故障疑点，动态决定需要唤醒编排哪些组件专家进行排查，为每个专家制定清晰精准的排查重点（focus），并编织因果依赖关系（depends_on）。\n\n--- [TASK PROMPT / 任务提示词] ---\n【故障现象】：\n${job.symptom || issue.title}\n--------------------------------------------------------------------------------\n[EXECUTOR OUTPUT START]\n【SRE 智能体初步因果推测与整体排查思路】：\n${issue.memory || issue.question || "已完成初步分诊与任务下发"}\n[EXECUTOR OUTPUT END]\n================================================================================\n`;
            }
          }
          activeRun = {
            id: `run-triage-${job.id}`,
            issue_id: issue.id,
            runtime_id: job.kind === "squad" ? "squad-orchestrator" : "sre-orchestrator",
            status: "completed",
            output: triageOut
          };
        }
        const detail = el("ma-detail");
        if (detail && this.multiAgentInspectorTab === "terminal") {
          const terminalPre = detail.querySelector("pre.ma-agent-terminal");
          const summaryEl = detail.querySelector(".ma-terminal-summary-text");
          if (!activeRun) {
            const isWaiting = issue.status === "todo" || issue.phase === "queued" || issue.phase === "waiting_members";
            if (terminalPre) {
              const waitText = isWaiting ? "⏳ 阶段已下发就绪，等待 Worker 认领并启动执行环境..." : "本次运行无标准控制台输出。";
              if (terminalPre.textContent !== waitText) {
                terminalPre.textContent = waitText;
              }
            }
            if (summaryEl) {
              summaryEl.textContent = isWaiting ? "⏳ 等待执行 · 任务已就绪" : "⚪ 暂无活动运行实例";
            }
          } else {
            const isRunning = activeRun.status === "running";
            const statusIcon = isRunning ? "🟢 正在执行" : (activeRun.status === "failed" ? "🔴 执行失败" : "⚪ 已完成");
            if (summaryEl) {
              const modelTag = (activeRun.resolved_model_name || activeRun.resolved_model_id) ? ` · 🤖 ${activeRun.resolved_model_name || activeRun.resolved_model_id}` : "";
              summaryEl.textContent = `${statusIcon} · ${activeRun.id} · ${activeRun.runtime_id || "本地"}${modelTag}`;
            }
            if (isSquadRoot && activeRun) {
              const bannerText = detail.querySelector(".ma-squad-console-banner div");
              if (bannerText) {
                const curStage = job.issues.find(i => i.id === activeRun.issue_id);
                const curAgent = curStage ? (job.config?.agents?.find(a => a.id === curStage.agent_id)?.name || curStage.agent_id) : "智能体";
                const curRole = curStage ? (curStage.kind === "squad_leader" ? "队长" : "队员") : "阶段";
                const curTitle = curStage?.title || "阶段任务";
                bannerText.innerHTML = `🌐 <strong>小队全局聚合控制台</strong>：根任务为流程总容器。当前正在查看子阶段 <strong>[${curRole} · ${curAgent}] ${this.escape(curTitle)}</strong> 的执行输出。`;
              }
            }
            if (terminalPre) {
              const outputText = activeRun.output ? activeRun.output : (isRunning ? "Agent 正在启动并执行任务，等待第一批输出..." : "本次运行无标准控制台输出。");
              const wasNearBottom = (terminalPre.scrollHeight - terminalPre.scrollTop - terminalPre.clientHeight) <= 40;
              const scrollHint = detail.querySelector(".ma-terminal-scroll-hint");

              if (terminalPre.dataset.rawText !== outputText) {
                terminalPre.dataset.rawText = outputText;
                this.applyTerminalFilter(terminalPre, outputText);
                if (wasNearBottom) {
                  terminalPre.scrollTop = terminalPre.scrollHeight;
                  if (scrollHint) scrollHint.style.display = "none";
                } else if (isRunning && scrollHint) {
                  scrollHint.style.display = "inline-flex";
                }
              }
            }
          }
        }
      }
    },

    renderMultiAgentSquadRibbon(job) {
      const ribbon = el("ma-squad-ribbon");
      const membersContainer = el("ma-squad-members");
      if (!ribbon || !membersContainer) return;
      if (!job || !job.config || !job.config.agents.length || this.multiAgentWorkbenchView === "report" || this.multiAgentWorkbenchView === "console") {
        ribbon.style.display = "none";
        return;
      }
      ribbon.style.display = "flex";
      membersContainer.replaceChildren();

      job.config.agents.forEach(agent => {
        const member = document.createElement("div");
        member.className = "ma-squad-member" + (this.multiAgentFilterAgentID === agent.id ? " active" : "");

        // Check live status
        const agentIssues = job.issues.filter(i => i.agent_id === agent.id);
        const runningIssue = agentIssues.find(i => (job.runs || []).some(r => r.issue_id === i.id && r.status === "running"));
        const activeIssue = runningIssue || agentIssues[agentIssues.length - 1] || null;
        let status = "idle";
        let statusLabel = "空闲";
        if (runningIssue) {
          status = "running";
          statusLabel = "执行中";
        } else if (agentIssues.some(i => i.phase === "waiting_verification" && i.status === "todo")) {
          status = "waiting";
          statusLabel = "待核验";
        } else if (agentIssues.some(i => i.status === "blocked" || i.status === "failed")) {
          status = "blocked";
          statusLabel = "阻塞/失败";
        } else if (agentIssues.length && agentIssues.every(i => ["in_review", "done"].includes(i.status))) {
          status = "done";
          statusLabel = "已完成";
        }

        const issuePreview = activeIssue ? ` · 当前: ${activeIssue.title || activeIssue.id}` : "";
        member.title = `${agent.name || agent.id} (${statusLabel} · ${agentIssues.length} 个任务)${issuePreview} — 点击筛选并定位任务`;
        if (typeof member.setAttribute === "function") {
          member.setAttribute("role", "button");
          member.setAttribute("tabindex", "0");
        }

        const dot = document.createElement("span");
        dot.className = `ma-status-dot ${status}`;

        const avatar = document.createElement("span");
        avatar.className = "ma-squad-avatar";
        avatar.textContent = this.getAgentAvatar(agent.id, agent.name);

        const info = document.createElement("div");
        info.className = "ma-squad-info";
        const name = document.createElement("span");
        name.className = "ma-squad-name";
        name.textContent = agent.name || agent.id;
        const meta = document.createElement("span");
        meta.className = "ma-squad-meta";
        const isNative = agent.executor === "remote";
        meta.textContent = `${isNative ? "⚡ 原生" : "🤖 内置"} · ${agentIssues.length} 任务`;
        info.append(name, meta);

        const countBadge = document.createElement("span");
        countBadge.className = "ma-squad-count";
        countBadge.textContent = String(agentIssues.length);

        member.append(dot, avatar, info, countBadge);
        const handleSelectAgent = () => {
          const nextFilter = (this.multiAgentFilterAgentID === agent.id) ? null : agent.id;
          this.multiAgentFilterAgentID = nextFilter;
          if (nextFilter && activeIssue && !agentIssues.some(i => i.id === this.multiAgentDetailID)) {
            this.multiAgentDetailID = activeIssue.id;
          }
          this.renderMultiAgentJob();
        };
        member.onclick = handleSelectAgent;
        member.onkeydown = (e) => {
          if (e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            handleSelectAgent();
          }
        };
        membersContainer.append(member);
      });
    },

    renderMultiAgentMetricsRibbon(job) {
      const metricsContainer = el("ma-metrics-ribbon");
      if (!metricsContainer || !job || !Array.isArray(job.issues)) return;
      if (this.multiAgentWorkbenchView === "report" || this.multiAgentWorkbenchView === "console") {
        metricsContainer.replaceChildren();
        metricsContainer.style.display = "none";
        return;
      }
      metricsContainer.style.display = "";
      metricsContainer.replaceChildren();

      const components = job.issues.filter(issue => issue.kind === (job.kind === "squad" ? "squad_member" : "component"));
      const submitted = components.filter(issue => !issue.unverified && ["in_review", "done"].includes(issue.status)).length;
      const checks = job.issues.filter(issue => issue.kind === "verification");
      const checksDone = checks.filter(issue => !issue.unverified && ["in_review", "done"].includes(issue.status)).length;
      const gaps = job.issues.filter(issue => issue.unverified && issue.kind !== "root");
      const verifiedEvidence = (job.evidence || []).filter(e => e.verified).length;
      const allCleaned = (job.runs || []).length > 0 && (job.runs || []).every(r => r.cleanup_status === "cleaned");

      const isSquad = job.kind === "squad";
      const isSolo = typeof this.isSoloJob === "function"
        ? this.isSoloJob(job)
        : Boolean(job && (job.kind === "solo" || job.execution_mode === "direct"));

      // 1. Overall Status (小队模式已在顶栏展示，避免在态势条重复占用空间)
      if (!isSquad) {
        const p1 = document.createElement("div");
        const rootIssue = job.issues[0] || { status: job.status || "todo" };
        const rootStatus = rootIssue.status || "todo";
        p1.className = "ma-metric-pill" + (rootStatus === "done" ? " success" : (rootStatus === "in_progress" ? " info" : ""));
        p1.innerHTML = `<span>📊 诊断状态:</span> <strong>${states[rootStatus] || rootStatus}</strong>`;
        metricsContainer.append(p1);
      }

      // 2. Component Progress
      const p2 = document.createElement("div");
      p2.className = "ma-metric-pill" + (submitted === components.length && components.length > 0 ? " success" : "");
      p2.innerHTML = `<span>🧩 ${isSquad ? "成员阶段" : "组件排查"}:</span> <strong>${submitted}/${components.length}</strong>`;
      metricsContainer.append(p2);

      // 3. Peering Cross-Verification
      if (checks.length > 0) {
        const p3 = document.createElement("div");
        p3.className = "ma-metric-pill info";
        p3.innerHTML = `<span>🤝 交叉互证:</span> <strong>${checksDone}/${checks.length}</strong>`;
        metricsContainer.append(p3);
      }

      // 4. Verified Citations
      const p4 = document.createElement("div");
      p4.className = "ma-metric-pill" + (verifiedEvidence > 0 ? " success" : "");
      p4.innerHTML = `<span>🛡️ 权威证据:</span> <strong>${verifiedEvidence}</strong>/${(job.evidence || []).length} 条`;
      if (!isSquad) metricsContainer.append(p4);

      // 5. Host Workspace Sanitation Audit (小队模式收敛至右侧抽屉「调度与审计」页签)
      if (!isSquad && (job.runs || []).length > 0) {
        const p5 = document.createElement("div");
        p5.className = "ma-metric-pill" + (allCleaned ? " success" : " warning");
        p5.innerHTML = `<span>🧹 宿主隔离:</span> <strong>${allCleaned ? "100% 已安全回收" : "运行中 / 清理中"}</strong>`;
        metricsContainer.append(p5);
      }

      // 6. Gaps or Problems
      if (gaps.length > 0 || (job.problems || []).length > 0) {
        const p6 = document.createElement("div");
        p6.className = "ma-metric-pill warning";
        p6.innerHTML = `<span>⚠️ 异常/缺口:</span> <strong>${gaps.length + (job.problems || []).length}</strong>`;
        metricsContainer.append(p6);
      }

      // 7. Dominant Timing Phase Pill
      const tb = job.timing_breakdown;
      if (tb && typeof this.extractTimingSegments === "function") {
        const extracted = this.extractTimingSegments(tb);
        if (extracted.totalMs > 0 && tb.dominant_phase) {
          const domSeg = extracted.segments.find(s => s.key === tb.dominant_phase);
          if (domSeg && domSeg.ms > 0) {
            const p7 = document.createElement("div");
            const isBottleneck = tb.dominant_phase === "retry" || tb.dominant_phase === "queue";
            p7.className = "ma-metric-pill " + (isBottleneck ? "warning" : "info");
            p7.innerHTML = `<span>⏱️ 主耗时:</span> <strong>${domSeg.label} ${this.formatCompactDurationMs(domSeg.ms)} (${domSeg.pct}%)</strong>`;
            const tip = this.buildTimingTooltipText(tb);
            if (tip) p7.title = tip;
            if (isSquad && typeof this.openSquadContextDrawer === "function") {
              p7.style.cursor = "pointer";
              p7.onclick = () => this.openSquadContextDrawer("directives", "ma-drawer-timing-section");
            }
            metricsContainer.append(p7);
          }
        }
      }

      // 8. Finalized Generated Artifacts Pill
      const finalizedArtifacts = (job.artifacts || []).filter(a => a && (a.status === "finalized" || a.status === "verified"));
      if (finalizedArtifacts.length > 0) {
        const p8 = document.createElement("div");
        p8.className = "ma-metric-pill info";
        p8.innerHTML = `<span>📎 生成文件:</span> <strong>${finalizedArtifacts.length} 个</strong>`;
        p8.title = finalizedArtifacts.map(a => `${a.filename}${a.description ? " — " + a.description : ""}`).join("\n");
        if (isSquad && typeof this.openSquadContextDrawer === "function") {
          p8.style.cursor = "pointer";
          p8.onclick = () => this.openSquadContextDrawer("directives", "ma-drawer-artifacts-section");
        } else if (isSolo) {
          p8.style.cursor = "pointer";
          p8.onclick = () => {
            if (typeof this.scrollToSoloArtifacts === "function") {
              this.scrollToSoloArtifacts();
            } else {
              const target = el("ma-wb-solo-artifacts");
              if (target && !target.hidden) {
                if (typeof target.scrollIntoView === "function") target.scrollIntoView({ behavior: "smooth", block: "nearest" });
              }
            }
          };
        }
        metricsContainer.append(p8);
      }
    },

    formatArtifactBytes(bytes) {
      const val = Number(bytes || 0);
      if (!Number.isFinite(val) || val <= 0) return "0 B";
      if (val < 1024) return `${Math.round(val)} B`;
      const kb = val / 1024;
      if (kb < 1024) return `${kb.toFixed(1)} KB`;
      return `${(kb / 1024).toFixed(1)} MB`;
    },

    getArtifactIcon(fileType, filename) {
      const ft = String(fileType || "").toLowerCase();
      if (ft === "script") return "📜";
      if (ft === "chart") return "📊";
      if (ft === "report") return "📄";
      if (ft === "table" || ft === "csv") return "📋";
      if (ft === "json") return "🧾";
      if (ft === "archive") return "📦";
      if (ft === "log") return "🪵";
      const ext = String(filename || "").toLowerCase().split(".").pop();
      if (["py", "sh", "go", "js"].includes(ext)) return "📜";
      if (["png", "jpg", "jpeg", "svg", "pdf"].includes(ext)) return "📊";
      if (["csv", "tsv", "xlsx"].includes(ext)) return "📋";
      if (["zip", "tar", "gz", "tgz"].includes(ext)) return "📦";
      return "📎";
    },

    resolveArtifactDownloadHref(jobID, art) {
      if (!art) return "";
      const baseHref = art.download_url || (jobID && art.id ? `/api/diagnosis/jobs/${encodeURIComponent(jobID)}/artifacts/${encodeURIComponent(art.id)}/download` : "");
      if (art.share_download_url) return art.share_download_url;
      if (this.shareToken && baseHref) {
        const sep = baseHref.includes("?") ? "&" : "?";
        return `${baseHref}${sep}share=${encodeURIComponent(this.shareToken)}`;
      }
      return baseHref;
    },

    resolveArtifactShareLink(jobID, art) {
      const href = this.resolveArtifactDownloadHref(jobID, art);
      if (!href) return "";
      if (/^https?:\/\//i.test(href)) return href;
      const origin = typeof window !== "undefined" && window.location && window.location.origin ? window.location.origin : "";
      return origin ? origin + href : href;
    },

    async downloadTaskArtifact(jobID, art) {
      const shareHref = art?.share_download_url || "";
      const relHref = art?.download_url || (jobID && art?.id ? `/api/diagnosis/jobs/${encodeURIComponent(jobID)}/artifacts/${encodeURIComponent(art.id)}/download` : "");
      const directHref = shareHref || (this.shareToken && relHref ? `${relHref}${relHref.includes("?") ? "&" : "?"}share=${encodeURIComponent(this.shareToken)}` : "");
      if (directHref && typeof document !== "undefined") {
        const a = document.createElement("a");
        a.href = directHref;
        a.download = art?.filename || "artifact";
        a.target = "_blank";
        a.rel = "noopener noreferrer";
        if (typeof a.click === "function") a.click();
        return;
      }
      if (!relHref || typeof this.api !== "function") return;
      try {
        const resp = await this.api(relHref, "GET");
        if (!resp || !resp.ok) {
          throw new Error(`下载失败 (HTTP ${resp?.status || 0})`);
        }
        const blob = await resp.blob();
        const objURL = URL.createObjectURL(blob);
        const a = document.createElement("a");
        a.href = objURL;
        a.download = art?.filename || "artifact";
        if (typeof a.click === "function") a.click();
        setTimeout(() => URL.revokeObjectURL(objURL), 1000);
      } catch (err) {
        if (typeof this.showNotification === "function") {
          this.showNotification("下载文件失败: " + err.message, "danger");
        }
      }
    },

    renderTaskArtifactsCard(container, job, options = {}) {
      if (!container) return false;
      const list = (job?.artifacts || []).filter(a => a && (a.status === "finalized" || a.status === "verified"));
      const isDone = job?.issues?.[0]?.status === "done";
      const canManage = typeof this.canManageMultiAgentJob === "function"
        ? this.canManageMultiAgentJob(job)
        : (typeof this.canManageSquadTask === "function" ? this.canManageSquadTask(job) : true);
      const canShowRerun = Boolean(job?.id && isDone && canManage && typeof this.rerunJobReporter === "function");
      const canShowRerender = Boolean(job?.id && isDone && typeof this.reRenderJobReport === "function");

      if (list.length === 0) {
        if (!canShowRerun) {
          if (typeof container.replaceChildren === "function") container.replaceChildren();
          container.hidden = true;
          return false;
        }
        container.hidden = false;
        const card = document.createElement("div");
        card.className = "ma-artifacts-card";
        const header = document.createElement("div");
        header.className = "ma-artifacts-header";
        header.style.display = "flex";
        header.style.justifyContent = "space-between";
        header.style.alignItems = "center";
        header.style.gap = "8px";
        header.style.flexWrap = "wrap";
        const title = document.createElement("span");
        title.textContent = "📎 正式报告与产物（尚未生成）";
        header.append(title);
        const actionsWrap = document.createElement("div");
        actionsWrap.style.display = "inline-flex";
        actionsWrap.style.gap = "6px";
        actionsWrap.style.alignItems = "center";
        actionsWrap.style.flexWrap = "wrap";
        const rerunBtn = document.createElement("button");
        rerunBtn.type = "button";
        rerunBtn.className = "btn btn-primary btn-xs";
        rerunBtn.textContent = "📝 重新生成报告";
        if (typeof rerunBtn.setAttribute === "function") {
          rerunBtn.setAttribute("title", "调用绑定的报告专家基于既有诊断结论重新生成报告（不会触发重新诊断）");
        }
        rerunBtn.onclick = () => this.rerunJobReporter(job.id, "", rerunBtn);
        actionsWrap.append(rerunBtn);
        if (canShowRerender) {
          const rerenderBtn = document.createElement("button");
          rerenderBtn.type = "button";
          rerenderBtn.className = "btn btn-secondary btn-xs";
          rerenderBtn.textContent = "🔄 重新渲染报告";
          rerenderBtn.onclick = () => this.reRenderJobReport(job.id, "", rerenderBtn);
          actionsWrap.append(rerenderBtn);
        }
        header.append(actionsWrap);
        card.append(header);
        if (typeof container.replaceChildren === "function") container.replaceChildren(card);
        else { container.innerHTML = ""; container.append(card); }
        return true;
      }
      container.hidden = false;
      const card = document.createElement("div");
      card.className = "ma-artifacts-card";

      if (!options.hideHeader) {
        const header = document.createElement("div");
        header.className = "ma-artifacts-header";
        header.style.display = "flex";
        header.style.justifyContent = "space-between";
        header.style.alignItems = "center";
        header.style.gap = "8px";
        header.style.flexWrap = "wrap";
        const title = document.createElement("span");
        title.textContent = `📎 生成文件与产物（共 ${list.length} 个）`;
        header.append(title);
        if (canShowRerun || canShowRerender) {
          const actionsWrap = document.createElement("div");
          actionsWrap.style.display = "inline-flex";
          actionsWrap.style.gap = "6px";
          actionsWrap.style.alignItems = "center";
          actionsWrap.style.flexWrap = "wrap";
          if (canShowRerun) {
            const rerunBtn = document.createElement("button");
            rerunBtn.type = "button";
            rerunBtn.className = "btn btn-primary btn-xs";
            rerunBtn.textContent = "📝 重新生成报告";
            if (typeof rerunBtn.setAttribute === "function") {
              rerunBtn.setAttribute("title", "调用绑定的报告专家基于既有诊断结论重新生成报告（不会触发重新诊断）");
            }
            rerunBtn.onclick = () => this.rerunJobReporter(job.id, "", rerunBtn);
            actionsWrap.append(rerunBtn);
          }
          if (canShowRerender) {
            const rerenderBtn = document.createElement("button");
            rerenderBtn.type = "button";
            rerenderBtn.className = "btn btn-secondary btn-xs";
            rerenderBtn.textContent = "🔄 重新渲染报告";
            rerenderBtn.onclick = () => this.reRenderJobReport(job.id, "", rerenderBtn);
            actionsWrap.append(rerenderBtn);
          }
          header.append(actionsWrap);
        }
        card.append(header);
      }

      const itemsWrap = document.createElement("div");
      itemsWrap.className = "ma-artifacts-list";
      list.forEach(art => {
        const item = document.createElement("div");
        item.className = "ma-artifact-item";

        const main = document.createElement("div");
        main.className = "ma-artifact-main";

        const nameRow = document.createElement("div");
        nameRow.className = "ma-artifact-name-row";
        const nameEl = document.createElement("span");
        nameEl.className = "ma-artifact-name";
        nameEl.textContent = `${this.getArtifactIcon(art.file_type, art.filename)} ${art.filename}`;
        nameRow.append(nameEl);

        if (art.file_type) {
          const typeEl = document.createElement("span");
          typeEl.className = "ma-artifact-type";
          typeEl.textContent = art.file_type;
          nameRow.append(typeEl);
        }
        const sizeEl = document.createElement("span");
        sizeEl.className = "ma-artifact-size";
        sizeEl.textContent = this.formatArtifactBytes(art.size_bytes);
        nameRow.append(sizeEl);
        main.append(nameRow);

        if (art.description) {
          const descEl = document.createElement("div");
          descEl.className = "ma-artifact-desc";
          descEl.textContent = `作用：${art.description}`;
          main.append(descEl);
        }

        const actions = document.createElement("div");
        actions.className = "ma-artifact-actions";

        const dlBtn = document.createElement("button");
        dlBtn.type = "button";
        dlBtn.className = "btn btn-primary btn-xs";
        dlBtn.textContent = "⬇️ 下载";
        dlBtn.title = `下载 ${art.filename}`;
        dlBtn.onclick = () => this.downloadTaskArtifact(job.id, art);
        actions.append(dlBtn);

        if (/\.(html?|HTML?)$/.test(art.filename || "") && typeof this.previewReportArtifactHTML === "function") {
          const prevBtn = document.createElement("button");
          prevBtn.type = "button";
          prevBtn.className = "btn btn-secondary btn-xs";
          prevBtn.textContent = "👁 预览";
          prevBtn.title = `沙箱预览 ${art.filename}`;
          prevBtn.onclick = () => this.previewReportArtifactHTML(job.id, art.id, art.filename);
          actions.append(prevBtn);
        }

        const shareLink = this.resolveArtifactShareLink(job.id, art);
        if (shareLink) {
          const copyBtn = document.createElement("button");
          copyBtn.type = "button";
          copyBtn.className = "btn btn-secondary btn-xs";
          copyBtn.textContent = "🔗 复制链接";
          copyBtn.title = art.share_download_url ? "复制免登录分享下载链接" : "复制文件下载链接";
          copyBtn.onclick = async () => {
            if (typeof this.copyToClipboard === "function") {
              const ok = await this.copyToClipboard(shareLink);
              if (ok && typeof this.showNotification === "function") {
                this.showNotification("下载链接已复制到剪贴板", "success");
              }
            }
          };
          actions.append(copyBtn);
        }

        item.append(main, actions);
        itemsWrap.append(item);
      });

      card.append(itemsWrap);
      if (typeof container.replaceChildren === "function") {
        container.replaceChildren(card);
      } else {
        container.append(card);
      }
      return true;
    },

    formatCompactDurationMs(ms) {
      const val = Number(ms || 0);
      if (!Number.isFinite(val) || val <= 0) return "0ms";
      if (val < 1000) return `${Math.round(val)}ms`;
      if (val < 60000) return `${(val / 1000).toFixed(val < 10000 ? 1 : 0)}秒`;
      const secTotal = Math.floor(val / 1000);
      if (val < 3600000) {
        const m = Math.floor(secTotal / 60);
        const s = secTotal % 60;
        return s > 0 ? `${m}分${s}秒` : `${m}分钟`;
      }
      const h = Math.floor(secTotal / 3600);
      const m = Math.floor((secTotal % 3600) / 60);
      return m > 0 ? `${h}小时${m}分` : `${h}小时`;
    },

    getTimingPhaseMeta(phase) {
      const map = {
        queue: { key: "queue", label: "排队", icon: "⏳", segClass: "ma-tb-seg-queue" },
        prep: { key: "prep", label: "准备", icon: "⚙️", segClass: "ma-tb-seg-prep" },
        inference: { key: "inference", label: "推理", icon: "🧠", segClass: "ma-tb-seg-inference" },
        tool: { key: "tool", label: "工具", icon: "🛠️", segClass: "ma-tb-seg-tool" },
        retry: { key: "retry", label: "重试", icon: "🔁", segClass: "ma-tb-seg-retry" }
      };
      return map[phase] || { key: String(phase || ""), label: String(phase || "未知"), icon: "⏱️", segClass: "ma-tb-seg-inference" };
    },

    extractTimingSegments(tb) {
      if (!tb) return { totalMs: 0, segments: [] };
      const q = Math.max(0, Number(tb.queue_wait_ms || 0));
      const p = Math.max(0, Number(tb.prep_ms || 0));
      const inf = Math.max(0, Number(tb.inference_ms || 0));
      const tool = Math.max(0, Number(tb.tool_ms || 0));
      const ret = Math.max(0, Number(tb.retry_overhead_ms || 0));
      const totalMs = q + p + inf + tool + ret;
      const pctOf = ms => (totalMs > 0 && ms > 0 ? Math.max(1, Math.round((ms / totalMs) * 100)) : 0);

      const adm = Math.max(0, Number(tb.admission_queue_ms || 0));
      const stg = Math.max(0, Number(tb.stage_queue_wait_ms || 0));
      const qSub = (adm > 0 || stg > 0) ? `准入 ${this.formatCompactDurationMs(adm)} / 阶段 ${this.formatCompactDurationMs(stg)}` : "";
      const infCalls = Math.max(0, Number(tb.inference_calls || 0));
      const toolCalls = Math.max(0, Number(tb.tool_calls || 0));
      const failedRuns = Math.max(0, Number(tb.failed_run_count || 0));

      const raw = [
        { phase: "queue", ms: q, sub: qSub },
        { phase: "prep", ms: p, sub: p > 0 ? "技能/MCP/环境/会话" : "" },
        { phase: "inference", ms: inf, sub: infCalls > 0 ? `${infCalls} 次调用` : "" },
        { phase: "tool", ms: tool, sub: toolCalls > 0 ? `${toolCalls} 次调用` : "" },
        { phase: "retry", ms: ret, sub: failedRuns > 0 ? `${failedRuns} 次失败` : "" }
      ];
      return {
        totalMs,
        segments: raw.map(item => {
          const meta = this.getTimingPhaseMeta(item.phase);
          return {
            key: meta.key,
            label: meta.label,
            icon: meta.icon,
            segClass: meta.segClass,
            ms: item.ms,
            pct: pctOf(item.ms),
            sub: item.sub
          };
        })
      };
    },

    buildTimingTooltipText(tb) {
      const { totalMs, segments } = this.extractTimingSegments(tb);
      if (totalMs <= 0) return "";
      const lines = [`端到端五段耗时拆解（合计 ${this.formatCompactDurationMs(totalMs)}）`];
      segments.forEach(seg => {
        const subText = seg.sub ? ` · ${seg.sub}` : "";
        lines.push(`${seg.icon} ${seg.label}: ${this.formatCompactDurationMs(seg.ms)} (${seg.pct}%)${subText}`);
      });
      if (tb.run_count > 0) {
        lines.push(`运行轮次: ${tb.run_count} 次${tb.failed_run_count > 0 ? `（失败 ${tb.failed_run_count} 次）` : ""}`);
      }
      if (tb.dominant_phase) {
        const dom = this.getTimingPhaseMeta(tb.dominant_phase);
        lines.push(`主导耗时阶段: ${dom.icon} ${dom.label}`);
      }
      return lines.join("\n");
    },

    buildTimingMiniBar(tb) {
      const { totalMs, segments } = this.extractTimingSegments(tb);
      if (totalMs <= 0) return null;
      const wrap = document.createElement("div");
      wrap.className = "ma-timing-mini";
      const tip = this.buildTimingTooltipText(tb);
      if (tip) wrap.title = tip;

      const bar = document.createElement("div");
      bar.className = "ma-timing-mini-bar";
      segments.forEach(seg => {
        if (seg.ms <= 0) return;
        const part = document.createElement("span");
        part.className = `ma-timing-seg ${seg.segClass}`;
        part.style.width = `${((seg.ms / totalMs) * 100).toFixed(2)}%`;
        bar.append(part);
      });
      wrap.append(bar);

      const domKey = tb.dominant_phase || segments.reduce((best, cur) => (cur.ms > (best?.ms || 0) ? cur : best), null)?.key;
      const domSeg = segments.find(s => s.key === domKey);
      if (domSeg && domSeg.ms > 0) {
        const lbl = document.createElement("span");
        lbl.className = "ma-timing-mini-label";
        lbl.textContent = `${domSeg.icon} ${domSeg.label} ${domSeg.pct}%`;
        wrap.append(lbl);
      }
      return wrap;
    },

    renderTimingBreakdownCard(container, tb, options = {}) {
      if (!container) return false;
      const { totalMs, segments } = this.extractTimingSegments(tb);
      if (totalMs <= 0) {
        if (typeof container.replaceChildren === "function") container.replaceChildren();
        container.hidden = true;
        return false;
      }
      container.hidden = false;
      const card = document.createElement("div");
      card.className = "ma-timing-card";
      const tip = this.buildTimingTooltipText(tb);
      if (tip) card.title = tip;

      const header = document.createElement("div");
      header.className = "ma-timing-card-header";
      const titleEl = document.createElement("span");
      titleEl.className = "ma-timing-card-title";
      titleEl.textContent = options.title || `⏱️ 端到端耗时拆解 · 累计 ${this.formatCompactDurationMs(totalMs)}`;
      header.append(titleEl);

      const meta = document.createElement("div");
      meta.className = "ma-timing-card-meta";
      if (tb.dominant_phase) {
        const domMeta = this.getTimingPhaseMeta(tb.dominant_phase);
        const domSeg = segments.find(s => s.key === tb.dominant_phase);
        const badge = document.createElement("span");
        const isWarn = tb.dominant_phase === "queue" || tb.dominant_phase === "retry";
        badge.className = `ma-timing-dominant-badge ${isWarn ? "is-warn" : "is-info"}`;
        badge.textContent = `${domMeta.icon} 主耗时: ${domMeta.label}${domSeg ? ` ${domSeg.pct}%` : ""}`;
        meta.append(badge);
      }
      const statParts = [];
      if (tb.run_count > 0) statParts.push(`${tb.run_count} 轮`);
      if (tb.failed_run_count > 0) statParts.push(`${tb.failed_run_count} 失败`);
      if (tb.inference_calls > 0) statParts.push(`${tb.inference_calls} 次推理`);
      if (tb.tool_calls > 0) statParts.push(`${tb.tool_calls} 次工具`);
      if (tb.timing_missing_runs > 0) statParts.push(`⚠ ${tb.timing_missing_runs} 轮未上报耗时`);
      if (statParts.length > 0) {
        const statSpan = document.createElement("span");
        statSpan.textContent = statParts.join(" · ");
        if (tb.timing_missing_runs > 0) {
          statSpan.title = `有 ${tb.timing_missing_runs} 个 run 未上报 timing（常见于旧版 agent-cli），inference_calls 仅汇总已上报 run，可能小于全局 inference_budget.calls。`;
        }
        meta.append(statSpan);
      }
      header.append(meta);

      const bar = document.createElement("div");
      bar.className = "ma-timing-bar";
      segments.forEach(seg => {
        if (seg.ms <= 0) return;
        const part = document.createElement("div");
        part.className = `ma-timing-seg ${seg.segClass}`;
        part.style.width = `${((seg.ms / totalMs) * 100).toFixed(2)}%`;
        part.title = `${seg.icon} ${seg.label}: ${this.formatCompactDurationMs(seg.ms)} (${seg.pct}%)`;
        bar.append(part);
      });

      const legend = document.createElement("div");
      legend.className = "ma-timing-legend";
      segments.forEach(seg => {
        const chip = document.createElement("div");
        chip.className = `ma-timing-chip${tb.dominant_phase === seg.key ? " is-dominant" : ""}`;

        const head = document.createElement("div");
        head.className = "ma-timing-chip-head";
        const dot = document.createElement("span");
        dot.className = `ma-timing-dot ${seg.segClass}`;
        const label = document.createElement("span");
        label.textContent = `${seg.icon} ${seg.label}`;
        head.append(dot, label);

        const val = document.createElement("div");
        val.className = "ma-timing-chip-val";
        val.textContent = seg.ms > 0 ? `${this.formatCompactDurationMs(seg.ms)} (${seg.pct}%)` : "0ms";

        chip.append(head, val);
        if (seg.sub) {
          const sub = document.createElement("div");
          sub.className = "ma-timing-chip-sub";
          sub.textContent = seg.sub;
          chip.append(sub);
        }
        legend.append(chip);
      });

      card.append(header, bar, legend);
      if (typeof container.replaceChildren === "function") {
        container.replaceChildren(card);
      } else {
        container.append(card);
      }
      return true;
    },

    buildRunTimingStrip(run) {
      if (!run) return null;
      const t = run.timing || null;
      const queueMs = Math.max(0, Number(run.queue_wait_ms || 0), Number(t?.queue_wait_ms || 0));
      const prepMs = Math.max(0, Number(t?.prep_ms || 0));
      const infMs = Math.max(0, Number(t?.inference_ms || 0));
      const ttftMs = Math.max(0, Number(t?.first_chunk_ms || 0));
      const infCalls = Math.max(0, Number(t?.inference_calls || 0));
      const toolMs = Math.max(0, Number(t?.tool_ms || 0));
      const toolCalls = Math.max(0, Number(t?.tool_calls || 0));
      const retryMs = Math.max(0, Number(t?.retry_overhead_ms || 0));
      const outputLen = typeof run.output === "string" ? run.output.length : 0;

      const phaseTotal = queueMs + prepMs + infMs + toolMs + retryMs;
      const hasAny = phaseTotal > 0 || ttftMs > 0 || infCalls > 0 || toolCalls > 0 || outputLen > 0;
      if (!hasAny) return null;

      const strip = document.createElement("div");
      strip.className = "ma-run-timing-strip";

      if (phaseTotal > 0) {
        const bar = document.createElement("div");
        bar.className = "ma-run-timing-bar";
        [
          { cls: "ma-tb-seg-queue", ms: queueMs, label: "排队" },
          { cls: "ma-tb-seg-prep", ms: prepMs, label: "准备" },
          { cls: "ma-tb-seg-inference", ms: infMs, label: "推理" },
          { cls: "ma-tb-seg-tool", ms: toolMs, label: "工具" },
          { cls: "ma-tb-seg-retry", ms: retryMs, label: "重试" }
        ].forEach(seg => {
          if (seg.ms <= 0) return;
          const part = document.createElement("span");
          part.className = `ma-timing-seg ${seg.cls}`;
          part.style.width = `${((seg.ms / phaseTotal) * 100).toFixed(2)}%`;
          part.title = `${seg.label}: ${this.formatCompactDurationMs(seg.ms)}`;
          bar.append(part);
        });
        strip.append(bar);
      }

      const addPill = (textVal, extraClass = "", titleVal = "") => {
        const pill = document.createElement("span");
        pill.className = extraClass ? `ma-run-timing-pill ${extraClass}` : "ma-run-timing-pill";
        pill.textContent = textVal;
        if (titleVal) pill.title = titleVal;
        strip.append(pill);
      };

      if (queueMs > 0) {
        addPill(`⏳ 排队 ${this.formatCompactDurationMs(queueMs)}`);
      }
      if (prepMs > 0) {
        const prepParts = [];
        if (t?.skill_ms > 0) prepParts.push(`Skill ${this.formatCompactDurationMs(t.skill_ms)}`);
        if (t?.mcp_ms > 0) prepParts.push(`MCP ${this.formatCompactDurationMs(t.mcp_ms)}`);
        if (t?.env_check_ms > 0) prepParts.push(`环境 ${this.formatCompactDurationMs(t.env_check_ms)}`);
        if (t?.materialize_ms > 0) prepParts.push(`物化 ${this.formatCompactDurationMs(t.materialize_ms)}`);
        if (t?.session_ms > 0) prepParts.push(`会话 ${this.formatCompactDurationMs(t.session_ms)}`);
        addPill(`⚙️ 准备 ${this.formatCompactDurationMs(prepMs)}`, "", prepParts.length ? `准备明细: ${prepParts.join(" · ")}` : "");
      }
      if (infMs > 0 || infCalls > 0) {
        addPill(`🧠 推理 ${this.formatCompactDurationMs(infMs)}${infCalls > 0 ? ` (×${infCalls})` : ""}`);
      }
      if (ttftMs > 0) {
        addPill(`⚡ TTFT ${this.formatCompactDurationMs(ttftMs)}`, "", "首字返回延迟 (Time to First Token)");
      }
      if (toolMs > 0 || toolCalls > 0) {
        addPill(`🛠️ 工具 ${this.formatCompactDurationMs(toolMs)}${toolCalls > 0 ? ` (×${toolCalls})` : ""}`);
      }
      if (retryMs > 0) {
        addPill(`🔁 重试 ${this.formatCompactDurationMs(retryMs)}`, "is-retry", "重试等待与会话重置开销");
      }
      if (outputLen > 0) {
        const kb = (outputLen / 1024).toFixed(1);
        const nearCap = outputLen >= 1740 * 1024;
        addPill(`📜 日志 ${kb} KB / 2 MB`, nearCap ? "is-warn" : "", nearCap ? "运行日志接近 2 MiB 外置留存上限，超出部分将保留最新内容" : "外置运行日志留存上限 2 MiB");
      }

      return strip;
    },

    renderMultiAgentLogData(job) {
      const panel = el("ma-log-data-process");
      const container = el("ma-log-data-records");
      const analyses = job?.log_analyses || [];
      const manifests = Object.values(job?.materializations || {});
      panel.hidden = !analyses.length && !manifests.length;
      const key = JSON.stringify([job?.id, analyses, manifests]);
      if (container.dataset.renderKey === key) return;
      const opened = new Set(Array.from(container.children).filter(node => node.open).map(node => node.dataset.recordId));
      container.replaceChildren();
      container.dataset.renderKey = key;
      for (const entry of manifests) {
        const manifest = entry.manifest || {};
        const row = document.createElement("p");
        row.textContent = `输入：${manifest.source_relative_path} · ${manifest.content_size} bytes · ${manifest.selection?.kind || "full"} · 状态 ${entry.status} · ${manifest.complete ? "完整文件" : "仅选定切片"} · 版本 ${manifest.source_version} · SHA256 ${manifest.content_sha256}`;
        container.append(row);
      }
      for (const analysis of analyses) {
        const result = analysis.result || {};
        const detail = document.createElement("details");
        detail.className = "ma-design-step";
        detail.dataset.recordId = analysis.id;
        detail.open = opened.has(analysis.id);
        const summary = document.createElement("summary");
        summary.textContent = `${analysis.file} · ${analysis.execution === "platform" ? "平台独立计算" : "本地客户端计算报告"} · ${result.scan_complete ? "扫描完成" : "扫描未完成"} · 匹配 ${result.match_count}（${result.match_count_exact ? "精确" : "非精确"}）· ${result.cache_hit ? "复用计算缓存" : "本轮新计算"}`;
        const coverage = document.createElement("p");
        coverage.textContent = `扫描 ${result.bytes_scanned}/${result.total_bytes} bytes，${result.lines_scanned} 行；未解析 ${result.unparsed_records} 行，无时间戳排除 ${result.excluded_no_timestamp} 行。预览${result.preview_truncated ? "已截断" : "未截断"}；完整匹配集${result.result_set_complete ? "完整" : "不完整"}。耗时 ${result.duration_ms} ms。`;
        const pre = document.createElement("pre");
        pre.textContent = JSON.stringify({ analysis_id: analysis.id, source_version: analysis.source_version, parameters: result.options, clusters: result.clusters, preview: result.preview, errors: result.errors }, null, 2);
        const download = document.createElement("button");
        download.className = "btn btn-secondary btn-sm";
        download.textContent = analysis.dataset_available ? "📥 下载完整匹配 JSONL" : "匹配集尚未上传";
        download.disabled = !analysis.dataset_available;
        download.onclick = () => this.downloadMultiAgentMatches(job.id, analysis.id);
        detail.append(summary, coverage, download, pre);
        container.append(detail);
      }
    },

    renderMultiAgentFinalDiagnosis(job) {
      const panel = el("ma-final-diagnosis-panel");
      const body = el("ma-final-diagnosis-body");
      const badge = el("ma-final-verdict-badge");
      if (!panel || !body) return;

      if (!job || !job.issues || !job.issues.length) {
        panel.style.display = "none";
        body.replaceChildren();
        const repArt = el("ma-wb-report-artifacts");
        if (repArt && typeof this.renderTaskArtifactsCard === "function") this.renderTaskArtifactsCard(repArt, null);
        return;
      }

      // 寻找最终结论承载 Issue（通过统一定位器 getMultiAgentFinalDeliverable 获取）
      const finalDeliverable = this.getMultiAgentFinalDeliverable ? this.getMultiAgentFinalDeliverable(job) : null;
      let finalIssue = finalDeliverable;
      if (!finalIssue) {
        finalIssue = job.issues.find(i => i.kind === "synthesis" && i.result && (i.result.report || i.result.summary || i.result.verdict));
      }
      if (!finalIssue && job.kind === "squad") {
        const leaders = job.issues.filter(i => (i.kind === "squad_leader" || i.phase === "coordination") && i.result && (i.result.report || i.result.summary));
        finalIssue = leaders.slice(-1)[0];
      }
      if (!finalIssue) {
        const withResults = job.issues.filter(i => i.result && (i.result.report || i.result.summary));
        finalIssue = withResults.slice(-1)[0];
      }

      const isSolo = typeof this.isSoloJob === "function"
        ? this.isSoloJob(job)
        : Boolean(job && (job.kind === "solo" || job.execution_mode === "direct"));
      if (isSolo) {
        panel.style.display = "none";
        body.replaceChildren();
        const repArt = el("ma-wb-report-artifacts");
        if (repArt && typeof this.renderTaskArtifactsCard === "function") this.renderTaskArtifactsCard(repArt, null);
        const completedBanner = el("ma-squad-completed-banner");
        if (completedBanner) completedBanner.hidden = true;
        return;
      }
      const isJobDone = job.status === "done" || (job.issues && job.issues[0]?.status === "done");
      const isCompleted = isJobDone || (job.kind !== "squad" && finalIssue && (finalIssue.status === "done" || finalIssue.kind === "synthesis" || finalIssue.isSyntheticRoot));

      const reportTitleEl = typeof panel.querySelector === "function" ? panel.querySelector(".card-header h4.card-title") : null;
      if (reportTitleEl) {
        reportTitleEl.textContent = isSolo
          ? "专家交付报告 (Expert Deliverable)"
          : "最终诊断结论与交付报告 (Final Diagnosis & Deliverable Report)";
      }
      const locateFinalBtn = el("btn-locate-final-issue");
      if (locateFinalBtn) {
        locateFinalBtn.style.display = isSolo ? "none" : "";
      }

      const btnToggleReport = el("btn-toggle-report-mode");
      if (btnToggleReport) {
        if (isSolo) {
          btnToggleReport.textContent = this.multiAgentWorkbenchView === "report" ? "💬 返回多轮对话" : "📑 交付报告";
        } else {
          btnToggleReport.textContent = this.multiAgentWorkbenchView === "report" ? "🧭 切换至看板" : "📑 全屏报告";
        }
      }

      if (!finalIssue || !finalIssue.result || !isCompleted) {
        const repArt = el("ma-wb-report-artifacts");
        if (repArt && typeof this.renderTaskArtifactsCard === "function") this.renderTaskArtifactsCard(repArt, null);
        const completedBanner = el("ma-squad-completed-banner");
        if (completedBanner) completedBanner.hidden = true;
        if (this.multiAgentWorkbenchView === "report") {
          panel.style.display = "block";
          panel.classList.add("ma-final-report-immersive");
          body.innerHTML = isSolo
            ? `
              <div style="text-align: center; padding: 48px 20px;">
                <div style="font-size: 36px; margin-bottom: 12px;">⏳</div>
                <h4 style="margin: 0 0 8px 0; font-size: 15px; color: var(--text-primary); font-weight: 600;">独立专家正在执行任务中</h4>
                <p style="color: var(--text-muted); font-size: 13px; max-width: 500px; margin: 0 auto 16px; line-height: 1.6;">指定专家正在处理当前任务，完成后将直接呈现最终交付报告。您可以切换到执行过程实时查看终端输出。</p>
                <div style="display: flex; gap: 10px; justify-content: center; align-items: center;">
                  <button type="button" class="btn btn-primary btn-sm" onclick="app.switchMultiAgentWorkbenchView('console')">🖥️ 查看执行过程与终端</button>
                </div>
              </div>
            `
            : `
              <div style="text-align: center; padding: 48px 20px;">
                <div style="font-size: 36px; margin-bottom: 12px;">⏳</div>
                <h4 style="margin: 0 0 8px 0; font-size: 15px; color: var(--text-primary); font-weight: 600;">诊断任务正在协同推演中</h4>
                <p style="color: var(--text-muted); font-size: 13px; max-width: 500px; margin: 0 auto 16px; line-height: 1.6;">当前专家小队正在进行方案规划、任务分派或现场排查，最终交付报告将在队长完成综合验收后呈现。您可以切换到看板或控制台实时查看最新进展。</p>
                <div style="display: flex; gap: 10px; justify-content: center; align-items: center;">
                  <button type="button" class="btn btn-primary btn-sm" onclick="app.switchMultiAgentWorkbenchView('board')">🧭 查看协同看板</button>
                  <button type="button" class="btn btn-secondary btn-sm" onclick="app.switchMultiAgentWorkbenchView('console')">🖥️ 查看执行控制台</button>
                </div>
              </div>
            `;
          return;
        }
        panel.style.display = "none";
        body.replaceChildren();
        return;
      }

      this.currentFinalDiagnosisIssueID = finalIssue.id;
      const res = finalIssue.result;
      panel.style.display = "block";
      body.replaceChildren();
      const repArt = el("ma-wb-report-artifacts");
      if (repArt && typeof this.renderTaskArtifactsCard === "function") {
        this.renderTaskArtifactsCard(repArt, job);
      }

      // 1. 顶部裁定 Badge 样式与文案（同时同步至工作台单行完成横幅）
      let verdictLabel = "⚪ 已完成交付";
      let verdictBg = "rgba(16, 185, 129, 0.15)";
      let verdictColor = "#059669";
      const v = (res.verdict || "").toLowerCase();
      if (isSolo) {
        verdictLabel = "✅ 独立交付完成";
        verdictBg = "rgba(14, 165, 233, 0.15)";
        verdictColor = "#0284c7";
      } else if (v === "root_cause_found" || v === "supported") {
        verdictLabel = "🎯 核心根因已确证";
        verdictBg = "rgba(16, 185, 129, 0.2)";
        verdictColor = "#047857";
      } else if (v === "refuted") {
        verdictLabel = "❌ 根因假说已排除";
        verdictBg = "rgba(239, 68, 68, 0.15)";
        verdictColor = "#dc2626";
      } else if (v === "partial") {
        verdictLabel = "⚠️ 部分因果关联成立";
        verdictBg = "rgba(245, 158, 11, 0.15)";
        verdictColor = "#d97706";
      } else if (v === "insufficient") {
        verdictLabel = "❓ 证据不足需补充日志";
        verdictBg = "rgba(100, 116, 139, 0.15)";
        verdictColor = "#475569";
      } else if (job.kind === "squad") {
        verdictLabel = "✅ 小队验收交付完成";
        verdictBg = "rgba(14, 165, 233, 0.15)";
        verdictColor = "#0284c7";
      }
      if (badge) {
        badge.textContent = verdictLabel;
        badge.style.background = verdictBg;
        badge.style.color = verdictColor;
        badge.style.fontWeight = "600";
      }
      const completedVerdict = el("ma-squad-completed-verdict");
      const completedSummary = el("ma-squad-completed-summary");
      if (completedVerdict) {
        completedVerdict.textContent = verdictLabel;
        completedVerdict.style.background = verdictBg;
        completedVerdict.style.color = verdictColor;
      }
      if (completedSummary) {
        completedSummary.textContent = res.summary || "诊断交付报告已生成，点击右侧查阅完整报告。";
      }

      // 2. 核心结论与根因组件高亮横幅
      const summaryBox = document.createElement("div");
      summaryBox.className = "ma-final-summary-callout";
      summaryBox.style.cssText = "padding: 10px 14px; background: rgba(14, 165, 233, 0.05); border-left: 4px solid #0ea5e9; border-radius: 4px; margin-bottom: 12px;";

      const agent = job.config?.agents?.find(a => a.id === finalIssue.agent_id);
      const agentName = agent?.name || finalIssue.agent_id || "诊断专家";
      const rootComp = res.root_cause_component ? `<span style="display: inline-flex; align-items: center; gap: 4px; background: rgba(239, 68, 68, 0.12); color: #dc2626; padding: 2px 8px; border-radius: 4px; font-weight: 600; font-size: 11.5px; margin-left: 8px;">🎯 根因组件: ${this.escape(res.root_cause_component)}</span>` : "";

      summaryBox.innerHTML = `
        <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 6px; flex-wrap: wrap; gap: 6px;">
          <div style="font-size: 12px; color: var(--text-muted); font-weight: 500;">
            责任阶段: <strong>${this.escape(finalIssue.title)}</strong> · 报告撰写: <strong>${this.escape(agentName)}</strong>
            ${rootComp}
          </div>
          <span style="font-size: 11px; color: var(--text-dim);">完成时间: ${finalIssue.completed_at ? new Date(finalIssue.completed_at).toLocaleString() : new Date().toLocaleString()}</span>
        </div>
        <div style="font-size: 13.5px; font-weight: 600; color: var(--text-primary); line-height: 1.5;">${this.escape(res.summary || "诊断已顺利完成，详见下方完整报告。")}</div>
      `;
      body.append(summaryBox);

      // 3. 完整交付报告 (Markdown Content) - 消除固定高度硬编码，流式自适应展开
      const reportText = res.report || res.summary || "";
      if (reportText) {
        const reportWrap = document.createElement("div");
        reportWrap.className = "ma-final-report-markdown";
        reportWrap.style.cssText = "line-height: 1.7; color: var(--text-primary); border-top: 1px solid var(--border-color); padding-top: 14px; margin-bottom: 16px; word-break: break-word;";
        reportWrap.innerHTML = typeof this.formatMarkdown === "function" ? this.formatMarkdown(reportText) : `<pre style="white-space: pre-wrap; margin: 0;">${this.escape(reportText)}</pre>`;
        body.append(reportWrap);
      }

      // 4. 建议处置动作 (Suggested Actions)
      if (Array.isArray(res.suggested_actions) && res.suggested_actions.length > 0) {
        const actionsCard = document.createElement("div");
        actionsCard.className = "ma-report-actions-card";
        actionsCard.style.cssText = "margin-bottom: 12px; padding: 10px 14px; background: rgba(16, 185, 129, 0.05); border: 1px solid rgba(16, 185, 129, 0.25); border-radius: 6px;";
        actionsCard.innerHTML = `<h5 style="margin: 0 0 8px 0; font-size: 12.5px; font-weight: 600; color: #059669; display: flex; align-items: center; gap: 6px;"><span>🛠️ 专家建议排障动作 (Suggested Actions):</span></h5>`;
        const list = document.createElement("div");
        list.style.cssText = "display: flex; flex-direction: column; gap: 8px;";
        res.suggested_actions.forEach((act, idx) => {
          const row = document.createElement("div");
          row.style.cssText = "font-size: 12px; line-height: 1.5; color: var(--text-primary);";
          const riskColor = act.risk_level === "high" ? "#dc2626" : act.risk_level === "medium" ? "#d97706" : "#059669";
          const riskLabel = act.risk_level ? `<span style="font-size: 10px; padding: 1px 5px; border-radius: 3px; background: ${riskColor}15; color: ${riskColor}; font-weight: 600; margin-left: 6px;">[${this.escape(act.risk_level)}]</span>` : "";
          const cmdBlock = act.command ? `<pre style="margin: 4px 0 0 0; padding: 6px 10px; background: rgba(0, 0, 0, 0.2); border: 1px solid var(--border-color); border-radius: 4px; font-size: 11.5px; white-space: pre-wrap; font-family: monospace; overflow-x: auto; max-width: 100%;">${this.escape(act.command)}</pre>` : "";
          row.innerHTML = `<strong style="color: #059669;">${idx + 1}.</strong> <strong>${this.escape(act.title || "")}</strong>${riskLabel} ${this.escape(act.description || "")}${cmdBlock}`;
          list.append(row);
        });
        actionsCard.append(list);
        body.append(actionsCard);
      }

      // 5. 小队验收标准核对结果 (Acceptance Checks) - 折叠附录模式
      if (Array.isArray(res.acceptance_checks) && res.acceptance_checks.length > 0) {
        const passedCount = res.acceptance_checks.filter(c => c.status === "passed").length;
        const totalCount = res.acceptance_checks.length;
        const checksCard = document.createElement("details");
        checksCard.className = "ma-report-checks-card";
        checksCard.style.cssText = "margin-top: 8px; margin-bottom: 4px; padding: 10px 14px; background: rgba(99, 102, 241, 0.05); border: 1px solid rgba(99, 102, 241, 0.2); border-radius: 6px;";
        checksCard.innerHTML = `
          <summary style="font-size: 12.5px; font-weight: 600; color: #6366f1; cursor: pointer; user-select: none;">
            📋 查看验收准则核验记录 (${passedCount}/${totalCount} 项通过)
          </summary>
        `;
        const checkList = document.createElement("div");
        checkList.style.cssText = "display: flex; flex-direction: column; gap: 6px; margin-top: 10px; padding-top: 8px; border-top: 1px dashed rgba(99, 102, 241, 0.2);";
        res.acceptance_checks.forEach(chk => {
          const chkRow = document.createElement("div");
          chkRow.style.cssText = "font-size: 12px; display: flex; align-items: flex-start; gap: 8px;";
          const passed = chk.status === "passed";
          const tag = passed ? `<span style="color:#059669; font-weight:600;">[通过]</span>` : `<span style="color:#dc2626; font-weight:600;">[未通过]</span>`;
          chkRow.innerHTML = `${tag} <strong>${this.escape(chk.criterion_id)}</strong>: ${this.escape(chk.reason || "")}`;
          checkList.append(chkRow);
        });
        checksCard.append(checkList);
        body.append(checksCard);
      }

      // 6. 权威证据清单 (Cited Evidence)
      if (Array.isArray(job.evidence) && job.evidence.length > 0) {
        const evDetails = document.createElement("details");
        evDetails.className = "ma-report-evidence-card";
        evDetails.style.cssText = "margin-top: 8px; margin-bottom: 4px; padding: 10px 14px; background: rgba(14, 165, 233, 0.05); border: 1px solid rgba(14, 165, 233, 0.2); border-radius: 6px;";
        evDetails.innerHTML = `
          <summary style="font-size: 12.5px; font-weight: 600; color: #0284c7; cursor: pointer; user-select: none;">
            🔍 查看关联权威日志证据 (${job.evidence.length} 条物理证据已固化)
          </summary>
        `;
        const evList = document.createElement("div");
        evList.style.cssText = "display: flex; flex-wrap: wrap; gap: 8px; margin-top: 10px; padding-top: 8px; border-top: 1px dashed rgba(14, 165, 233, 0.2);";
        job.evidence.forEach(ev => {
          const pill = document.createElement("button");
          pill.type = "button";
          pill.className = "btn btn-secondary btn-xs";
          pill.style.cssText = "padding: 3px 8px; font-size: 11px; display: inline-flex; align-items: center; gap: 4px; border-color: rgba(14, 165, 233, 0.4);";
          pill.innerHTML = `<span>🔍</span> <span>${this.escape(ev.id)}</span> <span style="color: var(--text-dim); font-size: 10px;">(${this.escape(ev.file || "")})</span>`;
          pill.onclick = () => {
            if (typeof this.peekDiagnosisEvidence === "function") {
              this.peekDiagnosisEvidence(ev.id);
            }
          };
          evList.append(pill);
        });
        evDetails.append(evList);
        body.append(evDetails);
      }

      // 7. 提取目录大纲并挂载在 TOC 侧边节点上
      const tocAside = el("ma-report-toc-container");
      this.buildReportTOC(body, tocAside);
      this.applyReportReaderSettings();
    },

    async copyFinalDiagnosisReport() {
      const job = this.multiAgentJob;
      let finalIssue = job?.issues?.find(i => i.id === this.currentFinalDiagnosisIssueID);
      if (!finalIssue && job?.issues) {
        finalIssue = job.issues.find(i => i.kind === "synthesis" && i.result) || job.issues.slice().reverse().find(i => i.result);
      }
      const textToCopy = finalIssue?.result?.report || finalIssue?.result?.summary || "";
      if (!textToCopy) {
        this.showNotification("暂无交付报告可复制", "warning");
        return;
      }
      const ok = await this.copyToClipboard(textToCopy);
      if (ok) {
        this.showNotification("最终诊断交付报告已复制到剪贴板", "success");
      }
    },

    async shareCurrentMultiAgentJob() {
      const job = this.multiAgentJob;
      if (!job || !job.id) {
        this.showNotification("当前未选择任何诊断任务，请先选择或发起诊断", "warning");
        return;
      }

      let finalIssue = job.issues?.find(i => i.id === this.currentFinalDiagnosisIssueID);
      if (!finalIssue && job.issues) {
        finalIssue = job.issues.find(i => i.kind === "synthesis" && i.result) || job.issues.slice().reverse().find(i => i.result);
      }
      const res = finalIssue?.result || null;
      const archiveID = job.archive_id || this.currentDiagnosisArchiveID || this.currentArchiveId || "";

      let shareID = "";
      const meta = (typeof this.getArchiveDisplayMeta === "function") ? this.getArchiveDisplayMeta(archiveID, job) : null;
      let archiveName = (meta && meta.primaryTag) ? `🏷️ ${meta.primaryTag}` : (archiveID || "未关联归档");
      try {
        if (archiveID) {
          const resp = await this.api("/api/shares", "POST", { archive_id: archiveID, job_id: job.id });
          if (resp.ok) {
            const data = await resp.json();
            shareID = data.share_id || "";
            if (data.archive_name) archiveName = data.archive_name;
          }
        }
      } catch (e) {
        console.warn("生成分享凭证异常，使用直达链接:", e);
      }

      const params = new URLSearchParams();
      if (archiveID) params.set("archive_id", archiveID);
      params.set("job_id", job.id);
      if (shareID) params.set("share", shareID);

      const shareUrl = `${window.location.origin}${window.location.pathname}?${params.toString()}`;

      // 自动写入系统剪贴板
      await this.copyToClipboard(shareUrl);

      // 构建诊断结论徽标与简报文本
      let verdictBadge = "分析中";
      let verdictText = "任务正在推演分析中";
      if (res?.verdict === "root_cause_found" || res?.verdict === "defect_confirmed") {
        verdictBadge = "🟢 根因已锁定";
        verdictText = "根因已锁定";
      } else if (res?.verdict === "inconclusive" || res?.verdict === "needs_more_data") {
        verdictBadge = "🟡 待更多数据/人工复核";
        verdictText = "待进一步复核";
      } else if (job.status === "completed" || finalIssue?.status === "completed") {
        verdictBadge = "🔵 诊断已完成";
        verdictText = "已完成交付";
      }

      const taskTitle = job.title || job.task_description || job.symptom || job.id;
      const rootCause = res?.root_cause || res?.summary || (res?.report ? res.report.slice(0, 150) + "..." : "详见系统完整报告");
      const responsible = res?.responsible_component || finalIssue?.component || "全链路协同";

      // 填充弹窗描述
      const descEl = el("diag-share-target-desc");
      if (descEl) {
        descEl.innerHTML = `
          <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 6px;">
            <span style="color: var(--text-primary); font-size: 13px;">📋 任务: <strong>${this.escape(taskTitle)}</strong></span>
            <span class="ma-badge-pill" style="font-size: 11px;">${verdictBadge}</span>
          </div>
          <div style="font-size: 11.5px; color: var(--text-dim); line-height: 1.5;">
            📦 所属日志包: <code>${this.escape(archiveName)}</code> &nbsp;|&nbsp; 🔍 责任组件: <strong>${this.escape(responsible)}</strong>
          </div>
        `;
      }

      // 填充直达 URL 输入框
      const inputEl = el("diag-share-url-input");
      if (inputEl) inputEl.value = shareUrl;

      // 填充结构化 Markdown 简报
      const summaryText = [
        "【AI 协同诊断结果简报】",
        `📌 诊断任务: ${taskTitle}`,
        `📦 所属归档: ${archiveName}`,
        `🎯 诊断结论: [${verdictText}] ${rootCause}`,
        `🔍 责任组件: ${responsible}`,
        `🔗 系统直达查看: ${shareUrl}`
      ].join("\n");

      const summaryEl = el("diag-share-summary-text");
      if (summaryEl) summaryEl.value = summaryText;

      const copyUrlBtn = el("btn-diag-share-copy-url");
      if (copyUrlBtn) {
        copyUrlBtn.textContent = "📋 复制链接";
        copyUrlBtn.className = "btn btn-primary";
      }
      const copySumBtn = el("btn-diag-share-copy-summary");
      if (copySumBtn) {
        copySumBtn.textContent = "📋 复制诊断简报";
        copySumBtn.className = "btn btn-secondary btn-xs";
      }

      this.openModal("modal-diagnosis-share");
      this.showNotification("诊断直达分享链接已生成并复制到剪贴板", "success");
    },

    async copyDiagnosisShareUrl() {
      const input = el("diag-share-url-input");
      const btn = el("btn-diag-share-copy-url");
      if (!input || !input.value) return;
      input.select();
      const ok = await this.copyToClipboard(input.value);
      if (ok) {
        if (btn) {
          btn.textContent = "✅ 已复制到剪贴板！";
          btn.className = "btn btn-success";
          setTimeout(() => {
            if (btn) {
              btn.textContent = "📋 复制链接";
              btn.className = "btn btn-primary";
            }
          }, 2500);
        }
        this.showNotification("分享直达链接已复制到剪贴板", "success");
      }
    },

    async copyDiagnosisShareSummary() {
      const textarea = el("diag-share-summary-text");
      const btn = el("btn-diag-share-copy-summary");
      if (!textarea || !textarea.value) return;
      textarea.select();
      const ok = await this.copyToClipboard(textarea.value);
      if (ok) {
        if (btn) {
          btn.textContent = "✅ 简报已复制！";
          btn.className = "btn btn-success btn-xs";
          setTimeout(() => {
            if (btn) {
              btn.textContent = "📋 复制诊断简报";
              btn.className = "btn btn-secondary btn-xs";
            }
          }, 2500);
        }
        this.showNotification("结构化诊断简报已复制到剪贴板", "success");
      }
    },

    locateFinalDiagnosisIssue() {
      if (!this.currentFinalDiagnosisIssueID) return;
      this.switchMultiAgentWorkbenchView("board");
      this.multiAgentDetailID = this.currentFinalDiagnosisIssueID;
      this.multiAgentSelectedRunID = null;
      this.multiAgentUserSelectedRun = false;
      this.multiAgentUserTabSelected = false;
      document.querySelectorAll(".ma-issue-card").forEach(c => c.classList.toggle("selected", c.dataset.issueId === this.currentFinalDiagnosisIssueID));
      if (typeof this.openMultiAgentInspector === "function") {
        this.openMultiAgentInspector(this.currentFinalDiagnosisIssueID);
      } else {
        this.updateMultiAgentDAGRibbonActive();
        this.renderMultiAgentDetail(true);
      }
      const targetCard = document.querySelector(`.ma-issue-card[data-issue-id="${this.currentFinalDiagnosisIssueID}"]`);
      if (targetCard) targetCard.scrollIntoView({ behavior: "smooth", block: "nearest" });
    },

    async downloadMultiAgentMatches(jobID, analysisID) {
      try {
        const ticket = await this.multiAgentRequest(`jobs/${encodeURIComponent(jobID)}/log-analyses/${encodeURIComponent(analysisID)}/content`);
        const link = document.createElement("a");
        link.href = ticket.url;
        link.download = analysisID + ".jsonl";
        document.body.append(link);
        link.click();
        link.remove();
      } catch (error) { this.showNotification("完整匹配下载失败：" + error.message, "error"); }
    },

    renderMultiAgentJob() {
      const container = el("ma-issues");
      if (container) container.replaceChildren();
      const job = this.multiAgentJob;
      const isSolo = typeof this.isSoloJob === "function"
        ? this.isSoloJob(job)
        : Boolean(job && (job.kind === "solo" || job.execution_mode === "direct"));
      this.setMultiAgentWorkbenchMode(job?.kind === "squad" || isSolo);
      const problems = el("ma-problems");
      if (problems) problems.replaceChildren();

      this.updateMultiAgentJobControls(job);

      this.updateMultiAgentCurrentJobBar(job);

      if (!job) {
        const countBadge = el("ma-issue-count-badge");
        if (countBadge) countBadge.textContent = "0 个任务";
        el("ma-detail")?.replaceChildren();
        el("ma-squad-ribbon") && (el("ma-squad-ribbon").style.display = "none");
        el("ma-metrics-ribbon")?.replaceChildren();
        el("ma-final-diagnosis-panel") && (el("ma-final-diagnosis-panel").style.display = "none");
        const wbSoloChatEmpty = el("ma-wb-solo-chat-panel");
        if (wbSoloChatEmpty) {
          wbSoloChatEmpty.hidden = true;
          wbSoloChatEmpty.style.display = "none";
        }
        const completedBanner = el("ma-squad-completed-banner");
        if (completedBanner) completedBanner.hidden = true;
        const drawerTriggers = el("ma-squad-drawer-triggers");
        if (drawerTriggers) drawerTriggers.hidden = true;
        return;
      }

      this.setMultiAgentMessage("");

      if (isSolo) {
        const expertIssues = (job.issues || []).filter(i => i.kind !== "root");
        const latestExpert = expertIssues[expertIssues.length - 1] || job.issues?.[0];
        if (latestExpert) {
          const hasCurrentDetail = this.multiAgentDetailID && (job.issues || []).some(i => i.id === this.multiAgentDetailID && i.kind !== "root");
          if (!hasCurrentDetail || (this._lastSoloJobID === job.id && this._lastSoloLatestIssueID && this._lastSoloLatestIssueID !== latestExpert.id)) {
            this.multiAgentDetailID = latestExpert.id;
            this.multiAgentSelectedRunID = null;
          }
          this._lastSoloJobID = job.id;
          this._lastSoloLatestIssueID = latestExpert.id;
        }
        this.multiAgentWorkbenchView = "console";
        if (this.workbenchSubTab === "history" && typeof this.switchWorkbenchSubTab === "function") {
          this.switchWorkbenchSubTab("active");
        }
      }

      // 0. 置顶呈现：最终诊断结论与交付报告 (诊断完成时自动展开)
      this.renderMultiAgentFinalDiagnosis(job);
      this.applyWorkbenchViewMode();

      // 1. Squad Cockpit Ribbon & Pipeline Metrics (独立专家任务跳过小队态势与 DAG 流程流)
      if (!isSolo) {
        this.renderMultiAgentSquadRibbon(job);
        this.renderMultiAgentMetricsRibbon(job);
      } else {
        if (el("ma-squad-ribbon")) el("ma-squad-ribbon").style.display = "none";
        el("ma-metrics-ribbon")?.replaceChildren();
      }

      // 渲染工作台 SRE 实时指挥舱与验收卡片 (仅标准小队协同任务)
      if (job.kind === "squad" && !isSolo) {
        if (typeof this.renderSquadCockpit === "function") {
          this.renderSquadCockpit(job, "wb-");
        }
        if (typeof this.renderSquadAcceptance === "function") {
          this.renderSquadAcceptance(job);
        }
      } else {
        const wbCockpit = el("wb-ma-squad-command-cockpit");
        if (wbCockpit) { wbCockpit.hidden = true; wbCockpit.style.display = "none"; }
        const quickAcceptance = el("btn-quick-acceptance");
        if (quickAcceptance) { quickAcceptance.style.display = "none"; }
      }

      if (!isSolo) {
        this.renderMultiAgentDAGRibbon(job);
      } else if (el("ma-dag-ribbon")) {
        el("ma-dag-ribbon").style.display = "none";
      }
      const distillBtn = el("btn-distill-skill-from-job");
      if (distillBtn) {
        const canManageDiag = Boolean(this.currentUser?.role === "admin" || this.hasPermission?.("diagnosis:manage"));
        const st = job.issues?.[0]?.status || job.status || "";
        distillBtn.hidden = !(canManageDiag && (st === "done" || st === "failed" || st === "blocked"));
      }
      this.renderMultiAgentLogData(job);

      // 2. Problems & Warnings
      const rootIssue = job.issues?.[0];
      const failedIssue = job.issues?.find(i => i.status === "failed" || (i.status === "blocked" && i.error));
      if (problems && (rootIssue?.status === "failed" || rootIssue?.status === "blocked" || failedIssue)) {
        const targetIssue = failedIssue || rootIssue;
        const errText = targetIssue?.error || rootIssue?.error;
        if (errText) {
          const failureBanner = document.createElement("div");
          failureBanner.className = "alert alert-danger ma-job-failure-banner";
          failureBanner.style.cssText = "margin-bottom: 14px; padding: 12px 16px; font-size: 13px; border-left: 4px solid #ef4444; background: #fef2f2; border-radius: 6px; box-shadow: 0 1px 3px rgba(0,0,0,0.05);";
          const header = text("div", `❌ 任务执行${targetIssue?.status === "blocked" ? "受阻中断" : "失败"}：${targetIssue?.title || rootIssue?.title || "阶段任务"}`);
          header.style.cssText = "font-weight: 700; color: #991b1b; margin-bottom: 6px;";
          const errBody = text("div", errText);
          errBody.style.cssText = "color: #b91c1c; font-family: ui-monospace, SFMono-Regular, Consolas, monospace; font-size: 12px; line-height: 1.5; word-break: break-word;";
          failureBanner.append(header, errBody);
          problems.append(failureBanner);
        }
      }
      if (problems && (job.problems || []).length) {
        const wrap = document.createElement("div");
        wrap.className = "alert alert-warning";
        wrap.style.cssText = "margin-bottom: 12px; padding: 10px 14px; font-size: 13px;";
        wrap.append(text("strong", "⚠️ 调度与验证警示："));
        job.problems.forEach(problem => {
          const row = text("div", `[${problem.severity === "error" ? "错误" : "提示"}] ${problem.code} · ${problem.message} · 专家: ${problem.agent_id || "未匹配"} `);
          row.style.marginTop = "4px";
          const link = document.createElement("a");
          link.href = "javascript:void(0)";
          link.textContent = "查看对应 Issue";
          link.style.marginLeft = "6px";
          link.onclick = () => { this.multiAgentDetailID = problem.issue_id; this.multiAgentSelectedRunID = null; this.multiAgentUserSelectedRun = false; this.renderMultiAgentDetail(true); };
          row.append(link);
          wrap.append(row);
        });
        problems.append(wrap);
      }

      // Filter issues if an agent in Squad Ribbon is clicked or status/keyword filter active
      let issuesToRender = job.issues;
      if (this.multiAgentFilterAgentID) {
        issuesToRender = issuesToRender.filter(i => i.agent_id === this.multiAgentFilterAgentID);
      }
      const stFilter = this.multiAgentIssuesStatusFilter || "all";
      if (stFilter === "running") {
        issuesToRender = issuesToRender.filter(i => i.status === "in_progress");
      } else if (stFilter === "alert") {
        issuesToRender = issuesToRender.filter(i => ["failed", "blocked"].includes(i.status));
      }
      const kw = (this.multiAgentIssuesKeyword || "").trim().toLowerCase();
      if (kw) {
        issuesToRender = issuesToRender.filter(i =>
          (i.title || "").toLowerCase().includes(kw) ||
          (i.id || "").toLowerCase().includes(kw) ||
          (i.agent_id || "").toLowerCase().includes(kw)
        );
      }

      const countBadge = el("ma-issue-count-badge");
      if (countBadge) {
        const isFiltered = Boolean(this.multiAgentFilterAgentID || stFilter !== "all" || kw);
        countBadge.textContent = isFiltered ? `${issuesToRender.length}/${job.issues.length} 个任务 (已筛选)` : `${job.issues.length} 个任务`;
      }

      // Helper to build Issue Card
      const buildCard = (issue, depth) => {
        const card = document.createElement("div");
        card.className = "ma-issue-card" + (issue.id === this.multiAgentDetailID ? " selected" : "");
        card.dataset.issueId = issue.id;
        if (depth > 0) {
          card.style.marginLeft = `${depth * 18}px`;
        }

        // Top line: ID tag + Type Badge + Status Pill
        const top = document.createElement("div");
        top.className = "ma-issue-top";

        const idTag = document.createElement("span");
        idTag.className = "ma-issue-id-tag";
        idTag.textContent = `#${issue.id}`;

        const badgesWrap = document.createElement("div");
        badgesWrap.style.display = "flex";
        badgesWrap.style.gap = "4px";
        badgesWrap.style.alignItems = "center";

        const kindBadge = document.createElement("span");
        if (job.kind === "squad") {
          kindBadge.className = "ma-badge-pill ma-badge-component";
          kindBadge.textContent = issue.kind === "root" ? "📋 小队任务" : issue.kind === "squad_leader" ? "👑 队长协调" : "🧩 阶段执行";
        } else if (issue.kind === "synthesis") {
          kindBadge.className = "ma-badge-pill ma-badge-synthesis";
          kindBadge.textContent = "👑 根因综合";
        } else if (issue.kind === "verification") {
          kindBadge.className = "ma-badge-pill ma-badge-verification";
          kindBadge.textContent = "🤝 交叉互证";
        } else {
          kindBadge.className = "ma-badge-pill ma-badge-component";
          kindBadge.textContent = "🧩 组件排查";
        }

        const statusPill = document.createElement("span");
        statusPill.className = "ma-badge-pill";
        const isWaiting = issue.phase === "waiting_verification" && issue.status === "todo";
        if (issue.status === "in_progress") {
          statusPill.style.background = "rgba(16, 185, 129, 0.15)";
          statusPill.style.color = "#059669";
          statusPill.textContent = job.kind === "squad" ? "🟢 执行中" : "🟢 分析中";
        } else if (isWaiting) {
          statusPill.style.background = "rgba(139, 92, 246, 0.15)";
          statusPill.style.color = "#7c3aed";
          statusPill.textContent = "🟣 等待互证回复";
        } else if (issue.status === "blocked") {
          statusPill.style.background = "rgba(239, 68, 68, 0.15)";
          statusPill.style.color = "#dc2626";
          statusPill.textContent = "🔴 阻塞";
        } else if (["in_review", "done"].includes(issue.status)) {
          statusPill.style.background = "rgba(100, 116, 139, 0.15)";
          statusPill.style.color = "#475569";
          statusPill.textContent = issue.unverified ? "⚠️ 未核验缺口" : "⚪ 完成";
        } else if (["failed", "cancelled"].includes(issue.status)) {
          statusPill.textContent = states[issue.status];
        } else {
          statusPill.style.background = "rgba(148, 163, 184, 0.15)";
          statusPill.style.color = "#64748b";
          statusPill.textContent = "⏳ 待开始";
        }

        const contextStatus = this.getDiagnosisContextStatus(issue);
        if (contextStatus) {
          statusPill.title = contextStatus;
          if (["context_checkpoint_resume", "context_resuming", "context_recovered", "context_recovery_failed", "context_compaction", "context_recovery", "native_context_recovery"].includes(issue.phase) && issue.status === "in_progress") statusPill.textContent = contextStatus;
        }
        badgesWrap.append(kindBadge, statusPill);
        if (issue.injected_by) {
          const injBadge = document.createElement("span");
          injBadge.className = "ma-badge-pill";
          injBadge.style.background = "rgba(245, 158, 11, 0.15)";
          injBadge.style.color = "#d97706";
          injBadge.textContent = `🏷️ SRE 插单 (${issue.injected_by})`;
          badgesWrap.append(injBadge);
        }
        if (contextStatus && issue.status !== "in_progress") {
          const recoveryBadge = document.createElement("span");
          recoveryBadge.className = "ma-badge-pill";
          recoveryBadge.textContent = contextStatus;
          badgesWrap.append(recoveryBadge);
        }
        top.append(idTag, badgesWrap);

        // Title
        const titleEl = document.createElement("div");
        titleEl.className = "ma-issue-title-text";
        titleEl.textContent = issue.title;

        // Description (question / description / result summary)
        const rawDesc = String(issue.question || issue.description || issue.result?.summary || "").trim();
        let descWrap = null;
        if (rawDesc && rawDesc !== String(issue.title || "").trim()) {
          descWrap = document.createElement("div");
          descWrap.className = "ma-issue-desc-wrap";
          const descEl = document.createElement("div");
          const isLongDesc = rawDesc.length > 140 || rawDesc.split("\n").length > 3;
          descEl.className = `ma-issue-desc-text${isLongDesc ? " is-clamped" : ""}`;
          descEl.textContent = rawDesc;
          descWrap.append(descEl);
          if (isLongDesc) {
            const toggleBtn = document.createElement("button");
            toggleBtn.type = "button";
            toggleBtn.className = "ma-issue-desc-toggle";
            toggleBtn.textContent = "展开全文 ▾";
            toggleBtn.onclick = (e) => {
              e.stopPropagation();
              const clamped = descEl.classList.toggle("is-clamped");
              toggleBtn.textContent = clamped ? "展开全文 ▾" : "收起 ▴";
            };
            descWrap.append(toggleBtn);
          }
        }

        // Sub info
        const agent = job.config.agents.find(item => item.id === issue.agent_id);
        const sub = document.createElement("div");
        sub.className = "ma-issue-sub-info";

        const agentSpan = document.createElement("span");
        agentSpan.textContent = `${this.getAgentAvatar(issue.agent_id, agent?.name)} ${agent?.name || issue.agent_id}`;
        sub.append(agentSpan);

        // 阶段/任务开始时间
        const issueRuns = (job.runs || []).filter(item => item.issue_id === issue.id);
        const firstRun = issueRuns[0];
        const startedAt = issue.started_at || firstRun?.started_at;
        if (startedAt) {
          const startSpan = document.createElement("span");
          startSpan.className = "ma-issue-start-time";
          const startTimeStr = new Date(startedAt).toLocaleTimeString();
          startSpan.textContent = `· 始于 ${startTimeStr}`;
          startSpan.title = `阶段开始时间: ${new Date(startedAt).toLocaleString()}`;
          sub.append(startSpan);
        } else if (issue.status === "todo" || issue.status === "blocked") {
          const pendingSpan = document.createElement("span");
          pendingSpan.className = "ma-issue-start-time text-muted";
          pendingSpan.textContent = `· ⏳ 待开始`;
          sub.append(pendingSpan);
        }

        if (issue.attempts > 0) {
          const attSpan = document.createElement("span");
          attSpan.textContent = `· 尝试 ${issue.attempts} 次`;
          sub.append(attSpan);
        }

        const run = issueRuns.slice(-1)[0];
        if (run && run.started_at) {
          const runSpan = document.createElement("span");
          const sec = Math.max(0, Math.floor(((run.status === "running" ? Date.now() : new Date(run.completed_at).getTime()) - new Date(run.started_at).getTime()) / 1000));
          runSpan.textContent = `· 耗时 ${sec}s`;
          sub.append(runSpan);
        }

        const isSquad = job.kind === "squad" || Boolean(job.squad);
        if (isSquad) {
          if (["in_progress", "todo"].includes(issue.status) && issue.kind !== "root") {
            const steerBtn = document.createElement("button");
            steerBtn.type = "button";
            steerBtn.className = "btn btn-secondary btn-xs";
            steerBtn.style.padding = "1px 6px";
            steerBtn.style.fontSize = "10.5px";
            steerBtn.style.marginLeft = "auto";
            steerBtn.style.marginRight = "4px";
            steerBtn.title = "对当前阶段输入补充命令或纠偏";
            steerBtn.textContent = "⚡ 纠偏";
            steerBtn.onclick = (e) => {
              e.stopPropagation();
              if (typeof this.promptSteerStage === "function") {
                this.promptSteerStage(issue.id, issue.title, issue.status === "in_progress");
              }
            };
            sub.append(steerBtn);
          } else if (["done", "blocked", "failed"].includes(issue.status)) {
            const followBtn = document.createElement("button");
            followBtn.type = "button";
            followBtn.className = "btn btn-secondary btn-xs";
            followBtn.style.padding = "1px 6px";
            followBtn.style.fontSize = "10.5px";
            followBtn.style.marginLeft = "auto";
            followBtn.style.marginRight = "4px";
            followBtn.title = "对当前阶段追加追问与排查指令";
            followBtn.textContent = "➕ 追问";
            followBtn.onclick = (e) => {
              e.stopPropagation();
              if (typeof this.promptSteerStage === "function") {
                this.promptSteerStage(issue.id, issue.title, false);
              }
            };
            sub.append(followBtn);
          }
        }

        const injectBtn = document.createElement("button");
        injectBtn.type = "button";
        injectBtn.className = "btn btn-secondary btn-xs";
        injectBtn.style.padding = "1px 6px";
        injectBtn.style.fontSize = "10.5px";
        if (!isSquad) {
          injectBtn.style.marginLeft = "auto";
        }
        injectBtn.title = job.kind === "squad" ? "针对当前阶段补充讨论" : "针对此任务快速注入专家线索到协同输入框";
        injectBtn.textContent = job.kind === "squad" ? "💬 补充讨论" : "💬 注入线索";
        injectBtn.onclick = (e) => {
          e.stopPropagation();
          const context = `[针对任务 #${issue.id} · ${issue.title}] ${job.kind === "squad" ? "补充讨论" : "补充线索"}: `;
          if (job.kind === "squad") {
            this.openSquadDiscussion(issue.id, context);
            return;
          }
          this.injectContextualGuidance(context);
        };
        sub.append(injectBtn);

        if (typeof this.openMultiAgentInspector === "function") {
          const quickActions = document.createElement("span");
          quickActions.className = "ma-card-quick-actions";
          const termQuickBtn = document.createElement("button");
          termQuickBtn.type = "button";
          termQuickBtn.className = "ma-card-quick-btn";
          termQuickBtn.textContent = "🖥️ 终端";
          termQuickBtn.title = "直达实时控制台";
          termQuickBtn.onclick = (e) => {
            e.stopPropagation();
            this.openMultiAgentInspector(issue.id, "terminal");
          };
          const reportQuickBtn = document.createElement("button");
          reportQuickBtn.type = "button";
          reportQuickBtn.className = "ma-card-quick-btn";
          reportQuickBtn.textContent = "📋 报告";
          reportQuickBtn.title = "直达阶段结论与报告";
          reportQuickBtn.onclick = (e) => {
            e.stopPropagation();
            this.openMultiAgentInspector(issue.id, "findings");
          };
          quickActions.append(termQuickBtn, reportQuickBtn);
          sub.append(quickActions);
        }

        if (descWrap) {
          card.append(top, titleEl, descWrap, sub);
        } else {
          card.append(top, titleEl, sub);
        }

        if (issue.error && (issue.status === "failed" || issue.status === "blocked")) {
          const errEl = document.createElement("div");
          errEl.className = "ma-issue-error-snippet";
          errEl.style.cssText = "margin-top: 6px; padding: 4px 8px; border-radius: 4px; background: rgba(239, 68, 68, 0.1); color: #dc2626; font-size: 11px; line-height: 1.4; word-break: break-all;";
          const strong = text("strong", "⚠️ 失败原因：");
          const msg = document.createTextNode(issue.error.length > 120 ? issue.error.slice(0, 120) + "..." : issue.error);
          errEl.append(strong, msg);
          card.append(errEl);
        }

        card.onclick = () => {
          this.multiAgentDetailID = issue.id;
          this.multiAgentSelectedRunID = null;
          this.multiAgentUserSelectedRun = false;
          // 若为已结束/已出交付结果的阶段，直达阶段诊断报告 Tab；否则重置自适应聚集
          if (issue.status === "done" || (issue.result && (issue.result.report || issue.result.summary))) {
            this.multiAgentInspectorTab = "findings";
            this.multiAgentUserTabSelected = true;
          } else {
            this.multiAgentUserTabSelected = false;
          }
          document.querySelectorAll(".ma-issue-card").forEach(c => c.classList.remove("selected"));
          card.classList.add("selected");
          if (typeof this.openMultiAgentInspector === "function") {
            this.openMultiAgentInspector(issue.id);
          } else {
            this.updateMultiAgentDAGRibbonActive();
            this.renderMultiAgentDetail(true);
          }
        };
        return card;
      };

      // 3. Render Canvas (Tree or Board)
      const viewMode = el("ma-view") ? el("ma-view").value : "tree";
      const canvasGridEl = el("ma-canvas-grid") || (typeof document.querySelector === "function" ? document.querySelector(".ma-canvas-grid") : null);
      if (canvasGridEl?.classList?.toggle) {
        canvasGridEl.classList.toggle("ma-canvas-kanban-mode", viewMode === "board");
      }
      if (typeof this.initWorkbenchSplitResizer === "function") {
        this.initWorkbenchSplitResizer();
      }
      if (typeof this.initWorkbenchKeyboardShortcuts === "function") {
        this.initWorkbenchKeyboardShortcuts();
      }
      if (viewMode === "board") {
        container.className = "ma-kanban-board";
        const columns = job.kind === "squad" ? [
          { key: "todo", title: "📋 待执行", filter: i => i.status === "todo" && !i.dependencies?.length },
          { key: "running", title: "⚡ 执行中", filter: i => i.status === "in_progress" },
          { key: "waiting", title: "⏳ 等待 / 阻塞", filter: i => (i.status === "todo" && i.dependencies?.length) || i.status === "blocked" },
          { key: "done", title: "✅ 已结束", filter: i => ["done", "failed", "cancelled"].includes(i.status) }
        ] : [
          { key: "todo", title: "📋 待调度 (To Do)", filter: i => i.status === "todo" && i.phase !== "waiting_verification" },
          { key: "analyzing", title: "⚡ 正在推演 (Analyzing)", filter: i => i.status === "in_progress" },
          { key: "peering", title: "🤝 互证/等待中 (Peering)", filter: i => i.phase === "waiting_verification" || i.status === "in_review" },
          { key: "resolved", title: "✅ 已确诊/完成 (Resolved)", filter: i => ["done", "blocked", "failed", "cancelled"].includes(i.status) && i.phase !== "waiting_verification" }
        ];

        columns.forEach(col => {
          const colEl = document.createElement("div");
          colEl.className = "ma-kanban-column";

          const colHeader = document.createElement("div");
          colHeader.className = "ma-kanban-header";
          colHeader.textContent = col.title;

          const colIssues = issuesToRender.filter(col.filter);
          if (colIssues.length === 0) {
            colEl.classList.add("is-empty-col");
          }
          const countPill = document.createElement("span");
          countPill.className = "ma-kanban-count";
          countPill.textContent = colIssues.length;
          colHeader.append(countPill);

          const listEl = document.createElement("div");
          listEl.className = "ma-kanban-list";
          colIssues.forEach(iss => listEl.append(buildCard(iss, 0)));

          colEl.append(colHeader, listEl);
          container.append(colEl);
        });
      } else {
        container.className = "ma-issues";
        const visibleIDs = new Set(issuesToRender.map(issue => issue.id));
        const walk = (parent, depth) => {
          issuesToRender.filter(iss => (iss.parent_id && visibleIDs.has(iss.parent_id) ? iss.parent_id : "") === parent).forEach(iss => {
            container.append(buildCard(iss, depth));
            walk(iss.id, depth + 1);
          });
        };
        walk("", 0);
      }

      // 4. Blackboard & Guidance
      const bbCard = el("ma-blackboard-card");
      if (bbCard) {
        const bb = job.blackboard || { events: [], hypotheses: [] };
        const eventsList = el("ma-blackboard-events");
        const hypList = el("ma-blackboard-hypotheses");
        const stats = el("ma-blackboard-stats");
        const events = bb.events || [];
        const hypotheses = bb.hypotheses || [];
        if (stats) stats.textContent = `事件 ${events.length} 条 · 假设 ${hypotheses.length} 项`;
        const hudBbStats = el("ma-hud-bb-stats");
        if (hudBbStats) hudBbStats.textContent = String(events.length + hypotheses.length);

        const eventsBadge = el("ma-bb-events-badge");
        if (eventsBadge) eventsBadge.textContent = String(events.length);
        const hypBadge = el("ma-bb-hypotheses-badge");
        if (hypBadge) hypBadge.textContent = String(hypotheses.length);

        if (eventsList) {
          eventsList.replaceChildren();
          if (!events.length) {
            const emptyP = document.createElement("p");
            emptyP.style.color = "var(--text-dim)";
            emptyP.style.textAlign = "center";
            emptyP.style.padding = "24px 8px";
            emptyP.style.margin = "0";
            emptyP.style.fontSize = "12px";
            emptyP.textContent = "暂无黑板事实事件（由 SRE 及各组件专家通过 post_blackboard_event 发布）";
            eventsList.append(emptyP);
          } else {
            events.forEach((ev, idx) => {
              const item = document.createElement("div");
              item.className = "ma-bb-item ma-bb-event-card";
              item.style.display = "flex";
              item.style.flexDirection = "column";
              item.style.gap = "6px";
              item.style.padding = "9px 12px";
              item.style.borderRadius = "6px";
              item.style.border = "1px solid var(--border-color, rgba(255, 255, 255, 0.08))";
              item.style.background = "var(--bg-secondary, rgba(30, 41, 59, 0.45))";

              // Header row
              const header = document.createElement("div");
              header.style.display = "flex";
              header.style.justifyContent = "space-between";
              header.style.alignItems = "center";
              header.style.flexWrap = "wrap";
              header.style.gap = "6px";

              const leftMeta = document.createElement("div");
              leftMeta.style.display = "flex";
              leftMeta.style.alignItems = "center";
              leftMeta.style.gap = "6px";

              const seqBadge = document.createElement("span");
              seqBadge.style.fontSize = "11px";
              seqBadge.style.color = "var(--text-dim)";
              seqBadge.style.fontFamily = "monospace";
              seqBadge.textContent = `#${idx + 1}`;
              leftMeta.append(seqBadge);

              const sourceBadge = document.createElement("span");
              sourceBadge.className = "badge";
              sourceBadge.style.fontSize = "10.5px";
              sourceBadge.style.fontWeight = "600";
              const src = ev.source || "系统";
              if (src.toLowerCase().includes("sre")) {
                sourceBadge.style.background = "rgba(99, 102, 241, 0.15)";
                sourceBadge.style.color = "#818cf8";
                sourceBadge.style.border = "1px solid rgba(99, 102, 241, 0.3)";
              } else if (src.toLowerCase().includes("storage")) {
                sourceBadge.style.background = "rgba(14, 165, 233, 0.15)";
                sourceBadge.style.color = "#38bdf8";
                sourceBadge.style.border = "1px solid rgba(14, 165, 233, 0.3)";
              } else {
                sourceBadge.style.background = "rgba(148, 163, 184, 0.15)";
                sourceBadge.style.color = "#cbd5e1";
                sourceBadge.style.border = "1px solid rgba(148, 163, 184, 0.3)";
              }
              sourceBadge.textContent = src;
              leftMeta.append(sourceBadge);

              const timeSpan = document.createElement("span");
              timeSpan.style.fontSize = "11px";
              timeSpan.style.color = "var(--text-dim)";
              timeSpan.textContent = ev.timestamp || (ev.event_time ? new Date(ev.event_time).toLocaleTimeString() : "未指定时钟");
              leftMeta.append(timeSpan);
              header.append(leftMeta);

              // Toggle button for event item
              const toggleItemBtn = document.createElement("button");
              toggleItemBtn.type = "button";
              toggleItemBtn.className = "btn btn-secondary btn-xs";
              toggleItemBtn.style.padding = "1px 6px";
              toggleItemBtn.style.fontSize = "10px";
              toggleItemBtn.textContent = "折叠";
              header.append(toggleItemBtn);

              item.append(header);

              // Summary
              const summaryEl = document.createElement("div");
              summaryEl.style.fontSize = "12px";
              summaryEl.style.color = "var(--text-primary)";
              summaryEl.style.lineHeight = "1.5";
              summaryEl.style.wordBreak = "break-word";
              summaryEl.style.whiteSpace = "pre-wrap";
              summaryEl.textContent = ev.summary || "(无事实事件摘要)";
              item.append(summaryEl);

              // Evidence list
              const evContainer = document.createElement("div");
              if ((ev.evidence_ids || []).length) {
                evContainer.style.display = "flex";
                evContainer.style.flexWrap = "wrap";
                evContainer.style.gap = "6px";
                evContainer.style.alignItems = "center";
                evContainer.style.marginTop = "2px";

                const label = document.createElement("span");
                label.style.fontSize = "11px";
                label.style.color = "var(--text-dim)";
                label.textContent = "🔗 关联证据:";
                evContainer.append(label);

                ev.evidence_ids.forEach(eid => {
                  const pill = document.createElement("span");
                  pill.className = "ma-bb-evidence-pill";
                  pill.style.cursor = "pointer";
                  pill.title = "点击快速透视原始日志证据快照";
                  pill.textContent = `🔍 ${eid}`;
                  pill.onclick = (e) => {
                    e.stopPropagation();
                    this.peekDiagnosisEvidence(eid);
                  };
                  evContainer.append(pill);
                });
                item.append(evContainer);
              }

              toggleItemBtn.onclick = () => {
                const isHidden = summaryEl.style.display === "none";
                summaryEl.style.display = isHidden ? "block" : "none";
                if (evContainer) evContainer.style.display = isHidden ? "flex" : "none";
                toggleItemBtn.textContent = isHidden ? "折叠" : "展开";
              };

              eventsList.append(item);
            });
          }
        }

        if (hypList) {
          hypList.replaceChildren();
          if (!hypotheses.length) {
            const emptyP = document.createElement("p");
            emptyP.style.color = "var(--text-dim)";
            emptyP.style.textAlign = "center";
            emptyP.style.padding = "24px 8px";
            emptyP.style.margin = "0";
            emptyP.style.fontSize = "12px";
            emptyP.textContent = "暂无假设树节点（由各专家通过 post_blackboard_hypothesis 发布与驳证）";
            hypList.append(emptyP);
          } else {
            hypotheses.forEach(h => {
              const item = document.createElement("div");
              item.className = "ma-bb-item ma-bb-hypothesis-card";
              item.style.display = "flex";
              item.style.flexDirection = "column";
              item.style.gap = "6px";
              item.style.padding = "9px 12px";
              item.style.borderRadius = "6px";
              item.style.border = "1px solid var(--border-color, rgba(255, 255, 255, 0.08))";
              item.style.background = "var(--bg-secondary, rgba(30, 41, 59, 0.45))";

              // Header
              const header = document.createElement("div");
              header.style.display = "flex";
              header.style.justifyContent = "space-between";
              header.style.alignItems = "center";
              header.style.flexWrap = "wrap";
              header.style.gap = "6px";

              const leftMeta = document.createElement("div");
              leftMeta.style.display = "flex";
              leftMeta.style.alignItems = "center";
              leftMeta.style.gap = "6px";
              leftMeta.style.flexWrap = "wrap";

              const statusBadge = document.createElement("span");
              statusBadge.className = "badge";
              statusBadge.style.fontSize = "10.5px";
              statusBadge.style.fontWeight = "600";
                    // Toggle and feedback buttons for hypothesis item
              const actionRow = document.createElement("div");
              actionRow.style.display = "flex";
              actionRow.style.gap = "4px";
              actionRow.style.alignItems = "center";

              const injectHypBtn = document.createElement("button");
              injectHypBtn.type = "button";
              injectHypBtn.className = "btn btn-secondary btn-xs";
              injectHypBtn.style.padding = "1px 6px";
              injectHypBtn.style.fontSize = "10px";
              injectHypBtn.title = "针对此假设注入专家线索或反馈";
              injectHypBtn.textContent = "💬 注入反馈";
              injectHypBtn.onclick = (e) => {
                e.stopPropagation();
                const snippet = (h.statement || "").slice(0, 32);
                this.injectContextualGuidance(`[针对假设 "${snippet}..." 补充线索/质询] `);
              };
              actionRow.append(injectHypBtn);

              const toggleItemBtn = document.createElement("button");
              toggleItemBtn.type = "button";
              toggleItemBtn.className = "btn btn-secondary btn-xs";
              toggleItemBtn.style.padding = "1px 6px";
              toggleItemBtn.style.fontSize = "10px";
              toggleItemBtn.textContent = "折叠";
              actionRow.append(toggleItemBtn);

              header.append(actionRow);

              item.append(header);

              // Statement
              const stmtEl = document.createElement("div");
              stmtEl.style.fontSize = "12.5px";
              stmtEl.style.fontWeight = "500";
              stmtEl.style.color = "var(--text-primary)";
              stmtEl.style.lineHeight = "1.5";
              stmtEl.style.wordBreak = "break-word";
              stmtEl.textContent = h.statement || "(无假设陈述)";
              item.append(stmtEl);

              // Extra details
              const detailsEl = document.createElement("div");
              detailsEl.style.display = "flex";
              detailsEl.style.flexDirection = "column";
              detailsEl.style.gap = "4px";
              detailsEl.style.marginTop = "2px";

              if ((h.evidence_ids || []).length) {
                const supRow = document.createElement("div");
                supRow.style.display = "flex";
                supRow.style.flexWrap = "wrap";
                supRow.style.gap = "6px";
                supRow.style.alignItems = "center";
                const supLabel = document.createElement("span");
                supLabel.style.fontSize = "11px";
                supLabel.style.color = "#4ade80";
                supLabel.textContent = "🟢 支持证据:";
                supRow.append(supLabel);
                h.evidence_ids.forEach(eid => {
                  const pill = document.createElement("span");
                  pill.className = "ma-bb-evidence-pill";
                  pill.style.cursor = "pointer";
                  pill.title = "点击快速透视原始日志证据快照";
                  pill.textContent = `🔍 ${eid}`;
                  pill.onclick = (e) => {
                    e.stopPropagation();
                    this.peekDiagnosisEvidence(eid);
                  };
                  supRow.append(pill);
                });
                detailsEl.append(supRow);
              }

              if ((h.counter_evidence_ids || []).length) {
                const cntRow = document.createElement("div");
                cntRow.style.display = "flex";
                cntRow.style.flexWrap = "wrap";
                cntRow.style.gap = "6px";
                cntRow.style.alignItems = "center";
                const cntLabel = document.createElement("span");
                cntLabel.style.fontSize = "11px";
                cntLabel.style.color = "#f87171";
                cntLabel.textContent = "🔴 反驳证据:";
                cntRow.append(cntLabel);
                h.counter_evidence_ids.forEach(eid => {
                  const pill = document.createElement("span");
                  pill.className = "ma-bb-counter-evidence-pill";
                  pill.style.cursor = "pointer";
                  pill.title = "点击快速透视原始日志证据快照";
                  pill.textContent = `❌ ${eid}`;
                  pill.onclick = (e) => {
                    e.stopPropagation();
                    this.peekDiagnosisEvidence(eid);
                  };
                  cntRow.append(pill);
                });
                detailsEl.append(cntRow);
              }

              if (h.unexcluded_alternative) {
                const altEl = document.createElement("div");
                altEl.style.fontSize = "11px";
                altEl.style.color = "var(--text-dim)";
                altEl.textContent = `⚠️ 未排除的替代假设: ${h.unexcluded_alternative}`;
                detailsEl.append(altEl);
              }

              if (detailsEl.childNodes.length > 0) {
                item.append(detailsEl);
              }

              toggleItemBtn.onclick = () => {
                const isHidden = stmtEl.style.display === "none";
                stmtEl.style.display = isHidden ? "block" : "none";
                detailsEl.style.display = isHidden ? "flex" : "none";
                toggleItemBtn.textContent = isHidden ? "折叠" : "展开";
              };

              hypList.append(item);
            });
          }
        }
      }

      const guidanceList = el("ma-guidance-list");
      if (guidanceList) {
        guidanceList.replaceChildren();
        const guides = job.human_guidance || [];
        const guidanceStats = el("ma-guidance-stats");
        if (guidanceStats) guidanceStats.textContent = job.kind === "squad" ? `讨论记录 ${(job.messages || []).length} 条` : `指导记录 ${guides.length} 条`;

        if (!guides.length) {
          const emptyP = document.createElement("p");
          emptyP.style.color = "var(--text-dim)";
          emptyP.style.margin = "0";
          emptyP.style.padding = "10px 0";
          emptyP.style.fontSize = "12px";
          emptyP.textContent = "暂无专家协同指导。可在上方随时输入关键现场线索并注入。";
          guidanceList.append(emptyP);
        } else {
          guides.forEach(g => {
            const item = document.createElement("div");
            item.className = "ma-bb-item";
            item.style.padding = "8px 12px";
            item.style.display = "flex";
            item.style.flexDirection = "column";
            item.style.gap = "4px";
            item.style.borderLeft = "3px solid #38bdf8";

            const metaRow = document.createElement("div");
            metaRow.style.display = "flex";
            metaRow.style.justifyContent = "space-between";
            metaRow.style.alignItems = "center";

            const authorSpan = document.createElement("span");
            authorSpan.style.fontSize = "11.5px";
            authorSpan.style.fontWeight = "600";
            authorSpan.style.color = "var(--text-primary)";
            authorSpan.textContent = `👤 ${g.author || "专家"}`;
            metaRow.append(authorSpan);

            const timeSpan = document.createElement("span");
            timeSpan.style.fontSize = "11px";
            timeSpan.style.color = "var(--text-dim)";
            timeSpan.textContent = g.created_at ? new Date(g.created_at).toLocaleString() : "";
            metaRow.append(timeSpan);
            item.append(metaRow);

            const contentDiv = document.createElement("div");
            contentDiv.style.fontSize = "12px";
            contentDiv.style.color = "var(--text-primary)";
            contentDiv.style.lineHeight = "1.5";
            contentDiv.style.whiteSpace = "pre-wrap";
            contentDiv.textContent = g.content;
            item.append(contentDiv);

            guidanceList.append(item);
          });
        }
      }

      const eventsEl = el("ma-events");
      if (eventsEl) {
        eventsEl.textContent = (job.events || []).slice(-100).map(event => `${new Date(event.at).toLocaleTimeString()} ${event.type} ${event.message}`).join("\n");
      }

      // 5. Default selection
      if (!this.multiAgentDetailID || !job.issues.some(issue => issue.id === this.multiAgentDetailID)) {
        if (job.kind === "squad") {
          const activeStage = job.issues.find(i => i.status === "in_progress" && i.kind !== "root") ||
            job.issues.find(i => i.status === "todo" && i.kind !== "root" && (!i.dependencies || !i.dependencies.length)) ||
            job.issues.filter(i => i.kind !== "root").slice(-1)[0];
          this.multiAgentDetailID = activeStage?.id || job.issues[0]?.id;
        } else {
          this.multiAgentDetailID = job.issues.find(issue => issue.kind === "synthesis")?.id || job.issues[0]?.id;
        }
      }
      this.renderMultiAgentDetail();
      this.applyWorkbenchViewMode();
    },

    extractDispatchedPrompt(output, issue, job) {
      let extractedPrompt = "";
      if (output) {
        const promptMatch = output.match(/\[DISPATCHED PROMPT \/ 下发提示词与(?:完整)?上下文\][^\n]*\n?([\s\S]*?)(?:(?:\n|^)(?:\[[^\]\n]+\]\s*)?\[(?:EXECUTOR|MODEL) OUTPUT START\]|\n={40,}|\n-{40,}|$)/);
        if (promptMatch && promptMatch[1]) {
          extractedPrompt = promptMatch[1].trim();
        }
      }
      if (!extractedPrompt && issue) {
        const parts = [];
        if (job && job.kind === "squad" && job.squad) {
          parts.push(`--- [SQUAD / 专家小队] ---\n小队: ${job.squad.name || job.squad.id} (队长: ${job.squad.leader_agent_id || "squad-leader"})`);
        }
        parts.push(`--- [TASK / 任务说明] ---\n${issue.title || (job && job.symptom) || "排查任务"}`);
        if (issue.question && issue.question !== issue.title) {
          parts.push(`--- [INSTRUCTIONS / 排查重点与要求] ---\n${issue.question}`);
        } else if (job && job.task_description && job.task_description !== issue.title) {
          parts.push(`--- [MISSION / 详细任务描述] ---\n${job.task_description}`);
        }
        parts.push(`--- [TARGET / 指派与组件] ---\n目标组件: ${issue.component || "通用"}\n执行角色 (Agent): ${issue.agent_id || "自动调度"}\n阶段类型: ${issue.phase || issue.kind || "diagnostic"}`);
        if (job && job.acceptance?.criteria && job.acceptance.criteria.length > 0) {
          const critLines = job.acceptance.criteria.filter(c => c && (c.id || c.description)).map(c => `• [${c.id}] ${c.description} (验证: ${c.verification})`).join("\n");
          if (critLines) {
            parts.push(`--- [ACCEPTANCE CRITERIA / 固化验收准则] ---\n${critLines}`);
          }
        }
        extractedPrompt = parts.join("\n\n");
      }
      return extractedPrompt;
    },

    renderMultiAgentDetail(force = false) {
      const job = this.multiAgentJob;
      const issue = job?.issues.find(item => item.id === this.multiAgentDetailID);
      const detail = el("ma-detail");
      if (!issue || !detail) {
        if (detail) { detail.replaceChildren(); detail.dataset.version = ""; }
        el("ma-selected-issue-title") && (el("ma-selected-issue-title").textContent = "请在左侧选择诊断任务");
        el("ma-selected-issue-badges") && el("ma-selected-issue-badges").replaceChildren();
        return;
      }

      const isSquadRoot = job.kind === "squad" && issue.kind === "root";
      const runs = isSquadRoot ? (job.runs || []) : (job.runs || []).filter(run => run.issue_id === issue.id);
      let selectedRun = null;
      if (this.multiAgentUserSelectedRun && this.multiAgentSelectedRunID) {
        selectedRun = runs.find(run => run.id === this.multiAgentSelectedRunID);
      }
      if (!selectedRun) {
        selectedRun = runs.find(run => run.status === "running") || runs.slice(-1)[0];
        this.multiAgentSelectedRunID = selectedRun?.id || null;
        this.multiAgentUserSelectedRun = false;
      }
      if (!selectedRun && (issue.kind === "root" || issue.phase === "triage" || issue.triage_output)) {
        let triageOut = issue.triage_output;
        if (!triageOut) {
          if (job.kind === "squad") {
            triageOut = `\n================================================================================\n[SQUAD WORKFLOW / 小队任务全局总览] ${job.squad?.name || "小队"} (队长: ${job.squad?.leader_agent_id || "leader"})\n[MISSION] ${job.symptom || issue.title}\n--------------------------------------------------------------------------------\n[DISPATCHED PROMPT / 下发提示词与上下文]\n--- [TASK PROMPT / 任务提示词] ---\n【任务总体目标】：\n${job.symptom || issue.title}\n\n【任务详细描述与排查要求】：\n${job.task_description || issue.question || "任务已下发至小队，队长正在规划阶段或协调推进"}\n--------------------------------------------------------------------------------\n[EXECUTOR OUTPUT START]\n【阶段进展】：\n小队任务已受理，等待小队长进行规划拆解与验收标准固化。\n[EXECUTOR OUTPUT END]\n================================================================================\n`;
          } else {
            triageOut = `\n================================================================================\n[SRE TRIAGE / 第一步任务分发编排] SRE 智能总指挥 (Agent: ${issue.agent_id || "sre"})\n[PHASE] 分布式系统多 Agent 故障分诊、领域专家唤醒与因果依赖拓扑编排\n--------------------------------------------------------------------------------\n[DISPATCHED PROMPT / 下发提示词与上下文]\n--- [SYSTEM PROMPT / 角色设定] ---\n你是负责分布式存储集群的顶级 SRE 专家兼诊断总指挥（Incident Commander）。\n你的核心职责是：针对用户上报的故障现象，调用大模型分析识别故障疑点，动态决定需要唤醒编排哪些组件专家进行排查，为每个专家制定清晰精准的排查重点（focus），并编织因果依赖关系（depends_on）。\n\n--- [TASK PROMPT / 任务提示词] ---\n【故障现象】：\n${job.symptom || issue.title}\n--------------------------------------------------------------------------------\n[EXECUTOR OUTPUT START]\n【SRE 智能体初步因果推测与整体排查思路】：\n${issue.memory || issue.question || "已完成初步分诊与任务下发"}\n[EXECUTOR OUTPUT END]\n================================================================================\n`;
          }
        }
        selectedRun = {
          id: `run-triage-${job.id}`,
          issue_id: issue.id,
          runtime_id: job.kind === "squad" ? "squad-orchestrator" : "sre-orchestrator",
          status: "completed",
          started_at: job.created_at,
          completed_at: job.created_at,
          output: triageOut,
          cleanup_status: "cleaned"
        };
      }
      const activeRun = selectedRun;
      const latestRun = runs.slice(-1)[0];
      const messages = (job.messages || []).filter(m => (job.kind === "squad" && issue.kind === "root") || m.from_issue_id === issue.id || m.to_issue_id === issue.id || m.thread_id === issue.id);
      const evidence = issue.kind === "synthesis" ? (job.evidence || []) : (job.evidence || []).filter(item => item.issue_id === issue.id);

      // Versioning to prevent excessive re-renders during polling
      const version = `${job.id}:${issue.id}:${issue.memory_revision}:${issue.status}:${issue.phase}:${messages.length}:${evidence.length}:${runs.length}:${(job.problems || []).length}:${(job.events || []).length}:${activeRun?.id}:${activeRun?.status}:${this.multiAgentSelectedRunID}:${this.multiAgentInspectorTab}`;
      if (!force && detail.dataset.version === version) {
        this.updateMultiAgentLiveProgress();
        return;
      }
      detail.dataset.version = version;

      // 1. Update Inspector Headline & Badges
      const titleEl = el("ma-selected-issue-title");
      if (titleEl) titleEl.textContent = issue.title;

      const badgesEl = el("ma-selected-issue-badges");
      if (badgesEl) {
        badgesEl.replaceChildren();

        const idTag = document.createElement("span");
        idTag.className = "ma-issue-id-tag";
        idTag.textContent = `#${issue.id}`;
        badgesEl.append(idTag);

        const statusPill = document.createElement("span");
        statusPill.className = "ma-badge-pill";
        statusPill.style.background = "rgba(99, 102, 241, 0.12)";
        statusPill.style.color = "#6366f1";
        statusPill.textContent = states[issue.status] || issue.status;
        badgesEl.append(statusPill);

        if (issue.injected_by) {
          const injTag = document.createElement("span");
          injTag.className = "ma-badge-pill";
          injTag.style.background = "rgba(245, 158, 11, 0.15)";
          injTag.style.color = "#d97706";
          injTag.textContent = `🏷️ SRE 插单 (${issue.injected_by})`;
          badgesEl.append(injTag);
        }

        const isSquad = job.kind === "squad" || Boolean(job.squad);
        if (isSquad) {
          if (["in_progress", "todo"].includes(issue.status) && issue.kind !== "root") {
            const steerBtn = document.createElement("button");
            steerBtn.className = "btn btn-secondary btn-xs";
            steerBtn.style.fontSize = "11px";
            steerBtn.textContent = "⚡ 补充命令/纠偏";
            steerBtn.onclick = () => {
              if (typeof this.promptSteerStage === "function") {
                this.promptSteerStage(issue.id, issue.title, issue.status === "in_progress");
              }
            };
            badgesEl.append(steerBtn);
          } else if (["done", "blocked", "failed"].includes(issue.status)) {
            const followBtn = document.createElement("button");
            followBtn.className = "btn btn-secondary btn-xs";
            followBtn.style.fontSize = "11px";
            followBtn.textContent = "➕ 追加追问任务";
            followBtn.onclick = () => {
              if (typeof this.promptSteerStage === "function") {
                this.promptSteerStage(issue.id, issue.title, false);
              }
            };
            badgesEl.append(followBtn);
          }
        }

        if (["blocked", "failed"].includes(issue.status)) {
          const retryBtn = document.createElement("button");
          retryBtn.className = "btn btn-danger btn-xs";
          retryBtn.textContent = job.kind === "squad" ? "🔄 重试阶段" : "🔄 重试 Issue";
          retryBtn.onclick = () => this.retryMultiAgentIssue(issue.id);
          badgesEl.append(retryBtn);
        }
      }

      let errBanner = el("ma-selected-issue-error-banner");
      if (!errBanner) {
        errBanner = document.createElement("div");
        errBanner.id = "ma-selected-issue-error-banner";
        const headerEl = el("ma-inspector-header");
        if (headerEl) headerEl.append(errBanner);
      }
      errBanner.replaceChildren();
      if (issue.error && (issue.status === "failed" || issue.status === "blocked")) {
        errBanner.className = "ma-failure-callout-card";
        errBanner.style.cssText = "margin: 8px 16px 0 16px; padding: 10px 14px; border-radius: 6px; background: #fef2f2; border: 1px solid rgba(239, 68, 68, 0.35);";
        const header = text("div", "🚨 阶段异常中断 / 失败归因诊断");
        header.style.cssText = "font-weight: 600; color: #dc2626; font-size: 13px; margin-bottom: 4px;";
        const content = text("div", issue.error);
        content.style.cssText = "font-size: 12px; color: #991b1b; line-height: 1.5; word-break: break-word; font-family: ui-monospace, SFMono-Regular, Consolas, monospace; background: rgba(255, 255, 255, 0.7); padding: 6px 10px; border-radius: 4px; border: 1px solid rgba(239, 68, 68, 0.15);";
        errBanner.append(header, content);
        errBanner.style.display = "block";
      } else {
        errBanner.style.display = "none";
      }

      // 2. Update Tab Badges Counts
      const tabThreadCount = el("ma-tab-count-thread");
      if (tabThreadCount) tabThreadCount.textContent = messages.length;
      const tabEvidenceCount = el("ma-tab-count-evidence");
      if (tabEvidenceCount) tabEvidenceCount.textContent = evidence.length;
      const tabAuditCount = el("ma-tab-count-audit");
      if (tabAuditCount) tabAuditCount.textContent = runs.length;
      const tabTerminalDot = el("ma-tab-count-terminal");
      if (tabTerminalDot) {
        tabTerminalDot.style.display = (latestRun?.status === "running") ? "inline" : "none";
      }

      // Adaptive focus by status if the user hasn't explicitly chosen a tab for this inspection
      let activeTab = this.multiAgentInspectorTab || "thread";
      if (!this.multiAgentUserTabSelected) {
        if (issue.status === "in_progress") {
          activeTab = "terminal";
        } else if (issue.status === "done" || (issue.result && (issue.result.summary || issue.result.root_cause)) || (issue.findings && issue.findings.length)) {
          activeTab = "findings";
        } else if (messages.length > 0) {
          activeTab = "thread";
        } else if (evidence.length > 0) {
          activeTab = "evidence";
        } else {
          activeTab = "findings";
        }
        this.multiAgentInspectorTab = activeTab;
      }
      // An explicit tab choice must remain visible even before the first message.
      // Squad discussions also contain the composer for creating that first message.

      // Sync active tab buttons
      document.querySelectorAll(".ma-inspector-tab-btn").forEach(btn => {
        btn.classList.toggle("active", btn.dataset.tab === activeTab);
      });
      this.updateMultiAgentDAGRibbonActive();

      if (job.kind === "squad" && typeof this.captureSquadDiscussionDraft === "function") this.captureSquadDiscussionDraft();
      detail.replaceChildren();

      // 3. Render active Tab Content
      if (activeTab === "thread") {
        if (job.kind === "squad") { this.renderSquadDiscussion(detail, job, issue, messages); return; }
        // === Tab 1: 💬 Multica 协同对话流 ===
        if (!messages.length) {
          const empty = document.createElement("div");
          empty.className = "ma-empty";
          empty.innerHTML = `
            <div style="font-size: 28px; margin-bottom: 8px;">💬</div>
            <div style="font-size: 14px; font-weight: 600; color: var(--text-primary); margin-bottom: 4px;">暂无互证对话</div>
            <div style="font-size: 12px; color: var(--text-muted); max-width: 360px; margin: 0 auto;">
              当本组件专家调用 <code>request_verification</code> 提出排查请求时，平台将自动在此记录往返对话、论证过程与共识状态。
            </div>
          `;
          detail.append(empty);
        } else {
          const stream = document.createElement("div");
          stream.className = "ma-thread-stream";

          messages.forEach(msg => {
            const bubble = document.createElement("div");
            bubble.className = "ma-thread-bubble " + (msg.kind || "request");

            // Header line
            const top = document.createElement("div");
            top.className = "ma-thread-top";

            const author = document.createElement("div");
            author.className = "ma-thread-author";
            const isReq = msg.kind === "request";
            const fromAgent = job.config.agents.find(a => a.id === msg.agent_id);
            author.innerHTML = `<span>${this.getAgentAvatar(msg.agent_id, fromAgent?.name)}</span> <span>${fromAgent?.name || msg.agent_id || "平台"}</span>`;
            if (msg.round) {
              const rTag = document.createElement("span");
              rTag.className = "ma-badge-pill";
              rTag.style.background = "rgba(0,0,0,0.06)";
              rTag.textContent = `第 ${msg.round} 轮`;
              author.append(rTag);
            }

            const metaRight = document.createElement("div");
            metaRight.style.display = "flex";
            metaRight.style.gap = "6px";
            metaRight.style.alignItems = "center";

            if (msg.status === "agreed") {
              const agreedTag = document.createElement("span");
              agreedTag.className = "ma-badge-pill";
              agreedTag.style.background = "rgba(16, 185, 129, 0.15)";
              agreedTag.style.color = "#059669";
              agreedTag.textContent = "🤝 达成共识 (Agreed)";
              metaRight.append(agreedTag);
            } else if (msg.status === "diverged") {
              const divTag = document.createElement("span");
              divTag.className = "ma-badge-pill";
              divTag.style.background = "rgba(245, 158, 11, 0.15)";
              divTag.style.color = "#d97706";
              divTag.textContent = "⚠️ 收敛终止";
              metaRight.append(divTag);
            }

            const timeSpan = document.createElement("span");
            timeSpan.style.color = "var(--text-dim)";
            timeSpan.style.fontSize = "11px";
            timeSpan.textContent = new Date(msg.at).toLocaleTimeString();
            metaRight.append(timeSpan);

            top.append(author, metaRight);

            // Body
            const bodyEl = document.createElement("div");
            bodyEl.className = "ma-thread-body";
            bodyEl.textContent = msg.body;

            // Verdict
            let verdictEl = null;
            if (msg.verdict) {
              verdictEl = document.createElement("div");
              verdictEl.style.cssText = "font-size: 12px; font-weight: 600; color: #0284c7; margin-bottom: 6px;";
              verdictEl.textContent = `互证研判结论: ${msg.verdict}`;
            }

            // Citations
            const citationsWrap = document.createElement("div");
            if ((msg.evidence_ids || []).length) {
              citationsWrap.style.cssText = "display: flex; flex-direction: column; gap: 4px; margin-top: 6px;";
              msg.evidence_ids.forEach(id => {
                const item = (job.evidence || []).find(e => e.id === id);
                if (item) {
                  const evBlock = document.createElement("details");
                  evBlock.style.cssText = "font-size: 11px; background: rgba(0,0,0,0.03); border: 1px solid var(--border-color); border-radius: 4px; padding: 4px 8px;";
                  evBlock.append(text("summary", `🔍 引用证据 ${id} · ${item.file}:${item.line_start}-${item.line_end}`), text("pre", item.content));
                  citationsWrap.append(evBlock);
                }
              });
            }

            bubble.append(top, bodyEl);
            if (verdictEl) bubble.append(verdictEl);
            if ((msg.evidence_ids || []).length) bubble.append(citationsWrap);

            // Sub-issue link button
            if (msg.thread_id && msg.thread_id !== issue.id) {
              const footer = document.createElement("div");
              footer.className = "ma-thread-footer";
              const jumpBtn = document.createElement("button");
              jumpBtn.className = "btn btn-secondary btn-xs";
              jumpBtn.textContent = `查看互证子任务 (#${msg.thread_id})`;
              jumpBtn.onclick = () => {
                this.multiAgentDetailID = msg.thread_id;
                this.renderMultiAgentDetail(true);
              };
              footer.append(jumpBtn);
              bubble.append(footer);
            }

            stream.append(bubble);
          });
          detail.append(stream);
        }
      } else if (activeTab === "terminal") {
        // === Tab 2: 🖥️ IDE 沉浸式终端控制台 ===
        if (!activeRun) {
          const diagText = this.buildNoRunDiagnosticText(job, issue);
          const isWaiting = issue.status === "todo" || issue.phase === "queued" || issue.phase === "waiting_members";
          const termContainer = document.createElement("div");
          termContainer.className = "ma-terminal-block";
          termContainer.style.margin = "0";

          const termBar = document.createElement("div");
          termBar.className = "ma-terminal-summary";
          termBar.style.display = "flex";
          termBar.style.justifyContent = "space-between";
          termBar.style.alignItems = "center";

          const summaryText = document.createElement("span");
          summaryText.className = "ma-terminal-summary-text";
          summaryText.textContent = `${isWaiting ? "⏳ 等待执行器认领" : "⚠️ 调度与生命周期诊断"} · Job: ${job.id} · Issue: ${issue.id} · 阶段: ${issue.phase || issue.status || "-"}`;

          const copyBtn = document.createElement("button");
          copyBtn.type = "button";
          copyBtn.className = "btn btn-secondary btn-xs";
          copyBtn.textContent = "📋 复制诊断信息";
          copyBtn.onclick = async () => {
            if (typeof this.copyToClipboard === "function") {
              const ok = await this.copyToClipboard(diagText);
              if (ok && typeof this.showNotification === "function") {
                this.showNotification("调度诊断信息已复制到剪贴板", "success");
              }
            }
          };
          termBar.append(summaryText, copyBtn);

          const pre = document.createElement("pre");
          pre.className = "ma-agent-terminal";
          pre.style.maxHeight = "460px";
          pre.textContent = diagText;

          termContainer.append(termBar, pre);
          detail.innerHTML = "";
          detail.append(termContainer);
        } else {
          const termContainer = document.createElement("div");
          termContainer.className = "ma-terminal-block";
          termContainer.style.margin = "0";

          // If this issue has multiple attempts/runs, render the round history bar
          const journey = this.getMultiRoundJourney(job, issue);

          // Tier 1: 业务推进轮次时间线 (Workflow Rounds Stepper)
          // 针对小队长角色等多轮推进阶段呈现
          if (issue.kind === "squad_leader" && journey.length > 1) {
            const stepper = document.createElement("div");
            stepper.className = "ma-round-stepper";

            const stepLabel = document.createElement("span");
            stepLabel.style.cssText = "font-size: 11.5px; font-weight: 700; color: var(--text-primary); margin-right: 4px; white-space: nowrap;";
            stepLabel.textContent = "👑 队长业务推进轮次:";
            stepper.append(stepLabel);

            journey.forEach((step, sIdx) => {
              if (sIdx > 0) {
                const conn = document.createElement("span");
                conn.className = "ma-round-connector";
                conn.textContent = "──>";
                stepper.append(conn);
              }

              const isCurrent = step.issueId === issue.id;
              const stepBtn = document.createElement("button");
              stepBtn.type = "button";
              stepBtn.className = `ma-round-step ${isCurrent ? "active" : ""}`;

              const stepStatus = step.status === "done" ? "🟢" : (step.status === "in_progress" ? "🔵" : (step.status === "failed" ? "🔴" : "⏳"));
              const retryBadge = step.runs.length > 1 ? `<span style="font-size: 10px; background: rgba(245, 158, 11, 0.2); color: #f59e0b; padding: 1px 4px; border-radius: 3px; margin-left: 4px;">(${step.runs.length}次尝试)</span>` : "";

              stepBtn.innerHTML = `<span>${stepStatus}</span> <span>${this.escape(step.stageLabel)}</span>${retryBadge}`;
              stepBtn.title = `阶段: ${step.title} | 状态: ${step.status} | 运行次数: ${step.runs.length}`;
              stepBtn.onclick = () => {
                this.multiAgentDetailID = step.issueId;
                this.multiAgentSelectedRunID = null;
                this.renderMultiAgentDetail(true);
              };
              stepper.append(stepBtn);
            });
            termContainer.append(stepper);
          }

          if (isSquadRoot && runs.length > 1) {
            const switcher = document.createElement("div");
            switcher.className = "ma-terminal-round-switcher";
            switcher.style.cssText = "display: flex; gap: 6px; align-items: center; margin-bottom: 10px; flex-wrap: wrap; padding: 6px 10px; background: rgba(99, 102, 241, 0.06); border: 1px solid rgba(99, 102, 241, 0.18); border-radius: 6px;";

            const label = document.createElement("span");
            label.style.cssText = "font-size: 11.5px; font-weight: 700; color: var(--text-primary); margin-right: 4px;";
            label.textContent = "⏱️ 小队各阶段执行历史:";
            switcher.append(label);

            runs.forEach((r, idx) => {
              const isSelected = r.id === activeRun.id;
              const rBtn = document.createElement("button");
              rBtn.type = "button";
              rBtn.className = `btn btn-xs ${isSelected ? "btn-primary" : "btn-secondary"}`;
              rBtn.style.cssText = `padding: 2px 8px; font-size: 11px; display: inline-flex; align-items: center; gap: 4px; ${isSelected ? "font-weight: 700;" : ""}`;
              const statusSymbol = r.status === "running" ? "🟢" : (r.status === "failed" ? "🔴" : (r.status === "timed_out" ? "⏰" : (r.status === "cancelled" ? "⚪" : "✅")));
              const statusText = r.status === "running" ? "运行中" : (r.status === "failed" ? "失败" : (r.status === "timed_out" ? "超时" : (r.status === "cancelled" ? "已取消" : "成功")));
              const stageIssue = job.issues.find(i => i.id === r.issue_id);
              const stageAgent = stageIssue ? (job.config?.agents?.find(a => a.id === stageIssue.agent_id)?.name || stageIssue.agent_id) : "";
              const stageRole = stageIssue ? (stageIssue.kind === "squad_leader" ? "队长" : "队员") : "";
              const stageLabel = stageIssue ? ` [${stageRole} · ${stageAgent}]` : "";
              rBtn.innerHTML = `<span>${statusSymbol}</span> <span>第 ${idx + 1} 轮${stageLabel} (${statusText})</span>`;
              rBtn.title = `Run ID: ${r.id} | 阶段: ${stageIssue ? stageIssue.title : "阶段任务"} | 开始时间: ${new Date(r.started_at).toLocaleTimeString()}`;
              rBtn.onclick = () => {
                this.multiAgentSelectedRunID = r.id;
                this.multiAgentUserSelectedRun = true;
                this.renderMultiAgentDetail(true);
              };
              switcher.append(rBtn);
            });
            termContainer.append(switcher);
          } else if (!isSquadRoot && runs.length > 1) {
            // Tier 2: 单阶段执行尝试与错误重试 (Execution Attempts & Retries)
            const attemptBar = document.createElement("div");
            attemptBar.className = "ma-attempt-bar";

            const barLabel = document.createElement("span");
            barLabel.style.cssText = "font-weight: 600; color: var(--text-primary); margin-right: 6px; white-space: nowrap;";
            barLabel.textContent = `🔁 单阶段执行尝试与错误重试 (共 ${runs.length} 次):`;
            attemptBar.append(barLabel);

            runs.forEach((r, idx) => {
              const isSelected = r.id === activeRun.id;
              const pill = document.createElement("button");
              pill.type = "button";
              const isRetry = idx > 0;
              const statusClass = r.status === "failed" ? "failed" : (r.status === "running" ? "running" : (r.status === "timed_out" ? "timed_out" : (r.status === "cancelled" ? "cancelled" : "success")));
              pill.className = `ma-attempt-pill ${statusClass} ${isSelected ? "active" : ""}`;

              const icon = r.status === "running" ? "🔵" : (r.status === "failed" ? "🔴" : (r.status === "timed_out" ? "⏰" : (r.status === "cancelled" ? "⚪" : "🟢")));
              const attemptName = isRetry ? `重试 Attempt #${idx + 1}` : `首次 Attempt #1`;
              const statusDesc = r.status === "running" ? "运行中" : (r.status === "failed" ? "失败" : (r.status === "timed_out" ? "超时" : (r.status === "cancelled" ? "已取消" : "成功")));
              const timeStr = r.started_at ? new Date(r.started_at).toLocaleTimeString() : "";

              pill.innerHTML = `<span>${icon}</span> <span>${attemptName} (${statusDesc}${timeStr ? ` · ${timeStr}` : ""})</span>`;
              pill.title = `Run ID: ${r.id} | 状态: ${r.status} | 开始时间: ${r.started_at || "未知"}${isRetry ? " [系统因前次异常自动重试]" : " [首次启动]"}`;
              pill.onclick = () => {
                this.multiAgentSelectedRunID = r.id;
                this.multiAgentUserSelectedRun = true;
                this.renderMultiAgentDetail(true);
              };
              attemptBar.append(pill);
            });
            termContainer.append(attemptBar);
          }

          if (isSquadRoot && activeRun) {
            const curStage = job.issues.find(i => i.id === activeRun.issue_id);
            const curAgent = curStage ? (job.config?.agents?.find(a => a.id === curStage.agent_id)?.name || curStage.agent_id) : "智能体";
            const curRole = curStage ? (curStage.kind === "squad_leader" ? "队长" : "队员") : "阶段";
            const curTitle = curStage?.title || "阶段任务";

            const banner = document.createElement("div");
            banner.className = "ma-squad-console-banner";
            banner.style.cssText = "display: flex; align-items: center; justify-content: space-between; padding: 8px 12px; margin-bottom: 10px; background: rgba(99, 102, 241, 0.08); border-left: 3px solid #6366f1; border-radius: 4px; font-size: 11.5px;";

            const bannerText = document.createElement("div");
            bannerText.innerHTML = `🌐 <strong>小队全局聚合控制台</strong>：根任务为流程总容器。当前正在查看子阶段 <strong>[${curRole} · ${curAgent}] ${this.escape(curTitle)}</strong> 的执行输出。`;

            if (curStage) {
              const jumpBtn = document.createElement("button");
              jumpBtn.type = "button";
              jumpBtn.className = "btn btn-xs btn-outline-primary";
              jumpBtn.style.cssText = "padding: 2px 8px; font-size: 11px; white-space: nowrap; margin-left: 10px; cursor: pointer;";
              jumpBtn.textContent = "🔍 查看该子阶段节点";
              jumpBtn.onclick = () => {
                this.multiAgentDetailID = curStage.id;
                this.multiAgentSelectedRunID = activeRun.id;
                this.renderMultiAgentDetail(true);
              };
              banner.append(bannerText, jumpBtn);
            } else {
              banner.append(bannerText);
            }
            termContainer.append(banner);
          }

          const termBar = document.createElement("div");
          termBar.className = "ma-terminal-summary";
          termBar.style.display = "flex";
          termBar.style.justifyContent = "space-between";
          termBar.style.alignItems = "center";

          const isRunning = activeRun.status === "running";
          const statusIcon = isRunning ? "🟢 正在执行" : (activeRun.status === "failed" ? "🔴 执行失败" : (activeRun.status === "timed_out" ? "⏰ 执行超时" : (activeRun.status === "cancelled" ? "⚪ 已取消" : "⚪ 已完成")));
          const runIdx = runs.findIndex(r => r.id === activeRun.id);
          const isRetry = runIdx > 0;
          const attemptText = runs.length > 1 ? (isSquadRoot ? `第 ${runIdx + 1} 阶段 · ` : (isRetry ? `重试 Attempt #${runIdx + 1} · ` : `首次 Attempt #1 · `)) : "";
          const summaryText = document.createElement("span");
          summaryText.className = "ma-terminal-summary-text";
          summaryText.textContent = `${statusIcon} · ${attemptText}${activeRun.id} · 环境: ${activeRun.runtime_id || "本地"}`;

          const actions = document.createElement("div");
          actions.style.display = "flex";
          actions.style.gap = "6px";
          actions.style.alignItems = "center";

          // 提取控制台中下发的提示词块
          const extractedPrompt = this.extractDispatchedPrompt(activeRun.output, issue, job);

          if (extractedPrompt) {
            const copyPromptBtn = document.createElement("button");
            copyPromptBtn.className = "btn btn-secondary btn-xs";
            copyPromptBtn.textContent = "📑 复制下发提示词";
            copyPromptBtn.title = "一键复制下发给 Agent 的 Prompt 提示词";
            copyPromptBtn.onclick = async () => {
              const ok = await this.copyToClipboard(extractedPrompt);
              if (ok) {
                this.showNotification("下发提示词已复制到剪贴板", "success");
              }
            };
            actions.append(copyPromptBtn);
          }

          const copyBtn = document.createElement("button");
          copyBtn.className = "btn btn-secondary btn-xs";
          copyBtn.textContent = "📋 复制控制台";
          copyBtn.onclick = async () => {
            const ok = await this.copyToClipboard(activeRun.output || "");
            if (ok) {
              this.showNotification("控制台输出已复制到剪贴板", "success");
            }
          };
          actions.append(copyBtn);

          // 实时搜索过滤框
          const filterInput = document.createElement("input");
          filterInput.type = "text";
          filterInput.placeholder = "🔍 实时过滤关键行...";
          filterInput.className = "form-control";
          filterInput.style.cssText = "width: 140px; font-size: 11px; padding: 2px 6px; height: 24px; border-radius: 4px; display: inline-block;";
          filterInput.value = this.multiAgentTerminalFilter || "";
          filterInput.oninput = (e) => {
            this.multiAgentTerminalFilter = e.target.value.trim().toLowerCase();
            const rawOutput = activeRun.output ? activeRun.output : (isRunning ? "Agent 正在启动并执行任务，等待第一批输出..." : "本次运行无标准控制台输出。");
            this.applyTerminalFilter(pre, rawOutput);
          };
          actions.append(filterInput);

          // 异常关键行快速定位按钮
          const rawForErrCheck = String(activeRun.output || "");
          if (/(error|fail|panic|exception|fatal)/i.test(rawForErrCheck)) {
            const errJumpBtn = document.createElement("button");
            errJumpBtn.type = "button";
            errJumpBtn.className = "btn btn-secondary btn-xs";
            errJumpBtn.style.cssText = "padding: 2px 8px; font-size: 11px;";
            errJumpBtn.textContent = "⚠️ 筛选异常行";
            errJumpBtn.title = "仅筛选包含 error/fail/panic/exception/fatal 的关键日志行（再次点击还原）";
            errJumpBtn.onclick = () => {
              const lines = rawForErrCheck.split("\n");
              if (this.multiAgentTerminalFilter === "__errors__") {
                this.multiAgentTerminalFilter = "";
                filterInput.value = "";
                errJumpBtn.classList?.remove?.("active");
                this.applyTerminalFilter(pre, rawForErrCheck);
              } else {
                this.multiAgentTerminalFilter = "__errors__";
                filterInput.value = "";
                errJumpBtn.classList?.add?.("active");
                const errLines = lines.filter(l => /(error|fail|panic|exception|fatal)/i.test(l));
                pre.textContent = errLines.length > 0
                  ? `[⚠️ 已筛选异常行 (共 ${errLines.length} / ${lines.length} 行)]:\n\n` + errLines.join("\n")
                  : `[⚠️ 未匹配到异常行，共 ${lines.length} 行]`;
              }
            };
            actions.append(errJumpBtn);
          }

          // 最大化/全屏切换按钮
          const fullBtn = document.createElement("button");
          fullBtn.type = "button";
          fullBtn.className = "btn btn-secondary btn-xs";
          fullBtn.style.padding = "2px 8px";
          fullBtn.style.fontSize = "11px";
          fullBtn.id = "btn-toggle-terminal-fullscreen";
          fullBtn.textContent = this.multiAgentTerminalFullscreen ? "⛶ 还原" : "⛶ 最大化";
          fullBtn.title = this.multiAgentTerminalFullscreen ? "还原协同工作台分栏布局" : "铺满工作区查看实时控制台与推演日志";
          fullBtn.onclick = () => this.toggleTerminalFullscreen(termContainer, fullBtn);
          actions.append(fullBtn);

          termBar.append(summaryText, actions);

          if (extractedPrompt) {
            const promptDetails = document.createElement("details");
            promptDetails.style.cssText = "margin-bottom: 8px; border: 1px solid rgba(99, 102, 241, 0.25); background: rgba(99, 102, 241, 0.04); border-radius: 6px; padding: 6px 10px; font-size: 11.5px;";
            const isLeaderReview = issue.kind === "squad_leader" && Array.isArray(issue.dependencies) && issue.dependencies.length > 0;
            const reviewTag = isLeaderReview ? `<span style="margin-left: 6px; font-size: 10.5px; background: rgba(99, 102, 241, 0.15); color: #818cf8; padding: 1px 6px; border-radius: 3px;">复核轮次：汇聚下级交付报告</span>` : "";
            promptDetails.innerHTML = `
              <summary style="cursor: pointer; font-weight: 600; color: #818cf8; user-select: none; display: flex; align-items: center; justify-content: space-between;">
                <span>📑 查看当前下发给 Agent 的提示词与上下文 (Prompt)${reviewTag}</span>
                <span style="font-size: 10px; color: var(--text-dim);">点击折叠/展开</span>
              </summary>
              <pre style="margin-top: 8px; margin-bottom: 0; padding: 8px; background: var(--bg-elevated); color: var(--text-main); border-radius: 4px; font-size: 11.5px; line-height: 1.45; white-space: pre-wrap; word-break: break-all; max-height: 240px; overflow-y: auto;">${this.escape(extractedPrompt)}</pre>
            `;
            termContainer.append(promptDetails);
          }

          const pre = document.createElement("pre");
          pre.className = "ma-agent-terminal";
          pre.style.maxHeight = "460px";
          const rawTerminalText = activeRun.output ? activeRun.output : (isRunning ? "Agent 正在启动并执行任务，等待第一批输出..." : "本次运行无标准控制台输出。");
          this.applyTerminalFilter(pre, rawTerminalText);

          const scrollHint = document.createElement("button");
          scrollHint.type = "button";
          scrollHint.className = "ma-terminal-scroll-hint";
          scrollHint.innerHTML = "<span>⬇️ 自动滚屏已暂停 (点击回到底部)</span>";
          scrollHint.onclick = () => {
            pre.scrollTop = pre.scrollHeight;
            scrollHint.style.display = "none";
          };

          pre.onscroll = () => {
            const isAtBottom = (pre.scrollHeight - pre.scrollTop - pre.clientHeight) <= 40;
            if (isAtBottom) {
              scrollHint.style.display = "none";
            } else if (isRunning) {
              scrollHint.style.display = "inline-flex";
            }
          };

          if (this.multiAgentTerminalFullscreen) {
            termContainer.classList.add("fullscreen");
          }

          // Bottom audit badge
          const auditFooter = document.createElement("div");
          auditFooter.style.cssText = "padding: 8px 12px; background: var(--bg-secondary); border-top: 1px solid var(--border-color); font-size: 11px; display: flex; justify-content: space-between; align-items: center;";
          const cleanLabel = activeRun.cleanup_status === "cleaned" ? "🧹 宿主机任务目录已安全回收 (无残留)" : (activeRun.cleanup_status === "cleaning" ? "⏳ 正在回收临时任务目录..." : (activeRun.cleanup_status === "cleanup_failed" ? "⚠️ 目录回收告警: " + (activeRun.cleanup_error || "") : ""));
          auditFooter.innerHTML = `<span>Token 消耗: <strong>${activeRun.usage?.total_tokens || "未提供"}</strong></span> <span style="color: ${activeRun.cleanup_status === 'cleaned' ? '#059669' : '#d97706'};">${cleanLabel}</span>`;

          const runTimingStrip = typeof this.buildRunTimingStrip === "function" ? this.buildRunTimingStrip(activeRun) : null;
          if (runTimingStrip) {
            termContainer.append(termBar, runTimingStrip, pre, scrollHint, auditFooter);
          } else {
            termContainer.append(termBar, pre, scrollHint, auditFooter);
          }
          detail.append(termContainer);

          requestAnimationFrame(() => {
            pre.scrollTop = pre.scrollHeight;
          });
        }
      } else if (activeTab === "evidence") {
        // === Tab 3: 🔍 权威证据库矩阵 ===
        if (!evidence.length) {
          detail.innerHTML = `<div class="ma-empty">暂无登记证据</div>`;
        } else {
          // Evidence Filter
          const filterBar = document.createElement("div");
          filterBar.style.cssText = "display: flex; gap: 6px; margin-bottom: 12px;";
          const curFilter = this.multiAgentEvidenceFilter || "all";
          [
            { id: "all", label: `全部证据 (${evidence.length})` },
            { id: "verified", label: `已核验权威来源 (${evidence.filter(e => e.verified).length})` },
            { id: "reported", label: `待核验/客户端上报 (${evidence.filter(e => !e.verified).length})` }
          ].forEach(f => {
            const btn = document.createElement("button");
            btn.className = "btn btn-sm " + (curFilter === f.id ? "btn-primary" : "btn-secondary");
            btn.textContent = f.label;
            btn.onclick = () => {
              this.multiAgentEvidenceFilter = f.id;
              this.renderMultiAgentDetail(true);
            };
            filterBar.append(btn);
          });
          detail.append(filterBar);

          const filteredEvidence = evidence.filter(item => {
            if (curFilter === "verified") return item.verified;
            if (curFilter === "reported") return !item.verified;
            return true;
          });

          const grid = document.createElement("div");
          grid.className = "ma-evidence-grid";
          filteredEvidence.forEach(item => {
            const isTarget = item.id === this.currentPeekEvidenceID;
            const card = document.createElement("div");
            card.className = "ma-evidence-item ma-evidence-card" + (isTarget ? " active" : "");
            card.dataset.evidenceId = item.id;
            if (isTarget) {
              card.style.borderColor = "#38bdf8";
              card.style.boxShadow = "0 0 0 2px rgba(56, 189, 248, 0.25)";
            }

            const header = document.createElement("div");
            header.className = "ma-evidence-header";

            const left = document.createElement("div");
            left.style.display = "flex";
            left.style.gap = "6px";
            left.style.alignItems = "center";

            const verBadge = document.createElement("span");
            verBadge.className = "ma-badge-pill";
            if (item.verified) {
              verBadge.style.background = "rgba(16, 185, 129, 0.15)";
              verBadge.style.color = "#059669";
              verBadge.textContent = "✅ 已核验权威来源";
            } else {
              verBadge.style.background = "rgba(245, 158, 11, 0.15)";
              verBadge.style.color = "#d97706";
              verBadge.textContent = "⚠️ 待核验来源";
            }

            const pathSpan = document.createElement("strong");
            pathSpan.textContent = `${item.file}:${item.line_start}-${item.line_end}`;
            left.append(verBadge, pathSpan);

            const right = document.createElement("span");
            right.style.fontSize = "11px";
            right.style.color = "var(--text-muted)";
            right.textContent = `ID: ${item.id}`;

            header.append(left, right);

            const codePre = document.createElement("pre");
            codePre.className = "ma-evidence-code";
            codePre.textContent = item.content;

            card.append(header, codePre);
            grid.append(card);
          });
          detail.append(grid);
        }
      } else if (activeTab === "findings") {
        // === Tab 4: 📋 阶段诊断报告与记忆 ===
        const findingsWrap = document.createElement("div");
        findingsWrap.style.display = "flex";
        findingsWrap.style.flexDirection = "column";
        findingsWrap.style.gap = "14px";

        // Summary Report
        if (issue.result) {
          const res = issue.result;
          const agent = job.config?.agents?.find(a => a.id === issue.agent_id);
          const agentName = agent?.name || issue.agent_id || "阶段执行专家";
          const isLeader = issue.kind === "squad_leader";

          const repCard = document.createElement("div");
          repCard.className = "card";
          repCard.style.cssText = "box-shadow: 0 1px 3px rgba(0,0,0,0.06);";

          const header = document.createElement("div");
          header.className = "card-header";
          header.style.cssText = "display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 8px; padding: 10px 14px;";

          const leftTitle = document.createElement("div");
          leftTitle.style.cssText = "display: flex; align-items: center; gap: 8px;";
          const isSoloIssue = typeof this.isSoloJob === "function" ? this.isSoloJob(job) : (job.kind === "solo" || job.execution_mode === "direct");
          const h5 = text("h5", isSoloIssue ? "📋 独立专家交付报告" : (job.kind === "squad" ? `📋 ${isLeader ? "小队交付报告" : "阶段诊断详细报告"}` : `📋 分析结论报告 (${res.verdict || "结果"})`));
          h5.style.margin = "0";
          leftTitle.append(h5);

          if (res.root_cause_component) {
            const rcBadge = document.createElement("span");
            rcBadge.style.cssText = "background: rgba(239, 68, 68, 0.12); color: #dc2626; padding: 2px 8px; border-radius: 4px; font-weight: 600; font-size: 11px;";
            rcBadge.textContent = `🎯 根因组件: ${res.root_cause_component}`;
            leftTitle.append(rcBadge);
          }
          header.append(leftTitle);

          const copyBtn = document.createElement("button");
          copyBtn.type = "button";
          copyBtn.className = "btn btn-secondary btn-xs";
          copyBtn.style.cssText = "padding: 2px 8px; font-size: 11px;";
          copyBtn.textContent = "📋 复制阶段报告";
          copyBtn.onclick = async () => {
            const textToCopy = res.report || res.summary || "";
            const ok = await this.copyToClipboard(textToCopy);
            if (ok) {
              this.showNotification("阶段诊断报告已复制到剪贴板", "success");
            }
          };
          header.append(copyBtn);
          repCard.append(header);

          const body = document.createElement("div");
          body.className = "card-body";
          body.style.cssText = "padding: 14px;";

          // Executive Summary Callout
          const execSummary = res.summary || "";
          if (execSummary) {
            const summaryBox = document.createElement("div");
            summaryBox.style.cssText = "padding: 10px 12px; background: rgba(14, 165, 233, 0.06); border-left: 4px solid #0ea5e9; border-radius: 4px; margin-bottom: 14px;";
            summaryBox.innerHTML = `
              <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 4px; flex-wrap: wrap; gap: 6px;">
                <div style="font-size: 11.5px; color: var(--text-muted); font-weight: 500;">
                  执笔者: <strong>${this.escape(agentName)}</strong> · 角色: <strong>${isSoloIssue ? "⚡ 独立专家" : (isLeader ? "👑 队长" : "队员")}</strong>
                </div>
                <span style="font-size: 11px; color: var(--text-dim);">完成: ${issue.completed_at ? new Date(issue.completed_at).toLocaleString() : "-"}</span>
              </div>
              <div style="font-size: 13px; font-weight: 600; color: var(--text-primary); line-height: 1.5;">${this.escape(execSummary)}</div>
            `;
            body.append(summaryBox);
          }

          // Full Markdown Report Content
          const reportText = res.report || (execSummary ? "" : "未提供详细阶段报告");
          if (reportText) {
            const reportWrap = document.createElement("div");
            reportWrap.className = "ma-stage-report-markdown";
            reportWrap.style.cssText = "font-size: 13px; line-height: 1.65; color: var(--text-primary);";
            reportWrap.innerHTML = typeof this.formatMarkdown === "function" ? this.formatMarkdown(reportText) : `<pre style="white-space: pre-wrap; margin: 0;">${this.escape(reportText)}</pre>`;
            body.append(reportWrap);
          }

          repCard.append(body);
          findingsWrap.append(repCard);
        }

        // Memory Scratchpad
        if (issue.memory) {
          const memCard = document.createElement("details");
          memCard.className = "card";
          memCard.style.padding = "10px 14px";
          memCard.append(text("summary", `🧠 查看持久化执行记忆 (Memory Rev ${issue.memory_revision})`));
          const memory = text("pre", issue.memory); memory.style.whiteSpace = "pre-wrap"; memCard.append(memory);
          findingsWrap.append(memCard);
        }

        if (!issue.result && !issue.memory) {
          findingsWrap.append(text("div", job.kind === "squad" ? "当前阶段尚未输出交付结果。" : "当前任务尚未输出诊断结论或分析记忆。"));
        }
        detail.append(findingsWrap);
      } else if (activeTab === "audit") {
        // === Tab 5: 📜 执行审计与目录 ===
        if (!runs.length) {
          detail.innerHTML = `<div class="ma-empty">暂无执行运行记录</div>`;
        } else {
          const auditList = document.createElement("div");
          runs.forEach((run, idx) => {
            const card = document.createElement("div");
            card.className = "ma-run-audit-item";

            const head = document.createElement("div");
            head.className = "ma-run-audit-header";
            head.style.display = "flex";
            head.style.justifyContent = "space-between";
            head.style.alignItems = "center";

            const headLeft = document.createElement("div");
            headLeft.style.display = "flex";
            headLeft.style.alignItems = "center";
            headLeft.style.gap = "8px";

            const runTitle = document.createElement("strong");
            runTitle.textContent = `Attempt #${idx + 1} (${run.id})`;

            const runStatus = document.createElement("span");
            runStatus.className = "ma-badge-pill";
            runStatus.textContent = run.status === "running" ? "🟢 运行中" : (run.status === "failed" ? "🔴 失败" : "⚪ 已结束");
            headLeft.append(runTitle, runStatus);

            const jumpBtn = document.createElement("button");
            jumpBtn.type = "button";
            jumpBtn.className = "btn btn-secondary btn-xs";
            jumpBtn.style.padding = "2px 8px";
            jumpBtn.style.fontSize = "11px";
            jumpBtn.textContent = "🖥️ 在控制台中查看此轮";
            jumpBtn.onclick = () => {
              this.multiAgentSelectedRunID = run.id;
              this.switchMultiAgentInspectorTab("terminal", true);
            };

            head.append(headLeft, jumpBtn);

            const details = document.createElement("div");
            details.style.cssText = "display: grid; grid-template-columns: repeat(auto-fit, minmax(200px, 1fr)); gap: 8px; font-size: 12px; margin-top: 8px;";
            const modelDesc = (run.resolved_model_name || run.resolved_model_id) ? `<div>解析模型: <strong>${this.escape(run.resolved_model_name || run.resolved_model_id)}</strong></div>` : "";
            details.innerHTML = `
              <div>执行环境: <strong>${run.runtime_id || "本地"}</strong></div>
              ${modelDesc}
              <div>执行实例: <strong>${run.execution_instance_id || "无"}</strong></div>
              <div>Token 消耗: <strong>${run.usage?.total_tokens || "无记录"}</strong></div>
              <div>目录回收: <strong style="color: ${run.cleanup_status === 'cleaned' ? '#059669' : '#d97706'}">${run.cleanup_status === 'cleaned' ? '🧹 已安全清理' : run.cleanup_status}</strong></div>
            `;

            card.append(head, details);
            const auditTimingStrip = typeof this.buildRunTimingStrip === "function" ? this.buildRunTimingStrip(run) : null;
            if (auditTimingStrip) card.append(auditTimingStrip);

            if (run.output) {
              const logDetails = document.createElement("details");
              logDetails.style.cssText = "margin-top: 10px; background: rgba(0,0,0,0.03); border: 1px solid var(--border-color); border-radius: 4px; padding: 6px 10px;";
              const summary = document.createElement("summary");
              summary.style.cssText = "cursor: pointer; font-size: 12px; font-weight: 600; color: var(--text-primary);";
              summary.textContent = `📜 查看第 ${idx + 1} 轮执行控制台日志 (${(run.output.length / 1024).toFixed(1)} KB / 2 MB)`;
              const pre = document.createElement("pre");
              pre.style.cssText = "margin-top: 8px; max-height: 260px; overflow-y: auto; font-size: 11.5px; background: var(--bg-tertiary); padding: 8px; border-radius: 4px; white-space: pre-wrap; font-family: var(--font-mono, monospace);";
              pre.textContent = run.output;
              logDetails.append(summary, pre);
              card.append(logDetails);
            } else {
              const emptyOutput = document.createElement("div");
              emptyOutput.style.cssText = "margin-top: 8px; font-size: 11.5px; color: var(--text-dim); font-style: italic;";
              emptyOutput.textContent = run.status === "running" ? "⏳ 正在执行中，等待输出..." : "本次执行无控制台日志输出";
              card.append(emptyOutput);
            }

            auditList.append(card);
          });
          detail.append(auditList);
          this.renderContextOperationVerification(detail, job, issue);
        }
      }

      if (job.kind === "squad") {
        if (typeof this.syncUnifiedSquadComposerDraft === "function") {
          this.syncUnifiedSquadComposerDraft(job, issue);
        }
        if (typeof this.syncUnifiedSquadComposerState === "function") {
          this.syncUnifiedSquadComposerState();
        }
      }
    },

    async cancelMultiAgentJob() {
      if (!this.multiAgentJob) return;
      if (!this.canManageMultiAgentJob(this.multiAgentJob)) {
        this.showNotification("仅管理员和任务创建者可以停止任务。", "warning");
        return;
      }
      try { await this.multiAgentRequest(`jobs/${this.multiAgentJob.id}/cancel`, "POST", {}); await this.selectMultiAgentJob(this.multiAgentJob.id); }
      catch (error) { this.showNotification(error.message, "danger"); }
    },

    async retryMultiAgentIssue(id) {
      try { await this.multiAgentRequest(`jobs/${this.multiAgentJob.id}/retry/${id}`, "POST", {}); await this.selectMultiAgentJob(this.multiAgentJob.id); }
      catch (error) { this.showNotification(error.message, "danger"); }
    },

    async openMultiAgentAdmin() {
      return this.navigateMultiAgentTab("multi-agent-admin");
    },

    async ensureMultiAgentConfig(force = false) {
      if (!this.currentUser) return null;
      const owner = this.currentUser.username;
      if (!force && this.multiAgentConfig && (!this.multiAgentConfigDirty || this.multiAgentConfigOwner === owner)) {
        return this.multiAgentConfig;
      }
      if (this._ensureConfigPromise && !force) {
        return this._ensureConfigPromise;
      }
      this._ensureConfigPromise = (async () => {
        try {
          const config = await this.multiAgentRequest("config");
          if (!this.currentUser || this.currentUser.username !== owner) return null;
          if (!this.multiAgentConfigDirty || force || this.multiAgentConfigOwner !== owner) {
            this.multiAgentConfig = config;
            this.multiAgentConfigDirty = false;
            this.multiAgentConfigOwner = owner;
          }
          if (this.multiAgentConfig) {
            this.multiAgentConfig.squads ||= [];
            this.multiAgentConfig.skills ||= [];
            this.multiAgentConfig.agents ||= [];
            this.multiAgentConfig.bindings ||= [];
          }
          return this.multiAgentConfig;
        } catch (error) {
          if (!this.multiAgentConfig) {
            this.multiAgentConfig = { squads: [], skills: [], agents: [], bindings: [] };
            this.multiAgentConfigOwner = owner;
          }
          return this.multiAgentConfig;
        } finally {
          this._ensureConfigPromise = null;
        }
      })();
      return this._ensureConfigPromise;
    },

    async loadMultiAgentAdmin() {
      try {
        const owner = this.currentUser ? this.currentUser.username : "";
        if (!this.multiAgentConfigDirty || this.multiAgentConfigOwner !== owner) {
          await this.ensureMultiAgentConfig(true);
        } else {
          await this.ensureMultiAgentConfig(false);
        }
        if (!this.currentUser || this.currentUser.username !== owner) return;
        el("ma-admin-message").textContent = "";
        this.renderMultiAgentConfig();
        this.applyConfigurationPermissions?.();
        this.switchMultiAgentAdminTab(this.activeMultiAgentAdminTab || "agents");
        this.closeMultiAgentExpertEditor();
        await this.refreshMultiAgentRuntimes();
      } catch (error) { this.showNotification(error.message, "danger"); }
    },

    async loadSkillsTab() {
      try {
        const owner = this.currentUser ? this.currentUser.username : "";
        if (!this.multiAgentConfigDirty || this.multiAgentConfigOwner !== owner) {
          await this.ensureMultiAgentConfig(true);
        } else {
          await this.ensureMultiAgentConfig(false);
        }
        if (!this.currentUser || this.currentUser.username !== owner) return;
        this.applyConfigurationPermissions?.();
        this.renderMultiAgentSkills();
        this.refreshSkillTelemetry();
        await this.refreshMultiAgentRuntimes?.().catch?.(() => {});
      } catch (error) {
        if (typeof this.showNotification === "function") this.showNotification(error.message, "danger");
      }
    },

    switchMultiAgentAdminTab(tab) {
      if (tab === "runtimes") {
        if (typeof this.switchTab === "function") {
          return this.switchTab("runtimes");
        }
      }
      if (tab === "skills") {
        if (typeof this.switchTab === "function") {
          return this.switchTab("skills");
        }
      }
      if (tab === "squads") {
        if (typeof this.switchTab === "function") {
          return this.switchTab("squad-tasks");
        }
      }
      if (!["agents", "bindings"].includes(tab)) tab = "agents";
      this.activeMultiAgentAdminTab = tab;
      clearTimeout(this.squadTaskTimer);
      if (tab === "agents" && this.multiAgentConfig) this.renderMultiAgentExpertList();
      ["agents", "bindings"].forEach(name => {
        const active = name === tab;
        const panel = el("ma-panel-" + name);
        if (panel) panel.hidden = !active;
        const control = el("ma-tab-" + name);
        if (control) {
          control.classList.toggle("btn-primary", active); control.classList.toggle("btn-secondary", !active);
          if (typeof control.setAttribute === "function") control.setAttribute("aria-selected", String(active));
        }
      });
      if (this.activeTab === "ai-center" && typeof this.setPageBreadcrumb === "function") {
        this.setPageBreadcrumb(["Agent 与协作", tab === "bindings" ? "全局治理与配额" : "Agent 专家"]);
      }
    },

    captureMultiAgentPolicy() {
      const cfg = this.multiAgentConfig;
      if (!cfg) return;
      const queueEl = el("ma-queue-timeout");
      if (queueEl && queueEl.value) cfg.queue_timeout_sec = Number(queueEl.value);
      const apQuotaEl = el("ma-max-concurrent-autopilot-runs");
      if (apQuotaEl && apQuotaEl.value) cfg.max_concurrent_autopilot_runs = Number(apQuotaEl.value);
      if (el("ma-global-max-running-jobs")) cfg.global_max_running_jobs = Number(el("ma-global-max-running-jobs").value || 50);
      if (el("ma-global-max-queued-jobs")) {
        const rawQ = String(el("ma-global-max-queued-jobs").value ?? "").trim();
        cfg.global_max_queued_jobs = rawQ === "" ? 150 : Math.max(0, Number(rawQ) || 0);
      }
      if (el("ma-owner-max-active-jobs")) cfg.owner_max_active_jobs = Number(el("ma-owner-max-active-jobs").value || 64);
      if (el("ma-builtin-max-concurrency")) cfg.builtin_max_concurrency = Number(el("ma-builtin-max-concurrency").value || 16);
      if (el("ma-model-proxy-max-queue")) cfg.model_proxy_max_queue = Number(el("ma-model-proxy-max-queue").value || 512);
      if (el("ma-throttle-wait-timeout-sec")) cfg.throttle_wait_timeout_sec = Number(el("ma-throttle-wait-timeout-sec").value || 1800);
      if (el("ma-budget-calls")) cfg.inference_budget = {
        max_calls: Number(el("ma-budget-calls").value || 512),
        max_input_tokens: Number(el("ma-budget-input").value || 16000000),
        max_output_tokens: Number(el("ma-budget-output").value || 4000000),
        max_cost_microusd: Number(el("ma-budget-cost").value || 0)
      };
      if (el("ma-agent-timeout")) cfg.agent_timeout_sec = Number(el("ma-agent-timeout").value || 7200);
      if (el("ma-job-timeout")) cfg.job_timeout_hours = Number(el("ma-job-timeout").value || 12);
      if (el("ma-tool-scanning-max")) cfg.tool_budget_scanning_max = Number(el("ma-tool-scanning-max").value || 30);
      if (el("ma-tool-metadata-max")) cfg.tool_budget_metadata_max = Number(el("ma-tool-metadata-max").value || 50);
      if (el("ma-tool-collab-max")) cfg.tool_budget_collaboration_max = Number(el("ma-tool-collab-max").value || 15);
      if (el("ma-max-evidence")) cfg.max_evidence_per_job = Number(el("ma-max-evidence").value || 1000);
      if (el("ma-data-access-mode")) {
        const modeVal = String(el("ma-data-access-mode").value || "auto").trim().toLowerCase();
        cfg.data_access_mode = (modeVal === "remote_only" || modeVal === "prefetch") ? modeVal : "auto";
      }
      if (el("ma-log-prefetch-single-file-mb")) {
        const rawSingle = String(el("ma-log-prefetch-single-file-mb").value ?? "").trim();
        cfg.max_prefetch_single_file_mb = rawSingle === "" ? 0 : Math.max(0, Number(rawSingle) || 0);
      }
      if (el("ma-log-prefetch-total-mb")) {
        const rawTotal = String(el("ma-log-prefetch-total-mb").value ?? "").trim();
        cfg.max_prefetch_total_mb = rawTotal === "" ? 0 : Math.max(0, Number(rawTotal) || 0);
      }
      if (el("ma-react-max-steps")) {
        cfg.react_policy = {
          max_steps_per_slice: Number(el("ma-react-max-steps").value || 20),
          soft_deadline_warn_steps: Number(el("ma-react-soft-deadline").value || 2),
          max_parallel_tools: Number(el("ma-react-max-parallel").value || 4),
          loop_guard_max_duplicates: Number(el("ma-react-loop-dup").value || 2),
          loop_guard_max_zero_hits: Number(el("ma-react-loop-zero").value || 4),
          obs_mask_hot_turns: Number(el("ma-react-obs-hot").value || 3),
          obs_mask_threshold_bytes: Number(el("ma-react-obs-threshold").value || 1500),
          compaction_watermark_pct: Number(el("ma-react-watermark").value || 80),
          in_loop_validation_retries: Number(el("ma-react-validation-retries").value || 2)
        };
      }
      if (el("ma-rp-style")) {
        const rp = {};
        const styleVal = String(el("ma-rp-style").value || "").trim();
        const sumGuide = String(el("ma-rp-summary-guidance")?.value || "").trim();
        const sumMax = Number(el("ma-rp-summary-max-chars")?.value || 0);
        const soloOverride = String(el("ma-rp-solo-override")?.value || "").trim();
        const soloTpl = String(el("ma-rp-solo-template")?.value || "").trim();
        const squadStyle = String(el("ma-rp-squad-leader-style")?.value || "").trim();
        const squadLeaderTpl = String(el("ma-rp-squad-leader-template")?.value || "").trim();
        const squadMemberTpl = String(el("ma-rp-squad-member-template")?.value || "").trim();
        if (styleVal) rp.style_instructions = styleVal;
        if (sumGuide) rp.summary_guidance = sumGuide;
        if (Number.isFinite(sumMax) && sumMax > 0) rp.summary_max_chars = Math.round(sumMax);
        if (soloOverride) rp.solo_prompt_override = soloOverride;
        if (soloTpl) rp.solo_report_template = soloTpl;
        if (squadStyle) rp.squad_leader_style = squadStyle;
        if (squadLeaderTpl) rp.squad_leader_template = squadLeaderTpl;
        if (squadMemberTpl) rp.squad_member_template = squadMemberTpl;
        if (typeof this.readReportDeliveryPanel === "function") {
          const soloDeliv = this.readReportDeliveryPanel("ma-rp-solo-deliv");
          if (soloDeliv) rp.solo_delivery = soloDeliv;
          const squadDeliv = this.readReportDeliveryPanel("ma-rp-squad-deliv");
          if (squadDeliv) rp.squad_delivery = squadDeliv;
        }
        if (Object.keys(rp).length > 0) {
          cfg.report_policy = rp;
        } else {
          delete cfg.report_policy;
        }
      }
    },

    getReporterAgentUsage(agentId, cfg) {
      if (!agentId || !cfg) return [];
      const used = [];
      if (cfg.report_policy?.solo_delivery?.enabled && cfg.report_policy.solo_delivery.reporter_agent_id === agentId) {
        used.push("独立专家默认");
      }
      if (cfg.report_policy?.squad_delivery?.enabled && cfg.report_policy.squad_delivery.reporter_agent_id === agentId) {
        used.push("AI 小队默认");
      }
      (cfg.squads || []).forEach(sq => {
        if (sq.report_delivery_mode === "custom" && sq.report_delivery?.enabled && sq.report_delivery.reporter_agent_id === agentId) {
          used.push(`小队:${sq.name || sq.id}`);
        }
      });
      return used;
    },

    applyReporterAgentPreset() {
      const nameEl = el("ma-agent-name");
      const instEl = el("ma-agent-instructions");
      if (nameEl && !String(nameEl.value || "").trim()) {
        nameEl.value = "报告撰写专家";
      }
      if (instEl) {
        instEl.value = [
          "你是分布式存储系统的专职诊断报告撰写专家（Reporter）。",
          "仅基于已完成的诊断结论、成员阶段报告、已校验证据清单和群聊截图清单撰写报告骨架：",
          "1. 引用日志证据必须单独成行输出 {{evidence:<evidence_id>}}，严禁改写或编造日志原文。",
          "2. 嵌入群聊截图必须单独成行输出 {{image:<image_id>}}，仅引用清单中存在的 image_id。",
          "3. 结构清晰、先结论后依据、定量指标附时间戳，区分事实与推断。"
        ].join("\n");
      }
      if (this.toastSuccess) this.toastSuccess("已套用「报告撰写专家」预设职责");
    },

    renderReportDeliveryPanel(mountEl, prefix, policy, agents, options = {}) {
      if (!mountEl) return;
      const p = policy || {};
      const enabled = Boolean(p.enabled);
      const repID = p.reporter_agent_id || "";
      const formats = Array.isArray(p.formats) && p.formats.length ? p.formats : ["docx", "md"];
      const incEv = p.include_evidence !== false;
      const maxEv = p.max_evidence_blocks || 40;
      const maxLines = p.max_lines_per_evidence || 30;
      const incImg = p.include_chat_images !== false;
      const maxImg = p.max_images || 10;
      const imMode = p.im_delivery_mode || "link_only";
      const maxMB = p.max_im_file_size_mb || 20;
      const list = Array.isArray(agents) ? agents : (this.multiAgentConfig?.agents || []);
      const leaderAttr = options.leaderAgentID ? String(options.leaderAgentID) : "";
      const agentOpts = [`<option value="">— 请选择报告撰写智能体 —</option>`].concat(
        list.map(a => `<option value="${this.escape ? this.escape(a.id) : a.id}" ${a.id === repID ? "selected" : ""}>${this.escape ? this.escape(a.name || a.id) : (a.name || a.id)} (${this.escape ? this.escape(a.id) : a.id})</option>`)
      ).join("");
      const onChange = options.onChange || "app.markMultiAgentConfigDirty()";
      const esc = (s) => this.escape ? this.escape(s) : String(s || "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
      this._reportDeliveryLeaders = this._reportDeliveryLeaders || {};
      this._reportDeliveryLeaders[prefix] = leaderAttr;
      if (mountEl.dataset) mountEl.dataset.leaderAgentId = leaderAttr;
      mountEl.innerHTML = `
        <div style="border: 1px dashed var(--border-color); border-radius: 8px; padding: 10px 12px; display: flex; flex-direction: column; gap: 8px; background: rgba(16,185,129,0.03);">
          <div style="display:flex; justify-content:space-between; align-items:center; gap:8px;">
            <strong style="font-size:12.5px;">📝 专职报告撰写与 IM 投递</strong>
            <label style="display:flex; align-items:center; gap:6px; font-size:12px; cursor:pointer; margin:0;">
              <input type="checkbox" id="${prefix}-enabled" ${enabled ? "checked" : ""} onchange="app.updateReportDeliveryHints('${prefix}'); ${onChange}">
              <span>启用（仅 done 时运行一次）</span>
            </label>
          </div>
          <label class="ma-field" style="margin:0;">报告撰写智能体
            <select id="${prefix}-agent" class="form-control" onchange="app.updateReportDeliveryHints('${prefix}'); ${onChange}">${agentOpts}</select>
          </label>
          <label class="ma-field" style="margin:0;">报告员写作要求（可选：语气 / 读者 / 详略）
            <textarea id="${prefix}-instructions" class="form-control" rows="2" maxlength="4000" placeholder="例如：面向客户运维经理，先给结论和处置建议，再展示证据与截图。" onchange="${onChange}">${esc(p.writer_instructions || "")}</textarea>
          </label>
          <div style="display:flex; flex-wrap:wrap; gap:12px; font-size:12px; align-items:center;">
            <span>输出格式：</span>
            <label style="margin:0; cursor:pointer;"><input type="checkbox" id="${prefix}-fmt-docx" ${formats.includes("docx") ? "checked" : ""} onchange="${onChange}"> Word(.docx)</label>
            <label style="margin:0; cursor:pointer;"><input type="checkbox" id="${prefix}-fmt-md" ${formats.includes("md") ? "checked" : ""} onchange="${onChange}"> Markdown(.md)</label>
            <label style="margin:0; cursor:pointer;"><input type="checkbox" id="${prefix}-fmt-html" ${formats.includes("html") ? "checked" : ""} onchange="${onChange}"> 单文件 HTML</label>
          </div>
          <div style="display:grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap:8px; font-size:12px;">
            <label style="margin:0;"><input type="checkbox" id="${prefix}-inc-ev" ${incEv ? "checked" : ""} onchange="${onChange}"> 内嵌日志证据（最多 <input type="number" id="${prefix}-max-ev" class="form-control" style="width:60px; display:inline-block; padding:2px 6px;" min="1" max="100" value="${maxEv}" onchange="${onChange}"> 条，每条 <input type="number" id="${prefix}-max-lines" class="form-control" style="width:60px; display:inline-block; padding:2px 6px;" min="1" max="200" value="${maxLines}" onchange="${onChange}"> 行）</label>
            <label style="margin:0;"><input type="checkbox" id="${prefix}-inc-img" ${incImg ? "checked" : ""} onchange="app.updateReportDeliveryHints('${prefix}'); ${onChange}"> 内嵌群聊截图（最多 <input type="number" id="${prefix}-max-img" class="form-control" style="width:60px; display:inline-block; padding:2px 6px;" min="1" max="30" value="${maxImg}" onchange="${onChange}"> 张）</label>
          </div>
          <div style="display:grid; grid-template-columns: 1fr 140px; gap:8px; align-items:end;">
            <label class="ma-field" style="margin:0;">IM 群聊投递方式
              <select id="${prefix}-im-mode" class="form-control" onchange="${onChange}">
                <option value="link_only" ${imMode === "link_only" ? "selected" : ""}>仅发送下载链接（默认兼容）</option>
                <option value="file_attachment" ${imMode === "file_attachment" ? "selected" : ""}>摘要 + 直发报告文件（优先 .docx）</option>
                <option value="summary_images_file" ${imMode === "summary_images_file" ? "selected" : ""}>摘要 + 关键截图 + 报告文件</option>
              </select>
            </label>
            <label class="ma-field" style="margin:0;">文件上限 (MB)
              <input type="number" id="${prefix}-max-mb" class="form-control" min="1" max="100" value="${maxMB}" onchange="${onChange}">
            </label>
          </div>
          <div id="${prefix}-hint" class="ma-hint" style="margin:0; color:#d97706; display:none;"></div>
        </div>
      `;
      this.updateReportDeliveryHints(prefix);
    },

    updateReportDeliveryHints(prefix) {
      const hintEl = el(`${prefix}-hint`);
      if (!hintEl) return;
      const enabledEl = el(`${prefix}-enabled`);
      const enabled = Boolean(enabledEl?.checked);
      const agentID = String(el(`${prefix}-agent`)?.value || "").trim();
      const incImg = Boolean(el(`${prefix}-inc-img`)?.checked);
      const msgs = [];
      if (enabled && !agentID) {
        msgs.push("已启用专职报告员，请选择一个报告撰写智能体。");
      }
      const mountEl = enabledEl && typeof enabledEl.closest === "function" ? enabledEl.closest("[data-leader-agent-id]") : null;
      const leaderID = (mountEl && mountEl.dataset && mountEl.dataset.leaderAgentId) || (this._reportDeliveryLeaders && this._reportDeliveryLeaders[prefix]) || "";
      if (enabled && agentID && leaderID && agentID === leaderID) {
        msgs.push("提示：报告员与队长为同一智能体，建议使用独立报告员以保持结论与写作分离。");
      }
      if (enabled && incImg) {
        msgs.push("提示：若报告员模型不支持看图，将仅依据截图文字摘要决定引用位置，原图仍会由平台确定性嵌入。");
      }
      if (msgs.length) {
        hintEl.textContent = msgs.join(" ");
        hintEl.style.display = "block";
      } else {
        hintEl.style.display = "none";
      }
    },

    readReportDeliveryPanel(prefix) {
      const enEl = el(`${prefix}-enabled`);
      if (!enEl) return null;
      const formats = [];
      if (el(`${prefix}-fmt-docx`)?.checked) formats.push("docx");
      if (el(`${prefix}-fmt-md`)?.checked) formats.push("md");
      if (el(`${prefix}-fmt-html`)?.checked) formats.push("html");
      const policy = {
        enabled: Boolean(enEl.checked),
        reporter_agent_id: String(el(`${prefix}-agent`)?.value || "").trim(),
        writer_instructions: String(el(`${prefix}-instructions`)?.value || "").trim(),
        formats: formats.length ? formats : ["docx", "md"],
        include_evidence: Boolean(el(`${prefix}-inc-ev`)?.checked),
        max_evidence_blocks: Math.max(1, Math.min(100, parseInt(el(`${prefix}-max-ev`)?.value || "40", 10) || 40)),
        max_lines_per_evidence: Math.max(1, Math.min(200, parseInt(el(`${prefix}-max-lines`)?.value || "30", 10) || 30)),
        include_chat_images: Boolean(el(`${prefix}-inc-img`)?.checked),
        max_images: Math.max(1, Math.min(30, parseInt(el(`${prefix}-max-img`)?.value || "10", 10) || 10)),
        im_delivery_mode: String(el(`${prefix}-im-mode`)?.value || "link_only"),
        max_im_file_size_mb: Math.max(1, Math.min(100, parseInt(el(`${prefix}-max-mb`)?.value || "20", 10) || 20))
      };
      if (!policy.enabled && !policy.reporter_agent_id && !policy.writer_instructions && policy.im_delivery_mode === "link_only") {
        return null;
      }
      return policy;
    },

    async reRenderJobReport(jobID, format = "", triggerBtn = null) {
      if (!jobID) return;
      const origText = triggerBtn ? triggerBtn.textContent : "";
      if (triggerBtn) {
        triggerBtn.disabled = true;
        triggerBtn.textContent = "⏳ 渲染中...";
      }
      try {
        const res = await this.api(`/api/diagnosis/${encodeURIComponent(jobID)}/report/render`, "POST", format ? { format } : {});
        if (!res.ok) {
          const errText = typeof res.text === "function" ? await res.text() : `HTTP ${res.status}`;
          throw new Error(errText || `HTTP ${res.status}`);
        }
        const data = typeof res.json === "function" ? await res.json() : {};
        const count = (data?.artifacts || []).length;
        if (typeof this.toastSuccess === "function") this.toastSuccess(`已重新渲染报告（${count} 个文件）`);
        else if (typeof this.showToast === "function") this.showToast(`已重新渲染报告（${count} 个文件）`, "success");
        if (this.multiAgentJob?.id === jobID && typeof this.selectMultiAgentJob === "function") await this.selectMultiAgentJob(jobID);
        if (this.squadTaskID === jobID && typeof this.selectSquadTask === "function") await this.selectSquadTask(jobID);
        else if (typeof this.loadSquadTasks === "function" && this.squadTaskID === jobID) await this.loadSquadTasks();
      } catch (e) {
        const msg = `重新渲染报告失败: ${e?.message || e}`;
        if (typeof this.toastError === "function") this.toastError(msg);
        else if (typeof this.showToast === "function") this.showToast(msg, "error");
      } finally {
        if (triggerBtn) {
          triggerBtn.disabled = false;
          triggerBtn.textContent = origText;
        }
      }
    },

    async rerunJobReporter(jobID, format = "", triggerBtn = null) {
      if (!jobID) return;
      if (!this._rerunningReporterJobs) this._rerunningReporterJobs = new Set();
      if (this._rerunningReporterJobs.has(jobID)) {
        if (typeof this.showToast === "function") this.showToast("报告专家正在生成中，请稍候...", "info");
        return;
      }
      this._rerunningReporterJobs.add(jobID);
      const origText = triggerBtn ? triggerBtn.textContent : "";
      if (triggerBtn) {
        triggerBtn.disabled = true;
        triggerBtn.textContent = "⏳ 生成报告中...";
      }
      if (typeof this.showToast === "function") {
        this.showToast("正在调用专职报告员基于既有结论重新生成报告（不会重新诊断）...", "info");
      }
      try {
        const payload = { rerun_reporter: true };
        if (format) payload.format = format;
        const res = await this.api(`/api/diagnosis/${encodeURIComponent(jobID)}/report/render`, "POST", payload);
        if (!res.ok) {
          const errText = typeof res.text === "function" ? await res.text() : `HTTP ${res.status}`;
          throw new Error(errText || `HTTP ${res.status}`);
        }
        const data = typeof res.json === "function" ? await res.json() : {};
        const count = (data?.artifacts || []).length;
        const namePart = data?.reporter_agent_name ? `【${data.reporter_agent_name}】` : "";
        const msg = `已由报告专家${namePart}重新生成报告（${count} 个文件，未重新诊断）`;
        if (typeof this.toastSuccess === "function") this.toastSuccess(msg);
        else if (typeof this.showToast === "function") this.showToast(msg, "success");
        if (this.multiAgentJob?.id === jobID && typeof this.selectMultiAgentJob === "function") await this.selectMultiAgentJob(jobID);
        if (this.squadTaskID === jobID && typeof this.selectSquadTask === "function") await this.selectSquadTask(jobID);
        else if (typeof this.loadSquadTasks === "function" && this.squadTaskID === jobID) await this.loadSquadTasks();
      } catch (e) {
        const msg = `重新生成报告失败: ${e?.message || e}`;
        if (typeof this.toastError === "function") this.toastError(msg);
        else if (typeof this.showToast === "function") this.showToast(msg, "error");
      } finally {
        this._rerunningReporterJobs.delete(jobID);
        if (triggerBtn) {
          triggerBtn.disabled = false;
          triggerBtn.textContent = origText;
        }
      }
    },

    async rerunCurrentWorkbenchReporter() {
      const jobID = this.multiAgentJob?.id;
      if (!jobID) return;
      await this.rerunJobReporter(jobID, "", el("btn-ma-rerun-reporter"));
    },

    async previewReportArtifactHTML(jobID, artID, filename) {
      const titleEl = el("report-html-preview-title");
      const frameEl = el("report-html-preview-frame");
      if (titleEl) titleEl.textContent = `👁 报告预览：${filename || artID}`;
      if (frameEl) frameEl.srcdoc = "<p style='font-family:sans-serif;padding:16px;color:#64748b'>正在加载...</p>";
      if (typeof this.openModal === "function") this.openModal("modal-report-html-preview");
      try {
        const res = await fetch(`/api/diagnosis/${encodeURIComponent(jobID)}/artifacts/${encodeURIComponent(artID)}/download`, {
          headers: this.token ? { "Authorization": `Bearer ${this.token}` } : {}
        });
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const htmlText = await res.text();
        if (frameEl) frameEl.srcdoc = htmlText;
      } catch (e) {
        if (frameEl) frameEl.srcdoc = `<p style='font-family:sans-serif;padding:16px;color:#dc2626'>加载预览失败：${String(e.message || e).replace(/</g, "&lt;")}</p>`;
      }
    },

    getReportPolicyPresets() {
      return {
        sre_concise: {
          style_instructions: "语言简洁直接、先给结论再给依据；优先使用表格和短条目；所有定量结论必须附带具体指标值与时间戳。",
          summary_guidance: "150~300 字，包含：结论等级、最可能根因、2~3 条核心证据、1 条最优先止血/排查动作。",
          template: "## 结论摘要\n（结论等级、根因判断、关键证据与优先动作）\n\n## 关键证据表\n| 编号 | 时间/位置 | 现象与定量指标 |\n| --- | --- | --- |\n\n## 快速止血与下一步排查\n1. 立即执行：\n2. 需确认的验证命令："
        },
        rca_full: {
          style_instructions: "严谨客观、证据闭环；明确区分“已证实事实”“合理推断”“未验证假设”，并对排除的备选根因给出依据。",
          summary_guidance: "200~400 字，概括故障影响、根因机制、关键因果证据链、已排除方向与长期整改建议。",
          template: "## 结论摘要\n（结论判定、根因机制、核心证据链、关键建议）\n\n## 故障时间线\n| 时间 | 组件/节点 | 关键事件 |\n| --- | --- | --- |\n\n## 根因与因果链分析\n\n## 替代解释与排除依据\n\n## 证据明细（E1–En）\n\n## 处置与预防建议\n- 短期止血：\n- 长期改进："
        },
        executive_summary: {
          style_instructions: "专业克制、通俗易懂；避免堆砌底层日志原文，用业务影响和可执行建议组织内容。",
          summary_guidance: "120~220 字，直述影响范围、当前状态、核心原因及下一步处理计划与预计风险。",
          template: "## 结论摘要\n（影响范围、当前判断、核心原因与建议）\n\n## 业务影响与当前状态\n\n## 核心原因说明\n\n## 后续行动计划与风险提示\n| 优先级 | 行动项 | 预期效果/风险 |\n| --- | --- | --- |"
        }
      };
    },

    switchReportPolicyTab(tab) {
      const target = (tab === "solo" || tab === "squad") ? tab : "general";
      this._reportPolicyActiveTab = target;
      ["general", "solo", "squad"].forEach(k => {
        const pane = el(`ma-rp-pane-${k}`);
        const btn = el(`ma-rp-tab-${k}`);
        if (pane) pane.style.display = k === target ? "flex" : "none";
        if (btn) {
          btn.className = k === target ? "btn btn-primary btn-xs" : "btn btn-secondary btn-xs";
          if (typeof btn.setAttribute === "function") btn.setAttribute("aria-selected", String(k === target));
        }
      });
      this.renderReportPolicyPreview();
    },

    applyReportPolicyPreset(presetId) {
      const id = presetId || el("ma-report-policy-preset")?.value || "sre_concise";
      const preset = this.getReportPolicyPresets()[id];
      if (!preset) return;
      if (el("ma-rp-style")) el("ma-rp-style").value = preset.style_instructions;
      if (el("ma-rp-summary-guidance")) el("ma-rp-summary-guidance").value = preset.summary_guidance;
      if (el("ma-rp-solo-template")) el("ma-rp-solo-template").value = preset.template;
      if (el("ma-rp-squad-leader-template")) el("ma-rp-squad-leader-template").value = preset.template;
      this.checkReportPolicyWarnings();
      this.markMultiAgentConfigDirty();
      this.renderReportPolicyPreview();
    },

    resetReportPolicyDefaults() {
      ["ma-rp-style", "ma-rp-summary-guidance", "ma-rp-solo-override", "ma-rp-solo-template", "ma-rp-squad-leader-style", "ma-rp-squad-leader-template", "ma-rp-squad-member-template"].forEach(id => {
        if (el(id)) el(id).value = "";
      });
      if (el("ma-rp-summary-max-chars")) el("ma-rp-summary-max-chars").value = "0";
      this.checkReportPolicyWarnings();
      this.markMultiAgentConfigDirty();
      this.renderReportPolicyPreview();
    },

    checkReportPolicyWarnings() {
      const warnEl = el("ma-report-policy-warn");
      if (!warnEl) return;
      const combined = `${el("ma-rp-squad-leader-template")?.value || ""}\n${el("ma-rp-squad-member-template")?.value || ""}`;
      if (/workflow_action|acceptance_checks/i.test(combined)) {
        warnEl.style.display = "block";
        warnEl.textContent = "⚠️ 提示：小队模板中检测到 workflow_action / acceptance_checks 字样。外层 JSON 协议由系统锁定保障，此处只需填写 result.report 内部的 Markdown 章节结构。";
      } else {
        warnEl.style.display = "none";
        warnEl.textContent = "";
      }
    },

    toggleReportPolicyPreview(force) {
      const box = el("ma-report-policy-preview");
      if (!box) return;
      const show = typeof force === "boolean" ? force : (box.style.display === "none" || !box.style.display);
      box.style.display = show ? "block" : "none";
      if (show) this.renderReportPolicyPreview();
    },

    renderReportPolicyPreview() {
      const body = el("ma-report-policy-preview-body");
      if (!body) return;
      const tab = this._reportPolicyActiveTab || "general";
      const style = String(el("ma-rp-style")?.value || "").trim();
      const sumGuide = String(el("ma-rp-summary-guidance")?.value || "").trim();
      const soloOverride = String(el("ma-rp-solo-override")?.value || "").trim();
      const soloTpl = String(el("ma-rp-solo-template")?.value || "").trim();
      const squadStyle = String(el("ma-rp-squad-leader-style")?.value || "").trim();
      const squadTpl = String(el("ma-rp-squad-leader-template")?.value || "").trim();
      const memberTpl = String(el("ma-rp-squad-member-template")?.value || "").trim();

      const blocks = [];
      if (tab === "solo") {
        blocks.push(soloOverride || "[内置默认：独立专家任务系统提示词（含 ## 结论摘要 引导）]");
      } else if (tab === "squad") {
        blocks.push("[系统锁定：小队队长/成员外层 JSON 协议、反幻觉证据门禁与红线约束]");
      } else {
        blocks.push("[系统锁定：各角色内置提示词与协议内核]");
      }
      const extras = [];
      if (style) extras.push("### 报告风格规范\n" + style);
      if (tab === "squad" && squadStyle) extras.push("### 角色汇总补充规范\n" + squadStyle);
      if (sumGuide && tab !== "squad_member") extras.push("### 结论摘要（IM / 预览）要求\n" + sumGuide);
      if (tab === "solo" && soloTpl) extras.push("### 报告输出模板\n" + soloTpl);
      if (tab === "squad") {
        if (squadTpl) extras.push("### 队长最终报告模板（仅约束 result.report）\n" + squadTpl);
        if (memberTpl) extras.push("### 成员阶段报告模板（仅约束 result.report）\n" + memberTpl);
      }
      body.textContent = extras.length > 0 ? `${blocks[0]}\n\n【管理员全局报告规范】\n${extras.join("\n\n")}` : blocks[0];
    },

    markMultiAgentConfigDirty() {
      this.captureMultiAgentPolicy();
      this.multiAgentConfigDirty = true;
      this.renderMultiAgentConfigState();
    },

    renderMultiAgentConfigState() {
      const cfg = this.multiAgentConfig;
      if (!cfg) return;
      const isDirty = Boolean(this.multiAgentConfigDirty);
      const banner = el("ma-unsaved-changes-banner");
      if (banner) {
        banner.style.display = isDirty ? "flex" : "none";
      }
      const stateEl = el("ma-config-state");
      if (stateEl) {
        if (isDirty) {
          stateEl.innerHTML = `<span style="color: #fbbf24; font-weight: 600;">⚠️ 存在未同步的配置改动</span> · 当前版本 ${cfg.revision || 0} · ${cfg.agents.length} 个 Agent · ${(cfg.squads || []).length} 个自建小队。新发起的任务需同步后方能生效。`;
        } else {
          stateEl.textContent = `配置版本 ${cfg.revision || 0} · ${cfg.agents.length} 个 Agent · ${(cfg.squads || []).length} 个自建小队。修改同步后持久化生效，仅影响新任务。`;
        }
      }
      const actionButtons = [
        el("btn-save-governance-policy"),
        el("ma-publish-config")
      ];
      actionButtons.forEach(btn => {
        if (!btn) return;
        btn.classList.toggle("btn-warning", isDirty);
        btn.classList.toggle("btn-primary", !isDirty);
      });
    },

    applyReActPreset(presetKey) {
      const presets = {
        quick: {
          max_steps_per_slice: 12,
          soft_deadline_warn_steps: 2,
          max_parallel_tools: 6,
          loop_guard_max_duplicates: 2,
          loop_guard_max_zero_hits: 3,
          obs_mask_hot_turns: 2,
          obs_mask_threshold_bytes: 1000,
          compaction_watermark_pct: 75,
          in_loop_validation_retries: 2
        },
        balanced: {
          max_steps_per_slice: 20,
          soft_deadline_warn_steps: 2,
          max_parallel_tools: 4,
          loop_guard_max_duplicates: 2,
          loop_guard_max_zero_hits: 4,
          obs_mask_hot_turns: 3,
          obs_mask_threshold_bytes: 1500,
          compaction_watermark_pct: 80,
          in_loop_validation_retries: 2
        },
        exhaustive: {
          max_steps_per_slice: 40,
          soft_deadline_warn_steps: 3,
          max_parallel_tools: 4,
          loop_guard_max_duplicates: 3,
          loop_guard_max_zero_hits: 6,
          obs_mask_hot_turns: 5,
          obs_mask_threshold_bytes: 3000,
          compaction_watermark_pct: 85,
          in_loop_validation_retries: 3
        }
      };
      const p = presets[presetKey] || presets.balanced;
      if (el("ma-react-max-steps")) el("ma-react-max-steps").value = p.max_steps_per_slice;
      if (el("ma-react-soft-deadline")) el("ma-react-soft-deadline").value = p.soft_deadline_warn_steps;
      if (el("ma-react-max-parallel")) el("ma-react-max-parallel").value = p.max_parallel_tools;
      if (el("ma-react-loop-dup")) el("ma-react-loop-dup").value = p.loop_guard_max_duplicates;
      if (el("ma-react-loop-zero")) el("ma-react-loop-zero").value = p.loop_guard_max_zero_hits;
      if (el("ma-react-obs-hot")) el("ma-react-obs-hot").value = p.obs_mask_hot_turns;
      if (el("ma-react-obs-threshold")) el("ma-react-obs-threshold").value = p.obs_mask_threshold_bytes;
      if (el("ma-react-watermark")) el("ma-react-watermark").value = p.compaction_watermark_pct;
      if (el("ma-react-validation-retries")) el("ma-react-validation-retries").value = p.in_loop_validation_retries;
      this.markMultiAgentConfigDirty();
      if (typeof this.showNotification === "function") {
        const labels = { quick: "🚀 快速排查", balanced: "⚖️ 均衡深度推演", exhaustive: "🔬 穷尽根因调查" };
        this.showNotification(`已应用 ReAct 策略预设：${labels[presetKey] || presetKey}`, "success");
      }
    },

    setDataAccessMode(mode, markDirty = false) {
      const normalized = (mode === "remote_only" || mode === "prefetch") ? mode : "auto";
      const modeEl = el("ma-data-access-mode");
      if (modeEl) modeEl.value = normalized;
      const singleEl = el("ma-log-prefetch-single-file-mb");
      const totalEl = el("ma-log-prefetch-total-mb");
      if (normalized === "prefetch" && singleEl && totalEl) {
        const s = Number(singleEl.value || 0);
        const t = Number(totalEl.value || 0);
        if (s <= 0 && t <= 0) {
          singleEl.value = "100";
          totalEl.value = "500";
        }
      }
      this.syncDataAccessModeUI(normalized);
      this.validateLogPrefetchBudgets();
      if (markDirty) this.markMultiAgentConfigDirty();
    },

    syncDataAccessModeUI(mode) {
      const normalized = (mode === "remote_only" || mode === "prefetch") ? mode : "auto";
      const badgeEl = el("ma-data-access-mode-badge");
      if (badgeEl) {
        const meta = {
          auto: { text: "自动 · 优先远端沙箱", bg: "rgba(6, 182, 212, 0.15)", color: "#22d3ee" },
          remote_only: { text: "强制零下载 · Docker 沙箱", bg: "rgba(34, 197, 94, 0.15)", color: "#4ade80" },
          prefetch: { text: "本地预下载 · inputs/", bg: "rgba(139, 92, 246, 0.15)", color: "#c4b5fd" }
        }[normalized];
        badgeEl.textContent = meta.text;
        badgeEl.style.background = meta.bg;
        badgeEl.style.color = meta.color;
      }
      for (const k of ["auto", "remote_only", "prefetch"]) {
        const btn = el(`ma-mode-btn-${k}`);
        if (!btn) continue;
        const active = k === normalized;
        btn.style.borderColor = active ? "#06b6d4" : "";
        btn.style.background = active ? "rgba(6, 182, 212, 0.18)" : "";
        btn.style.color = active ? "#67e8f9" : "";
        btn.style.fontWeight = active ? "600" : "";
        btn.setAttribute("aria-pressed", active ? "true" : "false");
      }
      const fieldsWrap = el("ma-log-prefetch-fields");
      const singleEl = el("ma-log-prefetch-single-file-mb");
      const totalEl = el("ma-log-prefetch-total-mb");
      const isRemoteOnly = normalized === "remote_only";
      if (fieldsWrap) {
        fieldsWrap.style.opacity = isRemoteOnly ? "0.48" : "1";
      }
      if (singleEl) singleEl.disabled = isRemoteOnly;
      if (totalEl) totalEl.disabled = isRemoteOnly;
    },

    applyLogPrefetchPreset(presetKey) {
      const presets = {
        zero: { single: 0, total: 0, mode: "auto" },
        light: { single: 50, total: 200 },
        standard: { single: 100, total: 500 },
        heavy: { single: 256, total: 1500 }
      };
      const p = presets[presetKey] || presets.standard;
      const modeEl = el("ma-data-access-mode");
      if (p.mode) {
        if (modeEl) modeEl.value = p.mode;
        this.syncDataAccessModeUI(p.mode);
      } else if (modeEl && modeEl.value === "remote_only") {
        modeEl.value = "auto";
        this.syncDataAccessModeUI("auto");
      }
      const singleEl = el("ma-log-prefetch-single-file-mb");
      const totalEl = el("ma-log-prefetch-total-mb");
      if (singleEl) singleEl.value = p.single;
      if (totalEl) totalEl.value = p.total;
      this.validateLogPrefetchBudgets();
      this.markMultiAgentConfigDirty();
      if (typeof this.showNotification === "function") {
        const labels = {
          zero: "零下载 (0/0，自动优先远端沙箱)",
          light: "轻量节能 (50M/200M)",
          standard: "推荐标准 (100M/500M)",
          heavy: "深度海量 (256M/1.5G)"
        };
        this.showNotification(`已应用日志下载配额预设：${labels[presetKey] || presetKey}`, "success");
      }
    },

    validateLogPrefetchBudgets() {
      const modeEl = el("ma-data-access-mode");
      const mode = modeEl ? String(modeEl.value || "auto").trim().toLowerCase() : "auto";
      const singleEl = el("ma-log-prefetch-single-file-mb");
      const totalEl = el("ma-log-prefetch-total-mb");
      const hintEl = el("ma-log-prefetch-hint");
      if (!singleEl || !totalEl || !hintEl) return true;
      if (mode === "remote_only") {
        singleEl.style.borderColor = "";
        totalEl.style.borderColor = "";
        hintEl.innerHTML = `当前策略：<strong>强制零日志下载</strong>；授权日志以只读方式挂载在目标节点 Docker 沙箱 <code>/inputs/</code>，本地仍可直接查阅源码。`;
        return true;
      }
      const rawSingle = String(singleEl.value ?? "").trim();
      const rawTotal = String(totalEl.value ?? "").trim();
      const single = rawSingle === "" ? 0 : Number(rawSingle);
      const total = rawTotal === "" ? 0 : Number(rawTotal);
      let isValid = true;
      if (mode === "auto" && single === 0 && total === 0) {
        singleEl.style.borderColor = "";
        totalEl.style.borderColor = "";
        hintEl.innerHTML = `当前策略：<strong>未设下载上限 (0/0)</strong>，目标节点 Docker 与镜像就绪时自动走远端沙箱（零下载），否则回退本地预下载。`;
        return true;
      }
      if (single > total) {
        isValid = false;
        singleEl.style.borderColor = "#ef4444";
        totalEl.style.borderColor = "#ef4444";
        hintEl.innerHTML = `<span style="color: #f87171; font-weight: 600;">⚠️ 约束冲突：单文件上限 (${single} MiB) 不能超过累计总上限 (${total} MiB)</span>`;
      } else if (single < 10 || total < 50) {
        isValid = false;
        singleEl.style.borderColor = single < 10 ? "#f59e0b" : "";
        totalEl.style.borderColor = total < 50 ? "#f59e0b" : "";
        hintEl.innerHTML = `<span style="color: #fbbf24;">⚠️ 配额过小：启用预下载时单文件至少 10 MiB，累计总额至少 50 MiB（自动模式下均填 0 可启用零下载）</span>`;
      } else {
        singleEl.style.borderColor = "";
        totalEl.style.borderColor = "";
        const prefix = mode === "prefetch" ? "强制本地预下载" : "按上限本地预下载";
        hintEl.innerHTML = `当前策略：<strong>${prefix}</strong>，单文件上限 <strong>${single} MiB</strong> ≤ 累计总额 <strong>${total} MiB</strong>；超限自动降级为平台检索 (mode=platform)。`;
      }
      return isValid;
    },

    async discardMultiAgentConfigChanges() {
      if (!this.multiAgentConfigDirty) return;
      this.multiAgentConfigDirty = false;
      const owner = this.currentUser?.username;
      try {
        const config = await this.multiAgentRequest("config");
        if (this.currentUser && this.currentUser.username !== owner) return;
        this.multiAgentConfig = config;
        this.multiAgentConfigDirty = false;
        this.renderMultiAgentConfig();
        if (el("ma-admin-message")) {
          el("ma-admin-message").textContent = "已放弃未保存修改，还原为服务端当前配置版本。";
        }
      } catch (err) {
        this.multiAgentConfigDirty = true;
        this.renderMultiAgentConfigState();
        if (typeof this.showNotification === "function") {
          this.showNotification("还原配置失败：" + err.message, "danger");
        } else if (el("ma-admin-message")) {
          el("ma-admin-message").textContent = "还原配置失败：" + err.message;
        }
      }
    },

    renderMultiAgentConfig() {
      const cfg = this.multiAgentConfig;
      el("ma-queue-timeout").value = cfg.queue_timeout_sec || 600;
      if (el("ma-max-concurrent-autopilot-runs")) el("ma-max-concurrent-autopilot-runs").value = cfg.max_concurrent_autopilot_runs || 4;
      if (el("ma-global-max-running-jobs")) el("ma-global-max-running-jobs").value = cfg.global_max_running_jobs || 50;
      if (el("ma-global-max-queued-jobs")) el("ma-global-max-queued-jobs").value = (typeof cfg.global_max_queued_jobs === "number") ? cfg.global_max_queued_jobs : 150;
      if (el("ma-owner-max-active-jobs")) el("ma-owner-max-active-jobs").value = cfg.owner_max_active_jobs || 64;
      if (el("ma-builtin-max-concurrency")) el("ma-builtin-max-concurrency").value = cfg.builtin_max_concurrency || 16;
      if (el("ma-model-proxy-max-queue")) el("ma-model-proxy-max-queue").value = cfg.model_proxy_max_queue || 512;
      if (el("ma-throttle-wait-timeout-sec")) el("ma-throttle-wait-timeout-sec").value = cfg.throttle_wait_timeout_sec || 1800;
      const budget = cfg.inference_budget || {};
      if (el("ma-budget-calls")) {
        el("ma-budget-calls").value = budget.max_calls || 512;
        el("ma-budget-input").value = budget.max_input_tokens || 16000000;
        el("ma-budget-output").value = budget.max_output_tokens || 4000000;
        el("ma-budget-cost").value = budget.max_cost_microusd || 0;
      }
      if (el("ma-agent-timeout")) el("ma-agent-timeout").value = cfg.agent_timeout_sec || 7200;
      if (el("ma-job-timeout")) el("ma-job-timeout").value = cfg.job_timeout_hours || 12;
      if (el("ma-tool-scanning-max")) el("ma-tool-scanning-max").value = cfg.tool_budget_scanning_max || 30;
      if (el("ma-tool-metadata-max")) el("ma-tool-metadata-max").value = cfg.tool_budget_metadata_max || 50;
      if (el("ma-tool-collab-max")) el("ma-tool-collab-max").value = cfg.tool_budget_collaboration_max || 15;
      if (el("ma-max-evidence")) el("ma-max-evidence").value = cfg.max_evidence_per_job || 1000;
      const modeVal = (cfg.data_access_mode === "remote_only" || cfg.data_access_mode === "prefetch") ? cfg.data_access_mode : "auto";
      if (el("ma-data-access-mode")) el("ma-data-access-mode").value = modeVal;
      if (el("ma-log-prefetch-single-file-mb")) {
        el("ma-log-prefetch-single-file-mb").value = (typeof cfg.max_prefetch_single_file_mb === "number") ? cfg.max_prefetch_single_file_mb : 0;
      }
      if (el("ma-log-prefetch-total-mb")) {
        el("ma-log-prefetch-total-mb").value = (typeof cfg.max_prefetch_total_mb === "number") ? cfg.max_prefetch_total_mb : 0;
      }
      this.syncDataAccessModeUI(modeVal);
      this.validateLogPrefetchBudgets();
      const reactPol = cfg.react_policy || {};
      if (el("ma-react-max-steps")) el("ma-react-max-steps").value = reactPol.max_steps_per_slice || 20;
      if (el("ma-react-soft-deadline")) el("ma-react-soft-deadline").value = reactPol.soft_deadline_warn_steps || 2;
      if (el("ma-react-max-parallel")) el("ma-react-max-parallel").value = reactPol.max_parallel_tools || 4;
      if (el("ma-react-loop-dup")) el("ma-react-loop-dup").value = reactPol.loop_guard_max_duplicates || 2;
      if (el("ma-react-loop-zero")) el("ma-react-loop-zero").value = reactPol.loop_guard_max_zero_hits || 4;
      if (el("ma-react-obs-hot")) el("ma-react-obs-hot").value = reactPol.obs_mask_hot_turns || 3;
      if (el("ma-react-obs-threshold")) el("ma-react-obs-threshold").value = reactPol.obs_mask_threshold_bytes || 1500;
      if (el("ma-react-watermark")) el("ma-react-watermark").value = reactPol.compaction_watermark_pct || 80;
      if (el("ma-react-validation-retries")) el("ma-react-validation-retries").value = (typeof reactPol.in_loop_validation_retries === "number") ? reactPol.in_loop_validation_retries : 2;
      const repPol = cfg.report_policy || {};
      if (el("ma-rp-style")) el("ma-rp-style").value = repPol.style_instructions || "";
      if (el("ma-rp-summary-guidance")) el("ma-rp-summary-guidance").value = repPol.summary_guidance || "";
      if (el("ma-rp-summary-max-chars")) el("ma-rp-summary-max-chars").value = (typeof repPol.summary_max_chars === "number") ? repPol.summary_max_chars : 0;
      if (el("ma-rp-solo-override")) el("ma-rp-solo-override").value = repPol.solo_prompt_override || "";
      if (el("ma-rp-solo-template")) el("ma-rp-solo-template").value = repPol.solo_report_template || "";
      if (el("ma-rp-squad-leader-style")) el("ma-rp-squad-leader-style").value = repPol.squad_leader_style || "";
      if (el("ma-rp-squad-leader-template")) el("ma-rp-squad-leader-template").value = repPol.squad_leader_template || "";
      if (el("ma-rp-squad-member-template")) el("ma-rp-squad-member-template").value = repPol.squad_member_template || "";
      if (typeof this.renderReportDeliveryPanel === "function") {
        this.renderReportDeliveryPanel(el("ma-rp-solo-delivery-mount"), "ma-rp-solo-deliv", repPol.solo_delivery || null, cfg.agents || []);
        this.renderReportDeliveryPanel(el("ma-rp-squad-delivery-mount"), "ma-rp-squad-deliv", repPol.squad_delivery || null, cfg.agents || []);
      }
      if (typeof this.checkReportPolicyWarnings === "function") this.checkReportPolicyWarnings();
      this.renderMultiAgentExpertList();
      this.renderMultiAgentSkills();
      if (typeof this.renderAgentSquads === "function") this.renderAgentSquads();
      if (el("ma-skill-count")) el("ma-skill-count").textContent = String((cfg.skills || []).length);
      this.renderExtraSkillChoices("ma-diag-extra-skills", "ma-diag-extra-skills-checkboxes", "ma-diag-extra-skills-count", []);
      if (el("ma-kpi-governance-summary")) {
        const hours = cfg.job_timeout_hours || 12;
        const calls = (cfg.inference_budget || {}).max_calls || 512;
        el("ma-kpi-governance-summary").textContent = `全局 ${hours}h · ${calls}次`;
      }
      this.renderMultiAgentConfigState();
    },

    parseSkillCommaList(raw) {
      return String(raw || "")
        .split(/[,，]/)
        .map(s => s.trim())
        .filter(Boolean);
    },

    renderExtraSkillChoices(selectId, containerId, countId, selectedIds) {
      const cfg = this.multiAgentConfig || { skills: [] };
      const select = el(selectId);
      const container = el(containerId);
      const countEl = countId ? el(countId) : null;
      if (select) select.replaceChildren();
      if (container) container.replaceChildren();
      const selectedSet = new Set(selectedIds || []);
      const updateCount = () => {
        if (!countEl) return;
        const n = select ? Array.from(select.selectedOptions || []).length : selectedSet.size;
        countEl.textContent = n > 0 ? `(${n})` : "";
      };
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
          card.htmlFor = `${selectId}-cb-${sk.id}`;
          const cb = document.createElement("input");
          cb.type = "checkbox";
          cb.id = `${selectId}-cb-${sk.id}`;
          cb.value = sk.id;
          cb.checked = isSelected;
          cb.onchange = () => {
            if (cb.checked) card.classList.add("checked");
            else card.classList.remove("checked");
            if (select) {
              const opt = Array.from(select.options || []).find(o => o.value === sk.id);
              if (opt) opt.selected = cb.checked;
            }
            updateCount();
          };
          const labelSpan = text("span", sk.name || sk.id);
          labelSpan.className = "ma-cb-label";
          const badgeSpan = text("span", sk.id);
          badgeSpan.className = "ma-cb-badge";
          card.append(cb, labelSpan, badgeSpan);
          container.append(card);
        }
      });
      updateCount();
    },

    renderMultiAgentSkills() {
      const list = el("ma-skill-list");
      if (!list) return;
      list.replaceChildren();
      const cfg = this.multiAgentConfig || { skills: [], agents: [], squads: [], bindings: [] };
      const query = (el("ma-skill-search")?.value || "").trim().toLowerCase();
      const statusFilter = el("ma-skill-status-filter")?.value || "all";
      const compatFilter = el("ma-skill-compat-filter")?.value || "any";
      const canManageDiag = Boolean(this.currentUser?.role === "admin" || this.hasPermission?.("diagnosis:manage"));
      const telMap = this.multiAgentSkillTelemetry || {};
      const allSkills = cfg.skills || [];

      let pubCount = 0;
      let draftCount = 0;
      let depCount = 0;
      let totalInjected = 0;
      let totalActivated = 0;
      let coveredCount = 0;
      allSkills.forEach(sk => {
        const st = (sk.status || "published").toLowerCase();
        if (st === "draft") draftCount++;
        else if (st === "deprecated") depCount++;
        else pubCount++;
        const t = telMap[sk.id];
        if (t) {
          totalInjected += Number(t.injected_count || 0);
          totalActivated += Number(t.activated_count || 0);
        }
        const boundA = (cfg.agents || []).some(a => (a.skill_ids || []).includes(sk.id));
        const boundS = (cfg.squads || []).some(sq => (sq.skill_ids || []).includes(sk.id));
        const boundB = (cfg.bindings || []).some(b => (b.skill_ids || []).includes(sk.id));
        if (sk.global_shared || boundA || boundS || boundB) coveredCount++;
      });
      if (el("ma-skill-count")) el("ma-skill-count").textContent = String(allSkills.length);
      if (el("ma-skill-kpi-total")) el("ma-skill-kpi-total").textContent = String(allSkills.length);
      if (el("ma-skill-kpi-status")) el("ma-skill-kpi-status").textContent = `${pubCount} / ${draftCount} / ${depCount}`;
      if (el("ma-skill-kpi-telemetry")) el("ma-skill-kpi-telemetry").textContent = `${totalInjected} / ${totalActivated}`;
      if (el("ma-skill-kpi-coverage")) el("ma-skill-kpi-coverage").textContent = `${coveredCount} / ${allSkills.length} 项`;

      const filtered = allSkills.filter(skill => {
        const st = (skill.status || "published").toLowerCase();
        if (statusFilter !== "all" && st !== statusFilter) return false;
        const cp = (skill.compatibility || "all").toLowerCase();
        if (compatFilter !== "any" && cp !== compatFilter) return false;
        if (!query) return true;
        const haystack = [
          skill.id, skill.name, skill.description,
          ...(skill.tags || []), ...(skill.components || []), ...(skill.keywords || []),
        ].filter(Boolean).join(" ").toLowerCase();
        return haystack.includes(query);
      });
      if (!filtered.length) {
        list.append(text("p", allSkills.length ? "未找到符合筛选条件的共享技能。" : "暂无共享技能，点击“创建 Skill”开始。"));
        return;
      }
      filtered.forEach(skill => {
        const card = document.createElement("div"); card.className = "card card-body ma-skill-card";
        const head = document.createElement("div"); head.className = "ma-skill-card-head";
        const titleEl = text("h4", `${skill.name} (${skill.id})`);
        titleEl.style.margin = "0";
        const ver = skill.version || 1;
        const verBadge = text("span", `v${ver}`); verBadge.className = "ma-skill-badge";
        head.append(titleEl, verBadge);
        card.append(head);

        if (skill.description) {
          const desc = text("p", skill.description);
          desc.className = "ma-skill-card-desc";
          card.append(desc);
        }

        const badges = document.createElement("div");
        badges.className = "ma-skill-badges";
        const st = (skill.status || "published").toLowerCase();
        const stLabels = { published: "已发布", draft: "草稿", deprecated: "已废弃" };
        const stBadge = text("span", stLabels[st] || st);
        stBadge.className = `ma-skill-badge ma-skill-badge-${st}`;
        badges.append(stBadge);
        if (skill.global_shared) {
          const gb = text("span", "全员共享"); gb.className = "ma-skill-badge ma-skill-badge-always"; badges.append(gb);
        }
        const compat = (skill.compatibility || "all").toLowerCase();
        if (compat !== "all") {
          const cb = text("span", `仅 ${compat}`); cb.className = "ma-skill-badge"; badges.append(cb);
        }
        if (skill.always_apply) {
          const ab = text("span", "Always Apply"); ab.className = "ma-skill-badge ma-skill-badge-always"; badges.append(ab);
        }
        (skill.components || []).forEach(c => {
          const b = text("span", `组件:${c}`); b.className = "ma-skill-badge"; badges.append(b);
        });
        (skill.tags || []).forEach(t => {
          const b = text("span", `#${t}`); b.className = "ma-skill-badge"; badges.append(b);
        });
        if (skill.source?.kind === "agent") {
          const who = skill.source.agent_name || skill.source.agent_id || "未知专家";
          const execSuffix = skill.source.executor_id ? `/${skill.source.executor_id}` : "";
          const sb = text("span", `专家:${who}${execSuffix}`); sb.className = "ma-skill-badge"; badges.append(sb);
        } else if (skill.source?.kind && skill.source.kind !== "manual") {
          const sb = text("span", `来源:${skill.source.kind}`); sb.className = "ma-skill-badge"; badges.append(sb);
        }
        const tel = telMap[skill.id];
        if (tel && (tel.injected_count || tel.activated_count)) {
          const tb = text("span", `下发 ${tel.injected_count || 0} · 激活 ${tel.activated_count || 0}`);
          tb.className = "ma-skill-badge";
          badges.append(tb);
        }
        card.append(badges);

        const members = (cfg.agents || []).filter(agent => (agent.skill_ids || []).includes(skill.id));
        const squads = (cfg.squads || []).filter(sq => (sq.skill_ids || []).includes(skill.id));
        const bindings = (cfg.bindings || []).filter(b => (b.skill_ids || []).includes(skill.id));
        const shareParts = [];
        if (skill.global_shared) shareParts.push("全员默认共享（所有兼容智能体可用）");
        if (members.length) shareParts.push(`Agent：${members.map(a => a.name || a.id).join("、")}`);
        if (squads.length) shareParts.push(`小队：${squads.map(s => s.name || s.id).join("、")}`);
        if (bindings.length) shareParts.push(`组件：${bindings.map(b => b.component).join("、")}`);
        const shareLine = text("p", "已分享：" + (shareParts.join(" · ") || "尚未绑定"));
        shareLine.className = "ma-skill-card-shares";
        card.append(shareLine);

        const actions = document.createElement("div"); actions.className = "ma-actions";
        if (canManageDiag) {
          actions.append(
            button("编辑 / 分享", () => this.editMultiAgentSkill(skill.id)),
            button("版本历史", () => this.openSkillRevisionsModal(skill.id)),
            button("导出 Zip", () => this.exportSkillZip(skill.id)),
            button("静态体检", () => this.checkSkillFromList(skill.id)),
            button("删除技能", async () => {
              const ok = typeof this.confirmModal === "function"
                ? await this.confirmModal({
                    title: "删除技能确认",
                    message: `删除技能“${skill.name}”并移除所有 Agent 绑定？`,
                    desc: "从知识与技能目录中移除该定义，已配置该技能的 Agent 将解除关联。",
                    type: "danger",
                    confirmText: "确认删除"
                  })
                : (typeof confirm === "function" ? confirm(`删除技能“${skill.name}”并移除所有 Agent 绑定？`) : true);
              if (!ok) return;
              this.multiAgentConfigDirty = true;
              cfg.skills = cfg.skills.filter(item => item.id !== skill.id);
              cfg.agents.forEach(agent => { agent.skill_ids = (agent.skill_ids || []).filter(id => id !== skill.id); });
              (cfg.squads || []).forEach(sq => { sq.skill_ids = (sq.skill_ids || []).filter(id => id !== skill.id); });
              (cfg.bindings || []).forEach(b => { b.skill_ids = (b.skill_ids || []).filter(id => id !== skill.id); });
              this.closeMultiAgentSkillEditor();
              await this.publishMultiAgentConfig(); this.renderMultiAgentConfig();
            })
          );
        } else {
          actions.append(
            button("查看", () => this.editMultiAgentSkill(skill.id)),
            button("导出 Zip", () => this.exportSkillZip(skill.id))
          );
        }
        card.append(actions); list.append(card);
      });
    },

    async refreshSkillTelemetry() {
      try {
        const res = await this.multiAgentRequest("skills/telemetry", "GET");
        if (res && typeof res === "object") {
          this.multiAgentSkillTelemetry = res;
          this.renderMultiAgentSkills();
        }
      } catch (_) {}
    },

    editMultiAgentSkill(id) {
      this.resetMultiAgentSkillDesign();
      const cfg = this.multiAgentConfig;
      const skill = (cfg.skills || []).find(item => item.id === id);
      this.multiAgentEditingSkillID = skill?.id || null;
      this.openModal("modal-skill-editor");
      const editor = el("ma-skill-editor");
      if (editor) editor.hidden = false;
      const titleEl = el("ma-skill-editor-title");
      if (titleEl) titleEl.textContent = skill ? `编辑共享技能：${skill.name || skill.id}` : "创建共享技能";
      el("ma-skill-id").value = skill?.id || ""; el("ma-skill-id").disabled = !!skill;
      el("ma-skill-name").value = skill?.name || "";
      el("ma-skill-description").value = skill?.description || "";
      el("ma-skill-content").value = skill?.content || "";
      el("ma-skill-files").value = JSON.stringify(skill?.files || {}, null, 2);
      if (el("ma-skill-status")) el("ma-skill-status").value = skill?.status || "published";
      if (el("ma-skill-compatibility")) el("ma-skill-compatibility").value = skill?.compatibility || "all";
      if (el("ma-skill-always-apply")) el("ma-skill-always-apply").checked = Boolean(skill?.always_apply);
      if (el("ma-skill-global-shared")) el("ma-skill-global-shared").checked = Boolean(skill?.global_shared);
      this._skillAutoPublishUserTouched = false;
      if (el("ma-skill-design-creator-agent")) el("ma-skill-design-creator-agent").value = "";
      if (el("ma-skill-design-auto-publish")) el("ma-skill-design-auto-publish").checked = false;
      if (el("ma-skill-design-share-mode")) el("ma-skill-design-share-mode").value = "global";
      if (el("ma-skill-tags")) el("ma-skill-tags").value = (skill?.tags || []).join(", ");
      if (el("ma-skill-components")) el("ma-skill-components").value = (skill?.components || []).join(", ");
      if (el("ma-skill-keywords")) el("ma-skill-keywords").value = (skill?.keywords || []).join(", ");
      if (el("ma-skill-requires-bins")) el("ma-skill-requires-bins").value = (skill?.requires_bins || []).join(", ");
      if (el("ma-skill-requires-tools")) el("ma-skill-requires-tools").value = (skill?.requires_tools || []).join(", ");
      if (el("ma-skill-change-note")) el("ma-skill-change-note").value = "";
      const advMeta = el("ma-skill-advanced-meta");
      const advCount = [
        ...(skill?.tags || []),
        ...(skill?.components || []),
        ...(skill?.keywords || []),
        ...(skill?.requires_bins || []),
        ...(skill?.requires_tools || []),
      ].filter(Boolean).length;
      if (el("ma-skill-advanced-meta-badge")) el("ma-skill-advanced-meta-badge").textContent = advCount ? `已配 ${advCount} 项` : "可选";
      if (advMeta) advMeta.open = advCount > 0;
      const rawWrap = el("ma-skill-raw-fields-wrap");
      if (rawWrap) rawWrap.hidden = true;
      const checkBox = el("ma-skill-check-result");
      if (checkBox) { checkBox.hidden = true; checkBox.replaceChildren(); }
      el("ma-skill-message").textContent = "";
      this.multiAgentSkillActiveFile = "SKILL.md";
      this.renderSkillFileWorkbench();
      this.renderMultiAgentSkillAgentCheckboxes(id);
      this.populateMultiAgentDesignAdvancedOptions("skill");
      this.resetSkillAutoBuild(false);
      this.populateSkillAutoBuildCreators();
      this.switchSkillEditorMode(skill ? "manual" : "autobuild");
      if (!this._aiConfigData && !this._effectiveAIConfigData && typeof this.loadEffectiveAIConfig === "function") {
        this.loadEffectiveAIConfig().then(() => this.populateMultiAgentDesignAdvancedOptions("skill")).catch(() => {});
      }
      setTimeout(() => {
        const target = el("ma-skill-id").disabled ? el("ma-skill-name") : el("ma-skill-id");
        if (target) target.focus();
      }, 50);
    },

    parseSkillFilesObject() {
      const filesEl = el("ma-skill-files");
      if (!filesEl) return {};
      try {
        const parsed = JSON.parse(filesEl.value || "{}");
        if (!parsed || Array.isArray(parsed) || typeof parsed !== "object") return {};
        return parsed;
      } catch (_) {
        return {};
      }
    },

    renderSkillFileWorkbench() {
      const tree = el("ma-skill-file-tree");
      const editor = el("ma-skill-active-file-editor");
      const label = el("ma-skill-active-file-label");
      const delBtn = el("ma-skill-delete-file-btn");
      if (!tree || !editor) return;
      const files = this.parseSkillFilesObject();
      const names = ["SKILL.md", ...Object.keys(files).sort()];
      if (!names.includes(this.multiAgentSkillActiveFile)) {
        this.multiAgentSkillActiveFile = "SKILL.md";
      }
      tree.replaceChildren();
      names.forEach(name => {
        const item = document.createElement("button");
        item.type = "button";
        item.className = "ma-skill-tree-item" + (name === this.multiAgentSkillActiveFile ? " active" : "");
        const icon = name === "SKILL.md" ? "📝" : (name.startsWith("scripts/") ? "⚙️" : (name.startsWith("references/") ? "📖" : "📎"));
        item.textContent = `${icon} ${name}`;
        item.onclick = () => this.selectSkillWorkbenchFile(name);
        tree.append(item);
      });
      if (label) label.textContent = this.multiAgentSkillActiveFile;
      if (this.multiAgentSkillActiveFile === "SKILL.md") {
        editor.value = el("ma-skill-content")?.value || "";
        if (delBtn) delBtn.hidden = true;
      } else {
        editor.value = files[this.multiAgentSkillActiveFile] ?? "";
        if (delBtn) delBtn.hidden = false;
      }
      this.updateSkillActiveFileStats(editor.value);
    },

    updateSkillActiveFileStats(content) {
      const statsEl = el("ma-skill-active-file-stats");
      if (!statsEl) return;
      const str = String(content || "");
      const lines = str ? str.split(/\r?\n/).length : 0;
      const bytes = str.length;
      statsEl.textContent = `${lines} 行 · ${bytes} 字符`;
    },

    addSkillTemplateFile(kind) {
      const files = this.parseSkillFilesObject();
      const base = kind === "script" ? "scripts/analyze.sh" : "references/checklist.md";
      const extIdx = base.lastIndexOf(".");
      let candidate = base;
      let n = 2;
      while (candidate in files) {
        candidate = `${base.slice(0, extIdx)}-${n}${base.slice(extIdx)}`;
        n++;
      }
      files[candidate] = kind === "script"
        ? "#!/bin/sh\n# 输入参数: $1 日志文件路径\nset -eu\n# 在此编写只读分析逻辑\n"
        : "# 检查清单\n\n- [ ] 核实时间窗口与日志完整性\n- [ ] 验证关键错误码与反证条件\n";
      if (el("ma-skill-files")) el("ma-skill-files").value = JSON.stringify(files, null, 2);
      this.multiAgentSkillActiveFile = candidate;
      this.renderSkillFileWorkbench();
    },

    selectSkillWorkbenchFile(name) {
      this.multiAgentSkillActiveFile = name || "SKILL.md";
      this.renderSkillFileWorkbench();
    },

    onSkillWorkbenchEditorInput() {
      const editor = el("ma-skill-active-file-editor");
      if (!editor) return;
      this.updateSkillActiveFileStats(editor.value);
      if (this.multiAgentSkillActiveFile === "SKILL.md") {
        const contentEl = el("ma-skill-content");
        if (contentEl) contentEl.value = editor.value;
        return;
      }
      const files = this.parseSkillFilesObject();
      files[this.multiAgentSkillActiveFile] = editor.value;
      const filesEl = el("ma-skill-files");
      if (filesEl) filesEl.value = JSON.stringify(files, null, 2);
    },

    syncSkillWorkbenchFromFields() {
      this.renderSkillFileWorkbench();
    },

    async addSkillWorkbenchFile(presetPath) {
      let rel = presetPath;
      if (!rel) {
        rel = typeof this.promptModal === "function"
          ? await this.promptModal({ title: "新建附属文件", message: "请输入相对路径（如 references/checklist.md 或 scripts/analyze.py）", defaultValue: "references/checklist.md" })
          : (typeof prompt === "function" ? prompt("请输入附属文件相对路径：", "references/checklist.md") : "");
      }
      rel = String(rel || "").trim().replace(/\\/g, "/").replace(/^\/+/, "");
      if (!rel || rel.toLowerCase() === "skill.md" || rel.includes("..")) {
        if (el("ma-skill-message")) el("ma-skill-message").textContent = "附属文件路径非法或与 SKILL.md 冲突。";
        return;
      }
      const files = this.parseSkillFilesObject();
      if (!(rel in files)) files[rel] = "";
      if (el("ma-skill-files")) el("ma-skill-files").value = JSON.stringify(files, null, 2);
      this.multiAgentSkillActiveFile = rel;
      this.renderSkillFileWorkbench();
    },

    deleteSkillWorkbenchFile() {
      if (!this.multiAgentSkillActiveFile || this.multiAgentSkillActiveFile === "SKILL.md") return;
      const files = this.parseSkillFilesObject();
      delete files[this.multiAgentSkillActiveFile];
      if (el("ma-skill-files")) el("ma-skill-files").value = JSON.stringify(files, null, 2);
      this.multiAgentSkillActiveFile = "SKILL.md";
      this.renderSkillFileWorkbench();
    },

    triggerSkillFileUpload() {
      const inp = el("ma-skill-file-upload");
      if (inp && typeof inp.click === "function") inp.click();
    },

    async handleSkillFileUpload(input) {
      const file = input?.files?.[0];
      if (!file) return;
      try {
        const content = await file.text();
        const isScript = /\.(sh|bash|py)$/i.test(file.name);
        const rel = `${isScript ? "scripts" : "references"}/${file.name.replace(/[^a-zA-Z0-9_.-]/g, "_")}`;
        const files = this.parseSkillFilesObject();
        files[rel] = content;
        if (el("ma-skill-files")) el("ma-skill-files").value = JSON.stringify(files, null, 2);
        this.multiAgentSkillActiveFile = rel;
        this.renderSkillFileWorkbench();
      } catch (e) {
        if (el("ma-skill-message")) el("ma-skill-message").textContent = "读取上传文件失败：" + e.message;
      } finally {
        if (input) input.value = "";
      }
    },

    toggleSkillRawJSON() {
      const wrap = el("ma-skill-raw-fields-wrap") || el("ma-skill-raw-files-wrap");
      if (!wrap) return;
      wrap.hidden = !wrap.hidden;
    },

    renderSkillCheckResult(res, targetEl) {
      const box = targetEl || el("ma-skill-check-result");
      if (!box || !res) return;
      box.replaceChildren();
      box.hidden = false;
      const header = text("strong", res.passed ? "✅ 静态体检通过" : "❌ 存在阻断性安全风险");
      box.append(header);
      if (Array.isArray(res.checked_scripts) && res.checked_scripts.length) {
        box.append(text("div", `已检查脚本/数据文件：${res.checked_scripts.join("、")}`));
      }
      const findings = res.findings || [];
      if (!findings.length) {
        box.append(text("div", "未发现安全、语法或兼容性问题。"));
        return;
      }
      findings.forEach(f => {
        const prefix = f.severity === "blocker" ? "[阻断]" : "[警告]";
        const pathLabel = f.path ? ` (${f.path})` : "";
        box.append(text("div", `${prefix} [${f.category}]${pathLabel} ${f.message}`));
      });
    },

    async runSkillStaticCheck() {
      const id = el("ma-skill-id")?.value?.trim();
      const box = el("ma-skill-check-result");
      if (!id) {
        if (el("ma-skill-message")) el("ma-skill-message").textContent = "请先填写技能 ID 后再执行静态体检。";
        return;
      }
      if (this.multiAgentEditingSkillID) {
        try {
          const res = await this.multiAgentRequest(`skills/${encodeURIComponent(id)}/check`, "POST", {});
          this.renderSkillCheckResult(res, box);
        } catch (err) {
          if (box) { box.hidden = false; box.textContent = "静态体检失败：" + err.message; }
        }
        return;
      }
      // For unsaved drafts, perform lightweight client-side check before saving.
      const files = this.parseSkillFilesObject();
      const findings = [];
      const dangerRe = new RegExp("/dev/(tcp|udp)/|rm\\s+-[a-z]*rf\\s+/|mkfs\\.", "i");
      Object.entries(files).forEach(([p, c]) => {
        if (dangerRe.test(c)) {
          findings.push({ severity: "blocker", category: "security", path: p, message: "检测到高危命令模式" });
        }
      });
      this.renderSkillCheckResult({ passed: !findings.some(f => f.severity === "blocker"), findings, checked_scripts: Object.keys(files) }, box);
    },

    async checkSkillFromList(skillId) {
      try {
        const res = await this.multiAgentRequest(`skills/${encodeURIComponent(skillId)}/check`, "POST", {});
        const summary = res.passed
          ? `静态体检通过（${(res.findings || []).length} 条提醒）`
          : `静态体检未通过：${(res.findings || []).filter(f => f.severity === "blocker").map(f => f.message).join("；")}`;
        if (typeof this.alertModal === "function") {
          await this.alertModal({ title: `Skill 静态体检：${skillId}`, message: summary, type: res.passed ? "info" : "danger" });
        } else if (typeof this.showNotification === "function") {
          this.showNotification(summary, res.passed ? "success" : "error");
        }
      } catch (err) {
        if (typeof this.showNotification === "function") this.showNotification("静态体检失败：" + err.message, "error");
      }
    },

    async openSkillRevisionsModal(skillId) {
      this.openModal("modal-skill-revisions");
      const title = el("ma-skill-revisions-title");
      const list = el("ma-skill-revisions-list");
      const status = el("ma-skill-revisions-status");
      if (title) title.textContent = `技能版本历史：${skillId}`;
      if (list) list.replaceChildren();
      if (status) status.textContent = "加载版本历史中…";
      try {
        const revs = await this.multiAgentRequest(`skills/${encodeURIComponent(skillId)}/revisions`, "GET");
        if (!Array.isArray(revs) || !revs.length) {
          if (status) status.textContent = "暂无历史版本记录。";
          return;
        }
        if (status) status.textContent = `共 ${revs.length} 个历史版本。`;
        revs.forEach((rev, idx) => {
          const item = document.createElement("div");
          item.className = "ma-skill-rev-item";
          const head = document.createElement("div");
          head.style.cssText = "display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap;";
          head.append(text("strong", `v${rev.version} · ${(rev.content_sha256 || "").slice(0, 12)}`));
          const btns = document.createElement("div");
          btns.style.cssText = "display:flex;gap:6px;align-items:center;";
          const diffBox = document.createElement("div");
          diffBox.className = "ma-skill-rev-diff";
          diffBox.hidden = true;
          if (idx > 0) {
            const latestRev = revs[0];
            btns.append(button("🔍 查看差异", () => {
              diffBox.hidden = !diffBox.hidden;
              if (!diffBox.hidden && !diffBox.textContent) {
                const beforeText = rev.skill?.content || "";
                const afterText = latestRev.skill?.content || "";
                const linesA = beforeText.split(/\r?\n/);
                const linesB = afterText.split(/\r?\n/);
                const out = [`--- v${rev.version}`, `+++ v${latestRev.version} (当前)`];
                const maxLen = Math.max(linesA.length, linesB.length);
                for (let li = 0; li < maxLen; li++) {
                  if (linesA[li] !== linesB[li]) {
                    if (linesA[li] !== undefined) out.push(`- ${linesA[li]}`);
                    if (linesB[li] !== undefined) out.push(`+ ${linesB[li]}`);
                  }
                }
                diffBox.textContent = out.length > 2 ? out.join("\n") : "正文内容一致（可能仅元数据或附属文件变化）。";
              }
            }));
            btns.append(button(`回滚至 v${rev.version}`, () => this.rollbackSkillVersion(skillId, rev.version)));
          } else {
            const cur = text("span", "当前版本"); cur.className = "ma-skill-badge ma-skill-badge-published"; btns.append(cur);
          }
          head.append(btns);
          item.append(head);
          item.append(text("div", `变更人：${rev.changed_by || "-"} · 说明：${rev.change_note || "无"}`));
          item.append(diffBox);
          if (list) list.append(item);
        });
      } catch (err) {
        if (status) status.textContent = "加载失败：" + err.message;
      }
    },

    async rollbackSkillVersion(skillId, version) {
      if (typeof this.confirmModal === "function") {
        const ok = await this.confirmModal({
          title: "回滚技能版本",
          message: `确认将技能 ${skillId} 回滚至 v${version}？`,
          desc: "将基于该历史版本生成一个递增的新版本号，历史记录不会丢失。",
          type: "warning",
          confirmText: "确认回滚"
        });
        if (!ok) return;
      }
      try {
        const res = await this.multiAgentRequest(`skills/${encodeURIComponent(skillId)}/rollback`, "POST", { version });
        if (res?.skill && this.multiAgentConfig?.skills) {
          const idx = this.multiAgentConfig.skills.findIndex(s => s.id === skillId);
          if (idx >= 0) this.multiAgentConfig.skills[idx] = res.skill;
          this.renderMultiAgentSkills();
        }
        await this.openSkillRevisionsModal(skillId);
        if (typeof this.showNotification === "function") this.showNotification(`已回滚至 v${version}，生成新版本 v${res?.skill?.version || ""}`, "success");
      } catch (err) {
        if (el("ma-skill-revisions-status")) el("ma-skill-revisions-status").textContent = "回滚失败：" + err.message;
      }
    },

    async exportSkillZip(skillId) {
      const url = `/api/diagnosis/skills/${encodeURIComponent(skillId)}/export`;
      try {
        const resp = await this.api(url, "GET");
        if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
        const blob = await resp.blob();
        const a = document.createElement("a");
        a.href = URL.createObjectURL(blob);
        a.download = `${skillId}.zip`;
        document.body.append(a);
        a.click();
        a.remove();
      } catch (err) {
        if (typeof this.showNotification === "function") this.showNotification("导出失败：" + err.message, "error");
      }
    },

    openSkillImportModal() {
      if (el("ma-skill-import-status")) el("ma-skill-import-status").textContent = "";
      if (el("ma-skill-import-zip-file")) el("ma-skill-import-zip-file").value = "";
      if (el("ma-skill-import-zip-label")) el("ma-skill-import-zip-label").textContent = "拖拽 .zip / .skill 压缩包至此，或点击下方选择文件";
      if (el("ma-skill-import-url")) el("ma-skill-import-url").value = "";
      const checkBox = el("ma-skill-import-check-result");
      if (checkBox) { checkBox.hidden = true; checkBox.replaceChildren(); }
      this.switchSkillImportTab("zip");
      this.openModal("modal-skill-import");
    },

    switchSkillImportTab(tab) {
      const isZip = tab !== "url";
      const zipPane = el("ma-skill-import-pane-zip");
      const urlPane = el("ma-skill-import-pane-url");
      const zipBtn = el("ma-skill-import-tab-zip");
      const urlBtn = el("ma-skill-import-tab-url");
      if (zipPane) zipPane.hidden = !isZip;
      if (urlPane) urlPane.hidden = isZip;
      if (zipBtn) {
        zipBtn.classList.toggle("btn-primary", isZip);
        zipBtn.classList.toggle("btn-secondary", !isZip);
        zipBtn.setAttribute("aria-selected", String(isZip));
      }
      if (urlBtn) {
        urlBtn.classList.toggle("btn-primary", !isZip);
        urlBtn.classList.toggle("btn-secondary", isZip);
        urlBtn.setAttribute("aria-selected", String(!isZip));
      }
    },

    onSkillImportFileChange(input) {
      const f = input?.files?.[0];
      const lbl = el("ma-skill-import-zip-label");
      if (lbl) lbl.textContent = f ? `已选择：${f.name} (${f.size} 字节)` : "拖拽 .zip / .skill 压缩包至此，或点击下方选择文件";
    },

    onSkillImportDrop(event) {
      event.preventDefault();
      const dz = el("ma-skill-zip-dropzone");
      if (dz?.classList?.remove) dz.classList.remove("is-dragover");
      const f = event.dataTransfer?.files?.[0];
      const inp = el("ma-skill-import-zip-file");
      if (f && inp) {
        try { inp.files = event.dataTransfer.files; } catch (_) {}
        const lbl = el("ma-skill-import-zip-label");
        if (lbl) lbl.textContent = `已选择：${f.name} (${f.size} 字节)`;
      }
    },

    async submitSkillZipImport() {
      const fileInput = el("ma-skill-import-zip-file");
      const file = fileInput?.files?.[0];
      const status = el("ma-skill-import-status");
      if (!file) { if (status) status.textContent = "请先选择 .zip 或 .skill 文件。"; return; }
      const onConflict = el("ma-skill-import-conflict")?.value || "skip";
      const overrideID = el("ma-skill-import-id")?.value?.trim() || "";
      const fd = new FormData();
      fd.append("file", file);
      fd.append("on_conflict", onConflict);
      if (overrideID) fd.append("id", overrideID);
      try {
        if (status) status.textContent = "正在上传并校验技能包…";
        const resp = await this.api("/api/diagnosis/skills/import-zip", "POST", fd);
        const data = await resp.json().catch(() => ({}));
        if (!resp.ok) throw new Error(data.error || `HTTP ${resp.status}`);
        if (status) status.textContent = `导入完成 (${data.status || "ok"}): ${data.skill?.id || ""}`;
        if (data.check) this.renderSkillCheckResult(data.check, el("ma-skill-import-check-result"));
        await this.ensureMultiAgentConfig(true);
        this.renderMultiAgentSkills();
      } catch (err) {
        if (status) status.textContent = "导入失败：" + err.message;
      }
    },

    async submitSkillURLImport() {
      const rawURL = el("ma-skill-import-url")?.value?.trim() || "";
      const status = el("ma-skill-import-status");
      if (!rawURL) { if (status) status.textContent = "请输入有效的 HTTP(S) URL。"; return; }
      try {
        if (status) status.textContent = "正在拉取远程技能…";
        const data = await this.multiAgentRequest("skills/import-url", "POST", {
          url: rawURL,
          id: el("ma-skill-import-id")?.value?.trim() || "",
          on_conflict: el("ma-skill-import-conflict")?.value || "skip",
        });
        if (status) status.textContent = `导入完成 (${data.status || "ok"}): ${data.skill?.id || ""}`;
        if (data.check) this.renderSkillCheckResult(data.check, el("ma-skill-import-check-result"));
        await this.ensureMultiAgentConfig(true);
        this.renderMultiAgentSkills();
      } catch (err) {
        if (status) status.textContent = "导入失败：" + err.message;
      }
    },

    closeRuntimeSkillImportModal() {
      if (this.multiAgentRuntimeSyncPollTimer) {
        clearTimeout(this.multiAgentRuntimeSyncPollTimer);
        this.multiAgentRuntimeSyncPollTimer = null;
      }
      this.multiAgentRuntimeSyncPollCount = 0;
      this.closeModal("modal-runtime-skill-import");
    },

    async openRuntimeSkillImportModal() {
      this.openModal("modal-runtime-skill-import");
      const sel = el("ma-runtime-skill-select");
      const status = el("ma-runtime-skill-status");
      if (sel) sel.replaceChildren();
      if (status) status.textContent = "加载执行环境列表中…";
      try {
        const runtimes = await this.multiAgentRequest("runtimes", "GET");
        (runtimes || []).forEach(rt => {
          const opt = text("option", `${rt.name || rt.id} (${rt.online ? "在线" : "离线"})`);
          opt.value = rt.id;
          if (sel) sel.append(opt);
        });
        if (!(runtimes || []).length) {
          if (status) status.textContent = "暂无已注册的 Runtime 执行环境。";
          return;
        }
        if (sel && !sel.value) sel.value = runtimes[0].id;
        await this.loadRuntimeDiscoveredSkills();
      } catch (err) {
        if (status) status.textContent = "加载 Runtime 失败：" + err.message;
      }
    },

    async loadRuntimeDiscoveredSkills() {
      const rtID = el("ma-runtime-skill-select")?.value;
      const list = el("ma-runtime-skill-list");
      const status = el("ma-runtime-skill-status");
      if (!rtID || !list) return;
      list.replaceChildren();
      if (status) status.textContent = "查询已发现的本地技能…";
      try {
        const data = await this.multiAgentRequest(`runtimes/${encodeURIComponent(rtID)}/skills`, "GET");
        const banner = el("ma-runtime-skill-sync-banner");
        if (banner) {
          if (data?.sync_req?.skill_id) {
            banner.hidden = false;
            banner.textContent = `⏳ 正在等待客户端同步技能：${data.sync_req.skill_id}…`;
          } else if (data?.sync_res) {
            banner.hidden = false;
            banner.textContent = data.sync_res.error
              ? `❌ 上次同步失败：${data.sync_res.error}`
              : `✅ 上次同步完成：${data.sync_res.skill?.id || "ok"}`;
          } else {
            banner.hidden = true;
            banner.textContent = "";
          }
        }
        const items = data?.skills || [];
        if (!items.length) {
          if (status) status.textContent = "该 Runtime 未上报本地技能（需升级至支持扫描的 agent-cli）。";
          return;
        }
        const labelMap = { new: "新增", synced: "已同步", modified: "本地已更新" };
        items.forEach(item => {
          const row = document.createElement("div");
          row.className = "ma-skill-rev-item";
          const head = document.createElement("div");
          head.style.cssText = "display:flex;justify-content:space-between;align-items:center;gap:8px;";
          head.append(text("strong", `${item.name || item.id} (${item.id})`));
          const stBadge = text("span", labelMap[item.sync_status] || item.sync_status || "新增");
          stBadge.className = "ma-skill-badge";
          head.append(stBadge);
          row.append(head);
          row.append(text("div", `路径：${item.source_root} · 文件数：${item.file_count || 1} · SHA: ${(item.content_sha256 || "").slice(0, 10)}`));
          if (item.sync_status !== "synced") {
            const btnLabel = item.sync_status === "modified" ? "重新同步 (Re-sync)" : "导入至共享库";
            row.append(button(btnLabel, () => this.importRuntimeSkill(rtID, item.id, item.source_root)));
          }
          list.append(row);
        });
        if (status) status.textContent = `共发现 ${items.length} 个本地技能。`;
      } catch (err) {
        if (status) status.textContent = "加载失败：" + err.message;
      }
    },

    async importRuntimeSkill(rtID, skillID, sourceRoot) {
      const status = el("ma-runtime-skill-status");
      try {
        const res = await this.multiAgentRequest(`runtimes/${encodeURIComponent(rtID)}/skills/import`, "POST", {
          skill_id: skillID,
          source_root: sourceRoot,
        });
        if (status) status.textContent = res?.message || `已下发技能同步请求：${skillID}，客户端下次心跳后自动完成导入。`;
        if (this.multiAgentRuntimeSyncPollTimer) clearTimeout(this.multiAgentRuntimeSyncPollTimer);
        this.multiAgentRuntimeSyncPollCount = 0;
        const poll = async () => {
          this.multiAgentRuntimeSyncPollCount++;
          if (this.multiAgentRuntimeSyncPollCount > 6) {
            this.multiAgentRuntimeSyncPollTimer = null;
            return;
          }
          await this.loadRuntimeDiscoveredSkills();
          const bannerText = el("ma-runtime-skill-sync-banner")?.textContent || "";
          if (bannerText.includes("正在等待")) {
            this.multiAgentRuntimeSyncPollTimer = setTimeout(poll, 2500);
          } else {
            this.multiAgentRuntimeSyncPollTimer = null;
            if (typeof this.ensureMultiAgentConfig === "function") await this.ensureMultiAgentConfig(true);
            this.renderMultiAgentSkills();
          }
        };
        this.multiAgentRuntimeSyncPollTimer = setTimeout(poll, 2500);
      } catch (err) {
        if (status) status.textContent = "下发同步失败：" + err.message;
      }
    },

    async distillSkillFromJob(jobID) {
      const targetJobID = jobID || this.multiAgentJob?.id;
      if (!targetJobID) return;
      this.editMultiAgentSkill("");
      const descEl = el("ma-skill-design-description");
      if (descEl) descEl.value = `从已完成任务 ${targetJobID} 自动沉淀的共享诊断 Skill`;
      const selectedCreatorID = el("ma-skill-design-creator-agent")?.value || "";
      const selectedCreatorAgent = selectedCreatorID
        ? (this.multiAgentConfig?.agents || []).find(a => a && a.id === selectedCreatorID && a.executor === "remote")
        : null;
      if (!selectedCreatorAgent) {
        el("ma-skill-design-status").textContent = "已移除内置 Manager 方式沉淀 Skill，请先在「执行器与环境」接入客户端并配置绑定远程执行器的专家智能体。";
        this.updateSkillDesignPublishUI?.(false);
        return;
      }
      const creatorLabel = `专家·${selectedCreatorAgent.name || selectedCreatorAgent.id}`;
      el("ma-skill-design-status").textContent = `正在从诊断任务提取关键证据链并由 ${creatorLabel} 通过远程执行器提炼与审核 Skill…`;
      this.resetMultiAgentDesignProcess("skill", true);
      if (this.multiAgentSkillDesignRequest) this.multiAgentSkillDesignRequest.abort();
      const controller = new AbortController();
      this.multiAgentSkillDesignRequest = controller;
      try {
        const result = await this.multiAgentRequest(`jobs/${encodeURIComponent(targetJobID)}/distill-skill`, "POST", { creator_agent_id: selectedCreatorID }, {
          signal: controller.signal,
          onDesignEvent: step => {
            if (this.multiAgentSkillDesignRequest === controller) this.renderMultiAgentDesignStep("skill", step);
          },
          onDesignProgress: prog => {
            if (this.multiAgentSkillDesignRequest === controller) this.renderMultiAgentDesignLiveProgress("skill", prog);
          },
        });
        if (this.multiAgentSkillDesignRequest !== controller) return;
        this.multiAgentSkillDesignResult = result;
        const draft = result.draft;
        this.multiAgentSkillDesignSnapshot = this.captureMultiAgentSkillDesignSnapshot();
        el("ma-skill-design-draft").value = `${draft.name} (${draft.id})\n${draft.description}\n\n${draft.content}`;
        el("ma-skill-design-review").textContent = `${result.review.approved ? "审核通过" : "审核未通过"}：${result.review.summary}`;
        this.renderSkillDesignPreviewPanels(result, this.captureMultiAgentSkillDraft());
        el("ma-skill-design-preview").hidden = false;
        el("ma-skill-design-apply").disabled = !result.review.approved;
        el("ma-skill-design-status").textContent = result.review.approved
          ? "已从诊断任务完成 Skill 提炼与审核，点击回填草稿后保存即可复用。"
          : "提炼草稿未通过审核，可查看意见或带风险回填人工修订。";
      } catch (err) {
        if (this.multiAgentSkillDesignRequest === controller && err.name !== "AbortError") {
          el("ma-skill-design-status").textContent = "沉淀 Skill 失败：" + err.message;
        }
      } finally {
        if (this.multiAgentSkillDesignRequest === controller) {
          this.multiAgentSkillDesignRequest = null;
          this.renderMultiAgentDesignLiveProgress("skill", null);
        }
      }
    },

    renderMultiAgentSkillAgentCheckboxes(skillId) {
      const cfg = this.multiAgentConfig;
      const select = el("ma-skill-agents");
      const container = el("ma-skill-agents-checkboxes");
      if (select) select.replaceChildren();
      if (container) container.replaceChildren();

      cfg.agents.forEach(agent => {
        const isSelected = skillId ? (agent.skill_ids || []).includes(skillId) : false;

        if (select) {
          const option = text("option", agent.name || agent.id);
          option.value = agent.id;
          option.selected = isSelected;
          select.append(option);
        }

        if (container) {
          const card = document.createElement("label");
          card.className = `ma-checkbox-card ${isSelected ? "checked" : ""}`;
          card.htmlFor = `ma-cb-skill-agent-${agent.id}`;

          const cb = document.createElement("input");
          cb.type = "checkbox";
          cb.id = `ma-cb-skill-agent-${agent.id}`;
          cb.value = agent.id;
          cb.checked = isSelected;

          const labelSpan = text("span", agent.name || agent.id);
          labelSpan.className = "ma-cb-label";

          const badgeSpan = text("span", agent.id);
          badgeSpan.className = "ma-cb-badge";

          cb.onchange = () => {
            if (cb.checked) card.classList.add("checked");
            else card.classList.remove("checked");
            if (select) {
              const opt = Array.from(select.options).find(o => o.value === agent.id);
              if (opt) opt.selected = cb.checked;
            }
          };

          card.append(cb, labelSpan, badgeSpan);
          container.append(card);
        }
      });
    },

    closeMultiAgentSkillEditor() {
      this.resetMultiAgentSkillDesign();
      this.resetSkillAutoBuild(false);
      this.multiAgentEditingSkillID = null;
      this._pendingSkillLinkForAgent = false;
      const skillModal = el("modal-skill-editor");
      if (skillModal && skillModal.style) skillModal.style.zIndex = "1100";
      this.closeModal("modal-skill-editor");
      const editor = el("ma-skill-editor");
      if (editor) editor.hidden = true;
    },

    resetMultiAgentSkillDesign() {
      if (this.multiAgentSkillDesignRequest) this.multiAgentSkillDesignRequest.abort();
      this.multiAgentSkillDesignRequest = null;
      this.multiAgentSkillDesignResult = null;
      this.multiAgentSkillDesignSnapshot = null;
      this.multiAgentSkillForceApply = false;
      this.resetMultiAgentDesignProcess("skill");
      this.renderMultiAgentDesignLiveProgress("skill", null);
      el("ma-skill-design-description").value = "";
      el("ma-skill-design-status").textContent = "";
      el("ma-skill-design-preview").hidden = true;
      el("ma-skill-design-apply").disabled = true;
      el("ma-skill-design-generate").disabled = false;
      const stopBtn = el("ma-skill-design-stop");
      if (stopBtn) stopBtn.hidden = true;
      const forceBtn = el("ma-skill-design-force-apply");
      if (forceBtn) forceBtn.hidden = true;
      const forceConfirm = el("ma-skill-design-force-confirm");
      if (forceConfirm) forceConfirm.hidden = true;
      const conflictBar = el("ma-skill-design-conflict-bar");
      if (conflictBar) conflictBar.hidden = true;
      const refineInput = el("ma-skill-design-refine-input");
      if (refineInput) refineInput.value = "";
    },

    stopMultiAgentSkillDesign() {
      if (!this.multiAgentSkillDesignRequest) return;
      this.multiAgentSkillDesignRequest.abort();
      this.multiAgentSkillDesignRequest = null;
      this.renderMultiAgentDesignLiveProgress("skill", null);
      el("ma-skill-design-generate").disabled = false;
      const stopBtn = el("ma-skill-design-stop");
      if (stopBtn) stopBtn.hidden = true;
      el("ma-skill-design-status").textContent = "已手动停止生成。可调整需求后重新生成。";
    },

    captureMultiAgentSkillDraft() {
      return {
        id: el("ma-skill-id").value.trim(), name: el("ma-skill-name").value,
        description: el("ma-skill-description").value, content: el("ma-skill-content").value,
        files: JSON.parse(el("ma-skill-files").value || "{}"),
      };
    },

    captureMultiAgentSkillDesignSnapshot() {
      return JSON.stringify({
        current: this.captureMultiAgentSkillDraft(),
        editing_id: this.multiAgentEditingSkillID,
        agents: Array.from(el("ma-skill-agents").selectedOptions).map(option => option.value),
      });
    },

    async refineMultiAgentSkillDraft() {
      const input = el("ma-skill-design-refine-input");
      const note = input ? input.value.trim() : "";
      if (!note) {
        el("ma-skill-design-status").textContent = "请输入增量微调要求。";
        return;
      }
      await this.generateMultiAgentSkillDraft({
        refinementNote: note,
        overrideCurrent: this.multiAgentSkillDesignResult?.draft || null,
      });
    },

    async generateMultiAgentSkillDraft(options = {}) {
      const description = el("ma-skill-design-description").value.trim();
      if (!description) { el("ma-skill-design-status").textContent = "请先描述 Skill 要完成的任务。"; return; }
      let formCurrent;
      try {
        formCurrent = this.captureMultiAgentSkillDraft();
        if (!formCurrent.files || Array.isArray(formCurrent.files) || typeof formCurrent.files !== "object" || Object.values(formCurrent.files).some(value => typeof value !== "string")) throw new Error("附属文件必须是路径到文本的 JSON 对象。");
        this.multiAgentSkillDesignSnapshot = this.captureMultiAgentSkillDesignSnapshot();
      } catch (error) { el("ma-skill-design-status").textContent = "请先修正当前附属文件 JSON：" + error.message; return; }
      const requestCurrent = options.overrideCurrent || formCurrent;
      if (this.multiAgentSkillDesignRequest) this.multiAgentSkillDesignRequest.abort();
      const controller = new AbortController();
      this.multiAgentSkillDesignRequest = controller;
      this.multiAgentSkillDesignResult = null;
      this.multiAgentSkillForceApply = false;
      el("ma-skill-design-preview").hidden = true;
      el("ma-skill-design-apply").disabled = true;
      el("ma-skill-design-generate").disabled = true;
      const stopBtn = el("ma-skill-design-stop");
      if (stopBtn) stopBtn.hidden = false;
      const forceBtn = el("ma-skill-design-force-apply");
      if (forceBtn) forceBtn.hidden = true;
      const forceConfirm = el("ma-skill-design-force-confirm");
      if (forceConfirm) forceConfirm.hidden = true;
      const conflictBar = el("ma-skill-design-conflict-bar");
      if (conflictBar) conflictBar.hidden = true;
      this.resetMultiAgentDesignProcess("skill", true);
      const selectedCreatorID = el("ma-skill-design-creator-agent")?.value || "";
      const selectedCreatorAgent = selectedCreatorID ? (this.multiAgentConfig?.agents || []).find(a => a && a.id === selectedCreatorID && a.executor === "remote") : null;
      if (!selectedCreatorAgent) {
        el("ma-skill-design-status").textContent = "已移除内置 Manager 创建 Skill 方式，请先选择绑定远程执行器的专家智能体。";
        this.updateSkillDesignPublishUI(false);
        return;
      }
      const creatorLabel = `专家·${selectedCreatorAgent.name || selectedCreatorAgent.id}`;
      this.renderMultiAgentDesignLiveProgress("skill", { round: 1, assistant_name: creatorLabel, chars: 0, elapsed_ms: 0, status: "初始化请求…" });
      el("ma-skill-design-status").textContent = options.refinementNote
        ? "正在基于当前草稿进行增量微调并重新审核，请稍候…"
        : `${creatorLabel}正在通过远程执行器生成与审核，未通过将自动打回修改并再次审核，请稍候…`;
      try {
        const reqBody = {
          description,
          current: requestCurrent,
          editing_id: this.multiAgentEditingSkillID || "",
          ...this.collectMultiAgentDesignAdvancedOptions("skill"),
        };
        if (options.refinementNote) reqBody.refinement_note = options.refinementNote;
        const result = await this.multiAgentRequest("config/skill-design", "POST", reqBody, {
          signal: controller.signal,
          onDesignEvent: step => {
            if (this.multiAgentSkillDesignRequest === controller) this.renderMultiAgentDesignStep("skill", step);
          },
          onDesignProgress: prog => {
            if (this.multiAgentSkillDesignRequest === controller) this.renderMultiAgentDesignLiveProgress("skill", prog);
          },
        });
        if (this.multiAgentSkillDesignRequest !== controller) return;
        (result.process || []).forEach(step => this.renderMultiAgentDesignStep("skill", step));
        this.multiAgentSkillDesignResult = result;
        const draft = result.draft;
        el("ma-skill-design-draft").value = `${draft.name} (${draft.id})\n${draft.description}\n\n${draft.content}\n\n附属文件：\n${JSON.stringify(draft.files || {}, null, 2)}`;
        el("ma-skill-design-review").textContent = `${result.review.approved ? "审核通过" : "审核未通过"}：${result.review.summary}\n${(result.review.issues || []).join("\n")}`;
        el("ma-skill-design-history").textContent = (result.rounds || []).map(round => `第 ${round.round} 轮 · ${round.review.approved ? "通过" : "打回修改"}：${round.review.summary}\n${(round.review.issues || []).join("\n")}`).join("\n\n");
        el("ma-skill-design-notes").textContent = `假设：\n${(draft.assumptions || []).join("\n") || "无"}\n待补充：\n${(draft.missing || []).join("\n") || "无"}`;
        this.renderSkillDesignPreviewPanels(result, formCurrent);
        el("ma-skill-design-preview").hidden = false;
        if (result.published && result.saved_skill) {
          const saved = result.saved_skill;
          const cfg = this.multiAgentConfig;
          if (cfg) {
            cfg.skills ||= [];
            const existIdx = cfg.skills.findIndex(item => item.id === saved.id);
            if (existIdx >= 0) cfg.skills[existIdx] = saved;
            else cfg.skills.push(saved);
            if (Array.isArray(result.shared_agent_ids) && result.shared_agent_ids.length > 0) {
              const sharedSet = new Set(result.shared_agent_ids);
              (cfg.agents || []).forEach(ag => {
                ag.skill_ids = (ag.skill_ids || []).filter(id => id !== saved.id);
                if (sharedSet.has(ag.id)) ag.skill_ids.push(saved.id);
              });
            }
          }
          el("ma-skill-id").value = saved.id;
          el("ma-skill-id").disabled = true;
          el("ma-skill-name").value = saved.name;
          el("ma-skill-description").value = saved.description || "";
          el("ma-skill-content").value = saved.content || "";
          el("ma-skill-files").value = JSON.stringify(saved.files || {}, null, 2);
          if (saved.status && el("ma-skill-status")) el("ma-skill-status").value = saved.status;
          if (saved.compatibility && el("ma-skill-compatibility")) el("ma-skill-compatibility").value = saved.compatibility;
          if (el("ma-skill-always-apply")) el("ma-skill-always-apply").checked = Boolean(saved.always_apply);
          if (el("ma-skill-global-shared")) el("ma-skill-global-shared").checked = Boolean(saved.global_shared);
          if (el("ma-skill-tags")) el("ma-skill-tags").value = (saved.tags || []).join(", ");
          if (el("ma-skill-components")) el("ma-skill-components").value = (saved.components || []).join(", ");
          if (el("ma-skill-keywords")) el("ma-skill-keywords").value = (saved.keywords || []).join(", ");
          if (el("ma-skill-requires-bins")) el("ma-skill-requires-bins").value = (saved.requires_bins || []).join(", ");
          if (el("ma-skill-requires-tools")) el("ma-skill-requires-tools").value = (saved.requires_tools || []).join(", ");
          this.multiAgentEditingSkillID = saved.id;
          if (typeof this.renderSkillFileWorkbench === "function") this.renderSkillFileWorkbench();
          if (typeof this.renderMultiAgentSkillAgentCheckboxes === "function") this.renderMultiAgentSkillAgentCheckboxes(saved.id);
          if (typeof this.renderMultiAgentSkills === "function") this.renderMultiAgentSkills();
          if (typeof this.renderMultiAgentExpertList === "function") this.renderMultiAgentExpertList();
          el("ma-skill-design-apply").disabled = true;
          if (forceBtn) forceBtn.hidden = true;
          const byLabel = result.creator_agent_name || result.creator_agent_id || "AI 助手";
          const shareSummary = saved.global_shared
            ? "已设为全员默认共享（所有兼容智能体直接可用）"
            : (Array.isArray(result.shared_agent_ids) && result.shared_agent_ids.length
              ? `已共享给 ${result.shared_agent_ids.length} 个智能体`
              : "已存入共享技能库");
          const warnSuffix = result.publish_error ? `（提示：${result.publish_error}）` : "";
          el("ma-skill-design-status").textContent = `✅ 已由「${byLabel}」生成并发布至共享技能库：${saved.name} (${saved.id} v${saved.version || 1})，${shareSummary}。${warnSuffix}`;
          if (typeof this.showNotification === "function") {
            this.showNotification(`已发布共享技能「${saved.name}」`, "success");
          }
        } else {
          el("ma-skill-design-apply").disabled = !result.review.approved;
          if (forceBtn) forceBtn.hidden = Boolean(result.review.approved);
          if (result.publish_error) {
            el("ma-skill-design-status").textContent = `⚠️ 生成与审核已完成，但自动发布未成功：${result.publish_error}。可在下方预览或手动回填修订。`;
          } else {
            el("ma-skill-design-status").textContent = result.review.approved
              ? `生成与审核完成，共 ${result.rounds.length} 轮，可回填草稿。`
              : result.stop_reason === "timeout"
                ? "自动修改审核已超时，展示最后已审核但未通过的草稿，不能回填。请补充需求或选择带风险回填后人工修订。"
                : "自动修改审核达到轮次上限，仍未通过，不能回填。请根据审核意见补充需求或选择带风险回填后人工修订。";
          }
        }
      } catch (error) {
        if (this.multiAgentSkillDesignRequest === controller && error.name !== "AbortError") el("ma-skill-design-status").textContent = "生成或审核失败：" + error.message;
      } finally {
        if (this.multiAgentSkillDesignRequest === controller) {
          this.multiAgentSkillDesignRequest = null;
          el("ma-skill-design-generate").disabled = false;
          if (stopBtn) stopBtn.hidden = true;
          this.renderMultiAgentDesignLiveProgress("skill", null);
          this.updateSkillDesignPublishUI(false);
        }
      }
    },

    requestForceApplySkillDraft() {
      const result = this.multiAgentSkillDesignResult;
      if (!result?.draft) return;
      const box = el("ma-skill-design-force-confirm");
      if (!box) return;
      const txt = el("ma-skill-design-force-confirm-text");
      if (txt) {
        const cnt = (result.review?.issues || []).length;
        txt.textContent = `当前草稿仍有 ${cnt} 条未解决审核意见，确认带风险回填至表单由您人工修订？`;
      }
      box.hidden = false;
    },

    dismissSkillRiskConfirm() {
      const box = el("ma-skill-design-force-confirm");
      if (box) box.hidden = true;
    },

    confirmForceApplySkillDraft() {
      this.dismissSkillRiskConfirm();
      this.multiAgentSkillForceApply = true;
      this.applyMultiAgentSkillDraft(false, true);
    },

    dismissSkillConflict() {
      const bar = el("ma-skill-design-conflict-bar");
      if (bar) bar.hidden = true;
    },

    applyMultiAgentSkillDraft(forceOverwrite = false, allowUnapproved = false) {
      const result = this.multiAgentSkillDesignResult;
      const riskAllowed = allowUnapproved || Boolean(this.multiAgentSkillForceApply);
      if (!result?.draft || (!result.review?.approved && !riskAllowed)) return;
      let snapshot;
      try { snapshot = this.captureMultiAgentSkillDesignSnapshot(); } catch (error) { el("ma-skill-design-status").textContent = "表单 JSON 已修改，请修正后重新生成。"; return; }
      if (!forceOverwrite && snapshot !== this.multiAgentSkillDesignSnapshot) {
        el("ma-skill-design-status").textContent = "表单已修改，请重新生成并审核，避免覆盖您的修改。";
        const bar = el("ma-skill-design-conflict-bar");
        if (bar) bar.hidden = false;
        return;
      }
      this.dismissSkillConflict();
      const draft = result.draft;
      if ((this.multiAgentConfig.skills || []).some(skill => skill.id === draft.id && skill.id !== this.multiAgentEditingSkillID)) { el("ma-skill-design-status").textContent = "技能 ID 已存在，请调整 ID 后重新生成。"; return; }
      if (this.multiAgentEditingSkillID && draft.id !== this.multiAgentEditingSkillID) { el("ma-skill-design-status").textContent = "草稿不能更改已有技能 ID，请重新生成。"; return; }
      el("ma-skill-id").value = draft.id;
      el("ma-skill-name").value = draft.name;
      el("ma-skill-description").value = draft.description;
      el("ma-skill-content").value = draft.content;
      el("ma-skill-files").value = JSON.stringify(draft.files || {}, null, 2);
      if (draft.status && el("ma-skill-status")) el("ma-skill-status").value = draft.status;
      if (draft.compatibility && el("ma-skill-compatibility")) el("ma-skill-compatibility").value = draft.compatibility;
      if (el("ma-skill-always-apply") && typeof draft.always_apply === "boolean") el("ma-skill-always-apply").checked = draft.always_apply;
      if (Array.isArray(draft.tags) && el("ma-skill-tags")) el("ma-skill-tags").value = draft.tags.join(", ");
      if (Array.isArray(draft.components) && el("ma-skill-components")) el("ma-skill-components").value = draft.components.join(", ");
      if (Array.isArray(draft.keywords) && el("ma-skill-keywords")) el("ma-skill-keywords").value = draft.keywords.join(", ");
      if (Array.isArray(draft.requires_bins) && el("ma-skill-requires-bins")) el("ma-skill-requires-bins").value = draft.requires_bins.join(", ");
      if (Array.isArray(draft.requires_tools) && el("ma-skill-requires-tools")) el("ma-skill-requires-tools").value = draft.requires_tools.join(", ");
      this.renderSkillFileWorkbench();
      this.multiAgentSkillDesignResult = null;
      this.multiAgentSkillForceApply = false;
      el("ma-skill-design-apply").disabled = true;
      const forceBtn = el("ma-skill-design-force-apply");
      if (forceBtn) forceBtn.hidden = true;
      el("ma-skill-design-status").textContent = riskAllowed
        ? "已带风险回填未通过审核的 Skill 草稿。请人工修订并检查后保存共享技能。"
        : "已回填审核通过的 Skill 草稿。请检查后保存共享技能。";
    },

    async saveMultiAgentSkill() {
      const cfg = this.multiAgentConfig;
      try {
        const skill = {
          id: el("ma-skill-id").value.trim(),
          name: el("ma-skill-name").value.trim(),
          description: el("ma-skill-description").value.trim(),
          content: el("ma-skill-content").value,
          files: JSON.parse(el("ma-skill-files").value || "{}"),
        };
        if (el("ma-skill-status")?.value) skill.status = el("ma-skill-status").value;
        if (el("ma-skill-compatibility")?.value) skill.compatibility = el("ma-skill-compatibility").value;
        if (el("ma-skill-always-apply")?.checked) skill.always_apply = true;
        if (el("ma-skill-global-shared")?.checked) skill.global_shared = true;
        const tags = this.parseSkillCommaList(el("ma-skill-tags")?.value);
        if (tags.length) skill.tags = tags;
        const components = this.parseSkillCommaList(el("ma-skill-components")?.value);
        if (components.length) skill.components = components;
        const keywords = this.parseSkillCommaList(el("ma-skill-keywords")?.value);
        if (keywords.length) skill.keywords = keywords;
        const requiresBins = this.parseSkillCommaList(el("ma-skill-requires-bins")?.value);
        if (requiresBins.length) skill.requires_bins = requiresBins;
        const requiresTools = this.parseSkillCommaList(el("ma-skill-requires-tools")?.value);
        if (requiresTools.length) skill.requires_tools = requiresTools;
        if (!/^[a-z0-9][a-z0-9-]{0,63}$/.test(skill.id) || !skill.name || !skill.content.trim()) throw new Error("请填写合法技能 ID、名称和 SKILL.md 正文。");
        if (!skill.files || Array.isArray(skill.files) || typeof skill.files !== "object" || Object.values(skill.files).some(value => typeof value !== "string")) throw new Error("附属文件必须是路径到文本的 JSON 对象。");
        cfg.skills ||= [];
        const index = cfg.skills.findIndex(item => item.id === skill.id);
        if (index >= 0 && !el("ma-skill-id").disabled) throw new Error("技能 ID 已存在，请通过编辑更新。");
        if (index >= 0 && cfg.skills[index]?.source) skill.source = cfg.skills[index].source;
        const selected = Array.from(el("ma-skill-agents").selectedOptions).map(option => option.value);
        this.multiAgentConfigDirty = true;
        if (index >= 0) cfg.skills[index] = skill; else cfg.skills.push(skill);
        cfg.agents.forEach(agent => {
          agent.skill_ids = (agent.skill_ids || []).filter(id => id !== skill.id);
          if (selected.includes(agent.id)) agent.skill_ids.push(skill.id);
        });
        await this.publishMultiAgentConfig();
        if (!this.multiAgentConfigDirty) {
          const wasLinked = Boolean(this._pendingSkillLinkForAgent);
          this.closeMultiAgentSkillEditor();
          if (wasLinked && typeof this.renderMultiAgentAgentSkillChoices === "function") {
            const agentSkillSel = el("ma-agent-skills");
            const currentAgentSkills = agentSkillSel ? Array.from(agentSkillSel.selectedOptions || []).map(o => o.value) : [];
            if (!currentAgentSkills.includes(skill.id)) currentAgentSkills.push(skill.id);
            this.renderMultiAgentAgentSkillChoices(currentAgentSkills);
            if (typeof this.updateMultiAgentTopologyPreview === "function") this.updateMultiAgentTopologyPreview();
          }
        } else el("ma-skill-message").textContent = "技能尚未保存，请处理下方配置错误后重试同步。";
        this.renderMultiAgentConfig();
      } catch (error) { el("ma-skill-message").textContent = error.message; }
    },

    generateMultiAgentExpertID() {
      const existing = new Set((this.multiAgentConfig?.agents || []).map(a => a.id));
      let id = "";
      do {
        const rand = Math.random().toString(36).slice(2, 8);
        const ts = Date.now().toString(36).slice(-4);
        id = `agent-${ts}-${rand}`;
      } while (existing.has(id));
      return id;
    },

    regenerateMultiAgentExpertID() {
      if (this.multiAgentEditingID) return;
      const idInput = el("ma-agent-id");
      if (idInput) idInput.value = this.generateMultiAgentExpertID();
    },

    renderMultiAgentExpertList() {
      const cfg = this.multiAgentConfig;
      el("ma-agent-count").textContent = String(cfg.agents.length);
      el("ma-agent-empty").hidden = cfg.agents.length > 0;
      el("ma-agent-table").hidden = cfg.agents.length === 0;
      const agents = el("ma-agent-list"); agents.replaceChildren();
      cfg.agents.forEach(agent => {
        const row = document.createElement("tr");
        const identity = text("td", `${agent.name || agent.id}\n${agent.id}`); identity.className = "ma-multiline";
        const isRemote = agent.executor === "remote";
        const runtimes = (agent.runtime_ids || []).map(id => this.multiAgentRuntimes.find(runtime => runtime.id === id)).filter(Boolean);
        const isHostNative = isRemote && runtimes.some(r => r.host_capability?.host_native);
        row.append(identity, text("td", isRemote ? (isHostNative ? "宿主机原生执行" : "远端客户端") : "内置模型"));
        const environments = (agent.runtime_ids || []).map(id => this.multiAgentRuntimes.find(runtime => runtime.id === id)?.name || id);
        if (agent.runtime_group) environments.unshift(`[组: ${agent.runtime_group}]`);
        const executorText = isRemote
          ? `🖥️ ${environments.join("、") || "未选择执行环境"}\n执行器：${agent.executor_id || "客户端默认"}${isHostNative ? " (独立执行目录/结束清理)" : ""}${agent.max_concurrent_runs > 1 ? ` · 并发: ${agent.max_concurrent_runs}` : ""}`
          : (agent.model_group ? `🧠 模型组：${agent.model_group} (动态负载均衡)` : "🧠 使用 Manager 模型配置");
        const executor = text("td", executorText); executor.className = "ma-multiline"; row.append(executor);
        const assignments = (cfg.squads || []).filter(sq => (sq.member_ids || []).includes(agent.id) || sq.leader_agent_id === agent.id).map(sq => sq.name + (sq.leader_agent_id === agent.id ? "（队长）" : ""));
        const skillNames = (agent.skill_ids || []).map(id => cfg.skills?.find(skill => skill.id === id)?.name || id);
        const assignCell = text("td", (assignments.join("、") || "未加入小队") + (skillNames.length ? " · 技能：" + skillNames.join("、") : ""));
        if (agent.visibility === "private" || agent.visibility === "restricted") {
          const visBadge = text("span", agent.visibility === "private" ? "🔒 私有" : `🔐 受限 (${Array.isArray(agent.allowed_users) ? agent.allowed_users.length : 0}人)`);
          visBadge.className = `mc-vis-badge ${agent.visibility === "private" ? "is-private" : "is-restricted"}`;
          assignCell.append(visBadge);
        }
        if (typeof this.getReporterAgentUsage === "function") {
          const repUses = this.getReporterAgentUsage(agent.id, cfg);
          if (repUses.length > 0) {
            const repBadge = text("span", `📝 报告员`);
            repBadge.className = "mc-vis-badge";
            repBadge.style.borderColor = "rgba(16,185,129,0.5)";
            repBadge.style.background = "rgba(16,185,129,0.1)";
            repBadge.style.color = "#059669";
            repBadge.title = `用于：${repUses.join("、")}`;
            assignCell.append(repBadge);
          }
        }
        row.append(assignCell);
        const canManageDiag = Boolean(this.currentUser?.role === "admin" || this.hasPermission?.("diagnosis:manage"));
        const actions = document.createElement("td"); const group = document.createElement("div"); group.className = "ma-actions";
        if (canManageDiag) {
          if (isRemote) {
            group.append(button("创建 Skill", () => this.openSkillCreationForAgent(agent.id)));
          }
          group.append(
            button("编辑", () => this.editMultiAgentExpert(agent.id)),
            button("移除", () => this.removeMultiAgentExpert(agent.id))
          );
        } else {
          group.append(button("查看", () => this.editMultiAgentExpert(agent.id)));
        }
        actions.append(group); row.append(actions); agents.append(row);
      });
    },

    editMultiAgentExpert(id) {
      this.resetMultiAgentExpertDesign();
      const agent = this.multiAgentConfig.agents.find(item => item.id === id);
      this.multiAgentEditingID = agent?.id || null;
      this.openModal("modal-agent-editor");
      const editor = el("ma-agent-editor");
      if (editor) editor.hidden = false;
      const titleEl = el("ma-agent-editor-title");
      if (titleEl) titleEl.textContent = agent ? `编辑 Agent：${agent.name || agent.id}` : "新增 Agent";
      el("ma-save-agent").textContent = agent ? "保存 Agent 修改" : "添加 Agent 到配置";
      el("ma-agent-editor-message").textContent = "";

      const regenBtn = el("ma-agent-id-regen");
      if (agent) {
        el("ma-agent-id").value = agent.id;
        el("ma-agent-id").disabled = true;
        if (regenBtn) regenBtn.style.display = "none";
      } else {
        el("ma-agent-id").value = this.generateMultiAgentExpertID();
        el("ma-agent-id").disabled = false;
        if (regenBtn) regenBtn.style.display = "inline-block";
      }

      this.renderMultiAgentAgentSkillChoices(agent?.skill_ids || []);
      el("ma-agent-name").value = agent?.name || "";
      el("ma-agent-instructions").value = agent?.instructions || "";
      if (el("ma-agent-report-template")) el("ma-agent-report-template").value = agent?.report_template || "";
      el("ma-agent-knowledge").value = agent?.knowledge || "";
      el("ma-agent-executor").value = agent?.executor || "builtin";
      if (el("ma-agent-model-group")) el("ma-agent-model-group").value = agent?.model_group || "";
      if (el("ma-agent-runtime-group")) el("ma-agent-runtime-group").value = agent?.runtime_group || "";
      if (el("ma-agent-max-concurrent")) el("ma-agent-max-concurrent").value = agent?.max_concurrent_runs || 1;
      if (el("ma-agent-visibility")) el("ma-agent-visibility").value = agent?.visibility || "workspace";
      if (el("ma-agent-allowed-users")) el("ma-agent-allowed-users").value = Array.isArray(agent?.allowed_users) ? agent.allowed_users.join(", ") : "";
      if (typeof this.onVisibilitySelectChange === "function") this.onVisibilitySelectChange("ma-agent");
      if (el("ma-agent-a2a-policy")) el("ma-agent-a2a-policy").value = agent?.a2a_policy || "any_agent";
      if (el("ma-agent-allowed-callers")) el("ma-agent-allowed-callers").value = Array.isArray(agent?.allowed_caller_agents) ? agent.allowed_caller_agents.join(", ") : "";
      if (el("ma-agent-mcp-servers")) el("ma-agent-mcp-servers").value = Array.isArray(agent?.mcp_servers) && agent.mcp_servers.length ? JSON.stringify(agent.mcp_servers, null, 2) : "";
      if (typeof this.onAgentA2APolicyChange === "function") this.onAgentA2APolicyChange();
      if (typeof this.syncAgentMCPFromTextarea === "function") this.syncAgentMCPFromTextarea();

      // 判定内置模式下的三档模型模式
      const hasSpecificModel = Boolean(agent?.model_ids && agent.model_ids.length > 0 && agent.model_ids[0]);
      const hasModelGroup = Boolean(agent?.model_group && agent.model_group.trim());
      let builtinMode = "global";
      if (hasSpecificModel) {
        builtinMode = "specific";
      } else if (hasModelGroup) {
        builtinMode = "group";
      }
      const radioGlobal = el("ma-builtin-model-mode-global");
      const radioSpecific = el("ma-builtin-model-mode-specific");
      const radioGroup = el("ma-builtin-model-mode-group");
      if (radioGlobal) radioGlobal.checked = (builtinMode === "global");
      if (radioSpecific) radioSpecific.checked = (builtinMode === "specific");
      if (radioGroup) radioGroup.checked = (builtinMode === "group");
      this.onMultiAgentBuiltinModelModeChange();
      this.populateMultiAgentGroupSuggestions();
      this.renderMultiAgentModelChoices(agent);
      this.populateMultiAgentDesignAdvancedOptions("agent");
      if (!this._aiConfigData && !this._effectiveAIConfigData && typeof this.loadEffectiveAIConfig === "function") {
        this.loadEffectiveAIConfig().then(() => {
          this.populateMultiAgentGroupSuggestions();
          this.renderMultiAgentModelChoices(agent);
          this.populateMultiAgentDesignAdvancedOptions("agent");
        }).catch(() => {});
      }

      const hasGroup = Boolean(agent?.runtime_group);
      const hasRuntimes = Boolean(agent?.runtime_ids && agent.runtime_ids.length > 0);
      const targetMode = (!hasGroup && hasRuntimes) ? "individual" : "group";
      const groupRadio = el("ma-remote-mode-group");
      const individualRadio = el("ma-remote-mode-individual");
      if (groupRadio) groupRadio.checked = (targetMode === "group");
      if (individualRadio) individualRadio.checked = (targetMode === "individual");
      this.onMultiAgentRemoteTargetModeChange(false);
      const agentPol = agent?.react_policy || {};
      if (el("ma-agent-react-max-steps")) el("ma-agent-react-max-steps").value = agentPol.max_steps_per_slice || "";
      if (el("ma-agent-react-soft-deadline")) el("ma-agent-react-soft-deadline").value = agentPol.soft_deadline_warn_steps || "";
      if (el("ma-agent-react-max-parallel")) el("ma-agent-react-max-parallel").value = agentPol.max_parallel_tools || "";
      if (el("ma-agent-react-loop-dup")) el("ma-agent-react-loop-dup").value = agentPol.loop_guard_max_duplicates || "";
      if (el("ma-agent-react-loop-zero")) el("ma-agent-react-loop-zero").value = agentPol.loop_guard_max_zero_hits || "";
      if (el("ma-agent-react-validation-retries")) el("ma-agent-react-validation-retries").value = (typeof agentPol.in_loop_validation_retries === "number") ? agentPol.in_loop_validation_retries : "";
      const hasAgentOverride = Boolean(
        agentPol.max_steps_per_slice ||
        agentPol.soft_deadline_warn_steps ||
        agentPol.max_parallel_tools ||
        agentPol.loop_guard_max_duplicates ||
        agentPol.loop_guard_max_zero_hits ||
        typeof agentPol.in_loop_validation_retries === "number"
      );
      const detailsEl = el("ma-agent-react-override-details");
      if (detailsEl) detailsEl.open = hasAgentOverride;
      this.renderMultiAgentRuntimeChoices(agent?.runtime_ids || []);
      this.renderMultiAgentExecutorChoices(agent?.executor_id || "");
      this.toggleMultiAgentExecutor();
      this.updateMultiAgentTopologyPreview();
      setTimeout(() => {
        const nameInput = el("ma-agent-name");
        if (nameInput) nameInput.focus();
      }, 50);
    },

    renderMultiAgentAgentSkillChoices(selectedSkillIDs) {
      const select = el("ma-agent-skills");
      const container = el("ma-agent-skills-checkboxes");
      const chosen = new Set(selectedSkillIDs || []);
      if (select) select.replaceChildren();
      if (container) container.replaceChildren();

      (this.multiAgentConfig.skills || []).forEach(skill => {
        const isSelected = chosen.has(skill.id);

        if (select) {
          const option = text("option", `${skill.name} · ${skill.id}`);
          option.value = skill.id;
          option.selected = isSelected;
          select.append(option);
        }

        if (container) {
          const card = document.createElement("label");
          card.className = `ma-checkbox-card ${isSelected ? "checked" : ""}`;
          card.htmlFor = `ma-cb-agent-skill-${skill.id}`;

          const cb = document.createElement("input");
          cb.type = "checkbox";
          cb.id = `ma-cb-agent-skill-${skill.id}`;
          cb.value = skill.id;
          cb.checked = isSelected;

          const labelSpan = text("span", skill.name || skill.id);
          labelSpan.className = "ma-cb-label";

          const badgeSpan = text("span", skill.id);
          badgeSpan.className = "ma-cb-badge";

          cb.onchange = () => {
            if (cb.checked) card.classList.add("checked");
            else card.classList.remove("checked");
            if (select) {
              const opt = Array.from(select.options).find(o => o.value === skill.id);
              if (opt) opt.selected = cb.checked;
            }
            this.updateMultiAgentTopologyPreview();
          };

          card.append(cb, labelSpan, badgeSpan);
          container.append(card);
        }
      });
    },

    closeMultiAgentExpertEditor() {
      this.resetMultiAgentExpertDesign();
      this.closeModal("modal-agent-editor");
      const editor = el("ma-agent-editor");
      if (editor) editor.hidden = true;
      this.multiAgentEditingID = null;
    },

    resetMultiAgentExpertDesign() {
      if (this.multiAgentDesignRequest) this.multiAgentDesignRequest.abort();
      this.multiAgentDesignRequest = null;
      this.multiAgentDesignResult = null;
      this.multiAgentDesignSnapshot = null;
      this.multiAgentExpertForceApply = false;
      this.resetMultiAgentDesignProcess("agent");
      this.renderMultiAgentDesignLiveProgress("agent", null);
      el("ma-agent-design-description").value = "";
      el("ma-agent-design-status").textContent = "";
      el("ma-agent-design-preview").hidden = true;
      el("ma-agent-design-apply").disabled = true;
      el("ma-agent-design-generate").disabled = false;
      const stopBtn = el("ma-agent-design-stop");
      if (stopBtn) stopBtn.hidden = true;
      const forceBtn = el("ma-agent-design-force-apply");
      if (forceBtn) forceBtn.hidden = true;
      const forceConfirm = el("ma-agent-design-force-confirm");
      if (forceConfirm) forceConfirm.hidden = true;
      const conflictBar = el("ma-agent-design-conflict-bar");
      if (conflictBar) conflictBar.hidden = true;
      const refineInput = el("ma-agent-design-refine-input");
      if (refineInput) refineInput.value = "";
    },

    stopMultiAgentExpertDesign() {
      if (!this.multiAgentDesignRequest) return;
      this.multiAgentDesignRequest.abort();
      this.multiAgentDesignRequest = null;
      this.renderMultiAgentDesignLiveProgress("agent", null);
      el("ma-agent-design-generate").disabled = false;
      const stopBtn = el("ma-agent-design-stop");
      if (stopBtn) stopBtn.hidden = true;
      el("ma-agent-design-status").textContent = "已手动停止生成。可调整需求后重新生成。";
    },

    captureMultiAgentExpertDraft() {
      return {
        name: el("ma-agent-name").value,
        instructions: el("ma-agent-instructions").value,
        knowledge: el("ma-agent-knowledge").value,
        skill_ids: Array.from(el("ma-agent-skills").selectedOptions).map(option => option.value),
      };
    },

    async refineMultiAgentExpertDraft() {
      const input = el("ma-agent-design-refine-input");
      const note = input ? input.value.trim() : "";
      if (!note) {
        el("ma-agent-design-status").textContent = "请输入增量微调要求。";
        return;
      }
      await this.generateMultiAgentExpertDraft({
        refinementNote: note,
        overrideCurrent: this.multiAgentDesignResult?.draft || null,
      });
    },

    async generateMultiAgentExpertDraft(options = {}) {
      const description = el("ma-agent-design-description").value.trim();
      if (!description) {
        el("ma-agent-design-status").textContent = "请先简单描述这个 Agent 要完成的任务。";
        return;
      }
      if (this.multiAgentDesignRequest) this.multiAgentDesignRequest.abort();
      const controller = new AbortController();
      this.multiAgentDesignRequest = controller;
      this.multiAgentDesignResult = null;
      this.multiAgentExpertForceApply = false;
      const formCurrent = this.captureMultiAgentExpertDraft();
      this.multiAgentDesignSnapshot = JSON.stringify(formCurrent);
      const requestCurrent = options.overrideCurrent || formCurrent;
      el("ma-agent-design-preview").hidden = true;
      el("ma-agent-design-apply").disabled = true;
      el("ma-agent-design-generate").disabled = true;
      const stopBtn = el("ma-agent-design-stop");
      if (stopBtn) stopBtn.hidden = false;
      const forceBtn = el("ma-agent-design-force-apply");
      if (forceBtn) forceBtn.hidden = true;
      const forceConfirm = el("ma-agent-design-force-confirm");
      if (forceConfirm) forceConfirm.hidden = true;
      const conflictBar = el("ma-agent-design-conflict-bar");
      if (conflictBar) conflictBar.hidden = true;
      this.resetMultiAgentDesignProcess("agent", true);
      this.renderMultiAgentDesignLiveProgress("agent", { round: 1, assistant_name: "Agent 设计专家", chars: 0, elapsed_ms: 0, status: "初始化请求…" });
      el("ma-agent-design-status").textContent = options.refinementNote
        ? "正在基于当前草稿增量微调并重新审核，请稍候…"
        : "设计专家正在生成草稿；审核不通过将自动打回重写并重新审核，请稍候…";
      try {
        const reqBody = {
          description,
          executor: el("ma-agent-executor")?.value || "builtin",
          current: requestCurrent,
          ...this.collectMultiAgentDesignAdvancedOptions("agent"),
        };
        if (options.refinementNote) reqBody.refinement_note = options.refinementNote;
        const result = await this.multiAgentRequest("config/agent-design", "POST", reqBody, {
          signal: controller.signal,
          onDesignEvent: step => {
            if (this.multiAgentDesignRequest === controller) this.renderMultiAgentDesignStep("agent", step);
          },
          onDesignProgress: prog => {
            if (this.multiAgentDesignRequest === controller) this.renderMultiAgentDesignLiveProgress("agent", prog);
          },
        });
        if (this.multiAgentDesignRequest !== controller) return;
        (result.process || []).forEach(step => this.renderMultiAgentDesignStep("agent", step));
        this.multiAgentDesignResult = result;
        const draft = result.draft;
        const skillNames = (draft.skill_ids || []).map(id => this.multiAgentConfig.skills?.find(skill => skill.id === id)?.name || id);
        el("ma-agent-design-draft").value = `${draft.name}\n\n${draft.instructions}\n\n参考知识：\n${draft.knowledge || "无"}\n\n关联技能：${skillNames.join("、") || "无"}`;
        el("ma-agent-design-review").textContent = `${result.review.approved ? "审核通过" : "审核未通过"}：${result.review.summary}\n${(result.review.issues || []).join("\n")}`;
        el("ma-agent-design-history").textContent = (result.rounds || []).map(round => `第 ${round.round} 轮 · ${round.review.approved ? "通过" : "打回重写"}：${round.review.summary}\n${(round.review.issues || []).join("\n")}`).join("\n\n");
        el("ma-agent-design-notes").textContent = `假设：\n${(draft.assumptions || []).join("\n") || "无"}\n待补充：\n${(draft.missing || []).join("\n") || "无"}`;
        this.renderAgentDesignPreviewPanels(result, formCurrent);
        el("ma-agent-design-preview").hidden = false;
        el("ma-agent-design-apply").disabled = !result.review.approved;
        if (forceBtn) forceBtn.hidden = Boolean(result.review.approved);
        el("ma-agent-design-status").textContent = result.review.approved
          ? `生成与审核完成${result.rounds?.length ? `，共 ${result.rounds.length} 轮` : ""}，可回填草稿。`
          : result.stop_reason === "timeout"
            ? "自动重写审核已超时，以下为最后已审核但未通过的草稿，不能回填。请根据意见补充需求或选择带风险回填后人工修订。"
            : "自动重写审核已达到轮次上限，草稿仍未通过，不能回填。请根据意见补充需求或选择带风险回填后人工修订。";
      } catch (error) {
        if (this.multiAgentDesignRequest === controller && error.name !== "AbortError") {
          el("ma-agent-design-status").textContent = "生成或审核失败：" + error.message;
        }
      } finally {
        if (this.multiAgentDesignRequest === controller) {
          this.multiAgentDesignRequest = null;
          el("ma-agent-design-generate").disabled = false;
          if (stopBtn) stopBtn.hidden = true;
          this.renderMultiAgentDesignLiveProgress("agent", null);
        }
      }
    },

    requestForceApplyExpertDraft() {
      const result = this.multiAgentDesignResult;
      if (!result?.draft) return;
      const box = el("ma-agent-design-force-confirm");
      if (!box) return;
      const txt = el("ma-agent-design-force-confirm-text");
      if (txt) {
        const cnt = (result.review?.issues || []).length;
        txt.textContent = `当前草稿仍有 ${cnt} 条未解决审核意见，确认带风险回填至表单由您人工修订？`;
      }
      box.hidden = false;
    },

    dismissExpertRiskConfirm() {
      const box = el("ma-agent-design-force-confirm");
      if (box) box.hidden = true;
    },

    confirmForceApplyExpertDraft() {
      this.dismissExpertRiskConfirm();
      this.multiAgentExpertForceApply = true;
      this.applyMultiAgentExpertDraft(false, true);
    },

    dismissExpertConflict() {
      const bar = el("ma-agent-design-conflict-bar");
      if (bar) bar.hidden = true;
    },

    applyMultiAgentExpertDraft(forceOverwrite = false, allowUnapproved = false) {
      const result = this.multiAgentDesignResult;
      const riskAllowed = allowUnapproved || Boolean(this.multiAgentExpertForceApply);
      if (!result?.draft || (!result.review?.approved && !riskAllowed)) return;
      if (!forceOverwrite && JSON.stringify(this.captureMultiAgentExpertDraft()) !== this.multiAgentDesignSnapshot) {
        el("ma-agent-design-status").textContent = "表单已修改，请重新生成并审核，避免覆盖您的修改。";
        const bar = el("ma-agent-design-conflict-bar");
        if (bar) bar.hidden = false;
        return;
      }
      this.dismissExpertConflict();
      const draft = result.draft;
      const selected = new Set(draft.skill_ids || []);
      if ([...selected].some(id => !this.multiAgentConfig.skills?.some(skill => skill.id === id))) {
        el("ma-agent-design-status").textContent = "关联技能已变更，请重新生成并审核。";
        return;
      }
      el("ma-agent-name").value = draft.name;
      el("ma-agent-instructions").value = draft.instructions;
      el("ma-agent-knowledge").value = draft.knowledge || "";
      Array.from(el("ma-agent-skills").options).forEach(option => { option.selected = selected.has(option.value); });
      this.renderMultiAgentAgentSkillChoices(Array.from(selected));
      el("ma-agent-design-apply").disabled = true;
      const forceBtn = el("ma-agent-design-force-apply");
      if (forceBtn) forceBtn.hidden = true;
      this.multiAgentDesignResult = null;
      this.multiAgentExpertForceApply = false;
      el("ma-agent-design-status").textContent = riskAllowed
        ? "已带风险回填未通过审核的草稿。请人工修订并检查后保存 Agent 配置。"
        : "已回填审核通过的草稿。请检查后保存 Agent 配置。";
    },

    getRuntimeGroups(runtime) {
      if (!runtime) return [];
      const list = [];
      if (Array.isArray(runtime.groups)) {
        runtime.groups.forEach(g => {
          const trimmed = typeof g === "string" ? g.trim() : "";
          if (trimmed && !list.includes(trimmed)) list.push(trimmed);
        });
      }
      if (typeof runtime.group === "string" && runtime.group.trim()) {
        const trimmed = runtime.group.trim();
        if (!list.includes(trimmed)) list.push(trimmed);
      }
      return list;
    },

    populateMultiAgentGroupSuggestions() {
      const rtGroupList = el("ma-agent-runtime-group-list");
      if (rtGroupList) {
        const groups = new Set();
        (this.multiAgentRuntimes || []).forEach(rt => {
          this.getRuntimeGroups(rt).forEach(g => groups.add(g));
        });
        rtGroupList.replaceChildren();
        groups.forEach(g => {
          const opt = document.createElement("option");
          opt.value = g;
          rtGroupList.append(opt);
        });
      }
      const modelGroupList = el("ma-agent-model-group-list");
      if (modelGroupList) {
        const mGroups = new Set();
        const cfgData = this._aiConfigData || this._effectiveAIConfigData;
        if (cfgData && Array.isArray(cfgData.models)) {
          cfgData.models.forEach(m => {
            if (m.group && m.group.trim()) mGroups.add(m.group.trim());
          });
        }
        modelGroupList.replaceChildren();
        mGroups.forEach(g => {
          const opt = document.createElement("option");
          opt.value = g;
          modelGroupList.append(opt);
        });
      }
    },

    selectMultiAgentExecutorMode(mode) {
      const select = el("ma-agent-executor");
      if (select) select.value = mode;
      const radioBuiltin = el("ma-agent-mode-builtin");
      const radioRemote = el("ma-agent-mode-remote");
      if (radioBuiltin) radioBuiltin.checked = (mode === "builtin");
      if (radioRemote) radioRemote.checked = (mode === "remote");
      const cardBuiltin = el("ma-agent-mode-card-builtin");
      const cardRemote = el("ma-agent-mode-card-remote");
      if (cardBuiltin) {
        if (mode === "builtin") cardBuiltin.classList.add("active");
        else cardBuiltin.classList.remove("active");
      }
      if (cardRemote) {
        if (mode === "remote") cardRemote.classList.add("active");
        else cardRemote.classList.remove("active");
      }
      this.toggleMultiAgentExecutor(true);
    },

    toggleMultiAgentExecutor(cleanOther = false) {
      const isRemote = el("ma-agent-executor") ? el("ma-agent-executor").value === "remote" : false;
      const remoteFields = el("ma-agent-remote-fields");
      if (remoteFields) remoteFields.hidden = !isRemote;
      const builtinFields = el("ma-agent-builtin-fields");
      if (builtinFields) builtinFields.hidden = isRemote;

      const radioBuiltin = el("ma-agent-mode-builtin");
      const radioRemote = el("ma-agent-mode-remote");
      if (radioBuiltin) radioBuiltin.checked = !isRemote;
      if (radioRemote) radioRemote.checked = isRemote;
      const cardBuiltin = el("ma-agent-mode-card-builtin");
      const cardRemote = el("ma-agent-mode-card-remote");
      if (cardBuiltin) {
        if (!isRemote) cardBuiltin.classList.add("active");
        else cardBuiltin.classList.remove("active");
      }
      if (cardRemote) {
        if (isRemote) cardRemote.classList.add("active");
        else cardRemote.classList.remove("active");
      }

      if (isRemote) {
        this.onMultiAgentRemoteTargetModeChange(false);
      } else {
        this.onMultiAgentBuiltinModelModeChange();
      }

      if (cleanOther) {
        if (isRemote) {
          if (el("ma-agent-model-group")) el("ma-agent-model-group").value = "";
          if (el("ma-agent-specific-model")) el("ma-agent-specific-model").value = "";
          const radioGlobal = el("ma-builtin-model-mode-global");
          if (radioGlobal) radioGlobal.checked = true;
          this.onMultiAgentBuiltinModelModeChange();
        } else {
          if (el("ma-agent-runtime-group")) el("ma-agent-runtime-group").value = "";
          if (el("ma-agent-runtimes")) {
            Array.from(el("ma-agent-runtimes").options || []).forEach(opt => { opt.selected = false; });
          }
          if (el("ma-agent-runtimes-checkboxes") && el("ma-agent-runtimes-checkboxes").querySelectorAll) {
            el("ma-agent-runtimes-checkboxes").querySelectorAll("input[type='checkbox']").forEach(cb => { cb.checked = false; });
          }
          const groupRadio = el("ma-remote-mode-group");
          if (groupRadio) groupRadio.checked = true;
          this.onMultiAgentRemoteTargetModeChange(false);
          if (el("ma-agent-local-executor")) el("ma-agent-local-executor").value = "";
          const customInput = el("ma-agent-custom-executor-input");
          if (customInput) {
            customInput.value = "";
            customInput.style.display = "none";
          }
          this.updateMultiAgentExecutorHint();
        }
      }
      this.updateMultiAgentTopologyPreview();
    },

    onMultiAgentBuiltinModelModeChange() {
      const mode = (typeof document !== "undefined" && typeof document.querySelector === "function" && document.querySelector("input[name='ma-builtin-model-mode']:checked")?.value) || (el("ma-builtin-model-mode-specific")?.checked ? "specific" : (el("ma-builtin-model-mode-group")?.checked ? "group" : "global"));
      const globalPanel = el("ma-builtin-model-global-panel");
      const specificPanel = el("ma-builtin-model-specific-panel");
      const groupPanel = el("ma-builtin-model-group-panel");

      if (globalPanel) globalPanel.hidden = (mode !== "global");
      if (specificPanel) specificPanel.hidden = (mode !== "specific");
      if (groupPanel) groupPanel.hidden = (mode !== "group");

      this.updateMultiAgentTopologyPreview();
    },

    renderMultiAgentModelChoices(agent = null) {
      const cfgData = this._aiConfigData || this._effectiveAIConfigData;
      const globalNameEl = el("ma-agent-global-model-name");
      const globalBadgeEl = el("ma-agent-global-model-badge");
      const globalDescEl = el("ma-agent-global-model-desc");
      const specificSelect = el("ma-agent-specific-model");

      const activeId = cfgData?.active_model_id || "";
      const models = Array.isArray(cfgData?.models) ? cfgData.models : [];
      const activeModel = models.find(m => m.id === activeId) || models.find(m => m.enabled !== false);

      if (globalNameEl) {
        if (activeModel) {
          const providerText = activeModel.provider ? activeModel.provider.toUpperCase() : "AI";
          globalNameEl.textContent = `${activeModel.name || activeModel.model} (${activeModel.model || "未命名"})`;
          if (globalBadgeEl) {
            globalBadgeEl.textContent = `🟢 ${providerText} · 当前生效`;
          }
          if (globalDescEl) {
            const ctxText = activeModel.context_window ? ` · 上下文 ${activeModel.context_window} Tokens` : "";
            const tempText = (typeof activeModel.temperature === "number") ? ` · 采样温度 ${activeModel.temperature}` : "";
            globalDescEl.textContent = `自动随管理员在系统设置中切换的激活模型动态同步；${providerText} 协议端点${ctxText}${tempText}。`;
          }
        } else if (cfgData?.model) {
          globalNameEl.textContent = cfgData.model;
          if (globalBadgeEl) globalBadgeEl.textContent = "🟢 默认生效";
          if (globalDescEl) globalDescEl.textContent = "使用系统全局配置的大模型端点。";
        } else {
          globalNameEl.textContent = "未配置全局生效模型（请前往系统设置配置 AI 模型）";
          if (globalBadgeEl) {
            globalBadgeEl.textContent = "⚠️ 尚未配置";
            globalBadgeEl.style.background = "rgba(239, 68, 68, 0.15)";
            globalBadgeEl.style.color = "#ef4444";
          }
        }
      }

      if (specificSelect) {
        const curSelected = (agent?.model_ids && agent.model_ids[0]) || specificSelect.value || "";
        specificSelect.replaceChildren();
        const placeholderOpt = document.createElement("option");
        placeholderOpt.value = "";
        placeholderOpt.textContent = models.length > 0 ? "-- 请选择系统已配置的大模型 --" : "-- 暂无可用的模型配置档案 --";
        specificSelect.append(placeholderOpt);

        models.forEach(m => {
          if (m.enabled === false) return;
          const opt = document.createElement("option");
          opt.value = m.id;
          const label = `${m.name ? `${m.name} · ` : ""}${m.model} [${(m.provider || "openai").toUpperCase()}]`;
          opt.textContent = label;
          if (m.id === curSelected) {
            opt.selected = true;
          }
          specificSelect.append(opt);
        });

        if (curSelected && !models.some(m => m.id === curSelected)) {
          const missingOpt = document.createElement("option");
          missingOpt.value = curSelected;
          missingOpt.textContent = `已配置模型 (${curSelected}) · 可能已下线`;
          missingOpt.selected = true;
          specificSelect.append(missingOpt);
        }
        specificSelect.value = curSelected;
      }

      this.onMultiAgentSpecificModelChange();
      this.onMultiAgentModelGroupChange();
      this.updateMultiAgentTopologyPreview();
    },

    async refreshMultiAgentModelConfig() {
      if (typeof this.loadEffectiveAIConfig === "function") {
        try {
          await this.loadEffectiveAIConfig();
        } catch (e) {
          console.warn("刷新生效模型配置失败", e);
        }
      }
      this.populateMultiAgentGroupSuggestions();
      this.renderMultiAgentModelChoices();
      this.updateMultiAgentTopologyPreview();
    },

    onMultiAgentSpecificModelChange() {
      const select = el("ma-agent-specific-model");
      const hint = el("ma-agent-specific-model-hint");
      if (!select || !hint) return;
      const modelId = select.value;
      const cfgData = this._aiConfigData || this._effectiveAIConfigData;
      const models = Array.isArray(cfgData?.models) ? cfgData.models : [];
      const m = models.find(item => item.id === modelId);
      if (m) {
        const prov = (m.provider || "openai").toUpperCase();
        const ctx = m.context_window ? ` · 上下文 ${m.context_window} Tokens` : "";
        hint.textContent = `💡 已选专属模型：${m.name || m.model} (${prov}${ctx})；仅当前角色独享此配置。`;
      } else if (modelId) {
        hint.textContent = `⚠️ 模型 ID「${modelId}」未在当前平台模型列表中找到；调度时若无法连接将自动回退至平台默认模型。`;
      } else {
        hint.textContent = "为当前角色单独指定推理模型；若指定模型下线，系统自动平滑回退至平台全局模型。";
      }
      this.updateMultiAgentTopologyPreview();
    },

    onMultiAgentModelGroupChange() {
      const groupInput = el("ma-agent-model-group");
      const previewEl = el("ma-agent-model-group-preview");
      if (!groupInput || !previewEl) return;
      const grp = groupInput.value.trim();
      previewEl.replaceChildren();
      if (!grp) {
        this.updateMultiAgentTopologyPreview();
        return;
      }
      const cfgData = this._aiConfigData || this._effectiveAIConfigData;
      const models = Array.isArray(cfgData?.models) ? cfgData.models : [];
      const groupModels = models.filter(m => (m.group || "").trim() === grp && m.enabled !== false);
      const badge = document.createElement("span");
      badge.className = "badge";
      if (groupModels.length > 0) {
        const names = groupModels.map(m => m.name || m.model).join("、");
        badge.style.cssText = "background: rgba(99, 102, 241, 0.15); color: #818cf8; font-size: 11px;";
        badge.textContent = `组内就绪端点 (${groupModels.length})：${names}`;
      } else {
        badge.style.cssText = "background: rgba(245, 158, 11, 0.15); color: #fbbf24; font-size: 11px;";
        badge.textContent = `⚠️ 当前系统设置中暂无所属分组为「${grp}」的模型档案`;
      }
      previewEl.append(badge);
      this.updateMultiAgentTopologyPreview();
    },

    updateMultiAgentTopologyPreview() {
      const flowEl = el("ma-agent-topology-flow");
      const statusBadge = el("ma-agent-topology-status");
      if (!flowEl) return;

      const isRemote = el("ma-agent-executor") ? el("ma-agent-executor").value === "remote" : false;
      const cfgData = this._aiConfigData || this._effectiveAIConfigData;
      const models = Array.isArray(cfgData?.models) ? cfgData.models : [];

      let brainText = "";
      let brainBadge = "🧠 推理大脑";
      let runtimeText = "";
      let runtimeBadge = "⚙️ 运行底座";
      let toolText = "";
      let toolBadge = "🛠️ 工具能力";
      let isReady = true;

      if (!isRemote) {
        runtimeText = "Manager 平台托管 ReAct 引擎";
        runtimeBadge = "平台沙箱";

        const builtinMode = (typeof document !== "undefined" && typeof document.querySelector === "function" && document.querySelector("input[name='ma-builtin-model-mode']:checked")?.value) || (el("ma-builtin-model-mode-specific")?.checked ? "specific" : (el("ma-builtin-model-mode-group")?.checked ? "group" : "global"));

        if (builtinMode === "specific") {
          const specModelId = el("ma-agent-specific-model")?.value || "";
          const m = models.find(item => item.id === specModelId);
          if (m) {
            brainText = `专属模型: ${m.name || m.model}`;
          } else if (specModelId) {
            brainText = `指定模型: ${specModelId}`;
          } else {
            brainText = "未选择具体模型";
            isReady = false;
          }
        } else if (builtinMode === "group") {
          const grp = el("ma-agent-model-group")?.value?.trim() || "";
          if (grp) {
            const count = models.filter(m => (m.group || "").trim() === grp && m.enabled !== false).length;
            brainText = `容灾分组 [${grp}]${count > 0 ? ` (${count}个端点)` : ""}`;
          } else {
            brainText = "未指定模型分组";
            isReady = false;
          }
        } else {
          const activeId = cfgData?.active_model_id || "";
          const activeModel = models.find(m => m.id === activeId) || models.find(m => m.enabled !== false);
          brainText = activeModel ? `平台默认 (${activeModel.name || activeModel.model})` : (cfgData?.model ? `平台默认 (${cfgData.model})` : "平台默认激活模型");
        }

        const skillCount = el("ma-agent-skills")?.selectedOptions ? el("ma-agent-skills").selectedOptions.length : 0;
        toolText = `内置日志诊断工具箱${skillCount > 0 ? ` + ${skillCount} 个共享技能` : ""}`;
      } else {
        const mode = (typeof document !== "undefined" && typeof document.querySelector === "function" && document.querySelector("input[name='ma-remote-target-mode']:checked")?.value) || (el("ma-remote-mode-individual")?.checked ? "individual" : "group");
        const grpVal = el("ma-agent-runtime-group")?.value?.trim() || "";
        const selectedRts = el("ma-agent-runtimes")?.selectedOptions ? Array.from(el("ma-agent-runtimes").selectedOptions).map(o => o.value) : [];

        if (mode === "group") {
          runtimeText = grpVal ? `客户端分组 [${grpVal}]` : "未配置客户端分组";
          if (!grpVal) isReady = false;
        } else {
          runtimeText = selectedRts.length > 0 ? `指定 ${selectedRts.length} 台宿主机节点` : "未勾选执行节点";
          if (selectedRts.length === 0) isReady = false;
        }

        const customInput = el("ma-agent-custom-executor-input");
        const isCustom = customInput && customInput.style.display !== "none";
        const executorId = isCustom ? customInput.value.trim() : (el("ma-agent-local-executor")?.value?.trim() || "");

        if (executorId) {
          brainText = `宿主机/CLI 执行器驱动 (${executorId})`;
          toolText = `宿主机环境原生能力 [${executorId}]`;
        } else {
          brainText = "客户端默认执行引擎";
          toolText = "客户端默认能力";
        }

        const skillCount = el("ma-agent-skills")?.selectedOptions ? el("ma-agent-skills").selectedOptions.length : 0;
        if (skillCount > 0) {
          toolText += ` + ${skillCount} 个共享技能`;
        }
      }

      if (statusBadge) {
        statusBadge.textContent = isReady ? "🟢 拓扑就绪" : "⚠️ 待补全配置";
        statusBadge.style.background = isReady ? "rgba(16, 185, 129, 0.15)" : "rgba(245, 158, 11, 0.15)";
        statusBadge.style.color = isReady ? "#34d399" : "#fbbf24";
      }

      flowEl.replaceChildren();

      const createPill = (badge, text) => {
        const pill = document.createElement("div");
        pill.className = "ma-topology-pill";
        const badgeSpan = document.createElement("span");
        badgeSpan.className = "badge";
        badgeSpan.style.cssText = "background: rgba(99, 102, 241, 0.2); color: #818cf8; font-size: 10px;";
        badgeSpan.textContent = badge;
        const textSpan = document.createElement("span");
        textSpan.style.fontWeight = "500";
        textSpan.textContent = text;
        pill.append(badgeSpan, textSpan);
        return pill;
      };

      const createArrow = () => {
        const arrow = document.createElement("span");
        arrow.className = "ma-topology-arrow";
        arrow.textContent = "➔";
        return arrow;
      };

      flowEl.append(createPill(brainBadge, brainText));
      flowEl.append(createArrow());
      flowEl.append(createPill(runtimeBadge, runtimeText));
      flowEl.append(createArrow());
      flowEl.append(createPill(toolBadge, toolText));
    },

    onMultiAgentRemoteTargetModeChange(cleanOther = false) {
      const mode = (typeof document !== "undefined" && typeof document.querySelector === "function" && document.querySelector("input[name='ma-remote-target-mode']:checked")?.value) || (el("ma-remote-mode-individual")?.checked ? "individual" : "group");
      const groupPanel = el("ma-remote-group-panel");
      const individualPanel = el("ma-remote-individual-panel");
      if (groupPanel) groupPanel.hidden = (mode !== "group");
      if (individualPanel) individualPanel.hidden = (mode !== "individual");

      if (cleanOther) {
        if (mode === "group") {
          if (el("ma-agent-runtimes")) {
            Array.from(el("ma-agent-runtimes").options || []).forEach(opt => { opt.selected = false; });
          }
          if (el("ma-agent-runtimes-checkboxes") && el("ma-agent-runtimes-checkboxes").querySelectorAll) {
            el("ma-agent-runtimes-checkboxes").querySelectorAll("input[type='checkbox']").forEach(cb => {
              cb.checked = false;
              cb.closest?.(".ma-checkbox-card")?.classList?.remove("checked");
            });
          }
        } else {
          if (el("ma-agent-runtime-group")) {
            el("ma-agent-runtime-group").value = "";
          }
        }
        this.updateMultiAgentExecutorHint();
        this.renderMultiAgentExecutorChoices(el("ma-agent-local-executor")?.value || "");
      }
    },

    renderMultiAgentRuntimeChoices(selectedIDs) {
      const select = el("ma-agent-runtimes");
      const container = el("ma-agent-runtimes-checkboxes");
      const chosen = selectedIDs || (select ? Array.from(select.selectedOptions).map(option => option.value) : []);
      if (select) select.replaceChildren();
      if (container) container.replaceChildren();

      const ids = new Set([...this.multiAgentRuntimes.map(runtime => runtime.id), ...chosen]);
      ids.forEach(id => {
        const runtime = this.multiAgentRuntimes.find(item => item.id === id);
        const isApproved = runtime?.approved;
        const rtName = runtime?.name || id;
        const isSelected = chosen.includes(id);

        const allGroups = this.getRuntimeGroups(runtime);
        if (select) {
          const groupPrefix = allGroups.length > 0 ? `[${allGroups.join(", ")}] ` : "";
          const option = text("option", `${groupPrefix}${rtName} · ${isApproved ? "已批准" : "未批准 / 不可用"} · ${id}`);
          option.value = id;
          option.selected = isSelected;
          select.append(option);
        }

        if (container) {
          const card = document.createElement("label");
          card.className = `ma-checkbox-card ${isSelected ? "checked" : ""}`;
          card.htmlFor = `ma-cb-runtime-${id}`;

          const groupDesc = allGroups.length > 0 ? ` · 分组: ${allGroups.join(", ")}` : "";
          const tagDesc = (Array.isArray(runtime?.tags) && runtime.tags.length > 0) ? ` · 标签: ${runtime.tags.join(", ")}` : "";
          card.title = `${rtName} (${id}) · ${isApproved ? "已批准" : "未批准"}${groupDesc}${tagDesc}`;

          const cb = document.createElement("input");
          cb.type = "checkbox";
          cb.id = `ma-cb-runtime-${id}`;
          cb.value = id;
          cb.checked = isSelected;

          const labelSpan = document.createElement("span");
          labelSpan.className = "ma-cb-label";

          const nameSpan = text("span", rtName);
          nameSpan.className = "ma-cb-name";
          nameSpan.title = rtName;
          labelSpan.append(nameSpan);

          const hasMeta = allGroups.length > 0 || (Array.isArray(runtime?.tags) && runtime.tags.length > 0);
          if (hasMeta) {
            const metaSpan = document.createElement("span");
            metaSpan.className = "ma-cb-meta";

            allGroups.forEach(g => {
              const grp = document.createElement("span");
              grp.className = "badge ma-cb-group-badge";
              grp.title = `分组: ${g}`;
              grp.textContent = `📁 ${g}`;
              metaSpan.append(grp);
            });

            if (Array.isArray(runtime?.tags)) {
              runtime.tags.forEach(t => {
                const tagEl = document.createElement("span");
                tagEl.className = "badge ma-cb-tag-badge";
                tagEl.title = `标签: ${t}`;
                tagEl.textContent = `🏷️ ${t}`;
                metaSpan.append(tagEl);
              });
            }

            labelSpan.append(metaSpan);
          }

          const badgeSpan = text("span", isApproved ? "已批准" : "未批准");
          badgeSpan.className = "ma-cb-badge";
          if (!isApproved) {
            badgeSpan.style.background = "rgba(239, 68, 68, 0.2)";
            badgeSpan.style.color = "#ef4444";
          }

          cb.onchange = () => {
            if (cb.checked) card.classList.add("checked");
            else card.classList.remove("checked");
            if (select) {
              const opt = Array.from(select.options).find(o => o.value === id);
              if (opt) opt.selected = cb.checked;
            }
            this.updateMultiAgentTopologyPreview();
          };

          card.append(cb, labelSpan, badgeSpan);
          container.append(card);
        }
      });
    },

    renderMultiAgentExecutorChoices(selectedExecutorID) {
      const select = el("ma-agent-local-executor");
      if (!select) return;
      select.replaceChildren();

      const defaultOpt = document.createElement("option");
      defaultOpt.value = "";
      defaultOpt.textContent = "-- 留空使用客户端默认执行器 --";
      select.append(defaultOpt);

      let foundSelected = !selectedExecutorID;
      const currentGroup = el("ma-agent-runtime-group")?.value?.trim() || "";

      // 聚合所有已注册客户端的 capabilities，按 cap.id 去重聚合
      const capMap = new Map();
      (this.multiAgentRuntimes || []).forEach(runtime => {
        const caps = runtime.agents || [];
        caps.forEach(cap => {
          if (!cap || !cap.id) return;
          const capId = cap.id;
          if (!capMap.has(capId)) {
            capMap.set(capId, {
              id: capId,
              name: cap.name || capId,
              kind: cap.kind || "",
              providers: [],
            });
          }
          const entry = capMap.get(capId);
          if ((!entry.name || entry.name === capId) && cap.name) {
            entry.name = cap.name;
          }
          if (!entry.kind && cap.kind) {
            entry.kind = cap.kind;
          }
          entry.providers.push({
            runtimeId: runtime.id,
            runtimeName: runtime.name || runtime.id,
            groups: this.getRuntimeGroups(runtime),
            approved: Boolean(runtime.approved),
            available: Boolean(cap.available),
          });
        });
      });

      capMap.forEach(entry => {
        const opt = document.createElement("option");
        opt.value = entry.id;

        const readyProviders = entry.providers.filter(p => p.approved && p.available);

        let scopeLabel = "";
        if (currentGroup) {
          const groupProviders = entry.providers.filter(p => p.groups.includes(currentGroup));
          const groupReady = groupProviders.filter(p => p.approved && p.available);
          if (groupProviders.length > 0) {
            scopeLabel = `[组 ${currentGroup}: ${groupReady.length}/${groupProviders.length} 节点就绪]`;
          } else {
            scopeLabel = `(组 ${currentGroup} 未包含，其他环境 ${readyProviders.length} 节点就绪)`;
          }
        } else {
          if (readyProviders.length > 1) {
            scopeLabel = `[${readyProviders.length} 个节点就绪负载均衡]`;
          } else if (readyProviders.length === 1) {
            scopeLabel = `[节点 ${readyProviders[0].runtimeName} 就绪]`;
          } else {
            scopeLabel = "(暂无就绪节点)";
          }
        }

        const displayName = entry.name && entry.name !== entry.id ? `${entry.name} · ${entry.id}` : entry.id;
        opt.textContent = `${displayName} ${scopeLabel}`;

        if (entry.id === selectedExecutorID) {
          opt.selected = true;
          foundSelected = true;
        }
        select.append(opt);
      });

      const customInput = el("ma-agent-custom-executor-input");
      const customBtn = el("ma-agent-custom-executor-btn");

      if (selectedExecutorID && !foundSelected) {
        const customOpt = document.createElement("option");
        customOpt.value = selectedExecutorID;
        customOpt.textContent = `自定义执行器：${selectedExecutorID}`;
        customOpt.selected = true;
        select.append(customOpt);
      }

      if (customInput) {
        customInput.style.display = "none";
        customInput.value = "";
      }
      if (customBtn) {
        customBtn.textContent = "✏️ 手动输入";
      }

      this.updateMultiAgentExecutorHint();
    },

    updateMultiAgentExecutorHint() {
      const hint = el("ma-agent-executor-hint");
      if (!hint) return;
      const customInput = el("ma-agent-custom-executor-input");
      const isCustom = customInput && customInput.style.display !== "none";
      const val = isCustom ? customInput.value.trim() : (el("ma-agent-local-executor")?.value?.trim() || "");
      const currentGroup = el("ma-agent-runtime-group")?.value?.trim() || "";

      if (!val) {
        if (currentGroup) {
          hint.textContent = `留空使用客户端默认执行器；任务将由「${currentGroup}」分组内的可用节点抢占式负载均衡执行。`;
        } else {
          hint.textContent = "留空使用客户端默认执行器；同一能力在客户端组内多个可用节点间自动负载均衡执行。";
        }
        return;
      }

      const matchingProviders = [];
      (this.multiAgentRuntimes || []).forEach(runtime => {
        const found = (runtime.agents || []).some(a => a.id === val);
        if (found) {
          matchingProviders.push({
            name: runtime.name || runtime.id,
            groups: this.getRuntimeGroups(runtime),
            ready: Boolean(runtime.approved),
          });
        }
      });

      if (matchingProviders.length === 0) {
        hint.textContent = `当前执行器「${val}」为自定义或离线能力；调度时需目标执行节点上报同名能力。`;
        return;
      }

      const readyProviders = matchingProviders.filter(p => p.ready);
      const names = readyProviders.map(p => p.name).join("、") || matchingProviders.map(p => p.name).join("、");
      if (currentGroup) {
        const groupMatch = matchingProviders.filter(p => p.groups.includes(currentGroup) && p.ready);
        if (groupMatch.length > 0) {
          hint.textContent = `💡 工具「${val}」在「${currentGroup}」组内 ${groupMatch.length} 个就绪节点支持，全自动抢占式负载均衡。`;
        } else {
          hint.textContent = `⚠️ 工具「${val}」仅在其他节点（${names}）提供，当前「${currentGroup}」组内暂无可用节点。`;
        }
      } else {
        if (readyProviders.length > 1) {
          hint.textContent = `💡 工具「${val}」在 ${readyProviders.length} 个节点（${names}）就绪，建议配置客户端分组以实现组内自动负载均衡。`;
        } else {
          hint.textContent = `💡 工具「${val}」由节点 ${names} 就绪提供。`;
        }
      }
    },

    onMultiAgentExecutorChoiceChange() {
      this.updateMultiAgentExecutorHint();
    },

    onMultiAgentRuntimeGroupChange() {
      const currentVal = el("ma-agent-local-executor")?.value || "";
      this.renderMultiAgentExecutorChoices(currentVal);
    },

    toggleMultiAgentCustomExecutorInput() {
      const select = el("ma-agent-local-executor");
      const customInput = el("ma-agent-custom-executor-input");
      const customBtn = el("ma-agent-custom-executor-btn");
      if (!customInput || !select) return;

      const isCustom = customInput.style.display !== "none";
      if (isCustom) {
        customInput.style.display = "none";
        select.style.display = "";
        if (customBtn) customBtn.textContent = "✏️ 手动输入";
      } else {
        customInput.style.display = "";
        select.style.display = "none";
        if (!customInput.value && select.value) {
          customInput.value = select.value;
        }
        customInput.focus();
        if (customBtn) customBtn.textContent = "📋 下拉选择";
      }
      this.updateMultiAgentExecutorHint();
    },

    _agentMCPServersState: [],
    _agentMCPShowRawJSON: false,

    syncAgentMCPFromTextarea() {
      const ta = el("ma-agent-mcp-servers");
      const raw = (ta?.value || "").trim();
      let list = [];
      let valid = true;
      if (raw) {
        try {
          const parsed = JSON.parse(raw);
          if (Array.isArray(parsed)) list = parsed;
          else valid = false;
        } catch (_) {
          valid = false;
        }
      }
      if (valid) this._agentMCPServersState = list;
      const badge = el("ma-agent-mcp-count-badge");
      if (badge) badge.textContent = valid ? `${list.length} 个服务` : "JSON 待修正";
      this.renderAgentMCPVisualList();
    },

    _flushAgentMCPToTextarea() {
      const ta = el("ma-agent-mcp-servers");
      const list = Array.isArray(this._agentMCPServersState) ? this._agentMCPServersState : [];
      if (ta) ta.value = list.length ? JSON.stringify(list, null, 2) : "";
      const badge = el("ma-agent-mcp-count-badge");
      if (badge) badge.textContent = `${list.length} 个服务`;
    },

    addAgentMCPServerTemplate(preset) {
      if (!Array.isArray(this._agentMCPServersState)) this._agentMCPServersState = [];
      const idx = this._agentMCPServersState.length + 1;
      let item;
      if (preset === "github") {
        item = { name: `github-${idx}`, transport: "stdio", command: "npx", args: ["-y", "@modelcontextprotocol/server-github"] };
      } else if (preset === "http") {
        item = { name: `http-mcp-${idx}`, transport: "http", url: "https://mcp.example.internal/api" };
      } else if (preset === "sse") {
        item = { name: `sse-mcp-${idx}`, transport: "sse", url: "http://127.0.0.1:9000/sse" };
      } else {
        item = { name: `custom-${idx}`, transport: "stdio", command: "" };
      }
      this._agentMCPServersState.push(item);
      this._flushAgentMCPToTextarea();
      this.renderAgentMCPVisualList();
      const details = el("ma-agent-mcp-details");
      if (details) details.open = true;
    },

    toggleAgentMCPJSONMode() {
      this._agentMCPShowRawJSON = !this._agentMCPShowRawJSON;
      const visual = el("ma-agent-mcp-visual-list");
      const jsonWrap = el("ma-agent-mcp-json-wrap");
      const btn = el("btn-agent-mcp-toggle-json");
      if (visual && visual.style) visual.style.display = this._agentMCPShowRawJSON ? "none" : "";
      if (jsonWrap && jsonWrap.style) jsonWrap.style.display = this._agentMCPShowRawJSON ? "" : "none";
      if (btn) btn.textContent = this._agentMCPShowRawJSON ? "返回可视化表单" : "切换 JSON 高级视图";
      if (!this._agentMCPShowRawJSON) this.syncAgentMCPFromTextarea();
    },

    renderAgentMCPVisualList() {
      const container = el("ma-agent-mcp-visual-list");
      if (!container) return;
      if (typeof container.replaceChildren === "function") container.replaceChildren();
      const list = Array.isArray(this._agentMCPServersState) ? this._agentMCPServersState : [];
      if (!list.length) {
        const empty = document.createElement("div");
        empty.className = "mc-mcp-visual-empty";
        empty.textContent = "尚未添加托管 MCP Server，可点击上方快捷模板一键添加。";
        container.append(empty);
        return;
      }
      list.forEach((srv, idx) => {
        const card = document.createElement("div");
        card.className = "mc-mcp-visual-card";

        const head = document.createElement("div");
        head.className = "mc-mcp-visual-card-head";
        const nameInput = document.createElement("input");
        nameInput.type = "text";
        nameInput.className = "form-control form-control-sm";
        nameInput.placeholder = "服务名 (如 github)";
        nameInput.value = srv.name || "";
        nameInput.oninput = () => { srv.name = nameInput.value.trim(); this._flushAgentMCPToTextarea(); };

        const transportSel = document.createElement("select");
        transportSel.className = "form-control form-control-sm";
        transportSel.style.width = "105px";
        ["stdio", "http", "sse"].forEach(t => {
          const opt = document.createElement("option");
          opt.value = t;
          opt.textContent = t;
          opt.selected = (srv.transport || "stdio") === t;
          transportSel.append(opt);
        });
        transportSel.onchange = () => {
          srv.transport = transportSel.value;
          if (srv.transport === "stdio") { delete srv.url; srv.command = srv.command || ""; }
          else { delete srv.command; delete srv.args; srv.url = srv.url || ""; }
          this._flushAgentMCPToTextarea();
          this.renderAgentMCPVisualList();
        };

        const rmBtn = document.createElement("button");
        rmBtn.type = "button";
        rmBtn.className = "btn btn-secondary btn-xs";
        rmBtn.textContent = "删除";
        rmBtn.onclick = () => {
          this._agentMCPServersState.splice(idx, 1);
          this._flushAgentMCPToTextarea();
          this.renderAgentMCPVisualList();
        };
        head.append(nameInput, transportSel, rmBtn);

        const bodyRow = document.createElement("div");
        bodyRow.className = "mc-form-grid-2";
        if ((srv.transport || "stdio") === "stdio") {
          const cmdInput = document.createElement("input");
          cmdInput.type = "text";
          cmdInput.className = "form-control form-control-sm";
          cmdInput.placeholder = "可执行命令 (如 npx)";
          cmdInput.value = srv.command || "";
          cmdInput.oninput = () => { srv.command = cmdInput.value.trim(); this._flushAgentMCPToTextarea(); };

          const argsInput = document.createElement("input");
          argsInput.type = "text";
          argsInput.className = "form-control form-control-sm";
          argsInput.placeholder = "参数 (空格分隔)";
          argsInput.value = Array.isArray(srv.args) ? srv.args.join(" ") : "";
          argsInput.oninput = () => {
            const parts = argsInput.value.trim().split(/\s+/).filter(Boolean);
            if (parts.length) srv.args = parts; else delete srv.args;
            this._flushAgentMCPToTextarea();
          };
          bodyRow.append(cmdInput, argsInput);
        } else {
          const urlInput = document.createElement("input");
          urlInput.type = "text";
          urlInput.className = "form-control form-control-sm";
          urlInput.style.gridColumn = "1 / -1";
          urlInput.placeholder = "服务端地址 (https://... 或 http://...)";
          urlInput.value = srv.url || "";
          urlInput.oninput = () => { srv.url = urlInput.value.trim(); this._flushAgentMCPToTextarea(); };
          bodyRow.append(urlInput);
        }
        card.append(head, bodyRow);
        container.append(card);
      });
    },

    onAgentA2APolicyChange() {
      const policy = el("ma-agent-a2a-policy")?.value || "any_agent";
      const row = el("ma-agent-allowed-callers-row");
      if (row && row.style) row.style.display = policy === "specific_agents" ? "" : "none";
      const hint = el("ma-agent-a2a-hint");
      if (hint) {
        const hints = {
          any_agent: "允许任意协作 Agent 或小队队长调用该 Agent（禁止自调用）。",
          squad_leaders: "仅允许小队队长在任务分派时调用该 Agent，成员间不可互证调用。",
          specific_agents: "仅允许下方白名单中的 Agent ID 调用该 Agent。",
          disabled: "禁止其他任何 Agent 通过 A2A/互证调用该 Agent（人类仍可直接派发）。"
        };
        hint.textContent = hints[policy] || hints.any_agent;
      }
    },

    async saveMultiAgentExpert() {
      const cfg = this.multiAgentConfig;
      this.captureMultiAgentPolicy();
      let expertId = el("ma-agent-id").value.trim();
      if (!expertId) {
        expertId = this.generateMultiAgentExpertID();
        el("ma-agent-id").value = expertId;
      }
      const agent = { id: expertId, name: el("ma-agent-name").value.trim(), instructions: el("ma-agent-instructions").value.trim(), report_template: String(el("ma-agent-report-template")?.value || "").trim(), knowledge: el("ma-agent-knowledge").value, executor: el("ma-agent-executor").value, runtime_ids: [] };
      let executorId = "";
      if (agent.executor === "remote") {
        const customInput = el("ma-agent-custom-executor-input");
        if (customInput && customInput.style.display !== "none" && customInput.value.trim()) {
          executorId = customInput.value.trim();
        } else {
          executorId = el("ma-agent-local-executor")?.value?.trim() || "";
        }
      }
      agent.skill_ids = Array.from(el("ma-agent-skills").selectedOptions).map(option => option.value);
      agent.visibility = el("ma-agent-visibility")?.value || "workspace";
      const allowedRaw = el("ma-agent-allowed-users")?.value || "";
      agent.allowed_users = agent.visibility === "restricted" ? allowedRaw.split(",").map(s => s.trim()).filter(Boolean) : [];
      agent.a2a_policy = el("ma-agent-a2a-policy")?.value || "any_agent";
      const callerRaw = el("ma-agent-allowed-callers")?.value || "";
      agent.allowed_caller_agents = agent.a2a_policy === "specific_agents" ? callerRaw.split(",").map(s => s.trim()).filter(Boolean) : [];
      const mcpRaw = (el("ma-agent-mcp-servers")?.value || "").trim();
      if (mcpRaw) {
        try {
          const parsedMCP = JSON.parse(mcpRaw);
          if (!Array.isArray(parsedMCP)) throw new Error("mcp_servers 必须是 JSON 数组");
          agent.mcp_servers = parsedMCP;
        } catch (err) {
          const msgEl = el("ma-agent-editor-message");
          if (msgEl) msgEl.textContent = `托管 MCP 配置 JSON 格式无效: ${err.message}`;
          return;
        }
      } else {
        agent.mcp_servers = [];
      }
      agent.executor_id = executorId;
      if (agent.executor === "remote") {
        const groupVal = el("ma-agent-runtime-group")?.value?.trim() || "";
        const selectedRuntimes = el("ma-agent-runtimes")?.selectedOptions ? Array.from(el("ma-agent-runtimes").selectedOptions).map(option => option.value) : [];
        let mode = (typeof document !== "undefined" && typeof document.querySelector === "function" && document.querySelector("input[name='ma-remote-target-mode']:checked")?.value) || "";
        if (!mode) {
          mode = el("ma-remote-mode-individual")?.checked ? "individual" : (el("ma-remote-mode-group")?.checked ? "group" : "");
        }
        if (!mode) {
          mode = groupVal ? "group" : (selectedRuntimes.length > 0 ? "individual" : "group");
        }
        if (mode === "group" && !groupVal && selectedRuntimes.length > 0) {
          mode = "individual";
        }

        if (mode === "group") {
          agent.runtime_group = groupVal;
          agent.runtime_ids = [];
        } else {
          agent.runtime_ids = selectedRuntimes;
          agent.runtime_group = "";
        }
        const maxConcurrent = parseInt(el("ma-agent-max-concurrent")?.value, 10);
        agent.max_concurrent_runs = (Number.isFinite(maxConcurrent) && maxConcurrent > 0) ? maxConcurrent : 1;
        agent.model_group = "";
        agent.model_ids = [];
      } else {
        const builtinMode = (typeof document !== "undefined" && typeof document.querySelector === "function" && document.querySelector("input[name='ma-builtin-model-mode']:checked")?.value) || (el("ma-builtin-model-mode-specific")?.checked ? "specific" : (el("ma-builtin-model-mode-group")?.checked ? "group" : (el("ma-builtin-model-mode-global")?.checked ? "global" : "")));

        const specModel = el("ma-agent-specific-model")?.value?.trim() || "";
        const groupVal = el("ma-agent-model-group")?.value?.trim() || "";

        if (builtinMode === "specific") {
          agent.model_ids = specModel ? [specModel] : [];
          agent.model_group = "";
        } else if (builtinMode === "group") {
          agent.model_group = groupVal;
          agent.model_ids = [];
        } else if (builtinMode === "global") {
          agent.model_group = "";
          agent.model_ids = [];
        } else {
          if (groupVal) {
            agent.model_group = groupVal;
            agent.model_ids = [];
          } else if (specModel) {
            agent.model_ids = [specModel];
            agent.model_group = "";
          } else {
            agent.model_group = "";
            agent.model_ids = [];
          }
        }
        agent.runtime_ids = [];
        agent.runtime_group = "";
        agent.executor_id = "";
        agent.max_concurrent_runs = 1;
      }
      const overrideSteps = parseInt(el("ma-agent-react-max-steps")?.value, 10) || 0;
      const overrideDeadline = parseInt(el("ma-agent-react-soft-deadline")?.value, 10) || 0;
      const overrideParallel = parseInt(el("ma-agent-react-max-parallel")?.value, 10) || 0;
      const overrideDup = parseInt(el("ma-agent-react-loop-dup")?.value, 10) || 0;
      const overrideZero = parseInt(el("ma-agent-react-loop-zero")?.value, 10) || 0;
      const retriesRaw = el("ma-agent-react-validation-retries")?.value?.trim();
      const overrideRetries = retriesRaw !== undefined && retriesRaw !== "" && !isNaN(parseInt(retriesRaw, 10)) ? parseInt(retriesRaw, 10) : -1;

      if (overrideSteps > 0 || overrideDeadline > 0 || overrideParallel > 0 || overrideDup > 0 || overrideZero > 0 || overrideRetries >= 0) {
        agent.react_policy = {};
        if (overrideSteps > 0) agent.react_policy.max_steps_per_slice = overrideSteps;
        if (overrideDeadline > 0) agent.react_policy.soft_deadline_warn_steps = overrideDeadline;
        if (overrideParallel > 0) agent.react_policy.max_parallel_tools = overrideParallel;
        if (overrideDup > 0) agent.react_policy.loop_guard_max_duplicates = overrideDup;
        if (overrideZero > 0) agent.react_policy.loop_guard_max_zero_hits = overrideZero;
        if (overrideRetries >= 0) agent.react_policy.in_loop_validation_retries = overrideRetries;
      }
      let remoteTargetErr = "";
      if (agent.executor === "remote") {
        if (!agent.runtime_group && agent.runtime_ids.length === 0) {
          const modeRadio = typeof document !== "undefined" && typeof document.querySelector === "function" ? document.querySelector("input[name='ma-remote-target-mode']:checked") : null;
          const currentMode = modeRadio ? modeRadio.value : (el("ma-remote-mode-individual")?.checked ? "individual" : "group");
          remoteTargetErr = currentMode === "individual"
            ? "请勾选至少一个允许调度的执行环境（或切换为按分组调度）。"
            : "请选择至少一个允许调度的执行环境，或填写客户端分组名称。";
        }
      }
      const error = !agent.id || !agent.instructions
        ? "请填写 Agent ID 和角色职责。"
        : (!this.multiAgentEditingID && cfg.agents.some(item => item.id === agent.id))
          ? "该 Agent ID 已存在，请使用不同 ID；修改已有 Agent 请点击列表中的编辑。"
          : remoteTargetErr;
      if (error) { el("ma-agent-editor-message").textContent = error; return; }
      el("ma-agent-editor-message").textContent = "";
      const index = cfg.agents.findIndex(item => item.id === this.multiAgentEditingID);
      if (index >= 0) cfg.agents[index] = agent; else cfg.agents.push(agent);
      this.closeMultiAgentExpertEditor();
      this.renderMultiAgentConfig();
      await this.publishMultiAgentConfig();
    },

    async removeMultiAgentExpert(id) {
      this.captureMultiAgentPolicy();
      const cfg = this.multiAgentConfig;
      if ((cfg.squads || []).some(squad => (squad.member_ids || []).includes(id) || squad.leader_agent_id === id)) {
        el("ma-admin-message").textContent = "此 Agent 仍被小队引用，请先调整相关小队成员再移除。"; return;
      }
      cfg.agents = cfg.agents.filter(agent => agent.id !== id);
      if (this.multiAgentEditingID === id) this.closeMultiAgentExpertEditor();
      this.renderMultiAgentConfig();
      await this.publishMultiAgentConfig();
    },

    async publishMultiAgentConfig() {
      if (this.currentUser?.role !== "admin" && !this.hasPermission?.("diagnosis:manage")) { this.showNotification("无 Agent 配置变更权限。", "warning"); return; }
      if (this.multiAgentPublishing) return;
      if (!el("ma-agent-editor").hidden) { el("ma-admin-message").textContent = "请先添加 / 保存正在编辑的 Agent，或取消编辑后再发布配置。"; return; }
      this.captureMultiAgentPolicy();
      if (!this.validateLogPrefetchBudgets()) {
        if (el("ma-admin-message")) el("ma-admin-message").textContent = "日志物化与下载配额配置有误：单文件上限不能大于累计总额，且需在有效范围内，请修正后重试。";
        return;
      }
      const syncButtons = [
        el("ma-publish-config"),
        el("btn-save-governance-policy"),
        el("btn-banner-sync-config")
      ].filter(Boolean);
      this.multiAgentPublishing = true;
      syncButtons.forEach(btn => { btn.disabled = true; });
      if (el("ma-config-fields")) el("ma-config-fields").disabled = true;
      try {
        this.multiAgentConfig = await this.multiAgentRequest("config", "PUT", this.multiAgentConfig);
        this.multiAgentConfigDirty = false; this.renderMultiAgentConfig();
        el("ma-admin-message").textContent = `配置版本 ${this.multiAgentConfig.revision} 已启用。`;
      } catch (error) {
        this.multiAgentConfigDirty = true;
        this.renderMultiAgentConfigState();
        el("ma-admin-message").textContent = error.message;
      }
      finally {
        this.multiAgentPublishing = false;
        syncButtons.forEach(btn => { btn.disabled = false; });
        if (el("ma-config-fields")) el("ma-config-fields").disabled = false;
      }
    },

    async refreshMultiAgentRuntimes() {
      el("ma-runtime-message").textContent = "正在读取执行环境…";
      try { await this.loadMultiAgentRuntimes(); el("ma-runtime-message").textContent = ""; }
      catch (error) { el("ma-runtime-message").textContent = `执行环境读取失败：${error.message}。仍可添加内置模型 Agent。`; }
    },

    clientUpgradeEligible(runtime) {
      return !!(runtime.approved && runtime.auto_upgrade && runtime.upgrade_available && !["queued", "installing", "verifying"].includes(runtime.upgrade?.status));
    },

    clientUpgradeDescription(runtime) {
      const states = { queued: "等待客户端空闲", installing: "下载与校验中", verifying: "新版健康检查中", succeeded: "升级成功", failed: "升级失败，保留原版本", rolled_back: "异常，已自动回滚" };
      const lines = [`运行版本：${runtime.client_version || "未上报"}`, `服务器版本：${runtime.latest_client_version || "无有效版本清单"}`];
      if (runtime.upgrade_available) lines.push("版本不一致");
      if (!runtime.auto_upgrade) lines.push("不支持自动升级，请先手动安装新版客户端");
      if (runtime.upgrade) lines.push(`目标版本：${runtime.upgrade.release?.version || "未知"} · ${states[runtime.upgrade.status] || runtime.upgrade.status}`, runtime.upgrade.message || "");
      return lines.filter(Boolean).join("\n");
    },

    async distributeClientUpgrade(all, runtimeID) {
      if (this.currentUser?.role !== "admin") { this.showNotification("升级功能仅管理员可用。", "warning"); return; }
      if (this.clientUpgradeDispatching) return;
      const ids = runtimeID ? [runtimeID] : Array.from(this.clientUpgradeSelection || []);
      if (!all && !ids.length) { el("ma-runtime-message").textContent = "请先选择需要升级的客户端。"; return; }
      this.clientUpgradeDispatching = true;
      try {
        const response = await this.multiAgentRequest("runtimes/upgrade", "POST", all ? { all: true } : { runtime_ids: ids });
        const results = response.results || [];
        this.clientUpgradeSelection = new Set();
        await this.loadMultiAgentRuntimes();
        el("ma-runtime-message").textContent = `已分发 ${results.filter(item => item.status === "queued").length} 个客户端。` + results.filter(item => item.status !== "queued").map(item => `${item.id}：${item.message}`).join("；");
      } catch (error) { el("ma-runtime-message").textContent = `升级分发失败：${error.message}`; }
      finally { this.clientUpgradeDispatching = false; }
    },

    async loadMultiAgentRuntimes() {
      // Do not block executor/runtime display on the config template editor request.
      if (typeof this.loadAgentCliConfigSettings === "function") {
        Promise.resolve(this.loadAgentCliConfigSettings()).catch(() => {});
      }
      const controller = typeof AbortController === "function" ? new AbortController() : null;
      const timer = controller ? setTimeout(() => controller.abort(), 15000) : null;
      let runtimes;
      try {
        runtimes = await this.multiAgentRequest("runtimes", "GET", null, controller ? { signal: controller.signal } : {});
      } catch (error) {
        if (error && error.name === "AbortError") {
          throw new Error("读取执行环境超时（超过 15 秒），请稍后重试或检查 Manager 负载");
        }
        throw error;
      } finally {
        if (timer) clearTimeout(timer);
      }
      this.multiAgentRuntimes = runtimes;
      this.clientUpgradeSelection ||= new Set();
      const eligibleIDs = new Set(runtimes.filter(runtime => this.clientUpgradeEligible(runtime)).map(runtime => runtime.id));
      this.clientUpgradeSelection.forEach(id => { if (!eligibleIDs.has(id)) this.clientUpgradeSelection.delete(id); });
      const isAdmin = this.currentUser?.role === "admin";
      el("ma-upgrade-all").disabled = !isAdmin || eligibleIDs.size === 0;
      el("ma-upgrade-selected").disabled = !isAdmin || this.clientUpgradeSelection.size === 0;
      const upgradeToolbar = el("ma-upgrade-toolbar");
      if (upgradeToolbar) upgradeToolbar.style.display = isAdmin ? "flex" : "none";
      this.renderMultiAgentRuntimeChoices();
      this.renderMultiAgentExecutorChoices(el("ma-agent-local-executor")?.value || "");
      if (this.multiAgentConfig) this.renderMultiAgentExpertList();

      const options = el("ma-executor-options"); if (options) options.replaceChildren();
      const executorIDs = new Set();
      runtimes.forEach(runtime => {
        (runtime.agents || []).forEach(agent => {
          if (runtime.approved && agent.available && !executorIDs.has(agent.id)) {
            executorIDs.add(agent.id);
            if (options) {
              const option = text("option", agent.name || agent.id);
              option.value = agent.id;
              options.append(option);
            }
          }
        });
      });

      this.updateRuntimeFilterControls(runtimes);
      this.filterMultiAgentRuntimes();

      clearTimeout(this.clientUpgradeRefreshTimer);
      if (this.activeTab === "runtimes" && runtimes.some(runtime => ["queued", "installing", "verifying"].includes(runtime.upgrade?.status))) {
        this.clientUpgradeRefreshTimer = setTimeout(() => { if (this.activeTab === "runtimes") this.refreshMultiAgentRuntimes(); }, 10000);
      }
    },

    updateRuntimeFilterControls(runtimes) {
      const groupSelect = el("ma-runtime-filter-group");
      const tagSelect = el("ma-runtime-filter-tag");
      const currentGroup = groupSelect?.value || "";
      const currentTag = tagSelect?.value || "";

      if (groupSelect) {
        groupSelect.replaceChildren();
        const allOption = text("option", "全部所属分组");
        allOption.value = "";
        const noneOption = text("option", "未分配分组");
        noneOption.value = "__none__";
        groupSelect.append(allOption, noneOption);

        const allGroupSet = new Set();
        runtimes.forEach(r => this.getRuntimeGroups(r).forEach(g => allGroupSet.add(g)));
        const groups = Array.from(allGroupSet).sort();
        groups.forEach(g => {
          const count = runtimes.filter(r => this.getRuntimeGroups(r).includes(g)).length;
          const opt = text("option", `${g} (${count})`);
          opt.value = g;
          groupSelect.append(opt);
        });
        if (currentGroup) groupSelect.value = currentGroup;
      }

      if (tagSelect) {
        tagSelect.replaceChildren();
        const allOption = text("option", "全部标签");
        allOption.value = "";
        tagSelect.append(allOption);

        const tags = Array.from(new Set(runtimes.flatMap(r => r.tags || []).map(t => t?.trim()).filter(Boolean))).sort();
        tags.forEach(t => {
          const count = runtimes.filter(r => (r.tags || []).map(x => x?.trim()).includes(t)).length;
          const opt = text("option", `${t} (${count})`);
          opt.value = t;
          tagSelect.append(opt);
        });
        if (currentTag) tagSelect.value = currentTag;
      }
    },

    filterMultiAgentRuntimes() {
      const runtimes = this.multiAgentRuntimes || [];
      const groupFilter = el("ma-runtime-filter-group")?.value || "";
      const tagFilter = el("ma-runtime-filter-tag")?.value || "";
      const searchKw = (el("ma-runtime-filter-search")?.value || "").trim().toLowerCase();

      const filtered = runtimes.filter(runtime => {
        const rtGroups = this.getRuntimeGroups(runtime);
        if (groupFilter === "__none__") {
          if (rtGroups.length > 0) return false;
        } else if (groupFilter) {
          if (!rtGroups.includes(groupFilter)) return false;
        }

        if (tagFilter) {
          const tags = (runtime.tags || []).map(t => t?.trim());
          if (!tags.includes(tagFilter)) return false;
        }

        if (searchKw) {
          const agentStr = (runtime.agents || []).map(a => `${a.name} ${a.id} ${a.kind}`).join(" ").toLowerCase();
          const tagStr = (runtime.tags || []).join(" ").toLowerCase();
          const groupStr = rtGroups.join(" ").toLowerCase();
          const matchStr = `${runtime.name || ""} ${runtime.id || ""} ${groupStr} ${runtime.platform || ""} ${tagStr} ${agentStr}`.toLowerCase();
          if (!matchStr.includes(searchKw)) return false;
        }
        return true;
      });

      const countEl = el("ma-runtime-filter-count");
      if (countEl) {
        countEl.textContent = `共 ${runtimes.length} 个执行环境 (当前显示 ${filtered.length})`;
      }

      let onlineTotal = 0;
      let offlineTotal = 0;
      let pendingTotal = 0;
      let availableExecutors = 0;
      runtimes.forEach(rt => {
        const seenMs = new Date(rt.last_seen).getTime();
        const isOnline = typeof rt.online === "boolean" ? rt.online : (seenMs > 0 && Math.abs(Date.now() - seenMs) < 90000);
        if (isOnline) onlineTotal++;
        else offlineTotal++;
        if (!rt.approved) pendingTotal++;
        (rt.agents || []).forEach(ag => {
          if (ag && ag.available) availableExecutors++;
        });
      });
      if (el("ma-runtime-kpi-total")) el("ma-runtime-kpi-total").textContent = String(runtimes.length);
      if (el("ma-runtime-kpi-online")) el("ma-runtime-kpi-online").textContent = `${onlineTotal} / ${offlineTotal}`;
      if (el("ma-runtime-kpi-pending")) {
        const pendingEl = el("ma-runtime-kpi-pending");
        pendingEl.textContent = String(pendingTotal);
        if (pendingEl.style) pendingEl.style.color = pendingTotal > 0 ? "#f59e0b" : "";
      }
      if (el("ma-runtime-kpi-executors")) el("ma-runtime-kpi-executors").textContent = String(availableExecutors);

      const container = el("ma-runtimes");
      if (!container) return;
      container.replaceChildren();

      filtered.forEach(runtime => {
        const seen = new Date(runtime.last_seen).getTime();
        const online = typeof runtime.online === "boolean" ? runtime.online : (seen > 0 && Math.abs(Date.now() - seen) < 90000);
        const row = document.createElement("tr");

        const selection = document.createElement("td");
        const checkbox = document.createElement("input");
        checkbox.type = "checkbox";
        checkbox.setAttribute("aria-label", `选择客户端 ${runtime.name || runtime.id}`);
        checkbox.disabled = this.currentUser?.role !== "admin" || !this.clientUpgradeEligible(runtime);
        checkbox.checked = this.clientUpgradeSelection?.has(runtime.id) || false;
        checkbox.onchange = () => {
          if (checkbox.checked) this.clientUpgradeSelection.add(runtime.id);
          else this.clientUpgradeSelection.delete(runtime.id);
          const upgradeBtn = el("ma-upgrade-selected");
          if (upgradeBtn) upgradeBtn.disabled = this.currentUser?.role !== "admin" || this.clientUpgradeSelection.size === 0;
        };
        selection.append(checkbox);

        const identity = text("td", `${runtime.name}\n${runtime.id}\n${runtime.platform || "平台未上报"}`);
        identity.className = "ma-multiline";

        // 分组与标签列
        const groupTagsCell = document.createElement("td");
        groupTagsCell.style.cssText = "font-size: 11px; max-width: 200px;";
        const badgesWrap = document.createElement("div");
        badgesWrap.style.cssText = "display: flex; flex-wrap: wrap; gap: 4px; align-items: center;";

        const rtGroups = this.getRuntimeGroups(runtime);
        if (rtGroups.length > 0) {
          rtGroups.forEach(g => {
            const grpBadge = document.createElement("span");
            grpBadge.className = "badge";
            grpBadge.style.cssText = "background: rgba(99, 102, 241, 0.15); color: #818cf8; border: 1px solid rgba(99, 102, 241, 0.3); font-size: 11px; padding: 2px 6px; display: inline-flex; align-items: center; gap: 3px;";
            grpBadge.textContent = `📁 ${g}`;
            grpBadge.title = `分组: ${g}`;
            badgesWrap.appendChild(grpBadge);
          });
        }

        if (Array.isArray(runtime.tags) && runtime.tags.length > 0) {
          runtime.tags.forEach(t => {
            const tagBadge = document.createElement("span");
            tagBadge.className = "badge";
            tagBadge.style.cssText = "background: rgba(16, 185, 129, 0.12); color: #10b981; border: 1px solid rgba(16, 185, 129, 0.25); font-size: 10px; padding: 1px 5px; display: inline-flex; align-items: center; gap: 2px;";
            tagBadge.textContent = `🏷️ ${t}`;
            badgesWrap.appendChild(tagBadge);
          });
        }

        if (rtGroups.length === 0 && (!runtime.tags || runtime.tags.length === 0)) {
          const unassigned = document.createElement("span");
          unassigned.style.cssText = "color: var(--text-dim); font-size: 11px;";
          unassigned.textContent = "未设置";
          badgesWrap.appendChild(unassigned);
        }
        groupTagsCell.appendChild(badgesWrap);

        const statusCell = text("td", `${runtime.approved ? "已批准" : "未批准"} · ${online ? "在线" : "离线"}`);

        const version = text("td", this.clientUpgradeDescription(runtime));
        version.className = "ma-multiline";
        if (runtime.upgrade_available) version.style.color = "var(--warning, #f59e0b)";

        const capabilities = this.renderRuntimeExecutorChipsCell(runtime);

        // 存储与任务空间列
        const storageCell = document.createElement("td");
        storageCell.style.cssText = "font-size: 11px; max-width: 200px;";
        const st = runtime.storage;
        if (st && st.disk_total_bytes > 0) {
          const usedPct = Math.round(st.disk_used_percent || 0);
          const diskWrap = document.createElement("div");
          diskWrap.style.cssText = "display: flex; flex-direction: column; gap: 3px;";

          const diskText = document.createElement("div");
          diskText.textContent = `盘: 剩 ${this.formatBytes(st.disk_free_bytes)} (${usedPct}%)`;
          if (usedPct >= 90) diskText.style.color = "var(--danger, #ef4444)";
          else if (usedPct >= 80) diskText.style.color = "var(--warning, #f59e0b)";
          diskWrap.appendChild(diskText);

          const taskText = document.createElement("div");
          taskText.style.cssText = "color: var(--text-dim); font-size: 10px;";
          taskText.textContent = `任务: ${this.formatBytes(st.task_bytes)} (${st.task_count || 0}项)`;
          diskWrap.appendChild(taskText);

          storageCell.appendChild(diskWrap);
        } else {
          const unrep = document.createElement("span");
          unrep.style.cssText = "color: var(--text-dim); font-size: 11px;";
          unrep.textContent = "未上报";
          storageCell.appendChild(unrep);
        }

        const actions = document.createElement("td");
        const isAdmin = this.currentUser?.role === "admin" || Boolean(this.hasPermission?.("runtime:manage"));

        const storageBtn = button("💾 存储", () => this.openRuntimeStorageModal(runtime.id));
        storageBtn.className = "btn btn-secondary btn-xs";
        storageBtn.style.cssText = "font-size: 11px; padding: 2px 6px; margin-right: 4px;";
        storageBtn.title = "查看客户端磁盘容量与任务空间占用，并支持在线清理";
        actions.append(storageBtn);

        const execBtn = button("⚙️ 执行器", () => this.openRuntimeExecutorDrawer(runtime.id));
        execBtn.className = "btn btn-secondary btn-xs";
        execBtn.style.cssText = "font-size: 11px; padding: 2px 6px; margin-right: 4px;";
        execBtn.title = "查看该执行环境上已注册执行器的运行配置";
        actions.append(execBtn);

        const upgradeLogBtn = button("📜 升级日志", () => this.openRuntimeUpgradeLogsModal(runtime.id));
        upgradeLogBtn.className = "btn btn-secondary btn-xs";
        upgradeLogBtn.style.cssText = "font-size: 11px; padding: 2px 6px; margin-right: 4px;";
        upgradeLogBtn.title = "查看客户端全链路升级状态时间线与宿主机 state/upgrade.log";
        actions.append(upgradeLogBtn);

        if (isAdmin) {
          const tagBtn = button("🏷️ 分组/标签", () => this.openRuntimeGroupModal(runtime.id));
          tagBtn.className = "btn btn-secondary btn-xs";
          tagBtn.style.cssText = "font-size: 11px; padding: 2px 6px; margin-right: 4px;";
          tagBtn.title = "设置此执行环境的所属分组与特征标签";
          actions.append(tagBtn);
        }

        if (isAdmin && this.clientUpgradeEligible(runtime)) {
          actions.append(button("分发升级", () => this.distributeClientUpgrade(false, runtime.id)));
        }

        if (isAdmin) {
          actions.append(button(runtime.approved ? "停用" : "批准", async () => {
            try {
              await this.multiAgentRequest("runtimes/" + runtime.id, "PUT", { approved: !runtime.approved });
              await this.loadMultiAgentRuntimes();
              if (!runtime.approved) {
                this.showNotification(`已批准执行环境「${runtime.name || runtime.id}」，Token 已自动生成并将同步写入客户端配置文件。`, "success");
              } else {
                this.showNotification(`已停用执行环境「${runtime.name || runtime.id}」。`, "info");
              }
            } catch (error) {
              el("ma-admin-message").textContent = error.message;
            }
          }));

          actions.append(button("删除", async () => {
            const cfg = this.multiAgentConfig;
            const referencedBy = (cfg?.agents || []).find(a => (a.runtime_ids || []).includes(runtime.id));
            if (referencedBy) {
              if (typeof this.alertModal === "function") {
                await this.alertModal({
                  title: "无法删除执行环境",
                  message: `环境「${runtime.name || runtime.id}」仍被 Agent 专家「${referencedBy.name || referencedBy.id}」引用`,
                  desc: "请先在 Agent 配置中移除该环境后再删除。",
                  type: "warning"
                });
              } else if (typeof alert === "function") {
                alert(`环境「${runtime.name || runtime.id}」仍被 Agent 专家「${referencedBy.name || referencedBy.id}」引用，请先在 Agent 配置中移除该环境后再删除。`);
              }
              return;
            }
            const ok = typeof this.confirmModal === "function"
              ? await this.confirmModal({
                  title: "彻底删除执行环境",
                  message: `确定要彻底删除执行环境「${runtime.name || runtime.id}」吗？`,
                  desc: "已生成的注册凭据将永久失效，正在运行的任务将失去心跳连接。",
                  type: "danger",
                  confirmText: "彻底删除"
                })
              : (typeof confirm === "function" ? confirm(`确定要彻底删除执行环境「${runtime.name || runtime.id}」吗？已生成的注册凭据将永久失效。`) : true);
            if (!ok) {
              return;
            }
            try {
              await this.multiAgentRequest("runtimes/" + runtime.id, "DELETE");
              await this.loadMultiAgentRuntimes();
              el("ma-admin-message").textContent = `执行环境「${runtime.name || runtime.id}」已删除。`;
            } catch (error) {
              el("ma-admin-message").textContent = error.message;
            }
          }));
        }

        row.append(selection, identity, groupTagsCell, statusCell, version, capabilities, storageCell, actions);
        container.append(row);
      });

      if (!filtered.length) {
        const row = document.createElement("tr");
        const cell = text("td", runtimes.length === 0 ? "暂无远程执行环境。内置 Agent 可直接配置；远程 Agent 请启动客户端连接 Manager，自动注册后在此批准。" : "没有符合当前筛选条件的执行环境。");
        cell.colSpan = 8;
        cell.className = "ma-empty";
        row.append(cell);
        container.append(row);
      }
    },

    resetRuntimeFilters() {
      const g = el("ma-runtime-filter-group");
      if (g) g.value = "";
      const t = el("ma-runtime-filter-tag");
      if (t) t.value = "";
      const s = el("ma-runtime-filter-search");
      if (s) s.value = "";
      this.filterMultiAgentRuntimes();
    },

    openRuntimeStorageModal(runtimeID) {
      this._currentStorageRuntimeID = runtimeID;
      const runtime = (this.multiAgentRuntimes || []).find(r => r.id === runtimeID);
      const badge = el("runtime-storage-node-badge");
      if (badge) {
        badge.textContent = runtime ? (runtime.name || runtime.id) : runtimeID;
        badge.className = runtime?.online ? "badge badge-success" : "badge badge-secondary";
      }
      const statusEl = el("runtime-clean-status");
      if (statusEl) {
        statusEl.textContent = "";
        statusEl.className = "";
      }
      this.openModal("modal-runtime-storage");
      this.refreshRuntimeStorageModal();
    },

    async refreshRuntimeStorageModal() {
      if (!this._currentStorageRuntimeID) return;
      try {
        const data = await this.multiAgentRequest("runtimes/" + this._currentStorageRuntimeID + "/storage", "GET");
        this.renderRuntimeStorageData(data);
      } catch (err) {
        const statusEl = el("runtime-clean-status");
        if (statusEl) {
          statusEl.textContent = "获取存储信息失败: " + err.message;
          statusEl.style.color = "var(--danger, #ef4444)";
        }
      }
    },

    renderRuntimeStorageData(data) {
      if (!data) return;
      const st = data.storage;
      const mountEl = el("runtime-storage-mount");
      const usedEl = el("runtime-storage-used");
      const totalEl = el("runtime-storage-total");
      const freeEl = el("runtime-storage-free");
      const barEl = el("runtime-storage-bar");
      const pctEl = el("runtime-storage-percent");
      const taskBytesEl = el("runtime-storage-task-bytes");
      const taskCountEl = el("runtime-storage-task-count");
      const taskFilesEl = el("runtime-storage-task-files");
      const updatedEl = el("runtime-storage-updated");

      if (st && st.disk_total_bytes > 0) {
        if (mountEl) mountEl.textContent = st.disk_mount_point || "/";
        if (usedEl) usedEl.textContent = this.formatBytes(st.disk_used_bytes);
        if (totalEl) totalEl.textContent = this.formatBytes(st.disk_total_bytes);
        if (freeEl) freeEl.textContent = this.formatBytes(st.disk_free_bytes);
        const pct = Math.round(st.disk_used_percent || 0);
        if (pctEl) pctEl.textContent = `${pct}%`;
        if (barEl) {
          barEl.style.width = `${Math.min(100, Math.max(0, pct))}%`;
          if (pct >= 90) barEl.style.background = "#ef4444";
          else if (pct >= 80) barEl.style.background = "#f59e0b";
          else barEl.style.background = "#3b82f6";
        }
        if (taskBytesEl) taskBytesEl.textContent = this.formatBytes(st.task_bytes);
        if (taskCountEl) taskCountEl.textContent = String(st.task_count || 0);
        if (taskFilesEl) taskFilesEl.textContent = String(st.task_files || 0);
        if (updatedEl && st.updated_at) {
          let updatedMsg = `采集于: ${new Date(st.updated_at).toLocaleTimeString()}`;
          if (st.other_state_bytes > 0) {
            updatedMsg += ` · 其他状态缓存: ${this.formatBytes(st.other_state_bytes)}`;
          }
          updatedEl.textContent = updatedMsg;
        }
      } else {
        if (mountEl) mountEl.textContent = "--";
        if (usedEl) usedEl.textContent = "--";
        if (totalEl) totalEl.textContent = "--";
        if (freeEl) freeEl.textContent = "--";
        if (pctEl) pctEl.textContent = "--%";
        if (barEl) { barEl.style.width = "0%"; barEl.style.background = "#6b7280"; }
        if (taskBytesEl) taskBytesEl.textContent = "未上报";
        if (taskCountEl) taskCountEl.textContent = "0";
        if (taskFilesEl) taskFilesEl.textContent = "0";
        if (updatedEl) updatedEl.textContent = "客户端尚未上报存储数据，请确保客户端在线并运行";
      }

      // 渲染任务列表
      const tbody = el("runtime-storage-tasks-tbody");
      if (tbody) {
        tbody.replaceChildren();
        const tasks = st?.tasks || [];
        if (tasks.length === 0) {
          const row = document.createElement("tr");
          const td = document.createElement("td");
          td.colSpan = 5;
          td.style.cssText = "text-align: center; color: var(--text-muted); padding: 12px;";
          td.textContent = st ? "客户端当前无任务工作空间目录" : "暂无任务目录记录";
          row.appendChild(td);
          tbody.appendChild(row);
        } else {
          tasks.forEach(task => {
            const row = document.createElement("tr");

            const pathTd = document.createElement("td");
            const keyDiv = document.createElement("div");
            keyDiv.style.fontWeight = "600";
            keyDiv.textContent = task.job_key || task.instance_id || "--";
            pathTd.appendChild(keyDiv);

            const issueKey = task.issue_key || task.issue_id || "";
            const instanceID = task.instance_id || "";
            if (issueKey || instanceID) {
              const subDiv = document.createElement("div");
              subDiv.style.cssText = "font-size: 11px; color: var(--text-dim); margin-top: 2px;";
              subDiv.textContent = [issueKey, instanceID].filter(Boolean).join(" / ");
              pathTd.appendChild(subDiv);
            }
            if (task.path) {
              const dirDiv = document.createElement("div");
              dirDiv.style.cssText = "font-size: 10px; font-family: var(--font-mono, monospace); color: var(--text-muted); margin-top: 2px; word-break: break-all;";
              dirDiv.textContent = `📁 ${task.path}`;
              pathTd.appendChild(dirDiv);
            }
            row.appendChild(pathTd);

            const sizeTd = document.createElement("td");
            const bytes = Number(task.size_bytes != null ? task.size_bytes : (task.bytes != null ? task.bytes : 0));
            sizeTd.textContent = this.formatBytes(bytes);
            if (bytes > 0) {
              sizeTd.title = `${bytes.toLocaleString()} 字节`;
            }
            row.appendChild(sizeTd);

            const filesTd = document.createElement("td");
            filesTd.textContent = String(task.file_count || 0);
            row.appendChild(filesTd);

            const statusTd = document.createElement("td");
            const badge = document.createElement("span");
            if (task.is_active) {
              badge.className = "badge badge-warning";
              badge.style.cssText = "font-size: 10px; background: rgba(245, 158, 11, 0.15); color: #f59e0b;";
              badge.textContent = "🟢 执行中 (受保护)";
            } else if (task.residual) {
              badge.className = "badge badge-warning";
              badge.style.cssText = "font-size: 10px; background: rgba(239, 68, 68, 0.15); color: #ef4444;";
              badge.textContent = "⚠ 残留目录 (可清理)";
            } else {
              badge.className = "badge badge-secondary";
              badge.style.cssText = "font-size: 10px; background: rgba(107, 114, 128, 0.15); color: #9ca3af;";
              badge.textContent = "已就绪/历史";
            }
            statusTd.appendChild(badge);
            row.appendChild(statusTd);

            const timeTd = document.createElement("td");
            timeTd.style.cssText = "font-size: 11px; color: var(--text-dim);";
            timeTd.textContent = task.mod_time ? new Date(task.mod_time).toLocaleString() : "--";
            row.appendChild(timeTd);

            tbody.appendChild(row);
          });
        }
      }

      // 如果正在清理或者有最新的清理结果
      const cleanStatusEl = el("runtime-clean-status");
      if (cleanStatusEl) {
        if (data.clean_request) {
          cleanStatusEl.style.color = "var(--warning, #f59e0b)";
          cleanStatusEl.textContent = `⏳ 清理任务已下发 (ID: ${data.clean_request.request_id})，等待客户端执行...`;
        } else if (data.clean_result && this._lastCleanRequestID === data.clean_result.request_id) {
          const res = data.clean_result;
          cleanStatusEl.style.color = "var(--success-color, #10b981)";
          cleanStatusEl.textContent = `✔ 清理完成！${res.dry_run ? "【试运行】" : "已"}清理 ${res.removed_count} 个任务目录，释放空间: ${this.formatBytes(res.bytes_freed)}${res.skipped_active_count > 0 ? ` (已安全跳过 ${res.skipped_active_count} 个活跃任务)` : ""}`;
        }
      }
    },

    async submitRuntimeStorageClean() {
      if (!this._currentStorageRuntimeID) return;
      const olderThan = el("runtime-clean-older-than")?.value || "";
      const jobKey = el("runtime-clean-job-key")?.value?.trim() || "";
      const dryRun = Boolean(el("runtime-clean-dry-run")?.checked);
      const btn = el("btn-runtime-trigger-clean");
      const statusEl = el("runtime-clean-status");

      if (!dryRun) {
        const ok = typeof this.confirmModal === "function"
          ? await this.confirmModal({
              title: "清理执行环境离线任务空间",
              message: "确定要清理执行环境的离线任务空间吗？",
              desc: `保留范围: <strong>${olderThan || "全部历史任务"}</strong><br>指定Job: <strong>${jobKey || "所有Job"}</strong><br><br>⚠️ 此操作不可恢复（正在执行的活跃任务会被系统自动跳过）。`,
              type: "warning",
              confirmText: "立即下发清理"
            })
          : (typeof confirm === "function" ? confirm(`确定要清理执行环境的离线任务空间吗？\n保留范围: ${olderThan || "全部历史任务"}\n指定Job: ${jobKey || "所有Job"}\n此操作不可恢复（正在执行的活跃任务会被系统自动跳过）。`) : true);
        if (!ok) return;
      }

      if (btn) btn.disabled = true;
      if (statusEl) {
        statusEl.style.color = "var(--info, #3b82f6)";
        statusEl.textContent = "正在下发清理指令...";
      }

      try {
        const res = await this.multiAgentRequest("runtimes/" + this._currentStorageRuntimeID + "/clean", "POST", {
          older_than: olderThan,
          job_key: jobKey,
          dry_run: dryRun,
        });
        const reqID = res?.request_id;
        this._lastCleanRequestID = reqID;
        if (statusEl) {
          statusEl.style.color = "var(--warning, #f59e0b)";
          statusEl.textContent = `清理指令已排队 (ID: ${reqID})，正在等待客户端执行并上报最新磁盘状态...`;
        }

        // 轮询等待客户端完成 (每 1.5s 轮询一次，最多 12s)
        let attempts = 0;
        const maxAttempts = 8;
        const poll = async () => {
          if (!this._currentStorageRuntimeID) return;
          attempts++;
          try {
            const data = await this.multiAgentRequest("runtimes/" + this._currentStorageRuntimeID + "/storage", "GET");
            this.renderRuntimeStorageData(data);
            if (!data.clean_request || data.clean_result?.request_id === reqID || attempts >= maxAttempts) {
              if (btn) btn.disabled = false;
              await this.loadMultiAgentRuntimes();
              return;
            }
          } catch (_) {}
          if (attempts < maxAttempts) {
            setTimeout(poll, 1500);
          } else {
            if (btn) btn.disabled = false;
          }
        };
        setTimeout(poll, 1500);
      } catch (err) {
        if (statusEl) {
          statusEl.style.color = "var(--danger, #ef4444)";
          statusEl.textContent = "下发清理指令失败: " + err.message;
        }
        if (btn) btn.disabled = false;
      }
    },

    openRuntimeGroupModal(runtimeID) {
      const runtime = (this.multiAgentRuntimes || []).find(r => r.id === runtimeID);
      if (!runtime) return;
      this._editingRuntimeID = runtimeID;

      const nameEl = el("modal-rt-name");
      if (nameEl) nameEl.textContent = runtime.name || runtime.id;
      const idEl = el("modal-rt-id");
      if (idEl) idEl.textContent = runtime.id;
      const metaEl = el("modal-rt-meta");
      if (metaEl) metaEl.textContent = `${runtime.platform || "未知平台"} · 客户端 ${runtime.client_version || "未知版本"} · ${runtime.online ? "在线" : "离线"}`;

      const groupInput = el("modal-rt-group");
      const rtGroups = this.getRuntimeGroups(runtime);
      if (groupInput) groupInput.value = rtGroups.join(", ");
      this.updateRuntimeGroupsPreview();

      // 提取已有分组供 datalist 和快捷药丸使用
      const allGroupSet = new Set();
      (this.multiAgentRuntimes || []).forEach(r => this.getRuntimeGroups(r).forEach(g => allGroupSet.add(g)));
      const groups = Array.from(allGroupSet).sort();
      const datalist = el("modal-rt-group-list");
      if (datalist) {
        datalist.replaceChildren();
        groups.forEach(g => {
          const opt = document.createElement("option");
          opt.value = g;
          datalist.appendChild(opt);
        });
      }

      const suggestionsWrap = el("modal-rt-group-suggestions");
      if (suggestionsWrap) {
        suggestionsWrap.replaceChildren();
        if (groups.length > 0) {
          const tip = document.createElement("span");
          tip.style.cssText = "font-size: 11px; color: var(--text-dim); margin-right: 4px;";
          tip.textContent = "已有分组快捷追加:";
          suggestionsWrap.appendChild(tip);
          groups.forEach(g => {
            const btn = document.createElement("button");
            btn.type = "button";
            btn.className = "btn btn-secondary btn-xs";
            btn.style.cssText = "font-size: 10px; padding: 1px 6px;";
            btn.textContent = `+ 📁 ${g}`;
            btn.onclick = () => { this.appendRuntimeGroup(g); };
            suggestionsWrap.appendChild(btn);
          });
        }
      }

      const tagsInput = el("modal-rt-tags");
      if (tagsInput) tagsInput.value = (runtime.tags || []).join(", ");
      this.updateRuntimeTagsPreview();

      const errEl = el("modal-rt-error");
      if (errEl) { errEl.textContent = ""; errEl.style.display = "none"; }

      this.openModal("modal-runtime-tags");
    },

    updateRuntimeGroupsPreview() {
      const input = el("modal-rt-group");
      const preview = el("modal-rt-groups-preview");
      if (!preview) return;
      preview.replaceChildren();

      const raw = input?.value || "";
      const groups = Array.from(new Set(raw.split(/[,\s，]+/).map(g => g.trim()).filter(Boolean)));
      if (groups.length === 0) {
        const span = document.createElement("span");
        span.style.cssText = "color: var(--text-dim); font-size: 11px;";
        span.textContent = "无分组";
        preview.appendChild(span);
        return;
      }

      groups.forEach(g => {
        const badge = document.createElement("span");
        badge.className = "badge";
        badge.style.cssText = "background: rgba(99, 102, 241, 0.15); color: #818cf8; border: 1px solid rgba(99, 102, 241, 0.3); font-size: 10px; padding: 2px 6px; display: inline-flex; align-items: center; gap: 4px;";
        badge.textContent = `📁 ${g}`;
        preview.appendChild(badge);
      });
    },

    appendRuntimeGroup(groupName) {
      const input = el("modal-rt-group");
      if (!input) return;
      const g = (groupName || "").trim();
      if (!g) return;
      const current = input.value.trim();
      const existing = current.split(/[,\s，]+/).map(item => item.trim()).filter(Boolean);
      if (!existing.includes(g)) {
        existing.push(g);
        input.value = existing.join(", ");
        this.updateRuntimeGroupsPreview();
      }
    },

    updateRuntimeTagsPreview() {
      const input = el("modal-rt-tags");
      const preview = el("modal-rt-tags-preview");
      if (!preview) return;
      preview.replaceChildren();

      const raw = input?.value || "";
      const tags = Array.from(new Set(raw.split(/[,\s，]+/).map(t => t.trim()).filter(Boolean)));
      if (tags.length === 0) {
        const span = document.createElement("span");
        span.style.cssText = "color: var(--text-dim); font-size: 11px;";
        span.textContent = "无标签";
        preview.appendChild(span);
        return;
      }

      tags.forEach(t => {
        const badge = document.createElement("span");
        badge.className = "badge";
        badge.style.cssText = "background: rgba(16, 185, 129, 0.12); color: #10b981; border: 1px solid rgba(16, 185, 129, 0.25); font-size: 10px; padding: 2px 6px; display: inline-flex; align-items: center; gap: 4px;";
        badge.textContent = `🏷️ ${t}`;
        preview.appendChild(badge);
      });
    },

    appendRuntimeTag(tag) {
      const input = el("modal-rt-tags");
      if (!input) return;
      const current = input.value.trim();
      const existing = current.split(/[,\s，]+/).map(t => t.trim()).filter(Boolean);
      if (!existing.includes(tag)) {
        existing.push(tag);
        input.value = existing.join(", ");
        this.updateRuntimeTagsPreview();
      }
    },

    async saveRuntimeGroupAndTags() {
      if (!this._editingRuntimeID) return;
      const groupRaw = (el("modal-rt-group")?.value || "").trim();
      const groups = Array.from(new Set(groupRaw.split(/[,\s，]+/).map(g => g.trim()).filter(Boolean)));
      const group = groups.length > 0 ? groups[0] : "";
      const tagsRaw = el("modal-rt-tags")?.value || "";
      const tags = Array.from(new Set(tagsRaw.split(/[,\s，]+/).map(t => t.trim()).filter(Boolean)));

      const saveBtn = el("btn-modal-rt-save");
      const errEl = el("modal-rt-error");
      if (saveBtn) saveBtn.disabled = true;
      if (errEl) { errEl.textContent = ""; errEl.style.display = "none"; }

      try {
        await this.multiAgentRequest("runtimes/" + this._editingRuntimeID, "PUT", { groups, group, tags });
        this.closeModal("modal-runtime-tags");
        await this.loadMultiAgentRuntimes();
        this.showNotification("执行环境分组与标签已成功保存", "success");
      } catch (err) {
        if (errEl) {
          errEl.textContent = "保存失败：" + err.message;
          errEl.style.display = "block";
        } else {
          alert("保存失败：" + err.message);
        }
      } finally {
        if (saveBtn) saveBtn.disabled = false;
      }
    },

    async submitMultiAgentGuidance() {
      const input = el("ma-guidance-input");
      const content = input?.value?.trim();
      if (!content) return;
      if (!this.multiAgentJob) {
        this.showNotification("未选择诊断任务", "warning");
        return;
      }
      try {
        await this.multiAgentRequest(`jobs/${this.multiAgentJob.id}/human-guidance`, "POST", { content, ...(this.multiAgentJob.kind === "squad" ? { issue_id: this.multiAgentDetailID } : {}) });
        if (input) input.value = "";
        this.showNotification(this.multiAgentJob.kind === "squad" ? "讨论已记录；已结束的任务不会自动重新执行。" : "专家指导已成功注入后续 Agent 思维上下文", "success");
        await this.selectMultiAgentJob(this.multiAgentJob.id);
      } catch (err) {
        this.showNotification(err.message, "danger");
      }
    },

    openAgentCliDownloadModal() {
      this.openModal("modal-agent-cli-download");
      this.loadAgentCliPackagesList();
      this.renderAgentCliConfigTemplate();
    },

    async loadAgentCliPackagesList() {
      const grid = el("agent-cli-packages-grid");
      if (!grid) return;
      const admin = this.currentUser?.role === "admin" || Boolean(this.hasPermission?.("runtime:manage"));
      const headerUploadBtn = el("agent-cli-header-upload-btn");
      if (headerUploadBtn) headerUploadBtn.hidden = !admin;

      grid.innerHTML = "<p style='color: var(--text-muted); font-size: 12px;'>正在加载 Manager 节点安装包信息...</p>";
      try {
        const res = await this.api("/api/diagnosis/client-packages");
        if (!res.ok) throw new Error(await res.text());
        const data = await res.json();

        const pathEl = el("agent-cli-server-path");
        if (pathEl && data.packages_dir) {
          pathEl.textContent = data.packages_dir;
        }

        // 探测客户端系统环境，用于优先推荐适配平台的安装包
        const userAgent = typeof navigator !== "undefined" ? (navigator.userAgent || "") : "";
        const platform = typeof navigator !== "undefined" ? (navigator.platform || "") : "";
        const uaStr = `${userAgent} ${platform}`.toLowerCase();
        const isClientWin = uaStr.includes("win");
        const isClientArm = uaStr.includes("arm") || uaStr.includes("aarch64");

        const rawItems = Array.isArray(data.items) ? data.items.slice() : [];
        // 智能重排序：将与当前浏览器宿主系统匹配的安装包排在最前，避免缩放时滚出第一屏
        rawItems.sort((a, b) => {
          const matchA = isClientWin ? (a.os === "windows") : (!isClientWin && a.os === "linux");
          const matchB = isClientWin ? (b.os === "windows") : (!isClientWin && b.os === "linux");
          if (matchA && !matchB) return -1;
          if (!matchA && matchB) return 1;
          const archA = isClientArm ? (a.arch === "arm64") : (a.arch === "amd64");
          const archB = isClientArm ? (b.arch === "arm64") : (b.arch === "amd64");
          if (archA && !archB) return -1;
          if (!archA && archB) return 1;
          return 0;
        });

        grid.replaceChildren();
        rawItems.forEach((item, idx) => {
          const card = document.createElement("div");
          card.style.cssText = "background: var(--bg-card); border: 1px solid var(--border-color); border-radius: 6px; padding: 12px; display: flex; flex-direction: column; justify-content: space-between; gap: 8px;";

          const isWin = item.os === "windows";
          const osIcon = isWin ? "🪟" : "🐧";
          const isRecommended = idx === 0 && (isClientWin ? (item.os === "windows") : (item.os === "linux"));

          const top = document.createElement("div");
          const title = document.createElement("div");
          title.style.cssText = "font-weight: 600; font-size: 13px; color: var(--text-primary); display: flex; align-items: center; justify-content: space-between; gap: 6px;";

          const titleLeft = document.createElement("span");
          titleLeft.style.cssText = "display: flex; align-items: center; gap: 6px;";
          titleLeft.textContent = `${osIcon} ${item.platform_name}`;
          title.appendChild(titleLeft);

          if (isRecommended) {
            const recBadge = document.createElement("span");
            recBadge.className = "badge";
            recBadge.style.cssText = "background: rgba(59, 130, 246, 0.15); color: #3b82f6; border: 1px solid rgba(59, 130, 246, 0.3); font-size: 10px; padding: 1px 6px;";
            recBadge.textContent = "🎯 推荐当前系统";
            title.appendChild(recBadge);
          }

          const fileDesc = document.createElement("div");
          fileDesc.style.cssText = "font-size: 11px; color: var(--text-dim); margin-top: 4px; font-family: monospace; word-break: break-all;";
          fileDesc.textContent = `${item.filename} · ${item.version || "无版本清单"}${item.auto_upgrade ? " · 支持自动升级" : " · 仅手动安装"}`;

          top.append(title, fileDesc);

          const bottom = document.createElement("div");
          bottom.style.cssText = "display: flex; flex-direction: column; gap: 6px; margin-top: 4px;";

          const statusRow = document.createElement("div");
          statusRow.style.cssText = "display: flex; justify-content: space-between; align-items: center; font-size: 11px;";

          if (item.available) {
            statusRow.innerHTML = `<span class="badge" style="background: rgba(16, 185, 129, 0.15); color: #10b981; border: 1px solid rgba(16, 185, 129, 0.3);">✅ 就绪 (${item.size_human})</span>`;
            const dlBtn = document.createElement("a");
            dlBtn.className = "btn btn-primary btn-sm";
            dlBtn.style.cssText = "display: inline-flex; align-items: center; justify-content: center; gap: 4px; text-decoration: none; font-size: 12px; font-weight: 500; padding: 5px 10px;";
            dlBtn.href = `/api/diagnosis/client-packages/download?target=${encodeURIComponent(item.target)}&token=${encodeURIComponent(this.token || "")}`;
            dlBtn.download = item.filename;
            dlBtn.textContent = "📥 下载安装包";
            bottom.append(statusRow, dlBtn);
          } else {
            statusRow.innerHTML = `<span class="badge" style="background: rgba(245, 158, 11, 0.15); color: #f59e0b; border: 1px solid rgba(245, 158, 11, 0.3);">⚠️ Manager 节点未就绪</span>`;

            // 无论用户角色均常态保持“下载安装包”按钮可见，未就绪时禁用并附带明确提示
            const dlBtn = document.createElement("button");
            dlBtn.type = "button";
            dlBtn.className = "btn btn-secondary btn-sm";
            dlBtn.disabled = true;
            dlBtn.style.cssText = "display: inline-flex; align-items: center; justify-content: center; gap: 4px; font-size: 12px; font-weight: 500; padding: 5px 10px; opacity: 0.6; cursor: not-allowed;";
            dlBtn.title = "Manager 节点暂未预置该安装包，请联系系统管理员上传或执行 tools/build_agent_cli.sh 生成";
            dlBtn.textContent = "📥 下载安装包 (未就绪)";
            bottom.append(statusRow, dlBtn);

            // 仅对管理员账号提供上传按钮
            if (admin) {
              const upBtn = document.createElement("button");
              upBtn.type = "button";
              upBtn.className = "btn btn-secondary btn-xs";
              upBtn.style.cssText = "font-size: 11px; padding: 3px 6px;";
              upBtn.textContent = "📤 管理员上传该包";
              upBtn.onclick = () => this.triggerAgentCliPackageUpload(item.filename);
              bottom.append(upBtn);
            }
          }

          card.append(top, bottom);
          grid.append(card);
        });

      } catch (err) {
        grid.innerHTML = `<p style="color: var(--danger); font-size: 12px;">探测安装包失败: ${this.escape(err.message)}</p>`;
      }
    },

    async loadAgentCliConfigSettings() {
      const editor = el("agent-cli-config-editor");
      const admin = this.currentUser?.role === "admin" || Boolean(this.hasPermission?.("runtime:manage"));
      if (editor) editor.readOnly = !admin;
      const save = el("agent-cli-config-save");
      if (save) save.hidden = !admin;
      try {
        const res = await this.api("/api/diagnosis/client-packages/config-template");
        if (!res.ok) throw new Error(await res.text());
        const config = await res.json();
        this.agentCliConfigTemplate = config;
        if (editor && editor.dataset.dirty !== "true") editor.value = JSON.stringify(config, null, 2);
        return config;
      } catch (error) {
        const message = el("agent-cli-config-message");
        if (message) message.textContent = "配置读取失败：" + error.message;
        throw error;
      }
    },

    async saveAgentCliConfigSettings() {
      const message = el("agent-cli-config-message");
      const editor = el("agent-cli-config-editor");
      try {
        const config = JSON.parse(editor.value);
        if (!config || Array.isArray(config) || typeof config !== "object") throw new Error("配置必须是 JSON 对象");
        if (Object.prototype.hasOwnProperty.call(config, "manager_url")) throw new Error("manager_url 由系统自动生成，请从模板中移除");
        const res = await this.api("/api/diagnosis/client-packages/config-template", { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify(config) });
        if (!res.ok) throw new Error(await res.text());
        editor.dataset.dirty = "false";
        this.agentCliConfigTemplate = config;
        this.renderAgentCliConfigTemplate().catch(() => {});
        message.textContent = "已保存，客户端下载窗口将使用此配置。";
      } catch (error) {
        message.textContent = "保存失败：" + error.message;
      }
    },

    syncAgentCliStep3TestCommand(targetId, targetName) {
      const id = targetId || "opencode";
      const name = targetName || id;
      const targetNameEl = el("agent-cli-test-target-name");
      const winCmdEl = el("agent-cli-test-cmd-win");
      const linuxCmdEl = el("agent-cli-test-cmd-linux");
      if (targetNameEl) targetNameEl.textContent = name;
      if (winCmdEl) winCmdEl.textContent = `.\\agent-cli.exe test --config .\\config.json --id ${id}`;
      if (linuxCmdEl) linuxCmdEl.textContent = `./agent-cli test --config ./config.json --id ${id}`;
    },

    async renderAgentCliConfigTemplate() {
      const templateEl = el("agent-cli-config-template");
      if (!templateEl) return;
      templateEl.textContent = "";
      try {
        const config = await this.loadAgentCliConfigSettings();
        templateEl.textContent = JSON.stringify({ ...config, manager_url: window.location.origin }, null, 2);
        let targetId = "opencode";
        let targetName = "OpenCode";
        if (config) {
          if (typeof config.default_executor === "string" && config.default_executor.trim()) {
            targetId = config.default_executor.trim();
          } else if (Array.isArray(config.executors) && config.executors.length > 0 && config.executors[0] && config.executors[0].id) {
            targetId = String(config.executors[0].id).trim();
          }
          if (Array.isArray(config.executors)) {
            const matched = config.executors.find(e => e && String(e.id).trim() === targetId);
            if (matched && matched.name) {
              targetName = matched.name;
            } else if (matched && matched.id) {
              targetName = matched.id;
            } else {
              targetName = targetId;
            }
          } else {
            targetName = targetId;
          }
        }
        this.syncAgentCliStep3TestCommand(targetId, targetName);
      } catch (error) {
        templateEl.textContent = "";
        this.showNotification("客户端下载配置读取失败：" + error.message, "error");
      }
    },

    async copyAgentCliTestCommand(platform) {
      const isWin = platform === "win";
      const cmdEl = el(isWin ? "agent-cli-test-cmd-win" : "agent-cli-test-cmd-linux");
      const text = cmdEl?.textContent || "";
      if (!text) return;
      try {
        const nav = (typeof window !== "undefined" && window.navigator) || (typeof navigator !== "undefined" && navigator) || null;
        if (nav && nav.clipboard && nav.clipboard.writeText) {
          await nav.clipboard.writeText(text);
        } else {
          const ta = document.createElement("textarea");
          ta.value = text;
          ta.style.position = "fixed";
          ta.style.opacity = "0";
          document.body.appendChild(ta);
          ta.select();
          document.execCommand("copy");
          document.body.removeChild(ta);
        }
        const platformName = isWin ? "Windows PowerShell" : "Linux Bash";
        if (typeof this.showToast === "function") this.showToast(`已复制 ${platformName} 离线测试命令到剪贴板！`, "success");
        else if (typeof alert === "function") alert(`已复制 ${platformName} 离线测试命令到剪贴板！`);
      } catch (err) {
        if (typeof alert === "function") alert("复制失败，请手动选取复制: " + err.message);
      }
    },

    async copyAgentCliConfigTemplate() {
      const templateEl = el("agent-cli-config-template");
      const text = templateEl?.textContent || "";
      if (!text) return;
      try {
        const nav = (typeof window !== "undefined" && window.navigator) || (typeof navigator !== "undefined" && navigator) || null;
        if (nav && nav.clipboard && nav.clipboard.writeText) {
          await nav.clipboard.writeText(text);
        } else {
          const ta = document.createElement("textarea");
          ta.value = text;
          ta.style.position = "fixed";
          ta.style.opacity = "0";
          document.body.appendChild(ta);
          ta.select();
          document.execCommand("copy");
          document.body.removeChild(ta);
        }
        if (typeof this.showToast === "function") this.showToast("已成功复制客户端 config.json 示例到剪贴板！", "success");
        else if (typeof alert === "function") alert("已成功复制客户端 config.json 示例到剪贴板！");
      } catch (err) {
        if (typeof alert === "function") alert("复制失败，请手动选取复制: " + err.message);
      }
    },

    triggerAgentCliPackageUpload(suggestedFilename) {
      const input = el("agent-cli-file-input");
      if (input) {
        input.value = "";
        input.dataset.suggested = suggestedFilename || "";
        input.click();
      }
    },

    async handleAgentCliPackageFileSelected(input) {
      if (!input || !input.files || input.files.length === 0) return;
      const file = input.files[0];
      if (!file.name.startsWith("agent-cli-") || (!file.name.endsWith(".zip") && !file.name.endsWith(".tar.gz"))) {
        alert("请选择合法的 agent-cli 安装包文件 (例如 agent-cli-windows-amd64.zip 或 agent-cli-linux-amd64.tar.gz)");
        return;
      }
      const formData = new FormData();
      formData.append("package_file", file, file.name);

      if (this.showToast) this.showToast(`正在上传 ${file.name} 至 Manager 节点...`, "info");
      try {
        const res = await this.api("/api/diagnosis/client-packages/upload", "POST", formData);
        if (!res.ok) throw new Error(await res.text());
        if (this.showToast) this.showToast(`安装包 ${file.name} 上传成功！`, "success");
        else alert(`安装包 ${file.name} 上传成功！`);
        await this.loadAgentCliPackagesList();
        if (this.activeAICenterSubTab === "runtimes") await this.loadMultiAgentRuntimes();
      } catch (err) {
        alert("上传安装包失败: " + err.message);
      }
    },

    renderRuntimeExecutorChipsCell(runtime) {
      const cell = document.createElement("td");
      const agents = Array.isArray(runtime?.agents) ? runtime.agents : [];
      if (!agents.length) {
        const emptySpan = document.createElement("span");
        emptySpan.style.cssText = "color: var(--text-dim); font-size: 11.5px;";
        emptySpan.textContent = "尚未上报执行器，请启动客户端完成注册";
        cell.append(emptySpan);
        return cell;
      }

      const wrap = document.createElement("div");
      wrap.className = "ma-executor-chips";
      agents.forEach(agent => {
        const chip = document.createElement("button");
        chip.type = "button";
        chip.className = "ma-executor-chip";

        const dot = document.createElement("span");
        dot.className = "ma-executor-chip-dot " + (agent.available ? "is-available" : "is-unavailable");

        const label = document.createElement("span");
        label.textContent = agent.name || agent.id;

        const kindTag = document.createElement("span");
        kindTag.className = "ma-executor-chip-kind";
        kindTag.textContent = agent.kind || "unknown";

        chip.append(dot, label, kindTag);
        const modelName = agent.config?.model?.model;
        if (modelName) {
          const modelSpan = document.createElement("span");
          modelSpan.className = "ma-executor-chip-model";
          modelSpan.textContent = modelName;
          chip.append(modelSpan);
        }
        const traceState = agent.config?.disable_live_trace ? "结果模式" : "实时追踪";
        const preview = agent.config?.command_preview ? `\n命令预览: ${agent.config.command_preview}` : "";
        const testRes = runtime?.executor_test_results?.[agent.id] || null;
        let testTooltip = "";
        if (testRes && testRes.status) {
          const badge = document.createElement("span");
          const durText = typeof testRes.duration_ms === "number" && testRes.duration_ms > 0
            ? `${(testRes.duration_ms / 1000).toFixed(testRes.duration_ms < 10000 ? 2 : 1)}s`
            : "";
          if (testRes.status === "passed") {
            badge.className = "ma-executor-chip-test-badge is-passed";
            badge.textContent = "✓";
            testTooltip = `\n最近测试: 通过${durText ? ` (${durText})` : ""}`;
          } else if (testRes.status === "failed" || testRes.status === "timeout") {
            badge.className = "ma-executor-chip-test-badge is-failed";
            badge.textContent = "✗";
            const labelText = testRes.status === "timeout" ? "超时" : "失败";
            testTooltip = `\n最近测试: ${labelText}${durText ? ` (${durText})` : ""}`;
          } else if (testRes.status === "canceled") {
            badge.className = "ma-executor-chip-test-badge is-canceled";
            badge.textContent = "■";
            testTooltip = "\n最近测试: 已取消";
          }
          if (badge.className) {
            chip.append(badge);
          }
        }
        chip.title = `${agent.id} (${agent.kind}) · ${agent.available ? "可执行" : "不可用"} · ${traceState}${testTooltip}${preview}`;
        chip.onclick = () => this.openRuntimeExecutorDrawer(runtime.id, agent.id);
        wrap.append(chip);
      });
      cell.append(wrap);
      return cell;
    },

    formatRemoteConfigPolicyLabel(policy) {
      const normalized = String(policy || "safe_only").toLowerCase();
      if (normalized === "disabled") return "只读 (disabled)";
      if (normalized === "full") return "完全托管 (full)";
      return "安全托管 (safe_only)";
    },

    _runtimeSupportsExecutorTest(runtime) {
      const caps = runtime?.host_capability?.protocol_versions;
      if (!Array.isArray(caps) || caps.length === 0) return true;
      return caps.includes("executor_test_v1");
    },

    _isExecutorTestRunning(res) {
      return Boolean(res && (res.status === "queued" || res.status === "running"));
    },

    _formatExecutorTestDuration(ms) {
      if (typeof ms !== "number" || !Number.isFinite(ms) || ms < 0) return "—";
      if (ms < 1000) return `${Math.round(ms)}ms`;
      return `${(ms / 1000).toFixed(ms < 10000 ? 2 : 1)}s`;
    },

    _clearExecutorTestPollTimer() {
      if (this._executorTestPollTimer) {
        clearTimeout(this._executorTestPollTimer);
        this._executorTestPollTimer = null;
      }
    },

    openRuntimeExecutorDrawer(runtimeID, executorID) {
      this._clearExecutorTestPollTimer();
      if (this._executorDrawerPollTimer) {
        clearTimeout(this._executorDrawerPollTimer);
        this._executorDrawerPollTimer = null;
      }
      const runtime = (this.multiAgentRuntimes || []).find(r => r.id === runtimeID);
      const agents = Array.isArray(runtime?.agents) ? runtime.agents : [];
      const chosenID = executorID || agents[0]?.id || "";
      const cachedLastTest = (chosenID && runtime?.executor_test_results?.[chosenID]) || null;
      this._executorDrawerState = {
        runtimeId: runtimeID,
        executorId: chosenID,
        editing: false,
        showDiffPreview: false,
        testAdvancedOpen: false,
        testPrompt: "",
        testTimeoutSec: 60,
        testShowRawOutput: false,
        supportsExecutorTest: this._runtimeSupportsExecutorTest(runtime),
        activeTest: this._isExecutorTestRunning(cachedLastTest) ? cachedLastTest : null,
        lastTestResult: cachedLastTest,
        testStarting: false,
        testCanceling: false
      };
      this._executorEditDraft = null;
      this._executorDrawerStatusText = "";
      this._executorDrawerStatusTone = "";
      this.renderRuntimeExecutorDrawer();
      const backdrop = el("ma-executor-drawer-backdrop");
      if (backdrop) {
        backdrop.style.display = "flex";
        backdrop.hidden = false;
      }
      if (chosenID && typeof this.multiAgentRequest === "function") {
        this.refreshRuntimeExecutorDrawer();
      }
    },

    closeRuntimeExecutorDrawer() {
      const backdrop = el("ma-executor-drawer-backdrop");
      if (backdrop) {
        backdrop.style.display = "none";
        backdrop.hidden = true;
      }
      if (this._executorDrawerPollTimer) {
        clearTimeout(this._executorDrawerPollTimer);
        this._executorDrawerPollTimer = null;
      }
      this._clearExecutorTestPollTimer();
    },

    selectRuntimeExecutorInDrawer(executorID) {
      if (!this._executorDrawerState) return;
      if (this._executorDrawerPollTimer) {
        clearTimeout(this._executorDrawerPollTimer);
        this._executorDrawerPollTimer = null;
      }
      this._clearExecutorTestPollTimer();
      const runtime = (this.multiAgentRuntimes || []).find(r => r.id === this._executorDrawerState.runtimeId);
      const cachedLastTest = (executorID && runtime?.executor_test_results?.[executorID]) || null;
      this._executorDrawerState.executorId = executorID;
      this._executorDrawerState.editing = false;
      this._executorDrawerState.showDiffPreview = false;
      this._executorDrawerState.testShowRawOutput = false;
      this._executorDrawerState.supportsExecutorTest = this._runtimeSupportsExecutorTest(runtime);
      this._executorDrawerState.activeTest = this._isExecutorTestRunning(cachedLastTest) ? cachedLastTest : null;
      this._executorDrawerState.lastTestResult = cachedLastTest;
      this._executorDrawerState.testStarting = false;
      this._executorDrawerState.testCanceling = false;
      this._executorEditDraft = null;
      this._executorDrawerStatusText = "";
      this.renderRuntimeExecutorDrawer();
      if (executorID && typeof this.multiAgentRequest === "function") {
        this.refreshRuntimeExecutorDrawer();
      }
    },

    _setExecutorDrawerStatus(message, tone) {
      this._executorDrawerStatusText = message || "";
      this._executorDrawerStatusTone = tone || "";
      const statusEl = el("ma-executor-drawer-status");
      if (statusEl) {
        statusEl.textContent = this._executorDrawerStatusText;
        if (tone === "error") statusEl.style.color = "var(--danger, #ef4444)";
        else if (tone === "success") statusEl.style.color = "var(--success, #10b981)";
        else if (tone === "warning") statusEl.style.color = "var(--warning, #f59e0b)";
        else statusEl.style.color = "var(--text-dim)";
      }
    },

    async refreshRuntimeExecutorDrawer() {
      const state = this._executorDrawerState;
      if (!state || !state.runtimeId || !state.executorId || typeof this.multiAgentRequest !== "function") return;
      const reqRuntimeID = state.runtimeId;
      const reqExecutorID = state.executorId;
      try {
        const data = await this.multiAgentRequest(
          `runtimes/${encodeURIComponent(reqRuntimeID)}/executors/${encodeURIComponent(reqExecutorID)}`,
          "GET"
        );
        if (!data || !this._executorDrawerState) return;
        if (this._executorDrawerState.runtimeId !== reqRuntimeID || this._executorDrawerState.executorId !== reqExecutorID) {
          return;
        }
        const runtime = (this.multiAgentRuntimes || []).find(r => r.id === reqRuntimeID);
        if (runtime) {
          runtime.online = data.online;
          if (data.remote_config_policy) runtime.remote_config_policy = data.remote_config_policy;
          runtime.config_update_request = data.config_update_request || null;
          runtime.config_update_result = data.config_update_result || null;
          if (data.executor && Array.isArray(runtime.agents)) {
            const idx = runtime.agents.findIndex(a => a.id === data.executor.id);
            if (idx >= 0) runtime.agents[idx] = data.executor;
            else runtime.agents.push(data.executor);
          }
          if (data.last_test_result) {
            if (!runtime.executor_test_results) runtime.executor_test_results = {};
            runtime.executor_test_results[reqExecutorID] = data.last_test_result;
          }
        }
        if (typeof data.supports_executor_test === "boolean") {
          state.supportsExecutorTest = data.supports_executor_test;
        } else if (runtime) {
          state.supportsExecutorTest = this._runtimeSupportsExecutorTest(runtime);
        }
        if (data.last_test_result) {
          state.lastTestResult = data.last_test_result;
        } else if (data.last_test_result === null) {
          state.lastTestResult = null;
        }
        if (data.active_test && this._isExecutorTestRunning(data.active_test)) {
          state.activeTest = data.active_test;
          if (!this._executorTestPollTimer && data.active_test.request_id) {
            this.pollRuntimeExecutorTest(reqRuntimeID, reqExecutorID, data.active_test.request_id, 0);
          }
        } else {
          state.activeTest = null;
        }
        if (data.config_update_request && data.config_update_request.executor_id === reqExecutorID) {
          this._setExecutorDrawerStatus(`⏳ 配置变更待节点同步 (${data.config_update_request.request_id})...`, "warning");
        } else if (data.config_update_result && data.config_update_result.executor_id === reqExecutorID && data.config_update_result.status === "failed") {
          this._setExecutorDrawerStatus(`❌ 最近一次配置更新失败: ${data.config_update_result.message || "未知错误"}`, "error");
        } else if (data.config_update_result && data.config_update_result.executor_id === reqExecutorID && data.config_update_result.status === "applied") {
          const statusEl = el("ma-executor-drawer-status");
          const currText = statusEl ? String(statusEl.textContent || "") : "";
          if (currText.includes("⏳") || currText.includes("超时")) {
            this._setExecutorDrawerStatus(`✅ 配置已热更新并写入客户端 (${data.config_update_result.message || "applied"})`, "success");
          }
        }
        if (!state.editing) {
          this.renderRuntimeExecutorDrawer();
        }
      } catch (_) {
        // Keep cached view intact when background refresh fails.
      }
    },

    _buildExecutorEditDraft(agent, policy) {
      const cfg = agent.config || {};
      const envEntries = Array.isArray(cfg.env) ? cfg.env : [];
      return {
        name: agent.name || agent.id || "",
        disable_live_trace: Boolean(cfg.disable_live_trace),
        forward_only: Boolean(cfg.forward_only),
        model: cfg.model?.model || "",
        base_url: cfg.model?.base_url || "",
        max_tokens: cfg.model?.max_tokens ? String(cfg.model.max_tokens) : "",
        api_key_env: cfg.api_key_env || "",
        new_api_key: "",
        clear_api_key: false,
        command: cfg.command || "",
        preset: cfg.preset || "",
        protocol: cfg.protocol || "",
        sandbox_mode: cfg.sandbox_mode || "",
        input_mode: cfg.input_mode || "",
        output_format: cfg.output_format || "",
        result_field: cfg.result_field || "",
        delta_field: cfg.delta_field || "",
        usage_input_field: cfg.usage_input_field || "",
        usage_output_field: cfg.usage_output_field || "",
        usage_cache_read_field: cfg.usage_cache_read_field || "",
        cost_field: cfg.cost_field || "",
        trace_format: cfg.trace_format || "",
        trace_type_field: cfg.trace_type_field || "",
        trace_tool_field: cfg.trace_tool_field || "",
        trace_text_field: cfg.trace_text_field || "",
        session_mode: cfg.session_mode || "",
        session_id_field: cfg.session_id_field || "",
        mcp_mode: cfg.mcp_mode || "",
        argsText: Array.isArray(cfg.args) ? cfg.args.join("\n") : "",
        resumeArgsText: Array.isArray(cfg.resume_args) ? cfg.resume_args.join("\n") : "",
        statelessArgsText: Array.isArray(cfg.stateless_args) ? cfg.stateless_args.join("\n") : "",
        modelArgsText: Array.isArray(cfg.model_args) ? cfg.model_args.join("\n") : "",
        mcpArgsText: Array.isArray(cfg.mcp_args) ? cfg.mcp_args.join("\n") : "",
        systemArgsText: Array.isArray(cfg.system_args) ? cfg.system_args.join("\n") : "",
        liveTraceArgsText: Array.isArray(cfg.live_trace_args) ? cfg.live_trace_args.join("\n") : "",
        quietArgsText: Array.isArray(cfg.quiet_args) ? cfg.quiet_args.join("\n") : "",
        cleanupArgsText: Array.isArray(cfg.cleanup_args) ? cfg.cleanup_args.join("\n") : "",
        cleanupIgnorePatternsText: Array.isArray(cfg.cleanup_ignore_patterns) ? cfg.cleanup_ignore_patterns.join("\n") : "",
        versionArgsText: Array.isArray(cfg.version_args) ? cfg.version_args.join("\n") : "",
        min_version: cfg.min_version || "",
        healthArgsText: Array.isArray(cfg.health_args) ? cfg.health_args.join("\n") : "",
        skillDirsText: Array.isArray(cfg.skill_dirs) ? cfg.skill_dirs.join("\n") : "",
        fatalPatternsText: Array.isArray(cfg.fatal_error_patterns) ? cfg.fatal_error_patterns.join("\n") : "",
        contextExceededPatternsText: Array.isArray(cfg.context_exceeded_patterns) ? cfg.context_exceeded_patterns.join("\n") : "",
        policy: policy || cfg.remote_config_policy || "safe_only",
        envRows: envEntries.map(entry => ({
          key: entry.key,
          value: entry.redacted ? "" : (entry.value || ""),
          redacted: Boolean(entry.redacted),
          mode: entry.redacted ? "keep" : "set",
          isNew: false
        }))
      };
    },

    buildRuntimeExecutorPatch(agent, draft, policy) {
      const cfg = agent?.config || {};
      const patch = {};
      const diffLines = [];
      const effectivePolicy = String(policy || cfg.remote_config_policy || "safe_only").toLowerCase();

      const nextName = String(draft.name || "").trim();
      if (nextName && nextName !== (agent.name || agent.id)) {
        patch.name = nextName;
        diffLines.push(`名称: "${agent.name || agent.id}" -> "${nextName}"`);
      }

      if (Boolean(draft.disable_live_trace) !== Boolean(cfg.disable_live_trace)) {
        patch.disable_live_trace = Boolean(draft.disable_live_trace);
        diffLines.push(`实时过程追踪: ${cfg.disable_live_trace ? "关闭" : "开启"} -> ${draft.disable_live_trace ? "关闭" : "开启"}`);
      }

      if (agent.kind === "api" && Boolean(draft.forward_only) !== Boolean(cfg.forward_only)) {
        patch.forward_only = Boolean(draft.forward_only);
        diffLines.push(`仅模型透传: ${Boolean(cfg.forward_only)} -> ${Boolean(draft.forward_only)}`);
      }

      const nextModel = String(draft.model || "").trim();
      if (nextModel !== (cfg.model?.model || "")) {
        patch.model = nextModel;
        diffLines.push(`Model: "${cfg.model?.model || "未设置"}" -> "${nextModel || "清空"}"`);
      }

      const nextBaseURL = String(draft.base_url || "").trim();
      if (nextBaseURL !== (cfg.model?.base_url || "")) {
        patch.base_url = nextBaseURL;
        diffLines.push(`Base URL: "${cfg.model?.base_url || "未设置"}" -> "${nextBaseURL || "清空"}"`);
      }

      const origMaxTokens = cfg.model?.max_tokens ? String(cfg.model.max_tokens) : "";
      const nextMaxTokensStr = String(draft.max_tokens || "").trim();
      if (nextMaxTokensStr !== origMaxTokens) {
        const parsed = nextMaxTokensStr === "" ? 0 : parseInt(nextMaxTokensStr, 10);
        if (Number.isNaN(parsed) || parsed < 0) {
          throw new Error("Max Tokens 必须为非负整数");
        }
        patch.max_tokens = parsed;
        diffLines.push(`Max Tokens: ${origMaxTokens || "默认"} -> ${parsed || "默认"}`);
      }

      const nextApiKeyEnv = String(draft.api_key_env || "").trim();
      if (nextApiKeyEnv !== (cfg.api_key_env || "")) {
        patch.api_key_env = nextApiKeyEnv;
        diffLines.push(`API Key Env: "${cfg.api_key_env || "无"}" -> "${nextApiKeyEnv || "清空"}"`);
      }

      if (draft.clear_api_key) {
        patch.clear_api_key = true;
        diffLines.push("内联 API Key: 清除已配置密钥");
      } else if (String(draft.new_api_key || "").trim() !== "") {
        patch.api_key = String(draft.new_api_key).trim();
        diffLines.push("内联 API Key: 更新为新密钥 (••••••)");
      }

      if (agent.kind !== "api") {
        const nextCmd = String(draft.command || "").trim();
        if (effectivePolicy === "full" && nextCmd !== (cfg.command || "")) {
          patch.command = nextCmd;
          diffLines.push(`command: "${cfg.command || ""}" -> "${nextCmd}"`);
        }
        const nextInputMode = String(draft.input_mode || "").trim();
        if (nextInputMode !== (cfg.input_mode || "")) {
          patch.input_mode = nextInputMode;
          diffLines.push(`input_mode: "${cfg.input_mode || "默认"}" -> "${nextInputMode || "默认"}"`);
        }
      }

      if (agent.kind === "command") {
        const parseLines = raw => String(raw || "").split(/\r?\n/).map(s => s.trim()).filter(Boolean);
        const checkStr = (field, label) => {
          const next = String(draft[field] || "").trim();
          const orig = String(cfg[field] || "");
          if (next !== orig) {
            patch[field] = next;
            diffLines.push(`${label}: "${orig || "默认"}" -> "${next || "默认"}"`);
          }
        };
        checkStr("preset", "预设 (preset)");
        checkStr("protocol", "通信协议 (protocol)");
        checkStr("sandbox_mode", "沙箱隔离模式 (sandbox_mode)");
        checkStr("output_format", "输出格式 (output_format)");
        checkStr("result_field", "结果字段路径 (result_field)");
        checkStr("delta_field", "流式增量字段路径 (delta_field)");
        checkStr("usage_input_field", "输入 Token 字段 (usage_input_field)");
        checkStr("usage_output_field", "输出 Token 字段 (usage_output_field)");
        checkStr("usage_cache_read_field", "缓存 Token 字段 (usage_cache_read_field)");
        checkStr("cost_field", "成本字段 (cost_field)");
        checkStr("trace_format", "实时追踪格式 (trace_format)");
        checkStr("trace_type_field", "Trace 类型字段 (trace_type_field)");
        checkStr("trace_tool_field", "Trace 工具字段 (trace_tool_field)");
        checkStr("trace_text_field", "Trace 文本字段 (trace_text_field)");
        checkStr("session_mode", "会话模式 (session_mode)");
        checkStr("session_id_field", "会话 ID 字段 (session_id_field)");
        checkStr("mcp_mode", "MCP 注入模式 (mcp_mode)");
        checkStr("min_version", "最低版本要求 (min_version)");

        const checkList = (patchKey, draftKey, label) => {
          const orig = Array.isArray(cfg[patchKey]) ? cfg[patchKey] : [];
          const next = parseLines(draft[draftKey]);
          if (JSON.stringify(orig) !== JSON.stringify(next)) {
            patch[patchKey] = next;
            diffLines.push(`${label}: [${orig.join(" ")}] -> [${next.join(" ")}]`);
          }
        };
        checkList("args", "argsText", "args");
        checkList("resume_args", "resumeArgsText", "resume_args");
        checkList("stateless_args", "statelessArgsText", "stateless_args");
        checkList("model_args", "modelArgsText", "model_args");
        checkList("mcp_args", "mcpArgsText", "mcp_args");
        checkList("system_args", "systemArgsText", "system_args");
        checkList("live_trace_args", "liveTraceArgsText", "live_trace_args");
        checkList("quiet_args", "quietArgsText", "quiet_args");
        checkList("cleanup_args", "cleanupArgsText", "cleanup_args");
        checkList("cleanup_ignore_patterns", "cleanupIgnorePatternsText", "cleanup_ignore_patterns");
        checkList("version_args", "versionArgsText", "version_args");
        checkList("health_args", "healthArgsText", "health_args");
        checkList("skill_dirs", "skillDirsText", "skill_dirs");
        checkList("fatal_error_patterns", "fatalPatternsText", "fatal_error_patterns");
        checkList("context_exceeded_patterns", "contextExceededPatternsText", "context_exceeded_patterns");
      }

      const origEnvMap = new Map();
      (Array.isArray(cfg.env) ? cfg.env : []).forEach(e => origEnvMap.set(e.key, e));
      const envSet = {};
      const envDelete = [];
      (draft.envRows || []).forEach(row => {
        const key = String(row.key || "").trim();
        if (!key) return;
        if (row.mode === "delete") {
          if (origEnvMap.has(key)) {
            envDelete.push(key);
            diffLines.push(`ENV 删除: ${key}`);
          }
          return;
        }
        if (row.redacted && row.mode === "keep") {
          return;
        }
        const orig = origEnvMap.get(key);
        const nextVal = String(row.value ?? "");
        if (!orig || orig.redacted || nextVal !== (orig.value || "")) {
          envSet[key] = nextVal;
          const displayVal = /(KEY|TOKEN|SECRET|PASS|PWD|AUTH|CRED|COOKIE|PRIVATE)/i.test(key) ? "••••••" : nextVal;
          diffLines.push(`ENV 设置: ${key}=${displayVal}`);
        }
      });
      if (Object.keys(envSet).length > 0 || envDelete.length > 0) {
        patch.env = {};
        if (Object.keys(envSet).length > 0) patch.env.set = envSet;
        if (envDelete.length > 0) patch.env.delete = envDelete;
      }

      return { patch, diffLines, isEmpty: diffLines.length === 0 };
    },

    async submitRuntimeExecutorEdit() {
      const state = this._executorDrawerState;
      const draft = this._executorEditDraft;
      if (!state || !draft) return;
      const runtime = (this.multiAgentRuntimes || []).find(r => r.id === state.runtimeId);
      const agent = (runtime?.agents || []).find(a => a.id === state.executorId);
      if (!runtime || !agent || !agent.config) return;
      const policy = agent.config.remote_config_policy || runtime.remote_config_policy || "safe_only";

      let built;
      try {
        built = this.buildRuntimeExecutorPatch(agent, draft, policy);
      } catch (err) {
        this._setExecutorDrawerStatus(`校验失败: ${err.message}`, "error");
        return;
      }
      if (built.isEmpty) {
        this._setExecutorDrawerStatus("未检测到任何配置变更。", "warning");
        return;
      }

      const baseConfigHash = agent.config.config_hash || "";
      try {
        const resp = await this.multiAgentRequest(
          `runtimes/${encodeURIComponent(runtime.id)}/executors/${encodeURIComponent(agent.id)}`,
          "PATCH",
          {
            base_config_hash: baseConfigHash,
            patch: built.patch
          }
        );
        state.editing = false;
        state.showDiffPreview = false;
        this._executorEditDraft = null;
        const reqID = resp?.request_id || "";
        this._setExecutorDrawerStatus(`⏳ 已下发修改请求 ${reqID}，正在等待客户端热更新...`, "warning");
        this.renderRuntimeExecutorDrawer();
        if (reqID) {
          this.pollRuntimeExecutorUpdate(runtime.id, agent.id, reqID, 0, baseConfigHash);
        }
      } catch (err) {
        this._setExecutorDrawerStatus(`提交失败: ${err.message}`, "error");
      }
    },

    pollRuntimeExecutorUpdate(runtimeID, executorID, requestID, attempt, baseConfigHash = "") {
      if (this._executorDrawerPollTimer) {
        clearTimeout(this._executorDrawerPollTimer);
        this._executorDrawerPollTimer = null;
      }
      if (!this._executorDrawerState || this._executorDrawerState.runtimeId !== runtimeID) {
        return;
      }
      // 最多轮询 80 次 × 1500ms = 120 秒（2 分钟）
      if (attempt >= 80) {
        this._setExecutorDrawerStatus("⚠️ 等待客户端热更新回执超时（2 分钟），请点击右上角「🔄 刷新」确认最新配置状态。", "warning");
        return;
      }
      this._executorDrawerPollTimer = setTimeout(async () => {
        try {
          const data = await this.multiAgentRequest(
            `runtimes/${encodeURIComponent(runtimeID)}/executors/${encodeURIComponent(executorID)}`,
            "GET"
          );
          if (data?.config_update_result?.request_id === requestID) {
            const res = data.config_update_result;
            if (res.status === "applied") {
              this._setExecutorDrawerStatus(`✅ 配置已热更新并写入客户端 (${res.message || "applied"})`, "success");
              if (typeof this.loadMultiAgentRuntimes === "function") {
                await this.loadMultiAgentRuntimes();
              } else {
                const rt = (this.multiAgentRuntimes || []).find(r => r.id === runtimeID);
                if (rt && data.executor) {
                  const idx = (rt.agents || []).findIndex(a => a.id === data.executor.id);
                  if (idx >= 0) rt.agents[idx] = data.executor;
                }
              }
              this.renderRuntimeExecutorDrawer();
              return;
            }
            this._setExecutorDrawerStatus(`❌ 客户端应用失败: ${res.message || "unknown error"}`, "error");
            this.renderRuntimeExecutorDrawer();
            return;
          }
          // 兜底判定：若待同步请求已清空且配置哈希已变更，说明客户端已生效
          if (!data?.config_update_request && baseConfigHash && data?.executor?.config?.config_hash && data.executor.config.config_hash !== baseConfigHash) {
            this._setExecutorDrawerStatus("✅ 检测到客户端配置已同步更新", "success");
            if (typeof this.loadMultiAgentRuntimes === "function") {
              await this.loadMultiAgentRuntimes();
            } else {
              const rt = (this.multiAgentRuntimes || []).find(r => r.id === runtimeID);
              if (rt && data.executor) {
                const idx = (rt.agents || []).findIndex(a => a.id === data.executor.id);
                if (idx >= 0) rt.agents[idx] = data.executor;
              }
            }
            this.renderRuntimeExecutorDrawer();
            return;
          }
        } catch (_) {
          // Ignore transient poll error and keep polling within budget.
        }
        this.pollRuntimeExecutorUpdate(runtimeID, executorID, requestID, attempt + 1, baseConfigHash);
      }, 1500);
    },

    _makeDrawerKV(label, value) {
      const item = document.createElement("div");
      item.className = "ma-drawer-kv-item";
      const lbl = document.createElement("span");
      lbl.className = "ma-drawer-kv-label";
      lbl.textContent = label;
      const val = document.createElement("span");
      val.className = "ma-drawer-kv-value";
      val.textContent = value === undefined || value === null || value === "" ? "—" : String(value);
      item.append(lbl, val);
      return item;
    },

    renderRuntimeExecutorDrawer() {
      const state = this._executorDrawerState;
      const body = el("ma-executor-drawer-body");
      if (!state || !body) return;
      const runtime = (this.multiAgentRuntimes || []).find(r => r.id === state.runtimeId);
      const agents = Array.isArray(runtime?.agents) ? runtime.agents : [];
      let agent = agents.find(a => a.id === state.executorId) || agents[0] || null;
      if (agent && state.executorId !== agent.id) {
        state.executorId = agent.id;
      }

      const nodeBadge = el("ma-executor-drawer-node-badge");
      if (nodeBadge) {
        nodeBadge.textContent = runtime ? (runtime.name || runtime.id) : state.runtimeId;
      }
      const onlineBadge = el("ma-executor-drawer-online-badge");
      if (onlineBadge) {
        const seen = runtime?.last_seen ? new Date(runtime.last_seen).getTime() : 0;
        const online = typeof runtime?.online === "boolean" ? runtime.online : (seen > 0 && Math.abs(Date.now() - seen) < 90000);
        onlineBadge.textContent = online ? "在线" : "离线";
        onlineBadge.className = online ? "badge badge-success" : "badge badge-secondary";
      }
      const policy = agent?.config?.remote_config_policy || runtime?.remote_config_policy || "safe_only";
      const policyBadge = el("ma-executor-drawer-policy-badge");
      if (policyBadge) {
        policyBadge.textContent = this.formatRemoteConfigPolicyLabel(policy);
      }

      const select = el("ma-executor-drawer-select");
      if (select) {
        select.replaceChildren();
        if (!agents.length) {
          const opt = document.createElement("option");
          opt.value = "";
          opt.textContent = "暂无已注册执行器";
          select.append(opt);
          select.disabled = true;
        } else {
          select.disabled = false;
          agents.forEach(a => {
            const opt = document.createElement("option");
            opt.value = a.id;
            opt.textContent = `${a.name || a.id} (${a.kind})`;
            opt.selected = a.id === state.executorId;
            select.append(opt);
          });
        }
      }

      const actionsEl = el("ma-executor-drawer-actions");
      const seenAt = runtime?.last_seen ? new Date(runtime.last_seen).getTime() : 0;
      const isOnline = typeof runtime?.online === "boolean" ? runtime.online : (seenAt > 0 && Math.abs(Date.now() - seenAt) < 90000);
      const isAdmin = this.currentUser?.role === "admin" || Boolean(this.hasPermission?.("runtime:manage"));
      if (actionsEl) {
        actionsEl.replaceChildren();
        if (runtime && agent) {
          if (!state.editing && typeof this.multiAgentRequest === "function") {
            const refreshBtn = button("🔄 刷新", () => this.refreshRuntimeExecutorDrawer());
            refreshBtn.className = "btn btn-secondary btn-xs";
            actionsEl.append(refreshBtn);
          }
          if (isAdmin) {
            if (!state.editing) {
              const testRunning = this._isExecutorTestRunning(state.activeTest);
              const blockReason = this._getExecutorTestBlockReason(runtime, isOnline, state.supportsExecutorTest);
              const testBtn = button(
                testRunning ? "⏹ 停止测试" : (state.testStarting ? "⏳ 启动中..." : "🧪 测试执行器"),
                () => {
                  if (this._isExecutorTestRunning(state.activeTest)) {
                    this.cancelRuntimeExecutorTest();
                  } else {
                    this.startRuntimeExecutorTest();
                  }
                }
              );
              testBtn.id = "ma-executor-drawer-test-btn";
              testBtn.className = testRunning ? "btn btn-danger btn-xs" : "btn btn-secondary btn-xs";
              if (!testRunning && (blockReason || state.testStarting)) {
                testBtn.disabled = true;
                testBtn.title = blockReason || "正在发起测试...";
              } else if (testRunning && state.testCanceling) {
                testBtn.disabled = true;
                testBtn.title = "正在发送取消指令...";
              } else {
                testBtn.title = testRunning ? "中断当前正在运行的执行器测试" : "向该宿主机执行器发送在线探测测试";
              }
              actionsEl.append(testBtn);

              const editBtn = button("✏️ 编辑配置", () => {
                state.editing = true;
                state.showDiffPreview = false;
                this._executorEditDraft = this._buildExecutorEditDraft(agent, policy);
                this._setExecutorDrawerStatus("", "");
                this.renderRuntimeExecutorDrawer();
              });
              editBtn.id = "ma-executor-drawer-edit-btn";
              editBtn.className = "btn btn-primary btn-xs";
              if (!agent.config) {
                editBtn.disabled = true;
                editBtn.title = "客户端版本暂未上报配置快照";
              } else if (!isOnline) {
                editBtn.disabled = true;
                editBtn.title = "节点当前离线，暂无法下发远程配置修改";
              } else if (String(policy).toLowerCase() === "disabled") {
                editBtn.disabled = true;
                editBtn.title = "节点策略为 disabled，禁止远程修改配置";
              }
              actionsEl.append(editBtn);
            } else {
              const cancelBtn = button("取消编辑", () => {
                state.editing = false;
                state.showDiffPreview = false;
                this._executorEditDraft = null;
                this._setExecutorDrawerStatus("", "");
                this.renderRuntimeExecutorDrawer();
              });
              cancelBtn.className = "btn btn-secondary btn-xs";
              actionsEl.append(cancelBtn);
            }
          }
        }
      }
      this._setExecutorDrawerStatus(this._executorDrawerStatusText, this._executorDrawerStatusTone);

      body.replaceChildren();
      if (!runtime) {
        body.append(text("p", "未找到对应的执行环境节点，请刷新环境列表后重试。"));
        return;
      }
      if (!agent) {
        body.append(text("p", "该执行环境尚未上报任何执行器能力。"));
        return;
      }

      if (state.editing && this._executorEditDraft) {
        this._renderRuntimeExecutorEditForm(body, runtime, agent, policy);
        return;
      }

      this._renderRuntimeExecutorTestPanel(body, runtime, agent, policy, isOnline, isAdmin);

      const cfg = agent.config;
      if (!cfg) {
        const warn = document.createElement("div");
        warn.className = "ma-drawer-section";
        warn.textContent = "当前客户端版本尚未上报详细配置快照（agent.config）。请升级 agent-cli 后查看完整参数、环境变量与在线修改。";
        body.append(warn);
      }

      const basicSec = document.createElement("div");
      basicSec.className = "ma-drawer-section";
      const basicTitle = document.createElement("h4");
      basicTitle.className = "ma-drawer-section-title";
      basicTitle.textContent = "基础信息与运行策略";
      const basicGrid = document.createElement("div");
      basicGrid.className = "ma-drawer-kv-grid";
      basicGrid.append(
        this._makeDrawerKV("执行器 ID", agent.id),
        this._makeDrawerKV("显示名称", agent.name || agent.id),
        this._makeDrawerKV("执行器类型 (kind)", agent.kind),
        this._makeDrawerKV("当前状态", agent.available ? "可执行" : "不可用"),
        this._makeDrawerKV("实时过程追踪", cfg ? (cfg.disable_live_trace ? "已关闭（仅展示结果）" : "已开启（流式 + 遥测）") : "未知"),
        this._makeDrawerKV("仅模型透传 (forward_only)", cfg ? (cfg.forward_only ? "是" : "否") : "未知"),
        this._makeDrawerKV("客户端版本号", agent.version || "—"),
        this._makeDrawerKV("配置指纹 (config_hash)", cfg?.config_hash || "—")
      );
      basicSec.append(basicTitle, basicGrid);
      body.append(basicSec);

      if (agent.health_error) {
        const healthWarn = document.createElement("div");
        healthWarn.id = "ma-exec-view-health-error";
        healthWarn.className = "ma-drawer-section";
        healthWarn.style.cssText = "border-color: var(--danger, #ef4444); color: var(--danger, #ef4444); font-size: 12px;";
        healthWarn.textContent = `⚠ 健康/版本探针异常: ${agent.health_error}`;
        body.append(healthWarn);
      }

      if (cfg?.command_preview) {
        const previewSec = document.createElement("div");
        previewSec.className = "ma-drawer-section";
        const previewTitle = document.createElement("h4");
        previewTitle.className = "ma-drawer-section-title";
        previewTitle.textContent = "调用命令预览";
        const code = document.createElement("pre");
        code.className = "ma-drawer-code";
        code.textContent = cfg.command_preview;
        previewSec.append(previewTitle, code);
        body.append(previewSec);
      }

      const modelSec = document.createElement("div");
      modelSec.className = "ma-drawer-section";
      const modelTitle = document.createElement("h4");
      modelTitle.className = "ma-drawer-section-title";
      modelTitle.textContent = "模型与凭证绑定";
      const modelGrid = document.createElement("div");
      modelGrid.className = "ma-drawer-kv-grid";
      modelGrid.append(
        this._makeDrawerKV("Model", cfg?.model?.model),
        this._makeDrawerKV("Provider", cfg?.model?.provider),
        this._makeDrawerKV("Base URL", cfg?.model?.base_url),
        this._makeDrawerKV("Max Tokens", cfg?.model?.max_tokens ? String(cfg.model.max_tokens) : "默认"),
        this._makeDrawerKV("API Key 环境变量 (api_key_env)", cfg?.api_key_env),
        this._makeDrawerKV("内联 API Key 状态", cfg?.model?.has_api_key ? "已配置 (•••••• 已脱敏)" : "未配置")
      );
      modelSec.append(modelTitle, modelGrid);
      body.append(modelSec);

      if (agent.kind !== "api") {
        const procSec = document.createElement("div");
        procSec.className = "ma-drawer-section";
        const procTitle = document.createElement("h4");
        procTitle.className = "ma-drawer-section-title";
        procTitle.textContent = "进程与参数配置";
        const procGrid = document.createElement("div");
        procGrid.className = "ma-drawer-kv-grid";
        procGrid.append(
          this._makeDrawerKV("可执行命令 (command)", cfg?.command || agent.kind),
          this._makeDrawerKV("输入模式 (input_mode)", cfg?.input_mode || "默认协议")
        );
        if (agent.kind === "command") {
          procGrid.append(
            this._makeDrawerKV("适配器预设 (preset)", cfg?.preset || "无 (自定义)"),
            this._makeDrawerKV("通信协议 (protocol)", cfg?.protocol || "oneshot"),
            this._makeDrawerKV("沙箱隔离模式 (sandbox_mode)", cfg?.sandbox_mode || "none"),
            this._makeDrawerKV("输出解析格式 (output_format)", cfg?.output_format || "auto"),
            this._makeDrawerKV("结果字段路径 (result_field)", cfg?.result_field || "—"),
            this._makeDrawerKV("流式增量字段 (delta_field)", cfg?.delta_field || "—"),
            this._makeDrawerKV("输入 Token 字段 (usage_input_field)", cfg?.usage_input_field || "—"),
            this._makeDrawerKV("输出 Token 字段 (usage_output_field)", cfg?.usage_output_field || "—"),
            this._makeDrawerKV("缓存 Token 字段 (usage_cache_read_field)", cfg?.usage_cache_read_field || "—"),
            this._makeDrawerKV("成本字段 (cost_field)", cfg?.cost_field || "—"),
            this._makeDrawerKV("实时追踪格式 (trace_format)", cfg?.trace_format || "auto"),
            this._makeDrawerKV("Trace 类型字段 (trace_type_field)", cfg?.trace_type_field || "—"),
            this._makeDrawerKV("Trace 工具字段 (trace_tool_field)", cfg?.trace_tool_field || "—"),
            this._makeDrawerKV("Trace 文本字段 (trace_text_field)", cfg?.trace_text_field || "—"),
            this._makeDrawerKV("会话模式 (session_mode)", cfg?.session_mode || "auto"),
            this._makeDrawerKV("会话 ID 字段 (session_id_field)", cfg?.session_id_field || "—"),
            this._makeDrawerKV("MCP 注入模式 (mcp_mode)", cfg?.mcp_mode || "自动 / 预设"),
            this._makeDrawerKV("最低版本要求 (min_version)", cfg?.min_version || "—")
          );
        }
        procSec.append(procTitle, procGrid);

        const appendArgList = (labelText, arr) => {
          const wrap = document.createElement("div");
          const lbl = document.createElement("div");
          lbl.className = "ma-drawer-kv-label";
          lbl.textContent = labelText;
          wrap.append(lbl);
          if (Array.isArray(arr) && arr.length > 0) {
            const list = document.createElement("div");
            list.className = "ma-drawer-tag-list";
            arr.forEach(item => {
              const pill = document.createElement("span");
              pill.className = "ma-drawer-arg-pill";
              pill.textContent = item;
              list.append(pill);
            });
            wrap.append(list);
          } else {
            const none = document.createElement("span");
            none.style.cssText = "font-size: 11.5px; color: var(--text-dim);";
            none.textContent = "未配置";
            wrap.append(none);
          }
          procSec.append(wrap);
        };
        appendArgList("启动参数 (args)", cfg?.args);
        appendArgList("会话恢复参数 (resume_args)", cfg?.resume_args);
        if (agent.kind === "command") {
          appendArgList("无状态运行参数 (stateless_args)", cfg?.stateless_args);
          appendArgList("模型条件参数 (model_args)", cfg?.model_args);
          appendArgList("MCP 条件参数 (mcp_args)", cfg?.mcp_args);
          appendArgList("System 条件参数 (system_args)", cfg?.system_args);
          appendArgList("实时追踪参数 (live_trace_args)", cfg?.live_trace_args);
          appendArgList("静默输出参数 (quiet_args)", cfg?.quiet_args);
          appendArgList("会话清理参数 (cleanup_args)", cfg?.cleanup_args);
          appendArgList("清理忽略关键字 (cleanup_ignore_patterns)", cfg?.cleanup_ignore_patterns);
          appendArgList("版本探测参数 (version_args)", cfg?.version_args);
          appendArgList("健康探针参数 (health_args)", cfg?.health_args);
          appendArgList("技能发现目录 (skill_dirs)", cfg?.skill_dirs);
          appendArgList("Stdout/Stderr 熔断关键字 (fatal_error_patterns)", cfg?.fatal_error_patterns);
          appendArgList("上下文超限关键字 (context_exceeded_patterns)", cfg?.context_exceeded_patterns);
        }
        body.append(procSec);
      }

      const envSec = document.createElement("div");
      envSec.className = "ma-drawer-section";
      const envTitle = document.createElement("h4");
      envTitle.className = "ma-drawer-section-title";
      envTitle.textContent = "环境变量 (Env)";
      envSec.append(envTitle);
      const envEntries = Array.isArray(cfg?.env) ? cfg.env : [];
      if (!envEntries.length) {
        const emptyEnv = document.createElement("span");
        emptyEnv.style.cssText = "font-size: 11.5px; color: var(--text-dim);";
        emptyEnv.textContent = "未配置额外环境变量";
        envSec.append(emptyEnv);
      } else {
        const table = document.createElement("table");
        table.style.cssText = "width: 100%; font-size: 11.5px; border-collapse: collapse;";
        envEntries.forEach(entry => {
          const tr = document.createElement("tr");
          const tdKey = text("td", entry.key);
          tdKey.style.cssText = "padding: 4px 6px; border-bottom: 1px solid var(--border-color); font-family: monospace; width: 42%;";
          const tdVal = text("td", entry.redacted ? "•••••• (已脱敏)" : (entry.value || ""));
          tdVal.style.cssText = "padding: 4px 6px; border-bottom: 1px solid var(--border-color); font-family: monospace; color: " + (entry.redacted ? "var(--warning, #f59e0b)" : "var(--text-primary)") + ";";
          tr.append(tdKey, tdVal);
          table.append(tr);
        });
        envSec.append(table);
      }
      body.append(envSec);
    },

    _getExecutorTestBlockReason(runtime, isOnline, supportsExecutorTest) {
      if (!runtime) return "未找到目标执行环境";
      if (!runtime.approved) return "该执行环境尚未批准或已停用，无法发起在线测试";
      if (!isOnline) return "节点当前离线，无法发起在线测试";
      if (supportsExecutorTest === false) return "当前客户端版本暂不支持远程执行器测试 (executor_test_v1)，请先升级 agent-cli";
      return "";
    },

    _getExecutorTestPresets() {
      return [
        { label: "默认探针", prompt: "" },
        { label: "中文简答", prompt: "请用一句话回复：你已收到 dist-log-analyzer 的连通性测试。" },
        { label: "JSON 校验", prompt: "仅返回 JSON 对象 {\"ok\": true, \"echo\": \"ready\"}，不要包含其他文本。" }
      ];
    },

    async _copyExecutorTestOutput(content) {
      const val = String(content || "");
      if (!val) return;
      try {
        const nav = typeof navigator !== "undefined" ? navigator : null;
        if (nav && nav.clipboard && nav.clipboard.writeText) {
          await nav.clipboard.writeText(val);
        }
        if (typeof this.showNotification === "function") {
          this.showNotification("测试输出已复制到剪贴板", "success");
        }
      } catch (_) {
        if (typeof this.showNotification === "function") {
          this.showNotification("复制失败，请手动选中复制", "warning");
        }
      }
    },

    _renderRuntimeExecutorTestPanel(body, runtime, agent, policy, isOnline, isAdmin) {
      const state = this._executorDrawerState;
      if (!state) return;

      const currentRes = state.activeTest || state.lastTestResult || null;
      const isRunning = this._isExecutorTestRunning(state.activeTest);
      const status = currentRes?.status || "idle";

      const panel = document.createElement("div");
      panel.id = "ma-exec-test-panel";
      let panelStateCls = "";
      if (isRunning) panelStateCls = " is-running";
      else if (status === "passed") panelStateCls = " is-passed";
      else if (status === "failed" || status === "timeout") panelStateCls = " is-failed";
      panel.className = "ma-exec-test-panel" + panelStateCls;

      // Header row: title + status pill + actions
      const header = document.createElement("div");
      header.className = "ma-exec-test-header";

      const titleGroup = document.createElement("div");
      titleGroup.className = "ma-exec-test-title-group";
      const title = document.createElement("h4");
      title.className = "ma-exec-test-title";
      title.textContent = "在线连通性测试";
      titleGroup.append(title);

      const pill = document.createElement("span");
      pill.id = "ma-exec-test-status-pill";
      if (status === "queued") {
        pill.className = "ma-exec-test-status-pill is-running";
        const pulse = document.createElement("span");
        pulse.className = "ma-exec-test-pulse";
        pill.append(pulse, "等待节点认领...");
      } else if (status === "running") {
        pill.className = "ma-exec-test-status-pill is-running";
        const pulse = document.createElement("span");
        pulse.className = "ma-exec-test-pulse";
        const dur = currentRes?.duration_ms ? ` · ${this._formatExecutorTestDuration(currentRes.duration_ms)}` : "";
        pill.append(pulse, `探测中${dur}`);
      } else if (status === "passed") {
        pill.className = "ma-exec-test-status-pill is-passed";
        pill.textContent = `✅ 通过${currentRes?.duration_ms ? ` · ${this._formatExecutorTestDuration(currentRes.duration_ms)}` : ""}`;
      } else if (status === "failed") {
        pill.className = "ma-exec-test-status-pill is-failed";
        pill.textContent = `❌ 失败${currentRes?.duration_ms ? ` · ${this._formatExecutorTestDuration(currentRes.duration_ms)}` : ""}`;
      } else if (status === "timeout") {
        pill.className = "ma-exec-test-status-pill is-timeout";
        pill.textContent = `⏱ 超时${currentRes?.duration_ms ? ` · ${this._formatExecutorTestDuration(currentRes.duration_ms)}` : ""}`;
      } else if (status === "canceled") {
        pill.className = "ma-exec-test-status-pill";
        pill.textContent = "⏹ 已取消";
      } else {
        pill.className = "ma-exec-test-status-pill";
        pill.textContent = "未测试";
      }
      titleGroup.append(pill);

      const controls = document.createElement("div");
      controls.className = "ma-exec-test-controls";
      const blockReason = this._getExecutorTestBlockReason(runtime, isOnline, state.supportsExecutorTest);

      if (isAdmin) {
        if (isRunning) {
          const stopBtn = button(state.testCanceling ? "取消中..." : "⏹ 停止测试", () => this.cancelRuntimeExecutorTest());
          stopBtn.id = "ma-exec-test-stop-btn";
          stopBtn.className = "btn btn-danger btn-xs";
          stopBtn.disabled = Boolean(state.testCanceling);
          controls.append(stopBtn);
        } else {
          const startLabel = currentRes ? "↻ 重新测试" : "▶ 开始测试";
          const startBtn = button(state.testStarting ? "发起中..." : startLabel, () => this.startRuntimeExecutorTest());
          startBtn.id = "ma-exec-test-start-btn";
          startBtn.className = "btn btn-primary btn-xs";
          if (blockReason || state.testStarting) {
            startBtn.disabled = true;
            startBtn.title = blockReason || "正在发起测试...";
          }
          controls.append(startBtn);
        }

        const advBtn = button(state.testAdvancedOpen ? "收起选项" : "⚙ 高级选项", () => {
          state.testAdvancedOpen = !state.testAdvancedOpen;
          this.renderRuntimeExecutorDrawer();
        });
        advBtn.id = "ma-exec-test-adv-toggle";
        advBtn.className = "btn btn-secondary btn-xs";
        controls.append(advBtn);
      } else {
        const roHint = document.createElement("span");
        roHint.style.cssText = "font-size: 11px; color: var(--text-dim);";
        roHint.textContent = "仅管理员可发起在线测试";
        controls.append(roHint);
      }

      header.append(titleGroup, controls);
      panel.append(header);

      // Soft hint for forward_only API executor
      if (agent.kind === "api" && agent.config?.forward_only) {
        const fwdNote = document.createElement("div");
        fwdNote.className = "ma-exec-test-notice";
        fwdNote.textContent = "当前为仅透传模式 (forward_only=true)，点击测试将验证本地代理通道就绪状态；如需测试具体上游模型连通性，请前往「AI 设置」发起测试连接。";
        panel.append(fwdNote);
      } else if (isAdmin && blockReason) {
        const blockNote = document.createElement("div");
        blockNote.style.cssText = "font-size: 11.5px; color: var(--warning, #f59e0b);";
        blockNote.textContent = `⚠ ${blockReason}`;
        panel.append(blockNote);
      }

      // Collapsible advanced options
      if (isAdmin && state.testAdvancedOpen) {
        const advBox = document.createElement("div");
        advBox.id = "ma-exec-test-advanced-box";
        advBox.className = "ma-exec-test-advanced";

        const presetRow = document.createElement("div");
        presetRow.className = "ma-exec-test-presets";
        const presetLbl = document.createElement("span");
        presetLbl.style.cssText = "font-size: 11px; color: var(--text-dim);";
        presetLbl.textContent = "快捷探针:";
        presetRow.append(presetLbl);
        this._getExecutorTestPresets().forEach(preset => {
          const pBtn = button(preset.label, () => {
            state.testPrompt = preset.prompt;
            this.renderRuntimeExecutorDrawer();
          });
          pBtn.className = "ma-exec-test-preset-chip";
          presetRow.append(pBtn);
        });
        advBox.append(presetRow);

        const promptWrap = document.createElement("div");
        promptWrap.className = "ma-drawer-field-row";
        const promptLbl = document.createElement("label");
        promptLbl.className = "ma-drawer-kv-label";
        promptLbl.textContent = "自定义探测提示词 (留空使用默认探针)";
        const promptInput = document.createElement("textarea");
        promptInput.id = "ma-exec-test-prompt";
        promptInput.className = "form-control";
        promptInput.rows = 2;
        promptInput.placeholder = "例如：请回复 ready 并返回当前可用状态";
        promptInput.value = state.testPrompt || "";
        promptInput.style.cssText = "font-size: 12px; resize: vertical;";
        promptInput.oninput = () => { state.testPrompt = promptInput.value; };
        promptWrap.append(promptLbl, promptInput);
        advBox.append(promptWrap);

        const timeoutWrap = document.createElement("div");
        timeoutWrap.style.cssText = "display: flex; align-items: center; gap: 8px;";
        const timeoutLbl = document.createElement("label");
        timeoutLbl.className = "ma-drawer-kv-label";
        timeoutLbl.textContent = "超时上限:";
        const timeoutSel = document.createElement("select");
        timeoutSel.id = "ma-exec-test-timeout";
        timeoutSel.className = "form-control";
        timeoutSel.style.cssText = "font-size: 12px; padding: 3px 8px; width: auto;";
        [30, 60, 120, 180].forEach(sec => {
          const opt = document.createElement("option");
          opt.value = String(sec);
          opt.textContent = `${sec} 秒`;
          opt.selected = Number(state.testTimeoutSec || 60) === sec;
          timeoutSel.append(opt);
        });
        timeoutSel.onchange = () => { state.testTimeoutSec = Number(timeoutSel.value) || 60; };
        timeoutWrap.append(timeoutLbl, timeoutSel);
        advBox.append(timeoutWrap);

        panel.append(advBox);
      }

      // Live / Final Output display
      if (currentRes) {
        const hasDistinctRaw = Boolean(
          !isRunning &&
          currentRes.response &&
          currentRes.live_output &&
          currentRes.live_output.trim() !== currentRes.response.trim()
        );
        const primaryOutput = isRunning
          ? (currentRes.live_output || "正在等待宿主机执行器输出...")
          : (state.testShowRawOutput && currentRes.live_output
            ? currentRes.live_output
            : (currentRes.response || currentRes.live_output || ""));

        if (primaryOutput) {
          const termWrap = document.createElement("div");
          termWrap.className = "ma-exec-test-terminal-wrap";

          const termBar = document.createElement("div");
          termBar.className = "ma-exec-test-terminal-bar";
          const barTitle = document.createElement("span");
          barTitle.textContent = isRunning
            ? "实时流式输出"
            : (state.testShowRawOutput ? "完整原始输出" : "执行器响应");
          const barActions = document.createElement("div");
          barActions.style.cssText = "display: flex; align-items: center; gap: 6px;";
          if (hasDistinctRaw) {
            const rawBtn = button(state.testShowRawOutput ? "查看摘要响应" : "查看原始输出", () => {
              state.testShowRawOutput = !state.testShowRawOutput;
              this.renderRuntimeExecutorDrawer();
            });
            rawBtn.className = "btn btn-secondary btn-xs";
            barActions.append(rawBtn);
          }
          const copyBtn = button("📋 复制", () => this._copyExecutorTestOutput(primaryOutput));
          copyBtn.className = "btn btn-secondary btn-xs";
          barActions.append(copyBtn);
          termBar.append(barTitle, barActions);

          const pre = document.createElement("pre");
          pre.id = "ma-exec-test-output";
          pre.className = "ma-exec-test-terminal";
          pre.textContent = primaryOutput;
          termWrap.append(termBar, pre);
          panel.append(termWrap);
        }

        if ((status === "failed" || status === "timeout" || status === "canceled") && currentRes.error) {
          const errBox = document.createElement("div");
          errBox.id = "ma-exec-test-error";
          errBox.className = "ma-exec-test-error-box";
          const errText = document.createElement("div");
          errText.textContent = currentRes.error;
          errBox.append(errText);
          if (isAdmin && agent.config && isOnline && String(policy).toLowerCase() !== "disabled" && (status === "failed" || status === "timeout")) {
            const fixRow = document.createElement("div");
            fixRow.style.cssText = "display: flex; justify-content: flex-end;";
            const fixBtn = button("✏️ 修改此执行器配置", () => {
              state.editing = true;
              state.showDiffPreview = false;
              this._executorEditDraft = this._buildExecutorEditDraft(agent, policy);
              this._setExecutorDrawerStatus("", "");
              this.renderRuntimeExecutorDrawer();
            });
            fixBtn.id = "ma-exec-test-fix-btn";
            fixBtn.className = "btn btn-secondary btn-xs";
            fixRow.append(fixBtn);
            errBox.append(fixRow);
          }
          panel.append(errBox);
        }

        if (Array.isArray(currentRes.hints) && currentRes.hints.length > 0 && status !== "passed") {
          const hintsBox = document.createElement("div");
          hintsBox.id = "ma-exec-test-hints";
          hintsBox.className = "ma-exec-test-hints";
          const hintsTitle = document.createElement("strong");
          hintsTitle.textContent = "💡 排查建议";
          hintsBox.append(hintsTitle);
          currentRes.hints.forEach(h => {
            const item = document.createElement("div");
            item.textContent = "• " + h;
            hintsBox.append(item);
          });
          panel.append(hintsBox);
        }

        const metaRow = document.createElement("div");
        metaRow.className = "ma-exec-test-meta-row";
        const metaParts = [];
        if (currentRes.duration_ms > 0) metaParts.push(`耗时: ${this._formatExecutorTestDuration(currentRes.duration_ms)}`);
        if (currentRes.executable || currentRes.kind) metaParts.push(`执行体: ${currentRes.executable || currentRes.kind}`);
        if (currentRes.requested_by) metaParts.push(`触发人: ${currentRes.requested_by}`);
        const doneAt = currentRes.completed_at || currentRes.started_at || currentRes.created_at;
        if (doneAt) {
          const d = new Date(doneAt);
          if (!Number.isNaN(d.getTime())) {
            metaParts.push(`时间: ${d.toLocaleTimeString()}`);
          }
        }
        metaRow.textContent = metaParts.join(" · ");
        if (metaParts.length > 0) panel.append(metaRow);
      }

      body.append(panel);
    },

    async startRuntimeExecutorTest() {
      const state = this._executorDrawerState;
      if (!state || !state.runtimeId || !state.executorId || typeof this.multiAgentRequest !== "function") return;
      if (state.testStarting || this._isExecutorTestRunning(state.activeTest)) return;
      const runtimeID = state.runtimeId;
      const executorID = state.executorId;

      state.testStarting = true;
      state.testShowRawOutput = false;
      this.renderRuntimeExecutorDrawer();
      try {
        const resp = await this.multiAgentRequest(
          `runtimes/${encodeURIComponent(runtimeID)}/executors/${encodeURIComponent(executorID)}/test`,
          "POST",
          {
            prompt: String(state.testPrompt || "").trim(),
            timeout_sec: Number(state.testTimeoutSec || 60)
          }
        );
        if (!this._executorDrawerState || this._executorDrawerState.runtimeId !== runtimeID || this._executorDrawerState.executorId !== executorID) {
          return;
        }
        const testObj = resp?.test || {
          request_id: resp?.request_id || "",
          executor_id: executorID,
          status: resp?.status || "queued"
        };
        state.activeTest = testObj;
        state.lastTestResult = testObj;
        state.testStarting = false;
        this._setExecutorDrawerStatus(`⏳ 已向宿主机下发测试请求 (${testObj.request_id || ""})...`, "warning");
        this.renderRuntimeExecutorDrawer();
        if (testObj.request_id) {
          this.pollRuntimeExecutorTest(runtimeID, executorID, testObj.request_id, 0);
        }
      } catch (err) {
        if (!this._executorDrawerState || this._executorDrawerState.runtimeId !== runtimeID || this._executorDrawerState.executorId !== executorID) {
          return;
        }
        state.testStarting = false;
        this._setExecutorDrawerStatus(`发起执行器测试失败: ${err.message || err}`, "error");
        this.renderRuntimeExecutorDrawer();
      }
    },

    pollRuntimeExecutorTest(runtimeID, executorID, requestID, attempt = 0) {
      this._clearExecutorTestPollTimer();
      if (!this._executorDrawerState || this._executorDrawerState.runtimeId !== runtimeID || this._executorDrawerState.executorId !== executorID) {
        return;
      }
      // 最多轮询 400 次 × 500ms = 200 秒（大于单次测试最大超时 180s）
      if (attempt >= 400) {
        this._setExecutorDrawerStatus("⚠️ 等待执行器测试回执超时，请点击「🔄 刷新」获取最新结果。", "warning");
        return;
      }
      this._executorTestPollTimer = setTimeout(async () => {
        this._executorTestPollTimer = null;
        const st = this._executorDrawerState;
        if (!st || st.runtimeId !== runtimeID || st.executorId !== executorID) return;
        try {
          const data = await this.multiAgentRequest(
            `runtimes/${encodeURIComponent(runtimeID)}/executors/${encodeURIComponent(executorID)}/test/${encodeURIComponent(requestID)}`,
            "GET"
          );
          if (!this._executorDrawerState || this._executorDrawerState.runtimeId !== runtimeID || this._executorDrawerState.executorId !== executorID) {
            return;
          }
          const testObj = data?.test;
          const runtime = (this.multiAgentRuntimes || []).find(r => r.id === runtimeID);
          if (data?.executor && runtime && Array.isArray(runtime.agents)) {
            const idx = runtime.agents.findIndex(a => a.id === data.executor.id);
            if (idx >= 0) runtime.agents[idx] = data.executor;
          }
          if (testObj) {
            if (this._isExecutorTestRunning(testObj)) {
              st.activeTest = testObj;
              st.lastTestResult = testObj;
              if (!st.editing) this.renderRuntimeExecutorDrawer();
              this.pollRuntimeExecutorTest(runtimeID, executorID, requestID, attempt + 1);
              return;
            }
            st.activeTest = null;
            st.lastTestResult = testObj;
            st.testCanceling = false;
            if (runtime) {
              if (!runtime.executor_test_results) runtime.executor_test_results = {};
              runtime.executor_test_results[executorID] = testObj;
            }
            if (testObj.status === "passed") {
              this._setExecutorDrawerStatus(`✅ 执行器测试通过 (${this._formatExecutorTestDuration(testObj.duration_ms)})`, "success");
            } else if (testObj.status === "canceled") {
              this._setExecutorDrawerStatus("⏹ 执行器测试已取消", "warning");
            } else if (testObj.status === "timeout") {
              this._setExecutorDrawerStatus(`⏱ 执行器测试超时: ${testObj.error || ""}`, "warning");
            } else {
              this._setExecutorDrawerStatus(`❌ 执行器测试失败: ${testObj.error || ""}`, "error");
            }
            if (typeof this.filterMultiAgentRuntimes === "function") {
              this.filterMultiAgentRuntimes();
            }
            if (!st.editing) this.renderRuntimeExecutorDrawer();
            return;
          }
        } catch (_) {
          // Transient poll failure; retry within budget.
        }
        this.pollRuntimeExecutorTest(runtimeID, executorID, requestID, attempt + 1);
      }, 500);
    },

    async cancelRuntimeExecutorTest() {
      const state = this._executorDrawerState;
      if (!state || !state.activeTest?.request_id || typeof this.multiAgentRequest !== "function") return;
      const runtimeID = state.runtimeId;
      const executorID = state.executorId;
      const requestID = state.activeTest.request_id;
      state.testCanceling = true;
      this.renderRuntimeExecutorDrawer();
      try {
        const resp = await this.multiAgentRequest(
          `runtimes/${encodeURIComponent(runtimeID)}/executors/${encodeURIComponent(executorID)}/test/${encodeURIComponent(requestID)}/cancel`,
          "POST"
        );
        if (!this._executorDrawerState || this._executorDrawerState.runtimeId !== runtimeID || this._executorDrawerState.executorId !== executorID) {
          return;
        }
        this._clearExecutorTestPollTimer();
        const testObj = resp?.test || { ...state.activeTest, status: "canceled", error: "测试已被用户手动取消" };
        state.activeTest = null;
        state.lastTestResult = testObj;
        state.testCanceling = false;
        const runtime = (this.multiAgentRuntimes || []).find(r => r.id === runtimeID);
        if (runtime) {
          if (!runtime.executor_test_results) runtime.executor_test_results = {};
          runtime.executor_test_results[executorID] = testObj;
        }
        this._setExecutorDrawerStatus("⏹ 已取消本次执行器测试", "warning");
        if (typeof this.filterMultiAgentRuntimes === "function") {
          this.filterMultiAgentRuntimes();
        }
        this.renderRuntimeExecutorDrawer();
      } catch (err) {
        if (!this._executorDrawerState || this._executorDrawerState.runtimeId !== runtimeID || this._executorDrawerState.executorId !== executorID) {
          return;
        }
        state.testCanceling = false;
        this._setExecutorDrawerStatus(`取消测试失败: ${err.message || err}`, "error");
        this.renderRuntimeExecutorDrawer();
      }
    },

    _getCommandPresetSummary(preset) {
      const summaries = {
        claude: "预设自动配置：prompt_stdin · claude_stream 输出 · claude 实时追踪 · capture 会话捕获 · .claude/skills · --version",
        codex: "预设自动配置：prompt_stdin · codex_jsonl 输出 · codex 实时追踪 · capture 会话捕获 · .agents/skills · --version",
        opencode: "预设自动配置：prompt_stdin · opencode_json 输出 · opencode 实时追踪 · capture 会话捕获 · .opencode/skills · session delete",
        agy: "预设自动配置：agy_stream 输入/输出 · agy 实时追踪 · disabled 无状态 · 仅提示词内联技能",
        gemini: "预设自动配置：prompt_stdin · json_lines 实时追踪 · .gemini/skills · --version",
        cursor: "预设自动配置：prompt_stdin · json_lines 实时追踪 · .cursor/skills · --version"
      };
      return summaries[preset] || "纯自定义模式：未设置预设时保持默认 stdin JSON 与向后兼容解析行为。";
    },

    _renderRuntimeExecutorEditForm(body, runtime, agent, policy) {
      const draft = this._executorEditDraft;
      const state = this._executorDrawerState;
      const effectivePolicy = String(policy || "safe_only").toLowerCase();

      const infoNote = document.createElement("div");
      infoNote.className = "ma-drawer-section";
      infoNote.textContent = "编辑提交后将通过心跳下发至宿主机 agent-cli，校验通过后原子写入 config.json 并内存热更新；运行中的任务继续沿用旧配置。";
      body.append(infoNote);

      const makeInputField = (labelText, value, opts = {}) => {
        const wrap = document.createElement("div");
        wrap.className = "ma-drawer-field-row";
        const lbl = document.createElement("label");
        lbl.className = "ma-drawer-kv-label";
        lbl.textContent = labelText;
        const input = document.createElement(opts.textarea ? "textarea" : "input");
        if (!opts.textarea) input.type = opts.type || "text";
        else input.rows = opts.rows || 3;
        input.className = "form-control";
        input.value = value || "";
        if (opts.placeholder) input.placeholder = opts.placeholder;
        if (opts.disabled) input.disabled = true;
        if (opts.id) input.id = opts.id;
        input.oninput = () => opts.onChange(input.value);
        wrap.append(lbl, input);
        return wrap;
      };

      const makeToggle = (labelText, checked, onChange, id) => {
        const lbl = document.createElement("label");
        lbl.style.cssText = "display: flex; align-items: center; gap: 8px; font-size: 12px; cursor: pointer;";
        const cb = document.createElement("input");
        cb.type = "checkbox";
        cb.checked = Boolean(checked);
        if (id) cb.id = id;
        cb.onchange = () => onChange(cb.checked);
        const span = document.createElement("span");
        span.textContent = labelText;
        lbl.append(cb, span);
        return lbl;
      };

      // 1. 基础与开关
      const basicSec = document.createElement("div");
      basicSec.className = "ma-drawer-section";
      const basicTitle = document.createElement("h4");
      basicTitle.className = "ma-drawer-section-title";
      basicTitle.textContent = "基础信息与行为开关";
      basicSec.append(
        basicTitle,
        makeInputField("显示名称 (name)", draft.name, {
          id: "ma-exec-edit-name",
          onChange: v => { draft.name = v; }
        }),
        makeToggle("关闭实时过程流 (disable_live_trace，保持仅结果模式)", draft.disable_live_trace, v => {
          draft.disable_live_trace = v;
        }, "ma-exec-edit-disable-live-trace")
      );
      if (agent.kind === "api") {
        basicSec.append(makeToggle("仅模型透传 (forward_only)", draft.forward_only, v => {
          draft.forward_only = v;
        }, "ma-exec-edit-forward-only"));
      }
      body.append(basicSec);

      // 2. 模型与凭证
      const modelSec = document.createElement("div");
      modelSec.className = "ma-drawer-section";
      const modelTitle = document.createElement("h4");
      modelTitle.className = "ma-drawer-section-title";
      modelTitle.textContent = "模型与凭证配置";
      modelSec.append(
        modelTitle,
        makeInputField("模型名称 (model)", draft.model, {
          id: "ma-exec-edit-model",
          onChange: v => { draft.model = v; }
        }),
        makeInputField("Base URL", draft.base_url, {
          id: "ma-exec-edit-baseurl",
          onChange: v => { draft.base_url = v; }
        }),
        makeInputField("Max Tokens (留空或 0 为默认)", draft.max_tokens, {
          id: "ma-exec-edit-maxtokens",
          onChange: v => { draft.max_tokens = v; }
        }),
        makeInputField("API Key 环境变量名 (api_key_env)", draft.api_key_env, {
          id: "ma-exec-edit-apikeyenv",
          onChange: v => { draft.api_key_env = v; }
        }),
        makeInputField("更新内联 API Key (只写不读，留空保持不变)", draft.new_api_key, {
          id: "ma-exec-edit-apikey",
          type: "password",
          placeholder: agent.config?.model?.has_api_key ? "当前已配置密钥，留空则保持不变" : "未配置内联密钥",
          onChange: v => { draft.new_api_key = v; }
        }),
        makeToggle("清除已存内联 API Key (clear_api_key)", draft.clear_api_key, v => {
          draft.clear_api_key = v;
        }, "ma-exec-edit-clear-apikey")
      );
      body.append(modelSec);

      // 3. 进程与参数
      if (agent.kind !== "api") {
        const procSec = document.createElement("div");
        procSec.className = "ma-drawer-section";
        const procTitle = document.createElement("h4");
        procTitle.className = "ma-drawer-section-title";
        procTitle.textContent = "进程与参数配置";
        procSec.append(
          procTitle,
          makeInputField(
            effectivePolicy === "safe_only" ? "可执行命令 (command，safe_only 策略已锁定)" : "可执行命令 (command)",
            draft.command,
            {
              id: "ma-exec-edit-command",
              disabled: effectivePolicy === "safe_only",
              onChange: v => { draft.command = v; }
            }
          )
        );
        if (agent.kind === "command") {
          const makeSelectField = (labelText, id, currentVal, options, onChange) => {
            const wrap = document.createElement("div");
            wrap.className = "ma-drawer-field-row";
            const lbl = document.createElement("label");
            lbl.className = "ma-drawer-kv-label";
            lbl.textContent = labelText;
            const sel = document.createElement("select");
            sel.id = id;
            sel.className = "form-control";
            options.forEach(([optVal, optLabel]) => {
              const opt = document.createElement("option");
              opt.value = optVal;
              opt.textContent = optLabel;
              opt.selected = (currentVal || "") === optVal;
              sel.append(opt);
            });
            sel.onchange = () => onChange(sel.value);
            wrap.append(lbl, sel);
            return wrap;
          };
          const presetSummaryEl = document.createElement("div");
          presetSummaryEl.id = "ma-exec-edit-preset-summary";
          presetSummaryEl.className = "ma-preset-summary-box";
          presetSummaryEl.textContent = this._getCommandPresetSummary(draft.preset);

          procSec.append(
            makeSelectField("适配器预设 (preset，可按需覆盖任意字段)", "ma-exec-edit-preset", draft.preset, [
              ["", "无 (纯自定义)"],
              ["claude", "claude (Claude Code 协议)"],
              ["codex", "codex (Codex CLI JSONL 协议)"],
              ["opencode", "opencode (OpenCode JSON 协议)"],
              ["agy", "agy (AGY Stream-JSON 协议)"],
              ["gemini", "gemini (Gemini CLI 技能目录 + JSONL 追踪)"],
              ["cursor", "cursor (Cursor Agent 技能目录 + JSONL 追踪)"]
            ], v => {
              draft.preset = v;
              presetSummaryEl.textContent = this._getCommandPresetSummary(v);
            }),
            presetSummaryEl,
            makeInputField("启动参数 (args，每行一个参数)", draft.argsText, {
              id: "ma-exec-edit-args",
              textarea: true,
              rows: 3,
              placeholder: "--fast\n--json",
              onChange: v => { draft.argsText = v; }
            })
          );

          const hasAdvancedCustom = Boolean(
            draft.protocol || draft.sandbox_mode ||
            draft.input_mode || draft.output_format || draft.result_field ||
            draft.delta_field || draft.usage_input_field || draft.usage_output_field ||
            draft.usage_cache_read_field || draft.cost_field ||
            draft.trace_format || draft.trace_type_field || draft.trace_tool_field || draft.trace_text_field ||
            draft.session_mode || draft.session_id_field ||
            draft.mcp_mode || draft.resumeArgsText || draft.statelessArgsText ||
            draft.modelArgsText || draft.mcpArgsText || draft.systemArgsText ||
            draft.liveTraceArgsText || draft.quietArgsText ||
            draft.cleanupArgsText || draft.cleanupIgnorePatternsText ||
            draft.versionArgsText || draft.min_version || draft.healthArgsText ||
            draft.skillDirsText || draft.fatalPatternsText || draft.contextExceededPatternsText
          );
          const advDetails = document.createElement("details");
          advDetails.id = "ma-exec-edit-advanced-details";
          advDetails.className = "ma-drawer-advanced-details";
          if (hasAdvancedCustom) advDetails.open = true;
          const advSummary = document.createElement("summary");
          advSummary.className = "ma-drawer-advanced-summary";
          advSummary.textContent = "🔧 协议与生命周期高级微调（留空自动沿用预设）";
          advDetails.append(advSummary);

          const grpIO = document.createElement("div");
          grpIO.className = "ma-drawer-subgroup";
          const grpIOTitle = document.createElement("div");
          grpIOTitle.className = "ma-drawer-subgroup-title";
          grpIOTitle.textContent = "① 输入、输出、条件参数与 MCP";
          grpIO.append(
            grpIOTitle,
            makeSelectField("通信协议 (protocol)", "ma-exec-edit-protocol", draft.protocol, [
              ["", "默认 (oneshot 单次进程)"],
              ["oneshot", "oneshot (单次启动子进程)"],
              ["stdio_rpc_v1", "stdio_rpc_v1 (常驻双向 NDJSON RPC)"]
            ], v => { draft.protocol = v; }),
            makeSelectField("沙箱隔离模式 (sandbox_mode，safe_only 禁降级)", "ma-exec-edit-sandboxmode", draft.sandbox_mode, [
              ["", "默认 (none 无额外沙箱)"],
              ["none", "none (不启用 bwrap)"],
              ["workspace_ro_inputs", "workspace_ro_inputs (inputs 只读挂载)"],
              ["workspace_strict", "workspace_strict (inputs 只读 + 禁外网)"]
            ], v => { draft.sandbox_mode = v; }),
            makeSelectField("输入模式 (input_mode)", "ma-exec-edit-inputmode", draft.input_mode, [
              ["", "默认 (stdin JSON)"],
              ["stdin", "stdin (JSON {system,prompt})"],
              ["prompt_stdin", "prompt_stdin (首轮合并文本，续轮纯提示词)"],
              ["stdin_prompt_only", "stdin_prompt_only (仅 prompt 文本)"],
              ["arg", "arg (通过参数占位符传递)"],
              ["agy_stream", "agy_stream (AGY stream-json 事件封装)"]
            ], v => { draft.input_mode = v; }),
            makeSelectField("输出解析格式 (output_format)", "ma-exec-edit-outputformat", draft.output_format, [
              ["", "自动 (auto)"],
              ["text", "text (纯文本原样返回)"],
              ["json", "json (提取 JSON 对象)"],
              ["claude_stream", "claude_stream (Claude JSON/stream-json)"],
              ["codex_jsonl", "codex_jsonl (Codex item.completed)"],
              ["opencode_json", "opencode_json (OpenCode JSON 事件流)"],
              ["agy_stream", "agy_stream (AGY stream-json)"]
            ], v => { draft.output_format = v; }),
            makeInputField("自定义结果字段路径 (result_field，支持点路径)", draft.result_field, {
              id: "ma-exec-edit-resultfield",
              placeholder: "例如：data.answer",
              onChange: v => { draft.result_field = v; }
            }),
            makeInputField("流式增量字段路径 (delta_field，支持点路径)", draft.delta_field, {
              id: "ma-exec-edit-deltafield",
              placeholder: "例如：delta.text",
              onChange: v => { draft.delta_field = v; }
            }),
            makeInputField("输入 Token 字段 (usage_input_field)", draft.usage_input_field, {
              id: "ma-exec-edit-usageinputfield",
              placeholder: "例如：usage.input_tokens",
              onChange: v => { draft.usage_input_field = v; }
            }),
            makeInputField("输出 Token 字段 (usage_output_field)", draft.usage_output_field, {
              id: "ma-exec-edit-usageoutputfield",
              placeholder: "例如：usage.output_tokens",
              onChange: v => { draft.usage_output_field = v; }
            }),
            makeInputField("缓存读取 Token 字段 (usage_cache_read_field)", draft.usage_cache_read_field, {
              id: "ma-exec-edit-usagecachereadfield",
              placeholder: "例如：usage.cache_read_input_tokens",
              onChange: v => { draft.usage_cache_read_field = v; }
            }),
            makeInputField("成本字段 (cost_field)", draft.cost_field, {
              id: "ma-exec-edit-costfield",
              placeholder: "例如：total_cost_usd",
              onChange: v => { draft.cost_field = v; }
            }),
            makeSelectField("实时过程追踪格式 (trace_format)", "ma-exec-edit-traceformat", draft.trace_format, [
              ["", "自动 (auto，跟随 output_format)"],
              ["raw", "raw (不解析事件流)"],
              ["json_lines", "json_lines (通用 JSON 行事件)"],
              ["claude", "claude"],
              ["codex", "codex"],
              ["opencode", "opencode"],
              ["agy", "agy"]
            ], v => { draft.trace_format = v; }),
            makeInputField("Trace 类型字段 (trace_type_field)", draft.trace_type_field, {
              id: "ma-exec-edit-tracetypefield",
              placeholder: "例如：event.kind",
              onChange: v => { draft.trace_type_field = v; }
            }),
            makeInputField("Trace 工具字段 (trace_tool_field)", draft.trace_tool_field, {
              id: "ma-exec-edit-tracetoolfield",
              placeholder: "例如：tool_call.function.name",
              onChange: v => { draft.trace_tool_field = v; }
            }),
            makeInputField("Trace 文本字段 (trace_text_field)", draft.trace_text_field, {
              id: "ma-exec-edit-tracetextfield",
              placeholder: "例如：delta.content",
              onChange: v => { draft.trace_text_field = v; }
            }),
            makeSelectField("MCP 注入模式 (mcp_mode)", "ma-exec-edit-mcpmode", draft.mcp_mode, [
              ["", "自动 / 预设"],
              ["none", "none (禁用自动注入)"],
              ["file_json", "file_json (.mcp.json 文件 + mcp_args)"],
              ["codex_toml_flags", "codex_toml_flags (-c mcp_servers.* TOML 覆写)"],
              ["opencode_env", "opencode_env (OPENCODE_CONFIG_CONTENT 环境变量)"]
            ], v => { draft.mcp_mode = v; }),
            makeInputField("模型条件参数 (model_args，仅 model 非空时追加)", draft.modelArgsText, {
              id: "ma-exec-edit-modelargs",
              textarea: true,
              rows: 2,
              placeholder: "--model\n{model}",
              onChange: v => { draft.modelArgsText = v; }
            }),
            makeInputField("MCP 条件参数 (mcp_args，仅 MCP 文件存在时追加)", draft.mcpArgsText, {
              id: "ma-exec-edit-mcpargs",
              textarea: true,
              rows: 2,
              placeholder: "--mcp-config\n{mcp_config_file}",
              onChange: v => { draft.mcpArgsText = v; }
            }),
            makeInputField("System 条件参数 (system_args，仅首轮追加)", draft.systemArgsText, {
              id: "ma-exec-edit-systemargs",
              textarea: true,
              rows: 2,
              placeholder: "--append-system-prompt-file\n{system_file}",
              onChange: v => { draft.systemArgsText = v; }
            }),
            makeInputField("实时追踪参数 (live_trace_args)", draft.liveTraceArgsText, {
              id: "ma-exec-edit-livetraceargs",
              textarea: true,
              rows: 2,
              placeholder: "--output-format\nstream-json",
              onChange: v => { draft.liveTraceArgsText = v; }
            }),
            makeInputField("静默输出参数 (quiet_args)", draft.quietArgsText, {
              id: "ma-exec-edit-quietargs",
              textarea: true,
              rows: 2,
              placeholder: "--output-format\njson",
              onChange: v => { draft.quietArgsText = v; }
            })
          );

          const grpSess = document.createElement("div");
          grpSess.className = "ma-drawer-subgroup";
          const grpSessTitle = document.createElement("div");
          grpSessTitle.className = "ma-drawer-subgroup-title";
          grpSessTitle.textContent = "② 会话生命周期";
          grpSess.append(
            grpSessTitle,
            makeSelectField("会话模式 (session_mode)", "ma-exec-edit-sessionmode", draft.session_mode, [
              ["", "自动 (auto，按占位符检测)"],
              ["always", "always (强制开启多轮会话)"],
              ["capture", "capture (由 CLI stdout 返回会话 ID)"],
              ["disabled", "disabled (强制无状态)"]
            ], v => { draft.session_mode = v; }),
            makeInputField("会话 ID 提取字段路径 (session_id_field)", draft.session_id_field, {
              id: "ma-exec-edit-sessionidfield",
              placeholder: "例如：session_id / thread_id / sessionID",
              onChange: v => { draft.session_id_field = v; }
            }),
            makeInputField("会话恢复参数 (resume_args，每行一个参数)", draft.resumeArgsText, {
              id: "ma-exec-edit-resumeargs",
              textarea: true,
              rows: 2,
              placeholder: "--resume\n{session_id}",
              onChange: v => { draft.resumeArgsText = v; }
            }),
            makeInputField("无状态运行参数 (stateless_args，每行一个参数)", draft.statelessArgsText, {
              id: "ma-exec-edit-statelessargs",
              textarea: true,
              rows: 2,
              placeholder: "--ephemeral",
              onChange: v => { draft.statelessArgsText = v; }
            }),
            makeInputField("会话清理参数 (cleanup_args，每行一个参数)", draft.cleanupArgsText, {
              id: "ma-exec-edit-cleanupargs",
              textarea: true,
              rows: 2,
              placeholder: "session\ndelete\n{session_id}",
              onChange: v => { draft.cleanupArgsText = v; }
            }),
            makeInputField("清理忽略关键字 (cleanup_ignore_patterns，每行一条)", draft.cleanupIgnorePatternsText, {
              id: "ma-exec-edit-cleanupignorepatterns",
              textarea: true,
              rows: 2,
              placeholder: "Session not found:",
              onChange: v => { draft.cleanupIgnorePatternsText = v; }
            })
          );

          const grpProbe = document.createElement("div");
          grpProbe.className = "ma-drawer-subgroup";
          const grpProbeTitle = document.createElement("div");
          grpProbeTitle.className = "ma-drawer-subgroup-title";
          grpProbeTitle.textContent = "③ 版本探测、健康检查、技能目录与错误分类";
          grpProbe.append(
            grpProbeTitle,
            makeInputField("版本探测参数 (version_args，每行一个参数)", draft.versionArgsText, {
              id: "ma-exec-edit-versionargs",
              textarea: true,
              rows: 2,
              placeholder: "--version",
              onChange: v => { draft.versionArgsText = v; }
            }),
            makeInputField("最低版本要求 (min_version)", draft.min_version, {
              id: "ma-exec-edit-minversion",
              placeholder: "例如：2.1.0",
              onChange: v => { draft.min_version = v; }
            }),
            makeInputField("健康探针参数 (health_args，每行一个参数)", draft.healthArgsText, {
              id: "ma-exec-edit-healthargs",
              textarea: true,
              rows: 2,
              placeholder: "auth\nstatus",
              onChange: v => { draft.healthArgsText = v; }
            }),
            makeInputField("技能发现目录 (skill_dirs，相对路径或 none)", draft.skillDirsText, {
              id: "ma-exec-edit-skilldirs",
              textarea: true,
              rows: 2,
              placeholder: ".myagent/skills",
              onChange: v => { draft.skillDirsText = v; }
            }),
            makeInputField("Stdout/Stderr 熔断关键字 (fatal_error_patterns，每行一条)", draft.fatalPatternsText, {
              id: "ma-exec-edit-fatalpatterns",
              textarea: true,
              rows: 2,
              placeholder: "free usage limit reached",
              onChange: v => { draft.fatalPatternsText = v; }
            }),
            makeInputField("上下文超限关键字 (context_exceeded_patterns，每行一条)", draft.contextExceededPatternsText, {
              id: "ma-exec-edit-contextpatterns",
              textarea: true,
              rows: 2,
              placeholder: "context window exceeded",
              onChange: v => { draft.contextExceededPatternsText = v; }
            })
          );

          advDetails.append(grpIO, grpSess, grpProbe);
          procSec.append(advDetails);
        } else {
          const adapterNote = document.createElement("div");
          adapterNote.style.cssText = "font-size: 11.5px; color: var(--text-dim);";
          adapterNote.textContent = `内置 ${agent.kind} 适配器使用受控协议参数，不支持自定义 args / resume_args。`;
          procSec.append(adapterNote);
        }
        body.append(procSec);
      }

      // 4. 环境变量编辑器 (含敏感键保持/覆盖/删除三态)
      const envSec = document.createElement("div");
      envSec.className = "ma-drawer-section";
      const envTitleRow = document.createElement("h4");
      envTitleRow.className = "ma-drawer-section-title";
      envTitleRow.textContent = "环境变量 (Env)";
      const addEnvBtn = button("+ 添加变量", () => {
        draft.envRows.push({ key: "", value: "", redacted: false, mode: "set", isNew: true });
        this.renderRuntimeExecutorDrawer();
      });
      addEnvBtn.className = "btn btn-secondary btn-xs";
      envTitleRow.append(addEnvBtn);
      envSec.append(envTitleRow);

      if (!draft.envRows.length) {
        const empty = document.createElement("span");
        empty.style.cssText = "font-size: 11.5px; color: var(--text-dim);";
        empty.textContent = "暂无环境变量，点击右上角添加。";
        envSec.append(empty);
      } else {
        draft.envRows.forEach((row, idx) => {
          const rowEl = document.createElement("div");
          rowEl.className = "ma-drawer-env-edit-row";

          const keyInput = document.createElement("input");
          keyInput.type = "text";
          keyInput.className = "form-control";
          keyInput.placeholder = "变量名 (如 LOG_LEVEL)";
          keyInput.value = row.key;
          keyInput.disabled = !row.isNew;
          keyInput.oninput = () => { row.key = keyInput.value; };

          const valInput = document.createElement("input");
          valInput.type = row.redacted ? "password" : "text";
          valInput.className = "form-control";
          if (row.mode === "delete") {
            valInput.value = "";
            valInput.placeholder = "将在保存后删除";
            valInput.disabled = true;
          } else if (row.redacted && row.mode === "keep") {
            valInput.value = "";
            valInput.placeholder = "•••••• (保持宿主机原值)";
            valInput.disabled = true;
          } else {
            valInput.value = row.value || "";
            valInput.placeholder = row.redacted ? "输入新的敏感值" : "变量值";
            valInput.oninput = () => { row.value = valInput.value; };
          }

          const ctrlWrap = document.createElement("div");
          ctrlWrap.style.cssText = "display: flex; gap: 4px; align-items: center;";
          if (row.redacted) {
            const modeSel = document.createElement("select");
            modeSel.className = "form-control";
            modeSel.style.cssText = "font-size: 11px; padding: 3px 6px; width: auto;";
            [
              ["keep", "保持原值"],
              ["override", "覆盖新值"],
              ["delete", "删除"]
            ].forEach(([mVal, mLbl]) => {
              const opt = document.createElement("option");
              opt.value = mVal;
              opt.textContent = mLbl;
              opt.selected = row.mode === mVal;
              modeSel.append(opt);
            });
            modeSel.onchange = () => {
              row.mode = modeSel.value;
              this.renderRuntimeExecutorDrawer();
            };
            ctrlWrap.append(modeSel);
          } else {
            const delBtn = button(row.mode === "delete" ? "撤销删除" : "删除", () => {
              if (row.isNew) {
                draft.envRows.splice(idx, 1);
              } else {
                row.mode = row.mode === "delete" ? "set" : "delete";
              }
              this.renderRuntimeExecutorDrawer();
            });
            delBtn.className = "btn btn-secondary btn-xs";
            ctrlWrap.append(delBtn);
          }

          rowEl.append(keyInput, valInput, ctrlWrap);
          envSec.append(rowEl);
        });
      }
      body.append(envSec);

      // 5. Diff Preview & 提交区
      if (state.showDiffPreview) {
        const previewBox = document.createElement("div");
        previewBox.className = "ma-drawer-diff-box";
        try {
          const built = this.buildRuntimeExecutorPatch(agent, draft, effectivePolicy);
          const title = document.createElement("strong");
          title.textContent = built.isEmpty ? "当前未产生变更" : `变更预览 (${built.diffLines.length} 项):`;
          previewBox.append(title);
          built.diffLines.forEach(line => {
            const item = document.createElement("div");
            item.textContent = "• " + line;
            previewBox.append(item);
          });
          if (!built.isEmpty) {
            const btnRow = document.createElement("div");
            btnRow.style.cssText = "display: flex; gap: 8px; margin-top: 4px;";
            const confirmBtn = button("确认下发并热更新", () => this.submitRuntimeExecutorEdit());
            confirmBtn.id = "ma-exec-edit-confirm-btn";
            confirmBtn.className = "btn btn-primary btn-sm";
            const backBtn = button("继续修改", () => {
              state.showDiffPreview = false;
              this.renderRuntimeExecutorDrawer();
            });
            backBtn.className = "btn btn-secondary btn-sm";
            btnRow.append(confirmBtn, backBtn);
            previewBox.append(btnRow);
          }
        } catch (err) {
          previewBox.textContent = "配置校验失败: " + err.message;
        }
        body.append(previewBox);
      } else {
        const submitRow = document.createElement("div");
        submitRow.style.cssText = "display: flex; justify-content: flex-end; gap: 8px;";
        const previewBtn = button("检查变更预览", () => {
          state.showDiffPreview = true;
          this.renderRuntimeExecutorDrawer();
        });
        previewBtn.id = "ma-exec-edit-preview-btn";
        previewBtn.className = "btn btn-primary btn-sm";
        submitRow.append(previewBtn);
        body.append(submitRow);
      }
    },

    openRuntimeUpgradeLogsModal(runtimeID) {
      this._currentUpgradeLogsRuntimeID = runtimeID;
      this._currentUpgradeLogsData = null;
      if (this._upgradeLogsPollTimer) {
        clearTimeout(this._upgradeLogsPollTimer);
        this._upgradeLogsPollTimer = null;
      }
      const runtime = (this.multiAgentRuntimes || []).find(r => r.id === runtimeID);
      const nodeBadge = el("runtime-upgrade-logs-node-badge");
      if (nodeBadge) {
        nodeBadge.textContent = runtime ? (runtime.name || runtime.id) : runtimeID;
      }
      const filterInput = el("runtime-upgrade-logs-filter");
      if (filterInput) filterInput.value = "";
      const statusMsg = el("runtime-upgrade-logs-status-msg");
      if (statusMsg) statusMsg.textContent = "正在加载执行器升级日志...";
      if (runtime) {
        this.renderRuntimeUpgradeLogsData({
          id: runtime.id,
          name: runtime.name,
          online: runtime.online,
          client_version: runtime.client_version,
          latest_client_version: runtime.latest_client_version,
          upgrade: runtime.upgrade || null,
          events: runtime.upgrade?.events || [],
          client_log_tail: runtime.upgrade?.client_log_tail || ""
        });
      }
      if (typeof this.openModal === "function") {
        this.openModal("modal-runtime-upgrade-logs");
      } else {
        const modal = el("modal-runtime-upgrade-logs");
        if (modal) { modal.style.display = "flex"; modal.hidden = false; }
      }
      if (typeof this.multiAgentRequest === "function") {
        return this.refreshRuntimeUpgradeLogsModal();
      }
      return null;
    },

    closeRuntimeUpgradeLogsModal() {
      this._currentUpgradeLogsRuntimeID = null;
      if (this._upgradeLogsPollTimer) {
        clearTimeout(this._upgradeLogsPollTimer);
        this._upgradeLogsPollTimer = null;
      }
      if (typeof this.closeModal === "function") {
        this.closeModal("modal-runtime-upgrade-logs");
      } else {
        const modal = el("modal-runtime-upgrade-logs");
        if (modal) { modal.style.display = "none"; modal.hidden = true; }
      }
    },

    async refreshRuntimeUpgradeLogsModal() {
      const runtimeID = this._currentUpgradeLogsRuntimeID;
      if (!runtimeID || typeof this.multiAgentRequest !== "function") return;
      if (this._upgradeLogsPollTimer) {
        clearTimeout(this._upgradeLogsPollTimer);
        this._upgradeLogsPollTimer = null;
      }
      const statusMsg = el("runtime-upgrade-logs-status-msg");
      try {
        const data = await this.multiAgentRequest(`runtimes/${encodeURIComponent(runtimeID)}/upgrade-logs`, "GET");
        if (this._currentUpgradeLogsRuntimeID !== runtimeID) return;
        this._currentUpgradeLogsData = data;
        this.renderRuntimeUpgradeLogsData(data);
        const upStatus = data?.upgrade?.status || "";
        const isActive = upStatus === "queued" || upStatus === "installing" || upStatus === "verifying";
        if (statusMsg) {
          statusMsg.style.color = "var(--text-dim)";
          statusMsg.textContent = isActive
            ? `升级进行中 (${upStatus}) · 最后更新 ${new Date().toLocaleTimeString()}`
            : `已加载最新记录 · ${new Date().toLocaleTimeString()}`;
        }
        const autoRefresh = el("runtime-upgrade-logs-autorefresh");
        if (isActive && (!autoRefresh || autoRefresh.checked !== false)) {
          this._upgradeLogsPollTimer = setTimeout(() => this.refreshRuntimeUpgradeLogsModal(), 3000);
        }
      } catch (err) {
        if (statusMsg) {
          statusMsg.style.color = "var(--danger, #ef4444)";
          statusMsg.textContent = `获取升级日志失败: ${err.message}`;
        }
      }
    },

    renderRuntimeUpgradeLogsData(data) {
      const payload = data || this._currentUpgradeLogsData;
      if (!payload) return;
      this._currentUpgradeLogsData = payload;

      const states = {
        queued: "等待客户端空闲",
        installing: "下载与校验中",
        verifying: "新版健康检查中",
        succeeded: "升级成功",
        failed: "升级失败，保留原版本",
        rolled_back: "异常，已自动回滚"
      };
      const up = payload.upgrade || null;
      const statusBadge = el("runtime-upgrade-logs-status-badge");
      if (statusBadge) {
        if (up) {
          statusBadge.textContent = states[up.status] || up.status;
          if (up.status === "succeeded") statusBadge.className = "badge badge-success";
          else if (up.status === "failed" || up.status === "rolled_back") statusBadge.className = "badge badge-danger";
          else statusBadge.className = "badge badge-warning";
        } else {
          statusBadge.textContent = "暂无升级记录";
          statusBadge.className = "badge badge-secondary";
        }
      }

      const summaryEl = el("runtime-upgrade-logs-summary");
      if (summaryEl) {
        summaryEl.replaceChildren();
        const grid = document.createElement("div");
        grid.className = "ma-drawer-kv-grid";
        const fromVer = up?.previous_version || payload.client_version || "—";
        const toVer = up?.release?.version || payload.latest_client_version || "—";
        grid.append(
          this._makeDrawerKV("当前运行版本", payload.client_version || "未上报"),
          this._makeDrawerKV("服务器目标版本", payload.latest_client_version || "未发布"),
          this._makeDrawerKV("升级任务 ID", up?.id || "—"),
          this._makeDrawerKV("版本流转", up ? `${fromVer} -> ${toVer}` : "暂无升级任务"),
          this._makeDrawerKV("下发时间", up?.requested_at ? new Date(up.requested_at).toLocaleString() : "—"),
          this._makeDrawerKV("最新说明", up?.message || "—")
        );
        summaryEl.append(grid);
      }

      const kw = (el("runtime-upgrade-logs-filter")?.value || "").trim().toLowerCase();

      const eventsEl = el("runtime-upgrade-logs-events");
      if (eventsEl) {
        eventsEl.replaceChildren();
        const events = Array.isArray(payload.events) ? payload.events : (Array.isArray(up?.events) ? up.events : []);
        const filteredEvents = kw
          ? events.filter(ev => `${ev.source || ""} ${ev.stage || ""} ${ev.level || ""} ${ev.message || ""}`.toLowerCase().includes(kw))
          : events;
        if (!filteredEvents.length) {
          const emptyEv = document.createElement("div");
          emptyEv.style.cssText = "color: var(--text-dim); font-size: 12px;";
          emptyEv.textContent = events.length ? "没有匹配当前过滤条件的事件。" : "暂无升级时间线事件（客户端下载、安装或上报后将自动记录）。";
          eventsEl.append(emptyEv);
        } else {
          filteredEvents.forEach(ev => {
            const row = document.createElement("div");
            row.className = "ma-upgrade-event-row";
            const meta = document.createElement("div");
            meta.className = "ma-upgrade-event-meta";
            const ts = ev.at ? new Date(ev.at).toLocaleString() : "";
            const lvl = String(ev.level || "info").toLowerCase();
            const lvlTag = document.createElement("span");
            lvlTag.className = "ma-upgrade-event-level is-" + lvl;
            lvlTag.textContent = lvl.toUpperCase();
            const stageTag = document.createElement("span");
            stageTag.className = "ma-drawer-arg-pill";
            stageTag.textContent = `${ev.source || "system"}/${ev.stage || "event"}`;
            const timeSpan = document.createElement("span");
            timeSpan.style.cssText = "font-size: 11px; color: var(--text-dim); margin-left: auto;";
            timeSpan.textContent = ts;
            meta.append(lvlTag, stageTag, timeSpan);
            const msg = document.createElement("div");
            msg.className = "ma-upgrade-event-msg";
            msg.textContent = ev.message || "";
            row.append(meta, msg);
            eventsEl.append(row);
          });
        }
      }

      const tailEl = el("runtime-upgrade-logs-tail");
      if (tailEl) {
        const rawTail = payload.client_log_tail || up?.client_log_tail || "";
        if (!rawTail) {
          tailEl.textContent = "暂无客户端宿主机 upgrade.log 片段（旧版客户端未携带 log_tail 或尚未进入升级流程）。";
        } else if (!kw) {
          tailEl.textContent = rawTail;
        } else {
          const matched = rawTail.split("\n").filter(line => line.toLowerCase().includes(kw));
          tailEl.textContent = matched.length ? matched.join("\n") : `没有匹配 "${kw}" 的客户端日志行。`;
        }
      }
    },

    async copyRuntimeUpgradeLogs() {
      const payload = this._currentUpgradeLogsData;
      if (!payload) return;
      const events = Array.isArray(payload.events) ? payload.events : (Array.isArray(payload.upgrade?.events) ? payload.upgrade.events : []);
      const lines = [
        `Runtime: ${payload.name || payload.id} (${payload.id})`,
        `Version: ${payload.client_version || ""} -> ${payload.upgrade?.release?.version || payload.latest_client_version || ""}`,
        `UpgradeID: ${payload.upgrade?.id || "-"} | Status: ${payload.upgrade?.status || "none"}`,
        "--- Manager Timeline Events ---",
        ...events.map(ev => `[${ev.at || ""}] [${ev.level || "info"}] ${ev.source || ""}/${ev.stage || ""}: ${ev.message || ""}`),
        "--- Client state/upgrade.log ---",
        payload.client_log_tail || payload.upgrade?.client_log_tail || "(empty)"
      ];
      const combined = lines.join("\n");
      const statusMsg = el("runtime-upgrade-logs-status-msg");
      try {
        const nav = (typeof window !== "undefined" && window.navigator) || null;
        if (nav && nav.clipboard && nav.clipboard.writeText) {
          await nav.clipboard.writeText(combined);
        } else {
          const ta = document.createElement("textarea");
          ta.value = combined;
          ta.style.position = "fixed";
          ta.style.opacity = "0";
          document.body.appendChild(ta);
          ta.select();
          document.execCommand("copy");
          document.body.removeChild(ta);
        }
        if (statusMsg) statusMsg.textContent = "已复制完整升级日志到剪贴板。";
      } catch (err) {
        if (statusMsg) statusMsg.textContent = "复制失败: " + err.message;
      }
    }
  });
})();
