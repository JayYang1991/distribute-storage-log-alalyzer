// 分布式系统日志分析系统 - 时序点位图表脚本与原生 Canvas 高性能绘制引擎模块

(function() {
  const app = window.app || {};
  Object.assign(app, {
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
    const tbody = document.querySelector("#table-chart-scripts tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    if (!this.chartScripts || this.chartScripts.length === 0) {
      tbody.innerHTML = `<tr><td colspan="7" style="text-align: center; color: var(--text-dim); padding: 20px;">暂无自定义图表脚本，点击右上角“添加图表解析脚本”创建</td></tr>`;
      return;
    }

    this.chartScripts.forEach(r => {
      const tr = document.createElement("tr");
      const enabledBadge = r.enabled
        ? `<span class="badge badge-success" style="cursor: pointer;" onclick="app.toggleChartScript('${r.id}', false)" title="点击快速禁用">已启用</span>`
        : `<span class="badge badge-muted" style="cursor: pointer;" onclick="app.toggleChartScript('${r.id}', true)" title="点击快速启用">已禁用</span>`;

      const scriptTag = r.script_name 
        ? `<code style="color: #38bdf8; font-size: 11px;">${this.escape(r.script_name)}</code>`
        : `<span class="badge badge-info" style="font-size: 11px;">内联脚本</span>`;

      tr.innerHTML = `
        <td><strong>${this.escape(r.name)}</strong></td>
        <td><code style="font-size: 11px; color: #a5b4fc; background: rgba(99, 102, 241, 0.1); padding: 2px 6px; border-radius: 4px;">${this.escape(r.file_pattern)}</code></td>
        <td><span class="badge ${r.interpreter && r.interpreter.startsWith('native:') ? 'badge-success' : 'badge-muted'}" style="font-size: 11px;">${r.interpreter && r.interpreter.startsWith('native:') ? '⚡ ' + r.interpreter : this.escape(r.interpreter || "python3")}</span></td>
        <td>${scriptTag}</td>
        <td style="max-width: 260px; font-size: 12px; color: var(--text-muted);">${this.escape(r.description || "-")}</td>
        <td>${enabledBadge}</td>
        <td>
          ${this.currentUser?.role === "admin" ? `
            <div style="display: flex; gap: 6px;">
              <button class="btn btn-secondary btn-sm" onclick="app.openEditChartScriptModal('${r.id}')">编辑</button>
              <button class="btn btn-danger btn-sm" onclick="app.deleteChartScript('${r.id}')">删除</button>
            </div>
          ` : '-'}
        </td>
      `;
      tbody.appendChild(tr);
    });
  },

  onChartScriptInterpreterChange(val) {
    const contentArea = document.getElementById("chart-script-content");
    if (val.startsWith("native:")) {
      if (!contentArea.value.trim() || contentArea.value.includes("#!/usr/bin/env python")) {
        contentArea.value = `# 内置 Go 原生高性能解析引擎 (微内核插件架构)\n# 具备零拷贝流式秒级解析能力，无需编写 Python 脚本。\n`;
      }
    }
  },

  openCreateChartScriptModal() {
    document.getElementById("chart-script-id").value = "";
    document.getElementById("chart-script-name").value = "";
    document.getElementById("chart-script-pattern").value = "(?i).*iostat.*\\.log$";
    document.getElementById("chart-script-interpreter").value = "native:iostat";
    document.getElementById("chart-script-content").value = "# 内置 Go 原生高性能解析引擎 (微内核插件架构)\n# 具备零拷贝流式秒级解析能力，无需编写 Python 脚本。\n";
    document.getElementById("chart-script-desc").value = "";
    document.getElementById("chart-script-enabled").checked = true;
    document.getElementById("chart-script-file-name").style.display = "none";
    document.getElementById("chart-script-file-input").value = "";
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
    document.getElementById("chart-script-enabled").checked = !!r.enabled;
    const nameBox = document.getElementById("chart-script-file-name");
    if (r.script_name) {
      nameBox.style.display = "block";
      nameBox.innerText = `已绑定文件: ${r.script_name}`;
    } else {
      nameBox.style.display = "none";
    }
    document.getElementById("chart-script-file-input").value = "";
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
    const content = document.getElementById("chart-script-content").value.trim();
    const desc = document.getElementById("chart-script-desc").value.trim();
    const enabled = document.getElementById("chart-script-enabled").checked;
    const fileInput = document.getElementById("chart-script-file-input");
    const scriptName = (fileInput && fileInput.files && fileInput.files[0]) ? fileInput.files[0].name : "";

    if (!name || !pattern || !content) {
      alert("请填写完整的规则名称、目标匹配正则与脚本代码！");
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
        enabled,
      };

      const url = id ? `/api/chart-scripts/${id}` : "/api/chart-scripts";
      const method = id ? "PUT" : "POST";
      const res = await this.api(url, method, payload);
      if (!res.ok) throw new Error(await res.text());

      this.closeModal("modal-chart-script");
      this.loadChartScripts();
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
    if (!confirm("确定要删除该图表解析脚本吗？删除后将不再对匹配的文件展示图表按钮。")) return;
    try {
      const res = await this.api(`/api/chart-scripts/${id}`, "DELETE");
      if (!res.ok) throw new Error(await res.text());
      this.loadChartScripts();
    } catch (e) {
      alert("删除脚本失败: " + e.message);
    }
  },

  // 嗅探当前选中的日志文件是否匹配图表脚本
  async checkFileChartRule(archiveID, relPath) {
    const btn = document.getElementById("btn-view-file-chart");
    if (!btn) return;
    btn.style.display = "none";
    this.currentMatchedChartRules = [];

    if (!archiveID || !relPath) return;

    try {
      const res = await this.api(`/api/archives/${archiveID}/chart-match?file=${encodeURIComponent(relPath)}`);
      if (res.ok) {
        const matched = await res.json();
        if (matched && matched.length > 0) {
          this.currentMatchedChartRules = matched;
          btn.style.display = "inline-flex";
          const firstRule = matched[0];
          btn.innerHTML = `📈 运行时序图表 (${this.escape(firstRule.name)})`;
          btn.title = `点击使用脚本 [${firstRule.name}] 绘制可视化时序折线图`;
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
    this.activeChartState.archiveID = archiveID;
    this.activeChartState.filePath = filePath;
    this.activeChartState.ruleID = scriptRuleID;
    this.activeChartState.startTime = startTime;
    this.activeChartState.endTime = endTime;
    this.activeChartState.isZoomed = !!(startTime || endTime);
    this.activeChartState.hoverIndex = -1;
    this.activeChartState.currentAnomalyIdx = 0;
    this.activeChartState.currentGroup = targetGroup || "";
    this.activeChartState.selectedSeries = "__all__";
    this.activeChartState.searchKeyword = "";
    this.activeChartState.isTop5Focus = false;
    this.activeChartState.groupCache = new Map();

    const top5Btn = document.getElementById("btn-chart-top5");
    if (top5Btn) {
      top5Btn.classList.remove("active");
      top5Btn.innerText = "🔥 聚焦 Top 5";
    }
    const searchInput = document.getElementById("chart-search-input");
    if (searchInput) searchInput.value = "";

    this.activeChartState.fullStartTime = null;
    this.activeChartState.fullEndTime = null;
    const startInp = document.getElementById("chart-time-start-input");
    const endInp = document.getElementById("chart-time-end-input");
    const hintSpan = document.getElementById("chart-time-range-hint");
    if (startInp) { startInp.value = startTime || ""; startInp.style.borderColor = ""; }
    if (endInp) { endInp.value = endTime || ""; endInp.style.borderColor = ""; }
    if (hintSpan) { hintSpan.innerText = ""; hintSpan.style.color = "var(--text-dim)"; }

    document.getElementById("chart-matched-file-badge").innerText = filePath.split("/").pop();
    const resBadge = document.getElementById("chart-resolution-badge");
    resBadge.className = "badge badge-muted";
    // 立即重置历史残留的 DOM 状态，杜绝展示上一次打开的旧分组与旧指标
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

    this.openModal("modal-chart-view");
    await this.fetchAndRenderChart();
  },

  toggleChartMaximize() {
    const modalContent = document.querySelector("#modal-chart-view .modal-content");
    const icon = document.getElementById("icon-chart-maximize");
    if (!modalContent) return;

    if (modalContent.classList.contains("modal-chart-maximized")) {
      modalContent.classList.remove("modal-chart-maximized");
      modalContent.style.maxWidth = "1100px";
      modalContent.style.width = "95vw";
      modalContent.style.height = "85vh";
      modalContent.style.maxHeight = "850px";
      if (icon) icon.innerText = "⛶";
    } else {
      modalContent.classList.add("modal-chart-maximized");
      modalContent.style.maxWidth = "98vw";
      modalContent.style.width = "98vw";
      modalContent.style.height = "96vh";
      modalContent.style.maxHeight = "96vh";
      if (icon) icon.innerText = "❐";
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

    // 若用户在下拉框中选定了具体设备/指标系列，则过滤为仅展示该设备的突变
    if (sel !== "__all__") {
      filtered = data.anomalies.filter(a => {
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

  jumpCurrentAnomalyToLog() {
    const anomalies = this.getActiveAnomalies();
    if (!anomalies || anomalies.length === 0) return;
    const a = anomalies[this.activeChartState.currentAnomalyIdx];
    if (!a) return;
    
    const archiveID = this.activeChartState.archiveID;
    const filePath = this.activeChartState.filePath;
    const line = a.line_number || 0;
    const kw = line > 0 ? "" : (a.time ? a.time.split(" ").pop() : "");

    this.closeModal("modal-chart-view");

    const browserModal = document.getElementById("modal-file-browser");
    if (browserModal && browserModal.classList.contains("active") && this.currentViewingArchiveID === archiveID) {
      this.ensureParentDirsExpanded(filePath);
      this.renderFileTree(archiveID, this.browserFiles, this.currentTreeFilter);
      this.loadFileContent(archiveID, filePath, 0, line, kw);
    } else {
      this.openViewerAndJump(archiveID, filePath, line, kw);
    }
  },

  getSeriesColor(name, target) {
    const palette = [
      "#38bdf8", "#34d399", "#f59e0b", "#a78bfa", "#f472b6", 
      "#fb923c", "#4ade80", "#22d3ee", "#e879f9", "#facc15",
      "#60a5fa", "#818cf8", "#2dd4bf", "#fb7185", "#a3e635"
    ];
    const str = target || name || "default";
    let hash = 0;
    for (let i = 0; i < str.length; i++) {
      hash = (hash << 5) - hash + str.charCodeAt(i);
      hash |= 0;
    }
    const idx = Math.abs(hash) % palette.length;
    return palette[idx];
  },

  getGroupAllSeries() {
    const data = this.activeChartData;
    if (!data || !data.series) return [];
    let list = data.series.slice();
    const curGroup = this.activeChartState.currentGroup || "__all__";
    if (curGroup !== "__all__") {
      list = list.filter(s => (s.group || s.Group || "") === curGroup);
    }
    return list;
  },

  getVisibleSeries() {
    const data = this.activeChartData;
    if (!data || !data.series) return [];

    let list = data.series.slice();
    const curGroup = this.activeChartState.currentGroup || "__all__";
    const kw = (this.activeChartState.searchKeyword || "").trim().toLowerCase();

    // 1. 按分组过滤 (量纲隔离)
    if (curGroup !== "__all__") {
      list = list.filter(s => (s.group || s.Group || "") === curGroup);
    }

    // 2. 按搜索词模糊过滤 (匹配设备名称 target、全名 name 或 metric)
    if (kw) {
      list = list.filter(s => {
        const target = (s.target || s.Target || "").toLowerCase();
        const name = (s.name || "").toLowerCase();
        const metric = (s.metric || s.Metric || "").toLowerCase();
        return target.includes(kw) || name.includes(kw) || metric.includes(kw);
      });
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

    return list;
  },

  renderChartGroupTabs(groups, series) {
    const container = document.getElementById("chart-group-tabs");
    if (!container) return;
    container.innerHTML = "";

    const availableGroups = [];
    if (groups && groups.length > 0) {
      groups.forEach(g => {
        const gName = g.name || g.Name || g.key;
        availableGroups.push({
          id: g.id || g.ID || gName,
          name: gName,
          unit: g.unit || g.Unit || "",
          desc: g.description || g.Description || ""
        });
      });
    }

    const curGroup = this.activeChartState.currentGroup;

    // 渲染各分组药丸（严格支持各核心维度分组，去掉“全部指标”混视）
    availableGroups.forEach(g => {
      const pill = document.createElement("div");
      pill.className = `chart-group-pill ${curGroup === g.name ? "active" : ""}`;
      pill.title = g.desc ? `${g.desc} (${g.unit})` : (g.unit ? `量纲单位: ${g.unit}` : g.name);
      pill.innerHTML = `${this.escape(g.name)}`;
      pill.onclick = () => this.selectChartGroup(g.name);
      container.appendChild(pill);
    });
  },

  async selectChartGroup(groupName) {
    if (this.activeChartState.currentGroup === groupName && this.activeChartData) {
      return;
    }
    this.activeChartState.currentGroup = groupName;
    this.activeChartState.selectedSeries = "__all__";
    this.activeChartState.currentAnomalyIdx = 0;
    this._cachedAnomaliesKey = null;
    this._cachedAnomalies = null;
    this.unpinChartTooltip();

    const container = document.getElementById("chart-group-tabs");
    if (container) {
      container.querySelectorAll(".chart-group-pill").forEach(p => {
        p.classList.toggle("active", p.innerText.trim() === groupName);
      });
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

  async fetchAndRenderChart() {
    const state = this.activeChartState;
    if (!state.archiveID || !state.filePath || !state.ruleID) return;

    try {
      // 若首次打开未指定分组，针对 iostat 默认对齐首选分组“读IOPS”，避免首次请求返回 30MB 全维度大包
      let curGroup = state.currentGroup || "";
      if (!curGroup && (state.ruleID === "chart_script_iostat_default" || (state.filePath && state.filePath.includes("iostat")))) {
        curGroup = "读IOPS";
        state.currentGroup = "读IOPS";
      }

      const payload = {
        file_path: state.filePath,
        script_rule_id: state.ruleID,
        start_time: state.startTime || "",
        end_time: state.endTime || "",
        target_group: curGroup,
        max_points: 1500,
      };

      const resBadge = document.getElementById("chart-resolution-badge");
      if (resBadge) {
        resBadge.className = "badge badge-muted";
        resBadge.innerText = "⚡ 解析中...";
      }

      const res = await this.api(`/api/archives/${state.archiveID}/chart-execute`, "POST", payload);
      if (!res.ok) throw new Error(await res.text());

      const data = await res.json();
      this.activeChartData = data;
      this._cachedAnomalies = null;
      this._cachedAnomaliesKey = null;

      // 若初次进入或当前分组在可用分组中不存在，默认对齐返回的第1个分组；否则严格保留当前选择分组
      const groupExists = data.groups && data.groups.some(g => (g.name || g.Name || g.key) === state.currentGroup);
      if ((!state.currentGroup || state.currentGroup === "__all__" || !groupExists) && data.groups && data.groups.length > 0) {
        state.currentGroup = data.groups[0].name || data.groups[0].Name;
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
          const gSeries = data.series.filter(s => (s.group || s.Group) === gName);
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
      setTimeout(() => this.drawChart(), 50);
    } catch (e) {
      alert("执行图表脚本失败: " + e.message);
      const resBadge = document.getElementById("chart-resolution-badge");
      if (resBadge) {
        resBadge.innerText = "执行出错";
        resBadge.className = "badge badge-danger";
      }
    }
  },

  renderChartSeriesSelector() {
    const sel = document.getElementById("chart-series-filter");
    const groupSeries = this.getGroupAllSeries();
    const visibleSeries = this.getVisibleSeries();
    const currentVal = this.activeChartState.selectedSeries || "__all__";

    // 1. 同步兜底隐藏的 select 元素
    if (sel) {
      sel.innerHTML = `<option value="__all__">展示当前组全部指标 (${groupSeries.length})</option>`;
      groupSeries.forEach(s => {
        const opt = document.createElement("option");
        opt.value = s.name;
        opt.innerText = s.name;
        if (s.name === currentVal) opt.selected = true;
        sel.appendChild(opt);
      });
    }

    // 2. 更新自定义搜索选择器的触发器文案
    const triggerText = document.getElementById("chart-series-trigger-text");
    if (triggerText) {
      if (currentVal === "__all__") {
        if (this.activeChartState.isTop5Focus) {
          triggerText.innerText = `聚焦 Top 5 峰值指标 (${visibleSeries.length}/${groupSeries.length})`;
        } else {
          triggerText.innerText = `展示当前组全部指标 (${groupSeries.length})`;
        }
      } else {
        triggerText.innerText = currentVal;
      }
    }

    // 3. 渲染下拉选项列表
    this.renderSeriesDropdownOptions();
  },

  renderSeriesDropdownOptions() {
    const listEl = document.getElementById("chart-series-options-list");
    if (!listEl) return;
    listEl.innerHTML = "";

    const groupSeries = this.getGroupAllSeries();
    const currentVal = this.activeChartState.selectedSeries || "__all__";
    const searchInput = document.getElementById("chart-series-search-input");
    const kw = searchInput ? (searchInput.value || "").trim().toLowerCase() : "";

    // 过滤选项
    let filtered = groupSeries;
    if (kw) {
      filtered = groupSeries.filter(s => {
        const name = (s.name || "").toLowerCase();
        const target = (s.target || s.Target || "").toLowerCase();
        const metric = (s.metric || s.Metric || "").toLowerCase();
        return name.includes(kw) || target.includes(kw) || metric.includes(kw);
      });
    }

    // “展示当前组全部指标”选项
    if (!kw || "展示当前组全部指标".includes(kw) || "全部".includes(kw) || "all".includes(kw)) {
      const allItem = document.createElement("div");
      allItem.className = `chart-select-option ${currentVal === "__all__" ? "selected" : ""}`;
      allItem.onclick = () => this.selectChartSeries("__all__");
      allItem.innerHTML = `
        <span style="font-weight: 500;">展示当前组全部指标</span>
        <span style="font-size: 11px; color: var(--text-dim);">${groupSeries.length} 个</span>
      `;
      listEl.appendChild(allItem);
    }

    if (filtered.length === 0) {
      const emptyItem = document.createElement("div");
      emptyItem.className = "chart-select-option-empty";
      emptyItem.innerText = `未找到匹配 "${kw}" 的设备或系列`;
      listEl.appendChild(emptyItem);
      return;
    }

    // 限制单次 DOM 渲染数量（前 80 项），避免高核数 (如 256 核 CPU/队列) 瞬间渲染上千个 DOM 导致卡顿
    const maxDisplay = 80;
    const toRender = filtered.slice(0, maxDisplay);

    toRender.forEach(s => {
      const item = document.createElement("div");
      const isSel = (s.name === currentVal);
      item.className = `chart-select-option ${isSel ? "selected" : ""}`;
      const color = this.getSeriesColor(s.name, s.target);
      item.onclick = () => this.selectChartSeries(s.name);
      item.innerHTML = `
        <div style="display: flex; align-items: center; gap: 6px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;">
          <span style="display: inline-block; width: 8px; height: 8px; border-radius: 2px; background: ${color}; flex-shrink: 0;"></span>
          <span style="overflow: hidden; text-overflow: ellipsis; white-space: nowrap;">${this.escape(s.name)}</span>
        </div>
        <span style="font-size: 11px; color: var(--text-dim); flex-shrink: 0;">${this.escape(s.unit || "")}</span>
      `;
      listEl.appendChild(item);
    });

    if (filtered.length > maxDisplay) {
      const moreHint = document.createElement("div");
      moreHint.className = "chart-select-option-empty";
      moreHint.style.borderTop = "1px dashed var(--border-color, #e2e8f0)";
      moreHint.style.fontSize = "11px";
      moreHint.style.color = "var(--text-dim, #94a3b8)";
      moreHint.style.padding = "6px 10px";
      moreHint.innerText = `已展示前 ${maxDisplay} 项（共 ${filtered.length} 项），输入关键词可快速搜索定位其余项`;
      listEl.appendChild(moreHint);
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
      dropdown.classList.add("open");
      trigger.classList.add("active");
      const searchInput = document.getElementById("chart-series-search-input");
      if (searchInput) {
        searchInput.value = "";
        this.renderSeriesDropdownOptions();
        setTimeout(() => searchInput.focus(), 50);
      }
    }
  },

  closeSeriesDropdown() {
    const dropdown = document.getElementById("chart-series-dropdown");
    const trigger = document.getElementById("chart-series-trigger");
    if (dropdown) dropdown.classList.remove("open");
    if (trigger) trigger.classList.remove("active");
  },

  onSeriesSearchInput(e) {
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
    if (triggerText) {
      if (seriesName === "__all__") {
        if (this.activeChartState.isTop5Focus) {
          triggerText.innerText = `聚焦 Top 5 峰值指标 (${visibleSeries.length}/${groupSeries.length})`;
        } else {
          triggerText.innerText = `展示当前组全部指标 (${groupSeries.length})`;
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

  renderChartLegends() {
    const container = document.getElementById("chart-legend-container");
    if (!container) return;
    container.innerHTML = "";
    const visibleSeries = this.getVisibleSeries();
    if (!visibleSeries || visibleSeries.length === 0) return;

    const maxLegend = 40;
    const displayList = visibleSeries.slice(0, maxLegend);

    displayList.forEach(s => {
      const color = this.getSeriesColor(s.name, s.target);
      const item = document.createElement("div");
      item.style.display = "flex";
      item.style.alignItems = "center";
      item.style.gap = "5px";
      item.style.cursor = "pointer";
      item.title = `点击聚焦查看 ${s.name}`;
      item.onclick = () => {
        document.getElementById("chart-series-filter").value = s.name;
        this.onChartSeriesFilterChange();
      };
      item.innerHTML = `
        <span style="display:inline-block; width:10px; height:10px; background:${color}; border-radius:2px; box-shadow: 0 0 6px ${color}88;"></span>
        <span style="color:var(--text-color); font-weight:500;">${this.escape(s.name)}</span>
        <span style="color:var(--text-dim); font-size:11px;">(${s.unit || ""})</span>
      `;
      container.appendChild(item);
    });

    if (visibleSeries.length > maxLegend) {
      const moreTip = document.createElement("span");
      moreTip.style.color = "var(--text-dim)";
      moreTip.style.fontSize = "11px";
      moreTip.innerText = `...等共 ${visibleSeries.length} 个指标 (已智能排版)`;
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
    const firstAnomaly = list[0];
    if (firstAnomaly && typeof firstAnomaly.index === "number") {
      this.activeChartState.hoverIndex = firstAnomaly.index;
      // 核心需求：初始定位在变化最大的点上 (TOP 1)
      this.showAnomalyTooltip(firstAnomaly);
    }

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
    } else {
      jumpBtn.style.display = "none";
    }
  },

  jumpFromChartToLogLine() {
    const jumpBtn = document.getElementById("chart-tooltip-jump-btn");
    const line = parseInt(jumpBtn?.dataset?.line) || 0;
    const time = jumpBtn?.dataset?.time || "";
    if (!this.activeChartState.filePath || !this.activeChartState.archiveID) return;

    const archiveID = this.activeChartState.archiveID;
    const filePath = this.activeChartState.filePath;
    const kw = line > 0 ? "" : (time ? time.split(" ").pop() : "");

    this.closeModal("modal-chart-view");

    const browserModal = document.getElementById("modal-file-browser");
    if (browserModal && browserModal.classList.contains("active") && this.currentViewingArchiveID === archiveID) {
      this.ensureParentDirsExpanded(filePath);
      this.renderFileTree(archiveID, this.browserFiles, this.currentTreeFilter);
      this.loadFileContent(archiveID, filePath, 0, line, kw);
    } else {
      this.openViewerAndJump(archiveID, filePath, line, kw);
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
          this.handleCanvasHover(curX);
        }
      }
    });

    // 单击画布切换锁定/固定当前提示框
    canvas.addEventListener("click", (e) => {
      if (isClickDrag) return;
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
      }
    });

    window.addEventListener("resize", () => {
      const modal = document.getElementById("modal-chart-view");
      if (modal && modal.classList.contains("active")) {
        this.drawChart();
      }
    });
  },

  scheduleOverlayRender() {
    if (this._overlayRafId) return;
    this._overlayRafId = requestAnimationFrame(() => {
      this._overlayRafId = null;
      this.drawOverlayChart();
    });
  },

  handleCanvasHover(mouseX) {
    if (this.activeChartState.isTooltipPinned) return;
    const data = this.activeChartData;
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

    const rawTime = data.x_axis.data[idx];
    const tInfo = this.formatChartXAxisTime(rawTime);
    const timeStr = (tInfo && tInfo.full) ? tInfo.full : (rawTime || "");
    const timeEl = document.getElementById("chart-tooltip-time");
    if (timeEl) {
      timeEl.innerText = timeStr || `点位 #${idx + 1}`;
      timeEl.title = timeStr || "";
    }

    const selSeries = this.activeChartState.selectedSeries;
    let visibleSeries = this.getVisibleSeries();
    if (selSeries && selSeries !== "__all__") {
      visibleSeries = visibleSeries.filter(s => s.name === selSeries);
    }

    const items = [];
    visibleSeries.forEach(s => {
      const val = s.Data ? s.Data[idx] : (s.data ? s.data[idx] : null);
      if (val !== null && val !== undefined) {
        items.push({
          name: s.name,
          val: val,
          unit: s.unit || ""
        });
      }
    });

    // 默认按数值降序排列，保证最核心繁忙指标/设备靠前展示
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

    let metricsHtml = displayItems.map(it => 
      `<div style="display:flex; justify-content:space-between; align-items:center; gap:8px; padding:2px 0; border-bottom:1px solid rgba(255,255,255,0.04);">
         <span style="overflow:hidden; text-overflow:ellipsis; white-space:nowrap; max-width:210px; color:#cbd5e1;" title="${this.escape(it.name)}">${this.escape(it.name)}:</span>
         <span style="flex-shrink:0; font-family:monospace; color:#38bdf8;"><strong>${it.val.toFixed(1)}</strong> <span style="font-size:11px;color:var(--text-dim);">${it.unit}</span></span>
       </div>`
    ).join("");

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

    // 检查是否有突变事件落在该点
    const anomaly = this.getActiveAnomalies().find(a => a.index === idx);
    const anomDiv = document.getElementById("chart-tooltip-anomaly");
    const jumpBtn = document.getElementById("chart-tooltip-jump-btn");

    if (anomaly) {
      anomDiv.style.display = "block";
      anomDiv.innerText = `🚨 ${anomaly.reason}`;
      jumpBtn.style.display = "block";
      jumpBtn.dataset.line = anomaly.line_number || "";
      jumpBtn.dataset.time = anomaly.time || "";
    } else {
      anomDiv.style.display = "none";
      jumpBtn.style.display = "none";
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

  drawChart() {
    this.drawBaseChart();
    this.drawOverlayChart();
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
    if (!data || !data.x_axis || !data.x_axis.data || data.x_axis.data.length === 0) {
      ctx.fillStyle = "#64748b";
      ctx.font = "14px sans-serif";
      ctx.textAlign = "center";
      ctx.fillText("暂无有效时序数据", w / 2, h / 2);
      this.chartLayout = null;
      return;
    }

    const padding = { top: 25, right: 35, bottom: 42, left: 60 };
    const plotW = w - padding.left - padding.right;
    const plotH = h - padding.top - padding.bottom;

    if (plotW <= 10 || plotH <= 10) return;

    // 缓存几何布局信息供交互层 (Overlay) 极速复用
    this.chartLayout = {
      w, h, dpr, padding, plotW, plotH, pointsCount: data.x_axis.data.length
    };

    // 提取当前视口内可见系列 (分组隔离与搜索过滤后的系列)
    let visibleSeries = this.getVisibleSeries();
    const selSeriesName = this.activeChartState.selectedSeries;
    if (selSeriesName && selSeriesName !== "__all__") {
      const matched = visibleSeries.filter(s => s.name === selSeriesName);
      if (matched.length > 0) visibleSeries = matched;
    }

    // 计算当前可见系列的独立 Y 轴极值 (量纲隔离)
    const curGroup = this.activeChartState.currentGroup || "";
    const isPurePercentage = visibleSeries.length > 0 && (
      curGroup.includes("%") || 
      curGroup.includes("利用率") || 
      visibleSeries.every(s => s.unit === "%")
    );

    let minY = 0;
    let maxY = isPurePercentage ? 100 : 1;
    let hasCustomMax = false;

    visibleSeries.forEach(s => {
      const arr = s.Data || s.data || [];
      arr.forEach(v => {
        if (typeof v === "number") {
          if (v > maxY) {
            maxY = v;
            hasCustomMax = true;
          }
          if (v < minY) {
            minY = v;
          }
        }
      });
    });

    if (hasCustomMax || !isPurePercentage) {
      maxY = Math.ceil(maxY * 1.15);
    }
    if (maxY <= minY) maxY = minY + 10;

    if (this.chartLayout) {
      this.chartLayout.minY = minY;
      this.chartLayout.maxY = maxY;
    }

    // 1. 绘制危险水位背景区 (仅限百分比饱和度维度)
    const isPercentageScale = isPurePercentage && (maxY >= 90 && maxY <= 120);
    if (isPercentageScale) {
      const y95 = padding.top + plotH - ((95 - minY) / (maxY - minY)) * plotH;
      if (y95 >= padding.top && y95 <= padding.top + plotH) {
        const critGrad = ctx.createLinearGradient(0, padding.top, 0, y95);
        critGrad.addColorStop(0, "rgba(239, 68, 68, 0.18)");
        critGrad.addColorStop(1, "rgba(239, 68, 68, 0.03)");
        ctx.fillStyle = critGrad;
        ctx.fillRect(padding.left, padding.top, plotW, y95 - padding.top);
      }
    }

    // 2. 绘制水平背景网格线
    ctx.strokeStyle = "rgba(148, 163, 184, 0.08)";
    ctx.lineWidth = 1;
    ctx.fillStyle = "#94a3b8";
    ctx.font = "11px monospace";
    ctx.textAlign = "right";

    const ySteps = 4;
    for (let i = 0; i <= ySteps; i++) {
      const yVal = minY + (maxY - minY) * (i / ySteps);
      const yPos = padding.top + plotH - (i / ySteps) * plotH;

      ctx.beginPath();
      ctx.moveTo(padding.left, yPos);
      ctx.lineTo(w - padding.right, yPos);
      ctx.stroke();

      const label = yVal >= 1000 ? `${(yVal / 1000).toFixed(1)}k` : yVal.toFixed(0);
      ctx.fillText(label, padding.left - 8, yPos + 4);
    }

    // 3. 绘制 85% 与 95% 警戒阈值线 (仅在百分比指标时有效)
    if (isPercentageScale) {
      const y85 = padding.top + plotH - ((85 - minY) / (maxY - minY)) * plotH;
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

      const y95 = padding.top + plotH - ((95 - minY) / (maxY - minY)) * plotH;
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
    const xPoints = data.x_axis.data;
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

    // 5. 绘制各指标系列：面积波形渐变填充 (仅少系列启用) + 像素步长优化折线
    const n = xPoints.length;
    const enableAreaFill = visibleSeries.length <= 5;

    visibleSeries.forEach((s) => {
      const arr = s.Data || s.data || [];
      if (arr.length === 0) return;

      const strokeColor = this.getSeriesColor(s.name, s.target);

      // A. 面积渐变填充 (仅在指标系列 <= 5 时启用，避免多层重叠造成 GPU Overdraw 与栅格化假死)
      if (enableAreaFill) {
        const fillAlphaStart = visibleSeries.length > 3 ? "0.15" : "0.32";
        const areaGrad = ctx.createLinearGradient(0, padding.top, 0, padding.top + plotH);
        areaGrad.addColorStop(0, strokeColor + (visibleSeries.length > 3 ? "28" : "55"));
        areaGrad.addColorStop(1, strokeColor + "05");

        ctx.beginPath();
        ctx.moveTo(padding.left, padding.top + plotH);
        for (let i = 0; i < n; i++) {
          const val = arr[i] !== undefined ? arr[i] : 0;
          const xPos = padding.left + (i / (n - 1 || 1)) * plotW;
          const yPos = padding.top + plotH - ((val - minY) / (maxY - minY)) * plotH;
          ctx.lineTo(xPos, yPos);
        }
        ctx.lineTo(padding.left + plotW, padding.top + plotH);
        ctx.closePath();
        ctx.fillStyle = areaGrad;
        ctx.fill();
      }

      // B. 折线绘制 (像素级抽样：同一物理像素列内仅连线极值点，大幅削减 Canvas Path 复杂度)
      ctx.save();
      ctx.strokeStyle = strokeColor;
      ctx.lineWidth = visibleSeries.length > 8 ? 1.5 : 2.2;
      if (visibleSeries.length <= 4) {
        ctx.shadowColor = strokeColor;
        ctx.shadowBlur = 4;
      }
      ctx.beginPath();

      let lastPixelX = -1;
      let pMinY = 0;
      let pMaxY = 0;

      for (let i = 0; i < n; i++) {
        const val = arr[i] !== undefined ? arr[i] : 0;
        const xPos = padding.left + (i / (n - 1 || 1)) * plotW;
        const yPos = padding.top + plotH - ((val - minY) / (maxY - minY)) * plotH;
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
          const aVal = typeof a.value === "number" ? a.value : 0;
          const yPos = padding.top + plotH - ((aVal - minY) / (maxY - minY || 1)) * plotH;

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
        const minY = layout.minY !== undefined ? layout.minY : 0;
        const maxY = layout.maxY !== undefined ? layout.maxY : 100;
        const val = typeof curAnomaly.value === "number" ? curAnomaly.value : 0;
        const yPos = padding.top + plotH - ((val - minY) / (maxY - minY || 1)) * plotH;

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
      ctx.save();
      ctx.setLineDash([2, 2]);
      ctx.strokeStyle = "rgba(255, 255, 255, 0.9)";
      ctx.lineWidth = 1;
      ctx.beginPath();
      ctx.moveTo(hoverX, padding.top);
      ctx.lineTo(hoverX, padding.top + plotH);
      ctx.stroke();

      // 探针底部小圆点高亮
      ctx.fillStyle = "#38bdf8";
      ctx.beginPath();
      ctx.arc(hoverX, padding.top + plotH, 2.5, 0, Math.PI * 2);
      ctx.fill();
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

  });
})();
