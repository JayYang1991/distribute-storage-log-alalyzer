// 分布式系统日志分析系统 - 实时告警、仪表盘、安装包升级与 AI RCA 知识库模块

(function() {
  const app = window.app || {};
  Object.assign(app, {
  // ================= 仪表盘统计 =================

  updateDashboardStats() {
    document.getElementById("stat-nodes").innerText = this.nodes.length || 1;
    document.getElementById("stat-archives").innerText = this.archives.length || 0;

    let totalBytes = 0;
    this.archives.forEach(a => totalBytes += a.size || 0);
    document.getElementById("stat-storage").innerText = this.formatBytes(totalBytes);

    let eventsTotal = 0;
    this.archives.forEach(a => {
      // 估算
      if (a.status === "ready") eventsTotal += 1;
    });
    document.getElementById("stat-events").innerText = eventsTotal;
  },

  // ================= 告警系统管理 =================

  alarmFilter: "active",

  async fetchAlarmSummary() {
    try {
      const res = await this.api("/api/alarms/summary");
      if (!res.ok) return;
      const sum = await res.json();

      const topText = document.getElementById("alarm-top-text");
      const topInd = document.getElementById("alarm-top-indicator");
      const navBadge = document.getElementById("nav-alarm-badge");
      const dashActive = document.getElementById("stat-active-alarms");

      const actStat = document.getElementById("alarm-stat-active");
      const critStat = document.getElementById("alarm-stat-critical");
      const warnStat = document.getElementById("alarm-stat-warning");

      if (actStat) actStat.innerText = sum.total_active || 0;
      if (critStat) critStat.innerText = sum.critical_count || 0;
      if (warnStat) warnStat.innerText = sum.warning_count || 0;

      if (dashActive) {
        dashActive.innerText = sum.total_active || 0;
        dashActive.style.color = sum.total_active > 0 ? "#ef4444" : "var(--text-primary)";
      }

      if (sum.total_active > 0) {
        if (topText) topText.innerHTML = `<strong style="color:#ef4444;">告警: ${sum.total_active} 待处理</strong>`;
        if (topInd) {
          topInd.style.borderColor = "rgba(239, 68, 68, 0.7)";
          topInd.style.background = "rgba(239, 68, 68, 0.15)";
        }
        if (navBadge) {
          navBadge.innerText = sum.total_active;
          navBadge.style.display = "inline-block";
        }
      } else {
        if (topText) topText.innerHTML = `告警: <span style="color:#10b981;">正常 (0)</span>`;
        if (topInd) {
          topInd.style.borderColor = "var(--border-color)";
          topInd.style.background = "rgba(30,41,59,0.6)";
        }
        if (navBadge) {
          navBadge.style.display = "none";
        }
      }
    } catch (e) {
      console.warn("获取告警指标失败", e);
    }
  },

  setAlarmFilter(filter) {
    this.alarmFilter = filter;
    ["active", "all", "resolved"].forEach(f => {
      const btn = document.getElementById(`btn-alarm-filter-${f}`);
      if (btn) {
        if (f === filter) btn.classList.add("active");
        else btn.classList.remove("active");
      }
    });
    this.fetchAlarms();
  },

  async fetchAlarms() {
    const tbody = document.querySelector("#table-alarms tbody");
    if (!tbody) return;
    try {
      const res = await this.api(`/api/alarms?status=${this.alarmFilter}`);
      if (!res.ok) return;
      const list = await res.json();

      if (!list || list.length === 0) {
        tbody.innerHTML = `<tr><td colspan="8" style="text-align: center; color: var(--text-muted); padding: 24px;">🎉 当前暂无匹配的系统告警记录</td></tr>`;
        return;
      }

      tbody.innerHTML = list.map(a => {
        let sevBadge = "badge-info";
        let sevLabel = a.severity || "INFO";
        if (a.severity === "CRITICAL") {
          sevBadge = "badge-danger";
        } else if (a.severity === "WARNING") {
          sevBadge = "badge-warning";
        }

        let statusBadge = "badge-danger";
        let statusLabel = "活跃中 (未恢复)";
        if (a.status === "acknowledged") {
          statusBadge = "badge-warning";
          statusLabel = "已确认 (处理中)";
        } else if (a.status === "resolved") {
          statusBadge = "badge-success";
          statusLabel = "已恢复 / 已解除";
        }

        const countBadge = (a.count && a.count > 1) 
          ? `<span class="badge badge-warning" title="已自动去重聚合频次">${a.count}次</span>` 
          : `<span class="badge badge-info">1次</span>`;

        const firstTime = a.first_occur_at ? new Date(a.first_occur_at).toLocaleString() : "-";
        const lastTime = a.last_occur_at ? new Date(a.last_occur_at).toLocaleString() : "-";

        let actionBtns = ``;
        if (a.status !== "resolved") {
          if (a.status !== "acknowledged") {
            actionBtns += `<button class="btn btn-secondary btn-sm" onclick="app.acknowledgeAlarm('${a.id}')" title="知晓并确认该告警">确认</button> `;
          }
          actionBtns += `<button class="btn btn-primary btn-sm" onclick="app.manualResolveAlarm('${a.id}')" title="手动解除此告警">解除</button> `;
        }
        actionBtns += `<button class="btn btn-danger btn-sm" onclick="app.deleteAlarm('${a.id}')" title="删除记录">🗑️</button>`;

        return `
          <tr>
            <td><span class="badge ${sevBadge}">${sevLabel}</span></td>
            <td><code style="font-size: 12px;">${this.escape(a.alarm_type)}</code></td>
            <td>
              <strong>${this.escape(a.node_name || a.node_id)}</strong>
              <div style="font-size: 11px; color: var(--text-muted);">${this.escape(a.node_ip || '')}</div>
            </td>
            <td>
              <div style="font-weight: 600; color: var(--text-primary); margin-bottom: 2px;">${this.escape(a.title)}</div>
              <div style="font-size: 12px; color: var(--text-secondary); line-height: 1.4;">${this.escape(a.message)}</div>
            </td>
            <td>${countBadge}</td>
            <td style="font-size: 11px; color: var(--text-muted);">
              <div>初次: ${firstTime}</div>
              <div>最新: ${lastTime}</div>
            </td>
            <td><span class="badge ${statusBadge}">${statusLabel}</span></td>
            <td><div style="display: flex; gap: 4px;">${actionBtns}</div></td>
          </tr>
        `;
      }).join("");
    } catch (e) {
      console.warn("加载告警列表失败", e);
    }
  },

  async acknowledgeAlarm(id) {
    try {
      const res = await this.api(`/api/alarms/${id}/ack`, "POST");
      if (!res.ok) throw new Error(await res.text());
      await this.fetchAlarms();
      await this.fetchAlarmSummary();
    } catch (e) {
      alert("确认告警失败: " + e.message);
    }
  },

  async manualResolveAlarm(id) {
    const ok = await this.confirmModal({
      title: "标记解除告警",
      message: "确定要手动将该告警标记为已解除恢复吗？",
      type: "info",
      confirmText: "标记恢复",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/alarms/${id}/resolve`, "POST");
      if (!res.ok) throw new Error(await res.text());
      this.toastSuccess("告警已标记为已恢复！");
      await this.fetchAlarms();
      await this.fetchAlarmSummary();
    } catch (e) {
      alert("解除告警失败: " + e.message);
    }
  },

  async deleteAlarm(id) {
    const ok = await this.confirmModal({
      title: "删除告警记录",
      message: "确定删除该条告警记录吗？",
      type: "danger",
      confirmText: "确定删除",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/alarms/${id}`, "DELETE");
      if (!res.ok) throw new Error(await res.text());
      this.toastSuccess("告警记录已删除！");
      await this.fetchAlarms();
      await this.fetchAlarmSummary();
    } catch (e) {
      alert("删除告警失败: " + e.message);
    }
  },

  async clearResolvedAlarms() {
    const ok = await this.confirmModal({
      title: "清空已恢复告警",
      message: "确定要清空所有状态为【已恢复】的历史告警记录吗？",
      description: "清空后这些已解除恢复的历史告警日志将从列表中移除。",
      type: "warning",
      confirmText: "清空记录",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/alarms/clear-resolved`, "POST");
      if (!res.ok) throw new Error(await res.text());
      const data = await res.json();
      this.toastSuccess("✅ " + data.message);
      await this.fetchAlarms();
      await this.fetchAlarmSummary();
    } catch (e) {
      alert("清理已恢复告警失败: " + e.message);
    }
  },

  // ================= 导入新安装包一键平滑升级 =================

  openUpgradeModal() {
    const fileInput = document.getElementById("upgrade-file-input");
    if (fileInput) fileInput.value = "";
    const progressBox = document.getElementById("upgrade-progress-box");
    if (progressBox) progressBox.style.display = "none";
    const statusText = document.getElementById("upgrade-status-text");
    if (statusText) {
      statusText.innerText = "准备就绪";
      statusText.style.color = "#38bdf8";
    }
    const progressBar = document.getElementById("upgrade-progress-bar");
    if (progressBar) progressBar.style.width = "0%";
    const percentageText = document.getElementById("upgrade-percentage-text");
    if (percentageText) percentageText.innerText = "0%";
    const detailInfo = document.getElementById("upgrade-detail-info");
    if (detailInfo) {
      detailInfo.innerText = "";
      detailInfo.style.color = "var(--text-dim)";
    }
    const submitBtn = document.getElementById("btn-upgrade-submit");
    if (submitBtn) {
      submitBtn.disabled = false;
      submitBtn.innerText = "🚀 开始上传并自动升级";
    }
    const cancelBtn = document.getElementById("btn-upgrade-cancel");
    if (cancelBtn) cancelBtn.disabled = false;

    if (typeof this.loadUpgradeLogs === "function") {
      this.loadUpgradeLogs();
    }

    this.openModal("modal-upgrade");
  },

  async submitUpgradePackage(event) {
    if (event) event.preventDefault();
    const fileInput = document.getElementById("upgrade-file-input");
    if (!fileInput || !fileInput.files || fileInput.files.length === 0) {
      alert("请先选择升级安装包或独立二进制程序");
      return;
    }

    const file = fileInput.files[0];
    const ok = await this.confirmModal({
      title: "系统平滑升级确认",
      message: `确认要将系统升级为安装包【<strong style="color: #38bdf8;">${this.escape(file.name)}</strong>】吗？`,
      description: "⚠️ 说明：升级流程将自动备份旧版本程序，解包校验后执行平滑热重启与集群节点协同更新。",
      type: "warning",
      confirmText: "确认开始升级",
      cancelText: "取消"
    });
    if (!ok) return;

    const progressBox = document.getElementById("upgrade-progress-box");
    const statusText = document.getElementById("upgrade-status-text");
    const progressBar = document.getElementById("upgrade-progress-bar");
    const percentageText = document.getElementById("upgrade-percentage-text");
    const detailInfo = document.getElementById("upgrade-detail-info");
    const submitBtn = document.getElementById("btn-upgrade-submit");
    const cancelBtn = document.getElementById("btn-upgrade-cancel");

    if (progressBox) progressBox.style.display = "block";
    if (submitBtn) {
      submitBtn.disabled = true;
      submitBtn.innerText = "⏳ 正在传输升级包...";
    }
    if (cancelBtn) cancelBtn.disabled = true;

    const formData = new FormData();
    formData.append("package", file);

    const xhr = new XMLHttpRequest();
    xhr.open("POST", "/api/system/upgrade", true);
    if (this.token) {
      xhr.setRequestHeader("Authorization", `Bearer ${this.token}`);
    }

    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) {
        const percent = Math.min(99, Math.round((e.loaded / e.total) * 100));
        if (progressBar) progressBar.style.width = `${percent}%`;
        if (percentageText) percentageText.innerText = `${percent}%`;
        if (statusText) statusText.innerText = `正在上传安装包 (${(e.loaded / 1024 / 1024).toFixed(1)}MB / ${(e.total / 1024 / 1024).toFixed(1)}MB)...`;
      }
    };

    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) {
        let resp = {};
        try {
          resp = JSON.parse(xhr.responseText);
        } catch (_) {}

        if (progressBar) progressBar.style.width = "100%";
        if (percentageText) percentageText.innerText = "100%";
        if (statusText) {
          statusText.innerText = "⚡ 安装包架构预检通过，全集群平滑重启中...";
          statusText.style.color = "#fbbf24";
        }
        if (detailInfo) {
          let detailHtml = `<div style="font-weight: 600; color: #34d399; margin-bottom: 4px;">✔ 阶段一: Manager 管理节点已完成新版本备份与原子替换</div>`;
          if (Array.isArray(resp.worker_upgrades) && resp.worker_upgrades.length > 0) {
            detailHtml += `<div style="font-weight: 600; color: #38bdf8; margin: 6px 0 2px 0;">⚡ 阶段二: Worker 计算节点协同升级报告 (${resp.worker_upgrades.length} 个节点):</div>`;
            resp.worker_upgrades.forEach(w => {
              const icon = w.status === 'success' ? '✔' : '❌';
              const color = w.status === 'success' ? '#34d399' : '#f87171';
              detailHtml += `<div style="margin-left: 10px; color: ${color}; line-height: 1.5;">${icon} [${this.escape(w.node_name || w.ip)} (${this.escape(w.ip)}:${w.port})]: ${this.escape(w.message)}</div>`;
            });
          } else {
            detailHtml += `<div style="color: var(--text-dim); margin-left: 10px;">• 未检测到远端独立 Worker 节点（同机混部已同步就绪）</div>`;
          }
          detailHtml += `<div style="margin-top: 8px; color: #fbbf24; font-size: 11px;">⏳ 正在轮询健康检查探针，等待服务恢复上线...</div>`;
          detailInfo.innerHTML = detailHtml;
        }

        // 进入存活探针轮询
        this.pollHealthAfterUpgrade();
      } else {
        let errMsg = xhr.responseText || "升级失败";
        try {
          const errObj = JSON.parse(xhr.responseText);
          if (errObj.message) errMsg = errObj.message;
        } catch (_) {}

        if (statusText) {
          statusText.innerText = "❌ 升级失败";
          statusText.style.color = "#f87171";
        }
        if (detailInfo) {
          detailInfo.innerText = errMsg;
          detailInfo.style.color = "#f87171";
        }
        if (submitBtn) {
          submitBtn.disabled = false;
          submitBtn.innerText = "重试升级";
        }
        if (cancelBtn) cancelBtn.disabled = false;
        alert("系统升级失败: " + errMsg);
      }
    };

    xhr.onerror = () => {
      if (statusText) {
        statusText.innerText = "🔄 正在探测服务重启状态...";
        statusText.style.color = "#fbbf24";
      }
      this.pollHealthAfterUpgrade();
    };

    xhr.send(formData);
  },

  pollHealthAfterUpgrade() {
    const statusText = document.getElementById("upgrade-status-text");
    const detailInfo = document.getElementById("upgrade-detail-info");
    const progressBar = document.getElementById("upgrade-progress-bar");
    const percentageText = document.getElementById("upgrade-percentage-text");

    let attempts = 0;
    const maxAttempts = 35; // 最多探测 35 次，每次 1.2 秒 (~42秒)

    const checkInterval = setInterval(async () => {
      attempts++;
      if (statusText) {
        statusText.innerText = `🔄 等待服务自愈恢复中 (尝试 ${attempts}/${maxAttempts})...`;
      }

      try {
        const res = await fetch("/healthz?t=" + Date.now(), { cache: "no-store" });
        if (res.ok) {
          clearInterval(checkInterval);
          if (statusText) {
            statusText.innerText = "🎉 系统升级成功，新版本已上线！";
            statusText.style.color = "#34d399";
          }
          if (progressBar) {
            progressBar.style.background = "#34d399";
            progressBar.style.width = "100%";
          }
          if (percentageText) percentageText.innerText = "完成";
          if (detailInfo) {
            detailInfo.innerText = "管理服务已成功重启并恢复健康运行，页面即将自动刷新...";
            detailInfo.style.color = "#34d399";
          }

          setTimeout(() => {
            window.location.reload();
          }, 1500);
          return;
        }
      } catch (_) {
        // 服务尚在重启中，继续轮询
      }

      if (attempts >= maxAttempts) {
        clearInterval(checkInterval);
        if (statusText) {
          statusText.innerText = "⚠️ 自动重连超时";
          statusText.style.color = "#fbbf24";
        }
        if (detailInfo) {
          detailInfo.innerText = "服务可能启动较慢或需要手动检查日志 (systemctl status dist-log-manager)。请稍后手动刷新网页。";
        }
        const cancelBtn = document.getElementById("btn-upgrade-cancel");
        if (cancelBtn) cancelBtn.disabled = false;
      }
    }, 1200);
  },

  // AI 推演中断控制器
  mainAIAbortCtrl: null,
  singleFileAIAbortCtrl: null,
  workflowAIAbortCtrl: null,
  copilotAbortCtrl: null,
  singleFileChatAbortCtrl: null,

  stopAIDiagnosisStream() {
    if (this.mainAIAbortCtrl) {
      this.mainAIAbortCtrl.abort();
      this.mainAIAbortCtrl = null;
    }
    const stopBtn = document.getElementById("btn-stop-ai");
    if (stopBtn) stopBtn.style.display = "none";
    const triggerBtn = document.getElementById("btn-trigger-ai");
    if (triggerBtn) {
      triggerBtn.disabled = false;
      triggerBtn.innerHTML = "🔄 重新发起 AI 深度推演";
    }
  },

  async startAIDiagnosisStream(archiveID) {
    const contentEl = document.getElementById("diag-ai-content");
    const triggerBtn = document.getElementById("btn-trigger-ai");
    const stopBtn = document.getElementById("btn-stop-ai");
    if (!contentEl) return;

    if (this.mainAIAbortCtrl) {
      this.mainAIAbortCtrl.abort();
    }
    this.mainAIAbortCtrl = new AbortController();

    if (triggerBtn) {
      triggerBtn.disabled = true;
      triggerBtn.innerHTML = "⏳ AI 正在深度推演中...";
    }
    if (stopBtn) {
      stopBtn.style.display = "inline-flex";
    }

    contentEl.innerHTML = `<div class="ai-streaming-cursor" style="color: #38bdf8; font-family: monospace;">正在启动企业级消噪免疫引擎并装配专有时序状态机...</div>`;

    let buffer = "";
    try {
      const token = localStorage.getItem("token") || "";
      const response = await fetch(`/api/reports/ai-stream/?archive_id=${encodeURIComponent(archiveID)}&token=${encodeURIComponent(token)}`, {
        signal: this.mainAIAbortCtrl.signal
      });
      if (!response.ok) {
        throw new Error(await response.text());
      }

      const reader = response.body.getReader();
      const decoder = new TextDecoder("utf-8");
      let partialLine = "";

      while (true) {
        const { done, value } = await reader.read();
        if (done) break;

        const text = decoder.decode(value, { stream: true });
        const lines = (partialLine + text).split("\n");
        partialLine = lines.pop();

        for (const line of lines) {
          const trimmed = line.trim();
          if (!trimmed || !trimmed.startsWith("data: ")) continue;
          const dataStr = trimmed.substring(6).trim();
          if (dataStr === "[DONE]") break;

          try {
            const ev = JSON.parse(dataStr);
            if (ev.type === "chunk" && ev.chunk) {
              buffer += ev.chunk;
              contentEl.innerHTML = this.formatMarkdown(buffer) + `<span class="ai-streaming-cursor"></span>`;
              contentEl.scrollTop = contentEl.scrollHeight;
            } else if (ev.type === "error") {
              buffer += `\n> ❌ **分析错误**: ${this.escape(ev.error)}\n`;
              contentEl.innerHTML = this.formatMarkdown(buffer);
            } else if (ev.type === "done") {
              contentEl.innerHTML = this.formatMarkdown(buffer);
            }
          } catch (e) {
            // 非 JSON 数据
          }
        }
      }

      contentEl.innerHTML = this.formatMarkdown(buffer);
      if (triggerBtn) {
        triggerBtn.disabled = false;
        triggerBtn.innerHTML = "🔄 重新发起 AI 深度推演";
      }
    } catch (err) {
      if (err.name === "AbortError") {
        if (buffer && buffer.trim()) {
          buffer += `\n\n> ⚠️ **用户已手动中断 AI 推演** (已保留中断前输出内容)`;
          contentEl.innerHTML = this.formatMarkdown(buffer);
        } else {
          contentEl.innerHTML = `<div style="color: #f59e0b; padding: 12px; background: rgba(245,158,11,0.1); border: 1px solid rgba(245,158,11,0.3); border-radius: 4px;">⚠️ 用户已手动中断 AI 推演</div>`;
        }
      } else if (buffer && buffer.trim()) {
        buffer += `\n\n> ⚠️ **流式传输意外中断**: ${this.escape(err.message)} (已为您保留已生成的推演内容，您可以点击下方按钮重试)`;
        contentEl.innerHTML = this.formatMarkdown(buffer);
      } else {
        contentEl.innerHTML = `<div style="color: #ef4444; padding: 12px; background: rgba(239,68,68,0.1); border-radius: 4px;">❌ AI 流式分析异常: ${this.escape(err.message)}</div>`;
      }
      if (triggerBtn) {
        triggerBtn.disabled = false;
        triggerBtn.innerHTML = "✨ 重试 AI 根因推演";
      }
    } finally {
      this.mainAIAbortCtrl = null;
      if (stopBtn) stopBtn.style.display = "none";
    }
  },

  async markLogAsNoise(content, ruleName) {
    const preview = content.length > 80 ? content.substring(0, 80) + "..." : content;
    const ok = await this.confirmModal({
      title: "标记误报白名单",
      message: `确定要将以下日志特征标记为【非致命误报】并加入白名单吗？<br><code style="color: #38bdf8; display: block; margin-top: 6px; padding: 6px; background: rgba(0,0,0,0.3); border-radius: 4px; font-size: 11px;">${this.escape(preview)}</code>`,
      description: "标记后，后续 AI 大模型分析将自动对此类日志进行消噪免疫，绝不会将其误判为故障根因！",
      type: "info",
      confirmText: "加入白名单",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api("/api/ai/noise", "POST", {
        pattern: content,
        reason: `由工程师针对规则【${ruleName || '未知'}】手动标记为误报`,
        storage_type: "ALL"
      });
      if (!res.ok) {
        alert("标记失败: " + (await res.text()));
        return;
      }
      const ret = await res.json();
      alert("✔ " + ret.message);
    } catch (e) {
      alert("网络异常: " + e.message);
    }
  },

  _currentAIScope: "user",
  _aiConfigData: null,
  _effectiveAIConfigData: null,
  _editingModelId: null,

  getTemperatureRecommendation(t) {
    const val = parseFloat(t);
    if (isNaN(val)) return "0.35 (推荐: SRE故障分析)";
    if (val <= 0.15) return "严谨确定 / 代码生成";
    if (val <= 0.45) return "推荐: SRE故障根因分析";
    if (val <= 0.75) return "通用平衡推演";
    return "高发散 / 创意探索";
  },

  updateAITemperatureDisplay(val) {
    const num = parseFloat(val);
    const safeVal = isNaN(num) ? 0.35 : Math.max(0.0, Math.min(2.0, num));
    const fixedStr = safeVal.toFixed(2);

    const slider = document.getElementById("ai-cfg-temperature");
    const numInput = document.getElementById("ai-cfg-temperature-num");
    const badge = document.getElementById("ai-cfg-temp-badge");

    if (slider && parseFloat(slider.value) !== safeVal) {
      slider.value = fixedStr;
    }
    if (numInput && parseFloat(numInput.value) !== safeVal) {
      numInput.value = fixedStr;
    }
    if (badge) {
      badge.textContent = `${fixedStr} (${this.getTemperatureRecommendation(safeVal)})`;
    }
  },

  onAITemperatureSliderChange(val) {
    this.updateAITemperatureDisplay(val);
  },

  onAITemperatureNumChange(val) {
    this.updateAITemperatureDisplay(val);
  },

  renderAIModelProfilesList() {
    const container = document.getElementById("ai-models-list-container");
    if (!container) return;

    const data = this._aiConfigData;
    const models = (data && data.models && data.models.length > 0) ? data.models : [];
    const activeId = data ? data.active_model_id : "";

    if (models.length === 0) {
      container.innerHTML = `
        <div style="text-align: center; color: var(--text-dim); padding: 16px; font-size: 12px; border: 1px dashed rgba(255, 255, 255, 0.15); border-radius: var(--radius-sm);">
          ${data && !data.is_custom ? '🏢 当前正继承系统全局默认模型。点击右上角【➕ 添加新模型】或在下方表单中配置您个人的专属模型。' : '暂无保存的模型配置，请填写下方表单保存新模型。'}
        </div>
      `;
      return;
    }

    container.innerHTML = models.map((m, idx) => {
      const isActive = (m.id === activeId) || (!activeId && idx === 0);
      const isEditing = (m.id === this._editingModelId);
      const tempVal = (m.temperature != null) ? parseFloat(m.temperature).toFixed(2) : "0.35";

      let cardBorder = "rgba(255, 255, 255, 0.08)";
      let cardBg = "rgba(15, 23, 42, 0.4)";
      if (isActive) {
        cardBorder = "rgba(16, 185, 129, 0.5)";
        cardBg = "rgba(16, 185, 129, 0.08)";
      } else if (isEditing) {
        cardBorder = "rgba(56, 189, 248, 0.4)";
        cardBg = "rgba(56, 189, 248, 0.06)";
      }

      return `
        <div class="ai-model-card" style="display: flex; align-items: center; justify-content: space-between; padding: 8px 12px; border: 1px solid ${cardBorder}; background: ${cardBg}; border-radius: var(--radius-sm); transition: all 0.2s;">
          <div style="display: flex; flex-direction: column; gap: 3px; min-width: 0; flex: 1; cursor: pointer;" onclick="app.editAIModelProfile('${this.escape(m.id)}')">
            <div style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap;">
              <strong style="color: var(--text-primary); font-size: 13px;">${this.escape(m.name || m.model || '未命名模型')}</strong>
              ${isActive ? `<span class="badge" style="background: rgba(16, 185, 129, 0.2); color: #10b981; border: 1px solid #10b981; font-size: 10px; padding: 1px 6px;">✓ 当前生效</span>` : ''}
              ${isEditing ? `<span class="badge" style="background: rgba(56, 189, 248, 0.2); color: #38bdf8; border: 1px solid rgba(56, 189, 248, 0.4); font-size: 10px; padding: 1px 6px;">编辑中</span>` : ''}
            </div>
            <div style="display: flex; align-items: center; gap: 8px; font-size: 11px; color: var(--text-dim); flex-wrap: wrap;">
              <span class="badge" style="background: rgba(99, 102, 241, 0.15); color: #a5b4fc; font-size: 10px;">${this.escape(m.provider || 'openai')}</span>
              <span style="font-family: monospace; color: var(--text-secondary);">${this.escape(m.model || '-')}</span>
              <span>🌡️ ${tempVal}</span>
              ${m.base_url ? `<span style="font-size: 10px; max-width: 180px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;" title="${this.escape(m.base_url)}">${this.escape(m.base_url)}</span>` : ''}
            </div>
          </div>
          <div style="display: flex; align-items: center; gap: 6px; margin-left: 10px; flex-shrink: 0;">
            ${!isActive ? `
              <button type="button" class="btn btn-xs" style="background: rgba(16, 185, 129, 0.15); color: #10b981; border: 1px solid rgba(16, 185, 129, 0.4); padding: 2px 8px;" onclick="app.switchActiveModel('${this.escape(m.id)}', '${this._currentAIScope === 'system' ? 'system' : 'user'}')" title="将此模型设为当前配置范围的生效模型">
                设为生效
              </button>
            ` : ''}
            <button type="button" class="btn btn-secondary btn-xs" style="padding: 2px 6px;" onclick="app.editAIModelProfile('${this.escape(m.id)}')" title="编辑此模型参数">
              ✏️ 编辑
            </button>
            ${!isActive && models.length > 1 ? `
              <button type="button" class="btn btn-danger btn-xs" style="padding: 2px 6px;" onclick="app.deleteAIModelProfile('${this.escape(m.id)}')" title="删除此模型配置">
                🗑️
              </button>
            ` : ''}
          </div>
        </div>
      `;
    }).join("");
  },

  editAIModelProfile(modelId) {
    this._editingModelId = modelId;
    const data = this._aiConfigData;
    if (!data || !data.models) return;
    const m = data.models.find(x => x.id === modelId);
    if (!m) return;

    const nameInput = document.getElementById("ai-cfg-profile-name");
    const provSel = document.getElementById("ai-cfg-provider");
    const urlInput = document.getElementById("ai-cfg-baseurl");
    const modelInput = document.getElementById("ai-cfg-model");
    const keyInput = document.getElementById("ai-cfg-apikey");
    const timeoutInput = document.getElementById("ai-cfg-timeout");
    const maxTokensInput = document.getElementById("ai-cfg-maxtokens");
    const contextInput = document.getElementById("ai-cfg-contextwindow");
    const formTitle = document.getElementById("ai-model-form-title");
    const editingBadge = document.getElementById("ai-model-form-editing-badge");

    if (nameInput) nameInput.value = m.name || m.model || "";
    if (provSel) provSel.value = m.provider || "ollama";
    if (urlInput) {
      urlInput.value = m.base_url || "";
      urlInput.setAttribute("required", "required");
    }
    if (modelInput) {
      modelInput.value = m.model || "";
      modelInput.setAttribute("required", "required");
    }
    if (keyInput) keyInput.value = m.api_key || "";
    if (timeoutInput) timeoutInput.value = m.timeout_sec || 600;
    if (maxTokensInput) maxTokensInput.value = m.max_tokens || 8192;
    if (contextInput) contextInput.value = m.context_window || 0;

    const tempVal = (m.temperature != null) ? m.temperature : (data.temperature != null ? data.temperature : 0.35);
    this.updateAITemperatureDisplay(tempVal);

    if (formTitle) formTitle.textContent = `📝 编辑模型: ${m.name || m.model}`;
    if (editingBadge) {
      editingBadge.style.display = "inline-block";
      editingBadge.textContent = (m.id === data.active_model_id) ? "当前生效模型" : "备选模型";
    }

    this.onAIProviderChange();
    this.renderAIModelProfilesList();
  },

  addNewAIModelProfile() {
    this._editingModelId = "new";
    const data = this._aiConfigData;
    const nextIdx = (data && data.models ? data.models.length : 0) + 1;

    const nameInput = document.getElementById("ai-cfg-profile-name");
    const provSel = document.getElementById("ai-cfg-provider");
    const urlInput = document.getElementById("ai-cfg-baseurl");
    const modelInput = document.getElementById("ai-cfg-model");
    const keyInput = document.getElementById("ai-cfg-apikey");
    const timeoutInput = document.getElementById("ai-cfg-timeout");
    const maxTokensInput = document.getElementById("ai-cfg-maxtokens");
    const contextInput = document.getElementById("ai-cfg-contextwindow");
    const formTitle = document.getElementById("ai-model-form-title");
    const editingBadge = document.getElementById("ai-model-form-editing-badge");

    if (nameInput) nameInput.value = `推理模型 ${nextIdx}`;
    if (provSel) provSel.value = "ollama";
    if (urlInput) {
      urlInput.value = "http://127.0.0.1:11434/v1";
      urlInput.setAttribute("required", "required");
    }
    if (modelInput) {
      modelInput.value = "deepseek-r1:70b";
      modelInput.setAttribute("required", "required");
    }
    if (keyInput) keyInput.value = "";
    if (timeoutInput) timeoutInput.value = 600;
    if (maxTokensInput) maxTokensInput.value = 8192;
    if (contextInput) contextInput.value = 0;

    this.updateAITemperatureDisplay(0.35);

    if (formTitle) formTitle.textContent = "➕ 添加新模型配置";
    if (editingBadge) {
      editingBadge.style.display = "inline-block";
      editingBadge.textContent = "新增未保存";
    }

    this.onAIProviderChange();
    this.renderAIModelProfilesList();

    if (nameInput) nameInput.focus();
  },

  async switchActiveModel(modelId, scope = "user") {
    if (!modelId) return;
    const configToken = this.token;
    const configEpoch = this._aiConfigEpoch || 0;
    const isAdmin = this.currentUser && this.currentUser.role === "admin";
    const isSystemScope = scope === "system" && isAdmin;

    try {
      const res = await this.api("/api/ai/config/switch", "POST", {
        model_id: modelId,
        scope: isSystemScope ? "system" : "user"
      });
      if (!res.ok) throw new Error(await res.text());
      const resData = await res.json();
      if (configToken !== this.token || configEpoch !== (this._aiConfigEpoch || 0)) return;
      const configURL = isSystemScope ? "/api/ai/config?scope=system" : "/api/ai/config";
      const configRes = await this.api(configURL);
      if (!configRes.ok) throw new Error(await configRes.text());
      const settingsConfig = await configRes.json();
      if (configToken !== this.token || configEpoch !== (this._aiConfigEpoch || 0)) return;
      if (this._currentAIScope === scope) {
        this._aiConfigData = settingsConfig;
      }
      await this.loadEffectiveAIConfig();
      if (configToken !== this.token || configEpoch !== (this._aiConfigEpoch || 0)) return;

      this.renderAIModelProfilesList();
      this.updateAllModelSwitchers();

      if (this._aiConfigData && this._currentAIScope === scope && (this._editingModelId === modelId || this._editingModelId === this._aiConfigData.active_model_id)) {
        this.editAIModelProfile(modelId);
      }

      if (this.toastSuccess) {
        this.toastSuccess(`已切换生效模型为: ${resData.model || modelId}`);
      } else {
        alert(`✔ ${resData.message || "生效模型切换成功"}`);
      }
    } catch (e) {
      alert("切换生效模型失败: " + e.message);
    }
  },

  async deleteAIModelProfile(modelId) {
    const data = this._aiConfigData;
    if (!data || !data.models) return;

    if (modelId === data.active_model_id) {
      alert("该模型当前处于生效状态，请先将其他模型设为生效后再删除。");
      return;
    }

    const target = data.models.find(x => x.id === modelId);
    const targetName = target ? (target.name || target.model) : modelId;

    const ok = await this.confirmModal({
      title: "删除模型配置",
      message: `确定要删除模型配置【${targetName}】吗？`,
      type: "warning",
      confirmText: "确认删除",
      cancelText: "取消"
    });
    if (!ok) return;

    data.models = data.models.filter(x => x.id !== modelId);
    if (this._editingModelId === modelId) {
      this._editingModelId = data.active_model_id;
    }

    // 保存更新后的配置
    await this._persistAIConfig();
  },

  async _persistAIConfig() {
    const configToken = this.token;
    const configEpoch = this._aiConfigEpoch || 0;
    const data = this._aiConfigData;
    if (!data) return;

    const isAdmin = this.currentUser && this.currentUser.role === "admin";
    const isSystemScope = this._currentAIScope === "system" && isAdmin;
    const postURL = isSystemScope ? "/api/ai/config?scope=system" : "/api/ai/config";

    const res = await this.api(postURL, "POST", data);
    if (!res.ok) throw new Error(await res.text());
    const resData = await res.json();
    if (configToken !== this.token || configEpoch !== (this._aiConfigEpoch || 0)) return;
    await this.loadEffectiveAIConfig();
    if (configToken !== this.token || configEpoch !== (this._aiConfigEpoch || 0)) return;
    this.renderAIModelProfilesList();
    this.updateAllModelSwitchers();
    return resData;
  },

  updateAllModelSwitchers() {
    const data = this._effectiveAIConfigData || {};

    const activeProfile = (data.models && data.models.length > 0)
      ? (data.models.find(x => x.id === data.active_model_id) || data.models[0])
      : null;

    const modelName = data.configured && !data.is_custom ? "系统全局默认" : (activeProfile ? (activeProfile.model || activeProfile.name) : (data.model || "未配置"));
    const providerName = activeProfile ? (activeProfile.provider || "ollama") : (data.provider || "ollama");

    // 更新单文件 AI 推理模型 badge
    const singleBadge = document.getElementById("single-ai-model-badge");
    if (singleBadge) {
      singleBadge.innerText = `${modelName} (${providerName})`;
    }

    // 更新工作流 AI 推理模型 badge
    const wfBadge = document.getElementById("wf-ai-model-badge");
    if (wfBadge) {
      wfBadge.innerText = `${modelName} (${providerName})`;
    }

    // 更新单文件 AI 快捷切换下拉框
    const singleSelect = document.getElementById("single-ai-model-select");
    if (singleSelect) {
      if (data.models && data.models.length > 0) {
        singleSelect.style.display = "inline-block";
        singleSelect.innerHTML = data.models.map(m => `
          <option value="${this.escape(m.id)}" ${m.id === data.active_model_id ? 'selected' : ''}>
            ${this.escape(m.name || m.model)} (${m.id === data.active_model_id ? '✓ 生效中' : m.model})
          </option>
        `).join("");
      } else {
        singleSelect.style.display = "none";
      }
    }
  },

  async loadEffectiveAIConfig() {
    const token = this.token;
    const epoch = this._aiConfigEpoch || 0;
    const res = await this.api("/api/ai/config");
    if (!res.ok) throw new Error(await res.text());
    const cfg = await res.json();
    if (token !== this.token || epoch !== (this._aiConfigEpoch || 0)) {
      throw new Error("登录状态已变化，请重新读取模型配置");
    }
    this._effectiveAIConfigData = cfg;
    this.updateAllModelSwitchers();
    return cfg;
  },

  async refreshEffectiveAIModel() {
    try {
      return await this.loadEffectiveAIConfig();
    } catch (e) {
      console.warn("加载生效模型配置失败", e);
    }
  },

  async openAIConfigModal() {
    const configToken = this.token;
    const configEpoch = this._aiConfigEpoch || 0;
    try {
      const isAdmin = this.currentUser && this.currentUser.role === "admin";
      // 非管理员强制锁定在个人专属 user scope
      if (!isAdmin) {
        this._currentAIScope = "user";
      }

      const toggle = document.getElementById("ai-cfg-admin-scope-toggle");
      if (toggle) {
        toggle.style.display = isAdmin ? "flex" : "none";
        const scopeSel = document.getElementById("ai-cfg-scope-select");
        if (scopeSel) scopeSel.value = this._currentAIScope || "user";
      }

      // 系统后台自动分析开关：仅超级管理员可见，普通用户严格隐藏
      const autoCritGroup = document.getElementById("ai-cfg-auto-critical-group");
      if (autoCritGroup) {
        autoCritGroup.style.display = isAdmin ? "flex" : "none";
      }

      // 归档列表 Copilot 按钮开关：仅超级管理员在系统全局配置模式下可见
      const showArchiveCopilotGroup = document.getElementById("ai-cfg-show-archive-copilot-group");
      if (showArchiveCopilotGroup) {
        showArchiveCopilotGroup.style.display = (this._currentAIScope === "system" && isAdmin) ? "flex" : "none";
      }

      const url = this._currentAIScope === "system" && isAdmin ? "/api/ai/config?scope=system" : "/api/ai/config";
      const res = await this.api(url);
      if (!res.ok) throw new Error(await res.text());
      const cfg = await res.json();
      if (configToken !== this.token || configEpoch !== (this._aiConfigEpoch || 0)) return;
      this._aiConfigData = cfg;
      await this.loadEffectiveAIConfig();
      if (configToken !== this.token || configEpoch !== (this._aiConfigEpoch || 0)) return;

      document.getElementById("ai-cfg-enabled").checked = cfg.enabled !== false;
      document.getElementById("ai-cfg-auto-critical").checked = !!cfg.auto_analyze_critical;
      const showArchiveCopilotCheckbox = document.getElementById("ai-cfg-show-archive-copilot");
      if (showArchiveCopilotCheckbox) {
        showArchiveCopilotCheckbox.checked = cfg.show_archive_copilot_btn !== false;
      }

      // 更新隔离归属徽标与重置按钮状态
      const badge = document.getElementById("ai-cfg-badge");
      const desc = document.getElementById("ai-cfg-scope-desc");
      const resetBtn = document.getElementById("btn-ai-cfg-reset");
      const saveBtn = document.getElementById("btn-ai-cfg-save");

      const isSystemMode = this._currentAIScope === "system" && isAdmin;

      if (isSystemMode) {
        if (showArchiveCopilotGroup) showArchiveCopilotGroup.style.display = "flex";
        badge.textContent = "⚙️ 系统全局默认配置 (管理员模式)";
        badge.style.background = "rgba(234, 179, 8, 0.2)";
        badge.style.color = "#eab308";
        badge.style.borderColor = "#eab308";
        desc.textContent = "此处配置将作为未单独配置专属模型的全站用户默认基准。";
        if (resetBtn) resetBtn.style.display = "none";
        if (saveBtn) saveBtn.textContent = "💾 保存系统全局配置";
      } else if (cfg.is_custom) {
        badge.textContent = "🟢 个人专属隔离配置";
        badge.style.background = "rgba(16, 185, 129, 0.2)";
        badge.style.color = "#10b981";
        badge.style.borderColor = "#10b981";
        desc.textContent = "此配置仅您个人生效，与其它用户完全隔离。";
        if (resetBtn) resetBtn.style.display = "inline-block";
        if (saveBtn) saveBtn.textContent = "💾 保存个人专属配置";
      } else {
        badge.textContent = "🏢 继承系统全局默认配置 (已安全脱敏保护)";
        badge.style.background = "rgba(59, 130, 246, 0.2)";
        badge.style.color = "#3b82f6";
        badge.style.borderColor = "#3b82f6";
        desc.textContent = "当前未设置专属配置，正继承系统全局默认模型。系统内网地址与凭据已隐蔽保护。如需自定义，请直接输入或点击快捷填入模板。";
        if (resetBtn) resetBtn.style.display = "none";
        if (saveBtn) saveBtn.textContent = "💾 保存为个人专属配置";
      }

      // 渲染多模型配置列表
      this.renderAIModelProfilesList();

      // 定位当前编辑的模型 (优先 active_model_id，若无则第 1 个模型)
      let activeProfile = null;
      if (cfg.models && cfg.models.length > 0) {
        activeProfile = cfg.models.find(x => x.id === cfg.active_model_id) || cfg.models[0];
      }

      if (activeProfile) {
        this.editAIModelProfile(activeProfile.id);
      } else {
        // 无模型时回填根配置
        const nameInput = document.getElementById("ai-cfg-profile-name");
        const provSel = document.getElementById("ai-cfg-provider");
        const urlInput = document.getElementById("ai-cfg-baseurl");
        const modelInput = document.getElementById("ai-cfg-model");
        const keyInput = document.getElementById("ai-cfg-apikey");
        const timeoutInput = document.getElementById("ai-cfg-timeout");
        const maxTokensInput = document.getElementById("ai-cfg-maxtokens");
        const contextInput = document.getElementById("ai-cfg-contextwindow");

        if (nameInput) nameInput.value = cfg.is_custom ? (cfg.model || "默认模型") : "";
        if (provSel) provSel.value = cfg.provider || "ollama";
        if (urlInput) {
          urlInput.value = cfg.base_url || "";
          urlInput.placeholder = cfg.is_custom ? "例如: http://127.0.0.1:11434/v1" : "当前正在继承系统团队默认配置 (如需自定义请输入)";
          if (cfg.is_custom) urlInput.setAttribute("required", "required");
          else urlInput.removeAttribute("required");
        }
        if (modelInput) {
          modelInput.value = cfg.model || "";
          modelInput.placeholder = cfg.is_custom ? "例如: deepseek-r1:70b" : "当前正在继承系统团队默认模型 (如需自定义请输入)";
          if (cfg.is_custom) modelInput.setAttribute("required", "required");
          else modelInput.removeAttribute("required");
        }
        if (keyInput) keyInput.value = cfg.api_key || "";
        if (timeoutInput) timeoutInput.value = cfg.timeout_sec || 600;
        if (maxTokensInput) maxTokensInput.value = cfg.max_tokens || 8192;
        if (contextInput) contextInput.value = cfg.context_window || 0;

        this.updateAITemperatureDisplay(cfg.temperature != null ? cfg.temperature : 0.35);
        this.onAIProviderChange();
      }

      this.updateAllModelSwitchers();

      const testResultEl = document.getElementById("ai-cfg-test-result");
      if (testResultEl) {
        testResultEl.style.display = "none";
        testResultEl.innerHTML = "";
      }

      this.openModal("modal-ai-config");
    } catch (e) {
      alert("获取 AI 配置失败: " + e.message);
    }
  },

  applyAIPreset(type) {
    const provSel = document.getElementById("ai-cfg-provider");
    const urlInput = document.getElementById("ai-cfg-baseurl");
    const modelInput = document.getElementById("ai-cfg-model");
    const keyInput = document.getElementById("ai-cfg-apikey");
    const nameInput = document.getElementById("ai-cfg-profile-name");

    // 隐藏上一次测试结果
    const testResultEl = document.getElementById("ai-cfg-test-result");
    if (testResultEl) {
      testResultEl.style.display = "none";
      testResultEl.innerHTML = "";
    }

    if (type === "ollama") {
      if (nameInput) nameInput.value = "本地 Ollama 私有化";
      if (provSel) provSel.value = "ollama";
      if (urlInput) urlInput.value = "http://127.0.0.1:11434/v1";
      if (modelInput) modelInput.value = "deepseek-r1:70b";
      if (keyInput) keyInput.placeholder = "本地私有 Ollama 无需填写 Token";
      this.updateAITemperatureDisplay(0.30);
    } else if (type === "deepseek") {
      if (nameInput) nameInput.value = "DeepSeek 官方推理";
      if (provSel) provSel.value = "openai";
      if (urlInput) urlInput.value = "https://api.deepseek.com/v1";
      if (modelInput) modelInput.value = "deepseek-chat";
      if (keyInput) {
        keyInput.placeholder = "请输入 DeepSeek API Key (sk-...)";
        keyInput.focus();
      }
      this.updateAITemperatureDisplay(0.35);
    } else if (type === "qwen") {
      if (nameInput) nameInput.value = "阿里通义千问 (百炼)";
      if (provSel) provSel.value = "openai";
      if (urlInput) urlInput.value = "https://dashscope.aliyuncs.com/compatible-mode/v1";
      if (modelInput) modelInput.value = "qwen-plus";
      if (keyInput) {
        keyInput.placeholder = "请输入阿里云 DashScope API Key (sk-...)";
        keyInput.focus();
      }
      this.updateAITemperatureDisplay(0.35);
    } else if (type === "vllm") {
      if (nameInput) nameInput.value = "内网 vLLM 高吞吐集群";
      if (provSel) provSel.value = "vllm";
      if (urlInput) urlInput.value = "http://127.0.0.1:8000/v1";
      if (modelInput) modelInput.value = "Qwen/Qwen2.5-72B-Instruct";
      if (keyInput) keyInput.placeholder = "若私有集群启用 Bearer Token 请填入，否则留空";
      this.updateAITemperatureDisplay(0.25);
    }

    this.onAIProviderChange();
    if (this.toastInfo) {
      this.toastInfo(`已套用【${type}】推荐模板，请确认地址与模型名`);
    }
  },

  onAIScopeChange() {
    const sel = document.getElementById("ai-cfg-scope-select");
    if (sel) {
      this._currentAIScope = sel.value;
      this.openAIConfigModal();
    }
  },

  onAIProviderChange() {
    const prov = document.getElementById("ai-cfg-provider").value;
    const urlGroup = document.getElementById("ai-cfg-baseurl-group");
    const keyGroup = document.getElementById("ai-cfg-apikey-group");
    const urlInput = document.getElementById("ai-cfg-baseurl");
    const modelInput = document.getElementById("ai-cfg-model");

    // 隐藏可能残留的上一次测试结果
    const testResultEl = document.getElementById("ai-cfg-test-result");
    if (testResultEl) {
      testResultEl.style.display = "none";
      testResultEl.innerHTML = "";
    }

    urlGroup.style.display = "block";
    keyGroup.style.display = "block";
    if (prov === "ollama") {
      if (!urlInput.value || urlInput.value.includes("deepseek.com")) urlInput.value = "http://127.0.0.1:11434/v1";
      if (!modelInput.value || modelInput.value.includes("builtin")) modelInput.value = "deepseek-r1:70b";
    } else if (prov === "vllm") {
      if (!urlInput.value || urlInput.value.includes("11434")) urlInput.value = "http://127.0.0.1:8000/v1";
    } else if (prov === "openai") {
      if (!urlInput.value || urlInput.value.includes("127.0.0.1")) urlInput.value = "https://api.deepseek.com/v1";
    }
  },

  async testAIConfig() {
    const provider = document.getElementById("ai-cfg-provider").value;
    const baseURL = document.getElementById("ai-cfg-baseurl").value.trim();
    const model = document.getElementById("ai-cfg-model").value.trim();
    const apiKey = document.getElementById("ai-cfg-apikey").value.trim();
    const timeoutSec = parseInt(document.getElementById("ai-cfg-timeout").value, 10) || 600;
    const tempNum = parseFloat(document.getElementById("ai-cfg-temperature-num").value) || 0.35;

    const testBtn = document.getElementById("btn-ai-cfg-test");
    const testIcon = document.getElementById("btn-ai-cfg-test-icon");
    const testText = document.getElementById("btn-ai-cfg-test-text");
    const resultBox = document.getElementById("ai-cfg-test-result");

    const testInherited = !baseURL && !model && !apiKey && this._currentAIScope !== "system" && this._effectiveAIConfigData && this._effectiveAIConfigData.configured && !this._effectiveAIConfigData.is_custom;
    if (!baseURL && !testInherited) {
      alert("请先填写有效的接口 Base URL");
      document.getElementById("ai-cfg-baseurl").focus();
      return;
    }

    if (testBtn) testBtn.disabled = true;
    if (testIcon) testIcon.className = "spin";
    if (testText) testText.textContent = "正在探测响应...";

    if (resultBox) {
      resultBox.style.display = "block";
      resultBox.style.background = "rgba(56, 189, 248, 0.08)";
      resultBox.style.border = "1px solid rgba(56, 189, 248, 0.3)";
      resultBox.style.color = "#38bdf8";
      resultBox.innerHTML = `
        <div style="display: flex; align-items: center; gap: 8px;">
          <span class="ai-streaming-cursor" style="display: inline-block;"></span>
          <span>正在发送轻量级探针探测目标服务连通性与推理响应，请稍候...</span>
        </div>
      `;
    }

    const isAdmin = this.currentUser && this.currentUser.role === "admin";
    const isSystemScope = this._currentAIScope === "system" && isAdmin;
    const postURL = isSystemScope ? "/api/ai/config/test?scope=system" : (testInherited ? "/api/ai/config/test?effective=true" : "/api/ai/config/test");

    const maxTokensEl = document.getElementById("ai-cfg-maxtokens");
    const maxTokens = maxTokensEl ? (parseInt(maxTokensEl.value, 10) || 8192) : 8192;
    const contextWindowEl = document.getElementById("ai-cfg-contextwindow");
    const contextWindow = contextWindowEl ? (parseInt(contextWindowEl.value, 10) || 0) : 0;

    try {
      const res = await this.api(postURL, "POST", {
        provider,
        base_url: baseURL,
        model,
        api_key: apiKey,
        temperature: tempNum,
        timeout_sec: timeoutSec,
        context_window: contextWindow,
        max_tokens: maxTokens
      });

      const ret = await res.json();
      if (!res.ok) {
        throw new Error(ret.message || ret.details || (typeof ret === "string" ? ret : "探测请求异常"));
      }

      if (ret.success) {
        resultBox.style.background = "rgba(16, 185, 129, 0.12)";
        resultBox.style.border = "1px solid rgba(16, 185, 129, 0.35)";
        resultBox.style.color = "#34d399";
        resultBox.innerHTML = `
          <div style="display: flex; justify-content: space-between; align-items: flex-start; gap: 8px;">
            <div style="display: flex; align-items: flex-start; gap: 8px;">
              <span style="font-size: 15px;">✔</span>
              <div>
                <strong style="color: #10b981;">连通性测试通过！</strong>
                <div style="color: var(--text-color); margin-top: 2px;">${this.escape(ret.message)}</div>
                ${ret.details ? `<div style="font-size: 11px; color: var(--text-dim); margin-top: 4px; font-family: monospace;">${this.escape(ret.details)}</div>` : ""}
              </div>
            </div>
            <span class="badge" style="background: rgba(16, 185, 129, 0.2); color: #10b981; border: 1px solid rgba(16, 185, 129, 0.4); white-space: nowrap; font-size: 11px;">
              ⏱ 耗时 ${ret.latency_ms} ms
            </span>
          </div>
        `;
      } else {
        resultBox.style.background = "rgba(239, 68, 68, 0.12)";
        resultBox.style.border = "1px solid rgba(239, 68, 68, 0.35)";
        resultBox.style.color = "#f87171";
        resultBox.innerHTML = `
          <div style="display: flex; justify-content: space-between; align-items: flex-start; gap: 8px;">
            <div style="display: flex; align-items: flex-start; gap: 8px;">
              <span style="font-size: 15px;">❌</span>
              <div>
                <strong style="color: #ef4444;">模型连通性探测失败</strong>
                <div style="color: #fca5a5; margin-top: 2px;">${this.escape(ret.message)}</div>
                ${ret.details ? `<div style="font-size: 11px; color: var(--text-muted); margin-top: 4px; background: rgba(0,0,0,0.25); padding: 4px 8px; border-radius: 4px; font-family: monospace;">${this.escape(ret.details)}</div>` : ""}
              </div>
            </div>
            <span class="badge" style="background: rgba(239, 68, 68, 0.2); color: #f87171; border: 1px solid rgba(239, 68, 68, 0.4); white-space: nowrap; font-size: 11px;">
              ⏱ 耗时 ${ret.latency_ms} ms
            </span>
          </div>
        `;
      }
    } catch (err) {
      if (resultBox) {
        resultBox.style.background = "rgba(239, 68, 68, 0.12)";
        resultBox.style.border = "1px solid rgba(239, 68, 68, 0.35)";
        resultBox.style.color = "#f87171";
        resultBox.innerHTML = `
          <div style="display: flex; align-items: flex-start; gap: 8px;">
            <span style="font-size: 15px;">❌</span>
            <div>
              <strong style="color: #ef4444;">测试探测网络异常</strong>
              <div style="color: #fca5a5; margin-top: 2px;">${this.escape(err.message)}</div>
            </div>
          </div>
        `;
      }
    } finally {
      if (testBtn) testBtn.disabled = false;
      if (testIcon) testIcon.className = "";
      if (testText) testText.textContent = "测试模型可用性";
    }
  },

  async saveAIConfig() {
    const configToken = this.token;
    const configEpoch = this._aiConfigEpoch || 0;
    const enabled = document.getElementById("ai-cfg-enabled").checked;
    const profileName = (document.getElementById("ai-cfg-profile-name").value || "").trim();
    const provider = document.getElementById("ai-cfg-provider").value;
    const baseURL = document.getElementById("ai-cfg-baseurl").value.trim();
    const model = document.getElementById("ai-cfg-model").value.trim();
    const apiKey = document.getElementById("ai-cfg-apikey").value.trim();
    const timeoutSec = parseInt(document.getElementById("ai-cfg-timeout").value, 10) || 600;
    const autoCrit = document.getElementById("ai-cfg-auto-critical").checked;
    const showArchiveCopilotEl = document.getElementById("ai-cfg-show-archive-copilot");
    const showArchiveCopilot = showArchiveCopilotEl ? showArchiveCopilotEl.checked : true;
    const tempNum = parseFloat(document.getElementById("ai-cfg-temperature-num").value) || 0.35;

    const maxTokensEl = document.getElementById("ai-cfg-maxtokens");
    const maxTokens = maxTokensEl ? (parseInt(maxTokensEl.value, 10) || 8192) : 8192;
    const contextWindowEl = document.getElementById("ai-cfg-contextwindow");
    const contextWindow = contextWindowEl ? (parseInt(contextWindowEl.value, 10) || 0) : 0;

    const isAdmin = this.currentUser && this.currentUser.role === "admin";
    const isSystemScope = this._currentAIScope === "system" && isAdmin;

    if (!isSystemScope && !baseURL && !model) {
      alert("您当前处于继承系统默认配置状态。如需自定义个人专属模型，请填写接口 Base URL 与模型名称，或直接点击上方的【⚡ 快捷填入】模板。");
      document.getElementById("ai-cfg-baseurl").focus();
      return;
    }

    if (!baseURL) {
      alert("请填写有效的接口 Base URL");
      document.getElementById("ai-cfg-baseurl").focus();
      return;
    }

    if (!model) {
      alert("请填写推理模型名称 (Model ID)");
      document.getElementById("ai-cfg-model").focus();
      return;
    }

    // 维护多模型配置列表
    let models = (this._aiConfigData && this._aiConfigData.models) ? [...this._aiConfigData.models] : [];
    let activeId = this._aiConfigData ? this._aiConfigData.active_model_id : "";

    const editingId = this._editingModelId;
    let targetProfile = null;

    if (editingId && editingId !== "new") {
      targetProfile = models.find(x => x.id === editingId);
    }

    if (!targetProfile) {
      const newId = "m-" + Date.now().toString(36) + Math.random().toString(36).substring(2, 6);
      targetProfile = {
        id: newId,
        name: profileName || model,
        provider: provider,
        base_url: baseURL,
        model: model,
        api_key: apiKey,
        temperature: tempNum,
        timeout_sec: timeoutSec,
        context_window: contextWindow,
        max_tokens: maxTokens,
      };
      models.push(targetProfile);
      // 若当前没有激活的生效模型，或者这是唯一一个模型，则默认激活它
      if (!activeId || models.length === 1) {
        activeId = targetProfile.id;
      }
    } else {
      targetProfile.name = profileName || model;
      targetProfile.provider = provider;
      targetProfile.base_url = baseURL;
      targetProfile.model = model;
      if (apiKey) targetProfile.api_key = apiKey;
      targetProfile.temperature = tempNum;
      targetProfile.timeout_sec = timeoutSec;
      targetProfile.max_tokens = maxTokens;
      targetProfile.context_window = contextWindow;
    }

    if (!activeId && models.length > 0) {
      activeId = models[0].id;
    }

    // 查找激活的 profile 以同步主字段
    const activeProfile = models.find(x => x.id === activeId) || models[0];

    const postPayload = {
      enabled: enabled,
      provider: activeProfile ? activeProfile.provider : provider,
      base_url: activeProfile ? activeProfile.base_url : baseURL,
      model: activeProfile ? activeProfile.model : model,
      api_key: activeProfile ? activeProfile.api_key : apiKey,
      temperature: activeProfile ? activeProfile.temperature : tempNum,
      timeout_sec: activeProfile ? activeProfile.timeout_sec : timeoutSec,
      max_tokens: activeProfile ? activeProfile.max_tokens : maxTokens,
      context_window: activeProfile ? activeProfile.context_window : contextWindow,
      active_model_id: activeId,
      models: models,
      auto_analyze_critical: autoCrit,
      show_archive_copilot_btn: showArchiveCopilot
    };

    const postURL = isSystemScope ? "/api/ai/config?scope=system" : "/api/ai/config";

    try {
      const res = await this.api(postURL, "POST", postPayload);
      if (!res.ok) throw new Error(await res.text());
      const resData = await res.json();

      if (configToken !== this.token || configEpoch !== (this._aiConfigEpoch || 0)) return;
      this._aiConfigData = {
        ...postPayload,
        is_custom: !isSystemScope,
        scope: isSystemScope ? "system" : "user"
      };
      this._editingModelId = activeId;
      if (this.currentUser && isSystemScope) {
        this.currentUser.archive_copilot_visible = this.currentUser.role === "admin" || showArchiveCopilot;
        if (typeof this.renderArchives === "function") this.renderArchives();
      }

      await this.loadEffectiveAIConfig();
      if (configToken !== this.token || configEpoch !== (this._aiConfigEpoch || 0)) return;
      alert("✔ " + (resData.message || "AI 大模型服务配置保存成功！"));
      this.closeModal("modal-ai-config");
    } catch (e) {
      alert("保存失败: " + e.message);
    }
  },

  async resetUserAIConfig() {
    const configToken = this.token;
    const configEpoch = this._aiConfigEpoch || 0;
    const ok = await this.confirmModal({
      title: "重置个人 AI 配置",
      message: "确定要清除您的个人专属 AI 配置并恢复继承系统全局默认配置吗？",
      description: "清除后将恢复使用管理员配置的全局默认 LLM 服务接入点与密钥。",
      type: "warning",
      confirmText: "确认重置",
      cancelText: "取消"
    });
    if (!ok) return;
    if (configToken !== this.token || configEpoch !== (this._aiConfigEpoch || 0)) return;

    try {
      const res = await this.api("/api/ai/config", "DELETE");
      if (!res.ok) throw new Error(await res.text());
      const resData = await res.json();
      if (configToken !== this.token || configEpoch !== (this._aiConfigEpoch || 0)) return;
      alert("✔ " + (resData.message || "已恢复继承系统全局配置"));
      await this.openAIConfigModal();
    } catch (e) {
      alert("重置配置失败: " + e.message);
    }
  },

  _currentKnowledgeData: null,

  async openAIKnowledgeModal() {
    this.switchTab("rules");
    this.switchRulesSubTab("ai-knowledge");
  },

  async loadAIKnowledgeInline() {
    try {
      if (!this.categories || this.categories.length === 0) {
        await this.loadCategories();
      }
      const res = await this.api("/api/ai/knowledge");
      if (!res.ok) throw new Error(await res.text());
      this._currentKnowledgeData = await res.json();
      this.switchKnowledgeTab(this._currentKnowledgeTab || "glossary");
    } catch (e) {
      console.error("加载专有知识库失败:", e);
    }
  },

  switchKnowledgeTab(tab) {
    this._currentKnowledgeTab = tab;
    const tabs = ["glossary", "workflows"];
    tabs.forEach(t => {
      const btn = document.getElementById(`btn-know-tab-${t}`);
      const pane = document.getElementById(`know-pane-${t}`);
      if (btn) {
        btn.classList.toggle("btn-primary", t === tab);
        btn.classList.toggle("btn-secondary", t !== tab);
      }
      if (pane) pane.style.display = (t === tab ? 'block' : 'none');
    });

    const addBtn = document.getElementById("btn-know-add-action");
    if (addBtn) {
      if (tab === "glossary") {
        addBtn.innerHTML = "➕ 新增专有术语";
        addBtn.onclick = () => app.openAddGlossaryModal();
      } else {
        addBtn.innerHTML = "➕ 新增业务流程";
        addBtn.onclick = () => app.openAddWorkflowModal();
      }
    }

    this.updateKnowledgeBadges();

    const searchInput = document.getElementById("input-know-filter");
    const query = searchInput ? searchInput.value.trim() : "";
    this.filterKnowledgeContent(query);
  },

  updateKnowledgeBadges() {
    if (!this._currentKnowledgeData) return;
    const glossaryCount = (this._currentKnowledgeData.glossary || []).length;
    const workflowsCount = (this._currentKnowledgeData.workflows || []).length;

    const bGlossary = document.getElementById("badge-know-count-glossary");
    if (bGlossary) bGlossary.textContent = glossaryCount;
    const bGlossaryTab = document.getElementById("badge-know-count-glossary-tab");
    if (bGlossaryTab) bGlossaryTab.textContent = glossaryCount;

    const bWorkflows = document.getElementById("badge-know-count-workflows");
    if (bWorkflows) bWorkflows.textContent = workflowsCount;
    const bWorkflowsTab = document.getElementById("badge-know-count-workflows-tab");
    if (bWorkflowsTab) bWorkflowsTab.textContent = workflowsCount;
  },

  filterKnowledgeContent(query) {
    if (!this._currentKnowledgeData) return;
    const tab = this._currentKnowledgeTab || "glossary";
    const q = (query || "").toLowerCase();

    if (tab === "glossary") {
      let list = this._currentKnowledgeData.glossary || [];
      if (q) {
        list = list.filter(item => {
          return (item.term && item.term.toLowerCase().includes(q)) ||
                 (item.full_name && item.full_name.toLowerCase().includes(q)) ||
                 (item.storage_type && item.storage_type.toLowerCase().includes(q)) ||
                 (item.module && item.module.toLowerCase().includes(q)) ||
                 (item.definition && item.definition.toLowerCase().includes(q)) ||
                 (item.failure_impact && item.failure_impact.toLowerCase().includes(q)) ||
                 (item.common_patterns && item.common_patterns.some(p => p.toLowerCase().includes(q)));
        });
      }
      this.renderAIGlossary(list);
    } else if (tab === "workflows") {
      let list = this._currentKnowledgeData.workflows || [];
      if (q) {
        list = list.filter(item => {
          const inBasic = (item.name && item.name.toLowerCase().includes(q)) ||
                          (item.id && item.id.toLowerCase().includes(q)) ||
                          (item.storage_type && item.storage_type.toLowerCase().includes(q)) ||
                          (item.description && item.description.toLowerCase().includes(q));
          const inStages = item.stages && item.stages.some(st =>
            (st.name && st.name.toLowerCase().includes(q)) ||
            (st.source_module && st.source_module.toLowerCase().includes(q)) ||
            (st.target_module && st.target_module.toLowerCase().includes(q)) ||
            (st.description && st.description.toLowerCase().includes(q))
          );
          return inBasic || inStages;
        });
      }
      this.renderAIWorkflows(list);
    }
  },

  renderAIGlossary(terms) {
    const tbody = document.querySelector("#table-ai-glossary tbody");
    if (!tbody) return;
    tbody.innerHTML = "";
    if (!terms || terms.length === 0) {
      tbody.innerHTML = `<tr><td colspan="6" style="text-align: center; color: var(--text-dim); padding: 30px;">未检索到专有术语，可点击右上角新增</td></tr>`;
      return;
    }
    terms.forEach((t, idx) => {
      // 匹配原数组真实索引
      const realIdx = (this._currentKnowledgeData && this._currentKnowledgeData.glossary)
        ? this._currentKnowledgeData.glossary.findIndex(item => item.term === t.term)
        : idx;

      const tr = document.createElement("tr");
      tr.style.borderBottom = "1px solid var(--border-color)";

      // 连锁反应
      const impactHtml = t.failure_impact
        ? `<div class="kb-impact-box">⚡ ${this.escape(t.failure_impact)}</div>`
        : `<span style="color: var(--text-dim); font-size: 11px;">无连锁反应说明</span>`;

      // 常见特征词
      let patternsHtml = `<span style="color: var(--text-dim); font-size: 11px;">-</span>`;
      if (t.common_patterns && t.common_patterns.length > 0) {
        patternsHtml = t.common_patterns.map(p => `<span class="kb-tag-chip">${this.escape(p)}</span>`).join("");
      }

      // 适用服务徽标
      const svcList = (t.storage_type || 'Generic').split(/[,;/]+/).map(s => s.trim()).filter(Boolean);
      const svcBadgesHtml = svcList.map(s => `<span class="badge badge-info" style="font-size: 10px; padding: 2px 6px;">🏷️ ${this.escape(s)}</span>`).join(" ");

      tr.innerHTML = `
        <td style="vertical-align: top; padding: 10px 8px;">
          <strong style="color: #38bdf8; font-family: monospace; font-size: 13px;">${this.escape(t.term)}</strong>
        </td>
        <td style="vertical-align: top; padding: 10px 8px;">
          <div style="font-weight: 500; color: #f1f5f9; font-size: 12px; margin-bottom: 5px;">${this.escape(t.full_name || '-')}</div>
          <div style="display: flex; gap: 4px; align-items: center; flex-wrap: wrap;">
            ${svcBadgesHtml}
            ${t.module ? `<span class="kb-module-badge">📦 ${this.escape(t.module)}</span>` : ''}
          </div>
        </td>
        <td style="vertical-align: top; padding: 10px 8px;">
          <div style="font-size: 12px; color: var(--text-secondary); line-height: 1.5;">${this.escape(t.definition || '-')}</div>
        </td>
        <td style="vertical-align: top; padding: 10px 8px;">
          ${impactHtml}
        </td>
        <td style="vertical-align: top; padding: 10px 8px;">
          <div style="display: flex; flex-wrap: wrap; gap: 2px;">${patternsHtml}</div>
        </td>
        <td style="vertical-align: top; text-align: center; padding: 10px 8px; white-space: nowrap;">
          <div style="display: flex; gap: 6px; justify-content: center;">
            <button class="btn btn-secondary btn-xs" onclick="app.openEditGlossaryModal(${realIdx})">✏ 编辑</button>
            <button class="btn btn-danger btn-xs" onclick="app.deleteGlossaryItem(${realIdx})">🗑 删除</button>
          </div>
        </td>
      `;
      tbody.appendChild(tr);
    });
  },

  renderAIWorkflows(workflows) {
    const container = document.getElementById("know-workflows-list");
    if (!container) return;
    container.innerHTML = "";
    if (!workflows || workflows.length === 0) {
      container.innerHTML = `<div style="text-align: center; color: var(--text-dim); padding: 30px; border: 1px dashed var(--border-color); border-radius: 6px;">暂无自定义状态机流程，可点击右上角新增</div>`;
      return;
    }
    workflows.forEach((wf, idx) => {
      const item = document.createElement("div");
      item.style.background = "rgba(255, 255, 255, 0.03)";
      item.style.border = "1px solid var(--border-color)";
      item.style.borderRadius = "6px";
      item.style.padding = "14px 18px";

      const stages = wf.stages || [];
      let stagesHtml = stages.map(st => `
        <div style="display: flex; align-items: center; gap: 8px; font-size: 12px; margin-bottom: 6px; padding: 4px 0; border-bottom: 1px solid rgba(255,255,255,0.04);">
          <span class="ai-chain-step" style="min-width: 48px; text-align: center;">步骤 ${st.step}</span>
          <strong style="color: #f1f5f9; min-width: 140px;">${this.escape(st.name)}</strong>
          <span style="color: var(--text-dim); min-width: 160px;">${this.escape(st.source_module || '-')} ➔ ${this.escape(st.target_module || '-')}</span>
          ${st.success_pattern ? `<code style="font-size: 11px; color: #a7f3d0; background: rgba(52, 211, 153, 0.1); padding: 2px 6px; border-radius: 3px;" title="匹配特征正则">${this.escape(st.success_pattern)}</code>` : ''}
          ${st.timeout_ms ? `<span style="font-size: 11px; color: #fbbf24;" title="预期超时阈值">⏱ ${st.timeout_ms}ms</span>` : ''}
          <span style="color: var(--text-muted); margin-left: auto; font-size: 11px;">${this.escape(st.description || '')}</span>
        </div>
      `).join("");

      if (stages.length === 0) {
        stagesHtml = `<div style="font-size: 12px; color: var(--text-dim);">未定义流转阶段步骤</div>`;
      }

      const wfSvcList = (wf.storage_type || 'Generic').split(/[,;/]+/).map(s => s.trim()).filter(Boolean);
      const wfSvcBadges = wfSvcList.map(s => `<span class="badge badge-info" style="font-size: 11px; margin-left: 4px;">🏷️ ${this.escape(s)}</span>`).join("");

      item.innerHTML = `
        <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 8px;">
          <div>
            <strong style="font-size: 14px; color: #34d399;">${this.escape(wf.name)} <code style="color: #94a3b8; font-size: 12px;">(${this.escape(wf.id)})</code></strong>
            ${wfSvcBadges}
          </div>
          <div style="display: flex; gap: 8px;">
            <button class="btn btn-secondary btn-xs" onclick="app.openEditWorkflowModal(${idx})">✏ 编辑</button>
            <button class="btn btn-danger btn-xs" onclick="app.deleteWorkflow(${idx})">🗑 删除</button>
          </div>
        </div>
        <p style="font-size: 12px; color: var(--text-muted); margin-bottom: 10px;">${this.escape(wf.description || '无详细描述')}</p>
        <div style="background: rgba(0, 0, 0, 0.25); border-radius: 4px; padding: 8px 12px;">${stagesHtml}</div>
      `;
      container.appendChild(item);
    });
  },

  openAddWorkflowModal() {
    const titleEl = document.getElementById("modal-workflow-edit-title");
    if (titleEl) titleEl.textContent = "新增业务流程状态机";
    const origIdEl = document.getElementById("workflow-edit-original-id");
    if (origIdEl) origIdEl.value = "";
    const idEl = document.getElementById("workflow-edit-id");
    if (idEl) {
      idEl.value = "";
      idEl.disabled = false;
    }
    const nameEl = document.getElementById("workflow-edit-name");
    if (nameEl) nameEl.value = "";
    this.setCategorySelection("workflow", "Generic");
    const descEl = document.getElementById("workflow-edit-desc");
    if (descEl) descEl.value = "";

    const tbody = document.getElementById("workflow-stages-tbody");
    if (tbody) {
      tbody.innerHTML = "";
      this.addWorkflowStageRow({ step: 1, name: "START_REQUEST", source_module: "Client", target_module: "Service", success_pattern: "", timeout_ms: 1000, description: "发起业务请求" });
      this.addWorkflowStageRow({ step: 2, name: "PROCESS_COMMIT", source_module: "Service", target_module: "Storage", success_pattern: "", timeout_ms: 3000, description: "处理并提交数据落盘" });
    }

    this.openModal("modal-ai-workflow-edit");
  },

  openEditWorkflowModal(index) {
    if (!this._currentKnowledgeData || !this._currentKnowledgeData.workflows) return;
    const wf = this._currentKnowledgeData.workflows[index];
    if (!wf) return;

    const titleEl = document.getElementById("modal-workflow-edit-title");
    if (titleEl) titleEl.textContent = `编辑业务流程状态机 (${wf.id || ''})`;
    const origIdEl = document.getElementById("workflow-edit-original-id");
    if (origIdEl) origIdEl.value = wf.id || "";
    const idEl = document.getElementById("workflow-edit-id");
    if (idEl) {
      idEl.value = wf.id || "";
      idEl.disabled = false;
    }
    const nameEl = document.getElementById("workflow-edit-name");
    if (nameEl) nameEl.value = wf.name || "";
    this.setCategorySelection("workflow", wf.storage_type || "Generic");
    const descEl = document.getElementById("workflow-edit-desc");
    if (descEl) descEl.value = wf.description || "";

    const tbody = document.getElementById("workflow-stages-tbody");
    if (tbody) {
      tbody.innerHTML = "";
      const stages = wf.stages || [];
      if (stages.length === 0) {
        this.addWorkflowStageRow();
      } else {
        stages.forEach(st => this.addWorkflowStageRow(st));
      }
    }

    this.openModal("modal-ai-workflow-edit");
  },

  addWorkflowStageRow(data) {
    const tbody = document.getElementById("workflow-stages-tbody");
    if (!tbody) return;
    const d = data || {};
    const tr = document.createElement("tr");
    tr.style.borderBottom = "1px solid var(--border-color)";
    tr.innerHTML = `
      <td class="stage-step-num" style="text-align: center; font-weight: bold; color: #38bdf8;">1</td>
      <td><input type="text" class="form-control stage-name" style="width: 100%; font-size: 11px; font-family: monospace;" placeholder="如 ALLOC_CHUNK" value="${this.escape(d.name || '')}" /></td>
      <td><input type="text" class="form-control stage-source" style="width: 100%; font-size: 11px;" placeholder="源模块" value="${this.escape(d.source_module || '')}" /></td>
      <td><input type="text" class="form-control stage-target" style="width: 100%; font-size: 11px;" placeholder="目标模块" value="${this.escape(d.target_module || '')}" /></td>
      <td><input type="text" class="form-control stage-pattern" style="width: 100%; font-size: 11px; font-family: monospace;" placeholder="正则特征" value="${this.escape(d.success_pattern || '')}" /></td>
      <td><input type="number" class="form-control stage-timeout" style="width: 100%; font-size: 11px;" placeholder="ms" value="${d.timeout_ms || ''}" /></td>
      <td><input type="text" class="form-control stage-desc" style="width: 100%; font-size: 11px;" placeholder="阶段说明" value="${this.escape(d.description || '')}" /></td>
      <td style="text-align: center; white-space: nowrap;">
        <button type="button" class="btn btn-xs" style="padding: 2px 5px; margin-right: 2px;" onclick="app.moveWorkflowStageRow(this, -1)" title="上移">⬆</button>
        <button type="button" class="btn btn-xs" style="padding: 2px 5px; margin-right: 2px;" onclick="app.moveWorkflowStageRow(this, 1)" title="下移">⬇</button>
        <button type="button" class="btn btn-danger btn-xs" style="padding: 2px 5px;" onclick="app.deleteWorkflowStageRow(this)" title="删除阶段">❌</button>
      </td>
    `;
    tbody.appendChild(tr);
    this.reindexWorkflowStages();
  },

  moveWorkflowStageRow(btn, direction) {
    const tr = btn.closest("tr");
    if (!tr) return;
    const tbody = tr.parentElement;
    if (!tbody) return;
    if (direction === -1) {
      const prev = tr.previousElementSibling;
      if (prev) tbody.insertBefore(tr, prev);
    } else if (direction === 1) {
      const next = tr.nextElementSibling;
      if (next) tbody.insertBefore(next, tr);
    }
    this.reindexWorkflowStages();
  },

  deleteWorkflowStageRow(btn) {
    const tr = btn.closest("tr");
    if (!tr) return;
    const tbody = tr.parentElement;
    tr.remove();
    this.reindexWorkflowStages();
    if (tbody && tbody.children.length === 0) {
      this.addWorkflowStageRow();
    }
  },

  reindexWorkflowStages() {
    const tbody = document.getElementById("workflow-stages-tbody");
    if (!tbody) return;
    const rows = tbody.querySelectorAll("tr");
    rows.forEach((row, i) => {
      const numCell = row.querySelector(".stage-step-num");
      if (numCell) numCell.textContent = i + 1;
    });
  },

  async submitWorkflowForm() {
    const id = (document.getElementById("workflow-edit-id").value || "").trim();
    const name = (document.getElementById("workflow-edit-name").value || "").trim();
    const storageType = (document.getElementById("workflow-edit-storage-type")?.value || "").trim();
    const description = (document.getElementById("workflow-edit-desc").value || "").trim();
    const origId = (document.getElementById("workflow-edit-original-id").value || "").trim();

    if (!id) {
      alert("流程唯一标识 (ID) 不能为空");
      return;
    }
    if (!name) {
      alert("流程名称不能为空");
      return;
    }
    if (!storageType) {
      alert("适用服务类型为必选项，请至少勾选一个已配置服务");
      return;
    }

    const tbody = document.getElementById("workflow-stages-tbody");
    const rows = tbody ? tbody.querySelectorAll("tr") : [];
    const stages = [];
    for (let i = 0; i < rows.length; i++) {
      const r = rows[i];
      const stageName = (r.querySelector(".stage-name").value || "").trim();
      if (!stageName) {
        alert(`第 ${i + 1} 个阶段的“阶段名称”不能为空`);
        return;
      }
      const sourceModule = (r.querySelector(".stage-source").value || "").trim();
      const targetModule = (r.querySelector(".stage-target").value || "").trim();
      const successPattern = (r.querySelector(".stage-pattern").value || "").trim();
      const timeoutVal = parseInt(r.querySelector(".stage-timeout").value, 10);
      const desc = (r.querySelector(".stage-desc").value || "").trim();

      stages.push({
        step: i + 1,
        name: stageName,
        source_module: sourceModule,
        target_module: targetModule,
        success_pattern: successPattern,
        timeout_ms: isNaN(timeoutVal) ? 0 : timeoutVal,
        description: desc
      });
    }

    if (stages.length === 0) {
      alert("业务流程必须至少包含一个执行阶段");
      return;
    }

    const newWorkflow = {
      id: id,
      name: name,
      storage_type: storageType,
      description: description,
      stages: stages
    };

    if (!this._currentKnowledgeData) this._currentKnowledgeData = {};
    if (!this._currentKnowledgeData.workflows) this._currentKnowledgeData.workflows = [];

    const workflowsList = [...this._currentKnowledgeData.workflows];
    const existingIndex = workflowsList.findIndex(w => (origId ? w.id === origId : w.id === id));
    if (existingIndex >= 0) {
      workflowsList[existingIndex] = newWorkflow;
    } else {
      workflowsList.push(newWorkflow);
    }

    const btn = document.getElementById("btn-save-workflow");
    if (btn) {
      btn.disabled = true;
      btn.textContent = "保存中...";
    }

    try {
      const res = await this.api("/api/ai/knowledge", "POST", { workflows: workflowsList });
      if (!res.ok) {
        throw new Error(await res.text());
      }
      this._currentKnowledgeData.workflows = workflowsList;
      this.renderAIWorkflows(workflowsList);
      this.updateKnowledgeBadges();
      this.closeModal("modal-ai-workflow-edit");
      this.showToast("业务流程状态机已成功保存", "success");
    } catch (e) {
      alert("保存失败: " + e.message);
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.textContent = "保存流程状态机";
      }
    }
  },

  async deleteWorkflow(index) {
    if (!this._currentKnowledgeData || !this._currentKnowledgeData.workflows) return;
    const wf = this._currentKnowledgeData.workflows[index];
    if (!wf) return;
    const ok = await this.confirmModal({
      title: "删除业务状态机流程",
      message: `确定要删除状态机流程【<strong style="color: #38bdf8;">${this.escape(wf.name || '')} (${this.escape(wf.id || '')})</strong>】吗？`,
      description: "⚠️ 警告：删除后 AI 将不再依此流程进行时序断裂点匹配与阶段超时根因推演。",
      type: "warning",
      confirmText: "确定删除",
      cancelText: "取消"
    });
    if (!ok) return;

    const workflowsList = this._currentKnowledgeData.workflows.filter((_, i) => i !== index);
    try {
      const res = await this.api("/api/ai/knowledge", "POST", { workflows: workflowsList });
      if (!res.ok) {
        throw new Error(await res.text());
      }
      this._currentKnowledgeData.workflows = workflowsList;
      this.renderAIWorkflows(workflowsList);
      this.updateKnowledgeBadges();
      this.toastSuccess("状态机流程已成功删除！");
    } catch (e) {
      alert("删除失败: " + e.message);
    }
  },

  onNoiseMatchTypeChange() {
    const mType = document.getElementById("noise-edit-match-type").value;
    const hint = document.getElementById("noise-pattern-hint");
    if (!hint) return;
    if (mType === "exact") hint.textContent = "✔ 纯哈希精准比对，O(1) 常数级纳秒响应";
    else if (mType === "template") hint.textContent = "✔ 聚类模板通配匹配，原生支持 Drain 提取的 <*> 动态变量，无需修改直接生效";
    else if (mType === "normalized") hint.textContent = "✔ 自动提取模板指纹，忽略数字/IP/ID，O(1) 微秒级响应";
    else if (mType === "contains") hint.textContent = "✔ AC 自动机流式子串搜索，单遍扫描与规则总数解耦";
    else if (mType === "prefix") hint.textContent = "✔ 日志行前缀快速匹配";
    else if (mType === "regex") hint.textContent = "⚠ 正则表达式兜底匹配，适合复杂自定义语法";
  },

  openAddNoiseModal(preload) {
    const titleEl = document.getElementById("modal-noise-edit-title");
    if (titleEl) titleEl.textContent = "新增误报抑制规则";
    const idEl = document.getElementById("noise-edit-id");
    if (idEl) idEl.value = "";
    const matchTypeEl = document.getElementById("noise-edit-match-type");
    if (matchTypeEl) {
      if (preload && preload.matchType) {
        matchTypeEl.value = preload.matchType;
      } else if (preload && preload.pattern && preload.pattern.includes("<*>")) {
        matchTypeEl.value = "template";
      } else {
        matchTypeEl.value = "exact";
      }
    }
    const fileEl = document.getElementById("noise-edit-filepath");
    if (fileEl) fileEl.value = (preload && preload.filePath) ? preload.filePath : "";
    const patternEl = document.getElementById("noise-edit-pattern");
    if (patternEl) patternEl.value = (preload && preload.pattern) ? preload.pattern : "";
    const initialStorage = (preload && preload.storageType) ? preload.storageType : "ALL";
    if (typeof this.setCategorySelection === "function") {
      this.setCategorySelection('noise', initialStorage);
    } else {
      const storageTypeEl = document.getElementById("noise-edit-storage-type");
      if (storageTypeEl) storageTypeEl.value = initialStorage;
    }
    const reasonEl = document.getElementById("noise-edit-reason");
    if (reasonEl) reasonEl.value = (preload && preload.reason) ? preload.reason : "已知良性日志";
    const enabledEl = document.getElementById("noise-edit-enabled");
    if (enabledEl) enabledEl.checked = true;

    // 权限检测与提示横幅
    const canDirect = (this.currentUser?.role === 'admin' || (typeof this.hasPermission === 'function' && this.hasPermission('noise:add')));
    const noticeEl = document.getElementById("noise-edit-perm-notice");
    const saveBtn = document.getElementById("btn-save-noise-rule");
    if (noticeEl) {
      if (canDirect) {
        noticeEl.innerHTML = `<div style="padding: 8px 12px; background: rgba(16, 185, 129, 0.12); border: 1px solid rgba(16, 185, 129, 0.3); border-radius: 6px; color: #10b981; display: flex; align-items: center; gap: 8px;">
          <span>🛡️</span>
          <span><strong>直接生效权限：</strong>您拥有直接添加/更新误报规则权限，保存后将直接注入生产规则库热加载生效。</span>
        </div>`;
      } else {
        noticeEl.innerHTML = `<div style="padding: 8px 12px; background: rgba(245, 158, 11, 0.12); border: 1px solid rgba(245, 158, 11, 0.3); border-radius: 6px; color: #f59e0b; display: flex; align-items: center; gap: 8px;">
          <span>📋</span>
          <span><strong>需管理员审核：</strong>您当前账户无直接修改生产规则库权限，提交后将生成<strong>待审核提案</strong>，经管理员审核批准后正式生效。</span>
        </div>`;
      }
    }
    if (saveBtn) {
      saveBtn.disabled = false;
      saveBtn.textContent = canDirect ? "直接保存生效" : "提交管理员审核";
    }

    this.onNoiseMatchTypeChange();
    this.openModal("modal-ai-noise-edit");
  },

  async submitNoiseRule() {
    const pattern = document.getElementById("noise-edit-pattern").value.trim();
    if (!pattern) {
      alert("误打日志匹配特征 (Pattern) 不能为空");
      return;
    }

    const id = document.getElementById("noise-edit-id").value.trim();
    const matchType = document.getElementById("noise-edit-match-type").value;
    const filePathPattern = document.getElementById("noise-edit-filepath").value.trim();
    const storageType = document.getElementById("noise-edit-storage-type").value.trim() || "ALL";
    const reason = document.getElementById("noise-edit-reason").value.trim();
    const enabled = document.getElementById("noise-edit-enabled").checked;

    // 重复误报规则拦截校验
    const existingList = (this._currentKnowledgeData && this._currentKnowledgeData.noise_rules) || this.cachedNoiseRules || [];
    const dup = existingList.find(r => {
      if (r.id === id) return false;
      const samePattern = (r.pattern || "").trim() === pattern;
      const sameFile = (r.file_path_pattern || "").trim() === filePathPattern;
      const sameStorage = typeof this.noiseCategoriesOverlap === "function"
        ? this.noiseCategoriesOverlap(r.storage_type || "ALL", storageType)
        : ((r.storage_type || "ALL").toUpperCase() === storageType.toUpperCase() || (r.storage_type || "ALL").toUpperCase() === "ALL" || storageType.toUpperCase() === "ALL");
      return samePattern && sameFile && sameStorage;
    });
    if (dup) {
      alert(`已存在相同匹配特征与作用范围的误报抑制规则 (ID: ${dup.id}, 服务: ${dup.storage_type || "ALL"})`);
      return;
    }

    const payload = {
      id,
      match_type: matchType,
      pattern,
      file_path_pattern: filePathPattern,
      storage_type: storageType,
      reason,
      enabled
    };

    const btn = document.getElementById("btn-save-noise-rule");
    const canDirect = (this.currentUser?.role === 'admin' || (typeof this.hasPermission === 'function' && this.hasPermission('noise:add')));
    btn.disabled = true;
    btn.textContent = canDirect ? "正在直接生效..." : "正在提交审核...";

    try {
      const res = await this.api("/api/ai/noise", "POST", payload);
      if (!res.ok) {
        throw new Error(await res.text());
      }
      const data = await res.json();
      this.closeModal("modal-ai-noise-edit");

      if (data.direct) {
        // 更新前端本地缓存
        if (data.rule) {
          if (!this._currentKnowledgeData) this._currentKnowledgeData = {};
          if (!this._currentKnowledgeData.noise_rules) this._currentKnowledgeData.noise_rules = [];
          const idx = this._currentKnowledgeData.noise_rules.findIndex(item => item.id === data.rule.id);
          if (idx >= 0) {
            this._currentKnowledgeData.noise_rules[idx] = data.rule;
          } else {
            this._currentKnowledgeData.noise_rules.push(data.rule);
          }
        }
        if (typeof this.loadNoiseRules === 'function') {
          this.loadNoiseRules();
        }
        if (typeof this.showToast === 'function') {
          this.showToast(data.message || "误报规则保存成功并已生效！", "success");
        } else {
          alert("✔ " + (data.message || "误报规则保存成功并已生效！"));
        }
      } else {
        // 需管理员审核的提案
        if (typeof this.loadNoiseProposals === 'function') {
          this.loadNoiseProposals();
        }
        if (typeof this.showToast === 'function') {
          this.showToast(data.message || "已为您提交误报屏蔽申请，待管理员审核通过后生效！", "info");
        } else {
          alert("📋 " + (data.message || "已为您提交误报屏蔽申请，待管理员审核通过后生效！"));
        }
      }
    } catch (e) {
      alert("保存规则失败: " + e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = canDirect ? "直接保存生效" : "提交管理员审核";
    }
  },

  async deleteNoiseRule(id, index) {
    if (!id) return;
    const ok = await this.confirmModal({
      title: "删除误报抑制规则",
      message: `确定要彻底删除该误报抑制规则吗？<br><code style="color: #f87171; font-weight: 600;">ID: ${this.escape(id)}</code>`,
      description: "⚠️ 警告：删除后此特征将立即重新参与系统故障诊断与突变告警！",
      type: "danger",
      confirmText: "确定删除",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/ai/noise?id=${encodeURIComponent(id)}`, "DELETE");
      if (!res.ok) throw new Error(await res.text());
      
      if (this._currentKnowledgeData && this._currentKnowledgeData.noise_rules) {
        this._currentKnowledgeData.noise_rules.splice(index, 1);
      }
      this.toastSuccess("误报抑制规则已彻底删除！");
      if (typeof this.loadNoiseRules === 'function') {
        this.loadNoiseRules();
      }
    } catch (e) {
      alert("删除失败: " + e.message);
    }
  },

  async exportNoiseRules() {
    try {
      const res = await this.api("/api/ai/noise/export");
      if (!res.ok) {
        const text = await res.text();
        alert("导出规则失败: " + (text || res.statusText));
        return;
      }
      const blob = await res.blob();
      const disposition = res.headers.get("Content-Disposition") || "";
      let filename = "noise_rules.csv";
      const match = disposition.match(/filename="?([^";]+)"?/);
      if (match && match[1]) {
        filename = match[1];
      }
      const url = window.URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.style.display = "none";
      a.href = url;
      a.download = filename;
      document.body.appendChild(a);
      a.click();
      window.URL.revokeObjectURL(url);
      document.body.removeChild(a);
    } catch (e) {
      // 兜底方案：尝试通过携带 token 参数的链接直接触发下载
      const tokenParam = this.token ? `?token=${encodeURIComponent(this.token)}` : "";
      const a = document.createElement("a");
      a.href = `/api/ai/noise/export${tokenParam}`;
      a.download = "noise_rules.csv";
      document.body.appendChild(a);
      a.click();
      document.body.removeChild(a);
    }
  },

  downloadNoiseTemplate() {
    return this.exportNoiseRules();
  },

  triggerNoiseFileImport() {
    const input = document.getElementById("input-noise-import-file");
    if (input) {
      input.value = "";
      input.click();
    }
  },

  async handleNoiseFileImport(event) {
    const file = event.target.files && event.target.files[0];
    if (!file) return;

    const ok = await this.confirmModal({
      title: "批量导入误报抑制规则",
      message: `确定要从文件【<strong style="color: #38bdf8;">${this.escape(file.name)}</strong>】批量导入误报抑制规则吗？`,
      description: "同特征规则将自动合并更新，已存在的冲突规则将安全去重并同步生效。",
      type: "info",
      confirmText: "确认导入",
      cancelText: "取消"
    });
    if (!ok) {
      event.target.value = "";
      return;
    }

    const formData = new FormData();
    formData.append("file", file);

    try {
      const res = await fetch("/api/ai/noise/import", {
        method: "POST",
        body: formData,
        headers: {
          "Authorization": "Bearer " + this.token
        }
      });
      if (!res.ok) {
        throw new Error(await res.text());
      }
      const data = await res.json();
      
      // 重新拉取最新知识库数据
      const knowRes = await this.api("/api/ai/knowledge");
      if (knowRes.ok) {
        this._currentKnowledgeData = await knowRes.json();
        const searchInput = document.getElementById("input-know-filter");
        const q = searchInput ? searchInput.value.trim() : "";
        this.filterKnowledgeContent(q);
        this.updateKnowledgeBadges();
      }
      this.loadNoiseRules();

      this.toastSuccess(data.message || `批量导入完成：新增 ${data.added_count || 0} 条，更新 ${data.updated_count || 0} 条，去重跳过 ${data.skipped_count || 0} 条规则！`);
    } catch (err) {
      alert("批量导入失败: " + err.message);
    } finally {
      event.target.value = "";
    }
  },

  async exportAIGlossary() {
    try {
      const res = await this.api("/api/ai/glossary/export");
      if (!res.ok) {
        const text = await res.text();
        alert("导出词典失败: " + (text || res.statusText));
        return;
      }
      const blob = await res.blob();
      const disposition = res.headers.get("Content-Disposition") || "";
      let filename = "ai_glossary.csv";
      const match = disposition.match(/filename="?([^";]+)"?/);
      if (match && match[1]) {
        filename = match[1];
      }
      const url = window.URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.style.display = "none";
      a.href = url;
      a.download = filename;
      document.body.appendChild(a);
      a.click();
      window.URL.revokeObjectURL(url);
      document.body.removeChild(a);
    } catch (e) {
      // 兜底方案：通过携带 token 参数的链接直接触发下载
      const tokenParam = this.token ? `?token=${encodeURIComponent(this.token)}` : "";
      const a = document.createElement("a");
      a.href = `/api/ai/glossary/export${tokenParam}`;
      a.download = "ai_glossary.csv";
      document.body.appendChild(a);
      a.click();
      document.body.removeChild(a);
    }
  },

  triggerGlossaryFileImport() {
    const input = document.getElementById("input-glossary-import-file");
    if (input) {
      input.value = "";
      input.click();
    }
  },

  async handleGlossaryFileImport(event) {
    const file = event.target.files && event.target.files[0];
    if (!file) return;

    const ok = await this.confirmModal({
      title: "批量导入专有术语词典",
      message: `确定要从文件【<strong style="color: #38bdf8;">${this.escape(file.name)}</strong>】批量导入专有术语词典吗？`,
      description: "同名术语将根据最新文件内容自动去重与合并覆盖。",
      type: "info",
      confirmText: "确认导入",
      cancelText: "取消"
    });
    if (!ok) {
      event.target.value = "";
      return;
    }

    const formData = new FormData();
    formData.append("file", file);

    try {
      const res = await fetch("/api/ai/glossary/import", {
        method: "POST",
        body: formData,
        headers: {
          "Authorization": "Bearer " + this.token
        }
      });
      if (!res.ok) {
        throw new Error(await res.text());
      }
      const data = await res.json();

      // 重新拉取最新知识库数据并刷新 UI 表格
      const knowRes = await this.api("/api/ai/knowledge");
      if (knowRes.ok) {
        this._currentKnowledgeData = await knowRes.json();
        const searchInput = document.getElementById("input-know-filter");
        const q = searchInput ? searchInput.value.trim() : "";
        this.filterKnowledgeContent(q);
        this.updateKnowledgeBadges();
      }

      alert("✔ " + (data.message || `批量导入完成：新增 ${data.added_count || 0} 条，更新 ${data.updated_count || 0} 条，去重跳过 ${data.skipped_count || 0} 条术语！`));
    } catch (err) {
      alert("批量导入失败: " + err.message);
    } finally {
      event.target.value = "";
    }
  },

  openAddGlossaryModal() {
    const titleEl = document.getElementById("modal-glossary-edit-title");
    if (titleEl) titleEl.textContent = "新增专有术语";
    const origEl = document.getElementById("glossary-edit-original-term");
    if (origEl) origEl.value = "";
    const termEl = document.getElementById("glossary-edit-term");
    if (termEl) {
      termEl.value = "";
      termEl.disabled = false;
    }
    const fnEl = document.getElementById("glossary-edit-fullname");
    if (fnEl) fnEl.value = "";
    const modEl = document.getElementById("glossary-edit-module");
    if (modEl) modEl.value = "";
    const defEl = document.getElementById("glossary-edit-definition");
    if (defEl) defEl.value = "";
    const impEl = document.getElementById("glossary-edit-impact");
    if (impEl) impEl.value = "";
    const patEl = document.getElementById("glossary-edit-patterns");
    if (patEl) patEl.value = "";
    this.setCategorySelection("glossary", "Generic");

    this.openModal("modal-ai-glossary-edit");
  },

  openEditGlossaryModal(index) {
    if (!this._currentKnowledgeData || !this._currentKnowledgeData.glossary) return;
    const t = this._currentKnowledgeData.glossary[index];
    if (!t) return;

    const titleEl = document.getElementById("modal-glossary-edit-title");
    if (titleEl) titleEl.textContent = `编辑专有术语 (${t.term})`;
    const origEl = document.getElementById("glossary-edit-original-term");
    if (origEl) origEl.value = t.term || "";
    const termEl = document.getElementById("glossary-edit-term");
    if (termEl) {
      termEl.value = t.term || "";
      termEl.disabled = false;
    }
    const fnEl = document.getElementById("glossary-edit-fullname");
    if (fnEl) fnEl.value = t.full_name || "";
    this.setCategorySelection("glossary", t.storage_type || "Generic");
    const modEl = document.getElementById("glossary-edit-module");
    if (modEl) modEl.value = t.module || "";
    const defEl = document.getElementById("glossary-edit-definition");
    if (defEl) defEl.value = t.definition || "";
    const impEl = document.getElementById("glossary-edit-impact");
    if (impEl) impEl.value = t.failure_impact || "";
    const patEl = document.getElementById("glossary-edit-patterns");
    if (patEl) patEl.value = (t.common_patterns && Array.isArray(t.common_patterns)) ? t.common_patterns.join(", ") : "";

    this.openModal("modal-ai-glossary-edit");
  },

  async submitGlossaryForm() {
    const term = (document.getElementById("glossary-edit-term").value || "").trim();
    const fullName = (document.getElementById("glossary-edit-fullname").value || "").trim();
    const storageType = (document.getElementById("glossary-edit-storage-type")?.value || "").trim();
    const module = (document.getElementById("glossary-edit-module").value || "").trim();
    const definition = (document.getElementById("glossary-edit-definition").value || "").trim();
    const failureImpact = (document.getElementById("glossary-edit-impact").value || "").trim();
    const patternsRaw = (document.getElementById("glossary-edit-patterns").value || "").trim();
    const origTerm = (document.getElementById("glossary-edit-original-term").value || "").trim();

    if (!term) {
      alert("术语或技术缩写 (Term) 不能为空");
      return;
    }
    if (!storageType) {
      alert("适用服务类型为必选项，请至少勾选一个已配置服务");
      return;
    }
    if (!definition) {
      alert("核心业务机理定义不能为空");
      return;
    }

    // 解析 patterns 关键词
    const commonPatterns = patternsRaw
      ? patternsRaw.split(/[,;\n，；]/).map(p => p.trim()).filter(p => p.length > 0)
      : [term];

    const newItem = {
      term: term,
      full_name: fullName,
      storage_type: storageType,
      module: module,
      definition: definition,
      failure_impact: failureImpact,
      common_patterns: commonPatterns
    };

    if (!this._currentKnowledgeData) this._currentKnowledgeData = {};
    if (!this._currentKnowledgeData.glossary) this._currentKnowledgeData.glossary = [];

    const list = this._currentKnowledgeData.glossary;
    const existingIndex = list.findIndex(item => (origTerm ? item.term === origTerm : item.term === term));
    if (existingIndex >= 0) {
      list[existingIndex] = newItem;
    } else {
      list.push(newItem);
    }

    const btn = document.getElementById("btn-save-glossary-term");
    if (btn) {
      btn.disabled = true;
      btn.textContent = "保存中...";
    }

    try {
      await this.saveGlossaryTerms(list);
      this.closeModal("modal-ai-glossary-edit");
      const searchInput = document.getElementById("input-know-filter");
      const q = searchInput ? searchInput.value.trim() : "";
      this.filterKnowledgeContent(q);
      this.updateKnowledgeBadges();
      this.showToast("专有术语已成功保存", "success");
    } catch (e) {
      alert("保存失败: " + e.message);
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.textContent = "保存术语";
      }
    }
  },

  async deleteGlossaryItem(index) {
    if (!this._currentKnowledgeData || !this._currentKnowledgeData.glossary) return;
    const item = this._currentKnowledgeData.glossary[index];
    if (!item) return;
    const ok = await this.confirmModal({
      title: "删除专有术语",
      message: `确定要删除专有术语【<strong style="color: #38bdf8;">${this.escape(item.term || '')}</strong>】吗？`,
      description: "删除后 AI 诊断将不再自动关联此专业术语的深层机理释义与排障指引。",
      type: "warning",
      confirmText: "确定删除",
      cancelText: "取消"
    });
    if (!ok) return;

    this._currentKnowledgeData.glossary.splice(index, 1);
    await this.saveGlossaryTerms(this._currentKnowledgeData.glossary);
    const searchInput = document.getElementById("input-know-filter");
    const q = searchInput ? searchInput.value.trim() : "";
    this.filterKnowledgeContent(q);
    this.updateKnowledgeBadges();
    this.toastSuccess("专有术语已成功删除！");
  },

  async saveGlossaryTerms(list) {
    try {
      const res = await this.api("/api/ai/knowledge", "POST", { glossary: list });
      if (!res.ok) throw new Error(await res.text());
      if (this._currentKnowledgeData) {
        this._currentKnowledgeData.glossary = list;
      }
    } catch (e) {
      alert("保存专有术语异常: " + e.message);
      throw e;
    }
  },

  async saveCurrentKnowledge() {
    try {
      const res = await this.api("/api/ai/knowledge", "POST", this._currentKnowledgeData);
      if (!res.ok) throw new Error(await res.text());
    } catch (e) {
      alert("保存知识库异常: " + e.message);
      throw e;
    }
  },

  // ================= AI 排障 Copilot 多轮交互 =================

  sendCopilotQuickMessage(archiveID, msg) {
    const input = document.getElementById("copilot-input-text");
    if (input) input.value = msg;
    this.submitCopilotMessage(archiveID);
  },

  async loadCopilotHistory(archiveID) {
    const listEl = document.getElementById("copilot-messages-list");
    if (!listEl) return;

    try {
      const res = await this.api(`/api/reports/ai-copilot/history?archive_id=${encodeURIComponent(archiveID)}`);
      if (!res.ok) return;
      const data = await res.json();
      if (!data.history || data.history.length === 0) {
        listEl.innerHTML = `<div style="color: var(--text-dim); text-align: center; font-size: 11px; padding: 10px;">💡 可点击上方快捷标签或在下方输入框向 AI 发问，深入下钻本次日志故障细节...</div>`;
        return;
      }

      listEl.innerHTML = data.history.map(msg => {
        const isUser = msg.role === "user";
        const roleBadge = isUser
          ? '<span style="color: #38bdf8; font-weight: bold;">🧑‍💻 您</span>'
          : '<span style="color: #4ade80; font-weight: bold;">🤖 AI Copilot</span>';
        const bgStyle = isUser
          ? 'background: rgba(56, 189, 248, 0.1); border-left: 3px solid #38bdf8;'
          : 'background: rgba(30, 41, 59, 0.8); border-left: 3px solid #4ade80;';
        const formatted = this.formatMarkdown(msg.content);
        return `
          <div style="${bgStyle} border-radius: 4px; padding: 8px 12px; font-size: 12px; line-height: 1.5;">
            <div style="font-size: 11px; margin-bottom: 4px; display: flex; justify-content: space-between;">
              ${roleBadge}
              <span style="color: var(--text-dim); font-size: 10px;">${new Date(msg.timestamp).toLocaleTimeString()}</span>
            </div>
            <div style="color: #f1f5f9;">${formatted}</div>
          </div>
        `;
      }).join("");

      listEl.scrollTop = listEl.scrollHeight;
    } catch (e) {
      console.warn("加载 Copilot 历史失败", e);
    }
  },

  stopCopilotMessage() {
    if (this.copilotAbortCtrl) {
      this.copilotAbortCtrl.abort();
      this.copilotAbortCtrl = null;
    }
    const stopBtn = document.getElementById("btn-copilot-stop");
    if (stopBtn) stopBtn.style.display = "none";
    const sendBtn = document.getElementById("btn-copilot-send");
    if (sendBtn) {
      sendBtn.disabled = false;
      sendBtn.innerHTML = "发送追问 🚀";
    }
  },

  async submitCopilotMessage(archiveID) {
    const input = document.getElementById("copilot-input-text");
    const sendBtn = document.getElementById("btn-copilot-send");
    const stopBtn = document.getElementById("btn-copilot-stop");
    const listEl = document.getElementById("copilot-messages-list");
    if (!input || !listEl) return;

    const userMsg = input.value.trim();
    if (!userMsg) return;

    if (this.copilotAbortCtrl) {
      this.copilotAbortCtrl.abort();
    }
    this.copilotAbortCtrl = new AbortController();

    input.value = "";
    if (sendBtn) {
      sendBtn.disabled = true;
      sendBtn.innerHTML = "⏳ 推演中...";
    }
    if (stopBtn) {
      stopBtn.style.display = "inline-flex";
    }

    // 1. 若当前是占位提示，先清空
    if (listEl.innerText.includes("💡 可点击上方快捷标签")) {
      listEl.innerHTML = "";
    }

    // 2. 渲染用户问题气泡
    const userBubble = document.createElement("div");
    userBubble.style.cssText = "background: rgba(56, 189, 248, 0.1); border-left: 3px solid #38bdf8; border-radius: 4px; padding: 8px 12px; font-size: 12px; line-height: 1.5;";
    userBubble.innerHTML = `
      <div style="font-size: 11px; margin-bottom: 4px; display: flex; justify-content: space-between;">
        <span style="color: #38bdf8; font-weight: bold;">🧑‍💻 您</span>
        <span style="color: var(--text-dim); font-size: 10px;">${new Date().toLocaleTimeString()}</span>
      </div>
      <div style="color: #f1f5f9;">${this.escape(userMsg)}</div>
    `;
    listEl.appendChild(userBubble);

    // 3. 渲染助手流式气泡容器
    const assistantBubble = document.createElement("div");
    assistantBubble.style.cssText = "background: rgba(30, 41, 59, 0.8); border-left: 3px solid #4ade80; border-radius: 4px; padding: 8px 12px; font-size: 12px; line-height: 1.5;";
    const contentSpan = document.createElement("div");
    contentSpan.style.color = "#f1f5f9";
    contentSpan.innerHTML = '<span class="ai-streaming-cursor" style="color: #4ade80;">正在调用排障知识图谱推演中...</span>';

    assistantBubble.innerHTML = `
      <div style="font-size: 11px; margin-bottom: 4px; display: flex; justify-content: space-between;">
        <span style="color: #4ade80; font-weight: bold;">🤖 AI Copilot</span>
        <span style="color: var(--text-dim); font-size: 10px;">${new Date().toLocaleTimeString()}</span>
      </div>
    `;
    assistantBubble.appendChild(contentSpan);
    listEl.appendChild(assistantBubble);
    listEl.scrollTop = listEl.scrollHeight;

    // 4. 发起 SSE 流式请求
    let answerBuffer = "";
    try {
      const token = localStorage.getItem("token") || "";
      const streamUrl = `/api/reports/ai-copilot/stream?archive_id=${encodeURIComponent(archiveID)}&message=${encodeURIComponent(userMsg)}&token=${encodeURIComponent(token)}`;
      const response = await fetch(streamUrl, {
        signal: this.copilotAbortCtrl.signal
      });
      if (!response.ok) {
        throw new Error(await response.text());
      }

      const reader = response.body.getReader();
      const decoder = new TextDecoder("utf-8");
      let partialLine = "";

      while (true) {
        const { done, value } = await reader.read();
        if (done) break;

        const text = decoder.decode(value, { stream: true });
        const lines = (partialLine + text).split("\n");
        partialLine = lines.pop();

        for (const line of lines) {
          const trimmed = line.trim();
          if (!trimmed || !trimmed.startsWith("data: ")) continue;
          const dataStr = trimmed.substring(6).trim();
          if (dataStr === "[DONE]") break;

          try {
            const ev = JSON.parse(dataStr);
            if (ev.type === "chunk" && ev.chunk) {
              answerBuffer += ev.chunk;
              contentSpan.innerHTML = this.formatMarkdown(answerBuffer) + '<span class="ai-streaming-cursor"></span>';
              listEl.scrollTop = listEl.scrollHeight;
            } else if (ev.type === "error") {
              answerBuffer += `\n> ❌ **回答错误**: ${this.escape(ev.error)}\n`;
              contentSpan.innerHTML = this.formatMarkdown(answerBuffer);
            } else if (ev.type === "done") {
              contentSpan.innerHTML = this.formatMarkdown(answerBuffer);
            }
          } catch (e) {
            // 非 JSON 数据
          }
        }
      }

      contentSpan.innerHTML = this.formatMarkdown(answerBuffer);
    } catch (err) {
      if (err.name === "AbortError") {
        if (answerBuffer && answerBuffer.trim()) {
          answerBuffer += `\n\n> ⚠️ **用户已停止生成**`;
          contentSpan.innerHTML = this.formatMarkdown(answerBuffer);
        } else {
          contentSpan.innerHTML = `<span style="color: #f59e0b;">⚠️ 用户已停止生成</span>`;
        }
      } else if (answerBuffer && answerBuffer.trim()) {
        answerBuffer += `\n\n> ⚠️ **网络连接异常中断**: ${this.escape(err.message)} (已为您保留已生成的输出内容)`;
        contentSpan.innerHTML = this.formatMarkdown(answerBuffer);
      } else {
        contentSpan.innerHTML = `<span style="color: #ef4444;">❌ 响应异常: ${this.escape(err.message)}</span>`;
      }
    } finally {
      this.copilotAbortCtrl = null;
      if (stopBtn) {
        stopBtn.style.display = "none";
      }
      if (sendBtn) {
        sendBtn.disabled = false;
        sendBtn.innerHTML = "发送追问 🚀";
      }
      listEl.scrollTop = listEl.scrollHeight;
    }
  },

  async clearCopilotHistory(archiveID) {
    const ok = await this.confirmModal({
      title: "清空 AI 会话历史",
      message: "确定要清空针对该归档日志的所有 AI Copilot 问答与追问历史吗？",
      description: "清空后本日志包对话记录将被永久清除，大模型上下文将重置为初始状态。",
      type: "warning",
      confirmText: "清空历史",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/reports/ai-copilot/history?archive_id=${encodeURIComponent(archiveID)}`, "DELETE");
      if (!res.ok) throw new Error(await res.text());
      const listEl = document.getElementById("copilot-messages-list");
      if (listEl) {
        listEl.innerHTML = `<div style="color: var(--text-dim); text-align: center; font-size: 11px; padding: 10px;">💡 可点击上方快捷标签或在下方输入框向 AI 发问，深入下钻本次日志故障细节...</div>`;
      }
      this.toastSuccess("AI 问答会话历史已清空！");
    } catch (e) {
      alert("清空会话失败: " + e.message);
    }
  },

  // ================= 单日志文件 AI 降噪深度推演 =================

  singleFileAIContext: null,

  triggerSingleFileAIDiagnosisFromSearch() {
    const archiveID = document.getElementById("search-archive-select")?.value || "";
    if (!archiveID) {
      alert("请先在检索面板中选择目标日志包");
      return;
    }

    const filePath = (document.getElementById("search-filepath")?.value || "").trim();
    if (!filePath) {
      alert("请在“限定文件路径”输入框中指定要分析的目标单文件相对路径 (例如: logs/node1.log 或 service.log)");
      const fpInput = document.getElementById("search-filepath");
      if (fpInput) fpInput.focus();
      return;
    }

    const level = (document.getElementById("search-level")?.value || "").trim();
    const targetLevels = (level && (level === "ERROR" || level === "WARN" || level === "FATAL")) ? level : "WARN,ERROR";

    this.openSingleFileAIModal(archiveID, filePath, targetLevels);
  },

  triggerSingleFileAIDiagnosisFromViewer() {
    if (!this.currentViewingFile || !this.currentViewingFile.archiveID || !this.currentViewingFile.relPath) {
      alert("当前尚未打开任何日志文件，请先在左侧文件树中点击选择文件");
      return;
    }

    this.openSingleFileAIModal(
      this.currentViewingFile.archiveID,
      this.currentViewingFile.relPath,
      "WARN,ERROR"
    );
  },

  getSingleFileAIRunStorageKey(archiveID, filePath) {
    const user = (this.currentUser && this.currentUser.username) || localStorage.getItem("username") || "default";
    return `single_file_ai_run_${user}_${archiveID || ""}_${filePath || ""}`;
  },

  updateSingleFileAIStageUI(stage, status, message) {
    const statusText = document.getElementById("single-ai-scan-status-text");
    if (!statusText) return;
    let stageLabel = "";
    switch (stage) {
      case "queue":
        stageLabel = "⏳ [排队准入]";
        break;
      case "transfer":
        stageLabel = "📦 [数据准备]";
        break;
      case "scan":
        stageLabel = "🔍 [特征过滤]";
        break;
      case "model":
        stageLabel = "🧠 [模型推演]";
        break;
      case "verify":
        stageLabel = "🛡️ [引用核查]";
        break;
      case "done":
        switch (status) {
          case "completed":
            stageLabel = "✅ [推演完成]";
            break;
          case "partial":
            stageLabel = "⚠️ [完成(含部分警告)]";
            break;
          case "cancelled":
            stageLabel = "⏹ [已取消]";
            break;
          case "failed":
            stageLabel = "❌ [推演失败]";
            break;
          case "interrupted":
            stageLabel = "⚠️ [服务中断]";
            break;
          default:
            stageLabel = "✅ [推演完成]";
        }
        break;
      default:
        stageLabel = stage ? `[${stage}]` : "";
    }
    const detail = message ? `: ${message}` : "";
    statusText.innerText = `${stageLabel}${detail}`;
  },

  scheduleSingleFileAIBatchRender() {
    if (this.singleFileAIRenderTimer) return;
    this.singleFileAIRenderTimer = setTimeout(() => {
      this.singleFileAIRenderTimer = null;
      this.flushSingleFileAIBatchRender();
    }, 100);
  },

  flushSingleFileAIBatchRender() {
    if (this.singleFileAIRenderTimer) {
      clearTimeout(this.singleFileAIRenderTimer);
      this.singleFileAIRenderTimer = null;
    }

    const buffer = (this.singleFileAIContext && this.singleFileAIContext.buffer) || "";
    const liveReportEl = document.getElementById("single-ai-live-report-body");
    const liveThinkBox = document.getElementById("single-ai-live-think-box");
    const liveThinkContent = document.getElementById("single-ai-live-think-content");
    const liveCharsCount = document.getElementById("single-ai-live-chars-count");
    const contentEl = document.getElementById("single-ai-content");

    if (liveCharsCount) {
      liveCharsCount.innerText = `已输出 ${buffer.length.toLocaleString()} 字符`;
    }

    if (liveReportEl) {
      let thinkText = "";
      let reportMarkdown = buffer;

      if (buffer.includes("<think>")) {
        const thinkEndIdx = buffer.lastIndexOf("</think>");
        if (thinkEndIdx !== -1) {
          const thinkMatches = buffer.match(/<think>([\s\S]*?)<\/think>/g);
          if (thinkMatches && thinkMatches.length > 0) {
            thinkText = thinkMatches.map(m => m.replace(/<\/?think>/g, "").trim()).filter(Boolean).join("\n\n---\n\n");
          }
          reportMarkdown = buffer.substring(thinkEndIdx + 8).trimStart();
        } else {
          const thinkStartIdx = buffer.indexOf("<think>");
          thinkText = buffer.substring(thinkStartIdx + 7).trimStart();
          reportMarkdown = buffer.substring(0, thinkStartIdx).trim();
        }
      }

      if (liveThinkBox && liveThinkContent) {
        if (thinkText.trim()) {
          liveThinkBox.style.display = "block";
          liveThinkContent.innerText = thinkText;
          liveThinkContent.scrollTop = liveThinkContent.scrollHeight;
        }
      }

      if (reportMarkdown.trim()) {
        liveReportEl.innerHTML = this.formatMarkdown(reportMarkdown) + '<span class="ai-streaming-cursor"></span>';
      } else if (!thinkText.trim()) {
        liveReportEl.innerHTML = '<span class="ai-streaming-cursor"></span>';
      } else {
        liveReportEl.innerHTML = '<div style="color: var(--text-dim); font-size: 12px; font-style: italic; padding: 6px 0;">🧠 正在深度逻辑思考中，即将输出最终排障推演结论...</div><span class="ai-streaming-cursor"></span>';
      }

      if (contentEl) {
        contentEl.scrollTop = contentEl.scrollHeight;
      }
    } else if (contentEl && !this.singleFileAIContext?.isExternal && buffer) {
      contentEl.innerHTML = this.formatMarkdown(buffer) + '<span class="ai-streaming-cursor"></span>';
      contentEl.scrollTop = contentEl.scrollHeight;
    }
  },

  applySingleFileAIRunSnapshot(snap) {
    if (!snap) return;
    this.singleFileAIActiveRunID = snap.run_id;

    const startToolbarBtn = document.getElementById("btn-single-ai-start-toolbar");
    const stopToolbarBtn = document.getElementById("btn-single-ai-stop-toolbar");
    const stopFooterBtn = document.getElementById("btn-single-ai-stop-footer");
    const retryBtn = document.getElementById("btn-single-ai-retry");
    const statusText = document.getElementById("single-ai-scan-status-text");
    const modelBadge = document.getElementById("single-ai-model-badge");
    const contentEl = document.getElementById("single-ai-content");
    const actionsCard = document.getElementById("single-ai-actions-card");
    const actionsList = document.getElementById("single-ai-actions-list");
    const footerInfo = document.getElementById("single-ai-footer-info");
    const cacheBadge = document.getElementById("single-ai-cache-badge");
    const citationBadge = document.getElementById("single-ai-citation-badge");
    const ruleOutdatedAlert = document.getElementById("single-ai-rule-outdated-alert");

    const statTotal = document.getElementById("single-ai-stat-total");
    const statWarnError = document.getElementById("single-ai-stat-warn-error");
    const statSuppressed = document.getElementById("single-ai-stat-suppressed");
    const statRate = document.getElementById("single-ai-stat-rate");
    const statKnownFaults = document.getElementById("single-ai-stat-known-faults");
    const statClusters = document.getElementById("single-ai-stat-clusters");
    const statDuration = document.getElementById("single-ai-stat-duration");

    const isTerminal = ["completed", "partial", "cancelled", "failed", "interrupted"].includes(snap.status);

    if (modelBadge && (snap.model || snap.provider)) {
      modelBadge.innerText = `${snap.model || "default"} (${snap.provider || "ollama"})`;
    }

    // 统计面板更新
    const s = snap.stats || (snap.result && snap.result.stats);
    if (s) {
      const totalLines = s.totalLines ?? s.total_lines_scanned ?? 0;
      const matchedWarnError = s.matchedWarnError ?? s.matched_level_lines ?? 0;
      const suppressedNoise = s.suppressedNoise ?? s.suppressed_noises ?? 0;
      const knownFaults = s.matchedKnownFault ?? s.matched_known_faults ?? 0;
      const clusterCount = s.clusterCount ?? s.filtered_core_lines ?? 0;
      const scanDurationMs = s.scanDurationMs ?? s.duration_ms ?? 0;
      const noiseRate = s.noise_suppression_rate !== undefined
        ? s.noise_suppression_rate.toFixed(1) + "%"
        : (matchedWarnError > 0 ? ((suppressedNoise / matchedWarnError) * 100).toFixed(1) + "%" : "0.0%");

      if (statTotal) statTotal.innerText = totalLines.toLocaleString();
      if (statWarnError) statWarnError.innerText = matchedWarnError.toLocaleString();
      if (statSuppressed) statSuppressed.innerText = suppressedNoise.toLocaleString();
      if (statRate) statRate.innerText = noiseRate;
      if (statKnownFaults) statKnownFaults.innerText = knownFaults.toLocaleString();
      if (statClusters) {
        if (s.total_clusters && s.total_clusters > 0) {
          statClusters.innerText = `${s.selected_clusters || s.total_clusters} / ${s.total_clusters}`;
          statClusters.title = `检出 ${s.total_clusters} 类聚类模式，精选送入大模型 ${s.selected_clusters || s.total_clusters} 类${s.omitted_clusters ? `，预算截断省略 ${s.omitted_clusters} 类` : ''}`;
        } else {
          statClusters.innerText = clusterCount.toLocaleString();
        }
      }
      if (statDuration) {
        statDuration.innerText = `${scanDurationMs} ms`;
        if (s.is_p95_approx) {
          statDuration.title = `扫描耗时: ${scanDurationMs} ms (含 P95 近似抽样标记)`;
        }
      }

      if (s.from_cache && cacheBadge) cacheBadge.style.display = "inline-flex";
      if (s.rule_outdated && ruleOutdatedAlert) ruleOutdatedAlert.style.display = "inline-flex";
      if (s.saliency_info_events && s.saliency_info_events.length > 0) {
        this.renderSingleAISaliencyEvents(s.saliency_info_events);
      }
    }

    // 聚类事件更新
    const events = snap.events || (snap.result && snap.result.events);
    if (Array.isArray(events) && events.length > 0) {
      this.singleFileAIContext.events = events;
      this.renderSingleFileEvents(events);
    }

    // 跨节点 Agent 探索链更新
    const traces = (snap.result && snap.result.agent_traces) || snap.agent_traces;
    if (Array.isArray(traces) && traces.length > 0) {
      this.renderSingleAiAgentTraces(traces);
    }

    // 覆盖度与警告
    const warnings = snap.coverage_warnings || (snap.result && snap.result.coverage_warnings);
    if (Array.isArray(warnings) && warnings.length > 0 && statusText) {
      statusText.title = warnings.join(" | ");
    }

    // 引用确凿率
    const citRep = snap.result && snap.result.citation_report;
    if (citRep && citationBadge) {
      citationBadge.style.display = "inline-flex";
      if (citRep.accuracy_rate >= 90) {
        citationBadge.className = "badge badge-success";
        citationBadge.style.background = "rgba(16, 185, 129, 0.15)";
        citationBadge.style.color = "#10b981";
        citationBadge.style.border = "1px solid rgba(16, 185, 129, 0.3)";
        citationBadge.innerHTML = `🎯 引用行号: ${citRep.accuracy_rate}% 确凿 (${citRep.valid_citations}/${citRep.total_citations}) (日志证据索引定位)`;
      } else {
        citationBadge.className = "badge badge-warning";
        citationBadge.style.background = "rgba(245, 158, 11, 0.15)";
        citationBadge.style.color = "#f59e0b";
        citationBadge.style.border = "1px solid rgba(245, 158, 11, 0.3)";
        citationBadge.innerHTML = `⚠️ 引用行号: ${citRep.accuracy_rate}% 确凿 (检出虚构并标记)`;
      }
      citationBadge.title = `引用总计 ${citRep.total_citations} 处，确凿定位 ${citRep.valid_citations} 处 (静默纠偏 ${citRep.corrected_citations} 处)，疑似虚构 ${citRep.hallucinated_citations} 处。说明：行号引用仅作为原始日志索引定位参考，非确定性事实真理。`;
    }

    // 建议排障操作
    if (snap.result && snap.result.suggested_actions && snap.result.suggested_actions.length > 0 && actionsCard && actionsList) {
      actionsCard.style.display = "block";
      actionsList.innerHTML = snap.result.suggested_actions.map((act, idx) => `
        <div style="display: flex; align-items: flex-start; gap: 8px; font-size: 12px; color: var(--text-primary); padding: 4px 0;">
          <span style="color: #10b981; font-weight: 700;">${idx + 1}.</span>
          <span>${this.escape(act)}</span>
        </div>
      `).join("");
    }

    // 报告内容
    if (snap.result) {
      const content = snap.result.final_content || snap.result.content || (snap.result.ai_analysis && snap.result.ai_analysis.raw_markdown) || "";
      this.singleFileAIContext.finalContent = content;
      this.singleFileAIContext.buffer = content;
      if (contentEl && content) {
        contentEl.innerHTML = this.formatMarkdown(content);
      }
    } else if (snap.live_content && contentEl) {
      this.singleFileAIContext.finalContent = snap.live_content;
      this.singleFileAIContext.buffer = snap.live_content;
      contentEl.innerHTML = this.formatMarkdown(snap.live_content);
    } else if (snap.error && contentEl) {
      contentEl.innerHTML = `
        <div style="padding: 16px; border-radius: 6px; background: rgba(239, 68, 68, 0.1); border: 1px solid rgba(239, 68, 68, 0.4); color: #fca5a5; margin: 10px 0;">
          <div style="font-weight: 700; font-size: 14px; margin-bottom: 8px;">❌ 大模型推理失败</div>
          <div style="font-size: 13px; line-height: 1.6; word-break: break-all;">${this.escape(snap.error)}</div>
        </div>
      `;
    }

    // 系统提示词与原始响应定位排查视窗 (默认折叠)
    const systemPrompt = (snap.result && snap.result.system_prompt) || snap.system_prompt || (this.singleFileAIContext?.llmInfo && this.singleFileAIContext.llmInfo.system_prompt) || (this.singleFileAIContext && this.singleFileAIContext.systemPrompt) || "";
    const promptText = (snap.result && snap.result.prompt) || snap.prompt || (this.singleFileAIContext?.llmInfo && this.singleFileAIContext.llmInfo.prompt) || (this.singleFileAIContext && this.singleFileAIContext.prompt) || "";
    const rawResponse = (snap.result && (snap.result.raw_response || (snap.result.ai_analysis && snap.result.ai_analysis.raw_markdown))) || snap.raw_response || (this.singleFileAIContext && (this.singleFileAIContext.rawResponse || this.singleFileAIContext.buffer)) || "";
    const modelName = snap.model || (this.singleFileAIContext?.llmInfo && this.singleFileAIContext.llmInfo.model) || (snap.result && snap.result.ai_analysis && snap.result.ai_analysis.model_name) || "AI 推理模型";

    if (this.singleFileAIContext) {
      this.singleFileAIContext.systemPrompt = systemPrompt;
      this.singleFileAIContext.prompt = promptText;
      this.singleFileAIContext.rawResponse = rawResponse;
    }

    if (snap.result || (isTerminal && (systemPrompt || rawResponse || promptText))) {
      this.renderSingleAIDebugDetails(systemPrompt, rawResponse, promptText, modelName);
    } else {
      const debugWrapper = document.getElementById("single-ai-debug-wrapper");
      if (debugWrapper) debugWrapper.style.display = "none";
    }

    // 阶段与状态标签
    this.updateSingleFileAIStageUI(snap.stage, snap.status, snap.status_message || snap.error);

    // 底部信息栏
    if (footerInfo) {
      const cacheInfo = (snap.result && snap.result.from_cache) ? " | ⚡ 命中本地二级缓存" : "";
      footerInfo.innerText = `状态: ${snap.status} | 阶段: ${snap.stage} | 模型: ${snap.model || "default"}${cacheInfo}`;
    }

    // 按钮状态切换
    if (isTerminal) {
      if (stopToolbarBtn) stopToolbarBtn.style.display = "none";
      if (stopFooterBtn) stopFooterBtn.style.display = "none";
      if (startToolbarBtn) {
        startToolbarBtn.disabled = false;
        startToolbarBtn.innerHTML = "⚡ 重新分析";
        startToolbarBtn.style.display = "inline-flex";
      }
      if (retryBtn) {
        retryBtn.disabled = false;
        retryBtn.innerHTML = "🔄 重新推演";
        retryBtn.style.display = "inline-flex";
      }
    } else {
      if (stopToolbarBtn) stopToolbarBtn.style.display = "inline-flex";
      if (stopFooterBtn) stopFooterBtn.style.display = "inline-flex";
      if (startToolbarBtn) {
        startToolbarBtn.disabled = true;
        startToolbarBtn.innerHTML = "⏳ 分析中...";
      }
      if (retryBtn) {
        retryBtn.disabled = true;
        retryBtn.innerHTML = "⏳ 推演中...";
      }
    }
  },

  async restoreSingleFileAIRun(archiveID, filePath, runID) {
    const storageKey = this.getSingleFileAIRunStorageKey(archiveID, filePath);
    const token = this.token || localStorage.getItem("auth_token") || localStorage.getItem("token") || "";
    try {
      const res = await fetch(`/api/reports/ai-single-file/runs/${encodeURIComponent(runID)}`, {
        headers: {
          "Authorization": token ? `Bearer ${token}` : ""
        }
      });
      if (res.status === 401 || res.status === 403) {
        sessionStorage.removeItem(storageKey);
        const statusText = document.getElementById("single-ai-scan-status-text");
        if (statusText) statusText.innerText = "无权访问此历史任务或权限已撤销";
        this.detectAndFillSingleFileTimerange(archiveID, filePath);
        return;
      }
      if (!res.ok) {
        sessionStorage.removeItem(storageKey);
        this.detectAndFillSingleFileTimerange(archiveID, filePath);
        return;
      }
      const snap = await res.json();
      this.singleFileAIActiveRunID = snap.run_id;
      this.applySingleFileAIRunSnapshot(snap);

      if (snap.status === "queued" || snap.status === "running") {
        this.subscribeSingleFileAIRun(snap.run_id, 0);
      }
    } catch (e) {
      console.warn("恢复单文件推演作业失败:", e);
      sessionStorage.removeItem(storageKey);
      this.detectAndFillSingleFileTimerange(archiveID, filePath);
    }
  },

  triggerSingleFileAIDiagnosis(archiveID, filePath, levels = "WARN,ERROR", options = null) {
    this.openSingleFileAIModal(archiveID, filePath, levels, options);
  },

  async openSingleFileAIModal(archiveID, filePath, levels = "WARN,ERROR", options = null) {
    // 检查是否已有相同文件的分析上下文（分析报告已出或聚类已出），且未要求强制重置
    const isSameFile = this.singleFileAIContext &&
      this.singleFileAIContext.archiveID === archiveID &&
      this.singleFileAIContext.filePath === filePath;
    const hasExistingAnalysis = isSameFile && (
      (this.singleFileAIContext.events && this.singleFileAIContext.events.length > 0) ||
      this.singleFileAIContext.buffer ||
      this.singleFileAIContext.finalContent ||
      this.singleFileAIContext.result
    );

    if (hasExistingAnalysis && (!options || !options.forceReset)) {
      // 保持当前所有分析报告与 DOM 渲染内容不变，直接唤起并置顶
      const modal = document.getElementById("modal-single-file-ai");
      if (modal) {
        modal.classList.add("maximized");
      }
      this.checkAndApplyDensityMode();
      this.initDensityResizeObserver();
      this.openModal("modal-single-file-ai");
      return;
    }

    const startInput = document.getElementById("single-ai-filter-start");
    const endInput = document.getElementById("single-ai-filter-end");
    const tailInput = document.getElementById("single-ai-filter-tail");

    if (startInput) {
      if (options && options.startTime !== undefined) {
        startInput.value = options.startTime;
      } else {
        startInput.value = "";
        startInput.placeholder = "正在探测起始时间...";
      }
    }
    if (endInput) {
      if (options && options.endTime !== undefined) {
        endInput.value = options.endTime;
      } else {
        endInput.value = "";
        endInput.placeholder = "正在探测结束时间...";
      }
    }
    if (tailInput && options && options.tailLines !== undefined) {
      tailInput.value = options.tailLines;
    }

    const currentOpts = {
      startTime: (startInput?.value || "").trim(),
      endTime: (endInput?.value || "").trim(),
      tailLines: (tailInput?.value || "0").trim()
    };

    this.singleFileAIContext = {
      archiveID,
      filePath,
      levels,
      options: currentOpts,
      events: [],
      chatHistory: [],
      buffer: "",
      stats: null,
      result: null,
      isExternal: false,
      llmInfo: null,
      startTime: Date.now(),
      finalContent: "",
    };

    const modal = document.getElementById("modal-single-file-ai");
    if (modal) {
      modal.classList.add("maximized");
      const icon = document.getElementById("icon-single-ai-maximize");
      if (icon) icon.textContent = "🗗";
      const btn = document.getElementById("btn-single-ai-maximize");
      if (btn) btn.title = "还原窗口大小 (支持双击标题栏切换)";
    }

    this.openModal("modal-single-file-ai");
    this.checkAndApplyDensityMode();
    this.initDensityResizeObserver();
    this.switchSingleAITab("report");
    this.loadSingleFileChatHistory(archiveID, filePath);

    // 更新界面初始元素
    const pathBadge = document.getElementById("single-ai-file-path-badge");
    if (pathBadge) {
      pathBadge.innerText = filePath;
      pathBadge.title = filePath;
    }

    const statTotal = document.getElementById("single-ai-stat-total");
    const statWarnError = document.getElementById("single-ai-stat-warn-error");
    const statSuppressed = document.getElementById("single-ai-stat-suppressed");
    const statRate = document.getElementById("single-ai-stat-rate");
    const statClusters = document.getElementById("single-ai-stat-clusters");
    const statDuration = document.getElementById("single-ai-stat-duration");
    const statusText = document.getElementById("single-ai-scan-status-text");
    const modelBadge = document.getElementById("single-ai-model-badge");
    const contentEl = document.getElementById("single-ai-content");
    const actionsCard = document.getElementById("single-ai-actions-card");
    const actionsList = document.getElementById("single-ai-actions-list");
    const startToolbarBtn = document.getElementById("btn-single-ai-start-toolbar");
    const retryBtn = document.getElementById("btn-single-ai-retry");
    const footerInfo = document.getElementById("single-ai-footer-info");
    const cacheBadge = document.getElementById("single-ai-cache-badge");
    const citationBadge = document.getElementById("single-ai-citation-badge");
    const ruleOutdatedAlert = document.getElementById("single-ai-rule-outdated-alert");
    if (cacheBadge) cacheBadge.style.display = "none";
    if (citationBadge) citationBadge.style.display = "none";
    if (ruleOutdatedAlert) ruleOutdatedAlert.style.display = "none";

    // 重置聚类事件区域与 Copilot 对话
    const eventsCard = document.getElementById("single-ai-events-card");
    const eventsCount = document.getElementById("single-ai-events-count");
    const eventsList = document.getElementById("single-ai-events-list");
    if (eventsCard) eventsCard.style.display = "";
    if (eventsCount) eventsCount.innerText = "0";
    if (eventsList) eventsList.innerHTML = "";
    const searchInput = document.getElementById("single-ai-events-search");
    if (searchInput) searchInput.value = "";
    const clearBtn = document.getElementById("btn-clear-single-ai-search");
    if (clearBtn) clearBtn.style.display = "none";
    const filterBadge = document.getElementById("single-ai-events-filter-badge");
    if (filterBadge) filterBadge.style.display = "none";

    const jumpPill = document.getElementById("single-ai-cluster-jump-pill");
    if (jumpPill) jumpPill.style.display = "none";
    const bridge = document.getElementById("single-ai-evidence-bridge");
    if (bridge) bridge.style.display = "none";
    const tabClusterBadge = document.getElementById("single-ai-tab-cluster-count");
    if (tabClusterBadge) tabClusterBadge.innerText = "0";
    const jumpClusterCount = document.getElementById("single-ai-jump-cluster-count");
    if (jumpClusterCount) jumpClusterCount.innerText = "0";
    const bridgeClusterCount = document.getElementById("bridge-cluster-count");
    if (bridgeClusterCount) bridgeClusterCount.innerText = "0";

    const saliencyContainer = document.getElementById("single-ai-saliency-container");
    const saliencyCount = document.getElementById("single-ai-saliency-count");
    const saliencyList = document.getElementById("single-ai-saliency-list");
    const saliencyToggle = document.getElementById("single-ai-saliency-toggle-icon");
    if (saliencyContainer) saliencyContainer.style.display = "none";
    if (saliencyCount) saliencyCount.innerText = "0";
    if (saliencyList) {
      saliencyList.innerHTML = "";
      saliencyList.style.display = "none";
    }
    if (saliencyToggle) saliencyToggle.innerText = "▶ 点击展开";

    this.initSingleAIEventsResizer();

    const chatMessages = document.getElementById("single-ai-chat-messages");
    if (chatMessages) {
      chatMessages.innerHTML = `<div style="color: var(--text-dim); text-align: center; padding: 16px 0;">报告生成后，可在此向 AI 追问具体细节或排障命令</div>`;
    }
    const turnBadge = document.getElementById("single-ai-chat-turn-badge");
    if (turnBadge) {
      turnBadge.innerText = "已记忆 0 轮";
    }

    if (statTotal) statTotal.innerText = "0";
    if (statWarnError) statWarnError.innerText = "0";
    if (statSuppressed) statSuppressed.innerText = "0";
    if (statRate) statRate.innerText = "0.0%";
    if (statClusters) statClusters.innerText = "0";
    if (statDuration) statDuration.innerText = "0 ms";

    this.refreshEffectiveAIModel();
    if (actionsCard) actionsCard.style.display = "none";
    if (actionsList) actionsList.innerHTML = "";
    if (footerInfo) footerInfo.innerText = "";
    if (startToolbarBtn) {
      startToolbarBtn.disabled = false;
      startToolbarBtn.innerHTML = "🚀 开始分析";
      startToolbarBtn.style.display = "inline-flex";
    }
    const stopToolbarBtn = document.getElementById("btn-single-ai-stop-toolbar");
    if (stopToolbarBtn) stopToolbarBtn.style.display = "none";
    const stopFooterBtn = document.getElementById("btn-single-ai-stop-footer");
    if (stopFooterBtn) stopFooterBtn.style.display = "none";
    if (retryBtn) {
      retryBtn.disabled = false;
      retryBtn.innerHTML = "🚀 开始分析";
      retryBtn.style.display = "inline-flex";
    }

    if (contentEl) {
      contentEl.innerHTML = `
        <div id="single-ai-ready-placeholder" style="text-align: center; padding: 48px 20px; color: var(--text-secondary);">
          <div style="font-size: 36px; margin-bottom: 12px;">🤖</div>
          <h4 style="margin: 0 0 8px 0; color: var(--text-primary); font-size: 16px; font-weight: 600;">单日志文件 AI 智能降噪与根因推演已就绪</h4>
          <p style="font-size: 12px; color: var(--text-dim); max-width: 600px; margin: 0 auto 18px auto; line-height: 1.6;">
            已为您自动探测并预填日志首尾时间戳。请在上方检查采样深度与时间窗口配置，确认无误后点击下方或工具栏的【🚀 开始分析】执行深度推演。
          </p>
          <button type="button" class="btn btn-primary" onclick="app.executeSingleFileAIAnalysis()" style="padding: 7px 22px; font-size: 13px; font-weight: 600; background: linear-gradient(135deg, #6366f1, #8b5cf6); border: none; box-shadow: 0 4px 12px rgba(99, 102, 241, 0.3);">
            🚀 开始分析
          </button>
        </div>
      `;
    }

    const debugWrapper = document.getElementById("single-ai-debug-wrapper");
    if (debugWrapper) {
      debugWrapper.style.display = "none";
      debugWrapper.innerHTML = "";
    }

    const storageKey = this.getSingleFileAIRunStorageKey(archiveID, filePath);
    if (options && options.forceReset) {
      sessionStorage.removeItem(storageKey);
    }
    const savedRunID = (!options || !options.forceReset) ? sessionStorage.getItem(storageKey) : null;
    if (savedRunID) {
      if (statusText) statusText.innerText = "⏱️ 正在尝试恢复已有推演作业状态...";
      this.restoreSingleFileAIRun(archiveID, filePath, savedRunID);
    } else {
      // 若未显式指定起止时间，自动探测并预填日志文件的起止时间
      if (!options || (!options.startTime && !options.endTime)) {
        if (startInput) startInput.value = "";
        if (endInput) endInput.value = "";
        if (statusText) statusText.innerText = "⏱️ 正在探测日志起止时间...";
        this.detectAndFillSingleFileTimerange(archiveID, filePath);
      } else {
        if (statusText) statusText.innerText = "已就绪，请核对采样窗口后点击【开始分析】";
      }
    }
  },

  async detectAndFillSingleFileTimerange(archiveID, filePath) {
    const statusText = document.getElementById("single-ai-scan-status-text");
    const startInput = document.getElementById("single-ai-filter-start");
    const endInput = document.getElementById("single-ai-filter-end");
    try {
      const res = await this.api(`/api/archives/${encodeURIComponent(archiveID)}/file-timerange?file=${encodeURIComponent(filePath)}`);
      if (!res.ok) throw new Error(await res.text());
      const data = await res.json();
      const ctx = this.singleFileAIContext;
      const isMatchingCtx = ctx && ctx.archiveID === archiveID &&
        (ctx.filePath === filePath || ctx.filePath.endsWith(filePath) || filePath.endsWith(ctx.filePath));
      if (isMatchingCtx) {
        if (data.start_time && startInput) {
          startInput.value = data.start_time;
          if (ctx.options) ctx.options.startTime = data.start_time;
        }
        if (data.end_time && endInput) {
          endInput.value = data.end_time;
          if (ctx.options) ctx.options.endTime = data.end_time;
        }
        if (startInput) startInput.placeholder = "YYYY-MM-DD HH:mm:ss";
        if (endInput) endInput.placeholder = "YYYY-MM-DD HH:mm:ss";

        if (statusText) {
          if (data.start_time && data.end_time) {
            statusText.innerText = `已就绪：已自动填充日志起止时间 (${data.start_time} 至 ${data.end_time})，点击【开始分析】启动推演`;
          } else if (data.start_time || data.end_time) {
            statusText.innerText = `已就绪：仅探测到部分时间戳，请核对后点击【开始分析】启动推演`;
          } else {
            statusText.innerText = `已就绪：未在首尾探测到标准时间戳，请手动输入或点击【开始分析】`;
          }
        }
      }
    } catch (e) {
      console.warn("探测单文件起止时间失败:", e);
      if (startInput) startInput.placeholder = "YYYY-MM-DD HH:mm:ss";
      if (endInput) endInput.placeholder = "YYYY-MM-DD HH:mm:ss";
      const ctx = this.singleFileAIContext;
      const isMatchingCtx = ctx && ctx.archiveID === archiveID &&
        (ctx.filePath === filePath || ctx.filePath.endsWith(filePath) || filePath.endsWith(ctx.filePath));
      if (isMatchingCtx && statusText) {
        statusText.innerText = `已就绪：时间探测跳过，请核对起止时间与采样深度，点击【开始分析】`;
      }
    }
  },

  async stopSingleFileAIAnalysis() {
    const runID = this.singleFileAIActiveRunID;
    const statusText = document.getElementById("single-ai-scan-status-text");
    if (statusText) {
      statusText.innerText = "⏳ 正在取消推演 (cancel-pending)...";
    }

    if (runID) {
      const token = this.token || localStorage.getItem("auth_token") || localStorage.getItem("token") || "";
      try {
        const res = await fetch(`/api/reports/ai-single-file/runs/${encodeURIComponent(runID)}/cancel`, {
          method: "POST",
          headers: {
            "Authorization": token ? `Bearer ${token}` : ""
          }
        });
        if (res.ok) {
          const cancelSnap = await res.json();
          this.applySingleFileAIRunSnapshot({
            run_id: runID,
            status: cancelSnap.status || "cancelled",
            stage: "done",
            error: cancelSnap.message || "用户已主动终止推演"
          });
        } else {
          const errText = await res.text();
          console.warn("取消推演请求失败:", errText);
          if (statusText) statusText.innerText = `⚠️ 取消失败: ${errText}，可重试`;
          return;
        }
      } catch (err) {
        console.warn("取消推演网络异常:", err);
        if (statusText) statusText.innerText = `⚠️ 取消请求异常: ${err.message}，可重试`;
        return;
      }
    }

    if (this.singleFileAIAbortCtrl) {
      this.singleFileAIAbortCtrl.abort();
      this.singleFileAIAbortCtrl = null;
    }

    if (this.singleFileAIRenderTimer) {
      clearTimeout(this.singleFileAIRenderTimer);
      this.singleFileAIRenderTimer = null;
    }

    const stopToolbarBtn = document.getElementById("btn-single-ai-stop-toolbar");
    if (stopToolbarBtn) stopToolbarBtn.style.display = "none";
    const stopFooterBtn = document.getElementById("btn-single-ai-stop-footer");
    if (stopFooterBtn) stopFooterBtn.style.display = "none";
    const startToolbarBtn = document.getElementById("btn-single-ai-start-toolbar");
    if (startToolbarBtn) {
      startToolbarBtn.disabled = false;
      startToolbarBtn.innerHTML = "⚡ 重新分析";
    }
    const retryBtn = document.getElementById("btn-single-ai-retry");
    if (retryBtn) {
      retryBtn.disabled = false;
      retryBtn.innerHTML = "🔄 重新推演";
    }
  },

  async executeSingleFileAIAnalysis(forceRefresh = false) {
    if (!this.singleFileAIContext || !this.singleFileAIContext.archiveID || !this.singleFileAIContext.filePath) {
      return;
    }

    if (this.singleFileAIAbortCtrl) {
      this.singleFileAIAbortCtrl.abort();
    }
    this.singleFileAIAbortCtrl = new AbortController();

    const archiveID = this.singleFileAIContext.archiveID;
    const filePath = this.singleFileAIContext.filePath;
    const levels = this.singleFileAIContext.levels || "WARN,ERROR";

    const startInput = document.getElementById("single-ai-filter-start");
    const endInput = document.getElementById("single-ai-filter-end");
    const tailInput = document.getElementById("single-ai-filter-tail");

    const startTime = (startInput?.value || "").trim();
    const endTime = (endInput?.value || "").trim();
    const tailLines = (tailInput?.value || "0").trim();

    const currentOpts = { startTime, endTime, tailLines };
    this.singleFileAIContext.options = currentOpts;
    this.singleFileAIContext.startTime = Date.now();
    this.singleFileAIContext.events = [];
    this.singleFileAIContext.buffer = "";
    this.singleFileAIContext.finalContent = "";
    this.singleFileAIContext.isExternal = false;

    const startToolbarBtn = document.getElementById("btn-single-ai-start-toolbar");
    const stopToolbarBtn = document.getElementById("btn-single-ai-stop-toolbar");
    const stopFooterBtn = document.getElementById("btn-single-ai-stop-footer");
    const retryBtn = document.getElementById("btn-single-ai-retry");
    const statusText = document.getElementById("single-ai-scan-status-text");
    const modelBadge = document.getElementById("single-ai-model-badge");
    const contentEl = document.getElementById("single-ai-content");
    const actionsCard = document.getElementById("single-ai-actions-card");
    const actionsList = document.getElementById("single-ai-actions-list");
    const eventsCard = document.getElementById("single-ai-events-card");
    const eventsCount = document.getElementById("single-ai-events-count");
    const eventsList = document.getElementById("single-ai-events-list");
    const footerInfo = document.getElementById("single-ai-footer-info");
    const cacheBadge = document.getElementById("single-ai-cache-badge");
    const citationBadge = document.getElementById("single-ai-citation-badge");
    const ruleOutdatedAlert = document.getElementById("single-ai-rule-outdated-alert");

    const statTotal = document.getElementById("single-ai-stat-total");
    const statWarnError = document.getElementById("single-ai-stat-warn-error");
    const statSuppressed = document.getElementById("single-ai-stat-suppressed");
    const statRate = document.getElementById("single-ai-stat-rate");
    const statKnownFaults = document.getElementById("single-ai-stat-known-faults");
    const statClusters = document.getElementById("single-ai-stat-clusters");
    const statDuration = document.getElementById("single-ai-stat-duration");

    if (cacheBadge) cacheBadge.style.display = "none";
    if (citationBadge) citationBadge.style.display = "none";
    if (ruleOutdatedAlert) ruleOutdatedAlert.style.display = "none";
    const debugWrapper = document.getElementById("single-ai-debug-wrapper");
    if (debugWrapper) {
      debugWrapper.style.display = "none";
      debugWrapper.innerHTML = "";
    }

    if (startToolbarBtn) {
      startToolbarBtn.disabled = true;
      startToolbarBtn.innerHTML = "⏳ 分析中...";
    }
    if (stopToolbarBtn) {
      stopToolbarBtn.style.display = "inline-flex";
    }
    if (stopFooterBtn) {
      stopFooterBtn.style.display = "inline-flex";
    }
    if (retryBtn) {
      retryBtn.disabled = true;
      retryBtn.innerHTML = "⏳ 推演中...";
    }

    if (eventsCard) eventsCard.style.display = "";
    if (eventsCount) eventsCount.innerText = "0";
    if (eventsList) eventsList.innerHTML = "";
    const searchInput = document.getElementById("single-ai-events-search");
    if (searchInput) searchInput.value = "";
    const clearBtn = document.getElementById("btn-clear-single-ai-search");
    if (clearBtn) clearBtn.style.display = "none";
    const filterBadge = document.getElementById("single-ai-events-filter-badge");
    if (filterBadge) filterBadge.style.display = "none";

    const jumpPill = document.getElementById("single-ai-cluster-jump-pill");
    if (jumpPill) jumpPill.style.display = "none";
    const bridge = document.getElementById("single-ai-evidence-bridge");
    if (bridge) bridge.style.display = "none";
    const tabClusterBadge = document.getElementById("single-ai-tab-cluster-count");
    if (tabClusterBadge) tabClusterBadge.innerText = "0";
    const jumpClusterCount = document.getElementById("single-ai-jump-cluster-count");
    if (jumpClusterCount) jumpClusterCount.innerText = "0";
    const bridgeClusterCount = document.getElementById("bridge-cluster-count");
    if (bridgeClusterCount) bridgeClusterCount.innerText = "0";
    this.checkAndApplyDensityMode();

    const saliencyContainer = document.getElementById("single-ai-saliency-container");
    const saliencyCount = document.getElementById("single-ai-saliency-count");
    const saliencyList = document.getElementById("single-ai-saliency-list");
    const saliencyToggle = document.getElementById("single-ai-saliency-toggle-icon");
    if (saliencyContainer) saliencyContainer.style.display = "none";
    if (saliencyCount) saliencyCount.innerText = "0";
    if (saliencyList) {
      saliencyList.innerHTML = "";
      saliencyList.style.display = "none";
    }
    if (saliencyToggle) saliencyToggle.innerText = "▶ 点击展开";

    const agentTracesCard = document.getElementById("single-ai-agent-traces-card");
    const agentTracesList = document.getElementById("single-ai-agent-traces-list");
    const agentHopsCount = document.getElementById("single-ai-agent-hops-count");
    const agentStatusBadge = document.getElementById("single-ai-agent-status-badge");
    if (agentTracesCard) agentTracesCard.style.display = "none";
    if (agentTracesList) agentTracesList.innerHTML = "";
    if (agentHopsCount) agentHopsCount.innerText = "0 跳";
    if (agentStatusBadge) agentStatusBadge.innerText = "自主探索中...";
    this.singleFileAIContext.agentTraces = [];

    this.initSingleAIEventsResizer();
    if (actionsCard) actionsCard.style.display = "none";
    if (actionsList) actionsList.innerHTML = "";
    if (statusText) statusText.innerText = "正在扫描并比对白名单特征...";
    if (modelBadge) modelBadge.innerText = "正在获取...";
    if (footerInfo) footerInfo.innerText = "";

    if (contentEl) {
      contentEl.innerHTML = `<div style="color: var(--text-dim); text-align: center; padding: 40px 0;">
        <div class="ai-streaming-cursor" style="display: inline-block;"></div>
        <div style="margin-top: 10px; color: #6366f1;">正在初始化后台推演作业、准入调度与特征流...</div>
      </div>`;
    }

    const enableHopsEl = document.getElementById("single-ai-enable-agent-hops");
    const maxHopsEl = document.getElementById("single-ai-max-hops");
    const enableAgentHops = enableHopsEl ? enableHopsEl.checked : true;
    const maxHops = maxHopsEl ? maxHopsEl.value : "2";

    const levelsArray = levels ? levels.split(",").map(l => l.trim()).filter(Boolean) : ["WARN", "ERROR"];

    const reqBody = {
      archive_id: archiveID,
      file_path: filePath,
      levels: levelsArray,
      start_time: currentOpts.startTime,
      end_time: currentOpts.endTime,
      tail_lines: parseInt(currentOpts.tailLines, 10) || 0,
      force_refresh: !!forceRefresh,
      enable_agent_hops: enableAgentHops,
      max_hops: parseInt(maxHops, 10) || 2
    };

    const token = this.token || localStorage.getItem("auth_token") || localStorage.getItem("token") || "";

    try {
      const response = await fetch("/api/reports/ai-single-file/runs", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "Authorization": token ? `Bearer ${token}` : ""
        },
        body: JSON.stringify(reqBody)
      });

      if (response.status === 401 || response.status === 403) {
        const errText = await response.text();
        throw new Error(errText || "权限不足或用户已被禁用");
      }

      if (response.status === 429) {
        const retryAfter = response.headers.get("Retry-After") || "15";
        throw new Error(`系统当前并发推演任务已达上限或队列已满，请等待约 ${retryAfter} 秒后重试`);
      }

      if (response.status === 409) {
        throw new Error("幂等请求冲突：相同的 Idempotency-Key 对应不同的参数，请更换重试");
      }

      if (response.status === 413) {
        throw new Error("日志文件大小超过单次推演容量上限 (默认 1GiB)，请缩小起止时间或行数窗口");
      }

      if (!response.ok) {
        throw new Error(await response.text());
      }

      const resData = await response.json();
      const runID = resData.run_id;
      this.singleFileAIActiveRunID = runID;

      // 持久化到当前用户的 sessionStorage
      const storageKey = this.getSingleFileAIRunStorageKey(archiveID, filePath);
      sessionStorage.setItem(storageKey, runID);

      // 发起 SSE 流式订阅
      await this.subscribeSingleFileAIRun(runID, 0);

    } catch (err) {
      console.warn("启动单文件 AI 分析作业失败:", err);
      if (contentEl) {
        contentEl.innerHTML = `<div style="color: #ef4444; padding: 14px; background: rgba(239, 68, 68, 0.1); border-radius: 4px; border: 1px solid rgba(239, 68, 68, 0.25);">
          <strong>❌ 创建单文件推演作业失败:</strong> ${this.escape(err.message)}
        </div>`;
      }
      this.updateSingleFileAIStageUI("done", "failed", err.message);
      if (stopToolbarBtn) stopToolbarBtn.style.display = "none";
      if (stopFooterBtn) stopFooterBtn.style.display = "none";
      if (startToolbarBtn) {
        startToolbarBtn.disabled = false;
        startToolbarBtn.innerHTML = "⚡ 重新分析";
      }
      if (retryBtn) {
        retryBtn.disabled = false;
        retryBtn.innerHTML = "🔄 重新推演";
      }
    }
  },

  async subscribeSingleFileAIRun(runID, lastEventID = 0, retryCount = 0) {
    if (!runID) return;

    this._singleFileAIEpoch = (this._singleFileAIEpoch || 0) + 1;
    const localEpoch = this._singleFileAIEpoch;
    const targetRunID = runID;

    if (this.singleFileAIAbortCtrl) {
      this.singleFileAIAbortCtrl.abort();
    }
    this.singleFileAIAbortCtrl = new AbortController();

    const token = this.token || localStorage.getItem("auth_token") || localStorage.getItem("token") || "";
    let url = `/api/reports/ai-single-file/runs/${encodeURIComponent(runID)}/events`;
    if (lastEventID > 0) {
      url += `?last_event_id=${lastEventID}`;
    }

    const headers = {
      "Authorization": token ? `Bearer ${token}` : ""
    };
    if (lastEventID > 0) {
      headers["Last-Event-ID"] = String(lastEventID);
    }

    let isTerminalReached = false;
    let streamReader = null;
    let maxSeenEventID = lastEventID || 0;

    try {
      const response = await fetch(url, {
        headers,
        signal: this.singleFileAIAbortCtrl.signal
      });

      if (this._singleFileAIEpoch !== localEpoch || this.singleFileAIActiveRunID !== targetRunID) {
        return;
      }

      if (response.status === 401 || response.status === 403) {
        const errText = await response.text();
        const contentEl = document.getElementById("single-ai-content");
        if (contentEl) {
          contentEl.innerHTML = `<div style="color: #ef4444; padding: 14px; background: rgba(239, 68, 68, 0.1); border-radius: 4px; border: 1px solid rgba(239, 68, 68, 0.25);">
            <strong>❌ 权限校验失败:</strong> ${this.escape(errText || "缺少目标归档访问权限或已被禁用")}
          </div>`;
        }
        this.updateSingleFileAIStageUI("done", "failed", "权限已撤销或无权访问");
        return;
      }

      if (response.status === 404) {
        const storageKey = this.getSingleFileAIRunStorageKey(this.singleFileAIContext?.archiveID, this.singleFileAIContext?.filePath);
        sessionStorage.removeItem(storageKey);
        this.updateSingleFileAIStageUI("done", "failed", "任务未找到或已被过期淘汰");
        return;
      }

      if (response.status === 429) {
        const errText = await response.text();
        const statusText = document.getElementById("single-ai-scan-status-text");
        if (statusText) {
          statusText.innerText = "⚠️ " + (errText || "任务订阅通道数已达上限，请稍后重试");
        }
        if (typeof this.showToast === "function") {
          this.showToast("任务并发订阅通道已满 (429)", "warning");
        }
        return;
      }

      if (!response.ok) {
        throw new Error(await response.text());
      }

      streamReader = response.body.getReader();
      const decoder = new TextDecoder("utf-8");
      let partialLine = "";

      let currentEvent = { id: 0, event: "message", data: "" };

      const dispatchParsedEvent = async (evObj) => {
        if (!evObj.data) return;
        if (this._singleFileAIEpoch !== localEpoch || this.singleFileAIActiveRunID !== targetRunID) {
          return;
        }

        // 重复与已覆盖帧抑制：若事件具有有效正整数 ID 且 <= maxSeenEventID，丢弃
        if (evObj.id && evObj.id > 0 && evObj.id <= maxSeenEventID) {
          return;
        }

        let evData = null;
        try {
          evData = JSON.parse(evObj.data);
        } catch (_) {
          return;
        }

        const evType = evObj.event || evData.type || "message";

        if (evType === "snapshot_reference") {
          const targetRun = evData.run_id || runID;
          const authHeader = token ? { "Authorization": `Bearer ${token}` } : {};
          const snapRes = await fetch(`/api/reports/ai-single-file/runs/${encodeURIComponent(targetRun)}`, {
            headers: authHeader,
            signal: this.singleFileAIAbortCtrl ? this.singleFileAIAbortCtrl.signal : undefined
          });
          if (this._singleFileAIEpoch !== localEpoch || this.singleFileAIActiveRunID !== targetRunID) {
            return;
          }
          if (!snapRes.ok) {
            throw new Error(`获取 snapshot_reference 权威快照失败: HTTP ${snapRes.status}`);
          }
          const snap = await snapRes.json();
          if (this._singleFileAIEpoch !== localEpoch || this.singleFileAIActiveRunID !== targetRunID) {
            return;
          }
          if (!snap) {
            throw new Error("获取 snapshot_reference 权威快照返回空数据");
          }

          // 成功获取合法权威快照后，应用快照并推进游标
          this.applySingleFileAIRunSnapshot(snap);
          const coveredEventID = Math.max(snap.current_event_id || 0, evObj.id || 0, evData.current_cursor || 0);
          if (coveredEventID > maxSeenEventID) {
            maxSeenEventID = coveredEventID;
            lastEventID = coveredEventID;
          }
          if (snap.status && ["completed", "partial", "cancelled", "failed", "interrupted"].includes(snap.status)) {
            isTerminalReached = true;
            if (streamReader) {
              try { await streamReader.cancel(); } catch (_) {}
            }
          }
          return;
        }

        if (evType === "snapshot" || evType === "reset") {
          const snap = evData.snapshot || evData;
          this.applySingleFileAIRunSnapshot(snap);
          if (evType === "reset") {
            const statusText = document.getElementById("single-ai-scan-status-text");
            if (statusText) statusText.innerText = "⚠️ 游标落后于保留窗口，已重置为最新状态快照";
          }
          const coveredEventID = Math.max(evObj.id || 0, snap.current_event_id || 0);
          if (coveredEventID > maxSeenEventID) {
            maxSeenEventID = coveredEventID;
            lastEventID = coveredEventID;
          }
          if (snap.status && ["completed", "partial", "cancelled", "failed", "interrupted"].includes(snap.status)) {
            isTerminalReached = true;
          }
          return;
        }

        if (evType === "done") {
          isTerminalReached = true;
          this.flushSingleFileAIBatchRender();
          if (evObj.id && evObj.id > maxSeenEventID) {
            maxSeenEventID = evObj.id;
            lastEventID = evObj.id;
          }
          if (evData.result) {
            this.applySingleFileAIRunSnapshot({
              run_id: runID,
              status: evData.status || "completed",
              stage: "done",
              result: evData.result,
              stats: evData.result.stats,
              events: evData.result.events
            });
          } else {
            this.updateSingleFileAIStageUI("done", evData.status || "completed", evData.error || "");
          }
          return;
        }

        // 常规事件：推进游标
        if (evObj.id && evObj.id > maxSeenEventID) {
          maxSeenEventID = evObj.id;
          lastEventID = evObj.id;
        }

        if (evType === "stage.change") {
          this.updateSingleFileAIStageUI(evData.stage, evData.status, evData.msg);
          if (evData.status && ["completed", "partial", "cancelled", "failed", "interrupted"].includes(evData.status)) {
            isTerminalReached = true;
          }
        } else if (evType === "start") {
          const modelBadge = document.getElementById("single-ai-model-badge");
          if (modelBadge) {
            modelBadge.innerText = `${evData.model || "default"} (${evData.provider || "ollama"})`;
          }
        } else if (evType === "stats" && evData.stats) {
          const s = evData.stats;
          const statTotal = document.getElementById("single-ai-stat-total");
          const statWarnError = document.getElementById("single-ai-stat-warn-error");
          const statSuppressed = document.getElementById("single-ai-stat-suppressed");
          const statRate = document.getElementById("single-ai-stat-rate");
          const statKnownFaults = document.getElementById("single-ai-stat-known-faults");
          const statClusters = document.getElementById("single-ai-stat-clusters");
          const statDuration = document.getElementById("single-ai-stat-duration");
          const cacheBadge = document.getElementById("single-ai-cache-badge");
          const ruleOutdatedAlert = document.getElementById("single-ai-rule-outdated-alert");

          const totalLines = s.totalLines ?? s.total_lines_scanned ?? 0;
          const matchedWarnError = s.matchedWarnError ?? s.matched_level_lines ?? 0;
          const suppressedNoise = s.suppressedNoise ?? s.suppressed_noises ?? 0;
          const knownFaults = s.matchedKnownFault ?? s.matched_known_faults ?? 0;
          const clusterCount = s.clusterCount ?? s.filtered_core_lines ?? 0;
          const scanDurationMs = s.scanDurationMs ?? s.duration_ms ?? 0;
          const noiseRate = s.noise_suppression_rate !== undefined
            ? s.noise_suppression_rate.toFixed(1) + "%"
            : (matchedWarnError > 0 ? ((suppressedNoise / matchedWarnError) * 100).toFixed(1) + "%" : "0.0%");

          if (statTotal) statTotal.innerText = totalLines.toLocaleString();
          if (statWarnError) statWarnError.innerText = matchedWarnError.toLocaleString();
          if (statSuppressed) statSuppressed.innerText = suppressedNoise.toLocaleString();
          if (statRate) statRate.innerText = noiseRate;
          if (statKnownFaults) statKnownFaults.innerText = knownFaults.toLocaleString();
          if (statClusters) {
            if (s.total_clusters && s.total_clusters > 0) {
              statClusters.innerText = `${s.selected_clusters || s.total_clusters} / ${s.total_clusters}`;
              statClusters.title = `检出 ${s.total_clusters} 类聚类模式，精选送入大模型 ${s.selected_clusters || s.total_clusters} 类${s.omitted_clusters ? `，预算截断省略 ${s.omitted_clusters} 类` : ''}`;
            } else {
              statClusters.innerText = clusterCount.toLocaleString();
            }
          }
          if (statDuration) {
            statDuration.innerText = `${scanDurationMs} ms`;
            if (s.is_p95_approx) {
              statDuration.title = `扫描耗时: ${scanDurationMs} ms (含 P95 近似抽样标记)`;
            }
          }

          if (s.from_cache && cacheBadge) cacheBadge.style.display = "inline-flex";
          if (s.rule_outdated && ruleOutdatedAlert) ruleOutdatedAlert.style.display = "inline-flex";
          if (s.saliency_info_events && s.saliency_info_events.length > 0) {
            this.renderSingleAISaliencyEvents(s.saliency_info_events);
          }
        } else if (evType === "events" && Array.isArray(evData.events)) {
          this.singleFileAIContext.events = evData.events;
          this.renderSingleFileEvents(evData.events);
        } else if (evType === "llm_start") {
          this.singleFileAIContext.isExternal = !!evData.is_external;
          this.singleFileAIContext.llmInfo = evData;
          if (evData.system_prompt) {
            this.singleFileAIContext.systemPrompt = evData.system_prompt;
          }
          if (evData.prompt) {
            this.singleFileAIContext.prompt = evData.prompt;
          }
          const modelBadge = document.getElementById("single-ai-model-badge");
          if (modelBadge && evData.model) {
            modelBadge.innerText = `${evData.model} (${evData.provider || "external"})`;
          }
          const contentEl = document.getElementById("single-ai-content");
          if (evData.is_external && contentEl) {
            contentEl.innerHTML = `
              <div class="ai-interaction-live-box">
                <div class="ai-interaction-live-header">
                  <span style="display: flex; align-items: center;">
                    <span class="ai-interaction-pulse-dot"></span>
                    <span>外部大模型实时交互推演进行中 (模型: <strong>${this.escape(evData.model || "")}</strong>)</span>
                  </span>
                  <span id="single-ai-live-time" style="font-size: 11px; color: var(--text-dim);">${evData.start_time || ""}</span>
                </div>
                <div class="ai-interaction-request-meta">
                  <span>🚀 POST ${this.escape(evData.base_url || "/v1/chat/completions")}</span>
                  <button type="button" class="btn btn-xs btn-outline" onclick="app.toggleSingleAIPromptDetails()" style="font-size: 10px; padding: 1px 6px;">📋 展开/收起请求 Prompt</button>
                </div>
                <div id="single-ai-live-prompt-drawer" class="ai-interaction-prompt-box" style="display: none;">
                  ${evData.system_prompt ? `
                    <div style="font-weight: 600; color: #38bdf8; margin-bottom: 4px;">🤖 系统提示词 (System Prompt):</div>
                    <div style="white-space: pre-wrap; margin-bottom: 8px;">${this.escape(evData.system_prompt)}</div>
                  ` : ''}
                  <div style="font-weight: 600; color: #a5b4fc; margin-bottom: 4px;">📤 用户上下文 (User Prompt):</div>
                  <div style="white-space: pre-wrap;">${this.escape(evData.prompt || "")}</div>
                </div>
                <div id="single-ai-live-think-box" class="ai-interaction-think-box" style="display: none;">
                  <div class="ai-interaction-think-header">
                    <span class="ai-interaction-pulse-dot" style="background: #f59e0b; box-shadow: 0 0 8px #f59e0b;"></span>
                    <span>🧠 大模型深度推理思考过程 (Thinking Process)</span>
                  </div>
                  <div id="single-ai-live-think-content" class="ai-interaction-think-content"></div>
                </div>
                <div class="ai-interaction-live-report-wrapper">
                  <div style="font-weight: 700; font-size: 13px; color: var(--text-primary); margin-bottom: 12px; display: flex; align-items: center; justify-content: space-between;">
                    <div style="display: flex; align-items: center; gap: 6px;">
                      <span>🎯 诊断推演报告 (实时生成中)</span>
                      <span class="ai-interaction-pulse-dot"></span>
                    </div>
                    <span id="single-ai-live-chars-count" style="font-size: 11px; font-weight: normal; color: var(--text-dim);">已输出 0 字符</span>
                  </div>
                  <div id="single-ai-live-report-body" class="markdown-body">
                    <span class="ai-streaming-cursor"></span>
                  </div>
                </div>
              </div>
            `;
          }
        } else if (evType === "agent_thought") {
          this.appendSingleAiAgentThought(evData.thought, evData.hop || 1);
        } else if (evType === "agent_action") {
          this.appendSingleAiAgentAction(evData.action, evData.input, evData.hop || 1);
        } else if (evType === "agent_observation") {
          this.appendSingleAiAgentObservation(evData.observation, evData.hop || 1);
        } else if (evType === "chunk" && evData.chunk) {
          this.singleFileAIContext.buffer = (this.singleFileAIContext.buffer || "") + evData.chunk;
          this.scheduleSingleFileAIBatchRender();
        } else if (evType === "coverage_warning") {
          const statusText = document.getElementById("single-ai-scan-status-text");
          if (statusText) statusText.title = evData.warning;
        } else if (evType === "error") {
          const buf = this.singleFileAIContext.buffer || "";
          if (buf.trim()) {
            this.renderSingleFileAIInterrupted(evData.error, buf);
          } else {
            const contentEl = document.getElementById("single-ai-content");
            if (contentEl) {
              contentEl.innerHTML = `
                <div style="padding: 16px; border-radius: 6px; background: rgba(239, 68, 68, 0.1); border: 1px solid rgba(239, 68, 68, 0.4); color: #fca5a5; margin: 10px 0;">
                  <div style="font-weight: 700; font-size: 14px; margin-bottom: 8px;">❌ 大模型推理失败</div>
                  <div style="font-size: 13px; line-height: 1.6; word-break: break-all;">${this.escape(evData.error)}</div>
                </div>
              `;
            }
          }
          this.updateSingleFileAIStageUI("done", "failed", evData.error);
        }
      };

      while (true) {
        const { done, value } = await streamReader.read();
        if (done) break;
        if (this._singleFileAIEpoch !== localEpoch || this.singleFileAIActiveRunID !== targetRunID) {
          break;
        }

        const text = decoder.decode(value, { stream: true });
        const lines = (partialLine + text).split("\n");
        partialLine = lines.pop();

        for (const rawLine of lines) {
          const line = rawLine.trimEnd();
          if (!line) {
            if (currentEvent.data) {
              await dispatchParsedEvent(currentEvent);
              currentEvent = { id: lastEventID, event: "message", data: "" };
            }
            continue;
          }
          if (line.startsWith(":")) {
            continue;
          }
          if (line.startsWith("id:")) {
            const idVal = parseInt(line.substring(3).trim(), 10);
            if (!isNaN(idVal) && idVal > 0) {
              currentEvent.id = idVal;
            }
          } else if (line.startsWith("event:")) {
            currentEvent.event = line.substring(6).trim();
          } else if (line.startsWith("data:")) {
            const chunkData = line.substring(5).trimStart();
            currentEvent.data = currentEvent.data ? `${currentEvent.data}\n${chunkData}` : chunkData;
          }
        }
      }

      if (currentEvent.data) {
        await dispatchParsedEvent(currentEvent);
      }

    } catch (err) {
      if (err.name === "AbortError") {
        return;
      }
      console.warn("单文件推演事件流异常中断:", err);
    } finally {
      if (streamReader) {
        try {
          await streamReader.cancel();
        } catch (_) {}
      }
      this.flushSingleFileAIBatchRender();
    }

    if (isTerminalReached || this._singleFileAIEpoch !== localEpoch || this.singleFileAIActiveRunID !== targetRunID) {
      return;
    }

    if (this.singleFileAIAbortCtrl && !this.singleFileAIAbortCtrl.signal.aborted) {
      if (retryCount < 5) {
        const nextRetry = retryCount + 1;
        const delay = Math.min(1000 * Math.pow(1.5, retryCount), 8000);
        const statusText = document.getElementById("single-ai-scan-status-text");
        if (statusText) {
          statusText.innerText = `⚠️ 推演流意外断开，正在尝试断点续传重连 (${nextRetry}/5)...`;
        }
        await new Promise(r => setTimeout(r, delay));
        if (this.singleFileAIAbortCtrl && !this.singleFileAIAbortCtrl.signal.aborted && this._singleFileAIEpoch === localEpoch && this.singleFileAIActiveRunID === targetRunID) {
          return this.subscribeSingleFileAIRun(runID, lastEventID, nextRetry);
        }
      } else {
        try {
          const snapRes = await fetch(`/api/reports/ai-single-file/runs/${encodeURIComponent(runID)}`, {
            headers: {
              "Authorization": token ? `Bearer ${token}` : ""
            }
          });
          if (snapRes.ok) {
            const snap = await snapRes.json();
            if (this._singleFileAIEpoch === localEpoch && this.singleFileAIActiveRunID === targetRunID) {
              this.applySingleFileAIRunSnapshot(snap);
            }
            return;
          }
        } catch (_) {}

        const statusText = document.getElementById("single-ai-scan-status-text");
        if (statusText) {
          statusText.innerText = "⚠️ 推演事件流重连失败，请点击【重新推演】或刷新页面重试";
        }
        this.updateSingleFileAIStageUI("done", "interrupted", "网络中断重连耗尽");
      }
    }
  },

  renderSingleFileAIInterrupted(errorMsg, buffer, isUserAborted = false) {
    const contentEl = document.getElementById("single-ai-content");
    const statusText = document.getElementById("single-ai-scan-status-text");
    if (!contentEl) return;

    buffer = buffer || "";
    this.singleFileAIContext.buffer = buffer;

    // 分离 <think>...</think> 思考链与正式结论
    let thinkContent = "";
    let finalContent = buffer;
    if (buffer.includes("</think>")) {
      const parts = buffer.split("</think>");
      thinkContent = parts[0].replace("<think>", "").trim();
      if (parts[1] && parts[1].trim()) {
        finalContent = parts[1].trim();
      }
    }
    this.singleFileAIContext.finalContent = finalContent;

    const charCount = buffer.length;
    const systemPrompt = this.singleFileAIContext?.systemPrompt || this.singleFileAIContext?.llmInfo?.system_prompt || "";
    const promptText = this.singleFileAIContext?.llmInfo?.prompt || this.singleFileAIContext?.prompt || "";
    const modelName = this.singleFileAIContext?.llmInfo?.model || "外部大模型";
    const durationSec = this.singleFileAIContext.startTime
      ? ((Date.now() - this.singleFileAIContext.startTime) / 1000).toFixed(1)
      : "0";

    const titleText = isUserAborted ? "⚠️ 用户已手动中断本次 AI 推演" : "⚠️ 大模型推理中途异常中断";
    const bannerBg = isUserAborted ? "rgba(245, 158, 11, 0.12)" : "rgba(239, 68, 68, 0.12)";
    const bannerBorder = isUserAborted ? "rgba(245, 158, 11, 0.4)" : "rgba(239, 68, 68, 0.4)";
    const titleColor = isUserAborted ? "#fbbf24" : "#f87171";

    const bannerHTML = `
      <div style="padding: 14px 16px; border-radius: 6px; background: ${bannerBg}; border: 1px solid ${bannerBorder}; color: #fca5a5; margin-bottom: 16px;">
        <div style="display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap;">
          <div style="flex: 1; min-width: 280px;">
            <div style="font-weight: 700; font-size: 13px; color: ${titleColor}; display: flex; align-items: center; gap: 6px;">
              <span>${titleText}</span>
              <span class="badge" style="font-size: 10px; background: rgba(16, 185, 129, 0.2); color: #34d399; border: 1px solid rgba(16, 185, 129, 0.4); font-weight: normal;">已完整保留 ${charCount.toLocaleString()} 字符历史报告</span>
            </div>
            <div style="font-size: 12.5px; line-height: 1.6; margin-top: 6px; color: #fecaca; word-break: break-all;">
              ${this.escape(errorMsg || (isUserAborted ? "用户已主动终止推演" : "外部大模型连接中断"))}
            </div>
            <div style="margin-top: 8px; font-size: 11px; color: var(--text-dim); line-height: 1.5;">
              💡 <strong>排障与续写建议：</strong><br>
              1. <strong>查阅与导出</strong>：下方已为您完整保留中断前已推导出的全部时序分析与因果结论，可直接阅读或点击右侧复制；<br>
              2. <strong>AI 助手无缝追问</strong>：右侧 AI 对话框已自动继承中断前的全部推演报告，您可以直接在右侧向 AI 提问让其继续补全后续风险评估；<br>
              3. <strong>调大超时时间</strong>：进入系统【AI 设置】将超时时间调大 (支持最大 3600 秒 / 60 分钟)，或检查前置反向代理网关 (如 OneAPI/NewAPI/Nginx) 的 read_timeout 配置后重新推演。
            </div>
          </div>
          <div style="display: flex; gap: 8px; align-items: center; flex-wrap: wrap;">
            <button type="button" class="btn btn-xs btn-outline-warning" onclick="event.stopPropagation(); app.copySingleAIRawResponse()" style="padding: 4px 10px; font-size: 11px;">📋 复制已输出报告</button>
            <button type="button" class="btn btn-xs btn-outline-info" onclick="app.retrySingleFileAIDiagnosis()" style="padding: 4px 10px; font-size: 11px;">🔄 重新分析</button>
          </div>
        </div>
      </div>
    `;

    const interactionDetailsHTML = `
      <details class="ai-interaction-details" style="margin-bottom: 16px;">
        <summary class="ai-interaction-summary">
          <span style="display: flex; align-items: center; gap: 8px;">
            <span>💬 外部大模型原始交互过程 (含 Prompt 与中断前完整流式响应)</span>
            <span class="badge" style="font-size: 10px; background: rgba(99, 102, 241, 0.2); color: #a5b4fc; border: 1px solid rgba(99,102,241,0.3);">${this.escape(modelName)}</span>
            <span style="font-size: 11px; color: var(--text-dim); font-weight: normal;">已接收 ${charCount.toLocaleString()} 字符 · 持续 ${durationSec}s</span>
          </span>
          <span class="ai-interaction-chevron">▼</span>
        </summary>
        <div class="ai-interaction-body">
          ${systemPrompt ? `
            <div style="font-weight: 600; color: #38bdf8; margin-bottom: 6px; display: flex; justify-content: space-between; align-items: center;">
              <span>🤖 AI 系统提示词 (System Prompt - 角色设定与推演铁律):</span>
              <button type="button" class="btn btn-xs btn-outline" onclick="event.stopPropagation(); app.copySingleAISystemPrompt()" style="font-size: 10px; padding: 1px 6px; color: #38bdf8; border-color: rgba(56, 189, 248, 0.4);">复制系统提示词</button>
            </div>
            <pre class="ai-interaction-prompt-box">${this.escape(systemPrompt)}</pre>
          ` : ''}
          ${promptText ? `
            <div style="font-weight: 600; color: #a5b4fc; margin-bottom: 6px; display: flex; justify-content: space-between; align-items: center;">
              <span>📤 发送给大模型的原始 Prompt 上下文:</span>
              <button type="button" class="btn btn-xs btn-outline" onclick="event.stopPropagation(); app.copySingleAIPrompt()" style="font-size: 10px; padding: 1px 6px;">复制 Prompt</button>
            </div>
            <pre class="ai-interaction-prompt-box">${this.escape(promptText)}</pre>
          ` : ''}
          ${thinkContent ? `
            <div style="font-weight: 600; color: #f59e0b; margin: 10px 0 6px 0;">🧠 大模型深度推理思考过程 (Thinking Process):</div>
            <div style="padding: 10px; background: rgba(245, 158, 11, 0.05); border: 1px solid rgba(245, 158, 11, 0.2); border-radius: 4px; font-family: monospace; font-size: 11.5px; color: #fef3c7; white-space: pre-wrap; margin-bottom: 10px;">${this.escape(thinkContent)}</div>
          ` : ''}
          <div style="font-weight: 600; color: #10b981; margin: 10px 0 6px 0; display: flex; justify-content: space-between; align-items: center;">
            <span>📥 中断前已接收的原始流式响应:</span>
            <button type="button" class="btn btn-xs btn-outline" onclick="event.stopPropagation(); app.copySingleAIRawResponse()" style="font-size: 10px; padding: 1px 6px; color: #10b981; border-color: rgba(16, 185, 129, 0.4);">复制原始响应</button>
          </div>
          <div class="ai-interaction-stream-log" style="max-height: 260px; background: rgba(0,0,0,0.3); border: 1px solid rgba(255,255,255,0.06); border-radius: 4px;">${this.escape(buffer)}</div>
        </div>
      </details>
    `;

    const reportHTML = `
      <div class="ai-markdown-body" style="line-height: 1.7; font-size: 13.5px; padding: 4px 2px;">
        ${this.formatMarkdown(finalContent)}
      </div>
    `;

    contentEl.innerHTML = bannerHTML + interactionDetailsHTML + reportHTML;
    if (statusText) {
      statusText.innerText = `⚠️ 推理中途中断 (已保留 ${charCount.toLocaleString()} 字符历史报告)`;
    }
  },

  renderSingleAIDebugDetails(systemPrompt, rawResponse, promptText, modelName) {
    const wrapper = document.getElementById("single-ai-debug-wrapper");
    if (!wrapper) return;

    if (!systemPrompt && !rawResponse && !promptText) {
      wrapper.style.display = "none";
      wrapper.innerHTML = "";
      return;
    }

    const rawCharCount = (rawResponse || "").length;
    const modelBadgeText = modelName ? this.escape(modelName) : "AI 推理模型";

    wrapper.style.display = "block";
    wrapper.innerHTML = `
      <details class="ai-interaction-details single-ai-debug-details" id="single-ai-debug-details">
        <summary class="ai-interaction-summary" style="cursor: pointer;">
          <span style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap;">
            <span>🔍 <strong>AI 推理上下文与原始交互定位 (系统提示词 & 用户提示词 & 原始响应)</strong></span>
            <span class="badge" style="font-size: 10px; background: rgba(99, 102, 241, 0.2); color: #a5b4fc; border: 1px solid rgba(99,102,241,0.3);">${modelBadgeText}</span>
            <span style="font-size: 11px; color: var(--text-dim); font-weight: normal;">${rawCharCount > 0 ? `原始响应: ${rawCharCount.toLocaleString()} 字符` : '已捕获交互上下文'} · 默认折叠 (点击展开定位)</span>
          </span>
          <span class="ai-interaction-chevron">▼</span>
        </summary>
        <div class="ai-interaction-body">
          ${systemPrompt ? `
            <div class="single-ai-debug-section">
              <div class="single-ai-debug-header" style="color: #38bdf8;">
                <span style="display: flex; align-items: center; gap: 6px;">
                  <span>🤖 <strong>AI 系统提示词 (System Prompt - 角色设定与推演铁律)</strong></span>
                </span>
                <button type="button" class="btn btn-xs btn-outline" onclick="event.stopPropagation(); app.copySingleAISystemPrompt()" style="font-size: 10px; padding: 1px 8px; color: #38bdf8; border-color: rgba(56, 189, 248, 0.4);">📋 复制系统提示词</button>
              </div>
              <pre class="single-ai-debug-code" id="single-ai-debug-system-prompt">${this.escape(systemPrompt)}</pre>
            </div>
          ` : ''}

          ${promptText ? `
            <div class="single-ai-debug-section">
              <div class="single-ai-debug-header" style="color: #a5b4fc;">
                <span style="display: flex; align-items: center; gap: 6px;">
                  <span>📤 <strong>AI 用户提示词 (User Prompt - 输入上下文、聚类特征与任务要求)</strong></span>
                </span>
                <button type="button" class="btn btn-xs btn-outline" onclick="event.stopPropagation(); app.copySingleAIPrompt()" style="font-size: 10px; padding: 1px 8px; color: #a5b4fc; border-color: rgba(165, 180, 252, 0.4);">📋 复制用户提示词</button>
              </div>
              <pre class="single-ai-debug-code" id="single-ai-debug-user-prompt">${this.escape(promptText)}</pre>
            </div>
          ` : ''}

          ${rawResponse ? `
            <div class="single-ai-debug-section">
              <div class="single-ai-debug-header" style="color: #10b981;">
                <span style="display: flex; align-items: center; gap: 6px;">
                  <span>📥 <strong>AI 原始响应信息 (Raw LLM Response - 未修饰输出全文，含思考链)</strong></span>
                </span>
                <button type="button" class="btn btn-xs btn-outline" onclick="event.stopPropagation(); app.copySingleAIRawResponse()" style="font-size: 10px; padding: 1px 8px; color: #10b981; border-color: rgba(16, 185, 129, 0.4);">📋 复制原始响应</button>
              </div>
              <pre class="single-ai-debug-code" id="single-ai-debug-raw-response">${this.escape(rawResponse)}</pre>
            </div>
          ` : ''}
        </div>
      </details>
    `;
  },

  toggleSingleAIPromptDetails() {
    const el = document.getElementById("single-ai-live-prompt-drawer");
    if (el) {
      el.style.display = el.style.display === "none" ? "block" : "none";
    }
  },

  copySingleAISystemPrompt() {
    const text = this.singleFileAIContext?.systemPrompt || this.singleFileAIContext?.llmInfo?.system_prompt || document.getElementById("single-ai-debug-system-prompt")?.innerText || "";
    if (!text) {
      alert("未获取到 AI 系统提示词内容");
      return;
    }
    if (typeof navigator !== "undefined" && navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(() => {
        alert("已成功复制 AI 系统提示词 (System Prompt) 到剪贴板！");
      }).catch(() => {
        if (typeof prompt === "function") prompt("请手动复制系统提示词:", text);
      });
    } else if (typeof prompt === "function") {
      prompt("请手动复制系统提示词:", text);
    }
  },

  copySingleAIPrompt() {
    const promptText = this.singleFileAIContext?.prompt || this.singleFileAIContext?.llmInfo?.prompt || document.getElementById("single-ai-debug-user-prompt")?.innerText || "";
    if (!promptText) {
      alert("未获取到当前大模型 Prompt");
      return;
    }
    if (typeof navigator !== "undefined" && navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(promptText).then(() => {
        alert("已成功复制 AI 用户提示词 (User Prompt) 到剪贴板！");
      }).catch(() => {
        if (typeof prompt === "function") prompt("请手动复制用户提示词:", promptText);
      });
    } else if (typeof prompt === "function") {
      prompt("请手动复制用户提示词:", promptText);
    }
  },

  copySingleAIRawResponse() {
    const raw = this.singleFileAIContext?.rawResponse || this.singleFileAIContext?.buffer || this.singleFileAIContext?.finalContent || document.getElementById("single-ai-debug-raw-response")?.innerText || "";
    if (!raw) {
      alert("未获取到大模型原始响应内容");
      return;
    }
    if (typeof navigator !== "undefined" && navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(raw).then(() => {
        alert("已成功复制大模型原始响应全文！");
      }).catch(() => {
        if (typeof prompt === "function") prompt("请手动复制原始响应:", raw);
      });
    } else if (typeof prompt === "function") {
      prompt("请手动复制原始响应:", raw);
    }
  },

  retrySingleFileAIDiagnosis() {
    this.executeSingleFileAIAnalysis(true);
  },

  applySingleFileFilters() {
    this.executeSingleFileAIAnalysis();
  },

  renderSingleFileEvents(events, isFiltered = false) {
    const cardEl = document.getElementById("single-ai-events-card");
    const countEl = document.getElementById("single-ai-events-count");
    const listEl = document.getElementById("single-ai-events-list");
    const filterBadge = document.getElementById("single-ai-events-filter-badge");
    if (!cardEl || !listEl) return;

    this.initSingleAIEventsResizer();

    const totalCount = this.singleFileAIContext?.events?.length || (events ? events.length : 0);

    // 同步顶部导航栏和证据链徽章数值
    const tabClusterBadge = document.getElementById("single-ai-tab-cluster-count");
    if (tabClusterBadge) tabClusterBadge.innerText = String(totalCount);
    const jumpCount = document.getElementById("single-ai-jump-cluster-count");
    if (jumpCount) jumpCount.innerText = String(totalCount);
    const bridgeCount = document.getElementById("bridge-cluster-count");
    if (bridgeCount) bridgeCount.innerText = String(totalCount);

    const jumpPill = document.getElementById("single-ai-cluster-jump-pill");
    const bridge = document.getElementById("single-ai-evidence-bridge");
    if (totalCount > 0) {
      if (jumpPill) jumpPill.style.display = "inline-flex";
      if (bridge) bridge.style.display = "flex";
    } else {
      if (jumpPill) jumpPill.style.display = "none";
      if (bridge) bridge.style.display = "none";
    }

    if (!events || events.length === 0) {
      if (isFiltered) {
        cardEl.style.display = "";
        if (countEl) countEl.innerText = `0 / ${totalCount}`;
        if (filterBadge) filterBadge.style.display = "inline-block";
        listEl.innerHTML = `
          <div style="text-align: center; color: var(--text-dim); padding: 24px 10px; font-size: 12px;">
            <div style="font-size: 16px; margin-bottom: 6px;">🔍</div>
            未找到与当前搜索关键字匹配的异常聚类模式
            <div style="margin-top: 8px;">
              <button type="button" class="btn btn-xs btn-outline-secondary" onclick="app.clearSingleAIEventsSearch()">清空搜索条件</button>
            </div>
          </div>
        `;
        return;
      }
      cardEl.style.display = "";
      if (countEl) countEl.innerText = "0";
      listEl.innerHTML = `
        <div style="text-align: center; color: var(--text-dim); padding: 24px 10px; font-size: 12px;">
          <div style="font-size: 16px; margin-bottom: 6px;">💡</div>
          本次扫描未检出异常聚类模式（全量常态分布或已白名单过滤消噪）
        </div>
      `;
      return;
    }

    cardEl.style.display = "";
    if (countEl) {
      countEl.innerText = isFiltered ? `${events.length} / ${totalCount}` : events.length;
    }
    if (filterBadge) {
      filterBadge.style.display = isFiltered ? "inline-block" : "none";
    }

    // 智能默认展开策略：搜索过滤状态下或聚类 <= 3 类默认全展开；超过 3 类默认仅展开第 1 个最严重项
    const defaultExpandAll = isFiltered || events.length <= 3;

    listEl.innerHTML = events.map((ev, idx) => {
      let badgeHTML = "";
      if (ev.anomaly_type === "SURGE") {
        badgeHTML = `<span class="badge" style="background: rgba(239, 68, 68, 0.15); color: #ef4444; border: 1px solid rgba(239, 68, 68, 0.3);">💥 突发雪崩 (${ev.burst_velocity || 0}次/分)</span>`;
      } else if (ev.anomaly_type === "EMERGING") {
        badgeHTML = `<span class="badge" style="background: rgba(245, 158, 11, 0.15); color: #f59e0b; border: 1px solid rgba(245, 158, 11, 0.3);">⚠️ 首发涌现</span>`;
      } else {
        badgeHTML = `<span class="badge" style="background: rgba(107, 114, 128, 0.15); color: #9ca3af; border: 1px solid rgba(107, 114, 128, 0.3);">常态分布</span>`;
      }

      let knownFaultHTML = "";
      if (ev.is_known_fault || ev.rule_name) {
        const roleName = (ev.role === "origin") ? "原发" : ((ev.role === "symptom") ? "次生" : "");
        const layerStr = ev.layer ? `L${ev.layer}` : "";
        const tagExtra = (roleName || layerStr) ? ` [${[layerStr, roleName].filter(Boolean).join(" ")}]` : "";
        knownFaultHTML = `<span class="badge" style="background: rgba(236, 72, 153, 0.15); color: #ec4899; border: 1px solid rgba(236, 72, 153, 0.35); font-weight: bold;">🎯 已知故障: ${this.escape(ev.rule_name)}${tagExtra}</span>`;
      }

      let suggestionHTML = "";
      if (ev.suggestion) {
        suggestionHTML = `
          <div style="font-size: 11px; color: #38bdf8; background: rgba(56, 189, 248, 0.08); border-left: 2px solid #38bdf8; padding: 3px 8px; border-radius: 2px; margin-top: 4px; display: flex; align-items: flex-start; gap: 4px;">
            <span style="font-weight: bold; white-space: nowrap;">💡 专家线索:</span>
            <span>${this.escape(ev.suggestion)}</span>
          </div>
        `;
      }

      const levelColor = (ev.level === "ERROR" || ev.level === "FATAL" || ev.level === "CRITICAL") ? "#ef4444" : "#f59e0b";
      const lineSpan = ev.last_line && ev.last_line > ev.line_number
        ? `L${ev.line_number}-L${ev.last_line}`
        : `L${ev.line_number}`;

      let entitiesHTML = "";
      if (ev.affected_entities && ev.affected_entities.length > 0) {
        entitiesHTML = `
          <div style="display: flex; align-items: center; gap: 4px; flex-wrap: wrap; margin-top: 3px; font-size: 11px;">
            <span style="color: var(--text-dim); font-size: 10px;">🏷️ 实体:</span>
            ${ev.affected_entities.map(ent => `<span class="badge" style="background: rgba(14, 165, 233, 0.12); color: #38bdf8; border: 1px solid rgba(56, 189, 248, 0.25); font-family: monospace; font-size: 10px; padding: 1px 5px;">${this.escape(ent)}</span>`).join("")}
          </div>
        `;
      }

      let metricsHTML = "";
      if (ev.param_metrics) {
        const pm = ev.param_metrics;
        const spikeBadge = pm.spike_count > 0 
          ? `<span class="badge" style="background: rgba(239, 68, 68, 0.2); color: #ef4444; border: 1px solid rgba(239, 68, 68, 0.4); font-size: 10px; padding: 1px 5px; font-weight: bold;">💥 ${pm.spike_count}次长尾毛刺(&ge;1s)</span>`
          : "";
        metricsHTML = `
          <div style="display: flex; align-items: center; gap: 6px; flex-wrap: wrap; margin-top: 3px; font-size: 11px; background: rgba(0, 0, 0, 0.15); padding: 2px 6px; border-radius: 3px;">
            <span style="color: var(--text-dim); font-size: 10px;">⏱️ 耗时分布:</span>
            <span style="color: #94a3b8; font-family: monospace; font-size: 10px;">Min: <strong style="color: #38bdf8;">${pm.min}ms</strong></span>
            <span style="color: #94a3b8; font-family: monospace; font-size: 10px;">Avg: <strong style="color: #e2e8f0;">${pm.avg}ms</strong></span>
            <span style="color: #94a3b8; font-family: monospace; font-size: 10px;">P95: <strong style="color: #f59e0b;">${pm.p95}ms</strong></span>
            <span style="color: #94a3b8; font-family: monospace; font-size: 10px;">Max: <strong style="color: #ef4444;">${pm.max}ms</strong></span>
            ${spikeBadge}
            <span style="color: var(--text-dim); font-size: 10px;">(${pm.count}次采样)</span>
          </div>
        `;
      }

      const sampleRaw = (ev.template || ev.content || "").trim();
      const samplePreview = this.escape(sampleRaw).replace(/&lt;\*&gt;|<\*>/g, '<strong style="color: #60a5fa;">&lt;*&gt;</strong>');
      let sampleClean = this.escape(sampleRaw);
      if (sampleClean.length > 80) {
        sampleClean = sampleClean.slice(0, 80) + "...";
      }

      // 准确定位原始数组索引，避免过滤后误报关联错位
      const originalIdx = (this.singleFileAIContext?.events || []).indexOf(ev);
      const actionIdx = originalIdx >= 0 ? originalIdx : idx;

      const isExpanded = defaultExpandAll || (idx === 0);

      return `
        <div id="single-ai-event-card-${idx}" class="single-ai-cluster-card" style="display: flex; flex-direction: column; background: rgba(0, 0, 0, 0.2); border: 1px solid var(--border-color); border-radius: 6px; font-size: 12px; box-sizing: border-box; flex-shrink: 0; transition: border-color 0.2s, box-shadow 0.2s;">
          <div class="single-ai-cluster-header" onclick="app.toggleSingleAIEventCard(${idx})" style="display: flex; justify-content: space-between; align-items: center; padding: 7px 10px; cursor: pointer; user-select: none; background: rgba(255, 255, 255, 0.02); border-radius: 6px 6px 0 0;" title="点击展开/收起本项异常详情">
            <div style="display: flex; align-items: center; gap: 6px; flex-wrap: wrap; flex: 1; overflow: hidden; margin-right: 8px;">
              <span class="badge" style="background: ${levelColor}22; color: ${levelColor}; border: 1px solid ${levelColor}55; font-weight: bold; flex-shrink: 0;">${this.escape(ev.level || "ERR")}</span>
              ${knownFaultHTML}
              ${badgeHTML}
              <button type="button" class="btn btn-xs btn-outline-info" onclick="event.stopPropagation(); app.drillDownSingleFileLine(${ev.line_number})" title="一键下钻穿透到日志实际位置" style="padding: 1px 7px; font-size: 11px; font-family: monospace; flex-shrink: 0;">📍 ${lineSpan}</button>
              <span style="color: var(--text-dim); font-size: 11px; flex-shrink: 0;">(频次: <strong style="color: var(--text-primary);">${ev.count || 1}</strong>)</span>
              <span style="font-family: monospace; font-size: 11px; color: var(--text-secondary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; flex: 1; min-width: 80px;" title="${this.escape(sampleRaw)}">${sampleClean}</span>
            </div>
            <div style="display: flex; align-items: center; gap: 8px; flex-shrink: 0;" onclick="event.stopPropagation()">
              <span style="color: var(--text-dim); font-size: 11px; font-family: monospace;">${this.escape(ev.timestamp || "")}</span>
              <button type="button" class="btn btn-xs btn-outline-warning" onclick="app.quickSuppressSingleFileEvent(${actionIdx})" title="将此异常特征一键录入误报白名单，未来分析中自动屏蔽" style="padding: 1px 8px; font-size: 11px;">🛡️ 标记误报</button>
              <span id="single-ai-event-toggle-${idx}" style="font-size: 11px; color: var(--text-dim); width: 14px; text-align: center; cursor: pointer;" onclick="app.toggleSingleAIEventCard(${idx})">${isExpanded ? "▼" : "▶"}</span>
            </div>
          </div>
          <div id="single-ai-event-body-${idx}" class="single-ai-cluster-body" style="display: ${isExpanded ? "flex" : "none"}; flex-direction: column; gap: 5px; padding: 8px 10px; border-top: 1px solid rgba(255, 255, 255, 0.05); background: rgba(0, 0, 0, 0.12); border-radius: 0 0 6px 6px;">
            <div style="font-family: monospace; font-size: 11.5px; color: var(--text-primary); word-break: break-all; line-height: 1.45; background: rgba(0, 0, 0, 0.25); padding: 6px 8px; border-radius: 4px; border-left: 3px solid ${levelColor};" title="${this.escape(ev.template || ev.content || '')}">
              ${samplePreview}
            </div>
            ${entitiesHTML}
            ${metricsHTML}
            ${suggestionHTML}
          </div>
        </div>
      `;
    }).join("") + '<div style="height: 10px; flex-shrink: 0;"></div>';
  },

  filterSingleAIEvents(query) {
    query = (query || "").trim().toLowerCase();
    const clearBtn = document.getElementById("btn-clear-single-ai-search");
    if (clearBtn) {
      clearBtn.style.display = query ? "block" : "none";
    }

    const allEvents = this.singleFileAIContext?.events || [];
    if (!query) {
      this.renderSingleFileEvents(allEvents, false);
      return;
    }

    const filtered = allEvents.filter(ev => {
      const content = (ev.content || "").toLowerCase();
      const template = (ev.template || "").toLowerCase();
      const ruleName = (ev.rule_name || "").toLowerCase();
      const desc = (ev.description || "").toLowerCase();
      const sugg = (ev.suggestion || "").toLowerCase();
      const level = (ev.level || "").toLowerCase();
      const anomaly = (ev.anomaly_type || "").toLowerCase();
      const lineStr = String(ev.line_number || "");
      const lastLineStr = String(ev.last_line || "");
      const entitiesStr = (ev.affected_entities || []).join(" ").toLowerCase();

      return content.includes(query) ||
             template.includes(query) ||
             ruleName.includes(query) ||
             desc.includes(query) ||
             sugg.includes(query) ||
             level.includes(query) ||
             anomaly.includes(query) ||
             lineStr.includes(query) ||
             lastLineStr.includes(query) ||
             entitiesStr.includes(query);
    });

    this.renderSingleFileEvents(filtered, true);
  },

  clearSingleAIEventsSearch() {
    const searchInput = document.getElementById("single-ai-events-search");
    if (searchInput) {
      searchInput.value = "";
    }
    this.filterSingleAIEvents("");
  },

  initSingleAIEventsResizer() {
    if (this._singleAIEventsResizerInitialized) return;
    const resizer = document.getElementById("single-ai-events-resizer");
    const listEl = document.getElementById("single-ai-events-list");
    if (!resizer || !listEl || typeof resizer.addEventListener !== "function") return;

    this._singleAIEventsResizerInitialized = true;
    let startY = 0;
    let startHeight = 0;

    const onMouseMove = (e) => {
      const deltaY = e.clientY - startY;
      const newHeight = Math.max(100, Math.min(800, startHeight + deltaY));
      listEl.style.height = `${newHeight}px`;
    };

    const onMouseUp = () => {
      window.removeEventListener("mousemove", onMouseMove);
      window.removeEventListener("mouseup", onMouseUp);
      document.body.style.userSelect = "";
      document.body.style.cursor = "";
    };

    resizer.addEventListener("mousedown", (e) => {
      e.preventDefault();
      startY = e.clientY;
      startHeight = listEl.getBoundingClientRect().height;
      document.body.style.userSelect = "none";
      document.body.style.cursor = "row-resize";
      window.addEventListener("mousemove", onMouseMove);
      window.addEventListener("mouseup", onMouseUp);
    });
  },

  switchSingleAITab(tabName) {
    this.currentSingleAITab = tabName;
    const grid = document.querySelector("#modal-single-file-ai .single-ai-main-grid");
    if (grid) {
      grid.classList.remove("mode-report", "mode-events", "mode-copilot", "mode-all");
      grid.classList.add(`mode-${tabName}`);
    }
    const tabBtns = document.querySelectorAll("#single-ai-view-tabs .single-ai-tab-btn");
    tabBtns.forEach(btn => {
      const mode = btn.getAttribute("data-tab-mode") || btn.id.replace("tab-btn-single-ai-", "");
      if (mode === tabName) {
        btn.classList.add("active");
      } else {
        btn.classList.remove("active");
      }
    });
    const returnBtn = document.getElementById("btn-return-to-report");
    if (returnBtn) {
      returnBtn.style.display = (tabName === "events") ? "inline-flex" : "none";
    }
    if (tabName === "copilot") {
      setTimeout(() => {
        const msgs = document.getElementById("single-ai-chat-messages");
        if (msgs) msgs.scrollTop = msgs.scrollHeight;
        const input = document.getElementById("single-ai-chat-input");
        if (input) input.focus();
      }, 50);
    }
  },

  scrollToSingleAIEvents() {
    this.switchSingleAITab("events");
    const card = document.getElementById("single-ai-events-card");
    if (card) {
      card.classList.remove("highlight-pulse");
      void card.offsetWidth; // trigger reflow
      card.classList.add("highlight-pulse");
      setTimeout(() => card.classList.remove("highlight-pulse"), 2500);
    }
  },

  scrollToSingleAIReport() {
    this.switchSingleAITab("report");
    const reportEl = document.getElementById("single-ai-content");
    if (reportEl) {
      reportEl.scrollIntoView({ behavior: "smooth", block: "start" });
    }
  },

  checkAndApplyDensityMode() {
    const modal = document.getElementById("modal-single-file-ai");
    if (!modal) return;
    if (window.innerHeight <= 760 || window.innerWidth < 1400) {
      modal.classList.add("density-compact");
    } else {
      modal.classList.remove("density-compact");
    }
  },

  initDensityResizeObserver() {
    if (this._densityResizeObserverInitialized) return;
    this._densityResizeObserverInitialized = true;
    if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
      window.addEventListener("resize", () => {
        const modal = document.getElementById("modal-single-file-ai");
        if (modal && (modal.classList.contains("active") || modal.classList.contains("open") || modal.style.display === "flex")) {
          this.checkAndApplyDensityMode();
        }
      });
    }
  },

  toggleSingleAISaliencyList() {
    const listEl = document.getElementById("single-ai-saliency-list");
    const iconEl = document.getElementById("single-ai-saliency-toggle-icon");
    if (!listEl) return;
    const isHidden = listEl.style.display === "none";
    listEl.style.display = isHidden ? "flex" : "none";
    if (iconEl) {
      iconEl.innerText = isHidden ? "▼ 收起" : "▶ 点击展开";
    }
  },

  renderSingleAISaliencyEvents(saliencyEvents) {
    const container = document.getElementById("single-ai-saliency-container");
    const countEl = document.getElementById("single-ai-saliency-count");
    const listEl = document.getElementById("single-ai-saliency-list");
    if (!container || !listEl) return;

    if (!saliencyEvents || saliencyEvents.length === 0) {
      container.style.display = "none";
      listEl.innerHTML = "";
      return;
    }

    container.style.display = "block";
    if (countEl) countEl.innerText = saliencyEvents.length;

    const categoryBadgeColors = {
      "CONFIG_LIFECYCLE": { bg: "rgba(168, 85, 247, 0.15)", text: "#c084fc", border: "rgba(168, 85, 247, 0.3)" },
      "TOPOLOGY": { bg: "rgba(59, 130, 246, 0.15)", text: "#60a5fa", border: "rgba(59, 130, 246, 0.3)" },
      "RESOURCE": { bg: "rgba(245, 158, 11, 0.15)", text: "#fbbf24", border: "rgba(245, 158, 11, 0.3)" },
      "STORAGE": { bg: "rgba(239, 68, 68, 0.15)", text: "#f87171", border: "rgba(239, 68, 68, 0.3)" },
      "NETWORK": { bg: "rgba(20, 184, 166, 0.15)", text: "#2dd4bf", border: "rgba(20, 184, 166, 0.3)" },
    };

    listEl.innerHTML = saliencyEvents.map((item) => {
      const catStyle = categoryBadgeColors[item.category] || { bg: "rgba(99, 102, 241, 0.15)", text: "#818cf8", border: "rgba(99, 102, 241, 0.3)" };
      return `
        <div style="display: flex; align-items: center; justify-content: space-between; gap: 8px; padding: 4px 8px; background: rgba(0, 0, 0, 0.2); border: 1px solid var(--border-color); border-radius: 3px; font-size: 11px;">
          <div style="display: flex; align-items: center; gap: 6px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; flex: 1;">
            <span class="badge" style="background: ${catStyle.bg}; color: ${catStyle.text}; border: 1px solid ${catStyle.border}; font-size: 10px; padding: 1px 5px; flex-shrink: 0;">${this.escape(item.category || "INFO")}</span>
            <button type="button" class="btn btn-xs btn-outline-info" onclick="app.drillDownSingleFileLine(${item.line_number})" title="一键下钻穿透到此行" style="padding: 0 5px; font-size: 10px; font-family: monospace; flex-shrink: 0;">L${item.line_number}</button>
            <span style="font-family: monospace; color: var(--text-secondary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap;" title="${this.escape(item.content)}">${this.escape(item.content)}</span>
          </div>
          <span style="color: var(--text-dim); font-size: 10px; font-family: monospace; flex-shrink: 0;">${this.escape(item.timestamp || "")}</span>
        </div>
      `;
    }).join("");
  },

  toggleSingleAIEventsList() {
    const listEl = document.getElementById("single-ai-events-list");
    const iconEl = document.getElementById("single-ai-events-toggle-icon");
    const resizerEl = document.getElementById("single-ai-events-resizer");
    if (!listEl) return;
    const isHidden = listEl.style.display === "none";
    listEl.style.display = isHidden ? "flex" : "none";
    if (resizerEl) resizerEl.style.display = isHidden ? "flex" : "none";
    if (iconEl) iconEl.innerText = isHidden ? "▼ 收起" : "▶ 展开";
  },

  toggleSingleAIEventCard(idx, forceState) {
    const body = document.getElementById(`single-ai-event-body-${idx}`);
    const toggleIcon = document.getElementById(`single-ai-event-toggle-${idx}`);
    const card = document.getElementById(`single-ai-event-card-${idx}`);
    if (!body) return;

    const willExpand = (typeof forceState === "boolean") ? forceState : (body.style.display === "none");
    body.style.display = willExpand ? "flex" : "none";
    if (toggleIcon) {
      toggleIcon.innerText = willExpand ? "▼" : "▶";
    }
    if (card) {
      if (willExpand) {
        card.style.borderColor = "rgba(99, 102, 241, 0.4)";
        card.style.boxShadow = "0 2px 8px rgba(0, 0, 0, 0.25)";
      } else {
        card.style.borderColor = "var(--border-color)";
        card.style.boxShadow = "none";
      }
    }
  },

  toggleAllSingleAIEventsCards(expand) {
    const allBodies = document.querySelectorAll(".single-ai-cluster-body");
    allBodies.forEach((body) => {
      const id = body.id;
      if (id && id.startsWith("single-ai-event-body-")) {
        const idx = id.replace("single-ai-event-body-", "");
        this.toggleSingleAIEventCard(idx, expand);
      }
    });
  },

  toggleSingleAiTracesCollapse() {
    const listEl = document.getElementById("single-ai-agent-traces-list");
    const iconEl = document.getElementById("single-ai-agent-traces-toggle-icon");
    if (!listEl) return;
    const isHidden = listEl.style.display === "none";
    listEl.style.display = isHidden ? "flex" : "none";
    if (iconEl) {
      iconEl.innerText = isHidden ? "▼" : "▶";
    }
  },

  appendSingleAiAgentThought(thought, hop) {
    if (hop > 50) return;
    const card = document.getElementById("single-ai-agent-traces-card");
    const listEl = document.getElementById("single-ai-agent-traces-list");
    const hopsCount = document.getElementById("single-ai-agent-hops-count");
    if (card) card.style.display = "block";
    if (hopsCount) hopsCount.innerText = `${hop} 跳`;
    if (!listEl) return;

    let hopBlock = document.getElementById(`single-ai-hop-${hop}`);
    if (!hopBlock) {
      hopBlock = document.createElement("div");
      hopBlock.id = `single-ai-hop-${hop}`;
      hopBlock.className = "agent-hop-block";
      hopBlock.style.cssText = "background: rgba(0,0,0,0.25); border: 1px solid rgba(99,102,241,0.25); border-radius: 6px; padding: 10px;";
      listEl.appendChild(hopBlock);
    }

    hopBlock.innerHTML = `
      <div style="font-weight: 600; font-size: 12px; color: #a5b4fc; margin-bottom: 6px; display: flex; align-items: center; justify-content: space-between;">
        <span>第 ${hop} 跳自主下钻 (Hop #${hop})</span>
        <span class="badge" style="background: rgba(99,102,241,0.2); color: #818cf8; font-size: 10px;">思考中...</span>
      </div>
      <div class="agent-thought-box" style="font-size: 11.5px; color: #e2e8f0; line-height: 1.5; margin-bottom: 6px; background: rgba(99,102,241,0.08); padding: 6px 10px; border-radius: 4px; border-left: 3px solid #6366f1;">
        <strong>🧠 思考动因:</strong> ${this.escape(thought)}
      </div>
      <div id="single-ai-hop-${hop}-action-area"></div>
    `;
  },

  appendSingleAiAgentAction(action, input, hop) {
    if (hop > 50) return;
    const hopBlock = document.getElementById(`single-ai-hop-${hop}`);
    if (!hopBlock) return;
    const actionArea = document.getElementById(`single-ai-hop-${hop}-action-area`);
    if (!actionArea) return;

    actionArea.innerHTML = `
      <div style="font-size: 11.5px; color: #fbbf24; margin-top: 6px; background: rgba(245,158,11,0.08); padding: 6px 10px; border-radius: 4px; border-left: 3px solid #f59e0b;">
        <div style="display: flex; align-items: center; justify-content: space-between;">
          <span><strong>⚡ 发起下钻工具:</strong> <code style="background: rgba(0,0,0,0.3); padding: 2px 5px; border-radius: 3px; color: #fde68a;">${this.escape(action)}</code></span>
        </div>
        ${input ? `<div style="margin-top: 4px; font-family: monospace; font-size: 11px; color: var(--text-dim); word-break: break-all;">参数: ${this.escape(input)}</div>` : ''}
      </div>
      <div id="single-ai-hop-${hop}-obs-area" style="margin-top: 6px;">
        <div class="ai-streaming-cursor" style="display: inline-block;"></div>
        <span style="font-size: 11px; color: var(--text-dim); margin-left: 6px;">正在对端微时间窗口检索客观日志证据...</span>
      </div>
    `;
  },

  appendSingleAiAgentObservation(observation, hop) {
    if (hop > 50) return;
    const obsArea = document.getElementById(`single-ai-hop-${hop}-obs-area`);
    if (!obsArea) return;

    let obsText = observation || "";
    if (obsText.length > 5000) {
      obsText = obsText.substring(0, 5000) + "\n... (已截断超出缓冲区的对端证据)";
    }

    obsArea.innerHTML = `
      <details style="margin-top: 6px; background: rgba(16,185,129,0.05); border: 1px solid rgba(16,185,129,0.25); border-radius: 4px; padding: 6px 10px;" open>
        <summary style="font-size: 11.5px; font-weight: 600; color: #10b981; cursor: pointer; user-select: none;">
          🔍 客观对端证据回传 (点击展开/折叠)
        </summary>
        <pre style="margin: 6px 0 0 0; font-size: 11px; font-family: monospace; white-space: pre-wrap; color: #a7f3d0; max-height: 180px; overflow-y: auto;">${this.escape(obsText)}</pre>
      </details>
    `;

    const statusBadge = document.getElementById("single-ai-agent-status-badge");
    if (statusBadge) statusBadge.innerText = `第 ${hop} 跳证据已捕获`;
  },

  renderSingleAiAgentTraces(traces) {
    const card = document.getElementById("single-ai-agent-traces-card");
    const listEl = document.getElementById("single-ai-agent-traces-list");
    const hopsCount = document.getElementById("single-ai-agent-hops-count");
    const statusBadge = document.getElementById("single-ai-agent-status-badge");
    if (!card || !listEl) return;

    if (!traces || traces.length === 0) {
      card.style.display = "none";
      listEl.innerHTML = "";
      return;
    }

    card.style.display = "block";
    const cappedTraces = traces.slice(0, 50);
    const actualHops = cappedTraces.filter(t => (t.tool_name || "").toLowerCase() === "querypeerlog").length;
    if (hopsCount) hopsCount.innerText = `${actualHops} 跳 (${cappedTraces.length} 步操作)`;
    if (statusBadge) statusBadge.innerText = `证据链下钻完毕 (耗时 ${cappedTraces.reduce((acc, t) => acc + (t.duration_ms || 0), 0)}ms)`;

    listEl.innerHTML = cappedTraces.map((t, idx) => {
      const hopIdx = t.hop_index || idx + 1;
      const isPeer = (t.tool_name || "").toLowerCase() === "querypeerlog";
      const toolColor = isPeer ? "#818cf8" : "#38bdf8";
      const targetBadge = t.target ? `<span class="badge" style="background: rgba(99,102,241,0.2); color: #a5b4fc; font-size: 10px; margin-left: 6px;">目标: ${this.escape(t.target)}</span>` : "";
      const fileBadge = t.resolved_file ? `<span class="badge" style="background: rgba(16,185,129,0.15); color: #10b981; font-size: 10px; margin-left: 4px;" title="物理对应文件: ${this.escape(t.resolved_file)}">文件: ${this.escape(t.resolved_file)}</span>` : "";
      const matchedBadge = t.lines_matched ? `<span class="badge" style="background: rgba(245,158,11,0.15); color: #f59e0b; font-size: 10px; margin-left: 4px;">命中 ${t.lines_matched} 行</span>` : "";

      return `
        <div class="agent-hop-block" style="background: rgba(0,0,0,0.25); border: 1px solid rgba(99,102,241,0.25); border-radius: 6px; padding: 10px;">
          <div style="font-weight: 600; font-size: 12px; color: #a5b4fc; margin-bottom: 6px; display: flex; align-items: center; justify-content: space-between;">
            <div style="display: flex; align-items: center; flex-wrap: wrap; gap: 4px;">
              <span>第 ${hopIdx} 步: <code style="color: ${toolColor}; background: rgba(0,0,0,0.3); padding: 1px 4px; border-radius: 3px;">${this.escape(t.tool_name)}</code></span>
              ${targetBadge}
              ${fileBadge}
              ${matchedBadge}
            </div>
            <span style="font-size: 10px; color: var(--text-dim);">${t.duration_ms || 0}ms</span>
          </div>

          ${t.thought ? `
            <div class="agent-thought-box" style="font-size: 11.5px; color: #e2e8f0; line-height: 1.5; margin-bottom: 6px; background: rgba(99,102,241,0.08); padding: 6px 10px; border-radius: 4px; border-left: 3px solid #6366f1;">
              <strong>🧠 思考动因:</strong> ${this.escape(t.thought)}
            </div>
          ` : ''}

          ${t.action_input ? `
            <div style="font-size: 11px; font-family: monospace; color: var(--text-dim); margin-bottom: 6px; background: rgba(0,0,0,0.2); padding: 4px 8px; border-radius: 3px; word-break: break-all;">
              入参: ${this.escape(t.action_input)}
            </div>
          ` : ''}

          ${t.observation ? `
            <details style="background: rgba(16,185,129,0.05); border: 1px solid rgba(16,185,129,0.25); border-radius: 4px; padding: 6px 10px;" open>
              <summary style="font-size: 11.5px; font-weight: 600; color: #10b981; cursor: pointer; user-select: none;">
                🔍 客观对端证据回传
              </summary>
              <pre style="margin: 6px 0 0 0; font-size: 11px; font-family: monospace; white-space: pre-wrap; color: #a7f3d0; max-height: 180px; overflow-y: auto;">${this.escape(t.observation)}</pre>
            </details>
          ` : ''}
        </div>
      `;
    }).join("");
  },

  drillDownSingleFileLine(lineNo) {
    if (!this.singleFileAIContext || !this.singleFileAIContext.archiveID || !this.singleFileAIContext.filePath) return;
    const archiveID = this.singleFileAIContext.archiveID;
    const filePath = this.singleFileAIContext.filePath;
    this.fromSingleFileAI = true;
    if (typeof this.viewFiles === "function") {
      this.viewFiles(archiveID, filePath, lineNo);
    } else if (typeof app.viewFiles === "function") {
      app.viewFiles(archiveID, filePath, lineNo);
    }
  },

  returnToSingleFileAI() {
    this.closeModal("modal-file-browser");
    const singleAiModal = document.getElementById("modal-single-file-ai");
    if (singleAiModal) {
      this.openModal("modal-single-file-ai");
    }
    const retSingleAiBtn = document.getElementById("btn-return-single-ai");
    if (retSingleAiBtn) retSingleAiBtn.style.display = "none";
    this.fromSingleFileAI = false;
  },

  quickSuppressSingleFileEvent(idx) {
    const ev = (this.singleFileAIContext?.events || [])[idx];
    if (!ev) return;
    const filePath = this.singleFileAIContext.filePath || "";
    let pattern = (ev.template || ev.content || "").trim();
    if (pattern.includes("\n")) {
      pattern = pattern.split("\n")[0].trim();
    }
    const isTemplate = pattern.includes("<*>");
    this.openAddNoiseModal({
      filePath: filePath,
      pattern: pattern,
      matchType: isTemplate ? "template" : "exact",
      reason: `单文件[${filePath}]自动标记误报 (${isTemplate ? '聚类模式通配' : '特征行'}: L${ev.line_number})`
    });
  },

  stopSingleFileCopilotChat() {
    if (this.singleFileChatAbortCtrl) {
      this.singleFileChatAbortCtrl.abort();
      this.singleFileChatAbortCtrl = null;
    }
    const stopBtn = document.getElementById("btn-single-ai-chat-stop");
    if (stopBtn) stopBtn.style.display = "none";
    const sendBtn = document.getElementById("btn-single-ai-chat-send");
    if (sendBtn) {
      sendBtn.disabled = false;
      sendBtn.innerHTML = "发送";
    }
  },

  async sendSingleFileCopilotChat() {
    const inputEl = document.getElementById("single-ai-chat-input");
    const sendBtn = document.getElementById("btn-single-ai-chat-send");
    const stopBtn = document.getElementById("btn-single-ai-chat-stop");
    const msgContainer = document.getElementById("single-ai-chat-messages");
    if (!inputEl || !this.singleFileAIContext) return;

    const question = inputEl.value.trim();
    if (!question) return;

    if (this.singleFileChatAbortCtrl) {
      this.singleFileChatAbortCtrl.abort();
    }
    this.singleFileChatAbortCtrl = new AbortController();

    inputEl.value = "";
    if (sendBtn) {
      sendBtn.disabled = true;
    }
    if (stopBtn) {
      stopBtn.style.display = "inline-flex";
    }

    if (!this.singleFileAIContext.chatHistory) {
      this.singleFileAIContext.chatHistory = [];
    }

    this.singleFileAIContext.chatHistory.push({ role: "user", content: question });

    if (msgContainer.children.length === 1 && msgContainer.innerText.includes("报告生成后")) {
      msgContainer.innerHTML = "";
    }

    const assistantMsgId = "copilot-msg-ai-" + Date.now();

    const userDiv = document.createElement("div");
    userDiv.style.alignSelf = "flex-end";
    userDiv.style.maxWidth = "85%";
    userDiv.style.padding = "8px 12px";
    userDiv.style.borderRadius = "8px 8px 0 8px";
    userDiv.style.background = "#4f46e5";
    userDiv.style.color = "#ffffff";
    userDiv.style.lineHeight = "1.5";
    userDiv.innerHTML = `<strong>👤 追问:</strong> ${this.escape(question)}`;
    msgContainer.appendChild(userDiv);

    const aiDiv = document.createElement("div");
    aiDiv.id = assistantMsgId;
    aiDiv.style.alignSelf = "flex-start";
    aiDiv.style.maxWidth = "90%";
    aiDiv.style.padding = "8px 12px";
    aiDiv.style.borderRadius = "8px 8px 8px 0";
    aiDiv.style.background = "var(--bg-primary)";
    aiDiv.style.border = "1px solid var(--border-color)";
    aiDiv.style.lineHeight = "1.6";
    aiDiv.innerHTML = `<strong>🤖 AI 专家:</strong> <span class="ai-streaming-cursor"></span>`;
    msgContainer.appendChild(aiDiv);
    msgContainer.scrollTop = msgContainer.scrollHeight;

    const token = localStorage.getItem("token") || "";
    let aiBuffer = "";

    try {
      // 前端轻量安全防护：最多携带最近 15 轮 (30 条) 历史
      const fullHistory = this.singleFileAIContext.chatHistory.slice(0, -1);
      const guardedHistory = fullHistory.length > 30 ? fullHistory.slice(-30) : fullHistory;

      const payload = {
        archive_id: this.singleFileAIContext.archiveID,
        file_path: this.singleFileAIContext.filePath,
        question: question,
        history: guardedHistory,
        context_summary: (this.singleFileAIContext.finalContent || this.singleFileAIContext.buffer || "").slice(0, 1500)
      };

      const res = await fetch("/api/reports/ai-stream-file/chat", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "Authorization": token ? `Bearer ${token}` : ""
        },
        body: JSON.stringify(payload),
        signal: this.singleFileChatAbortCtrl.signal
      });

      if (!res.ok) {
        throw new Error(await res.text());
      }

      const reader = res.body.getReader();
      const decoder = new TextDecoder("utf-8");
      let partialLine = "";

      while (true) {
        const { done, value } = await reader.read();
        if (done) break;

        const text = decoder.decode(value, { stream: true });
        const lines = (partialLine + text).split("\n");
        partialLine = lines.pop();

        for (const line of lines) {
          const trimmed = line.trim();
          if (!trimmed || !trimmed.startsWith("data: ")) continue;
          const dataStr = trimmed.substring(6).trim();
          if (dataStr === "[DONE]") break;

          try {
            const ev = JSON.parse(dataStr);
            if (ev.type === "chunk" && ev.chunk) {
              aiBuffer += ev.chunk;
              aiDiv.innerHTML = `<strong>🤖 AI 专家:</strong> ` + this.formatMarkdown(aiBuffer) + `<span class="ai-streaming-cursor"></span>`;
              msgContainer.scrollTop = msgContainer.scrollHeight;
            } else if (ev.type === "error") {
              aiBuffer += `\n❌ 追问失败: ${ev.error}`;
              aiDiv.innerHTML = `<strong>🤖 AI 专家:</strong> ` + this.formatMarkdown(aiBuffer);
            }
          } catch (e) {
            // ignore non-json
          }
        }
      }

      aiDiv.innerHTML = `<strong>🤖 AI 专家:</strong> ` + this.formatMarkdown(aiBuffer);
      this.singleFileAIContext.chatHistory.push({ role: "assistant", content: aiBuffer });
    } catch (err) {
      if (err.name === "AbortError") {
        if (aiBuffer && aiBuffer.trim()) {
          aiBuffer += `\n\n> ⚠️ **用户已停止追问生成**`;
          aiDiv.innerHTML = `<strong>🤖 AI 专家:</strong> ` + this.formatMarkdown(aiBuffer);
        } else {
          aiDiv.innerHTML = `<strong>🤖 AI 专家:</strong> <span style="color: #f59e0b;">⚠️ 用户已停止生成</span>`;
        }
      } else if (aiBuffer && aiBuffer.trim()) {
        aiBuffer += `\n\n> ⚠️ **网络中断**: ${this.escape(err.message)} (已为您保留已生成的回答)`;
        aiDiv.innerHTML = `<strong>🤖 AI 专家:</strong> ` + this.formatMarkdown(aiBuffer);
        this.singleFileAIContext.chatHistory.push({ role: "assistant", content: aiBuffer });
      } else {
        aiDiv.innerHTML = `<strong>🤖 AI 专家:</strong> <span style="color: #ef4444;">❌ 追问请求失败: ${this.escape(err.message)}</span>`;
      }
    } finally {
      this.singleFileChatAbortCtrl = null;
      if (stopBtn) stopBtn.style.display = "none";
      if (sendBtn) sendBtn.disabled = false;
      const turnBadge = document.getElementById("single-ai-chat-turn-badge");
      if (turnBadge && this.singleFileAIContext && this.singleFileAIContext.chatHistory) {
        const turns = Math.floor(this.singleFileAIContext.chatHistory.length / 2);
        turnBadge.innerText = `已记忆 ${turns} 轮`;
      }
      msgContainer.scrollTop = msgContainer.scrollHeight;
    }
  },

  clearSingleFileChatHistory() {
    if (!this.singleFileAIContext) return;
    if (!confirm("确定清空当前单文件 Copilot 的多轮排障记忆并开启新排障话题吗？")) return;
    this.singleFileAIContext.chatHistory = [];
    const msgContainer = document.getElementById("single-ai-chat-messages");
    if (msgContainer) {
      msgContainer.innerHTML = '<div style="color: var(--text-dim); text-align: center; padding: 16px 0;">已开启全新排障话题。您可以针对该日志推演结果继续追问。</div>';
    }
    const turnBadge = document.getElementById("single-ai-chat-turn-badge");
    if (turnBadge) {
      turnBadge.innerText = "已记忆 0 轮";
    }

    // 异步通知后端清理 Session 状态机
    const token = localStorage.getItem("token") || "";
    const aid = encodeURIComponent(this.singleFileAIContext.archiveID || "");
    const fp = encodeURIComponent(this.singleFileAIContext.filePath || "");
    fetch(`/api/reports/ai-stream-file/chat?archive_id=${aid}&file_path=${fp}`, {
      method: "DELETE",
      headers: { "Authorization": token ? `Bearer ${token}` : "" }
    }).catch(() => {});
  },

  async loadSingleFileChatHistory(archiveID, filePath) {
    if (!archiveID || !filePath) return;
    const token = localStorage.getItem("token") || "";
    try {
      const res = await fetch(`/api/reports/ai-stream-file/chat?archive_id=${encodeURIComponent(archiveID)}&file_path=${encodeURIComponent(filePath)}`, {
        headers: { "Authorization": token ? `Bearer ${token}` : "" }
      });
      if (!res.ok) return;
      const data = await res.json();
      if (data && data.turns && data.turns.length > 0) {
        if (!this.singleFileAIContext || this.singleFileAIContext.archiveID !== archiveID || this.singleFileAIContext.filePath !== filePath) return;
        this.singleFileAIContext.chatHistory = [];
        const msgContainer = document.getElementById("single-ai-chat-messages");
        if (msgContainer) msgContainer.innerHTML = "";

        data.turns.forEach(t => {
          this.singleFileAIContext.chatHistory.push({ role: "user", content: t.user_message });
          if (msgContainer) {
            const userDiv = document.createElement("div");
            userDiv.style.alignSelf = "flex-end";
            userDiv.style.maxWidth = "85%";
            userDiv.style.padding = "8px 12px";
            userDiv.style.borderRadius = "8px 8px 0 8px";
            userDiv.style.background = "#4f46e5";
            userDiv.style.color = "#ffffff";
            userDiv.style.lineHeight = "1.5";
            userDiv.innerHTML = `<strong>👤 追问:</strong> ${this.escape(t.user_message)}`;
            msgContainer.appendChild(userDiv);
          }

          this.singleFileAIContext.chatHistory.push({ role: "assistant", content: t.assistant_answer });
          if (msgContainer) {
            const aiDiv = document.createElement("div");
            aiDiv.style.alignSelf = "flex-start";
            aiDiv.style.maxWidth = "90%";
            aiDiv.style.padding = "8px 12px";
            aiDiv.style.borderRadius = "8px 8px 8px 0";
            aiDiv.style.background = "var(--bg-primary)";
            aiDiv.style.border = "1px solid var(--border-color)";
            aiDiv.style.lineHeight = "1.6";
            aiDiv.innerHTML = `<strong>🤖 AI 专家:</strong> ` + this.formatMarkdown(t.assistant_answer);
            msgContainer.appendChild(aiDiv);
          }
        });

        const turnBadge = document.getElementById("single-ai-chat-turn-badge");
        if (turnBadge) {
          turnBadge.innerText = `已记忆 ${data.turns.length} 轮`;
        }
        if (msgContainer) msgContainer.scrollTop = msgContainer.scrollHeight;
      }
    } catch (e) {
      // 容错忽略
    }
  },

  exportCopilotTroubleshootingReport() {
    if (!this.singleFileAIContext || !this.singleFileAIContext.archiveID) {
      alert("当前暂无可导出的排障会话");
      return;
    }
    const token = localStorage.getItem("token") || "";
    const aid = encodeURIComponent(this.singleFileAIContext.archiveID);
    const fp = encodeURIComponent(this.singleFileAIContext.filePath || "");
    const url = `/api/reports/ai-copilot/export?archive_id=${aid}&file_path=${fp}&token=${encodeURIComponent(token)}`;
    const a = document.createElement("a");
    a.href = url;
    a.download = `copilot-troubleshooting-${this.singleFileAIContext.archiveID}.md`;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
  },

  exportSingleFileReportMarkdown() {
    if (!this.singleFileAIContext) {
      alert("当前暂无可导出的推演报告");
      return;
    }
    const filePath = this.singleFileAIContext.filePath || "unknown.log";
    const archiveID = this.singleFileAIContext.archiveID || "";
    const s = this.singleFileAIContext.stats || {};
    const finalContent = this.singleFileAIContext.finalContent || this.singleFileAIContext.buffer || "(暂无分析内容)";

    const header = [
      `# 单日志文件 AI 智能深度分析与根因推演事故报告`,
      `- **目标日志**: \`${filePath}\``,
      `- **所属归档**: \`${archiveID}\``,
      `- **扫描行数**: ${(s.total_lines_scanned || s.totalLines || 0).toLocaleString()} 行 (耗时: ${s.duration_ms || s.scanDurationMs || 0} ms)`,
      `- **检出告警**: ${(s.matched_level_lines || s.matchedWarnError || 0).toLocaleString()} 行`,
      `- **白名单消噪**: ${(s.suppressed_noises || s.suppressedNoise || 0).toLocaleString()} 行 (消噪率: ${(s.noise_suppression_rate || 0).toFixed(1)}%)`,
      `- **提炼核心聚类**: ${(s.filtered_core_lines || s.clusterCount || 0).toLocaleString()} 类`,
      `- **报告导出时间**: ${new Date().toLocaleString()}`,
      `\n---\n`
    ].join("\n");

    const fullMarkdown = header + "\n" + finalContent;
    const blob = new Blob([fullMarkdown], { type: "text/markdown;charset=utf-8" });
    const blobURL = URL.createObjectURL(blob);
    const a = document.createElement("a");
    const baseName = filePath.split("/").pop() || "log";
    a.download = `${baseName}_ai_diagnosis_report.md`;
    a.href = blobURL;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    URL.revokeObjectURL(blobURL);
  },

  toggleSingleFileAIMaximize() {
    const modal = document.getElementById("modal-single-file-ai");
    if (!modal) return;
    const isMax = modal.classList.toggle("maximized");
    const icon = document.getElementById("icon-single-ai-maximize");
    const btn = document.getElementById("btn-single-ai-maximize");
    if (icon) {
      icon.textContent = isMax ? "🗗" : "⛶";
    }
    if (btn) {
      btn.title = isMax ? "还原窗口大小 (支持双击标题栏切换)" : "最大化占满浏览器 (支持双击标题栏切换)";
    }
  },

  async copySingleFileAIReport() {
    const text = (this.singleFileAIContext && (this.singleFileAIContext.finalContent || this.singleFileAIContext.buffer))
      ? (this.singleFileAIContext.finalContent || this.singleFileAIContext.buffer)
      : (document.getElementById("single-ai-content")?.innerText || "");

    if (!text.trim()) {
      alert("当前暂无可复制的推演报告内容");
      return;
    }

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
      alert("AI 单文件诊断推演最终结论已成功复制到剪贴板！");
    } catch (e) {
      alert("复制失败: " + e.message);
    }
  },

  // ================= 业务流多组件联合 AI 诊断 =================

  workflowAIContext: null,

  async openWorkflowAIDialog(archiveID) {
    if (!archiveID) {
      archiveID = this.currentArchiveId || (this.archives && this.archives.length > 0 ? this.archives[0].id : "");
    }
    if (!archiveID) {
      alert("请先选择目标日志包");
      return;
    }

    this.workflowAIContext = {
      archiveID: archiveID,
      detectedCategory: "",
      availableWorkflows: [],
      currentStages: [],
      availableFiles: [],
      buffer: "",
    };

    this.openModal("modal-workflow-ai");

    const categoryBadge = document.getElementById("wf-ai-detected-category-badge");
    const tplSelect = document.getElementById("wf-ai-template-select");
    const stagesContainer = document.getElementById("wf-ai-stages-container");
    const statusBanner = document.getElementById("wf-ai-status-banner");
    const reportCard = document.getElementById("wf-ai-report-card");
    const contentEl = document.getElementById("wf-ai-content");
    const startBtn = document.getElementById("btn-start-wf-ai");
    const stopBtn = document.getElementById("btn-stop-wf-ai");

    if (categoryBadge) categoryBadge.innerText = "服务: 正在匹配...";
    if (statusBanner) statusBanner.style.display = "none";
    if (reportCard) reportCard.style.display = "none";
    if (contentEl) contentEl.innerHTML = "";
    if (stopBtn) stopBtn.style.display = "none";
    if (startBtn) {
      startBtn.disabled = false;
      startBtn.innerHTML = "🚀 发起联合推演";
    }

    // 1. 获取当前日志包中所有解包出的日志文件列表
    try {
      const filesRes = await this.api(`/api/archives/${encodeURIComponent(archiveID)}/files`);
      if (filesRes.ok) {
        const filesData = await filesRes.json();
        const fileList = Array.isArray(filesData) ? filesData : (filesData.files || []);
        this.workflowAIContext.availableFiles = fileList
          .filter(f => !f.is_directory)
          .map(f => f.relative_path || f.path || f.name);
      }
    } catch (e) {
      console.warn("读取日志包文件列表异常:", e);
    }

    // 2. 根据日志服务分类获取生效的业务流模板列表
    try {
      const wfRes = await this.api(`/api/ai/workflows?archive_id=${encodeURIComponent(archiveID)}`);
      if (wfRes.ok) {
        const wfData = await wfRes.json();
        this.workflowAIContext.detectedCategory = wfData.detected_category || "Generic";
        this.workflowAIContext.availableWorkflows = wfData.workflows || [];

        if (categoryBadge) {
          categoryBadge.innerText = `服务: ${this.workflowAIContext.detectedCategory}`;
        }

        if (tplSelect) {
          let html = `<option value="">-- [即席自定义编排] (自由添加并绑定文件) --</option>`;
          this.workflowAIContext.availableWorkflows.forEach(wf => {
            html += `<option value="${this.escape(wf.id)}">${this.escape(wf.name)} (适用: ${this.escape(wf.storage_type || '通用')})</option>`;
          });
          tplSelect.innerHTML = html;
        }

        if (this.workflowAIContext.availableWorkflows.length > 0) {
          tplSelect.value = this.workflowAIContext.availableWorkflows[0].id;
          this.onWorkflowTemplateSelected();
        } else {
          // 初始化 2 个默认空白即席阶段供用户直接挑选文件
          this.workflowAIContext.currentStages = [
            { step: 1, name: "网关/接入层", component_name: "Gateway", file_path: "", expected_action: "处理客户端请求接入与转发" },
            { step: 2, name: "核心服务/存储层", component_name: "Storage", file_path: "", expected_action: "业务处理或数据持久化" }
          ];
          this.autoMatchStageFiles();
          this.renderWorkflowStages();
        }
      }
    } catch (e) {
      alert("加载服务业务流模板失败: " + e.message);
    }
  },

  onWorkflowTemplateSelected() {
    const tplSelect = document.getElementById("wf-ai-template-select");
    const wfID = tplSelect ? tplSelect.value : "";
    const descEl = document.getElementById("wf-ai-template-desc");

    if (!wfID) {
      if (descEl) descEl.innerText = "💡 当前处于即席自由编排模式。您可以自由添加流转阶段，并从当前日志包的文件列表中指定对应的组件日志。";
      if (!this.workflowAIContext.currentStages || this.workflowAIContext.currentStages.length === 0) {
        this.workflowAIContext.currentStages = [
          { step: 1, name: "阶段 1", component_name: "ComponentA", file_path: "", expected_action: "" },
          { step: 2, name: "阶段 2", component_name: "ComponentB", file_path: "", expected_action: "" }
        ];
      }
      this.autoMatchStageFiles();
      this.renderWorkflowStages();
      return;
    }

    const tpl = (this.workflowAIContext.availableWorkflows || []).find(w => w.id === wfID);
    if (!tpl) return;

    if (descEl) {
      descEl.innerText = `💡 ${tpl.description || '已自动加载当前服务生效的业务流模板。各阶段日志已根据特征完成自适应绑定。'}`;
    }

    this.workflowAIContext.currentStages = JSON.parse(JSON.stringify(tpl.stages || []));
    this.autoMatchStageFiles();
    this.renderWorkflowStages();
  },

  autoMatchStageFiles() {
    const files = this.workflowAIContext.availableFiles || [];
    if (files.length === 0) return;

    (this.workflowAIContext.currentStages || []).forEach(st => {
      if (st.file_path && files.includes(st.file_path)) return;

      const pat = (st.file_pattern || st.component_name || st.name || "").toLowerCase();
      if (!pat) return;

      const matched = files.find(f => {
        const lower = f.toLowerCase();
        return lower.includes(pat) || (st.file_pattern && lower.endsWith(".log") && lower.includes(pat.replace(/\*/g, "")));
      });

      if (matched) {
        st.file_path = matched;
      }
    });
  },

  renderWorkflowStages() {
    const container = document.getElementById("wf-ai-stages-container");
    if (!container) return;

    const stages = this.workflowAIContext.currentStages || [];
    const files = this.workflowAIContext.availableFiles || [];

    if (stages.length === 0) {
      container.innerHTML = `<div style="text-align: center; color: var(--text-dim); padding: 20px; border: 1px dashed var(--border-color); border-radius: 4px;">暂无流转阶段，请点击上方 [+ 添加阶段] 开始编排</div>`;
      return;
    }

    let html = "";
    stages.forEach((st, idx) => {
      const step = idx + 1;
      st.step = step;

      let fileOptionsHtml = `<option value="">-- 请选择绑定的日志文件 --</option>`;
      files.forEach(f => {
        const selected = f === st.file_path ? "selected" : "";
        fileOptionsHtml += `<option value="${this.escape(f)}" ${selected}>${this.escape(f)}</option>`;
      });

      html += `
        <div class="card" id="wf-stage-card-${step}" style="margin-bottom: 0; padding: 12px 14px; background: var(--bg-card); border: 1px solid var(--border-color); border-radius: var(--radius-sm); transition: all 0.2s;">
          <div style="display: flex; align-items: center; justify-content: space-between; gap: 8px; margin-bottom: 8px;">
            <div style="display: flex; align-items: center; gap: 8px; flex: 1;">
              <span class="badge" style="background: rgba(14, 165, 233, 0.2); color: #0ea5e9; font-weight: 700;">#${step}</span>
              <input type="text" class="form-control" style="width: 140px; height: 28px; font-size: 12px; font-weight: 600;" value="${this.escape(st.name || '')}" placeholder="阶段名称" onchange="app.updateStageField(${idx}, 'name', this.value)" />
              <span style="color: var(--text-dim); font-size: 12px;">组件角色:</span>
              <input type="text" class="form-control" style="width: 120px; height: 28px; font-size: 12px;" value="${this.escape(st.component_name || '')}" placeholder="组件名 (如 OSD)" onchange="app.updateStageField(${idx}, 'component_name', this.value)" />
            </div>
            <div style="display: flex; align-items: center; gap: 4px;">
              <span id="wf-stage-status-${step}" class="badge badge-muted" style="font-size: 11px;">待执行</span>
              ${idx > 0 ? `<button type="button" class="btn btn-secondary btn-xs" onclick="app.moveWorkflowStage(${idx}, -1)" title="上移">▲</button>` : ''}
              ${idx < stages.length - 1 ? `<button type="button" class="btn btn-secondary btn-xs" onclick="app.moveWorkflowStage(${idx}, 1)" title="下移">▼</button>` : ''}
              <button type="button" class="btn btn-danger btn-xs" onclick="app.removeWorkflowStage(${idx})" title="移除此阶段">✕</button>
            </div>
          </div>

          <div style="display: grid; grid-template-columns: 1fr 1fr; gap: 10px; align-items: center;">
            <div style="display: flex; align-items: center; gap: 6px;">
              <span style="font-size: 12px; color: var(--text-secondary); white-space: nowrap;">绑定日志 *:</span>
              <select class="form-control" style="flex: 1; height: 28px; font-size: 12px; font-family: monospace;" onchange="app.updateStageField(${idx}, 'file_path', this.value)">
                ${fileOptionsHtml}
              </select>
            </div>
            <div style="display: flex; align-items: center; gap: 6px;">
              <span style="font-size: 12px; color: var(--text-dim); white-space: nowrap;">预期行为:</span>
              <input type="text" class="form-control" style="flex: 1; height: 28px; font-size: 12px;" value="${this.escape(st.expected_action || '')}" placeholder="该阶段预期正常行为说明 (选填)" onchange="app.updateStageField(${idx}, 'expected_action', this.value)" />
            </div>
          </div>

          <div id="wf-stage-sub-result-${step}" style="display: none; margin-top: 8px; padding-top: 8px; border-top: 1px dashed var(--border-color); font-size: 12px; color: var(--text-secondary);"></div>
        </div>
      `;
    });

    container.innerHTML = html;
  },

  updateStageField(idx, field, val) {
    if (this.workflowAIContext && this.workflowAIContext.currentStages[idx]) {
      this.workflowAIContext.currentStages[idx][field] = val;
    }
  },

  addNewWorkflowStage() {
    if (!this.workflowAIContext) return;
    const stages = this.workflowAIContext.currentStages || [];
    const step = stages.length + 1;
    stages.push({
      step: step,
      name: `阶段 ${step}`,
      component_name: `Component_${step}`,
      file_path: "",
      expected_action: ""
    });
    this.autoMatchStageFiles();
    this.renderWorkflowStages();
  },

  removeWorkflowStage(idx) {
    if (!this.workflowAIContext) return;
    this.workflowAIContext.currentStages.splice(idx, 1);
    this.renderWorkflowStages();
  },

  moveWorkflowStage(idx, dir) {
    if (!this.workflowAIContext) return;
    const targetIdx = idx + dir;
    const stages = this.workflowAIContext.currentStages;
    if (targetIdx < 0 || targetIdx >= stages.length) return;

    const tmp = stages[idx];
    stages[idx] = stages[targetIdx];
    stages[targetIdx] = tmp;

    this.renderWorkflowStages();
  },

  stopWorkflowAIDiagnosis() {
    if (this.workflowAIAbortCtrl) {
      this.workflowAIAbortCtrl.abort();
      this.workflowAIAbortCtrl = null;
    }
    const stopBtn = document.getElementById("btn-stop-wf-ai");
    if (stopBtn) stopBtn.style.display = "none";
    const startBtn = document.getElementById("btn-start-wf-ai");
    if (startBtn) {
      startBtn.disabled = false;
      startBtn.innerHTML = "🔄 重新发起联合推演";
    }
  },

  async triggerWorkflowAIDiagnosis() {
    if (!this.workflowAIContext) return;
    const stages = this.workflowAIContext.currentStages || [];
    if (stages.length === 0) {
      alert("请至少配置一个业务流阶段");
      return;
    }

    const missingFile = stages.find(s => !s.file_path);
    if (missingFile) {
      alert(`阶段 #${missingFile.step}【${missingFile.name}】尚未绑定具体的日志文件，请选择对应日志`);
      return;
    }

    if (this.workflowAIAbortCtrl) {
      this.workflowAIAbortCtrl.abort();
    }
    this.workflowAIAbortCtrl = new AbortController();

    const startBtn = document.getElementById("btn-start-wf-ai");
    const stopBtn = document.getElementById("btn-stop-wf-ai");
    const statusBanner = document.getElementById("wf-ai-status-banner");
    const statusText = document.getElementById("wf-ai-status-text");
    const modelBadge = document.getElementById("wf-ai-model-badge");
    const reportCard = document.getElementById("wf-ai-report-card");
    const contentEl = document.getElementById("wf-ai-content");

    if (startBtn) {
      startBtn.disabled = true;
      startBtn.innerHTML = "⏳ 推演执行中...";
    }
    if (stopBtn) {
      stopBtn.style.display = "inline-flex";
    }
    if (statusBanner) statusBanner.style.display = "flex";
    if (statusText) statusText.innerText = "正在初始化多组件时序因果流水线...";
    if (reportCard) reportCard.style.display = "block";
    if (contentEl) {
      contentEl.innerHTML = `<div style="color: var(--text-dim); text-align: center; padding: 40px 0;">
        <div class="ai-streaming-cursor" style="display: inline-block;"></div>
        <div style="margin-top: 10px; color: #0ea5e9;">正在沿业务流时序逐个扫描组件日志、执行白名单消噪并进行局部微推演...</div>
      </div>`;
    }

    // 重置所有阶段卡片状态徽标
    stages.forEach(s => {
      const badge = document.getElementById(`wf-stage-status-${s.step}`);
      if (badge) {
        badge.className = "badge badge-muted";
        badge.innerText = "排队中";
      }
      const subRes = document.getElementById(`wf-stage-sub-result-${s.step}`);
      if (subRes) subRes.style.display = "none";
    });

    const workflowObj = {
      id: "wf_adhoc_run",
      name: document.getElementById("wf-ai-template-select")?.selectedOptions[0]?.text || "自定义业务流",
      storage_type: this.workflowAIContext.detectedCategory || "ALL",
      stages: stages
    };

    let buffer = "";

    try {
      const token = localStorage.getItem("token") || "";
      const response = await fetch(`/api/reports/ai-stream-workflow?token=${encodeURIComponent(token)}`, {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "Authorization": token ? `Bearer ${token}` : ""
        },
        body: JSON.stringify({
          archive_id: this.workflowAIContext.archiveID,
          workflow: workflowObj
        }),
        signal: this.workflowAIAbortCtrl.signal
      });

      if (!response.ok) {
        throw new Error(await response.text());
      }

      const reader = response.body.getReader();
      const decoder = new TextDecoder("utf-8");
      let partialLine = "";

      while (true) {
        const { done, value } = await reader.read();
        if (done) break;

        const text = decoder.decode(value, { stream: true });
        const lines = (partialLine + text).split("\n");
        partialLine = lines.pop();

        for (const line of lines) {
          const trimmed = line.trim();
          if (!trimmed || !trimmed.startsWith("data: ")) continue;
          const dataStr = trimmed.substring(6).trim();
          if (dataStr === "[DONE]") break;

          try {
            const ev = JSON.parse(dataStr);
            if (ev.type === "workflow_start") {
              if (modelBadge) modelBadge.innerText = `${ev.model || "default"} (${ev.provider || "external"})`;
              if (statusText) statusText.innerText = `正在依次扫描推演 ${ev.total_stages} 个业务流组件日志...`;
            } else if (ev.type === "stage_start") {
              const badge = document.getElementById(`wf-stage-status-${ev.step}`);
              if (badge) {
                badge.className = "badge badge-info";
                badge.innerHTML = `<span class="ai-streaming-cursor" style="display:inline-block;"></span> 执行中`;
              }
              if (statusText) {
                statusText.innerText = `正在扫描阶段 #${ev.step}【${ev.component_name || ev.stage_name}】日志 (${ev.file_path})...`;
              }
            } else if (ev.type === "stage_stats") {
              const s = ev.stats;
              const subRes = document.getElementById(`wf-stage-sub-result-${ev.step}`);
              if (subRes) {
                subRes.style.display = "block";
                subRes.innerHTML = `<span>📊 扫描 <strong>${s.total_lines_scanned.toLocaleString()}</strong> 行 | 检出告警 <strong>${s.matched_level_lines}</strong> | 已有白名单消噪 <strong>${s.suppressed_noises}</strong> (消噪率: <strong>${s.noise_suppression_rate.toFixed(1)}%</strong>)</span>`;
              }
            } else if (ev.type === "stage_done") {
              const sub = ev.sub_result;
              const badge = document.getElementById(`wf-stage-status-${ev.step}`);
              if (badge) {
                if (sub.status === "root_cause") {
                  badge.className = "badge badge-danger";
                  badge.innerText = "🔴 原始根因";
                } else if (sub.status === "blocked") {
                  badge.className = "badge badge-warning";
                  badge.innerText = "🟡 反压受害";
                } else if (sub.status === "warning") {
                  badge.className = "badge badge-warning";
                  badge.innerText = "🟠 局部告警";
                } else if (sub.status === "normal") {
                  badge.className = "badge badge-success";
                  badge.innerText = "🟢 正常";
                } else {
                  badge.className = "badge badge-muted";
                  badge.innerText = "⚪ " + sub.status;
                }
              }
              const subRes = document.getElementById(`wf-stage-sub-result-${ev.step}`);
              if (subRes) {
                subRes.style.display = "block";
                subRes.innerHTML += `<div style="margin-top: 4px; color: var(--text-primary);">💡 <strong>局部诊断:</strong> ${this.escape(sub.summary)}</div>`;
              }
            } else if (ev.type === "chunk" && ev.chunk) {
              buffer += ev.chunk;
              this.workflowAIContext.buffer = buffer;
              if (contentEl) {
                contentEl.innerHTML = this.formatMarkdown(buffer) + '<span class="ai-streaming-cursor"></span>';
                contentEl.scrollTop = contentEl.scrollHeight;
              }
            } else if (ev.type === "done" && ev.result) {
              const res = ev.result;
              if (res.global_report) {
                buffer = res.global_report;
                this.workflowAIContext.buffer = buffer;
              }
              if (contentEl) {
                contentEl.innerHTML = this.formatMarkdown(buffer);
              }
              if (statusText) {
                statusText.innerText = `推演完成: 根因定责于 [${res.root_cause_component}] (${res.broken_stage})`;
              }
            } else if (ev.type === "error") {
              buffer += `\n\n> ❌ **分析中断**: ${this.escape(ev.error)}\n`;
              if (contentEl) contentEl.innerHTML = this.formatMarkdown(buffer);
            }
          } catch (e) {
            // ignore non-json
          }
        }
      }

      if (contentEl && buffer) {
        contentEl.innerHTML = this.formatMarkdown(buffer);
      }
    } catch (err) {
      if (err.name === "AbortError") {
        if (buffer && buffer.trim()) {
          buffer += `\n\n> ⚠️ **用户已手动中断本次业务流推演** (已保留已输出报告与阶段诊断)`;
          if (contentEl) contentEl.innerHTML = this.formatMarkdown(buffer);
        } else {
          if (contentEl) {
            contentEl.innerHTML = `<div style="color: #f59e0b; padding: 12px; background: rgba(245,158,11,0.1); border: 1px solid rgba(245,158,11,0.3); border-radius: 4px;">⚠️ 用户已手动中断业务流推演 (已保留中断前扫描统计)</div>`;
          }
        }
        if (statusText) statusText.innerText = "⚠️ 用户已手动中断业务流推演";
      } else if (buffer && buffer.trim()) {
        buffer += `\n\n> ⚠️ **业务流推演网络中断**: ${this.escape(err.message)} (已为您保留已生成的阶段诊断与推演报告)`;
        if (contentEl) contentEl.innerHTML = this.formatMarkdown(buffer);
        if (statusText) statusText.innerText = "推演网络中断 (已保留阶段报告)";
      } else {
        if (contentEl) {
          contentEl.innerHTML = `<div style="color: #ef4444; padding: 12px; background: rgba(239,68,68,0.1); border-radius: 4px;">❌ 业务流推演异常: ${this.escape(err.message)}</div>`;
        }
        if (statusText) statusText.innerText = "推演异常中断";
      }
    } finally {
      this.workflowAIAbortCtrl = null;
      if (stopBtn) {
        stopBtn.style.display = "none";
      }
      if (startBtn) {
        startBtn.disabled = false;
        startBtn.innerHTML = "🔄 重新发起联合推演";
      }
    }
  },

  async saveCurrentWorkflowAsTemplate() {
    if (!this.workflowAIContext) return;
    const stages = this.workflowAIContext.currentStages || [];
    if (stages.length === 0) {
      alert("当前没有可保存的阶段");
      return;
    }

    const name = prompt("请输入要保存的业务流模板名称:", "自定义业务流-" + (this.workflowAIContext.detectedCategory || "通用"));
    if (!name || !name.trim()) return;

    try {
      const payload = {
        name: name.trim(),
        storage_type: this.workflowAIContext.detectedCategory || "ALL",
        description: `针对 ${this.workflowAIContext.detectedCategory || '通用'} 服务的自定义业务流时序模板`,
        stages: stages
      };

      const res = await this.api("/api/ai/workflows", "POST", payload);
      if (!res.ok) throw new Error(await res.text());

      alert("业务流模板已成功保存！");
      // 刷新列表
      const wfRes = await this.api(`/api/ai/workflows?archive_id=${encodeURIComponent(this.workflowAIContext.archiveID)}`);
      if (wfRes.ok) {
        const data = await wfRes.json();
        this.workflowAIContext.availableWorkflows = data.workflows || [];
        const tplSelect = document.getElementById("wf-ai-template-select");
        if (tplSelect) {
          let html = `<option value="">-- [即席自定义编排] (自由添加并绑定文件) --</option>`;
          this.workflowAIContext.availableWorkflows.forEach(wf => {
            html += `<option value="${this.escape(wf.id)}">${this.escape(wf.name)} (适用: ${this.escape(wf.storage_type || '通用')})</option>`;
          });
          tplSelect.innerHTML = html;
        }
      }
    } catch (e) {
      alert("保存模板失败: " + e.message);
    }
  },

  async copyWorkflowAIReport() {
    const text = (this.workflowAIContext && this.workflowAIContext.buffer)
      ? this.workflowAIContext.buffer
      : (document.getElementById("wf-ai-content")?.innerText || "");

    if (!text.trim()) {
      alert("当前暂无可复制的推演报告内容");
      return;
    }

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
      alert("业务流联合诊断综合推演报告已成功复制到剪贴板！");
    } catch (e) {
      alert("复制失败: " + e.message);
    }
  },

  // ================= 🤖 新一代日志包专属 AI Copilot (Sidecar Split Workbench) =================
  copilotWorkbenchState: {
    archiveID: null,
    activeRunID: null,
    eventSource: null,
    isResizing: false,
    historyMessages: [],
    executedActionIDs: new Set()
  },

  async openArchiveCopilot(archiveID) {
    if (!archiveID) return;
    if (this.copilotWorkbenchState.archiveID !== archiveID) {
      this.copilotWorkbenchState.executedActionIDs.clear();
    }
    this.copilotWorkbenchState.archiveID = archiveID;

    // Read the effective state independently of the settings editor. Inherited
    // endpoints are intentionally redacted and must not be treated as missing.
    let effectiveConfig;
    try {
      effectiveConfig = await this.loadEffectiveAIConfig();
    } catch (e) {
      alert("读取当前生效的大模型配置失败，请重试：" + e.message);
      return;
    }

    if (!effectiveConfig.configured) {
      if (confirm("检测到系统尚未配置 AI 大模型服务地址 (BaseURL)。\n只需配置大模型 (如本地 Ollama、DeepSeek、Qwen 或通用 OpenAI 服务) 即可开启日志包全能排障 Copilot。\n\n是否立即前往设置？")) {
        this.openAIConfigModal();
      }
      return;
    }

    const panel = document.getElementById("copilot-workbench-panel");
    const bubble = document.getElementById("copilot-minimized-bubble");
    if (!panel) return;

    panel.style.display = "flex";
    panel.classList.remove("collapsed");
    if (bubble) bubble.style.display = "none";

    // 绑定标题
    const titleEl = document.getElementById("copilot-archive-title");
    const badgeEl = document.getElementById("copilot-archive-badge");
    const archive = (this.archiveCache && this.archiveCache[archiveID]) || null;
    if (titleEl) {
      titleEl.innerText = archive ? `排障副驾驶: ${archive.filename}` : `排障副驾驶: ${archiveID}`;
    }
    if (badgeEl) {
      badgeEl.innerText = archive ? `分类: ${archive.category || '通用'} | 文件: ${archive.file_count || 0} | 格式: .${archive.format || 'log'}` : `ID: ${archiveID}`;
    }

    // 初始化快捷建议 Chips
    this.renderCopilotStarterChips(archiveID);

    // 初始化面板拖拽调节宽度
    this.initCopilotResizer();

    // 聚焦输入框与回车监听
    const input = document.getElementById("copilot-prompt-input");
    if (input) {
      input.focus();
      if (!input._boundEnter) {
        input._boundEnter = true;
        input.addEventListener("keydown", (e) => {
          if (e.key === "Enter" && !e.shiftKey) {
            e.preventDefault();
            this.submitCurrentCopilotRun();
          }
        });
      }
    }
  },

  renderCopilotStarterChips(archiveID) {
    const chipsContainer = document.getElementById("copilot-starters-chips");
    if (!chipsContainer) return;

    const starters = [
      { text: "🔍 检索包内所有 ERROR 与超时告警", query: "帮我全包检索所有的 ERROR 和 timeout 日志，并按组件统计" },
      { text: "⚖️ 开启双包基准差分对比", query: "帮我开启该日志包与健康基准包的双包差分比对" },
      { text: "🔬 推荐报错最频繁的日志文件", query: "该包中哪个日志文件报错最严重？请推荐并协助我开启单文件分析" },
      { text: "📈 查看 I/O 延迟与吞吐突变图表", query: "帮我打开该日志包的系统时序与性能图表全景" }
    ];

    chipsContainer.innerHTML = starters.map(s => `
      <div class="copilot-starter-chip" onclick="app.submitCurrentCopilotRun('${this.escape(s.query)}')">
        ${this.escape(s.text)}
      </div>
    `).join("");
  },

  initCopilotResizer() {
    const resizer = document.getElementById("copilot-resizer");
    const panel = document.getElementById("copilot-workbench-panel");
    if (!resizer || !panel || resizer._inited) return;
    resizer._inited = true;

    let startX = 0;
    let startWidth = 0;

    const onMouseMove = (e) => {
      if (!this.copilotWorkbenchState.isResizing) return;
      const dx = startX - e.clientX;
      const newWidth = Math.min(Math.max(startWidth + dx, 360), 840);
      panel.style.width = newWidth + "px";
    };

    const onMouseUp = () => {
      this.copilotWorkbenchState.isResizing = false;
      resizer.classList.remove("resizing");
      document.removeEventListener("mousemove", onMouseMove);
      document.removeEventListener("mouseup", onMouseUp);
    };

    resizer.addEventListener("mousedown", (e) => {
      e.preventDefault();
      this.copilotWorkbenchState.isResizing = true;
      resizer.classList.add("resizing");
      startX = e.clientX;
      startWidth = panel.getBoundingClientRect().width;
      document.addEventListener("mousemove", onMouseMove);
      document.addEventListener("mouseup", onMouseUp);
    });
  },

  closeCopilotWorkbench() {
    const panel = document.getElementById("copilot-workbench-panel");
    const bubble = document.getElementById("copilot-minimized-bubble");
    if (panel) panel.style.display = "none";
    if (bubble) bubble.style.display = "none";
    if (this.copilotWorkbenchState.activeRunID) {
      this.abortCurrentCopilotRun();
    }
  },

  minimizeCopilotWorkbench() {
    const panel = document.getElementById("copilot-workbench-panel");
    const bubble = document.getElementById("copilot-minimized-bubble");
    if (panel) panel.style.display = "none";
    if (bubble) bubble.style.display = "flex";
  },

  restoreCopilotWorkbench() {
    const panel = document.getElementById("copilot-workbench-panel");
    const bubble = document.getElementById("copilot-minimized-bubble");
    if (bubble) bubble.style.display = "none";
    if (panel) {
      panel.style.display = "flex";
      panel.classList.remove("collapsed");
    }
  },

  clearCurrentCopilotMessages() {
    const list = document.getElementById("copilot-stream-messages");
    if (list) list.innerHTML = "";
    this.copilotWorkbenchState.historyMessages = [];
  },

  async abortCurrentCopilotRun() {
    const runID = this.copilotWorkbenchState.activeRunID;
    if (!runID) return;

    try {
      await this.api("/api/copilot/runs/cancel", "POST", { run_id: runID });
    } catch (e) {
      console.warn("取消任务请求异常", e);
    }

    if (this.copilotWorkbenchState.eventSource) {
      this.copilotWorkbenchState.eventSource.close();
      this.copilotWorkbenchState.eventSource = null;
    }
    this.copilotWorkbenchState.activeRunID = null;

    const abortBtn = document.getElementById("btn-copilot-abort");
    const sendBtn = document.getElementById("btn-copilot-send");
    const statusBar = document.getElementById("copilot-status-bar");
    if (abortBtn) abortBtn.style.display = "none";
    if (sendBtn) sendBtn.style.display = "inline-block";
    if (statusBar) statusBar.style.display = "none";

    this.appendCopilotAssistantMessage("⚠️ *[任务已被取消]*");
  },

  async submitCurrentCopilotRun(overridePrompt) {
    const input = document.getElementById("copilot-prompt-input");
    const text = overridePrompt || (input ? input.value.trim() : "");
    if (!text) return;

    const archiveID = this.copilotWorkbenchState.archiveID;
    if (!archiveID) {
      alert("当前未关联任何日志包");
      return;
    }

    if (input && !overridePrompt) input.value = "";

    // 渲染用户提问气泡
    this.appendCopilotUserMessage(text);

    // 切换按钮状态
    const abortBtn = document.getElementById("btn-copilot-abort");
    const sendBtn = document.getElementById("btn-copilot-send");
    const statusBar = document.getElementById("copilot-status-bar");
    const statusText = document.getElementById("copilot-status-text");

    if (abortBtn) abortBtn.style.display = "inline-block";
    if (sendBtn) sendBtn.style.display = "none";
    if (statusBar) statusBar.style.display = "flex";
    if (statusText) statusText.innerText = "Copilot 正在装配日志上下文与拓扑...";

    // 预留 Assistant 气泡节点用于流式追加
    const assistantBubble = this.createCopilotAssistantBubble();

    try {
      // 1. POST /api/copilot/runs 创建任务
      const activeFileRel = (this.currentViewingFile && this.currentViewingFile.archiveID === archiveID && this.currentViewingFile.relPath) ? this.currentViewingFile.relPath : "";
      const payload = {
        archive_id: archiveID,
        message: text,
        client_context: {
          active_tab: this.activeTab || "archives",
          active_file: activeFileRel
        }
      };

      const res = await this.api("/api/copilot/runs", "POST", payload);
      if (!res.ok) {
        const errText = await res.text();
        throw new Error(errText || "创建 Copilot 任务失败");
      }

      const runData = await res.json();
      const runID = runData.run_id;
      this.copilotWorkbenchState.activeRunID = runID;

      // 2. 建立 SSE 单向流订阅
      const token = this.token || localStorage.getItem("auth_token") || "";
      const sseUrl = `/api/copilot/runs/events?run_id=${encodeURIComponent(runID)}&token=${encodeURIComponent(token)}`;

      if (this.copilotWorkbenchState.eventSource) {
        this.copilotWorkbenchState.eventSource.close();
      }

      const es = new EventSource(sseUrl);
      this.copilotWorkbenchState.eventSource = es;

      let bufferText = "";

      es.addEventListener("run.started", () => {
        if (statusText) statusText.innerText = "模型推理与证据下钻中...";
      });

      es.addEventListener("tool.status", (e) => {
        try {
          const tData = JSON.parse(e.data);
          if (statusText) statusText.innerText = `⚙️ ${tData.summary || tData.tool_name}`;
        } catch (_) {}
      });

      es.addEventListener("evidence.added", (e) => {
        try {
          const ev = JSON.parse(e.data);
          this.renderCopilotEvidenceCard(assistantBubble, ev);
        } catch (_) {}
      });

      es.addEventListener("message.delta", (e) => {
        try {
          const m = JSON.parse(e.data);
          bufferText += (m.delta_text || "");
          const textEl = assistantBubble.querySelector(".copilot-text-body");
          if (textEl) {
            textEl.innerHTML = this.renderMarkdown(bufferText);
          }
          this.scrollCopilotToBottom();
        } catch (_) {}
      });

      es.addEventListener("action.proposed", (e) => {
        try {
          const action = JSON.parse(e.data);
          this.renderCopilotActionCard(assistantBubble, action);
        } catch (_) {}
      });

      es.addEventListener("run.completed", () => {
        this.finishCopilotRun();
      });

      es.addEventListener("run.failed", (e) => {
        try {
          const f = JSON.parse(e.data);
          this.finishCopilotRun();
          const textEl = assistantBubble.querySelector(".copilot-text-body");
          if (textEl) {
            textEl.innerHTML += `<div style="color: #ef4444; font-size: 12px; margin-top: 6px;">❌ 任务中断: ${this.escape(f.error_message || '未知错误')}</div>`;
          }
        } catch (_) {
          this.finishCopilotRun();
        }
      });

      es.onerror = () => {
        this.finishCopilotRun();
      };

    } catch (err) {
      this.finishCopilotRun();
      const textEl = assistantBubble.querySelector(".copilot-text-body");
      if (textEl) {
        textEl.innerHTML = `<span style="color: #ef4444;">❌ 启动失败: ${this.escape(err.message)}</span>`;
      }
    }
  },

  finishCopilotRun() {
    if (this.copilotWorkbenchState.eventSource) {
      this.copilotWorkbenchState.eventSource.close();
      this.copilotWorkbenchState.eventSource = null;
    }
    this.copilotWorkbenchState.activeRunID = null;

    const abortBtn = document.getElementById("btn-copilot-abort");
    const sendBtn = document.getElementById("btn-copilot-send");
    const statusBar = document.getElementById("copilot-status-bar");

    if (abortBtn) abortBtn.style.display = "none";
    if (sendBtn) sendBtn.style.display = "inline-block";
    if (statusBar) statusBar.style.display = "none";
  },

  appendCopilotUserMessage(text) {
    const list = document.getElementById("copilot-stream-messages");
    if (!list) return;

    const msgEl = document.createElement("div");
    msgEl.className = "copilot-msg-bubble copilot-msg-user";
    msgEl.innerText = text;
    list.appendChild(msgEl);
    this.scrollCopilotToBottom();
  },

  createCopilotAssistantBubble() {
    const list = document.getElementById("copilot-stream-messages");
    if (!list) return null;

    const bubble = document.createElement("div");
    bubble.className = "copilot-msg-bubble copilot-msg-assistant";
    bubble.innerHTML = `
      <div style="display: flex; align-items: center; gap: 6px; font-weight: 600; color: #38bdf8; font-size: 11px; margin-bottom: 4px;">
        <span>🤖 Copilot</span>
      </div>
      <div class="copilot-text-body" style="min-height: 14px;">
        <span style="color: var(--text-dim); font-size: 12px;">思考中...</span>
      </div>
      <div class="copilot-evidences-container"></div>
      <div class="copilot-actions-container"></div>
    `;
    list.appendChild(bubble);
    this.scrollCopilotToBottom();
    return bubble;
  },

  appendCopilotAssistantMessage(mdText) {
    const list = document.getElementById("copilot-stream-messages");
    if (!list) return;

    const bubble = document.createElement("div");
    bubble.className = "copilot-msg-bubble copilot-msg-assistant";
    bubble.innerHTML = `
      <div style="display: flex; align-items: center; gap: 6px; font-weight: 600; color: #38bdf8; font-size: 11px; margin-bottom: 4px;">
        <span>🤖 Copilot</span>
      </div>
      <div class="copilot-text-body">${this.renderMarkdown(mdText)}</div>
    `;
    list.appendChild(bubble);
    this.scrollCopilotToBottom();
  },

  renderCopilotEvidenceCard(bubble, ev) {
    if (!bubble || !ev) return;
    const container = bubble.querySelector(".copilot-evidences-container");
    if (!container) return;

    const card = document.createElement("div");
    card.className = "copilot-evidence-card";
    const sampleLine = (ev.raw_text && ev.raw_text.length > 0) ? ev.raw_text[0] : "";

    card.innerHTML = `
      <div class="copilot-evidence-header">
        <span>✔ 查证事实锚点: <code>${this.escape(ev.file_path || '')}</code> (第 ${ev.line_start || 0} 行)</span>
        <button class="btn btn-secondary btn-xs" style="padding: 1px 6px; font-size: 10px;" onclick="app.viewFiles('${this.copilotWorkbenchState.archiveID}', '${this.escape(ev.file_path || '')}', ${ev.line_start || 1})">定位原文</button>
      </div>
      <div class="copilot-evidence-text">${this.escape(sampleLine)}</div>
    `;
    container.appendChild(card);
    this.scrollCopilotToBottom();
  },

  renderCopilotActionCard(bubble, action) {
    if (!bubble || !action) return;
    const container = bubble.querySelector(".copilot-actions-container");
    if (!container) return;

    const card = document.createElement("div");
    card.className = "copilot-action-card";

    const isDirect = action.execution_policy === "direct_execute";
    const actionKey = action.type;
    const actionDataJSON = JSON.stringify(action).replace(/"/g, '&quot;');

    let paramsPreview = "";
    if (action.params) {
      if (action.params.query && action.params.query.terms) {
        paramsPreview += `关键词: ${action.params.query.terms.join(" ")} `;
      }
      if (action.params.target_files && action.params.target_files.length > 0) {
        paramsPreview += `| 文件: ${action.params.target_files.join(", ")} `;
      }
      if (action.params.baseline_archive_id) {
        paramsPreview += `| 基准包: ${action.params.baseline_archive_id} `;
      }
    }

    card.innerHTML = `
      <div class="copilot-action-header">
        <span class="copilot-action-title">⚡ ${this.escape(action.title || '系统操作建议')}</span>
        <span class="copilot-action-tier">${action.tier === 'tier_1' ? 'Tier 1 导航' : 'Tier 3 分析动作'}</span>
      </div>
      <div class="copilot-action-summary">${this.escape(action.summary || '')}</div>
      ${paramsPreview ? `<div class="copilot-action-params">${this.escape(paramsPreview)}</div>` : ''}
      <div class="copilot-action-footer">
        ${isDirect ? `
          <span style="font-size: 11px; color: #4ade80;">✔ 已为您就绪</span>
          <button class="btn btn-primary btn-xs" onclick="app.executeCopilotAction('${actionDataJSON}', true)">打开查看</button>
        ` : `
          <button class="btn btn-primary btn-sm" onclick="app.executeCopilotAction('${actionDataJSON}', true)">🚀 立即执行此操作</button>
        `}
      </div>
    `;
    container.appendChild(card);
    this.scrollCopilotToBottom();

    // 如果是 Tier 1 direct_execute，自动执行一次 (isUserTriggered = false)
    if (isDirect) {
      try {
        this.executeCopilotAction(JSON.stringify(action), false);
      } catch (_) {}
    }
  },

  executeCopilotAction(rawAction, isUserTriggered = false) {
    let action = rawAction;
    if (typeof rawAction === "string") {
      try {
        action = JSON.parse(rawAction);
      } catch (e) {
        console.error("解析 Action 失败", e);
        return;
      }
    }

    if (!action || !action.type) return;

    // 动作执行状态机 (running | completed | failed)
    // 区分“自动重放去重”与“用户主动再次打开”：
    // - 若处于 running，任何触发都阻止并发重复调用；
    // - 若处于 completed 且为自动重放 (isUserTriggered === false)，则去重跳过；
    // - 若为用户主动点击 (isUserTriggered === true)，允许在 completed 状态下再次点击定位；
    // - 允许失败 (failed) 后重试。
    if (action.action_id) {
      if (!this.copilotWorkbenchState.actionExecutionStates) {
        this.copilotWorkbenchState.actionExecutionStates = new Map();
      }
      const st = this.copilotWorkbenchState.actionExecutionStates.get(action.action_id);
      if (st === "running") {
        return;
      }
      if (!isUserTriggered && st === "completed") {
        return;
      }
      this.copilotWorkbenchState.actionExecutionStates.set(action.action_id, "running");
    }

    const params = action.params || {};
    const aid = params.archive_id || this.copilotWorkbenchState.archiveID;

    // 统一异步执行包装器，保障所有动作均有确定终态流转
    const runAsyncAction = async (runner) => {
      try {
        await runner();
        if (action.action_id) {
          this.copilotWorkbenchState.actionExecutionStates.set(action.action_id, "completed");
        }
      } catch (err) {
        console.error(`执行动作 ${action.type} 失败:`, err);
        if (action.action_id) {
          this.copilotWorkbenchState.actionExecutionStates.set(action.action_id, "failed");
        }
        if (typeof this.toastError === "function") {
          this.toastError(`操作失败: ${err.message || err}`);
        }
      }
    };

    // 前端白名单受控动作适配器 (Strict Whitelist)
    switch (action.type) {
      case "open_search":
        runAsyncAction(async () => {
          const modal = document.getElementById("modal-file-browser");
          const isModalOpen = modal && modal.classList.contains("active") && modal.style.display !== "none";
          if (this.currentViewingArchiveID !== aid || !isModalOpen) {
            await this.viewFiles(aid);
          }
          if (typeof this.switchToArchiveSearchTab === "function") {
            this.switchToArchiveSearchTab();
          }
          const q = params.query || {};
          const terms = Array.isArray(q.terms) ? q.terms : (q.keyword ? [q.keyword] : []);
          const isRegexMode = (q.mode === "regex");
          let normOp = "OR";
          if (q.operator === "all" || q.operator === "AND") {
            normOp = "AND";
          } else if (q.operator === "any" || q.operator === "OR") {
            normOp = "OR";
          }

          // 端到端对齐时间范围: 优先解析 time_range 对象 (start/start_time), 次优先读取平铺字段
          let startTime = "";
          let endTime = "";
          if (params.time_range) {
            startTime = params.time_range.start || params.time_range.start_time || "";
            endTime = params.time_range.end || params.time_range.end_time || "";
          }
          if (!startTime && (params.start_time || q.start_time)) {
            startTime = params.start_time || q.start_time || "";
          }
          if (!endTime && (params.end_time || q.end_time)) {
            endTime = params.end_time || q.end_time || "";
          }

          // 端到端对齐日志级别与大小写敏感契约
          const level = params.level || q.level || "ALL";
          const caseSensitive = (params.case_sensitive !== undefined) ? !!params.case_sensitive : (q.case_sensitive !== undefined ? !!q.case_sensitive : false);

          // 多文件逻辑对齐: 多文件动作单文件字段置空，由 file_paths 全面管控，避免交集误杀
          const targetFiles = Array.isArray(params.target_files) ? params.target_files : [];
          const singleFilePath = targetFiles.length === 1 ? targetFiles[0] : "";

          if (typeof this.doSearch === "function") {
            const ok = await this.doSearch(1, false, {
              archive_id: aid,
              terms: terms,
              operator: normOp,
              level: level,
              file_path: singleFilePath,
              file_paths: targetFiles,
              start_time: startTime,
              end_time: endTime,
              is_regex: isRegexMode,
              case_sensitive: caseSensitive,
              whole_word: false,
            });
            if (ok === false) {
              throw new Error("检索执行返回失败状态");
            }
          }
        });
        break;

      case "open_diff":
        runAsyncAction(async () => {
          this.switchTab("diff");
          const selA = document.getElementById("diff-archive-a");
          const selB = document.getElementById("diff-archive-b");
          // 标准规范：A 为基准对比包 (Baseline)，B 为待测/故障包 (Target)
          if (selA && params.baseline_archive_id) {
            selA.value = params.baseline_archive_id;
            this.updateDiffArchivePreview('a');
          }
          if (selB && aid) {
            selB.value = aid;
            this.updateDiffArchivePreview('b');
          }
        });
        break;

      case "open_single_file_ai":
        runAsyncAction(async () => {
          const targetFile = (params.target_files && params.target_files.length > 0) ? params.target_files[0] : "";
          if (typeof this.openSingleFileAIModal === "function") {
            this.openSingleFileAIModal(aid, targetFile);
          } else {
            await this.viewFiles(aid, targetFile);
          }
        });
        break;

      case "open_charts":
        runAsyncAction(async () => {
          if (typeof this.openArchiveChartsGallery === "function") {
            this.openArchiveChartsGallery(aid, params.chart_filter);
          } else {
            this.switchTab("charts");
          }
        });
        break;

      case "open_file_viewer":
        runAsyncAction(async () => {
          const f = (params.target_files && params.target_files.length > 0) ? params.target_files[0] : "";
          await this.viewFiles(aid, f, params.jump_to_line || 1);
        });
        break;

      default:
        console.warn("未知或未授权的前端动作类型:", action.type);
        if (action.action_id) {
          this.copilotWorkbenchState.actionExecutionStates.set(action.action_id, "failed");
        }
    }
  },

  scrollCopilotToBottom() {
    const list = document.getElementById("copilot-stream-messages");
    if (list) {
      list.scrollTop = list.scrollHeight;
    }
  },

  renderMarkdown(text) {
    if (!text) return "";
    return this.escape(text)
      .replace(/\n\n/g, "<br><br>")
      .replace(/\n/g, "<br>")
      .replace(/\*\*(.+?)\*\*/g, "<strong>$1</strong>")
      .replace(/\*(.+?)\*/g, "<em>$1</em>")
      .replace(/`([^`]+)`/g, "<code>$1</code>");
  }

  });
})();

