// 分布式系统日志分析系统 - 前端核心基座模块 (State, Init, Toast, API, Auth, Nav)

const app = {
  token: localStorage.getItem("token") || "",
  currentUser: null,
  activeTab: "dashboard",
  archives: [],
  archiveFilterText: "",
  nodes: [],
  users: [],
  rules: [],
  rulesCurrentPage: 1,
  rulesPageSize: 15,
  rulesSearchQuery: "",
  cachedNoiseRules: [],
  noiseCurrentPage: 1,
  noisePageSize: 15,
  noiseSearchQuery: "",
  preprocessRules: [],
  chartScripts: [],
  extractScripts: [],
  tools: [],
  currentMatchedChartRules: [],
  activeChartData: null,
  activeChartState: {
    archiveID: null,
    filePath: null,
    ruleID: null,
    currentGroup: "__all__",
    selectedSeries: "__all__",
    searchKeyword: "",
    isTop5Focus: false,
    startTime: null,
    endTime: null,
    fullStartTime: null,
    fullEndTime: null,
    isZoomed: false,
    hoverIndex: -1,
    currentAnomalyIdx: 0,
    brushStart: null,
    brushEnd: null,
    groupCache: new Map(),
    isTooltipPinned: false,
    isTooltipExpanded: false,
    tooltipFilterKeyword: "",
    tooltipHideTimer: null,
    isHoveringBubble: false,
    hiddenSeries: new Set(),
  },
  currentViewingArchiveID: null,
  currentErrorArchiveID: null,
  csvState: {
    active: false,
    rawText: "",
    headers: [],
    rows: [],
    filteredRows: [],
    sortCol: -1,
    sortDir: "asc",
    filterText: "",
    filterCol: "__all__",
    currentPage: 1,
    loadedPages: 1,
    pageSize: 50,
    totalPages: 1,
    isLoadingNextPage: false,
  },
  openedTabs: [], // 多文件标签页列表: [{ archiveID, relPath, size, name }]
  archiveScope: "all", // "all" | "mine"
  _singleFileAIEpoch: 0,
  singleFileAIActiveRunID: null,
  shareToken: null,
  shareInfo: null,
  pendingShareTarget: null,
  archiveSortCol: "created_at",
  archiveSortDir: "desc",
  viewerWrapMode: localStorage.getItem("viewerWrapMode") === "nowrap" ? false : true,
  viewerFontSize: parseInt(localStorage.getItem("viewerFontSize") || "13", 10),
  appTheme: localStorage.getItem("appTheme") || "dark",
  appLogDarkTerminal: localStorage.getItem("appLogDarkTerminal") === "1",
  viewerLevelFilter: "ALL",
  recentSearches: JSON.parse(localStorage.getItem("recentSearches") || "[]"),

  init() {
    this.hijackNativeAlert();
    this.initSidebarState();
    this.bindEvents();
    this.checkShareLinkOnStartup();
    this.renderRecentSearches();
    this.applyTheme(this.appTheme);
    this.applyViewerPreferences();
    this.updateArchiveSortIndicators();
    if (window.matchMedia) {
      try {
        const mq = window.matchMedia("(prefers-color-scheme: dark)");
        const onSysThemeChange = () => {
          if (this.appTheme === "system") this.applyTheme("system");
        };
        if (mq.addEventListener) mq.addEventListener("change", onSysThemeChange);
        else if (mq.addListener) mq.addListener(onSysThemeChange);
      } catch (e) {}
    }
  },

  resolveEffectiveTheme(theme) {
    const t = theme || "dark";
    if (t === "system") {
      if (typeof window !== "undefined" && window.matchMedia) {
        return window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
      }
      return "dark";
    }
    return ["dark", "light", "warm", "oled"].includes(t) ? t : "dark";
  },

  applyTheme(theme) {
    const pref = theme || "dark";
    const resolved = this.resolveEffectiveTheme(pref);
    if (typeof document !== "undefined" && document.documentElement) {
      document.documentElement.setAttribute("data-theme", resolved);
      document.documentElement.style.colorScheme = (resolved === "light" || resolved === "warm") ? "light" : "dark";
      if (this.appLogDarkTerminal) {
        document.documentElement.setAttribute("data-log-dark", "1");
      } else {
        document.documentElement.removeAttribute("data-log-dark");
      }
      const sel = document.getElementById("app-theme-select");
      if (sel) sel.value = pref;
      if (typeof document.querySelectorAll === "function") {
        document.querySelectorAll(".theme-swatch-btn").forEach(btn => {
          btn.classList.toggle("active", btn.dataset && btn.dataset.themeSwatch === resolved);
        });
      }
      const logDarkBtn = document.getElementById("btn-viewer-log-dark");
      if (logDarkBtn) {
        logDarkBtn.innerText = this.appLogDarkTerminal ? "开启" : "关闭";
        logDarkBtn.classList.toggle("btn-primary", this.appLogDarkTerminal);
        logDarkBtn.classList.toggle("btn-secondary", !this.appLogDarkTerminal);
      }
    }
    if (typeof window !== "undefined" && typeof CustomEvent !== "undefined") {
      window.dispatchEvent(new CustomEvent("app:themechange", { detail: { preference: pref, theme: resolved } }));
    }
  },

  setTheme(theme) {
    this.appTheme = theme || "dark";
    localStorage.setItem("appTheme", this.appTheme);
    this.applyTheme(this.appTheme);
  },

  toggleViewerLogDark() {
    this.appLogDarkTerminal = !this.appLogDarkTerminal;
    localStorage.setItem("appLogDarkTerminal", this.appLogDarkTerminal ? "1" : "0");
    this.applyTheme(this.appTheme);
  },

  getThemeTokens() {
    if (typeof getComputedStyle === "undefined" || typeof document === "undefined") {
      return {
        bgCanvas: "#0b0f19",
        bgSurface: "#0f172a",
        bgElevated: "#1e293b",
        textMain: "#f1f5f9",
        textMuted: "#94a3b8",
        textDim: "#64748b",
        borderColor: "rgba(148, 163, 184, 0.14)",
        primary: "#38bdf8",
        danger: "#ef4444",
        warning: "#f59e0b",
        success: "#10b981",
        gridLine: "rgba(255, 255, 255, 0.06)",
        axisLine: "rgba(255, 255, 255, 0.16)",
        isLight: false
      };
    }
    const cs = getComputedStyle(document.documentElement);
    const val = (name, fb) => (cs.getPropertyValue(name) || "").trim() || fb;
    const activeTheme = document.documentElement.getAttribute("data-theme") || "dark";
    return {
      bgCanvas: val("--bg-canvas", "#0b0f19"),
      bgSurface: val("--bg-surface", "#0f172a"),
      bgElevated: val("--bg-elevated", "#1e293b"),
      textMain: val("--text-main", "#f1f5f9"),
      textMuted: val("--text-muted", "#94a3b8"),
      textDim: val("--text-dim", "#64748b"),
      borderColor: val("--border-color", "rgba(148, 163, 184, 0.14)"),
      primary: val("--primary", "#38bdf8"),
      danger: val("--danger", "#ef4444"),
      warning: val("--warning", "#f59e0b"),
      success: val("--success", "#10b981"),
      gridLine: val("--chart-grid", "rgba(255, 255, 255, 0.06)"),
      axisLine: val("--chart-axis", "rgba(255, 255, 255, 0.16)"),
      isLight: activeTheme === "light" || activeTheme === "warm"
    };
  },

  // 劫持原生阻塞 alert()，无缝转换为非阻塞悬浮 Toast 消息并输出控制台调用栈
  hijackNativeAlert() {
    if (typeof window !== "undefined") {
      window.alert = (msg) => {
        const text = String(msg || "");
        console.warn("[SafeShield Intercepted window.alert]:", text, new Error().stack);
        let type = "warning";
        if (text.includes("成功") || text.includes("✔") || text.includes("🎉") || text.includes("通过")) {
          type = "success";
        } else if (text.includes("失败") || text.includes("错误") || text.includes("异常") || text.includes("❌")) {
          type = "error";
        } else if (text.includes("请") || text.includes("已") || text.includes("未")) {
          type = "info";
        }
        this.toast(text, type);
      };
    }
  },

  // 全局非阻塞 Toast 浮动通知系统
  toast(message, type = "info", duration = 3500) {
    const container = document.getElementById("toast-container");
    if (!container) return;

    const toastEl = document.createElement("div");
    toastEl.className = `toast-item toast-${type}`;

    const icons = {
      success: "✅",
      error: "❌",
      warning: "⚠️",
      info: "ℹ️",
    };
    const icon = icons[type] || "🔔";

    toastEl.innerHTML = `
      <span class="toast-icon">${icon}</span>
      <div class="toast-body">${this.escape(message).replace(/\n/g, '<br>')}</div>
      <button class="toast-close" title="关闭">&times;</button>
      <div class="toast-progress">
        <div class="toast-progress-bar" style="animation-duration: ${duration}ms;"></div>
      </div>
    `;

    const closeBtn = toastEl.querySelector(".toast-close");
    let timer = null;

    const dismiss = () => {
      if (timer) clearTimeout(timer);
      toastEl.classList.add("toast-out");
      setTimeout(() => {
        if (toastEl.parentNode) toastEl.parentNode.removeChild(toastEl);
      }, 250);
    };

    closeBtn.addEventListener("click", dismiss);
    timer = setTimeout(dismiss, duration);

    container.appendChild(toastEl);
  },

  toastSuccess(msg, dur) { this.toast(msg, "success", dur || 3000); },
  toastError(msg, dur) { this.toast(msg, "error", dur || 5000); },
  toastWarning(msg, dur) { this.toast(msg, "warning", dur || 4000); },
  toastInfo(msg, dur) { this.toast(msg, "info", dur || 3500); },
  showToast(message, type = "info", duration = 3500) {
    const typeMap = {
      success: "success",
      danger: "error",
      error: "error",
      warning: "warning",
      warn: "warning",
      info: "info"
    };
    return this.toast(message, typeMap[type] || "info", duration);
  },
  showNotification(message, type = "info", duration = 3500) {
    return this.showToast(message, type, duration);
  },

  // 安全剪贴板拷贝 (支持现代 Navigator Clipboard API 及非安全上下文/HTTP 环境下的 document.execCommand 降级)
  async copyToClipboard(text) {
    if (!text) return false;
    if (typeof navigator !== "undefined" && navigator.clipboard && navigator.clipboard.writeText) {
      try {
        await navigator.clipboard.writeText(text);
        return true;
      } catch (e) {
        // 部分浏览器权限拒绝或非焦点状态，降级到 textarea
      }
    }
    return this.fallbackCopyToClipboard(text);
  },

  fallbackCopyToClipboard(text) {
    try {
      const textArea = document.createElement("textarea");
      textArea.value = text;
      textArea.style.position = "fixed";
      textArea.style.top = "-9999px";
      textArea.style.left = "-9999px";
      textArea.style.opacity = "0";
      textArea.setAttribute("readonly", "");
      document.body.appendChild(textArea);
      textArea.focus();
      textArea.select();
      const ok = document.execCommand("copy");
      document.body.removeChild(textArea);
      return !!ok;
    } catch (err) {
      return false;
    }
  },

  // 全局非阻塞 Promise 确认对话框 (替代原生 window.confirm)
  _confirmResolver: null,
  confirmModal(options = {}) {
    if (typeof options === "string") {
      options = { message: options };
    }
    const title = options.title || "操作确认";
    const message = options.message || "确定要继续执行此操作吗？";
    const desc = options.desc || options.description || "";
    const type = options.type || "warning"; // danger | warning | info
    const confirmText = options.confirmText || "确认";
    const cancelText = options.cancelText || "取消";
    const singleButton = Boolean(options.singleButton);

    const modal = document.getElementById("modal-generic-confirm");
    if (!modal) {
      // 容错兜底
      return Promise.resolve(window.confirm ? window.confirm(message.replace(/<[^>]+>/g, '')) : true);
    }

    const box = document.getElementById("modal-generic-confirm-box");
    const titleText = document.getElementById("modal-generic-confirm-title-text");
    const iconEl = document.getElementById("modal-generic-confirm-icon");
    const msgEl = document.getElementById("modal-generic-confirm-message");
    const descEl = document.getElementById("modal-generic-confirm-desc");
    const btnOk = document.getElementById("btn-generic-confirm-ok");
    const btnCancel = document.getElementById("btn-generic-confirm-cancel");

    if (titleText) titleText.textContent = title;
    if (msgEl) msgEl.innerHTML = message;

    if (descEl) {
      if (desc) {
        descEl.innerHTML = desc;
        descEl.style.display = "block";
      } else {
        descEl.style.display = "none";
      }
    }

    // 根据不同风险等级定制图标与按钮样式
    if (iconEl && box && btnOk) {
      if (type === "danger") {
        iconEl.textContent = "🗑️";
        box.style.border = "1px solid #ef4444";
        btnOk.className = "btn btn-danger btn-sm";
        btnOk.style.background = "#dc2626";
        btnOk.style.borderColor = "#ef4444";
      } else if (type === "warning") {
        iconEl.textContent = "⚠️";
        box.style.border = "1px solid #f59e0b";
        btnOk.className = "btn btn-warning btn-sm";
        btnOk.style.background = "#d97706";
        btnOk.style.borderColor = "#f59e0b";
      } else {
        iconEl.textContent = "ℹ️";
        box.style.border = "1px solid #38bdf8";
        btnOk.className = "btn btn-primary btn-sm";
        btnOk.style.background = "#0284c7";
        btnOk.style.borderColor = "#38bdf8";
      }
    }

    if (btnOk) btnOk.textContent = confirmText;
    if (btnCancel) {
      btnCancel.textContent = cancelText;
      btnCancel.style.display = singleButton ? "none" : "";
    }

    if (this._confirmResolver) {
      this._confirmResolver(false);
      this._confirmResolver = null;
    }

    return new Promise((resolve) => {
      this._confirmResolver = resolve;
      this.openModal("modal-generic-confirm");
      setTimeout(() => {
        if (singleButton && btnOk) {
          btnOk.focus();
        } else if (btnCancel) {
          btnCancel.focus();
        }
      }, 60);
    });
  },

  _resolveGenericConfirm(result) {
    this.closeModal("modal-generic-confirm");
    if (typeof this._confirmResolver === "function") {
      const res = this._confirmResolver;
      this._confirmResolver = null;
      res(!!result);
    }
  },

  alertModal(options = {}) {
    if (typeof options === "string") {
      options = { message: options };
    }
    const opt = Object.assign({}, options, {
      title: options.title || "系统提示",
      type: options.type || "info",
      singleButton: true,
      confirmText: options.confirmText || "我知道了"
    });
    return this.confirmModal(opt);
  },

  // 全局非阻塞 Promise 单行/口令/多行输入对话框 (替代原生 window.prompt)
  _promptResolver: null,
  promptModal(options = {}) {
    if (typeof options === "string") {
      options = { message: options };
    }
    const title = options.title || "请输入";
    const message = options.message || "";
    const defaultValue = options.defaultValue || "";
    const placeholder = options.placeholder || "";
    const isPassword = Boolean(options.isPassword);
    const multiline = Boolean(options.multiline);
    const desc = options.desc || options.description || "";
    const confirmText = options.confirmText || "确定";

    const modal = document.getElementById("modal-generic-prompt");
    if (!modal) {
      return Promise.resolve(window.prompt ? window.prompt(message, defaultValue) : defaultValue);
    }

    const titleEl = document.getElementById("modal-generic-prompt-title-text");
    const msgEl = document.getElementById("modal-generic-prompt-message");
    const input = document.getElementById("modal-generic-prompt-input");
    const textarea = document.getElementById("modal-generic-prompt-textarea");
    const descEl = document.getElementById("modal-generic-prompt-desc");
    const btnOk = document.getElementById("btn-generic-prompt-ok");
    const togglePwdBtn = document.getElementById("btn-generic-prompt-toggle-pwd");

    if (titleEl) titleEl.textContent = title;
    if (msgEl) msgEl.textContent = message;

    if (multiline) {
      if (input) input.style.display = "none";
      if (textarea) {
        textarea.style.display = "block";
        textarea.value = defaultValue;
        textarea.placeholder = placeholder;
        if (!textarea._hasKeydown) {
          textarea._hasKeydown = true;
          textarea.addEventListener("keydown", (evt) => {
            if ((evt.ctrlKey || evt.metaKey) && evt.key === "Enter") {
              evt.preventDefault();
              this._submitGenericPrompt(evt);
            }
          });
        }
      }
    } else {
      if (textarea) textarea.style.display = "none";
      if (input) {
        input.style.display = "block";
        input.type = isPassword ? "password" : "text";
        input.value = defaultValue;
        input.placeholder = placeholder;
      }
    }

    if (togglePwdBtn) {
      togglePwdBtn.style.display = (!multiline && isPassword) ? "block" : "none";
      togglePwdBtn.textContent = "👁️";
    }
    if (descEl) {
      if (desc) {
        descEl.innerHTML = desc;
        descEl.style.display = "block";
      } else {
        descEl.style.display = "none";
      }
    }
    if (btnOk) btnOk.textContent = confirmText;

    if (typeof this._promptResolver === "function") {
      const prevRes = this._promptResolver;
      this._promptResolver = null;
      prevRes(null);
    }

    return new Promise((resolve) => {
      this._promptResolver = resolve;
      this.openModal("modal-generic-prompt");
      setTimeout(() => {
        const target = multiline ? textarea : input;
        if (target) {
          target.focus();
          if (typeof target.select === "function") target.select();
        }
      }, 60);
    });
  },

  _resolveGenericPrompt(val) {
    this.closeModal("modal-generic-prompt");
    if (typeof this._promptResolver === "function") {
      const res = this._promptResolver;
      this._promptResolver = null;
      res(val);
    }
  },

  _submitGenericPrompt(e) {
    if (e && e.preventDefault) e.preventDefault();
    const textarea = document.getElementById("modal-generic-prompt-textarea");
    const input = document.getElementById("modal-generic-prompt-input");
    let val = "";
    if (textarea && textarea.style.display !== "none") {
      val = textarea.value;
    } else if (input) {
      val = input.value;
    }
    this._resolveGenericPrompt(val);
  },

  _togglePromptPasswordVisibility() {
    const input = document.getElementById("modal-generic-prompt-input");
    const togglePwdBtn = document.getElementById("btn-generic-prompt-toggle-pwd");
    if (!input) return;
    if (input.type === "password") {
      input.type = "text";
      if (togglePwdBtn) togglePwdBtn.textContent = "🙈";
    } else {
      input.type = "password";
      if (togglePwdBtn) togglePwdBtn.textContent = "👁️";
    }
  },

  // 全局非阻塞代码/长文本查看与复制对话框 (高保真调试信息查看)
  showCodeModal(options = {}) {
    if (typeof options === "string") {
      options = { content: options };
    }
    const title = options.title || "查看内容";
    const content = options.content || "";
    const desc = options.desc || "";

    const modal = document.getElementById("modal-generic-code-view");
    if (!modal) {
      this.alertModal({ title, message: desc, desc: content });
      return;
    }

    const titleEl = document.getElementById("modal-generic-code-title");
    const descEl = document.getElementById("modal-generic-code-desc");
    const textarea = document.getElementById("modal-generic-code-content");
    const metaEl = document.getElementById("modal-generic-code-meta");

    if (titleEl) titleEl.textContent = title;
    if (descEl) {
      descEl.innerHTML = desc;
      descEl.style.display = desc ? "block" : "none";
    }
    if (textarea) textarea.value = content;
    if (metaEl) {
      const charCount = content.length;
      const lineCount = content ? content.split("\n").length : 0;
      metaEl.textContent = `共 ${charCount.toLocaleString()} 字符 · ${lineCount} 行`;
    }

    this.openModal("modal-generic-code-view");
  },

  async _copyGenericCodeContent() {
    const textarea = document.getElementById("modal-generic-code-content");
    const text = textarea ? textarea.value : "";
    if (!text) return;
    const ok = await this.copyToClipboard(text);
    if (ok) {
      this.showToast("已成功复制全文到剪贴板！", "success");
    } else {
      if (textarea) {
        textarea.focus();
        textarea.select();
      }
      this.showToast("复制失败，已自动全选文本，请使用 Ctrl+C / Cmd+C 复制", "warning");
    }
  },

  // SRE 智能体外部操作人工核验与审计登记模态框
  _manualVerifyResolver: null,
  showManualVerificationModal(options = {}) {
    const op = options.op || {};
    const outcome = options.outcome || "completed"; // "completed" | "not_executed"
    const outcomeLabel = outcome === "completed" ? "已核验完成" : "未执行（允许重试）";

    const modal = document.getElementById("modal-manual-verification");
    if (!modal) {
      return Promise.resolve(null);
    }

    const card = document.getElementById("manual-verify-summary-card");
    if (card) {
      const toolName = op.tool || op.key || "外部操作";
      const escTool = this.escape ? this.escape(toolName) : toolName;
      const escKey = this.escape ? this.escape(op.key || "") : (op.key || "");
      const escStage = this.escape ? this.escape(op.stage_id || "") : (op.stage_id || "");
      const escErr = op.error ? (this.escape ? this.escape(op.error) : op.error) : "";
      card.innerHTML = `
        <div style="display:flex; justify-content:space-between; align-items:center; margin-bottom:6px;">
          <span style="font-weight:600; color:var(--text-main); font-size:13px;">📌 目标操作: <code>${escTool}</code></span>
          <span class="badge ${outcome === "completed" ? "badge-success" : "badge-warning"}">${outcomeLabel}</span>
        </div>
        <div style="color:var(--text-muted); font-size:11.5px; word-break:break-all; line-height:1.5;">
          操作 Key: <code>${escKey}</code> · 阶段: <code>${escStage}</code>
        </div>
        ${escErr ? `<div style="margin-top:6px; color:#ef4444; font-size:11.5px; background:rgba(239,68,68,0.1); padding:6px 8px; border-radius:4px; word-break:break-all;"><strong>异常回执:</strong> ${escErr}</div>` : ""}
      `;
    }

    const reasonInput = document.getElementById("manual-verify-reason");
    const refInput = document.getElementById("manual-verify-result-ref");
    const observedInput = document.getElementById("manual-verify-observed");
    const completedGroup = document.getElementById("manual-verify-completed-group");

    if (reasonInput) reasonInput.value = "";
    if (refInput) refInput.value = op.result_ref || "";
    if (observedInput) observedInput.value = "";

    if (completedGroup) {
      completedGroup.style.display = outcome === "completed" ? "flex" : "none";
    }

    if (typeof this._manualVerifyResolver === "function") {
      const prevRes = this._manualVerifyResolver;
      this._manualVerifyResolver = null;
      prevRes(null);
    }

    return new Promise((resolve) => {
      this._manualVerifyResolver = resolve;
      this.openModal("modal-manual-verification");
      setTimeout(() => {
        if (reasonInput) reasonInput.focus();
      }, 60);
    });
  },

  _resolveManualVerification(payload) {
    this.closeModal("modal-manual-verification");
    if (typeof this._manualVerifyResolver === "function") {
      const res = this._manualVerifyResolver;
      this._manualVerifyResolver = null;
      res(payload);
    }
  },

  _submitManualVerification(e) {
    if (e && e.preventDefault) e.preventDefault();
    const reasonInput = document.getElementById("manual-verify-reason");
    const refInput = document.getElementById("manual-verify-result-ref");
    const observedInput = document.getElementById("manual-verify-observed");
    const reason = reasonInput ? reasonInput.value.trim() : "";
    if (!reason) {
      this.showToast("请填写实际核验方法和依据", "warning");
      if (reasonInput) reasonInput.focus();
      return;
    }

    const completedGroup = document.getElementById("manual-verify-completed-group");
    const isCompleted = completedGroup && completedGroup.style.display !== "none";

    const payload = {
      reason: reason,
      outcome: isCompleted ? "completed" : "not_executed"
    };

    if (isCompleted) {
      const ref = refInput ? refInput.value.trim() : "";
      payload.result_ref = ref;
      if (!ref) {
        const observed = observedInput ? observedInput.value.trim() : "";
        if (!observed) {
          this.showToast("未填写阶段引用标识时，必须填写实际观察到的外部执行结果", "warning");
          if (observedInput) observedInput.focus();
          return;
        }
        payload.proof = {
          source: "administrator inspection",
          observed_result: observed
        };
      }
    }

    this._resolveManualVerification(payload);
  },

  // 全局键盘快捷键总线
  handleGlobalKeyDown(e) {
    // 1. Esc: 优先关闭最上层模态弹窗 / 退出全屏 / 关闭下拉菜单 / 解除提示框锁定
    if (e.key === "Escape") {
      if (this.activeChartState && this.activeChartState.isTooltipPinned) {
        this.unpinChartTooltip();
        return;
      }
      const seriesDropdown = document.getElementById("chart-series-dropdown");
      if (seriesDropdown && seriesDropdown.classList.contains("open")) {
        this.closeSeriesDropdown();
        return;
      }
      const activeDropdown = document.getElementById("tab-list-dropdown");
      if (activeDropdown && activeDropdown.style.display !== "none") {
        activeDropdown.style.display = "none";
        return;
      }
      const viewSettingsMenu = document.getElementById("viewer-view-settings-menu");
      if (viewSettingsMenu && viewSettingsMenu.style.display !== "none") {
        viewSettingsMenu.style.display = "none";
        return;
      }
      const cmdPalette = document.getElementById("modal-command-palette");
      if (cmdPalette && cmdPalette.classList.contains("active")) {
        this.closeCommandPalette();
        return;
      }
      const activeModals = Array.from(document.querySelectorAll(".modal-overlay.active")).sort((a, b) => {
        const za = parseInt(window.getComputedStyle(a).zIndex, 10) || 1000;
        const zb = parseInt(window.getComputedStyle(b).zIndex, 10) || 1000;
        return za - zb;
      });
      if (activeModals.length > 0) {
        const topModal = activeModals[activeModals.length - 1];
        if (topModal.id === "modal-file-browser") {
          const activeEl = document.activeElement;
          if (activeEl && (activeEl.id === "viewer-search-kw" || activeEl.id === "viewer-filter-kw")) {
            if (activeEl.value) {
              activeEl.value = "";
              if (activeEl.id === "viewer-search-kw" && this.onViewerSearchInput) this.onViewerSearchInput();
              if (activeEl.id === "viewer-filter-kw" && this.onViewerFilterInput) this.onViewerFilterInput();
            } else {
              activeEl.blur();
            }
            return;
          }
          if (this.viewerIsFilterMode && this.resetViewerFilterMode) {
            this.resetViewerFilterMode();
            return;
          }
        }
        // 模态框防误触：按 Escape 键不退出弹窗，触发轻微弹性缩放提示用户需点击关闭按钮退出
        const content = topModal.querySelector(".modal-content");
        if (content) {
          content.classList.remove("modal-shake");
          void content.offsetWidth;
          content.classList.add("modal-shake");
          setTimeout(() => content.classList.remove("modal-shake"), 350);
        }
        return;
      }
      const fileBrowserModal = document.getElementById("modal-file-browser");
      if (fileBrowserModal && fileBrowserModal.classList.contains("maximized")) {
        this.toggleFileBrowserMaximize();
        return;
      }
    }

    // 2. Ctrl/Cmd + F: 日志查看器激活时拦截并聚焦内部精准搜索框
    if ((e.ctrlKey || e.metaKey) && (e.key === "f" || e.key === "F")) {
      const fileBrowserModal = document.getElementById("modal-file-browser");
      if (fileBrowserModal && fileBrowserModal.classList.contains("active")) {
        e.preventDefault();
        const kwInput = document.getElementById("viewer-search-kw");
        if (kwInput) {
          kwInput.focus();
          kwInput.select();
        }
        return;
      }
    }

    // 2.1 Ctrl/Cmd + G: 日志查看器激活时聚焦行号跳转输入框
    if ((e.ctrlKey || e.metaKey) && (e.key === "g" || e.key === "G")) {
      const fileBrowserModal = document.getElementById("modal-file-browser");
      if (fileBrowserModal && fileBrowserModal.classList.contains("active")) {
        e.preventDefault();
        const lineInput = document.getElementById("viewer-jump-lineno");
        if (lineInput) {
          lineInput.focus();
          lineInput.select();
        }
        return;
      }
    }

    // 2.2 Ctrl/Cmd + Home / End: 非文本输入态下直达文件顶部 / 文件尾部
    const navTargetTag = (e.target && e.target.tagName) ? e.target.tagName.toLowerCase() : "";
    const isNavInputActive = navTargetTag === "input" || navTargetTag === "textarea" || navTargetTag === "select";
    if ((e.ctrlKey || e.metaKey) && (e.key === "Home" || e.key === "End") && !isNavInputActive) {
      const fileBrowserModal = document.getElementById("modal-file-browser");
      if (fileBrowserModal && fileBrowserModal.classList.contains("active") && !this.isArchiveSearchTabActive && !(this.csvState && this.csvState.active)) {
        e.preventDefault();
        if (e.key === "Home" && typeof this.scrollViewerToTop === "function") {
          this.scrollViewerToTop();
        } else if (e.key === "End" && typeof this.scrollViewerToBottom === "function") {
          this.scrollViewerToBottom();
        }
        return;
      }
    }

    // 3. Ctrl/Cmd + K: 日志查看器内切换全包检索；其余页面呼出全局快捷命令面板
    const targetTag = (e.target && e.target.tagName) ? e.target.tagName.toLowerCase() : "";
    const isInputActive = targetTag === "input" || targetTag === "textarea" || targetTag === "select";
    const isCmdPaletteInput = Boolean(e.target && e.target.id === "cmd-palette-input");
    const isCtrlK = (e.ctrlKey || e.metaKey) && (e.key === "k" || e.key === "K");
    if (isCtrlK && (!isInputActive || isCmdPaletteInput)) {
      e.preventDefault();
      const fileBrowserModal = document.getElementById("modal-file-browser");
      if (fileBrowserModal && fileBrowserModal.classList.contains("active") && typeof this.switchToArchiveSearchTab === "function") {
        this.switchToArchiveSearchTab();
      } else {
        const cmdPalette = document.getElementById("modal-command-palette");
        if (cmdPalette && cmdPalette.classList.contains("active")) {
          this.closeCommandPalette();
        } else {
          this.openCommandPalette();
        }
      }
      return;
    }

    // 3.1 非输入态下的 '/': 快捷唤醒全包日志检索
    if (!isInputActive && e.key === "/") {
      e.preventDefault();
      const fileBrowserModal = document.getElementById("modal-file-browser");
      if (fileBrowserModal && fileBrowserModal.classList.contains("active") && typeof this.switchToArchiveSearchTab === "function") {
        this.switchToArchiveSearchTab();
      } else if (this.currentViewingArchiveID && typeof this.viewFiles === "function") {
        this.viewFiles(this.currentViewingArchiveID, "__search__");
      } else if (this.archives && this.archives.length > 0) {
        const readyArch = this.archives.find(a => a.status === "ready") || this.archives[0];
        if (readyArch && typeof this.viewFiles === "function") {
          this.viewFiles(readyArch.id, "__search__");
        }
      } else {
        this.switchTab("archives");
      }
    }
  },

  // ================= 全局快捷命令面板 (Ctrl/Cmd + K) =================

  getCommandPaletteItems() {
    const isAdmin = Boolean(this.currentUser && this.currentUser.role === "admin");
    const allItems = [
      // 日志洞察
      { id: "nav-dashboard", group: "日志洞察", icon: "📊", title: "概览仪表盘", keywords: "dashboard home 首页 指标 节点", action: () => this.switchTab("dashboard") },
      { id: "nav-archives", group: "日志洞察", icon: "📦", title: "日志归档与文件", keywords: "archives logs 归档 文件 上传 浏览", action: () => this.switchTab("archives") },
      { id: "act-upload-archive", group: "日志洞察", icon: "⬆️", title: "上传系统日志压缩包", keywords: "upload 上传 压缩包 拖拽", action: () => { this.switchTab("archives"); if (typeof this.toggleArchiveUploadPanel === "function") this.toggleArchiveUploadPanel(true); } },
      { id: "nav-diff", group: "日志洞察", icon: "⚖️", title: "基准差分对比", keywords: "diff baseline 对比 差异 正常 异常", action: () => this.switchTab("diff") },

      // AI 协同
      { id: "nav-squad-tasks", group: "AI 协同", icon: "🚀", title: "AI 任务中心", keywords: "tasks issues squad 任务 看板 收件箱", action: () => this.switchTab("squad-tasks") },
      { id: "act-open-inbox", group: "AI 协同", icon: "📥", title: "打开 AI 任务收件箱", keywords: "inbox 阻塞 确认 待办 提及", action: () => { if (typeof this.openInboxFromTopBar === "function") this.openInboxFromTopBar(); else this.switchTab("squad-tasks"); } },
      { id: "act-squad-team", group: "AI 协同", icon: "👥", title: "专家小队编排", keywords: "squad team 小队 角色", action: () => { this.switchTab("squad-tasks"); if (typeof this.switchSquadTasksSubview === "function") this.switchSquadTasksSubview("squads"); } },
      { id: "act-autopilot", group: "AI 协同", icon: "⏱️", title: "定时巡检 (Autopilot)", keywords: "autopilot cron 巡检 调度", action: () => { this.switchTab("squad-tasks"); if (typeof this.switchSquadTasksSubview === "function") this.switchSquadTasksSubview("autopilots"); } },
      { id: "act-mcp-connect", group: "AI 协同", icon: "🔌", title: "外部 MCP 接入中心", keywords: "mcp claude codex cursor token stdio", action: () => { this.switchTab("squad-tasks"); if (typeof this.switchSquadTasksSubview === "function") this.switchSquadTasksSubview("mcp"); } },
      { id: "act-analytics", group: "AI 协同", icon: "📈", title: "AI 用量与执行效率分析", keywords: "analytics usage token cost 用量 分析 成本", action: () => { this.switchTab("squad-tasks"); if (typeof this.switchSquadTasksSubview === "function") this.switchSquadTasksSubview("analytics"); } },

      // AI 基础资产
      { id: "nav-skills", group: "AI 基础资产", icon: "🧩", title: "共享技能库", keywords: "skill skills 技能 共享 模板", action: () => this.switchTab("skills") },
      { id: "nav-ai-center-runtimes", group: "AI 基础资产", icon: "💻", title: "执行器与环境", keywords: "runtime executor command codex claude opencode 执行器 客户端", action: () => this.switchTab("runtimes") },
      { id: "act-ai-config", group: "AI 基础资产", icon: "🤖", title: "配置 AI 推理模型", keywords: "llm model ollama deepseek openai 模型", action: () => { if (typeof this.openAIConfigModal === "function") this.openAIConfigModal(); } },
      { id: "act-tei-modal", group: "AI 基础资产", icon: "🧬", title: "TEI Embedding 向量模型部署", keywords: "embedding tei huggingface cpu 向量", action: () => { if (typeof this.openEmbeddingTEIModal === "function") this.openEmbeddingTEIModal(); } },
      { id: "act-logkb-modal", group: "AI 基础资产", icon: "📚", title: "LogKB 向量知识库管理", keywords: "logkb knowledge 知识库 检索 召回", action: () => { if (typeof this.openLogKBModal === "function") this.openLogKBModal(); } },
      { id: "nav-ai-center-knowledge", group: "AI 基础资产", icon: "🧠", title: "AI 模型与术语词典配置", keywords: "ai center glossary 词典 知识", action: () => { this.switchTab("ai-center"); if (typeof this.switchAICenterSubTab === "function") this.switchAICenterSubTab("ai-knowledge"); } },
      { id: "nav-ai-center-agents", group: "AI 基础资产", icon: "⚙️", title: "Agent 与协作策略 (A2A)", keywords: "agent a2a 协作 权限 分工", action: () => { this.switchTab("ai-center"); if (typeof this.switchAICenterSubTab === "function") this.switchAICenterSubTab("multi-agent-admin"); } },
      { id: "nav-ai-center-governance", group: "AI 基础资产", icon: "⚡", title: "AI 全局治理、配额与报告规范", keywords: "governance quota timeout budget report 治理 配额 报告 投递", action: () => { this.switchTab("ai-center"); if (typeof this.switchAICenterSubTab === "function") this.switchAICenterSubTab("multi-agent-admin"); if (typeof this.switchMultiAgentAdminTab === "function") this.switchMultiAgentAdminTab("bindings"); } },

      // 规则引擎（按流水线顺序）
      { id: "rule-extract", group: "规则引擎", icon: "📦", title: "定制解压脚本 (阶段①)", keywords: "extract 解压 脚本", action: () => { this.switchTab("rules"); if (typeof this.switchRulesSubTab === "function") this.switchRulesSubTab("extract-scripts"); } },
      { id: "rule-services", group: "规则引擎", icon: "🏷️", title: "系统服务定义 (阶段①)", keywords: "service category 服务 分类", action: () => { this.switchTab("rules"); if (typeof this.switchRulesSubTab === "function") this.switchRulesSubTab("service-categories"); } },
      { id: "rule-version", group: "规则引擎", icon: "🧩", title: "版本识别规则 (阶段①)", keywords: "version 版本 识别", action: () => { this.switchTab("rules"); if (typeof this.switchRulesSubTab === "function") this.switchRulesSubTab("version-rules"); } },
      { id: "rule-preprocess", group: "规则引擎", icon: "⚙️", title: "日志清洗与预处理 (阶段②)", keywords: "preprocess clean 清洗 预处理", action: () => { this.switchTab("rules"); if (typeof this.switchRulesSubTab === "function") this.switchRulesSubTab("preprocess"); } },
      { id: "rule-faults", group: "规则引擎", icon: "🎯", title: "故障匹配特征库 (阶段②)", keywords: "fault rule 故障 特征 规则", action: () => { this.switchTab("rules"); if (typeof this.switchRulesSubTab === "function") this.switchRulesSubTab("fault-rules"); } },
      { id: "rule-noise", group: "规则引擎", icon: "🚫", title: "误报消噪白名单 (阶段②)", keywords: "noise whitelist 消噪 误报 白名单", action: () => { this.switchTab("rules"); if (typeof this.switchRulesSubTab === "function") this.switchRulesSubTab("noise-shield"); } },
      { id: "rule-charts", group: "规则引擎", icon: "📈", title: "时序图表脚本库 (阶段③)", keywords: "chart script 图表 火焰图 时序", action: () => { this.switchTab("rules"); if (typeof this.switchRulesSubTab === "function") this.switchRulesSubTab("chart-scripts"); } },
      { id: "rule-tools", group: "规则引擎", icon: "🛠️", title: "工具程序库 (阶段③)", keywords: "tools 工具 程序", action: () => { this.switchTab("rules"); if (typeof this.switchRulesSubTab === "function") this.switchRulesSubTab("tools"); } },

      // 平台治理
      { id: "nav-alarms", group: "平台治理", icon: "🚨", title: "实时告警中心", keywords: "alarms 告警 异常", adminOnly: true, action: () => this.switchTab("alarms") },
      { id: "nav-nodes", group: "平台治理", icon: "🖥️", title: "集群节点与安装", keywords: "nodes cluster ssh 节点 集群 安装", adminOnly: true, action: () => this.switchTab("nodes") },
      { id: "nav-users", group: "平台治理", icon: "👥", title: "用户与存储空间", keywords: "users quota rbac 用户 权限 配额", adminOnly: true, action: () => this.switchTab("users") },
      { id: "nav-logs", group: "平台治理", icon: "📟", title: "系统日志中心", keywords: "logs system stream error 系统日志 实时流 错误", adminOnly: true, action: () => { this.logsSubTab = "system"; this.switchTab("logs"); } },
      { id: "nav-logs-executors", group: "平台治理", icon: "⚡", title: "执行器实时日志流", keywords: "executor runtime stream 执行器 日志流 agent-cli", adminOnly: true, action: () => { this.logsSubTab = "executors"; this.switchTab("logs"); } },
      { id: "nav-audit", group: "平台治理", icon: "📜", title: "运维审计中心", keywords: "audit 审计 日志 升级历史", adminOnly: true, action: () => this.switchTab("audit") },
      { id: "nav-audit-upgrade", group: "平台治理", icon: "🚀", title: "全集群平滑升级历史记录", keywords: "upgrade history 升级 历史", adminOnly: true, action: () => { this.switchTab("audit"); if (typeof this.switchAuditSubTab === "function") this.switchAuditSubTab("upgrade"); } },
      { id: "nav-audit-im", group: "平台治理", icon: "💬", title: "IM 动作审计日志", keywords: "im audit chat gateway 聊天 审计", adminOnly: true, action: () => { this.switchTab("audit"); if (typeof this.switchAuditSubTab === "function") this.switchAuditSubTab("im"); } },
      { id: "act-upgrade", group: "平台治理", icon: "⬆️", title: "系统在线平滑升级", keywords: "upgrade 升级 版本", adminOnly: true, action: () => { if (typeof this.openUpgradeModal === "function") this.openUpgradeModal(); } },
      { id: "act-about", group: "平台治理", icon: "ℹ️", title: "查看系统版本与构建信息", keywords: "about version 版本 构建", action: () => { if (typeof this.openAboutModal === "function") this.openAboutModal(); } },
      { id: "act-password", group: "平台治理", icon: "🔑", title: "修改个人登录密码", keywords: "password 密码", action: () => { if (typeof this.openChangePasswordModal === "function") this.openChangePasswordModal(); } },
    ];
    return allItems.filter(item => !item.adminOnly || isAdmin);
  },

  openCommandPalette() {
    const modal = document.getElementById("modal-command-palette");
    if (!modal) return;
    this._cmdPaletteIndex = 0;
    modal.classList.add("active");
    const input = document.getElementById("cmd-palette-input");
    if (input) {
      input.value = "";
      if (typeof input.focus === "function") input.focus();
    }
    this.filterCommandPalette();
  },

  closeCommandPalette() {
    const modal = document.getElementById("modal-command-palette");
    if (modal) modal.classList.remove("active");
  },

  filterCommandPalette() {
    const input = document.getElementById("cmd-palette-input");
    const query = (input && input.value ? input.value : "").trim().toLowerCase();
    const items = this.getCommandPaletteItems();
    const filtered = !query
      ? items
      : items.filter(item => `${item.group} ${item.title} ${item.keywords || ""}`.toLowerCase().includes(query));
    this._cmdPaletteFiltered = filtered;
    this._cmdPaletteIndex = 0;
    this.renderCommandPalette();
  },

  renderCommandPalette() {
    const listEl = document.getElementById("cmd-palette-list");
    if (!listEl) return;
    const items = this._cmdPaletteFiltered || [];
    if (items.length === 0) {
      listEl.innerHTML = `<div class="cmd-palette-empty">未找到匹配的页面或命令，试试“AI”、“MCP”、“解压”或“差分”。</div>`;
      return;
    }
    const activeIdx = Math.max(0, Math.min(this._cmdPaletteIndex || 0, items.length - 1));
    this._cmdPaletteIndex = activeIdx;
    let lastGroup = "";
    const parts = [];
    items.forEach((item, idx) => {
      if (item.group !== lastGroup) {
        lastGroup = item.group;
        parts.push(`<div class="cmd-palette-group">${this.escape(item.group)}</div>`);
      }
      const cls = idx === activeIdx ? "cmd-palette-item active" : "cmd-palette-item";
      parts.push(
        `<button type="button" class="${cls}" role="option" aria-selected="${idx === activeIdx ? "true" : "false"}" data-cmd-idx="${idx}" onclick="app.executeCommandPaletteItem(${idx})">` +
        `<span class="cmd-palette-item-icon">${item.icon}</span>` +
        `<span class="cmd-palette-item-title">${this.escape(item.title)}</span>` +
        `<span class="cmd-palette-item-hint">${idx === activeIdx ? "↵" : ""}</span>` +
        `</button>`
      );
    });
    listEl.innerHTML = parts.join("");
    const activeEl = listEl.querySelector ? listEl.querySelector(".cmd-palette-item.active") : null;
    if (activeEl && typeof activeEl.scrollIntoView === "function") {
      activeEl.scrollIntoView({ block: "nearest" });
    }
  },

  onCommandPaletteKeydown(e) {
    const items = this._cmdPaletteFiltered || [];
    if (e.key === "ArrowDown") {
      e.preventDefault();
      if (items.length > 0) {
        this._cmdPaletteIndex = ((this._cmdPaletteIndex || 0) + 1) % items.length;
        this.renderCommandPalette();
      }
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      if (items.length > 0) {
        this._cmdPaletteIndex = ((this._cmdPaletteIndex || 0) - 1 + items.length) % items.length;
        this.renderCommandPalette();
      }
    } else if (e.key === "Enter") {
      e.preventDefault();
      if (items.length > 0) {
        this.executeCommandPaletteItem(this._cmdPaletteIndex || 0);
      }
    } else if (e.key === "Escape") {
      e.preventDefault();
      this.closeCommandPalette();
    }
  },

  executeCommandPaletteItem(idx) {
    const items = this._cmdPaletteFiltered || [];
    const item = items[idx];
    if (!item) return;
    this.closeCommandPalette();
    if (typeof item.action === "function") {
      item.action();
    }
  },

  // 侧边栏折叠/展开
  toggleSidebarCollapse() {
    const sidebar = document.querySelector(".sidebar");
    if (!sidebar) return;
    const isCollapsed = sidebar.classList.toggle("collapsed");
    const btn = document.getElementById("btn-sidebar-collapse");
    if (btn) {
      btn.innerText = isCollapsed ? "▶" : "◀";
      btn.title = isCollapsed ? "展开侧边栏" : "收起侧边栏";
    }
    localStorage.setItem("sidebarCollapsed", isCollapsed ? "true" : "false");
    // 广播窗口重绘事件，确保时序图表与画布平滑重绘自适应
    setTimeout(() => {
      window.dispatchEvent(new Event("resize"));
    }, 260);
  },

  initSidebarState() {
    const saved = localStorage.getItem("sidebarCollapsed");
    // 如果屏幕处于笔记本或高分屏缩放区间 (<= 1366px)，且用户未手动设置过，则默认采用 64px 迷你轨
    const isNarrowLaptop = window.innerWidth <= 1366;
    const isCollapsed = saved !== null ? (saved === "true") : isNarrowLaptop;
    const sidebar = document.querySelector(".sidebar");
    if (sidebar && isCollapsed) {
      sidebar.classList.add("collapsed");
      const btn = document.getElementById("btn-sidebar-collapse");
      if (btn) {
        btn.innerText = "▶";
        btn.title = "展开侧边栏";
      }
    }

    // 监听窗口缩放，自适应通知重排
    let resizeTimer = null;
    window.addEventListener("resize", () => {
      clearTimeout(resizeTimer);
      resizeTimer = setTimeout(() => {
        if (localStorage.getItem("sidebarCollapsed") === null) {
          const currentSidebar = document.querySelector(".sidebar");
          if (currentSidebar) {
            const shouldCollapse = window.innerWidth <= 1366;
            currentSidebar.classList.toggle("collapsed", shouldCollapse);
            const btn = document.getElementById("btn-sidebar-collapse");
            if (btn) {
              btn.innerText = shouldCollapse ? "▶" : "◀";
              btn.title = shouldCollapse ? "展开侧边栏" : "收起侧边栏";
            }
          }
        }
      }, 200);
    });
  },

  // 日志查看器偏好设置与工效增强
  applyViewerPreferences() {
    const content = document.getElementById("viewer-content");
    const wrapBtn = document.getElementById("btn-viewer-wrap");
    const sizeLabel = document.getElementById("viewer-font-size-label");
    if (content) {
      if (!this.viewerWrapMode) {
        content.classList.add("v-nowrap");
        if (wrapBtn) wrapBtn.innerText = "⇥ 单行";
      } else {
        content.classList.remove("v-nowrap");
        if (wrapBtn) wrapBtn.innerText = "↵ 换行";
      }
      content.style.fontSize = `${this.viewerFontSize}px`;
      if (sizeLabel) sizeLabel.innerText = `${this.viewerFontSize}px`;
    }
  },

  toggleViewerWrap() {
    this.viewerWrapMode = !this.viewerWrapMode;
    localStorage.setItem("viewerWrapMode", this.viewerWrapMode ? "wrap" : "nowrap");
    this.applyViewerPreferences();
  },

  adjustViewerFontSize(delta) {
    let size = this.viewerFontSize + delta;
    if (size < 11) size = 11;
    if (size > 18) size = 18;
    this.viewerFontSize = size;
    localStorage.setItem("viewerFontSize", size.toString());
    this.applyViewerPreferences();
  },

  setViewerLevelFilter(lvl) {
    if (!this.currentViewingFile) return;
    this.viewerLevelFilter = lvl;
    document.querySelectorAll(".v-level-pill").forEach(p => {
      p.classList.toggle("active", 
        (lvl === "ALL" && p.id === "pill-level-all") ||
        (lvl === "ERROR" && p.id === "pill-level-error") ||
        (lvl === "WARN" && p.id === "pill-level-warn") ||
        (lvl === "INFO" && p.id === "pill-level-info")
      );
    });

    const filterCheckbox = document.getElementById("viewer-search-filter-mode");
    const filterWrap = document.getElementById("viewer-filter-input-wrap");
    const filterInput = document.getElementById("viewer-filter-kw");
    const filterKw = (filterInput ? filterInput.value : "").trim();
    const searchInput = document.getElementById("viewer-search-kw");

    if (lvl === "ALL" && !filterKw) {
      if (this.viewerFilterAbortCtrl) {
        this.viewerFilterAbortCtrl.abort();
      }
      this.viewerIsFilterMode = false;
      if (filterCheckbox) filterCheckbox.checked = false;
      if (filterWrap) filterWrap.style.display = "none";
      const filterBadge = document.getElementById("viewer-filter-badge");
      if (filterBadge) filterBadge.style.display = "none";
      if (searchInput) searchInput.placeholder = "全文件搜索 (支持 && 级联、 | 或匹配, Enter 下一个)...";
      this.viewerFilterSearchMatches = [];
      this.viewerFilterSearchMatchIdx = -1;
      if (this.updateViewerFilterBanner) this.updateViewerFilterBanner();
      let jumpLine = 1;
      const hits = this.viewerFileAllHits || this.viewerFileSearchHits;
      if (hits && this.viewerFileSearchIndex >= 0 && this.viewerFileSearchIndex < hits.length) {
        jumpLine = hits[this.viewerFileSearchIndex].line_number;
      }
      const searchKw = searchInput ? searchInput.value.trim() : "";
      if (!searchKw) {
        this.viewerFileSearchHits = [];
        this.viewerFileAllHits = [];
        this.viewerFileSearchIndex = -1;
        this.viewerSearchTotalHits = 0;
        const counter = document.getElementById("viewer-search-counter");
        if (counter) counter.innerText = "0 / 0";
      }
      this.loadFileContent(this.currentViewingFile.archiveID, this.currentViewingFile.relPath, this.currentViewingFile.size, jumpLine, searchKw);
      return;
    }

    // 激活过滤模式
    this.viewerIsFilterMode = true;
    if (filterCheckbox) filterCheckbox.checked = true;
    if (filterWrap) filterWrap.style.display = "inline-flex";
    if (searchInput) searchInput.placeholder = "在过滤行中搜索关键字 (Enter 下一个)...";
    if (this.updateViewerFilterBanner) this.updateViewerFilterBanner();
    if (this.executeViewerFileFilter) {
      this.executeViewerFileFilter();
    }
  },

  onLineNumberClick(event, lineNo) {
    if (event && event.stopPropagation) event.stopPropagation();
    const getLineText = (ln) => {
      if (this.viewerStream && Array.isArray(this.viewerStream.loadedLines) && ln >= this.viewerStream.baseStartLine) {
        const idx = ln - this.viewerStream.baseStartLine;
        if (idx >= 0 && idx < this.viewerStream.loadedLines.length) {
          return this.viewerStream.loadedLines[idx];
        }
      }
      const el = document.getElementById(`v-line-${ln}`) || document.getElementById(`v-filter-line-${ln}`);
      const textEl = el ? el.querySelector(".v-line-text") : null;
      return textEl ? textEl.innerText : "";
    };

    document.querySelectorAll(".v-line.v-line-selected").forEach(el => el.classList.remove("v-line-selected"));

    if (event && event.shiftKey && this.viewerSelectionAnchorLine > 0) {
      const start = Math.min(this.viewerSelectionAnchorLine, lineNo);
      const end = Math.max(this.viewerSelectionAnchorLine, lineNo);
      const lines = [];
      for (let ln = start; ln <= end; ln++) {
        const el = document.getElementById(`v-line-${ln}`) || document.getElementById(`v-filter-line-${ln}`);
        if (el) el.classList.add("v-line-selected");
        const txt = getLineText(ln);
        if (txt !== "") lines.push(txt);
      }
      const joined = lines.join("\n");
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(joined).then(() => {
          this.toastSuccess(`✔ 已连选并复制第 ${start} ~ ${end} 行 (共 ${end - start + 1} 行)`);
        }).catch(() => {
          this.toastInfo(`已连选第 ${start} ~ ${end} 行`);
        });
      } else {
        this.toastInfo(`已连选第 ${start} ~ ${end} 行`);
      }
      return;
    }

    this.viewerSelectionAnchorLine = lineNo;
    const lineEl = document.getElementById(`v-line-${lineNo}`) || document.getElementById(`v-filter-line-${lineNo}`);
    if (lineEl) lineEl.classList.add("v-line-selected");
    const content = getLineText(lineNo);
    if (!lineEl && !content) return;
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(content).then(() => {
        this.toastSuccess(`✔ 已复制第 ${lineNo} 行日志到剪贴板`);
      }).catch(() => {
        this.toastInfo(`第 ${lineNo} 行: ${content.substring(0, 30)}...`);
      });
    } else {
      this.toastInfo(`第 ${lineNo} 行: ${content.substring(0, 30)}...`);
    }
  },

  // 检索历史管理
  saveRecentSearch(kw) {
    kw = (kw || "").trim();
    if (!kw || kw.length < 2) return;
    let list = this.recentSearches.filter(s => s.toLowerCase() !== kw.toLowerCase());
    list.unshift(kw);
    if (list.length > 6) list = list.slice(0, 6);
    this.recentSearches = list;
    localStorage.setItem("recentSearches", JSON.stringify(list));
    this.renderRecentSearches();
  },

  renderRecentSearches() {
    const box = document.getElementById("search-recent-chips");
    if (!box) return;
    if (this.recentSearches.length === 0) {
      box.style.display = "none";
      box.innerHTML = "";
      return;
    }
    box.style.display = "flex";
    box.innerHTML = `
      <span class="search-recent-title">⏱️ 历史检索:</span>
      ${this.recentSearches.map(kw => `
        <span class="search-chip" data-kw="${this.escape(kw)}" onclick="app.fillAndSearch(this.dataset.kw)">${this.escape(kw)}</span>
      `).join("")}
      <span class="search-chip-clear" onclick="app.clearRecentSearches()" title="清空搜索历史">清空</span>
    `;
  },

  fillAndSearch(kw) {
    const input = document.getElementById("search-keyword");
    if (input) {
      input.value = kw;
      this.doSearch(1);
    }
  },

  clearRecentSearches() {
    this.recentSearches = [];
    localStorage.removeItem("recentSearches");
    this.renderRecentSearches();
  },

  // 日志归档列表表头点击排序
  sortArchives(col) {
    if (this.archiveSortCol === col) {
      this.archiveSortDir = this.archiveSortDir === "asc" ? "desc" : "asc";
    } else {
      this.archiveSortCol = col;
      this.archiveSortDir = "desc";
    }
    this.updateArchiveSortIndicators();
    this.renderArchives();
  },

  updateArchiveSortIndicators() {
    ["filename", "category", "size", "file_count", "total_lines", "status", "created_at"].forEach(c => {
      const el = document.getElementById(`sort-icon-${c}`);
      const th = el?.closest("th");
      if (el) {
        if (this.archiveSortCol === c) {
          el.innerText = this.archiveSortDir === "asc" ? "▲" : "▼";
          th?.classList.add(this.archiveSortDir === "asc" ? "sorted-asc" : "sorted-desc");
        } else {
          el.innerText = "↕";
          th?.classList.remove("sorted-asc", "sorted-desc");
        }
      }
    });
  },

  async checkShareLinkOnStartup() {
    const urlParams = new URLSearchParams(window.location.search);
    const shareParam = urlParams.get("share") || urlParams.get("share_token");
    const archiveParam = urlParams.get("archive_id") || urlParams.get("archive");
    const fileParam = urlParams.get("file");
    const jobParam = urlParams.get("job_id") || urlParams.get("job");

    if (shareParam) {
      this.shareToken = shareParam;
      try {
        const res = await fetch(`/api/shares/${encodeURIComponent(shareParam)}`);
        if (res.ok) {
          const shareData = await res.json();
          this.shareInfo = shareData;

          // 显示分享模式横幅
          const banner = document.getElementById("share-view-banner");
          if (banner) {
            banner.style.display = "flex";
            const nameEl = document.getElementById("share-banner-archive-name");
            if (nameEl) {
              const shareRemark = String(shareData.archive?.remark || "").trim();
              const shareFilename = shareData.archive?.filename || shareData.archive_id || (jobParam || shareData.job_id || "分享链接");
              nameEl.innerText = shareRemark || shareFilename;
              nameEl.title = shareRemark ? `备注: ${shareRemark} | 包名: ${shareFilename}` : shareFilename;
            }
            const fileEl = document.getElementById("share-banner-file-info");
            if (fileEl) {
              const targetJob = jobParam || shareData.job_id;
              const targetFile = fileParam || shareData.file_path;
              if (targetJob) {
                fileEl.innerHTML = ` (诊断任务: <code style="color: var(--warning);">${this.escape(targetJob)}</code>)`;
              } else {
                fileEl.innerHTML = targetFile ? ` (文件: <code style="color: var(--warning);">${this.escape(targetFile)}</code>)` : "";
              }
            }
          }

          // 若已保存登录态，同时尝试静默拉取当前用户信息（若会话已过期则静默清理，不弹出登录框）
          if (this.token) {
            await this.fetchMe();
          }

          const targetJob = jobParam || shareData.job_id;
          if (targetJob) {
            const targetArchive = shareData.archive_id || archiveParam || "";
            if (!targetArchive) {
              this.squadWorkbench = true;
              this.currentDiagnosisArchiveID = "";
              this.currentArchiveId = "";
              const modal = document.getElementById("modal-diagnosis");
              if (modal) {
                modal.classList.add("maximized");
                const icon = document.getElementById("icon-diag-maximize");
                if (icon) icon.textContent = "🗗";
              }
              const rulesTabBtn = document.getElementById("diag-tab-btn-rules");
              if (rulesTabBtn) rulesTabBtn.hidden = true;
              this.openModal("modal-diagnosis");
            } else if (typeof this.viewDiagnosis === "function") {
              await this.viewDiagnosis(targetArchive, false);
            }
            if (typeof this.openJobInWorkbench === "function") {
              await this.openJobInWorkbench(targetJob);
            }
            return;
          }

          // 直接打开文件解包浏览并定位目标文件，无需阻断登录
          const targetFile = fileParam || shareData.file_path || "";
          await this.viewFiles(shareData.archive_id, targetFile);
          return;
        } else {
          console.warn("分享链接不存在或已失效");
          const banner = document.getElementById("share-view-banner");
          if (banner) {
            banner.style.display = "flex";
            const nameEl = document.getElementById("share-banner-archive-name");
            if (nameEl) nameEl.innerText = "分享链接不存在或已失效";
            const fileEl = document.getElementById("share-banner-file-info");
            if (fileEl) fileEl.textContent = "（请确认链接是否完整，或联系发送者重新生成分享链接）";
          }
        }
      } catch (e) {
        console.error("解析分享链接异常:", e);
        const banner = document.getElementById("share-view-banner");
        if (banner) {
          banner.style.display = "flex";
          const nameEl = document.getElementById("share-banner-archive-name");
          if (nameEl) nameEl.innerText = "分享链接加载失败";
          const fileEl = document.getElementById("share-banner-file-info");
          if (fileEl) fileEl.textContent = `（${e?.message || "网络异常"}）`;
        }
      }
    }

    const legacyHash = String(window.location.hash || "");
    const legacyArchiveMatch = legacyHash.match(/^#archives\/([^/?#]+)/);
    const legacyDiagnosisMatch = legacyHash.match(/^#diagnosis\/([^/?#]+)/);
    const effectiveArchiveParam = archiveParam || (legacyArchiveMatch ? decodeURIComponent(legacyArchiveMatch[1]) : "");
    const effectiveJobParam = jobParam || (legacyDiagnosisMatch ? decodeURIComponent(legacyDiagnosisMatch[1]) : "");

    if (this.token) {
      this.fetchMe();
      if (effectiveJobParam) {
        if (typeof this.viewDiagnosis === "function") {
          await this.viewDiagnosis(effectiveArchiveParam, false);
        }
        if (typeof this.openJobInWorkbench === "function") {
          await this.openJobInWorkbench(effectiveJobParam);
        }
      } else if (effectiveArchiveParam) {
        this.viewFiles(effectiveArchiveParam, fileParam || "");
      }
    } else {
      if (archiveParam || jobParam) {
        this.pendingShareTarget = { archiveID: archiveParam, file: fileParam, jobID: jobParam };
      }
      this.openModal("modal-login");
    }
  },

  bindEvents() {
    // 导航切换
    document.querySelectorAll(".nav-item").forEach(item => {
      item.addEventListener("click", () => {
        const tab = item.dataset.tab;
        this.switchTab(tab);
      });
    });

    // 登出
    document.getElementById("btn-logout").addEventListener("click", () => this.doLogout());

    // 刷新按钮
    document.getElementById("btn-refresh").addEventListener("click", () => this.refreshData());

    // 快速上传按钮
    document.getElementById("btn-quick-upload").addEventListener("click", () => {
      this.switchTab("archives");
      if (typeof this.toggleArchiveUploadPanel === "function") {
        this.toggleArchiveUploadPanel(true);
      }
      document.getElementById("file-input").click();
    });

    // 拖拽上传（拖入折叠的上传卡片顶条时自动展开）
    const uploadCard = document.getElementById("archive-upload-card");
    if (uploadCard) {
      const autoExpandOnDrag = e => {
        if (e.dataTransfer && (!e.dataTransfer.types || Array.from(e.dataTransfer.types).includes("Files"))) {
          if (typeof this.toggleArchiveUploadPanel === "function") {
            this.toggleArchiveUploadPanel(true, true);
          }
        }
      };
      uploadCard.addEventListener("dragenter", autoExpandOnDrag);
      uploadCard.addEventListener("dragover", autoExpandOnDrag);
    }

    const dropzone = document.getElementById("archive-dropzone");
    const fileInput = document.getElementById("file-input");

    dropzone.addEventListener("click", () => fileInput.click());
    dropzone.addEventListener("dragover", e => {
      e.preventDefault();
      dropzone.classList.add("dragover");
    });
    dropzone.addEventListener("dragleave", () => dropzone.classList.remove("dragover"));
    dropzone.addEventListener("drop", e => {
      e.preventDefault();
      dropzone.classList.remove("dragover");
      if (e.dataTransfer.files && e.dataTransfer.files.length > 0) {
        this.uploadFiles(Array.from(e.dataTransfer.files));
      }
    });
    fileInput.addEventListener("change", e => {
      if (e.target.files && e.target.files.length > 0) {
        this.uploadFiles(Array.from(e.target.files));
      }
    });

    // 归档标签输入实时查重与唯一性校验
    this.bindTagValidation();

    // 初始化多文件浏览标签栏交互（滚轮水平滑动、溢出翻页、下拉列表管理）
    this.initViewerTabsEvents();

    // 全局快捷键总线监听 (Esc, Ctrl+F, Ctrl+K 等)
    document.addEventListener("keydown", e => this.handleGlobalKeyDown(e));

    // 全局点击监听：点击可搜索下拉框外部时自动关闭
    document.addEventListener("click", e => {
      const container = document.getElementById("chart-series-searchable-select");
      if (container && !container.contains(e.target)) {
        this.closeSeriesDropdown();
      }
    });

    // 模态框遮罩层防误触保护：错误点击外部其他空白位置不退出编辑窗口，必须点击右上角关闭或底部取消/关闭按钮才能退出
    document.querySelectorAll(".modal-overlay").forEach(overlay => {
      overlay.addEventListener("click", e => {
        if (e.target === overlay) {
          // 阻断关闭并触发轻微弹性缩放动画反馈，提示用户必须通过关闭按钮退出
          const content = overlay.querySelector(".modal-content");
          if (content) {
            content.classList.remove("modal-shake");
            void content.offsetWidth;
            content.classList.add("modal-shake");
            setTimeout(() => {
              content.classList.remove("modal-shake");
            }, 350);
          }
        }
      });
    });

    // 定时轮询（每 10 秒刷新节点与任务）
    setInterval(() => {
      if (this.token && !document.hidden) {
        this.silentRefresh();
      }
    }, 10000);
  },

  // ================= 认证与用户 =================

  async doLogin() {
    const u = document.getElementById("login-username").value;
    const p = document.getElementById("login-password").value;
    const errBox = document.getElementById("login-error");
    errBox.style.display = "none";

    try {
      const res = await fetch("/api/auth/login", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ username: u, password: p }),
      });
      if (!res.ok) {
        const txt = await res.text();
        throw new Error(txt || "登录失败");
      }
      const data = await res.json();
      this.token = data.token;
      this.currentUser = data.user;
      localStorage.setItem("token", this.token);
      this.closeModal("modal-login");
      this.closeAllModals();
      this.updateUserUI();
      this.refreshData();
      if (this.pendingShareTarget) {
        const target = this.pendingShareTarget;
        this.pendingShareTarget = null;
        if (target.jobID) {
          if (typeof this.viewDiagnosis === "function") {
            await this.viewDiagnosis(target.archiveID || "", false);
          }
          if (typeof this.openJobInWorkbench === "function") {
            await this.openJobInWorkbench(target.jobID);
          }
        } else if (target.archiveID) {
          this.viewFiles(target.archiveID, target.file || "");
        }
      }
    } catch (err) {
      errBox.innerText = err.message;
      errBox.style.display = "block";
    }
  },

  fillLoginForm(username, password) {
    const uInput = document.getElementById("login-username");
    const pInput = document.getElementById("login-password");
    if (uInput) uInput.value = username;
    if (pInput) pInput.value = password;
    const errBox = document.getElementById("login-error");
    if (errBox) errBox.style.display = "none";
  },

  async fetchMe() {
    try {
      const res = await this.api("/api/auth/me");
      if (res.ok) {
        const user = await res.json();
        // 分享模式下若会话已过期并降级为 guest，静默清理旧 token，保持免登录浏览体验
        if (this.shareToken && user && user.role === "guest") {
          this.token = "";
          this.currentUser = null;
          localStorage.removeItem("token");
          return;
        }
        this.currentUser = user;
        this.updateUserUI();
        this.refreshData();
      } else if (this.shareToken) {
        this.token = "";
        this.currentUser = null;
        localStorage.removeItem("token");
      } else {
        this.doLogout();
      }
    } catch (e) {
      if (this.shareToken) {
        this.token = "";
        this.currentUser = null;
        localStorage.removeItem("token");
      } else {
        this.doLogout();
      }
    }
  },

  doLogout() {
    this._aiConfigEpoch = (this._aiConfigEpoch || 0) + 1;
    this._aiConfigData = null;
    this._effectiveAIConfigData = null;
    this._editingModelId = null;
    this._currentAIScope = "user";
    if (this.updateAllModelSwitchers) this.updateAllModelSwitchers();
    this._singleFileAIEpoch = (this._singleFileAIEpoch || 0) + 1;
    if (this.singleFileAIAbortCtrl) {
      this.singleFileAIAbortCtrl.abort();
      this.singleFileAIAbortCtrl = null;
    }
    this.singleFileAIActiveRunID = null;
    this.api("/api/auth/logout", "POST");
    this.token = "";
    this.currentUser = null;
    localStorage.removeItem("token");
    try {
      Object.keys(sessionStorage).forEach(k => {
        if (k.startsWith("single_file_ai_run_")) {
          sessionStorage.removeItem(k);
        }
      });
    } catch (_) {}
    this.openModal("modal-login");
  },

  hasPermission(perm) {
    if (!this.currentUser) return false;
    if (this.currentUser.role === "admin") return true;
    const perms = this.currentUser.permissions || [];
    const views = ["rule:view", "noise:view"];
    return (this.currentUser.role === "user" && !this.currentUser.is_api_token && views.includes(perm)) || perms.includes(perm) || perms.includes("*");
  },

  updateUserUI() {
    if (!this.currentUser) return;
    const isAdmin = this.currentUser.role === "admin";
    const hasRulePerm = this.hasPermission("rule:view");
    const hasAuditPerm = isAdmin;
    document.querySelectorAll(".rules-subtab-btn").forEach(button => {
      button.hidden = !hasRulePerm;
    });
    document.querySelectorAll(".ai-center-subtab-btn").forEach(button => {
      button.hidden = false;
    });

    document.getElementById("user-name").innerText = this.currentUser.username;
    document.getElementById("user-role").innerText = isAdmin ? "系统超级管理员" : "业务分析用户";
    document.getElementById("user-avatar").innerText = this.currentUser.username.substring(0, 1).toUpperCase();

    if (this.currentUser.system_version) {
      const v = this.currentUser.system_version;
      const brandV = document.getElementById("app-brand-version");
      if (brandV) brandV.innerText = v;
      const upgV = document.getElementById("upgrade-current-version");
      if (upgV) upgV.innerText = v;
    }

    // 1. 侧边栏导航控制：根据 data-role 与细分权限控制显隐
    document.querySelectorAll(".nav-item").forEach(item => {
      const tab = item.dataset.tab;
      const requiredRole = item.dataset.role;
      if (tab === "rules") {
        item.style.display = "flex";
      } else if (tab === "audit") {
        item.style.display = hasAuditPerm ? "flex" : "none";
      } else if (tab === "logs") {
        item.style.display = (isAdmin || this.hasPermission("audit:view")) ? "flex" : "none";
      } else if (requiredRole === "admin") {
        item.style.display = isAdmin ? "flex" : "none";
      } else {
        item.style.display = "flex";
      }
    });

    // 2. 顶部运维状态指示器：普通用户视图下隐藏
    const alarmIndicator = document.getElementById("alarm-top-indicator");
    const haIndicator = document.getElementById("ha-top-indicator");
    const inboxIndicator = document.getElementById("inbox-top-indicator");
    if (alarmIndicator) alarmIndicator.style.display = isAdmin ? "flex" : "none";
    if (haIndicator) haIndicator.style.display = isAdmin ? "flex" : "none";
    if (inboxIndicator) inboxIndicator.style.display = (this.currentUser && this.currentUser.role !== "guest") ? "flex" : "none";

    // 3. 规则管理页面内的按钮细分权限控制
    const adminRuleActions = document.getElementById("admin-rule-actions");
    if (adminRuleActions) {
      adminRuleActions.style.display = (isAdmin || hasRulePerm) ? "flex" : "none";
    }
    const btnCreateRule = document.getElementById("btn-rule-create");
    if (btnCreateRule) btnCreateRule.style.display = this.hasPermission("rule:add") ? "inline-block" : "none";
    const btnImportRules = document.getElementById("btn-rule-import");
    if (btnImportRules) btnImportRules.style.display = (this.hasPermission("rule:add") || this.hasPermission("rule:import")) ? "inline-block" : "none";
    const btnExportRules = document.getElementById("btn-rule-export");
    if (btnExportRules) {
      const expDisp = (this.hasPermission("rule:view") || this.hasPermission("rule:export")) ? "inline-block" : "none";
      btnExportRules.style.display = expDisp;
      const exportContainer = document.getElementById("dropdown-rule-export-container");
      if (exportContainer) exportContainer.style.display = expDisp;
    }
    const btnResetRules = document.getElementById("btn-rule-reset");
    if (btnResetRules) btnResetRules.style.display = this.hasPermission("rule:edit") ? "inline-block" : "none";

    // 误报消噪白名单一键批量操作权限控制
    const canEditNoise = isAdmin || this.hasPermission("noise:add");
    const btnNoiseEnableAll = document.getElementById("btn-noise-enable-all");
    if (btnNoiseEnableAll) btnNoiseEnableAll.style.display = canEditNoise ? "inline-block" : "none";
    const btnNoiseDisableAll = document.getElementById("btn-noise-disable-all");
    if (btnNoiseDisableAll) btnNoiseDisableAll.style.display = canEditNoise ? "inline-block" : "none";
    const btnNoiseImport = document.getElementById("btn-noise-import");
    if (btnNoiseImport) btnNoiseImport.style.display = this.hasPermission("noise:add") ? "inline-block" : "none";

    const btnRetention = document.getElementById("btn-retention-settings");
    if (btnRetention) {
      const canRetention = isAdmin || (typeof this.hasPermission === "function" && this.hasPermission("retention:manage"));
      btnRetention.style.display = canRetention ? "inline-block" : "none";
      btnRetention.hidden = !canRetention;
    }
    this.initConfigurationPermissions?.();

    // 4. 路由隔离与默认着陆页：
    const allowedUserTabs = ["dashboard", "archives", "search", "diff", "skills", "runtimes", "ai-center", "squad-tasks"];
    allowedUserTabs.push("rules"); // All users can view their diagnosis tasks; sub-tabs enforce configuration permissions.
    if (hasAuditPerm) allowedUserTabs.push("audit");
    if (!isAdmin && !allowedUserTabs.includes(this.activeTab)) {
      this.switchTab("archives");
    } else if (this.activeTab === "rules" && !hasRulePerm) {
      this.switchRulesSubTab("service-categories");
    } else if (this.activeTab === "ai-center") {
      this.switchAICenterSubTab(this.activeAICenterSubTab || "ai-knowledge");
    } else if (isAdmin && (!this.activeTab || this.activeTab === "")) {
      this.switchTab("dashboard");
    }
  },

  async openAboutModal() {
    try {
      const res = await this.api("/api/system/version");
      if (res.ok) {
        const info = await res.json();
        const displayVer = info.version.startsWith("v") ? info.version : "v" + info.version;
        const badge = document.getElementById("about-modal-version-badge");
        if (badge) badge.innerText = displayVer;
        const baseVerEl = document.getElementById("about-base-version");
        if (baseVerEl) baseVerEl.innerText = info.base_version || info.version;
        const commitEl = document.getElementById("about-git-commit");
        if (commitEl) commitEl.innerText = info.git_commit || "-";
        const buildTimeEl = document.getElementById("about-build-time");
        if (buildTimeEl) buildTimeEl.innerText = info.build_time ? this.formatDateTime(info.build_time) : "本地编译/未注入";
        const goVerEl = document.getElementById("about-go-version");
        if (goVerEl) goVerEl.innerText = info.go_version || "-";
        const platEl = document.getElementById("about-platform");
        if (platEl) platEl.innerText = info.platform || "-";
      }
    } catch (e) {
      console.error("加载系统版本信息失败", e);
    }
    this.openModal("modal-about-system");
  },

  // ================= 导航切换 =================

  setPageBreadcrumb(segments) {
    const el = document.getElementById("page-sub-breadcrumb");
    if (!el) return;
    const clean = Array.isArray(segments) ? segments.map(s => String(s || "").trim()).filter(Boolean) : [];
    if (clean.length === 0) {
      el.textContent = "";
      el.style.display = "none";
      return;
    }
    el.textContent = clean.map(s => `› ${s}`).join(" ");
    el.style.display = "inline-flex";
  },

  switchTab(tabName) {
    // 权限守卫：非管理员试图访问管理/配置视图时，强制拦截并保留在日志分析视图
    const isAdmin = this.currentUser ? this.currentUser.role === "admin" : false;
    const hasRulePerm = this.hasPermission("rule:view");
    const hasAuditPerm = isAdmin;
    const hasLogsPerm = isAdmin || this.hasPermission("audit:view");
    const allowedUserTabs = ["dashboard", "archives", "diff", "squad-tasks", "skills", "runtimes", "ai-center"];
    allowedUserTabs.push("rules"); // Task access does not grant access to rule or Agent configuration.
    if (hasAuditPerm) allowedUserTabs.push("audit");
    if (hasLogsPerm) allowedUserTabs.push("logs");
    if (!isAdmin && !allowedUserTabs.includes(tabName)) {
      console.warn(`[Permission Denied] 用户无权访问视图: ${tabName}，自动重定向至日志归档分析视图`);
      tabName = "archives";
    }

    if (tabName !== "rules" && tabName !== "ai-center") this.closeMultiAgentCenter?.();
    if (tabName !== "logs" && typeof this.closeSystemLogsTab === "function") this.closeSystemLogsTab();
    clearTimeout(this.squadTaskTimer);
    clearTimeout(this.globalSquadTimer);
    this.globalSquadLoadSequence = (this.globalSquadLoadSequence || 0) + 1;
    this.activeTab = tabName;
    if (typeof this.setPageBreadcrumb === "function") this.setPageBreadcrumb([]);
    document.querySelectorAll(".nav-item").forEach(item => {
      item.classList.toggle("active", item.dataset.tab === tabName);
    });

    const titles = {
      dashboard: ["概览仪表盘", "实时监控分布式系统与各计算节点状态及日志分析全局指标"],
      nodes: ["集群节点与安装", "管理分布式计算节点与一键 SSH 远程部署业务组件"],
      users: ["用户与存储空间", "多租户权限控制与用户独立存储空间沙箱配额管理"],
      archives: ["日志归档与文件", "常用格式压缩包上传、解包文件树目录与日志在线查看"],
      rules: ["规则与引擎中心", "统一配置分布式系统故障特征库、消噪白名单、预处理流水线及各类辅助分析脚本与工具库"],
      skills: ["共享技能库", "集中管理可复用的诊断与分析技能，由绑定远程执行器的专家创建、审核并共享给兼容智能体"],
      runtimes: ["执行器与环境", "统一管理宿主机 agent-cli 客户端、注册执行器（Codex/Claude/OpenCode/Command/API）、升级分发与分组标签"],
      "ai-center": ["AI 配置中心", "集中管理大语言模型推理配置、领域专有知识术语库、Agent 专家与组件分工策略"],
      "squad-tasks": ["AI 任务中心", "一站式 AI 任务中心：独立专家直达执行、多专家小队协同与结果交付"],
      noise: ["误报过滤日志库", "维护良性/偶发错误日志抑制规则，防止误打印干扰智能诊断与异常检测"],
      diff: ["基准差分对比", "双日志包横向对比，全方位定位文件增减、告警激增及全新异常日志模式 (Zero-Shot Patterns)"],
      alarms: ["实时告警中心", "业务计算节点异常自检、硬件磁盘故障、节点失联与系统告警全生命周期监控"],
      logs: ["系统日志中心", "全平台运行日志、接口异常与执行器实时流式输出排障工作台（操作与 IM 审计请前往运维审计中心）"],
      audit: ["运维审计中心", "全面追踪系统用户变更类操作行为与全集群平滑升级历史全生命周期记录"],
    };

    if (titles[tabName]) {
      document.getElementById("page-title").innerText = titles[tabName][0];
      document.getElementById("page-desc").innerText = titles[tabName][1];
    }

    document.querySelectorAll(".tab-pane").forEach(pane => {
      pane.style.display = pane.id === `pane-${tabName}` ? "block" : "none";
    });

    // 切换到对应 tab 触发加载
    if (tabName === "dashboard") {
      this.loadNodes(); this.loadArchives(); this.fetchAlarmSummary();
      if (typeof this.loadInboxSummary === "function") this.loadInboxSummary();
    } else if (tabName === "search") {
      this.populateSearchArchiveSelect();
    } else if (tabName === "diff") {
      this.populateDiffArchiveSelects();
    } else if (tabName === "alarms") {
      this.fetchAlarms();
    } else if (tabName === "rules") {
      if (hasRulePerm) this.loadRules();
      this.loadNoiseRules();
      this.loadPreprocessRules();
      this.loadChartScripts();
      this.loadExtractScripts();
      if (typeof this.loadVersionRules === "function") this.loadVersionRules();
      this.loadTools();
      return this.switchRulesSubTab(this.activeRulesSubTab || 'service-categories');
    } else if (tabName === "skills") {
      if (typeof this.loadSkillsTab === "function") {
        return this.loadSkillsTab();
      }
      if (typeof this.renderMultiAgentSkills === "function") this.renderMultiAgentSkills();
      if (typeof this.refreshSkillTelemetry === "function") this.refreshSkillTelemetry();
      return;
    } else if (tabName === "runtimes") {
      if (typeof this.refreshMultiAgentRuntimes === "function") {
        return this.refreshMultiAgentRuntimes();
      }
      return;
    } else if (tabName === "squad-tasks") {
      if (typeof this.loadSquadTasksTab === "function") {
        this.loadSquadTasksTab();
      } else {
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
      }
      return;
    } else if (tabName === "ai-center") {
      return this.switchAICenterSubTab(this.activeAICenterSubTab || 'ai-knowledge');
    } else if (tabName === "logs") {
      if (typeof this.openSystemLogsTab === "function") this.openSystemLogsTab();
      return;
    } else if (tabName === "audit") {
      this.loadAuditModules();
      this.switchAuditSubTab(this.activeAuditSubTab || 'audit');
    }
  },

  // ================= 数据刷新 =================

  async refreshData() {
    const btn = document.getElementById("btn-refresh");
    const origText = btn ? btn.textContent : "";
    if (btn) {
      btn.disabled = true;
      btn.textContent = "⏳ 刷新中...";
    }
    try {
      const isAdmin = this.currentUser && this.currentUser.role === "admin";
      if (isAdmin) {
        await Promise.all([
          this.loadNodes(),
          this.loadArchives(),
          this.loadRules(),
          this.loadPreprocessRules(),
          this.loadChartScripts(),
          this.loadExtractScripts(),
          typeof this.loadVersionRules === "function" ? this.loadVersionRules() : Promise.resolve(),
          this.loadTools(),
          this.loadNoiseRules(),
          this.fetchHAStatus(),
          this.fetchAlarmSummary(),
          typeof this.loadInboxSummary === "function" ? this.loadInboxSummary() : Promise.resolve(),
          this.loadUsers(),
        ]);
        this.updateDashboardStats();
      } else {
        // 普通业务用户视图：仅加载归档包列表和规则特征库供分析
        await Promise.all([
          this.loadNodes(),
          this.loadArchives(),
          this.loadRules(),
        ]);
      }

      // 联动刷新当前激活的一级/二级视图，确保顶栏「刷新数据」与用户当前所在页面一致
      const tab = this.activeTab;
      if (tab === "alarms" && typeof this.fetchAlarms === "function") {
        await this.fetchAlarms();
      } else if (tab === "squad-tasks" && typeof this.refreshCurrentSquadSubview === "function") {
        await this.refreshCurrentSquadSubview();
      } else if (tab === "skills" && typeof this.loadSkillsTab === "function") {
        await this.loadSkillsTab();
      } else if (tab === "runtimes" && typeof this.refreshMultiAgentRuntimes === "function") {
        await this.refreshMultiAgentRuntimes();
      } else if (tab === "ai-center") {
        if (this.activeAICenterSubTab === "multi-agent-admin") {
          if (!this.multiAgentConfigDirty && typeof this.loadMultiAgentAdmin === "function") {
            await this.loadMultiAgentAdmin();
          }
        } else if (typeof this.loadAIKnowledgeInline === "function") {
          await this.loadAIKnowledgeInline();
        }
      } else if (tab === "logs" && typeof this.refreshSystemLogSources === "function") {
        await this.refreshSystemLogSources();
      } else if (tab === "audit" && typeof this.switchAuditSubTab === "function") {
        this.switchAuditSubTab(this.activeAuditSubTab || "audit");
      } else if (tab === "diff" && typeof this.populateDiffArchiveSelects === "function") {
        this.populateDiffArchiveSelects();
      }
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.textContent = origText || "🔄 刷新数据";
      }
    }
  },

  async silentRefresh() {
    const isAdmin = this.currentUser && this.currentUser.role === "admin";
    if (isAdmin) {
      await Promise.all([
        this.loadNodes(true),
        this.loadArchives(true),
        this.fetchHAStatus(),
        this.fetchAlarmSummary(),
        typeof this.loadInboxSummary === "function" ? this.loadInboxSummary() : Promise.resolve(),
      ]);
      if (this.activeTab === "alarms") {
        await this.fetchAlarms();
      }
      this.updateDashboardStats();
    } else {
      await this.loadArchives(true);
    }
  },

  // ================= 辅助工具 =================

  openModal(id) {
    const el = document.getElementById(id);
    if (el) {
      // 动态提升 z-index 堆叠层级：确保新打开的模态框永远层叠在已有激活模态框之上
      let maxZ = 1000;
      document.querySelectorAll(".modal-overlay.active").forEach(m => {
        if (m !== el) {
          const computed = window.getComputedStyle(m);
          if (computed.display === "none") return;
          const z = parseInt(computed.zIndex, 10);
          if (!isNaN(z) && z >= maxZ) {
            maxZ = z + 10;
          }
        }
      });
      el.style.zIndex = maxZ;
      // Let the active class override dialogs initially hidden inline.
      if (el.style.display === "none") el.style.display = "";
      el.classList.add("active");
      document.body.style.overflow = "hidden";
      setTimeout(() => {
        const firstInput = el.querySelector("input:not([type=hidden]):not([disabled]), select:not([disabled]), textarea:not([disabled])");
        if (firstInput) firstInput.focus();
      }, 50);
    }
  },

  closeModal(id) {
    const el = document.getElementById(id);
    if (el) {
      el.classList.remove("active");
      el.style.zIndex = "";
    }
    if (id === "modal-single-file-ai") {
      this._singleFileAIEpoch = (this._singleFileAIEpoch || 0) + 1;
      // 关闭弹窗仅取消前端 SSE 订阅，保留后台任务继续运行，避免误杀推演
      if (this.singleFileAIAbortCtrl) {
        this.singleFileAIAbortCtrl.abort();
        this.singleFileAIAbortCtrl = null;
      }
      if (this.singleFileAIRenderTimer) {
        clearTimeout(this.singleFileAIRenderTimer);
        this.singleFileAIRenderTimer = null;
      }
    }
    if (id === "modal-diagnosis") {
      this.closeMultiAgentCenter();
      if (this.activeTab === "squad-tasks" && typeof this.loadSquadTasks === "function") {
        this._squadTasksFingerprint = null;
        this.loadSquadTasks();
      }
    }
    if (id === "modal-file-browser") {
      const retSingleAiBtn = document.getElementById("btn-return-single-ai");
      if (retSingleAiBtn) retSingleAiBtn.style.display = "none";
      this.fromSingleFileAI = false;
    }
    if (!document.querySelector(".modal-overlay.active")) {
      document.body.style.overflow = "";
    }
  },

  closeAllModals() {
    document.querySelectorAll(".modal-overlay.active").forEach(el => {
      el.classList.remove("active");
      el.style.zIndex = "";
    });
    document.body.style.overflow = "";
  },

  // 切换日志浏览窗口最大化/还原 (占满浏览器)
  toggleFileBrowserMaximize() {
    const modal = document.getElementById("modal-file-browser");
    if (!modal) return;
    const isMax = modal.classList.toggle("maximized");
    const icon = document.getElementById("icon-file-browser-maximize");
    const btn = document.getElementById("btn-file-browser-maximize");
    if (isMax) {
      if (icon) icon.innerHTML = "&#x1F5D7;"; // 🗗 还原图标
      if (btn) btn.title = "还原窗口大小 (支持双击标题栏还原)";
      localStorage.setItem("fileBrowserMaximized", "true");
    } else {
      if (icon) icon.innerHTML = "⛶"; // ⛶ 最大化图标
      if (btn) btn.title = "最大化占满浏览器 (支持双击标题栏最大化)";
      localStorage.setItem("fileBrowserMaximized", "false");
    }
  },

  formatDiskSizeMB(mb) {
    if (mb === undefined || mb === null || isNaN(mb) || mb < 0) return "0 MB";
    if (mb >= 1024 * 1024) {
      return `${(mb / (1024 * 1024)).toFixed(2)} TB`;
    }
    if (mb >= 1024) {
      return `${(mb / 1024).toFixed(2)} GB`;
    }
    return `${Math.round(mb)} MB`;
  },

  formatBytes(bytes) {
    if (!bytes || bytes <= 0) return "0 B";
    const k = 1024;
    const sizes = ["B", "KB", "MB", "GB", "TB", "PB"];
    const i = Math.floor(Math.log(bytes) / Math.log(k));
    if (i >= sizes.length) return (bytes / Math.pow(k, sizes.length - 1)).toFixed(2) + " " + sizes[sizes.length - 1];
    return (bytes / Math.pow(k, i)).toFixed(2) + " " + sizes[i];
  },

  // ================= 🤖 AI 根因推演与知识库交互 =================

  formatMarkdown(md) {
    if (!md) return "";
    // 1. 先抽取保护代码块（含 Mermaid 图表），避免代码块内部符号被 Markdown 规则破坏
    const codeBlocks = [];
    let text = String(md).replace(/```([a-zA-Z0-9_-]*)[ \t]*\r?\n([\s\S]*?)```/g, (match, lang, code) => {
      const id = `__CODE_BLOCK_${codeBlocks.length}__`;
      if (String(lang || "").toLowerCase() === "mermaid" && typeof this.renderMermaidToSVG === "function") {
        const src = String(code || "").trim();
        const svg = this.renderMermaidToSVG(src);
        const encoded = encodeURIComponent(src);
        const card = svg
          ? `<div class="mc-mermaid-card"><div class="mc-mermaid-head"><span>📊 Mermaid 图表</span><div class="mc-mermaid-actions"><button type="button" class="btn btn-secondary btn-xs" onclick="app.openMermaidLightbox('${encoded}')">🔍 全屏查看</button></div></div><div class="mc-mermaid-body">${svg}</div></div>`
          : `<div class="mc-mermaid-card"><div class="mc-mermaid-head"><span>Mermaid 源码</span><button type="button" class="btn btn-secondary btn-xs" onclick="app.openMermaidLightbox('${encoded}')">🔍 查看源码</button></div><pre class="mc-code-block">${this.escape(src)}</pre></div>`;
        codeBlocks.push(card);
        return id;
      }
      codeBlocks.push(`<pre style="background:#080c14; border:1px solid rgba(255,255,255,0.1); border-radius:6px; padding:12px; margin:10px 0; overflow-x:auto;"><code class="language-${lang}">${this.escape(code)}</code></pre>`);
      return id;
    });

    // 1.5 抽取并解析标准 Markdown 表格
    const tables = [];
    text = text.replace(/((?:^[ \t]*\|[^\n]+\|[ \t]*\r?\n)+(?:^[ \t]*\|[^\n]+\|[ \t]*))/gm, (match) => {
      const rawLines = match.trim().split("\n").map(l => l.trim()).filter(l => l.startsWith("|"));
      if (rawLines.length < 2) return match;
      const sepLine = rawLines[1];
      if (!/^\|(?:\s*:?-+:?\s*\|)+$/.test(sepLine)) {
        return match;
      }
      const headers = rawLines[0].slice(1, -1).split("|").map(h => h.trim());
      const bodyRows = rawLines.slice(2);

      let tableHtml = '<div style="overflow-x:auto; max-width:100%; margin:12px 0;"><table style="width:100%; table-layout:auto; border-collapse:collapse; font-size:12px; background:rgba(0,0,0,0.25); border:1px solid rgba(255,255,255,0.1); border-radius:4px; word-break:break-word;">';
      tableHtml += '<thead><tr style="background:rgba(56,189,248,0.12); border-bottom:1px solid rgba(56,189,248,0.3);">';
      headers.forEach(h => {
        tableHtml += `<th style="padding:6px 10px; text-align:left; color:#38bdf8; font-weight:600; white-space:normal; min-width:72px; word-break:break-word;">${this.escape(h)}</th>`;
      });
      tableHtml += '</tr></thead><tbody>';

      bodyRows.forEach((r, idx) => {
        const cells = r.slice(1, -1).split("|").map(c => c.trim());
        const bg = idx % 2 === 1 ? 'background:var(--surface-tint);' : '';
        tableHtml += `<tr style="${bg} border-bottom:1px solid var(--border-color);">`;
        headers.forEach((_, cIdx) => {
          const val = cells[cIdx] !== undefined ? cells[cIdx] : '';
          tableHtml += `<td style="padding:6px 10px; color:var(--text-muted); line-height:1.5;">${this.escape(val)}</td>`;
        });
        tableHtml += '</tr>';
      });

      tableHtml += '</tbody></table></div>';
      const tId = `__TABLE_BLOCK_${tables.length}__`;
      tables.push(tableHtml);
      return tId;
    });

    let html = this.escape(text);

    // 2. 行内代码、粗体与斜体
    html = html.replace(/`([^`\n]+)`/g, '<code style="color:var(--primary); background:var(--primary-glow); padding:2px 5px; border-radius:3px;">$1</code>');
    html = html.replace(/\*\*([^*\n]+)\*\*/g, '<strong>$1</strong>');
    html = html.replace(/\*([^*\n]+)\*/g, '<em>$1</em>');

    // 3. 标题 (#### -> ### -> ## -> #)
    html = html.replace(/^#### (.*$)/gim, '<h5 style="color:var(--primary); font-size:13px; margin: 12px 0 6px 0;">$1</h5>');
    html = html.replace(/^### (.*$)/gim, '<h4 style="color:var(--primary); font-size:14px; margin: 14px 0 8px 0; border-bottom: 1px solid var(--border-color); padding-bottom: 4px;">$1</h4>');
    html = html.replace(/^## (.*$)/gim, '<h3 style="color:var(--text-main); font-size:15px; margin: 16px 0 10px 0;">$1</h3>');
    html = html.replace(/^# (.*$)/gim, '<h2 style="color:var(--text-main); font-size:16px; margin: 18px 0 10px 0; border-bottom: 1px solid var(--border-color); padding-bottom: 6px;">$1</h2>');

    // 3.5 分隔线 (--- 或 ***)
    html = html.replace(/^[ \t]*(?:-{3,}|\*{3,})[ \t]*$/gm, '<hr style="border:none; border-top:1px solid var(--border-color); margin:12px 0;">');

    // 4. 引用块 (> 或 &gt;)
    html = html.replace(/^(&gt;|>)\s*(.*$)/gim, '<blockquote style="border-left: 3px solid var(--primary); padding: 6px 12px; margin: 8px 0; background: var(--primary-glow); color: var(--text-muted); border-radius: 0 4px 4px 0;">$2</blockquote>');

    // 5. 无序列表 (-) 与有序列表 (1.)
    html = html.replace(/^\s*-\s+(.*$)/gim, '<li style="margin-left: 20px; list-style-type: disc; margin-bottom: 4px;">$1</li>');
    html = html.replace(/^\s*(\d+)\.\s+(.*$)/gim, '<li value="$1" style="margin-left: 20px; list-style-type: decimal; margin-bottom: 4px;">$2</li>');

    // 6. 段落与换行
    html = html.replace(/\n\n/g, '<div style="height: 8px;"></div>');
    html = html.replace(/\n/g, '<br>');

    // 7. 还原被保护的代码块与表格
    tables.forEach((tbl, idx) => {
      html = html.replace(`__TABLE_BLOCK_${idx}__`, tbl);
    });
    codeBlocks.forEach((block, idx) => {
      html = html.replace(`__CODE_BLOCK_${idx}__`, block);
    });

    return html;
  },

  getArchiveDisplayMeta(archiveID, job = null) {
    if (!archiveID) {
      return { isGeneric: true, label: "🌐 通用任务", remark: "", primaryTag: "", tags: [], filename: "", id: "", title: "通用任务 (无绑定归档)" };
    }
    const arc = Array.isArray(this.archives) ? this.archives.find(a => a.id === archiveID) : null;
    let tags = [];
    if (arc && Array.isArray(arc.tags) && arc.tags.length > 0) {
      tags = arc.tags;
    } else if (job && Array.isArray(job.archive_tags) && job.archive_tags.length > 0) {
      tags = job.archive_tags;
    } else if (job && job.archive_tag) {
      tags = [job.archive_tag];
    }
    const remark = String((arc && arc.remark) || (job && job.archive_remark) || "").trim();
    const primaryTag = tags.length > 0 ? tags[0] : "";
    const filename = (arc && arc.filename) || (job && (job.archive_name || job.archive_filename)) || "";

    let label = "";
    if (remark) {
      label = `📝 ${remark}`;
    } else if (primaryTag) {
      label = `🏷️ ${primaryTag}`;
    } else if (filename) {
      label = `📦 ${filename}`;
    } else {
      label = `📦 ${archiveID.length > 15 ? archiveID.slice(0, 15) + "..." : archiveID}`;
    }

    const tooltipParts = [];
    if (remark) tooltipParts.push(`备注: ${remark}`);
    if (tags.length > 0) tooltipParts.push(`标签: ${tags.join(", ")}`);
    if (filename) tooltipParts.push(`包名: ${filename}`);
    tooltipParts.push(`ID: ${archiveID}`);

    return {
      isGeneric: false,
      label,
      remark,
      primaryTag,
      tags,
      filename,
      id: archiveID,
      title: tooltipParts.join(" | ")
    };
  },

  async api(url, method = "GET", body = null, options = {}) {
    // 兼容调用方以 options 对象形式传参: api(url, { method, headers, body, ... })
    if (typeof method === "object" && method !== null) {
      const opt = method;
      method = opt.method || "GET";
      body = opt.body !== undefined ? opt.body : null;
      options = { ...opt };
      delete options.method;
      delete options.body;
    }
    const permission = this.configurationWritePermission?.(url, method, body);
    if (permission && !this.hasConfigurationPermission(permission)) throw new Error("无此配置的变更权限，请联系管理员单独授权。");
    const headers = { ...(options.headers || {}) };
    if (this.token) {
      headers["Authorization"] = `Bearer ${this.token}`;
    }
    if (this.shareToken) {
      headers["X-Share-Token"] = this.shareToken;
    }
    if (body && !(body instanceof FormData)) {
      if (typeof body !== "string") {
        headers["Content-Type"] = "application/json";
        body = JSON.stringify(body);
      } else if (!headers["Content-Type"]) {
        headers["Content-Type"] = "application/json";
      }
    }
    return fetch(url, { ...options, method, headers, body });
  },

  formatDateTime(val) {
    if (!val) return "-";
    try {
      const d = new Date(val);
      if (isNaN(d.getTime())) return String(val);
      const pad = n => String(n).padStart(2, "0");
      return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
    } catch {
      return String(val);
    }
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

  escapeHtml(str) {
    if (str === null || str === undefined) return "";
    return String(str).replace(/[&<>"']/g, m => ({
      "&": "&amp;",
      "<": "&lt;",
      ">": "&gt;",
      '"': "&quot;",
      "'": "&#39;",
    }[m]));
  },

  escape(str) {
    if (!str) return "";
    return String(str).replace(/[&<>"']/g, m => ({
      "&": "&amp;",
      "<": "&lt;",
      ">": "&gt;",
      '"': "&quot;",
      "'": "&#39;",
    }[m]));
  },

  escapeRegex(str) {
    return str.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  },

  isInternalIndexFile(path) {
    if (!path) return false;
    const lower = String(path).toLowerCase();
    return lower.endsWith(".lidx") || lower.endsWith(".bidx") ||
           lower.endsWith(".lidx.tmp") || lower.endsWith(".bidx.tmp");
  },

};

window.app = app;
if (typeof app.hijackNativeAlert === "function") {
  app.hijackNativeAlert();
}
