// Durable diagnostic issue center. Model/log content is always rendered as text.
(function () {
  const app = window.app;
  const el = (id) => document.getElementById(id);
  const text = (tag, value) => { const node = document.createElement(tag); node.textContent = value; return node; };
  const states = { todo: "待开始", in_progress: "进行中", blocked: "阻塞", in_review: "待 SRE 审阅", done: "已完成", failed: "失败，需人工处理", cancelled: "已取消" };
  const button = (label, action) => { const node = text("button", label); node.className = "btn btn-secondary btn-sm"; node.onclick = action; return node; };
  Object.assign(app, {
    multiAgentJob: null,
    multiAgentTimer: null,
    multiAgentDetailID: null,
    multiAgentConfig: null,
    multiAgentConfigDirty: false,
    multiAgentEditingID: null,
    multiAgentEditingBindingIndex: -1,
    multiAgentPreviewFilter: "all",
    multiAgentPreviewPage: 1,
    multiAgentPreviewLastData: null,
    multiAgentRuntimes: [],

    async multiAgentRequest(path, method = "GET", body = null, options = {}) {
      const response = await this.api("/api/diagnosis/" + path, method, body, options);
      if (!response.ok) throw new Error(await response.text());
      return response.json();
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
      this.activeRulesSubTab = tab;
      return this.switchTab("rules");
    },

    isMultiAgentCenterVisible() {
      const modal = el("modal-diagnosis");
      return modal && modal.classList.contains("active") && this.activeDiagnosisSubTab === "multi-agent";
    },

    closeMultiAgentCenter() {
      clearTimeout(this.multiAgentTimer);
      this.multiAgentTimer = null;
    },

    toggleNewDiagnosisForm(forceState) {
      const card = el("ma-new-diagnosis-card");
      if (!card) return;
      const show = forceState !== undefined ? Boolean(forceState) : (card.style.display === "none");
      card.style.display = show ? "block" : "none";
      const btn = el("btn-ma-toggle-new");
      if (btn) btn.textContent = show ? "✖ 收起新诊断" : "🚀 发起新诊断";
      if (show) {
        el("wf-ai-symptom-input")?.focus();
      }
    },

    async refreshCurrentArchiveDiagnoses() {
      const archiveID = this.currentDiagnosisArchiveID || this.currentArchiveId;
      if (archiveID) {
        await this.loadArchiveMultiAgentHistory(archiveID);
      }
    },

    async loadArchiveMultiAgentHistory(archiveID, showNewForm = false) {
      if (!archiveID) archiveID = this.currentDiagnosisArchiveID || this.currentArchiveId;
      if (!archiveID) return;
      try {
        const jobs = await this.multiAgentRequest(`jobs?archive_id=${encodeURIComponent(archiveID)}`);
        const select = el("ma-job-select");
        const deleteBtn = el("btn-ma-delete-job");
        if (!select) return;
        select.replaceChildren();

        if (!jobs || jobs.length === 0) {
          const opt = text("option", "暂无历史诊断记录 (请发起新诊断)");
          opt.value = "";
          select.append(opt);
          if (deleteBtn) deleteBtn.disabled = true;
          this.multiAgentJob = null;
          this.renderMultiAgentJob();
          el("ma-message").textContent = "当前日志包暂无诊断记录。请在上方输入故障现象描述，启动 SRE 多 Agent 协同推演。";
          this.toggleNewDiagnosisForm(true);
          return;
        }

        jobs.forEach(job => {
          const timeStr = job.created_at ? new Date(job.created_at).toLocaleString() : "";
          const statusStr = states[job.status] || job.status;
          const titleStr = (job.title || "无故障现象描述").substring(0, 30);
          const label = `${timeStr} · ${statusStr} · ${titleStr} (${job.id})`;
          const option = text("option", label);
          option.value = job.id;
          select.append(option);
        });

        let targetJobID = "";
        if (this.multiAgentJob && jobs.some(j => j.id === this.multiAgentJob.id)) {
          targetJobID = this.multiAgentJob.id;
        } else {
          const runningJob = jobs.find(j => j.status === "in_progress" || j.status === "todo");
          targetJobID = runningJob ? runningJob.id : jobs[0].id;
        }

        select.value = targetJobID;
        if (deleteBtn) deleteBtn.disabled = !targetJobID;
        if (showNewForm) {
          this.toggleNewDiagnosisForm(true);
        } else {
          this.toggleNewDiagnosisForm(false);
        }
        await this.selectMultiAgentJob(targetJobID);
      } catch (error) {
        el("ma-message").textContent = "加载诊断历史失败: " + error.message;
      }
    },

    async deleteCurrentMultiAgentJob() {
      const job = this.multiAgentJob;
      if (!job || !job.id) return;
      if (!confirm(`确定要彻底删除该诊断记录【${job.title || job.id}】吗？删除后数据不可恢复。`)) {
        return;
      }
      try {
        await this.multiAgentRequest(`jobs/${encodeURIComponent(job.id)}`, "DELETE");
        if (this.showToast) {
          this.showToast("诊断记录已彻底删除", "success");
        } else {
          alert("诊断记录已彻底删除");
        }
        this.multiAgentJob = null;
        await this.loadArchiveMultiAgentHistory(this.currentDiagnosisArchiveID || this.currentArchiveId);
      } catch (err) {
        if (this.showToast) {
          this.showToast("删除诊断记录失败: " + err.message, "danger");
        } else {
          alert("删除诊断记录失败: " + err.message);
        }
      }
    },

    async createMultiAgentDiagnosis() {
      const symptom = (el("wf-ai-symptom-input")?.value || "").trim();
      if (!symptom) {
        if (this.showToast) this.showToast("请输入故障现象描述后再启动诊断", "warning");
        else alert("请输入故障现象描述后再启动诊断");
        return;
      }
      const archiveID = this.currentDiagnosisArchiveID || this.currentArchiveId || (this.sreDiagnosisContext && this.sreDiagnosisContext.archiveID) || (this.workflowAIContext && this.workflowAIContext.archiveID);
      if (!archiveID || this.multiAgentCreating) return;
      this.multiAgentCreating = true;
      try {
        const request = {
          archive_id: archiveID,
          symptom: symptom,
          window_start: el("ma-window-start")?.value.trim() || "",
          window_end: el("ma-window-end")?.value.trim() || "",
          priority: Number(el("ma-priority")?.value || 0)
        };
        const signature = JSON.stringify(request);
        if (this.multiAgentCreation?.signature !== signature) this.multiAgentCreation = { signature, key: `diagnosis-${Date.now()}-${Math.random().toString(36).slice(2)}` };
        const job = await this.multiAgentRequest("jobs", "POST", request, { headers: { "Idempotency-Key": this.multiAgentCreation.key } });
        this.multiAgentCreation = null;
        this.multiAgentJob = job;
        this.toggleNewDiagnosisForm(false);
        if (this.showToast) this.showToast("已成功启动 SRE 多 Agent 协同推演诊断", "success");
        await this.loadArchiveMultiAgentHistory(archiveID);
        await this.selectMultiAgentJob(job.id);
      } catch (error) {
        if (this.showToast) this.showToast(error.message, "danger");
        else alert(error.message);
      }
      finally { this.multiAgentCreating = false; }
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

    async selectMultiAgentJob(id) {
      clearTimeout(this.multiAgentTimer);
      el("ma-job-select").value = id;
      const deleteBtn = el("btn-ma-delete-job");
      if (deleteBtn) deleteBtn.disabled = !id;
      if (!id) { this.multiAgentJob = null; this.renderMultiAgentJob(); return; }
      try {
        const job = await this.multiAgentRequest("jobs/" + encodeURIComponent(id));
        if (el("ma-job-select").value !== id) return;
        const prevJob = this.multiAgentJob;
        this.multiAgentJob = job;

        const structuralChanged = !prevJob || prevJob.id !== job.id ||
          prevJob.status !== job.status ||
          (prevJob.issues || []).length !== (job.issues || []).length ||
          (prevJob.problems || []).length !== (job.problems || []).length ||
          (prevJob.runs || []).length !== (job.runs || []).length ||
          (prevJob.runs || []).some((run, idx) => run.status !== job.runs[idx]?.status) ||
          prevJob.issues.some((issue, idx) => issue.status !== job.issues[idx]?.status || issue.phase !== job.issues[idx]?.phase);

        if (structuralChanged || !el("ma-issues").childElementCount) {
          this.renderMultiAgentJob();
        } else {
          this.updateMultiAgentLiveProgress();
        }

        if (job.issues[0].status === "in_progress" && this.isMultiAgentCenterVisible()) {
          const hasRunning = (job.runs || []).some(run => run.status === "running");
          const interval = hasRunning ? 1500 : 3000;
          this.multiAgentTimer = setTimeout(() => this.selectMultiAgentJob(id), interval);
        }
      } catch (error) { el("ma-message").textContent = error.message; }
    },

    updateMultiAgentLiveProgress() {
      const job = this.multiAgentJob;
      if (!job) return;
      const components = job.issues.filter(issue => issue.kind === "component");
      const submitted = components.filter(issue => !issue.unverified && ["in_review", "done"].includes(issue.status)).length;
      const checks = job.issues.filter(issue => issue.kind === "verification");
      const gaps = job.issues.filter(issue => issue.unverified && issue.kind !== "root");
      const progEl = el("ma-progress");
      if (progEl) {
        progEl.textContent = `${states[job.issues[0].status]} · 组件结果 ${submitted}/${components.length} · 交叉验证 ${checks.filter(issue => !issue.unverified && ["in_review", "done"].includes(issue.status)).length}/${checks.length} · 未完成验证 ${gaps.length} · 调度异常 ${(job.problems || []).length} · 证据 ${(job.evidence || []).length} · 配置版本 ${job.config.revision}`;
      }
      const issue = job.issues.find(item => item.id === this.multiAgentDetailID);
      if (issue) {
        const runs = (job.runs || []).filter(run => run.issue_id === issue.id);
        const activeRun = runs.slice(-1)[0];
        const detail = el("ma-detail");
        if (detail && activeRun) {
          const terminalPre = detail.querySelector(".ma-terminal-block pre.ma-agent-terminal");
          const summaryEl = detail.querySelector(".ma-terminal-summary");
          const isRunning = activeRun.status === "running";
          const statusIcon = isRunning ? "🟢 [运行中]" : (activeRun.status === "failed" ? "🔴 [执行失败]" : "⚪ [已完成]");
          if (summaryEl) {
            summaryEl.textContent = `🖥️ Agent 执行过程输出 ${statusIcon} · ${activeRun.id} · 环境: ${activeRun.runtime_id || "本地"}`;
          }
          if (terminalPre) {
            const outputText = activeRun.output ? activeRun.output : (isRunning ? "Agent 正在启动并执行任务，等待第一批输出..." : "本次运行无标准控制台输出。");
            if (terminalPre.textContent !== outputText) {
              const shouldScroll = terminalPre.scrollTop + terminalPre.clientHeight >= terminalPre.scrollHeight - 30 || isRunning;
              terminalPre.textContent = outputText;
              if (shouldScroll) {
                terminalPre.scrollTop = terminalPre.scrollHeight;
              }
            }
          }
        }
      }
    },

    renderMultiAgentJob() {
      const container = el("ma-issues"); container.replaceChildren();
      const job = this.multiAgentJob;
      const problems = el("ma-problems"); problems.replaceChildren();
      el("ma-cancel").disabled = !job || job.issues[0].status !== "in_progress";
      const deleteBtn = el("btn-ma-delete-job");
      if (deleteBtn) deleteBtn.disabled = !job;
      if (!job) { el("ma-progress").textContent = ""; el("ma-detail").replaceChildren(); return; }
      const components = job.issues.filter(issue => issue.kind === "component");
      const submitted = components.filter(issue => !issue.unverified && ["in_review", "done"].includes(issue.status)).length;
      const checks = job.issues.filter(issue => issue.kind === "verification");
      const gaps = job.issues.filter(issue => issue.unverified && issue.kind !== "root");
      el("ma-progress").textContent = `${states[job.issues[0].status]} · 组件结果 ${submitted}/${components.length} · 交叉验证 ${checks.filter(issue => !issue.unverified && ["in_review", "done"].includes(issue.status)).length}/${checks.length} · 未完成验证 ${gaps.length} · 调度异常 ${(job.problems || []).length} · 证据 ${(job.evidence || []).length} · 配置版本 ${job.config.revision}`;
      if ((job.problems || []).length) {
        problems.append(text("h4", "调度与验证问题"));
        if (gaps.length) problems.append(text("p", "存在未完成的验证，最终结果将保留验证缺口，需补充专家、日志范围或人工核查。"));
        job.problems.forEach(problem => {
          const row = text("p", `${problem.severity === "error" ? "需处理" : "提示"} · ${problem.code} · ${problem.message} · 专家 ${problem.agent_id || "未匹配"} `);
          row.append(button("查看相关 Issue", () => { this.multiAgentDetailID = problem.issue_id; this.renderMultiAgentDetail(); })); problems.append(row);
        });
      }
      const card = (issue, depth) => {
        const node = document.createElement("div"); node.className = "ma-issue"; node.style.marginLeft = `${depth * 16}px`;
        const statusLabel = issue.unverified ? "未完成验证" : issue.phase === "waiting_verification" && issue.status === "todo" ? "等待互证 / 续跑" : (states[issue.status] || issue.status);
        node.append(button(`${statusLabel} · ${issue.title}`, () => { this.multiAgentDetailID = issue.id; this.renderMultiAgentDetail(); }));
        const agent = job.config.agents.find(item => item.id === issue.agent_id);
        const run = (job.runs || []).filter(item => item.issue_id === issue.id).slice(-1)[0];
        let progress = `专家：${agent?.name || issue.agent_id} · 阶段：${issue.phase} · 执行 ${issue.attempts} 次`;
        if (run) progress += ` · 环境：${run.runtime_id} · ${Math.max(0, Math.floor(((run.status === "running" ? Date.now() : new Date(run.completed_at).getTime()) - new Date(run.started_at).getTime()) / 1000))} 秒`;
        node.append(text("p", progress));
        if (issue.error) node.append(text("p", "问题原因：" + issue.error));
        if (issue.status === "todo" && issue.queued_at && new Date(issue.queued_at).getTime() > 0) node.append(text("p", `本级排队期限：${new Date(new Date(issue.queued_at).getTime() + (job.config.queue_timeout_sec || 600) * 1000).toLocaleString()}`));
        if (issue.question) node.append(text("p", "验证问题：" + issue.question));
        if (issue.status === "todo") {
          const pending = (issue.dependencies || []).filter(id => !["in_review", "done"].includes(job.issues.find(item => item.id === id)?.status));
          if (pending.length) node.append(text("p", "等待依赖：" + pending.map(id => job.issues.find(item => item.id === id)?.title || id).join("、")));
          else if (agent?.executor === "remote") node.append(text("p", "等待指定远程执行环境领取任务"));
        }
        if (issue.status === "blocked" && issue.attempts < 3) node.append(button("重试", () => this.retryMultiAgentIssue(issue.id)));
        return node;
      };
      if (el("ma-view").value === "board") {
        container.style.flexDirection = "row"; container.style.overflowX = "auto";
        Object.entries(states).forEach(([state, label]) => { const column = document.createElement("section"); column.style.cssText = "min-width:250px;flex:1;"; column.append(text("h4", label)); job.issues.filter(issue => issue.status === state).forEach(issue => column.append(card(issue, 0))); container.append(column); });
      } else {
        container.style.flexDirection = "column";
        const walk = (parent, depth) => job.issues.filter(issue => (issue.parent_id || "") === parent).forEach(issue => { container.append(card(issue, depth)); walk(issue.id, depth + 1); });
        walk("", 0);
      }
      el("ma-events").textContent = (job.events || []).slice(-100).map(event => `${new Date(event.at).toLocaleTimeString()} ${event.type} ${event.message}`).join("\n");
      const bbCard = el("ma-blackboard-card");
      if (bbCard) {
        const bb = job.blackboard || { events: [], hypotheses: [] };
        const eventsList = el("ma-blackboard-events");
        const hypList = el("ma-blackboard-hypotheses");
        const stats = el("ma-blackboard-stats");
        if (stats) stats.textContent = `事件 ${(bb.events || []).length} 条 · 假设 ${(bb.hypotheses || []).length} 项`;
        if (eventsList) {
          eventsList.replaceChildren();
          if (!(bb.events || []).length) {
            eventsList.append(text("p", "暂无黑板事实事件（由专家通过 post_blackboard_event 贡献）"));
          } else {
            bb.events.forEach(ev => {
              const item = document.createElement("div");
              item.style.marginBottom = "6px";
              item.style.borderBottom = "1px dashed var(--border-color)";
              item.style.paddingBottom = "4px";
              item.append(text("div", `[${ev.timestamp || "时间未指定"}] [${ev.source || "未知来源"}]`));
              item.append(text("div", ev.summary));
              if ((ev.evidence_ids || []).length) {
                item.append(text("div", "证据: " + ev.evidence_ids.join(", ")));
              }
              eventsList.append(item);
            });
          }
        }
        if (hypList) {
          hypList.replaceChildren();
          if (!(bb.hypotheses || []).length) {
            hypList.append(text("p", "暂无假设树节点（由专家通过 post_blackboard_hypothesis 贡献）"));
          } else {
            bb.hypotheses.forEach(h => {
              const item = document.createElement("div");
              item.style.marginBottom = "6px";
              item.style.borderBottom = "1px dashed var(--border-color)";
              item.style.paddingBottom = "4px";
              const statusMap = { verified: "✅ 已验证", refuted: "❌ 已驳回", proposed: "💡 探索中", insufficient: "⚠️ 证据不足" };
              item.append(text("div", `${statusMap[h.status] || h.status} · 组件：${h.component || "全局"}${h.confidence ? " · 置信度: " + (h.confidence * 100).toFixed(0) + "%" : ""}`));
              item.append(text("div", h.statement));
              if ((h.evidence_ids || []).length) {
                item.append(text("div", "支持证据: " + h.evidence_ids.join(", ")));
              }
              if ((h.counter_evidence_ids || []).length) {
                item.append(text("div", "反驳证据: " + h.counter_evidence_ids.join(", ")));
              }
              hypList.append(item);
            });
          }
        }
      }
      const guidanceList = el("ma-guidance-list");
      if (guidanceList) {
        guidanceList.replaceChildren();
        const guides = job.human_guidance || [];
        if (!guides.length) {
          guidanceList.append(text("p", "暂无专家指导。在上方输入框中随时输入指导建议并注入。"));
        } else {
          guides.forEach(g => {
            const item = document.createElement("div");
            item.style.marginBottom = "6px";
            item.style.borderLeft = "3px solid var(--primary-color)";
            item.style.paddingLeft = "8px";
            item.append(text("div", `${g.author} · ${new Date(g.created_at).toLocaleTimeString()}`));
            item.append(text("div", g.content));
            guidanceList.append(item);
          });
        }
      }
      if (!this.multiAgentDetailID || !job.issues.some(issue => issue.id === this.multiAgentDetailID)) this.multiAgentDetailID = job.issues.find(issue => issue.kind === "synthesis")?.id;
      this.renderMultiAgentDetail();
    },

    renderMultiAgentDetail() {
      const job = this.multiAgentJob;
      const issue = job?.issues.find(item => item.id === this.multiAgentDetailID);
      const detail = el("ma-detail");
      if (!issue) { detail.replaceChildren(); detail.dataset.version = ""; return; }
      const runs = (job.runs || []).filter(run => run.issue_id === issue.id);
      const activeRun = runs.slice(-1)[0];
      const version = `${job.id}:${issue.id}:${issue.memory_revision}:${issue.status}:${(job.evidence || []).length}:${runs.length}:${activeRun?.id}:${activeRun?.status}`;
      if (detail.dataset.version === version) {
        this.updateMultiAgentLiveProgress();
        return;
      }
      detail.dataset.version = version;
      detail.replaceChildren();
      detail.append(text("h4", issue.title));
      detail.append(text("p", `Issue ${issue.id} · 记忆版本 ${issue.memory_revision}`));

      if (activeRun) {
        const terminalBlock = document.createElement("details");
        terminalBlock.className = "ma-terminal-block";
        terminalBlock.open = true;

        const isRunning = activeRun.status === "running";
        const statusIcon = isRunning ? "🟢 [运行中]" : (activeRun.status === "failed" ? "🔴 [执行失败]" : "⚪ [已完成]");
        const summaryText = `🖥️ Agent 执行过程输出 ${statusIcon} · ${activeRun.id} · 环境: ${activeRun.runtime_id || "本地"}`;

        const summary = document.createElement("summary");
        summary.className = "ma-terminal-summary";
        summary.textContent = summaryText;

        const pre = document.createElement("pre");
        pre.className = "ma-agent-terminal";
        const outputText = activeRun.output ? activeRun.output : (isRunning ? "Agent 正在启动并执行任务，等待第一批输出..." : "本次运行无标准控制台输出。");
        pre.textContent = outputText;

        terminalBlock.append(summary, pre);
        detail.append(terminalBlock);

        requestAnimationFrame(() => {
          pre.scrollTop = pre.scrollHeight;
        });
      }

      if (issue.unverified) detail.append(text("p", "未完成验证：" + issue.error));
      if (issue.source_issue_id) detail.append(text("p", `验证来源：${issue.source_issue_id}\n验证目标：${issue.target_issue_id || issue.component}`));
      const messages = (job.messages || []).filter(message => message.from_issue_id === issue.id || message.to_issue_id === issue.id || message.thread_id === issue.id);
      if (messages.length) {
        detail.append(text("h4", "互证对话"));
        messages.forEach(message => {
          const label = { request: "请求", reply: "回复", unavailable: "未能验证" }[message.kind] || message.kind;
          const statusTag = message.status === "agreed" ? " [达成共识]" : message.status === "diverged" ? " [收敛终止]" : "";
          const roundTag = message.round ? ` [第 ${message.round} 轮]` : "";
          const block = document.createElement("details"); block.open = true;
          block.append(text("summary", `#${message.sequence}${roundTag} ${label}${statusTag} · ${message.agent_id || "平台"} · ${new Date(message.at).toLocaleTimeString()}`));
          block.append(text("p", `${message.from_issue_id} → ${message.to_issue_id}\n${message.body}`));
          if (message.verdict) block.append(text("p", "互证判断：" + message.verdict));
          (message.evidence_ids || []).forEach(id => {
            const item = (job.evidence || []).find(entry => entry.id === id);
            if (item) block.append(text("pre", `${id} · ${item.file}:${item.line_start}-${item.line_end}\n${item.content}`));
          });
          block.append(button("查看互证子 Issue", () => { this.multiAgentDetailID = message.thread_id; this.renderMultiAgentDetail(); }));
          detail.append(block);
        });
      }
      if (issue.result) detail.append(text("p", issue.result.report || issue.result.summary));
      if (issue.memory) { const memory = document.createElement("details"); memory.append(text("summary", "查看持久化分析状态"), text("p", issue.memory)); detail.append(memory); }
      if (runs.length) {
        detail.append(text("h4", "执行历史与运行记录"));
        runs.forEach(run => {
          const runBlock = document.createElement("details");
          runBlock.style.marginBottom = "8px";
          const runStatus = run.status === "running" ? "🟢 运行中" : run.status === "failed" ? "🔴 失败" : "⚪ 完成";
          const cleanLabel = run.cleanup_status === "cleaned" ? " · 🧹 目录已清理" : (run.cleanup_status === "cleaning" ? " · ⏳ 正在清理" : (run.cleanup_status === "cleanup_failed" ? " · ⚠️ 清理失败" : ""));
          const instLabel = run.execution_instance_id ? ` · 实例: ${run.execution_instance_id}` : "";
          const isNative = Boolean(run.execution_instance_id || (run.runtime_id && this.multiAgentRuntimes?.find(r => r.id === run.runtime_id)?.host_capability?.host_native));
          const execType = isNative ? `宿主机原生执行 (${run.runtime_id || "本地"})` : (run.runtime_id ? `远端客户端执行 (${run.runtime_id})` : "平台内置执行");
          runBlock.append(text("summary", `${run.id} · ${runStatus} · ${execType}${instLabel}${cleanLabel} · Token ${run.usage?.total_tokens || "未提供"}`));
          if (run.cleanup_error) {
            runBlock.append(text("p", "清理告警：" + run.cleanup_error));
          }
          if (run.output) {
            const runPre = document.createElement("pre");
            runPre.className = "ma-agent-terminal";
            runPre.textContent = run.output;
            runBlock.append(runPre);
          } else {
            runBlock.append(text("p", "无保存的控制台输出。"));
          }
          detail.append(runBlock);
        });
      }
      const evidence = issue.kind === "synthesis" ? (job.evidence || []) : (job.evidence || []).filter(item => item.issue_id === issue.id);
      evidence.forEach(item => {
        const block = document.createElement("details");
        let verTag = " [待核验来源]";
        if (item.verified) {
          verTag = " [已核验权威来源]";
        } else if (item.client_reported) {
          verTag = " [客户端上报未核验]";
        }
        block.append(text("summary", `${item.id}${verTag} · ${item.file}:${item.line_start}-${item.line_end}`), text("pre", item.content));
        detail.append(block);
      });
    },

    async cancelMultiAgentJob() {
      if (!this.multiAgentJob) return;
      try { await this.multiAgentRequest(`jobs/${this.multiAgentJob.id}/cancel`, "POST", {}); await this.selectMultiAgentJob(this.multiAgentJob.id); }
      catch (error) { this.showNotification(error.message, "danger"); }
    },

    async retryMultiAgentIssue(id) {
      try { await this.multiAgentRequest(`jobs/${this.multiAgentJob.id}/retry/${id}`, "POST", {}); await this.selectMultiAgentJob(this.multiAgentJob.id); }
      catch (error) { this.showNotification(error.message, "danger"); }
    },

    async openMultiAgentAdmin() {
      if (this.currentUser?.role !== "admin") { this.showNotification("仅管理员可以配置 Agent 专家。", "warning"); return; }
      return this.navigateMultiAgentTab("multi-agent-admin");
    },

    async loadMultiAgentAdmin() {
      if (this.currentUser?.role !== "admin") { this.showNotification("仅管理员可以配置 Agent 专家。", "warning"); return; }
      try {
        const owner = this.currentUser.username;
        if (!this.multiAgentConfigDirty || this.multiAgentConfigOwner !== owner) {
          const config = await this.multiAgentRequest("config");
          if (this.currentUser?.role !== "admin" || this.currentUser.username !== owner) return;
          this.multiAgentConfig = config;
          this.multiAgentConfigDirty = false;
        }
        if (this.currentUser?.role !== "admin" || this.currentUser.username !== owner) return;
        this.multiAgentConfigOwner = owner;
        this.multiAgentConfig.agents ||= []; this.multiAgentConfig.bindings ||= [];
        el("ma-runtime-secret").textContent = ""; el("ma-admin-message").textContent = "";
        this.renderMultiAgentConfig();
        this.switchMultiAgentAdminTab("agents");
        this.closeMultiAgentExpertEditor();
        await this.refreshMultiAgentRuntimes();
      } catch (error) { this.showNotification(error.message, "danger"); }
    },

    switchMultiAgentAdminTab(tab) {
      if (tab === "agents" && this.multiAgentConfig) this.renderMultiAgentExpertList();
      ["agents", "bindings", "runtimes"].forEach(name => {
        const active = name === tab;
        el("ma-panel-" + name).hidden = !active;
        const control = el("ma-tab-" + name);
        control.classList.toggle("btn-primary", active); control.classList.toggle("btn-secondary", !active);
        control.setAttribute("aria-selected", String(active));
      });
    },

    captureMultiAgentPolicy() {
      const cfg = this.multiAgentConfig;
      cfg.sre_agent_id = el("ma-sre-agent").value;
      cfg.general_agent_id = el("ma-general-agent").value;
      cfg.queue_timeout_sec = Number(el("ma-queue-timeout").value);
      if (el("ma-agent-timeout")) cfg.agent_timeout_sec = Number(el("ma-agent-timeout").value || 1800);
      if (el("ma-job-timeout")) cfg.job_timeout_hours = Number(el("ma-job-timeout").value || 8);
      if (el("ma-debate-rounds")) cfg.debate_rounds_limit = Number(el("ma-debate-rounds").value || 2);
    },

    markMultiAgentConfigDirty() {
      this.captureMultiAgentPolicy();
      this.multiAgentConfigDirty = true;
      this.renderMultiAgentConfigState();
    },

    renderMultiAgentConfigState() {
      const cfg = this.multiAgentConfig;
      el("ma-config-state").textContent = `配置版本 ${cfg.revision || 0} · ${cfg.agents.length} 个 Agent · ${cfg.bindings.length} 项组件分工。修改自动持久化生效，仅影响新诊断任务。`;
    },

    renderMultiAgentConfig() {
      const cfg = this.multiAgentConfig;
      ["ma-binding-agent", "ma-binding-fallback", "ma-sre-agent", "ma-general-agent"].forEach(id => {
        const select = el(id); select.replaceChildren();
        if (id === "ma-binding-agent" || id === "ma-sre-agent") { const option = text("option", "请选择 Agent"); option.value = ""; select.append(option); }
        if (id === "ma-binding-fallback") { const option = text("option", "不使用备用专家"); option.value = ""; select.append(option); }
        if (id === "ma-general-agent") { const option = text("option", "未配置通用专家（无法分发时上报验证缺口）"); option.value = ""; select.append(option); }
        cfg.agents.forEach(agent => { const option = text("option", `${agent.name || agent.id} (${agent.id})`); option.value = agent.id; select.append(option); });
      });
      el("ma-sre-agent").value = cfg.sre_agent_id || "";
      el("ma-general-agent").value = cfg.general_agent_id || "";
      el("ma-queue-timeout").value = cfg.queue_timeout_sec || 600;
      if (el("ma-agent-timeout")) el("ma-agent-timeout").value = cfg.agent_timeout_sec || 1800;
      if (el("ma-job-timeout")) el("ma-job-timeout").value = cfg.job_timeout_hours || 8;
      if (el("ma-debate-rounds")) el("ma-debate-rounds").value = cfg.debate_rounds_limit || 2;
      this.renderMultiAgentExpertList();
      const agentName = id => cfg.agents.find(agent => agent.id === id)?.name || id || "未配置";
      const bindings = el("ma-bindings"); bindings.replaceChildren();
      cfg.bindings.forEach((binding, idx) => {
        const row = document.createElement("tr");
        const fa = binding.file_access;
        const faCell = document.createElement("td");
        const badge = document.createElement("span");
        badge.className = "badge";
        if (!fa || fa.mode === "legacy") {
          badge.style.cssText = "background: #475569; color: #fff; padding: 2px 6px; font-size: 0.75rem;";
          badge.textContent = "旧版自动匹配 (兼容)";
        } else {
          const incCount = fa.include ? fa.include.length : 0;
          const excCount = fa.exclude ? fa.exclude.length : 0;
          badge.style.cssText = "background: #0284c7; color: #fff; padding: 2px 6px; font-size: 0.75rem;";
          badge.textContent = `自定义 (${incCount} 允许, ${excCount} 排除)`;
        }
        faCell.append(badge);

        row.append(
          text("td", binding.component),
          text("td", agentName(binding.agent_id)),
          text("td", binding.fallback_agent_id ? agentName(binding.fallback_agent_id) : "无"),
          faCell
        );

        const actions = document.createElement("td");
        const group = document.createElement("div");
        group.className = "ma-actions";
        group.append(button("编辑", () => this.editMultiAgentBinding(idx)));
        group.append(button("移除", async () => {
          this.captureMultiAgentPolicy();
          cfg.bindings = cfg.bindings.filter(item => item !== binding);
          if (this.multiAgentEditingBindingIndex === idx) this.cancelMultiAgentBindingEdit();
          this.renderMultiAgentConfig();
          await this.publishMultiAgentConfig();
        }));
        actions.append(group);
        row.append(actions);
        bindings.append(row);
      });
      this.populateMultiAgentPreviewArchives();
      this.renderMultiAgentConfigState();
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
        const executor = text("td", isRemote ? `${environments.join("、") || "未选择执行环境"}\n执行器：${agent.executor_id || "客户端默认"}${isHostNative ? " (独立执行目录/结束清理)" : ""}` : "使用 Manager 模型配置"); executor.className = "ma-multiline"; row.append(executor);
        const assignments = cfg.bindings.filter(binding => binding.agent_id === agent.id || binding.fallback_agent_id === agent.id).map(binding => binding.component + (binding.fallback_agent_id === agent.id ? "（备用）" : ""));
        if (cfg.sre_agent_id === agent.id) assignments.push("SRE 汇总");
        if (cfg.general_agent_id === agent.id) assignments.push("通用兜底");
        row.append(text("td", assignments.join("、") || "待分配组件"));
        const actions = document.createElement("td"); const group = document.createElement("div"); group.className = "ma-actions";
        group.append(button("编辑", () => this.editMultiAgentExpert(agent.id)), button("移除", () => this.removeMultiAgentExpert(agent.id))); actions.append(group); row.append(actions); agents.append(row);
      });
    },

    editMultiAgentExpert(id) {
      const agent = this.multiAgentConfig.agents.find(item => item.id === id);
      this.multiAgentEditingID = agent?.id || null;
      el("ma-agent-editor").hidden = false;
      el("ma-agent-editor-title").textContent = agent ? `编辑 Agent：${agent.name || agent.id}` : "新增 Agent";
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

      el("ma-agent-name").value = agent?.name || "";
      el("ma-agent-instructions").value = agent?.instructions || "";
      el("ma-agent-knowledge").value = agent?.knowledge || "";
      el("ma-agent-executor").value = agent?.executor || "builtin";
      this.renderMultiAgentRuntimeChoices(agent?.runtime_ids || []);
      this.renderMultiAgentExecutorChoices(agent?.executor_id || "");
      this.toggleMultiAgentExecutor();
      el("ma-agent-editor").scrollIntoView({ block: "nearest", behavior: "smooth" });
      el("ma-agent-name").focus();
    },

    closeMultiAgentExpertEditor() {
      el("ma-agent-editor").hidden = true;
      this.multiAgentEditingID = null;
    },

    toggleMultiAgentExecutor() {
      el("ma-agent-remote-fields").hidden = el("ma-agent-executor").value !== "remote";
    },

    renderMultiAgentRuntimeChoices(selectedIDs) {
      const select = el("ma-agent-runtimes");
      const chosen = selectedIDs || Array.from(select.selectedOptions).map(option => option.value);
      select.replaceChildren();
      const ids = new Set([...this.multiAgentRuntimes.map(runtime => runtime.id), ...chosen]);
      ids.forEach(id => {
        const runtime = this.multiAgentRuntimes.find(item => item.id === id);
        const option = text("option", `${runtime?.name || id} · ${runtime?.approved ? "已批准" : "未批准 / 不可用"} · ${id}`);
        option.value = id; option.selected = chosen.includes(id); select.append(option);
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

      this.multiAgentRuntimes.forEach(runtime => {
        const rtLabel = `${runtime.name || runtime.id} (${runtime.approved ? "已批准" : "未批准"})`;
        const caps = runtime.agents || [];
        if (caps.length > 0) {
          caps.forEach(cap => {
            const opt = document.createElement("option");
            opt.value = cap.id;
            opt.dataset.runtimeId = runtime.id;
            opt.textContent = `[${rtLabel}] ${cap.name || cap.id} · ${cap.id}${cap.available ? "" : " (不可用)"}`;
            if (cap.id === selectedExecutorID) {
              opt.selected = true;
              foundSelected = true;
            }
            select.append(opt);
          });
        } else {
          const opt = document.createElement("option");
          opt.value = runtime.id;
          opt.dataset.runtimeId = runtime.id;
          opt.textContent = `[${rtLabel}] 客户端默认执行器`;
          if (runtime.id === selectedExecutorID) {
            opt.selected = true;
            foundSelected = true;
          }
          select.append(opt);
        }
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
    },

    onMultiAgentExecutorChoiceChange() {
      const select = el("ma-agent-local-executor");
      if (!select) return;
      const selectedOption = select.selectedOptions ? select.selectedOptions[0] : (select.children ? select.children.find(o => o.selected) : null);
      const runtimeId = selectedOption?.dataset?.runtimeId;
      if (runtimeId) {
        const runtimesSelect = el("ma-agent-runtimes");
        if (runtimesSelect) {
          const options = runtimesSelect.options || runtimesSelect.children || [];
          for (const opt of options) {
            if (opt.value === runtimeId) {
              opt.selected = true;
            }
          }
        }
      }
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
    },

    async saveMultiAgentExpert() {
      const cfg = this.multiAgentConfig;
      this.captureMultiAgentPolicy();
      let expertId = el("ma-agent-id").value.trim();
      if (!expertId) {
        expertId = this.generateMultiAgentExpertID();
        el("ma-agent-id").value = expertId;
      }
      const agent = { id: expertId, name: el("ma-agent-name").value.trim(), instructions: el("ma-agent-instructions").value.trim(), knowledge: el("ma-agent-knowledge").value, executor: el("ma-agent-executor").value, runtime_ids: [] };
      let executorId = "";
      if (agent.executor === "remote") {
        const customInput = el("ma-agent-custom-executor-input");
        if (customInput && customInput.style.display !== "none" && customInput.value.trim()) {
          executorId = customInput.value.trim();
        } else {
          executorId = el("ma-agent-local-executor")?.value?.trim() || "";
        }
      }
      agent.executor_id = executorId;
      if (agent.executor === "remote") agent.runtime_ids = Array.from(el("ma-agent-runtimes").selectedOptions).map(option => option.value);
      const error = !agent.id || !agent.instructions ? "请填写 Agent ID 和角色职责。" : !this.multiAgentEditingID && cfg.agents.some(item => item.id === agent.id) ? "该 Agent ID 已存在，请使用不同 ID；修改已有 Agent 请点击列表中的编辑。" : agent.executor === "remote" && !agent.runtime_ids.length ? "请选择至少一个远程执行环境，或先在“执行环境”注册客户端。" : "";
      if (error) { el("ma-agent-editor-message").textContent = error; return; }
      const index = cfg.agents.findIndex(item => item.id === this.multiAgentEditingID);
      if (index >= 0) cfg.agents[index] = agent; else cfg.agents.push(agent);
      if (!cfg.sre_agent_id) cfg.sre_agent_id = agent.id;
      this.closeMultiAgentExpertEditor();
      this.renderMultiAgentConfig();
      await this.publishMultiAgentConfig();
    },

    async removeMultiAgentExpert(id) {
      this.captureMultiAgentPolicy();
      const cfg = this.multiAgentConfig;
      if (cfg.sre_agent_id === id || cfg.general_agent_id === id || cfg.bindings.some(binding => binding.agent_id === id || binding.fallback_agent_id === id)) {
        el("ma-admin-message").textContent = "此 Agent 仍被组件分工、SRE 或兜底策略引用，请先调整相关分工再移除。"; return;
      }
      cfg.agents = cfg.agents.filter(agent => agent.id !== id);
      if (this.multiAgentEditingID === id) this.closeMultiAgentExpertEditor();
      this.renderMultiAgentConfig();
      await this.publishMultiAgentConfig();
    },

    onMultiAgentBindingModeChange() {
      const mode = el("ma-binding-mode")?.value;
      const customRules = el("ma-binding-custom-rules");
      if (customRules) {
        customRules.style.display = (mode === "legacy") ? "none" : "block";
      }
    },

    addMultiAgentCommonPresets() {
      const presets = [
        "**/messages",
        "**/messages.*",
        "**/messages-*",
        "**/syslog",
        "**/syslog.*",
        "**/syslog-*",
        "**/dmesg",
        "**/dmesg.*",
        "**/*.conf",
        "**/*.cfg",
        "**/*.ini"
      ];
      const textarea = el("ma-binding-include");
      if (!textarea) return;
      const current = textarea.value.trim();
      const lines = current ? current.split("\n").map(s => s.trim()).filter(Boolean) : [];
      presets.forEach(p => {
        if (!lines.includes(p)) lines.push(p);
      });
      textarea.value = lines.join("\n");
      this.markMultiAgentConfigDirty();
    },

    editMultiAgentBinding(index) {
      const cfg = this.multiAgentConfig;
      if (!cfg || !cfg.bindings || !cfg.bindings[index]) return;
      const binding = cfg.bindings[index];
      this.multiAgentEditingBindingIndex = index;

      el("ma-binding-component").value = binding.component || "";
      el("ma-binding-agent").value = binding.agent_id || "";
      el("ma-binding-fallback").value = binding.fallback_agent_id || "";

      const fa = binding.file_access;
      if (fa && fa.mode === "legacy") {
        el("ma-binding-mode").value = "legacy";
        el("ma-binding-include").value = "";
        el("ma-binding-exclude").value = "";
      } else {
        el("ma-binding-mode").value = "custom";
        el("ma-binding-include").value = (fa?.include || []).join("\n");
        el("ma-binding-exclude").value = (fa?.exclude || []).join("\n");
      }
      this.onMultiAgentBindingModeChange();

      const btnSave = el("btn-save-binding");
      if (btnSave) btnSave.textContent = "保存分工修改";
      const btnCancel = el("btn-cancel-binding-edit");
      if (btnCancel) btnCancel.style.display = "inline-block";
      const status = el("ma-binding-edit-status");
      if (status) {
        status.style.display = "inline-block";
        status.textContent = `正在编辑分工：${binding.component}`;
      }
      el("ma-binding-component").focus();
    },

    cancelMultiAgentBindingEdit() {
      this.multiAgentEditingBindingIndex = -1;
      el("ma-binding-component").value = "";
      el("ma-binding-agent").value = "";
      el("ma-binding-fallback").value = "";
      el("ma-binding-mode").value = "custom";
      el("ma-binding-include").value = "";
      el("ma-binding-exclude").value = "";
      this.onMultiAgentBindingModeChange();

      const btnSave = el("btn-save-binding");
      if (btnSave) btnSave.textContent = "添加 / 保存组件分工";
      const btnCancel = el("btn-cancel-binding-edit");
      if (btnCancel) btnCancel.style.display = "none";
      const status = el("ma-binding-edit-status");
      if (status) status.style.display = "none";
    },

    async saveMultiAgentBinding() {
      const cfg = this.multiAgentConfig;
      this.captureMultiAgentPolicy();
      const component = el("ma-binding-component").value.trim();
      const agentID = el("ma-binding-agent").value;
      if (!component || !agentID) {
        el("ma-admin-message").textContent = "请填写业务组件并选择主分析 Agent。";
        return;
      }
      if (el("ma-binding-fallback").value === agentID) {
        el("ma-admin-message").textContent = "备用 Agent 应与主分析 Agent 不同。";
        return;
      }

      const mode = el("ma-binding-mode").value;
      let fileAccess = null;
      if (mode === "legacy") {
        fileAccess = { mode: "legacy", include: [], exclude: [] };
      } else {
        const incText = el("ma-binding-include").value || "";
        const excText = el("ma-binding-exclude").value || "";
        const include = incText.split("\n").map(s => s.trim()).filter(Boolean);
        const exclude = excText.split("\n").map(s => s.trim()).filter(Boolean);
        fileAccess = { mode: "custom", include, exclude };
      }

      const newBinding = {
        component,
        agent_id: agentID,
        fallback_agent_id: el("ma-binding-fallback").value,
        file_access: fileAccess
      };

      if (this.multiAgentEditingBindingIndex >= 0 && this.multiAgentEditingBindingIndex < cfg.bindings.length) {
        cfg.bindings[this.multiAgentEditingBindingIndex] = newBinding;
      } else {
        cfg.bindings = cfg.bindings.filter(b => b.component !== component);
        cfg.bindings.push(newBinding);
      }

      this.cancelMultiAgentBindingEdit();
      this.renderMultiAgentConfig();
      await this.publishMultiAgentConfig();
    },

    async populateMultiAgentPreviewArchives() {
      const select = el("ma-preview-archive");
      if (!select) return;
      const currentSelected = select.value;
      select.replaceChildren();
      try {
        let archives = this.archives;
        if (!archives || archives.length === 0) {
          const res = await this.api("/api/archives", "GET");
          if (res.ok) {
            const data = await res.json();
            archives = data.list || data.archives || data || [];
          }
        }
        if (!archives || archives.length === 0) {
          const opt = text("option", "暂无可用归档");
          opt.value = "";
          select.append(opt);
          return;
        }
        archives.forEach(a => {
          const opt = text("option", `${a.filename || a.id} (${a.id})`);
          opt.value = a.id;
          select.append(opt);
        });
        if (currentSelected && archives.some(a => a.id === currentSelected)) {
          select.value = currentSelected;
        } else if (this.currentArchiveId) {
          select.value = this.currentArchiveId;
        }
      } catch (e) {
        const opt = text("option", "加载归档失败");
        opt.value = "";
        select.append(opt);
      }
    },

    setMultiAgentPreviewFilter(filter) {
      this.multiAgentPreviewFilter = filter;
      ["all", "allowed", "denied"].forEach(f => {
        const b = el(`btn-prev-filter-${f}`);
        if (b) {
          if (f === filter) b.classList.add("active");
          else b.classList.remove("active");
        }
      });
      return this.runMultiAgentFilePreview(1);
    },

    async runMultiAgentFilePreview(page = 1) {
      const archiveID = el("ma-preview-archive")?.value;
      if (!archiveID) {
        el("ma-admin-message").textContent = "请先选择一个用于测试规则的日志归档。";
        return;
      }
      const component = (el("ma-binding-component")?.value || "").trim() || "测试组件";
      const mode = el("ma-binding-mode")?.value || "custom";

      let fileAccess = null;
      if (mode === "legacy") {
        fileAccess = { mode: "legacy", include: [], exclude: [] };
      } else {
        const incText = el("ma-binding-include")?.value || "";
        const excText = el("ma-binding-exclude")?.value || "";
        const include = incText.split("\n").map(s => s.trim()).filter(Boolean);
        const exclude = excText.split("\n").map(s => s.trim()).filter(Boolean);
        fileAccess = { mode: "custom", include, exclude };
      }

      const panel = el("ma-preview-panel");
      if (panel) panel.style.display = "block";
      const btn = el("btn-ma-run-preview");
      if (btn) btn.disabled = true;

      try {
        const payload = {
          archive_id: archiveID,
          component: component,
          file_access: fileAccess,
          compare_legacy: true,
          filter: this.multiAgentPreviewFilter || "all",
          page: page,
          page_size: 50
        };
        const data = await this.multiAgentRequest("config/preview-file-access", "POST", payload);
        this.multiAgentPreviewLastData = data;
        this.multiAgentPreviewPage = page;
        this.renderMultiAgentPreviewResult(data);
      } catch (err) {
        el("ma-admin-message").textContent = "预览失败：" + err.message;
      } finally {
        if (btn) btn.disabled = false;
      }
    },

    renderMultiAgentPreviewResult(data) {
      const summary = el("ma-preview-summary");
      if (summary) {
        summary.replaceChildren();
        const makeBadge = (label, val, bg) => {
          const b = document.createElement("span");
          b.className = "badge";
          b.style.cssText = `background: ${bg}; color: #fff; padding: 4px 8px; font-weight: 500;`;
          b.textContent = `${label}：${val}`;
          return b;
        };
        summary.append(
          makeBadge("归档总文件", data.total_files, "#475569"),
          makeBadge("新规则允许", data.allowed_count, "#16a34a"),
          makeBadge("新规则拒绝", data.denied_count, "#dc2626"),
          makeBadge("旧规则允许", data.legacy_allowed_count, "#64748b"),
          makeBadge("迁移新增", `+${data.added_count}`, "#0284c7"),
          makeBadge("迁移减少", `-${data.removed_count}`, "#ea580c")
        );
      }

      const tbody = el("ma-preview-table-body");
      if (!tbody) return;
      tbody.replaceChildren();

      if (!data.entries || data.entries.length === 0) {
        const tr = document.createElement("tr");
        const td = document.createElement("td");
        td.colSpan = 4;
        td.style.cssText = "text-align: center; color: #94a3b8; padding: 24px;";
        td.textContent = (data.total_files === 0)
          ? "当前归档未包含任何文件"
          : (this.multiAgentPreviewFilter === "allowed"
            ? "新规则下没有任何文件被允许访问（规则完全隔离）"
            : "当前过滤条件下没有匹配的文件");
        tr.append(td);
        tbody.append(tr);
      } else {
        data.entries.forEach(item => {
          const tr = document.createElement("tr");
          const tdPath = text("td", item.path);
          tdPath.style.cssText = "word-break: break-all; font-family: monospace;";

          const tdStatus = document.createElement("td");
          const statusBadge = document.createElement("span");
          statusBadge.className = "badge";
          if (item.allowed) {
            statusBadge.style.cssText = "background: #16a34a; color: #fff; padding: 2px 6px;";
            statusBadge.textContent = "✔ 允许";
          } else {
            statusBadge.style.cssText = "background: #dc2626; color: #fff; padding: 2px 6px;";
            statusBadge.textContent = "✖ 拒绝";
          }
          tdStatus.append(statusBadge);

          const tdReason = text("td", item.reason || "-");
          tdReason.style.cssText = "color: #94a3b8; font-size: 0.8rem;";

          const tdLegacy = document.createElement("td");
          const legBadge = document.createElement("span");
          legBadge.className = "badge";
          if (item.legacy_allowed) {
            legBadge.style.cssText = "background: #64748b; color: #fff; padding: 2px 6px;";
            legBadge.textContent = "旧版允许";
          } else {
            legBadge.style.cssText = "background: #334155; color: #94a3b8; padding: 2px 6px;";
            legBadge.textContent = "旧版拒绝";
          }
          tdLegacy.append(legBadge);

          tr.append(tdPath, tdStatus, tdReason, tdLegacy);
          tbody.append(tr);
        });
      }

      const pagination = el("ma-preview-pagination");
      if (pagination) {
        pagination.replaceChildren();
        const curPage = data.page || 1;
        const pageSize = data.page_size || 50;
        const totalPages = Math.ceil(data.total_matched / pageSize) || 1;

        const info = text("span", `第 ${curPage} / ${totalPages} 页 (共 ${data.total_matched} 条)`);
        info.style.cssText = "color: #94a3b8; margin-right: 8px;";
        pagination.append(info);

        const btnPrev = button("上一页", () => this.runMultiAgentFilePreview(curPage - 1));
        btnPrev.disabled = (curPage <= 1);
        const btnNext = button("下一页", () => this.runMultiAgentFilePreview(curPage + 1));
        btnNext.disabled = (!data.has_more);

        pagination.append(btnPrev, btnNext);
      }
    },

    async publishMultiAgentConfig() {
      if (this.multiAgentPublishing) return;
      if (!el("ma-agent-editor").hidden) { el("ma-admin-message").textContent = "请先添加 / 保存正在编辑的 Agent，或取消编辑后再发布配置。"; return; }
      this.captureMultiAgentPolicy();
      if (!this.multiAgentConfig.agents.length || !this.multiAgentConfig.sre_agent_id) { el("ma-admin-message").textContent = "请至少添加一个 Agent，并选择 SRE 汇总 Agent。"; return; }
      this.multiAgentPublishing = true; el("ma-publish-config").disabled = true; el("ma-config-fields").disabled = true;
      try {
        this.multiAgentConfig = await this.multiAgentRequest("config", "PUT", this.multiAgentConfig);
        this.multiAgentConfigDirty = false; this.renderMultiAgentConfig();
        el("ma-admin-message").textContent = `配置版本 ${this.multiAgentConfig.revision} 已启用。`;
      } catch (error) {
        this.multiAgentConfigDirty = true;
        el("ma-admin-message").textContent = error.message;
      }
      finally { this.multiAgentPublishing = false; el("ma-publish-config").disabled = false; el("ma-config-fields").disabled = false; }
    },

    async refreshMultiAgentRuntimes() {
      el("ma-runtime-message").textContent = "正在读取执行环境…";
      try { await this.loadMultiAgentRuntimes(); el("ma-runtime-message").textContent = ""; }
      catch (error) { el("ma-runtime-message").textContent = `执行环境读取失败：${error.message}。仍可添加内置模型 Agent。`; }
    },

    async loadMultiAgentRuntimes() {
      const runtimes = await this.multiAgentRequest("runtimes");
      this.multiAgentRuntimes = runtimes;
      this.renderMultiAgentRuntimeChoices();
      this.renderMultiAgentExecutorChoices(el("ma-agent-local-executor")?.value || "");
      if (this.multiAgentConfig) this.renderMultiAgentExpertList();
      const container = el("ma-runtimes"); container.replaceChildren();
      const options = el("ma-executor-options"); if (options) options.replaceChildren();
      const executorIDs = new Set();
      runtimes.forEach(runtime => {
        const seen = new Date(runtime.last_seen).getTime();
        const online = typeof runtime.online === "boolean" ? runtime.online : (seen > 0 && Math.abs(Date.now() - seen) < 90000);
        const row = document.createElement("tr");
        const identity = text("td", `${runtime.name}\n${runtime.id}\n${runtime.platform || "平台未上报"} · ${runtime.client_version || "旧版客户端"}`); identity.className = "ma-multiline";
        row.append(identity, text("td", `${runtime.approved ? "已批准" : "未批准"} · ${online ? "在线" : "离线"}`));
        const capabilities = text("td", (runtime.agents || []).map(agent => `${agent.name || agent.id} · ${agent.id} (${agent.kind}) · ${agent.available ? "可执行" : "不可用"}${agent.version ? " · " + agent.version : ""}`).join("\n") || "尚未上报执行器，请启动客户端完成注册"); capabilities.className = "ma-multiline"; row.append(capabilities);
        const actions = document.createElement("td");
        actions.append(button(runtime.approved ? "停用" : "批准", async () => {
          try {
            await this.multiAgentRequest("runtimes/" + runtime.id, "PUT", { approved: !runtime.approved });
            await this.loadMultiAgentRuntimes();
          } catch (error) {
            el("ma-admin-message").textContent = error.message;
          }
        }));
        actions.append(button("删除", async () => {
          const cfg = this.multiAgentConfig;
          const referencedBy = (cfg?.agents || []).find(a => (a.runtime_ids || []).includes(runtime.id));
          if (referencedBy) {
            alert(`环境「${runtime.name || runtime.id}」仍被 Agent 专家「${referencedBy.name || referencedBy.id}」引用，请先在 Agent 配置中移除该环境后再删除。`);
            return;
          }
          if (!confirm(`确定要彻底删除执行环境「${runtime.name || runtime.id}」吗？已生成的注册凭据将永久失效。`)) {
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
        row.append(actions);
        (runtime.agents || []).forEach(agent => {
          if (runtime.approved && agent.available && !executorIDs.has(agent.id)) { executorIDs.add(agent.id); if (options) { const option = text("option", agent.name || agent.id); option.value = agent.id; options.append(option); } }
        });
        container.append(row);
      });
      if (!runtimes.length) { const row = document.createElement("tr"); const cell = text("td", "暂无远程执行环境。内置 Agent 可直接配置；远程 Agent 请先生成凭据并注册客户端。"); cell.colSpan = 4; cell.className = "ma-empty"; row.append(cell); container.append(row); }
    },

    async provisionMultiAgentRuntime() {
      try {
        const result = await this.multiAgentRequest("runtimes", "POST", { name: el("ma-runtime-name").value.trim() });
        el("ma-runtime-secret").textContent = `环境 ID：${result.runtime.id}\n注册凭据（仅本次显示，请安全保存）：${result.token}\n客户端使用 DIAGNOSIS_RUNTIME_TOKEN 配置；完成注册后由管理员批准。`;
        await this.loadMultiAgentRuntimes();
      } catch (error) { el("ma-admin-message").textContent = error.message; }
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
        await this.multiAgentRequest(`jobs/${this.multiAgentJob.id}/human-guidance`, "POST", { content });
        if (input) input.value = "";
        this.showNotification("专家指导已成功注入后续 Agent 思维上下文", "success");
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
      grid.innerHTML = "<p style='color: var(--text-muted); font-size: 12px;'>正在加载 Manager 节点安装包信息...</p>";
      try {
        const res = await this.api("/api/diagnosis/client-packages");
        if (!res.ok) throw new Error(await res.text());
        const data = await res.json();

        const pathEl = el("agent-cli-server-path");
        if (pathEl && data.packages_dir) {
          pathEl.textContent = data.packages_dir;
        }

        grid.replaceChildren();
        (data.items || []).forEach(item => {
          const card = document.createElement("div");
          card.style.cssText = "background: var(--bg-card); border: 1px solid var(--border-color); border-radius: 6px; padding: 12px; display: flex; flex-direction: column; justify-content: space-between; gap: 8px;";

          const isWin = item.os === "windows";
          const osIcon = isWin ? "🪟" : "🐧";

          const top = document.createElement("div");
          const title = document.createElement("div");
          title.style.cssText = "font-weight: 600; font-size: 13px; color: var(--text-primary); display: flex; align-items: center; gap: 6px;";
          title.textContent = `${osIcon} ${item.platform_name}`;

          const fileDesc = document.createElement("div");
          fileDesc.style.cssText = "font-size: 11px; color: var(--text-dim); margin-top: 4px; font-family: monospace; word-break: break-all;";
          fileDesc.textContent = item.filename;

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
            const upBtn = document.createElement("button");
            upBtn.type = "button";
            upBtn.className = "btn btn-secondary btn-sm";
            upBtn.style.cssText = "font-size: 12px; padding: 4px 8px;";
            upBtn.textContent = "📤 上传该安装包";
            upBtn.onclick = () => this.triggerAgentCliPackageUpload(item.filename);
            bottom.append(statusRow, upBtn);
          }

          card.append(top, bottom);
          grid.append(card);
        });

      } catch (err) {
        grid.innerHTML = `<p style="color: var(--danger); font-size: 12px;">探测安装包失败: ${this.escape(err.message)}</p>`;
      }
    },

    renderAgentCliConfigTemplate() {
      const templateEl = el("agent-cli-config-template");
      if (!templateEl) return;
      const hostURL = window.location.origin;
      const sampleConfig = {
        manager_url: hostURL,
        token: "<YOUR_RUNTIME_TOKEN>",
        executors: [
          {
            id: "my-codeagent",
            kind: "command",
            command: "codeagent",
            input_mode: "prompt_stdin",
            args: "--session-id {session_id} -p",
            timeout_seconds: 300
          },
          {
            id: "my-opencode",
            kind: "command",
            command: "opencode",
            input_mode: "prompt_stdin",
            args: "run --session {session_id}",
            timeout_seconds: 300
          }
        ]
      };
      templateEl.textContent = JSON.stringify(sampleConfig, null, 2);
    },

    async copyAgentCliConfigTemplate() {
      const templateEl = el("agent-cli-config-template");
      const text = templateEl?.textContent || "";
      if (!text) return;
      try {
        if (navigator.clipboard && navigator.clipboard.writeText) {
          await navigator.clipboard.writeText(text);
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
        if (this.showToast) this.showToast("已成功复制客户端 config.json 示例到剪贴板！", "success");
        else alert("已成功复制客户端 config.json 示例到剪贴板！");
      } catch (err) {
        alert("复制失败，请手动选取复制: " + err.message);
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
      } catch (err) {
        alert("上传安装包失败: " + err.message);
      }
    }
  });
})();
