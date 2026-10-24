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

    renderAgentSquads() {
      const cfg = this.multiAgentConfig;
      const list = el("ma-squad-list"); list.replaceChildren();
      const squads = cfg.squads || [];
      const agentName = id => cfg.agents.find(agent => agent.id === id)?.name || id;
      if (!squads.length) list.append(text("p", "尚未创建自定义小队。先配置 Agent，再选择成员与默认接收者。"));
      squads.forEach(squad => {
        const card = document.createElement("div"); card.className = "card card-body";
        card.append(text("h4", squad.name), text("p", squad.description || "通用协作小队"), text("p", "默认接收者：" + agentName(squad.leader_agent_id)), text("p", "成员：" + squad.member_ids.map(agentName).join("、")));
        const actions = document.createElement("div"); actions.className = "ma-actions";
        actions.append(button("编辑小队", () => this.editAgentSquad(squad.id)), button("移除小队", async () => {
          if (!confirm(`移除小队“${squad.name}”？已创建的任务保留原小队快照。`)) return;
          cfg.squads = squads.filter(item => item.id !== squad.id); this.multiAgentConfigDirty = true;
          el("ma-squad-editor").hidden = true;
          await this.publishMultiAgentConfig(); this.renderAgentSquads();
        }));
        card.append(actions); list.append(card);
      });
      const select = el("ma-squad-task-squad"); const selected = select.value; select.replaceChildren();
      if (!squads.length) { const option = text("option", "请先创建并保存小队"); option.value = ""; select.append(option); }
      squads.forEach(squad => { const option = text("option", `${squad.name} · 默认接收：${agentName(squad.leader_agent_id)}`); option.value = squad.id; select.append(option); });
      if (squads.some(squad => squad.id === selected)) select.value = selected;
    },

    editAgentSquad(id) {
      const cfg = this.multiAgentConfig;
      const squad = (cfg.squads || []).find(item => item.id === id);
      this.squadEditingID = squad?.id || null;
      el("ma-squad-editor").hidden = false;
      el("ma-squad-name").value = squad?.name || "";
      el("ma-squad-description").value = squad?.description || "";
      el("ma-squad-instructions").value = squad?.instructions || "";
      el("ma-squad-editor-message").textContent = "";
      const leader = el("ma-squad-leader"); leader.replaceChildren();
      const members = el("ma-squad-member-picker"); members.replaceChildren();
      cfg.agents.forEach(agent => {
        const label = `${agent.name || agent.id} (${agent.id})`;
        const option = text("option", label); option.value = agent.id; leader.append(option);
        const member = text("option", label); member.value = agent.id; member.selected = (squad?.member_ids || []).includes(agent.id); members.append(member);
      });
      if (squad) leader.value = squad.leader_agent_id;
      el("ma-squad-name").focus();
    },

    async saveAgentSquad() {
      const cfg = this.multiAgentConfig;
      const leader = el("ma-squad-leader").value;
      const name = el("ma-squad-name").value.trim();
      if (!name || !leader) { el("ma-squad-editor-message").textContent = "请填写小队名称，并选择默认接收任务的智能体。"; return; }
      const ids = Array.from(el("ma-squad-member-picker").selectedOptions).map(option => option.value);
      if (!ids.includes(leader)) ids.push(leader);
      const squad = { id: this.squadEditingID || `squad-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`, name, description: el("ma-squad-description").value.trim(), instructions: el("ma-squad-instructions").value, member_ids: ids, leader_agent_id: leader };
      cfg.squads ||= []; const index = cfg.squads.findIndex(item => item.id === squad.id);
      if (index >= 0) cfg.squads[index] = squad; else cfg.squads.push(squad);
      this.squadEditingID = squad.id;
      this.multiAgentConfigDirty = true;
      await this.publishMultiAgentConfig();
      if (!this.multiAgentConfigDirty) el("ma-squad-editor").hidden = true;
      else el("ma-squad-editor-message").textContent = "小队尚未保存，请处理下方配置错误。";
      this.renderAgentSquads();
    },

    async createSquadTask() {
      const message = el("ma-squad-task-message");
      if (this.multiAgentConfigDirty) { message.textContent = "请先同步小队和智能体配置。"; return; }
      const body = { squad_id: el("ma-squad-task-squad").value, title: el("ma-squad-task-title").value.trim(), description: el("ma-squad-task-description").value.trim() };
      if (!body.squad_id || !body.title) { message.textContent = "请选择小队并填写任务标题。"; return; }
      const payload = JSON.stringify(body);
      if (this.squadSubmission?.payload !== payload) this.squadSubmission = { payload, key: `squad-${Date.now()}-${Math.random().toString(36).slice(2)}` };
      el("ma-squad-task-submit").disabled = true;
      try {
        const job = await this.multiAgentRequest("squad-tasks", "POST", body, { headers: { "Idempotency-Key": this.squadSubmission.key } });
        this.squadTaskID = job.id; this.squadSubmission = null;
        message.textContent = "任务已交给默认接收者，由其决定后续分派。";
        el("ma-squad-task-title").value = ""; el("ma-squad-task-description").value = "";
        await this.loadSquadTasks();
      } catch (error) { message.textContent = error.message; }
      finally { el("ma-squad-task-submit").disabled = false; }
    },

    async loadSquadTasks() {
      clearTimeout(this.squadTaskTimer);
      if (this.currentUser?.role !== "admin" || el("ma-panel-squads").hidden) return;
      const owner = this.currentUser.username;
      const sequence = (this.squadLoadSequence || 0) + 1; this.squadLoadSequence = sequence;
      try {
        const jobs = await this.multiAgentRequest("squad-tasks");
        if (this.currentUser?.role !== "admin" || this.currentUser.username !== owner || this.squadLoadSequence !== sequence || el("ma-panel-squads").hidden) return;
        const list = el("ma-squad-tasks"); list.replaceChildren();
        if (!jobs.length) list.append(text("p", "暂无小队任务。任务无需绑定日志归档。"));
        jobs.forEach(job => {
          const row = document.createElement("div"); row.className = "ma-actions";
          row.append(text("span", `${job.title} · ${job.squad?.name || "小队"} · ${states[job.status] || job.status}`), button("查看流程", async () => { this.squadTaskID = job.id; await this.loadSquadTasks(); })); list.append(row);
        });
        if (this.squadTaskID) {
          const job = await this.multiAgentRequest(`jobs/${encodeURIComponent(this.squadTaskID)}`);
          if (this.currentUser?.role !== "admin" || this.currentUser.username !== owner || this.squadLoadSequence !== sequence || el("ma-panel-squads").hidden) return;
          this.squadTaskJob = job; this.renderSquadTask(job);
        }
        el("ma-squad-task-message").textContent = "";
        if (jobs.some(job => job.status === "in_progress")) this.squadTaskTimer = setTimeout(() => this.loadSquadTasks(), 2000);
      } catch (error) { el("ma-squad-task-message").textContent = error.message; }
    },

    renderSquadTask(job) {
      const root = job.issues[0];
      el("ma-squad-task-detail").hidden = false;
      el("ma-squad-task-detail-title").textContent = `${job.squad.name} · ${job.symptom}`;
      el("ma-squad-task-status").textContent = `${states[root.status] || root.status} · 配置版本 ${job.config.revision} · ${job.id}`;
      el("ma-squad-task-result").textContent = root.result?.report || root.result?.summary || root.error || "默认接收者正在协调此任务。";
      el("ma-squad-task-cancel").hidden = !["in_progress", "blocked"].includes(root.status);
      el("ma-squad-resume").hidden = root.status !== "blocked";
      const stages = el("ma-squad-task-stages"); stages.replaceChildren();
      const agentName = id => job.config.agents.find(agent => agent.id === id)?.name || id;
      job.issues.filter(issue => issue.kind !== "root").forEach(issue => {
        const card = document.createElement("details"); card.className = "card card-body";
        card.append(text("summary", `${issue.kind === "squad_leader" ? "队长" : "队员"} · ${agentName(issue.agent_id)} · ${issue.title} · ${states[issue.status] || issue.status}`));
        card.append(text("p", issue.question || "复核上一阶段结果并决定下一步"));
        if (issue.dependencies?.length) card.append(text("p", "前置阶段：" + issue.dependencies.join("、")));
        const result = text("pre", issue.result?.report || issue.result?.summary || issue.error || "等待执行结果"); result.style.whiteSpace = "pre-wrap"; card.append(result);
        (job.runs || []).filter(run => run.issue_id === issue.id).forEach(run => {
          const logs = document.createElement("details"); logs.append(text("summary", `执行记录 · ${run.status} · ${run.cleanup_status || "等待回收"}`));
          const output = text("pre", run.output || "暂无控制台输出"); output.style.cssText = "white-space:pre-wrap;max-height:320px;overflow:auto"; logs.append(output); card.append(logs);
        });
        stages.append(card);
      });
    },

    async cancelSquadTask() {
      if (!this.squadTaskID) return;
      try { await this.multiAgentRequest(`jobs/${encodeURIComponent(this.squadTaskID)}/cancel`, "POST", {}); await this.loadSquadTasks(); }
      catch (error) { el("ma-squad-task-message").textContent = error.message; }
    },

    async resumeSquadTask() {
      if (!this.squadTaskID) return;
      try {
        await this.multiAgentRequest(`squad-tasks/${encodeURIComponent(this.squadTaskID)}/resume`, "POST", { guidance: el("ma-squad-resume-guidance").value.trim() });
        el("ma-squad-resume-guidance").value = ""; await this.loadSquadTasks();
      } catch (error) { el("ma-squad-task-message").textContent = error.message; }
    }
  });
})();
