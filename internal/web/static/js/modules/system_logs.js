/**
 * 系统日志中心模块 (Unified System & Executor Streaming Logs Center)
 * 提供全平台系统运行日志（SSE 实时流）与各个执行器/运行端实时日志流查看。
 */
(function () {
  const app = window.app;
  if (!app) return;

  function esc(val) {
    if (val === null || val === undefined) return "";
    return String(val).replace(/[&<>"']/g, function (m) {
      return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[m];
    });
  }

  function fmtBytes(bytes) {
    const n = Number(bytes || 0);
    if (!Number.isFinite(n) || n <= 0) return "0 B";
    if (n < 1024) return n + " B";
    if (n < 1024 * 1024) return (n / 1024).toFixed(1) + " KB";
    return (n / (1024 * 1024)).toFixed(2) + " MB";
  }

  function fmtShortTime(ts) {
    if (!ts) return "-";
    const d = new Date(ts);
    if (isNaN(d.getTime())) return String(ts);
    const pad = function (x, len) { return String(x).padStart(len || 2, "0"); };
    return pad(d.getHours()) + ":" + pad(d.getMinutes()) + ":" + pad(d.getSeconds()) + "." + pad(d.getMilliseconds(), 3);
  }

  function buildAuthHeaders() {
    const headers = {};
    if (app.token) {
      headers.Authorization = "Bearer " + app.token;
    }
    return headers;
  }

  function normalizeLevelClass(lvl) {
    const u = String(lvl || "INFO").toUpperCase();
    if (u === "ERROR" || u === "FATAL" || u === "PANIC") return "error";
    if (u === "WARN" || u === "WARNING") return "warn";
    if (u === "DEBUG") return "debug";
    return "info";
  }

  function classifyRawLine(line) {
    const s = String(line || "");
    const low = s.toLowerCase();
    if (s.indexOf("[ERROR]") >= 0 || s.indexOf("失败") >= 0 || s.indexOf("MANAGER-BUILTIN ERROR") >= 0 || low.indexOf("panic:") >= 0 || low.indexOf("fatal") >= 0) {
      return "error";
    }
    if (s.indexOf("[WARN]") >= 0 || s.indexOf("驳回") >= 0 || s.indexOf("⚠️") >= 0 || low.indexOf("warning") >= 0) {
      return "warn";
    }
    if (s.indexOf("[EXECUTOR OUTPUT") >= 0 || s.indexOf("[MODEL OUTPUT") >= 0 || s.indexOf("[DISPATCHED PROMPT") >= 0) {
      return "section";
    }
    if (s.indexOf("[TOOL") >= 0 || s.indexOf("register_local_evidence") >= 0) {
      return "tool";
    }
    return "normal";
  }

  function parseSSEBlocks(chunk, state, onEvent) {
    state.buffer += chunk;
    let idx = state.buffer.indexOf("\n\n");
    while (idx >= 0) {
      const rawBlock = state.buffer.slice(0, idx);
      state.buffer = state.buffer.slice(idx + 2);
      idx = state.buffer.indexOf("\n\n");
      if (!rawBlock.trim()) continue;
      let eventName = "message";
      const dataLines = [];
      let eventId = "";
      rawBlock.split(/\r?\n/).forEach(function (line) {
        if (!line || line.charAt(0) === ":") return;
        const colon = line.indexOf(":");
        if (colon < 0) return;
        const field = line.slice(0, colon).trim();
        const val = line.slice(colon + 1).replace(/^ /, "");
        if (field === "event") eventName = val;
        else if (field === "data") dataLines.push(val);
        else if (field === "id") eventId = val;
      });
      if (dataLines.length > 0) {
        onEvent(eventName, dataLines.join("\n"), eventId);
      }
    }
  }

  Object.assign(app, {
    logsSubTab: "system",
    logsStreamAbort: null,
    logsExecAbort: null,
    logsSourcesTimer: null,
    logsFilterDebounce: null,
    logsPaused: false,
    logsAutoScroll: true,
    logsWrapLines: true,
    logsShowTimestamp: true,
    logsLevel: "ALL",
    logsRegex: false,
    logsEntries: [],
    logsMaxClientEntries: 2000,
    logsLatestSeq: 0,
    logsStats: { total: 0, capacity: 5000, error_count: 0, warn_count: 0, info_count: 0 },
    logsSources: { runtimes: [], runs: [], nodes: [], components: [], sources: [] },
    logsSelectedRuntimeId: "",
    logsSelectedJobId: "",
    logsSelectedRunId: "",
    logsExecPaused: false,
    logsExecAutoScroll: true,
    logsExecLines: [],
    logsExecOffset: 0,
    logsExecStatus: "idle",
    logsExecError: "",
    logsExecFilter: "",
    logsExecShowOnlyErrors: false,
    logsExecRunSearch: "",
    logsExecRunStatusFilter: "all",
    logsExecMaxBytes: 512 * 1024,

    hasSystemLogsAccess() {
      if (!this.currentUser) return false;
      return this.currentUser.role === "admin" || (typeof this.hasPermission === "function" && this.hasPermission("audit:view"));
    },

    openSystemLogsTab() {
      if (!this.hasSystemLogsAccess()) return;
      this.refreshSystemLogSources();
      this.switchSystemLogsSubTab(this.logsSubTab || "system");
      clearInterval(this.logsSourcesTimer);
      this.logsSourcesTimer = setInterval(() => {
        if (this.activeTab === "logs") {
          this.refreshSystemLogSources();
        }
      }, 8000);
    },

    closeSystemLogsTab() {
      this.stopSystemLogStream();
      this.stopExecutorLogStream();
      if (this.logsSourcesTimer) {
        clearInterval(this.logsSourcesTimer);
        this.logsSourcesTimer = null;
      }
    },

    switchSystemLogsSubTab(sub) {
      if (sub === "audit" || sub === "im" || sub === "upgrade") {
        // Reuse existing Audit & Upgrade center without duplicating tables or pagination logic.
        this.closeSystemLogsTab();
        if (typeof this.switchTab === "function") {
          this.switchTab("audit");
          if (typeof this.switchAuditSubTab === "function") {
            this.switchAuditSubTab(sub);
          }
        }
        return;
      }
      this.logsSubTab = sub === "executors" ? "executors" : "system";
      const btnSys = document.getElementById("btn-logs-subtab-system");
      const btnExec = document.getElementById("btn-logs-subtab-executors");
      const paneSys = document.getElementById("logs-subpane-system");
      const paneExec = document.getElementById("logs-subpane-executors");
      if (btnSys) {
        btnSys.classList.toggle("active", this.logsSubTab === "system");
        btnSys.classList.toggle("btn-primary", this.logsSubTab === "system");
        btnSys.classList.toggle("btn-secondary", this.logsSubTab !== "system");
        if (typeof btnSys.setAttribute === "function") btnSys.setAttribute("aria-selected", this.logsSubTab === "system" ? "true" : "false");
      }
      if (btnExec) {
        btnExec.classList.toggle("active", this.logsSubTab === "executors");
        btnExec.classList.toggle("btn-primary", this.logsSubTab === "executors");
        btnExec.classList.toggle("btn-secondary", this.logsSubTab !== "executors");
        if (typeof btnExec.setAttribute === "function") btnExec.setAttribute("aria-selected", this.logsSubTab === "executors" ? "true" : "false");
      }
      if (paneSys) paneSys.style.display = this.logsSubTab === "system" ? "flex" : "none";
      if (paneExec) paneExec.style.display = this.logsSubTab === "executors" ? "flex" : "none";
      if (this.activeTab === "logs" && typeof this.setPageBreadcrumb === "function") {
        this.setPageBreadcrumb([this.logsSubTab === "executors" ? "执行器实时日志流" : "实时系统日志"]);
      }

      if (this.logsSubTab === "system") {
        this.stopExecutorLogStream();
        if (this.logsPaused) {
          this.setSystemLogStreamBadge("paused", "已暂停");
        } else {
          this.startSystemLogStream(true);
        }
      } else {
        this.stopSystemLogStream();
        this.renderExecutorSourcesPanel();
        if (!this.logsSelectedRuntimeId && !this.logsSelectedRunId) {
          const runs = (this.logsSources && this.logsSources.runs) || [];
          const running = runs.find(function (r) { return r.status === "running"; });
          if (running) {
            this.selectExecutorRun(running.job_id, running.run_id);
          } else if (runs.length > 0) {
            this.selectExecutorRun(runs[0].job_id, runs[0].run_id);
          } else {
            this.selectExecutorRuntime("builtin");
          }
        } else if (this.logsExecPaused) {
          this.setSystemLogStreamBadge("paused", "执行器已暂停");
        } else {
          this.startExecutorLogStream();
        }
      }
    },

    buildSystemLogQueryParams(includeAfterSeq) {
      const params = new URLSearchParams();
      if (this.logsLevel && this.logsLevel !== "ALL") params.set("level", this.logsLevel);
      const compEl = document.getElementById("logs-filter-component");
      const srcEl = document.getElementById("logs-filter-source");
      const qEl = document.getElementById("logs-filter-query");
      if (compEl && compEl.value && compEl.value !== "all") params.set("component", compEl.value);
      if (srcEl && srcEl.value && srcEl.value !== "all") params.set("source", srcEl.value);
      if (qEl && qEl.value.trim()) params.set("q", qEl.value.trim());
      if (this.logsRegex) params.set("regex", "1");
      if (includeAfterSeq && this.logsLatestSeq > 0) params.set("after_seq", String(this.logsLatestSeq));
      params.set("limit", "500");
      return params;
    },

    setSystemLogStreamBadge(state, label) {
      const dot = document.getElementById("logs-kpi-stream-dot");
      const txt = document.getElementById("logs-kpi-stream-label");
      if (dot) {
        dot.className = "syslogs-status-dot is-" + state;
      }
      if (txt) txt.textContent = label;
    },

    updateSystemLogKPIs() {
      const st = this.logsStats || {};
      const errEl = document.getElementById("logs-kpi-errors");
      const warnEl = document.getElementById("logs-kpi-warns");
      const totalEl = document.getElementById("logs-kpi-total");
      const execEl = document.getElementById("logs-kpi-executors");
      const badgeEl = document.getElementById("nav-logs-error-badge");

      if (errEl) errEl.textContent = String(st.error_count || 0);
      if (warnEl) warnEl.textContent = String(st.warn_count || 0);
      if (totalEl) totalEl.textContent = (st.total || 0) + " / " + (st.capacity || 5000);

      const rts = (this.logsSources && this.logsSources.runtimes) || [];
      const runs = (this.logsSources && this.logsSources.runs) || [];
      const onlineRts = rts.filter(function (r) { return r.online; }).length;
      const runningCnt = runs.filter(function (r) { return r.status === "running"; }).length;
      if (execEl) execEl.textContent = onlineRts + " 在线 / " + runningCnt + " 运行中";

      if (badgeEl) {
        const errCount = Number(st.error_count || 0);
        if (errCount > 0) {
          badgeEl.textContent = errCount > 99 ? "99+" : String(errCount);
          badgeEl.style.display = "inline-flex";
        } else {
          badgeEl.style.display = "none";
        }
      }
    },

    populateSystemLogFilterDropdowns() {
      const compEl = document.getElementById("logs-filter-component");
      const srcEl = document.getElementById("logs-filter-source");
      if (compEl) {
        const prev = compEl.value || "all";
        const comps = (this.logsSources && this.logsSources.components) || [];
        const base = ["manager", "http", "auth", "archive", "diagnosis", "executor", "worker", "ai", "chat", "ha", "cluster", "store", "system"];
        const merged = Array.from(new Set(base.concat(comps))).sort();
        compEl.innerHTML = '<option value="all">全部模块</option>' + merged.map(function (c) {
          return '<option value="' + esc(c) + '">' + esc(c) + "</option>";
        }).join("");
        compEl.value = merged.indexOf(prev) >= 0 ? prev : "all";
      }
      if (srcEl) {
        const prev = srcEl.value || "all";
        const srcs = (this.logsSources && this.logsSources.sources) || [];
        const rts = (this.logsSources && this.logsSources.runtimes) || [];
        const mergedSet = new Set(["manager", "executor:builtin"]);
        srcs.forEach(function (s) { mergedSet.add(s); });
        rts.forEach(function (r) {
          if (r.id && r.id !== "builtin") mergedSet.add("runtime:" + r.id);
        });
        const merged = Array.from(mergedSet).sort();
        srcEl.innerHTML = '<option value="all">全部来源</option>' + merged.map(function (s) {
          return '<option value="' + esc(s) + '">' + esc(s) + "</option>";
        }).join("");
        srcEl.value = merged.indexOf(prev) >= 0 ? prev : "all";
      }
    },

    async refreshSystemLogSources() {
      if (!this.hasSystemLogsAccess()) return;
      try {
        const resp = await fetch("/api/logs/sources", { headers: buildAuthHeaders() });
        if (!resp.ok) return;
        const data = await resp.json();
        this.logsSources = data || { runtimes: [], runs: [], nodes: [], components: [], sources: [] };
        if (data.stats) this.logsStats = data.stats;
        this.updateSystemLogKPIs();
        this.populateSystemLogFilterDropdowns();
        if (this.logsSubTab === "executors") {
          this.renderExecutorSourcesPanel();
        }
      } catch (_err) {
        // Keep current panel state if transient poll fails.
      }
    },

    stopSystemLogStream() {
      if (this.logsStreamAbort) {
        this.logsStreamAbort.abort();
        this.logsStreamAbort = null;
      }
    },

    async startSystemLogStream(reset) {
      this.stopSystemLogStream();
      if (reset) {
        this.logsEntries = [];
        this.logsLatestSeq = 0;
        this.renderSystemLogEntries();
      }
      if (this.logsPaused) {
        this.setSystemLogStreamBadge("paused", "已暂停");
        return;
      }
      const ctrl = new AbortController();
      this.logsStreamAbort = ctrl;
      this.setSystemLogStreamBadge("connecting", "连接中...");
      const params = this.buildSystemLogQueryParams(!reset);
      const url = "/api/logs/stream?" + params.toString();

      try {
        const resp = await fetch(url, {
          headers: Object.assign({ Accept: "text/event-stream" }, buildAuthHeaders()),
          signal: ctrl.signal,
        });
        if (!resp.ok || !resp.body) {
          const msg = await resp.text().catch(function () { return "HTTP " + resp.status; });
          this.setSystemLogStreamBadge("error", "流异常: " + resp.status);
          if (typeof this.showToast === "function") this.showToast("系统日志流连接失败: " + msg, "error");
          return;
        }
        this.setSystemLogStreamBadge("live", "SSE 实时中");
        const reader = resp.body.getReader();
        const decoder = new TextDecoder("utf-8");
        const sseState = { buffer: "" };
        let pendingRender = false;
        const scheduleRender = () => {
          if (pendingRender) return;
          pendingRender = true;
          const run = () => {
            pendingRender = false;
            this.renderSystemLogEntries();
          };
          if (typeof requestAnimationFrame === "function") requestAnimationFrame(run);
          else setTimeout(run, 16);
        };

        while (!ctrl.signal.aborted) {
          const result = await reader.read();
          if (result.done) break;
          const text = decoder.decode(result.value, { stream: true });
          parseSSEBlocks(text, sseState, (evName, dataStr) => {
            if (evName === "stats") {
              try {
                const payload = JSON.parse(dataStr);
                if (payload.stats) {
                  this.logsStats = payload.stats;
                  this.updateSystemLogKPIs();
                }
              } catch (_e) {}
              return;
            }
            if (evName === "log") {
              try {
                const entry = JSON.parse(dataStr);
                if (entry.seq && entry.seq <= this.logsLatestSeq) return;
                if (entry.seq) this.logsLatestSeq = entry.seq;
                this.logsEntries.push(entry);
                if (this.logsEntries.length > this.logsMaxClientEntries) {
                  this.logsEntries.splice(0, this.logsEntries.length - this.logsMaxClientEntries);
                }
                scheduleRender();
              } catch (_e) {}
            }
          });
        }
        if (!ctrl.signal.aborted && this.activeTab === "logs" && this.logsSubTab === "system" && !this.logsPaused) {
          this.setSystemLogStreamBadge("connecting", "重连中...");
          setTimeout(() => {
            if (this.activeTab === "logs" && this.logsSubTab === "system" && !this.logsPaused) {
              this.startSystemLogStream(false);
            }
          }, 2000);
        }
      } catch (err) {
        if (ctrl.signal.aborted) return;
        this.setSystemLogStreamBadge("error", "连接中断，重连中");
        setTimeout(() => {
          if (this.activeTab === "logs" && this.logsSubTab === "system" && !this.logsPaused) {
            this.startSystemLogStream(false);
          }
        }, 2500);
      }
    },

    renderSystemLogEntries() {
      const container = document.getElementById("syslogs-terminal-body");
      if (!container) return;
      container.classList.toggle("is-nowrap", !this.logsWrapLines);
      container.classList.toggle("is-hide-ts", !this.logsShowTimestamp);

      if (!this.logsEntries || this.logsEntries.length === 0) {
        container.innerHTML = '<div class="syslogs-empty">暂无匹配的日志记录 — 当系统运行、接口异常或执行器上报日志时将在此实时滚动展示。</div>';
        return;
      }

      const qEl = document.getElementById("logs-filter-query");
      const kw = qEl ? qEl.value.trim() : "";
      const html = this.logsEntries.map((e) => {
        const lvlCls = normalizeLevelClass(e.level);
        const ts = fmtShortTime(e.timestamp);
        const metaJob = e.job_id
          ? ' <button type="button" class="syslogs-link-chip" onclick="event.stopPropagation(); app.jumpToExecutorLogFromEntry(\'' + esc(e.runtime_id || "builtin") + '\', \'' + esc(e.job_id) + '\', \'' + esc(e.run_id || "") + '\')" title="查看该执行器运行流">' + esc(e.job_id) + (e.run_id ? "/" + esc(e.run_id.slice(0, 10)) : "") + "</button>"
          : "";
        let msgHtml = esc(e.message);
        if (kw && !this.logsRegex) {
          const idx = String(e.message || "").toLowerCase().indexOf(kw.toLowerCase());
          if (idx >= 0) {
            msgHtml = esc(e.message.slice(0, idx)) + '<mark class="syslogs-hl">' + esc(e.message.slice(idx, idx + kw.length)) + "</mark>" + esc(e.message.slice(idx + kw.length));
          }
        }
        const detailHtml = e.detail
          ? '<pre class="syslogs-row-detail" style="display:none;">' + esc(e.detail) + "</pre>"
          : "";
        const expandMark = e.detail ? '<span class="syslogs-expand-hint" title="点击展开详情">▸</span>' : "";
        return (
          '<div class="syslogs-row is-' + lvlCls + '" onclick="if(event.target.tagName!==\'BUTTON\'){var d=this.querySelector(\'.syslogs-row-detail\'); if(d) d.style.display=d.style.display===\'none\'?\'block\':\'none\';}">' +
            '<span class="syslogs-col-ts" title="' + esc(e.timestamp) + '">' + esc(ts) + "</span>" +
            '<span class="syslogs-lvl-badge is-' + lvlCls + '">' + esc(e.level || "INFO") + "</span>" +
            '<span class="syslogs-col-comp">' + esc(e.component || "system") + "</span>" +
            '<span class="syslogs-col-src">' + esc(e.source || "manager") + "</span>" +
            '<span class="syslogs-col-msg">' + expandMark + msgHtml + metaJob + "</span>" +
            detailHtml +
          "</div>"
        );
      }).join("");

      container.innerHTML = html;
      if (this.logsAutoScroll) {
        container.scrollTop = container.scrollHeight;
      }
    },

    onSystemLogsScroll(el) {
      if (!el) return;
      const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 48;
      this.logsAutoScroll = nearBottom;
      const btn = document.getElementById("syslogs-jump-bottom-btn");
      if (btn) btn.style.display = nearBottom ? "none" : "inline-flex";
    },

    jumpSystemLogsToBottom() {
      const el = document.getElementById("syslogs-terminal-body");
      if (!el) return;
      this.logsAutoScroll = true;
      el.scrollTop = el.scrollHeight;
      const btn = document.getElementById("syslogs-jump-bottom-btn");
      if (btn) btn.style.display = "none";
    },

    setSystemLogLevel(level) {
      this.logsLevel = level || "ALL";
      document.querySelectorAll(".syslogs-lvl-pill").forEach(function (btn) {
        btn.classList.toggle("active", btn.dataset.level === level);
      });
      if (this.logsSubTab !== "system") {
        this.switchSystemLogsSubTab("system");
        return;
      }
      this.startSystemLogStream(true);
    },

    onSystemLogFilterChange() {
      clearTimeout(this.logsFilterDebounce);
      this.logsFilterDebounce = setTimeout(() => {
        this.startSystemLogStream(true);
      }, 220);
    },

    toggleSystemLogRegex() {
      this.logsRegex = !this.logsRegex;
      const btn = document.getElementById("btn-logs-regex");
      if (btn) btn.classList.toggle("active", this.logsRegex);
      this.startSystemLogStream(true);
    },

    toggleSystemLogPause() {
      this.logsPaused = !this.logsPaused;
      const btn = document.getElementById("btn-logs-pause");
      if (btn) btn.textContent = this.logsPaused ? "▶ 恢复实时流" : "⏸ 暂停流";
      if (this.logsPaused) {
        this.stopSystemLogStream();
        this.setSystemLogStreamBadge("paused", "已暂停");
      } else {
        this.startSystemLogStream(false);
      }
    },

    toggleSystemLogWrap() {
      this.logsWrapLines = !this.logsWrapLines;
      const btn = document.getElementById("btn-logs-wrap");
      if (btn) btn.classList.toggle("active", this.logsWrapLines);
      this.renderSystemLogEntries();
    },

    toggleSystemLogTimestamp() {
      this.logsShowTimestamp = !this.logsShowTimestamp;
      const btn = document.getElementById("btn-logs-ts");
      if (btn) btn.classList.toggle("active", this.logsShowTimestamp);
      this.renderSystemLogEntries();
    },

    clearSystemLogView() {
      this.logsEntries = [];
      this.renderSystemLogEntries();
    },

    async clearSystemLogBuffer() {
      const ok = typeof this.confirmModal === "function"
        ? await this.confirmModal({
          title: "清空服务端系统日志缓冲",
          message: "确定清空服务端内存中的系统日志缓冲区吗？",
          desc: "清空后所有在线用户将无法再查看已清除的历史系统日志，且该操作会写入操作审计记录。",
          type: "danger",
          confirmText: "确认清空",
          cancelText: "取消",
        })
        : (typeof confirm === "function" ? confirm("确定清空服务端内存中的系统日志缓冲区？该操作会写入操作审计记录。") : true);
      if (!ok) return;
      try {
        const resp = await fetch("/api/logs/clear", { method: "POST", headers: buildAuthHeaders() });
        if (!resp.ok) {
          const msg = await resp.text();
          if (typeof this.showToast === "function") this.showToast("清空失败: " + msg, "error");
          return;
        }
        this.logsEntries = [];
        this.logsLatestSeq = 0;
        this.renderSystemLogEntries();
        this.refreshSystemLogSources();
        this.startSystemLogStream(true);
        if (typeof this.showToast === "function") this.showToast("已清空系统日志缓冲区", "success");
      } catch (err) {
        if (typeof this.showToast === "function") this.showToast("清空失败: " + err.message, "error");
      }
    },

    async exportSystemLogs(format) {
      const params = this.buildSystemLogQueryParams(false);
      params.set("format", format === "jsonl" ? "jsonl" : "log");
      try {
        const resp = await fetch("/api/logs/export?" + params.toString(), { headers: buildAuthHeaders() });
        if (!resp.ok) {
          if (typeof this.showToast === "function") this.showToast("导出失败: HTTP " + resp.status, "error");
          return;
        }
        const blob = await resp.blob();
        const url = URL.createObjectURL(blob);
        const a = document.createElement("a");
        a.href = url;
        a.download = format === "jsonl" ? "distlog-system.jsonl" : "distlog-system.log";
        document.body.appendChild(a);
        a.click();
        a.remove();
        URL.revokeObjectURL(url);
      } catch (err) {
        if (typeof this.showToast === "function") this.showToast("导出失败: " + err.message, "error");
      }
    },

    jumpToExecutorLogFromEntry(runtimeId, jobId, runId) {
      this.logsSubTab = "executors";
      if (jobId && runId) {
        this.logsSelectedJobId = jobId;
        this.logsSelectedRunId = runId;
        this.logsSelectedRuntimeId = runtimeId || "";
      } else {
        this.logsSelectedRuntimeId = runtimeId || "builtin";
        this.logsSelectedJobId = "";
        this.logsSelectedRunId = "";
      }
      this.switchSystemLogsSubTab("executors");
      if (jobId && runId) {
        this.selectExecutorRun(jobId, runId);
      } else {
        this.selectExecutorRuntime(runtimeId || "builtin");
      }
    },

    // ================= 执行器实时日志流工作台 =================

    renderExecutorSourcesPanel() {
      const rtListEl = document.getElementById("syslogs-runtime-list");
      const runListEl = document.getElementById("syslogs-run-list");
      const rts = (this.logsSources && this.logsSources.runtimes) || [];
      const runs = (this.logsSources && this.logsSources.runs) || [];

      if (rtListEl) {
        if (rts.length === 0) {
          rtListEl.innerHTML = '<div class="syslogs-side-empty">暂无已注册运行端</div>';
        } else {
          rtListEl.innerHTML = rts.map((rt) => {
            const active = !this.logsSelectedRunId && this.logsSelectedRuntimeId === rt.id;
            const errBadge = rt.error_logs > 0 ? '<span class="syslogs-mini-badge is-err">' + rt.error_logs + " ERR</span>" : "";
            const runBadge = rt.running_runs > 0 ? '<span class="syslogs-mini-badge is-run">' + rt.running_runs + " 运行</span>" : "";
            const execTags = (rt.executors || []).slice(0, 3).join(", ");
            return (
              '<button type="button" class="syslogs-rt-item' + (active ? " active" : "") + '" onclick="app.selectExecutorRuntime(\'' + esc(rt.id) + '\')">' +
                '<div class="syslogs-rt-head">' +
                  '<span class="syslogs-dot ' + (rt.online ? "is-online" : "is-offline") + '"></span>' +
                  '<span class="syslogs-rt-name" title="' + esc(rt.id) + '">' + esc(rt.name || rt.id) + "</span>" +
                  runBadge + errBadge +
                "</div>" +
                '<div class="syslogs-rt-meta">' +
                  esc(rt.id) + (execTags ? " · " + esc(execTags) : "") +
                "</div>" +
              "</button>"
            );
          }).join("");
        }
      }

      if (runListEl) {
        const kw = String(this.logsExecRunSearch || "").trim().toLowerCase();
        const stFilter = this.logsExecRunStatusFilter || "all";
        const filtered = runs.filter((r) => {
          if (stFilter !== "all" && r.status !== stFilter) return false;
          if (kw) {
            const hay = (r.job_id + " " + r.run_id + " " + r.runtime_id + " " + r.agent_id + " " + r.executor + " " + r.symptom).toLowerCase();
            if (hay.indexOf(kw) < 0) return false;
          }
          return true;
        });
        if (filtered.length === 0) {
          runListEl.innerHTML = '<div class="syslogs-side-empty">没有匹配的执行器任务记录</div>';
        } else {
          runListEl.innerHTML = filtered.map((r) => {
            const active = this.logsSelectedJobId === r.job_id && this.logsSelectedRunId === r.run_id;
            const stCls = r.status === "running" ? "is-running" : (r.status === "failed" ? "is-failed" : (r.status === "succeeded" ? "is-ok" : "is-muted"));
            const stLabel = r.status === "running" ? "运行中" : (r.status === "failed" ? "失败" : (r.status === "succeeded" ? "完成" : r.status));
            return (
              '<button type="button" class="syslogs-run-item' + (active ? " active" : "") + '" onclick="app.selectExecutorRun(\'' + esc(r.job_id) + '\', \'' + esc(r.run_id) + '\')">' +
                '<div class="syslogs-run-head">' +
                  '<span class="syslogs-run-status ' + stCls + '">' + esc(stLabel) + "</span>" +
                  '<span class="syslogs-run-exec">' + esc(r.executor || "exec") + "</span>" +
                  '<span class="syslogs-run-bytes">' + esc(fmtBytes(r.output_bytes)) + "</span>" +
                "</div>" +
                '<div class="syslogs-run-title">' + esc(r.symptom || r.job_id) + "</div>" +
                '<div class="syslogs-run-meta">' + esc(r.runtime_name || r.runtime_id) + " · " + esc(r.agent_id || "-") + " · " + esc(r.run_id.slice(0, 12)) + "</div>" +
              "</button>"
            );
          }).join("");
        }
      }
    },

    onExecutorRunSearch(val) {
      this.logsExecRunSearch = val || "";
      this.renderExecutorSourcesPanel();
    },

    onExecutorRunStatusFilter(val) {
      this.logsExecRunStatusFilter = val || "all";
      this.renderExecutorSourcesPanel();
    },

    selectExecutorRuntime(runtimeId) {
      this.logsSelectedRuntimeId = runtimeId || "builtin";
      this.logsSelectedJobId = "";
      this.logsSelectedRunId = "";
      this.logsExecLines = [];
      this.logsExecOffset = 0;
      this.logsExecStatus = "streaming";
      this.logsExecError = "";
      this.renderExecutorSourcesPanel();
      this.updateExecutorHeader();
      this.startExecutorLogStream();
    },

    selectExecutorRun(jobId, runId) {
      this.logsSelectedJobId = jobId || "";
      this.logsSelectedRunId = runId || "";
      const found = ((this.logsSources && this.logsSources.runs) || []).find(function (r) {
        return r.job_id === jobId && r.run_id === runId;
      });
      if (found) this.logsSelectedRuntimeId = found.runtime_id;
      this.logsExecLines = [];
      this.logsExecOffset = 0;
      this.logsExecStatus = found ? found.status : "connecting";
      this.logsExecError = found ? (found.error || "") : "";
      this.renderExecutorSourcesPanel();
      this.updateExecutorHeader();
      this.startExecutorLogStream();
    },

    updateExecutorHeader() {
      const titleEl = document.getElementById("syslogs-exec-title");
      const metaEl = document.getElementById("syslogs-exec-meta");
      const stEl = document.getElementById("syslogs-exec-status-badge");
      const jumpBtn = document.getElementById("syslogs-exec-open-job-btn");

      if (this.logsSelectedJobId && this.logsSelectedRunId) {
        if (titleEl) titleEl.textContent = "执行任务流: " + this.logsSelectedJobId + " / " + this.logsSelectedRunId;
        if (metaEl) metaEl.textContent = "运行端: " + (this.logsSelectedRuntimeId || "builtin") + " · 已接收 " + fmtBytes(this.logsExecOffset);
        if (jumpBtn) jumpBtn.style.display = "inline-flex";
      } else {
        if (titleEl) titleEl.textContent = "运行端实时日志: " + (this.logsSelectedRuntimeId || "builtin");
        if (metaEl) metaEl.textContent = "订阅 runtime 结构化运行与失败日志 (SSE)";
        if (jumpBtn) jumpBtn.style.display = "none";
      }
      if (stEl) {
        const st = this.logsExecStatus || "idle";
        stEl.className = "syslogs-run-status " + (st === "running" || st === "streaming" ? "is-running" : (st === "failed" || st === "error" ? "is-failed" : (st === "succeeded" ? "is-ok" : "is-muted")));
        stEl.textContent = st === "streaming" ? "实时流中" : (st === "running" ? "运行中" : (st === "succeeded" ? "已完成" : (st === "failed" ? "失败" : st)));
      }
      if (this.logsSubTab === "executors") {
        if (this.logsExecPaused) {
          this.setSystemLogStreamBadge("paused", "执行器已暂停");
        } else {
          const st = this.logsExecStatus || "idle";
          if (st === "streaming" || st === "running") {
            this.setSystemLogStreamBadge("live", "执行器实时中");
          } else if (st === "succeeded") {
            this.setSystemLogStreamBadge("live", "执行已完成");
          } else if (st === "failed" || st === "error") {
            this.setSystemLogStreamBadge("error", "执行流异常");
          } else {
            this.setSystemLogStreamBadge("connecting", "执行器连接中");
          }
        }
      }
    },

    stopExecutorLogStream() {
      if (this.logsExecAbort) {
        this.logsExecAbort.abort();
        this.logsExecAbort = null;
      }
    },

    async startExecutorLogStream() {
      this.stopExecutorLogStream();
      if (this.logsExecPaused) return;
      const params = new URLSearchParams();
      if (this.logsSelectedJobId && this.logsSelectedRunId) {
        params.set("job_id", this.logsSelectedJobId);
        params.set("run_id", this.logsSelectedRunId);
        if (this.logsExecOffset > 0) params.set("offset", String(this.logsExecOffset));
      } else if (this.logsSelectedRuntimeId) {
        params.set("runtime_id", this.logsSelectedRuntimeId);
      } else {
        return;
      }

      const ctrl = new AbortController();
      this.logsExecAbort = ctrl;
      this.renderExecutorLogStream();
      try {
        const resp = await fetch("/api/logs/executors/stream?" + params.toString(), {
          headers: Object.assign({ Accept: "text/event-stream" }, buildAuthHeaders()),
          signal: ctrl.signal,
        });
        if (!resp.ok || !resp.body) {
          this.logsExecStatus = "error";
          this.logsExecError = "HTTP " + resp.status;
          this.updateExecutorHeader();
          this.renderExecutorLogStream();
          return;
        }
        const reader = resp.body.getReader();
        const decoder = new TextDecoder("utf-8");
        const sseState = { buffer: "" };
        let pending = false;
        const schedule = () => {
          if (pending) return;
          pending = true;
          const run = () => {
            pending = false;
            this.updateExecutorHeader();
            this.renderExecutorLogStream();
          };
          if (typeof requestAnimationFrame === "function") requestAnimationFrame(run);
          else setTimeout(run, 16);
        };

        while (!ctrl.signal.aborted) {
          const res = await reader.read();
          if (res.done) break;
          parseSSEBlocks(decoder.decode(res.value, { stream: true }), sseState, (evName, dataStr) => {
            try {
              const payload = JSON.parse(dataStr);
              if (evName === "status") {
                if (payload.status) this.logsExecStatus = payload.status;
                if (typeof payload.offset === "number") this.logsExecOffset = payload.offset;
                if (payload.error) this.logsExecError = payload.error;
                if (payload.truncated) {
                  this.logsExecLines.push({ kind: "section", text: "⋯ 已从末尾 128 KB 开始流式加载（完整日志可点右上角下载）" });
                }
                schedule();
              } else if (evName === "chunk") {
                if (typeof payload.offset === "number") this.logsExecOffset = payload.offset;
                const lines = String(payload.data || "").split(/\r?\n/);
                lines.forEach((ln, idx) => {
                  if (idx === lines.length - 1 && ln === "") return;
                  this.logsExecLines.push({ kind: classifyRawLine(ln), text: ln });
                });
                if (this.logsExecLines.length > 4000) {
                  this.logsExecLines.splice(0, this.logsExecLines.length - 4000);
                }
                schedule();
              } else if (evName === "log") {
                const lvl = normalizeLevelClass(payload.level);
                const text = "[" + fmtShortTime(payload.timestamp) + "] [" + (payload.level || "INFO") + "] [" + (payload.component || "executor") + "]" + (payload.job_id ? " job=" + payload.job_id : "") + " " + (payload.message || "");
                this.logsExecLines.push({ kind: lvl === "error" ? "error" : (lvl === "warn" ? "warn" : "normal"), text: text });
                if (payload.detail) {
                  this.logsExecLines.push({ kind: "normal", text: "  | " + String(payload.detail).replace(/\n/g, "\n  | ") });
                }
                if (this.logsExecLines.length > 4000) {
                  this.logsExecLines.splice(0, this.logsExecLines.length - 4000);
                }
                schedule();
              }
            } catch (_e) {}
          });
        }
      } catch (_err) {
        if (!ctrl.signal.aborted) {
          this.logsExecStatus = "error";
          this.updateExecutorHeader();
        }
      }
    },

    renderExecutorLogStream() {
      const el = document.getElementById("syslogs-exec-terminal");
      if (!el) return;
      const kw = String(this.logsExecFilter || "").trim().toLowerCase();
      const onlyErr = Boolean(this.logsExecShowOnlyErrors);
      const filtered = this.logsExecLines.filter(function (ln) {
        if (onlyErr && ln.kind !== "error" && ln.kind !== "warn") return false;
        if (kw && String(ln.text || "").toLowerCase().indexOf(kw) < 0) return false;
        return true;
      });
      if (filtered.length === 0) {
        if (this.logsExecLines.length > 0) {
          el.innerHTML =
            '<div class="syslogs-empty">当前过滤条件下无匹配日志（共已接收 ' + this.logsExecLines.length + ' 行）' +
            ' <button type="button" class="btn btn-secondary btn-xs" style="margin-left:8px;" onclick="app.resetExecutorLogFilters()">重置过滤</button></div>';
        } else {
          el.innerHTML = '<div class="syslogs-empty">' + (this.logsExecError ? "执行错误: " + esc(this.logsExecError) : "等待执行器输出日志流...") + "</div>";
        }
        return;
      }
      el.innerHTML = filtered.map(function (ln) {
        return '<div class="syslogs-exec-line is-' + esc(ln.kind || "normal") + '">' + esc(ln.text) + "</div>";
      }).join("");
      if (this.logsExecAutoScroll) {
        el.scrollTop = el.scrollHeight;
      }
    },

    resetExecutorLogFilters() {
      this.logsExecFilter = "";
      this.logsExecShowOnlyErrors = false;
      const inp = document.getElementById("syslogs-exec-filter-input");
      if (inp) inp.value = "";
      const errBtn = document.getElementById("btn-logs-exec-err-only");
      if (errBtn && errBtn.classList && typeof errBtn.classList.toggle === "function") {
        errBtn.classList.toggle("active", false);
      }
      this.renderExecutorLogStream();
    },

    onExecutorLogFilterInput(val) {
      this.logsExecFilter = val || "";
      this.renderExecutorLogStream();
    },

    toggleExecutorOnlyErrors() {
      this.logsExecShowOnlyErrors = !this.logsExecShowOnlyErrors;
      const btn = document.getElementById("btn-logs-exec-err-only");
      if (btn) btn.classList.toggle("active", this.logsExecShowOnlyErrors);
      this.renderExecutorLogStream();
    },

    toggleExecutorLogPause() {
      this.logsExecPaused = !this.logsExecPaused;
      const btn = document.getElementById("btn-logs-exec-pause");
      if (btn) btn.textContent = this.logsExecPaused ? "▶ 恢复流" : "⏸ 暂停流";
      if (this.logsExecPaused) {
        this.stopExecutorLogStream();
        if (this.logsSubTab === "executors") this.setSystemLogStreamBadge("paused", "执行器已暂停");
      } else {
        this.startExecutorLogStream();
        this.updateExecutorHeader();
      }
    },

    onExecutorLogScroll(el) {
      if (!el) return;
      const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 48;
      this.logsExecAutoScroll = nearBottom;
      const btn = document.getElementById("syslogs-exec-jump-bottom-btn");
      if (btn) btn.style.display = nearBottom ? "none" : "inline-flex";
    },

    jumpExecutorLogsToBottom() {
      const el = document.getElementById("syslogs-exec-terminal");
      if (!el) return;
      this.logsExecAutoScroll = true;
      el.scrollTop = el.scrollHeight;
      const btn = document.getElementById("syslogs-exec-jump-bottom-btn");
      if (btn) btn.style.display = "none";
    },

    async copyExecutorLogText() {
      const txt = this.logsExecLines.map(function (l) { return l.text; }).join("\n");
      if (!txt) {
        if (typeof this.showToast === "function") this.showToast("当前暂无可复制的执行器日志", "warning");
        return;
      }
      if (typeof this.copyToClipboard === "function") {
        const ok = await this.copyToClipboard(txt);
        if (ok && typeof this.showToast === "function") this.showToast("已复制执行器日志", "success");
        return;
      }
      if (typeof navigator !== "undefined" && navigator.clipboard && navigator.clipboard.writeText) {
        try {
          await navigator.clipboard.writeText(txt);
          if (typeof this.showToast === "function") this.showToast("已复制执行器日志", "success");
        } catch (_e) {}
      }
    },

    async downloadExecutorLog() {
      if (this.logsSelectedJobId && this.logsSelectedRunId) {
        try {
          const url = "/api/logs/executors/tail?job_id=" + encodeURIComponent(this.logsSelectedJobId) + "&run_id=" + encodeURIComponent(this.logsSelectedRunId) + "&tail_bytes=" + (2 * 1024 * 1024);
          const resp = await fetch(url, { headers: buildAuthHeaders() });
          if (!resp.ok) return;
          const data = await resp.json();
          const blob = new Blob([data.output || ""], { type: "text/plain;charset=utf-8" });
          const objUrl = URL.createObjectURL(blob);
          const a = document.createElement("a");
          a.href = objUrl;
          a.download = this.logsSelectedJobId + "-" + this.logsSelectedRunId + ".log";
          document.body.appendChild(a);
          a.click();
          a.remove();
          URL.revokeObjectURL(objUrl);
        } catch (_e) {}
        return;
      }
      const txt = this.logsExecLines.map(function (l) { return l.text; }).join("\n");
      const blob = new Blob([txt], { type: "text/plain;charset=utf-8" });
      const objUrl = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = objUrl;
      a.download = "runtime-" + (this.logsSelectedRuntimeId || "builtin") + ".log";
      document.body.appendChild(a);
      a.click();
      a.remove();
      URL.revokeObjectURL(objUrl);
    },

    openSelectedLogJob() {
      if (!this.logsSelectedJobId) return;
      if (typeof this.switchTab === "function") {
        this.switchTab("squad-tasks");
      }
      if (typeof this.openSquadWorkbench === "function") {
        this.openSquadWorkbench(this.logsSelectedJobId, "console");
      }
    },
  });
})();
