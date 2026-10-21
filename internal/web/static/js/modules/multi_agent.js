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

    async multiAgentRequest(path, method = "GET", body = null, options = {}) {
      const response = await this.api("/api/diagnosis/" + path, method, body, options);
      if (!response.ok) throw new Error(await response.text());
      return response.json();
    },

    async openMultiAgentCenter() {
      this.openModal("modal-multi-agent");
      el("ma-admin-button").hidden = this.currentUser?.role !== "admin";
      await this.loadMultiAgentJobs();
    },

    closeMultiAgentCenter() {
      clearTimeout(this.multiAgentTimer);
      this.multiAgentTimer = null;
      this.closeModal("modal-multi-agent");
    },

    async createMultiAgentDiagnosis() {
      const ctx = this.workflowAIContext;
      if (!ctx || !(ctx.currentStages || []).length || this.multiAgentCreating) return;
      this.multiAgentCreating = true;
      try {
        const request = {
          archive_id: ctx.archiveID,
          window_start: el("ma-window-start").value.trim(), window_end: el("ma-window-end").value.trim(), priority: Number(el("ma-priority").value),
          workflow: { id: "workflow-diagnosis", name: el("wf-ai-template-select")?.selectedOptions[0]?.text || "业务流诊断", stages: ctx.currentStages, storage_type: ctx.detectedCategory || "ALL" }
        };
        const signature = JSON.stringify(request);
        if (this.multiAgentCreation?.signature !== signature) this.multiAgentCreation = { signature, key: `diagnosis-${Date.now()}-${Math.random().toString(36).slice(2)}` };
        const job = await this.multiAgentRequest("jobs", "POST", request, { headers: { "Idempotency-Key": this.multiAgentCreation.key } });
        this.multiAgentCreation = null;
        this.multiAgentJob = job;
        await this.openMultiAgentCenter();
        await this.selectMultiAgentJob(job.id);
      } catch (error) { this.showNotification(error.message, "danger"); }
      finally { this.multiAgentCreating = false; }
    },

    async loadMultiAgentJobs() {
      try {
        const jobs = await this.multiAgentRequest("jobs");
        const selected = this.multiAgentJob?.id || "";
        const select = el("ma-job-select"); select.replaceChildren(text("option", "选择诊断任务")); select.firstChild.value = "";
        jobs.forEach(job => { const option = text("option", `${job.title} · ${states[job.status] || job.status}${job.problem_count ? " · 异常 " + job.problem_count + " / 未验证 " + (job.unverified_count || 0) : ""} · ${job.id}`); option.value = job.id; select.append(option); });
        if (jobs.some(job => job.id === selected)) { select.value = selected; await this.selectMultiAgentJob(selected); }
        el("ma-message").textContent = jobs.length ? "关闭窗口后后台任务继续执行；可从任务列表恢复查看。" : "暂无诊断任务。请从日志包的业务流窗口发起多 Agent 后台诊断。";
      } catch (error) { el("ma-message").textContent = error.message; }
    },

    async selectMultiAgentJob(id) {
      clearTimeout(this.multiAgentTimer);
      el("ma-job-select").value = id;
      if (!id) { this.multiAgentJob = null; this.renderMultiAgentJob(); return; }
      try {
        const job = await this.multiAgentRequest("jobs/" + encodeURIComponent(id));
        if (el("ma-job-select").value !== id) return;
        const changed = this.multiAgentJob?.id !== job.id || this.multiAgentJob?.revision !== job.revision;
        this.multiAgentJob = job;
        if (changed || !el("ma-issues").childElementCount) this.renderMultiAgentJob();
        if (job.issues[0].status === "in_progress" && el("modal-multi-agent").classList.contains("active")) {
          this.multiAgentTimer = setTimeout(() => this.selectMultiAgentJob(id), 3000);
        }
      } catch (error) { el("ma-message").textContent = error.message; }
    },

    renderMultiAgentJob() {
      const container = el("ma-issues"); container.replaceChildren();
      const job = this.multiAgentJob;
      const problems = el("ma-problems"); problems.replaceChildren();
      el("ma-cancel").disabled = !job || job.issues[0].status !== "in_progress";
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
        const node = document.createElement("div"); node.style.cssText = `padding:12px;border:1px solid var(--border-color);border-radius:8px;margin-left:${depth * 16}px;overflow-wrap:anywhere;`;
        const statusLabel = issue.unverified ? "未完成验证" : issue.phase === "waiting_verification" && issue.status === "todo" ? "等待互证 / 续跑" : (states[issue.status] || issue.status);
        node.append(button(`${statusLabel} · ${issue.title}`, () => { this.multiAgentDetailID = issue.id; this.renderMultiAgentDetail(); }));
        const agent = job.config.agents.find(item => item.id === issue.agent_id);
        const run = (job.runs || []).filter(item => item.issue_id === issue.id).slice(-1)[0];
        let progress = `专家：${agent?.name || issue.agent_id} · 阶段：${issue.phase} · 执行 ${issue.attempts} 次`;
        if (run) progress += ` · 环境：${run.runtime_id} · ${Math.max(0, Math.floor(((run.status === "running" ? Date.now() : new Date(run.completed_at).getTime()) - new Date(run.started_at).getTime()) / 1000))} 秒`;
        node.append(text("p", progress));
        if (issue.error) node.append(text("p", "问题原因：" + issue.error));
        if (issue.status === "todo" && issue.queued_at && new Date(issue.queued_at).getTime() > 0) node.append(text("p", `本级排队期限：${new Date(new Date(issue.queued_at).getTime() + (job.config.queue_timeout_sec || 120) * 1000).toLocaleString()}`));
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
      if (!this.multiAgentDetailID || !job.issues.some(issue => issue.id === this.multiAgentDetailID)) this.multiAgentDetailID = job.issues.find(issue => issue.kind === "synthesis")?.id;
      this.renderMultiAgentDetail();
    },

    renderMultiAgentDetail() {
      const job = this.multiAgentJob;
      const issue = job?.issues.find(item => item.id === this.multiAgentDetailID);
      const detail = el("ma-detail");
      if (!issue) { detail.replaceChildren(); detail.dataset.version = ""; return; }
      const version = `${job.id}:${job.revision}:${issue.id}:${issue.memory_revision}:${issue.status}:${(job.evidence || []).length}:${(job.runs || []).length}`;
      if (detail.dataset.version === version) return;
      detail.dataset.version = version;
      detail.replaceChildren();
      detail.append(text("h4", issue.title));
      detail.append(text("p", `Issue ${issue.id} · 记忆版本 ${issue.memory_revision}`));
      if (issue.unverified) detail.append(text("p", "未完成验证：" + issue.error));
      if (issue.source_issue_id) detail.append(text("p", `验证来源：${issue.source_issue_id}\n验证目标：${issue.target_issue_id || issue.component}`));
      const messages = (job.messages || []).filter(message => message.from_issue_id === issue.id || message.to_issue_id === issue.id || message.thread_id === issue.id);
      if (messages.length) {
        detail.append(text("h4", "互证对话"));
        messages.forEach(message => {
          const label = { request: "请求", reply: "回复", unavailable: "未能验证" }[message.kind] || message.kind;
          const block = document.createElement("details"); block.open = true;
          block.append(text("summary", `#${message.sequence} ${label} · ${message.agent_id || "平台"} · ${new Date(message.at).toLocaleTimeString()}`));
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
      const runs = (job.runs || []).filter(run => run.issue_id === issue.id);
      detail.append(text("p", "执行历史：\n" + runs.map(run => `${run.id} · ${run.status} · ${run.runtime_id} · Token ${run.usage?.total_tokens || "未提供"}`).join("\n")));
      const evidence = issue.kind === "synthesis" ? (job.evidence || []) : (job.evidence || []).filter(item => item.issue_id === issue.id);
      evidence.forEach(item => { const block = document.createElement("details"); block.append(text("summary", `${item.id} · ${item.file}:${item.line_start}-${item.line_end}`), text("pre", item.content)); detail.append(block); });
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
      try {
        this.multiAgentConfig = await this.multiAgentRequest("config");
        this.multiAgentConfig.agents ||= []; this.multiAgentConfig.bindings ||= [];
        this.openModal("modal-multi-agent-admin");
        el("ma-runtime-secret").textContent = ""; el("ma-admin-message").textContent = "";
        this.renderMultiAgentConfig();
        await this.loadMultiAgentRuntimes();
        this.editMultiAgentExpert("");
      } catch (error) { this.showNotification(error.message, "danger"); }
    },

    renderMultiAgentConfig() {
      const cfg = this.multiAgentConfig;
      ["ma-agent-select", "ma-binding-agent", "ma-binding-fallback", "ma-sre-agent", "ma-general-agent"].forEach(id => {
        const select = el(id); select.replaceChildren();
        if (id === "ma-agent-select") { const option = text("option", "新增专家"); option.value = ""; select.append(option); }
        if (id === "ma-binding-fallback") { const option = text("option", "不使用备用专家"); option.value = ""; select.append(option); }
        if (id === "ma-general-agent") { const option = text("option", "未配置通用专家（无法分发时上报验证缺口）"); option.value = ""; select.append(option); }
        cfg.agents.forEach(agent => { const option = text("option", `${agent.name || agent.id} (${agent.id})`); option.value = agent.id; select.append(option); });
      });
      el("ma-sre-agent").value = cfg.sre_agent_id || "";
      el("ma-general-agent").value = cfg.general_agent_id || "";
      el("ma-queue-timeout").value = cfg.queue_timeout_sec || 120;
      const bindings = el("ma-bindings"); bindings.replaceChildren();
      cfg.bindings.forEach(binding => { const row = text("p", `${binding.component} → ${binding.agent_id}${binding.fallback_agent_id ? "（备用：" + binding.fallback_agent_id + "）" : ""} `); row.append(button("移除", () => {
        cfg.sre_agent_id = el("ma-sre-agent").value; cfg.general_agent_id = el("ma-general-agent").value; cfg.queue_timeout_sec = Number(el("ma-queue-timeout").value);
        cfg.bindings = cfg.bindings.filter(item => item !== binding); this.renderMultiAgentConfig();
      })); bindings.append(row); });
    },

    editMultiAgentExpert(id) {
      const agent = this.multiAgentConfig.agents.find(item => item.id === id);
      el("ma-agent-id").value = agent?.id || ""; el("ma-agent-id").disabled = !!agent;
      el("ma-agent-name").value = agent?.name || "";
      el("ma-agent-instructions").value = agent?.instructions || "";
      el("ma-agent-knowledge").value = agent?.knowledge || "";
      el("ma-agent-executor").value = agent?.executor || "builtin";
      el("ma-agent-runtimes").value = (agent?.runtime_ids || []).join(",");
      el("ma-agent-local-executor").value = agent?.executor_id || "";
    },

    saveMultiAgentExpert() {
      const cfg = this.multiAgentConfig;
      cfg.sre_agent_id = el("ma-sre-agent").value;
      cfg.general_agent_id = el("ma-general-agent").value;
      cfg.queue_timeout_sec = Number(el("ma-queue-timeout").value);
      const agent = { id: el("ma-agent-id").value.trim(), name: el("ma-agent-name").value.trim(), instructions: el("ma-agent-instructions").value.trim(), knowledge: el("ma-agent-knowledge").value, executor: el("ma-agent-executor").value, runtime_ids: el("ma-agent-runtimes").value.split(",").map(id => id.trim()).filter(Boolean) };
      agent.executor_id = agent.executor === "remote" ? el("ma-agent-local-executor").value.trim() : "";
      if (!agent.id || !agent.instructions) { el("ma-admin-message").textContent = "请填写专家 ID 和角色职责。"; return; }
      cfg.agents = cfg.agents.filter(item => item.id !== agent.id); cfg.agents.push(agent);
      if (!cfg.sre_agent_id) cfg.sre_agent_id = agent.id;
      this.renderMultiAgentConfig(); el("ma-agent-select").value = agent.id; this.editMultiAgentExpert(agent.id);
      el("ma-admin-message").textContent = "专家已写入草稿，请保存并启用配置。";
    },

    saveMultiAgentBinding() {
      const cfg = this.multiAgentConfig; cfg.sre_agent_id = el("ma-sre-agent").value;
      cfg.general_agent_id = el("ma-general-agent").value; cfg.queue_timeout_sec = Number(el("ma-queue-timeout").value);
      const component = el("ma-binding-component").value.trim(); const agentID = el("ma-binding-agent").value;
      if (!component || !agentID) return;
      cfg.bindings = cfg.bindings.filter(binding => binding.component !== component); cfg.bindings.push({ component, agent_id: agentID, fallback_agent_id: el("ma-binding-fallback").value });
      this.renderMultiAgentConfig();
    },

    async publishMultiAgentConfig() {
      try {
        this.multiAgentConfig.sre_agent_id = el("ma-sre-agent").value;
        this.multiAgentConfig.general_agent_id = el("ma-general-agent").value;
        this.multiAgentConfig.queue_timeout_sec = Number(el("ma-queue-timeout").value);
        this.multiAgentConfig = await this.multiAgentRequest("config", "PUT", this.multiAgentConfig);
        el("ma-admin-message").textContent = `配置版本 ${this.multiAgentConfig.revision} 已启用。`;
      } catch (error) { el("ma-admin-message").textContent = error.message; }
    },

    async loadMultiAgentRuntimes() {
      const runtimes = await this.multiAgentRequest("runtimes");
      const container = el("ma-runtimes"); container.replaceChildren();
      const options = el("ma-executor-options"); options.replaceChildren();
      const executorIDs = new Set();
      runtimes.forEach(runtime => {
        const seen = new Date(runtime.last_seen).getTime();
        const online = seen > 0 && Date.now() - seen < 90000;
        const row = text("p", `${runtime.name} · ${runtime.id} · ${runtime.approved ? "已批准" : "未批准"} · ${online ? "在线" : "离线"} `);
        row.append(button(runtime.approved ? "停用" : "批准", async () => { try { await this.multiAgentRequest("runtimes/" + runtime.id, "PUT", { approved: !runtime.approved }); await this.loadMultiAgentRuntimes(); } catch (error) { el("ma-admin-message").textContent = error.message; } }));
        row.append(text("span", ` · ${runtime.platform || "平台未上报"} · 客户端 ${runtime.client_version || "旧版"}`));
        (runtime.agents || []).forEach(agent => {
          row.append(text("span", `\n执行器 ${agent.id} (${agent.kind}) · ${agent.available ? "可执行" : "不可用"}${agent.version ? " · " + agent.version : ""}`));
          if (runtime.approved && agent.available && !executorIDs.has(agent.id)) { executorIDs.add(agent.id); const option = text("option", agent.name || agent.id); option.value = agent.id; options.append(option); }
        });
        container.append(row);
      });
    },

    async provisionMultiAgentRuntime() {
      try {
        const result = await this.multiAgentRequest("runtimes", "POST", { name: el("ma-runtime-name").value.trim() });
        el("ma-runtime-secret").textContent = `环境 ID：${result.runtime.id}\n注册凭据（仅本次显示，请安全保存）：${result.token}\n客户端使用 DIAGNOSIS_RUNTIME_TOKEN 配置；完成注册后由管理员批准。`;
        await this.loadMultiAgentRuntimes();
      } catch (error) { el("ma-admin-message").textContent = error.message; }
    }
  });
})();
