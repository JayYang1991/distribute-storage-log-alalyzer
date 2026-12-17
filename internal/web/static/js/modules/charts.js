// 分布式系统日志分析系统 - 时序点位图表脚本与原生 Canvas 高性能绘制引擎模块

(function() {
  const app = window.app || {};
  Object.assign(app, {
  chartPatternMatches(pattern, value, flags = "") {
    try {
      let source = String(pattern);
      const enabled = new Set(flags);
      let prefix;
      while ((prefix = source.match(/^\(\?([ims]*)(?:-([ims]*))?\)/)) && (prefix[1] || prefix[2])) {
        for (const flag of prefix[1]) enabled.add(flag);
        for (const flag of prefix[2] || "") enabled.delete(flag);
        source = source.slice(prefix[0].length);
      }
      return new RegExp(source, Array.from(enabled).join("")).test(String(value));
    } catch (e) {
      return false;
    }
  },

  parseChartSearchTokens(raw) {
    if (!raw || !String(raw).trim()) return null;
    const parts = String(raw).trim().split(/[,;，|\s]+/).filter(Boolean);
    if (parts.length === 0) return null;

    const tokens = [];
    for (const part of parts) {
      const p = part.toLowerCase();
      // 1. 范围语法: cpu0-cpu3, 0-7, cpu4~15, 0到7
      const rangeMatch = p.match(/^(?:cpu)?(\d+)\s*[-~至到]\s*(?:cpu)?(\d+)$/i);
      if (rangeMatch) {
        const a = parseInt(rangeMatch[1], 10);
        const b = parseInt(rangeMatch[2], 10);
        tokens.push({
          type: "range",
          min: Math.min(a, b),
          max: Math.max(a, b)
        });
        continue;
      }

      // 2. 纯数字语法: 0, 1, 15 (用于 CPU 核心精确匹配)
      if (/^\d+$/.test(p)) {
        tokens.push({
          type: "number",
          num: parseInt(p, 10),
          raw: p
        });
        continue;
      }

      // 3. 通配符语法: sda*, nvme?n1
      if (p.includes("*") || p.includes("?")) {
        const regexStr = "^" + p.replace(/[.+^${}()|[\]\\]/g, "\\$&").replace(/\*/g, ".*").replace(/\?/g, ".") + "$";
        try {
          tokens.push({ type: "regex", regex: new RegExp(regexStr, "i") });
          continue;
        } catch (_) {}
      }

      // 4. 普通子串模糊匹配
      tokens.push({ type: "substring", val: p });
    }
    return tokens.length > 0 ? tokens : null;
  },

  matchesChartSearchTokens(candidate, tokens, isCpu = false) {
    if (!tokens || tokens.length === 0) return true;
    const candidates = Array.isArray(candidate) ? candidate : [candidate];

    for (const item of candidates) {
      const cStr = String(item || "").trim().toLowerCase();
      if (!cStr) continue;

      let candNum = null;
      const numMatch = cStr.match(/^(?:cpu)?(\d+)$/i);
      if (numMatch) {
        candNum = parseInt(numMatch[1], 10);
      }

      for (const token of tokens) {
        if (token.type === "range") {
          if (candNum !== null && candNum >= token.min && candNum <= token.max) {
            return true;
          }
        } else if (token.type === "number") {
          if (candNum !== null && candNum === token.num) {
            return true;
          }
          if (!isCpu && cStr.includes(token.raw)) {
            return true;
          }
        } else if (token.type === "regex") {
          if (token.regex.test(cStr)) {
            return true;
          }
        } else if (token.type === "substring") {
          if (cStr.includes(token.val)) {
            return true;
          }
        }
      }
    }
    return false;
  },

  // ================= 时序点位图表脚本与动态可视化引擎 =================

  async loadChartScripts() {
    try {
      const res = await this.api("/api/chart-scripts");
      if (res.ok) {
        this.chartScripts = await res.json();
        this.renderChartScripts();
      }
    } catch (e) {
      console.error("加载图表脚本规则失败:", e);
    }
  },

  renderChartScripts() {
    const countEl = document.getElementById("subtab-chart-scripts-count");
    if (countEl) countEl.innerText = (this.chartScripts || []).length;

    const tbody = document.querySelector("#table-chart-scripts tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    if (!this.chartScripts || this.chartScripts.length === 0) {
      tbody.innerHTML = `<tr><td colspan="7" style="text-align: center; color: var(--text-dim); padding: 20px;">暂无自定义图表脚本，点击右上角“添加图表解析脚本”创建</td></tr>`;
      return;
    }

    this.chartScripts.forEach(r => {
      const tr = document.createElement("tr");
      const canManageChart = this.currentUser?.role === "admin" || (typeof this.hasPermission === "function" && this.hasPermission("chart_script:manage"));
      const enabledBadge = canManageChart
        ? (r.enabled
          ? `<span data-config-permission="chart_script:manage" class="badge badge-success" style="cursor: pointer;" onclick="app.toggleChartScript('${r.id}', false)" title="点击快速禁用">已启用</span>`
          : `<span data-config-permission="chart_script:manage" class="badge badge-muted" style="cursor: pointer;" onclick="app.toggleChartScript('${r.id}', true)" title="点击快速启用">已禁用</span>`)
        : (r.enabled
          ? `<span class="badge badge-success" style="cursor: default;" title="当前用户只读">已启用</span>`
          : `<span class="badge badge-muted" style="cursor: default;" title="当前用户只读">已禁用</span>`);

      const compareBadge = r.enable_compare
        ? `<span class="badge badge-warning" style="font-size: 10px; margin-left: 4px;" title="该解析器已开启跨节点共图对比">🔥 共图开启</span>`
        : `<span class="badge badge-muted" style="font-size: 10px; margin-left: 4px;" title="未开启共图对比，仅单节点独立查看">共图关闭</span>`;

      let originBadge = "";
      if (r.is_builtin) {
        if (r.is_user_customized) {
          originBadge = `<span class="badge badge-warning" style="font-size: 10px; margin-left: 4px;" title="该规则为官方预置，已被用户自主定制 (已加锁保护，系统升级绝不覆盖)">🔒 已定制</span>`;
        } else {
          originBadge = `<span class="badge badge-info" style="font-size: 10px; margin-left: 4px;" title="官方预置出厂规则 (未做修改)">官方出厂</span>`;
        }
      } else {
        originBadge = `<span class="badge badge-primary" style="font-size: 10px; margin-left: 4px;" title="用户创建的自定义脚本规则">用户自建</span>`;
      }

      const scriptTag = r.script_name 
        ? `<code style="color: #38bdf8; font-size: 11px;">${this.escape(r.script_name)}</code>`
        : `<span class="badge badge-info" style="font-size: 11px;">内联脚本</span>`;

      const actionsHtml = canManageChart ? `
        <div style="display: flex; gap: 6px; flex-wrap: wrap;">
          <button class="btn btn-secondary btn-sm" onclick="app.openEditChartScriptModal('${r.id}')">查看 / 编辑</button>
          ${r.is_builtin && r.is_user_customized ? `<button class="btn btn-warning btn-sm" data-config-permission="chart_script:manage" onclick="app.resetChartScriptToDefault('${r.id}')" title="重置回官方最新出厂配置">重置出厂</button>` : ''}
          ${!r.is_builtin ? `<button data-config-permission="chart_script:manage" class="btn btn-danger btn-sm" onclick="app.deleteChartScript('${r.id}')">删除</button>` : ''}
        </div>
      ` : `
        <div style="display: flex; gap: 6px; flex-wrap: wrap;">
          <button class="btn btn-secondary btn-sm" onclick="app.openEditChartScriptModal('${r.id}')">查看脚本</button>
        </div>
      `;

      tr.innerHTML = `
        <td><strong>${this.escape(r.name)}</strong></td>
        <td><code style="font-size: 11px; color: #a5b4fc; background: rgba(99, 102, 241, 0.1); padding: 2px 6px; border-radius: 4px;">${this.escape(r.file_pattern)}</code></td>
        <td><span class="badge ${r.interpreter && r.interpreter.startsWith('native:') ? 'badge-success' : 'badge-muted'}" style="font-size: 11px;">${r.interpreter && r.interpreter.startsWith('native:') ? '⚡ ' + r.interpreter : this.escape(r.interpreter || "python3")}</span></td>
        <td>${scriptTag}</td>
        <td style="max-width: 260px; font-size: 12px; color: var(--text-muted);">${this.escape(r.description || "-")}</td>
        <td><div style="display: flex; align-items: center; gap: 4px; flex-wrap: wrap;">${enabledBadge} ${compareBadge} ${originBadge}</div></td>
        <td>${actionsHtml}</td>
      `;
      tbody.appendChild(tr);
    });
  },

  onChartScriptInterpreterChange(val) {
    const contentArea = document.getElementById("chart-script-content");
    const codeGroup = document.getElementById("chart-script-code-group");
    const fileGroup = document.getElementById("chart-script-file-input-group");
    const pumpSection = document.getElementById("chart-script-pump-section");

    if (val === "native:pump") {
      if (codeGroup) codeGroup.style.display = "none";
      if (fileGroup) fileGroup.style.display = "none";
      if (pumpSection) {
        pumpSection.style.display = "block";
        const list = document.getElementById("chart-pump-mappings-list");
        if (list && list.children.length === 0) {
          this.renderPumpMappings([
            {
              file_pattern: "(?i).*osd.*pump\\.log.*$",
              service_name: "OSD 存储守护进程",
              clusters: [
                { name: "关键时延", pattern: "^OSD_.*lat$", description: "OSD 读写时延指标" }
              ]
            }
          ]);
        }
      }
      if (!contentArea.value.trim() || contentArea.value.includes("#!/usr/bin/env python")) {
        contentArea.value = `# 内置 Go 原生 PUMP 通用性能打点引擎\n# 基于文件名特征匹配服务聚类，未配置点位自动按前缀归类并排列在自定义分组之后。\n`;
      }
    } else {
      if (codeGroup) codeGroup.style.display = "block";
      if (fileGroup) fileGroup.style.display = "block";
      if (pumpSection) pumpSection.style.display = "none";
      if (val.startsWith("native:")) {
        if (!contentArea.value.trim() || contentArea.value.includes("#!/usr/bin/env python")) {
          contentArea.value = `# 内置 Go 原生高性能解析引擎 (微内核插件架构)\n# 具备零拷贝流式秒级解析能力，无需编写 Python 脚本。\n`;
        }
      }
    }
  },

  renderPumpMappings(mappings) {
    const list = document.getElementById("chart-pump-mappings-list");
    if (!list) return;
    list.innerHTML = "";
    if (!mappings || mappings.length === 0) {
      list.innerHTML = `<div style="text-align:center; color:var(--text-dim); font-size:12px; padding:12px;">暂无服务映射，点击右上角「➕ 新增服务映射」配置</div>`;
      return;
    }

    mappings.forEach((m, sIdx) => {
      const card = document.createElement("div");
      card.className = "pump-mapping-card";
      card.dataset.serviceIndex = sIdx;
      card.style.cssText = "background: rgba(0,0,0,0.3); border: 1px solid rgba(255,255,255,0.08); border-radius: 6px; padding: 10px;";

      const allMetrics = ["avg", "max", "min", "sum", "req", "fail"];
      const metricLabels = {
        avg: "Avg (平均)",
        max: "Max (峰值)",
        min: "Min (最小)",
        sum: "Sum (累计)",
        req: "Req (请求量)",
        fail: "Fail (失败数)"
      };

      let clustersHtml = "";
      (m.clusters || []).forEach((c, cIdx) => {
        const isFirst = cIdx === 0;
        const isLast = cIdx === (m.clusters || []).length - 1;
        const cMetrics = (Array.isArray(c.metrics) && c.metrics.length > 0) ? c.metrics.map(x => x.toLowerCase()) : allMetrics.slice();
        const cMetricSet = new Set(cMetrics);

        let metricPillsHtml = "";
        allMetrics.forEach(mName => {
          const isChecked = cMetricSet.has(mName);
          metricPillsHtml += `
            <label class="btn btn-xs ${isChecked ? 'btn-primary' : 'btn-secondary'} pump-metric-check-label" style="cursor: pointer; display: inline-flex; align-items: center; gap: 3px; user-select: none; font-size: 10px; padding: 1px 6px;">
              <input type="checkbox" class="pump-cluster-metric-cb" value="${mName}" ${isChecked ? 'checked' : ''} style="margin: 0; cursor: pointer;">
              <span>${metricLabels[mName]}</span>
            </label>
          `;
        });

        clustersHtml += `
          <div class="pump-cluster-row" data-cluster-index="${cIdx}" style="display: flex; flex-direction: column; gap: 5px; padding: 8px; background: rgba(255,255,255,0.02); border: 1px solid rgba(255,255,255,0.07); border-radius: 6px; margin-bottom: 6px;">
            <div style="display: grid; grid-template-columns: 140px 1fr 1fr 76px; gap: 6px; align-items: center;">
              <input type="text" class="form-control form-control-sm pump-cluster-name" placeholder="分组名称 (如 关键时延)" value="${this.escape(c.name || '')}">
              <input type="text" class="form-control form-control-sm pump-cluster-pattern" placeholder="包含点位正则 (如 ^OSD_.*lat$)" value="${this.escape(c.pattern || '')}">
              <input type="text" class="form-control form-control-sm pump-cluster-desc" placeholder="说明 (选填)" value="${this.escape(c.description || '')}">
              <div style="display: flex; gap: 2px; align-items: center;">
                <button type="button" class="btn btn-xs btn-secondary" onclick="app.movePumpClusterRow(${sIdx}, ${cIdx}, -1)" ${isFirst ? 'disabled style="opacity:0.3;cursor:not-allowed;"' : ''} title="上移">⬆️</button>
                <button type="button" class="btn btn-xs btn-secondary" onclick="app.movePumpClusterRow(${sIdx}, ${cIdx}, 1)" ${isLast ? 'disabled style="opacity:0.3;cursor:not-allowed;"' : ''} title="下移">⬇️</button>
                <button type="button" class="btn btn-xs btn-danger" onclick="app.removePumpClusterRow(${sIdx}, ${cIdx})" title="删除分组">×</button>
              </div>
            </div>
            <div style="display: flex; flex-wrap: wrap; justify-content: space-between; align-items: center; gap: 6px; border-top: 1px dashed rgba(255,255,255,0.06); padding-top: 4px;">
              <div style="display: flex; align-items: center; gap: 6px; flex-wrap: wrap;">
                <span style="font-size: 11px; color: var(--text-dim); font-weight: 500;">纳入指标:</span>
                <div class="pump-cluster-metric-pills" style="display: flex; gap: 4px; flex-wrap: wrap;">
                  ${metricPillsHtml}
                </div>
              </div>
              <div style="display: flex; align-items: center; gap: 4px; font-size: 10px;">
                <span style="color: var(--text-dim);">快捷模版:</span>
                <button type="button" class="btn btn-xs btn-outline-secondary pump-cluster-preset-btn" data-preset="latency" style="padding: 1px 5px; font-size: 10px;" title="仅保留 Avg 与 Max 耗时指标">⚡时延</button>
                <button type="button" class="btn btn-xs btn-outline-secondary pump-cluster-preset-btn" data-preset="fault" style="padding: 1px 5px; font-size: 10px;" title="排查错误频次与峰值抖动">🚨故障</button>
                <button type="button" class="btn btn-xs btn-outline-secondary pump-cluster-preset-btn" data-preset="traffic" style="padding: 1px 5px; font-size: 10px;" title="关注请求调用量与消耗总量">📊吞吐</button>
                <button type="button" class="btn btn-xs btn-outline-secondary pump-cluster-preset-btn" data-preset="all" style="padding: 1px 5px; font-size: 10px;" title="勾选全部 6 项指标">🌐全选</button>
              </div>
            </div>
          </div>
        `;
      });

      card.innerHTML = `
        <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 6px;">
          <div style="display: flex; gap: 8px; align-items: center; flex: 1;">
            <input type="text" class="form-control form-control-sm pump-service-name" placeholder="服务名称 (如 OSD 存储进程)" value="${this.escape(m.service_name || '')}" style="width: 160px; font-weight: 600; color: #38bdf8;">
            <input type="text" class="form-control form-control-sm pump-service-pattern" placeholder="文件名匹配正则 (如 (?i).*osd.*pump\\.log.*$)" value="${this.escape(m.file_pattern || '')}" style="flex: 1;">
          </div>
          <button type="button" class="btn btn-xs btn-danger" onclick="app.removePumpServiceMapping(${sIdx})" style="margin-left: 8px;">🗑️ 删除服务</button>
        </div>
        <div style="display: flex; gap: 8px; align-items: center; margin-bottom: 8px;">
          <span style="font-size: 11px; color: var(--text-dim); white-space: nowrap;">🚫 排除点位正则:</span>
          <input type="text" class="form-control form-control-sm pump-exclude-pattern" placeholder="过滤点位正则 (选填，匹配点位单独隔离至过滤分组且不计入热力图，如 (debug|tick|heartbeat))" value="${this.escape(m.exclude_point_pattern || '')}" style="flex: 1;">
        </div>
        <div style="background: rgba(0,0,0,0.25); border: 1px dashed rgba(255,255,255,0.12); border-radius: 6px; padding: 8px 10px; margin-bottom: 8px;">
          <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 6px;">
            <span style="font-size: 11px; color: #38bdf8; font-weight: 600;">🎯 点位物理量纲换算正则 (选填，留空则 100% 保持原始值，无预置模板)</span>
            <span style="font-size: 10px; color: var(--text-dim);">未配置直接输出原始数值 val</span>
          </div>
          <div style="display: grid; grid-template-columns: 1fr 1fr 1fr 120px; gap: 8px; align-items: flex-end;">
            <div>
              <span style="font-size: 10px; color: var(--text-dim); display: block; margin-bottom: 2px;">⏱️ 时延点位正则 (avg/max 换算为 ms 并分配右轴):</span>
              <input type="text" class="form-control form-control-sm pump-latency-pattern" placeholder="如 ^.*lat$ (留空不换算)" value="${this.escape(m.latency_point_pattern || '')}">
            </div>
            <div>
              <span style="font-size: 10px; color: var(--text-dim); display: block; margin-bottom: 2px;">📊 带宽点位正则 (sum 自动除以时间差转为 MB/s):</span>
              <input type="text" class="form-control form-control-sm pump-bandwidth-pattern" placeholder="如 ^.*bytes$ (留空不换算)" value="${this.escape(m.bandwidth_point_pattern || '')}">
            </div>
            <div>
              <span style="font-size: 10px; color: var(--text-dim); display: block; margin-bottom: 2px;">📈 请求数点位正则 (req 自动除以时间差转 ops/s):</span>
              <input type="text" class="form-control form-control-sm pump-qps-pattern" placeholder="如 ^.*(req|msg)$ (留空不换算)" value="${this.escape(m.qps_point_pattern || '')}">
            </div>
            <div>
              <span style="font-size: 10px; color: var(--text-dim); display: block; margin-bottom: 2px;">时延基准量级:</span>
              <select class="form-control form-control-sm pump-latency-unit" style="font-size: 11px; padding: 2px 4px;">
                <option value="us" ${(m.latency_unit === 'us') ? 'selected' : ''}>微秒 (us → 自动换算为 ms)</option>
                <option value="ms" ${(!m.latency_unit || m.latency_unit === 'ms') ? 'selected' : ''}>毫秒 (ms, 保持原值)</option>
                <option value="us_raw" ${(m.latency_unit === 'us_raw') ? 'selected' : ''}>微秒 (us, 不换算原值)</option>
                <option value="s" ${(m.latency_unit === 's') ? 'selected' : ''}>秒 (s → 换算为 ms)</option>
              </select>
            </div>
          </div>
        </div>
        <div style="margin-left: 8px;">
          <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 4px;">
            <span style="font-size: 11px; color: var(--text-dim);">🌟 自定义核心分组 (未匹配点位将自动提取前缀聚类):</span>
            <button type="button" class="btn btn-xs btn-secondary" onclick="app.addPumpClusterRow(${sIdx})">➕ 添加分组</button>
          </div>
          <div class="pump-clusters-container" id="pump-clusters-${sIdx}">
            ${clustersHtml}
          </div>
        </div>
      `;
      list.appendChild(card);
    });

    // 绑定 Checkbox 与快捷模版点击
    list.querySelectorAll(".pump-cluster-metric-cb").forEach(cb => {
      cb.addEventListener("change", () => {
        const lbl = cb.closest(".pump-metric-check-label");
        if (lbl) {
          lbl.classList.toggle("btn-primary", cb.checked);
          lbl.classList.toggle("btn-secondary", !cb.checked);
        }
      });
    });

    list.querySelectorAll(".pump-cluster-preset-btn").forEach(pBtn => {
      pBtn.onclick = (e) => {
        e.preventDefault();
        const preset = pBtn.dataset.preset;
        let targets = [];
        if (preset === "latency") targets = ["avg", "max"];
        else if (preset === "fault") targets = ["req", "fail", "max"];
        else if (preset === "traffic") targets = ["req", "sum"];
        else targets = ["avg", "max", "min", "sum", "req", "fail"];

        const row = pBtn.closest(".pump-cluster-row");
        if (!row) return;
        row.querySelectorAll(".pump-cluster-metric-cb").forEach(cb => {
          cb.checked = targets.includes(cb.value);
          const lbl = cb.closest(".pump-metric-check-label");
          if (lbl) {
            lbl.classList.toggle("btn-primary", cb.checked);
            lbl.classList.toggle("btn-secondary", !cb.checked);
          }
        });
      };
    });
  },

  addPumpServiceMapping() {
    const cur = this.collectPumpMappings();
    cur.push({
      service_name: "新服务进程",
      file_pattern: "(?i).*pump\\.log.*$",
      exclude_point_pattern: "",
      clusters: [
        { name: "关键时延", pattern: "^.*lat.*$", description: "时延相关指标", metrics: ["avg", "max", "min", "sum", "req", "fail"] }
      ],
      latency_point_pattern: "",
      bandwidth_point_pattern: "",
      qps_point_pattern: "",
      latency_unit: "ms"
    });
    this.renderPumpMappings(cur);
  },

  removePumpServiceMapping(sIdx) {
    const cur = this.collectPumpMappings();
    cur.splice(sIdx, 1);
    this.renderPumpMappings(cur);
  },

  addPumpClusterRow(sIdx) {
    const cur = this.collectPumpMappings();
    if (cur[sIdx]) {
      cur[sIdx].clusters = cur[sIdx].clusters || [];
      cur[sIdx].clusters.push({ name: "", pattern: "", description: "", metrics: ["avg", "max", "min", "sum", "req", "fail"] });
      this.renderPumpMappings(cur);
    }
  },

  removePumpClusterRow(sIdx, cIdx) {
    const cur = this.collectPumpMappings();
    if (cur[sIdx] && cur[sIdx].clusters) {
      cur[sIdx].clusters.splice(cIdx, 1);
      this.renderPumpMappings(cur);
    }
  },

  movePumpClusterRow(sIdx, cIdx, direction) {
    const cur = this.collectPumpMappings();
    if (!cur[sIdx] || !cur[sIdx].clusters) return;
    const targetIdx = cIdx + direction;
    if (targetIdx < 0 || targetIdx >= cur[sIdx].clusters.length) return;
    const temp = cur[sIdx].clusters[cIdx];
    cur[sIdx].clusters[cIdx] = cur[sIdx].clusters[targetIdx];
    cur[sIdx].clusters[targetIdx] = temp;
    this.renderPumpMappings(cur);
  },

  collectPumpMappings() {
    const list = document.getElementById("chart-pump-mappings-list");
    if (!list) return [];
    const mappings = [];
    list.querySelectorAll(".pump-mapping-card").forEach(card => {
      let sName = card.querySelector(".pump-service-name")?.value.trim() || "";
      let sPattern = card.querySelector(".pump-service-pattern")?.value.trim() || "";
      let sExclude = card.querySelector(".pump-exclude-pattern")?.value.trim() || "";
      let sLatPat = card.querySelector(".pump-latency-pattern")?.value.trim() || "";
      let sBwPat = card.querySelector(".pump-bandwidth-pattern")?.value.trim() || "";
      let sQpsPat = card.querySelector(".pump-qps-pattern")?.value.trim() || "";
      let sLatUnit = card.querySelector(".pump-latency-unit")?.value || "ms";
      const clusters = [];
      card.querySelectorAll(".pump-cluster-row").forEach(row => {
        const cName = row.querySelector(".pump-cluster-name")?.value.trim() || "";
        const cPattern = row.querySelector(".pump-cluster-pattern")?.value.trim() || "";
        const cDesc = row.querySelector(".pump-cluster-desc")?.value.trim() || "";
        const checkedBoxes = Array.from(row.querySelectorAll(".pump-cluster-metric-cb:checked"));
        const metrics = checkedBoxes.map(cb => cb.value.toLowerCase());
        if (cName || cPattern) {
          clusters.push({
            name: cName || "未命名分组",
            pattern: cPattern || ".*",
            description: cDesc,
            metrics: metrics.length > 0 ? metrics : ["avg", "max", "min", "sum", "req", "fail"]
          });
        }
      });
      // 容错处理：若填写了服务名或聚类但遗漏文件名正则，提供缺省匹配正则
      if (sName || sPattern || sExclude || clusters.length > 0 || sLatPat || sBwPat || sQpsPat) {
        if (!sPattern) sPattern = "(?i).*pump\\.log.*$";
        if (!sName) sName = "自定义服务进程";
        mappings.push({
          service_name: sName,
          file_pattern: sPattern,
          exclude_point_pattern: sExclude,
          clusters: clusters,
          latency_point_pattern: sLatPat,
          bandwidth_point_pattern: sBwPat,
          qps_point_pattern: sQpsPat,
          latency_unit: sLatUnit
        });
      }
    });
    return mappings;
  },

  openCreateChartScriptModal() {
    document.getElementById("chart-script-id").value = "";
    document.getElementById("chart-script-name").value = "";
    document.getElementById("chart-script-pattern").value = "(?i).*iostat.*\\.log$";
    document.getElementById("chart-script-interpreter").value = "native:iostat";
    document.getElementById("chart-script-content").value = "# 内置 Go 原生高性能解析引擎 (微内核插件架构)\n# 具备零拷贝流式秒级解析能力，无需编写 Python 脚本。\n";
    document.getElementById("chart-script-desc").value = "";
    const devExc = document.getElementById("chart-script-device-exclude");
    if (devExc) devExc.value = "";
    const devInc = document.getElementById("chart-script-device-include");
    if (devInc) devInc.value = "";
    document.getElementById("chart-script-enabled").checked = true;
    const cmpAddChk = document.getElementById("chart-script-enable-compare");
    if (cmpAddChk) cmpAddChk.checked = false;
    document.getElementById("chart-script-file-name").style.display = "none";
    document.getElementById("chart-script-file-input").value = "";
    this.onChartScriptInterpreterChange("native:iostat");
    this.openModal("modal-chart-script");
  },

  openEditChartScriptModal(id) {
    const r = this.chartScripts.find(item => item.id === id);
    if (!r) return;
    document.getElementById("chart-script-id").value = r.id;
    document.getElementById("chart-script-name").value = r.name || "";
    document.getElementById("chart-script-pattern").value = r.file_pattern || "";
    document.getElementById("chart-script-interpreter").value = r.interpreter || "/usr/bin/python3";
    document.getElementById("chart-script-content").value = r.script_content || "";
    document.getElementById("chart-script-desc").value = r.description || "";
    const devExc = document.getElementById("chart-script-device-exclude");
    if (devExc) devExc.value = r.device_exclude_pattern || "";
    const devInc = document.getElementById("chart-script-device-include");
    if (devInc) devInc.value = r.device_include_pattern || "";
    document.getElementById("chart-script-enabled").checked = !!r.enabled;
    const cmpEditChk = document.getElementById("chart-script-enable-compare");
    if (cmpEditChk) cmpEditChk.checked = !!r.enable_compare;
    const nameBox = document.getElementById("chart-script-file-name");
    if (r.script_name) {
      nameBox.style.display = "block";
      nameBox.innerText = `已绑定文件: ${r.script_name}`;
    } else {
      nameBox.style.display = "none";
    }
    document.getElementById("chart-script-file-input").value = "";

    this.onChartScriptInterpreterChange(r.interpreter || "");
    if (r.interpreter === "native:pump") {
      this.renderPumpMappings(r.cluster_mappings || []);
    }

    this.openModal("modal-chart-script");
  },

  onChartScriptFileSelected(event) {
    const file = event.target.files && event.target.files[0];
    if (!file) return;

    const nameBox = document.getElementById("chart-script-file-name");
    nameBox.style.display = "block";
    nameBox.innerText = `正在读取本地文件: ${file.name} (${(file.size / 1024).toFixed(1)} KB)...`;

    const reader = new FileReader();
    reader.onload = (e) => {
      const content = e.target.result;
      document.getElementById("chart-script-content").value = content;
      nameBox.innerText = `已导入本地文件: ${file.name}`;
      
      // 自动推断解释器
      if (file.name.endsWith(".sh")) {
        document.getElementById("chart-script-interpreter").value = "/bin/bash";
      } else if (file.name.endsWith(".py")) {
        document.getElementById("chart-script-interpreter").value = "/usr/bin/python3";
      }
      
      // 若名称为空，自动填入
      const nameInput = document.getElementById("chart-script-name");
      if (!nameInput.value.trim()) {
        nameInput.value = file.name.replace(/\.[^/.]+$/, "") + " 时序分析";
      }
    };
    reader.onerror = () => {
      alert("读取本地文件失败！");
      nameBox.style.display = "none";
    };
    reader.readAsText(file);
  },

  insertChartScriptSample() {
    const sample = `#!/usr/bin/env python3
import sys, re, json
from collections import defaultdict

log_file = sys.argv[1] if len(sys.argv) > 1 else ""
if not log_file:
    print(json.dumps({"title": "iostat", "x_axis": {"data": []}, "series": [], "groups": []}))
    sys.exit(0)

GROUPS = [
    {"key": "latency", "name": "时延指标 (ms)", "unit": "ms", "description": "读写/丢弃/刷盘响应耗时与服务时延 (r_await, w_await, d_await, f_await, await, svctm)"},
    {"key": "queue_size", "name": "IO 大小与队列", "unit": "KB", "description": "请求平均尺寸与队列深度积压 (rareq-sz, wareq-sz, dareq-sz, avgrq-sz, aqu-sz, avgqu-sz)"},
    {"key": "throughput", "name": "吞吐量与 IOPS", "unit": "IOPS / KB/s", "description": "每秒读写/丢弃/刷盘操作数与带宽 (r/s, w/s, d/s, f/s, rkB/s, wkB/s, dkB/s)"},
    {"key": "saturation", "name": "利用率与饱和度 (%)", "unit": "%", "description": "磁盘设备时间占用比与饱和度 (%util)"}
]

METRIC_MAP = {
    # 时延指标 (兼容新内核 d_await/f_await 与老内核 await/svctm)
    "r_await":  ("时延指标 (ms)", "读时延 (r_await)", "ms"),
    "w_await":  ("时延指标 (ms)", "写时延 (w_await)", "ms"),
    "d_await":  ("时延指标 (ms)", "丢弃时延 (d_await)", "ms"),
    "f_await":  ("时延指标 (ms)", "刷盘时延 (f_await)", "ms"),
    "await":    ("时延指标 (ms)", "平均响应时延 (await)", "ms"),
    "svctm":    ("时延指标 (ms)", "服务耗时 (svctm)", "ms"),
    # IO 大小与队列 (兼容新内核 dareq-sz 与老内核 avgrq-sz/avgqu-sz)
    "rareq-sz": ("IO 大小与队列", "读请求大小 (rareq-sz)", "KB"),
    "wareq-sz": ("IO 大小与队列", "写请求大小 (wareq-sz)", "KB"),
    "dareq-sz": ("IO 大小与队列", "丢弃请求大小 (dareq-sz)", "KB"),
    "avgrq-sz": ("IO 大小与队列", "平均扇区大小 (avgrq-sz)", "sectors"),
    "aqu-sz":   ("IO 大小与队列", "队列深度 (aqu-sz)", "ops"),
    "avgqu-sz": ("IO 大小与队列", "平均队列深度 (avgqu-sz)", "ops"),
    # 吞吐量与 IOPS (兼容新内核 d/s, f/s, dkB/s 及老内核 rsec/s, wsec/s)
    "r/s":      ("吞吐量与 IOPS", "读 IOPS (r/s)", "IOPS"),
    "w/s":      ("吞吐量与 IOPS", "写 IOPS (w/s)", "IOPS"),
    "d/s":      ("吞吐量与 IOPS", "丢弃 IOPS (d/s)", "IOPS"),
    "f/s":      ("吞吐量与 IOPS", "刷盘 IOPS (f/s)", "IOPS"),
    "rkB/s":    ("吞吐量与 IOPS", "读吞吐 (rkB/s)", "KB/s"),
    "wkB/s":    ("吞吐量与 IOPS", "写吞吐 (wkB/s)", "KB/s"),
    "dkB/s":    ("吞吐量与 IOPS", "丢弃吞吐 (dkB/s)", "KB/s"),
    "rMB/s":    ("吞吐量与 IOPS", "读吞吐 (rMB/s)", "MB/s"),
    "wMB/s":    ("吞吐量与 IOPS", "写吞吐 (wMB/s)", "MB/s"),
    "dMB/s":    ("吞吐量与 IOPS", "丢弃吞吐 (dMB/s)", "MB/s"),
    "rsec/s":   ("吞吐量与 IOPS", "读扇区率 (rsec/s)", "sec/s"),
    "wsec/s":   ("吞吐量与 IOPS", "写扇区率 (wsec/s)", "sec/s"),
    # 利用率与饱和度
    "%util":    ("利用率与饱和度 (%)", "磁盘利用率 (%util)", "%")
}

timestamps = []
current_time = ""
current_headers = []
dev_metrics = defaultdict(lambda: defaultdict(list))
anomalies = []
seen_timestamps = set()

re_time = re.compile(r"^(?:Time:\\s+)?(\\d{2}/\\d{2}/\\d{2,4}\\s+\\d{2}:\\d{2}:\\d{2}(?:\\s+[AP]M)?|\\d{4}-\\d{2}-\\d{2}[ T]\\d{2}:\\d{2}:\\d{2}|\\d{2}:\\d{2}:\\d{2})")

try:
    with open(log_file, "r", encoding="utf-8", errors="ignore") as f:
        line_idx = 0
        for raw_line in f:
            line_idx += 1
            line = raw_line.strip()
            if not line:
                continue
            
            tm = re_time.match(line)
            if tm:
                current_time = tm.group(1)
                if current_time not in seen_timestamps:
                    timestamps.append(current_time)
                    seen_timestamps.add(current_time)
                continue
            
            if line.startswith("avg-cpu:") or line.startswith("Linux "):
                continue
            
            parts = line.split()
            if not parts:
                continue
            
            if parts[0].rstrip(":").lower() == "device":
                current_headers = [p.rstrip(":").lower() for p in parts]
                continue
            
            if len(parts) >= 2 and (not parts[0].isdigit()) and not parts[0].startswith("avg-cpu"):
                dev = parts[0]
                vals = parts[1:]
                
                if current_headers and len(current_headers) >= len(parts):
                    for i, val_str in enumerate(vals):
                        col_idx = i + 1
                        if col_idx < len(current_headers):
                            col_name = current_headers[col_idx]
                            if col_name in METRIC_MAP:
                                try:
                                    val = float(val_str)
                                    dev_metrics[dev][col_name].append(val)
                                except ValueError:
                                    pass
                else:
                    try:
                        util = float(parts[-1])
                        dev_metrics[dev]["%util"].append(util)
                    except ValueError:
                        pass
                
                if "%util" in dev_metrics[dev] and dev_metrics[dev]["%util"]:
                    latest_util = dev_metrics[dev]["%util"][-1]
                    if latest_util >= 85.0:
                        anomalies.append({
                            "time": current_time or str(line_idx),
                            "index": len(timestamps) - 1 if timestamps else 0,
                            "metric": f"{dev} 磁盘利用率 (%util)",
                            "value": latest_util,
                            "severity": "CRITICAL" if latest_util >= 95.0 else "WARNING",
                            "reason": f"设备 {dev} 磁盘利用率高达 {latest_util}%",
                            "line_number": line_idx
                        })
                for lat_key in ("w_await", "r_await", "d_await", "f_await", "await"):
                    if lat_key in dev_metrics[dev] and dev_metrics[dev][lat_key]:
                        lat_val = dev_metrics[dev][lat_key][-1]
                        if lat_val >= 200.0:
                            anomalies.append({
                                "time": current_time or str(line_idx),
                                "index": len(timestamps) - 1 if timestamps else 0,
                                "metric": f"{dev} {lat_key}",
                                "value": lat_val,
                                "severity": "CRITICAL" if lat_val >= 500.0 else "WARNING",
                                "reason": f"设备 {dev} I/O {lat_key} 响应时延突增至 {lat_val}ms",
                                "line_number": line_idx
                            })
except Exception:
    pass

series = []
for dev in sorted(dev_metrics.keys()):
    for metric_key, values in dev_metrics[dev].items():
        if metric_key in METRIC_MAP:
            grp, metric_desc, unit = METRIC_MAP[metric_key]
            series.append({
                "name": f"{dev} {metric_desc}",
                "group": grp,
                "target": dev,
                "metric": metric_desc,
                "unit": unit,
                "chart_type": "line",
                "tags": {"device": dev, "metric": metric_key},
                "data": values
            })

max_pts = max([len(s["data"]) for s in series], default=0)
if not timestamps:
    timestamps = [str(i) for i in range(1, max_pts + 1)]
elif len(timestamps) < max_pts:
    timestamps.extend([str(i) for i in range(len(timestamps) + 1, max_pts + 1)])

result = {
    "title": "iostat 磁盘多维性能时序分析 (IOPS/时延/吞吐/利用率)",
    "description": "全面解析 iostat 输出，支持全部磁盘在时延、队列、吞吐量与饱和度四维分组隔离下监控",
    "x_axis": {
        "label": "采样时间",
        "type": "time",
        "data": timestamps
    },
    "groups": GROUPS,
    "series": series,
    "anomalies": anomalies
}
print(json.dumps(result))
`;
    document.getElementById("chart-script-content").value = sample;
    document.getElementById("chart-script-interpreter").value = "/usr/bin/python3";
  },

  async submitChartScript() {
    const id = document.getElementById("chart-script-id").value.trim();
    const name = document.getElementById("chart-script-name").value.trim();
    const pattern = document.getElementById("chart-script-pattern").value.trim();
    const interpreter = document.getElementById("chart-script-interpreter").value;
    let content = document.getElementById("chart-script-content").value.trim();
    const desc = document.getElementById("chart-script-desc").value.trim();
    const devExclude = (document.getElementById("chart-script-device-exclude")?.value || "").trim();
    const devInclude = (document.getElementById("chart-script-device-include")?.value || "").trim();
    const enabled = document.getElementById("chart-script-enabled").checked;
    const enableCompare = !!document.getElementById("chart-script-enable-compare")?.checked;
    const fileInput = document.getElementById("chart-script-file-input");
    const scriptName = (fileInput && fileInput.files && fileInput.files[0]) ? fileInput.files[0].name : "";

    let clusterMappings = [];
    if (interpreter === "native:pump") {
      clusterMappings = this.collectPumpMappings();
      if (!content) {
        content = `# 内置 Go 原生 PUMP 通用性能打点引擎\n# 基于文件名特征匹配服务聚类，未配置点位自动按前缀归类并排列在自定义分组之后。\n`;
      }
    }

    if (!name || !pattern || (!content && interpreter !== "native:pump")) {
      alert("请填写完整的规则名称与目标匹配正则！");
      return;
    }

    try {
      const payload = {
        name,
        file_pattern: pattern,
        interpreter,
        script_content: content,
        script_name: scriptName,
        description: desc,
        device_exclude_pattern: devExclude,
        device_include_pattern: devInclude,
        cluster_mappings: clusterMappings,
        enabled,
        enable_compare: enableCompare,
      };

      const url = id ? `/api/chart-scripts/${id}` : "/api/chart-scripts";
      const method = id ? "PUT" : "POST";
      const res = await this.api(url, method, payload);
      if (!res.ok) throw new Error(await res.text());

      this.closeModal("modal-chart-script");
      await this.loadChartScripts();
      if (typeof this.showToast === "function") {
        this.showToast("已成功保存图表脚本与服务点位聚类规则！", "success");
      } else {
        alert("已成功保存图表脚本与服务点位聚类规则！");
      }
    } catch (e) {
      alert("保存图表脚本失败: " + e.message);
    }
  },

  async toggleChartScript(id, enabled) {
    const r = this.chartScripts.find(item => item.id === id);
    if (!r) return;
    try {
      const payload = { ...r, enabled };
      const res = await this.api(`/api/chart-scripts/${id}`, "PUT", payload);
      if (!res.ok) throw new Error(await res.text());
      this.loadChartScripts();
    } catch (e) {
      alert("更新状态失败: " + e.message);
    }
  },

  async deleteChartScript(id) {
    const ok = await this.confirmModal({
      title: "删除图表解析脚本",
      message: "确定要删除该时序指标图表解析脚本吗？",
      description: "⚠️ 说明：删除后系统将不再对此类格式的日志文件提供自动指标可视化图表与波峰嗅探。",
      type: "warning",
      confirmText: "确定删除",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/chart-scripts/${id}`, "DELETE");
      if (!res.ok) throw new Error(await res.text());
      this.toastSuccess("图表解析脚本已成功删除！");
      this.loadChartScripts();
    } catch (e) {
      alert("删除脚本失败: " + e.message);
    }
  },

  async resetChartScriptToDefault(id) {
    const ok = await this.confirmModal({
      title: "恢复官方出厂默认配置",
      message: "确定将该时序图表解析规则重置为官方最新出厂默认配置吗？",
      description: "💡 说明：重置后将拉取官方最新解析说明与高效正则，但已保存的服务点位聚类分组将予以保留。",
      type: "warning",
      confirmText: "确认重置",
      cancelText: "取消"
    });
    if (!ok) return;

    try {
      const res = await this.api(`/api/chart-scripts/${id}/reset-default`, "POST");
      if (!res.ok) throw new Error(await res.text());
      this.toastSuccess("已成功恢复为官方出厂配置！");
      this.loadChartScripts();
    } catch (e) {
      alert("重置出厂默认失败: " + e.message);
    }
  },

  // 嗅探当前选中的日志文件是否匹配图表脚本
  // 嗅探当前选中的日志文件是否匹配图表脚本 (支持 autoOpen 默认展示图表)
  async checkFileChartRule(archiveID, relPath, autoOpen = false) {
    const btn = document.getElementById("btn-view-file-chart");
    if (!btn) return;
    btn.style.display = "none";
    this.currentMatchedChartRules = [];

    if (!archiveID || !relPath) return;

    try {
      const res = await this.api(`/api/archives/${archiveID}/chart-match?file=${encodeURIComponent(relPath)}`);
      if (res.ok) {
        // 防抖校验：确保异步响应返回时，当前查看的依然是该文件
        if (!this.currentViewingFile || this.currentViewingFile.archiveID !== archiveID || this.currentViewingFile.relPath !== relPath) {
          return;
        }

        const matched = await res.json();
        if (matched && matched.length > 0) {
          this.currentMatchedChartRules = matched;
          btn.style.display = "inline-flex";
          const firstRule = matched[0];
          const isFlame = (firstRule.interpreter === "native:perf" || firstRule.id.includes("perf") || (firstRule.name && (firstRule.name.includes("perf") || firstRule.name.includes("火焰图"))));
          if (isFlame) {
            btn.innerHTML = `🔥 切换至性能火焰图 (${this.escape(firstRule.name)})`;
            btn.title = `点击使用 [${firstRule.name}] 绘制全交互式调用栈性能火焰图 (Flame Graph)`;
          } else {
            btn.innerHTML = `📈 切换至时序图表 (${this.escape(firstRule.name)})`;
            btn.title = `点击切换至可视化时序折线图 (${this.escape(firstRule.name)})`;
          }

          if (autoOpen) {
            this.openChartView(archiveID, relPath, firstRule.id);
          }
        }
      }
    } catch (e) {
      console.warn("嗅探文件图表规则失败:", e);
    }
  },

  openMatchedChartForCurrentFile() {
    if (!this.currentViewingFile || !this.currentMatchedChartRules || this.currentMatchedChartRules.length === 0) {
      alert("当前文件未匹配到有效的图表解析脚本！");
      return;
    }
    const rule = this.currentMatchedChartRules[0];
    this.openChartView(this.currentViewingFile.archiveID, this.currentViewingFile.relPath, rule.id);
  },

  async openChartView(archiveID, filePath, scriptRuleID, startTime = "", endTime = "", targetGroup = "") {
    // 参数自适应容错：若未传 filePath 或参数错位，自适应提取与纠偏
    if (!filePath && archiveID && (archiveID.includes("/") || archiveID.includes("."))) {
      filePath = archiveID;
      archiveID = this.activeChartState?.archiveID || (this.currentViewingFile && this.currentViewingFile.archiveID) || "";
    }
    if (!scriptRuleID) {
      scriptRuleID = this.activeChartState?.ruleID || (this.currentMatchedChartRules && this.currentMatchedChartRules[0]?.id) || "";
    }

    this.activeChartState.archiveID = archiveID;
    this.activeChartState.filePath = filePath;
    this.activeChartState.ruleID = scriptRuleID;
    this.activeChartState.startTime = startTime;
    this.activeChartState.endTime = endTime;
    this.activeChartState.isZoomed = !!(startTime || endTime);
    this.activeChartState.hoverIndex = -1;
    this.activeChartState.currentAnomalyIdx = 0;
    const isDisk = (scriptRuleID === "chart_script_iostat_default" || (filePath && filePath.includes("iostat")));
    const isPump = (scriptRuleID && scriptRuleID.includes("pump")) || (filePath && filePath.includes("pump"));
    let initialGroup = targetGroup;
    if (!initialGroup) {
      if (isDisk) {
        initialGroup = "磁盘利用率";
      } else if (isPump) {
        const r = (this.chartScripts || []).find(x => x.id === scriptRuleID) ||
                  (this.currentMatchedChartRules || []).find(x => x.id === scriptRuleID);
        if (r && r.cluster_mappings && r.cluster_mappings.length > 0) {
          const m = r.cluster_mappings.find(cm => cm.file_pattern && this.chartPatternMatches(cm.file_pattern, filePath, "i")) ||
                    r.cluster_mappings.find(cm => !cm.file_pattern) || null;
          if (m && m.clusters && m.clusters.length > 0 && m.clusters[0].name) {
            initialGroup = "🌟 " + m.clusters[0].name;
          }
        }
        if (!initialGroup) {
          initialGroup = "🔥 全部点位 (All)";
        }
      }
    }
    this.activeChartState.currentGroup = initialGroup || "";
    this.activeChartState.hasPreloadedAll = false;
    this.activeChartState.fullPumpData = null;
    this.activeChartState.selectedSeries = "__all__";
    this.activeChartState.searchKeyword = "";
    this.activeChartState.isTop5Focus = false;
    this.activeChartState.groupCache = new Map();
    if (this._seriesColorCache) {
      this._seriesColorCache.clear();
    }
    this.activeChartState.coreDrilldown = "";
    this.activeChartState.viewMode = isPump ? "line" : "";
    this.activeChartState.metricDimension = "util";
    this.activeChartState.pumpMetricDimension = "avg";
    this.activeChartState.coreBatch = "all";
    this.activeChartState.coreSortMode = "index";
    this.activeChartState.isInsightsOpen = false;
    this.activeChartState.hoverCol = -1;
    this.activeChartState.hoverRow = -1;
    this.activeChartState.targetTime = "";
    this.activeChartState.locatedTimeIndex = -1;
    this.activeChartState.hiddenSeries = new Set();
    this.unpinChartTooltip();

    const sortSelect = document.getElementById("chart-core-sort-select");
    if (sortSelect) sortSelect.value = "index";
    const insightsPanel = document.getElementById("chart-top-insights-panel");
    if (insightsPanel) insightsPanel.style.display = "none";
    const insightsBtn = document.getElementById("btn-toggle-insights");
    if (insightsBtn) insightsBtn.innerText = "🧠 异常根因诊断 ▾";

    const top5Btn = document.getElementById("btn-chart-top5");
    if (top5Btn) {
      top5Btn.classList.remove("active");
      top5Btn.innerText = "🔥 聚焦 Top 5";
    }
    const searchInput = document.getElementById("chart-search-input");
    if (searchInput) searchInput.value = "";

    const matchedRule = (this.chartScripts || []).find(r => r.id === scriptRuleID) ||
                        (this.currentMatchedChartRules || []).find(r => r.id === scriptRuleID);
    this.activeChartState.deviceExcludePattern = matchedRule?.device_exclude_pattern || "";
    this.activeChartState.deviceIncludePattern = matchedRule?.device_include_pattern || "";
    const devFilterInp = document.getElementById("chart-device-filter-input");
    if (devFilterInp) {
      devFilterInp.value = this.activeChartState.deviceExcludePattern;
    }
    const devBadge = document.getElementById("chart-filtered-device-badge");
    if (devBadge) devBadge.style.display = "none";

    this.activeChartState.fullStartTime = null;
    this.activeChartState.fullEndTime = null;
    const startInp = document.getElementById("chart-time-start-input");
    const endInp = document.getElementById("chart-time-end-input");
    const hintSpan = document.getElementById("chart-time-range-hint");
    if (startInp) { startInp.value = startTime || ""; startInp.style.borderColor = ""; }
    if (endInp) { endInp.value = endTime || ""; endInp.style.borderColor = ""; }
    if (hintSpan) { hintSpan.innerText = ""; hintSpan.style.color = "var(--text-dim)"; }

    const fileBadge = document.getElementById("chart-matched-file-badge");
    if (fileBadge) {
      fileBadge.innerText = filePath ? (filePath.split("/").pop() || filePath) : "";
    }
    const resBadge = document.getElementById("chart-resolution-badge");
    if (resBadge) {
      resBadge.className = "badge badge-muted";
    }
    // 立即重置历史残留的 DOM 状态，杜绝展示上一次打开的旧分组与旧指标
    const groupTabsBar = document.getElementById("chart-group-tabs-bar");
    if (groupTabsBar) {
      groupTabsBar.style.display = "flex";
    }
    const groupTabs = document.getElementById("chart-group-tabs");
    if (groupTabs) {
      groupTabs.innerHTML = `<span class="chart-group-loading-pill" style="color:var(--text-dim); font-size:12px; padding: 4px 10px; display:inline-flex; align-items:center; gap:6px;">
        <span class="loading-spinner" style="width:12px; height:12px; border-width:2px;"></span> 正在载入最新性能分组...
      </span>`;
    }
    const seriesFilter = document.getElementById("chart-series-filter");
    if (seriesFilter) {
      seriesFilter.innerHTML = `<option value="__all__">指标数据加载中...</option>`;
    }
    const triggerText = document.getElementById("chart-series-trigger-text");
    if (triggerText) {
      triggerText.innerText = "指标数据加载中...";
    }
    this.closeSeriesDropdown();
    const legendContainer = document.getElementById("chart-legend-container");
    if (legendContainer) {
      legendContainer.innerHTML = "";
    }

    const chartModal = document.getElementById("modal-chart-view");
    if (chartModal) {
      chartModal.classList.add("maximized");
      const icon = document.getElementById("icon-chart-maximize");
      if (icon) icon.innerText = "🗗";
      const btn = document.getElementById("btn-chart-maximize");
      if (btn) btn.title = "还原窗口大小 (支持双击标题栏切换)";
      const modalContent = chartModal.querySelector(".modal-content");
      if (modalContent) {
        modalContent.classList.add("modal-chart-maximized");
        modalContent.style.maxWidth = "";
        modalContent.style.width = "";
        modalContent.style.height = "";
        modalContent.style.maxHeight = "";
      }
    }

    this.openModal("modal-chart-view");
    await this.fetchAndRenderChart();
  },

  toggleChartMaximize() {
    const modal = document.getElementById("modal-chart-view");
    if (!modal) return;
    const isMax = modal.classList.toggle("maximized");
    const icon = document.getElementById("icon-chart-maximize");
    const btn = document.getElementById("btn-chart-maximize");
    if (icon) {
      icon.innerText = isMax ? "🗗" : "⛶";
    }
    if (btn) {
      btn.title = isMax ? "还原窗口大小 (支持双击标题栏切换)" : "最大化图表窗口 (支持双击标题栏切换)";
    }
    const modalContent = modal.querySelector(".modal-content");
    if (modalContent) {
      modalContent.classList.toggle("modal-chart-maximized", isMax);
      if (isMax) {
        modalContent.style.maxWidth = "";
        modalContent.style.width = "";
        modalContent.style.height = "";
        modalContent.style.maxHeight = "";
      } else {
        modalContent.style.maxWidth = "1100px";
        modalContent.style.width = "95vw";
        modalContent.style.height = "85vh";
        modalContent.style.maxHeight = "850px";
      }
    }
    if (this._maximizeResizeTimer) {
      clearTimeout(this._maximizeResizeTimer);
    }
    this._maximizeResizeTimer = setTimeout(() => {
      requestAnimationFrame(() => this.drawChart());
    }, 100);
  },

  toggleAnomaliesDrawer() {
    const chips = document.getElementById("chart-anomalies-chips");
    const btn = document.getElementById("btn-toggle-anomalies-drawer");
    if (!chips || !btn) return;
    if (chips.style.display === "none" || !chips.style.display) {
      chips.style.display = "flex";
      btn.innerText = "收起清单 ▴";
    } else {
      chips.style.display = "none";
      btn.innerText = "展开清单 ▾";
    }
    setTimeout(() => this.drawChart(), 50);
  },

  selectTopAnomalies(list, maxCount = 100) {
    if (!list || list.length === 0) return [];

    const scored = list.map(a => {
      let score = 0;
      if (a.severity === "CRITICAL") score += 100000;
      if (typeof a.diff === "number" && a.diff > 0) {
        score += a.diff * 10;
      } else {
        const m = (a.reason || "").match(/(?:波动|跌落):\s*([+-]?\d+(?:\.\d+)?)/);
        if (m) {
          score += Math.abs(parseFloat(m[1])) * 10;
        } else {
          score += Math.abs(typeof a.value === "number" ? a.value : 0);
        }
      }
      return { anomaly: a, score: score };
    });

    // 严格按突变变化量得分降序排列（Top 1 为全组变化最剧烈的突变点）
    scored.sort((a, b) => {
      if (b.score !== a.score) return b.score - a.score;
      return (a.anomaly.index || 0) - (b.anomaly.index || 0);
    });

    const limit = maxCount > 0 ? Math.min(scored.length, maxCount) : scored.length;
    // 严格保持变化大小 TOP 降序排列 (不按时间重新排序，保证上一处/下一处严格按变化大小 TOP 导航)
    return scored.slice(0, limit).map(item => item.anomaly);
  },

  getActiveAnomalies() {
    const data = this.activeChartData;
    if (!data || !data.anomalies || data.anomalies.length === 0) return [];
    const sel = this.activeChartState.selectedSeries || "__all__";
    const curGroup = this.activeChartState.currentGroup || "__all__";

    const cacheKey = `${curGroup}__${sel}`;
    if (this._cachedAnomaliesKey === cacheKey && this._cachedAnomalies) {
      return this._cachedAnomalies;
    }

    let filtered = data.anomalies;

    // 若当前为特定分组（非全量），严格对齐当前组系列指标，杜绝其他维度（如读写IOPS）突变事件泄露残留
    if (curGroup !== "__all__") {
      const groupSeries = this.getGroupAllSeries();
      if (groupSeries && groupSeries.length > 0) {
        const groupMetricSet = new Set();
        for (let i = 0; i < groupSeries.length; i++) {
          const s = groupSeries[i];
          if (s.name) {
            groupMetricSet.add(s.name);
            const rawName = s.name.replace(/\s*\([^)]*\)$/, "").trim();
            groupMetricSet.add(rawName);
          }
          if (s.metric) groupMetricSet.add(s.metric);
          if (s.target) groupMetricSet.add(s.target);
        }
        filtered = filtered.filter(a => {
          if (!a.metric) return false;
          if (groupMetricSet.has(a.metric)) return true;
          if (a.target && groupMetricSet.has(a.target)) return true;
          const rawA = a.metric.replace(/\s*\([^)]*\)$/, "").trim();
          return groupMetricSet.has(rawA);
        });
      }
    }

    // 若用户在下拉框中选定了具体设备/指标系列，则过滤为仅展示该设备的突变
    if (sel !== "__all__") {
      filtered = filtered.filter(a => {
        if (!a.metric) return false;
        return a.metric === sel || sel.startsWith(a.metric) || a.metric.startsWith(sel);
      });
    }

    // 体验革新：严格按照突变大小 TOP 降序排序（最大变化排最前），单组最多展示 100 条
    filtered = this.selectTopAnomalies(filtered, 100);

    this._cachedAnomaliesKey = cacheKey;
    this._cachedAnomalies = filtered;
    return filtered;
  },

  // 智能格式化跳转关键词：根据图表原始时间制式 (12h/24h) 自动换算，匹配日志文件原生文本
  formatJumpTimeKeyword(timeStr, targetFormat = "") {
    if (!timeStr) return "";
    const m = timeStr.match(/(\d{1,2}):(\d{2}):(\d{2})/);
    if (!m) {
      return timeStr.split(" ").pop();
    }
    const h24 = parseInt(m[1], 10);
    const mm = m[2];
    const ss = m[3];

    // 如果日志源数据是 12 小时制，则换算为 12 小时制 (多数 Linux mpstat 12 小时制使用两位补零，如 11:31:59 或 04:20:10)
    if (targetFormat === "12h") {
      const h12 = (h24 % 12 === 0) ? 12 : (h24 % 12);
      const h12Pad = String(h12).padStart(2, "0");
      return `${h12Pad}:${mm}:${ss}`;
    }

    return `${String(h24).padStart(2, "0")}:${mm}:${ss}`;
  },

  jumpCurrentAnomalyToLog() {
    const anomalies = this.getActiveAnomalies();
    if (!anomalies || anomalies.length === 0) return;
    const a = anomalies[this.activeChartState.currentAnomalyIdx];
    if (!a) return;
    
    const archiveID = this.activeChartState.archiveID;
    const filePath = this.activeChartState.filePath;
    const line = a.line_number || 0;
    const core = this.activeChartState.coreDrilldown || (a.metric ? a.metric.split(" ")[0] : "");
    const timeFmt = this.activeChartData?.time_format || "";

    const kw = line > 0 ? "" : this.formatJumpTimeKeyword(a.time, timeFmt);

    this.closeModal("modal-chart-view");

    const browserModal = document.getElementById("modal-file-browser");
    if (browserModal && browserModal.classList.contains("active") && this.currentViewingArchiveID === archiveID) {
      this.ensureParentDirsExpanded(filePath);
      this.renderFileTree(archiveID, this.browserFiles, this.currentTreeFilter);
      this.loadFileContent(archiveID, filePath, 0, line, kw, 1, 500, core);
    } else {
      this.openViewerAndJump(archiveID, filePath, line, kw, core);
    }
  },

  // 工业级高对比度 36 色调色板 (WCAG AAA for Dark Mode)
  INDUSTRIAL_CONTRAST_PALETTE: [
    "#0284c7", "#f59e0b", "#10b981", "#ec4899", "#8b5cf6",
    "#06b6d4", "#f97316", "#22c55e", "#d946ef", "#6366f1",
    "#14b8a6", "#eab308", "#84cc16", "#f43f5e", "#a855f7",
    "#38bdf8", "#fb923c", "#4ade80", "#fb7185", "#c084fc",
    "#2dd4bf", "#facc15", "#a3e635", "#e879f9", "#3b82f6",
    "#ef4444", "#fdba74", "#86efac", "#f472b6", "#a78bfa",
    "#67e8f9", "#fde047", "#bef264", "#fca5a5", "#93c5fd", "#cbd5e1"
  ],

  resolveVisibleSeriesColors(visibleSeries) {
    if (!visibleSeries || visibleSeries.length === 0) return;
    if (!this._seriesColorCache) {
      this._seriesColorCache = new Map();
    }

    // 统计当前同屏中每个点位 (target) 出现的次数及独立点位顺序名录
    const targetCounts = {};
    const distinctTargets = [];
    visibleSeries.forEach(s => {
      const t = s.target || s.Target || (s.name ? s.name.replace(/\s*\([^)]*\)$/, "").trim() : "");
      if (t) {
        if (!targetCounts[t]) {
          distinctTargets.push(t);
        }
        targetCounts[t] = (targetCounts[t] || 0) + 1;
      }
    });

    // SRE 标准指标语义色 (平均天蓝、峰值高亮玫红、低谷翡翠绿、总量紫、频次靛蓝、错误烈焰红)
    const metricSemanticColors = {
      "avg": "#0284c7",
      "max": "#f43f5e",
      "min": "#10b981",
      "sum": "#8b5cf6",
      "req": "#6366f1",
      "fail": "#ef4444"
    };

    const usedColors = new Set();
    const palette = this.INDUSTRIAL_CONTRAST_PALETTE;

    // 当同屏展示多个独立点位时（同一组内多点位对比模式）：
    // 规划点位级别的大色相差色彩映射表 targetColorMap，彻底杜绝多读全蓝、多写全橙或相近色混淆
    const targetColorMap = new Map();
    if (distinctTargets.length > 1) {
      const categoryUsed = new Set();

      // 第一轮：为具备显著运维语义的首发点位分配标志性经典主色
      // 读优先赋予高亮天蓝 #0284c7，写优先赋予琥珀橙 #f59e0b，同步优先赋予紫罗兰 #8b5cf6，错误优先赋予警示红 #ef4444
      distinctTargets.forEach(tgt => {
        const low = tgt.toLowerCase();
        const isWrite = low.includes("write") || low.includes("_wr") || low.startsWith("wr_") || low.includes("tx") || low.includes("send") || low.includes("out") || low.includes("put") || low.includes("append");
        const isRead = low.includes("read") || low.includes("_rd") || low.startsWith("rd_") || low.includes("rx") || low.includes("recv") || low.includes("_in") || low.includes("get") || low.includes("fetch") || low.includes("load");
        const isSync = low.includes("sync") || low.includes("flush") || low.includes("commit") || low.includes("wal") || low.includes("persist");
        const isFail = low.includes("fail") || low.includes("err") || low.includes("drop") || low.includes("timeout");

        let semColor = "";
        let cat = "";
        if (isWrite && !isRead) { cat = "write"; semColor = "#f59e0b"; }
        else if (isRead && !isWrite) { cat = "read"; semColor = "#0284c7"; }
        else if (isSync) { cat = "sync"; semColor = "#8b5cf6"; }
        else if (isFail) { cat = "fail"; semColor = "#ef4444"; }

        if (cat && !categoryUsed.has(cat) && !usedColors.has(semColor.toLowerCase())) {
          targetColorMap.set(tgt, semColor);
          usedColors.add(semColor.toLowerCase());
          categoryUsed.add(cat);
        }
      });

      // 第二轮：为组内同语义后续点位（如第 2、3、4 个读点位）以及常规点位分配高对比工业色
      let paletteIdx = 0;
      distinctTargets.forEach((tgt, tgtIdx) => {
        if (targetColorMap.has(tgt)) return;

        // 优先检查后端是否已预分配且当前组尚未被占用的有效色
        const firstSeries = visibleSeries.find(s => (s.target || s.Target || (s.name ? s.name.replace(/\s*\([^)]*\)$/, "").trim() : "")) === tgt);
        let candidate = "";
        if (firstSeries && firstSeries.color && typeof firstSeries.color === "string" && (firstSeries.color.startsWith("#") || firstSeries.color.startsWith("rgb"))) {
          const cLower = firstSeries.color.toLowerCase();
          if (!usedColors.has(cLower)) {
            candidate = firstSeries.color;
          }
        }

        if (!candidate) {
          for (let i = 0; i < palette.length; i++) {
            const c = palette[(paletteIdx + i) % palette.length];
            if (!usedColors.has(c.toLowerCase())) {
              candidate = c;
              paletteIdx = (paletteIdx + i + 1) % palette.length;
              break;
            }
          }
        }

        if (!candidate) {
          const hue = (tgtIdx * 137.508) % 360;
          candidate = `hsl(${Math.round(hue)}, 85%, 62%)`;
        }

        targetColorMap.set(tgt, candidate);
        usedColors.add(candidate.toLowerCase());
      });
    }

    visibleSeries.forEach((s, idx) => {
      const name = s.name || s.Name || "";
      const tgt = s.target || s.Target || (name ? name.replace(/\s*\([^)]*\)$/, "").trim() : "");
      let met = (s.metric || s.Metric || "").toLowerCase();
      if (!met && name) {
        const m = name.match(/^(.*?)\s*\((avg|max|min|sum|req|fail)\)$/i);
        if (m) met = m[2].toLowerCase();
      }

      let candidate = "";

      if (distinctTargets.length <= 1) {
        // 单点位深度剖析模式：优先赋予各细分指标的标准语义色
        const hasSiblingMetrics = tgt && targetCounts[tgt] > 1;
        if (hasSiblingMetrics && met && metricSemanticColors[met]) {
          candidate = metricSemanticColors[met];
        } else if (s.color && typeof s.color === "string" && (s.color.startsWith("#") || s.color.startsWith("rgb"))) {
          candidate = s.color;
        } else {
          let hashKey = tgt ? `${tgt}::${met || 'val'}` : (name || `series_${idx}`);
          let hash = 0;
          for (let i = 0; i < hashKey.length; i++) {
            hash = (hash << 5) - hash + hashKey.charCodeAt(i);
            hash |= 0;
          }
          candidate = palette[Math.abs(hash) % palette.length];
        }

        // 防碰撞安全网 (单点位模式)
        if (usedColors.has(candidate.toLowerCase())) {
          for (let c of palette) {
            if (!usedColors.has(c.toLowerCase())) {
              candidate = c;
              break;
            }
          }
          if (usedColors.has(candidate.toLowerCase())) {
            const hue = (idx * 137.508) % 360;
            candidate = `hsl(${Math.round(hue)}, 85%, 62%)`;
          }
        }
      } else {
        // 同一组内多点位对比模式：
        const baseColor = targetColorMap.get(tgt) || palette[idx % palette.length];
        if (!met || met === "avg" || targetCounts[tgt] === 1) {
          candidate = baseColor;
        } else {
          // 该点位同时勾选了非 avg 的额外细分指标：尝试指标标准色或备用无碰撞色
          if (metricSemanticColors[met] && !usedColors.has(metricSemanticColors[met].toLowerCase())) {
            candidate = metricSemanticColors[met];
          } else {
            for (let c of palette) {
              if (!usedColors.has(c.toLowerCase())) {
                candidate = c;
                break;
              }
            }
            if (!candidate) {
              candidate = baseColor;
            }
          }
        }
      }

      usedColors.add(candidate.toLowerCase());
      s._resolvedColor = candidate;
      if (name) {
        this._seriesColorCache.set(name, candidate);
      }
    });
  },

  getSeriesColor(seriesOrName, target, metric, explicitColor) {
    let name = "";
    let tgt = "";
    let met = "";
    let col = "";

    if (seriesOrName && typeof seriesOrName === "object") {
      if (seriesOrName._resolvedColor) {
        return seriesOrName._resolvedColor;
      }
      name = seriesOrName.name || seriesOrName.Name || "";
      tgt = seriesOrName.target || seriesOrName.Target || "";
      met = seriesOrName.metric || seriesOrName.Metric || "";
      col = seriesOrName.color || seriesOrName.Color || "";
    } else {
      name = seriesOrName || "";
      tgt = target || "";
      met = metric || "";
      col = explicitColor || "";
    }

    if (name && this._seriesColorCache && this._seriesColorCache.has(name)) {
      return this._seriesColorCache.get(name);
    }

    if (!tgt && name) {
      const m = name.match(/^(.*?)\s*\((avg|max|min|sum|req|fail)\)$/i);
      if (m) {
        tgt = m[1].trim();
        if (!met) met = m[2].toLowerCase();
      }
    }

    // 1. 若后端或显式指定了颜色，优先使用
    if (col && typeof col === "string" && (col.startsWith("#") || col.startsWith("rgb"))) {
      return col;
    }

    // 2. 指标语义色映射
    const mLow = (met || "").toLowerCase();
    const metricSemanticColors = {
      "avg": "#0284c7",
      "max": "#f43f5e",
      "min": "#10b981",
      "sum": "#8b5cf6",
      "req": "#6366f1",
      "fail": "#ef4444",
      "r_await": "#0284c7",
      "w_await": "#f59e0b",
      "rkB/s": "#0284c7",
      "wkB/s": "#f59e0b",
      "r/s": "#06b6d4",
      "w/s": "#ea580c",
      "%util": "#dc2626",
      "aqu-sz": "#8b5cf6",
      "%usr": "#0284c7",
      "%sys": "#f59e0b",
      "%iowait": "#dc2626",
      "%idle": "#10b981",
      "%soft": "#a855f7",
      "%irq": "#8b5cf6",
      "%steal": "#f97316",
      "usr": "#0284c7",
      "sys": "#f59e0b",
      "iowait": "#dc2626",
      "idle": "#10b981",
      "soft": "#a855f7",
      "rxkB/s": "#0284c7",
      "txkB/s": "#f59e0b",
      "rxpck/s": "#06b6d4",
      "txpck/s": "#f97316",
      "%ifutil": "#8b5cf6"
    };

    if (mLow && metricSemanticColors[mLow]) {
      return metricSemanticColors[mLow];
    }

    // 3. 兜底高对比度调色板 (融合 tgt 与 met)
    const palette = this.INDUSTRIAL_CONTRAST_PALETTE;
    let hashKey = tgt ? `${tgt}::${met || 'val'}` : (name || "default");
    let hash = 0;
    for (let i = 0; i < hashKey.length; i++) {
      hash = (hash << 5) - hash + hashKey.charCodeAt(i);
      hash |= 0;
    }
    return palette[Math.abs(hash) % palette.length];
  },

  cleanGroupEmoji(s) {
    if (!s) return "";
    return String(s).replace(/^[🔥🌟📁📦🚫\s]+/u, "").trim();
  },

  getGroupAllSeries() {
    const data = this.activeChartData;
    if (!data || !data.series) return [];
    const isDrilldown = !!this.activeChartState.coreDrilldown;
    const curGroup = this.activeChartState.currentGroup || "__all__";
    const isAllGroup = curGroup === "__all__" || curGroup === "all" || curGroup.includes("全部");

    if (isDrilldown || isAllGroup) {
      if (isDrilldown) {
        this.ensureDrilldownSeriesSynthesized();
      }
      return data.series;
    }

    if (!data._groupSeriesCache) {
      data._groupSeriesCache = new Map();
    }
    if (data._groupSeriesCache.has(curGroup)) {
      return data._groupSeriesCache.get(curGroup);
    }

    const cleanCur = this.cleanGroupEmoji(curGroup);
    const list = data.series.filter(s => {
      const sg = (s.group || s.Group || "").trim();
      if (sg === curGroup) return true;
      const cleanSg = this.cleanGroupEmoji(sg);
      if (cleanSg === cleanCur || sg === cleanCur) return true;
      const sgs = s.groups || s.Groups;
      if (Array.isArray(sgs)) {
        return sgs.some(g => {
          const trimmed = (g || "").trim();
          return trimmed === curGroup || this.cleanGroupEmoji(trimmed) === cleanCur;
        });
      }
      return false;
    });

    data._groupSeriesCache.set(curGroup, list);
    return list;
  },

  ensureDataSeriesIndex(data) {
    if (!data || !data.series) return;
    if (data._seriesIndexReady) return;

    const byName = new Map();
    const byTarget = new Map();
    const targetWithLines = new Map();

    for (let i = 0; i < data.series.length; i++) {
      const s = data.series[i];
      if (s.name) byName.set(s.name, s);
      const tgt = s.target || s.Target;
      if (tgt) {
        if (!byTarget.has(tgt)) {
          byTarget.set(tgt, s);
        }
        if (s.line_numbers && s.line_numbers.length > 0) {
          targetWithLines.set(tgt, s);
        }
      }
    }
    data._seriesByName = byName;
    data._seriesByTarget = byTarget;
    data._seriesByTargetWithLines = targetWithLines;
    data._seriesIndexReady = true;
  },

  getVisibleSeries() {
    const data = this.activeChartData;
    if (!data || !data.series) return [];

    const isDrilldown = !!this.activeChartState.coreDrilldown;
    const curGroup = this.activeChartState.currentGroup || "__all__";
    const kw = (this.activeChartState.searchKeyword || "").trim().toLowerCase();
    const selSeries = this.activeChartState.selectedSeries || "";
    const isTop5 = this.activeChartState.isTop5Focus ? 1 : 0;
    const filtSize = this.activeChartState.filteredConfirmedSeries ? this.activeChartState.filteredConfirmedSeries.size : 0;
    const allSize = this.activeChartState.allConfirmedSeries ? this.activeChartState.allConfirmedSeries.size : 0;
    const compareSize = this.activeChartState.drilldownCompareCores ? this.activeChartState.drilldownCompareCores.size : 0;
    const allMetricsMode = this.activeChartState.drilldownAllMetricsMode ? 1 : 0;
    const metricDim = this.activeChartState.metricDimension || "util";

    const cacheKey = `${curGroup}|${kw}|${selSeries}|${isTop5}|${isDrilldown ? 1 : 0}|${filtSize}|${allSize}|${compareSize}|${allMetricsMode}|${metricDim}`;
    if (this._cachedVisibleSeries && this._cachedVisibleSeriesKey === cacheKey && this._lastVisibleData === data) {
      return this._cachedVisibleSeries;
    }

    let list = this.getGroupAllSeries().slice();
    const isAllGroup = curGroup === "__all__" || curGroup === "all" || curGroup.includes("全部");
    const isFilteredGroup = curGroup.includes("过滤");

    // 专属过滤点位隔离分组控制：默认不展示图表，必须由用户下拉勾选确认后才展示
    if (isFilteredGroup) {
      const confirmed = this.activeChartState.filteredConfirmedSeries;
      if (!confirmed || confirmed.size === 0) {
        this._cachedVisibleSeries = [];
        this._cachedVisibleSeriesKey = cacheKey;
        this._lastVisibleData = data;
        return [];
      }
      list = list.filter(s => confirmed.has(s.name));
    }

    // PUMP 全部点位分组控制：默认不展示折线图，必须由用户下拉勾选确认后才展示
    const isPump = (data.matched_file && data.matched_file.includes("pump")) ||
                   (this.activeChartState.ruleID && this.activeChartState.ruleID.includes("pump")) ||
                   (data.groups && data.groups.some(g => g.is_user_defined));

    const isDiskMode = (this.activeChartState.ruleID === "chart_script_iostat_default" || (this.activeChartState.filePath && this.activeChartState.filePath.includes("iostat")));
    const isCpuDrilldown = isDrilldown && !isDiskMode && !isPump;

    // CPU 单核下钻模式：默认同维跨核对比 (仅展示当前热力图维度指标与已勾选核心，释放 Y 轴量程)
    if (isCpuDrilldown) {
      const drillCore = this.activeChartState.coreDrilldown;
      if (this.activeChartState.drilldownAllMetricsMode) {
        // 单核全量指标归因模式：展示 drillCore 全部细分指标与全局基准
        list = list.filter(s => {
          const tgt = s.target || s.Target || "";
          return tgt === drillCore || tgt === "all";
        });
      } else {
        // 同维跨核对比模式：仅展示当前指标维度，且核心限定于 drilldownCompareCores (默认仅下钻核与全局基准)
        const compareCores = this.activeChartState.drilldownCompareCores || new Set([drillCore, "all"]);
        const curDim = this.activeChartState.metricDimension || "util";
        const allowedMetrics = this.getCpuDimensionMetrics(curDim);
        list = list.filter(s => {
          const tgt = s.target || s.Target || "";
          if (!compareCores.has(tgt)) {
            return false;
          }
          const m = s.metric || s.Metric || "";
          if (allowedMetrics.includes(m)) {
            return true;
          }
          // 全局基准特例兜底：%util 始终可作为参考基准线
          if (tgt === "all" && m === "%util") {
            return true;
          }
          return false;
        });
      }
    }
    if (isPump && isAllGroup && !isDrilldown) {
      const allConfirmed = this.activeChartState.allConfirmedSeries;
      if (!allConfirmed || allConfirmed.size === 0) {
        this._cachedVisibleSeries = [];
        this._cachedVisibleSeriesKey = cacheKey;
        this._lastVisibleData = data;
        return [];
      }
      list = list.filter(s => {
        const tgt = s.target || s.Target || "";
        const m = (s.metric || s.Metric || "").toLowerCase();
        return allConfirmed.has(s.name) ||
               (tgt && allConfirmed.has(tgt)) ||
               (tgt && m && allConfirmed.has(`${tgt} (${m})`));
      });
    }

    // PUMP 点位筛选与单点位深度剖析联动 (彻底移除全局单一透视限制)
    if (isPump) {
      const selSeriesName = this.activeChartState.selectedSeries;
      if (selSeriesName && selSeriesName !== "__all__") {
        // 单点位深度剖析模式：展示该点位当前组允许的细分指标系列
        const rawTarget = selSeriesName.replace(/\s*\([^)]*\)$/, "").trim();
        const pointMatches = list.filter(s => {
          const t = s.target || s.Target || "";
          return t === rawTarget || s.name === selSeriesName || s.name.startsWith(rawTarget + " (");
        });
        if (pointMatches.length > 0) {
          list = pointMatches;
        }
      }
    }

    // 2. 按搜索词模糊过滤 (匹配设备名称 target、全名 name 或 metric，支持多词逗号/空格与范围语法)
    if (kw) {
      const tokens = this.parseChartSearchTokens(kw);
      if (tokens) {
        const isCpu = !isPump && !curGroup.includes("磁盘") && !(this.activeChartState.filePath && this.activeChartState.filePath.includes("iostat"));
        list = list.filter(s => {
          const target = s.target || s.Target || "";
          const name = s.name || "";
          const metric = s.metric || s.Metric || "";
          return this.matchesChartSearchTokens([target, name, metric], tokens, isCpu);
        });
      }
    }

    // 3. Top 5 峰值聚焦模式 (仅在用户主动点击“🔥 聚焦 Top 5”按钮时开启，默认展示当前组全部指标)
    if (this.activeChartState.isTop5Focus && list.length > 5) {
      const scored = list.map(s => {
        const arr = s.Data || s.data || [];
        let maxVal = -Infinity;
        for (let i = 0; i < arr.length; i++) {
          if (arr[i] > maxVal) maxVal = arr[i];
        }
        return { series: s, maxVal: maxVal === -Infinity ? 0 : maxVal };
      });
      scored.sort((a, b) => b.maxVal - a.maxVal);
      list = scored.slice(0, 5).map(item => item.series);
    }

    this._cachedVisibleSeries = list;
    this._cachedVisibleSeriesKey = cacheKey;
    this._lastVisibleData = data;
    return list;
  },

  renderChartGroupTabs(groups, series) {
    const container = document.getElementById("chart-group-tabs");
    const bar = document.getElementById("chart-group-tabs-bar");
    if (!container) return;
    container.innerHTML = "";

    const isDiskMode = (this.activeChartState.ruleID === "chart_script_iostat_default" || (this.activeChartState.filePath && this.activeChartState.filePath.includes("iostat")));
    const isPump = (this.activeChartData?.matched_file && this.activeChartData.matched_file.includes("pump")) ||
                    (this.activeChartData?.script_rule_id && this.activeChartData.script_rule_id.includes("pump")) ||
                    (groups && groups.some(g => g.is_user_defined));
    const isCpuDrilldown = !!this.activeChartState.coreDrilldown && !isDiskMode && !isPump;

    // CPU 下钻专属维度切换药丸栏
    if (isCpuDrilldown) {
      if (bar) bar.style.display = "flex";
      const tabs = [
        { id: "util", name: "🔥 CPU综合利用率", dim: "util" },
        { id: "kernel", name: "⚙️ 内核态与中断", dim: "kernel" },
        { id: "io", name: "💽 I/O等待与窃取", dim: "io" },
        { id: "user", name: "💻 用户态与应用", dim: "user" },
        { id: "all_metrics", name: "🔬 单核全量指标", dim: "all_metrics" }
      ];
      tabs.forEach(tab => {
        const btn = document.createElement("button");
        btn.type = "button";
        let isAct = false;
        if (this.activeChartState.drilldownAllMetricsMode) {
          isAct = (tab.id === "all_metrics");
        } else {
          isAct = (tab.dim === (this.activeChartState.metricDimension || "util"));
        }
        btn.className = `btn btn-xs ${isAct ? "btn-primary active" : "btn-secondary"}`;
        btn.innerText = tab.name;
        btn.onclick = () => {
          if (tab.id === "all_metrics") {
            this.activeChartState.drilldownAllMetricsMode = true;
          } else {
            this.activeChartState.drilldownAllMetricsMode = false;
            this.activeChartState.metricDimension = tab.dim;
          }
          this.ensureDrilldownSeriesSynthesized();
          this._cachedVisibleSeries = null;
          this.updateChartControls();
          this.renderChartGroupTabs(this.activeChartData?.groups, this.activeChartData?.series);
          this.renderChartSeriesSelector();
          this.renderChartLegends();
          this.drawChart();
        };
        container.appendChild(btn);
      });
      return;
    }

    // 单盘下钻模式或单分组时隐藏分组选择栏
    if (this.activeChartState.coreDrilldown || !groups || groups.length <= 1) {
      if (bar) bar.style.display = "none";
      return;
    }
    if (bar) bar.style.display = "flex";

    const pumpAdjustBtn = document.getElementById("btn-chart-pump-adjust");
    if (pumpAdjustBtn) {
      pumpAdjustBtn.style.display = isPump ? "inline-block" : "none";
    }

    const availableGroups = [];
    if (groups && groups.length > 0) {
      groups.forEach(g => {
        const gName = g.name || g.Name || g.key;
        availableGroups.push({
          id: g.id || g.ID || gName,
          name: gName,
          unit: g.unit || g.Unit || "",
          desc: g.description || g.Description || "",
          count: g.count || g.Count || 0,
          isUserDefined: g.is_user_defined ?? g.IsUserDefined ?? false
        });
      });
    }

    let curGroup = this.activeChartState.currentGroup;
    if (!curGroup && this.activeChartData?.heatmap) {
      const dim = this.activeChartData.heatmap.metric_dimension || this.activeChartState.metricDimension;
      const dimToGroup = {
        "util": "磁盘利用率",
        "iops": "IOPS（读+写）",
        "throughput": "带宽（读+写）",
        "read_latency": "读时延",
        "write_latency": "写时延",
        "queue": "队列深度"
      };
      if (dimToGroup[dim]) curGroup = dimToGroup[dim];
    } else if (!curGroup && isPump && availableGroups.length > 0) {
      // 智能默认激活首个用户自定义分组 (优先命中关键业务点位)，杜绝落入“全部点位”空白占位提示
      const firstUserGroup = availableGroups.find(g => g.isUserDefined);
      if (firstUserGroup) {
        curGroup = firstUserGroup.name;
      } else {
        curGroup = availableGroups[0].name;
      }
      this.activeChartState.currentGroup = curGroup;
    }

    // 渲染各分组药丸（严格按照后端输出的优先级：用户定义 -> 过滤 -> 全部）
    availableGroups.forEach(g => {
      const pill = document.createElement("div");
      let extraClass = "";
      if (g.isUserDefined) {
        extraClass = "pump-pill-user";
      }
      pill.className = `chart-group-pill ${extraClass} ${curGroup === g.name ? "active" : ""}`.trim();
      pill.dataset.groupName = g.name;
      const countLabel = (g.count > 0 || g.isUserDefined) ? `<span class="chart-group-pill-count" style="font-size: 10px; margin-left: 4px;">(${g.count || 0})</span>` : "";
      pill.innerHTML = `<span>${this.escape(g.name)}</span>${countLabel}`;
      pill.onclick = () => this.selectChartGroup(g.name);
      container.appendChild(pill);
    });
  },

  openPumpClusterAdjustModal() {
    const data = this.activeChartData;
    if (!data) return;

    // 提取当前图表中所有可用的基础点位 (优先从后端直出的全量点位名录 available_points 读取，避免依赖 50MB 巨型时序载荷)
    const availablePoints = (data.available_points && data.available_points.length > 0)
      ? data.available_points.slice().sort()
      : (() => {
          const seriesList = (this.activeChartState && this.activeChartState.fullPumpData && this.activeChartState.fullPumpData.series) ?
            this.activeChartState.fullPumpData.series :
            (data.series || []);
          const pointSet = new Set();
          seriesList.forEach(s => {
            const pt = s.target || s.Target || (s.name ? s.name.replace(/\s*\([^)]*\)$/, "") : "");
            if (pt) pointSet.add(pt);
          });
          return Array.from(pointSet).sort();
        })();
    this._pumpAdjustAvailablePoints = availablePoints;

    const fileName = data.matched_file || "pump.log";
    document.getElementById("pump-adjust-file-name").innerText = `(${fileName})`;
    document.getElementById("pump-adjust-service-name").innerText = data.title || "PUMP 服务";

    // 回填排除正则与聚类配置
    const ruleId = data.script_rule_id || "chart_script_pump_default";
    const rule = this.chartScripts.find(r => r.id === ruleId);
    let matchedExclude = "";
    let matchedClusters = null;
    if (rule && rule.cluster_mappings) {
      for (const m of rule.cluster_mappings) {
        if (m.file_pattern && this.chartPatternMatches(m.file_pattern, fileName)) {
          matchedExclude = m.exclude_point_pattern || "";
          matchedClusters = m.clusters || [];
          break;
        }
      }
    }
    const excludeInput = document.getElementById("pump-adjust-exclude-pattern");
    if (excludeInput) excludeInput.value = matchedExclude;

    const container = document.getElementById("pump-adjust-groups-container");
    container.innerHTML = "";

    // 优先采用规则中已配置的真实 clusters (保留真实正则与用户配置顺序及指标选项)
    if (matchedClusters && matchedClusters.length > 0) {
      matchedClusters.forEach(c => {
        this.addPumpAdjustGroupRow(c.name || "", c.pattern || "", c.metrics);
      });
    } else {
      // 提取当前图表中所有的用户分组作为兜底
      const userGroups = (data.groups || []).filter(g => g.is_user_defined || g.IsUserDefined);
      if (userGroups.length === 0) {
        this.addPumpAdjustGroupRow("关键时延", "^.*lat.*$", ["avg", "max", "min", "sum", "req", "fail"]);
      } else {
        userGroups.forEach(g => {
          const cleanName = this.cleanGroupEmoji(g.name || g.Name || "");
          this.addPumpAdjustGroupRow(cleanName, `^${cleanName}.*`, g.metrics);
        });
      }
    }

    // 提取当前图表中系统自动识别的前缀分组
    const autoPrefixContainer = document.getElementById("pump-adjust-auto-prefixes");
    autoPrefixContainer.innerHTML = "";
    const autoGroups = (data.groups || []).filter(g => !g.is_user_defined && g.id !== "all" && g.id !== "others" && g.id !== "filtered");
    if (autoGroups.length === 0) {
      autoPrefixContainer.innerHTML = `<span style="color:var(--text-dim); font-size:11px;">无自动前缀分组</span>`;
    } else {
      autoGroups.forEach(ag => {
        const pName = ag.name.replace(/^📁\s*/, "").replace(/\s*\(自动\)$/, "");
        const pill = document.createElement("button");
        pill.type = "button";
        pill.className = "btn btn-xs btn-secondary";
        pill.innerHTML = `📁 ${this.escape(pName)} (${ag.count}) ➕`;
        pill.title = "点击直接将该前缀转换为用户自定义分组";
        pill.onclick = () => {
          this.addPumpAdjustGroupRow(pName, `^${pName}_.*`, ["avg", "max", "min", "sum", "req", "fail"]);
          pill.style.display = "none";
        };
        autoPrefixContainer.appendChild(pill);
      });
    }

    this.openModal("modal-chart-pump-adjust");
  },

  addPumpAdjustGroupRow(name = "", pattern = "", metrics = null, autoFocusSearch = false) {
    const container = document.getElementById("pump-adjust-groups-container");
    if (!container) return;
    const row = document.createElement("div");
    row.className = "pump-adjust-row";
    row.style.cssText = "display: flex; flex-direction: column; gap: 6px; padding: 10px; background: rgba(255,255,255,0.03); border: 1px solid var(--border-color); border-radius: 6px; margin-bottom: 8px;";

    const availablePoints = this._pumpAdjustAvailablePoints || [];
    const selectedPointsSet = new Set();
    const escapeRegex = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

    // 若传入了初始 pattern，匹配识别已包含的点位
    if (pattern) {
      try {
        const initRe = new RegExp(pattern);
        availablePoints.forEach(pt => {
          if (initRe.test(pt)) selectedPointsSet.add(pt);
        });
      } catch (e) {}
    }

    const allMetrics = ["avg", "max", "min", "sum", "req", "fail"];
    // 新建或存量未配置时：默认全选 6 项指标 (保证平滑向前兼容)
    const activeMetrics = (Array.isArray(metrics) && metrics.length > 0) ? metrics.map(m => m.toLowerCase()) : allMetrics.slice();
    const activeSet = new Set(activeMetrics);

    const metricLabels = {
      avg: "Avg (平均)",
      max: "Max (峰值)",
      min: "Min (最小)",
      sum: "Sum (累计)",
      req: "Req (请求量)",
      fail: "Fail (失败数)"
    };

    let pillsHtml = "";
    allMetrics.forEach(m => {
      const isChecked = activeSet.has(m);
      pillsHtml += `
        <label class="btn btn-xs ${isChecked ? 'btn-primary' : 'btn-secondary'} pump-metric-check-label" style="cursor: pointer; display: inline-flex; align-items: center; gap: 4px; user-select: none; font-size: 11px; padding: 2px 7px;">
          <input type="checkbox" class="pump-adj-metric-cb" value="${m}" ${isChecked ? 'checked' : ''} style="margin: 0; cursor: pointer;">
          <span>${metricLabels[m]}</span>
        </label>
      `;
    });

    row.innerHTML = `
      <div style="display: grid; grid-template-columns: 140px 1fr 76px; gap: 6px; align-items: center;">
        <input type="text" class="form-control form-control-sm pump-adj-name" placeholder="分组名 (如 核心时延)" value="${this.escape(name)}">
        <div style="display: flex; gap: 4px; align-items: center; min-width: 0;">
          <input type="text" class="form-control form-control-sm pump-adj-pattern" placeholder="包含点位正则 (可下拉勾选点位或直接填写正则)" value="${this.escape(pattern)}" style="flex: 1; min-width: 0;">
          <button type="button" class="btn btn-xs btn-outline-info pump-adj-point-picker-btn" style="white-space: nowrap; display: inline-flex; align-items: center; gap: 4px; padding: 4px 8px;" title="展开点位下拉选择面板">
            <span>🎯 点位选择</span>
            <span class="pump-adj-selected-badge" style="background: rgba(56, 189, 248, 0.25); color: #38bdf8; font-size: 10px; padding: 1px 5px; border-radius: 8px; font-weight: 600;">${selectedPointsSet.size}</span>
            <span class="pump-adj-picker-arrow">▾</span>
          </button>
        </div>
        <div style="display: flex; gap: 2px; align-items: center;">
          <button type="button" class="btn btn-xs btn-secondary" onclick="app.movePumpAdjustRow(this, -1)" title="上移">⬆️</button>
          <button type="button" class="btn btn-xs btn-secondary" onclick="app.movePumpAdjustRow(this, 1)" title="下移">⬇️</button>
          <button type="button" class="btn btn-xs btn-danger" onclick="app.removePumpAdjustRow(this)" title="删除分组">×</button>
        </div>
      </div>

      <!-- 已选点位药丸标签区 -->
      <div class="pump-adj-pills-wrap" style="display: none; flex-wrap: wrap; gap: 4px; align-items: center; max-height: 80px; overflow-y: auto; padding: 4px 6px; background: rgba(0,0,0,0.15); border-radius: 4px;">
      </div>

      <!-- 下拉搜索多选面板 (连续勾选点位) -->
      <div class="pump-point-dropdown-panel" style="display: none; background: rgba(15, 23, 42, 0.95); border: 1px solid rgba(56, 189, 248, 0.35); border-radius: 6px; padding: 8px; margin-top: 2px; box-shadow: 0 4px 12px rgba(0,0,0,0.3);">
        <div style="display: flex; gap: 6px; align-items: center; margin-bottom: 6px;">
          <div style="position: relative; flex: 1;">
            <input type="text" class="form-control form-control-sm pump-point-search-input" placeholder="🔍 快速过滤点位名称 (支持连续勾选)..." style="width: 100%; padding-right: 22px;">
            <span class="pump-point-search-clear" style="position: absolute; right: 6px; top: 50%; transform: translateY(-50%); cursor: pointer; color: var(--text-dim); display: none; font-size: 13px;" title="清空搜索">&times;</span>
          </div>
          <button type="button" class="btn btn-xs btn-outline-primary pump-point-select-all-btn" style="white-space: nowrap; font-size: 11px;">全选匹配</button>
          <button type="button" class="btn btn-xs btn-outline-secondary pump-point-clear-btn" style="white-space: nowrap; font-size: 11px;">清空</button>
          <button type="button" class="btn btn-xs btn-secondary pump-point-close-btn" style="white-space: nowrap; font-size: 11px;">收起 ▴</button>
        </div>
        <div style="display: flex; justify-content: space-between; align-items: center; font-size: 10px; color: var(--text-dim); margin-bottom: 6px; padding: 0 2px;">
          <span class="pump-point-search-stats">显示 0 / 0 个点位，已勾选 0 个</span>
          <span style="color: #38bdf8;">💡 点击点位复选框或标签即可连续多选</span>
        </div>
        <div class="pump-point-list" style="max-height: 180px; overflow-y: auto; display: grid; grid-template-columns: repeat(auto-fill, minmax(220px, 1fr)); gap: 4px; padding: 2px;">
        </div>
      </div>

      <!-- 纳入指标与快捷模版配置 -->
      <div style="display: flex; flex-wrap: wrap; justify-content: space-between; align-items: center; gap: 8px; border-top: 1px dashed rgba(255,255,255,0.08); padding-top: 6px;">
        <div style="display: flex; align-items: center; gap: 6px; flex-wrap: wrap;">
          <span style="font-size: 11px; color: var(--text-dim); font-weight: 500;">纳入指标:</span>
          <div class="pump-adj-metric-pills" style="display: flex; gap: 4px; flex-wrap: wrap;">
            ${pillsHtml}
          </div>
        </div>
        <div style="display: flex; align-items: center; gap: 4px; font-size: 10px;">
          <span style="color: var(--text-dim);">快捷模版:</span>
          <button type="button" class="btn btn-xs btn-outline-secondary pump-preset-btn" data-preset="latency" style="padding: 1px 5px; font-size: 10px;" title="仅保留 Avg 与 Max 耗时指标">⚡时延</button>
          <button type="button" class="btn btn-xs btn-outline-secondary pump-preset-btn" data-preset="fault" style="padding: 1px 5px; font-size: 10px;" title="排查错误频次与峰值抖动">🚨故障</button>
          <button type="button" class="btn btn-xs btn-outline-secondary pump-preset-btn" data-preset="traffic" style="padding: 1px 5px; font-size: 10px;" title="关注请求调用量与消耗总量">📊吞吐</button>
          <button type="button" class="btn btn-xs btn-outline-secondary pump-preset-btn" data-preset="all" style="padding: 1px 5px; font-size: 10px;" title="勾选全部 6 项指标">🌐全选</button>
        </div>
      </div>
      <div class="pump-adj-error-hint" style="display: none; color: #ef4444; font-size: 11px; font-weight: 500; margin-top: 2px;">⚠️ 该分组必须至少勾选 1 个指标！</div>
    `;

    // 元素引用
    const pillsWrap = row.querySelector(".pump-adj-pills-wrap");
    const patternInput = row.querySelector(".pump-adj-pattern");
    const badge = row.querySelector(".pump-adj-selected-badge");
    const statsSpan = row.querySelector(".pump-point-search-stats");
    const dropdownPanel = row.querySelector(".pump-point-dropdown-panel");
    const searchInput = row.querySelector(".pump-point-search-input");
    const searchClear = row.querySelector(".pump-point-search-clear");
    const pointListContainer = row.querySelector(".pump-point-list");
    const pickerBtn = row.querySelector(".pump-adj-point-picker-btn");
    const pickerArrow = row.querySelector(".pump-adj-picker-arrow");

    // 渲染已选点位药丸标签 (针对 600+ 点位做上限折叠保护)
    const renderPills = () => {
      pillsWrap.innerHTML = "";
      if (selectedPointsSet.size === 0) {
        pillsWrap.style.display = "none";
        badge.innerText = "0";
        return;
      }
      pillsWrap.style.display = "flex";
      badge.innerText = selectedPointsSet.size;

      const maxPills = 40;
      let count = 0;
      for (const pt of selectedPointsSet) {
        if (count >= maxPills) {
          const morePill = document.createElement("span");
          morePill.style.cssText = "font-size: 11px; color: var(--text-dim); padding: 1px 6px;";
          morePill.innerText = `+${selectedPointsSet.size - maxPills} 个更多已选点位...`;
          pillsWrap.appendChild(morePill);
          break;
        }
        count++;
        const pill = document.createElement("span");
        pill.className = "pump-point-pill";
        pill.style.cssText = "display: inline-flex; align-items: center; gap: 3px; font-size: 11px; font-family: monospace; background: rgba(56, 189, 248, 0.15); border: 1px solid rgba(56, 189, 248, 0.35); color: #38bdf8; border-radius: 4px; padding: 1px 6px;";
        pill.innerHTML = `
          <span style="max-width: 180px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;" title="${this.escape(pt)}">${this.escape(pt)}</span>
          <span class="pump-pill-del" style="cursor: pointer; font-weight: bold; margin-left: 2px; color: #94a3b8;" title="移除">&times;</span>
        `;
        pill.querySelector(".pump-pill-del").onclick = (e) => {
          e.stopPropagation();
          selectedPointsSet.delete(pt);
          syncFromSelectedPoints();
        };
        pillsWrap.appendChild(pill);
      }
    };

    // 从 selectedPointsSet 同步至 Regex 与 UI
    const syncFromSelectedPoints = () => {
      if (selectedPointsSet.size === 0) {
        patternInput.value = "";
      } else if (availablePoints.length > 0 && selectedPointsSet.size === availablePoints.length) {
        patternInput.value = ".*";
      } else {
        const pts = Array.from(selectedPointsSet);
        if (pts.length === 1) {
          patternInput.value = `^${escapeRegex(pts[0])}$`;
        } else {
          patternInput.value = `^(${pts.map(escapeRegex).join("|")})$`;
        }
      }
      renderPills();
      updatePointListItems();
    };

    // 过滤与分批渐进式渲染点位列表 (支持 600+ 点位流畅浏览与滚动懒加载)
    let currentFilteredPoints = availablePoints;
    let pointDisplayLimit = 120;
    const renderPointList = () => {
      const kw = searchInput.value.trim().toLowerCase();
      searchClear.style.display = kw ? "block" : "none";
      if (!kw) {
        currentFilteredPoints = availablePoints;
      } else {
        currentFilteredPoints = availablePoints.filter(p => p.toLowerCase().includes(kw));
      }

      const displayedCount = Math.min(currentFilteredPoints.length, pointDisplayLimit);
      statsSpan.innerText = `显示 ${displayedCount} / ${currentFilteredPoints.length} 个点位 (总库 ${availablePoints.length})，已选 ${selectedPointsSet.size} 个`;

      pointListContainer.innerHTML = "";
      if (currentFilteredPoints.length === 0) {
        pointListContainer.innerHTML = `<div style="grid-column: 1 / -1; text-align: center; color: var(--text-dim); padding: 10px; font-size: 11px;">无匹配点位</div>`;
        return;
      }

      const toRender = currentFilteredPoints.slice(0, pointDisplayLimit);
      toRender.forEach(pt => {
        const isChecked = selectedPointsSet.has(pt);
        const item = document.createElement("label");
        item.className = `pump-point-item ${isChecked ? 'selected' : ''}`;
        item.dataset.point = pt;
        item.innerHTML = `
          <input type="checkbox" class="pump-point-item-cb" ${isChecked ? 'checked' : ''} style="margin: 0; pointer-events: none;">
          <span style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 11px;" title="${this.escape(pt)}">${this.escape(pt)}</span>
        `;

        // 支持在当前分组下连续勾选多个点位，不关闭下拉面板
        item.onclick = (e) => {
          e.preventDefault();
          if (selectedPointsSet.has(pt)) {
            selectedPointsSet.delete(pt);
            item.classList.remove("selected");
            item.querySelector(".pump-point-item-cb").checked = false;
          } else {
            selectedPointsSet.add(pt);
            item.classList.add("selected");
            item.querySelector(".pump-point-item-cb").checked = true;
          }
          syncFromSelectedPoints();
        };

        pointListContainer.appendChild(item);
      });

      if (currentFilteredPoints.length > pointDisplayLimit) {
        const loadMoreBtn = document.createElement("div");
        loadMoreBtn.className = "pump-point-load-more";
        loadMoreBtn.style.gridColumn = "1 / -1";
        loadMoreBtn.style.textAlign = "center";
        loadMoreBtn.style.padding = "6px";
        loadMoreBtn.style.cursor = "pointer";
        loadMoreBtn.style.color = "#38bdf8";
        loadMoreBtn.style.fontSize = "11px";
        loadMoreBtn.style.background = "rgba(56, 189, 248, 0.08)";
        loadMoreBtn.style.border = "1px dashed rgba(56, 189, 248, 0.3)";
        loadMoreBtn.style.borderRadius = "4px";
        loadMoreBtn.style.margin = "4px 0";
        loadMoreBtn.innerText = `⬇️ 点击展开更多点位 (已显 ${displayedCount} / 共 ${currentFilteredPoints.length})`;
        loadMoreBtn.onclick = (e) => {
          e.preventDefault();
          e.stopPropagation();
          pointDisplayLimit += 150;
          const prevScroll = pointListContainer.scrollTop;
          renderPointList();
          pointListContainer.scrollTop = prevScroll;
        };
        pointListContainer.appendChild(loadMoreBtn);
      }
    };

    // 滚动到底部自动流式加载更多
    pointListContainer.onscroll = () => {
      if (pointListContainer.scrollTop + pointListContainer.clientHeight >= pointListContainer.scrollHeight - 25) {
        if (pointDisplayLimit < currentFilteredPoints.length) {
          pointDisplayLimit += 150;
          const prevScroll = pointListContainer.scrollTop;
          renderPointList();
          pointListContainer.scrollTop = prevScroll;
        }
      }
    };

    // 局部更新列表复选状态 (无需全量重刷 DOM)
    const updatePointListItems = () => {
      pointListContainer.querySelectorAll(".pump-point-item").forEach(item => {
        const pt = item.dataset.point;
        const isChecked = selectedPointsSet.has(pt);
        item.classList.toggle("selected", isChecked);
        const cb = item.querySelector(".pump-point-item-cb");
        if (cb) cb.checked = isChecked;
      });
      const displayedCount = Math.min(currentFilteredPoints.length, pointDisplayLimit);
      statsSpan.innerText = `显示 ${displayedCount} / ${currentFilteredPoints.length} 个点位 (总库 ${availablePoints.length})，已选 ${selectedPointsSet.size} 个`;
    };

    // 控制下拉面板展示/隐藏
    const toggleDropdown = (show) => {
      const isCurrentlyOpen = dropdownPanel.style.display !== "none";
      const shouldOpen = show !== undefined ? show : !isCurrentlyOpen;
      dropdownPanel.style.display = shouldOpen ? "block" : "none";
      pickerArrow.innerText = shouldOpen ? "▴" : "▾";
      if (shouldOpen) {
        pointDisplayLimit = 120;
        renderPointList();
        setTimeout(() => searchInput.focus(), 60);
      }
    };

    pickerBtn.onclick = (e) => {
      e.preventDefault();
      toggleDropdown();
    };

    row.querySelector(".pump-point-close-btn").onclick = (e) => {
      e.preventDefault();
      toggleDropdown(false);
    };

    // 批量全选与清空
    row.querySelector(".pump-point-select-all-btn").onclick = (e) => {
      e.preventDefault();
      currentFilteredPoints.forEach(pt => selectedPointsSet.add(pt));
      syncFromSelectedPoints();
    };

    row.querySelector(".pump-point-clear-btn").onclick = (e) => {
      e.preventDefault();
      selectedPointsSet.clear();
      syncFromSelectedPoints();
    };

    // 搜索输入过滤
    searchInput.addEventListener("input", () => {
      pointDisplayLimit = 120;
      renderPointList();
    });

    searchClear.onclick = () => {
      searchInput.value = "";
      pointDisplayLimit = 120;
      renderPointList();
      searchInput.focus();
    };

    // 正则输入框反向联动点位选择
    patternInput.addEventListener("input", () => {
      const pat = patternInput.value.trim();
      if (!pat) {
        selectedPointsSet.clear();
        renderPills();
        updatePointListItems();
        return;
      }
      try {
        const reg = new RegExp(pat);
        selectedPointsSet.clear();
        availablePoints.forEach(pt => {
          if (reg.test(pt)) selectedPointsSet.add(pt);
        });
        renderPills();
        updatePointListItems();
      } catch (e) {
        // 用户输入中途正则可能不合法，静默忽略
      }
    });

    // 绑定指标 Checkbox 点击事件
    row.querySelectorAll(".pump-adj-metric-cb").forEach(cb => {
      cb.addEventListener("change", () => {
        const lbl = cb.closest(".pump-metric-check-label");
        if (lbl) {
          lbl.classList.toggle("btn-primary", cb.checked);
          lbl.classList.toggle("btn-secondary", !cb.checked);
        }
        const checkedCount = row.querySelectorAll(".pump-adj-metric-cb:checked").length;
        const errHint = row.querySelector(".pump-adj-error-hint");
        if (errHint) errHint.style.display = checkedCount === 0 ? "block" : "none";
        row.style.borderColor = checkedCount === 0 ? "#ef4444" : "var(--border-color)";
      });
    });

    // 绑定快捷模版切换
    row.querySelectorAll(".pump-preset-btn").forEach(pBtn => {
      pBtn.onclick = (e) => {
        e.preventDefault();
        const preset = pBtn.dataset.preset;
        let targets = [];
        if (preset === "latency") targets = ["avg", "max"];
        else if (preset === "fault") targets = ["req", "fail", "max"];
        else if (preset === "traffic") targets = ["req", "sum"];
        else targets = allMetrics.slice();

        row.querySelectorAll(".pump-adj-metric-cb").forEach(cb => {
          cb.checked = targets.includes(cb.value);
          const lbl = cb.closest(".pump-metric-check-label");
          if (lbl) {
            lbl.classList.toggle("btn-primary", cb.checked);
            lbl.classList.toggle("btn-secondary", !cb.checked);
          }
        });
        const errHint = row.querySelector(".pump-adj-error-hint");
        if (errHint) errHint.style.display = "none";
        row.style.borderColor = "var(--border-color)";
      };
    });

    // 初始渲染已选点位药丸
    renderPills();

    container.appendChild(row);

    // 若指定了 autoFocusSearch，默认展开点位选择下拉并聚焦搜索框
    if (autoFocusSearch) {
      toggleDropdown(true);
      setTimeout(() => {
        row.scrollIntoView({ behavior: "smooth", block: "nearest" });
      }, 50);
    }
  },

  removePumpAdjustRow(btn) {
    const row = btn?.closest ? btn.closest(".pump-adjust-row") : btn?.parentElement;
    if (row) row.remove();
  },

  movePumpAdjustRow(btn, direction) {
    const row = btn.closest(".pump-adjust-row");
    if (!row) return;
    if (direction === -1 && row.previousElementSibling) {
      row.parentNode.insertBefore(row, row.previousElementSibling);
    } else if (direction === 1 && row.nextElementSibling) {
      row.parentNode.insertBefore(row.nextElementSibling, row);
    }
  },

  applyPumpAdjustLocally() {
    const container = document.getElementById("pump-adjust-groups-container");
    if (!container || !this.activeChartData) return;

    let hasValidationError = false;
    const newGroups = [];
    container.querySelectorAll(".pump-adjust-row").forEach(r => {
      const name = r.querySelector(".pump-adj-name")?.value.trim();
      const pattern = r.querySelector(".pump-adj-pattern")?.value.trim();
      const checkedBoxes = Array.from(r.querySelectorAll(".pump-adj-metric-cb:checked"));
      const metrics = checkedBoxes.map(cb => cb.value.toLowerCase());

      if (name && pattern) {
        if (metrics.length === 0) {
          r.style.borderColor = "#ef4444";
          const errHint = r.querySelector(".pump-adj-error-hint");
          if (errHint) errHint.style.display = "block";
          hasValidationError = true;
          alert(`分组「${name}」必须至少选择一个要纳入的指标！`);
          return;
        }
        try {
          newGroups.push({ name, regex: new RegExp(pattern), metrics });
        } catch (e) {}
      }
    });

    if (hasValidationError) return;

    const excludePattern = document.getElementById("pump-adjust-exclude-pattern")?.value.trim() || "";
    let excludeRe = null;
    if (excludePattern) {
      try { excludeRe = new RegExp(excludePattern); } catch (e) {}
    }

    if (newGroups.length === 0 && !excludeRe) {
      alert("请至少配置一个有效的分组名称和正则或过滤正则！");
      return;
    }

    // 本地对系列重新打标 Group 并更新统计计数
    const groupCountMap = {};
    (this.activeChartData.series || []).forEach(s => {
      if (excludeRe && (excludeRe.test(s.name) || excludeRe.test(s.target))) {
        s.group = "过滤点位 (Filtered)";
        s.groups = ["过滤点位 (Filtered)"];
        groupCountMap["过滤点位 (Filtered)"] = (groupCountMap["过滤点位 (Filtered)"] || 0) + 1;
        return;
      }
      const matchedGroups = [];
      const sMetric = (s.metric || s.Metric || "").toLowerCase();
      for (const ng of newGroups) {
        if ((ng.regex.test(s.name) || ng.regex.test(s.target)) && ng.metrics.includes(sMetric)) {
          const gName = `🌟 ${ng.name}`;
          matchedGroups.push(gName);
          groupCountMap[gName] = (groupCountMap[gName] || 0) + 1;
        }
      }
      if (matchedGroups.length > 0) {
        s.group = matchedGroups[0];
        s.groups = matchedGroups;
      } else {
        const idx = s.name.indexOf("_");
        if (idx > 0) {
          s.group = s.name.substring(0, idx) + " (自动)";
        } else {
          s.group = "其他指标 (Others)";
        }
        s.groups = [s.group];
        groupCountMap[s.group] = (groupCountMap[s.group] || 0) + 1;
      }
    });

    // 严格按调整后的 newGroups 顺序重新构造 groups 数组
    const updatedGroups = [];
    newGroups.forEach(ng => {
      const gName = `🌟 ${ng.name}`;
      updatedGroups.push({
        id: `ug_${ng.name}`,
        name: gName,
        unit: "val",
        count: groupCountMap[gName] || 0,
        description: "用户即时微调配置分组",
        is_user_defined: true,
        metrics: ng.metrics,
        view_mode: "line"
      });
    });
    if (groupCountMap["过滤点位 (Filtered)"]) {
      updatedGroups.push({
        id: "filtered",
        name: "🚫 过滤点位 (Filtered)",
        unit: "val",
        count: groupCountMap["过滤点位 (Filtered)"],
        description: "过滤点位",
        is_user_defined: false,
        view_mode: "line"
      });
    }
    const effAllCount = (this.activeChartData.series || []).filter(s => s.group !== "过滤点位 (Filtered)").length;
    updatedGroups.push({
      id: "all",
      name: "🔥 全部点位 (All)",
      unit: "val",
      count: effAllCount,
      description: "全部点位",
      is_user_defined: false,
      view_mode: "line"
    });
    this.activeChartData.groups = updatedGroups;

    // 清理前端缓存并默认定位首个分组
    this.activeChartData._groupSeriesCache = new Map();
    if (this.activeChartState.groupCache) {
      this.activeChartState.groupCache.clear();
    }
    if (updatedGroups.length > 0) {
      this.activeChartState.currentGroup = updatedGroups[0].name;
    }

    this.closeModal("modal-chart-pump-adjust");
    this.renderChartGroupTabs(this.activeChartData.groups, this.activeChartData.series);
    this.renderChartSeriesSelector();
    this.renderChartLegends();
    this.drawChart();
  },

  async savePumpAdjustGlobally() {
    const container = document.getElementById("pump-adjust-groups-container");
    if (!container || !this.activeChartData) return;

    let hasValidationError = false;
    const clusters = [];
    container.querySelectorAll(".pump-adjust-row").forEach(r => {
      const name = r.querySelector(".pump-adj-name")?.value.trim();
      const pattern = r.querySelector(".pump-adj-pattern")?.value.trim();
      const checkedBoxes = Array.from(r.querySelectorAll(".pump-adj-metric-cb:checked"));
      const metrics = checkedBoxes.map(cb => cb.value.toLowerCase());

      if (name && pattern) {
        if (metrics.length === 0) {
          r.style.borderColor = "#ef4444";
          const errHint = r.querySelector(".pump-adj-error-hint");
          if (errHint) errHint.style.display = "block";
          hasValidationError = true;
          alert(`分组「${name}」必须至少选择一个要纳入的指标！`);
          return;
        }
        clusters.push({ name, pattern, description: "", metrics });
      }
    });

    if (hasValidationError) return;

    const excludePattern = document.getElementById("pump-adjust-exclude-pattern")?.value.trim() || "";

    const ruleId = this.activeChartData.script_rule_id || "chart_script_pump_default";
    const rule = this.chartScripts.find(r => r.id === ruleId);
    if (!rule) {
      alert("未找到当前生效的脚本规则记录，无法保存！");
      return;
    }

    const fileName = this.activeChartData.matched_file || "pump.log";
    let mappings = rule.cluster_mappings || [];
    let found = false;
    for (const m of mappings) {
      if (m.file_pattern && this.chartPatternMatches(m.file_pattern, fileName)) {
        m.clusters = clusters;
        m.exclude_point_pattern = excludePattern;
        found = true;
        break;
      }
    }
    if (!found) {
      mappings.push({
        file_pattern: `(?i).*${fileName.replace(/\./g, "\\.")}.*`,
        service_name: this.activeChartData.title || "服务进程",
        exclude_point_pattern: excludePattern,
        clusters: clusters
      });
    }

    try {
      const payload = { ...rule, cluster_mappings: mappings };
      const res = await this.api(`/api/chart-scripts/${rule.id}`, "PUT", payload);
      if (!res.ok) throw new Error(await res.text());

      alert("已成功保存并同步至全局服务聚类规则！");
      this.closeModal("modal-chart-pump-adjust");
      this.loadChartScripts();
      // 重新触发图表请求
      if (this.activeChartState && this.activeChartState.filePath) {
        const archId = this.activeChartState.archiveID || (this.currentViewingFile && this.currentViewingFile.archiveID) || "";
        const fPath = this.activeChartState.filePath;
        const rId = this.activeChartState.ruleID || rule.id;
        await this.openChartView(archId, fPath, rId);
      }
    } catch (e) {
      alert("保存全局规则失败: " + e.message);
    }
  },

  async selectChartGroup(groupName) {
    const isSameGroup = (this.activeChartState.currentGroup === groupName);
    this.activeChartState.currentGroup = groupName;
    if (!isSameGroup) {
      this.activeChartState.selectedSeries = "__all__";
      if (this.activeChartState.hiddenSeries) {
        this.activeChartState.hiddenSeries.clear();
      }
      if (this._seriesColorCache) {
        this._seriesColorCache.clear();
      }
    }
    this.activeChartState.currentAnomalyIdx = 0;
    this._cachedAnomaliesKey = null;
    this._cachedAnomalies = null;
    this.unpinChartTooltip();

    const container = document.getElementById("chart-group-tabs");
    if (container) {
      container.querySelectorAll(".chart-group-pill").forEach(p => {
        const targetName = p.dataset.groupName || p.innerText.trim();
        p.classList.toggle("active", targetName === groupName);
      });
    }

    // PUMP 性能打点分析完全锁定为折线图模式
    const isPump = (this.activeChartData?.matched_file && this.activeChartData.matched_file.includes("pump")) ||
                   (this.activeChartData?.script_rule_id && this.activeChartData.script_rule_id.includes("pump")) ||
                   (this.activeChartState.ruleID && this.activeChartState.ruleID.includes("pump")) ||
                   (this.activeChartData?.groups && this.activeChartData.groups.some(g => g.is_user_defined || g.IsUserDefined));
    if (isPump) {
      const isFilteredGroup = groupName.includes("过滤");
      const isAllGroup = groupName === "__all__" || groupName === "all" || groupName.includes("全部");
      const isMultiSelectGroup = isFilteredGroup || isAllGroup;

      if (isMultiSelectGroup) {
        const confirmed = isFilteredGroup
          ? this.activeChartState.filteredConfirmedSeries
          : this.activeChartState.allConfirmedSeries;
        if (!confirmed || confirmed.size === 0) {
          // ⚡ 0ms 纯前端瞬切：多选分组初始不展示任何折线，直接呈现引导文案，绝不向后端盲目发起远程请求！
          this.activeChartState.viewMode = "line";
          this.updateChartControls();
          this.renderChartSeriesSelector();
          this.renderChartLegends();
          this.renderChartAnomalies();
          this.drawChart();
          return;
        }
      }

      const gKey = `${groupName}_${this.activeChartState.startTime}_${this.activeChartState.endTime}`;
      let matchedData = null;
      if (this.activeChartState.groupCache && this.activeChartState.groupCache.has(gKey)) {
        matchedData = this.activeChartState.groupCache.get(gKey);
      } else if (this.activeChartState.fullPumpData) {
        matchedData = this.activeChartState.fullPumpData;
      }
      if (matchedData) {
        this.activeChartData = matchedData;
        this.activeChartData._groupSeriesCache = new Map();
      } else {
        const cleanTarget = this.cleanGroupEmoji(groupName);
        const hasSeries = (this.activeChartData?.series || []).some(s => {
          const sg = (s.group || s.Group || "").trim();
          if (sg === groupName || this.cleanGroupEmoji(sg) === cleanTarget) return true;
          const sgs = s.groups || s.Groups;
          if (Array.isArray(sgs)) {
            return sgs.some(g => {
              const trimmed = (g || "").trim();
              return trimmed === groupName || this.cleanGroupEmoji(trimmed) === cleanTarget;
            });
          }
          return false;
        });
        if (!hasSeries) {
          // 当前尚未持有该组数据且后台全量预热未就绪，发起该组独立请求
          await this.fetchAndRenderChart();
          return;
        }
      }

      this.activeChartState.viewMode = "line";
      this.updateChartControls();
      this.renderChartSeriesSelector();
      this.renderChartLegends();
      this.renderChartAnomalies();
      this.drawChart();
      return;
    }

    if (this.activeChartState.viewMode === "heatmap" || (this.activeChartData?.heatmap && !this.activeChartState.coreDrilldown)) {
      const dimMap = {
        "CPU综合利用率": "util",
        "磁盘利用率": "util",
        "用户态与应用负载": "user",
        "内核系统态与中断": "kernel",
        "I/O等待与虚拟化窃取": "io",
        "IOPS（读+写）": "iops",
        "带宽（读+写）": "throughput",
        "读时延": "read_latency",
        "写时延": "write_latency",
        "读IOPS": "iops",
        "写IOPS": "iops",
        "队列深度": "queue",
      };
      const targetDim = dimMap[groupName] || "util";
      this.activeChartState.metricDimension = targetDim;

      // ⚡ 核心提速：若当前内存已预置多维度矩阵字典 (hm.dimensions[targetDim])，纯本地 0ms 秒切重绘！
      const hm = this.activeChartData?.heatmap;
      if (hm && hm.dimensions && hm.dimensions[targetDim]) {
        const dimPayload = hm.dimensions[targetDim];
        hm.matrix = dimPayload.matrix;
        hm.quantiles = dimPayload.quantiles;
        hm.metric = dimPayload.metric;
        hm.metric_dimension = targetDim;
        this.updateMetricDimButtons(targetDim);
        this.drawChart();
        return;
      }

      await this.fetchAndRenderChart();
      return;
    }

    // 命中前端 Session 级 Map 缓存：实现 0ms 瞬间换数据重绘！
    const cacheKey = `${groupName}_${this.activeChartState.startTime}_${this.activeChartState.endTime}`;
    if (this.activeChartState.groupCache && this.activeChartState.groupCache.has(cacheKey)) {
      this.activeChartData = this.activeChartState.groupCache.get(cacheKey);
      this.renderChartSeriesSelector();
      this.renderChartLegends();
      this.renderChartAnomalies();
      this.drawChart();
      return;
    }

    // 未命中缓存，触发惰性下推拉取
    await this.fetchAndRenderChart();
  },

  onChartSearchInput(e) {
    this.activeChartState.searchKeyword = (e.target.value || "").trim().toLowerCase();
    this.activeChartState.selectedSeries = "__all__";
    this.activeChartState.currentAnomalyIdx = 0;
    this.unpinChartTooltip();

    this.renderChartSeriesSelector();
    this.renderChartLegends();
    this.renderChartAnomalies();
    this.drawChart();
  },

  applyChartDeviceFilter() {
    const inp = document.getElementById("chart-device-filter-input");
    if (!inp) return;
    const val = (inp.value || "").trim();
    this.activeChartState.deviceExcludePattern = val;
    // 清除局部缓存并重新拉取与渲染
    if (this.activeChartState.groupCache) {
      this.activeChartState.groupCache.clear();
    }
    this.fetchAndRenderChart();
  },

  toggleChartTop5Focus() {
    this.activeChartState.isTop5Focus = !this.activeChartState.isTop5Focus;
    const btn = document.getElementById("btn-chart-top5");
    if (btn) {
      btn.classList.toggle("active", this.activeChartState.isTop5Focus);
      btn.innerText = this.activeChartState.isTop5Focus ? "🔥 退出 Top 5" : "🔥 聚焦 Top 5";
    }
    this.activeChartState.selectedSeries = "__all__";
    this.unpinChartTooltip();

    this.renderChartSeriesSelector();
    this.renderChartLegends();
    this.renderChartAnomalies();
    this.drawChart();
  },

  async fetchTargetPoints(targetPointsList) {
    if (!targetPointsList || targetPointsList.length === 0) return;
    const state = this.activeChartState;
    if (!state.archiveID || !state.filePath || !state.ruleID) return;
    const payload = {
      file_path: state.filePath,
      script_rule_id: state.ruleID,
      start_time: state.startTime || "",
      end_time: state.endTime || "",
      target_group: state.currentGroup || "",
      target_points: Array.isArray(targetPointsList) ? targetPointsList.join(",") : String(targetPointsList),
      max_points: 1500,
      bucket_count: (state.startTime || state.endTime) ? 0 : 1000,
    };
    try {
      const res = await this.api(`/api/archives/${state.archiveID}/chart-execute`, "POST", payload);
      if (!res.ok) return;
      const data = await res.json();
      if (data && data.series && data.series.length > 0) {
        if (!this.activeChartData) {
          this.activeChartData = data;
        } else {
          if (!this.activeChartData.series) this.activeChartData.series = [];
          const existingNames = new Set(this.activeChartData.series.map(s => s.name));
          data.series.forEach(s => {
            if (!existingNames.has(s.name)) {
              this.activeChartData.series.push(s);
              existingNames.add(s.name);
            }
          });
          this.activeChartData._groupSeriesCache = new Map();
          this.ensureDataSeriesIndex(this.activeChartData);
        }
      }
    } catch (e) {
      console.warn("定向拉取点位指标失败:", e);
    }
  },

  async fetchAndRenderChart() {
    const state = this.activeChartState;
    if (!state.archiveID || !state.filePath || !state.ruleID) return;

    try {
      // 若处于单核/单盘下钻模式，清空目标分组，确保后端一次性返回单实体全部指标；
      let curGroup = state.currentGroup || "";
      const isDiskMode = (state.ruleID === "chart_script_iostat_default" || (state.filePath && state.filePath.includes("iostat")));
      const isPumpMode = (state.ruleID && state.ruleID.includes("pump")) || (state.filePath && state.filePath.includes("pump"));

      if (state.coreDrilldown) {
        curGroup = "";
      } else if (isDiskMode) {
        // 不论盘数多少，iostat 统一默认全景热力图模式，且默认对齐“磁盘利用率”
        if (!curGroup) {
          curGroup = "磁盘利用率";
          state.currentGroup = "磁盘利用率";
        }
        if (!state.viewMode) {
          state.viewMode = "heatmap";
        }
      }

      // PUMP 首屏轻量渐进加载策略：
      // 首屏优先请求当前高优业务分组 (带全量 Groups 元数据)，报文体积减小 99%，解析与 Canvas 绘制 < 100ms；
      // 首屏直出后由后台任务静默预热全量数据至本地 groupCache，实现无损 0ms 瞬间换组。
      const isZoomedOrWindowed = !!(state.isZoomed || state.startTime || state.endTime);
      const canvasEl = document.getElementById("chart-canvas");
      const dpr = window.devicePixelRatio || 1;
      const plotW = canvasEl ? Math.max(800, canvasEl.width / dpr - 95) : 1500;
      const adaptiveMaxPoints = Math.max(1500, Math.min(5000, Math.floor(plotW * dpr)));

      let targetPointsParam = "";
      if (isPumpMode) {
        const isFilt = curGroup.includes("过滤");
        const isAll = curGroup === "__all__" || curGroup === "all" || curGroup.includes("全部");
        if (isFilt || isAll) {
          const conf = isFilt ? state.filteredConfirmedSeries : state.allConfirmedSeries;
          if (!conf || conf.size === 0) {
            targetPointsParam = "__none__";
          } else {
            const targets = new Set();
            conf.forEach(item => {
              const pt = item.replace(/\s*\([^)]*\)$/, "").trim();
              if (pt) targets.add(pt);
            });
            targetPointsParam = Array.from(targets).join(",");
          }
        }
      }

      const payload = {
        file_path: state.filePath,
        script_rule_id: state.ruleID,
        start_time: state.startTime || "",
        end_time: state.endTime || "",
        target_group: curGroup,
        target_points: targetPointsParam,
        max_points: adaptiveMaxPoints,
        bucket_count: isZoomedOrWindowed ? 0 : 1000,
        core_drilldown: state.coreDrilldown || "",
        view_mode: state.viewMode || "",
        metric_dimension: state.metricDimension || "util",
        device_exclude_pattern: state.deviceExcludePattern || "",
        device_include_pattern: state.deviceIncludePattern || "",
      };

      const resBadge = document.getElementById("chart-resolution-badge");
      if (resBadge) {
        resBadge.className = "badge badge-muted";
        resBadge.innerText = "⚡ 解析中...";
      }

      const res = await this.api(`/api/archives/${state.archiveID}/chart-execute`, "POST", payload);
      if (!res.ok) throw new Error(await res.text());

      const data = await res.json();
      if (data.heatmap) {
        this._cachedHeatmapData = data.heatmap;
      }
      this.activeChartData = data;
      this.activeChartData._groupSeriesCache = new Map();
      this._cachedAnomalies = null;
      this._cachedAnomaliesKey = null;
      this._cachedVisibleSeries = null;
      this._cachedVisibleSeriesKey = null;
      this.ensureDataSeriesIndex(data);

      const filteredBadge = document.getElementById("chart-filtered-device-badge");
      if (filteredBadge) {
        if (data.filtered_device_count > 0) {
          filteredBadge.style.display = "inline-block";
          filteredBadge.innerText = `已过滤 ${data.filtered_device_count} 个干扰设备`;
          filteredBadge.title = `生效模式: ${data.device_exclude_pattern || data.device_include_pattern}`;
        } else {
          filteredBadge.style.display = "none";
        }
      }

      if (!this.activeChartState.deviceExcludePattern && data.device_exclude_pattern) {
        this.activeChartState.deviceExcludePattern = data.device_exclude_pattern;
        const devFilterInp = document.getElementById("chart-device-filter-input");
        if (devFilterInp && !devFilterInp.value) {
          devFilterInp.value = data.device_exclude_pattern;
        }
      }

      // 检查是否为火焰图模式 (Linux perf 调用栈)
      const isFlame = !!(data.flamegraph || data.view_mode === "flamegraph");
      const flameControls = document.getElementById("chart-flamegraph-controls");
      const flameWrapper = document.getElementById("chart-flamegraph-wrapper");
      const canvasWrapper = document.getElementById("chart-canvas-wrapper");
      const timeRangeBar = document.getElementById("chart-time-range-bar");
      const modalTitle = document.getElementById("chart-modal-title");
      const anomaliesBar = document.getElementById("chart-anomalies-container");

      if (isFlame) {
        if (modalTitle) modalTitle.innerText = "🔥 Linux perf 调用栈性能火焰图";
        if (flameControls) flameControls.style.display = "flex";
        if (flameWrapper) flameWrapper.style.display = "flex";
        if (canvasWrapper) canvasWrapper.style.display = "none";
        if (timeRangeBar) timeRangeBar.style.display = "none";
        const gTabs = document.getElementById("chart-group-tabs-bar");
        if (gTabs) gTabs.style.display = "none";
        const drillBar = document.getElementById("chart-drilldown-bar");
        if (drillBar) drillBar.style.display = "none";
        const qWrap = document.getElementById("chart-heatmap-quantiles-wrapper");
        if (qWrap) qWrap.style.display = "none";
        const hmLegend = document.getElementById("chart-heatmap-legend-bar");
        if (hmLegend) hmLegend.style.display = "none";
        const bBar = document.getElementById("chart-heatmap-batch-bar");
        if (bBar) bBar.style.display = "none";
        const vmGroup = document.getElementById("chart-view-mode-group");
        if (vmGroup) vmGroup.style.display = "none";
        const insPanel = document.getElementById("chart-top-insights-panel");
        if (insPanel) insPanel.style.display = "none";
        if (anomaliesBar) anomaliesBar.style.display = "none";

        const searchSelect = document.getElementById("chart-series-searchable-select");
        if (searchSelect && searchSelect.parentElement) searchSelect.parentElement.style.display = "none";
        const chartSearchInp = document.getElementById("chart-search-input");
        if (chartSearchInp && chartSearchInp.parentElement) chartSearchInp.parentElement.style.display = "none";
        const top5Btn = document.getElementById("btn-chart-top5");
        if (top5Btn) top5Btn.style.display = "none";

        if (resBadge) {
          resBadge.className = "badge badge-success";
          const totalSamples = data.flamegraph ? data.flamegraph.total_samples : 0;
          resBadge.innerText = `采样: ${totalSamples.toLocaleString()} 样本`;
        }

        const footerDesc = document.getElementById("chart-footer-desc");
        if (footerDesc) {
          footerDesc.innerText = data.description || "Linux perf 采样与调用栈火焰图";
        }

        this.renderFlameGraph(data.flamegraph);
        return;
      } else {
        // 恢复时序折线/热力图常规控件显示
        if (modalTitle) modalTitle.innerText = "📈 时序性能图表";
        if (flameControls) flameControls.style.display = "none";
        if (flameWrapper) flameWrapper.style.display = "none";
        const flameBanner = document.getElementById("chart-flame-symbol-banner");
        if (flameBanner) flameBanner.style.display = "none";
        const flameModStrip = document.getElementById("chart-flame-top-modules-strip");
        if (flameModStrip) flameModStrip.style.display = "none";
        const flameDrawer = document.getElementById("chart-flame-hotfuncs-drawer");
        if (flameDrawer) flameDrawer.style.display = "none";
        if (canvasWrapper) canvasWrapper.style.display = "block";
        if (timeRangeBar) timeRangeBar.style.display = "flex";
        const searchSelect = document.getElementById("chart-series-searchable-select");
        if (searchSelect && searchSelect.parentElement) searchSelect.parentElement.style.display = "flex";
        const chartSearchInp = document.getElementById("chart-search-input");
        if (chartSearchInp && chartSearchInp.parentElement) chartSearchInp.parentElement.style.display = "flex";
        const top5Btn = document.getElementById("btn-chart-top5");
        if (top5Btn) top5Btn.style.display = "inline-flex";
      }

      // 视图模式与单盘/单核下钻状态自适应同步
      const isPumpChart = (data.matched_file && data.matched_file.includes("pump")) ||
                          (state.ruleID && state.ruleID.includes("pump")) ||
                          (data.groups && data.groups.some(g => g.is_user_defined));
      if (isPumpChart) {
        state.viewMode = "line";
      } else if (state.coreDrilldown) {
        state.viewMode = "line";
      } else if (data.heatmap) {
        if (!state.viewMode) {
          state.viewMode = data.view_mode || "heatmap";
        }
      }

      // 控制单盘/单核下钻提示栏与分组药丸栏
      const drilldownBar = document.getElementById("chart-drilldown-bar");
      const drilldownLabel = document.getElementById("chart-drilldown-label");
      const groupTabsBar = document.getElementById("chart-group-tabs-bar");
      const top5Btn = document.getElementById("btn-chart-top5");
      const toggleMetricsBtn = document.getElementById("btn-chart-drilldown-toggle-metrics");

      if (drilldownBar) {
        if (state.coreDrilldown) {
          drilldownBar.style.display = "flex";
          if (toggleMetricsBtn) {
            if (isDiskMode) {
              toggleMetricsBtn.style.display = "none";
            } else {
              toggleMetricsBtn.style.display = "inline-flex";
              if (state.drilldownAllMetricsMode) {
                toggleMetricsBtn.innerHTML = "📊 返回同维跨核对比";
                toggleMetricsBtn.title = "点击返回当前热力图维度的跨核横向对比折线图";
              } else {
                toggleMetricsBtn.innerHTML = "🔬 展开该核全部指标";
                toggleMetricsBtn.title = "点击展开查看该单核的全部 10 项细分指标";
              }
            }
          }

          if (drilldownLabel) {
            const curDim = state.metricDimension || "util";
            let dimLabel = "磁盘利用率 (%util)";
            if (curDim === "iops" || curDim === "read_iops" || curDim === "write_iops") dimLabel = "读写 IOPS (读IOPS与写IOPS)";
            else if (curDim === "throughput") dimLabel = "读写吞吐带宽";
            else if (curDim === "read_latency") dimLabel = "读时延 (r_await)";
            else if (curDim === "write_latency") dimLabel = "写时延 (w_await)";
            else if (curDim === "queue") dimLabel = "队列深度 (aqu-sz)";

            let labelHtml = "";
            if (isDiskMode) {
              labelHtml = `已下钻剖析磁盘指标: <strong id="chart-drilldown-core-name" style="color: #f1f5f9; font-family: monospace; font-size: 13px;">${this.escape(state.coreDrilldown)}</strong> (展示${dimLabel})`;
            } else if (state.drilldownAllMetricsMode) {
              labelHtml = `已下钻剖析单核详细指标: <strong id="chart-drilldown-core-name" style="color: #f1f5f9; font-family: monospace; font-size: 13px;">${this.escape(state.coreDrilldown)}</strong> (展示全部 10 项细分指标及基准)`;
            } else {
              const cpuDimLabels = {
                util: "综合利用率 (%util)",
                kernel: "内核态与中断 (%sys, %soft, %irq)",
                io: "I/O等待与虚拟化窃取 (%iowait, %steal)",
                user: "用户态与应用负载 (%usr, %nice)",
              };
              const cDimLabel = cpuDimLabels[curDim] || "综合利用率 (%util)";
              const compareCount = state.drilldownCompareCores ? state.drilldownCompareCores.size : 2;
              labelHtml = `已下钻对比: <strong id="chart-drilldown-core-name" style="color: #f1f5f9; font-family: monospace; font-size: 13px;">${this.escape(state.coreDrilldown)}</strong> (同维指标: <span style="color: #38bdf8; font-weight: 600;">${cDimLabel}</span>，跨核对比中 [${compareCount} 核])`;
            }

            if (state.targetTime) {
              labelHtml += ` <span style="margin-left: 8px; color: #38bdf8; background: rgba(56, 189, 248, 0.15); border: 1px solid rgba(56, 189, 248, 0.3); padding: 1px 6px; border-radius: 4px; font-size: 11px;">📍 定位时刻: ${this.escape(state.targetTime)}</span>`;
            }
            drilldownLabel.innerHTML = labelHtml;
          }
        } else {
          drilldownBar.style.display = "none";
        }
      }
      const isHeatmap = (state.viewMode === "heatmap");
      const isPump = (data.matched_file && data.matched_file.includes("pump")) ||
                     (state.ruleID && state.ruleID.includes("pump")) ||
                     (data.groups && data.groups.some(g => g.is_user_defined));
      const isCpuDrilldown = !!state.coreDrilldown && !isDiskMode && !isPump;

      if (groupTabsBar) {
        // 单盘/单核下钻模式下，若是 CPU 下钻保留药丸栏用于切换维度；若单盘或单分组且无热力图时隐藏
        if (isCpuDrilldown) {
          groupTabsBar.style.display = "flex";
        } else {
          groupTabsBar.style.display = (state.coreDrilldown || !data.groups || data.groups.length <= 1) ? "none" : "flex";
        }
      }
      if (top5Btn) {
        // 热力图模式与单盘下钻模式下隐藏 Top 5 按钮 (仅常规多指标折线图时展示)
        top5Btn.style.display = (isHeatmap || state.coreDrilldown) ? "none" : "inline-flex";
      }
      const searchSelect = document.getElementById("chart-series-searchable-select");
      if (searchSelect && searchSelect.parentElement) {
        // PUMP 性能打点下无论热力图还是折线图均展示下拉选择器；mpstat/iostat 仅折线图下展示
        searchSelect.parentElement.style.display = (isHeatmap && !isPump) ? "none" : "flex";
      }

      const chartSearchInp = document.getElementById("chart-search-input");
      if (chartSearchInp) {
        if (isPump) {
          chartSearchInp.placeholder = "🔍 搜索点位名 (如 OSD, lat)...";
          chartSearchInp.title = "支持单个或多个点位搜索 (逗号/空格分隔)";
        } else if (isDiskMode) {
          chartSearchInp.placeholder = "🔍 搜索磁盘 (如 sda, sdb)...";
          chartSearchInp.title = "支持单个或多个磁盘搜索 (逗号/空格分隔，如 sda, sdb)";
        } else {
          chartSearchInp.placeholder = "🔍 搜索CPU (如 cpu0, cpu1 或 0-7)...";
          chartSearchInp.title = "支持单个或多个CPU搜索 (逗号/空格分隔，如 cpu0, cpu1) 及范围表达式 (如 0-7)";
        }
      }

      // 控制视图切换器、全核/全盘概览带、色阶图例、指标透视栏与分批控制条
      const quantilesWrap = document.getElementById("chart-heatmap-quantiles-wrapper");
      const quantilesTitle = document.getElementById("chart-heatmap-quantiles-title");
      if (quantilesTitle) {
        quantilesTitle.innerText = isDiskMode ? "全盘负载概览带:" : "全核负载概览带:";
      }
      const qAvgLabel = document.getElementById("chart-heatmap-quantiles-avg-label");
      if (qAvgLabel) {
        qAvgLabel.innerText = isDiskMode ? "Avg 全盘均值" : "Avg 全核均值";
      }
      const qDispLabel = document.getElementById("chart-heatmap-quantiles-dispersion-label");
      if (qDispLabel) {
        qDispLabel.innerText = isDiskMode ? "Min~Max 磁盘离散区" : "Min~Max 核心离散区";
      }
      const batchTitle = document.getElementById("chart-batch-bar-title");
      if (batchTitle) {
        batchTitle.innerText = isDiskMode ? "📦 磁盘分批:" : "📦 核心分批:";
      }
      const sortTitle = document.getElementById("chart-sort-bar-title");
      if (sortTitle) {
        sortTitle.innerText = isDiskMode ? "📶 磁盘排序:" : "📶 核心排序:";
      }

      const totalCores = (data.heatmap && data.heatmap.cores) ? data.heatmap.cores.length : 0;
      const sortSelect = document.getElementById("chart-core-sort-select");
      if (sortSelect && sortSelect.options && sortSelect.options.length > 0) {
        if (isDiskMode) {
          sortSelect.options[0].text = "默认物理序号 (设备自然序)";
        } else {
          sortSelect.options[0].text = totalCores > 0 
            ? `默认物理序号 (cpu0 ~ cpu${totalCores - 1})` 
            : "默认物理序号";
        }
      }
      this.updateChartControls();


      // 若初次进入或当前分组在可用分组中不存在，默认对齐返回的第1个分组；否则严格保留当前选择分组
      const groupExists = data.groups && data.groups.some(g => (g.name || g.Name || g.key) === state.currentGroup);
      if ((!state.currentGroup || state.currentGroup === "__all__" || !groupExists) && data.groups && data.groups.length > 0) {
        if (isDiskMode && !state.coreDrilldown && data.groups.some(g => (g.name || g.Name) === "磁盘利用率")) {
          state.currentGroup = "磁盘利用率";
        } else if (isPumpChart) {
          // PUMP 图表优先默认选中第 1 个用户自定义分组
          const firstUserGroup = data.groups.find(g => g.is_user_defined || g.IsUserDefined);
          if (firstUserGroup) {
            state.currentGroup = firstUserGroup.name || firstUserGroup.Name;
          } else {
            state.currentGroup = data.groups[0].name || data.groups[0].Name;
          }
        } else {
          state.currentGroup = data.groups[0].name || data.groups[0].Name;
        }
      }

      // 缓存当前分组数据
      const actualGroup = state.currentGroup;
      const cacheKey = `${actualGroup}_${state.startTime}_${state.endTime}`;
      if (state.groupCache) {
        state.groupCache.set(cacheKey, data);
      }

      // 若初次请求（未指定分组）返回的是包含所有分组的全量数据，预热切片缓存各分组数据，实现 0ms 瞬间换组
      if (!curGroup && data.groups && data.series && state.groupCache) {
        data.groups.forEach(g => {
          const gName = g.name || g.Name || g.key;
          const gKey = `${gName}_${state.startTime}_${state.endTime}`;
          const cleanGName = this.cleanGroupEmoji(gName);
          const isAllGroup = cleanGName.includes("全部") || cleanGName.toLowerCase() === "all";
          const gSeries = isAllGroup
            ? data.series.filter(s => !(s.group || "").includes("过滤"))
            : data.series.filter(s => {
                const sg = (s.group || s.Group || "").trim();
                const cleanSg = this.cleanGroupEmoji(sg);
                return sg === gName || cleanSg === cleanGName || sg === cleanGName;
              });
          const gAnomalies = (data.anomalies || []).filter(a => {
            return gSeries.some(s => s.name === a.metric || s.metric === a.metric);
          });
          state.groupCache.set(gKey, {
            ...data,
            groups: data.groups,
            series: gSeries,
            anomalies: gAnomalies.length > 0 ? gAnomalies : (data.anomalies || [])
          });
        });
      }

      // 填充标题与描述
      document.getElementById("chart-modal-title").innerText = `📈 ${data.title || "时序性能图表"}`;
      document.getElementById("chart-footer-desc").innerText = data.description || (data.downsampled ? "已启用自适应极值降采样（保留突变波峰与波谷）" : "原始高精点位展示");
      
      if (resBadge) {
        resBadge.className = data.downsampled ? "badge badge-warning" : "badge badge-success";
        resBadge.innerText = data.resolution || `点位总数: ${data.total_points || 0}`;
      }

      document.getElementById("btn-chart-reset-zoom").style.display = state.isZoomed ? "inline-block" : "none";

      // 渲染多分组 Tabs (30+ 维度)
      this.renderChartGroupTabs(data.groups, data.series);

      // 渲染指标系列下拉筛选
      this.renderChartSeriesSelector();

      // 渲染紧凑突变事件控制台（根据当前选定指标/分组过滤）
      this.renderChartAnomalies();

      // 绘制图例
      this.renderChartLegends();

      // 渲染时间范围坐标控制栏（输入框、下拉框与越界校验）
      this.renderChartTimeRangeControls(data);

      // 触发原生 Canvas 绘制
      this.initChartCanvas();
      requestAnimationFrame(() => {
        this.drawChart();
        if (state.targetTime) {
          this.locateChartTime(state.targetTime);
        }
      });

      // PUMP 两阶段渐进式加载：首屏直出后，仅在点位规模适中时后台静默预加载全量点位数据至本地缓存，保障 0ms 切组
      if (isPump && curGroup && !state.hasPreloadedAll) {
        state.hasPreloadedAll = true;
        const curSeriesCount = (data.series && data.series.length) || 0;
        // 若当前点位规模较小 (<= 300 系列)，在浏览器空闲且延时后静默预热；对 1000+ 点位 (6000系列 80MB) 场景采用点选时惰性下推拉取，避免并发打满 CPU 和内存造成交互卡顿
        if (curSeriesCount <= 300) {
          const runPreload = async () => {
            try {
              const bgPayload = { ...payload, target_group: "" };
              const bgRes = await this.api(`/api/archives/${state.archiveID}/chart-execute`, "POST", bgPayload);
              if (bgRes.ok) {
                const allData = await bgRes.json();
                if (allData.groups && allData.series && state.groupCache) {
                  state.fullPumpData = allData;
                  allData.groups.forEach(g => {
                    const gName = g.name || g.Name || g.key;
                    const gKey = `${gName}_${state.startTime}_${state.endTime}`;
                    const cleanGName = this.cleanGroupEmoji(gName);
                    const isAllGroup = cleanGName.includes("全部") || cleanGName.toLowerCase() === "all";
                    const gSeries = isAllGroup
                      ? allData.series.filter(s => !(s.group || "").includes("过滤"))
                      : allData.series.filter(s => {
                          const sg = (s.group || s.Group || "").trim();
                          const cleanSg = this.cleanGroupEmoji(sg);
                          return sg === gName || cleanSg === cleanGName || sg === cleanGName;
                        });
                    const gAnomalies = (allData.anomalies || []).filter(a => {
                      return gSeries.some(s => s.name === a.metric || s.metric === a.metric);
                    });
                    state.groupCache.set(gKey, {
                      ...allData,
                      groups: allData.groups,
                      series: gSeries,
                      anomalies: gAnomalies.length > 0 ? gAnomalies : (allData.anomalies || [])
                    });
                  });
                  state.groupCache.set(`all_${state.startTime}_${state.endTime}`, allData);
                  state.groupCache.set(`🔥 全部点位 (All)_${state.startTime}_${state.endTime}`, allData);
                }
              }
            } catch (e) {
              console.debug("PUMP background preload skipped/failed:", e);
            }
          };

          if (typeof window !== "undefined" && typeof window.requestIdleCallback === "function") {
            window.requestIdleCallback(() => setTimeout(runPreload, 2000), { timeout: 8000 });
          } else {
            setTimeout(runPreload, 2500);
          }
        }
      }
    } catch (e) {
      alert("执行图表脚本失败: " + e.message);
      const resBadge = document.getElementById("chart-resolution-badge");
      if (resBadge) {
        resBadge.innerText = "执行出错";
        resBadge.className = "badge badge-danger";
      }
    }
  },

  drilldownCore(coreName, targetTime) {
    if (!coreName) return;
    this.unpinChartTooltip();
    const isDiskMode = (this.activeChartState.ruleID === "chart_script_iostat_default" || (this.activeChartState.filePath && this.activeChartState.filePath.includes("iostat")));
    const isPump = !!((this.activeChartData?.matched_file && this.activeChartData.matched_file.includes("pump")) ||
                      (this.activeChartState.ruleID && this.activeChartState.ruleID.includes("pump")));
    const isCpu = !isDiskMode && !isPump;

    if (this.activeChartData?.heatmap) {
      this._cachedHeatmapData = this.activeChartData.heatmap;
    }

    this.activeChartState.coreDrilldown = coreName;
    this.activeChartState.viewMode = "line";
    this.activeChartState.selectedSeries = "__all__";
    this.activeChartState.searchKeyword = "";
    this.activeChartState.targetTime = targetTime || "";
    this.activeChartState.locatedTimeIndex = -1;

    if (isCpu) {
      if (!this.activeChartState.metricDimension) {
        this.activeChartState.metricDimension = "util";
      }
      this.activeChartState.drilldownCompareCores = new Set([coreName, "all"]);
      this.activeChartState.drilldownAllMetricsMode = false;
      this.activeChartState.currentGroup = "";
    } else {
      this.activeChartState.currentGroup = "";
      this.activeChartState.drilldownCompareCores = null;
      this.activeChartState.drilldownAllMetricsMode = false;
    }

    this.fetchAndRenderChart();
  },

  returnToHeatmap() {
    const isDiskMode = (this.activeChartState.ruleID === "chart_script_iostat_default" || (this.activeChartState.filePath && this.activeChartState.filePath.includes("iostat")));
    this.activeChartState.coreDrilldown = "";
    this.activeChartState.drilldownCompareCores = null;
    this.activeChartState.drilldownAllMetricsMode = false;
    this.activeChartState.viewMode = "heatmap";
    this.activeChartState.currentGroup = isDiskMode ? "磁盘利用率" : "";
    this.activeChartState.selectedSeries = "__all__";
    this.activeChartState.searchKeyword = "";
    this.activeChartState.targetTime = "";
    this.activeChartState.locatedTimeIndex = -1;
    this.unpinChartTooltip();
    this.fetchAndRenderChart();
  },

  getCpuDimensionMetrics(dim) {
    switch (dim) {
      case "kernel":
      case "cpu_sys":
        return ["%sys", "%soft", "%irq", "%kernel_irq"];
      case "io":
      case "cpu_wait_steal":
        return ["%iowait", "%steal", "%iowait_steal"];
      case "user":
      case "cpu_user":
        return ["%usr", "%nice", "%guest", "%gnice"];
      case "util":
      case "cpu_util":
      default:
        return ["%util"];
    }
  },

  getCpuAvailableCores() {
    const data = this.activeChartData;
    if (data?.available_points && data.available_points.length > 0) {
      return data.available_points;
    }
    const heatmap = this._cachedHeatmapData || data?.heatmap;
    if (heatmap?.cores && heatmap.cores.length > 0) {
      return heatmap.cores;
    }
    const set = new Set();
    (data?.series || []).forEach(s => {
      const tgt = s.target || s.Target;
      if (tgt && tgt !== "all") set.add(tgt);
    });
    return Array.from(set);
  },

  ensureDrilldownSeriesSynthesized() {
    const data = this.activeChartData;
    if (!data || !data.series) return;
    const compareCores = this.activeChartState.drilldownCompareCores;
    if (!compareCores || compareCores.size === 0) return;
    const heatmap = this._cachedHeatmapData || data.heatmap;
    if (!heatmap || !heatmap.cores || !heatmap.dimensions) return;

    const dim = this.activeChartState.metricDimension || "util";
    const dimData = heatmap.dimensions[dim];
    if (!dimData || !dimData.matrix) return;

    const dimMetaMap = {
      util: { metric: "%util", label: "综合利用率 (%util)", color: "#ec4899" },
      kernel: { metric: "%kernel_irq", label: "内核态与中断 (%kernel_irq)", color: "#f59e0b" },
      io: { metric: "%iowait_steal", label: "I/O等待与窃取 (%iowait_steal)", color: "#ef4444" },
      user: { metric: "%usr", label: "用户态与应用 (%usr)", color: "#38bdf8" },
    };
    const meta = dimMetaMap[dim] || dimMetaMap.util;

    const existingCores = new Set();
    data.series.forEach(s => {
      const tgt = s.target || s.Target;
      if (tgt) existingCores.add(tgt);
    });

    const coreIndexMap = new Map();
    heatmap.cores.forEach((c, idx) => coreIndexMap.set(c, idx));

    compareCores.forEach(core => {
      if (core === "all") return;
      if (!existingCores.has(core)) {
        const cIdx = coreIndexMap.get(core);
        if (cIdx !== undefined && dimData.matrix[cIdx]) {
          const rowData = dimData.matrix[cIdx];
          const newSeries = {
            name: `${core} ${meta.label}`,
            group: "单核全量指标",
            target: core,
            metric: meta.metric,
            unit: "%",
            chart_type: "line",
            color: meta.color,
            tags: { cpu: core },
            data: rowData,
            line_numbers: []
          };
          data.series.push(newSeries);
          existingCores.add(core);
        }
      }
    });
  },

  toggleCompareCore(coreName) {
    if (!this.activeChartState.drilldownCompareCores) {
      this.activeChartState.drilldownCompareCores = new Set([this.activeChartState.coreDrilldown || "", "all"]);
    }
    const set = this.activeChartState.drilldownCompareCores;
    if (set.has(coreName)) {
      if (set.size > 1) {
        set.delete(coreName);
      }
    } else {
      set.add(coreName);
    }
    this.ensureDrilldownSeriesSynthesized();
    this._cachedVisibleSeries = null;
    this.updateChartControls();
    this.renderChartSeriesSelector();
    this.renderChartLegends();
    this.drawChart();
  },

  selectTopCoresForComparison(count = 3) {
    const heatmap = this._cachedHeatmapData || this.activeChartData?.heatmap;
    const drillCore = this.activeChartState.coreDrilldown || "";
    const newSet = new Set([drillCore, "all"]);

    if (heatmap && heatmap.core_summaries && heatmap.core_summaries.length > 0) {
      const dim = this.activeChartState.metricDimension || "util";
      const sorted = [...heatmap.core_summaries].sort((a, b) => {
        let valA = a.peak_util || 0;
        let valB = b.peak_util || 0;
        if (dim === "kernel") {
          valA = a.peak_sys || 0;
          valB = b.peak_sys || 0;
        } else if (dim === "io") {
          valA = a.peak_iowait || 0;
          valB = b.peak_iowait || 0;
        } else if (dim === "user") {
          valA = a.peak_usr || 0;
          valB = b.peak_usr || 0;
        }
        return valB - valA;
      });
      let added = 0;
      for (const cs of sorted) {
        if (cs.core && cs.core !== drillCore) {
          newSet.add(cs.core);
          added++;
          if (added >= count) break;
        }
      }
    } else {
      const available = this.getCpuAvailableCores();
      let added = 0;
      for (const c of available) {
        if (c !== drillCore && c !== "all") {
          newSet.add(c);
          added++;
          if (added >= count) break;
        }
      }
    }

    this.activeChartState.drilldownCompareCores = newSet;
    this.ensureDrilldownSeriesSynthesized();
    this._cachedVisibleSeries = null;
    this.updateChartControls();
    this.renderChartSeriesSelector();
    this.renderChartLegends();
    this.drawChart();
  },

  resetToOnlyDrillCore() {
    const drillCore = this.activeChartState.coreDrilldown || "";
    this.activeChartState.drilldownCompareCores = new Set([drillCore, "all"]);
    this._cachedVisibleSeries = null;
    this.updateChartControls();
    this.renderChartSeriesSelector();
    this.renderChartLegends();
    this.drawChart();
  },

  toggleCpuDrilldownAllMetrics(forceVal) {
    if (typeof forceVal === "boolean") {
      this.activeChartState.drilldownAllMetricsMode = forceVal;
    } else {
      this.activeChartState.drilldownAllMetricsMode = !this.activeChartState.drilldownAllMetricsMode;
    }
    this._cachedVisibleSeries = null;
    this.updateChartControls();
    this.renderChartGroupTabs(this.activeChartData?.groups, this.activeChartData?.series);
    this.renderChartSeriesSelector();
    this.renderChartLegends();
    this.drawChart();
  },

  updateChartControls() {
    const state = this.activeChartState;
    const data = this.activeChartData;
    if (!data) return;

    const isHeatmap = (state.viewMode === "heatmap");
    const isPump = (data.matched_file && data.matched_file.includes("pump")) ||
                   (state.ruleID && state.ruleID.includes("pump")) ||
                   (data.groups && data.groups.some(g => g.is_user_defined));
    const isDiskMode = (state.ruleID === "chart_script_iostat_default" || (state.filePath && state.filePath.includes("iostat")));
    const isFilteredGroup = !!(state.currentGroup && state.currentGroup.includes("过滤"));
    const totalCores = (data.heatmap && data.heatmap.cores) ? data.heatmap.cores.length : 0;
    const hasHeatmap = !!(data.heatmap && data.heatmap.cores && data.heatmap.cores.length > 0);

    const quantilesWrap = document.getElementById("chart-heatmap-quantiles-wrapper");
    const heatmapLegend = document.getElementById("chart-heatmap-legend-bar");
    const metricDimGroup = document.getElementById("chart-metric-dimension-group");
    const batchBar = document.getElementById("chart-heatmap-batch-bar");
    const insightsPanel = document.getElementById("chart-top-insights-panel");
    const lineLegend = document.getElementById("chart-legend-container");
    const viewModeGroup = document.getElementById("chart-view-mode-group");
    const btnHeatmap = document.getElementById("btn-view-heatmap");
    const btnLine = document.getElementById("btn-view-line");
    const top5Btn = document.getElementById("btn-chart-top5");
    const searchSelect = document.getElementById("chart-series-searchable-select");

    if (top5Btn) {
      top5Btn.style.display = (isHeatmap || state.coreDrilldown) ? "none" : "inline-flex";
    }
    if (searchSelect && searchSelect.parentElement) {
      searchSelect.parentElement.style.display = (isHeatmap && !isPump) ? "none" : "flex";
    }

    if (btnHeatmap) {
      if (isFilteredGroup || isPump) {
        btnHeatmap.style.display = "none";
      } else {
        btnHeatmap.style.display = "";
        btnHeatmap.innerText = isDiskMode ? "🔥 全盘热力图" : (totalCores > 0 ? `🔥 ${totalCores}核热力图` : "🔥 多核热力图");
        btnHeatmap.title = isDiskMode ? "切换至全盘时序热力图" : (totalCores > 0 ? `切换至 ${totalCores} 核时序热力图` : "切换至时序热力图");
      }
    }

    if (hasHeatmap && !state.coreDrilldown) {
      if (viewModeGroup) viewModeGroup.style.display = "flex";
      if (isHeatmap) {
        if (quantilesWrap) quantilesWrap.style.display = "block";
        if (heatmapLegend) heatmapLegend.style.display = "flex";
        if (metricDimGroup) {
          metricDimGroup.style.display = isPump ? "none" : "flex";
          const curDim = state.metricDimension || "util";
          this.updateMetricDimButtons(curDim);
        }
        if (batchBar) batchBar.style.display = isPump ? "none" : "flex";
        if (!isPump) this.renderCoreBatchPills();
        if (insightsPanel && state.isInsightsOpen) {
          insightsPanel.style.display = "block";
          this.renderTopInsightsPanel();
        }
        if (lineLegend) lineLegend.style.display = "none";
        if (btnHeatmap) {
          btnHeatmap.className = "btn btn-primary btn-xs active";
          btnHeatmap.style.background = "var(--primary-color)";
        }
        if (btnLine) {
          btnLine.className = "btn btn-secondary btn-xs";
          btnLine.style.background = "";
        }
      } else {
        if (quantilesWrap) quantilesWrap.style.display = "none";
        if (heatmapLegend) heatmapLegend.style.display = "none";
        if (metricDimGroup) metricDimGroup.style.display = "none";
        if (batchBar) batchBar.style.display = "none";
        if (insightsPanel) insightsPanel.style.display = "none";
        if (lineLegend) lineLegend.style.display = "flex";
        if (btnHeatmap) {
          btnHeatmap.className = "btn btn-secondary btn-xs";
          btnHeatmap.style.background = "";
        }
        if (btnLine) {
          btnLine.className = "btn btn-primary btn-xs active";
          btnLine.style.background = "var(--primary-color)";
        }
      }
    } else {
      if (quantilesWrap) quantilesWrap.style.display = "none";
      if (heatmapLegend) heatmapLegend.style.display = "none";
      if (metricDimGroup) metricDimGroup.style.display = "none";
      if (batchBar) batchBar.style.display = "none";
      if (insightsPanel) insightsPanel.style.display = "none";
      if (lineLegend) lineLegend.style.display = "flex";
      if (viewModeGroup) {
        viewModeGroup.style.display = (hasHeatmap || state.coreDrilldown) ? "flex" : "none";
        if (btnHeatmap) {
          btnHeatmap.className = "btn btn-secondary btn-xs";
          btnHeatmap.style.background = "";
        }
        if (btnLine) {
          btnLine.className = "btn btn-primary btn-xs active";
          btnLine.style.background = "var(--primary-color)";
        }
      }
    }

  },

  switchPumpMetricDimension(dim) {
    // 兼容旧调用：指标透视栏已移除，指标由用户自定义分组与全部点位细分选择控制
  },

  switchChartViewMode(mode) {
    const curGroup = this.activeChartState.currentGroup || "";
    if (mode === "heatmap" && curGroup.includes("过滤")) {
      return; // 过滤分组严禁切换热力图
    }
    this.activeChartState.viewMode = mode;
    if (mode === "heatmap") {
      this.activeChartState.coreDrilldown = "";
    }
    this.unpinChartTooltip();
    this.fetchAndRenderChart();
  },

  toggleChartNormalized() {
    this.activeChartState.isNormalized = !this.activeChartState.isNormalized;
    const btn = document.getElementById("btn-chart-toggle-normalized");
    if (btn) {
      btn.classList.toggle("active", this.activeChartState.isNormalized);
      btn.classList.toggle("btn-primary", this.activeChartState.isNormalized);
      btn.classList.toggle("btn-secondary", !this.activeChartState.isNormalized);
    }
    this.drawChart();
  },

  updateMetricDimButtons(curDim) {
    if (!curDim) curDim = "util";
    ["util", "kernel", "io", "user"].forEach(d => {
      const b = document.getElementById(`btn-dim-${d}`);
      if (b) {
        if (d === curDim) {
          b.className = "btn btn-primary btn-xs active";
          b.style.background = "var(--primary-color)";
        } else {
          b.className = "btn btn-secondary btn-xs";
          b.style.background = "";
        }
      }
    });
  },

  switchMetricDimension(dim) {
    if (!dim) return;
    this.activeChartState.metricDimension = dim;
    const isDiskMode = (this.activeChartState.ruleID === "chart_script_iostat_default" || (this.activeChartState.filePath && this.activeChartState.filePath.includes("iostat")));
    const groupNameMap = {
      "util": isDiskMode ? "磁盘利用率" : "CPU综合利用率",
      "user": "用户态与应用负载",
      "kernel": "内核系统态与中断",
      "io": "I/O等待与虚拟化窃取",
      "iops": "IOPS（读+写）",
      "throughput": "带宽（读+写）",
      "read_latency": "读时延",
      "write_latency": "写时延",
      "read_iops": "IOPS（读+写）",
      "write_iops": "IOPS（读+写）",
      "queue": "队列深度",
    };
    if (groupNameMap[dim]) {
      this.activeChartState.currentGroup = groupNameMap[dim];
      const container = document.getElementById("chart-group-tabs");
      if (container) {
        container.querySelectorAll(".chart-group-pill").forEach(p => {
          const targetName = p.dataset.groupName || p.innerText.trim();
          p.classList.toggle("active", targetName === groupNameMap[dim]);
        });
      }
    }
    this.unpinChartTooltip();

    // ⚡ 核心提速：若当前内存已预置多维度矩阵字典 (hm.dimensions[dim])，纯本地 0ms 秒切重绘！
    const hm = this.activeChartData?.heatmap;
    if (hm && hm.dimensions && hm.dimensions[dim]) {
      const dimPayload = hm.dimensions[dim];
      hm.matrix = dimPayload.matrix;
      hm.quantiles = dimPayload.quantiles;
      hm.metric = dimPayload.metric;
      hm.metric_dimension = dim;
      this.updateMetricDimButtons(dim);
      this.drawChart();
      return;
    }

    this.fetchAndRenderChart();
  },

  switchCoreBatch(batchKey) {
    this.activeChartState.coreBatch = batchKey;
    this.renderCoreBatchPills();
    this.drawChart();
  },

  onCoreSortChange(sortMode) {
    this.activeChartState.coreSortMode = sortMode;
    this.drawChart();
  },

  toggleTopInsightsDrawer() {
    this.activeChartState.isInsightsOpen = !this.activeChartState.isInsightsOpen;
    const panel = document.getElementById("chart-top-insights-panel");
    const btn = document.getElementById("btn-toggle-insights");
    if (panel) {
      panel.style.display = this.activeChartState.isInsightsOpen ? "block" : "none";
    }
    if (btn) {
      btn.innerText = this.activeChartState.isInsightsOpen ? "🧠 收起看板 ▴" : "🧠 异常根因诊断 ▾";
    }
    if (this.activeChartState.isInsightsOpen) {
      this.renderTopInsightsPanel();
    }
  },

  getDeviceSummaryByName(devName) {
    if (!devName) return null;
    const heatmap = this.activeChartData?.heatmap;
    if (!heatmap?.device_summaries) return null;
    if (!this._devSummaryCache || this._devSummaryCacheHeatmap !== heatmap) {
      this._devSummaryCache = new Map();
      this._devSummaryCacheHeatmap = heatmap;
      for (const s of heatmap.device_summaries) {
        if (s && s.device) {
          this._devSummaryCache.set(s.device, s);
        }
      }
    }
    return this._devSummaryCache.get(devName) || null;
  },

  getFilteredAndSortedHeatmapRows() {
    const heatmap = this.activeChartData?.heatmap;
    if (!heatmap || !heatmap.cores) return [];
    const totalCores = heatmap.cores.length;
    let indices = [];
    for (let i = 0; i < totalCores; i++) {
      indices.push(i);
    }

    const isDisk = !!(heatmap.device_summaries && heatmap.device_summaries.length > 0);

    // 1. 分批过滤 (Batching)
    const batch = this.activeChartState.coreBatch || "all";
    const summaries = heatmap.core_summaries || [];

    if (batch === "top16") {
      indices.sort((a, b) => {
        if (isDisk) {
          const devA = heatmap.cores ? heatmap.cores[a] : "";
          const devB = heatmap.cores ? heatmap.cores[b] : "";
          const sa = this.getDeviceSummaryByName(devA);
          const sb = this.getDeviceSummaryByName(devB);
          const scoreA = sa ? (sa.slow_disk_score || sa.peak_util) : 0;
          const scoreB = sb ? (sb.slow_disk_score || sb.peak_util) : 0;
          return scoreB - scoreA;
        } else {
          const sa = summaries[a];
          const sb = summaries[b];
          const scoreA = sa ? Math.max(sa.peak_soft * 1.5, sa.peak_iowait * 1.5, sa.peak_util) : 0;
          const scoreB = sb ? Math.max(sb.peak_soft * 1.5, sb.peak_iowait * 1.5, sb.peak_util) : 0;
          return scoreB - scoreA;
        }
      });
      indices = indices.slice(0, Math.min(16, indices.length));
    } else if (batch.startsWith("batch_")) {
      const parts = batch.replace("batch_", "").split("-");
      const start = parseInt(parts[0], 10) || 0;
      const end = parseInt(parts[1], 10) || (totalCores - 1);
      indices = indices.filter(idx => idx >= start && idx <= end);
      if (indices.length === 0) {
        for (let i = 0; i < totalCores; i++) indices.push(i);
      }
    }

    // 2. 核心/磁盘排序 (Sorting)
    const sortMode = this.activeChartState.coreSortMode || "index";
    if (sortMode === "peak") {
      indices.sort((a, b) => {
        if (isDisk) return (devSummaries[b]?.peak_util || 0) - (devSummaries[a]?.peak_util || 0);
        return (summaries[b]?.peak_util || 0) - (summaries[a]?.peak_util || 0);
      });
    } else if (sortMode === "avg") {
      indices.sort((a, b) => {
        if (isDisk) return (devSummaries[b]?.avg_util || 0) - (devSummaries[a]?.avg_util || 0);
        return (summaries[b]?.avg_util || 0) - (summaries[a]?.avg_util || 0);
      });
    } else if (sortMode === "soft" || sortMode === "latency") {
      indices.sort((a, b) => {
        if (isDisk) {
          const lA = Math.max(devSummaries[a]?.peak_r_await || 0, devSummaries[a]?.peak_w_await || 0);
          const lB = Math.max(devSummaries[b]?.peak_r_await || 0, devSummaries[b]?.peak_w_await || 0);
          return lB - lA;
        }
        return (summaries[b]?.peak_soft || 0) - (summaries[a]?.peak_soft || 0);
      });
    } else if (sortMode === "iowait") {
      indices.sort((a, b) => (summaries[b]?.peak_iowait || 0) - (summaries[a]?.peak_iowait || 0));
    } else {
      // 默认按序号
      indices.sort((a, b) => a - b);
    }

    // 3. 点位/设备精确过滤与模糊检索 (支持指定点位、多项逗号/空格分隔与CPU范围表达式)
    const selSeries = this.activeChartState.selectedSeries;
    const kw = (this.activeChartState.searchKeyword || "").trim();
    if (selSeries && selSeries !== "__all__") {
      indices = indices.filter(idx => {
        const cName = heatmap.cores ? heatmap.cores[idx] : "";
        return cName === selSeries;
      });
    } else if (kw) {
      const tokens = this.parseChartSearchTokens(kw);
      if (tokens) {
        indices = indices.filter(idx => {
          const cName = heatmap.cores ? heatmap.cores[idx] : "";
          return this.matchesChartSearchTokens(cName, tokens, !isDisk);
        });
      }
    }

    return indices;
  },

  renderCoreBatchPills() {
    const container = document.getElementById("chart-core-batch-pills");
    if (!container) return;
    const heatmap = this.activeChartData?.heatmap;
    if (!heatmap || !heatmap.cores || heatmap.cores.length <= 16) {
      container.innerHTML = "";
      return;
    }
    const total = heatmap.cores.length;
    const curBatch = this.activeChartState.coreBatch || "all";
    const isDisk = !!(heatmap.device_summaries && heatmap.device_summaries.length > 0);
    const unitLabel = isDisk ? "盘" : "核";
    const pills = [];

    pills.push({
      key: "all",
      label: `🔥 全部 ${total}${unitLabel}`,
      title: `展示全部 ${total} ${unitLabel}宏观全景`
    });

    // 按 16 分批
    const batchSize = 16;
    const numBatches = Math.ceil(total / batchSize);
    for (let b = 0; b < numBatches; b++) {
      const s = b * batchSize;
      const e = Math.min(total - 1, (b + 1) * batchSize - 1);
      pills.push({
        key: `batch_${s}-${e}`,
        label: `${isDisk ? '磁盘' : '核心'} ${s}~${e}`,
        title: `切换到 ${s} ~ ${e}（共 ${e - s + 1} 个），行高超宽阔且逐行显式标注名称`
      });
    }

    pills.push({
      key: "top16",
      label: `🚨 异常 Top 16`,
      title: `仅展示峰值与异常度最高的 16 个${unitLabel}，行高宽阔，一眼排障`
    });

    container.innerHTML = pills.map(p => `
      <span class="chart-batch-pill ${p.key === curBatch ? 'active' : ''}" 
            title="${p.title}" 
            onclick="app.switchCoreBatch('${p.key}')">${p.label}</span>
    `).join("");
  },

  renderTopInsightsPanel() {
    const container = document.getElementById("chart-insights-cards");
    const summaryEl = document.getElementById("chart-insights-summary");
    if (!container) return;

    const heatmap = this.activeChartData?.heatmap;

    // 1. 优先检测存储磁盘汇总与慢盘巡检 (iostat 磁盘阵列场景)
    if (heatmap?.device_summaries && heatmap.device_summaries.length > 0) {
      const devSummaries = heatmap.device_summaries;
      const abnormalCount = devSummaries.filter(s => s.dominant_cause !== "normal" || s.slow_disk_score >= 50 || s.peak_util >= 85).length;
      if (summaryEl) {
        summaryEl.innerText = `全盘体检: 已检出 ${abnormalCount} / ${devSummaries.length} 块异常或高负荷磁盘 (点击任意卡片立即单盘全量下钻)`;
      }

      const topDisks = devSummaries.slice(0, 8);
      container.innerHTML = topDisks.map((ds, idx) => {
        let badgeClass = "chart-diag-badge-normal";
        let badgeText = "✅ 运行平稳";
        if (ds.dominant_cause === "slow_disk" || ds.slow_disk_score >= 70) {
          badgeClass = "chart-diag-badge-soft";
          badgeText = `🚨 严重慢盘 (${ds.slow_disk_score.toFixed(0)}分)`;
        } else if (ds.dominant_cause === "saturated" || ds.peak_util >= 90) {
          badgeClass = "chart-diag-badge-usr";
          badgeText = "🔥 I/O饱和瓶颈";
        } else if (ds.dominant_cause === "skew") {
          badgeClass = "chart-diag-badge-sys";
          badgeText = "⚖️ 负载严重倾斜";
        }

        let mediaLabel = "📦 通用设备";
        if (ds.media_type === "nvme_ssd") mediaLabel = "⚡ NVMe SSD";
        else if (ds.media_type === "sas_ssd") mediaLabel = "⚡ SAS SSD";
        else if (ds.media_type === "sata_ssd") mediaLabel = "⚡ SATA SSD";
        else if (ds.media_type === "sata_sas_ssd") mediaLabel = "⚡ SATA/SAS SSD";
        else if (ds.media_type === "sas_hdd") mediaLabel = "💽 SAS HDD";
        else if (ds.media_type === "sata_hdd") mediaLabel = "💽 SATA HDD";
        else if (ds.media_type === "generic") mediaLabel = "☁️ 虚拟/云硬盘";

        const awaitVal = Math.max(ds.avg_r_await || 0, ds.avg_w_await || 0);
        const peakAwait = Math.max(ds.peak_r_await || 0, ds.peak_w_await || 0);

        return `
          <div class="chart-insight-card" onclick="app.drilldownCore('${ds.device}')" title="点击立即单盘下钻剖析 ${ds.device} 全部指标">
            <div style="display: flex; justify-content: space-between; align-items: center;">
              <div style="display: flex; align-items: center; gap: 6px;">
                <strong style="color: #38bdf8; font-family: monospace; font-size: 13px;">${ds.device}</strong>
                <span style="font-size: 10px; color: #a5b4fc; background: rgba(99, 102, 241, 0.15); padding: 1px 5px; border-radius: 3px;">${mediaLabel}</span>
                <span style="font-size: 10px; color: var(--text-dim);">#${idx + 1}</span>
              </div>
              <span class="chart-diag-badge ${badgeClass}">${badgeText}</span>
            </div>
            <div style="display: flex; justify-content: space-between; font-size: 11px; font-family: monospace; color: #cbd5e1; margin-top: 5px;">
              <span>均时延: <strong style="color: ${awaitVal >= 20 ? '#ef4444' : '#38bdf8'};">${awaitVal.toFixed(1)}ms</strong> (顶 ${peakAwait.toFixed(1)}ms)</span>
              <span>利用率: <strong style="color: ${ds.peak_util >= 90 ? '#ef4444' : '#f59e0b'};">${ds.avg_util.toFixed(1)}%</strong> (顶 ${ds.peak_util.toFixed(1)}%)</span>
            </div>
            <div style="font-size: 10px; color: var(--text-dim); margin-top: 4px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis;" title="${this.escape(ds.diagnosis_desc || '')}">
              ${this.escape(ds.diagnosis_desc) || `IOPS: ${ds.avg_iops.toFixed(0)} | 队列: ${ds.avg_queue.toFixed(1)} | 同侪偏斜: ${(ds.peer_skew_ratio || 1.0).toFixed(1)}x`}
            </div>
            <div style="font-size: 10px; color: #38bdf8; margin-top: 4px; display: flex; justify-content: space-between; align-items: center;">
              <span style="color: var(--text-dim); font-size: 9px;">${this.escape(ds.media_reason || '')}</span>
              <span>🔍 点击下钻全量指标 ➔</span>
            </div>
          </div>
        `;
      }).join("");
      return;
    }

    // 2. 多核 CPU 场景 (mpstat)
    const summaries = heatmap?.core_summaries;
    if (!summaries || summaries.length === 0) {
      container.innerHTML = `<div style="color: var(--text-dim); font-size: 11px;">暂无核心统计汇总数据</div>`;
      return;
    }

    // 按异常严重度排序
    const sorted = [...summaries].sort((a, b) => {
      const scoreA = Math.max(a.peak_soft * 1.5, a.peak_iowait * 1.5, a.peak_util);
      const scoreB = Math.max(b.peak_soft * 1.5, b.peak_iowait * 1.5, b.peak_util);
      return scoreB - scoreA;
    });

    const topCores = sorted.slice(0, 6);
    const abnormalCount = summaries.filter(s => s.dominant_cause !== "normal" || s.peak_util >= 80).length;
    if (summaryEl) {
      summaryEl.innerText = `已检出 ${abnormalCount} 颗高负荷/偏斜核心`;
    }

    container.innerHTML = topCores.map((cs, idx) => {
      let badgeClass = "chart-diag-badge-normal";
      let badgeText = "✅ 运行平稳";
      if (cs.dominant_cause === "soft" || cs.peak_soft >= 30) {
        badgeClass = "chart-diag-badge-soft";
        badgeText = "⚡ 软中断打满 (疑为网卡绑核)";
      } else if (cs.dominant_cause === "iowait" || cs.peak_iowait >= 25) {
        badgeClass = "chart-diag-badge-iowait";
        badgeText = "🚨 I/O等待严重 (疑为慢盘)";
      } else if (cs.dominant_cause === "steal" || cs.peak_steal >= 10) {
        badgeClass = "chart-diag-badge-steal";
        badgeText = "🚨 CPU窃取严重 (超卖抢占)";
      } else if (cs.dominant_cause === "sys" || cs.peak_sys >= 40) {
        badgeClass = "chart-diag-badge-sys";
        badgeText = "⚠️ 内核锁竞争剧烈";
      } else if (cs.dominant_cause === "usr" || cs.peak_usr >= 70) {
        badgeClass = "chart-diag-badge-usr";
        badgeText = "🔥 用户态高算力负荷";
      }

      // 计算堆叠条宽度
      const sum = Math.max(100, cs.avg_usr + cs.avg_sys + cs.avg_soft + cs.avg_iowait);
      const wUsr = Math.min(100, (cs.avg_usr / sum) * 100);
      const wSys = Math.min(100, (cs.avg_sys / sum) * 100);
      const wSoft = Math.min(100, (cs.avg_soft / sum) * 100);
      const wIo = Math.min(100, (cs.avg_iowait / sum) * 100);
      const wIdle = Math.max(0, 100 - wUsr - wSys - wSoft - wIo);

      return `
        <div class="chart-insight-card" onclick="app.drilldownCore('${cs.core}')" title="点击立即单核下钻剖析 ${cs.core}">
          <div style="display: flex; justify-content: space-between; align-items: center;">
            <div style="display: flex; align-items: center; gap: 6px;">
              <strong style="color: #38bdf8; font-family: monospace; font-size: 13px;">${cs.core}</strong>
              <span style="font-size: 10px; color: var(--text-dim);">#${idx + 1}</span>
            </div>
            <span class="chart-diag-badge ${badgeClass}">${badgeText}</span>
          </div>
          <div style="display: flex; justify-content: space-between; font-size: 11px; font-family: monospace; color: #cbd5e1;">
            <span>峰值: <strong style="color: ${cs.peak_util >= 90 ? '#ef4444' : '#f59e0b'};">${cs.peak_util.toFixed(1)}%</strong></span>
            <span style="color: var(--text-dim);">均值: ${cs.avg_util.toFixed(1)}%</span>
          </div>
          <div class="chart-stacked-bar" style="margin: 2px 0;">
            <div style="width: ${wUsr}%; background: #38bdf8;" title="usr: ${cs.avg_usr}%"></div>
            <div style="width: ${wSys}%; background: #f59e0b;" title="sys: ${cs.avg_sys}%"></div>
            <div style="width: ${wSoft}%; background: #ef4444;" title="soft: ${cs.avg_soft}%"></div>
            <div style="width: ${wIo}%; background: #a855f7;" title="iowait: ${cs.avg_iowait}%"></div>
            <div style="width: ${wIdle}%; background: #334155;" title="idle"></div>
          </div>
          <div style="display: flex; justify-content: space-between; font-size: 10px; color: var(--text-dim);">
            <span>soft: ${cs.avg_soft}% (顶 ${cs.peak_soft}%)</span>
            <span>iowait: ${cs.avg_iowait}% (顶 ${cs.peak_iowait}%)</span>
          </div>
        </div>
      `;
    }).join("");
  },

  renderChartSeriesSelector() {
    const sel = document.getElementById("chart-series-filter");
    const groupSeries = this.getGroupAllSeries();
    const visibleSeries = this.getVisibleSeries();
    const currentVal = this.activeChartState.selectedSeries || "__all__";
    const curGroup = this.activeChartState.currentGroup || "";
    const isFilteredGroup = curGroup.includes("过滤");
    const isDrilldown = !!this.activeChartState.coreDrilldown;
    const isDiskMode = (this.activeChartState.ruleID === "chart_script_iostat_default" || (this.activeChartState.filePath && this.activeChartState.filePath.includes("iostat")));
    const isPump = (this.activeChartData?.matched_file && this.activeChartData.matched_file.includes("pump")) ||
                   (this.activeChartData?.script_rule_id && this.activeChartData.script_rule_id.includes("pump"));
    const isCpuDrilldown = isDrilldown && !isDiskMode && !isPump;
    const isAllGroup = curGroup === "__all__" || curGroup === "all" || curGroup.includes("全部");
    const isMultiSelectGroup = isFilteredGroup || (isPump && isAllGroup && !isDrilldown);
    const entityUnit = isPump ? "点位" : "指标";
    const allGroups = (this.activeChartData && this.activeChartData.groups) || [];
    const groupMeta = allGroups.find(g => g.name === curGroup || this.cleanGroupEmoji(g.name) === this.cleanGroupEmoji(curGroup));
    const totalCount = groupMeta ? (groupMeta.count || (groupMeta.points ? groupMeta.points.length : 0)) : groupSeries.length;
    const allLabel = isDrilldown 
      ? `展示${this.activeChartState.coreDrilldown || "单核"}全部${entityUnit} (${groupSeries.length})` 
      : `展示当前组全部${entityUnit} (${totalCount})`;

    // 1. 同步兜底隐藏的 select 元素 (多选分组仅保留全选 option，杜绝数千 option 阻塞 DOM)
    if (sel) {
      if (isMultiSelectGroup) {
        sel.innerHTML = `<option value="__all__">${allLabel}</option>`;
      } else {
        sel.innerHTML = `<option value="__all__">${allLabel}</option>`;
        groupSeries.forEach(s => {
          const opt = document.createElement("option");
          opt.value = s.name;
          opt.innerText = s.name;
          if (s.name === currentVal) opt.selected = true;
          sel.appendChild(opt);
        });
      }
    }

    // 2. 更新自定义搜索选择器的触发器文案
    const triggerText = document.getElementById("chart-series-trigger-text");

    if (triggerText) {
      if (isCpuDrilldown) {
        if (this.activeChartState.drilldownAllMetricsMode) {
          triggerText.innerText = `🔬 ${this.activeChartState.coreDrilldown || "该核"} 全部细分指标 (${visibleSeries.length} 项)`;
        } else {
          const curDim = this.activeChartState.metricDimension || "util";
          const dimLabels = { util: "综合利用率", kernel: "内核态与中断", io: "I/O等待与窃取", user: "用户态与应用" };
          const dName = dimLabels[curDim] || "综合利用率";
          const cCount = this.activeChartState.drilldownCompareCores ? this.activeChartState.drilldownCompareCores.size : 2;
          triggerText.innerText = `⚡ 跨核对比 (${dName}, 已选 ${cCount} 核)`;
        }
      } else if (isMultiSelectGroup) {
        const confirmedSet = isFilteredGroup 
          ? this.activeChartState.filteredConfirmedSeries 
          : this.activeChartState.allConfirmedSeries;
        const confirmedCount = confirmedSet ? confirmedSet.size : 0;
        if (confirmedCount > 0) {
          triggerText.innerText = `✔ 已展示勾选的 ${confirmedCount} 个${entityUnit} (点击调整)`;
        } else {
          triggerText.innerText = `🔍 点击勾选${isFilteredGroup ? "过滤" : "目标"}${entityUnit}展示 (共 ${totalCount} 个)`;
        }
      } else {
        if (currentVal === "__all__") {
          if (this.activeChartState.isTop5Focus) {
            triggerText.innerText = `聚焦 Top 5 峰值${entityUnit} (${visibleSeries.length}/${groupSeries.length})`;
          } else {
            triggerText.innerText = allLabel;
          }
        } else {
          triggerText.innerText = currentVal;
        }
      }
    }

    // 3. 渲染下拉选项列表
    this.renderSeriesDropdownOptions();
  },

  renderSeriesDropdownOptions(preserveScroll = false) {
    const listEl = document.getElementById("chart-series-options-list");
    if (!listEl) return;
    const prevScrollTop = listEl.scrollTop;
    listEl.innerHTML = "";

    const groupSeries = this.getGroupAllSeries();
    const curGroup = this.activeChartState.currentGroup || "";
    const isFilteredGroup = curGroup.includes("过滤");
    const currentVal = this.activeChartState.selectedSeries || "__all__";
    const searchInput = document.getElementById("chart-series-search-input");
    const kw = searchInput ? (searchInput.value || "").trim().toLowerCase() : "";
    const isDrilldown = !!this.activeChartState.coreDrilldown;
    const isDiskMode = (this.activeChartState.ruleID === "chart_script_iostat_default" || (this.activeChartState.filePath && this.activeChartState.filePath.includes("iostat")));
    const isPump = (this.activeChartData?.matched_file && this.activeChartData.matched_file.includes("pump")) ||
                   (this.activeChartData?.script_rule_id && this.activeChartData.script_rule_id.includes("pump"));
    const isCpuDrilldown = isDrilldown && !isDiskMode && !isPump;
    const isAllGroup = curGroup === "__all__" || curGroup === "all" || curGroup.includes("全部");
    const isMultiSelectGroup = isFilteredGroup || (isPump && isAllGroup && !isDrilldown);
    const entityUnit = isPump ? "点位" : "指标";

    const dropdown = document.getElementById("chart-series-dropdown");
    if (dropdown) {
      if (isPump && isMultiSelectGroup) {
        dropdown.classList.add("wide-dropdown");
      } else {
        dropdown.classList.remove("wide-dropdown");
      }
    }

    if (searchInput) {
      if (isCpuDrilldown && !this.activeChartState.drilldownAllMetricsMode) {
        searchInput.placeholder = "输入核心(如 0, 0-7, 37, 38)快速勾选对比...";
      } else {
        searchInput.placeholder = isMultiSelectGroup ? `搜索${entityUnit}名称并勾选...` : (isPump ? "输入点位名称快速过滤..." : "输入名称或设备快速过滤...");
      }
    }

    // CPU 单核下钻模式：专属跨核心同维度多选横向对比面板
    if (isCpuDrilldown && !this.activeChartState.drilldownAllMetricsMode) {
      const drillCore = this.activeChartState.coreDrilldown || "";
      const compareCores = this.activeChartState.drilldownCompareCores || new Set([drillCore, "all"]);
      const allCores = this.getCpuAvailableCores();
      const curDim = this.activeChartState.metricDimension || "util";
      const dimNames = { util: "综合利用率", kernel: "内核态与中断", io: "I/O等待与窃取", user: "用户态与应用" };
      const dName = dimNames[curDim] || "综合利用率";

      // 快捷操作工具条
      const toolbar = document.createElement("div");
      toolbar.style.cssText = "display: flex; flex-direction: column; padding: 6px 10px; background: rgba(0,0,0,0.3); border-bottom: 1px solid rgba(255,255,255,0.08); font-size: 11px; position: sticky; top: 0; z-index: 10;";
      toolbar.innerHTML = `
        <div style="display: flex; justify-content: space-between; align-items: center; width: 100%;">
          <div style="display: flex; gap: 6px; align-items: center; flex-wrap: wrap;">
            <button type="button" class="btn btn-xs btn-primary" id="btn-drill-compare-top3" style="font-size: 10px; padding: 2px 6px;" title="对比该维度峰值最高的 3 个核心">⚡ 对比 Top 3 峰值核</button>
            <button type="button" class="btn btn-xs btn-secondary" id="btn-drill-compare-reset" style="font-size: 10px; padding: 2px 6px;" title="仅保留当前下钻单核与全局基准">🔄 仅看当前核</button>
            <button type="button" class="btn btn-xs btn-secondary" id="btn-drill-clear-all" style="font-size: 10px; padding: 2px 6px;" title="清空所有其他核心">清空其他</button>
          </div>
          <span style="color: var(--text-dim); font-size: 11px;">已选: <strong style="color: #38bdf8;">${compareCores.size}</strong> / ${allCores.length + 1} 核</span>
        </div>
      `;
      listEl.appendChild(toolbar);

      toolbar.querySelector("#btn-drill-compare-top3").onclick = (e) => {
        e.stopPropagation();
        this.selectTopCoresForComparison(3);
      };
      toolbar.querySelector("#btn-drill-compare-reset").onclick = (e) => {
        e.stopPropagation();
        this.resetToOnlyDrillCore();
      };
      toolbar.querySelector("#btn-drill-clear-all").onclick = (e) => {
        e.stopPropagation();
        this.activeChartState.drilldownCompareCores = new Set([drillCore, "all"]);
        this._cachedVisibleSeries = null;
        this.renderChartSeriesSelector();
        this.renderChartLegends();
        this.drawChart();
      };

      // 候选核心列表 (all 放在最前面)
      const coreCandidates = ["all", ...allCores];
      let filteredCores = coreCandidates;
      if (kw) {
        const tokens = this.parseChartSearchTokens(kw);
        if (tokens) {
          filteredCores = coreCandidates.filter(c => {
            if (c === "all") return kw.includes("all") || kw.includes("基准") || kw.includes("全部");
            return this.matchesChartSearchTokens(c, tokens, true);
          });
        }
      }

      if (filteredCores.length === 0) {
        const emptyItem = document.createElement("div");
        emptyItem.className = "chart-select-option-empty";
        emptyItem.innerText = `未找到匹配 "${kw}" 的 CPU 核心`;
        listEl.appendChild(emptyItem);
        return;
      }

      const displayLimit = this._seriesDropdownLimit || 120;
      const toRender = filteredCores.slice(0, displayLimit);

      toRender.forEach(core => {
        const isChecked = compareCores.has(core);
        const item = document.createElement("div");
        item.className = `chart-select-option ${isChecked ? "selected" : ""}`;
        item.style.cssText = "display: flex; align-items: center; justify-content: space-between; padding: 5px 12px; cursor: pointer;";
        item.onclick = (e) => {
          e.stopPropagation();
          this.toggleCompareCore(core);
        };

        const isPrimary = (core === drillCore);
        const isAll = (core === "all");
        let badgeHtml = "";
        if (isPrimary) {
          badgeHtml = `<span style="font-size: 10px; color: #38bdf8; background: rgba(56, 189, 248, 0.15); padding: 1px 5px; border-radius: 3px; margin-left: 6px;">下钻核心</span>`;
        } else if (isAll) {
          badgeHtml = `<span style="font-size: 10px; color: #94a3b8; background: rgba(148, 163, 184, 0.15); padding: 1px 5px; border-radius: 3px; margin-left: 6px;">全局基准</span>`;
        }

        item.innerHTML = `
          <div style="display: flex; align-items: center; gap: 8px;">
            <input type="checkbox" ${isChecked ? "checked" : ""} style="pointer-events: none; accent-color: var(--primary-color);">
            <span style="font-family: monospace; font-size: 12px; font-weight: ${isChecked ? '600' : 'normal'}; color: ${isChecked ? '#f1f5f9' : 'var(--text-color)'};">${this.escape(core)}</span>
            ${badgeHtml}
          </div>
          <span style="font-size: 10px; color: var(--text-dim);">${dName}</span>
        `;
        listEl.appendChild(item);
      });

      if (filteredCores.length > displayLimit) {
        const moreBtn = document.createElement("div");
        moreBtn.className = "chart-select-option-more";
        moreBtn.style.cssText = "text-align: center; cursor: pointer; padding: 7px 12px; color: #38bdf8; font-size: 11px; font-weight: 500; background: rgba(56, 189, 248, 0.08); border-top: 1px dashed rgba(56, 189, 248, 0.3);";
        moreBtn.innerText = `⬇️ 点击展开更多核心 (已显 ${toRender.length} / 共 ${filteredCores.length})`;
        moreBtn.onclick = (e) => {
          e.stopPropagation();
          this._seriesDropdownLimit = (this._seriesDropdownLimit || 120) + 120;
          this.renderSeriesDropdownOptions(true);
        };
        listEl.appendChild(moreBtn);
      }

      if (preserveScroll) {
        listEl.scrollTop = prevScrollTop;
      }
      return;
    }

    // 过滤选项 (支持多项逗号/空格分隔与CPU范围语法)
    let filtered = groupSeries;
    if (kw) {
      const tokens = this.parseChartSearchTokens(kw);
      if (tokens) {
        const isCpu = !isPump && !curGroup.includes("磁盘") && !(this.activeChartState.filePath && this.activeChartState.filePath.includes("iostat"));
        filtered = groupSeries.filter(s => {
          const target = s.target || s.Target || "";
          const name = s.name || "";
          const metric = s.metric || s.Metric || "";
          return this.matchesChartSearchTokens([target, name, metric], tokens, isCpu);
        });
      }
    }

    if (isMultiSelectGroup) {
      // 多选 Checkbox 模式 + 快捷操作条 (适用于 过滤分组 与 PUMP全部点位分组)
      const confirmedSet = isFilteredGroup 
        ? (this.activeChartState.filteredConfirmedSeries || new Set()) 
        : (this.activeChartState.allConfirmedSeries || new Set());
      if (!this._tempMultiChecked) {
        this._tempMultiChecked = new Set(confirmedSet);
      }

      // 若为 PUMP 模式，优先读取 groupMeta.points 元数据，按点位名 (target) 去重展示，避免依赖并拉取巨型时序载荷
      let multiItems = filtered;
      if (isPump) {
        const allGroups = (this.activeChartData && this.activeChartData.groups) || [];
        const groupMeta = allGroups.find(g => g.name === curGroup || this.cleanGroupEmoji(g.name) === this.cleanGroupEmoji(curGroup));
        const pts = (groupMeta && groupMeta.points && groupMeta.points.length > 0)
          ? groupMeta.points
          : (isAllGroup && this.activeChartData && this.activeChartData.available_points && this.activeChartData.available_points.length > 0 ? this.activeChartData.available_points : null);

        if (pts && pts.length > 0) {
          let candidatePts = pts;
          if (kw) {
            candidatePts = pts.filter(p => p.toLowerCase().includes(kw));
          }
          multiItems = candidatePts.map(p => ({ name: p, target: p, unit: groupMeta?.unit || "val" }));
        } else {
          const seenTargets = new Set();
          multiItems = [];
          filtered.forEach(s => {
            const t = s.target || s.Target || s.name;
            if (!seenTargets.has(t)) {
              seenTargets.add(t);
              multiItems.push({ name: t, target: t, unit: s.unit || "" });
            }
          });
        }
      }

      const isPumpMulti = isPump && isAllGroup && !isDrilldown;
      let batchBarHtml = "";
      if (isPumpMulti) {
        batchBarHtml = `
          <div style="display: flex; gap: 4px; align-items: center; margin-top: 4px; padding-top: 4px; border-top: 1px dashed rgba(255,255,255,0.08); flex-wrap: wrap;">
            <span style="color: var(--text-dim); font-size: 10px;">批量切换所选项:</span>
            <button type="button" class="btn btn-xs btn-outline-secondary btn-batch-metric" data-metric="latency" style="padding: 1px 5px; font-size: 10px;" title="将所有已选点位切换为仅看 Avg+Max">⚡仅时延 (Avg+Max)</button>
            <button type="button" class="btn btn-xs btn-outline-secondary btn-batch-metric" data-metric="fault" style="padding: 1px 5px; font-size: 10px;" title="将所有已选点位切换为仅看 Req+Fail">🚨仅故障 (Req+Fail)</button>
            <button type="button" class="btn btn-xs btn-outline-secondary btn-batch-metric" data-metric="traffic" style="padding: 1px 5px; font-size: 10px;" title="将所有已选点位切换为仅看 Req+Sum">📊仅吞吐 (Req+Sum)</button>
            <button type="button" class="btn btn-xs btn-outline-secondary btn-batch-metric" data-metric="all" style="padding: 1px 5px; font-size: 10px;" title="将所有已选点位开启全部 6 项指标">🌐全选指标</button>
          </div>
        `;
      }

      const toolbar = document.createElement("div");
      toolbar.style.cssText = "display: flex; flex-direction: column; padding: 6px 12px; background: rgba(0,0,0,0.3); border-bottom: 1px solid rgba(255,255,255,0.08); font-size: 11px; position: sticky; top: 0; z-index: 10;";
      toolbar.innerHTML = `
        <div style="display: flex; justify-content: space-between; align-items: center; width: 100%;">
          <div style="display: flex; gap: 8px; align-items: center;">
            <button type="button" class="btn btn-xs btn-secondary" id="btn-multi-select-all" title="勾选当前匹配的全部项">全选</button>
            <button type="button" class="btn btn-xs btn-secondary" id="btn-multi-clear-all" title="清空所有已勾选项">清空</button>
            <span style="color: var(--text-dim); margin-left: 4px;">已选: <strong style="color: #38bdf8;">${this._tempMultiChecked.size}</strong> / ${multiItems.length} 个${entityUnit}</span>
          </div>
          <button type="button" class="btn btn-xs btn-primary" id="btn-multi-confirm" style="font-weight: 600; padding: 2px 10px;">✔ 确认展示</button>
        </div>
        ${batchBarHtml}
      `;
      listEl.appendChild(toolbar);

      toolbar.querySelector("#btn-multi-select-all").onclick = (e) => {
        e.stopPropagation();
        multiItems.forEach(s => {
          this._tempMultiChecked.add(s.name);
          ["avg", "max", "min", "sum", "req", "fail"].forEach(m => this._tempMultiChecked.add(`${s.name} (${m})`));
        });
        this.renderSeriesDropdownOptions(true);
      };
      toolbar.querySelector("#btn-multi-clear-all").onclick = (e) => {
        e.stopPropagation();
        this._tempMultiChecked.clear();
        this.renderSeriesDropdownOptions(true);
      };
      toolbar.querySelector("#btn-multi-confirm").onclick = async (e) => {
        e.stopPropagation();
        if (isFilteredGroup) {
          this.activeChartState.filteredConfirmedSeries = new Set(this._tempMultiChecked);
        } else {
          this.activeChartState.allConfirmedSeries = new Set(this._tempMultiChecked);
        }

        // 检查所选点位是否已在 series 中，若缺失则毫秒级定向下推拉取
        const selectedTargets = new Set();
        this._tempMultiChecked.forEach(item => {
          const pt = item.replace(/\s*\([^)]*\)$/, "").trim();
          if (pt) selectedTargets.add(pt);
        });
        const existingTargets = new Set();
        (this.activeChartData?.series || []).forEach(s => {
          const pt = s.target || s.Target || (s.name ? s.name.replace(/\s*\([^)]*\)$/, "").trim() : "");
          if (pt) existingTargets.add(pt);
        });
        const missing = Array.from(selectedTargets).filter(pt => !existingTargets.has(pt));
        if (missing.length > 0) {
          const btnConfirm = toolbar.querySelector("#btn-multi-confirm");
          if (btnConfirm) btnConfirm.innerText = "⏳ 加载中...";
          await this.fetchTargetPoints(missing);
          if (btnConfirm) btnConfirm.innerText = "✔ 确认展示";
        }

        this.closeSeriesDropdown();
        this.renderChartSeriesSelector();
        this.renderChartLegends();
        this.drawChart();
      };

      if (isPumpMulti) {
        toolbar.querySelectorAll(".btn-batch-metric").forEach(bBtn => {
          bBtn.onclick = (e) => {
            e.stopPropagation();
            const preset = bBtn.dataset.metric;
            let targetMetrics = [];
            if (preset === "latency") targetMetrics = ["avg", "max"];
            else if (preset === "fault") targetMetrics = ["req", "fail"];
            else if (preset === "traffic") targetMetrics = ["req", "sum"];
            else targetMetrics = ["avg", "max", "min", "sum", "req", "fail"];

            const affectedTargets = new Set();
            multiItems.forEach(item => {
              if (this._tempMultiChecked.has(item.name)) {
                affectedTargets.add(item.name);
              } else {
                for (let m of ["avg", "max", "min", "sum", "req", "fail"]) {
                  if (this._tempMultiChecked.has(`${item.name} (${m})`)) {
                    affectedTargets.add(item.name);
                    break;
                  }
                }
              }
            });

            if (affectedTargets.size === 0) {
              multiItems.slice(0, 50).forEach(item => affectedTargets.add(item.name));
            }

            affectedTargets.forEach(tgt => {
              this._tempMultiChecked.delete(tgt);
              ["avg", "max", "min", "sum", "req", "fail"].forEach(m => {
                const key = `${tgt} (${m})`;
                if (targetMetrics.includes(m)) {
                  this._tempMultiChecked.add(key);
                } else {
                  this._tempMultiChecked.delete(key);
                }
              });
            });

            this.renderSeriesDropdownOptions(true);
          };
        });
      }

      if (multiItems.length === 0) {
        const emptyItem = document.createElement("div");
        emptyItem.className = "chart-select-option-empty";
        emptyItem.innerText = `未找到匹配 "${kw}" 的${entityUnit}`;
        listEl.appendChild(emptyItem);
        return;
      }

      const totalCount = multiItems.length;
      const displayLimit = this._seriesDropdownLimit || 120;
      const toRender = multiItems.slice(0, displayLimit);

      const metrics = ["avg", "max", "min", "sum", "req", "fail"];

      toRender.forEach(s => {
        const item = document.createElement("div");
        const isTargetChecked = this._tempMultiChecked.has(s.name);
        const checkedMetrics = isPump ? metrics.filter(m => this._tempMultiChecked.has(`${s.name} (${m})`) || isTargetChecked) : [];
        const isAnyChecked = isTargetChecked || checkedMetrics.length > 0;
        item.className = `chart-select-option ${isAnyChecked ? "selected" : ""}`;
        item.style.cursor = "pointer";
        item.style.display = "flex";
        item.style.justifyContent = "space-between";
        item.style.alignItems = "center";
        item.style.padding = "5px 12px";
        const color = this.getSeriesColor(s);

        // 点击行本体：切换该点位整体
        item.onclick = (e) => {
          e.stopPropagation();
          if (isTargetChecked || checkedMetrics.length > 0) {
            this._tempMultiChecked.delete(s.name);
            metrics.forEach(m => this._tempMultiChecked.delete(`${s.name} (${m})`));
          } else {
            this._tempMultiChecked.add(s.name);
            metrics.forEach(m => this._tempMultiChecked.add(`${s.name} (${m})`));
          }
          this.renderSeriesDropdownOptions(true);
        };

        let pillsHtml = "";
        if (isPump) {
          const metricPillColors = {
            "avg": "#0284c7",
            "max": "#f43f5e",
            "min": "#10b981",
            "sum": "#8b5cf6",
            "req": "#6366f1",
            "fail": "#ef4444"
          };
          pillsHtml = `<div class="pump-point-pills">`;
          metrics.forEach(m => {
            const key = `${s.name} (${m})`;
            const isPillActive = this._tempMultiChecked.has(key) || this._tempMultiChecked.has(s.name);
            const mColor = metricPillColors[m] || '#38bdf8';
            const pillColor = isPillActive ? mColor : 'rgba(255,255,255,0.45)';
            const pillBg = isPillActive ? `${mColor}33` : 'rgba(255,255,255,0.05)';
            const pillBorder = isPillActive ? `1px solid ${mColor}` : '1px solid rgba(255,255,255,0.12)';
            pillsHtml += `<button type="button" class="btn-pump-metric-pill" data-metric="${m}" style="background: ${pillBg}; border: ${pillBorder}; color: ${pillColor}; font-weight: ${isPillActive ? '700' : '400'};" title="切换展示 ${this.escape(s.name)} 的 ${m} 指标">${m}</button>`;
          });
          pillsHtml += `</div>`;
        }

        let countBadge = "";
        if (isPump && checkedMetrics.length > 0) {
          countBadge = `<span style="display: inline-block; background: rgba(56, 189, 248, 0.25); border: 1px solid rgba(56, 189, 248, 0.45); color: #38bdf8; font-size: 10px; padding: 0 5px; border-radius: 8px; font-weight: 600; margin-left: 6px; flex-shrink: 0;" title="已选 ${checkedMetrics.length} 个细分指标">${checkedMetrics.length}</span>`;
        } else if (isTargetChecked) {
          countBadge = `<span style="display: inline-block; background: rgba(34, 197, 94, 0.2); border: 1px solid rgba(34, 197, 94, 0.4); color: #4ade80; font-size: 10px; padding: 0 5px; border-radius: 8px; font-weight: 600; margin-left: 6px; flex-shrink: 0;" title="已选择全部指标">全</span>`;
        }

        item.innerHTML = `
          <div style="display: flex; align-items: center; gap: 8px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; flex: 1; min-width: 250px; padding-right: 12px;">
            <input type="checkbox" ${isAnyChecked ? "checked" : ""} style="cursor: pointer; pointer-events: none; margin: 0; flex-shrink: 0;">
            <span style="display: inline-block; width: 8px; height: 8px; border-radius: 2px; background: ${color}; flex-shrink: 0;"></span>
            <span style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-weight: ${isAnyChecked ? '600' : 'normal'}; color: ${isAnyChecked ? 'var(--primary)' : 'var(--text-main)'};" title="${this.escape(s.name)}">${this.escape(s.name)}</span>
            ${countBadge}
          </div>
          ${pillsHtml}
          ${!isPump ? `<span style="font-size: 11px; color: var(--text-dim); flex-shrink: 0;">${this.escape(s.unit || "")}</span>` : ''}
        `;

        if (isPump) {
          item.querySelectorAll(".btn-pump-metric-pill").forEach(pBtn => {
            pBtn.onclick = (e) => {
              e.stopPropagation();
              const m = pBtn.dataset.metric;
              const key = `${s.name} (${m})`;
              if (this._tempMultiChecked.has(s.name)) {
                this._tempMultiChecked.delete(s.name);
                metrics.forEach(otherM => {
                  if (otherM !== m) this._tempMultiChecked.add(`${s.name} (${otherM})`);
                });
              } else if (this._tempMultiChecked.has(key)) {
                this._tempMultiChecked.delete(key);
              } else {
                this._tempMultiChecked.add(key);
              }
              this.renderSeriesDropdownOptions(true);
            };
          });
        }

        listEl.appendChild(item);
      });

      if (totalCount > displayLimit) {
        const moreBtn = document.createElement("div");
        moreBtn.className = "chart-select-option-more";
        moreBtn.style.cssText = "text-align: center; cursor: pointer; padding: 7px 12px; color: #38bdf8; font-size: 11px; font-weight: 500; background: rgba(56, 189, 248, 0.08); border-top: 1px dashed rgba(56, 189, 248, 0.3);";
        moreBtn.innerText = `⬇️ 点击展开更多点位 (已显 ${toRender.length} / 共 ${totalCount})`;
        moreBtn.onclick = (e) => {
          e.stopPropagation();
          this._seriesDropdownLimit = (this._seriesDropdownLimit || 120) + 150;
          this.renderSeriesDropdownOptions(true);
        };
        listEl.appendChild(moreBtn);
      }

      listEl.onscroll = () => {
        if (listEl.scrollTop + listEl.clientHeight >= listEl.scrollHeight - 30) {
          const curLimit = this._seriesDropdownLimit || 120;
          if (curLimit < totalCount) {
            this._seriesDropdownLimit = curLimit + 150;
            this.renderSeriesDropdownOptions(true);
          }
        }
      };

      if (preserveScroll) {
        listEl.scrollTop = prevScrollTop;
      }
      return;
    }

    // 非多选分组：单选模式
    this._tempMultiChecked = null;

    // 若为 PUMP 模式，提取唯一的点位列表供单点下钻
    let singleItems = filtered;
    if (isPump) {
      const seenTargets = new Set();
      singleItems = [];
      filtered.forEach(s => {
        const t = s.target || s.Target || s.name;
        if (!seenTargets.has(t)) {
          seenTargets.add(t);
          singleItems.push({ name: t, target: t, unit: s.unit || "" });
        }
      });
    }

    // “展示全部指标/点位”选项
    if (!kw || "展示当前组全部指标".includes(kw) || "展示当前组全部点位".includes(kw) || "展示全部指标".includes(kw) || "展示全部点位".includes(kw) || "全部".includes(kw) || "all".includes(kw)) {
      const allItem = document.createElement("div");
      allItem.className = `chart-select-option ${currentVal === "__all__" ? "selected" : ""}`;
      allItem.onclick = () => this.selectChartSeries("__all__");
      allItem.innerHTML = `
        <span style="font-weight: 500;">${isDrilldown ? `展示${this.activeChartState.coreDrilldown || "单核"}全部${entityUnit}` : `展示当前组全部${entityUnit}`}</span>
        <span style="font-size: 11px; color: var(--text-dim);">${isPump ? singleItems.length : groupSeries.length} 个</span>
      `;
      listEl.appendChild(allItem);
    }

    if (singleItems.length === 0) {
      const emptyItem = document.createElement("div");
      emptyItem.className = "chart-select-option-empty";
      emptyItem.innerText = `未找到匹配 "${kw}" 的${isPump ? "打点点位" : "设备或系列"}`;
      listEl.appendChild(emptyItem);
      return;
    }

    const totalCount = singleItems.length;
    const displayLimit = this._seriesDropdownLimit || 100;
    const toRender = singleItems.slice(0, displayLimit);

    toRender.forEach(s => {
      const item = document.createElement("div");
      const isSel = (s.name === currentVal);
      item.className = `chart-select-option ${isSel ? "selected" : ""}`;
      const color = this.getSeriesColor(s);
      item.onclick = () => this.selectChartSeries(s.name);
      const subLabel = isPump ? "🔍 全指标剖析" : this.escape(s.unit || "");
      item.innerHTML = `
        <div style="display: flex; align-items: center; gap: 6px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;">
          <span style="display: inline-block; width: 8px; height: 8px; border-radius: 2px; background: ${color}; flex-shrink: 0;"></span>
          <span style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap;">${this.escape(s.name)}</span>
        </div>
        <span style="font-size: 10px; color: ${isPump ? '#38bdf8' : 'var(--text-dim)'}; flex-shrink: 0;">${subLabel}</span>
      `;
      listEl.appendChild(item);
    });

    if (totalCount > displayLimit) {
      const moreBtn = document.createElement("div");
      moreBtn.className = "chart-select-option-more";
      moreBtn.style.cssText = "text-align: center; cursor: pointer; padding: 7px 12px; color: #38bdf8; font-size: 11px; font-weight: 500; background: rgba(56, 189, 248, 0.08); border-top: 1px dashed rgba(56, 189, 248, 0.3);";
      moreBtn.innerText = `⬇️ 点击展开更多项 (已显 ${toRender.length} / 共 ${totalCount})`;
      moreBtn.onclick = (e) => {
        e.stopPropagation();
        this._seriesDropdownLimit = (this._seriesDropdownLimit || 100) + 150;
        this.renderSeriesDropdownOptions(true);
      };
      listEl.appendChild(moreBtn);
    }

    listEl.onscroll = () => {
      if (listEl.scrollTop + listEl.clientHeight >= listEl.scrollHeight - 30) {
        const curLimit = this._seriesDropdownLimit || 100;
        if (curLimit < totalCount) {
          this._seriesDropdownLimit = curLimit + 150;
          this.renderSeriesDropdownOptions(true);
        }
      }
    };

    if (preserveScroll) {
      listEl.scrollTop = prevScrollTop;
    }
  },

  toggleSeriesDropdown(e) {
    if (e) e.stopPropagation();
    const dropdown = document.getElementById("chart-series-dropdown");
    const trigger = document.getElementById("chart-series-trigger");
    if (!dropdown || !trigger) return;

    const isOpen = dropdown.classList.contains("open");
    if (isOpen) {
      this.closeSeriesDropdown();
    } else {
      const curGroup = this.activeChartState.currentGroup || "";
      const isFilteredGroup = curGroup.includes("过滤");
      const isDrilldown = !!this.activeChartState.coreDrilldown;
      const isPump = !!((this.activeChartData?.matched_file && this.activeChartData.matched_file.includes("pump")) ||
                        (this.activeChartState.ruleID && this.activeChartState.ruleID.includes("pump")) ||
                        (this.activeChartData?.groups && this.activeChartData.groups.some(g => g.is_user_defined || g.IsUserDefined)));
      const isAllGroup = curGroup === "__all__" || curGroup === "all" || curGroup.includes("全部");
      const isMultiSelectGroup = isFilteredGroup || (isPump && isAllGroup && !isDrilldown);

      if (isPump && isMultiSelectGroup) {
        dropdown.classList.add("wide-dropdown");
      } else {
        dropdown.classList.remove("wide-dropdown");
      }

      dropdown.classList.add("open");
      trigger.classList.add("active");

      // 视口边界智能纠偏：若展开 540px 超出窗口右侧，则自动右对齐，防止被浏览器视口遮挡
      const triggerRect = trigger.getBoundingClientRect();
      const expectedW = (isPump && isMultiSelectGroup) ? 540 : 280;
      if (triggerRect.left + expectedW > window.innerWidth - 12) {
        dropdown.style.left = "auto";
        dropdown.style.right = "0";
      } else {
        dropdown.style.left = "0";
        dropdown.style.right = "auto";
      }

      if (isFilteredGroup) {
        this._tempFilteredChecked = new Set(this.activeChartState.filteredConfirmedSeries || []);
      }
      const searchInput = document.getElementById("chart-series-search-input");
      if (searchInput) {
        searchInput.value = "";
        this._seriesDropdownLimit = 120;
        this.renderSeriesDropdownOptions();
        setTimeout(() => searchInput.focus(), 50);
      }
    }
  },

  closeSeriesDropdown() {
    const dropdown = document.getElementById("chart-series-dropdown");
    const trigger = document.getElementById("chart-series-trigger");
    if (dropdown) {
      dropdown.classList.remove("open");
      dropdown.style.left = "";
      dropdown.style.right = "";
    }
    if (trigger) trigger.classList.remove("active");
  },

  onSeriesSearchInput(e) {
    this._seriesDropdownLimit = 120;
    this.renderSeriesDropdownOptions();
  },

  selectChartSeries(seriesName) {
    this.activeChartState.selectedSeries = seriesName;
    this.activeChartState.currentAnomalyIdx = 0;
    this.unpinChartTooltip();

    // 更新 trigger 文本
    const triggerText = document.getElementById("chart-series-trigger-text");
    const groupSeries = this.getGroupAllSeries();
    const visibleSeries = this.getVisibleSeries();
    const isPump = (this.activeChartData?.matched_file && this.activeChartData.matched_file.includes("pump")) ||
                   (this.activeChartData?.script_rule_id && this.activeChartData.script_rule_id.includes("pump"));
    const entityUnit = isPump ? "点位" : "指标";
    if (triggerText) {
      if (seriesName === "__all__") {
        if (this.activeChartState.isTop5Focus) {
          triggerText.innerText = `聚焦 Top 5 峰值${entityUnit} (${visibleSeries.length}/${groupSeries.length})`;
        } else {
          triggerText.innerText = `展示当前组全部${entityUnit} (${groupSeries.length})`;
        }
      } else {
        triggerText.innerText = seriesName;
      }
    }

    // 同步隐藏 select 供其他模块读取
    const sel = document.getElementById("chart-series-filter");
    if (sel) sel.value = seriesName;

    // 关闭下拉弹层
    this.closeSeriesDropdown();

    // 重新渲染异常与图表
    this.renderChartAnomalies();
    this.drawChart();
  },

  onChartSeriesFilterChange() {
    const sel = document.getElementById("chart-series-filter");
    if (sel) {
      this.selectChartSeries(sel.value);
    }
  },

  isSeriesHidden(seriesName) {
    if (!seriesName) return false;
    return !!(this.activeChartState.hiddenSeries && this.activeChartState.hiddenSeries.has(seriesName));
  },

  toggleSeriesVisibility(seriesName) {
    if (!this.activeChartState.hiddenSeries) {
      this.activeChartState.hiddenSeries = new Set();
    }
    if (this.activeChartState.hiddenSeries.has(seriesName)) {
      this.activeChartState.hiddenSeries.delete(seriesName);
    } else {
      this.activeChartState.hiddenSeries.add(seriesName);
    }
    this.renderChartLegends();
    this.drawChart();
  },

  isolateSeries(seriesName) {
    if (!this.activeChartState.hiddenSeries) {
      this.activeChartState.hiddenSeries = new Set();
    }
    const visibleSeries = this.getVisibleSeries() || [];
    const otherSeries = visibleSeries.filter(s => s.name !== seriesName);
    const isAlreadySolo = otherSeries.length > 0 && 
      otherSeries.every(s => this.activeChartState.hiddenSeries.has(s.name)) && 
      !this.activeChartState.hiddenSeries.has(seriesName);

    if (isAlreadySolo) {
      // 已经处于孤立聚焦状态，再次触发恢复全部显示
      this.activeChartState.hiddenSeries.clear();
    } else {
      // 仅显示此项，隐藏其他所有项
      this.activeChartState.hiddenSeries.clear();
      otherSeries.forEach(s => this.activeChartState.hiddenSeries.add(s.name));
    }
    this.renderChartLegends();
    this.drawChart();
  },

  showAllSeries() {
    if (this.activeChartState.hiddenSeries) {
      this.activeChartState.hiddenSeries.clear();
    }
    this.renderChartLegends();
    this.drawChart();
  },

  prepareSeriesDimensions(seriesList, data) {
    if (!seriesList || seriesList.length === 0) return { avgDeltaSec: 1 };
    data = data || this.activeChartData;
    if (!data) return { avgDeltaSec: 1 };

    const isPumpChart = (data.matched_file && data.matched_file.includes("pump")) ||
                        (this.activeChartState.ruleID && this.activeChartState.ruleID.includes("pump")) ||
                        (data.groups && data.groups.some(g => g.is_user_defined));

    const ruleId = (data && data.script_rule_id) || this.activeChartState.ruleID;
    const rule = (this.chartScripts || []).find(r => r.id === ruleId);
    let matchedMapping = null;
    if (rule && rule.cluster_mappings && rule.cluster_mappings.length > 0) {
      const fileName = (data && data.matched_file) || "";
      matchedMapping = rule.cluster_mappings.find(m => m.file_pattern && this.chartPatternMatches(m.file_pattern, fileName, "i")) ||
                       rule.cluster_mappings.find(m => !m.file_pattern) || null;
    }

    const latPatStr = matchedMapping?.latency_point_pattern || "";
    const bwPatStr = matchedMapping?.bandwidth_point_pattern || "";
    const qpsPatStr = matchedMapping?.qps_point_pattern || "";
    const latUnit = matchedMapping?.latency_unit || "ms";

    // 计算采样时间差 Δt (秒)，用于累加值折算为每秒速率
    let avgDeltaSec = 1;
    const xPoints = data.x_axis ? data.x_axis.data : null;
    if (xPoints && xPoints.length >= 2) {
      const t0 = new Date(xPoints[0]).getTime() || 0;
      const t1 = new Date(xPoints[1]).getTime() || 0;
      if (t1 > t0) {
        avgDeltaSec = Math.max(0.1, (t1 - t0) / 1000);
      }
    }

    let maxBwRate = 0;
    seriesList.forEach(s => {
      const target = s.target || s.Target || s.name || "";
      const metric = (s.metric || s.Metric || "").toLowerCase();
      s._dim = "generic";
      s._displayUnit = (s.unit && s.unit !== "val") ? s.unit : "";
      s._axisTitle = s._displayUnit ? `数值 (${s._displayUnit})` : "数值";
      s._rateDivisor = 1;
      s._isBwRate = false;
      s._isQpsRate = false;
      s._isLatency = false;
      s._multiplier = 1.0;

      if (isPumpChart) {
        if (metric === "avg" || metric === "max" || metric === "min") {
          s._dim = "latency";
          s._isLatency = true;
          if (latUnit === "us") {
            s._multiplier = 0.001;
            s._displayUnit = "ms";
            s._axisTitle = "时延 (ms)";
            s.unit = "ms";
          } else if (latUnit === "us_raw") {
            s._multiplier = 1.0;
            s._displayUnit = "us";
            s._axisTitle = "时延 (us)";
            s.unit = "us";
          } else if (latUnit === "s") {
            s._multiplier = 1000.0;
            s._displayUnit = "ms";
            s._axisTitle = "时延 (ms)";
            s.unit = "ms";
          } else {
            // 默认为 ms
            s._multiplier = 1.0;
            s._displayUnit = "ms";
            s._axisTitle = "时延 (ms)";
            s.unit = "ms";
          }
        } else if (metric === "req") {
          s._dim = "qps";
          s._isQpsRate = true;
          s._displayUnit = "ops";
          s._axisTitle = "请求量 (ops)";
        } else if (metric === "fail") {
          s._dim = "fail";
          s._displayUnit = "次";
          s._axisTitle = "失败数 (次)";
        } else if (metric === "sum") {
          s._dim = "sum";
          s._displayUnit = "总值";
          s._axisTitle = "累计量";
        }
      } else if (latPatStr && this.chartPatternMatches(latPatStr, target, "i")) {
        if (!metric || metric === "avg" || metric === "max" || metric === "min" || metric === "val") {
          s._dim = "latency";
          s._isLatency = true;
          if (latUnit === "us") {
            s._multiplier = 0.001;
            s._displayUnit = "ms";
            s._axisTitle = "时延 (ms)";
            s.unit = "ms";
          } else if (latUnit === "us_raw") {
            s._multiplier = 1.0;
            s._displayUnit = "us";
            s._axisTitle = "时延 (us)";
            s.unit = "us";
          } else if (latUnit === "s") {
            s._multiplier = 1000.0;
            s._displayUnit = "ms";
            s._axisTitle = "时延 (ms)";
            s.unit = "ms";
          } else {
            s._multiplier = 1.0;
            s._displayUnit = "ms";
            s._axisTitle = "时延 (ms)";
            s.unit = "ms";
          }
        }
      } else if (bwPatStr && this.chartPatternMatches(bwPatStr, target, "i") && metric === "sum") {
        s._dim = "bandwidth";
        s._isBwRate = true;
        const arr = s.Data || s.data || [];
        arr.forEach(v => {
          if (typeof v === "number") {
            const r = v / avgDeltaSec;
            if (r > maxBwRate) maxBwRate = r;
          }
        });
      } else if (qpsPatStr && this.chartPatternMatches(qpsPatStr, target, "i") && metric === "req") {
        s._dim = "qps";
        s._isQpsRate = true;
        s._displayUnit = "ops/s";
        s._axisTitle = "请求数 (ops/s)";
      }
    });

    // 为带宽指标选择统一阶梯单位 (B/s, KB/s, MB/s, GB/s)
    let bwUnit = "B/s";
    let bwDivisor = 1;
    if (maxBwRate >= 1024 * 1024 * 1024) {
      bwUnit = "GB/s";
      bwDivisor = 1024 * 1024 * 1024;
    } else if (maxBwRate >= 1024 * 1024) {
      bwUnit = "MB/s";
      bwDivisor = 1024 * 1024;
    } else if (maxBwRate >= 1024) {
      bwUnit = "KB/s";
      bwDivisor = 1024;
    }

    seriesList.forEach(s => {
      if (s._isBwRate) {
        s._displayUnit = bwUnit;
        s._axisTitle = `带宽 (${bwUnit})`;
        s._rateDivisor = bwDivisor;
      }
    });

    return { avgDeltaSec, bwUnit, bwDivisor };
  },

  renderChartLegends() {
    const container = document.getElementById("chart-legend-container");
    if (!container) return;
    container.innerHTML = "";
    const visibleSeries = this.getVisibleSeries();
    if (!visibleSeries || visibleSeries.length === 0) return;
    this.prepareSeriesDimensions(visibleSeries);
    this.resolveVisibleSeriesColors(visibleSeries);

    const hasHidden = this.activeChartState.hiddenSeries && this.activeChartState.hiddenSeries.size > 0;
    if (hasHidden) {
      const showAllBtn = document.createElement("button");
      showAllBtn.className = "btn-secondary";
      showAllBtn.style.padding = "1px 7px";
      showAllBtn.style.fontSize = "10.5px";
      showAllBtn.style.height = "20px";
      showAllBtn.style.lineHeight = "16px";
      showAllBtn.style.marginRight = "6px";
      showAllBtn.style.cursor = "pointer";
      showAllBtn.style.borderRadius = "3px";
      showAllBtn.style.border = "1px solid var(--accent-color, #38bdf8)";
      showAllBtn.style.color = "var(--accent-color, #38bdf8)";
      showAllBtn.style.background = "rgba(56, 189, 248, 0.15)";
      showAllBtn.style.whiteSpace = "nowrap";
      showAllBtn.style.flexShrink = "0";
      showAllBtn.title = `当前已临时隐藏 ${this.activeChartState.hiddenSeries.size} 条折线，点击恢复全部显示`;
      showAllBtn.innerHTML = `👁️ 全部显示 (${this.activeChartState.hiddenSeries.size}项隐藏)`;
      showAllBtn.onclick = () => this.showAllSeries();
      container.appendChild(showAllBtn);
    }

    const maxLegend = 40;
    const displayList = visibleSeries.slice(0, maxLegend);

    displayList.forEach(s => {
      const isHidden = this.isSeriesHidden(s.name);
      const color = this.getSeriesColor(s);
      const item = document.createElement("div");
      item.className = `chart-legend-pill ${isHidden ? 'hidden-series' : ''}`;
      item.title = isHidden 
        ? `【已隐藏】单击重新显示 ${s.name} (Alt+单击孤立聚焦)`
        : `【显示中】单击临时隐藏 ${s.name} (Alt+单击孤立聚焦)`;

      item.onclick = (e) => {
        if (e.altKey || e.shiftKey) {
          this.isolateSeries(s.name);
        } else {
          this.toggleSeriesVisibility(s.name);
        }
      };
      item.ondblclick = (e) => {
        e.preventDefault();
        this.isolateSeries(s.name);
      };

      const dotHtml = isHidden
        ? `<span class="legend-dot" style="border: 1.5px solid ${color}; background: transparent;"></span>`
        : `<span class="legend-dot" style="background: ${color}; box-shadow: 0 0 4px ${color}88;"></span>`;

      const dispUnit = s._displayUnit || (s.unit && s.unit !== "val" ? s.unit : "");
      const unitHtml = (dispUnit && dispUnit.trim()) ? `<span class="legend-unit">(${this.escape(dispUnit)})</span>` : "";

      item.innerHTML = `
        ${dotHtml}
        <span class="legend-text">${this.escape(s.name)}</span>
        ${unitHtml}
      `;
      container.appendChild(item);
    });

    if (visibleSeries.length > maxLegend) {
      const moreTip = document.createElement("span");
      moreTip.style.color = "var(--text-dim)";
      moreTip.style.fontSize = "10.5px";
      moreTip.style.lineHeight = "20px";
      moreTip.style.whiteSpace = "nowrap";
      moreTip.innerText = `...等共 ${visibleSeries.length} 个 (可滚动查看)`;
      container.appendChild(moreTip);
    }
  },

  renderChartTimeRangeControls(data) {
    const state = this.activeChartState;
    if (!data) return;

    // 1. 记录并展示全景时间范围
    const xData = data.x_axis && data.x_axis.data ? data.x_axis.data : [];
    if (!state.isZoomed && xData.length > 0) {
      state.fullStartTime = data.start_time || xData[0];
      state.fullEndTime = data.end_time || xData[xData.length - 1];
    }
    const fullSpanEl = document.getElementById("chart-time-full-span");
    if (fullSpanEl) {
      fullSpanEl.innerText = `全景范围: ${state.fullStartTime || "--"} ~ ${state.fullEndTime || "--"}`;
    }

    const startInp = document.getElementById("chart-time-start-input");
    const endInp = document.getElementById("chart-time-end-input");
    const hintSpan = document.getElementById("chart-time-range-hint");

    // 默认在输入框中填入全景起始和结束时间；若处于局部聚焦，则填入聚焦的时间段
    if (startInp && !startInp.matches(":focus")) {
      startInp.value = state.startTime || state.fullStartTime || "";
      startInp.placeholder = state.fullStartTime || "YYYY-MM-DD HH:mm:ss";
    }
    if (endInp && !endInp.matches(":focus")) {
      endInp.value = state.endTime || state.fullEndTime || "";
      endInp.placeholder = state.fullEndTime || "YYYY-MM-DD HH:mm:ss";
    }

    if (hintSpan && (!hintSpan.innerText || hintSpan.innerText.includes("全景") || hintSpan.innerText.includes("聚焦"))) {
      if (state.isZoomed && state.startTime && state.endTime) {
        hintSpan.style.color = "#38bdf8";
        hintSpan.innerText = `当前聚焦: ${state.startTime} ~ ${state.endTime}`;
      } else {
        hintSpan.style.color = "var(--text-dim)";
        hintSpan.innerText = "已默认填入全景时间，支持直接编辑年月日时分秒";
      }
    }
  },

  onTimeRangeInputChanged() {
    const startInp = document.getElementById("chart-time-start-input");
    const endInp = document.getElementById("chart-time-end-input");
    const hintSpan = document.getElementById("chart-time-range-hint");
    if (startInp) startInp.style.borderColor = "";
    if (endInp) endInp.style.borderColor = "";
    if (hintSpan) {
      hintSpan.style.color = "var(--text-dim)";
      hintSpan.innerText = "按回车键或点击「确定」应用指定时间段";
    }
  },

  normalizeChartTimeString(val, defaultDatePrefix) {
    if (!val) return "";
    let s = val.trim().replace(/\//g, "-");
    // 剥离可能附加的括号备注
    if (s.includes("(") || s.includes("（")) {
      s = s.replace(/[\(（].*?[\)）]/g, "").trim();
    }
    // 1. 纯时分秒格式: "HH:mm" 或 "HH:mm:ss" 或 "H:m:s"
    if (/^\d{1,2}:\d{1,2}(:\d{1,2})?$/.test(s)) {
      const parts = s.split(":");
      const hh = parts[0].padStart(2, "0");
      const mm = parts[1].padStart(2, "0");
      const ss = parts[2] ? parts[2].padStart(2, "0") : "00";
      const timeStr = `${hh}:${mm}:${ss}`;
      if (defaultDatePrefix) return `${defaultDatePrefix} ${timeStr}`;
      return timeStr;
    }
    // 2. 年月日 + 时分秒: "YYYY-M-D H:m(:s)?"
    if (/^\d{4}-\d{1,2}-\d{1,2}\s+\d{1,2}:\d{1,2}(:\d{1,2})?$/.test(s)) {
      const [d, t] = s.split(/\s+/);
      const dParts = d.split("-");
      const y = dParts[0];
      const m = dParts[1].padStart(2, "0");
      const day = dParts[2].padStart(2, "0");
      const tParts = t.split(":");
      const hh = tParts[0].padStart(2, "0");
      const mm = tParts[1].padStart(2, "0");
      const ss = tParts[2] ? tParts[2].padStart(2, "0") : "00";
      return `${y}-${m}-${day} ${hh}:${mm}:${ss}`;
    }
    // 3. 仅年月日: "YYYY-M-D"
    if (/^\d{4}-\d{1,2}-\d{1,2}$/.test(s)) {
      const dParts = s.split("-");
      const y = dParts[0];
      const m = dParts[1].padStart(2, "0");
      const day = dParts[2].padStart(2, "0");
      return `${y}-${m}-${day} 00:00:00`;
    }
    return s;
  },

  async applyCustomTimeRange() {
    const state = this.activeChartState;
    const startInp = document.getElementById("chart-time-start-input");
    const endInp = document.getElementById("chart-time-end-input");
    const hintSpan = document.getElementById("chart-time-range-hint");

    if (!startInp || !endInp) return;

    let datePrefix = "";
    if (state.fullStartTime && state.fullStartTime.includes(" ")) {
      datePrefix = state.fullStartTime.split(" ")[0];
    }

    let sVal = this.normalizeChartTimeString(startInp.value, datePrefix);
    let eVal = this.normalizeChartTimeString(endInp.value, datePrefix);

    // 1. 均为空时报错提示
    if (!sVal && !eVal) {
      if (hintSpan) {
        hintSpan.style.color = "#f87171";
        hintSpan.innerText = "⚠️ 请输入起始或结束时间 (格式: YYYY-MM-DD HH:mm:ss)";
      }
      startInp.focus();
      return;
    }

    // 2. 缺省补齐为全景极值
    const minTime = state.fullStartTime || "";
    const maxTime = state.fullEndTime || "";

    if (!sVal && minTime) sVal = minTime;
    if (!eVal && maxTime) eVal = maxTime;

    // 3. 校验时间格式合法性 (检测非法日期)
    const isValidTimeFormat = (str) => {
      if (!str) return false;
      const parseTarget = str.includes(" ") ? str.replace(/-/g, "/") : `2000/01/01 ${str}`;
      const t = Date.parse(parseTarget);
      return !isNaN(t);
    };

    if (!isValidTimeFormat(sVal)) {
      if (hintSpan) {
        hintSpan.style.color = "#f87171";
        hintSpan.innerText = "❌ 起始时间格式无效，请输入正确的年月日时分秒 (如 2026-09-16 10:00:00)";
      }
      startInp.style.borderColor = "#ef4444";
      startInp.focus();
      return;
    }
    if (!isValidTimeFormat(eVal)) {
      if (hintSpan) {
        hintSpan.style.color = "#f87171";
        hintSpan.innerText = "❌ 结束时间格式无效，请输入正确的年月日时分秒 (如 2026-09-16 10:00:00)";
      }
      endInp.style.borderColor = "#ef4444";
      endInp.focus();
      return;
    }

    let isOutOfBounds = false;
    let boundCorrectionMsg = [];

    // 4. 越界自动检测与纠偏处理
    if (minTime && sVal < minTime) {
      isOutOfBounds = true;
      boundCorrectionMsg.push(`起始早于全景最早(${minTime})，已自动对齐`);
      sVal = minTime;
    }
    if (maxTime && sVal > maxTime) {
      if (hintSpan) {
        hintSpan.style.color = "#f87171";
        hintSpan.innerText = `❌ 起始时间超出日志最晚采样点 (${maxTime})`;
      }
      startInp.style.borderColor = "#ef4444";
      startInp.focus();
      return;
    }

    if (maxTime && eVal > maxTime) {
      isOutOfBounds = true;
      boundCorrectionMsg.push(`结束晚于全景最晚(${maxTime})，已自动对齐`);
      eVal = maxTime;
    }
    if (minTime && eVal < minTime) {
      if (hintSpan) {
        hintSpan.style.color = "#f87171";
        hintSpan.innerText = `❌ 结束时间早于日志最早采样点 (${minTime})`;
      }
      endInp.style.borderColor = "#ef4444";
      endInp.focus();
      return;
    }

    // 5. 起始结束相对大小检测
    if (sVal >= eVal) {
      if (hintSpan) {
        hintSpan.style.color = "#f87171";
        hintSpan.innerText = "❌ 起始时间必须早于结束时间！";
      }
      startInp.style.borderColor = "#ef4444";
      endInp.style.borderColor = "#ef4444";
      startInp.focus();
      return;
    }

    // 纠偏与标准化后的值回写输入框
    startInp.value = sVal;
    endInp.value = eVal;
    startInp.style.borderColor = "";
    endInp.style.borderColor = "";

    // 若输入的时间段与全景完全重合，则视为全景
    if (minTime && maxTime && sVal === minTime && eVal === maxTime) {
      state.startTime = null;
      state.endTime = null;
      state.isZoomed = false;
      if (hintSpan) {
        hintSpan.style.color = "var(--text-dim)";
        hintSpan.innerText = "当前为全景完整时间段";
      }
      const btnReset = document.getElementById("btn-chart-reset-zoom");
      if (btnReset) btnReset.style.display = "none";
    } else {
      if (hintSpan) {
        if (isOutOfBounds) {
          hintSpan.style.color = "#fbbf24";
          hintSpan.innerText = `⚡ ${boundCorrectionMsg.join("；")}`;
        } else {
          hintSpan.style.color = "#34d399";
          hintSpan.innerText = `✔ 参数校验通过，正在加载 ${sVal} ~ ${eVal}...`;
        }
      }
      state.startTime = sVal;
      state.endTime = eVal;
      state.isZoomed = true;
      const btnReset = document.getElementById("btn-chart-reset-zoom");
      if (btnReset) btnReset.style.display = "inline-block";
    }

    state.hoverIndex = -1;
    state.currentAnomalyIdx = 0;

    const bubble = document.getElementById("chart-tooltip-bubble");
    if (bubble) bubble.style.display = "none";

    const resBadge = document.getElementById("chart-resolution-badge");
    if (resBadge) {
      resBadge.className = "badge badge-muted";
      resBadge.innerText = state.isZoomed ? "⚡ 正在加载指定时间段数据..." : "⚡ 正在加载全景数据...";
    }

    // 触发图表重新加载高精度窗口（保持当前分组不变）
    await this.fetchAndRenderChart();
  },

  renderChartAnomalies() {
    const container = document.getElementById("chart-anomalies-container");
    const countSpan = document.getElementById("chart-anomalies-count");
    const chipsBox = document.getElementById("chart-anomalies-chips");
    const desc = document.getElementById("chart-current-anomaly-desc");
    if (!container || !chipsBox) return;

    const list = this.getActiveAnomalies();

    if (!list || list.length === 0) {
      const sel = this.activeChartState.selectedSeries;
      if (sel && sel !== "__all__") {
        container.style.display = "block";
        countSpan.innerText = "0";
        if (desc) {
          desc.innerHTML = `<span style="color:var(--text-dim);">当前指标 <strong>${this.escape(sel)}</strong> 暂无突变告警</span>`;
        }
        chipsBox.innerHTML = "";
      } else {
        container.style.display = "none";
        chipsBox.innerHTML = "";
      }
      return;
    }

    container.style.display = "block";
    const critCount = list.filter(a => a.severity === "CRITICAL").length;
    const rawTotal = (this.activeChartData && this.activeChartData.anomalies) ? this.activeChartData.anomalies.length : list.length;
    if (rawTotal > 100 && list.length === 100) {
      countSpan.innerHTML = `<strong>100</strong> 处 <span style="font-weight:normal;font-size:11px;color:var(--text-dim);">(精选变化 Top 100，共 ${rawTotal} 处)</span>`;
    } else {
      countSpan.innerText = critCount > 0 ? `${list.length} (含 ${critCount} 处极高危)` : `${list.length}`;
    }
    chipsBox.innerHTML = "";
    this.activeChartState.currentAnomalyIdx = 0;
    this.activeChartState.hoverIndex = -1;
    this.unpinChartTooltip();

    this.updateCurrentAnomalyDisplay();

    const maxChips = 30;
    const renderChips = (renderAll = false) => {
      chipsBox.innerHTML = "";
      const displayList = renderAll ? list : list.slice(0, maxChips);

      displayList.forEach((a, idx) => {
        const chip = document.createElement("div");
        chip.className = `badge ${a.severity === "CRITICAL" ? "badge-danger" : "badge-warning"}`;
        chip.id = `chart-anomaly-chip-${idx}`;
        chip.style.cursor = "pointer";
        chip.style.padding = "4px 8px";
        chip.style.display = "inline-flex";
        chip.style.alignItems = "center";
        chip.style.gap = "4px";
        chip.title = a.reason || "点击平滑聚焦到此突变时刻";
        chip.onclick = () => this.focusAnomaly(idx);

        chip.innerHTML = `
          <span>${a.severity === "CRITICAL" ? "🔴" : "🟠"}</span>
          <span><strong style="color:#38bdf8;">TOP #${idx + 1}</strong> ${this.escape(a.time)}: <strong>${this.escape(a.metric)}</strong> (${typeof a.value === "number" ? a.value.toFixed(1) : a.value})</span>
        `;
        chipsBox.appendChild(chip);
      });

      if (!renderAll && list.length > maxChips) {
        const moreBtn = document.createElement("button");
        moreBtn.type = "button";
        moreBtn.className = "btn btn-secondary btn-xs";
        moreBtn.style.padding = "2px 8px";
        moreBtn.style.fontSize = "11px";
        moreBtn.innerText = `展开全部 (${list.length} 处) ▾`;
        moreBtn.onclick = (e) => {
          e.stopPropagation();
          renderChips(true);
        };
        chipsBox.appendChild(moreBtn);
      }
    };

    renderChips(false);
  },

  updateCurrentAnomalyDisplay() {
    const anomalies = this.getActiveAnomalies();
    const desc = document.getElementById("chart-current-anomaly-desc");
    if (!desc) return;

    if (!anomalies || anomalies.length === 0) {
      desc.innerHTML = `<span style="color:var(--text-dim);">当前指标暂无突变告警</span>`;
      return;
    }

    const idx = Math.min(this.activeChartState.currentAnomalyIdx || 0, anomalies.length - 1);
    this.activeChartState.currentAnomalyIdx = idx;
    const a = anomalies[idx];
    if (!a) return;

    const valStr = typeof a.value === "number" ? a.value.toFixed(1) : a.value;
    desc.innerHTML = `<span style="color:#38bdf8;">[TOP #${idx + 1}/${anomalies.length}]</span> ${this.escape(a.time)} &bull; <strong style="color:${a.severity==='CRITICAL'?'#ef4444':'#f59e0b'};">${this.escape(a.metric)}: ${valStr}</strong> &bull; <span style="color:var(--text-dim);">${this.escape(a.reason || '突变')}</span>`;

    // 仅在抽屉展开时更新芯片列表，避免全景模式下不必要的批量 DOM 操作
    const chipsBox = document.getElementById("chart-anomalies-chips");
    if (chipsBox && chipsBox.style.display !== "none") {
      const badges = chipsBox.querySelectorAll(".badge");
      badges.forEach((el, i) => {
        if (i === idx) {
          el.style.boxShadow = "0 0 0 2px #38bdf8";
          el.style.filter = "brightness(1.2)";
          if (el.scrollIntoView) {
            el.scrollIntoView({ block: "nearest", inline: "nearest" });
          }
        } else {
          el.style.boxShadow = "none";
          el.style.filter = "none";
        }
      });
    }
  },

  navPrevAnomaly() {
    const anomalies = this.getActiveAnomalies();
    if (!anomalies || anomalies.length === 0) return;
    let idx = this.activeChartState.currentAnomalyIdx - 1;
    if (idx < 0) idx = anomalies.length - 1;
    this.focusAnomaly(idx);
  },

  navNextAnomaly() {
    const anomalies = this.getActiveAnomalies();
    if (!anomalies || anomalies.length === 0) return;
    let idx = this.activeChartState.currentAnomalyIdx + 1;
    if (idx >= anomalies.length) idx = 0;
    this.focusAnomaly(idx);
  },

  focusAnomaly(anomalyIdx) {
    const anomalies = this.getActiveAnomalies();
    if (!anomalies || !anomalies[anomalyIdx]) return;
    const a = anomalies[anomalyIdx];
    this.activeChartState.currentAnomalyIdx = anomalyIdx;
    this.activeChartState.hoverIndex = a.index;

    this.updateCurrentAnomalyDisplay();

    // 弹出气泡定位
    this.showAnomalyTooltip(a);

    // 毫秒级性能交互：聚焦切换时仅重绘轻量级 Overlay 交互层，绝对不重绘耗时庞大的 BaseChart 全景折线
    if (!this.chartLayout) {
      this.drawChart();
    } else {
      this.drawOverlayChart();
    }
  },

  showAnomalyTooltip(a) {
    const bubble = document.getElementById("chart-tooltip-bubble");
    if (!bubble) return;
    bubble.style.display = "block";

    // 动态定位到当前突变点位上方，防止全景模式下固定偏左遮挡
    const layout = this.chartLayout;
    if (layout && typeof a.index === "number" && a.index >= 0 && layout.pointsCount > 1) {
      const xPos = layout.padding.left + (a.index / (layout.pointsCount - 1)) * layout.plotW;
      this.updateTooltipPosition(xPos);
    } else {
      bubble.style.transform = "translate3d(40px, 60px, 0)";
    }

    const tInfo = this.formatChartXAxisTime(a.time);
    const anomTime = (tInfo && tInfo.full) ? tInfo.full : (a.time || "");
    document.getElementById("chart-tooltip-time").innerText = `突变时刻: ${anomTime}`;
    const valStr = typeof a.value === "number" ? a.value.toFixed(1) : a.value;
    document.getElementById("chart-tooltip-metrics").innerHTML = `
      <div style="font-weight:600; color:#f87171;">${this.escape(a.metric)}: ${valStr}</div>
    `;

    const anomDiv = document.getElementById("chart-tooltip-anomaly");
    anomDiv.style.display = "block";
    anomDiv.innerText = a.reason || "检测到剧烈突变波动";

    const jumpBtn = document.getElementById("chart-tooltip-jump-btn");
    if (a) {
      jumpBtn.style.display = "block";
      jumpBtn.dataset.line = a.line_number || "";
      jumpBtn.dataset.time = a.time || "";
      jumpBtn.dataset.core = a.target || this.activeChartState.coreDrilldown || (a.metric ? a.metric.split(" ")[0] : "");
    } else {
      jumpBtn.style.display = "none";
    }
  },

  jumpFromChartToLogLine() {
    const jumpBtn = document.getElementById("chart-tooltip-jump-btn");
    const line = parseInt(jumpBtn?.dataset?.line) || 0;
    const time = jumpBtn?.dataset?.time || "";
    const core = jumpBtn?.dataset?.core || this.activeChartState.coreDrilldown || "";
    if (!this.activeChartState.filePath || !this.activeChartState.archiveID) return;

    const archiveID = this.activeChartState.archiveID;
    const filePath = this.activeChartState.filePath;
    const timeFmt = this.activeChartData?.time_format || "";
    
    // 智能格式化时间关键词 (支持 12h/24h 自动对齐)
    const kw = line > 0 ? "" : this.formatJumpTimeKeyword(time, timeFmt);

    this.closeModal("modal-chart-view");

    const browserModal = document.getElementById("modal-file-browser");
    if (browserModal && browserModal.classList.contains("active") && this.currentViewingArchiveID === archiveID) {
      this.ensureParentDirsExpanded(filePath);
      this.renderFileTree(archiveID, this.browserFiles, this.currentTreeFilter);
      this.loadFileContent(archiveID, filePath, 0, line, kw, 1, 500, core);
    } else {
      this.openViewerAndJump(archiveID, filePath, line, kw, core);
    }
  },

  resetChartZoom() {
    this.activeChartState.startTime = "";
    this.activeChartState.endTime = "";
    this.activeChartState.isZoomed = false;
    this.activeChartState.currentAnomalyIdx = 0;
    this.unpinChartTooltip();
    const btnReset = document.getElementById("btn-chart-reset-zoom");
    if (btnReset) btnReset.style.display = "none";

    const startInp = document.getElementById("chart-time-start-input");
    const endInp = document.getElementById("chart-time-end-input");
    const hintSpan = document.getElementById("chart-time-range-hint");
    if (startInp) {
      startInp.value = this.activeChartState.fullStartTime || "";
      startInp.style.borderColor = "";
    }
    if (endInp) {
      endInp.value = this.activeChartState.fullEndTime || "";
      endInp.style.borderColor = "";
    }
    if (hintSpan) {
      hintSpan.style.color = "var(--text-dim)";
      hintSpan.innerText = "已恢复全景时间段，支持直接编辑年月日时分秒";
    }

    const resBadge = document.getElementById("chart-resolution-badge");
    if (resBadge) {
      resBadge.className = "badge badge-muted";
      resBadge.innerText = "⚡ 正在还原全时间段数据...";
    }

    // 保持当前分组不变，重新拉取/渲染全时间段数据
    this.fetchAndRenderChart();
  },

  // ================= 原生 Canvas 高性能时序绘制引擎 =================

  toggleChartTooltipPin() {
    this.activeChartState.isTooltipPinned = !this.activeChartState.isTooltipPinned;
    const bubble = document.getElementById("chart-tooltip-bubble");
    const pinBtn = document.getElementById("chart-tooltip-pin-btn");
    const closeBtn = document.getElementById("chart-tooltip-close-btn");
    if (!bubble) return;

    if (this.activeChartState.isTooltipPinned) {
      bubble.classList.add("chart-tooltip-pinned");
      if (pinBtn) pinBtn.innerText = "📌 已固定";
      if (closeBtn) closeBtn.style.display = "inline-block";
    } else {
      bubble.classList.remove("chart-tooltip-pinned");
      if (pinBtn) pinBtn.innerText = "📌 锁定";
      if (closeBtn) closeBtn.style.display = "none";
    }
  },

  unpinChartTooltip() {
    clearTimeout(this.activeChartState.tooltipHideTimer);
    this.activeChartState.isTooltipPinned = false;
    this.activeChartState.isHoveringBubble = false;
    this.activeChartState.hoverIndex = -1;
    this.activeChartState.locatedTimeIndex = -1;
    this.activeChartState.targetTime = "";
    this.activeChartState.tooltipFilterKeyword = "";
    const searchInp = document.getElementById("chart-tooltip-search-input");
    if (searchInp) searchInp.value = "";
    const searchBox = document.getElementById("chart-tooltip-search-box");
    if (searchBox) searchBox.style.display = "none";
    const bubble = document.getElementById("chart-tooltip-bubble");
    const pinBtn = document.getElementById("chart-tooltip-pin-btn");
    const closeBtn = document.getElementById("chart-tooltip-close-btn");
    if (bubble) {
      bubble.classList.remove("chart-tooltip-pinned");
      bubble.style.display = "none";
    }
    if (pinBtn) pinBtn.innerText = "📌 锁定";
    if (closeBtn) closeBtn.style.display = "none";
    this.scheduleOverlayRender();
  },

  scheduleTooltipHide(delayMs = 250) {
    if (this.activeChartState.isTooltipPinned) return;
    clearTimeout(this.activeChartState.tooltipHideTimer);
    this.activeChartState.tooltipHideTimer = setTimeout(() => {
      if (this.activeChartState.isTooltipPinned || this.activeChartState.isHoveringBubble) return;
      this.activeChartState.hoverIndex = -1;
      const bubble = document.getElementById("chart-tooltip-bubble");
      if (bubble) bubble.style.display = "none";
      this.scheduleOverlayRender();
    }, delayMs);
  },

  toggleTooltipExpand(e) {
    if (e) {
      e.stopPropagation();
      e.preventDefault();
    }
    this.activeChartState.isTooltipExpanded = !this.activeChartState.isTooltipExpanded;
    // 展开更多指标时自动锁定气泡，防止长内容由于鼠标移出瞬间关闭
    if (this.activeChartState.isTooltipExpanded && !this.activeChartState.isTooltipPinned) {
      this.toggleChartTooltipPin();
    }
    if (this.activeChartState.hoverIndex >= 0) {
      this.renderHoverTooltip(this.activeChartState.hoverIndex);
    }
  },

  onTooltipFilterChange(val) {
    this.activeChartState.tooltipFilterKeyword = (val || "").trim().toLowerCase();
    if (this.activeChartState.hoverIndex >= 0) {
      this.renderHoverTooltip(this.activeChartState.hoverIndex);
    }
  },

  initChartCanvas() {
    const canvas = document.getElementById("chart-canvas");
    if (!canvas) return;
    if (canvas.dataset.initialized) return;
    canvas.dataset.initialized = "true";

    // 绑定气泡鼠标滑入/滑出安全区交互
    const bubble = document.getElementById("chart-tooltip-bubble");
    if (bubble && !bubble.dataset.hoverBound) {
      bubble.dataset.hoverBound = "true";
      bubble.addEventListener("mouseenter", () => {
        clearTimeout(this.activeChartState.tooltipHideTimer);
        this.activeChartState.isHoveringBubble = true;
      });
      bubble.addEventListener("mouseleave", () => {
        this.activeChartState.isHoveringBubble = false;
        if (!this.activeChartState.isTooltipPinned) {
          this.scheduleTooltipHide(200);
        }
      });
    }

    let isBrushing = false;
    let startX = 0;
    let isClickDrag = false;

    canvas.addEventListener("mousedown", (e) => {
      const rect = canvas.getBoundingClientRect();
      startX = e.clientX - rect.left;
      isBrushing = true;
      isClickDrag = false;
      this.activeChartState.brushStart = startX;
      this.activeChartState.brushEnd = startX;
      this.scheduleOverlayRender();
    });

    canvas.addEventListener("mousemove", (e) => {
      const rect = canvas.getBoundingClientRect();
      const curX = e.clientX - rect.left;
      const curY = e.clientY - rect.top;

      if (isBrushing) {
        if (Math.abs(curX - startX) > 4) {
          isClickDrag = true;
        }
        this.activeChartState.brushEnd = curX;
        this.scheduleOverlayRender();
      } else {
        clearTimeout(this.activeChartState.tooltipHideTimer);
        // 若未锁定则即时更新十字探针与提示框
        if (!this.activeChartState.isTooltipPinned) {
          this.handleCanvasHover(curX, curY);
        }
      }
    });

    // 绑定全核分位数概览带 Canvas 鼠标联动
    const qCanvas = document.getElementById("chart-quantiles-canvas");
    if (qCanvas && !qCanvas.dataset.initialized) {
      qCanvas.dataset.initialized = "true";
      qCanvas.addEventListener("mousemove", (e) => {
        const rect = qCanvas.getBoundingClientRect();
        const curX = e.clientX - rect.left;
        this.handleCanvasHover(curX);
      });
      qCanvas.addEventListener("mouseleave", () => {
        if (!this.activeChartState.isTooltipPinned) {
          this.scheduleTooltipHide(250);
          this.activeChartState.hoverCol = -1;
          this.drawHeatmapOverlay();
        }
      });
    }

    // 单击画布：在 128 核热力图模式下点击任意核心行立即下钻；折线图下切换锁定提示框
    canvas.addEventListener("click", (e) => {
      if (isClickDrag) return;
      if (this.activeChartData?.heatmap && this.activeChartState.viewMode === "heatmap") {
        const layout = this.heatmapLayout;
        if (layout) {
          const rect = canvas.getBoundingClientRect();
          const mouseX = e.clientX - rect.left;
          const mouseY = e.clientY - rect.top;
          const rIdx = Math.floor((mouseY - layout.padding.top) / layout.cellH);
          if (rIdx >= 0 && rIdx < layout.rows) {
            const origCoreIdx = (layout.visibleRows && layout.visibleRows[rIdx] !== undefined)
              ? layout.visibleRows[rIdx]
              : rIdx;
            const coreName = this.activeChartData.heatmap.cores[origCoreIdx];
            if (coreName) {
              let col = Math.floor((mouseX - layout.padding.left) / layout.cellW);
              col = Math.min(layout.cols - 1, Math.max(0, col));
              const targetTime = (this.activeChartData.heatmap.timestamps && this.activeChartData.heatmap.timestamps[col])
                ? this.activeChartData.heatmap.timestamps[col]
                : "";
              this.drilldownCore(coreName, targetTime);
              return;
            }
          }
        }
        return;
      }
      if (this.activeChartState.hoverIndex >= 0) {
        this.toggleChartTooltipPin();
      }
    });

    window.addEventListener("mouseup", (e) => {
      if (!isBrushing) return;
      isBrushing = false;
      const start = Math.min(this.activeChartState.brushStart, this.activeChartState.brushEnd);
      const end = Math.max(this.activeChartState.brushStart, this.activeChartState.brushEnd);
      this.activeChartState.brushStart = null;
      this.activeChartState.brushEnd = null;

      if (end - start > 20) {
        // 选定区间大于 20 像素，执行视口拉框下钻与精度自动提升 (重绘 Base)
        this.applyBrushZoom(start, end, canvas.width / (window.devicePixelRatio || 1));
      } else {
        this.drawOverlayChart();
      }
    });

    canvas.addEventListener("dblclick", () => {
      this.resetChartZoom();
    });

    canvas.addEventListener("mouseleave", () => {
      if (!isBrushing && !this.activeChartState.isTooltipPinned) {
        this.scheduleTooltipHide(250);
        if (this.activeChartData?.heatmap && this.activeChartState.viewMode === "heatmap") {
          this.activeChartState.hoverCol = -1;
          this.activeChartState.hoverRow = -1;
          this.drawHeatmapOverlay();
        }
      }
    });

    window.addEventListener("resize", () => {
      const modal = document.getElementById("modal-chart-view");
      if (modal && modal.classList.contains("active")) {
        this.drawChart();
      }
      const galleryModal = document.getElementById("modal-archive-charts-gallery");
      if (galleryModal && galleryModal.classList.contains("active") && this.galleryState.activeView === "compare" && this.galleryState.compareData) {
        this.renderCompareCharts();
      }
    });
  },

  scheduleOverlayRender() {
    if (this._overlayRafId) return;
    this._overlayRafId = requestAnimationFrame(() => {
      this._overlayRafId = null;
      if (this.activeChartData?.heatmap && this.activeChartState.viewMode === "heatmap") {
        this.drawHeatmapOverlay();
      } else {
        this.drawOverlayChart();
      }
    });
  },

  handleCanvasHover(mouseX, mouseY) {
    if (this.activeChartState.isTooltipPinned) return;
    const data = this.activeChartData;

    // 热力图模式专用探针与悬停处理
    if (data?.heatmap && this.activeChartState.viewMode === "heatmap") {
      this.handleHeatmapHover(mouseX, mouseY);
      return;
    }

    if (!data || !data.x_axis || !data.x_axis.data || data.x_axis.data.length === 0) return;

    const layout = this.chartLayout;
    const paddingLeft = layout ? layout.padding.left : 60;
    const paddingRight = layout ? layout.padding.right : 35;
    const w = layout ? layout.w : (document.getElementById("chart-canvas").width / (window.devicePixelRatio || 1));
    const plotW = layout ? layout.plotW : (w - paddingLeft - paddingRight);

    if (mouseX < paddingLeft || mouseX > w - paddingRight) {
      if (this.activeChartState.hoverIndex !== -1) {
        this.scheduleTooltipHide(150);
      }
      return;
    }

    const ratio = (mouseX - paddingLeft) / plotW;
    const idx = Math.min(data.x_axis.data.length - 1, Math.max(0, Math.round(ratio * (data.x_axis.data.length - 1))));

    // 脏检查 (Dirty Check)：若处于同一采样点，仅微调 Tooltip 水平位置，跳过 DOM 重组和重绘
    if (this.activeChartState.hoverIndex === idx) {
      this.updateTooltipPosition(mouseX);
      return;
    }

    this.activeChartState.hoverIndex = idx;
    this.renderHoverTooltip(idx, mouseX);
    this.scheduleOverlayRender();
  },

  handleHeatmapHover(mouseX, mouseY) {
    const layout = this.heatmapLayout;
    if (!layout) return;

    const { padding, plotW, plotH, cols, rows, cellW, cellH, w } = layout;
    if (mouseX < padding.left || mouseX > w - padding.right) {
      this.scheduleTooltipHide(150);
      this.activeChartState.hoverCol = -1;
      this.activeChartState.hoverRow = -1;
      this.drawHeatmapOverlay();
      return;
    }

    let col = Math.floor((mouseX - padding.left) / cellW);
    col = Math.min(cols - 1, Math.max(0, col));

    let row = this.activeChartState.hoverRow >= 0 ? this.activeChartState.hoverRow : 0;
    if (mouseY !== undefined) {
      const computedRow = Math.floor((mouseY - padding.top) / cellH);
      if (computedRow >= 0 && computedRow < rows) {
        row = computedRow;
      }
    }

    if (this.activeChartState.hoverCol === col && this.activeChartState.hoverRow === row) {
      this.updateTooltipPosition(mouseX);
      return;
    }

    this.activeChartState.hoverCol = col;
    this.activeChartState.hoverRow = row;
    this.renderHeatmapTooltip(col, row, mouseX, mouseY);
    this.drawHeatmapOverlay();
  },

  renderHeatmapTooltip(col, row, mouseX, mouseY) {
    const data = this.activeChartData;
    if (!data || !data.heatmap) return;
    const bubble = document.getElementById("chart-tooltip-bubble");
    if (!bubble) return;

    const heatmap = data.heatmap;
    const layout = this.heatmapLayout;
    if (col < 0 || col >= heatmap.timestamps.length || row < 0 || (layout && row >= layout.rows)) return;

    const origCoreIdx = (layout?.visibleRows && layout.visibleRows[row] !== undefined)
      ? layout.visibleRows[row]
      : row;
    if (origCoreIdx < 0 || origCoreIdx >= heatmap.cores.length) return;

    const timeStr = heatmap.timestamps[col];
    const coreName = heatmap.cores[origCoreIdx] || `cpu${origCoreIdx}`;
    const utilVal = heatmap.matrix[origCoreIdx] ? (heatmap.matrix[origCoreIdx][col] || 0) : 0;
    const maxVal = heatmap.quantiles && heatmap.quantiles.max ? (heatmap.quantiles.max[col] || 0) : 0;
    const p95Val = heatmap.quantiles && heatmap.quantiles.p95 ? (heatmap.quantiles.p95[col] || 0) : 0;
    const avgVal = heatmap.quantiles && heatmap.quantiles.avg ? (heatmap.quantiles.avg[col] || 0) : 0;
    const minVal = heatmap.quantiles && heatmap.quantiles.min ? (heatmap.quantiles.min[col] || 0) : 0;
    const cs = heatmap.core_summaries ? heatmap.core_summaries[origCoreIdx] : null;

    // 动态提取当前时间采样点/桶内贡献最高值的具体设备或核心
    let maxCoreName = "";
    if (heatmap.matrix && heatmap.cores && heatmap.cores.length > 0) {
      let curPeak = -1;
      for (let i = 0; i < heatmap.cores.length; i++) {
        const rowData = heatmap.matrix[i];
        if (rowData && rowData[col] !== undefined && rowData[col] > curPeak) {
          curPeak = rowData[col];
          maxCoreName = heatmap.cores[i];
        }
      }
    }

    const timeEl = document.getElementById("chart-tooltip-time");
    if (timeEl) {
      timeEl.innerHTML = `<span style="color: #38bdf8; font-family: monospace; font-weight: 700; font-size: 13px;">${this.escape(coreName)}</span> <span style="font-size: 11px; color: var(--text-dim); margin-left: 4px;">(#${origCoreIdx})</span> <span style="color: var(--text-dim); font-size: 11px; margin-left: 8px;">${this.escape(timeStr)}</span>`;
    }

    const ds = this.getDeviceSummaryByName(coreName);
    const isDisk = !!(heatmap.device_summaries && heatmap.device_summaries.length > 0) ||
                   (this.activeChartState.ruleID && this.activeChartState.ruleID.includes("iostat"));
    const isCpu = !isDisk && (
      !!(heatmap.core_summaries && heatmap.core_summaries.length > 0) ||
      (this.activeChartState.ruleID && this.activeChartState.ruleID.includes("mpstat")) ||
      (this.activeChartState.filePath && this.activeChartState.filePath.includes("mpstat"))
    );
    const entityNoun = isDisk ? "磁盘" : (isCpu ? "核心" : "设备/点位");
    const entityUnit = isDisk ? "盘" : (isCpu ? "核" : "点");
    const drilldownSubtext = isDisk ? "(读写IOPS/时延/利用率/队列)" : (isCpu ? "(用户态/内核态/中断/I/O等待/时序)" : "(全部细分指标)");

    const dim = heatmap.metric_dimension || this.activeChartState.metricDimension || "util";

    const normVal = this.getNormalizedHeatmapValue(utilVal, dim, ds);
    let statusBadge = `<span class="badge badge-success" style="font-size: 10px;">✅ 负载平稳</span>`;
    let valColor = "#10b981";
    if (utilVal > 100 && (dim === "util" || !dim)) {
      statusBadge = `<span class="badge badge-danger" style="font-size: 10px; font-weight: bold;">⚡ 并发饱和打满</span>`;
      valColor = "#ef4444";
    } else if (normVal >= 90) {
      statusBadge = `<span class="badge badge-danger" style="font-size: 10px; font-weight: bold;">🔥 极高负荷</span>`;
      valColor = "#ef4444";
    } else if (normVal >= 70) {
      statusBadge = `<span class="badge badge-warning" style="font-size: 10px;">⚠️ 偏高负荷</span>`;
      valColor = "#f97316";
    } else if (normVal >= 40) {
      statusBadge = `<span class="badge badge-info" style="font-size: 10px;">中度负荷</span>`;
      valColor = "#eab308";
    }

    let metricTitle = isDisk ? "磁盘设备利用率 (%util)" : (isCpu ? "当前核心利用率" : "当前点位指标值");
    let valUnit = "%";
    if (ds || isDisk) {
      if (dim === "iops" || dim === "read_iops" || dim === "write_iops") {
        metricTitle = "总读写请求率 (r/s + w/s)";
        valUnit = "IOPS";
      } else if (dim === "throughput") {
        metricTitle = "总读写吞吐带宽";
        valUnit = "MB/s";
      } else if (dim === "read_latency") {
        metricTitle = "读响应时延 (r_await)";
        valUnit = "ms";
      } else if (dim === "write_latency") {
        metricTitle = "写响应时延 (w_await)";
        valUnit = "ms";
      } else if (dim === "queue") {
        metricTitle = "请求队列积压深度 (aqu-sz)";
        valUnit = "ops";
      } else {
        metricTitle = "磁盘设备利用率 (%util)";
        valUnit = "%";
      }
    } else {
      if (dim === "kernel") metricTitle = "内核态与中断 (%sys+%soft)";
      else if (dim === "io") metricTitle = "I/O等待与窃取 (%iowait+%steal)";
      else if (dim === "user") metricTitle = "用户态业务计算负载 (%usr)";
    }

    let stackedBarHtml = "";
    if (ds) {
      let bClass = "chart-diag-badge-normal";
      let bText = "✅ 运行平稳";
      if (ds.dominant_cause === "slow_disk" || ds.slow_disk_score >= 70) {
        bClass = "chart-diag-badge-soft";
        bText = `🚨 严重慢盘 (${ds.slow_disk_score.toFixed(0)}分)`;
      } else if (ds.dominant_cause === "saturated" || ds.peak_util >= 90) {
        bClass = "chart-diag-badge-usr";
        bText = "🔥 I/O饱和打满";
      } else if (ds.dominant_cause === "skew") {
        bClass = "chart-diag-badge-sys";
        bText = "⚖️ 负载严重倾斜";
      }

      let mName = "通用介质";
      if (ds.media_type === "nvme_ssd") mName = "NVMe SSD";
      else if (ds.media_type === "sas_ssd") mName = "SAS SSD";
      else if (ds.media_type === "sata_ssd") mName = "SATA SSD";
      else if (ds.media_type === "sata_sas_ssd") mName = "SATA/SAS SSD";
      else if (ds.media_type === "sas_hdd") mName = "SAS HDD";
      else if (ds.media_type === "sata_hdd") mName = "SATA HDD";
      else if (ds.media_type === "generic") mName = "通用/虚拟磁盘";

      stackedBarHtml = `
        <div style="background: rgba(0,0,0,0.4); border-radius: 6px; padding: 6px 10px; font-size: 11px; margin-bottom: 8px; border: 1px solid rgba(255,255,255,0.08);">
          <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 4px;">
            <span style="color: #94a3b8; font-weight: 600;">💽 介质与慢盘诊断: <span style="color:#38bdf8;">${mName}</span></span>
            <span class="chart-diag-badge ${bClass}">${bText}</span>
          </div>
          <div style="color: #cbd5e1; font-size: 10px; line-height: 1.4; margin-top: 2px;">
            ${this.escape(ds.diagnosis_desc || '')}
          </div>
          <div style="display: flex; justify-content: space-between; font-size: 10px; color: var(--text-dim); margin-top: 4px; font-family: monospace;">
            <span>时延: ${Math.max(ds.avg_r_await || 0, ds.avg_w_await || 0).toFixed(1)}ms</span>
            <span>IOPS: ${ds.avg_iops.toFixed(0)}</span>
            <span>队列: ${ds.avg_queue.toFixed(1)}</span>
            <span>同侪偏斜: ${(ds.peer_skew_ratio || 1.0).toFixed(1)}x</span>
          </div>
        </div>
      `;
    } else if (cs) {
      let bClass = "chart-diag-badge-normal";
      let bText = "✅ 核心运行健康";
      if (cs.dominant_cause === "soft" || cs.peak_soft >= 30) {
        bClass = "chart-diag-badge-soft";
        bText = "⚡ 软中断偏高 (疑为网卡绑核)";
      } else if (cs.dominant_cause === "iowait" || cs.peak_iowait >= 25) {
        bClass = "chart-diag-badge-iowait";
        bText = "🚨 I/O等待严重 (疑为慢盘)";
      } else if (cs.dominant_cause === "steal" || cs.peak_steal >= 10) {
        bClass = "chart-diag-badge-steal";
        bText = "🚨 CPU窃取严重 (超卖抢占)";
      } else if (cs.dominant_cause === "sys" || cs.peak_sys >= 40) {
        bClass = "chart-diag-badge-sys";
        bText = "⚠️ 内核锁竞争剧烈";
      } else if (cs.dominant_cause === "usr" || cs.peak_usr >= 70) {
        bClass = "chart-diag-badge-usr";
        bText = "🔥 用户态高算力负荷";
      }

      const sum = Math.max(100, cs.avg_usr + cs.avg_sys + cs.avg_soft + cs.avg_iowait);
      const wUsr = Math.min(100, (cs.avg_usr / sum) * 100);
      const wSys = Math.min(100, (cs.avg_sys / sum) * 100);
      const wSoft = Math.min(100, (cs.avg_soft / sum) * 100);
      const wIo = Math.min(100, (cs.avg_iowait / sum) * 100);
      const wIdle = Math.max(0, 100 - wUsr - wSys - wSoft - wIo);

      stackedBarHtml = `
        <div style="background: rgba(0,0,0,0.4); border-radius: 6px; padding: 6px 10px; font-size: 11px; margin-bottom: 8px; border: 1px solid rgba(255,255,255,0.08);">
          <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 4px;">
            <span style="color: #94a3b8; font-weight: 600;">🧠 全时段根因构成与诊断:</span>
            <span class="chart-diag-badge ${bClass}">${bText}</span>
          </div>
          <div class="chart-stacked-bar">
            <div style="width: ${wUsr}%; background: #38bdf8;" title="usr: ${cs.avg_usr}%"></div>
            <div style="width: ${wSys}%; background: #f59e0b;" title="sys: ${cs.avg_sys}%"></div>
            <div style="width: ${wSoft}%; background: #ef4444;" title="soft: ${cs.avg_soft}%"></div>
            <div style="width: ${wIo}%; background: #a855f7;" title="iowait: ${cs.avg_iowait}%"></div>
            <div style="width: ${wIdle}%; background: #334155;" title="idle"></div>
          </div>
          <div style="display: flex; gap: 8px; font-size: 10px; color: var(--text-dim); margin-top: 4px; flex-wrap: wrap;">
            <span><span style="color:#38bdf8;">■</span> usr: ${cs.avg_usr}%</span>
            <span><span style="color:#f59e0b;">■</span> sys: ${cs.avg_sys}%</span>
            <span><span style="color:#ef4444;">■</span> soft: ${cs.avg_soft}% (顶 ${cs.peak_soft}%)</span>
            <span><span style="color:#a855f7;">■</span> iowait: ${cs.avg_iowait}% (顶 ${cs.peak_iowait}%)</span>
          </div>
        </div>
      `;
    }

    const metricsEl = document.getElementById("chart-tooltip-metrics");
    if (metricsEl) {
      metricsEl.innerHTML = `
        <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 8px; padding-bottom: 6px; border-bottom: 1px solid rgba(255,255,255,0.08);">
          <span style="color: #f1f5f9; font-weight: 500;">${metricTitle}:</span>
          <div style="display: flex; align-items: center; gap: 8px;">
            <span style="font-size: 16px; font-weight: 700; font-family: monospace; color: ${valColor};">${utilVal.toFixed(1)}${valUnit}</span>
            ${statusBadge}
          </div>
        </div>
        ${ds ? `
        <div style="background: rgba(255,255,255,0.03); border-radius: 6px; padding: 5px 10px; font-size: 11px; margin-bottom: 8px; border: 1px solid rgba(255,255,255,0.06); font-family: monospace; display: flex; justify-content: space-between; align-items: center;">
          <span style="color: #94a3b8;"><span style="color: #38bdf8; font-weight: 600;">${this.escape(coreName)}</span> 全时段峰值:</span>
          <span><strong style="color: #f1f5f9;">${(ds.peak_util || 0).toFixed(1)}%</strong> <span style="color: var(--text-dim); margin-left: 6px;">(均值: ${(ds.avg_util || 0).toFixed(1)}%)</span></span>
        </div>
        ` : ''}
        ${stackedBarHtml}
        <div style="background: rgba(0,0,0,0.35); border-radius: 6px; padding: 6px 10px; font-size: 11px; margin-bottom: 8px; border: 1px solid rgba(255,255,255,0.05);">
          <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 4px;">
            <span style="color: #94a3b8; font-weight: 600;">🌐 当前采样点 · 全${entityUnit}横向同侪分布:</span>
            ${maxCoreName ? `<span style="font-size: 10px; color: #38bdf8; font-family: monospace;" title="该采样区间内峰值由此${entityNoun}产生">👑 峰值${entityUnit}: ${this.escape(maxCoreName)}</span>` : ''}
          </div>
          <div style="display: grid; grid-template-columns: 1fr 1fr; gap: 4px; font-family: monospace;">
            <div title="当前时间桶采样区间下所有${entityNoun}中的同侪最高值">同侪最高 (Max): <strong style="color: #ef4444;">${maxVal.toFixed(1)}${valUnit}</strong>${maxCoreName ? ` <span style="font-size: 9px; color: #94a3b8;">(${this.escape(maxCoreName)})</span>` : ''}</div>
            <div title="当前时间切片下 95% ${entityNoun}处于该值以下">P95 分位: <strong style="color: #f59e0b;">${p95Val.toFixed(1)}${valUnit}</strong></div>
            <div title="当前时间切片下所有${entityNoun}的平均值">全${entityUnit}均值 (Avg): <strong style="color: #38bdf8;">${avgVal.toFixed(1)}${valUnit}</strong></div>
            <div title="当前时间切片下所有${entityNoun}中的同侪最低值">同侪最低 (Min): <strong style="color: #94a3b8;">${minVal.toFixed(1)}${valUnit}</strong></div>
          </div>
        </div>
        <div style="text-align: center; margin-top: 4px;">
          <button type="button" class="btn btn-primary btn-xs" style="width: 100%; font-size: 11px; padding: 4px 8px; display: flex; align-items: center; justify-content: center; gap: 4px;" onclick="app.drilldownCore('${coreName}', '${this.escape(timeStr)}')">
            🔬 下钻分析 ${entityNoun} ${this.escape(coreName)} 全部指标 ${drilldownSubtext}
          </button>
        </div>
      `;
    }

    const searchBox = document.getElementById("chart-tooltip-search-box");
    if (searchBox) searchBox.style.display = "none";
    const moreBar = document.getElementById("chart-tooltip-more-bar");
    if (moreBar) moreBar.style.display = "none";
    const anomalyEl = document.getElementById("chart-tooltip-anomaly");
    if (anomalyEl) anomalyEl.style.display = "none";
    const jumpBtn = document.getElementById("chart-tooltip-jump-btn");
    if (jumpBtn) jumpBtn.style.display = "none";

    bubble.style.display = "block";
    this.updateTooltipPosition(mouseX);
  },

  updateTooltipPosition(mouseX) {
    const bubble = document.getElementById("chart-tooltip-bubble");
    if (!bubble || bubble.style.display === "none") return;
    const bubbleW = bubble.offsetWidth || 300;
    const bubbleH = bubble.offsetHeight || 180;
    const wrapper = document.getElementById("chart-canvas-wrapper");
    const wrapperW = wrapper ? wrapper.clientWidth : window.innerWidth;
    const wrapperH = wrapper ? wrapper.clientHeight : 400;

    let left = mouseX + 16;
    if (left + bubbleW > wrapperW - 20) {
      left = mouseX - bubbleW - 16;
    }
    left = Math.max(10, Math.min(wrapperW - bubbleW - 10, left));

    let top = 40;
    // 避免展开时长浮层溢出底部视口
    if (top + bubbleH > wrapperH - 10) {
      top = Math.max(10, wrapperH - bubbleH - 10);
    }

    bubble.style.transform = `translate3d(${Math.round(left)}px, ${Math.round(top)}px, 0)`;
  },

  renderHoverTooltip(idx, mouseX) {
    const data = this.activeChartData;
    if (!data || !data.x_axis || !data.x_axis.data || idx < 0 || idx >= data.x_axis.data.length) return;
    const bubble = document.getElementById("chart-tooltip-bubble");
    if (!bubble) return;

    const isPump = !!((data.matched_file && data.matched_file.includes("pump")) ||
                      (this.activeChartState.ruleID && this.activeChartState.ruleID.includes("pump")) ||
                      (data.groups && data.groups.some(g => g.is_user_defined || g.IsUserDefined)));

    const rawTime = data.x_axis.data[idx];
    const tInfo = this.formatChartXAxisTime(rawTime);
    const timeStr = (tInfo && tInfo.full) ? tInfo.full : (rawTime || "");
    const timeEl = document.getElementById("chart-tooltip-time");
    if (timeEl) {
      if (idx === this.activeChartState.locatedTimeIndex) {
        timeEl.innerHTML = `<span style="color: #38bdf8; font-weight: 700;">📍 下钻定位时刻: ${this.escape(timeStr || `点位 #${idx + 1}`)}</span>`;
      } else {
        timeEl.innerText = timeStr || `点位 #${idx + 1}`;
      }
      timeEl.title = timeStr || "";
    }

    const selSeries = this.activeChartState.selectedSeries;
    let visibleSeries = this.getVisibleSeries();
    if (selSeries && selSeries !== "__all__") {
      visibleSeries = visibleSeries.filter(s => s.name === selSeries);
    }
    this.resolveVisibleSeriesColors(visibleSeries);

    const isNorm = !!this.activeChartState.isNormalized;
    const formatNum = (v) => {
      if (typeof v !== "number" || isNaN(v)) return "0";
      if (v >= 1000) return (v / 1000).toFixed(1) + "k";
      if (Math.abs(v % 1) < 0.001) return v.toFixed(0);
      return v < 10 ? v.toFixed(2) : v.toFixed(1);
    };

    const items = [];
    visibleSeries.forEach(s => {
      if (this.isSeriesHidden(s.name)) return;
      const rawVal = s.Data ? s.Data[idx] : (s.data ? s.data[idx] : null);
      if (rawVal !== null && rawVal !== undefined) {
        const dispVal = (s._displayValues && s._displayValues[idx] !== undefined) 
          ? s._displayValues[idx] 
          : (s._multiplier && s._multiplier !== 1.0 ? rawVal * s._multiplier : rawVal);
        const dispUnit = s._displayUnit || (s.unit && s.unit !== "val" ? s.unit : "");
        items.push({
          name: s.name,
          rawVal: rawVal,
          val: dispVal,
          unit: dispUnit,
          color: this.getSeriesColor(s),
          isNorm: isNorm
        });
      }
    });

    // 默认按展示数值降序排列，保证最核心繁忙指标/设备靠前展示
    items.sort((a, b) => b.val - a.val);

    const totalCount = items.length;
    const isExpanded = this.activeChartState.isTooltipExpanded;
    const kw = this.activeChartState.tooltipFilterKeyword;

    // 关键词即时过滤
    let filtered = items;
    if (kw) {
      filtered = items.filter(it => it.name.toLowerCase().includes(kw));
    }

    const searchBox = document.getElementById("chart-tooltip-search-box");
    if (searchBox) {
      searchBox.style.display = (isExpanded && totalCount > 10) ? "block" : "none";
    }

    // 展现项：未展开状态取前 8 项；展开态取全部（若有搜索则为搜索过滤后结果）
    const displayItems = isExpanded ? filtered : items.slice(0, 8);

    let metricsHtml = displayItems.map(it => {
      let valHtml = "";
      if (it.isNorm) {
        valHtml = `<strong>${it.val.toFixed(1)}%</strong> <span style="font-size:11px;color:var(--text-dim);">(${formatNum(it.rawVal)} ${it.unit})</span>`;
      } else {
        valHtml = `<strong>${formatNum(it.val)}</strong> <span style="font-size:11px;color:var(--text-dim);">${it.unit}</span>`;
      }
      return `<div style="display:flex; justify-content:space-between; align-items:center; gap:8px; padding:2px 0; border-bottom:1px solid rgba(255,255,255,0.04);">
         <span style="display:flex; align-items:center; gap:6px; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; max-width:210px; color:#cbd5e1;" title="${this.escape(it.name)}">
           <span style="display:inline-block; width:8px; height:8px; border-radius:2px; background:${it.color}; flex-shrink:0;"></span>
           <span style="overflow:hidden; text-overflow:ellipsis; white-space:nowrap;">${this.escape(it.name)}:</span>
         </span>
         <span style="flex-shrink:0; font-family:monospace; color:${it.color};">${valHtml}</span>
       </div>`;
    }).join("");

    if (displayItems.length === 0 && kw) {
      metricsHtml = `<div style="font-size:11px; color:var(--text-dim); padding:8px 0; text-align:center;">未匹配到关键字 "${this.escape(kw)}"</div>`;
    }

    document.getElementById("chart-tooltip-metrics").innerHTML = metricsHtml || "无数据";

    // 展开/收起 更多指标控制条
    const moreBar = document.getElementById("chart-tooltip-more-bar");
    const moreBtn = document.getElementById("chart-tooltip-more-btn");
    if (moreBar && moreBtn) {
      if (totalCount > 8) {
        moreBar.style.display = "block";
        if (isExpanded) {
          moreBtn.innerText = `🔼 收起指标 (当前展示全部 ${totalCount} 项)`;
        } else {
          moreBtn.innerText = `🔽 展开更多 (还有 ${totalCount - 8} 项指标/设备)`;
        }
      } else {
        moreBar.style.display = "none";
      }
    }

    this.ensureDataSeriesIndex(data);

    // 检查是否有突变事件落在该点，并优先获取精确绝对物理行号
    const anomaly = this.getActiveAnomalies().find(a => a.index === idx);
    let targetLine = (anomaly && anomaly.line_number) ? anomaly.line_number : 0;
    const normCore = (c) => {
      if (!c) return "";
      return String(c).trim().toLowerCase().replace(/^cpu\s*/, "");
    };

    if (!targetLine && this.activeChartState.coreDrilldown && data.series) {
      const drillTarget = normCore(this.activeChartState.coreDrilldown);
      const drillSeries = (data._seriesByTargetWithLines && data._seriesByTargetWithLines.get(drillTarget)) ||
                          data.series.find(s => normCore(s.target) === drillTarget && s.line_numbers && s.line_numbers.length > 0);
      if (drillSeries && drillSeries.line_numbers && idx < drillSeries.line_numbers.length && drillSeries.line_numbers[idx] > 0) {
        targetLine = drillSeries.line_numbers[idx];
      }
    }
    // PUMP 图表专属：若用户单选了特定点位，强优先提取该点位的绝对行号 (O(1) Map 查找)
    if (!targetLine && isPump && this.activeChartState.selectedSeries && this.activeChartState.selectedSeries !== "__all__") {
      const pTarget = this.activeChartState.selectedSeries.replace(/\s*\([^)]*\)$/, "").trim();
      const pSeries = (data._seriesByTargetWithLines && data._seriesByTargetWithLines.get(pTarget)) ||
                      (data._seriesByName && data._seriesByName.get(this.activeChartState.selectedSeries));
      if (pSeries && pSeries.line_numbers && idx < pSeries.line_numbers.length && pSeries.line_numbers[idx] > 0) {
        targetLine = pSeries.line_numbers[idx];
      }
    }
    // 若无单核下钻或未匹配到，优先按当前展示的指标/设备提取真实物理行号 (O(1) Map 检索，支持无行号指标向同点位 avg 系列自动回溯)
    if (!targetLine && displayItems && displayItems.length > 0) {
      for (const it of displayItems) {
        const s = data._seriesByName ? data._seriesByName.get(it.name) : null;
        if (s && s.line_numbers && idx < s.line_numbers.length && s.line_numbers[idx] > 0 && s.target !== "all") {
          targetLine = s.line_numbers[idx];
          break;
        }
        // 点位级回退：PUMP 等场景非 avg 指标 (max/min/sum/req/fail) 无单独行号，回退提取同点位 avg 携带的绝对物理行号
        const tgt = (s && (s.target || s.Target)) || it.name.replace(/\s*\([^)]*\)$/, "").trim();
        if (tgt && data._seriesByTargetWithLines && data._seriesByTargetWithLines.has(tgt)) {
          const lineSeries = data._seriesByTargetWithLines.get(tgt);
          if (lineSeries && lineSeries.line_numbers && idx < lineSeries.line_numbers.length && lineSeries.line_numbers[idx] > 0) {
            targetLine = lineSeries.line_numbers[idx];
            break;
          }
        }
      }
      if (!targetLine) {
        for (const it of displayItems) {
          const s = data._seriesByName ? data._seriesByName.get(it.name) : null;
          if (s && s.line_numbers && idx < s.line_numbers.length && s.line_numbers[idx] > 0) {
            targetLine = s.line_numbers[idx];
            break;
          }
        }
      }
    }
    if (!targetLine && data.x_axis?.line_numbers && idx < data.x_axis.line_numbers.length) {
      targetLine = data.x_axis.line_numbers[idx];
    }

    const anomDiv = document.getElementById("chart-tooltip-anomaly");
    const jumpBtn = document.getElementById("chart-tooltip-jump-btn");

    if (jumpBtn) {
      const targetName = this.activeChartState.coreDrilldown || 
        (displayItems.find(it => it.name && !it.name.startsWith("整体"))?.name?.split(" ")[0]) ||
        (anomaly && anomaly.metric ? anomaly.metric.split(" ")[0] : (displayItems[0]?.name ? displayItems[0].name.split(" ")[0] : ""));
      jumpBtn.style.display = "block";
      jumpBtn.dataset.line = targetLine || "";
      jumpBtn.dataset.time = (anomaly && anomaly.time) ? anomaly.time : (timeStr || "");
      jumpBtn.dataset.core = targetName;
    }

    if (anomaly) {
      anomDiv.style.display = "block";
      anomDiv.innerText = `🚨 ${anomaly.reason}`;
    } else {
      anomDiv.style.display = "none";
    }

    bubble.style.display = "block";
    if (typeof mouseX === "number") {
      this.updateTooltipPosition(mouseX);
    } else {
      const layout = this.chartLayout;
      if (layout && layout.pointsCount > 1) {
        const estX = layout.padding.left + (idx / (layout.pointsCount - 1)) * layout.plotW;
        this.updateTooltipPosition(estX);
      }
    }
  },

  applyBrushZoom(pixelStart, pixelEnd, canvasLogicalWidth) {
    const data = this.activeChartData;
    if (!data || !data.x_axis || !data.x_axis.data || data.x_axis.data.length === 0) return;

    const paddingLeft = 60;
    const paddingRight = 30;
    const plotW = canvasLogicalWidth - paddingLeft - paddingRight;

    const rStart = Math.max(0, (pixelStart - paddingLeft) / plotW);
    const rEnd = Math.min(1, (pixelEnd - paddingLeft) / plotW);

    const n = data.x_axis.data.length;
    const sIdx = Math.min(n - 1, Math.max(0, Math.floor(rStart * (n - 1))));
    const eIdx = Math.min(n - 1, Math.max(0, Math.ceil(rEnd * (n - 1))));

    if (sIdx >= eIdx) return;

    const newStart = data.x_axis.data[sIdx];
    const newEnd = data.x_axis.data[eIdx];

    this.activeChartState.startTime = newStart;
    this.activeChartState.endTime = newEnd;
    this.activeChartState.isZoomed = true;
    this.activeChartState.currentAnomalyIdx = 0;
    this.unpinChartTooltip();
    const btnReset = document.getElementById("btn-chart-reset-zoom");
    if (btnReset) btnReset.style.display = "inline-block";

    const startInp = document.getElementById("chart-time-start-input");
    const endInp = document.getElementById("chart-time-end-input");
    const hintSpan = document.getElementById("chart-time-range-hint");
    if (startInp) { startInp.value = newStart; startInp.style.borderColor = ""; }
    if (endInp) { endInp.value = newEnd; endInp.style.borderColor = ""; }
    if (hintSpan) {
      hintSpan.style.color = "#38bdf8";
      hintSpan.innerText = `已框选局部: ${newStart} ~ ${newEnd}`;
    }

    const resBadge = document.getElementById("chart-resolution-badge");
    if (resBadge) {
      resBadge.className = "badge badge-muted";
      resBadge.innerText = "⚡ 正在高精度下钻当前时间窗口...";
    }

    // 触发局部视口刷新以自适应提升精度（严格保留当前分组）
    this.fetchAndRenderChart();
  },

  formatChartXAxisTime(raw) {
    if (!raw) return { date: "", time: "", full: "" };
    let s = String(raw).trim();
    // 兼容 12 小时制 AM/PM 转换为 24 小时制 HH:MM:SS 并提取年月日
    const m = s.match(/(.*?)(?:^|\s+)(\d{1,2}):(\d{2}):(\d{2})\s*([AP]M)?/i);
    let datePart = "";
    let timePart = "";
    if (m) {
      datePart = (m[1] || "").trim();
      let hh = parseInt(m[2], 10);
      const mm = m[3];
      const ss = m[4];
      const ampm = (m[5] || "").toUpperCase();
      if (ampm === "PM" && hh < 12) hh += 12;
      else if (ampm === "AM" && hh === 12) hh = 0;
      timePart = `${String(hh).padStart(2, "0")}:${mm}:${ss}`;
      // 若 datePart 为 MM/DD/YYYY，转换为 YYYY-MM-DD
      const dm = datePart.match(/^(\d{1,2})\/(\d{1,2})\/(\d{2,4})$/);
      if (dm) {
        let yr = parseInt(dm[3], 10);
        if (yr < 100) yr += 2000;
        datePart = `${yr}-${dm[1].padStart(2, "0")}-${dm[2].padStart(2, "0")}`;
      }
    } else {
      timePart = s;
    }
    const full = datePart ? `${datePart} ${timePart}` : timePart;
    return { date: datePart, time: timePart, full: full };
  },

  parseTimeToEpochSeconds(raw) {
    if (!raw) return null;
    const tInfo = this.formatChartXAxisTime(raw);
    if (tInfo && tInfo.full) {
      const ts = Date.parse(tInfo.full);
      if (!isNaN(ts)) return ts / 1000;
    }
    const m = String(raw).match(/(\d{1,2}):(\d{2}):(\d{2})/);
    if (m) {
      return parseInt(m[1], 10) * 3600 + parseInt(m[2], 10) * 60 + parseInt(m[3], 10);
    }
    return null;
  },

  findClosestTimeIndex(timeList, targetTime) {
    if (!timeList || timeList.length === 0 || !targetTime) return -1;
    const exactIdx = timeList.indexOf(targetTime);
    if (exactIdx !== -1) return exactIdx;

    const targetSeconds = this.parseTimeToEpochSeconds(targetTime);
    if (targetSeconds === null) {
      for (let i = 0; i < timeList.length; i++) {
        if (timeList[i].includes(targetTime) || targetTime.includes(timeList[i])) {
          return i;
        }
      }
      return -1;
    }

    let closestIdx = 0;
    let minDiff = Infinity;
    for (let i = 0; i < timeList.length; i++) {
      const p = this.parseTimeToEpochSeconds(timeList[i]);
      if (p !== null) {
        const diff = Math.abs(p - targetSeconds);
        if (diff < minDiff) {
          minDiff = diff;
          closestIdx = i;
        }
      }
    }
    return closestIdx;
  },

  locateChartTime(targetTime) {
    const data = this.activeChartData;
    if (!data || !data.x_axis || !data.x_axis.data || data.x_axis.data.length === 0) return;
    const targetIdx = this.findClosestTimeIndex(data.x_axis.data, targetTime);
    if (targetIdx < 0 || targetIdx >= data.x_axis.data.length) return;

    this.activeChartState.hoverIndex = targetIdx;
    this.activeChartState.locatedTimeIndex = targetIdx;
    this.activeChartState.isTooltipPinned = true;

    if (!this.chartLayout) {
      this.drawBaseChart();
    }
    const layout = this.chartLayout;
    const n = data.x_axis.data.length;
    const xPos = layout
      ? layout.padding.left + (targetIdx / (n - 1 || 1)) * layout.plotW
      : 100;

    this.renderHoverTooltip(targetIdx, xPos);
    this.drawOverlayChart();

    const pinBtn = document.getElementById("chart-tooltip-pin-btn");
    const closeBtn = document.getElementById("chart-tooltip-close-btn");
    const bubble = document.getElementById("chart-tooltip-bubble");
    if (bubble) {
      bubble.classList.add("chart-tooltip-pinned");
      bubble.style.display = "block";
    }
    if (pinBtn) pinBtn.innerText = "📌 已固定";
    if (closeBtn) closeBtn.style.display = "inline-block";
  },

  getNormalizedHeatmapValue(val, metricDim, ds) {
    if (!val || val <= 0) return 0;

    // CPU 模式或利用率模式：直接是 0..100 的百分比
    if (!ds || metricDim === "util" || metricDim === "kernel" || metricDim === "io" || metricDim === "user") {
      return Math.min(100, Math.max(0, val));
    }

    // 磁盘专属维度：基于介质类型与物理基线自适应归一化 (0..100)
    const media = (ds.media_type || "").toLowerCase();
    const isSSD = media.includes("ssd");
    const isNVMe = media === "nvme_ssd";

    switch (metricDim) {
      case "iops":
      case "read_iops":
      case "write_iops": {
        // IOPS 基准饱和参考线 (Red=100分位)：
        // NVMe SSD: 100,000 IOPS
        // SATA/SAS SSD: 30,000 IOPS
        // SAS HDD: 300 IOPS
        // SATA HDD: 200 IOPS
        let baseIOPS = 30000;
        if (isNVMe) baseIOPS = 100000;
        else if (isSSD) baseIOPS = 30000;
        else if (media === "sas_hdd") baseIOPS = 300;
        else if (media === "sata_hdd") baseIOPS = 200;
        else baseIOPS = 10000;

        return Math.min(100, Math.max(0, (val / baseIOPS) * 100));
      }
      case "throughput": {
        // 吞吐带宽基准参考线 (MB/s)：
        // NVMe SSD: 2500 MB/s
        // SAS SSD: 1100 MB/s
        // SATA SSD: 550 MB/s
        // HDD: 200 MB/s
        let baseMB = 550;
        if (isNVMe) baseMB = 2500;
        else if (media === "sas_ssd") baseMB = 1100;
        else if (isSSD) baseMB = 550;
        else baseMB = 200;

        return Math.min(100, Math.max(0, (val / baseMB) * 100));
      }
      case "read_latency":
      case "write_latency": {
        // 时延基准参考线 (ms, 超过 CritLatency 即为严重标红)：
        // NVMe SSD: 10ms
        // SAS SSD: 20ms
        // SATA/SAS SSD: 30ms
        // SAS HDD: 60ms
        // SATA HDD: 150ms
        let critLat = 30;
        if (isNVMe) critLat = 10;
        else if (media === "sas_ssd") critLat = 20;
        else if (isSSD) critLat = 30;
        else if (media === "sas_hdd") critLat = 60;
        else critLat = 150;

        return Math.min(100, Math.max(0, (val / critLat) * 100));
      }
      case "queue": {
        // 队列深度参考线 (ops)
        const baseQueue = isNVMe ? 64 : (isSSD ? 32 : 16);
        return Math.min(100, Math.max(0, (val / baseQueue) * 100));
      }
      default:
        return Math.min(100, Math.max(0, val));
    }
  },

  initHeatmapColorLUT() {
    if (this._heatmapLUT) return this._heatmapLUT;
    const lut = new Array(101);
    for (let i = 0; i <= 100; i++) {
      lut[i] = this.calcHeatmapColor(i);
    }
    this._heatmapLUT = lut;
    return lut;
  },

  calcHeatmapColor(v) {
    if (v <= 0) return "#07111e";
    if (v <= 15) {
      return this.interpolateColor("#07111e", "#0284c7", v / 15);
    }
    if (v <= 40) {
      return this.interpolateColor("#0284c7", "#10b981", (v - 15) / 25);
    }
    if (v <= 70) {
      return this.interpolateColor("#10b981", "#eab308", (v - 40) / 30);
    }
    if (v <= 88) {
      return this.interpolateColor("#eab308", "#f97316", (v - 70) / 18);
    }
    return this.interpolateColor("#f97316", "#ef4444", Math.min(1, (v - 88) / 12));
  },

  interpolateColor(c1, c2, factor) {
    const r1 = parseInt(c1.slice(1, 3), 16), g1 = parseInt(c1.slice(3, 5), 16), b1 = parseInt(c1.slice(5, 7), 16);
    const r2 = parseInt(c2.slice(1, 3), 16), g2 = parseInt(c2.slice(3, 5), 16), b2 = parseInt(c2.slice(5, 7), 16);
    const r = Math.round(r1 + factor * (r2 - r1));
    const g = Math.round(g1 + factor * (g2 - g1));
    const b = Math.round(b1 + factor * (b2 - b1));
    return `#${((1 << 24) + (r << 16) + (g << 8) + b).toString(16).slice(1)}`;
  },

  drawQuantilesChart() {
    const canvas = document.getElementById("chart-quantiles-canvas");
    const container = document.getElementById("chart-heatmap-quantiles-wrapper");
    if (!canvas || !container) return;
    const ctx = canvas.getContext("2d");

    const rect = container.getBoundingClientRect();
    const w = Math.floor(rect.width);
    const h = Math.floor(rect.height);
    if (w <= 0 || h <= 0) return;

    const dpr = window.devicePixelRatio || 1;
    canvas.width = w * dpr;
    canvas.height = h * dpr;
    canvas.style.width = `${w}px`;
    canvas.style.height = `${h}px`;

    const overlayCanvas = document.getElementById("chart-quantiles-overlay-canvas");
    if (overlayCanvas) {
      overlayCanvas.width = w * dpr;
      overlayCanvas.height = h * dpr;
      overlayCanvas.style.width = `${w}px`;
      overlayCanvas.style.height = `${h}px`;
    }

    ctx.setTransform(1, 0, 0, 1, 0, 0);
    ctx.scale(dpr, dpr);
    ctx.clearRect(0, 0, w, h);

    const quantiles = this.activeChartData?.heatmap?.quantiles;
    if (!quantiles || !quantiles.max || quantiles.max.length === 0) return;

    const padding = { top: 22, right: 35, bottom: 12, left: 65 };
    const plotW = w - padding.left - padding.right;
    const plotH = h - padding.top - padding.bottom;
    if (plotW <= 10 || plotH <= 10) return;

    const n = quantiles.max.length;
    const dim = this.activeChartData?.heatmap?.metric_dimension || this.activeChartState.metricDimension || "util";
    const isPercent = (dim === "util" || dim === "kernel" || dim === "io" || dim === "user");

    let peakY = 100;
    if (isPercent) {
      peakY = 100;
    } else {
      let maxVal = 0;
      for (let i = 0; i < n; i++) {
        if (quantiles.max[i] > maxVal) maxVal = quantiles.max[i];
      }
      if (maxVal <= 0) maxVal = 10;
      peakY = maxVal * 1.15;
    }

    // 1. 水平参考虚线
    const qTheme = this.getThemeTokens ? this.getThemeTokens() : { textDim: "#64748b", gridLine: "rgba(255, 255, 255, 0.05)" };
    ctx.font = "9px monospace";
    ctx.textAlign = "right";
    ctx.textBaseline = "middle";
    ctx.fillStyle = qTheme.textDim;

    [0, 0.5, 1.0].forEach(ratio => {
      const y = padding.top + plotH - ratio * plotH;
      const tickVal = ratio * peakY;
      let label = `${Math.round(tickVal)}%`;
      if (!isPercent) {
        if (tickVal >= 10000) label = `${(tickVal / 1000).toFixed(0)}k`;
        else if (tickVal >= 1000) label = `${(tickVal / 1000).toFixed(1)}k`;
        else label = tickVal.toFixed(tickVal < 10 && tickVal > 0 ? 1 : 0);
      }
      ctx.fillText(label, padding.left - 6, y);

      ctx.strokeStyle = qTheme.gridLine;
      ctx.lineWidth = 1;
      ctx.beginPath();
      ctx.moveTo(padding.left, y);
      ctx.lineTo(padding.left + plotW, y);
      ctx.stroke();
    });

    // 2. Min ~ Max 离散半透明区域填充
    ctx.beginPath();
    ctx.moveTo(padding.left, padding.top + plotH - (quantiles.max[0] / peakY) * plotH);
    for (let i = 0; i < n; i++) {
      const x = padding.left + (i / (n - 1 || 1)) * plotW;
      const y = padding.top + plotH - (quantiles.max[i] / peakY) * plotH;
      ctx.lineTo(x, y);
    }
    for (let i = n - 1; i >= 0; i--) {
      const x = padding.left + (i / (n - 1 || 1)) * plotW;
      const y = padding.top + plotH - (quantiles.min[i] / peakY) * plotH;
      ctx.lineTo(x, y);
    }
    ctx.closePath();
    ctx.fillStyle = "rgba(56, 189, 248, 0.12)";
    ctx.fill();

    // 3. Min 线 (低调暗灰)
    ctx.strokeStyle = "rgba(148, 163, 184, 0.35)";
    ctx.lineWidth = 1;
    ctx.beginPath();
    for (let i = 0; i < n; i++) {
      const x = padding.left + (i / (n - 1 || 1)) * plotW;
      const y = padding.top + plotH - (quantiles.min[i] / peakY) * plotH;
      if (i === 0) ctx.moveTo(x, y); else ctx.lineTo(x, y);
    }
    ctx.stroke();

    // 4. Avg 全核均值线 (发光亮青色)
    ctx.strokeStyle = "#38bdf8";
    ctx.lineWidth = 2;
    ctx.beginPath();
    for (let i = 0; i < n; i++) {
      const x = padding.left + (i / (n - 1 || 1)) * plotW;
      const y = padding.top + plotH - (quantiles.avg[i] / peakY) * plotH;
      if (i === 0) ctx.moveTo(x, y); else ctx.lineTo(x, y);
    }
    ctx.stroke();

    // 5. P95 分位数线 (琥珀黄)
    ctx.strokeStyle = "#f59e0b";
    ctx.lineWidth = 1.4;
    ctx.beginPath();
    for (let i = 0; i < n; i++) {
      const x = padding.left + (i / (n - 1 || 1)) * plotW;
      const y = padding.top + plotH - (quantiles.p95[i] / peakY) * plotH;
      if (i === 0) ctx.moveTo(x, y); else ctx.lineTo(x, y);
    }
    ctx.stroke();

    // 6. Max 峰值线 (警示亮红)
    ctx.strokeStyle = "#ef4444";
    ctx.lineWidth = 1.6;
    ctx.beginPath();
    for (let i = 0; i < n; i++) {
      const x = padding.left + (i / (n - 1 || 1)) * plotW;
      const y = padding.top + plotH - (quantiles.max[i] / peakY) * plotH;
      if (i === 0) ctx.moveTo(x, y); else ctx.lineTo(x, y);
    }
    ctx.stroke();

    // 7. 外边框
    ctx.strokeStyle = "rgba(255, 255, 255, 0.12)";
    ctx.lineWidth = 1;
    ctx.strokeRect(padding.left, padding.top, plotW, plotH);
  },

  drawHeatmapChart() {
    const canvas = document.getElementById("chart-canvas");
    const overlayCanvas = document.getElementById("chart-overlay-canvas");
    const container = document.getElementById("chart-canvas-wrapper");
    if (!canvas || !container) return;
    const ctx = canvas.getContext("2d");

    const rect = container.getBoundingClientRect();
    const w = Math.floor(rect.width);
    const h = Math.floor(rect.height);
    if (w <= 0 || h <= 0) {
      setTimeout(() => this.drawChart(), 50);
      return;
    }

    const dpr = window.devicePixelRatio || 1;
    canvas.width = w * dpr;
    canvas.height = h * dpr;
    canvas.style.width = `${w}px`;
    canvas.style.height = `${h}px`;

    if (overlayCanvas) {
      overlayCanvas.width = w * dpr;
      overlayCanvas.height = h * dpr;
      overlayCanvas.style.width = `${w}px`;
      overlayCanvas.style.height = `${h}px`;
    }

    ctx.setTransform(1, 0, 0, 1, 0, 0);
    ctx.scale(dpr, dpr);
    ctx.clearRect(0, 0, w, h);

    const data = this.activeChartData;
    const heatmap = data?.heatmap;
    if (!heatmap || !heatmap.cores || heatmap.cores.length === 0 || !heatmap.timestamps || heatmap.timestamps.length === 0) {
      ctx.fillStyle = "#64748b";
      ctx.font = "14px sans-serif";
      ctx.textAlign = "center";
      ctx.fillText("暂无有效 128 核热力图数据", w / 2, h / 2);
      this.heatmapLayout = null;
      return;
    }

    const padding = { top: 20, right: 35, bottom: 42, left: 65 };
    const plotW = w - padding.left - padding.right;
    const plotH = h - padding.top - padding.bottom;
    if (plotW <= 10 || plotH <= 10) return;

    const visibleRows = this.getFilteredAndSortedHeatmapRows();
    const cols = heatmap.timestamps.length;
    const rows = visibleRows.length;
    if (rows === 0) return;
    const cellW = plotW / cols;
    const cellH = plotH / rows;

    this.heatmapLayout = {
      w, h, dpr, padding, plotW, plotH, cols, rows, cellW, cellH, visibleRows
    };

    const lut = this.initHeatmapColorLUT();
    const matrix = heatmap.matrix;
    const metricDim = heatmap.metric_dimension || this.activeChartState.metricDimension || "util";

    // 1. 快速批量渲染热力图矩阵单元格
    for (let r = 0; r < rows; r++) {
      const origCoreIdx = visibleRows[r];
      const rowY = padding.top + r * cellH;
      const rowData = matrix[origCoreIdx];
      if (!rowData) continue;
      const coreName = heatmap.cores ? heatmap.cores[origCoreIdx] : "";
      const ds = this.getDeviceSummaryByName(coreName);

      for (let c = 0; c < cols; c++) {
        const val = rowData[c] || 0;
        const colX = padding.left + c * cellW;
        const normVal = this.getNormalizedHeatmapValue(val, metricDim, ds);
        const colorIdx = Math.min(100, Math.max(0, Math.round(normVal)));
        ctx.fillStyle = lut[colorIdx];
        ctx.fillRect(colX, rowY, Math.ceil(cellW), Math.ceil(cellH));
      }
    }

    // 2. Y 轴：绘制核心标签与行分割线 (分批或<=32核时行高充裕，逐行显式渲染并标注异常根因色点)
    ctx.font = rows <= 16 ? "bold 11px monospace" : (rows <= 32 ? "10px monospace" : "9px monospace");
    ctx.textAlign = "right";
    ctx.textBaseline = "middle";

    let step = 1;
    if (rows > 64) step = 16;
    else if (rows > 32) step = 8;
    else if (rows > 16) step = 2;
    else step = 1;

    for (let r = 0; r < rows; r++) {
      const origCoreIdx = visibleRows[r];
      const coreName = heatmap.cores[origCoreIdx] || `cpu${origCoreIdx}`;
      const rowY = padding.top + r * cellH + cellH / 2;
      const isAnchor = (r % step === 0) || (r === rows - 1) || rows <= 32;

      if (isAnchor) {
        const cs = heatmap.core_summaries ? heatmap.core_summaries[origCoreIdx] : null;
        const ds = this.getDeviceSummaryByName(coreName);
        if (ds) {
          if (ds.dominant_cause === "slow_disk" || ds.slow_disk_score >= 70) {
            ctx.fillStyle = "#ef4444";
          } else if (ds.dominant_cause === "saturated" || ds.peak_util >= 90) {
            ctx.fillStyle = "#f59e0b";
          } else if (ds.dominant_cause === "skew") {
            ctx.fillStyle = "#c084fc";
          } else {
            ctx.fillStyle = "#94a3b8";
          }
        } else if (cs) {
          if (cs.dominant_cause === "soft" || cs.peak_soft >= 30) {
            ctx.fillStyle = "#ef4444";
          } else if (cs.dominant_cause === "iowait" || cs.peak_iowait >= 25) {
            ctx.fillStyle = "#c084fc";
          } else if (cs.dominant_cause === "steal" || cs.peak_steal >= 10) {
            ctx.fillStyle = "#f43f5e";
          } else if (cs.peak_util >= 90) {
            ctx.fillStyle = "#f59e0b";
          } else {
            ctx.fillStyle = "#94a3b8";
          }
        } else {
          ctx.fillStyle = "#94a3b8";
        }
        ctx.fillText(coreName, padding.left - 6, rowY);

        // 微弱横向分隔参考线
        const hmTheme = this.getThemeTokens ? this.getThemeTokens() : { gridLine: "rgba(255, 255, 255, 0.06)", axisLine: "rgba(255, 255, 255, 0.15)", textDim: "#64748b", textMuted: "#cbd5e1" };
        ctx.strokeStyle = hmTheme.gridLine;
        ctx.lineWidth = 1;
        ctx.beginPath();
        ctx.moveTo(padding.left, padding.top + r * cellH);
        ctx.lineTo(padding.left + plotW, padding.top + r * cellH);
        ctx.stroke();
      }
    }

    // 3. X 轴：绘制时间刻度
    const hmAxisTheme = this.getThemeTokens ? this.getThemeTokens() : { gridLine: "rgba(255, 255, 255, 0.06)", axisLine: "rgba(255, 255, 255, 0.15)", textDim: "#64748b", textMuted: "#cbd5e1" };
    const maxTimeTicks = Math.min(8, Math.floor(plotW / 120));
    ctx.textAlign = "center";
    ctx.textBaseline = "top";

    for (let i = 0; i <= maxTimeTicks; i++) {
      const colIdx = Math.min(cols - 1, Math.round((i / maxTimeTicks) * (cols - 1)));
      const rawTime = heatmap.timestamps[colIdx];
      const xPos = padding.left + colIdx * cellW + cellW / 2;

      // 纵向时间辅助网格线
      ctx.strokeStyle = hmAxisTheme.gridLine;
      ctx.lineWidth = 1;
      ctx.beginPath();
      ctx.moveTo(xPos, padding.top);
      ctx.lineTo(xPos, padding.top + plotH);
      ctx.stroke();

      const tInfo = this.formatChartXAxisTime(rawTime);
      if (tInfo && tInfo.date) {
        ctx.fillStyle = hmAxisTheme.textDim;
        ctx.font = "10px monospace";
        ctx.fillText(tInfo.date, xPos, padding.top + plotH + 8);
        ctx.fillStyle = hmAxisTheme.textMuted;
        ctx.font = "11px monospace";
        ctx.fillText(tInfo.time, xPos, padding.top + plotH + 21);
      } else {
        ctx.fillStyle = hmAxisTheme.textMuted;
        ctx.font = "11px monospace";
        ctx.fillText(tInfo ? (tInfo.time || tInfo.full) : rawTime, xPos, padding.top + plotH + 12);
      }
    }

    // 4. 外边框
    ctx.strokeStyle = hmAxisTheme.axisLine;
    ctx.lineWidth = 1;
    ctx.strokeRect(padding.left, padding.top, plotW, plotH);
  },

  drawHeatmapOverlay() {
    const overlayCanvas = document.getElementById("chart-overlay-canvas");
    const quantilesOverlayCanvas = document.getElementById("chart-quantiles-overlay-canvas");
    const layout = this.heatmapLayout;
    if (!layout || !overlayCanvas) return;

    const { w, h, dpr, padding, plotW, plotH, cols, rows, cellW, cellH, visibleRows } = layout;
    const ctx = overlayCanvas.getContext("2d");
    ctx.setTransform(1, 0, 0, 1, 0, 0);
    ctx.scale(dpr, dpr);
    ctx.clearRect(0, 0, w, h);

    let qCtx = null;
    if (quantilesOverlayCanvas) {
      qCtx = quantilesOverlayCanvas.getContext("2d");
      qCtx.setTransform(1, 0, 0, 1, 0, 0);
      qCtx.scale(dpr, dpr);
      qCtx.clearRect(0, 0, quantilesOverlayCanvas.width, quantilesOverlayCanvas.height);
    }

    const col = this.activeChartState.hoverCol;
    const row = this.activeChartState.hoverRow;
    if (col === undefined || col < 0 || col >= cols) return;

    const colX = padding.left + col * cellW + cellW / 2;

    // 1. 在主热力图上绘制纵向贯穿白色虚线十字光标
    ctx.save();
    ctx.setLineDash([3, 3]);
    ctx.strokeStyle = "rgba(255, 255, 255, 0.7)";
    ctx.lineWidth = 1;
    ctx.beginPath();
    ctx.moveTo(colX, padding.top);
    ctx.lineTo(colX, padding.top + plotH);
    ctx.stroke();
    ctx.restore();

    // 2. 在全核概览带上绘制相同的纵向十字探针与高亮点
    if (qCtx) {
      const qTop = 22;
      const qH = (quantilesOverlayCanvas.height / dpr) - qTop - 12;
      qCtx.save();
      qCtx.setLineDash([3, 3]);
      qCtx.strokeStyle = "rgba(255, 255, 255, 0.7)";
      qCtx.lineWidth = 1;
      qCtx.beginPath();
      qCtx.moveTo(colX, qTop);
      qCtx.lineTo(colX, qTop + qH);
      qCtx.stroke();
      qCtx.restore();

      const quantiles = this.activeChartData?.heatmap?.quantiles;
      if (quantiles && quantiles.max && col < quantiles.max.length) {
        const drawDot = (val, color) => {
          const y = qTop + qH - (val / 100) * qH;
          qCtx.beginPath();
          qCtx.arc(colX, y, 3, 0, Math.PI * 2);
          qCtx.fillStyle = color;
          qCtx.strokeStyle = "#ffffff";
          qCtx.lineWidth = 1;
          qCtx.fill();
          qCtx.stroke();
        };
        drawDot(quantiles.max[col], "#ef4444");
        drawDot(quantiles.p95[col], "#f59e0b");
        drawDot(quantiles.avg[col], "#38bdf8");
      }
    }

    // 3. 在主热力图上高亮悬浮的核心行与单元格
    if (row !== undefined && row >= 0 && row < rows) {
      const origCoreIdx = (visibleRows && visibleRows[row] !== undefined) ? visibleRows[row] : row;
      const coreName = this.activeChartData.heatmap.cores[origCoreIdx] || `cpu${origCoreIdx}`;
      const rowY = padding.top + row * cellH;

      // 整行半透明光晕带
      ctx.fillStyle = "rgba(56, 189, 248, 0.15)";
      ctx.fillRect(padding.left, rowY, plotW, Math.max(2, cellH));

      // 目标单元格高亮边框
      const cellX = padding.left + col * cellW;
      ctx.strokeStyle = "#ffffff";
      ctx.lineWidth = 2;
      ctx.strokeRect(cellX - 1, rowY - 1, Math.max(cellW + 2, 4), Math.max(cellH + 2, 4));

      // Y 轴悬停核心醒目发光徽章
      ctx.font = "bold 10px monospace";
      ctx.textAlign = "right";
      ctx.textBaseline = "middle";
      const textW = ctx.measureText(coreName).width;

      ctx.fillStyle = "#0284c7";
      ctx.fillRect(padding.left - textW - 12, rowY + cellH / 2 - 8, textW + 8, 16);
      ctx.fillStyle = "#ffffff";
      ctx.fillText(coreName, padding.left - 8, rowY + cellH / 2);
    }
  },

  drawChart() {
    if (this.activeChartData?.heatmap && this.activeChartState.viewMode === "heatmap") {
      this.drawQuantilesChart();
      this.drawHeatmapChart();
      this.drawHeatmapOverlay();
    } else {
      this.drawBaseChart();
      this.drawOverlayChart();
    }
  },

  drawBaseChart() {
    const canvas = document.getElementById("chart-canvas");
    const overlayCanvas = document.getElementById("chart-overlay-canvas");
    const container = document.getElementById("chart-canvas-wrapper");
    if (!canvas || !container) return;
    const ctx = canvas.getContext("2d");

    // 精准提取容器可用视口尺寸
    const rect = container.getBoundingClientRect();
    const w = Math.floor(rect.width);
    const h = Math.floor(rect.height);

    if (w <= 0 || h <= 0) {
      setTimeout(() => this.drawChart(), 50);
      return;
    }

    // Retina 高清屏自适应适配与双 Canvas 尺寸同步
    const dpr = window.devicePixelRatio || 1;
    canvas.width = w * dpr;
    canvas.height = h * dpr;
    canvas.style.width = `${w}px`;
    canvas.style.height = `${h}px`;

    if (overlayCanvas) {
      overlayCanvas.width = w * dpr;
      overlayCanvas.height = h * dpr;
      overlayCanvas.style.width = `${w}px`;
      overlayCanvas.style.height = `${h}px`;
    }

    ctx.setTransform(1, 0, 0, 1, 0, 0);
    ctx.scale(dpr, dpr);
    ctx.clearRect(0, 0, w, h);

    const data = this.activeChartData;
    const themeTokens = this.getThemeTokens ? this.getThemeTokens() : { textDim: "#64748b", textMuted: "#94a3b8" };
    if (!data || !data.x_axis || !data.x_axis.data || data.x_axis.data.length === 0) {
      ctx.fillStyle = themeTokens.textDim;
      ctx.font = "14px sans-serif";
      ctx.textAlign = "center";
      ctx.fillText("暂无有效时序数据", w / 2, h / 2);
      this.chartLayout = null;
      return;
    }

    const xPoints = data.x_axis.data;

    const padding = { top: 25, right: 35, bottom: 42, left: 60 };
    let plotW = w - padding.left - padding.right;
    let plotH = h - padding.top - padding.bottom;

    if (plotW <= 10 || plotH <= 10) return;

    // 缓存几何布局信息供交互层 (Overlay) 极速复用
    this.chartLayout = {
      w, h, dpr, padding, plotW, plotH, pointsCount: data.x_axis.data.length
    };

    // 提取当前视口内可见系列 (分组隔离与搜索过滤后的系列)
    let visibleSeries = this.getVisibleSeries();
    const selSeriesName = this.activeChartState.selectedSeries;
    const isPumpChart = (data.matched_file && data.matched_file.includes("pump")) ||
                        (this.activeChartState.ruleID && this.activeChartState.ruleID.includes("pump")) ||
                        (data.groups && data.groups.some(g => g.is_user_defined));
    if (!isPumpChart && selSeriesName && selSeriesName !== "__all__") {
      const matched = visibleSeries.filter(s => s.name === selSeriesName);
      if (matched.length > 0) visibleSeries = matched;
    }

    // 动态仲裁当前视口所有可见系列的自适应无碰撞配色
    this.resolveVisibleSeriesColors(visibleSeries);

    // 计算当前可见系列的独立 Y 轴极值 (量纲隔离)
    const curGroup = this.activeChartState.currentGroup || "";

    if (visibleSeries.length === 0) {
      const allGroups = (this.activeChartData && this.activeChartData.groups) || [];
      const userGroupMeta = allGroups.find(g => g.name === curGroup && g.isUserDefined);

      const isPump = (data.matched_file && data.matched_file.includes("pump")) ||
                     (this.activeChartState.ruleID && this.activeChartState.ruleID.includes("pump")) ||
                     (allGroups.some(g => g.isUserDefined || g.is_user_defined));
      const isAllGroup = curGroup === "__all__" || curGroup === "all" || curGroup.includes("全部");

      if (curGroup.includes("过滤")) {
        const groupMeta = allGroups.find(g => g.name.includes("过滤"));
        const totalPoints = groupMeta ? (groupMeta.count || (groupMeta.points ? groupMeta.points.length : 0)) : this.getGroupAllSeries().length;
        ctx.fillStyle = "#94a3b8";
        ctx.font = "bold 15px sans-serif";
        ctx.textAlign = "center";
        ctx.fillText(`已过滤 ${totalPoints} 个次要/低频指标点位`, w / 2, h / 2 - 14);
        ctx.fillStyle = "#64748b";
        ctx.font = "12px sans-serif";
        ctx.fillText("该分组默认不渲染图表。请在上方下拉搜索框中勾选目标点位，勾选后点击「✔ 确认展示」绘制折线图", w / 2, h / 2 + 14);
      } else if (isPump && isAllGroup) {
        const groupMeta = allGroups.find(g => g.name === curGroup || this.cleanGroupEmoji(g.name) === this.cleanGroupEmoji(curGroup));
        const totalPoints = groupMeta ? (groupMeta.count || (groupMeta.points ? groupMeta.points.length : 0)) : this.getGroupAllSeries().length;
        ctx.fillStyle = "#38bdf8";
        ctx.font = "bold 15px sans-serif";
        ctx.textAlign = "center";
        ctx.fillText(`全部点位分组 (共 ${totalPoints} 个点位)`, w / 2, h / 2 - 14);
        ctx.fillStyle = "#94a3b8";
        ctx.font = "12px sans-serif";
        ctx.fillText("全部点位默认不自动加载图表。请点击上方下拉框搜索勾选所需点位，点击「✔ 确认展示」后绘制折线图", w / 2, h / 2 + 14);
      } else if (userGroupMeta) {
        ctx.fillStyle = "#f59e0b";
        ctx.font = "bold 15px sans-serif";
        ctx.textAlign = "center";
        ctx.fillText("当前日志未匹配到该自定义分组的点位 (0 项)", w / 2, h / 2 - 16);
        ctx.fillStyle = "#94a3b8";
        ctx.font = "12px sans-serif";
        const descText = userGroupMeta.desc ? `规则说明: ${userGroupMeta.desc}` : "已按配置规则完成全量点位扫描，无匹配项";
        ctx.fillText(descText, w / 2, h / 2 + 8);
        ctx.fillStyle = "#64748b";
        ctx.font = "11px sans-serif";
        ctx.fillText("排查建议: 1. 检查正则表达式大小写 (Go 正则默认大小写敏感)  2. 确认日志中是否包含该阶段打点", w / 2, h / 2 + 28);
      } else {
        ctx.fillStyle = "#64748b";
        ctx.font = "14px sans-serif";
        ctx.textAlign = "center";
        ctx.fillText("未找到匹配指标系列", w / 2, h / 2);
      }
      this.chartLayout = null;
      return;
    }

    // 提取当前规则与服务聚类映射中的物理量纲配置并计算物理量纲与数值变换
    const isNorm = !!this.activeChartState.isNormalized;
    const { avgDeltaSec } = this.prepareSeriesDimensions(visibleSeries, data);

    // 计算 displayValues
    visibleSeries.forEach(s => {
      const arr = s.Data || s.data || [];
      if (s._isBwRate) {
        s._displayValues = arr.map(v => (typeof v === "number") ? (v / avgDeltaSec / s._rateDivisor) : 0);
      } else if (s._isQpsRate) {
        s._displayValues = arr.map(v => (typeof v === "number") ? (v / avgDeltaSec) : 0);
      } else if (s._multiplier && s._multiplier !== 1.0) {
        s._displayValues = arr.map(v => (typeof v === "number") ? (v * s._multiplier) : 0);
      } else {
        s._displayValues = arr.map(v => (typeof v === "number") ? v : 0);
      }

      // 归一化模式处理 (Min-Max 相对波动对比)
      if (isNorm) {
        let sMin = Infinity;
        let sMax = -Infinity;
        s._displayValues.forEach(v => {
          if (v < sMin) sMin = v;
          if (v > sMax) sMax = v;
        });
        const range = sMax - sMin;
        s._origMin = sMin;
        s._origMax = sMax;
        s._displayValues = s._displayValues.map(v => range > 0 ? ((v - sMin) / range) * 100 : 50);
      }
    });

    // 多维度智能仲裁与坐标轴分配
    const activeDims = new Set(visibleSeries.map(s => s._dim));
    const hasDualAxis = !isNorm && activeDims.size >= 2;

    if (isNorm) {
      visibleSeries.forEach(s => s._assignedAxis = "left");
    } else if (hasDualAxis) {
      // 存在 2 种及以上异构物理量纲：自动分离双 Y 轴
      // SRE 最佳工程实践：
      // 1. 若同时存在时延与其他量纲：左轴(主轴)分配给时延 (latency)，右轴(辅轴)分配给吞吐/请求量/错误频次 (qps, fail, sum)
      // 2. 若无时延（例如：带宽 + 请求数/通用）：右轴分配给 QPS 或通用，左轴分配给带宽
      if (activeDims.has("latency")) {
        visibleSeries.forEach(s => {
          s._assignedAxis = (s._dim === "latency") ? "left" : "right";
        });
      } else {
        const rightDim = activeDims.has("fail") ? "fail" : (activeDims.has("qps") ? "qps" : "generic");
        visibleSeries.forEach(s => {
          s._assignedAxis = (s._dim === rightDim) ? "right" : "left";
        });
      }
    } else {
      // 黄金铁律：单一量纲场景下，无论纯时延、纯带宽还是纯QPS，全量归属于左轴 (主轴)!
      visibleSeries.forEach(s => s._assignedAxis = "left");
    }

    padding.right = hasDualAxis ? 65 : 35;
    plotW = w - padding.left - padding.right;
    plotH = h - padding.top - padding.bottom;

    if (plotW <= 10 || plotH <= 10) return;

    const activeDrawnSeries = visibleSeries.filter(s => !this.isSeriesHidden(s.name));

    const isPurePercentage = !hasDualAxis && visibleSeries.length > 0 && (
      curGroup.includes("%") || 
      curGroup.includes("利用率") || 
      visibleSeries.every(s => s.unit === "%")
    );

    let minY_L = 0;
    let maxY_L = isNorm ? 100 : (isPurePercentage ? 100 : 0);
    let hasCustomMax_L = false;

    let minY_R = 0;
    let maxY_R = 0;
    let hasCustomMax_R = false;

    // 仅基于当前处于可见展示状态的折线计算动态 Y 轴极值 (隐藏的极端毛刺不干扰其余折线缩放)
    const scaleSeries = activeDrawnSeries.length > 0 ? activeDrawnSeries : visibleSeries;
    scaleSeries.forEach(s => {
      const isRight = (s._assignedAxis === "right");
      (s._displayValues || []).forEach(v => {
        if (typeof v === "number") {
          if (isRight) {
            if (v > maxY_R) { maxY_R = v; hasCustomMax_R = true; }
            if (v < minY_R) { minY_R = v; }
          } else {
            if (v > maxY_L) { maxY_L = v; hasCustomMax_L = true; }
            if (v < minY_L) { minY_L = v; }
          }
        }
      });
    });

    if (hasCustomMax_L || (!isPurePercentage && !isNorm)) maxY_L = Math.ceil(maxY_L * 1.15);
    if (maxY_L <= minY_L) maxY_L = minY_L + 10;

    if (hasCustomMax_R) maxY_R = Math.ceil(maxY_R * 1.15);
    if (maxY_R <= minY_R) maxY_R = minY_R + 10;

    this.chartLayout = {
      w, h, dpr, padding, plotW, plotH, pointsCount: data.x_axis.data.length,
      minY: minY_L, maxY: maxY_L,
      minY_L, maxY_L, minY_R, maxY_R,
      hasDualAxis
    };

    // 1. 绘制危险水位背景区 (仅限百分比饱和度维度)
    const isPercentageScale = !hasDualAxis && isPurePercentage && (maxY_L >= 90 && maxY_L <= 120);
    if (isPercentageScale) {
      const y95 = padding.top + plotH - ((95 - minY_L) / (maxY_L - minY_L)) * plotH;
      if (y95 >= padding.top && y95 <= padding.top + plotH) {
        const critGrad = ctx.createLinearGradient(0, padding.top, 0, y95);
        critGrad.addColorStop(0, "rgba(239, 68, 68, 0.18)");
        critGrad.addColorStop(1, "rgba(239, 68, 68, 0.03)");
        ctx.fillStyle = critGrad;
        ctx.fillRect(padding.left, padding.top, plotW, y95 - padding.top);
      }
    }

    // 2. 绘制水平背景网格线与坐标轴刻度 (支持双 Y 轴独立标定)
    ctx.strokeStyle = "rgba(148, 163, 184, 0.08)";
    ctx.lineWidth = 1;
    ctx.font = "11px monospace";

    const ySteps = 4;
    for (let i = 0; i <= ySteps; i++) {
      const yVal_L = minY_L + (maxY_L - minY_L) * (i / ySteps);
      const yPos = padding.top + plotH - (i / ySteps) * plotH;

      ctx.beginPath();
      ctx.moveTo(padding.left, yPos);
      ctx.lineTo(w - padding.right, yPos);
      ctx.stroke();

      // 左轴刻度文字
      ctx.textAlign = "right";
      const leftAxisSeries = visibleSeries.find(s => s._assignedAxis === "left");
      const leftIsLatency = leftAxisSeries && leftAxisSeries._isLatency;
      ctx.fillStyle = leftIsLatency ? "#ec4899" : (hasDualAxis ? "#38bdf8" : "#94a3b8");
      const labelL = isNorm ? `${Math.round(yVal_L)}%` : (yVal_L >= 1000 ? `${(yVal_L / 1000).toFixed(1)}k` : (yVal_L < 10 ? yVal_L.toFixed(1) : yVal_L.toFixed(0)));
      ctx.fillText(labelL, padding.left - 8, yPos + 4);

      // 右轴刻度文字 (仅限双轴模式)
      if (hasDualAxis) {
        ctx.textAlign = "left";
        const rightAxisSeries = visibleSeries.find(s => s._assignedAxis === "right");
        const rightUnit = rightAxisSeries?._displayUnit || "";
        ctx.fillStyle = (rightAxisSeries && rightAxisSeries._isLatency) ? "#ec4899" : "#38bdf8";
        const yVal_R = minY_R + (maxY_R - minY_R) * (i / ySteps);
        const labelR = yVal_R >= 1000 ? `${(yVal_R / 1000).toFixed(1)}k` : (yVal_R < 10 ? yVal_R.toFixed(1) : yVal_R.toFixed(0));
        ctx.fillText(labelR + (i === ySteps && rightUnit ? ` ${rightUnit}` : ""), w - padding.right + 8, yPos + 4);
      }
    }

    // 绘制轴标题标签
    ctx.font = "bold 10px monospace";
    if (isNorm) {
      ctx.fillStyle = "#38bdf8";
      ctx.textAlign = "left";
      ctx.fillText("📊 相对波动率对比 (0% ~ 100%)", padding.left, padding.top - 8);
    } else if (hasDualAxis) {
      const leftAxisSeries = visibleSeries.find(s => s._assignedAxis === "left");
      const rightAxisSeries = visibleSeries.find(s => s._assignedAxis === "right");
      const leftTitle = leftAxisSeries?._axisTitle || "左轴";
      const rightTitle = rightAxisSeries?._axisTitle || "右轴";

      ctx.fillStyle = (leftAxisSeries && leftAxisSeries._isLatency) ? "#ec4899" : "#38bdf8";
      ctx.textAlign = "left";
      ctx.fillText(`[左轴: ${leftTitle}]`, padding.left, padding.top - 8);

      ctx.fillStyle = (rightAxisSeries && rightAxisSeries._isLatency) ? "#ec4899" : "#38bdf8";
      ctx.textAlign = "right";
      ctx.fillText(`[右轴: ${rightTitle}]`, w - padding.right, padding.top - 8);
    } else {
      // 单轴模式：根据唯一/主维度绘制左轴标题标签与单位
      const firstSeries = activeDrawnSeries.find(s => s._assignedAxis === "left") || activeDrawnSeries[0] || visibleSeries[0];
      const singleTitle = firstSeries?._axisTitle || (firstSeries?._displayUnit && firstSeries._displayUnit !== "val" ? `单位: ${firstSeries._displayUnit}` : "");
      if (singleTitle) {
        ctx.fillStyle = firstSeries?._isLatency ? "#ec4899" : "#38bdf8";
        ctx.textAlign = "left";
        ctx.fillText(`[${singleTitle}]`, padding.left, padding.top - 8);
      }
    }

    // 3. 绘制 85% 与 95% 警戒阈值线 (仅在百分比指标时有效)
    if (isPercentageScale) {
      const y85 = padding.top + plotH - ((85 - minY_L) / (maxY_L - minY_L)) * plotH;
      if (y85 >= padding.top && y85 <= padding.top + plotH) {
        ctx.save();
        ctx.setLineDash([4, 4]);
        ctx.strokeStyle = "rgba(245, 158, 11, 0.6)";
        ctx.lineWidth = 1.2;
        ctx.beginPath();
        ctx.moveTo(padding.left, y85);
        ctx.lineTo(w - padding.right, y85);
        ctx.stroke();
        ctx.fillStyle = "#f59e0b";
        ctx.textAlign = "right";
        ctx.font = "10px sans-serif";
        ctx.fillText("85% 警戒", w - padding.right - 4, y85 - 4);
        ctx.restore();
      }

      const y95 = padding.top + plotH - ((95 - minY_L) / (maxY_L - minY_L)) * plotH;
      if (y95 >= padding.top && y95 <= padding.top + plotH) {
        ctx.save();
        ctx.setLineDash([5, 3]);
        ctx.strokeStyle = "rgba(239, 68, 68, 0.85)";
        ctx.lineWidth = 1.5;
        ctx.beginPath();
        ctx.moveTo(padding.left, y95);
        ctx.lineTo(w - padding.right, y95);
        ctx.stroke();
        ctx.fillStyle = "#ef4444";
        ctx.textAlign = "right";
        ctx.font = "10px sans-serif";
        ctx.fillText("95% 危险", w - padding.right - 4, y95 - 4);
        ctx.restore();
      }
    }

    // 4. 绘制 X 轴时间刻度
    ctx.textAlign = "center";
    const xStepCount = Math.min(6, xPoints.length);
    for (let i = 0; i < xStepCount; i++) {
      const idx = Math.floor(i * (xPoints.length - 1) / (xStepCount - 1 || 1));
      const xPos = padding.left + (idx / (xPoints.length - 1 || 1)) * plotW;
      const tInfo = this.formatChartXAxisTime(xPoints[idx]);

      ctx.beginPath();
      ctx.strokeStyle = "rgba(255, 255, 255, 0.15)";
      ctx.moveTo(xPos, padding.top + plotH);
      ctx.lineTo(xPos, padding.top + plotH + 4);
      ctx.stroke();

      if (tInfo.date) {
        ctx.fillStyle = "#94a3b8";
        ctx.font = "10px monospace";
        ctx.fillText(tInfo.date, xPos, padding.top + plotH + 15);
        ctx.fillStyle = "#cbd5e1";
        ctx.font = "11px monospace";
        ctx.fillText(tInfo.time, xPos, padding.top + plotH + 28);
      } else {
        ctx.fillStyle = "#cbd5e1";
        ctx.font = "11px monospace";
        ctx.fillText(tInfo.time || tInfo.full, xPos, padding.top + plotH + 18);
      }
    }

    // 5. 绘制各指标系列：面积波形渐变填充 (仅少系列启用) + 像素步长优化折线 (双 Y 轴独立映射)
    const n = xPoints.length;
    const enableAreaFill = activeDrawnSeries.length <= 5;

    activeDrawnSeries.forEach((s) => {
      const arr = s._displayValues || s.Data || s.data || [];
      if (arr.length === 0) return;

      const isRight = (s._assignedAxis === "right");
      const minY = isRight ? minY_R : minY_L;
      const maxY = isRight ? maxY_R : maxY_L;
      const strokeColor = this.getSeriesColor(s);

      // A. 面积渐变填充 (仅在指标系列 <= 5 时启用)
      if (enableAreaFill) {
        const fillAlphaStart = activeDrawnSeries.length > 3 ? "0.15" : "0.32";
        const areaGrad = ctx.createLinearGradient(0, padding.top, 0, padding.top + plotH);
        areaGrad.addColorStop(0, strokeColor + (activeDrawnSeries.length > 3 ? "28" : "55"));
        areaGrad.addColorStop(1, strokeColor + "05");

        ctx.beginPath();
        ctx.moveTo(padding.left, padding.top + plotH);

        let lastPixelX = -1;
        let pMinY = 0;
        let pMaxY = 0;

        for (let i = 0; i < n; i++) {
          const val = arr[i] !== undefined ? arr[i] : 0;
          const xPos = padding.left + (i / (n - 1 || 1)) * plotW;
          const yPos = padding.top + plotH - ((val - minY) / (maxY - minY || 1)) * plotH;
          const curPixelX = Math.round(xPos);

          if (i === 0) {
            ctx.lineTo(xPos, yPos);
            lastPixelX = curPixelX;
            pMinY = yPos;
            pMaxY = yPos;
          } else if (curPixelX === lastPixelX && n > plotW) {
            if (yPos < pMinY) pMinY = yPos;
            if (yPos > pMaxY) pMaxY = yPos;
          } else {
            if (pMinY !== pMaxY) {
              ctx.lineTo(lastPixelX, pMinY);
              ctx.lineTo(lastPixelX, pMaxY);
            }
            ctx.lineTo(xPos, yPos);
            lastPixelX = curPixelX;
            pMinY = yPos;
            pMaxY = yPos;
          }
        }
        if (pMinY !== pMaxY) {
          ctx.lineTo(lastPixelX, pMinY);
          ctx.lineTo(lastPixelX, pMaxY);
        }
        ctx.lineTo(padding.left + plotW, padding.top + plotH);
        ctx.closePath();
        ctx.fillStyle = areaGrad;
        ctx.fill();
      }

      // B. 折线绘制 (双 Y 轴精准映射与正交线型渲染)
      ctx.save();
      ctx.strokeStyle = strokeColor;
      ctx.lineWidth = activeDrawnSeries.length > 8 ? 1.5 : 2.2;
      const sMet = (s.metric || s.Metric || "").toLowerCase();
      if (sMet === "max") {
        ctx.setLineDash([5, 3]); // 峰值/长尾虚线
        ctx.lineWidth = 1.6;
      } else if (sMet === "req") {
        ctx.setLineDash([2, 2]); // 请求量点状线
        ctx.lineWidth = 1.6;
      } else if (sMet === "min") {
        ctx.setLineDash([]);
        ctx.lineWidth = 1.2;
      } else if (sMet === "fail") {
        ctx.setLineDash([]);
        ctx.lineWidth = 2.0;
      } else {
        ctx.setLineDash([]);
      }
      ctx.beginPath();

      let lastPixelX = -1;
      let pMinY = 0;
      let pMaxY = 0;

      for (let i = 0; i < n; i++) {
        const val = arr[i] !== undefined ? arr[i] : 0;
        const xPos = padding.left + (i / (n - 1 || 1)) * plotW;
        const yPos = padding.top + plotH - ((val - minY) / (maxY - minY || 1)) * plotH;
        const curPixelX = Math.round(xPos);

        if (i === 0) {
          ctx.moveTo(xPos, yPos);
          lastPixelX = curPixelX;
          pMinY = yPos;
          pMaxY = yPos;
        } else if (curPixelX === lastPixelX && n > plotW) {
          if (yPos < pMinY) pMinY = yPos;
          if (yPos > pMaxY) pMaxY = yPos;
        } else {
          if (pMinY !== pMaxY) {
            ctx.lineTo(lastPixelX, pMinY);
            ctx.lineTo(lastPixelX, pMaxY);
          }
          ctx.lineTo(xPos, yPos);
          lastPixelX = curPixelX;
          pMinY = yPos;
          pMaxY = yPos;
        }
      }
      if (pMinY !== pMaxY) {
        ctx.lineTo(lastPixelX, pMinY);
        ctx.lineTo(lastPixelX, pMaxY);
      }
      ctx.stroke();
      ctx.restore();
    });

    if (visibleSeries.length > 0 && activeDrawnSeries.length === 0) {
      ctx.fillStyle = "#94a3b8";
      ctx.font = "bold 14px sans-serif";
      ctx.textAlign = "center";
      ctx.fillText("所有已选折线均已被临时隐藏", padding.left + plotW / 2, padding.top + plotH / 2 - 12);
      ctx.fillStyle = "#64748b";
      ctx.font = "12px sans-serif";
      ctx.fillText("点击下方图例项重新显示对应折线，或点击「👁️ 全部显示」一键恢复", padding.left + plotW / 2, padding.top + plotH / 2 + 12);
    }

    // 6. 绘制突变事件波峰静态微弱圆圈与垂直警示线 (当前聚焦突变由 Overlay 层以毫秒级绘制)
    const activeAnomalies = this.getActiveAnomalies();
    if (activeAnomalies && activeAnomalies.length > 0) {
      activeAnomalies.forEach((a) => {
        if (a.index >= 0 && a.index < n) {
          const xPos = padding.left + (a.index / (n - 1 || 1)) * plotW;

          // 静态突变贯穿虚线
          ctx.save();
          ctx.setLineDash([3, 3]);
          ctx.strokeStyle = a.severity === "CRITICAL" ? "rgba(239, 68, 68, 0.45)" : "rgba(245, 158, 11, 0.45)";
          ctx.lineWidth = 1;
          ctx.beginPath();
          ctx.moveTo(xPos, padding.top);
          ctx.lineTo(xPos, padding.top + plotH);
          ctx.stroke();
          ctx.restore();

          // 在折线点位处绘制静态突变圆点
          const data = this.activeChartData;
          let targetSeries = null;
          if (data && data._seriesByName && data._seriesByName.has(a.metric)) {
            targetSeries = data._seriesByName.get(a.metric);
          } else if (data && data._seriesByTarget && a.target && data._seriesByTarget.has(a.target)) {
            targetSeries = data._seriesByTarget.get(a.target);
          } else {
            targetSeries = visibleSeries.find(s => s.name === a.metric || s.metric === a.metric || s.target === a.target);
          }
          if (targetSeries && this.isSeriesHidden(targetSeries.name)) {
            ctx.restore();
            return;
          }
          const aVal = (targetSeries && targetSeries._displayValues && typeof targetSeries._displayValues[a.index] === "number")
            ? targetSeries._displayValues[a.index]
            : (typeof a.value === "number" ? a.value : 0);
          const isRight = targetSeries && targetSeries._assignedAxis === "right";
          const aMinY = isRight ? minY_R : minY_L;
          const aMaxY = isRight ? maxY_R : maxY_L;
          const yPos = padding.top + plotH - ((aVal - aMinY) / (aMaxY - aMinY || 1)) * plotH;

          // 实心内圆
          ctx.beginPath();
          ctx.arc(xPos, yPos, 3, 0, Math.PI * 2);
          ctx.fillStyle = a.severity === "CRITICAL" ? "#ef4444" : "#f59e0b";
          ctx.strokeStyle = "#ffffff";
          ctx.lineWidth = 1;
          ctx.fill();
          ctx.stroke();
        }
      });
    }

  },

  drawOverlayChart() {
    const overlayCanvas = document.getElementById("chart-overlay-canvas");
    if (!overlayCanvas) return;
    const ctx = overlayCanvas.getContext("2d");
    const layout = this.chartLayout;
    if (!layout) {
      ctx.clearRect(0, 0, overlayCanvas.width, overlayCanvas.height);
      return;
    }

    const { w, h, dpr, padding, plotW, plotH, pointsCount: n } = layout;
    ctx.setTransform(1, 0, 0, 1, 0, 0);
    ctx.scale(dpr, dpr);
    ctx.clearRect(0, 0, w, h);

    // 1. 绘制当前聚焦的突变高亮标识 (聚焦光晕、双层圆环、醒目标签) - 毫秒级极速响应 (<0.1ms)
    const activeAnomalies = this.getActiveAnomalies();
    const curIdx = this.activeChartState.currentAnomalyIdx;
    if (activeAnomalies && activeAnomalies.length > 0 && curIdx >= 0 && curIdx < activeAnomalies.length) {
      const curAnomaly = activeAnomalies[curIdx];
      if (curAnomaly && typeof curAnomaly.index === "number" && curAnomaly.index >= 0 && curAnomaly.index < n) {
        const xPos = padding.left + (curAnomaly.index / (n - 1 || 1)) * plotW;
        const isCrit = curAnomaly.severity === "CRITICAL";
        const themeColor = isCrit ? "#ef4444" : "#f59e0b";
        const haloColor = isCrit ? "rgba(239, 68, 68, 0.35)" : "rgba(245, 158, 11, 0.35)";

        ctx.save();
        // 垂直贯穿高亮指示线
        ctx.setLineDash([4, 3]);
        ctx.strokeStyle = themeColor;
        ctx.lineWidth = 2;
        ctx.beginPath();
        ctx.moveTo(xPos, padding.top);
        ctx.lineTo(xPos, padding.top + plotH);
        ctx.stroke();

        // 对应 Y 轴位置的高亮点
        const data = this.activeChartData;
        let targetSeries = null;
        if (data && data._seriesByName && data._seriesByName.has(curAnomaly.metric)) {
          targetSeries = data._seriesByName.get(curAnomaly.metric);
        } else if (data && data._seriesByTarget && curAnomaly.target && data._seriesByTarget.has(curAnomaly.target)) {
          targetSeries = data._seriesByTarget.get(curAnomaly.target);
        } else {
          targetSeries = (this.getVisibleSeries() || []).find(s => s.name === curAnomaly.metric || s.metric === curAnomaly.metric || s.target === curAnomaly.target);
        }
        if (targetSeries && this.isSeriesHidden(targetSeries.name)) {
          ctx.restore();
          return;
        }
        const isRight = targetSeries && targetSeries._assignedAxis === "right";
        const aMinY = isRight ? (layout.minY_R ?? layout.minY ?? 0) : (layout.minY_L ?? layout.minY ?? 0);
        const aMaxY = isRight ? (layout.maxY_R ?? layout.maxY ?? 100) : (layout.maxY_L ?? layout.maxY ?? 100);
        const val = (targetSeries && targetSeries._displayValues && typeof targetSeries._displayValues[curAnomaly.index] === "number")
          ? targetSeries._displayValues[curAnomaly.index]
          : (typeof curAnomaly.value === "number" ? curAnomaly.value : 0);
        const yPos = padding.top + plotH - ((val - aMinY) / (aMaxY - aMinY || 1)) * plotH;

        // 外层醒目光晕 (12px)
        ctx.beginPath();
        ctx.arc(xPos, yPos, 12, 0, Math.PI * 2);
        ctx.fillStyle = haloColor;
        ctx.fill();

        // 中层主色实心圆 (6px)
        ctx.beginPath();
        ctx.arc(xPos, yPos, 6, 0, Math.PI * 2);
        ctx.fillStyle = themeColor;
        ctx.fill();

        // 核心白色圆心 (2.5px)
        ctx.beginPath();
        ctx.arc(xPos, yPos, 2.5, 0, Math.PI * 2);
        ctx.fillStyle = "#ffffff";
        ctx.fill();

        // 顶部小徽章: [TOP #1 sda]
        const badgeText = `TOP #${curIdx + 1} ${curAnomaly.metric || '突变'}`;
        ctx.font = "bold 10px monospace";
        const textW = ctx.measureText(badgeText).width;
        const badgeW = textW + 12;
        const badgeH = 18;
        let badgeX = xPos - badgeW / 2;
        badgeX = Math.max(padding.left, Math.min(w - padding.right - badgeW, badgeX));
        const badgeY = Math.max(4, padding.top - 20);

        ctx.fillStyle = isCrit ? "#dc2626" : "#d97706";
        ctx.beginPath();
        if (ctx.roundRect) {
          ctx.roundRect(badgeX, badgeY, badgeW, badgeH, 4);
        } else {
          ctx.rect(badgeX, badgeY, badgeW, badgeH);
        }
        ctx.fill();
        ctx.strokeStyle = "#ffffff";
        ctx.lineWidth = 1;
        ctx.setLineDash([]);
        ctx.stroke();

        ctx.fillStyle = "#ffffff";
        ctx.textAlign = "center";
        ctx.textBaseline = "middle";
        ctx.fillText(badgeText, badgeX + badgeW / 2, badgeY + badgeH / 2);

        ctx.restore();
      }
    }

    // 2. 绘制悬浮十字探针线与高亮微圆点 (交互开销 < 0.1ms)
    const hoverIdx = this.activeChartState.hoverIndex;
    if (hoverIdx >= 0 && hoverIdx < n) {
      const hoverX = padding.left + (hoverIdx / (n - 1 || 1)) * plotW;
      const isLocated = (this.activeChartState.locatedTimeIndex === hoverIdx);

      ctx.save();
      if (isLocated) {
        ctx.setLineDash([4, 2]);
        ctx.strokeStyle = "#38bdf8";
        ctx.lineWidth = 1.5;
      } else {
        ctx.setLineDash([2, 2]);
        ctx.strokeStyle = "rgba(255, 255, 255, 0.9)";
        ctx.lineWidth = 1;
      }
      ctx.beginPath();
      ctx.moveTo(hoverX, padding.top);
      ctx.lineTo(hoverX, padding.top + plotH);
      ctx.stroke();

      if (isLocated) {
        // 顶部醒目定位小微标: 📍 下钻定位
        const badgeText = "📍 下钻定位";
        ctx.font = "bold 10px monospace";
        const textW = ctx.measureText(badgeText).width;
        const badgeW = textW + 12;
        const badgeH = 18;
        let badgeX = hoverX - badgeW / 2;
        badgeX = Math.max(padding.left, Math.min(w - padding.right - badgeW, badgeX));
        const badgeY = Math.max(4, padding.top - 20);

        ctx.fillStyle = "#0284c7";
        ctx.beginPath();
        if (ctx.roundRect) {
          ctx.roundRect(badgeX, badgeY, badgeW, badgeH, 4);
        } else {
          ctx.rect(badgeX, badgeY, badgeW, badgeH);
        }
        ctx.fill();
        ctx.strokeStyle = "#38bdf8";
        ctx.lineWidth = 1;
        ctx.setLineDash([]);
        ctx.stroke();

        ctx.fillStyle = "#ffffff";
        ctx.textAlign = "center";
        ctx.textBaseline = "middle";
        ctx.fillText(badgeText, badgeX + badgeW / 2, badgeY + badgeH / 2);

        // 探针底部双层高亮光环
        ctx.beginPath();
        ctx.arc(hoverX, padding.top + plotH, 5, 0, Math.PI * 2);
        ctx.fillStyle = "rgba(56, 189, 248, 0.35)";
        ctx.fill();

        ctx.fillStyle = "#38bdf8";
        ctx.beginPath();
        ctx.arc(hoverX, padding.top + plotH, 3, 0, Math.PI * 2);
        ctx.fill();
      } else {
        // 探针底部小圆点高亮
        ctx.fillStyle = "#38bdf8";
        ctx.beginPath();
        ctx.arc(hoverX, padding.top + plotH, 2.5, 0, Math.PI * 2);
        ctx.fill();
      }
      ctx.restore();
    }

    // 3. 绘制拉框局部缩放阴影 (Brush)
    if (this.activeChartState.brushStart !== null && this.activeChartState.brushEnd !== null) {
      const bStart = Math.min(this.activeChartState.brushStart, this.activeChartState.brushEnd);
      const bEnd = Math.max(this.activeChartState.brushStart, this.activeChartState.brushEnd);
      ctx.fillStyle = "rgba(56, 189, 248, 0.25)";
      ctx.strokeStyle = "#38bdf8";
      ctx.lineWidth = 1;
      ctx.fillRect(bStart, padding.top, bEnd - bStart, plotH);
      ctx.strokeRect(bStart, padding.top, bEnd - bStart, plotH);
    }
  },

  // ================= 性能火焰图 (Flame Graph) 渲染引擎 =================

  activeFlamegraph: null,
  _flameColorCache: {},

  renderFlameGraph(flameData) {
    if (!flameData || !flameData.root) {
      const container = document.getElementById("chart-flamegraph-viewport");
      if (container) container.innerHTML = `<div style="padding: 40px; text-align: center; color: var(--text-dim);">未找到有效的调用栈树数据</div>`;
      return;
    }

    this._flameColorCache = {};
    const hasModules = Array.isArray(flameData.top_modules) && flameData.top_modules.length > 0;
    const preferModulesTab = hasModules && flameData.symbol_mode !== "symbolized";

    this.activeFlamegraph = {
      data: flameData,
      currentRoot: flameData.root,
      isIcicle: false,
      searchKw: "",
      selectedModule: "",
      moduleSortBy: "self",
      drawerTab: preferModulesTab ? "modules" : "functions",
    };

    // 重置切换按钮文字与搜索框
    const btn = document.getElementById("btn-flame-toggle-view");
    if (btn) btn.innerText = "❄️ 切换冰柱模式";

    const hotBtn = document.getElementById("btn-flame-toggle-hotfuncs");
    const drawer = document.getElementById("chart-flame-hotfuncs-drawer");
    const drawerShown = drawer && drawer.style.display !== "none";
    if (hotBtn) {
      if (preferModulesTab) {
        hotBtn.innerText = drawerShown ? "📦 收起模块排行 ▴" : "📦 模块占用排行 ▾";
      } else {
        hotBtn.innerText = drawerShown ? "📊 收起热点函数 ▴" : "📊 热点函数排行 ▾";
      }
    }

    const searchInp = document.getElementById("chart-flame-search-input");
    if (searchInp) searchInp.value = "";
    const searchBadge = document.getElementById("chart-flame-search-badge");
    if (searchBadge) searchBadge.innerText = "";

    this.renderFlameSymbolBanner(flameData);
    this.renderFlameTopModules(flameData);
    this.drawFlameGraph();
    this.renderFlameHotFuncsTable(flameData.top_functions || []);
    this.switchFlameDrawerTab(this.activeFlamegraph.drawerTab);
  },

  setupFlameEvents(viewport) {
    if (!viewport || viewport._flameEventsAttached) return;
    viewport._flameEventsAttached = true;

    // 单击块：下钻缩放调用栈
    viewport.addEventListener("click", (e) => {
      const block = e.target.closest(".flame-block");
      if (!block || !block._flameNode) return;
      e.stopPropagation();
      const state = this.activeFlamegraph;
      if (!state) return;
      state.currentRoot = block._flameNode;
      this.drawFlameGraph();
    });

    // 鼠标移入块：显示提示
    viewport.addEventListener("mouseover", (e) => {
      const block = e.target.closest(".flame-block");
      if (block && block._flameNode) {
        this.showFlameTooltip(e, block._flameNode);
      }
    });

    // 鼠标移动：跟随提示位置
    viewport.addEventListener("mousemove", (e) => {
      this.moveFlameTooltip(e);
    });

    // 鼠标移出：隐藏提示
    viewport.addEventListener("mouseout", (e) => {
      const related = e.relatedTarget;
      if (!related || !related.closest || !related.closest(".flame-block")) {
        this.hideFlameTooltip();
      }
    });

    // 离开视口：确保隐藏提示
    viewport.addEventListener("mouseleave", () => {
      this.hideFlameTooltip();
    });
  },

  drawFlameGraph() {
    const state = this.activeFlamegraph;
    if (!state || !state.data || !state.currentRoot) return;

    const viewport = document.getElementById("chart-flamegraph-viewport");
    if (!viewport) return;

    // 重绘时禁用平滑过渡，确保缩放与重置时立即精准渲染
    viewport.classList.remove("flame-animated");
    viewport.innerHTML = "";
    this.setupFlameEvents(viewport);

    const currentRoot = state.currentRoot;
    const isIcicle = state.isIcicle;
    const searchKw = state.searchKw;

    // 展平当前根节点的各层级
    const levels = [];
    function traverse(node, depth, leftPct, widthPct) {
      if (widthPct < 0.04) return; // 过于细小忽略
      if (!levels[depth]) levels[depth] = [];
      levels[depth].push({ node, leftPct, widthPct });

      if (node.children && node.children.length > 0 && node.value > 0) {
        let childLeft = leftPct;
        for (const ch of node.children) {
          const chWidth = (ch.value / node.value) * widthPct;
          traverse(ch, depth + 1, childLeft, chWidth);
          childLeft += chWidth;
        }
      }
    }

    traverse(currentRoot, 0, 0, 100);

    const maxDepth = levels.length;
    const canvasHeight = Math.max(280, maxDepth * 21 + 24);
    viewport.style.height = `${canvasHeight}px`;

    const fragment = document.createDocumentFragment();

    for (let d = 0; d < maxDepth; d++) {
      const rowItems = levels[d] || [];
      const yIdx = isIcicle ? d : (maxDepth - 1 - d);
      const topPx = yIdx * 21 + 12;

      const rowEl = document.createElement("div");
      rowEl.className = "flame-row";
      rowEl.setAttribute("data-depth", String(d));
      rowEl.style.top = `${topPx}px`;

      for (const item of rowItems) {
        const el = document.createElement("div");
        el.className = "flame-block";
        el.style.left = `${item.leftPct}%`;
        el.style.width = `${Math.max(item.widthPct, 0.08)}%`;
        el.style.backgroundColor = this.getFlameColor(item.node.name, item.node.module);
        el.innerText = item.node.name;
        const modLabel = item.node.module && item.node.module !== "process" ? ` [${item.node.module}]` : "";
        el.title = `${item.node.name}${modLabel} (${item.node.value.toLocaleString()} 样本, 总计 ${item.node.percent}% / 自身 ${item.node.self_percent || 0}%)`;
        el._flameNode = item.node;

        const hasFilter = Boolean(searchKw || state.selectedModule);
        if (hasFilter) {
          if (this.doesFlameNodeMatchFilter(item.node, searchKw, state.selectedModule)) {
            el.classList.add("highlight");
          } else {
            el.classList.add("dimmed");
          }
        }

        rowEl.appendChild(el);
      }

      fragment.appendChild(rowEl);
    }

    viewport.appendChild(fragment);

    // 更新重置缩放按钮状态
    const resetBtn = document.getElementById("btn-flame-reset-zoom");
    if (resetBtn) {
      if (currentRoot === state.data.root) {
        resetBtn.style.opacity = "0.5";
        resetBtn.title = "已处于全景根调用栈";
      } else {
        resetBtn.style.opacity = "1";
        resetBtn.title = `当前聚焦: ${currentRoot.name}，点击还原至全景`;
      }
    }
  },

  getFlameColor(name, module) {
    if (!this._flameColorCache) this._flameColorCache = {};
    const modRaw = module || "";
    const mod = modRaw.toLowerCase();
    const isProcess = mod === "process";
    const key = isProcess ? `proc:${name}` : (mod ? `mod:${mod}` : `sym:${name}`);
    if (this._flameColorCache[key]) {
      return this._flameColorCache[key];
    }

    const hashStr = (str) => {
      let hash = 0;
      for (let i = 0; i < str.length; i++) {
        hash = str.charCodeAt(i) + ((hash << 5) - hash);
      }
      return hash;
    };

    const hSeed = isProcess ? hashStr(name) : hashStr(mod || name);
    let h, s, l;
    if (isProcess) {
      // 进程根节点：稳重靛蓝/石板蓝
      h = 212 + Math.abs(hSeed % 16);
      s = 58 + (Math.abs(hSeed) % 14);
      l = 40 + (Math.abs(hSeed >> 2) % 10);
    } else if (mod === "[unknown]" || mod === "unknown" || (name === "[unknown]" && !mod)) {
      // 未映射匿名区域：中性低饱和灰
      h = 215;
      s = 14;
      l = 36;
    } else if (mod.includes("kernel") || mod.includes("vmlinux") || mod.endsWith(".ko") || name.startsWith("sys_") || name.startsWith("do_")) {
      // 内核态 / .ko 驱动：深红至鲜橙色 (Hue: 6 ~ 24)
      h = Math.abs(hSeed % 18) + 6;
      s = 78 + (Math.abs(hSeed) % 14);
      l = 42 + (Math.abs(hSeed >> 2) % 10);
    } else if (mod.includes("anon") || mod.includes("jit") || mod.includes("dalvik") || mod.endsWith(".oat") || mod.endsWith(".odex") || mod.endsWith(".vdex") || mod.endsWith(".dex") || mod.endsWith(".art")) {
      // ART / JIT / 匿名可执行页：紫色系 (Hue: 266 ~ 292)
      h = 266 + Math.abs(hSeed % 26);
      s = 68 + (Math.abs(hSeed) % 16);
      l = 44 + (Math.abs(hSeed >> 2) % 10);
    } else if (mod.includes("libc") || mod.includes("libm.") || mod.includes("libpthread") || mod.includes("ld-linux") || mod.includes("/system/lib") || mod.includes("/apex/")) {
      // 系统基础动态库：青蓝/钢蓝 (Hue: 188 ~ 210)
      h = 188 + Math.abs(hSeed % 22);
      s = 68 + (Math.abs(hSeed) % 14);
      l = 40 + (Math.abs(hSeed >> 2) % 10);
    } else if (mod) {
      // 业务/厂商 .so 与可执行二进制：按模块名稳定着色，高区分度琥珀/翠绿/青绿/珊瑚区间
      const palette = [32, 46, 142, 160, 174, 24, 96, 128, 338, 18];
      const baseH = palette[Math.abs(hSeed) % palette.length];
      h = (baseH + Math.abs((hSeed >> 3) % 9)) % 360;
      s = 72 + (Math.abs(hSeed) % 16);
      l = 40 + (Math.abs(hSeed >> 2) % 10);
    } else {
      // 无模块折叠栈：暖珊瑚橙
      h = Math.abs(hSeed % 26) + 15;
      s = 78 + (Math.abs(hSeed) % 18);
      l = 46 + (Math.abs(hSeed >> 2) % 12);
    }
    const color = `hsl(${h}, ${s}%, ${l}%)`;
    this._flameColorCache[key] = color;
    return color;
  },

  getFlameModuleCategory(mod) {
    const m = (mod || "").toLowerCase();
    if (!m || m === "[unknown]" || m === "unknown") return { key: "unknown", label: "UNKNOWN" };
    if (m.includes("kernel") || m.includes("vmlinux") || m.endsWith(".ko") || m.startsWith("[kernel")) return { key: "kernel", label: "KERNEL" };
    if (m.includes("anon") || m.includes("jit") || m.includes("dalvik") || m.endsWith(".oat") || m.endsWith(".odex") || m.endsWith(".vdex") || m.endsWith(".dex") || m.endsWith(".art")) return { key: "jit", label: "JIT/ART" };
    if (m.endsWith(".so") || m.includes(".so.") || m.includes(".so!")) return { key: "so", label: "SO" };
    return { key: "binary", label: "BIN" };
  },

  showFlameTooltip(e, node) {
    const tip = document.getElementById("chart-flamegraph-tooltip");
    if (!tip) return;
    const state = this.activeFlamegraph;
    const rootVal = state && state.currentRoot && state.currentRoot !== state.data?.root ? (state.currentRoot.value || 1) : 0;
    const subPct = rootVal > 0 ? ((node.value / rootVal) * 100).toFixed(2) : null;
    const modCat = node.module && node.module !== "process" ? this.getFlameModuleCategory(node.module) : null;
    tip.style.display = "block";
    tip.innerHTML = `
      <div style="font-weight: 700; color: #38bdf8; font-size: 13px; margin-bottom: 4px; font-family: monospace; word-break: break-all;">${this.escape(node.name)}</div>
      ${node.module ? `<div style="color: #94a3b8; font-size: 11px; margin-bottom: 6px; word-break: break-all;">📦 ${node.module === "process" ? "进程根节点" : `模块/路径${modCat ? ` [${modCat.label}]` : ""}`}: <span style="color: #f1f5f9; font-family: monospace;">${this.escape(node.module)}</span></div>` : ""}
      <div style="display: flex; flex-direction: column; gap: 3px; font-size: 11px;">
        <div>总调用采样 (Total): <strong style="color: #f8fafc;">${node.value.toLocaleString()}</strong> <span style="color: #38bdf8;">(${node.percent}%)</span>${subPct !== null ? ` <span style="color: #94a3b8;">· 当前视图 ${subPct}%</span>` : ""}</div>
        <div>自身耗时采样 (Self): <strong style="color: #f8fafc;">${node.self.toLocaleString()}</strong> <span style="color: #f59e0b;">(${node.self_percent}%)</span></div>
      </div>
      <div style="color: #64748b; margin-top: 6px; font-size: 10px; border-top: 1px dashed rgba(255,255,255,0.12); padding-top: 4px;">💡 点击此块可下钻放大调用栈，点击“重置缩放”还原</div>
    `;
    this.moveFlameTooltip(e);
  },

  moveFlameTooltip(e) {
    const tip = document.getElementById("chart-flamegraph-tooltip");
    if (!tip || tip.style.display === "none") return;
    const x = e.clientX + 14;
    const y = e.clientY + 14;
    const winW = window.innerWidth;
    const winH = window.innerHeight;
    const tipW = tip.offsetWidth || 300;
    const tipH = tip.offsetHeight || 120;

    tip.style.left = `${(x + tipW > winW ? Math.max(10, x - tipW - 20) : x)}px`;
    tip.style.top = `${(y + tipH > winH ? Math.max(10, y - tipH - 20) : y)}px`;
  },

  hideFlameTooltip() {
    const tip = document.getElementById("chart-flamegraph-tooltip");
    if (tip) tip.style.display = "none";
  },

  resetFlameZoom() {
    if (!this.activeFlamegraph || !this.activeFlamegraph.data) return;
    this.activeFlamegraph.currentRoot = this.activeFlamegraph.data.root;
    this.drawFlameGraph();
  },

  toggleFlameViewDirection() {
    const state = this.activeFlamegraph;
    if (!state) return;
    state.isIcicle = !state.isIcicle;
    const isIcicle = state.isIcicle;

    const btn = document.getElementById("btn-flame-toggle-view");
    if (btn) {
      btn.innerText = isIcicle ? "🔥 切换火焰模式" : "❄️ 切换冰柱模式";
    }

    const viewport = document.getElementById("chart-flamegraph-viewport");
    if (!viewport) return;

    const rows = viewport.querySelectorAll(".flame-row");
    const maxDepth = rows.length;
    if (maxDepth === 0) {
      this.drawFlameGraph();
      return;
    }

    // 启用 CSS 硬件加速过渡动画，实现丝滑切换且无需重构全量 DOM
    viewport.classList.add("flame-animated");

    rows.forEach((row) => {
      const d = parseInt(row.getAttribute("data-depth") || "0", 10);
      const yIdx = isIcicle ? d : (maxDepth - 1 - d);
      row.style.top = `${yIdx * 21 + 12}px`;
    });

    // 智能滚动：冰柱模式聚焦顶部根节点，火焰模式聚焦底部根调用栈
    if (viewport.scrollHeight > viewport.clientHeight) {
      viewport.scrollTo({
        top: isIcicle ? 0 : (viewport.scrollHeight - viewport.clientHeight),
        behavior: "smooth",
      });
    }
  },

  doesFlameNodeMatchFilter(node, kw, selectedModule) {
    if (!node) return false;
    const modMatched = !selectedModule || node.module === selectedModule || node.name === selectedModule;
    if (!modMatched) return false;
    if (!kw) return true;
    const nameHit = node.name && node.name.toLowerCase().includes(kw);
    const modHit = node.module && node.module.toLowerCase().includes(kw);
    return Boolean(nameHit || modHit);
  },

  updateFlameHighlights() {
    const state = this.activeFlamegraph;
    if (!state) return;
    const kw = state.searchKw || "";
    const selectedModule = state.selectedModule || "";
    const hasFilter = Boolean(kw || selectedModule);
    const viewport = document.getElementById("chart-flamegraph-viewport");
    if (!viewport) return;
    const blocks = viewport.querySelectorAll(".flame-block");
    blocks.forEach((el) => {
      const node = el._flameNode;
      if (!hasFilter) {
        el.classList.remove("highlight");
        el.classList.remove("dimmed");
      } else if (this.doesFlameNodeMatchFilter(node, kw, selectedModule)) {
        el.classList.add("highlight");
        el.classList.remove("dimmed");
      } else {
        el.classList.remove("highlight");
        el.classList.add("dimmed");
      }
    });
  },

  updateFlameFilterBadge() {
    const state = this.activeFlamegraph;
    const badge = document.getElementById("chart-flame-search-badge");
    if (!badge || !state || !state.data) return;
    const kw = state.searchKw || "";
    const selectedModule = state.selectedModule || "";
    if (!kw && !selectedModule) {
      badge.innerText = "";
      return;
    }
    let matchedCount = 0;
    let matchedSamples = 0;
    const countMatch = (n) => {
      if (this.doesFlameNodeMatchFilter(n, kw, selectedModule)) {
        matchedCount++;
        matchedSamples += n.self || 0;
      }
      if (n.children) n.children.forEach(countMatch);
    };
    countMatch(state.data.root);
    const total = state.data.total_samples || 1;
    const pct = ((matchedSamples / total) * 100).toFixed(2);
    if (selectedModule) {
      const modEntry = (state.data.top_modules || []).find((m) => (m.full_path || m.module) === selectedModule);
      if (modEntry && !kw) {
        badge.innerText = `已聚焦模块 ${modEntry.module}: 自身 ${modEntry.self_percent}% · 调用链覆盖 ${modEntry.total_percent}%`;
        return;
      }
    }
    badge.innerText = `命中 ${matchedCount} 节点，累计自身采样: ${matchedSamples.toLocaleString()} (${pct}%)`;
  },

  onFlameSearchInput(e) {
    if (!this.activeFlamegraph) return;
    const kw = (e.target.value || "").trim().toLowerCase();
    this.activeFlamegraph.searchKw = kw;
    this.updateFlameFilterBadge();
    this.updateFlameHighlights();
  },

  clearFlameSearch() {
    const inp = document.getElementById("chart-flame-search-input");
    if (inp) inp.value = "";
    if (this.activeFlamegraph) {
      this.activeFlamegraph.searchKw = "";
    }
    this.updateFlameFilterBadge();
    this.updateFlameHighlights();
  },

  renderFlameSymbolBanner(flameData) {
    const banner = document.getElementById("chart-flame-symbol-banner");
    if (!banner) return;
    const mode = flameData?.symbol_mode || "";
    const notice = flameData?.symbol_notice || "";
    if (mode !== "dso_only" && mode !== "mixed" && !notice) {
      banner.style.display = "none";
      banner.innerHTML = "";
      return;
    }
    const modeTag = mode === "dso_only" ? "🛡️ 无符号安全模式 (按 SO/二进制聚合)" : (mode === "mixed" ? "🧩 混合符号模式" : "🛡️ 符号隔离模式");
    banner.style.display = "flex";
    banner.innerHTML = `
      <span><strong style="color: #38bdf8;">${this.escape(modeTag)}</strong> · ${this.escape(notice || "已屏蔽解析端宿主机符号，按目标设备动态库/二进制归属展示。")}</span>
      <span style="color: #94a3b8; font-size: 11px;">涉及模块 ${(flameData.top_modules || []).length} 个 · 进程 ${(flameData.processes || []).length} 个</span>
    `;
  },

  getSortedFlameModules() {
    const state = this.activeFlamegraph;
    const list = (state && state.data && Array.isArray(state.data.top_modules)) ? state.data.top_modules.slice() : [];
    const sortBy = state ? state.moduleSortBy : "self";
    list.sort((a, b) => {
      if (sortBy === "total") {
        if ((b.total_samples || 0) !== (a.total_samples || 0)) return (b.total_samples || 0) - (a.total_samples || 0);
        return (b.self_samples || 0) - (a.self_samples || 0);
      }
      if ((b.self_samples || 0) !== (a.self_samples || 0)) return (b.self_samples || 0) - (a.self_samples || 0);
      return (b.total_samples || 0) - (a.total_samples || 0);
    });
    return list;
  },

  setFlameModuleSort(sortBy) {
    if (!this.activeFlamegraph) return;
    this.activeFlamegraph.moduleSortBy = sortBy === "total" ? "total" : "self";
    const selfBtn = document.getElementById("btn-flame-mod-sort-self");
    const totalBtn = document.getElementById("btn-flame-mod-sort-total");
    if (selfBtn) {
      if (this.activeFlamegraph.moduleSortBy === "self") selfBtn.classList.add("active");
      else selfBtn.classList.remove("active");
    }
    if (totalBtn) {
      if (this.activeFlamegraph.moduleSortBy === "total") totalBtn.classList.add("active");
      else totalBtn.classList.remove("active");
    }
    this.renderFlameTopModules(this.activeFlamegraph.data);
  },

  toggleFlameModuleFilter(moduleFullPath) {
    const state = this.activeFlamegraph;
    if (!state || !moduleFullPath) return;
    state.selectedModule = state.selectedModule === moduleFullPath ? "" : moduleFullPath;
    this.renderFlameTopModules(state.data);
    this.updateFlameFilterBadge();
    this.updateFlameHighlights();
  },

  clearFlameModuleFilter() {
    const state = this.activeFlamegraph;
    if (!state) return;
    state.selectedModule = "";
    this.renderFlameTopModules(state.data);
    this.updateFlameFilterBadge();
    this.updateFlameHighlights();
  },

  renderFlameTopModules(flameData) {
    const strip = document.getElementById("chart-flame-top-modules-strip");
    const listEl = document.getElementById("chart-flame-top-modules-list");
    const clearBtn = document.getElementById("btn-flame-clear-mod-filter");
    const modList = this.getSortedFlameModules();

    if (!strip || !listEl) return;
    if (!flameData || modList.length === 0) {
      strip.style.display = "none";
      listEl.innerHTML = "";
      this.renderFlameHotModulesTable([]);
      return;
    }

    strip.style.display = "flex";
    listEl.innerHTML = "";
    const selected = this.activeFlamegraph ? this.activeFlamegraph.selectedModule : "";
    const sortBy = this.activeFlamegraph ? this.activeFlamegraph.moduleSortBy : "self";
    if (clearBtn) clearBtn.style.display = selected ? "inline-flex" : "none";

    const topChips = modList.slice(0, 8);
    topChips.forEach((mod) => {
      const targetKey = mod.full_path || mod.module;
      const pct = sortBy === "total" ? (mod.total_percent || 0) : (mod.self_percent || 0);
      const samples = sortBy === "total" ? (mod.total_samples || 0) : (mod.self_samples || 0);
      const cat = mod.category || this.getFlameModuleCategory(targetKey).key;
      const catLabel = this.getFlameModuleCategory(targetKey).label;
      const chip = document.createElement("button");
      chip.type = "button";
      chip.className = "flame-mod-chip";
      if (selected && selected === targetKey) {
        chip.classList.add("active");
      }
      chip.setAttribute("data-module-path", targetKey);
      chip.title = `${targetKey} | 自身 ${mod.self_samples.toLocaleString()} (${mod.self_percent}%) · 总调用 ${mod.total_samples.toLocaleString()} (${mod.total_percent}%)`;
      chip.innerHTML = `
        <span class="flame-cat-badge flame-cat-badge--${this.escape(cat)}">${this.escape(catLabel)}</span>
        <span class="flame-mod-chip-name">${this.escape(mod.module)}</span>
        <span class="flame-mod-chip-pct">${pct}%</span>
        <span style="color: #94a3b8; font-size: 10px;">(${samples.toLocaleString()})</span>
        <span class="flame-mod-chip-bar" style="width: ${Math.min(100, Math.max(4, pct))}%;"></span>
      `;
      chip.addEventListener("click", () => {
        this.toggleFlameModuleFilter(targetKey);
      });
      listEl.appendChild(chip);
    });

    this.renderFlameHotModulesTable(modList);
  },

  renderFlameHotModulesTable(modList) {
    const tbody = document.getElementById("chart-flame-hotmodules-tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    if (!modList || modList.length === 0) {
      tbody.innerHTML = `<tr><td colspan="9" style="text-align: center; color: var(--text-dim); padding: 12px;">无模块占用统计数据</td></tr>`;
      return;
    }

    const selected = this.activeFlamegraph ? this.activeFlamegraph.selectedModule : "";
    modList.forEach((mod, idx) => {
      const targetKey = mod.full_path || mod.module;
      const cat = mod.category || this.getFlameModuleCategory(targetKey).key;
      const catLabel = this.getFlameModuleCategory(targetKey).label;
      const tr = document.createElement("tr");
      tr.style.cursor = "pointer";
      if (selected && selected === targetKey) {
        tr.style.background = "rgba(225, 29, 72, 0.16)";
      }
      tr.title = `点击在火焰图中高亮模块 [${targetKey}]`;
      tr.innerHTML = `
        <td style="color: var(--text-dim); font-weight: 500;">${idx + 1}</td>
        <td style="font-family: monospace; color: #38bdf8; font-weight: 600;">${this.escape(mod.module)}</td>
        <td><span class="flame-cat-badge flame-cat-badge--${this.escape(cat)}">${this.escape(catLabel)}</span></td>
        <td style="font-family: monospace; color: #94a3b8; word-break: break-all;">${this.escape(targetKey)}</td>
        <td><strong>${(mod.self_samples || 0).toLocaleString()}</strong></td>
        <td><span style="color: #f59e0b; font-weight: 600;">${mod.self_percent || 0}%</span></td>
        <td>${(mod.total_samples || 0).toLocaleString()}</td>
        <td style="color: var(--text-dim);">${mod.total_percent || 0}%</td>
        <td style="color: #cbd5e1;">${this.escape((mod.top_processes || []).join("、") || "-")}</td>
      `;
      tr.addEventListener("click", () => {
        this.toggleFlameModuleFilter(targetKey);
      });
      tbody.appendChild(tr);
    });
  },

  switchFlameDrawerTab(tab) {
    const targetTab = tab === "modules" ? "modules" : "functions";
    if (this.activeFlamegraph) {
      this.activeFlamegraph.drawerTab = targetTab;
    }
    const modBtn = document.getElementById("btn-flame-tab-modules");
    const funcBtn = document.getElementById("btn-flame-tab-funcs");
    const modWrap = document.getElementById("chart-flame-hotmodules-table-wrap");
    const funcWrap = document.getElementById("chart-flame-hotfuncs-table-wrap");
    if (modBtn) {
      if (targetTab === "modules") modBtn.classList.add("active");
      else modBtn.classList.remove("active");
    }
    if (funcBtn) {
      if (targetTab === "functions") funcBtn.classList.add("active");
      else funcBtn.classList.remove("active");
    }
    if (modWrap) modWrap.style.display = targetTab === "modules" ? "block" : "none";
    if (funcWrap) funcWrap.style.display = targetTab === "functions" ? "block" : "none";
  },

  openFlameModulesDrawer() {
    const drawer = document.getElementById("chart-flame-hotfuncs-drawer");
    const btn = document.getElementById("btn-flame-toggle-hotfuncs");
    if (drawer) drawer.style.display = "block";
    this.switchFlameDrawerTab("modules");
    if (btn) btn.innerText = "📦 收起模块排行 ▴";
  },

  toggleFlameHotFuncsDrawer() {
    const drawer = document.getElementById("chart-flame-hotfuncs-drawer");
    const btn = document.getElementById("btn-flame-toggle-hotfuncs");
    if (!drawer) return;
    const isShown = drawer.style.display !== "none";
    drawer.style.display = isShown ? "none" : "block";
    const preferModules = this.activeFlamegraph && this.activeFlamegraph.drawerTab === "modules";
    if (btn) {
      if (preferModules) {
        btn.innerText = isShown ? "📦 模块占用排行 ▾" : "📦 收起模块排行 ▴";
      } else {
        btn.innerText = isShown ? "📊 热点函数排行 ▾" : "📊 收起热点函数 ▴";
      }
    }
  },

  renderFlameHotFuncsTable(hotList) {
    const tbody = document.getElementById("chart-flame-hotfuncs-tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    if (!hotList || hotList.length === 0) {
      tbody.innerHTML = `<tr><td colspan="7" style="text-align: center; color: var(--text-dim); padding: 12px;">无热点函数统计数据</td></tr>`;
      return;
    }

    hotList.forEach((fn, idx) => {
      const tr = document.createElement("tr");
      tr.style.cursor = "pointer";
      tr.title = `点击在火焰图中快速定位并高亮 [${fn.name}]`;
      tr.innerHTML = `
        <td style="color: var(--text-dim); font-weight: 500;">${idx + 1}</td>
        <td style="font-family: monospace; color: #38bdf8; font-weight: 500;">${this.escape(fn.name)}</td>
        <td style="color: #94a3b8;">${this.escape(fn.module || "-")}</td>
        <td><strong>${fn.self_samples.toLocaleString()}</strong></td>
        <td><span style="color: #f59e0b; font-weight: 600;">${fn.self_percent}%</span></td>
        <td>${fn.total_samples.toLocaleString()}</td>
        <td style="color: var(--text-dim);">${fn.total_percent}%</td>
      `;
      tr.addEventListener("click", () => {
        const inp = document.getElementById("chart-flame-search-input");
        if (inp) {
          inp.value = fn.name;
          this.onFlameSearchInput({ target: inp });
        }
      });
      tbody.appendChild(tr);
    });
  },

  // ================= 归档包图表全景工作台与多节点共图对比系统 =================

  galleryState: {
    archiveID: null,
    archiveName: "",
    totalCharts: 0,
    categories: [],
    nodes: [],
    families: [],
    charts: [],
    activeCategory: "__all__",
    selectedNodes: new Set(),
    searchQuery: "",
    activeView: "families", // "families" | "compare"
    isMaximized: true,

    // 多节点共图对比状态
    currentFamily: null,
    compareFilePaths: [],
    compareNodes: [],
    compareGroup: "",
    compareData: null,
    compareMetrics: new Set(),
    compareDevice: "",
    colorPalette: [
      "#38bdf8", "#f97316", "#10b981", "#a855f7",
      "#f43f5e", "#eab308", "#06b6d4", "#6366f1"
    ],
  },

  async openArchiveChartsGallery(archiveID, chartFilter = "") {
    if (!archiveID) return;
    this.galleryState.charts = [];
    this.galleryState.families = [];
    this.galleryState.archiveID = archiveID;
    this.galleryState.activeCategory = "__all__";
    this.galleryState.selectedNodes.clear();
    this.galleryState.searchQuery = chartFilter ? chartFilter.trim().toLowerCase() : "";
    this.galleryState.activeView = "families";
    this.galleryState.compareData = null;
    this.galleryState.currentFamily = null;
    this.galleryState.compareGroup = "";

    const modal = document.getElementById("modal-archive-charts-gallery");
    if (!modal) return;
    modal.classList.add("active");
    modal.style.display = "flex";

    // 默认全屏最大化打开
    this.setGalleryMaximized(true);

    const searchInp = document.getElementById("gallery-search-input");
    if (searchInp) searchInp.value = chartFilter || "";

    this.switchGalleryActiveView("families");

    await this.loadArchiveAvailableCharts(archiveID);
  },

  setGalleryMaximized(maximized = true) {
    const modal = document.getElementById("modal-archive-charts-gallery");
    const icon = document.getElementById("icon-gallery-maximize");
    const btn = document.getElementById("btn-gallery-maximize");
    if (!modal) return;

    if (maximized) {
      modal.classList.add("maximized");
    } else {
      modal.classList.remove("maximized");
    }
    this.galleryState.isMaximized = modal.classList.contains("maximized");
    if (icon) icon.innerText = this.galleryState.isMaximized ? "🗗" : "⛶";
    if (btn) btn.title = this.galleryState.isMaximized ? "还原窗口大小 (支持双击标题栏切换)" : "最大化/还原窗口";

    if (this.galleryState.activeView === "compare" && this.galleryState.compareData) {
      setTimeout(() => this.renderCompareCharts(), 50);
    }
  },

  toggleGalleryMaximize() {
    const modal = document.getElementById("modal-archive-charts-gallery");
    if (!modal) return;
    const isCurrentlyMax = modal.classList.contains("maximized");
    this.setGalleryMaximized(!isCurrentlyMax);
  },

  async loadArchiveAvailableCharts(archiveID) {
    const container = document.getElementById("gallery-families-container");
    if (container) {
      container.innerHTML = `
        <div style="grid-column: 1 / -1; text-align: center; color: var(--text-dim); padding: 40px;">
          <span style="display:inline-block; width:18px; height:18px; border:2px solid var(--primary); border-right-color:transparent; border-radius:50%; animation:spin 1s linear infinite; vertical-align:middle; margin-right:8px;"></span>
          正在流式嗅探全包图表与多节点分布...
        </div>
      `;
    }

    try {
      const res = await this.api(`/api/archives/${archiveID}/available-charts`);
      if (!res.ok) throw new Error(await res.text());
      const data = await res.json();

      this.galleryState.archiveName = data.archive_name || "";
      this.galleryState.totalCharts = data.total_charts || 0;
      this.galleryState.categories = data.categories || [];
      this.galleryState.nodes = data.nodes || [];
      this.galleryState.families = data.families || [];
      this.galleryState.charts = data.charts || [];

      // 更新顶部 Badge
      const nameBadge = document.getElementById("gallery-archive-name-badge");
      if (nameBadge) {
        nameBadge.innerText = this.galleryState.archiveName;
        nameBadge.title = this.galleryState.archiveName;
      }
      const totalBadge = document.getElementById("gallery-total-count-badge");
      if (totalBadge) totalBadge.innerText = `${this.galleryState.totalCharts} 个图表`;
      const nodesBadge = document.getElementById("gallery-nodes-count-badge");
      if (nodesBadge) nodesBadge.innerText = `${(this.galleryState.nodes || []).length} 个节点`;

      this.renderGalleryFilters();
      this.renderGalleryFamilies();
    } catch (e) {
      console.error("加载归档可用图表失败:", e);
      if (container) {
        container.innerHTML = `<div style="grid-column: 1 / -1; color: #f87171; text-align: center; padding: 30px;">加载可用图表失败: ${this.escape(e.message)}</div>`;
      }
    }
  },

  renderGalleryFilters() {
    // 1. 渲染分类 Pills
    const pillsContainer = document.getElementById("gallery-category-pills");
    if (pillsContainer) {
      pillsContainer.innerHTML = "";
      const allBtn = document.createElement("button");
      allBtn.type = "button";
      allBtn.className = `btn btn-xs ${this.galleryState.activeCategory === "__all__" ? "btn-primary active" : "btn-secondary"}`;
      allBtn.innerText = `全部 (${this.galleryState.totalCharts})`;
      allBtn.onclick = () => this.filterGalleryCategory("__all__");
      pillsContainer.appendChild(allBtn);

      (this.galleryState.categories || []).forEach(cat => {
        const btn = document.createElement("button");
        btn.type = "button";
        btn.className = `btn btn-xs ${this.galleryState.activeCategory === cat.key ? "btn-primary active" : "btn-secondary"}`;
        btn.innerHTML = `${cat.icon || "📈"} ${this.escape(cat.label)} (${cat.count})`;
        btn.onclick = () => this.filterGalleryCategory(cat.key);
        pillsContainer.appendChild(btn);
      });
    }

    // 2. 渲染节点 Tags
    const nodeTagsContainer = document.getElementById("gallery-node-tags");
    if (nodeTagsContainer) {
      nodeTagsContainer.innerHTML = "";
      const isAllNodes = this.galleryState.selectedNodes.size === 0;

      const allNodeBtn = document.createElement("button");
      allNodeBtn.type = "button";
      allNodeBtn.className = `btn btn-xs ${isAllNodes ? "btn-primary active" : "btn-secondary"}`;
      allNodeBtn.innerText = `全部节点 (${(this.galleryState.nodes || []).length})`;
      allNodeBtn.onclick = () => {
        this.galleryState.selectedNodes.clear();
        this.renderGalleryFilters();
        this.renderGalleryFamilies();
        if (this.galleryState.activeView === "compare") {
          this.syncCompareViewFilters("nodes");
        }
      };
      nodeTagsContainer.appendChild(allNodeBtn);

      (this.galleryState.nodes || []).forEach(node => {
        const isSelected = this.galleryState.selectedNodes.has(node);
        const btn = document.createElement("button");
        btn.type = "button";
        btn.className = `btn btn-xs ${isSelected ? "btn-warning active" : "btn-secondary"}`;
        btn.innerHTML = `🖥️ ${this.escape(node)}`;
        btn.onclick = () => {
          if (this.galleryState.selectedNodes.has(node)) {
            this.galleryState.selectedNodes.delete(node);
          } else {
            this.galleryState.selectedNodes.add(node);
          }
          this.renderGalleryFilters();
          this.renderGalleryFamilies();
          if (this.galleryState.activeView === "compare") {
            this.syncCompareViewFilters("nodes");
          }
        };
        nodeTagsContainer.appendChild(btn);
      });
    }
  },

  filterGalleryCategory(catKey) {
    this.galleryState.activeCategory = catKey;
    this.renderGalleryFilters();
    this.renderGalleryFamilies();
    if (this.galleryState.activeView === "compare") {
      this.syncCompareViewFilters("category");
    }
  },

  onGallerySearchInput(e) {
    this.galleryState.searchQuery = (e.target.value || "").trim().toLowerCase();
    this.renderGalleryFamilies();
    if (this.galleryState.activeView === "compare") {
      this.syncCompareViewFilters("search");
    }
  },

  clearGalleryFilters() {
    this.galleryState.activeCategory = "__all__";
    this.galleryState.selectedNodes.clear();
    this.galleryState.searchQuery = "";
    const inp = document.getElementById("gallery-search-input");
    if (inp) inp.value = "";
    this.renderGalleryFilters();
    this.renderGalleryFamilies();
    if (this.galleryState.activeView === "compare") {
      this.syncCompareViewFilters("clear");
    }
  },

  renderGalleryFamilies() {
    const container = document.getElementById("gallery-families-container");
    const emptyTip = document.getElementById("gallery-empty-tip");
    if (!container) return;
    container.innerHTML = "";

    const q = this.galleryState.searchQuery;
    const cat = this.galleryState.activeCategory;
    const selectedNodes = this.galleryState.selectedNodes;

    // 过滤图表家族
    const filtered = (this.galleryState.families || []).filter(fam => {
      // 分类筛选
      if (cat !== "__all__" && fam.category !== cat) return false;

      // 节点筛选 (家族中需包含至少一个被选中的节点)
      if (selectedNodes.size > 0) {
        const hasNode = (fam.node_items || []).some(ni => selectedNodes.has(ni.host_or_node));
        if (!hasNode) return false;
      }

      // 搜索关键字
      if (q) {
        const matchName = fam.rule_name && fam.rule_name.toLowerCase().includes(q);
        const matchCat = fam.category_label && fam.category_label.toLowerCase().includes(q);
        const matchNodes = (fam.node_items || []).some(ni =>
          ni.host_or_node.toLowerCase().includes(q) ||
          ni.file_name.toLowerCase().includes(q) ||
          ni.file_relative_path.toLowerCase().includes(q)
        );
        if (!matchName && !matchCat && !matchNodes) return false;
      }

      return true;
    });

    if (filtered.length === 0) {
      if (emptyTip) emptyTip.style.display = "block";
      return;
    }
    if (emptyTip) emptyTip.style.display = "none";

    filtered.forEach(fam => {
      const card = document.createElement("div");
      card.style.cssText = `
        background: rgba(15, 23, 42, 0.7);
        border: 1px solid var(--border-color);
        border-radius: var(--radius-md);
        padding: 14px 16px;
        display: flex;
        flex-direction: column;
        gap: 12px;
        box-shadow: 0 4px 20px rgba(0,0,0,0.3);
        transition: transform 0.15s ease, border-color 0.15s ease;
      `;
      card.onmouseenter = () => { card.style.borderColor = "rgba(99, 102, 241, 0.6)"; };
      card.onmouseleave = () => { card.style.borderColor = "var(--border-color)"; };

      // 过滤该家族下展示的节点项
      const displayNodeItems = (fam.node_items || []).filter(ni => {
        if (selectedNodes.size > 0 && !selectedNodes.has(ni.host_or_node)) return false;
        if (q && !ni.host_or_node.toLowerCase().includes(q) && !ni.file_name.toLowerCase().includes(q) && !ni.file_relative_path.toLowerCase().includes(q) && !fam.rule_name.toLowerCase().includes(q)) {
          return false;
        }
        return true;
      });

      const isCompareEnabled = !!fam.compare_enabled;
      const canCompare = isCompareEnabled && displayNodeItems.length >= 2;
      const viewModeBadge = fam.view_mode === "heatmap"
        ? `<span class="badge badge-warning" style="font-size: 10px;">多核热力图</span>`
        : (fam.view_mode === "flamegraph" ? `<span class="badge badge-danger" style="font-size: 10px;">性能火焰图</span>` : `<span class="badge badge-info" style="font-size: 10px;">时序折线图</span>`);
      const compareStatusBadge = isCompareEnabled
        ? `<span class="badge badge-warning" style="font-size: 10px;" title="该解析器已开启跨节点共图对比">🔥 支持共图</span>`
        : `<span class="badge badge-muted" style="font-size: 10px;" title="未开启共图对比，仅单节点独立查看 (可在图表脚本规则中按需开启)">单节点模式</span>`;

      // 推荐对比指标标签
      const metricPills = (fam.metric_options || []).slice(0, 4).map(m =>
        `<span style="font-size: 11px; background: rgba(56, 189, 248, 0.1); color: #38bdf8; border: 1px solid rgba(56, 189, 248, 0.2); padding: 1px 6px; border-radius: 4px;">${this.escape(m)}</span>`
      ).join(" ");

      // 构建节点列表 HTML
      const nodeItemsHtml = displayNodeItems.map((ni, idx) => `
        <div style="display: flex; align-items: center; justify-content: space-between; gap: 8px; background: rgba(30, 41, 59, 0.5); padding: 6px 10px; border-radius: var(--radius-sm); border: 1px solid rgba(255,255,255,0.04);">
          <div style="display: flex; align-items: center; gap: 8px; min-width: 0;">
            ${isCompareEnabled ? `<input type="checkbox" class="fam-node-checkbox-${fam.rule_id}" value="${this.escape(ni.file_relative_path)}" data-node="${this.escape(ni.host_or_node)}" checked style="cursor: pointer;">` : ''}
            <span class="badge badge-primary" style="font-size: 11px; flex-shrink: 0;">🖥️ ${this.escape(ni.host_or_node)}</span>
            <div style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 12px; color: #cbd5e1;" title="${this.escape(ni.file_relative_path)}">
              ${this.escape(ni.file_relative_path)}
              <span style="font-size: 11px; color: var(--text-dim); margin-left: 4px;">(${ni.file_size_formatted})</span>
            </div>
          </div>
          <div style="display: flex; align-items: center; gap: 6px; flex-shrink: 0;">
            <button type="button" class="btn btn-secondary btn-xs" onclick="app.openSingleNodeChartFromGallery('${this.escape(ni.file_relative_path)}', '${fam.rule_id}')" onmouseenter="app.prefetchNodeChart('${this.escape(ni.file_relative_path)}', '${fam.rule_id}')" title="打开此节点的独立时序/热力图">
              🔍 独立查看
            </button>
            <button type="button" class="btn btn-secondary btn-xs" onclick="app.openViewerAndJump('${this.galleryState.archiveID}', '${this.escape(ni.file_relative_path)}', 1)" title="在文本阅读器中浏览原始日志">
              📄 日志
            </button>
          </div>
        </div>
      `).join("");

      card.innerHTML = `
        <div style="display: flex; justify-content: space-between; align-items: flex-start; gap: 8px; border-bottom: 1px solid rgba(255,255,255,0.06); padding-bottom: 8px;">
          <div>
            <div style="display: flex; align-items: center; gap: 6px; margin-bottom: 4px; flex-wrap: wrap;">
              <span style="font-size: 16px;">${fam.category_icon || "📈"}</span>
              <strong style="font-size: 14px; color: #f1f5f9;">${this.escape(fam.rule_name)}</strong>
              ${viewModeBadge}
              ${compareStatusBadge}
            </div>
            <div style="font-size: 11px; color: var(--text-dim);">
              涵盖 <strong style="color: #38bdf8;">${fam.node_count}</strong> 个节点，当前筛选可见 <strong style="color: #4ade80;">${displayNodeItems.length}</strong> 个实例
            </div>
          </div>
          <div style="flex-shrink: 0;">
            ${canCompare ? `
              <button type="button" class="btn btn-warning btn-xs" style="font-weight: 600; padding: 4px 10px; display: inline-flex; align-items: center; gap: 4px;" onclick="app.triggerFamilyCompare('${fam.rule_id}')" title="将当前所有勾选的节点拉入同一时间轴共图对比，分析集群偏斜与差异">
                🔥 一键共图对比 (${displayNodeItems.length}节点)
              </button>
            ` : ''}
          </div>
        </div>

        <div style="display: flex; align-items: center; gap: 6px; flex-wrap: wrap;">
          <span style="font-size: 11px; color: var(--text-dim);">关键指标:</span>
          ${metricPills || '<span style="font-size: 11px; color: var(--text-dim);">-</span>'}
        </div>

        <div style="display: flex; flex-direction: column; gap: 6px; max-height: 240px; overflow-y: auto;">
          ${nodeItemsHtml}
        </div>

        ${canCompare ? `
          <div style="display: flex; justify-content: space-between; align-items: center; pt: 4px; border-top: 1px solid rgba(255,255,255,0.04); font-size: 11px;">
            <div style="display: flex; align-items: center; gap: 8px;">
              <a href="javascript:void(0)" onclick="app.selectAllFamilyCheckboxes('${fam.rule_id}', true)" style="color: var(--primary);">全选</a>
              <span style="color: var(--text-dim);">|</span>
              <a href="javascript:void(0)" onclick="app.selectAllFamilyCheckboxes('${fam.rule_id}', false)" style="color: var(--text-dim);">清空</a>
            </div>
            <button type="button" class="btn btn-secondary btn-xs" onclick="app.triggerCheckedFamilyCompare('${fam.rule_id}')" title="仅对比勾选的节点">
              ⚡ 对比勾选节点
            </button>
          </div>
        ` : ''}
      `;

      container.appendChild(card);
    });
  },

  selectAllFamilyCheckboxes(ruleId, checked) {
    const boxes = document.querySelectorAll(`.fam-node-checkbox-${ruleId}`);
    boxes.forEach(b => { b.checked = checked; });
  },

  openSingleNodeChartFromGallery(filePath, ruleID) {
    if (!filePath || !ruleID) return;
    this.openChartView(this.galleryState.archiveID, filePath, ruleID);
  },

  prefetchNodeChart(filePath, ruleID) {
    if (!filePath || !ruleID || !this.galleryState.archiveID) return;
    if (!this._prefetchTracker) this._prefetchTracker = new Set();
    const cacheKey = `${this.galleryState.archiveID}_${filePath}_${ruleID}`;
    if (this._prefetchTracker.has(cacheKey)) return;
    this._prefetchTracker.add(cacheKey);

    const isPump = (ruleID && ruleID.includes("pump")) || (filePath && filePath.includes("pump"));
    let targetGroup = "";
    if (isPump) {
      const r = (this.chartScripts || []).find(x => x.id === ruleID);
      if (r && r.cluster_mappings && r.cluster_mappings.length > 0) {
        const m = r.cluster_mappings.find(cm => cm.file_pattern && this.chartPatternMatches(cm.file_pattern, filePath, "i")) ||
                  r.cluster_mappings.find(cm => !cm.file_pattern) || null;
        if (m && m.clusters && m.clusters.length > 0 && m.clusters[0].name) {
          targetGroup = "🌟 " + m.clusters[0].name;
        }
      }
      if (!targetGroup) targetGroup = "🔥 全部点位 (All)";
    }

    this.api(`/api/archives/${this.galleryState.archiveID}/chart-execute`, "POST", {
      file_path: filePath,
      script_rule_id: ruleID,
      target_group: targetGroup,
      max_points: 1500,
      bucket_count: 1000,
      view_mode: isPump ? "line" : "",
    }).catch(() => {});
  },

  triggerFamilyCompare(ruleId) {
    const fam = (this.galleryState.families || []).find(f => f.rule_id === ruleId);
    if (!fam) return;
    const paths = (fam.node_items || []).map(ni => ni.file_relative_path);
    this.startMultiNodeCompare(fam, paths);
  },

  triggerCheckedFamilyCompare(ruleId) {
    const fam = (this.galleryState.families || []).find(f => f.rule_id === ruleId);
    if (!fam) return;
    const boxes = document.querySelectorAll(`.fam-node-checkbox-${ruleId}:checked`);
    const paths = Array.from(boxes).map(b => b.value);
    if (paths.length === 0) {
      alert("请至少勾选 1 个节点参与对比！");
      return;
    }
    this.startMultiNodeCompare(fam, paths);
  },

  getFilteredNodePathsForFamily(fam) {
    if (!fam || !fam.node_items) return [];
    const selectedNodes = this.galleryState.selectedNodes;
    if (selectedNodes.size === 0) {
      return fam.node_items.map(ni => ni.file_relative_path);
    }
    return fam.node_items
      .filter(ni => selectedNodes.has(ni.host_or_node))
      .map(ni => ni.file_relative_path);
  },

  getMatchedFamiliesForCompare() {
    const cat = this.galleryState.activeCategory;
    const selectedNodes = this.galleryState.selectedNodes;
    const q = this.galleryState.searchQuery;

    return (this.galleryState.families || []).filter(fam => {
      // 0. 仅包含显式配置了开启跨节点共图对比的图表族 (默认关闭)
      if (!fam.compare_enabled) return false;

      // 1. 分类筛选
      if (cat !== "__all__" && fam.category !== cat) return false;

      // 2. 节点筛选 (家族中需包含至少一个被选中的节点)
      if (selectedNodes.size > 0) {
        const hasNode = (fam.node_items || []).some(ni => selectedNodes.has(ni.host_or_node));
        if (!hasNode) return false;
      }

      // 3. 搜索关键词
      if (q) {
        const matchName = fam.rule_name && fam.rule_name.toLowerCase().includes(q);
        const matchCat = fam.category_label && fam.category_label.toLowerCase().includes(q);
        const matchNodes = (fam.node_items || []).some(ni =>
          ni.host_or_node.toLowerCase().includes(q) ||
          ni.file_name.toLowerCase().includes(q) ||
          ni.file_relative_path.toLowerCase().includes(q)
        );
        if (!matchName && !matchCat && !matchNodes) return false;
      }

      return true;
    });
  },

  renderCompareFamilySelect() {
    const wrap = document.getElementById("compare-family-select-wrap");
    const select = document.getElementById("compare-family-select");
    const titleSpan = document.getElementById("compare-family-title");
    if (!wrap || !select) return;

    const matchedFams = this.getMatchedFamiliesForCompare();
    if (matchedFams.length === 0) {
      wrap.style.display = "none";
      if (titleSpan) titleSpan.style.display = "inline";
      return;
    }

    wrap.style.display = "inline-flex";
    if (titleSpan) titleSpan.style.display = "none";

    select.innerHTML = "";
    matchedFams.forEach(fam => {
      const opt = document.createElement("option");
      opt.value = fam.rule_id;
      const nodeCount = this.getFilteredNodePathsForFamily(fam).length;
      opt.innerText = `${fam.category_icon || "📈"} ${fam.rule_name} (${nodeCount}节点)`;
      if (this.galleryState.currentFamily && this.galleryState.currentFamily.rule_id === fam.rule_id) {
        opt.selected = true;
      }
      select.appendChild(opt);
    });
  },

  onCompareFamilySelectChange(ruleId) {
    const fam = (this.galleryState.families || []).find(f => f.rule_id === ruleId);
    if (!fam) return;
    const paths = this.getFilteredNodePathsForFamily(fam);
    this.startMultiNodeCompare(fam, paths);
  },

  syncCompareViewFilters(changedType) {
    if (this.galleryState.activeView !== "compare") return;

    const curFam = this.galleryState.currentFamily;
    const matchedFams = this.getMatchedFamiliesForCompare();

    // 1. 若当前图表族不存在，或当前图表族不再匹配当前的分类/节点筛选条件
    const isCurFamStillMatched = curFam && matchedFams.some(f => f.rule_id === curFam.rule_id);
    if (!isCurFamStillMatched) {
      if (matchedFams.length > 0) {
        // 自动智能切换为匹配的首个图表族并拉取对比
        const newFam = matchedFams[0];
        const paths = this.getFilteredNodePathsForFamily(newFam);
        this.startMultiNodeCompare(newFam, paths);
        return;
      } else {
        // 当前筛选条件下无可用图表族
        this.galleryState.currentFamily = null;
        this.galleryState.compareData = null;
        this.renderCompareFamilySelect();
        const container = document.getElementById("compare-charts-container");
        if (container) {
          container.innerHTML = `
            <div style="grid-column: 1 / -1; text-align: center; color: var(--text-dim); padding: 50px 20px;">
              <div style="font-size: 32px; margin-bottom: 10px;">🔍</div>
              <div style="font-size: 14px; font-weight: 500; margin-bottom: 6px;">当前筛选条件下未发现可用图表族</div>
              <div style="font-size: 12px; color: var(--text-muted);">所选的「图表分类」或「主机节点」在当前归档中未找到匹配的时序日志，请尝试调整筛选条件</div>
            </div>
          `;
        }
        return;
      }
    }

    // 2. 当前图表族依然有效，按选中的节点重新计算路径
    const paths = this.getFilteredNodePathsForFamily(curFam);
    if (paths.length === 0) {
      const container = document.getElementById("compare-charts-container");
      if (container) {
        container.innerHTML = `
          <div style="grid-column: 1 / -1; text-align: center; color: var(--text-dim); padding: 50px 20px;">
            <div style="font-size: 32px; margin-bottom: 10px;">🖥️</div>
            <div style="font-size: 14px; font-weight: 500; margin-bottom: 6px;">所选主机节点未采集该指标</div>
            <div style="font-size: 12px; color: var(--text-muted);">所选主机节点在图表族「${this.escape(curFam.rule_name)}」中无对应日志，请在上方选择其他节点或全部节点</div>
          </div>
        `;
      }
      return;
    }

    this.galleryState.compareFilePaths = paths;
    this.renderCompareFamilySelect();

    const famTitle = document.getElementById("compare-family-title");
    if (famTitle) {
      famTitle.innerHTML = `${curFam.category_icon || "📈"} ${this.escape(curFam.rule_name)} (${paths.length} 节点)`;
    }

    this.loadAndRenderMultiNodeCompare();
  },

  switchGalleryActiveView(view) {
    this.galleryState.activeView = view;
    const btnFam = document.getElementById("btn-gallery-view-families");
    const btnCmp = document.getElementById("btn-gallery-view-compare");
    const viewFam = document.getElementById("gallery-view-families");
    const viewCmp = document.getElementById("gallery-view-compare");

    if (btnFam) btnFam.classList.toggle("active", view === "families");
    if (btnCmp) btnCmp.classList.toggle("active", view === "compare");

    if (viewFam) viewFam.style.display = view === "families" ? "flex" : "none";
    if (viewCmp) viewCmp.style.display = view === "compare" ? "flex" : "none";

    if (view === "compare") {
      // 跨节点共图对比默认最大化铺满屏幕
      this.setGalleryMaximized(true);

      // 检查当前归档包是否有启用了共图对比的图表族 (默认全部关闭，需按需开启)
      const hasAnyCompareEnabled = (this.galleryState.families || []).some(f => f.compare_enabled);
      if (!hasAnyCompareEnabled) {
        this.galleryState.currentFamily = null;
        this.galleryState.compareData = null;
        this.renderCompareFamilySelect();
        const container = document.getElementById("compare-charts-container");
        if (container) {
          container.innerHTML = `
            <div style="grid-column: 1 / -1; text-align: center; color: var(--text-dim); padding: 60px 20px; max-width: 600px; margin: 0 auto;">
              <div style="font-size: 40px; margin-bottom: 12px;">🛡️</div>
              <div style="font-size: 16px; font-weight: 600; color: #f1f5f9; margin-bottom: 8px;">当前归档包暂无启用跨节点共图对比的图表规则</div>
              <div style="font-size: 13px; color: var(--text-muted); line-height: 1.6; margin-bottom: 20px;">
                为保障集群分析精准度与性能，系统对所有内置解析器<strong>默认关闭共图对比</strong>。<br>
                如需在当前归档中进行多节点同轴对比，请前往「图表脚本规则」管理面板，为您需要的时序解析器（如 iostat、vmstat 等）勾选开启「🔥 允许跨节点共图对比」。
              </div>
              <div>
                <button type="button" class="btn btn-primary btn-sm" onclick="app.closeModal('modal-archive-charts-gallery'); app.switchTab('rules'); app.switchRulesSubTab('chart-scripts');">
                  ⚙️ 前往配置图表脚本规则
                </button>
              </div>
            </div>
          `;
        }
        return;
      }

      // 检查当前是否有选中的图表族，若无则智能自选首个匹配图表族
      if (!this.galleryState.currentFamily) {
        const matchedFams = this.getMatchedFamiliesForCompare();
        if (matchedFams.length > 0) {
          const autoFam = matchedFams[0];
          const paths = this.getFilteredNodePathsForFamily(autoFam);
          this.startMultiNodeCompare(autoFam, paths);
          return;
        }
      }

      // 如果已有图表族，同步节点筛选并重绘
      this.syncCompareViewFilters("view_switch");
    }
  },

  async startMultiNodeCompare(fam, filePaths) {
    // 确保共图对比处于全屏最大化
    this.setGalleryMaximized(true);

    this.galleryState.currentFamily = fam;
    this.galleryState.compareFilePaths = filePaths;
    this.galleryState.compareGroup = "";
    this.galleryState.compareMetrics.clear();
    this.galleryState.compareDevice = "";

    this.switchGalleryActiveView("compare");

    const famTitle = document.getElementById("compare-family-title");
    if (famTitle) {
      famTitle.innerHTML = `${fam.category_icon || "📈"} ${this.escape(fam.rule_name)} (${filePaths.length} 节点)`;
    }

    this.renderCompareFamilySelect();

    await this.loadAndRenderMultiNodeCompare();
  },

  async loadAndRenderMultiNodeCompare() {
    const fam = this.galleryState.currentFamily;
    const paths = this.galleryState.compareFilePaths;
    const statusBadge = document.getElementById("compare-status-badge");
    if (statusBadge) {
      statusBadge.className = "badge badge-warning";
      statusBadge.innerText = "正在多机对齐计算...";
    }

    try {
      const payload = {
        archive_id: this.galleryState.archiveID,
        rule_id: fam.rule_id,
        file_paths: paths,
        target_group: this.galleryState.compareGroup || "",
        metrics: Array.from(this.galleryState.compareMetrics),
        target_device: this.galleryState.compareDevice || "",
      };

      const res = await this.api(`/api/archives/${this.galleryState.archiveID}/chart-compare`, "POST", payload);
      if (!res.ok) throw new Error(await res.text());
      const data = await res.json();
      this.galleryState.compareData = data;
      this.galleryState.compareGroup = data.target_group || this.galleryState.compareGroup || "";

      if (statusBadge) {
        statusBadge.className = "badge badge-success";
        statusBadge.innerText = data.downsampled ? "对齐就绪 (分桶峰值)" : "对齐就绪 (全量秒级)";
      }

      // 1. 渲染性能分组药丸导航栏 (#compare-group-tabs-bar & #compare-group-tabs)
      const groupTabsBar = document.getElementById("compare-group-tabs-bar");
      const groupTabs = document.getElementById("compare-group-tabs");
      if (groupTabsBar && groupTabs) {
        if (data.groups && data.groups.length > 0) {
          groupTabsBar.style.display = "flex";
          groupTabs.innerHTML = "";
          data.groups.forEach(g => {
            const gName = g.name || g.Name || g.id || g.ID;
            const isActive = (gName === this.galleryState.compareGroup);
            const btn = document.createElement("button");
            btn.type = "button";
            btn.className = `btn btn-xs ${isActive ? "btn-primary active" : "btn-secondary"}`;
            btn.style.cssText = "font-size: 11px; padding: 2px 10px; border-radius: 12px; display: inline-flex; align-items: center; gap: 4px;";
            btn.innerHTML = `${isActive ? "●" : "○"} ${this.escape(gName)}`;
            btn.onclick = () => {
              if (this.galleryState.compareGroup === gName) return;
              this.galleryState.compareGroup = gName;
              this.galleryState.compareMetrics.clear(); // 切换分组时清空指标，由新分组自适应对齐
              this.loadAndRenderMultiNodeCompare();
            };
            groupTabs.appendChild(btn);
          });
        } else {
          groupTabsBar.style.display = "none";
        }
      }

      // 2. 渲染当前分组归属的指标复选勾选栏 (#compare-metric-chips)
      const chipsContainer = document.getElementById("compare-metric-chips");
      if (chipsContainer) {
        chipsContainer.innerHTML = "";
        let groupMetrics = [];
        if (data.group_metrics && this.galleryState.compareGroup && data.group_metrics[this.galleryState.compareGroup]) {
          groupMetrics = data.group_metrics[this.galleryState.compareGroup];
        } else {
          groupMetrics = data.available_metrics || fam.metric_options || [];
        }

        // 若当前未勾选指标，默认采用后端返回的 metrics 或该组前 4 项指标
        if (this.galleryState.compareMetrics.size === 0) {
          if (data.metrics && data.metrics.length > 0) {
            data.metrics.forEach(m => this.galleryState.compareMetrics.add(m));
          } else {
            groupMetrics.slice(0, 4).forEach(m => this.galleryState.compareMetrics.add(m));
          }
        }

        groupMetrics.forEach(m => {
          const isChecked = this.galleryState.compareMetrics.has(m);
          const label = (data.metric_labels && data.metric_labels[m]) ? data.metric_labels[m] : m;
          const btn = document.createElement("button");
          btn.type = "button";
          btn.className = `btn btn-xs ${isChecked ? "btn-primary active" : "btn-secondary"}`;
          btn.style.cssText = "font-size: 11px; padding: 2px 8px; border-radius: 4px; display: inline-flex; align-items: center; gap: 4px;";
          btn.innerHTML = `${isChecked ? "✓" : "+"} ${this.escape(label)}`;
          btn.title = `指标代号: ${m}`;
          btn.onclick = () => {
            if (this.galleryState.compareMetrics.has(m)) {
              if (this.galleryState.compareMetrics.size > 1) {
                this.galleryState.compareMetrics.delete(m);
              } else {
                alert("请至少保留 1 个对比指标！");
                return;
              }
            } else {
              this.galleryState.compareMetrics.add(m);
            }
            this.loadAndRenderMultiNodeCompare();
          };
          chipsContainer.appendChild(btn);
        });
      }

      // 3. 渲染设备选择下拉栏 (若存在设备维度)
      const devWrap = document.getElementById("compare-device-wrap");
      const devSelect = document.getElementById("compare-device-select");
      if (devWrap && devSelect) {
        if (data.available_devices && data.available_devices.length > 0) {
          devWrap.style.display = "inline-flex";
          devSelect.innerHTML = `<option value="">全部 / 默认设备</option>`;
          data.available_devices.forEach(d => {
            const opt = document.createElement("option");
            opt.value = d;
            opt.innerText = d;
            if (d === this.galleryState.compareDevice) opt.selected = true;
            devSelect.appendChild(opt);
          });
        } else {
          devWrap.style.display = "none";
        }
      }

      // 4. 渲染勾选指标的多节点对比折线图
      this.renderCompareCharts();
    } catch (e) {
      console.error("多节点共图对比失败:", e);
      if (statusBadge) {
        statusBadge.className = "badge badge-danger";
        statusBadge.innerText = "对齐失败";
      }
      alert("多节点共图对比失败: " + e.message);
    }
  },

  onCompareDeviceChange(val) {
    this.galleryState.compareDevice = val;
    this.loadAndRenderMultiNodeCompare();
  },

  reloadCurrentCompare() {
    this.loadAndRenderMultiNodeCompare();
  },

  renderCompareCharts() {
    const container = document.getElementById("compare-charts-container");
    if (!container || !this.galleryState.compareData) return;
    container.innerHTML = "";

    const data = this.galleryState.compareData;
    const metricGroups = (data.metric_charts && data.metric_charts.length > 0)
      ? data.metric_charts
      : [{ metric: data.metric, unit: data.unit, series: data.series }];

    if (metricGroups.length === 0) {
      container.innerHTML = `<div style="text-align: center; color: var(--text-dim); padding: 40px;">暂无可对比的指标数据</div>`;
      return;
    }

    const colors = this.galleryState.colorPalette;

    metricGroups.forEach((grp) => {
      const card = document.createElement("div");
      card.className = "compare-chart-card";
      card.style.cssText = `
        background: rgba(15, 23, 42, 0.7);
        border: 1px solid var(--border-color);
        border-radius: var(--radius-sm);
        padding: 10px 14px;
        display: flex;
        flex-direction: column;
        gap: 8px;
        box-shadow: 0 4px 15px rgba(0,0,0,0.25);
      `;

      // 顶部指标名与节点图例
      const nodeBadgesHtml = (grp.series || []).map((s, idx) => {
        const color = colors[idx % colors.length];
        const tags = s.tags || s.Tags || {};
        const nodeName = tags.node || s.target || s.Target || s.name || s.Name;
        return `
          <div style="display: flex; align-items: center; gap: 4px; font-size: 11px;">
            <span style="display: inline-block; width: 10px; height: 10px; border-radius: 2px; background: ${color};"></span>
            <span style="color: #cbd5e1; font-weight: 500;">${this.escape(nodeName)}</span>
          </div>
        `;
      }).join("");

      const metricLabel = (data.metric_labels && data.metric_labels[grp.metric])
        ? data.metric_labels[grp.metric]
        : grp.metric;

      card.innerHTML = `
        <div style="display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 8px; border-bottom: 1px solid rgba(255,255,255,0.06); padding-bottom: 6px;">
          <div style="display: flex; align-items: center; gap: 8px;">
            <strong style="font-size: 13px; color: #f1f5f9;">📈 ${this.escape(metricLabel)}</strong>
            ${grp.unit ? `<span class="badge badge-secondary" style="font-size: 10px;">${this.escape(grp.unit)}</span>` : ""}
          </div>
          <div style="display: flex; align-items: center; gap: 12px; flex-wrap: wrap;">
            ${nodeBadgesHtml}
          </div>
        </div>
        <div class="chart-canvas-wrapper" style="position: relative; width: 100%; height: 260px; background: #0b1120; border-radius: var(--radius-sm); overflow: hidden;">
          <canvas class="metric-chart-canvas" style="position: absolute; left: 0; top: 0; width: 100%; height: 100%; display: block;"></canvas>
          <canvas class="metric-overlay-canvas" style="position: absolute; left: 0; top: 0; width: 100%; height: 100%; display: block; cursor: crosshair;"></canvas>
          <div class="metric-chart-tooltip" style="position: absolute; display: none; background: rgba(15, 23, 42, 0.95); border: 1px solid rgba(99, 102, 241, 0.5); border-radius: var(--radius-sm); padding: 8px 12px; pointer-events: auto; z-index: 100; box-shadow: 0 10px 25px rgba(0,0,0,0.7); max-width: 380px; font-size: 12px;"></div>
        </div>
      `;

      container.appendChild(card);
      this.drawSingleMetricLineChart(grp, card, data.x_axis || data.XAxis);
    });
  },

  drawSingleMetricLineChart(grp, card, xAxis) {
    const canvas = card.querySelector(".metric-chart-canvas");
    const overlay = card.querySelector(".metric-overlay-canvas");
    const tooltip = card.querySelector(".metric-chart-tooltip");
    const wrapper = card.querySelector(".chart-canvas-wrapper");
    if (!canvas || !overlay || !wrapper) return;

    const ctx = canvas.getContext("2d");
    const rect = wrapper.getBoundingClientRect();
    const w = Math.floor(rect.width);
    const h = Math.floor(rect.height);
    if (w <= 0 || h <= 0) return;

    const dpr = window.devicePixelRatio || 1;
    canvas.width = w * dpr;
    canvas.height = h * dpr;
    canvas.style.width = `${w}px`;
    canvas.style.height = `${h}px`;

    overlay.width = w * dpr;
    overlay.height = h * dpr;
    overlay.style.width = `${w}px`;
    overlay.style.height = `${h}px`;

    ctx.setTransform(1, 0, 0, 1, 0, 0);
    ctx.scale(dpr, dpr);
    ctx.clearRect(0, 0, w, h);

    const seriesList = grp.series || [];
    const timestamps = (xAxis && (xAxis.data || xAxis.Data)) ? (xAxis.data || xAxis.Data) : [];
    const pointsCount = timestamps.length;
    if (pointsCount === 0 || seriesList.length === 0) {
      ctx.fillStyle = "#64748b";
      ctx.font = "13px sans-serif";
      ctx.textAlign = "center";
      ctx.fillText("暂无该指标的时序数据", w / 2, h / 2);
      return;
    }

    const padding = { top: 20, right: 25, bottom: 35, left: 55 };
    const plotW = w - padding.left - padding.right;
    const plotH = h - padding.top - padding.bottom;
    if (plotW <= 10 || plotH <= 10) return;

    // 确定 Y 轴极值 (兼容 data 与 Data 大小写)
    let minY = 0;
    let maxY = 0;
    seriesList.forEach(s => {
      const sData = s.data || s.Data || [];
      sData.forEach(v => {
        if (!isNaN(v) && v > maxY) maxY = v;
      });
    });
    if (maxY <= minY) maxY = 10;
    maxY = minY + (maxY - minY) * 1.15;

    // 1. 绘制网格线与 Y 轴刻度
    const ySteps = 4;
    ctx.font = "10px monospace";
    ctx.textAlign = "right";
    ctx.textBaseline = "middle";

    for (let i = 0; i <= ySteps; i++) {
      const ratio = i / ySteps;
      const yVal = minY + (maxY - minY) * (1 - ratio);
      const py = padding.top + plotH * ratio;

      ctx.strokeStyle = "rgba(255, 255, 255, 0.06)";
      ctx.lineWidth = 1;
      ctx.beginPath();
      ctx.moveTo(padding.left, py);
      ctx.lineTo(padding.left + plotW, py);
      ctx.stroke();

      ctx.fillStyle = "#64748b";
      ctx.fillText(yVal.toFixed(1) + (grp.unit ? " " + grp.unit : ""), padding.left - 6, py);
    }

    // 2. 绘制 X 轴时间标签
    const xSteps = Math.min(6, pointsCount);
    ctx.textAlign = "center";
    ctx.textBaseline = "top";
    ctx.fillStyle = "#64748b";
    for (let i = 0; i < xSteps; i++) {
      const idx = Math.floor((i / (xSteps - 1)) * (pointsCount - 1));
      const px = padding.left + (pointsCount > 1 ? (idx / (pointsCount - 1)) * plotW : plotW / 2);
      const label = timestamps[idx] || "";
      ctx.fillText(label, px, padding.top + plotH + 8);
    }

    const getYCoord = (val) => {
      const r = (val - minY) / (maxY - minY);
      return padding.top + plotH * (1 - r);
    };

    // 3. 绘制各节点折线 (兼容 data 与 Data)
    const colors = this.galleryState.colorPalette;
    seriesList.forEach((s, sIdx) => {
      const color = colors[sIdx % colors.length];
      const sData = s.data || s.Data || [];
      if (sData.length === 0) return;

      ctx.strokeStyle = color;
      ctx.lineWidth = 2;
      ctx.beginPath();

      for (let i = 0; i < pointsCount; i++) {
        const px = padding.left + (pointsCount > 1 ? (i / (pointsCount - 1)) * plotW : plotW / 2);
        const val = i < sData.length ? sData[i] : 0;
        const py = getYCoord(val);
        if (i === 0) ctx.moveTo(px, py);
        else ctx.lineTo(px, py);
      }
      ctx.stroke();
    });

    // 4. 绑定交互悬浮 Crosshair
    overlay.onmousemove = (e) => {
      const oRect = overlay.getBoundingClientRect();
      const mouseX = e.clientX - oRect.left;
      const mouseY = e.clientY - oRect.top;

      if (mouseX < padding.left || mouseX > padding.left + plotW ||
          mouseY < padding.top || mouseY > padding.top + plotH) {
        overlay.onmouseleave();
        return;
      }

      const ratio = (mouseX - padding.left) / plotW;
      const ptIdx = Math.round(ratio * (pointsCount - 1));
      if (ptIdx < 0 || ptIdx >= pointsCount) return;

      const oCtx = overlay.getContext("2d");
      oCtx.setTransform(1, 0, 0, 1, 0, 0);
      oCtx.scale(dpr, dpr);
      oCtx.clearRect(0, 0, w, h);

      const crossX = padding.left + (pointsCount > 1 ? (ptIdx / (pointsCount - 1)) * plotW : plotW / 2);
      oCtx.strokeStyle = "rgba(255, 255, 255, 0.4)";
      oCtx.lineWidth = 1;
      oCtx.setLineDash([3, 3]);
      oCtx.beginPath();
      oCtx.moveTo(crossX, padding.top);
      oCtx.lineTo(crossX, padding.top + plotH);
      oCtx.stroke();
      oCtx.setLineDash([]);

      const timeLabel = timestamps[ptIdx] || "";
      const rows = seriesList.map((s, idx) => {
        const sData = s.data || s.Data || [];
        const sTags = s.tags || s.Tags || {};
        const sLines = s.line_numbers || s.LineNumbers || [];
        const val = (ptIdx < sData.length) ? sData[ptIdx] : 0;
        const nodeName = sTags.node || s.target || s.Target || s.name || s.Name;
        const file = sTags.file || "";
        const lineNo = (ptIdx < sLines.length) ? sLines[ptIdx] : 1;
        return {
          node: nodeName,
          val,
          color: colors[idx % colors.length],
          file,
          lineNo
        };
      }).sort((a, b) => b.val - a.val);

      const rowsHtml = rows.map(r => `
        <div style="display: flex; align-items: center; justify-content: space-between; gap: 8px; margin: 4px 0;">
          <div style="display: flex; align-items: center; gap: 6px; min-width: 0;">
            <span style="display: inline-block; width: 8px; height: 8px; border-radius: 2px; background: ${r.color}; flex-shrink: 0;"></span>
            <span style="color: #cbd5e1; font-weight: 500; font-size: 11px;">[${this.escape(r.node)}]</span>
          </div>
          <div style="display: flex; align-items: center; gap: 6px;">
            <strong style="color: #f8fafc; font-family: monospace;">${r.val.toFixed(2)}${grp.unit || ""}</strong>
            ${r.file ? `<button type="button" class="btn btn-secondary btn-xs" style="padding: 1px 4px; font-size: 10px;" onclick="app.openViewerAndJump('${this.galleryState.archiveID}', '${this.escape(r.file)}', ${r.lineNo})" title="直达原始日志第 ${r.lineNo} 行">📄</button>` : ""}
          </div>
        </div>
      `).join("");

      const headerLabel = (this.galleryState.compareData?.metric_labels && this.galleryState.compareData.metric_labels[grp.metric])
        ? this.galleryState.compareData.metric_labels[grp.metric]
        : grp.metric;

      tooltip.innerHTML = `
        <div style="border-bottom: 1px solid rgba(255,255,255,0.1); padding-bottom: 4px; margin-bottom: 6px; font-weight: 600; color: #38bdf8;">
          ⏱ ${timeLabel} · ${this.escape(headerLabel)}
        </div>
        <div style="display: flex; flex-direction: column;">
          ${rowsHtml}
        </div>
      `;
      tooltip.style.display = "block";
      let ttX = mouseX + 16;
      let ttY = mouseY + 16;
      if (ttX + 260 > w) ttX = mouseX - 270;
      if (ttY + 180 > h) ttY = mouseY - 190;
      tooltip.style.left = `${Math.max(10, ttX)}px`;
      tooltip.style.top = `${Math.max(10, ttY)}px`;
    };

    overlay.onmouseleave = () => {
      const oCtx = overlay.getContext("2d");
      oCtx.clearRect(0, 0, overlay.width, overlay.height);
      tooltip.style.display = "none";
    };
  },

  });

  if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
    window.addEventListener("app:themechange", () => {
      if (window.app && window.app.activeChartData && typeof window.app.drawChart === "function") {
        window.app.drawChart();
      }
    });
  }
})();

