// 分布式系统日志分析系统 - 智能故障诊断报告与基准差分对比模块

(function() {
  const app = window.app || {};
  Object.assign(app, {
  // ================= 故障诊断报告 =================

  currentDiagnosisArchiveID: null,
  activeDiagnosisSubTab: "multi-agent",

  switchDiagnosisTab(tab) {
    this.activeDiagnosisSubTab = tab;
    const isRules = tab === 'rules';
    const isHistory = tab === 'history';
    const isMA = tab === 'multi-agent' || isHistory;
    const btnMA = document.getElementById("diag-tab-btn-multi-agent");
    const btnRules = document.getElementById("diag-tab-btn-rules");
    const viewMA = document.getElementById("diag-view-multi-agent");
    const viewRules = document.getElementById("diag-view-rules");

    if (btnMA) {
      btnMA.classList.toggle("btn-primary", !isRules);
      btnMA.classList.toggle("btn-secondary", isRules);
    }
    if (btnRules) {
      btnRules.classList.toggle("btn-primary", isRules);
      btnRules.classList.toggle("btn-secondary", !isRules);
    }
    if (viewMA) viewMA.style.display = isMA ? "flex" : "none";
    if (viewRules) viewRules.style.display = isRules ? "block" : "none";

    if (isMA) {
      if (this.currentDiagnosisArchiveID && this.multiAgentJob && this.multiAgentJob.archive_id && this.multiAgentJob.archive_id !== this.currentDiagnosisArchiveID) {
        this.multiAgentJob = null;
        if (typeof this.renderMultiAgentJob === "function") this.renderMultiAgentJob();
        if (typeof this.loadArchiveMultiAgentHistory === "function") this.loadArchiveMultiAgentHistory(this.currentDiagnosisArchiveID);
      }
      if (typeof this.switchWorkbenchSubTab === "function") {
        this.switchWorkbenchSubTab(isHistory ? "history" : "active");
      }
    } else if (isRules) {
      const archiveID = this.currentDiagnosisArchiveID || this.currentArchiveId || this.multiAgentJob?.archive_id;
      if (archiveID) {
        this.currentDiagnosisArchiveID = archiveID;
        this.loadRulesDiagnosisReport(archiveID);
      } else {
        const container = document.getElementById("diag-rules-report-content");
        if (container) {
          container.innerHTML = `
            <div style="text-align: center; padding: 48px 20px;">
              <div style="font-size: 36px; margin-bottom: 12px;">🛡️</div>
              <p style="font-size: 14px; font-weight: 600; color: var(--text-primary); margin-bottom: 6px;">当前任务未绑定具体日志包归档</p>
              <p style="font-size: 12px; color: var(--text-muted); max-width: 480px; margin: 0 auto 16px;">规则特征匹配报告是针对具体日志包的静态模式分析，请在主页日志包列表打开特定归档的智能诊断。</p>
            </div>
          `;
        }
      }
    }
  },

  async loadRulesDiagnosisReport(archiveID) {
    const container = document.getElementById("diag-rules-report-content");
    if (!container) return;
    const loadID = (this.diagnosisReportLoadID || 0) + 1;
    this.diagnosisReportLoadID = loadID;
    const isCurrent = () => this.currentDiagnosisArchiveID === archiveID && this.diagnosisReportLoadID === loadID;
    if (container.dataset.loadedArchiveID === archiveID && container.children.length > 0) {
      return;
    }
    container.innerHTML = "<p style='color: var(--text-muted); padding: 20px;'>正在加载规则特征匹配诊断报告...</p>";
    container.dataset.loadedArchiveID = "";
    try {
      const res = await this.api(`/api/reports/${archiveID}`);
      if (!isCurrent()) return;
      if (!res.ok) {
        container.innerHTML = `
          <div style="text-align: center; padding: 40px 20px;">
            <p style='color: var(--warning); font-size: 14px; margin-bottom: 16px;'>⚠️ 规则诊断报告生成中或不存在。</p>
            <button class="btn btn-primary" onclick="app.reDiagnoseCurrentReport()" style="display: inline-flex; align-items: center; gap: 6px;">
              <span>🔄</span> 立即执行诊断
            </button>
          </div>
        `;
        return;
      }
      const rep = await res.json();
      if (!isCurrent() || rep.archive_id !== archiveID) return;
      container.dataset.loadedArchiveID = archiveID;
      this.renderDiagnosisReport(rep);
    } catch (e) {
      if (!isCurrent()) return;
      container.innerHTML = `<p style='color: var(--danger); padding: 20px;'>加载失败: ${this.escape(e.message)}</p>`;
    }
  },

  async viewDiagnosis(archiveID, showNewForm = false) {
    if (this.setMultiAgentWorkbenchMode) this.setMultiAgentWorkbenchMode(false);

    // Layer 1 归档作用域上下文原子清洗：若切换日志归档或当前内存任务不属于此归档，彻底重置任务状态
    const prevArchiveID = this.currentDiagnosisArchiveID;
    const isArchiveChanged = prevArchiveID && prevArchiveID !== archiveID;
    const isJobMismatched = this.multiAgentJob && this.multiAgentJob.archive_id && this.multiAgentJob.archive_id !== archiveID;

    if (isArchiveChanged || isJobMismatched) {
      if (this.multiAgentTimer) {
        clearTimeout(this.multiAgentTimer);
        this.multiAgentTimer = null;
      }
      this.multiAgentJob = null;
      this.multiAgentDetailID = null;
      this.multiAgentFilterAgentID = null;
      this.multiAgentSelectedRunID = null;
      this.multiAgentUserSelectedRun = false;
      this.multiAgentJobsList = [];
      this.multiAgentAllJobsList = [];
      if (typeof this.updateMultiAgentJobControls === "function") {
        this.updateMultiAgentJobControls(null);
      }
      const panel = document.getElementById("ma-final-diagnosis-panel");
      if (panel) panel.style.display = "none";
      const ribbon = document.getElementById("ma-metrics-ribbon");
      if (ribbon) ribbon.replaceChildren();
      const detail = document.getElementById("ma-detail");
      if (detail) detail.replaceChildren();
      const issues = document.getElementById("ma-issues");
      if (issues) issues.replaceChildren();
      const problems = document.getElementById("ma-problems");
      if (problems) problems.replaceChildren();
      const select = document.getElementById("ma-job-select");
      if (select) {
        select.replaceChildren();
        const opt = document.createElement("option");
        opt.value = "";
        opt.textContent = "加载任务中...";
        select.append(opt);
      }
    }

    this.currentDiagnosisArchiveID = archiveID;
    this.currentArchiveId = archiveID;
    this.bindDiagnosisCopilot(archiveID);

    const modal = document.getElementById("modal-diagnosis");
    if (modal) {
      modal.classList.add("maximized");
      const icon = document.getElementById("icon-diag-maximize");
      if (icon) icon.textContent = "🗗";
    }
    this.openModal("modal-diagnosis");

    // 默认展示“规则特征匹配报告”子视图，并置于最前；若显式指定发起新任务则切换至多 Agent
    if (showNewForm) {
      this.switchDiagnosisTab("multi-agent");
    } else {
      this.switchDiagnosisTab("rules");
    }

    // 尝试拉取归档名称与服务类别补充到标题栏
    const titleEl = document.getElementById("diag-modal-title");
    const initMeta = (typeof this.getArchiveDisplayMeta === "function") ? this.getArchiveDisplayMeta(archiveID) : null;
    const initialLabel = (initMeta && initMeta.primaryTag) ? `🏷️ ${initMeta.primaryTag}` : archiveID;
    if (titleEl) {
      titleEl.textContent = `🛡️ 日志包智能诊断中心 · ${initialLabel}`;
    }
    try {
      this.api(`/api/reports/summary?archive_id=${encodeURIComponent(archiveID)}`).then(async res => {
        if (res.ok) {
          const s = await res.json();
          if (this.currentDiagnosisArchiveID !== archiveID) return;
          if (titleEl) {
            const cat = s.detected_category || s.category || "通用";
            const curMeta = (typeof this.getArchiveDisplayMeta === "function") ? this.getArchiveDisplayMeta(archiveID) : null;
            const primary = (curMeta && curMeta.primaryTag) ? `🏷️ ${curMeta.primaryTag} (${s.filename || archiveID})` : (s.filename || archiveID);
            titleEl.textContent = `🛡️ 日志包智能诊断中心 · ${primary} [服务: ${cat}]`;
          }
        }
      }).catch(() => {});
    } catch (_) {}

    // 加载多 Agent 历史诊断任务与实时状态
    if (typeof this.loadArchiveMultiAgentHistory === "function") {
      await this.loadArchiveMultiAgentHistory(archiveID, showNewForm);
    }
  },

  renderDiagnosisReport(rep) {
    if (this.currentDiagnosisArchiveID && rep?.archive_id !== this.currentDiagnosisArchiveID) return;
    this.bindDiagnosisCopilot(rep.archive_id, true);
    if (rep && rep.archive_id) {
      this.currentDiagnosisArchiveID = rep.archive_id;
      this.currentDiagnosisReport = rep;
    }


    const body = document.getElementById("diag-rules-report-content") || document.getElementById("diag-modal-body");
    const fatalCount = rep.severity_summary?.FATAL || 0;
    const critCount = rep.severity_summary?.CRITICAL || 0;
    const warnCount = rep.severity_summary?.WARNING || 0;

    let scoreColor = "var(--success)";
    if (rep.health_score < 60) scoreColor = "var(--danger)";
    else if (rep.health_score < 85) scoreColor = "var(--warning)";

    let eventsHtml = "";
    const groupsMap = new Map();
    const severityOrder = { "FATAL": 4, "CRITICAL": 3, "WARNING": 2, "INFO": 1 };

    if (rep.events && rep.events.length > 0) {
      rep.events.forEach((ev, idx) => {
        const key = ev.rule_name || ev.rule_id || "未知规则";
        if (!groupsMap.has(key)) {
          groupsMap.set(key, {
            id: `diag-rule-grp-${idx}`,
            rule_name: ev.rule_name || ev.rule_id || "未知规则",
            rule_id: ev.rule_id || "",
            severity: ev.severity || "WARNING",
            storage_type: ev.storage_type || "Generic",
            layer: ev.layer || 0,
            role: ev.role || "",
            is_root_cause: Boolean(ev.is_root_cause),
            suppressed: Boolean(ev.suppressed),
            suppressed_by: ev.suppressed_by_rule || "",
            supp_reason: ev.suppression_reason || "",
            suggestion: ev.suggestion || "",
            descriptions: new Set(),
            files: new Set(),
            events: []
          });
        }
        const g = groupsMap.get(key);
        if ((severityOrder[ev.severity] || 1) > (severityOrder[g.severity] || 1)) {
          g.severity = ev.severity;
        }
        if (ev.is_root_cause) {
          g.is_root_cause = true;
        }
        if (ev.suppressed) {
          g.suppressed = true;
          if (!g.suppressed_by) g.suppressed_by = ev.suppressed_by_rule || "";
          if (!g.supp_reason) g.supp_reason = ev.suppression_reason || "";
        }
        if (ev.layer && (!g.layer || ev.layer < g.layer)) {
          g.layer = ev.layer;
        }
        if (ev.role && !g.role) {
          g.role = ev.role;
        }
        if (ev.description && ev.description.trim()) {
          g.descriptions.add(ev.description.trim());
        }
        if (ev.file_path) {
          g.files.add(ev.file_path);
        }
        if (!g.suggestion && ev.suggestion) {
          g.suggestion = ev.suggestion;
        }
        g.events.push(ev);
      });
    }

    const groups = Array.from(groupsMap.values()).sort((a, b) => {
      // 根因排在最前
      if (a.is_root_cause && !b.is_root_cause) return -1;
      if (!a.is_root_cause && b.is_root_cause) return 1;
      // 未被抑制排在被抑制之前
      if (!a.suppressed && b.suppressed) return -1;
      if (a.suppressed && !b.suppressed) return 1;
      // 层级小的排在前面 (L1 < L2 < L3 < L4 < L5)
      if (a.layer && b.layer && a.layer !== b.layer) return a.layer - b.layer;
      const diffSev = (severityOrder[b.severity] || 1) - (severityOrder[a.severity] || 1);
      if (diffSev !== 0) return diffSev;
      return b.events.length - a.events.length;
    });

    // 提取主要根因列表
    const rootCauseGroups = groups.filter(g => g.is_root_cause);
    const primaryRoots = (rep.root_causes && rep.root_causes.length > 0) ? rep.root_causes : (
      rootCauseGroups.length > 0 ? rootCauseGroups.map(g => g.events[0]) : (
        groups.length > 0 && (groups[0].severity === 'FATAL' || groups[0].severity === 'CRITICAL') ? [groups[0].events[0]] : []
      )
    );

    // 渲染核心根因高亮卡片 (Hero Card)
    let rootCausesHeroHtml = "";
    if (primaryRoots.length > 0) {
      rootCausesHeroHtml = `
        <div class="rca-hero-container" style="background: linear-gradient(135deg, rgba(239, 68, 68, 0.12) 0%, rgba(15, 23, 42, 0.85) 100%); border: 1.5px solid rgba(239, 68, 68, 0.45); border-radius: 8px; padding: 16px; margin-bottom: 20px; box-shadow: 0 4px 20px rgba(0, 0, 0, 0.25);">
          <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 12px; flex-wrap: wrap; gap: 8px; border-bottom: 1px solid rgba(239, 68, 68, 0.2); padding-bottom: 10px;">
            <div style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap;">
              <span style="font-size: 20px;">🎯</span>
              <strong style="color: #f87171; font-size: 15px; letter-spacing: 0.5px;">核心故障根因定位结论</strong>
              <span class="badge badge-danger" style="font-size: 11px;">已精准定位 ${primaryRoots.length} 项核心根因</span>
              ${rep.suppressed_count ? `
                <span class="badge" style="background: rgba(148, 163, 184, 0.15); color: var(--text-muted); border: 1px solid rgba(148, 163, 184, 0.3); font-size: 11px;">
                  🛡️ 自动抑制 ${rep.suppressed_count} 处次生/反压报错
                </span>
              ` : ''}
            </div>
            <div style="font-size: 12px; color: #38bdf8;">
              ⚡ 分层拓扑与时序因果判定
            </div>
          </div>

          <div style="display: flex; flex-direction: column; gap: 14px;">
            ${primaryRoots.map((rc) => {
              const sevClass = (rc.severity || "CRITICAL").toLowerCase();
              return `
                <div style="background: rgba(15, 23, 42, 0.7); border: 1px solid rgba(255, 255, 255, 0.08); border-radius: 6px; padding: 12px 14px;">
                  <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 8px; flex-wrap: wrap; gap: 6px;">
                    <div style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap;">
                      <span class="badge badge-${sevClass}">${rc.severity || 'CRITICAL'}</span>
                      ${this.getLayerBadge(rc.layer)}
                      <strong style="font-size: 14px; color: var(--text-main);">${this.escape(rc.rule_name)}</strong>
                      <span style="color: var(--text-dim); font-size: 11px;">[服务: ${this.escape(rc.storage_type || 'Generic')}]</span>
                    </div>
                    <div style="display: flex; align-items: center; gap: 8px;">
                      ${rep.archive_id && rc.file_path ? `
                        <button class="btn btn-xs btn-primary" style="font-size: 11px; padding: 3px 8px;"
                          onclick="event.stopPropagation(); app.openViewerAndJump(this.dataset.arch, this.dataset.path, parseInt(this.dataset.line, 10))"
                          data-arch="${this.escape(rep.archive_id)}"
                          data-path="${this.escape(rc.file_path)}"
                          data-line="${rc.line_number || 1}"
                          title="在解包查看器中定位此行并阅读上下文">👁️ 查看日志上下文</button>
                      ` : ''}
                      <span style="font-size: 11px; color: var(--text-dim);">${this.escape(rc.timestamp || '')}</span>
                    </div>
                  </div>

                  ${rc.description ? `
                    <div style="font-size: 13.5px; color: #38bdf8; font-weight: 600; margin-bottom: 8px; background: rgba(56, 189, 248, 0.08); padding: 8px 12px; border-radius: 4px; border-left: 4px solid #38bdf8; line-height: 1.5;">
                      🔍 <strong>根本原因诊断:</strong> ${this.escape(rc.description)}
                    </div>
                  ` : ''}

                  ${rc.suggestion ? `
                    <div class="diag-suggestion" style="margin-bottom: 8px; padding: 8px 12px; background: rgba(245, 158, 11, 0.08); border-left: 3px solid #f59e0b; border-radius: 4px; font-size: 12px; color: #fbbf24;">
                      💡 <strong>专家排查处置指引:</strong> ${this.escape(rc.suggestion)}
                    </div>
                  ` : ''}

                  <div style="font-size: 12px; color: var(--text-muted); margin-bottom: 4px;">
                    首发位置: <code>${this.escape(rc.file_path)} : 第 ${rc.line_number} 行</code>
                  </div>
                  <div class="hit-line-content" style="font-size: 11px;">
                    ${this.escape(rc.matched_content)}
                  </div>
                </div>
              `;
            }).join("")}
          </div>
        </div>
      `;
    }

    const renderGroupCard = (g) => {
      const sevClass = (g.severity || "warning").toLowerCase();

      // 按日志时间戳与位置升序排序（最早在前，最晚在后）
      const sortedEvents = [...(g.events || [])].sort((a, b) => {
        const ta = a.timestamp ? (new Date(a.timestamp).getTime() || 0) : 0;
        const tb = b.timestamp ? (new Date(b.timestamp).getTime() || 0) : 0;
        if (ta && tb && ta !== tb) return ta - tb;
        if (a.file_path === b.file_path && a.line_number && b.line_number) {
          return a.line_number - b.line_number;
        }
        return 0;
      });

      const totalEvtCount = sortedEvents.length;

      const renderEventItem = (ev, subIdx, timingType) => {
        const itemSevClass = (ev.severity || g.severity || "warning").toLowerCase();
        let timingBadge = "";
        if (timingType === 'earliest') {
          timingBadge = `<span class="badge" style="background: rgba(56, 189, 248, 0.15); color: #38bdf8; border: 1px solid rgba(56, 189, 248, 0.35); font-size: 10px; margin-left: 6px;">⏱️ 首次发生 (最早)</span>`;
        } else if (timingType === 'latest') {
          timingBadge = `<span class="badge" style="background: rgba(245, 158, 11, 0.15); color: #fbbf24; border: 1px solid rgba(245, 158, 11, 0.35); font-size: 10px; margin-left: 6px;">⏱️ 末次发生 (最晚)</span>`;
        } else if (timingType === 'single') {
          timingBadge = `<span class="badge" style="background: rgba(56, 189, 248, 0.15); color: #38bdf8; border: 1px solid rgba(56, 189, 248, 0.35); font-size: 10px; margin-left: 6px;">⏱️ 唯一命中</span>`;
        }

        return `
          <div class="diag-event-item ${itemSevClass}" style="margin-top: 8px; margin-bottom: 8px;">
            <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 6px; flex-wrap: wrap; gap: 6px;">
              <div style="display: flex; align-items: center; flex-wrap: wrap;">
                <span class="badge badge-${itemSevClass}">${ev.severity || g.severity}</span>
                ${timingBadge}
                <strong style="margin-left: 8px;">#${subIdx + 1} ${this.escape(ev.rule_name || g.rule_name)}</strong>
                <span style="color: var(--text-dim); font-size: 11px; margin-left: 6px;">[服务: ${this.escape(ev.storage_type || g.storage_type)}]</span>
              </div>
              <div style="display: flex; align-items: center; gap: 8px;">
                ${rep.archive_id && ev.file_path ? `
                  <button class="btn btn-xs btn-primary" style="font-size: 10px; padding: 2px 7px;" 
                    onclick="event.stopPropagation(); app.openViewerAndJump(this.dataset.arch, this.dataset.path, parseInt(this.dataset.line, 10))"
                    data-arch="${this.escape(rep.archive_id)}"
                    data-path="${this.escape(ev.file_path)}"
                    data-line="${ev.line_number || 1}"
                    title="在解包查看器中定位此行并阅读上下文">👁️ 定位查看</button>
                ` : ''}
                <button class="btn btn-xs" style="background: rgba(239, 68, 68, 0.1); color: #f87171; border: 1px solid rgba(239, 68, 68, 0.25); font-size: 10px; padding: 2px 6px; cursor: pointer;" 
                  onclick="event.stopPropagation(); app.openAddNoiseModal({ pattern: '${this.escape(ev.matched_content)}', filePath: '${this.escape(ev.file_path)}', storageType: '${this.escape(ev.storage_type)}', reason: '针对规则【${this.escape(ev.rule_name || g.rule_name)}】手动标记误报' })" 
                  title="标记此类日志为非致命误报，后续AI分析将自动免疫过滤">🚫 标记误报</button>
                <span style="font-size: 11px; color: var(--text-dim);">${this.escape(ev.timestamp || '')}</span>
              </div>
            </div>
            ${ev.description ? `
              <div style="font-size: 13px; color: #38bdf8; font-weight: 600; margin-bottom: 6px; background: rgba(56, 189, 248, 0.08); padding: 5px 10px; border-radius: 4px; border-left: 3px solid #38bdf8;">
                🔍 故障诊断结论: ${this.escape(ev.description)}
              </div>
            ` : ''}
            <div style="font-size: 12px; color: var(--text-muted); margin-bottom: 6px;">
              位置: <code>${this.escape(ev.file_path)} : 第 ${ev.line_number} 行</code>
            </div>
            <div class="hit-line-content" style="font-size: 12px; margin-bottom: 8px;">
              ${this.escape(ev.matched_content)}
            </div>
            ${(ev.suggestion || g.suggestion) ? `
              <div class="diag-suggestion">
                💡 <strong>专家排查处置指引:</strong> ${this.escape(ev.suggestion || g.suggestion)}
              </div>
            ` : ''}
          </div>
        `;
      };

      let eventsListHtml = "";
      if (totalEvtCount <= 1) {
        eventsListHtml = sortedEvents.map((ev, i) => renderEventItem(ev, i, 'single')).join("");
      } else if (totalEvtCount === 2) {
        eventsListHtml = renderEventItem(sortedEvents[0], 0, 'earliest') +
                         renderEventItem(sortedEvents[1], 1, 'latest');
      } else {
        // 大于 2 条：只展示最早的一条和最晚的一条，中间的全部折叠省略
        const earliest = sortedEvents[0];
        const latest = sortedEvents[totalEvtCount - 1];
        const middle = sortedEvents.slice(1, totalEvtCount - 1);

        eventsListHtml = `
          ${renderEventItem(earliest, 0, 'earliest')}
          <div class="diag-omitted-divider" style="margin: 12px 0; text-align: center; position: relative;">
            <div style="border-top: 1px dashed rgba(148, 163, 184, 0.25); position: absolute; top: 50%; left: 0; right: 0; z-index: 1;"></div>
            <div style="position: relative; z-index: 2; display: inline-flex; align-items: center; gap: 8px; background: var(--bg-surface); padding: 4px 14px; border-radius: 20px; border: 1px solid rgba(148, 163, 184, 0.35); font-size: 11.5px; color: #94a3b8;">
              <span>⏳ 中间已省略 <strong>${middle.length}</strong> 处相同特征异常事件</span>
              <button class="btn btn-xs btn-outline" id="${g.id}-omitted-toggle-btn" onclick="event.stopPropagation(); app.toggleOmittedDiagEvents('${g.id}')" style="font-size: 10.5px; padding: 1px 7px; margin-left: 4px;" title="查看中间被省略的异常事件明细">
                <span id="${g.id}-omitted-btn-text">展开中间明细 ▾</span>
              </button>
            </div>
          </div>
          <div id="${g.id}-omitted-container" style="display: none; padding-left: 8px; border-left: 2px dashed rgba(148, 163, 184, 0.25); margin: 6px 0 6px 12px;">
            ${middle.map((ev, i) => renderEventItem(ev, i + 1, '')).join("")}
          </div>
          ${renderEventItem(latest, totalEvtCount - 1, 'latest')}
        `;
      }

      const hitBadgeText = totalEvtCount > 2
        ? `命中 ${totalEvtCount} 处 (展示首末2条)`
        : `命中 ${totalEvtCount} 处`;

      return `
        <div class="diag-rule-group ${sevClass} ${g.suppressed ? 'rca-suppressed-group' : 'rca-active-group'}" id="${g.id}">
          <div class="diag-rule-header" onclick="app.toggleDiagRuleGroup('${g.id}')" title="点击展开/折叠该规则下的所有命中明细">
            <div style="display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 8px;">
              <div style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap;">
                <span class="diag-group-toggle-icon" id="${g.id}-icon">▶</span>
                <span class="badge badge-${sevClass}">${g.severity}</span>
                ${this.getLayerBadge(g.layer)}
                ${g.is_root_cause ? `<span class="badge badge-danger" style="font-size: 11px; padding: 2px 7px;">🎯 核心根因</span>` : ''}
                ${g.suppressed ? `<span class="badge" style="background: rgba(148, 163, 184, 0.15); color: #94a3b8; border: 1px solid rgba(148, 163, 184, 0.3); font-size: 10px;" title="${this.escape(g.supp_reason || '')}">💤 次生抑制: 由【${this.escape(g.suppressed_by || '底层故障')}】收敛</span>` : ''}
                <strong style="font-size: 14px; color: var(--text-main);">${this.escape(g.rule_name)}</strong>
                <span style="color: var(--text-dim); font-size: 11px;">[服务: ${this.escape(g.storage_type)}]</span>
                <span class="badge badge-primary" style="font-size: 11px; padding: 2px 7px;">${hitBadgeText}</span>
                <span style="font-size: 11px; color: var(--text-muted);">涉及 ${g.files.size} 个日志文件</span>
              </div>
              <div style="display: flex; align-items: center; gap: 4px; font-size: 12px; color: #38bdf8;">
                <span id="${g.id}-hint">点击展开明细 ▾</span>
              </div>
            </div>
          </div>

          <div class="diag-rule-body" id="${g.id}-body" style="display: none;">
            <div class="diag-sub-events-container" style="padding-top: 6px;">
              ${eventsListHtml}
            </div>
          </div>
        </div>
      `;
    };

    const unsuppressedGroups = groups.filter(g => !g.suppressed);
    const suppressedGroups = groups.filter(g => g.suppressed);

    if (groups.length > 0) {
      const unsuppressedHtml = unsuppressedGroups.map(g => renderGroupCard(g)).join("");
      let suppressedHtml = "";
      if (suppressedGroups.length > 0) {
        suppressedHtml = `
          <div id="rca-suppressed-container" style="margin-top: 16px; background: rgba(30, 41, 59, 0.35); border: 1px dashed rgba(148, 163, 184, 0.3); border-radius: 8px; padding: 12px 14px;">
            <div onclick="app.toggleSuppressedDrawer()" style="cursor: pointer; display: flex; justify-content: space-between; align-items: center; user-select: none;">
              <div style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap;">
                <span id="rca-drawer-icon" style="font-size: 12px; color: #94a3b8; transition: transform 0.2s ease;">▶</span>
                <strong style="font-size: 13.5px; color: var(--text-muted);">🔗 因果抑制的次生与伴生报错</strong>
                <span class="badge" style="background: rgba(148, 163, 184, 0.15); color: #94a3b8; border: 1px solid rgba(148, 163, 184, 0.3); font-size: 11px;">
                  共 ${suppressedGroups.length} 项规则 / ${rep.suppressed_count || suppressedGroups.reduce((acc, g) => acc + g.events.length, 0)} 处异常，已智能收敛折叠
                </span>
              </div>
              <span id="rca-drawer-hint" style="font-size: 11.5px; color: #38bdf8;">点击展开伴生明细 ▾</span>
            </div>
            <div id="rca-drawer-body" style="display: none; margin-top: 12px;">
              ${suppressedGroups.map(g => renderGroupCard(g)).join("")}
            </div>
          </div>
        `;
      }

      let rcaPromptBanner = "";
      if (suppressedGroups.length > 0) {
        rcaPromptBanner = `
          <div style="background: rgba(56, 189, 248, 0.08); border: 1px solid rgba(56, 189, 248, 0.25); border-radius: 6px; padding: 10px 14px; margin-bottom: 14px; display: flex; justify-content: space-between; align-items: center; gap: 10px; font-size: 12.5px; color: #bae6fd; flex-wrap: wrap;">
            <div style="display: flex; align-items: center; gap: 8px;">
              <span style="font-size: 16px;">💡</span>
              <span><strong>智能因果拓扑收敛已生效：</strong>已自动为您收拢折叠了 <strong>${suppressedGroups.length}</strong> 类伴生/次生规则报错（共 ${rep.suppressed_count || suppressedGroups.reduce((a, b) => a + b.events.length, 0)} 处异常），优先聚焦核心根因。</span>
            </div>
            <div style="display: flex; gap: 8px;">
              <button class="btn btn-xs" onclick="app.toggleRCAView(true)" style="background: rgba(56, 189, 248, 0.2); color: #38bdf8; border: 1px solid rgba(56, 189, 248, 0.4); padding: 3px 10px; font-size: 11.5px; cursor: pointer;">📋 一键展开全部伴生明细</button>
            </div>
          </div>
        `;
      }
      eventsHtml = rcaPromptBanner + unsuppressedHtml + suppressedHtml;
    } else {
      eventsHtml = `<div style="text-align: center; color: var(--success); padding: 30px;">
        <h2>ℹ️ 未命中预设高危故障规则</h2>
        <p style="margin-top: 8px; color: var(--text-muted); font-size: 13px;">未命中规则不等于系统健康。请继续核对原始 ERROR/WARN、异常聚类、性能指标和扫描覆盖范围。</p>
      </div>`;
    }

    let mutationsHtml = "";
    if (rep.pattern_mutations && rep.pattern_mutations.length > 0) {
      mutationsHtml = `
        <div style="background: rgba(239, 68, 68, 0.06); border: 1px solid rgba(239, 68, 68, 0.25); border-radius: 8px; padding: 12px 14px; margin-bottom: 20px;">
          <div onclick="app.toggleMutationsSection()" style="cursor: pointer; display: flex; justify-content: space-between; align-items: center; user-select: none; flex-wrap: wrap; gap: 8px;" title="点击展开/折叠归档内日志模式突变识别明细">
            <div style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap;">
              <span id="mutations-toggle-icon" style="font-size: 12px; color: #f87171; transition: transform 0.2s ease;">▶</span>
              <span style="font-size: 16px;">⚡</span>
              <strong style="color: #f87171; font-size: 14px;">归档内日志模式突变识别 (自动识别正常/异常时段模式突变)</strong>
              <span class="badge badge-danger">${rep.pattern_mutations.length} 处突变</span>
              ${rep.ignored_noises && rep.ignored_noises.length > 0 ? `
                <span class="badge badge-success" style="font-size: 11px;">🛡️ 误报库已免疫过滤 ${rep.ignored_noises.length} 条假告警</span>
              ` : ''}
            </div>
            <div style="display: flex; align-items: center; gap: 4px; font-size: 12px; color: #38bdf8;">
              <span id="mutations-toggle-hint">点击展开突变明细 ▾</span>
            </div>
          </div>
          <div id="mutations-section-body" style="display: none; margin-top: 12px; flex-direction: column; gap: 10px;">
            ${rep.pattern_mutations.map(m => {
              const isEmerging = m.mutation_type === 'EMERGING';
              return `
                <div style="background: rgba(15, 23, 42, 0.65); border: 1px solid var(--border-color); border-radius: 6px; padding: 10px 14px;">
                  <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 6px; flex-wrap: wrap; gap: 6px;">
                    <div style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap;">
                      <span class="badge ${isEmerging ? 'badge-fatal' : 'badge-warning'}">
                        ${isEmerging ? '🚨 新发异常突变 (EMERGING)' : '📈 频次激增突变 (SURGING)'}
                      </span>
                      <span class="badge badge-muted">${this.escape(m.level)}</span>
                      <strong style="font-size: 13px; color: var(--text-main);">${this.escape(m.description)}</strong>
                    </div>
                    <div style="font-size: 11px; color: var(--text-dim);">
                      ${m.first_seen ? `初见: ${this.escape(m.first_seen)}` : ''} ${m.peak_time ? `| 峰值: ${this.escape(m.peak_time)}` : ''}
                    </div>
                  </div>
                  <div style="font-size: 12px; color: var(--text-muted); margin-bottom: 6px;">
                    基线频次: <strong>${m.baseline_freq ? m.baseline_freq.toFixed(2) : '0'} 次/分</strong> ➔ 
                    突变频次: <strong style="color: #f87171;">${m.surge_freq ? m.surge_freq.toFixed(2) : '0'} 次/分</strong>
                    ${m.surge_ratio > 0 ? ` (激增 <strong style="color: #f87171;">${m.surge_ratio.toFixed(1)}x</strong>)` : ''}
                  </div>
                  <div style="font-size: 11px; color: var(--text-dim); margin-bottom: 6px;">
                    样本来源: <code>${this.escape(m.sample_file)} : 第 ${m.sample_line} 行</code>
                  </div>
                  <div class="hit-line-content" style="font-size: 11px;">
                    ${this.escape(m.sample_log)}
                  </div>
                </div>
              `;
            }).join("")}
          </div>
        </div>
      `;
    } else if (rep.ignored_noises && rep.ignored_noises.length > 0) {
      mutationsHtml = `
        <div style="background: rgba(34, 197, 94, 0.08); border: 1px solid rgba(34, 197, 94, 0.25); border-radius: 6px; padding: 10px 14px; margin-bottom: 16px; display: flex; align-items: center; gap: 8px; font-size: 12px; color: #86efac;">
          <span>🛡️</span>
          <span><strong>误报过滤库生效：</strong>已自动免疫过滤 <strong>${rep.ignored_noises.length}</strong> 条误打印 WARN/ERR 日志，未检出非良性突变。</span>
        </div>
      `;
    }

    const aiAnalysis = rep.ai_analysis;
    let aiContentHtml = "";
    if (aiAnalysis && aiAnalysis.raw_markdown) {
      aiContentHtml = this.formatMarkdown(aiAnalysis.raw_markdown);
    } else {
      aiContentHtml = `
        <div style="text-align: center; color: var(--text-muted); padding: 18px 10px;">
          <div style="font-size: 26px; margin-bottom: 8px;">🧠</div>
          <p style="font-size: 13px; color: var(--text-muted); max-width: 600px; margin: 0 auto 10px auto; line-height: 1.6;">
            点击右上角【启动 AI 根因推演】，系统将执行<strong>专有术语映射、业务流程投影并自动消噪免疫</strong>，生成端到端故障因果传播链路与专家排障处置指令。
          </p>
          <button class="btn btn-sm btn-primary btn-ai-sparkle" onclick="app.startAIDiagnosisStream('${rep.archive_id}')">✨ 立即生成 AI 深度诊断报告</button>
        </div>
      `;
    }

    const copilotHtml = `
      <div class="ai-copilot-container" style="margin-top: 14px; border-top: 1px dashed rgba(255,255,255,0.1); padding-top: 12px;">
        <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 8px;">
          <div style="display: flex; align-items: center; gap: 6px;">
            <span style="font-size: 15px;">💬</span>
            <strong style="font-size: 12.5px; color: #38bdf8;">AI 排障 Copilot 交互工作台</strong>
            <span style="font-size: 11px; color: var(--text-dim);">(多轮追问、风险评估与现场下钻)</span>
          </div>
          <button class="btn btn-xs btn-outline" onclick="app.clearCopilotHistory('${rep.archive_id}')" style="font-size: 11px; color: var(--text-dim);" title="清空对话历史">🧹 重置会话</button>
        </div>

        <!-- 快捷追问标签 Prompt Chips -->
        <div class="copilot-chips" style="display: flex; gap: 6px; flex-wrap: wrap; margin-bottom: 10px;">
          <button class="btn btn-xs" style="background: rgba(56,189,248,0.12); color: #38bdf8; border: 1px solid rgba(56,189,248,0.3); font-size: 11px; border-radius: 12px; padding: 2px 9px;" onclick="app.sendCopilotQuickMessage('${rep.archive_id}', '为什么判定为从节点磁盘阻塞而非网络丢包？')">🔍 为什么断定是此根因？</button>
          <button class="btn btn-xs" style="background: rgba(245,158,11,0.12); color: #fbbf24; border: 1px solid rgba(245,158,11,0.3); font-size: 11px; border-radius: 12px; padding: 2px 9px;" onclick="app.sendCopilotQuickMessage('${rep.archive_id}', '如果现在剔除或驱逐该故障节点，会有数据丢失或业务中断风险吗？')">🛡️ 评估执行排障的业务风险</button>
          <button class="btn btn-xs" style="background: rgba(34,197,94,0.12); color: #4ade80; border: 1px solid rgba(34,197,94,0.3); font-size: 11px; border-radius: 12px; padding: 2px 9px;" onclick="app.sendCopilotQuickMessage('${rep.archive_id}', '请列出在存储节点上执行排查的具体步骤和只读命令')">📋 详细现场安全排查命令</button>
        </div>

        <!-- 消息记录流式展示区 -->
        <div id="diagnosis-copilot-messages-list" style="max-height: 320px; overflow-y: auto; background: rgba(15,23,42,0.6); border: 1px solid rgba(255,255,255,0.06); border-radius: 6px; padding: 12px; font-size: 12px; margin-bottom: 10px; display: flex; flex-direction: column; gap: 8px;">
          <div style="color: var(--text-dim); text-align: center; font-size: 11px; padding: 10px;">💡 可点击上方快捷标签或在下方输入框向 AI 发问，深入下钻本次日志故障细节...</div>
        </div>

        <!-- 追问输入框 (吸底固定防小屏截断) -->
        <div class="copilot-input-bar-sticky" style="display: flex; gap: 8px;">
          <input type="text" id="diagnosis-copilot-input-text" class="form-control" style="font-size: 12px; background: rgba(30,41,59,0.8);" placeholder="向 AI Copilot 深入追问本次故障（输入后按回车发送）" onkeydown="if(event.key==='Enter') app.submitCopilotMessage('${rep.archive_id}')">
          <button class="btn btn-sm btn-danger" id="btn-diagnosis-copilot-stop" onclick="app.stopCopilotMessage()" style="display: none; white-space: nowrap; font-size: 12px; background: #ef4444; border: none; color: #fff; font-weight: 600;">⏹️ 停止</button>
          <button class="btn btn-sm btn-primary" id="btn-diagnosis-copilot-send" onclick="app.submitCopilotMessage('${rep.archive_id}')" style="white-space: nowrap; font-size: 12px;">发送追问 🚀</button>
        </div>
      </div>
    `;

    body.innerHTML = `
      <div class="health-score-container">
        <div class="score-circle" style="border-color: ${scoreColor};">
          <div class="score-num" style="color: ${scoreColor};">${rep.health_score}</div>
          <div class="score-unit">规则匹配评分</div>
        </div>
        <div style="flex: 1;">
          <div style="display: flex; justify-content: space-between; align-items: flex-start; gap: 10px; flex-wrap: wrap; margin-bottom: 6px;">
            <h3 style="font-size: 16px; margin: 0; display: flex; align-items: center; gap: 8px; flex-wrap: wrap;">
              归档日志: ${this.escape(rep.archive_name)}
              <span class="badge badge-primary" style="font-size: 11px; font-weight: normal;">🏷️ 服务分类: ${this.escape(rep.category || 'Generic')}</span>
            </h3>
            <button class="btn btn-secondary btn-sm btn-re-diagnose-action" onclick="app.reDiagnoseCurrentReport()" style="display: inline-flex; align-items: center; gap: 5px; padding: 4px 10px; font-size: 12px; white-space: nowrap;" title="使用最新的规则库与误报过滤配置重新分析当前日志包并即时刷新报告">
              <span class="btn-re-diag-subicon">🔄</span> 重新诊断
            </button>
          </div>
          <p style="color: var(--text-muted); font-size: 13px; line-height: 1.5;">${this.escape((rep.total_events || 0) === 0 && !(rep.pattern_mutations || []).length ? "未命中预设高危故障规则；不代表没有 ERROR/WARN 或系统健康，请结合原始日志及指标核验。" : rep.summary_text)}</p>
          <div style="display: flex; gap: 14px; margin-top: 12px; flex-wrap: wrap;">
            <span class="badge badge-fatal">致命错误 (FATAL): ${fatalCount}</span>
            <span class="badge badge-danger">严重错误 (CRITICAL): ${critCount}</span>
            <span class="badge badge-warning">警告异常 (WARNING): ${warnCount}</span>
          </div>
        </div>
      </div>

      <!-- 🎯 核心故障根因定位英雄卡片 -->
      ${rootCausesHeroHtml}

      <!-- 🤖 AI 智能根因分析与传播链 (RCA) 专区 -->
      <div class="ai-rca-card" id="diag-ai-card">
        <div class="ai-rca-header">
          <div style="display: flex; align-items: center; gap: 8px;">
            <span style="font-size: 16px;">🤖</span>
            <strong style="font-size: 13.5px; color: var(--text-main);">AI 专家深度根因与时序传播链推导 (RCA)</strong>
            <span class="badge badge-info" style="font-size: 10px; background: rgba(56, 189, 248, 0.15); color: #38bdf8;">消噪免疫 + 专有术语 + 状态机投影</span>
          </div>
          <div style="display: flex; gap: 6px; align-items: center;">
            <button class="btn btn-sm btn-danger" id="btn-stop-ai" style="display: none; background: #ef4444; border: none; color: #fff; font-weight: 600;" onclick="app.stopAIDiagnosisStream()">
              ⏹️ 中断推演
            </button>
            <button class="btn btn-sm btn-primary btn-ai-sparkle" id="btn-trigger-ai" onclick="app.startAIDiagnosisStream('${rep.archive_id}')">
              ${aiAnalysis ? '🔄 重新发起 AI 深度推演' : '✨ 启动 AI 根因推演'}
            </button>
          </div>
        </div>
        <div class="ai-rca-body" id="diag-ai-content">
          ${aiContentHtml}
        </div>
        ${copilotHtml}
      </div>

      <hr style="border: none; border-top: 1px solid var(--border-color); margin: 20px 0;">

      <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 14px; flex-wrap: wrap; gap: 8px;">
        <h4 style="font-size: 14px; margin: 0;">🔎 命中分布式系统故障特征事件 (共 ${groups.length} 类规则，${rep.total_events} 处异常):</h4>
        <div style="display: flex; gap: 8px; align-items: center; flex-wrap: wrap;">
          <button class="btn btn-xs" id="btn-rca-view-roots" onclick="app.toggleRCAView(false)" style="font-size: 11px; padding: 3px 10px; background: rgba(239, 68, 68, 0.15); color: #f87171; border: 1px solid rgba(239, 68, 68, 0.35);" title="收敛次生衍生故障，聚焦核心根因">🔘 仅看根因结论</button>
          <button class="btn btn-xs btn-outline" id="btn-rca-view-all" onclick="app.toggleRCAView(true)" style="font-size: 11px; padding: 3px 10px;" title="查看全量命中规则明细">📋 展开全部明细</button>
          <button class="btn btn-xs btn-outline" onclick="app.toggleAllDiagRuleGroups(true)" style="font-size: 11px; padding: 3px 8px;">➕ 全部展开</button>
          <button class="btn btn-xs btn-outline" onclick="app.toggleAllDiagRuleGroups(false)" style="font-size: 11px; padding: 3px 8px;">➖ 全部折叠</button>
        </div>
      </div>
      <div>${eventsHtml}</div>

      <!-- ⚡ 归档内日志突变模式识别专区 (放置在命中故障特征事件之后，默认折叠) -->
      ${mutationsHtml}

      <hr style="border: none; border-top: 1px solid var(--border-color); margin: 20px 0;">
      <div id="diag-templates-section">
        <h4 style="font-size: 14px; margin-bottom: 10px; color: #38bdf8;">🧩 通用日志模式模板挖掘与聚类降噪 (Drain Top Patterns):</h4>
        <div id="diag-templates-content" style="color: var(--text-dim); font-size: 12px;">正在挖掘分析高频模式...</div>
      </div>
    `;

    this.loadArchiveTemplates(rep.archive_id);
    setTimeout(() => {
      if (this.loadCopilotHistory && this.currentDiagnosisArchiveID === rep.archive_id) {
        this.loadCopilotHistory(rep.archive_id);
      }
    }, 120);
  },

  getLayerBadge(layer) {
    switch (layer) {
      case 1:
        return '<span class="badge" style="background: rgba(239, 68, 68, 0.15); color: #f87171; border: 1px solid rgba(239, 68, 68, 0.35); font-size: 10px;">L1 物理硬件层</span>';
      case 2:
        return '<span class="badge" style="background: rgba(249, 115, 22, 0.15); color: #fb923c; border: 1px solid rgba(249, 115, 22, 0.35); font-size: 10px;">L2 系统内核层</span>';
      case 3:
        return '<span class="badge" style="background: rgba(168, 85, 247, 0.15); color: #c084fc; border: 1px solid rgba(168, 85, 247, 0.35); font-size: 10px;">L3 持久化层</span>';
      case 4:
        return '<span class="badge" style="background: rgba(56, 189, 248, 0.15); color: #38bdf8; border: 1px solid rgba(56, 189, 248, 0.35); font-size: 10px;">L4 服务层</span>';
      case 5:
        return '<span class="badge" style="background: rgba(148, 163, 184, 0.15); color: #94a3b8; border: 1px solid rgba(148, 163, 184, 0.35); font-size: 10px;">L5 计算业务层</span>';
      default:
        return '';
    }
  },

  toggleSuppressedDrawer() {
    const body = document.getElementById("rca-drawer-body");
    const icon = document.getElementById("rca-drawer-icon");
    const hint = document.getElementById("rca-drawer-hint");
    if (!body) return;
    const isHidden = body.style.display === "none";
    if (isHidden) {
      body.style.display = "block";
      if (icon) icon.style.transform = "rotate(90deg)";
      if (hint) hint.innerText = "点击折叠伴生明细 ▴";
    } else {
      body.style.display = "none";
      if (icon) icon.style.transform = "rotate(0deg)";
      if (hint) hint.innerText = "点击展开伴生明细 ▾";
    }
  },

  toggleMutationsSection() {
    const body = document.getElementById("mutations-section-body");
    const icon = document.getElementById("mutations-toggle-icon");
    const hint = document.getElementById("mutations-toggle-hint");
    if (!body) return;
    const isHidden = body.style.display === "none";
    if (isHidden) {
      body.style.display = "flex";
      if (icon) icon.style.transform = "rotate(90deg)";
      if (hint) hint.innerText = "点击折叠突变明细 ▴";
    } else {
      body.style.display = "none";
      if (icon) icon.style.transform = "rotate(0deg)";
      if (hint) hint.innerText = "点击展开突变明细 ▾";
    }
  },

  toggleDiagnosisMaximize() {
    const modal = document.getElementById("modal-diagnosis");
    if (!modal) return;
    const isMax = modal.classList.toggle("maximized");
    const icon = document.getElementById("icon-diag-maximize");
    if (icon) {
      icon.textContent = isMax ? "🗗" : "⛶";
    }
  },

  toggleRCAView(showAll) {
    const btnRoots = document.getElementById("btn-rca-view-roots");
    const btnAll = document.getElementById("btn-rca-view-all");
    const drawer = document.getElementById("rca-suppressed-container");
    const drawerBody = document.getElementById("rca-drawer-body");
    const icon = document.getElementById("rca-drawer-icon");
    const hint = document.getElementById("rca-drawer-hint");

    if (showAll) {
      if (btnRoots) {
        btnRoots.style.background = "";
        btnRoots.style.color = "";
        btnRoots.style.borderColor = "";
        btnRoots.classList.add("btn-outline");
      }
      if (btnAll) {
        btnAll.style.background = "rgba(56, 189, 248, 0.15)";
        btnAll.style.color = "#38bdf8";
        btnAll.style.borderColor = "rgba(56, 189, 248, 0.35)";
        btnAll.classList.remove("btn-outline");
      }
      if (drawerBody) drawerBody.style.display = "block";
      if (icon) icon.style.transform = "rotate(90deg)";
      if (hint) hint.innerText = "点击折叠伴生明细 ▴";
    } else {
      if (btnRoots) {
        btnRoots.style.background = "rgba(239, 68, 68, 0.15)";
        btnRoots.style.color = "#f87171";
        btnRoots.style.borderColor = "rgba(239, 68, 68, 0.35)";
        btnRoots.classList.remove("btn-outline");
      }
      if (btnAll) {
        btnAll.style.background = "";
        btnAll.style.color = "";
        btnAll.style.borderColor = "";
        btnAll.classList.add("btn-outline");
      }
      if (drawerBody) drawerBody.style.display = "none";
      if (icon) icon.style.transform = "rotate(0deg)";
      if (hint) hint.innerText = "点击展开伴生明细 ▾";
    }
  },

  toggleOmittedDiagEvents(groupId) {
    const container = document.getElementById(`${groupId}-omitted-container`);
    const btnText = document.getElementById(`${groupId}-omitted-btn-text`);
    if (!container) return;
    const isHidden = container.style.display === "none";
    if (isHidden) {
      container.style.display = "block";
      if (btnText) btnText.innerText = "收起中间明细 ▴";
    } else {
      container.style.display = "none";
      if (btnText) btnText.innerText = "展开全部中间明细 ▾";
    }
  },

  toggleDiagRuleGroup(groupId) {
    const card = document.getElementById(groupId);
    const body = document.getElementById(`${groupId}-body`);
    const hint = document.getElementById(`${groupId}-hint`);
    if (!body) return;
    const isHidden = body.style.display === "none";
    if (isHidden) {
      body.style.display = "block";
      if (card) card.classList.add("expanded");
      if (hint) hint.innerText = "点击折叠明细 ▴";
    } else {
      body.style.display = "none";
      if (card) card.classList.remove("expanded");
      if (hint) hint.innerText = "点击展开明细 ▾";
    }
  },

  toggleAllDiagRuleGroups(expand) {
    const groups = document.querySelectorAll(".diag-rule-group");
    groups.forEach(card => {
      const id = card.id;
      const body = document.getElementById(`${id}-body`);
      const hint = document.getElementById(`${id}-hint`);
      if (body) {
        body.style.display = expand ? "block" : "none";
      }
      if (card) {
        if (expand) card.classList.add("expanded");
        else card.classList.remove("expanded");
      }
      if (hint) {
        hint.innerText = expand ? "点击折叠明细 ▴" : "点击展开明细 ▾";
      }
    });
  },

  showMoreDiagSubEvents(groupId) {
    const extra = document.getElementById(`${groupId}-extra`);
    const btn = document.getElementById(`${groupId}-more-btn`);
    if (extra) extra.style.display = "block";
    if (btn) btn.style.display = "none";
  },

  async loadArchiveTemplates(archiveID) {
    const box = document.getElementById("diag-templates-content");
    if (!box) return;
    try {
      const res = await this.api(`/api/analysis/templates?archive_id=${archiveID}`);
      if (!res.ok) {
        box.innerHTML = `<span style="color: var(--text-dim);">模板挖掘暂不可用或无数据。</span>`;
        return;
      }
      const templates = await res.json();
      if (!templates || templates.length === 0) {
        box.innerHTML = `<span style="color: var(--text-dim);">未提取到聚合模板。</span>`;
        return;
      }

      let html = `
        <div class="table-responsive">
          <table class="table" style="font-size: 12px;">
            <thead>
              <tr>
                <th style="width: 80px;">级别</th>
                <th style="width: 70px;">频次</th>
                <th>聚类模式 (Pattern)</th>
                <th>原始采样日志 (Sample)</th>
              </tr>
            </thead>
            <tbody>
      `;
      templates.slice(0, 10).forEach(t => {
        const lvlClass = (t.level || "INFO").toLowerCase();
        const targetArchID = t.archive_id || archiveID;
        const sampleFile = t.sample_file || "";
        const sampleLine = t.sample_line || 1;
        const hasJumpTarget = !!(targetArchID && sampleFile);

        let sampleTd = "";
        if (hasJumpTarget) {
          sampleTd = `
            <td style="font-family: monospace; font-size: 11px; cursor: pointer; max-width: 380px;"
                onclick="app.openViewerAndJump(this.dataset.arch, this.dataset.path, parseInt(this.dataset.line, 10))"
                data-arch="${this.escape(targetArchID)}"
                data-path="${this.escape(sampleFile)}"
                data-line="${sampleLine}"
                title="点击在解包查看器中直达 ${this.escape(sampleFile)} 第 ${sampleLine} 行">
              <div style="display: flex; align-items: center; justify-content: space-between; margin-bottom: 2px;">
                <span style="color: #38bdf8; font-size: 10px;">📄 ${this.escape(sampleFile)} : L${sampleLine}</span>
                <span class="badge badge-primary" style="font-size: 9px; padding: 1px 4px;">👁️ 查看</span>
              </div>
              <div style="color: var(--text-dim); overflow: hidden; text-overflow: ellipsis; white-space: nowrap;">
                ${this.escape(t.sample)}
              </div>
            </td>
          `;
        } else {
          sampleTd = `
            <td style="color: var(--text-dim); font-family: monospace; font-size: 11px; max-width: 320px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;" title="${this.escape(t.sample)}">
              ${this.escape(t.sample)}
            </td>
          `;
        }

        html += `
          <tr>
            <td><span class="badge badge-${lvlClass === 'error' || lvlClass === 'fatal' ? 'danger' : lvlClass === 'warn' ? 'warning' : 'muted'}">${t.level || 'INFO'}</span></td>
            <td><strong>${t.count}</strong> 次</td>
            <td><code style="color: #38bdf8; font-size: 11px;">${this.escape(t.pattern)}</code></td>
            ${sampleTd}
          </tr>
        `;
      });
      html += `</tbody></table></div>`;
      box.innerHTML = html;
    } catch (e) {
      box.innerHTML = `<span style="color: var(--danger);">加载模板失败: ${this.escape(e.message)}</span>`;
    }
  },

  async reDiagnoseCurrentReport() {
    const archiveID = this.currentDiagnosisArchiveID || this.currentArchiveId || this.multiAgentJob?.archive_id;
    if (!archiveID) {
      if (this.showToast) this.showToast("未指定待重新诊断的归档包", "warning");
      else alert("未指定待重新诊断的归档包");
      return;
    }

    const subBtns = document.querySelectorAll(".btn-re-diagnose-action");
    subBtns.forEach(b => {
      b.disabled = true;
      b.innerHTML = '<span class="spin">🔄</span> 重新诊断中...';
    });

    if (this.showToast) {
      this.showToast("⏳ 正在依据最新规则库与过滤项重新执行智能诊断...", "info");
    }

    try {
      const res = await this.api(`/api/archives/${archiveID}/diagnose`, "POST");
      if (!res.ok) {
        const errText = await res.text();
        throw new Error(errText || `HTTP ${res.status}`);
      }
      const rep = await res.json();
      if (this.currentDiagnosisArchiveID !== archiveID || rep.archive_id !== archiveID) return;
      this.renderDiagnosisReport(rep);
      if (this.showToast) {
        this.showToast("🎉 重新诊断完成，诊断报告与指标已刷新！", "success");
      }
      if (typeof this.loadArchives === "function") {
        this.loadArchives();
      }
    } catch (e) {
      if (this.showToast) {
        this.showToast("重新诊断失败: " + e.message, "danger");
      } else {
        alert("重新诊断失败: " + e.message);
      }
    } finally {
      const refreshedSubBtns = document.querySelectorAll(".btn-re-diagnose-action");
      refreshedSubBtns.forEach(b => {
        b.disabled = false;
        b.innerHTML = '<span class="btn-re-diag-subicon">🔄</span> 重新诊断';
      });
    }
  },

  // ================= 基准差分对比 (Baseline Diff) =================

  populateDiffArchiveSelects() {
    const selA = document.getElementById("diff-archive-a");
    const selB = document.getElementById("diff-archive-b");
    const selParent = document.getElementById("diff-parent-archive");
    const selTimerange = document.getElementById("diff-timerange-archive");

    let opts = '<option value="">-- 请选择日志包 --</option>';
    let readyArchives = [];
    this.archives.forEach(a => {
      if (a.status === "ready") {
        readyArchives.push(a);
        const tagText = a.tags && a.tags.length > 0 ? ` [${a.tags.join(", ")}]` : "";
        const sizeStr = a.size > 1024 * 1024 ? `${(a.size / (1024 * 1024)).toFixed(1)} MB` : `${(a.size / 1024).toFixed(1)} KB`;
        const fullTitle = `${a.filename}${tagText} (${sizeStr}, ${a.file_count || 0} 个文件)`;
        opts += `<option value="${a.id}" title="${this.escape(fullTitle)}">${this.escape(a.filename)}${this.escape(tagText)} (${sizeStr})</option>`;
      }
    });

    if (selA) selA.innerHTML = opts;
    if (selB) selB.innerHTML = opts;
    if (selParent) selParent.innerHTML = opts;
    if (selTimerange) selTimerange.innerHTML = opts;

    if (readyArchives.length >= 2) {
      if (selA) selA.selectedIndex = 1;
      if (selB) selB.selectedIndex = 2;
    }
    if (readyArchives.length >= 1 && selParent) {
      selParent.selectedIndex = 1;
    }
    if (readyArchives.length >= 1 && selTimerange) {
      selTimerange.selectedIndex = 1;
      this.onDiffTimerangeArchiveChange();
    }

    this.updateDiffArchivePreview('a');
    this.updateDiffArchivePreview('b');
    this.updateDiffParentPreview();
  },

  updateDiffArchivePreview(side) {
    const sel = document.getElementById(`diff-archive-${side}`);
    const previewEl = document.getElementById(`diff-preview-${side}`);
    const tagEl = document.getElementById(`diff-tag-${side}`);
    if (!sel || !previewEl) return;

    const archiveID = sel.value;
    if (!archiveID) {
      previewEl.style.display = "none";
      if (tagEl) tagEl.innerText = "";
      sel.title = "";
      return;
    }

    const a = this.archives.find(item => item.id === archiveID);
    if (!a) {
      previewEl.style.display = "none";
      return;
    }

    sel.title = `${a.filename} (${(a.size / (1024 * 1024)).toFixed(1)} MB)`;
    const tags = a.tags && a.tags.length > 0 ? a.tags.join(", ") : "无";
    if (tagEl) tagEl.innerText = a.tags && a.tags.length > 0 ? `标签: ${tags}` : "";

    const sizeStr = a.size > 1024 * 1024 ? `${(a.size / (1024 * 1024)).toFixed(2)} MB` : `${(a.size / 1024).toFixed(1)} KB`;
    const uploadTime = a.upload_time ? new Date(a.upload_time).toLocaleString() : "-";
    const nodeName = a.storage_node_name || a.assigned_worker || "本地主节点";

    previewEl.innerHTML = `
      <div class="filename-full" title="${this.escape(a.filename)}">📄 ${this.escape(a.filename)}</div>
      <div class="meta-line">
        <span class="meta-item">💾 大小: <strong>${sizeStr}</strong></span>
        <span class="meta-item">📁 文件数: <strong>${a.file_count || 0}</strong></span>
        <span class="meta-item">📝 总行数: <strong>${(a.total_lines || 0).toLocaleString()}</strong></span>
        <span class="meta-item">🖥️ 节点: <strong>${this.escape(nodeName)}</strong></span>
        <span class="meta-item">🏷️ 标签: <strong>${this.escape(tags)}</strong></span>
        <span class="meta-item">🕒 上传: <strong>${uploadTime}</strong></span>
      </div>
    `;
    previewEl.style.display = "flex";
  },

  updateDiffParentPreview() {
    const sel = document.getElementById("diff-parent-archive");
    const previewEl = document.getElementById("diff-parent-preview");
    if (!sel || !previewEl) return;
    const archiveID = sel.value;
    if (!archiveID) {
      previewEl.style.display = "none";
      return;
    }
    const a = this.archives.find(item => item.id === archiveID);
    if (!a) {
      previewEl.style.display = "none";
      return;
    }
    sel.title = a.filename;
    const sizeStr = a.size > 1024 * 1024 ? `${(a.size / (1024 * 1024)).toFixed(2)} MB` : `${(a.size / 1024).toFixed(1)} KB`;
    previewEl.innerHTML = `
      <div class="filename-full">📦 ${this.escape(a.filename)}</div>
      <div class="meta-line">
        <span class="meta-item">💾 压缩包大小: <strong>${sizeStr}</strong></span>
        <span class="meta-item">📁 解压文件总数: <strong>${a.file_count || 0}</strong></span>
        <span class="meta-item">🖥️ 存储节点: <strong>${this.escape(a.storage_node_name || "本地主节点")}</strong></span>
      </div>
    `;
    previewEl.style.display = "flex";
  },

  // 维护同包内子包复合选择器状态 (单一下拉面板、即搜即选、面包屑逐级浏览)
  diffAllSubArchives: [],
  diffAllSubArchivesLoading: false,
  diffAllSubArchivesPromise: null,
  diffSubPickerState: {
    a: { selectedPath: "", browsingDir: "", isOpen: false, meta: null },
    b: { selectedPath: "", browsingDir: "", isOpen: false, meta: null },
  },

  initDiffSubPickerState() {
    this.diffSubPickerState = {
      a: { selectedPath: "", browsingDir: "", isOpen: false, meta: null },
      b: { selectedPath: "", browsingDir: "", isOpen: false, meta: null },
    };
  },

  getDiffSubSelectedPath(side) {
    return this.diffSubPickerState?.[side]?.selectedPath || "";
  },

  // 绑定全局点击关闭浮层事件
  _initDiffPickerGlobalListener() {
    if (this._diffPickerGlobalBound) return;
    this._diffPickerGlobalBound = true;
    document.addEventListener("click", (e) => {
      ['a', 'b'].forEach(side => {
        const wrap = document.getElementById(`diff-picker-wrap-${side}`);
        if (wrap && !wrap.contains(e.target)) {
          this.closeDiffSubPicker(side);
        }
      });
    });
  },

  toggleDiffSubPicker(side, event) {
    if (event) {
      // 若点击的是输入框或清空按键，则不通过父级容器翻转状态
      if (event.target.closest(".diff-picker-input") || event.target.closest(".diff-picker-clear-btn")) {
        return;
      }
    }
    const curOpen = this.diffSubPickerState?.[side]?.isOpen;
    if (curOpen) {
      this.closeDiffSubPicker(side);
    } else {
      this.openDiffSubPicker(side);
    }
  },

  openDiffSubPicker(side) {
    this._initDiffPickerGlobalListener();
    if (!this.diffSubPickerState) this.initDiffSubPickerState();

    // 关闭另一侧浮层避免视觉混乱
    const otherSide = side === 'a' ? 'b' : 'a';
    this.closeDiffSubPicker(otherSide);

    this.diffSubPickerState[side].isOpen = true;
    const dropdown = document.getElementById(`diff-sub-picker-dropdown-${side}`);
    const ctrl = document.getElementById(`diff-picker-ctrl-${side}`);
    if (dropdown) dropdown.style.display = "flex";
    if (ctrl) ctrl.classList.add("focused");

    // 默认进入当前已选目录所在层级，若无则进入根目录
    const curPath = this.diffSubPickerState[side].selectedPath;
    let targetDir = "";
    if (curPath) {
      const parts = curPath.split("/");
      parts.pop();
      targetDir = parts.join("/");
    }
    this.renderDiffSubPickerLevel(side, targetDir);
  },

  closeDiffSubPicker(side) {
    if (!this.diffSubPickerState?.[side]) return;
    this.diffSubPickerState[side].isOpen = false;
    const dropdown = document.getElementById(`diff-sub-picker-dropdown-${side}`);
    const ctrl = document.getElementById(`diff-picker-ctrl-${side}`);
    if (dropdown) dropdown.style.display = "none";
    if (ctrl) ctrl.classList.remove("focused");

    // 恢复输入框展示为已选定路径
    const input = document.getElementById(`diff-sub-search-${side}`);
    const clearBtn = document.getElementById(`btn-clear-sub-search-${side}`);
    const selected = this.diffSubPickerState[side].selectedPath;
    if (input) {
      input.value = selected || "";
      if (clearBtn) clearBtn.style.display = selected ? "inline-block" : "none";
    }
  },

  clearDiffSubPicker(side, event) {
    if (event) event.stopPropagation();
    if (!this.diffSubPickerState) this.initDiffSubPickerState();
    this.diffSubPickerState[side].selectedPath = "";
    this.diffSubPickerState[side].browsingDir = "";
    this.diffSubPickerState[side].meta = null;

    const input = document.getElementById(`diff-sub-search-${side}`);
    const clearBtn = document.getElementById(`btn-clear-sub-search-${side}`);
    const previewEl = document.getElementById(`diff-sub-preview-${side}`);
    if (input) input.value = "";
    if (clearBtn) clearBtn.style.display = "none";
    if (previewEl) previewEl.style.display = "none";

    this.renderDiffSubPickerLevel(side, "");
  },

  onDiffSubPickerInput(side, keyword) {
    const kw = (keyword || "").trim().toLowerCase();
    const clearBtn = document.getElementById(`btn-clear-sub-search-${side}`);
    if (clearBtn) clearBtn.style.display = kw ? "inline-block" : "none";

    // 确保浮层处于打开状态
    const dropdown = document.getElementById(`diff-sub-picker-dropdown-${side}`);
    const ctrl = document.getElementById(`diff-picker-ctrl-${side}`);
    if (dropdown && dropdown.style.display !== "flex") {
      dropdown.style.display = "flex";
      if (ctrl) ctrl.classList.add("focused");
      if (this.diffSubPickerState?.[side]) this.diffSubPickerState[side].isOpen = true;
    }

    const bodyEl = document.getElementById(`diff-picker-body-${side}`);
    if (bodyEl) bodyEl.scrollTop = 0;

    if (!kw) {
      // 关键字清空时，回到当前浏览的目录层级
      const browsing = this.diffSubPickerState?.[side]?.browsingDir || "";
      this.renderDiffSubPickerLevel(side, browsing);
      return;
    }

    // 搜索模式：隐藏面包屑“选定当前层”按键，高亮展示匹配的子包目录
    const selectCurrBtn = document.getElementById(`btn-select-curr-${side}`);
    if (selectCurrBtn) selectCurrBtn.style.display = "none";

    const breadcrumbEl = document.getElementById(`diff-picker-breadcrumb-${side}`);
    if (breadcrumbEl) {
      breadcrumbEl.innerHTML = `<span style="color: #38bdf8; font-weight: 500;">🔍 正在全包深层匹配包含 "${this.escape(kw)}" 的模块:</span>`;
    }

    if (!bodyEl) return;

    // 若全量子目录仍在加载中，提示并等待加载完成后自动刷新搜索
    if (this.diffAllSubArchivesLoading) {
      bodyEl.innerHTML = `<div class="diff-search-empty"><span class="spinner" style="display:inline-block; margin-right:6px;"></span>⏳ 正在加载全包深层目录索引，请稍候...</div>`;
      if (this.diffAllSubArchivesPromise) {
        this.diffAllSubArchivesPromise.then(() => {
          const currentKw = (document.getElementById(`diff-sub-search-${side}`)?.value || "").trim().toLowerCase();
          if (currentKw === kw) {
            this.onDiffSubPickerInput(side, kw);
          }
        });
      }
      return;
    }

    const allSubs = Array.isArray(this.diffAllSubArchives) ? this.diffAllSubArchives : [];

    const filtered = allSubs.filter(s => {
      const p = (s.path || "").toLowerCase();
      const n = (s.name || "").toLowerCase();
      if (p.includes(kw) || n.includes(kw)) return true;
      // 支持按空格分割多词匹配
      const terms = kw.split(/\s+/).filter(Boolean);
      if (terms.length > 1) {
        return terms.every(t => p.includes(t) || n.includes(t));
      }
      return false;
    });

    if (filtered.length === 0) {
      bodyEl.innerHTML = `<div class="diff-search-empty">未匹配到包含 "${this.escape(kw)}" 的子包或目录</div>`;
      return;
    }

    const displayList = filtered.slice(0, 50);
    let html = "";
    displayList.forEach(s => {
      const sizeStr = s.total_size > 1024 * 1024 ? `${(s.total_size / (1024 * 1024)).toFixed(1)} MB` : `${(s.total_size / 1024).toFixed(1)} KB`;
      const icon = s.has_nested ? "📁" : "📄";
      const parts = s.path.split("/");
      const depth = parts.length;

      let highlightedPath = this.escape(s.path);
      const idx = s.path.toLowerCase().indexOf(kw);
      if (idx !== -1) {
        const before = s.path.substring(0, idx);
        const match = s.path.substring(idx, idx + kw.length);
        const after = s.path.substring(idx + kw.length);
        highlightedPath = `${this.escape(before)}<span class="diff-search-highlight">${this.escape(match)}</span>${this.escape(after)}`;
      }

      html += `
        <div class="diff-picker-item" onclick="app.selectDiffSubModule('${side}', '${this.escape(s.path)}', ${s.total_files}, ${s.total_size}, '${this.escape(s.name)}')">
          <div class="diff-picker-item-left">
            <span style="font-size: 13px;">${icon}</span>
            <span class="diff-picker-item-name" title="${this.escape(s.path)}">${highlightedPath}</span>
          </div>
          <div class="diff-picker-item-meta">
            <span class="badge badge-secondary" style="font-size: 10px; padding: 1px 5px;">第 ${depth} 层</span>
            <span>${s.total_files} 文件</span>
            <span>${sizeStr}</span>
            <button type="button" class="diff-picker-btn-select">选定</button>
          </div>
        </div>
      `;
    });

    if (filtered.length > 50) {
      html += `<div style="padding: 6px 12px; font-size: 11px; color: var(--text-dim); text-align: center; border-top: 1px dashed rgba(255,255,255,0.05);">已匹配 ${filtered.length} 条，显示前 50 条，输入更精确关键字缩小范围</div>`;
    }

    bodyEl.innerHTML = html;
  },

  async renderDiffSubPickerLevel(side, dirPath) {
    if (!this.diffSubPickerState) this.initDiffSubPickerState();
    this.diffSubPickerState[side].browsingDir = dirPath;

    const parentID = document.getElementById("diff-parent-archive")?.value;
    const bodyEl = document.getElementById(`diff-picker-body-${side}`);
    const breadcrumbEl = document.getElementById(`diff-picker-breadcrumb-${side}`);
    const selectCurrBtn = document.getElementById(`btn-select-curr-${side}`);

    // 更新面包屑导航
    if (breadcrumbEl) {
      let bHtml = `<span class="breadcrumb-item root" onclick="app.navDiffSubBreadcrumb('${side}', '')">根目录</span>`;
      if (dirPath) {
        const parts = dirPath.split("/");
        let accPath = "";
        parts.forEach((p, idx) => {
          accPath = accPath ? `${accPath}/${p}` : p;
          const currAcc = accPath;
          bHtml += `<span class="breadcrumb-sep">/</span><span class="breadcrumb-item" onclick="app.navDiffSubBreadcrumb('${side}', '${this.escape(currAcc)}')">${this.escape(p)}</span>`;
        });
      }
      breadcrumbEl.innerHTML = bHtml;
    }

    // 只要进入了某个子目录，就允许用户直接“选定当前层”
    if (selectCurrBtn) {
      if (dirPath) {
        const dirBasename = dirPath.split("/").pop() || dirPath;
        selectCurrBtn.innerHTML = `🎯 选定当前层 [${this.escape(dirBasename)}]`;
        selectCurrBtn.style.display = "inline-block";
      } else {
        selectCurrBtn.style.display = "none";
      }
    }

    if (!parentID) {
      if (bodyEl) bodyEl.innerHTML = '<div class="diff-search-empty">请先选择上方的目标日志归档包</div>';
      return;
    }

    if (bodyEl) bodyEl.innerHTML = '<div class="diff-search-empty">⏳ 正在扫描该层级目录...</div>';

    try {
      const url = `/api/archives/${parentID}/sub-archives` + (dirPath ? `?dir=${encodeURIComponent(dirPath)}` : "");
      const res = await this.api(url);
      if (!res.ok) throw new Error(await res.text());
      const subs = await res.json();

      if (!Array.isArray(subs) || subs.length === 0) {
        if (dirPath) {
          if (bodyEl) {
            bodyEl.innerHTML = `
              <div class="diff-search-empty" style="padding: 20px 10px;">
                <p style="color: var(--text-color); margin-bottom: 8px;">该目录下无更深子目录</p>
                <button type="button" class="btn btn-sm btn-primary" onclick="app.selectCurrentDiffSubDir('${side}')">🎯 选定当前层级目录进行对比</button>
              </div>
            `;
          }
        } else {
          if (bodyEl) bodyEl.innerHTML = '<div class="diff-search-empty">该日志包根目录下未检测到独立子包目录</div>';
        }
        return;
      }

      let html = "";
      subs.forEach(s => {
        const sizeStr = s.total_size > 1024 * 1024 ? `${(s.total_size / (1024 * 1024)).toFixed(1)} MB` : `${(s.total_size / 1024).toFixed(1)} KB`;
        const icon = s.has_nested ? "📁" : "📄";
        const isCurrentSelected = this.diffSubPickerState[side].selectedPath === s.path;
        const activeClass = isCurrentSelected ? "active" : "";

        html += `
          <div class="diff-picker-item ${activeClass}">
            <div class="diff-picker-item-left" onclick="app.handleDiffSubItemClick('${side}', '${this.escape(s.path)}', ${s.has_nested ? 'true' : 'false'}, ${s.total_files}, ${s.total_size}, '${this.escape(s.name)}')">
              <span style="font-size: 13px;">${icon}</span>
              <span class="diff-picker-item-name" title="${this.escape(s.path)}">${this.escape(s.name)}</span>
            </div>
            <div class="diff-picker-item-meta">
              <span>${s.total_files} 文件</span>
              <span>${sizeStr}</span>
              ${s.has_nested ? `<button type="button" class="diff-picker-btn-drill" onclick="event.stopPropagation(); app.renderDiffSubPickerLevel('${side}', '${this.escape(s.path)}')">下钻 ↳</button>` : ''}
              <button type="button" class="diff-picker-btn-select" onclick="event.stopPropagation(); app.selectDiffSubModule('${side}', '${this.escape(s.path)}', ${s.total_files}, ${s.total_size}, '${this.escape(s.name)}')">选定</button>
            </div>
          </div>
        `;
      });

      if (bodyEl) {
        bodyEl.innerHTML = html;
        bodyEl.scrollTop = 0;
      }
    } catch (err) {
      if (bodyEl) bodyEl.innerHTML = `<div class="diff-search-empty" style="color: var(--danger);">加载失败: ${this.escape(err.message)}</div>`;
    }
  },

  navDiffSubBreadcrumb(side, dirPath) {
    this.renderDiffSubPickerLevel(side, dirPath);
  },

  handleDiffSubItemClick(side, path, hasNested, totalFiles, totalSize, name) {
    if (hasNested) {
      // 包含下级目录，点击进入下一层
      this.renderDiffSubPickerLevel(side, path);
    } else {
      // 叶子目录，直接选定
      this.selectDiffSubModule(side, path, totalFiles, totalSize, name);
    }
  },

  selectCurrentDiffSubDir(side) {
    const dir = this.diffSubPickerState?.[side]?.browsingDir;
    if (!dir) return;
    const targetSub = (this.diffAllSubArchives || []).find(s => s.path === dir);
    const totalFiles = targetSub ? targetSub.total_files : 0;
    const totalSize = targetSub ? targetSub.total_size : 0;
    const name = targetSub ? targetSub.name : dir.split("/").pop();
    this.selectDiffSubModule(side, dir, totalFiles, totalSize, name);
  },

  selectDiffSubModule(side, path, totalFiles = 0, totalSize = 0, name = "") {
    if (!this.diffSubPickerState) this.initDiffSubPickerState();
    this.diffSubPickerState[side].selectedPath = path;
    this.diffSubPickerState[side].meta = { totalFiles, totalSize, name: name || path };

    const input = document.getElementById(`diff-sub-search-${side}`);
    const clearBtn = document.getElementById(`btn-clear-sub-search-${side}`);
    if (input) input.value = path;
    if (clearBtn) clearBtn.style.display = "inline-block";

    this.updateDiffSubPreviewCard(side);
    this.closeDiffSubPicker(side);
  },

  updateDiffSubPreviewCard(side) {
    const state = this.diffSubPickerState?.[side];
    const previewEl = document.getElementById(`diff-sub-preview-${side}`);
    if (!previewEl) return;

    const curPath = state?.selectedPath || "";
    if (!curPath) {
      previewEl.style.display = "none";
      return;
    }

    const parts = curPath.split("/");
    const depth = parts.length;
    const meta = state?.meta;

    let metaLine = `<span class="meta-item">📁 深度层级: <strong>第 ${depth} 层 (${this.escape(parts[parts.length - 1])})</strong></span>`;
    if (meta && meta.totalFiles !== undefined) {
      const sizeStr = meta.totalSize > 1024 * 1024 ? `${(meta.totalSize / (1024 * 1024)).toFixed(1)} MB` : `${(meta.totalSize / 1024).toFixed(1)} KB`;
      metaLine += `
        <span class="meta-item">📄 包含文件: <strong>${meta.totalFiles}</strong></span>
        <span class="meta-item">💾 大小: <strong>${sizeStr}</strong></span>
      `;
    }

    previewEl.innerHTML = `
      <div class="filename-full" title="${this.escape(curPath)}">🧩 ${this.escape(curPath)}</div>
      <div class="meta-line">
        ${metaLine}
      </div>
    `;
    previewEl.style.display = "flex";
  },

  // 一键对调基准 A 与待测 B 的子模块
  swapDiffSubSides() {
    if (!this.diffSubPickerState) this.initDiffSubPickerState();
    const tempState = JSON.parse(JSON.stringify(this.diffSubPickerState.a));
    this.diffSubPickerState.a = JSON.parse(JSON.stringify(this.diffSubPickerState.b));
    this.diffSubPickerState.b = tempState;

    ['a', 'b'].forEach(side => {
      const input = document.getElementById(`diff-sub-search-${side}`);
      const clearBtn = document.getElementById(`btn-clear-sub-search-${side}`);
      const sel = this.diffSubPickerState[side].selectedPath;
      if (input) input.value = sel || "";
      if (clearBtn) clearBtn.style.display = sel ? "inline-block" : "none";
      this.updateDiffSubPreviewCard(side);
    });
  },

  onDiffModeChange() {
    const mode = document.querySelector('input[name="diff-mode"]:checked')?.value || "inter";
    const secInter = document.getElementById("diff-selector-inter");
    const secIntra = document.getElementById("diff-selector-intra");
    const secTimerange = document.getElementById("diff-selector-timerange");

    if (secInter) secInter.style.display = mode === "inter" ? "block" : "none";
    if (secIntra) secIntra.style.display = mode === "intra" ? "block" : "none";
    if (secTimerange) secTimerange.style.display = mode === "timerange" ? "block" : "none";

    if (mode === "intra") {
      this.onDiffParentArchiveChange();
    } else if (mode === "timerange") {
      this.onDiffTimerangeArchiveChange();
    } else {
      this.updateDiffArchivePreview('a');
      this.updateDiffArchivePreview('b');
    }
  },

  diffTimerangeFiles: [],

  async onDiffTimerangeArchiveChange() {
    const selArchive = document.getElementById("diff-timerange-archive");
    const archiveID = selArchive?.value;
    const selFile = document.getElementById("diff-timerange-file");
    const searchInput = document.getElementById("diff-timerange-file-search");
    const clearBtn = document.getElementById("diff-timerange-file-clear-btn");
    const countBadge = document.getElementById("diff-timerange-file-count");
    const searchResBox = document.getElementById("diff-timerange-file-search-results");
    const hintBox = document.getElementById("diff-timerange-hint-box");
    if (hintBox) hintBox.style.display = "none";
    if (searchInput) searchInput.value = "";
    if (clearBtn) clearBtn.style.display = "none";
    if (countBadge) countBadge.innerText = "";
    if (searchResBox) searchResBox.style.display = "none";
    this.diffTimerangeFiles = [];

    if (!archiveID) {
      if (selFile) selFile.innerHTML = '<option value="">-- 请先选择日志归档包 --</option>';
      return;
    }

    if (selFile) selFile.innerHTML = '<option value="">⏳ 正在获取日志文件列表...</option>';

    try {
      const res = await this.api(`/api/archives/${archiveID}/files`);
      if (!res.ok) throw new Error(await res.text());
      const files = await res.json();

      const logFiles = (Array.isArray(files) ? files : [])
        .filter(f => !f.is_directory)
        .map(f => ({
          ...f,
          _pathLower: (f.relative_path || "").toLowerCase(),
        }));
      this.diffTimerangeFiles = logFiles;

      if (logFiles.length === 0) {
        if (selFile) selFile.innerHTML = '<option value="">未找到解压后的日志文件</option>';
        if (countBadge) countBadge.innerText = "0 个文件";
        return;
      }

      if (countBadge) countBadge.innerText = `共 ${logFiles.length} 个文件`;

      this.renderDiffTimerangeFiles(logFiles);

      if (selFile && logFiles.length > 0) {
        selFile.selectedIndex = 1;
        this.onDiffTimerangeFileChange();
      }
    } catch (err) {
      if (selFile) selFile.innerHTML = `<option value="">加载文件列表失败: ${this.escape(err.message)}</option>`;
    }
  },

  renderDiffTimerangeFiles(fileList) {
    const selFile = document.getElementById("diff-timerange-file");
    if (!selFile) return;

    const MAX_SELECT_OPTIONS = 200;
    const list = Array.isArray(fileList) ? fileList : [];
    const displayList = list.slice(0, MAX_SELECT_OPTIONS);
    let opts = '<option value="">-- 请选择日志文件 --</option>';
    for (let i = 0; i < displayList.length; i++) {
      const f = displayList[i];
      const sizeStr = f.size > 1024 * 1024 ? `${(f.size / (1024 * 1024)).toFixed(1)} MB` : `${(f.size / 1024).toFixed(1)} KB`;
      opts += `<option value="${this.escape(f.relative_path)}" title="${this.escape(f.relative_path)} (${sizeStr})">📄 ${this.escape(f.relative_path)} (${sizeStr})</option>`;
    }
    if (list.length > MAX_SELECT_OPTIONS) {
      opts += `<option value="" disabled>… 还有 ${(list.length - MAX_SELECT_OPTIONS).toLocaleString()} 个文件，请在上方搜索框输入关键字缩小范围</option>`;
    }
    selFile.innerHTML = opts;
  },

  filterDiffTimerangeFiles(keyword) {
    const raw = keyword || "";
    const kw = raw.trim();
    const clearBtn = document.getElementById("diff-timerange-file-clear-btn");
    if (clearBtn) clearBtn.style.display = kw ? "inline-block" : "none";

    if (this._diffFileFilterTimer) {
      clearTimeout(this._diffFileFilterTimer);
      this._diffFileFilterTimer = null;
    }

    const allFiles = Array.isArray(this.diffTimerangeFiles) ? this.diffTimerangeFiles : [];
    if (allFiles.length === 0) return;

    if (allFiles.length > 500) {
      this._diffFileFilterTimer = setTimeout(() => {
        this._diffFileFilterTimer = null;
        this.filterDiffTimerangeFilesNow(raw);
      }, 150);
    } else {
      this.filterDiffTimerangeFilesNow(raw);
    }
  },

  filterDiffTimerangeFilesNow(keyword) {
    if (this._diffFileFilterTimer) {
      clearTimeout(this._diffFileFilterTimer);
      this._diffFileFilterTimer = null;
    }
    const kw = (keyword || "").trim().toLowerCase();
    const clearBtn = document.getElementById("diff-timerange-file-clear-btn");
    const countBadge = document.getElementById("diff-timerange-file-count");
    const selFile = document.getElementById("diff-timerange-file");
    const searchResBox = document.getElementById("diff-timerange-file-search-results");

    if (clearBtn) clearBtn.style.display = kw ? "inline-block" : "none";

    const allFiles = Array.isArray(this.diffTimerangeFiles) ? this.diffTimerangeFiles : [];
    if (allFiles.length === 0) return;

    let filtered;
    if (!kw) {
      filtered = allFiles;
    } else {
      filtered = [];
      for (let i = 0; i < allFiles.length; i++) {
        const f = allFiles[i];
        const pathLower = f._pathLower !== undefined ? f._pathLower : (f.relative_path || "").toLowerCase();
        if (pathLower.indexOf(kw) !== -1) {
          filtered.push(f);
        }
      }
    }

    if (countBadge) {
      countBadge.innerText = kw ? `匹配 ${filtered.length} / ${allFiles.length} 个文件` : `共 ${allFiles.length} 个文件`;
    }

    const prevSelectedVal = selFile ? selFile.value : "";
    this.renderDiffTimerangeFiles(filtered);

    if (filtered.length > 0 && selFile) {
      selFile.selectedIndex = 1;
      if ((!kw || filtered.length <= 200) && selFile.value !== prevSelectedVal) {
        this.onDiffTimerangeFileChange();
      }
    } else if (selFile) {
      selFile.selectedIndex = 0;
      if (prevSelectedVal) {
        this.onDiffTimerangeFileChange();
      }
    }

    if (searchResBox) {
      if (!kw) {
        searchResBox.style.display = "none";
        return;
      }
      if (filtered.length === 0) {
        searchResBox.innerHTML = `<div class="diff-search-empty">未匹配到包含 "${this.escape(kw)}" 的日志文件</div>`;
        searchResBox.style.display = "block";
        return;
      }

      const displayList = filtered.slice(0, 30);
      let html = "";
      displayList.forEach(f => {
        const sizeStr = f.size > 1024 * 1024 ? `${(f.size / (1024 * 1024)).toFixed(1)} MB` : `${(f.size / 1024).toFixed(1)} KB`;
        const linesStr = f.line_count > 0 ? `${f.line_count.toLocaleString()} 行` : "";
        const pathLower = f._pathLower !== undefined ? f._pathLower : f.relative_path.toLowerCase();
        const idx = pathLower.indexOf(kw);
        let highlightedPath = this.escape(f.relative_path);
        if (idx !== -1) {
          const before = f.relative_path.substring(0, idx);
          const match = f.relative_path.substring(idx, idx + kw.length);
          const after = f.relative_path.substring(idx + kw.length);
          highlightedPath = `${this.escape(before)}<span class="diff-search-highlight">${this.escape(match)}</span>${this.escape(after)}`;
        }

        html += `
          <div class="diff-search-item" onclick="app.selectDiffTimerangeFile('${this.escape(f.relative_path)}')">
            <div class="diff-search-item-path">
              <span style="margin-right: 4px;">📄</span>
              <span>${highlightedPath}</span>
            </div>
            <div class="diff-search-item-meta">
              ${linesStr ? `<span>${linesStr}</span>` : ''}
              <span>${sizeStr}</span>
            </div>
          </div>
        `;
      });

      if (filtered.length > 30) {
        html += `<div style="padding: 6px 12px; font-size: 11px; color: var(--text-dim); text-align: center; border-top: 1px dashed rgba(255,255,255,0.05);">已展示前 30 个匹配文件，输入更多关键字精确查找</div>`;
      }

      searchResBox.innerHTML = html;
      searchResBox.style.display = "block";
    }
  },

  selectDiffTimerangeFile(filePath) {
    const searchResBox = document.getElementById("diff-timerange-file-search-results");
    if (searchResBox) searchResBox.style.display = "none";

    const searchInput = document.getElementById("diff-timerange-file-search");
    if (searchInput) searchInput.value = filePath;
    const clearBtn = document.getElementById("diff-timerange-file-clear-btn");
    if (clearBtn) clearBtn.style.display = "inline-block";

    const selFile = document.getElementById("diff-timerange-file");
    if (selFile) {
      let found = false;
      for (let i = 0; i < selFile.options.length; i++) {
        if (selFile.options[i].value === filePath) {
          selFile.selectedIndex = i;
          found = true;
          break;
        }
      }
      if (!found) {
        const opt = document.createElement("option");
        opt.value = filePath;
        opt.innerText = "📄 " + filePath;
        selFile.appendChild(opt);
        selFile.value = filePath;
      }
      this.onDiffTimerangeFileChange();
    }
  },

  clearDiffTimerangeFileSearch() {
    const searchInput = document.getElementById("diff-timerange-file-search");
    if (searchInput) searchInput.value = "";
    this.filterDiffTimerangeFilesNow("");
  },

  async onDiffTimerangeFileChange() {
    const selArchive = document.getElementById("diff-timerange-archive");
    const selFile = document.getElementById("diff-timerange-file");
    const archiveID = selArchive?.value;
    const filePath = selFile?.value;
    const hintBox = document.getElementById("diff-timerange-hint-box");
    const spanText = document.getElementById("diff-timerange-span");

    this.currentDetectedTimeSpan = null;
    if (!archiveID || !filePath) {
      if (hintBox) hintBox.style.display = "none";
      return;
    }

    if (spanText) spanText.innerText = "正在探测时间跨度...";
    if (hintBox) hintBox.style.display = "flex";

    try {
      const res = await this.api(`/api/archives/${archiveID}/file-timerange?file=${encodeURIComponent(filePath)}`);
      if (!res.ok) throw new Error(await res.text());
      const data = await res.json();

      if (data.start_time && data.end_time) {
        this.currentDetectedTimeSpan = { start: data.start_time, end: data.end_time };
        if (spanText) spanText.innerText = `${data.start_time}  至  ${data.end_time}`;
        if (hintBox) hintBox.style.display = "flex";

        // 如果用户尚未输入时间，自动预填
        const startA = document.getElementById("diff-time-start-a");
        const endB = document.getElementById("diff-time-end-b");
        if (startA && !startA.value && endB && !endB.value) {
          this.autoFillTimerange();
        }
      } else if (data.start_time || data.end_time) {
        const single = data.start_time || data.end_time;
        if (spanText) spanText.innerText = `仅探测到单点时间: ${single}`;
        if (hintBox) hintBox.style.display = "flex";
      } else {
        if (spanText) spanText.innerText = "未在文件首尾提取到标准格式时间戳，请手动输入时间区间";
        if (hintBox) hintBox.style.display = "flex";
      }
    } catch (err) {
      if (spanText) spanText.innerText = "时间探测失败，请手动输入";
      if (hintBox) hintBox.style.display = "flex";
    }
  },

  autoFillTimerange() {
    if (!this.currentDetectedTimeSpan || !this.currentDetectedTimeSpan.start || !this.currentDetectedTimeSpan.end) {
      return;
    }
    const tStart = new Date(this.currentDetectedTimeSpan.start.replace(/-/g, "/"));
    const tEnd = new Date(this.currentDetectedTimeSpan.end.replace(/-/g, "/"));

    let midStr = "";
    if (!isNaN(tStart.getTime()) && !isNaN(tEnd.getTime()) && tEnd > tStart) {
      const midTime = new Date((tStart.getTime() + tEnd.getTime()) / 2);
      const pad = n => String(n).padStart(2, '0');
      midStr = `${midTime.getFullYear()}-${pad(midTime.getMonth() + 1)}-${pad(midTime.getDate())} ${pad(midTime.getHours())}:${pad(midTime.getMinutes())}:${pad(midTime.getSeconds())}`;
    }

    const inputStartA = document.getElementById("diff-time-start-a");
    const inputEndA = document.getElementById("diff-time-end-a");
    const inputStartB = document.getElementById("diff-time-start-b");
    const inputEndB = document.getElementById("diff-time-end-b");

    if (inputStartA) inputStartA.value = this.currentDetectedTimeSpan.start;
    if (inputEndA) inputEndA.value = midStr || this.currentDetectedTimeSpan.start;
    if (inputStartB) inputStartB.value = midStr || this.currentDetectedTimeSpan.end;
    if (inputEndB) inputEndB.value = this.currentDetectedTimeSpan.end;
  },

  async onDiffParentArchiveChange() {
    const selParent = document.getElementById("diff-parent-archive");
    const archiveID = selParent?.value;
    const hint = document.getElementById("diff-sub-hint");
    const countA = document.getElementById("diff-sub-count-a");
    const countB = document.getElementById("diff-sub-count-b");

    this.updateDiffParentPreview();
    this.initDiffSubPickerState();
    this.clearDiffSubPicker('a');
    this.clearDiffSubPicker('b');
    this.diffAllSubArchives = [];
    this.diffAllSubArchivesLoading = true;

    if (!archiveID) {
      this.diffAllSubArchivesLoading = false;
      this.diffAllSubArchivesPromise = null;
      if (hint) hint.innerHTML = "";
      if (countA) countA.innerText = "";
      if (countB) countB.innerText = "";
      return;
    }

    if (countA) countA.innerText = "⏳ 正在探测...";
    if (countB) countB.innerText = "⏳ 正在探测...";
    if (hint) hint.innerHTML = "⏳ 正在扫描该压缩包内所有解压出来的独立子压缩包、多层嵌套包与子模块目录...";

    // 异步加载全量子目录供搜索框毫秒级过滤
    this.diffAllSubArchivesPromise = this.api(`/api/archives/${archiveID}/sub-archives?all=true`).then(async res => {
      if (res.ok) {
        this.diffAllSubArchives = await res.json();
        const cntStr = `共 ${this.diffAllSubArchives.length} 个子模块`;
        if (countA) countA.innerText = cntStr;
        if (countB) countB.innerText = cntStr;
      }
    }).catch(e => {
      console.warn("加载全量子目录搜索索引失败:", e);
    }).finally(() => {
      this.diffAllSubArchivesLoading = false;
    });

    try {
      const res = await this.api(`/api/archives/${archiveID}/sub-archives`);
      if (!res.ok) throw new Error(await res.text());
      const subs = await res.json();

      if (!Array.isArray(subs) || subs.length === 0) {
        if (hint) {
          hint.innerHTML = '<span style="color: var(--warning);">⚠️ 该日志包内所有文件均直接平铺在根目录下，未检测到多个独立子包/节点模块。建议使用上方“跨日志包对比”模式。</span>';
        }
        return;
      }

      if (subs.length >= 2) {
        // 自动为您预选前两个子模块，极大减少用户操作
        const subA = subs[0];
        const subB = subs[1];
        this.selectDiffSubModule('a', subA.path, subA.total_files, subA.total_size, subA.name);
        this.selectDiffSubModule('b', subB.path, subB.total_files, subB.total_size, subB.name);

        if (hint) {
          hint.innerHTML = `<span style="color: #34d399;">✔ 智能识别出 <strong>${subs.length}</strong> 个子包/节点模块，已自动预选前两项。点击输入框可随时切换或即搜即选。</span>`;
        }
      } else if (subs.length === 1) {
        const subA = subs[0];
        this.selectDiffSubModule('a', subA.path, subA.total_files, subA.total_size, subA.name);
        if (hint) {
          hint.innerHTML = `<span style="color: #fbbf24;">ℹ️ 该包仅探测到 1 个根级子模块 [${subA.name}]，已为您填入 A 方，请点击展开 B 方继续下钻选择其深层子模块对比。</span>`;
        }
      }
    } catch (err) {
      if (hint) hint.innerHTML = `<span style="color: var(--danger);">探测包内子包失败: ${this.escape(err.message)}</span>`;
    }
  },

  getDiffSelectedLogLevels() {
    const levels = [];
    if (document.getElementById("diff-lvl-critical")?.checked) levels.push("CRITICAL");
    if (document.getElementById("diff-lvl-error")?.checked) levels.push("ERROR");
    if (document.getElementById("diff-lvl-warn")?.checked) levels.push("WARN");
    if (document.getElementById("diff-lvl-info")?.checked) levels.push("INFO");
    if (document.getElementById("diff-lvl-debug")?.checked) levels.push("DEBUG");
    return levels;
  },

  resetDiffLogLevels(mode = "default") {
    const chkCrit = document.getElementById("diff-lvl-critical");
    const chkErr = document.getElementById("diff-lvl-error");
    const chkWarn = document.getElementById("diff-lvl-warn");
    const chkInfo = document.getElementById("diff-lvl-info");
    const chkDebug = document.getElementById("diff-lvl-debug");

    if (mode === "all") {
      if (chkCrit) chkCrit.checked = true;
      if (chkErr) chkErr.checked = true;
      if (chkWarn) chkWarn.checked = true;
      if (chkInfo) chkInfo.checked = true;
      if (chkDebug) chkDebug.checked = true;
    } else {
      // 默认推荐过滤高危级别: WARN, ERR, CRITIC
      if (chkCrit) chkCrit.checked = true;
      if (chkErr) chkErr.checked = true;
      if (chkWarn) chkWarn.checked = true;
      if (chkInfo) chkInfo.checked = false;
      if (chkDebug) chkDebug.checked = false;
    }
  },

  async executeDiffAnalysis() {
    const mode = document.querySelector('input[name="diff-mode"]:checked')?.value || "inter";
    const selectedLevels = this.getDiffSelectedLogLevels();
    if (selectedLevels.length === 0) {
      alert("请至少勾选一个需要对比的日志级别！推荐勾选 WARN、ERR、CRITIC。");
      return;
    }
    let payload = {
      log_levels: selectedLevels,
    };

    const btnInter = document.getElementById("btn-run-diff-inter");
    const btnIntra = document.getElementById("btn-run-diff-intra");
    const btnTimerange = document.getElementById("btn-run-diff-timerange");
    let activeBtn = btnInter;
    if (mode === "intra") activeBtn = btnIntra;
    if (mode === "timerange") activeBtn = btnTimerange;

    if (mode === "timerange") {
      const archID = document.getElementById("diff-timerange-archive")?.value;
      const filePath = document.getElementById("diff-timerange-file")?.value;
      const startA = document.getElementById("diff-time-start-a")?.value?.trim() || "";
      const endA = document.getElementById("diff-time-end-a")?.value?.trim() || "";
      const startB = document.getElementById("diff-time-start-b")?.value?.trim() || "";
      const endB = document.getElementById("diff-time-end-b")?.value?.trim() || "";

      if (!archID) {
        alert("请先选择目标日志归档包");
        return;
      }
      if (!filePath) {
        alert("请先选择目标日志文件");
        return;
      }
      if (!startA && !endA) {
        alert("请至少输入基准时间段 A 的起始时间或结束时间");
        return;
      }
      if (!startB && !endB) {
        alert("请至少输入待测时间段 B 的起始时间或结束时间");
        return;
      }

      payload = {
        ...payload,
        mode: "timerange",
        archive_id: archID,
        file_path: filePath,
        start_time_a: startA,
        end_time_a: endA,
        start_time_b: startB,
        end_time_b: endB,
      };
    } else if (mode === "intra") {
      const parentID = document.getElementById("diff-parent-archive")?.value;
      const subA = this.getDiffSubSelectedPath('a');
      const subB = this.getDiffSubSelectedPath('b');

      if (!parentID) {
        alert("请先选择目标综合聚合日志包");
        return;
      }
      if (!subA || !subB) {
        alert("请同时选择包内的基准子包 A 与待测子包 B (支持逐层下钻选定具体子目录)");
        return;
      }
      if (subA === subB) {
        alert("同一包内对比必须选择两个不同的内部子包或路径！");
        return;
      }
      payload = {
        ...payload,
        archive_id_a: parentID,
        sub_path_a: subA,
        archive_id_b: parentID,
        sub_path_b: subB,
      };
    } else {
      const idA = document.getElementById("diff-archive-a")?.value;
      const idB = document.getElementById("diff-archive-b")?.value;
      if (!idA || !idB) {
        alert("请同时选择基准日志包 A 与待测日志包 B");
        return;
      }
      if (idA === idB) {
        alert("跨包对比请选择两份不同的归档包！若对比同一个压缩包内的不同子包或时间段，请切换对应维度模式。");
        return;
      }
      payload = {
        ...payload,
        archive_id_a: idA,
        archive_id_b: idB,
      };
    }

    if (activeBtn) {
      activeBtn.disabled = true;
      activeBtn.innerText = "正在深度差分计算...";
    }

    const resCard = document.getElementById("diff-result-card");
    try {
      const res = await this.api("/api/analysis/diff", "POST", payload);
      if (!res.ok) {
        throw new Error(await res.text());
      }
      const data = await res.json();
      this.currentDiffData = data;
      this.markedDiffNoisePatterns = this.markedDiffNoisePatterns || new Set();

      // 获取已有生效的误报白名单规则
      let existingNoisePatterns = new Set();
      try {
        const noiseResp = await this.api("/api/ai/noise");
        if (noiseResp.ok) {
          const rules = await noiseResp.json();
          (rules || []).forEach(r => {
            if (r && r.pattern) existingNoisePatterns.add(r.pattern.trim());
          });
        }
      } catch (e) {
        // 容错降级
      }

      resCard.style.display = "block";
      const lvlBadge = data.filtered_levels && data.filtered_levels.length > 0 
        ? ` <span style="font-size: 11px; background: rgba(56, 189, 248, 0.2); color: #38bdf8; padding: 2px 6px; border-radius: 4px; margin-left: 6px;">🎯 级别过滤: ${data.filtered_levels.join(', ')}</span>`
        : "";
      document.getElementById("diff-analyzed-at").innerHTML = `对比时间: ${new Date(data.analyzed_at).toLocaleTimeString()}${lvlBadge}`;

      const isTimeRange = data.scope_type === "time_range";
      const filesSection = document.getElementById("diff-files-section");
      const statFilesLabel = document.querySelector("#diff-stat-files")?.previousElementSibling;

      if (isTimeRange) {
        if (statFilesLabel) statFilesLabel.innerText = "匹配日志行数对比";
        document.getElementById("diff-stat-files").innerText = `${data.total_lines_a} vs ${data.total_lines_b}`;
        if (filesSection) filesSection.style.display = "none";
      } else {
        if (statFilesLabel) statFilesLabel.innerText = "解压文件总数对比";
        document.getElementById("diff-stat-files").innerText = `${data.total_files_a} vs ${data.total_files_b}`;
        if (filesSection) filesSection.style.display = "grid";
      }

      document.getElementById("diff-stat-events").innerText = `${data.total_events_a} vs ${data.total_events_b}`;
      const surgingEl = document.getElementById("diff-stat-surging-patterns");
      if (surgingEl) surgingEl.innerText = (data.surging_templates ? data.surging_templates.length : 0);
      document.getElementById("diff-stat-new-patterns").innerText = (data.new_templates ? data.new_templates.length : 0);

      // 误报免疫模式统计卡片
      const noiseCard = document.getElementById("diff-stat-noise-card");
      const noiseVal = document.getElementById("diff-stat-suppressed-noises");
      if (noiseCard && noiseVal) {
        if (data.suppressed_noises > 0) {
          noiseCard.style.display = "flex";
          noiseVal.innerText = data.suppressed_noises;
        } else {
          noiseCard.style.display = "none";
        }
      }

      // 批量标记操作工具栏展示/隐藏
      const surgingActions = document.getElementById("diff-surging-actions");
      if (surgingActions) {
        surgingActions.style.display = (data.surging_templates && data.surging_templates.length > 0) ? "flex" : "none";
      }
      const newActions = document.getElementById("diff-new-actions");
      if (newActions) {
        newActions.style.display = (data.new_templates && data.new_templates.length > 0) ? "flex" : "none";
      }

      document.getElementById("diff-summary-alert").innerText = data.summary_text;

      // 渲染频次暴增模式 (Surging Storm Patterns)
      const surgingTbody = document.getElementById("diff-surging-templates-tbody");
      if (surgingTbody) {
        if (data.surging_templates && data.surging_templates.length > 0) {
          surgingTbody.innerHTML = data.surging_templates.map((t, idx) => {
            const lvl = (t.level || "INFO").toLowerCase();
            const targetArchID = t.archive_id || data.archive_id_b;
            const sampleFile = t.sample_file || "";
            const sampleLine = t.sample_line || 1;
            const hasJumpTarget = !!(targetArchID && sampleFile);

            let sampleHtml = "";
            if (hasJumpTarget) {
              sampleHtml = `
                <div style="cursor: pointer; padding: 6px 10px; border-radius: 6px; background: rgba(15, 23, 42, 0.5); border: 1px solid rgba(248, 113, 113, 0.25); transition: all 0.2s;"
                     onmouseover="this.style.background='rgba(248, 113, 113, 0.12)'; this.style.borderColor='rgba(248, 113, 113, 0.6)';"
                     onmouseout="this.style.background='rgba(15, 23, 42, 0.5)'; this.style.borderColor='rgba(248, 113, 113, 0.25)';"
                     onclick="app.openViewerAndJump(this.dataset.arch, this.dataset.path, parseInt(this.dataset.line, 10))"
                     data-arch="${this.escape(targetArchID)}"
                     data-path="${this.escape(sampleFile)}"
                     data-line="${sampleLine}"
                     title="点击在解包查看器中直达 ${this.escape(sampleFile)} 第 ${sampleLine} 行">
                  <div style="display: flex; align-items: center; justify-content: space-between; margin-bottom: 4px;">
                    <span style="color: #f87171; font-size: 11px; font-weight: 600;">
                      📄 ${this.escape(sampleFile)} <span style="color: #fbbf24; font-weight: normal;">(第 ${sampleLine} 行)</span>
                    </span>
                    <span class="badge badge-danger" style="font-size: 10px; padding: 2px 6px; line-height: 1.2;">👁️ 定位直达</span>
                  </div>
                  <div style="color: var(--text-color, #e2e8f0); font-family: monospace; font-size: 11px; white-space: pre-wrap; word-break: break-all; line-height: 1.4;">
                    ${this.escape(t.sample)}
                  </div>
                </div>
              `;
            } else {
              sampleHtml = `<div style="color: var(--text-dim); font-family: monospace; font-size: 11px; white-space: pre-wrap; word-break: break-all;">${this.escape(t.sample)}</div>`;
            }

            const badgeText = t.surge_badge || `+${t.surge_ratio.toFixed(1)}x`;
            const badgeBg = t.surge_ratio >= 10.0 ? "background: rgba(239, 68, 68, 0.2); color: #f87171; border: 1px solid rgba(239, 68, 68, 0.5);"
                          : t.surge_ratio >= 3.0 ? "background: rgba(245, 158, 11, 0.2); color: #fbbf24; border: 1px solid rgba(245, 158, 11, 0.5);"
                          : "background: rgba(59, 130, 246, 0.2); color: #60a5fa; border: 1px solid rgba(59, 130, 246, 0.5);";

            const patKey = (t.pattern || "").trim();
            const isMarked = existingNoisePatterns.has(patKey) || this.markedDiffNoisePatterns.has(patKey);
            const actionBtn = `
              <button type="button" 
                      class="btn btn-xs ${isMarked ? 'btn-secondary' : 'btn-outline-warning'}" 
                      style="padding: 3px 8px; font-size: 11px; white-space: nowrap; ${isMarked ? 'opacity: 0.65; cursor: not-allowed;' : ''}"
                      ${isMarked ? 'disabled' : ''}
                      onclick="app.quickAddDiffPatternToNoise(${idx}, 'surging')"
                      title="${isMarked ? '该故障模式已在误报规则库中' : '一键将此频次暴增模式标记为误报并加入误报库'}">
                ${isMarked ? '🛡️ 已在误报库' : '🚫 标记误报'}
              </button>
            `;

            return `
              <tr>
                <td><span class="badge badge-${lvl === 'error' || lvl === 'fatal' ? 'danger' : lvl === 'warn' ? 'warning' : 'muted'}">${t.level || 'INFO'}</span></td>
                <td>
                  <span style="color: var(--text-dim); font-size: 12px;">${t.count_a} 次</span>
                  <span style="margin: 0 4px; color: var(--primary);">➔</span>
                  <strong style="color: #f87171; font-size: 13px;">${t.count_b} 次</strong>
                </td>
                <td>
                  <span style="display: inline-block; padding: 2px 7px; border-radius: 4px; font-size: 11px; font-weight: 600; ${badgeBg}">
                    ${this.escape(badgeText)}
                  </span>
                </td>
                <td><code style="color: #fbbf24; font-size: 11px; word-break: break-all;">${this.escape(t.pattern)}</code></td>
                <td>${sampleHtml}</td>
                <td style="text-align: center; vertical-align: middle;">${actionBtn}</td>
              </tr>
            `;
          }).join("");
        } else {
          surgingTbody.innerHTML = `<tr><td colspan="6" style="text-align: center; color: var(--text-dim); padding: 15px;">✔ 未检出显著频次暴增模式 (已有模式频次变化平稳)</td></tr>`;
        }
      }

      // 渲染独有新增异常模式
      const tbody = document.getElementById("diff-new-templates-tbody");
      if (data.new_templates && data.new_templates.length > 0) {
        tbody.innerHTML = data.new_templates.map((t, idx) => {
          const lvl = (t.level || "INFO").toLowerCase();
          const targetArchID = t.archive_id || data.archive_id_b;
          const sampleFile = t.sample_file || "";
          const sampleLine = t.sample_line || 1;
          const hasJumpTarget = !!(targetArchID && sampleFile);

          let sampleHtml = "";
          if (hasJumpTarget) {
            sampleHtml = `
              <div style="cursor: pointer; padding: 6px 10px; border-radius: 6px; background: rgba(15, 23, 42, 0.5); border: 1px solid rgba(56, 189, 248, 0.25); transition: all 0.2s;"
                   onmouseover="this.style.background='rgba(56, 189, 248, 0.12)'; this.style.borderColor='rgba(56, 189, 248, 0.6)';"
                   onmouseout="this.style.background='rgba(15, 23, 42, 0.5)'; this.style.borderColor='rgba(56, 189, 248, 0.25)';"
                   onclick="app.openViewerAndJump(this.dataset.arch, this.dataset.path, parseInt(this.dataset.line, 10))"
                   data-arch="${this.escape(targetArchID)}"
                   data-path="${this.escape(sampleFile)}"
                   data-line="${sampleLine}"
                   title="点击在解包查看器中直达 ${this.escape(sampleFile)} 第 ${sampleLine} 行">
                <div style="display: flex; align-items: center; justify-content: space-between; margin-bottom: 4px;">
                  <span style="color: #38bdf8; font-size: 11px; font-weight: 600;">
                    📄 ${this.escape(sampleFile)} <span style="color: #fbbf24; font-weight: normal;">(第 ${sampleLine} 行)</span>
                  </span>
                  <span class="badge badge-primary" style="font-size: 10px; padding: 2px 6px; line-height: 1.2;">👁️ 定位直达</span>
                </div>
                <div style="color: var(--text-color, #e2e8f0); font-family: monospace; font-size: 11px; white-space: pre-wrap; word-break: break-all; line-height: 1.4;">
                  ${this.escape(t.sample)}
                </div>
              </div>
            `;
          } else {
            sampleHtml = `<div style="color: var(--text-dim); font-family: monospace; font-size: 11px; white-space: pre-wrap; word-break: break-all;">${this.escape(t.sample)}</div>`;
          }

          const patKey = (t.pattern || "").trim();
          const isMarked = existingNoisePatterns.has(patKey) || this.markedDiffNoisePatterns.has(patKey);
          const actionBtn = `
            <button type="button" 
                    class="btn btn-xs ${isMarked ? 'btn-secondary' : 'btn-outline-warning'}" 
                    style="padding: 3px 8px; font-size: 11px; white-space: nowrap; ${isMarked ? 'opacity: 0.65; cursor: not-allowed;' : ''}"
                    ${isMarked ? 'disabled' : ''}
                    onclick="app.quickAddDiffPatternToNoise(${idx}, 'new')"
                    title="${isMarked ? '该故障模式已在误报规则库中' : '一键将此独有异常模式标记为误报并加入误报库'}">
              ${isMarked ? '🛡️ 已在误报库' : '🚫 标记误报'}
            </button>
          `;

          return `
            <tr>
              <td><span class="badge badge-${lvl === 'error' || lvl === 'fatal' ? 'danger' : lvl === 'warn' ? 'warning' : 'muted'}">${t.level || 'INFO'}</span></td>
              <td><strong>${t.count}</strong> 次</td>
              <td><code style="color: #fbbf24; font-size: 11px; word-break: break-all;">${this.escape(t.pattern)}</code></td>
              <td>${sampleHtml}</td>
              <td style="text-align: center; vertical-align: middle;">${actionBtn}</td>
            </tr>
          `;
        }).join("");
      } else {
        tbody.innerHTML = `<tr><td colspan="5" style="text-align: center; color: var(--success); padding: 15px;">✔ 待测目标未见突发异质日志模式！</td></tr>`;
      }

      // 渲染配置与系统参数差分统计卡片与表格
      const configDiff = data.config_diff;
      const statDriftsEl = document.getElementById("diff-stat-config-drifts");
      if (statDriftsEl) statDriftsEl.innerText = (configDiff ? configDiff.total_drift_count : 0);
      const statCriticalEl = document.getElementById("diff-stat-config-critical");
      if (statCriticalEl) statCriticalEl.innerText = (configDiff ? configDiff.critical_count : 0);

      this.currentConfigDiffItems = (configDiff && configDiff.items) ? configDiff.items : [];
      this.renderConfigDiffTable(this.currentConfigDiffItems);

      // 渲染文件增减清单
      const addedList = document.getElementById("diff-added-files-list");
      const removedList = document.getElementById("diff-removed-files-list");
      document.getElementById("diff-added-files-count").innerText = data.added_files ? data.added_files.length : 0;
      document.getElementById("diff-removed-files-count").innerText = data.removed_files ? data.removed_files.length : 0;

      addedList.innerHTML = (data.added_files && data.added_files.length > 0)
        ? data.added_files.map(f => `<div>+ ${this.escape(f)}</div>`).join("")
        : '<div style="color: var(--text-dim);">无新增文件</div>';

      removedList.innerHTML = (data.removed_files && data.removed_files.length > 0)
        ? data.removed_files.map(f => `<div>- ${this.escape(f)}</div>`).join("")
        : '<div style="color: var(--text-dim);">无缺失文件</div>';

      resCard.scrollIntoView({ behavior: "smooth" });
    } catch (err) {
      alert("差分比对失败: " + err.message);
    } finally {
      if (activeBtn) {
        activeBtn.disabled = false;
        if (mode === "timerange") {
          activeBtn.innerText = "🚀 开始执行单文件时间段差分比对";
        } else if (mode === "intra") {
          activeBtn.innerText = "🚀 开始执行包内深度差分比对";
        } else {
          activeBtn.innerText = "🚀 开始执行跨包基准差分比对";
        }
      }
    }
  },

  async quickAddDiffPatternToNoise(idx, type) {
    const list = type === 'surging' ? (this.currentDiffData?.surging_templates || []) : (this.currentDiffData?.new_templates || []);
    const item = list[idx];
    if (!item) return;

    const pattern = (item.pattern || item.sample || "").trim();
    if (!pattern) return;

    const filePath = item.sample_file || this.currentDiffData?.file_path || "";
    const archID = item.archive_id || this.currentDiffData?.archive_id_b || "";
    const isTemplate = pattern.includes("<*>");
    const matchType = isTemplate ? "template" : "exact";

    const ok = await this.confirmModal({
      title: "标记故障模式为误报",
      message: `确定要将以下识别的故障模式标记为【非致命误报】并加入误报库吗？<br>
        <div style="margin-top: 8px; padding: 8px; background: rgba(0,0,0,0.3); border-radius: 4px; font-size: 11.5px; font-family: monospace; color: #38bdf8; word-break: break-all;">
          ${this.escape(pattern)}
        </div>
        <div style="margin-top: 6px; font-size: 11px; color: var(--text-dim); display: flex; justify-content: space-between; flex-wrap: wrap; gap: 4px;">
          <span>匹配类型: <strong>${matchType === 'template' ? '聚类模式通配 (template)' : '精确匹配 (exact)'}</strong></span>
          <span>${filePath ? `作用文件: <code>${this.escape(filePath)}</code>` : '作用范围: 全局日志'}</span>
        </div>`,
      description: "标记后，后续智能诊断、基准差分对比与 AI 分析将自动对此故障模式进行消噪免疫，绝不会将其误判为异常告警！",
      type: "warning",
      confirmText: "加入误报库",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const payload = {
        pattern: pattern,
        match_type: matchType,
        file_path_pattern: filePath,
        storage_type: "ALL",
        reason: `基准差分对比一键标记误报: ${pattern.length > 50 ? pattern.substring(0, 50) + '...' : pattern}`,
        enabled: true
      };
      const url = archID ? `/api/ai/noise?archive_id=${encodeURIComponent(archID)}` : "/api/ai/noise";
      const res = await this.api(url, "POST", payload);
      if (!res.ok) {
        const errText = await res.text();
        alert("标记误报失败: " + errText);
        return;
      }
      const data = await res.json();
      this.markedDiffNoisePatterns = this.markedDiffNoisePatterns || new Set();
      this.markedDiffNoisePatterns.add(pattern);

      // 更新按钮状态
      const btn = document.querySelector(`button[onclick="app.quickAddDiffPatternToNoise(${idx}, '${type}')"]`);
      if (btn) {
        if (data.pending) {
          btn.className = "btn btn-xs btn-secondary";
          btn.style.opacity = "0.75";
          btn.style.cursor = "not-allowed";
          btn.disabled = true;
          btn.innerText = "📋 提案待审核";
          btn.title = "已提交误报审核工单，待管理员审核通过后生效";
        } else {
          btn.className = "btn btn-xs btn-secondary";
          btn.style.opacity = "0.65";
          btn.style.cursor = "not-allowed";
          btn.disabled = true;
          btn.innerText = "🛡️ 已在误报库";
          btn.title = "该故障模式已在误报规则库中生效";
        }
      }

      if (typeof this.showToast === "function") {
        this.showToast(data.message || "误报规则已成功保存并生效！", data.pending ? "info" : "success");
      } else {
        alert("✔ " + (data.message || "误报规则已成功保存并生效！"));
      }
    } catch (e) {
      alert("网络异常: " + e.message);
    }
  },

  async batchAddDiffPatternsToNoise(type) {
    const list = type === 'surging' ? (this.currentDiffData?.surging_templates || []) : (this.currentDiffData?.new_templates || []);
    if (!list || list.length === 0) return;

    this.markedDiffNoisePatterns = this.markedDiffNoisePatterns || new Set();
    const unadded = list.filter(item => {
      const p = (item.pattern || item.sample || "").trim();
      return p && !this.markedDiffNoisePatterns.has(p);
    });

    if (unadded.length === 0) {
      if (typeof this.showToast === "function") {
        this.showToast("列表中所有模式均已在误报库中！", "info");
      } else {
        alert("列表中所有模式均已在误报库中！");
      }
      return;
    }

    const typeLabel = type === 'surging' ? '频次暴增模式' : '独有新增模式';
    const ok = await this.confirmModal({
      title: "一键全部标记误报",
      message: `确定要将当前未标记的 <strong>${unadded.length}</strong> 个【${typeLabel}】一键批量加入误报库吗？`,
      description: "批量入库后，消噪引擎将自动对这些模式进行免疫过滤，避免误打印干扰未来的差分对比与故障定位。",
      type: "warning",
      confirmText: `全部加入误报库 (${unadded.length})`,
      cancelText: "取消"
    });
    if (!ok) return;

    let successCount = 0;
    let pendingCount = 0;
    let failCount = 0;

    for (let i = 0; i < unadded.length; i++) {
      const item = unadded[i];
      const pattern = (item.pattern || item.sample || "").trim();
      const filePath = item.sample_file || this.currentDiffData?.file_path || "";
      const archID = item.archive_id || this.currentDiffData?.archive_id_b || "";
      const isTemplate = pattern.includes("<*>");
      const matchType = isTemplate ? "template" : "exact";

      try {
        const payload = {
          pattern: pattern,
          match_type: matchType,
          file_path_pattern: filePath,
          storage_type: "ALL",
          reason: `基准差分对比一键批量标记误报: ${pattern.length > 50 ? pattern.substring(0, 50) + '...' : pattern}`,
          enabled: true
        };
        const url = archID ? `/api/ai/noise?archive_id=${encodeURIComponent(archID)}` : "/api/ai/noise";
        const res = await this.api(url, "POST", payload);
        if (res.ok) {
          const ret = await res.json();
          this.markedDiffNoisePatterns.add(pattern);
          if (ret.pending) pendingCount++;
          else successCount++;
        } else {
          failCount++;
        }
      } catch (err) {
        failCount++;
      }
    }

    // 刷新按钮状态
    list.forEach((item, idx) => {
      const p = (item.pattern || item.sample || "").trim();
      if (this.markedDiffNoisePatterns.has(p)) {
        const btn = document.querySelector(`button[onclick="app.quickAddDiffPatternToNoise(${idx}, '${type}')"]`);
        if (btn) {
          btn.className = "btn btn-xs btn-secondary";
          btn.style.opacity = "0.65";
          btn.style.cursor = "not-allowed";
          btn.disabled = true;
          btn.innerText = pendingCount > 0 && successCount === 0 ? "📋 提案待审核" : "🛡️ 已在误报库";
        }
      }
    });

    const msg = `批量操作完成！成功生效: ${successCount} 条，提交审核: ${pendingCount} 条${failCount > 0 ? `，失败/已存在: ${failCount} 条` : ''}`;
    if (typeof this.showToast === "function") {
      this.showToast(msg, failCount === 0 ? "success" : "info");
    } else {
      alert("✔ " + msg);
    }
  },

  currentConfigDiffItems: [],

  renderConfigDiffTable(items) {
    const tbody = document.getElementById("diff-config-tbody");
    if (!tbody) return;
    if (!items || items.length === 0) {
      tbody.innerHTML = `<tr><td colspan="7" style="text-align: center; color: var(--success); padding: 18px;">✔ 未检出配置参数漂移或内核参数不一致。</td></tr>`;
      return;
    }

    tbody.innerHTML = items.map(item => {
      const isCritical = (item.risk_level === "CRITICAL");
      const isWarning = (item.risk_level === "WARNING");
      const riskBadge = isCritical
        ? `<span class="badge badge-danger" style="font-size: 10px; padding: 2px 6px;">🚨 CRITICAL</span>`
        : isWarning
        ? `<span class="badge badge-warning" style="font-size: 10px; padding: 2px 6px;">⚠️ WARNING</span>`
        : `<span class="badge badge-muted" style="font-size: 10px; padding: 2px 6px;">NORMAL</span>`;

      const statusBadge = item.status === "MODIFIED"
        ? `<span style="color: #fbbf24; font-weight: 600;">🔄 修改</span>`
        : item.status === "ADDED"
        ? `<span style="color: #34d399; font-weight: 600;">➕ 新增</span>`
        : `<span style="color: #f87171; font-weight: 600;">➖ 删除</span>`;

      let adviceHtml = `<span style="color: var(--text-dim);">-</span>`;
      if (item.advice || item.risk_reason) {
        adviceHtml = `
          <div style="font-size: 11px;">
            ${item.risk_reason ? `<div style="color: #f87171; font-weight: 600; margin-bottom: 2px;">${this.escape(item.risk_reason)}</div>` : ''}
            ${item.advice ? `<div style="color: var(--text-color, #e2e8f0);">${this.escape(item.advice)}</div>` : ''}
          </div>
        `;
      }

      return `
        <tr style="${isCritical ? 'background: rgba(239, 68, 68, 0.05);' : ''}">
          <td>${riskBadge}</td>
          <td>${statusBadge}</td>
          <td><strong style="color: #38bdf8; font-family: monospace;">${this.escape(item.key)}</strong></td>
          <td><code style="font-size: 11px; color: var(--text-dim);">${this.escape(item.source_file || "-")}</code></td>
          <td style="font-family: monospace; color: var(--text-dim); font-size: 11px;">${this.escape(item.base_value)}</td>
          <td style="font-family: monospace; font-size: 11px; ${isCritical ? 'color: #f87171; font-weight: 600;' : 'color: #fbbf24;'}">${this.escape(item.target_value)}</td>
          <td>${adviceHtml}</td>
        </tr>
      `;
    }).join("");
  },

  filterConfigDiffTable() {
    const searchVal = (document.getElementById("diff-config-search")?.value || "").toLowerCase().trim();
    const riskVal = document.getElementById("diff-config-filter-risk")?.value || "all";

    const filtered = (this.currentConfigDiffItems || []).filter(item => {
      if (riskVal !== "all") {
        if (riskVal === "CRITICAL" && item.risk_level !== "CRITICAL") return false;
        if (riskVal === "WARNING" && item.risk_level !== "WARNING") return false;
        if (riskVal === "MODIFIED" && item.status !== "MODIFIED") return false;
        if (riskVal === "ADDED" && item.status !== "ADDED") return false;
        if (riskVal === "DELETED" && item.status !== "DELETED") return false;
      }
      if (searchVal) {
        const k = (item.key || "").toLowerCase();
        const f = (item.source_file || "").toLowerCase();
        const a = (item.advice || "").toLowerCase();
        if (!k.includes(searchVal) && !f.includes(searchVal) && !a.includes(searchVal)) {
          return false;
        }
      }
      return true;
    });

    this.renderConfigDiffTable(filtered);
  },

  // ================= 自研分布式系统规则与调试台 (Playground) =================

  async openConfigProfileModal() {
    this.openModal("modal-config-profile");
    this.switchConfigProfileTab("list");
    await this.loadConfigProfiles();
  },

  switchConfigProfileTab(tab) {
    const listPanel = document.getElementById("panel-profile-list");
    const formPanel = document.getElementById("panel-profile-form");
    const pgPanel = document.getElementById("panel-profile-playground");
    const btnList = document.getElementById("btn-tab-profile-list");
    const btnPg = document.getElementById("btn-tab-profile-playground");

    if (btnList) btnList.className = (tab === 'list' ? 'btn btn-sm btn-primary' : 'btn btn-sm btn-secondary');
    if (btnPg) btnPg.className = (tab === 'playground' ? 'btn btn-sm btn-primary' : 'btn btn-sm btn-secondary');

    if (listPanel) listPanel.style.display = (tab === 'list' ? 'block' : 'none');
    if (formPanel) formPanel.style.display = (tab === 'form' ? 'block' : 'none');
    if (pgPanel) pgPanel.style.display = (tab === 'playground' ? 'block' : 'none');
  },

  async loadConfigProfiles() {
    const tbody = document.getElementById("config-profile-list-tbody");
    if (!tbody) return;
    try {
      const resp = await fetch("/api/diff/config-profiles", { credentials: "same-origin" });
      if (!resp.ok) throw new Error("加载规则失败");
      const profiles = await resp.json();
      if (!profiles || profiles.length === 0) {
        tbody.innerHTML = `<tr><td colspan="5" style="text-align: center; color: var(--text-dim); padding: 15px;">暂无自定义系统规则，当前由零配置引擎智能嗅探各系统配置。</td></tr>`;
        return;
      }
      tbody.innerHTML = profiles.map(p => {
        const targetSummary = (p.targets || []).map(t => `${t.target_name} (${t.primitive})`).join(", ") || "未指定";
        const riskSummary = (p.risk_rules || []).map(r => `${r.key_prefix} ${r.operator} ${r.threshold}`).join("; ") || "无";
        return `
          <tr>
            <td><strong>${this.escape(p.name)}</strong></td>
            <td><code style="font-size: 11px;">${this.escape(targetSummary)}</code></td>
            <td><span style="font-size: 11px; color: #fbbf24;">${this.escape(riskSummary)}</span></td>
            <td>${p.enabled ? '<span class="badge badge-success">已启用</span>' : '<span class="badge badge-muted">已禁用</span>'}</td>
            <td>
              <button type="button" class="btn btn-secondary btn-xs" onclick="app.editConfigProfile('${this.escape(p.id)}')">编辑</button>
              <button data-config-permission="diff:manage" type="button" class="btn btn-danger btn-xs" onclick="app.deleteConfigProfile('${this.escape(p.id)}')">删除</button>
            </td>
          </tr>
        `;
      }).join("");
    } catch (err) {
      tbody.innerHTML = `<tr><td colspan="5" style="color: var(--danger); text-align: center;">加载失败: ${this.escape(err.message)}</td></tr>`;
    }
  },

  openNewConfigProfileForm() {
    document.getElementById("profile-edit-id").value = "";
    document.getElementById("profile-edit-name").value = "";
    document.getElementById("profile-edit-desc").value = "";
    document.getElementById("profile-edit-targets").value = JSON.stringify([
      {
        "target_name": "核心配置",
        "file_path_pattern": "**/my_storage*.conf",
        "primitive": "generic_kv",
        "options": { "delimiter": "=" }
      }
    ], null, 2);
    document.getElementById("profile-edit-risks").value = JSON.stringify([
      {
        "key_prefix": "storage.sync_mode",
        "operator": "==",
        "threshold": "false",
        "risk_level": "CRITICAL",
        "description": "物理刷盘被关闭",
        "advice": "有丢数据风险，请立即复原配置！"
      }
    ], null, 2);
    document.getElementById("profile-edit-noise").value = "*.ip, *.uuid, *.node_id, hostname";
    this.switchConfigProfileTab("form");
  },

  async editConfigProfile(id) {
    try {
      const resp = await fetch(`/api/diff/config-profiles/${id}`, { credentials: "same-origin" });
      if (!resp.ok) throw new Error("获取规则失败");
      const p = await resp.json();
      document.getElementById("profile-edit-id").value = p.id;
      document.getElementById("profile-edit-name").value = p.name;
      document.getElementById("profile-edit-desc").value = p.description || "";
      document.getElementById("profile-edit-targets").value = JSON.stringify(p.targets || [], null, 2);
      document.getElementById("profile-edit-risks").value = JSON.stringify(p.risk_rules || [], null, 2);
      document.getElementById("profile-edit-noise").value = (p.noise_keys || []).join(", ");
      this.switchConfigProfileTab("form");
    } catch (err) {
      alert("加载失败: " + err.message);
    }
  },

  async saveConfigProfile() {
    const id = document.getElementById("profile-edit-id").value;
    const name = document.getElementById("profile-edit-name").value.trim();
    const desc = document.getElementById("profile-edit-desc").value.trim();
    let targets = [];
    let risks = [];
    try {
      targets = JSON.parse(document.getElementById("profile-edit-targets").value || "[]");
    } catch (e) {
      alert("目标提取原语 JSON 格式有误: " + e.message);
      return;
    }
    try {
      risks = JSON.parse(document.getElementById("profile-edit-risks").value || "[]");
    } catch (e) {
      alert("高危判定规则 JSON 格式有误: " + e.message);
      return;
    }
    const noise = (document.getElementById("profile-edit-noise").value || "")
      .split(",").map(s => s.trim()).filter(Boolean);

    const payload = {
      id: id || undefined,
      name,
      description: desc,
      targets,
      risk_rules: risks,
      noise_keys: noise,
      enabled: true
    };

    try {
      const url = id ? `/api/diff/config-profiles/${id}` : "/api/diff/config-profiles";
      const method = id ? "PUT" : "POST";
      const resp = await fetch(url, {
        method,
        headers: { "Content-Type": "application/json" },
        credentials: "same-origin",
        body: JSON.stringify(payload)
      });
      if (!resp.ok) {
        const text = await resp.text();
        throw new Error(text || "保存失败");
      }
      alert("规则模板保存成功！");
      this.switchConfigProfileTab("list");
      await this.loadConfigProfiles();
    } catch (err) {
      alert("保存失败: " + err.message);
    }
  },

  async deleteConfigProfile(id) {
    const ok = await this.confirmModal({
      title: "删除配置差分规则",
      message: "确定要删除该系统配置差分规则吗？",
      description: "删除后分布式系统配置差分对比时将不再依此规则进行参数核对与异常预警。",
      type: "warning",
      confirmText: "确定删除",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const resp = await fetch(`/api/diff/config-profiles/${id}`, {
        method: "DELETE",
        credentials: "same-origin"
      });
      if (!resp.ok) throw new Error("删除失败");
      this.toastSuccess("配置差分规则已成功删除！");
      await this.loadConfigProfiles();
    } catch (err) {
      alert("删除失败: " + err.message);
    }
  },

  updatePlaygroundOptions() {
    const prim = document.getElementById("pg-primitive").value;
    const delWrap = document.getElementById("pg-option-delimiter-wrap");
    const regWrap = document.getElementById("pg-option-regex-wrap");
    const banWrap = document.getElementById("pg-option-banner-wrap");

    if (delWrap) delWrap.style.display = (prim === "generic_kv" ? "block" : "none");
    if (regWrap) regWrap.style.display = (prim === "regex_named_capture" ? "block" : "none");
    if (banWrap) banWrap.style.display = (prim === "log_startup_banner" ? "block" : "none");
  },

  fillPlaygroundSample() {
    const prim = document.getElementById("pg-primitive").value;
    const ta = document.getElementById("pg-sample-input");
    if (prim === "hierarchical_flatten") {
      ta.value = JSON.stringify({
        "cluster": {
          "storage": { "pool_size": 3, "wal_sync": true },
          "network": { "heartbeat_ms": 1000 }
        }
      }, null, 2);
    } else if (prim === "log_startup_banner") {
      ta.value = `2026-09-27 10:00:00 [BOOT] StorageEngine booting...\n2026-09-27 10:00:01 [INIT] Engine started with config:\ncache_mb = 8192\nmax_threads = 64\nreplica_count = 3\n2026-09-27 10:00:02 [INFO] Boot finished.`;
      const bannerEl = document.getElementById("pg-banner-start");
      if (bannerEl) bannerEl.value = "started with config:";
    } else if (prim === "xml_property") {
      ta.value = `<?xml version="1.0"?>\n<configuration>\n  <property>\n    <name>dfs.replication</name>\n    <value>3</value>\n  </property>\n</configuration>`;
    } else {
      ta.value = `# 自研引擎核心配置\n[storage]\nengine_mode = distributed\nwal_sync = false\nheartbeat_timeout = 20s\nnode_ip = 10.0.0.12`;
    }
  },

  async runPlaygroundTest() {
    const sample = document.getElementById("pg-sample-input").value;
    const prim = document.getElementById("pg-primitive").value;
    const container = document.getElementById("pg-result-container");
    const countEl = document.getElementById("pg-result-count");

    if (!sample.trim()) {
      alert("请先输入样本内容！");
      return;
    }

    const options = {};
    if (prim === "generic_kv") {
      options["delimiter"] = document.getElementById("pg-delimiter")?.value || "=";
    } else if (prim === "regex_named_capture") {
      options["pattern"] = document.getElementById("pg-regex")?.value || "";
    } else if (prim === "log_startup_banner") {
      options["banner_start"] = document.getElementById("pg-banner-start")?.value || "";
    }

    container.innerHTML = `<div style="text-align: center; color: var(--text-dim); margin-top: 100px;">⚡ 正在解析...</div>`;

    try {
      const resp = await fetch("/api/diff/config-profiles/test", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        credentials: "same-origin",
        body: JSON.stringify({
          sample_content: sample,
          primitive: prim,
          options,
          noise_keys: ["*.ip", "*.uuid", "hostname"]
        })
      });
      if (!resp.ok) {
        const text = await resp.text();
        throw new Error(text || "解析失败");
      }
      const data = await resp.json();
      if (countEl) countEl.innerText = data.total_keys || 0;

      if (!data.items || data.items.length === 0) {
        container.innerHTML = `<div style="text-align: center; color: var(--warning); margin-top: 100px;">⚠️ 未提取到任何有效配置参数，请检查原语或分隔符设置。</div>`;
        return;
      }

      container.innerHTML = `
        <table class="table" style="font-size: 11px; margin-bottom: 0;">
          <thead>
            <tr><th>参数项名称 (Key)</th><th>抽取值 (Value)</th></tr>
          </thead>
          <tbody>
            ${data.items.map(it => `
              <tr>
                <td><strong style="color: #38bdf8;">${this.escape(it.key)}</strong></td>
                <td><code style="color: #fbbf24;">${this.escape(it.value)}</code></td>
              </tr>
            `).join("")}
          </tbody>
        </table>
      `;
    } catch (err) {
      container.innerHTML = `<div style="color: var(--danger); text-align: center; margin-top: 100px;">解析出错: ${this.escape(err.message)}</div>`;
    }
  }

  });

  // 全局点击监听：点击搜索输入外部时自动收起所有差分搜索浮层
  if (!window._diffSearchDropdownListenerBound) {
    window._diffSearchDropdownListenerBound = true;
    document.addEventListener("click", e => {
      if (!e.target.closest("#diff-sub-search-a") && !e.target.closest("#diff-sub-search-results-a")) {
        const el = document.getElementById("diff-sub-search-results-a");
        if (el) el.style.display = "none";
      }
      if (!e.target.closest("#diff-sub-search-b") && !e.target.closest("#diff-sub-search-results-b")) {
        const el = document.getElementById("diff-sub-search-results-b");
        if (el) el.style.display = "none";
      }
      if (!e.target.closest("#diff-timerange-file-search") && !e.target.closest("#diff-timerange-file-search-results")) {
        const el = document.getElementById("diff-timerange-file-search-results");
        if (el) el.style.display = "none";
      }
    });
  }
})();
