// 分布式系统日志分析系统 前端应用核心逻辑 (原生纯JS，零外部网络依赖)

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
  rulesPageSize: 10,
  rulesSearchQuery: "",
  cachedNoiseRules: [],
  noiseCurrentPage: 1,
  noisePageSize: 10,
  noiseSearchQuery: "",
  preprocessRules: [],
  chartScripts: [],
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
  shareToken: null,
  shareInfo: null,
  pendingShareTarget: null,
  archiveSortCol: "created_at",
  archiveSortDir: "desc",
  viewerWrapMode: localStorage.getItem("viewerWrapMode") === "nowrap" ? false : true,
  viewerFontSize: parseInt(localStorage.getItem("viewerFontSize") || "13", 10),
  viewerLevelFilter: "ALL",
  recentSearches: JSON.parse(localStorage.getItem("recentSearches") || "[]"),

  init() {
    this.hijackNativeAlert();
    this.initSidebarState();
    this.bindEvents();
    this.checkShareLinkOnStartup();
    this.renderRecentSearches();
    this.applyViewerPreferences();
    this.updateArchiveSortIndicators();
  },

  // 劫持原生阻塞 alert()，无缝转换为非阻塞悬浮 Toast 消息
  hijackNativeAlert() {
    if (typeof window !== "undefined") {
      window.alert = (msg) => {
        const text = String(msg || "");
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
      const activeModals = Array.from(document.querySelectorAll(".modal-overlay.active"));
      if (activeModals.length > 0) {
        const topModal = activeModals[activeModals.length - 1];
        topModal.classList.remove("active");
        if (!document.querySelector(".modal-overlay.active")) {
          document.body.style.overflow = "";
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

    // 3. Ctrl/Cmd + K 或非输入态下的 '/': 快捷唤醒全局检索
    const targetTag = (e.target && e.target.tagName) ? e.target.tagName.toLowerCase() : "";
    const isInputActive = targetTag === "input" || targetTag === "textarea" || targetTag === "select";
    if (!isInputActive && (e.key === "/" || ((e.ctrlKey || e.metaKey) && (e.key === "k" || e.key === "K")))) {
      e.preventDefault();
      this.switchTab("search");
      const kw = document.getElementById("search-keyword");
      if (kw) {
        kw.focus();
        kw.select();
      }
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
  },

  initSidebarState() {
    if (localStorage.getItem("sidebarCollapsed") === "true") {
      const sidebar = document.querySelector(".sidebar");
      if (sidebar) sidebar.classList.add("collapsed");
      const btn = document.getElementById("btn-sidebar-collapse");
      if (btn) {
        btn.innerText = "▶";
        btn.title = "展开侧边栏";
      }
    }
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
    const input = document.getElementById("viewer-search-kw");
    const keyword = (input ? input.value : "").trim();
    const isCase = !!document.getElementById("viewer-search-case")?.checked;
    const isRegex = !!document.getElementById("viewer-search-regex")?.checked;
    const isWholeWord = !!document.getElementById("viewer-search-whole-word")?.checked;

    if (lvl === "ALL") {
      this.viewerIsFilterMode = false;
      if (filterCheckbox) filterCheckbox.checked = false;
      let jumpLine = 1;
      if (this.viewerFileSearchHits && this.viewerFileSearchIndex >= 0 && this.viewerFileSearchIndex < this.viewerFileSearchHits.length) {
        jumpLine = this.viewerFileSearchHits[this.viewerFileSearchIndex].line_number;
      }
      this.loadFileContent(this.currentViewingFile.archiveID, this.currentViewingFile.relPath, this.currentViewingFile.size, jumpLine, keyword);
      return;
    }

    // 激活对应级别的全文件检索与过滤视图
    this.viewerIsFilterMode = true;
    if (filterCheckbox) filterCheckbox.checked = true;
    this.executeViewerFileSearch(keyword, isCase, isRegex, isWholeWord, true, lvl);
  },

  onLineNumberClick(event, lineNo) {
    event.stopPropagation();
    const lineEl = document.getElementById(`v-line-${lineNo}`);
    if (!lineEl) return;
    const textEl = lineEl.querySelector(".v-line-text");
    const content = textEl ? textEl.innerText : "";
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
        <span class="search-chip" onclick="app.fillAndSearch('${this.escape(kw)}')">${this.escape(kw)}</span>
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
    ["filename", "size", "file_count", "total_lines", "status", "created_at"].forEach(c => {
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
            if (nameEl) nameEl.innerText = shareData.archive?.filename || shareData.archive_id;
            const fileEl = document.getElementById("share-banner-file-info");
            if (fileEl) {
              const targetFile = fileParam || shareData.file_path;
              fileEl.innerHTML = targetFile ? ` (文件: <code style="color: var(--warning);">${this.escape(targetFile)}</code>)` : "";
            }
          }

          // 若已保存登录态，同时尝试静默拉取当前用户信息
          if (this.token) {
            this.fetchMe();
          }

          // 直接打开文件解包浏览并定位目标文件，无需阻断登录
          const targetFile = fileParam || shareData.file_path || "";
          await this.viewFiles(shareData.archive_id, targetFile);
          return;
        } else {
          console.warn("分享链接不存在或已失效");
        }
      } catch (e) {
        console.error("解析分享链接异常:", e);
      }
    }

    if (this.token) {
      this.fetchMe();
      if (archiveParam) {
        this.viewFiles(archiveParam, fileParam || "");
      }
    } else {
      if (archiveParam) {
        this.pendingShareTarget = { archiveID: archiveParam, file: fileParam };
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
      document.getElementById("file-input").click();
    });

    // 拖拽上传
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
      if (e.dataTransfer.files.length > 0) {
        this.uploadFile(e.dataTransfer.files[0]);
      }
    });
    fileInput.addEventListener("change", e => {
      if (e.target.files.length > 0) {
        this.uploadFile(e.target.files[0]);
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

    // 模态框遮罩层点击安全关闭
    document.querySelectorAll(".modal-overlay").forEach(overlay => {
      overlay.addEventListener("click", e => {
        if (e.target === overlay) {
          overlay.classList.remove("active");
          if (!document.querySelector(".modal-overlay.active")) {
            document.body.style.overflow = "";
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
        this.viewFiles(target.archiveID, target.file || "");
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
        this.currentUser = await res.json();
        this.updateUserUI();
        this.refreshData();
      } else {
        this.doLogout();
      }
    } catch (e) {
      this.doLogout();
    }
  },

  doLogout() {
    this.api("/api/auth/logout", "POST");
    this.token = "";
    this.currentUser = null;
    localStorage.removeItem("token");
    this.openModal("modal-login");
  },

  updateUserUI() {
    if (!this.currentUser) return;
    const isAdmin = this.currentUser.role === "admin";

    document.getElementById("user-name").innerText = this.currentUser.username;
    document.getElementById("user-role").innerText = isAdmin ? "系统超级管理员" : "业务分析用户";
    document.getElementById("user-avatar").innerText = this.currentUser.username.substring(0, 1).toUpperCase();

    // 1. 侧边栏导航双视图维护：根据 data-role 控制显隐
    // 管理员：展示全部功能；普通业务用户：只展示日志上传与分析(archives, search)，不展示运维与配置菜单
    document.querySelectorAll(".nav-item").forEach(item => {
      const requiredRole = item.dataset.role;
      if (requiredRole === "admin") {
        item.style.display = isAdmin ? "flex" : "none";
      } else {
        item.style.display = "flex";
      }
    });

    // 2. 顶部运维状态指示器：普通用户视图下隐藏
    const alarmIndicator = document.getElementById("alarm-top-indicator");
    const haIndicator = document.getElementById("ha-top-indicator");
    if (alarmIndicator) alarmIndicator.style.display = isAdmin ? "flex" : "none";
    if (haIndicator) haIndicator.style.display = isAdmin ? "flex" : "none";

    // 3. 页面内配置与修改入口隔离
    const adminRuleActions = document.getElementById("admin-rule-actions");
    if (adminRuleActions) adminRuleActions.style.display = isAdmin ? "flex" : "none";
    const btnRetention = document.getElementById("btn-retention-settings");
    if (btnRetention) btnRetention.style.display = isAdmin ? "inline-block" : "none";

    // 4. 路由隔离与默认着陆页：
    // 普通业务用户登录时，自动切换到“日志归档与文件”视图；管理员默认停留在概览仪表盘
    const allowedUserTabs = ["archives", "search"];
    if (!isAdmin && !allowedUserTabs.includes(this.activeTab)) {
      this.switchTab("archives");
    } else if (isAdmin && (!this.activeTab || this.activeTab === "")) {
      this.switchTab("dashboard");
    }
  },

  // ================= 导航切换 =================

  switchTab(tabName) {
    // 权限守卫：非管理员试图访问管理/配置视图时，强制拦截并保留在日志分析视图
    const isAdmin = this.currentUser ? this.currentUser.role === "admin" : false;
    const allowedUserTabs = ["archives", "search", "diff"];
    if (!isAdmin && !allowedUserTabs.includes(tabName)) {
      console.warn(`[Permission Denied] 用户无权访问视图: ${tabName}，自动重定向至日志归档分析视图`);
      tabName = "archives";
    }

    this.activeTab = tabName;
    document.querySelectorAll(".nav-item").forEach(item => {
      item.classList.toggle("active", item.dataset.tab === tabName);
    });

    const titles = {
      dashboard: ["概览仪表盘", "实时监控分布式系统与各计算节点状态及日志分析全局指标"],
      nodes: ["集群节点与安装", "管理分布式计算节点与一键 SSH 远程部署业务组件"],
      users: ["用户与存储空间", "多租户权限控制与用户独立存储空间沙箱配额管理"],
      archives: ["日志归档与文件", "常用格式压缩包上传、解包文件树目录与日志在线查看"],
      search: ["日志全局检索", "毫秒级正则与全文检索引擎，时序直方图与 TraceID 链路下钻穿透"],
      rules: ["故障规则与诊断", "配置分布式系统故障特征库，自动诊断与自愈排查指导"],
      noise: ["误报过滤日志库", "维护良性/偶发错误日志抑制规则，防止误打印干扰智能诊断与异常检测"],
      diff: ["基准差分对比", "双日志包横向对比，全方位定位文件增减、告警激增及全新异常日志模式 (Zero-Shot Patterns)"],
      alarms: ["实时告警中心", "业务计算节点异常自检、硬件磁盘故障、节点失联与系统告警全生命周期监控"],
    };

    if (titles[tabName]) {
      document.getElementById("page-title").innerText = titles[tabName][0];
      document.getElementById("page-desc").innerText = titles[tabName][1];
    }

    document.querySelectorAll(".tab-pane").forEach(pane => {
      pane.style.display = pane.id === `pane-${tabName}` ? "block" : "none";
    });

    // 切换到对应 tab 触发加载
    if (tabName === "search") {
      this.populateSearchArchiveSelect();
    } else if (tabName === "diff") {
      this.populateDiffArchiveSelects();
    } else if (tabName === "alarms" && isAdmin) {
      this.fetchAlarms();
    } else if (tabName === "rules") {
      this.loadRules();
      if (isAdmin) {
        this.loadPreprocessRules();
        this.loadChartScripts();
      }
    } else if (tabName === "noise") {
      this.loadNoiseRules();
    }
  },

  // ================= 数据刷新 =================

  async refreshData() {
    const isAdmin = this.currentUser && this.currentUser.role === "admin";
    if (isAdmin) {
      await Promise.all([
        this.loadNodes(),
        this.loadArchives(),
        this.loadRules(),
        this.loadPreprocessRules(),
        this.loadChartScripts(),
        this.loadNoiseRules(),
        this.fetchHAStatus(),
        this.fetchAlarmSummary(),
        this.loadUsers(),
      ]);
      if (this.activeTab === "alarms") {
        await this.fetchAlarms();
      }
      this.updateDashboardStats();
    } else {
      // 普通业务用户视图：仅加载归档包列表和规则特征库供分析
      await Promise.all([
        this.loadNodes(),
        this.loadArchives(),
        this.loadRules(),
      ]);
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
      ]);
      if (this.activeTab === "alarms") {
        await this.fetchAlarms();
      }
      this.updateDashboardStats();
    } else {
      await this.loadArchives(true);
    }
  },

  // ================= 高可用 (HA) 状态管理 =================

  async fetchHAStatus() {
    try {
      const res = await this.api("/api/ha/status");
      if (!res.ok) return;
      const ha = await res.json();
      this.haStatus = ha;
      this.renderHAStatus(ha);
    } catch (e) {
      console.warn("获取 HA 状态失败", e);
    }
  },

  renderHAStatus(ha) {
    const topText = document.getElementById("ha-top-text");
    const roleBadge = document.getElementById("ha-role-badge");
    const switchoverBtn = document.getElementById("btn-ha-switchover");
    const grid = document.getElementById("ha-info-grid");

    let roleLabel = "单节点 (Standalone)";
    let badgeClass = "badge-info";
    let isAct = ha.role === "active";

    if (ha.mode === "standalone") {
      roleLabel = "单节点独立模式";
      badgeClass = "badge-info";
      if (topText) topText.innerHTML = "模式: <strong>单节点独立</strong>";
      if (switchoverBtn) switchoverBtn.style.display = "none";
    } else {
      if (isAct) {
        roleLabel = `主节点 (Active - ${ha.mode === 'primary' ? '首选主' : '接管主'})`;
        badgeClass = "badge-success";
        if (topText) topText.innerHTML = `HA: <strong style="color:#10b981;">主管理节点 (Active)</strong>`;
      } else {
        roleLabel = "备节点 (Standby - 热备待命)";
        badgeClass = "badge-warning";
        if (topText) topText.innerHTML = `HA: <strong style="color:#f59e0b;">备管理节点 (Standby - 实时同步)</strong>`;
      }
      if (switchoverBtn) {
        switchoverBtn.style.display = (ha.peer_online && this.currentUser && this.currentUser.role === 'admin') ? "inline-block" : "none";
      }
    }

    if (roleBadge) {
      roleBadge.innerText = roleLabel;
      roleBadge.className = `badge ${badgeClass}`;
    }

    if (grid) {
      const peerStatus = ha.mode === "standalone" 
        ? '<span style="color:var(--text-muted);">未配置 (单机运行)</span>'
        : ha.peer_online 
        ? `<span style="color:#10b981;">● 在线 (往返延迟: ${ha.peer_latency_ms}ms)</span>`
        : '<span style="color:#ef4444;">● 离线 / 未连接</span>';

      const syncInfo = ha.mode === "standalone"
        ? '<span style="color:var(--text-muted);">-</span>'
        : ha.role === "active"
        ? '<span style="color:#10b981;">主节点数据源 (持续对外输出快照)</span>'
        : ha.sync_status === "synced"
        ? `<span style="color:#10b981;">已同步 (最后: ${ha.last_sync_time ? new Date(ha.last_sync_time).toLocaleTimeString() : '-'})</span>`
        : `<span style="color:#f59e0b;">${ha.sync_status || '待命'}</span>`;

      const vipInfo = ha.vip 
        ? `${this.escape(ha.vip)} ${ha.vip_active ? '<strong style="color:#10b981;">[本机持有]</strong>' : '<span style="color:var(--text-muted);">[未持有]</span>'}`
        : '<span style="color:var(--text-muted);">未启用</span>';

      const gwInfo = ha.gateway_online
        ? `<span style="color:#10b981;">● 正常 (${ha.gateway_ip || '自动探测'})</span>`
        : `<span style="color:#ef4444;">● 异常/不可达 (${ha.gateway_ip || '网络孤岛'})</span>`;

      const quorumInfo = (ha.worker_quorum_total === 0)
        ? '<span style="color:var(--text-muted);">集群无 Worker (网关守护)</span>'
        : ha.quorum_passed
        ? `<span style="color:#10b981;">● 多数派通过 (${ha.worker_quorum_online}/${ha.worker_quorum_total} 在线)</span>`
        : `<span style="color:#ef4444;">● 未达过半数 (${ha.worker_quorum_online}/${ha.worker_quorum_total} 孤立)</span>`;

      const splitBrainAlert = ha.split_brain_blocked
        ? `<div style="grid-column: 1 / -1; background: rgba(239,68,68,0.15); border: 1px solid #ef4444; border-radius: var(--radius-sm); padding: 10px 14px; color: #f87171; font-size: 13px;">
             <strong>⚠️ 防脑裂机制已触发并保护中：</strong>${this.escape(ha.blocked_reason || '心跳虽丢失，但本机未达到法定多数派或网关失联，已严格阻止盲目晋升以防双主！')}
           </div>`
        : '';

      grid.innerHTML = `
        <div style="background: rgba(15,23,42,0.4); padding: 12px; border-radius: var(--radius-sm); border: 1px solid var(--border-color);">
          <div style="font-size: 11px; color: var(--text-muted); margin-bottom: 4px;">部署模式 / 本机角色</div>
          <div style="font-weight: 600; color: var(--text-primary); font-size: 14px;">${(ha.mode || 'standalone').toUpperCase()} / <span class="badge ${badgeClass}">${(ha.role || 'active').toUpperCase()}</span></div>
        </div>
        <div style="background: rgba(15,23,42,0.4); padding: 12px; border-radius: var(--radius-sm); border: 1px solid var(--border-color);">
          <div style="font-size: 11px; color: var(--text-muted); margin-bottom: 4px;">对端对等节点状态</div>
          <div style="font-size: 13px;">${peerStatus}</div>
          <div style="font-size: 11px; color: var(--text-muted); margin-top: 2px;">${this.escape(ha.peer_url || '无')}</div>
        </div>
        <div style="background: rgba(15,23,42,0.4); padding: 12px; border-radius: var(--radius-sm); border: 1px solid var(--border-color);">
          <div style="font-size: 11px; color: var(--text-muted); margin-bottom: 4px;">元数据与配置同步</div>
          <div style="font-size: 13px;">${syncInfo}</div>
          <div style="font-size: 11px; color: var(--text-muted); margin-top: 2px;">同步流量: ${((ha.last_sync_bytes || 0) / 1024).toFixed(1)} KB</div>
        </div>
        <div style="background: rgba(15,23,42,0.4); padding: 12px; border-radius: var(--radius-sm); border: 1px solid var(--border-color);">
          <div style="font-size: 11px; color: var(--text-muted); margin-bottom: 4px;">虚拟高可用 IP (VIP)</div>
          <div style="font-size: 13px;">${vipInfo}</div>
          <div style="font-size: 11px; color: var(--text-muted); margin-top: 2px;">自动故障切换累计: ${ha.failover_count || 0} 次</div>
        </div>
        <div style="background: rgba(15,23,42,0.4); padding: 12px; border-radius: var(--radius-sm); border: 1px solid var(--border-color);">
          <div style="font-size: 11px; color: var(--text-muted); margin-bottom: 4px;">🛡️ 网关连通性自检</div>
          <div style="font-size: 13px;">${gwInfo}</div>
          <div style="font-size: 11px; color: var(--text-muted); margin-top: 2px;">防孤岛误抢主屏障</div>
        </div>
        <div style="background: rgba(15,23,42,0.4); padding: 12px; border-radius: var(--radius-sm); border: 1px solid var(--border-color);">
          <div style="font-size: 11px; color: var(--text-muted); margin-bottom: 4px;">⚖️ Worker 多数派仲裁</div>
          <div style="font-size: 13px;">${quorumInfo}</div>
          <div style="font-size: 11px; color: var(--text-muted); margin-top: 2px;">反向法定人数仲裁</div>
        </div>
        ${splitBrainAlert}
      `;
    }
  },

  async doHASwitchover() {
    if (!confirm("⚠️ 确定要执行管理组件主备平滑倒换吗？\n当前主节点将降级为备用待命节点，对端备节点将晋升为主节点接管全部读写调度。")) {
      return;
    }
    const btn = document.getElementById("btn-ha-switchover");
    btn.disabled = true;
    btn.innerText = "倒换中...";
    try {
      const res = await this.api("/api/ha/switchover", "POST");
      if (!res.ok) throw new Error(await res.text());
      const data = await res.json();
      alert("✅ " + data.message);
      await this.fetchHAStatus();
    } catch (e) {
      alert("❌ 主备倒换失败: " + e.message);
    } finally {
      btn.disabled = false;
      btn.innerText = "⚡ 一键主备平滑倒换";
    }
  },

  async openHAConfigModal() {
    try {
      const res = await this.api("/api/ha/config");
      let cfg = {};
      if (res.ok) {
        cfg = await res.json();
      }

      document.getElementById("ha-cfg-mode").value = cfg.ha_mode || "standalone";
      document.getElementById("ha-cfg-peer-url").value = cfg.peer_url || "";
      document.getElementById("ha-cfg-gateway-ip").value = cfg.gateway_ip || "";
      document.getElementById("ha-cfg-vip").value = cfg.vip || "";
      document.getElementById("ha-cfg-vip-interface").value = cfg.vip_interface || "";
      document.getElementById("ha-cfg-enable-gateway").checked = (cfg.enable_gateway_check !== false);
      document.getElementById("ha-cfg-enable-quorum").checked = (cfg.enable_worker_quorum !== false);
      document.getElementById("ha-cfg-heartbeat").value = cfg.heartbeat_interval_sec || 2;
      document.getElementById("ha-cfg-failover").value = cfg.failover_timeout_sec || 6;
      document.getElementById("ha-cfg-sync").value = cfg.sync_interval_sec || 5;

      this.onHAModeChange();
      this.openModal("modal-ha-config");
    } catch (e) {
      alert("获取高可用与网络配置失败: " + e.message);
    }
  },

  onHAModeChange() {
    const mode = document.getElementById("ha-cfg-mode").value;
    const peerInput = document.getElementById("ha-cfg-peer-url");
    if (mode === "standalone") {
      peerInput.placeholder = "单节点独立模式无需填写对端地址 (可留空)";
    } else if (mode === "primary") {
      peerInput.placeholder = "例如：http://192.168.1.11:8080 (对端备节点地址)";
    } else {
      peerInput.placeholder = "例如：http://192.168.1.10:8080 (对端主节点地址)";
    }
  },

  async saveHAConfig() {
    const btn = document.getElementById("btn-save-ha-cfg");
    btn.disabled = true;
    btn.innerText = "正在保存并热生效...";

    const payload = {
      ha_mode: document.getElementById("ha-cfg-mode").value,
      peer_url: document.getElementById("ha-cfg-peer-url").value.trim(),
      gateway_ip: document.getElementById("ha-cfg-gateway-ip").value.trim(),
      vip: document.getElementById("ha-cfg-vip").value.trim(),
      vip_interface: document.getElementById("ha-cfg-vip-interface").value.trim(),
      enable_gateway_check: document.getElementById("ha-cfg-enable-gateway").checked,
      enable_worker_quorum: document.getElementById("ha-cfg-enable-quorum").checked,
      heartbeat_interval_sec: parseInt(document.getElementById("ha-cfg-heartbeat").value, 10) || 2,
      failover_timeout_sec: parseInt(document.getElementById("ha-cfg-failover").value, 10) || 6,
      sync_interval_sec: parseInt(document.getElementById("ha-cfg-sync").value, 10) || 5,
    };

    try {
      const res = await this.api("/api/ha/config", "POST", payload);
      if (!res.ok) {
        const errText = await res.text();
        throw new Error(errText);
      }
      const data = await res.json();
      alert("✅ " + (data.message || "高可用与网络配置已保存并立即生效！"));
      this.closeModal("modal-ha-config");
      await this.fetchHAStatus();
    } catch (e) {
      alert("❌ 保存高可用配置失败: " + e.message);
    } finally {
      btn.disabled = false;
      btn.innerText = "💾 保存配置并立即生效";
    }
  },

  async api(url, method = "GET", body = null, options = {}) {
    const headers = options.headers || {};
    if (this.token) {
      headers["Authorization"] = `Bearer ${this.token}`;
    }
    if (this.shareToken) {
      headers["X-Share-Token"] = this.shareToken;
    }
    if (body && !(body instanceof FormData)) {
      headers["Content-Type"] = "application/json";
      body = JSON.stringify(body);
    }
    return fetch(url, { method, headers, body, ...options });
  },

  // ================= 节点管理 =================

  async loadNodes(silent = false) {
    try {
      const res = await this.api("/api/nodes");
      if (res.ok) {
        const data = await res.json();
        this.nodes = Array.isArray(data) ? data : [];
        this.renderNodes();
        this.populateUploadNodes();
      }
    } catch (e) {
      if (!silent) console.error("加载节点失败", e);
    }
  },

  populateUploadNodes() {
    const sel = document.getElementById("upload-target-node");
    if (!sel) return;
    const currentVal = sel.value;

    // 筛选所有在线计算节点
    const workers = this.nodes.filter(n => n.role === "worker" && n.status === "online");

    // 核心算法：按已使用容量升序排序 (容量最低的优先排在前列)
    workers.sort((a, b) => {
      const usedA = (a.resource && a.resource.disk_used_mb) ? a.resource.disk_used_mb : (a.storage_used_bytes ? Math.round(a.storage_used_bytes / (1024 * 1024)) : 0);
      const usedB = (b.resource && b.resource.disk_used_mb) ? b.resource.disk_used_mb : (b.storage_used_bytes ? Math.round(b.storage_used_bytes / (1024 * 1024)) : 0);
      if (usedA !== usedB) return usedA - usedB;
      const freeA = a.resource?.disk_free_mb || 0;
      const freeB = b.resource?.disk_free_mb || 0;
      return freeB - freeA; // 剩余可用空间大的优先
    });

    let opts = "";
    if (workers.length > 0) {
      const lowest = workers[0];
      const lowestUsed = lowest.resource?.disk_used_mb ? this.formatDiskSizeMB(lowest.resource.disk_used_mb) : '0 MB';
      opts += `<option value="auto">🎯 智能容量调度 (推荐: 优先存放至已用容量最低节点: ${this.escape(lowest.name)}，已用 ${lowestUsed})</option>`;

      workers.forEach((n, idx) => {
        const usedMB = (n.resource && n.resource.disk_used_mb) ? n.resource.disk_used_mb : (n.storage_used_bytes ? Math.round(n.storage_used_bytes / (1024 * 1024)) : 0);
        const usedStr = this.formatDiskSizeMB(usedMB);
        const freeStr = n.resource?.disk_free_mb ? this.formatDiskSizeMB(n.resource.disk_free_mb) : '未知';
        const pctStr = n.resource?.disk_used_percent ? ` (${n.resource.disk_used_percent.toFixed(1)}%)` : '';
        const recBadge = (idx === 0) ? ' ⭐ [推荐: 已用容量最低]' : '';
        const diskInfo = n.disk_device ? ` [磁盘: ${n.disk_device}]` : '';

        opts += `<option value="${n.id}">${this.escape(n.name)} - ${n.ip}:${n.port}${diskInfo} (已用: ${usedStr}${pctStr}, 剩余可用: ${freeStr})${recBadge}</option>`;
      });
    } else {
      opts = '<option value="" disabled selected>⚠️ 当前无可用业务存储节点 (日志只能存入业务存储，禁止存入管理系统盘)</option>';
    }

    sel.innerHTML = opts;

    if (currentVal && Array.from(sel.options).some(o => o.value === currentVal && !o.disabled)) {
      sel.value = currentVal;
    } else if (workers.length > 0) {
      sel.value = "auto";
    }
  },

  renderNodes() {
    const tbody = document.querySelector("#table-nodes tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    this.nodes.forEach(n => {
      const tr = document.createElement("tr");
      const isOnline = n.status === "online";
      const isMaintenance = n.status === "maintenance";
      const statusBadge = isOnline
        ? '<span class="badge badge-success">在线</span>'
        : isMaintenance
        ? '<span class="badge badge-warning" title="维护模式 (Drain)：暂停新日志分配，存量查询正常">🛠️ 维护中</span>'
        : n.status === "installing"
        ? '<span class="badge badge-warning">正在安装</span>'
        : '<span class="badge badge-danger">离线</span>';

      const memStr = n.resource ? `${n.resource.mem_used_mb || 0} / ${n.resource.mem_total_mb || 0} MB` : "-";
      
      // 丰富容量展示：已用容量与剩余空间
      const usedMB = (n.resource && n.resource.disk_used_mb) ? n.resource.disk_used_mb : (n.storage_used_bytes ? Math.round(n.storage_used_bytes / (1024 * 1024)) : 0);
      const usedStr = this.formatDiskSizeMB(usedMB);
      const freeStr = n.resource?.disk_free_mb ? this.formatDiskSizeMB(n.resource.disk_free_mb) : "-";
      const pctStr = n.resource?.disk_used_percent ? `${n.resource.disk_used_percent.toFixed(1)}%` : "";
      
      const diskHtml = (n.resource && n.resource.disk_total_mb > 0)
        ? `<div><strong>${freeStr} 可用</strong></div><div style="font-size: 11px; color: var(--text-muted);">已用 ${usedStr} (${pctStr})</div>`
        : `<div>${freeStr} 可用</div><div style="font-size: 11px; color: var(--text-muted);">日志占用: ${usedStr}</div>`;

      const lastHb = n.last_heartbeat ? new Date(n.last_heartbeat).toLocaleTimeString() : "-";
      const diskBadge = n.disk_device ? `<span style="font-size: 11px; color: var(--primary); display: block;">💾 ${this.escape(n.disk_device)} (${n.fs_type || 'ext4'})</span>` : '';

      tr.innerHTML = `
        <td><strong>${this.escape(n.name)}</strong>${diskBadge}</td>
        <td><span class="badge ${n.role === "manager" ? "badge-info" : "badge-muted"}">${n.role}</span></td>
        <td><code>${this.escape(n.ip)}:${n.port}</code></td>
        <td>${statusBadge}</td>
        <td>${n.active_tasks || 0}</td>
        <td>${memStr}</td>
        <td>${diskHtml}</td>
        <td>${lastHb}</td>
        <td>
          ${n.role !== "manager" && this.currentUser?.role === "admin" ? `
            <button class="btn btn-sm ${isMaintenance ? 'btn-success' : 'btn-warning'}" onclick="app.toggleNodeMaintenance('${n.id}', ${!isMaintenance})" title="${isMaintenance ? '点击恢复正常上线' : '点击进入维护模式 (暂停新日志调度分配)'}">${isMaintenance ? '✅ 上线' : '🛠️ 维护'}</button>
            <button class="btn btn-danger btn-sm" onclick="app.openRemoveNodeModal('${n.id}')">移除</button>
          ` : '<span style="color: var(--text-dim); font-size: 11px;">核心管理节点</span>'}
        </td>
      `;
      tbody.appendChild(tr);
    });
  },

  async toggleNodeMaintenance(nodeID, maintenance) {
    const actionName = maintenance ? "进入维护模式 (暂停分配新日志包)" : "恢复正常上线";
    if (!confirm(`确定要将该节点设为【${actionName}】吗？`)) return;
    try {
      const res = await this.api("/api/nodes/maintenance", "POST", { node_id: nodeID, maintenance });
      if (!res.ok) {
        alert("操作失败: " + (await res.text()));
        return;
      }
      this.loadNodes();
    } catch (e) {
      alert("网络异常: " + e.message);
    }
  },

  async downloadDatabaseBackup() {
    if (!confirm("确定要导出当前元数据库 (bbolt) 实时一致性热快照吗？")) return;
    try {
      const token = localStorage.getItem("token") || "";
      const res = await fetch(`/api/system/backup?token=${encodeURIComponent(token)}`, {
        headers: {
          "Authorization": `Bearer ${token}`
        }
      });
      if (!res.ok) {
        const text = await res.text();
        alert("导出元数据快照失败: " + text);
        return;
      }
      const blob = await res.blob();
      const disposition = res.headers.get("Content-Disposition") || "";
      let filename = `analyzer-backup-${new Date().toISOString().slice(0, 19).replace(/[:T]/g, "-")}.db`;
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
      alert("下载快照发生异常: " + e.message);
    }
  },

  openDeployModal() {
    document.getElementById("deploy-terminal-box").style.display = "none";
    document.getElementById("btn-deploy-submit").disabled = false;
    const workerPortInput = document.getElementById("deploy-worker-port");
    if (workerPortInput) workerPortInput.value = 8081;
    document.getElementById("deploy-disk-input").value = "";
    document.getElementById("deploy-disk-select").innerHTML = '<option value="">-- 请点击“探测目标磁盘”或手动在下方输入设备路径 --</option>';
    const listBox = document.getElementById("deploy-disk-list-box");
    if (listBox) {
      listBox.innerHTML = "";
      listBox.style.display = "none";
    }
    const hint = document.getElementById("deploy-disk-hint");
    if (hint) {
      hint.style.display = "none";
    }
    this._lastDetectedDisks = [];
    this.openModal("modal-deploy");
  },

  async detectDisks() {
    const host = document.getElementById("deploy-host").value.trim();
    const port = parseInt(document.getElementById("deploy-port").value, 10) || 22;
    const username = document.getElementById("deploy-user").value.trim();
    const password = document.getElementById("deploy-pass").value;

    if (!host || !username) {
      alert("请先填写目标主机 IP 与 SSH 登录凭据！");
      return;
    }

    const btn = document.getElementById("btn-detect-disks");
    const hint = document.getElementById("deploy-disk-hint");
    btn.disabled = true;
    btn.innerText = "探测中...";
    if (hint) hint.style.display = "none";

    try {
      const res = await this.api("/api/nodes/detect-disks", "POST", { host, port, username, password });
      if (!res.ok) throw new Error(await res.text());
      const disks = await res.json();
      this._lastDetectedDisks = disks || [];
      const select = document.getElementById("deploy-disk-select");
      const diskInput = document.getElementById("deploy-disk-input");
      const listBox = document.getElementById("deploy-disk-list-box");

      select.innerHTML = '<option value="">-- 请选择检测到的物理硬盘 (亦可上方多选) --</option>';

      if (!disks || disks.length === 0) {
        select.innerHTML = '<option value="">未检测到物理磁盘，请检查目标主机权限</option>';
        if (listBox) listBox.style.display = "none";
        if (hint) {
          hint.style.display = "block";
          hint.style.background = "rgba(245, 158, 11, 0.15)";
          hint.style.border = "1px solid #f59e0b";
          hint.style.color = "#fbbf24";
          hint.innerText = "⚠️ 未检测到可用的独立物理磁盘设备，系统严禁使用系统盘，请确认目标主机已挂载物理数据盘。";
        }
      } else {
        let listHtml = '';
        let checkedDisks = [];

        disks.forEach((d, idx) => {
          const modelInfo = d.model ? ` [${d.model}]` : '';
          const isSys = d.is_system;
          const isClean = !d.has_fs && !isSys;
          const hasFS = d.has_fs && !isSys;
          
          if (isClean) {
            checkedDisks.push(d.path);
          }

          listHtml += `
            <label style="display: flex; align-items: center; justify-content: space-between; padding: 6px 8px; margin-bottom: 4px; border-radius: 4px; background: ${isSys ? 'rgba(239, 68, 68, 0.1)' : (hasFS ? 'rgba(245, 158, 11, 0.08)' : 'rgba(255, 255, 255, 0.04)')}; cursor: ${isSys ? 'not-allowed' : 'pointer'};">
              <span style="display: flex; align-items: center; gap: 8px;">
                <input type="checkbox" name="deploy_disk_cb" value="${d.path}" ${isSys ? 'disabled' : (isClean ? 'checked' : '')} onchange="app.onDiskCheckboxChange()">
                <strong style="color: ${isSys ? '#f87171' : (isClean ? '#34d399' : '#fbbf24')}">${d.path}</strong>
                <span style="font-size: 11px; color: var(--text-muted);">(${d.size})${modelInfo}</span>
              </span>
              <span style="font-size: 11px; color: ${isSys ? '#f87171' : (isClean ? '#34d399' : '#fbbf24')};">
                ${isSys ? '🚫 严禁使用 (系统盘)' : (isClean ? '✅ 安全裸盘 (推荐)' : '⚠️ 已有文件系统 (需确认格式化)')}
              </span>
            </label>
          `;

          if (isClean) {
            select.innerHTML += `<option value="${d.path}">✅ [安全裸盘 (推荐)] ${d.path} (${d.size})${modelInfo}</option>`;
          } else if (hasFS) {
            select.innerHTML += `<option value="${d.path}">⚠️ [已有文件系统 (需确认格式化)] ${d.path} (${d.size})${modelInfo} - ${d.status_text || ''}</option>`;
          } else {
            select.innerHTML += `<option value="${d.path}" disabled style="color: #94a3b8;">🚫 [系统关键盘] ${d.path} (${d.size})${modelInfo} - ${d.status_text || ''}</option>`;
          }
        });

        if (listBox) {
          listBox.innerHTML = listHtml;
          listBox.style.display = "block";
        }

        diskInput.value = checkedDisks.join(", ");

        if (hint) {
          hint.style.display = "block";
          if (checkedDisks.length > 0) {
            hint.style.background = "rgba(16, 185, 129, 0.15)";
            hint.style.border = "1px solid #10b981";
            hint.style.color = "#34d399";
            hint.innerHTML = `<strong>✅ 智能多盘防呆已就绪：</strong>已优选 ${checkedDisks.length} 块纯净裸物理盘 (<code>${checkedDisks.join(", ")}</code>)。系统盘已被自动标红锁定，系统将为勾选的各盘分别启动独立 Worker 进程。`;
          } else {
            hint.style.background = "rgba(239, 68, 68, 0.15)";
            hint.style.border = "1px solid #ef4444";
            hint.style.color = "#f87171";
            hint.innerHTML = `<strong>⚠️ 保护提示：</strong>未检测到纯净裸盘，系统关键分区已被强制锁定！请勾选独立数据盘，或手动提供专用存储盘设备路径。`;
          }
        }
      }
    } catch (e) {
      alert("探测目标主机磁盘失败: " + e.message);
    } finally {
      btn.disabled = false;
      btn.innerText = "🔍 探测目标磁盘";
    }
  },

  onDiskCheckboxChange() {
    const cbs = document.querySelectorAll('input[name="deploy_disk_cb"]:checked');
    const vals = Array.from(cbs).map(c => c.value);
    document.getElementById("deploy-disk-input").value = vals.join(", ");
  },

  onDiskSelectChange() {
    const val = document.getElementById("deploy-disk-select").value;
    if (val) {
      if (this._lastDetectedDisks) {
        const target = this._lastDetectedDisks.find(d => d.path === val || d.name === val);
        if (target && target.is_system) {
          alert(`【安全防呆拦截】${val} 属于系统关键分区，严禁选用！`);
          document.getElementById("deploy-disk-select").value = "";
          return;
        }
      }
      const cur = document.getElementById("deploy-disk-input").value.trim();
      const set = new Set(cur ? cur.split(",").map(s => s.trim()).filter(Boolean) : []);
      set.add(val);
      document.getElementById("deploy-disk-input").value = Array.from(set).join(", ");
    }
  },

  async submitDeploy() {
    const host = document.getElementById("deploy-host").value.trim();
    const port = parseInt(document.getElementById("deploy-port").value, 10);
    const workerPortInput = document.getElementById("deploy-worker-port");
    const workerPort = parseInt(workerPortInput ? workerPortInput.value : "8081", 10) || 8081;
    const username = document.getElementById("deploy-user").value.trim();
    const password = document.getElementById("deploy-pass").value;
    const nodeName = document.getElementById("deploy-name").value.trim();

    const diskInputVal = document.getElementById("deploy-disk-input").value.trim();
    const selectedDisks = diskInputVal ? diskInputVal.split(',').map(s => s.trim()).filter(Boolean) : [];

    // 强制校验：严禁使用系统盘 & 必须选盘
    if (selectedDisks.length === 0) {
      alert("【安全架构限制】严禁使用系统盘存放日志！\n增加 Worker 节点时必须至少指定一块独立的物理存储盘。\n请点击“探测目标磁盘”并勾选物理裸盘，或手动输入设备路径（如 /dev/sdb）。");
      return;
    }

    // 核心唯一性防呆校验：以 IP 和端口作为唯一标识，禁止重复添加！
    if (this.nodes && this.nodes.length > 0) {
      const diskCount = Math.max(1, selectedDisks.length);
      for (let i = 0; i < diskCount; i++) {
        const checkPort = workerPort + i;
        const exists = this.nodes.find(n => n.role === "worker" && n.ip === host && n.port === checkPort && n.status !== "failed");
        if (exists) {
          alert(`【禁止重复添加】业务组件节点 [${host}:${checkPort}] 已存在于集群中 (名称: ${exists.name}, 状态: ${exists.status})，禁止重复添加！`);
          return;
        }
      }
    }

    const fsType = document.getElementById("deploy-fstype").value;
    const mountPoint = document.getElementById("deploy-mountpoint").value.trim();
    const formatDisk = document.getElementById("deploy-format-disk").checked;

    // 前端防呆校验：系统盘拦截
    if (this._lastDetectedDisks && this._lastDetectedDisks.length > 0) {
      for (const dPath of selectedDisks) {
        const matchDisk = this._lastDetectedDisks.find(d => d.path === dPath || d.name === dPath);
        if (matchDisk && matchDisk.is_system) {
          alert(`【安全防呆拦截】目标磁盘 ${dPath} 属于系统关键分区，严禁用于日志存储！已中止提交以防系统崩溃。`);
          return;
        }
      }
    }

    const deployPayload = {
      host,
      port,
      worker_port: workerPort,
      username,
      password,
      node_name: nodeName,
      disk_device: selectedDisks.join(","),
      disk_devices: selectedDisks,
      fs_type: fsType,
      mount_point: mountPoint,
      format_disk: formatDisk,
    };

    // 格式化高危二次确认：如果勾选了格式化，且探测到所选盘上有已有文件系统/分区，弹出提示框让用户确认
    if (formatDisk) {
      const disksWithFS = [];
      if (this._lastDetectedDisks && this._lastDetectedDisks.length > 0) {
        for (const dPath of selectedDisks) {
          const matchDisk = this._lastDetectedDisks.find(d => d.path === dPath || d.name === dPath);
          if (matchDisk && matchDisk.has_fs && !matchDisk.is_system) {
            disksWithFS.push(matchDisk);
          }
        }
      }

      if (disksWithFS.length > 0) {
        this._pendingDeployPayload = deployPayload;
        const listEl = document.getElementById("confirm-format-disk-list");
        if (listEl) {
          listEl.innerHTML = disksWithFS.map(d => {
            const parts = d.partitions && d.partitions.length > 0 ? ` (分区: ${d.partitions.join(", ")})` : '';
            const fs = d.fs_type ? ` [文件系统: ${d.fs_type}]` : '';
            return `<div style="padding: 4px 0; color: #fca5a5;">• <strong>${d.path}</strong> 容量: ${d.size || '未知'}${fs}${parts}</div>`;
          }).join("");
        }
        this.openModal("modal-confirm-format");
        return;
      }
    }

    await this.executeDeployRequest(deployPayload);
  },

  closeConfirmFormatModal() {
    this.closeModal("modal-confirm-format");
    this._pendingDeployPayload = null;
  },

  async proceedDeployWithFormat() {
    const payload = this._pendingDeployPayload;
    this.closeConfirmFormatModal();
    if (payload) {
      await this.executeDeployRequest(payload);
    }
  },

  async executeDeployRequest(payload) {
    const termBox = document.getElementById("deploy-terminal-box");
    const term = document.getElementById("deploy-terminal");
    const btn = document.getElementById("btn-deploy-submit");

    termBox.style.display = "block";
    const selectedDisks = payload.disk_devices || [];
    const endPort = payload.worker_port + selectedDisks.length - 1;
    const portRangeStr = selectedDisks.length > 1 ? `${payload.worker_port}~${endPort}` : `${payload.worker_port}`;
    term.innerText = `[1/4] 准备向目标 ${payload.host}:${payload.port} 发起 SSH 远程一键部署 (业务服务端口: ${portRangeStr})...\n` +
      `[多盘配置] 共选定 ${selectedDisks.length} 块物理硬盘: ${selectedDisks.join(', ')}\n` +
      `[架构机制] 将为各盘分别拉起独立 Worker 进程实例 (服务端口: ${portRangeStr}) 实现 I/O 隔离\n` +
      `[2/4] 正在传输安装包并执行磁盘格式化与挂载，请稍候...\n`;
    btn.disabled = true;

    try {
      const res = await this.api("/api/nodes/deploy", "POST", payload);
      if (!res.ok) {
        const err = await res.text();
        throw new Error(err);
      }
      term.innerText += `[3/4] 远程磁盘配置与多 Worker 实例启动指令执行成功，等待各实例注册上线...\n`;
      
      setTimeout(() => this.loadNodes(), 2500);
      setTimeout(() => {
        term.innerText += `[4/4] 部署完成！请关闭窗口查看节点状态与硬盘信息。\n`;
        btn.disabled = false;
        this.loadNodes();
      }, 5000);
    } catch (e) {
      term.innerText += `❌ 安装失败: ${e.message}\n`;
      btn.disabled = false;
    }
  },

  openRemoveNodeModal(id) {
    const nodes = Array.isArray(this.nodes) ? this.nodes : [];
    const node = nodes.find(n => n && n.id === id);
    if (!node) return;

    document.getElementById("remove-node-id").value = id;
    document.getElementById("remove-node-info").innerText = `节点名称: ${node.name || id} (IP: ${node.ip || '127.0.0.1'}, 端口: ${node.port})`;

    // 计算当前存储日志包数量和空间
    const archives = Array.isArray(this.archives) ? this.archives : [];
    const nodeArchives = archives.filter(a => a && a.storage_node_id === id);
    const totalBytes = nodeArchives.reduce((acc, a) => acc + (a.size || 0), 0);
    const sizeStr = (totalBytes / 1024 / 1024).toFixed(1) + " MB";
    document.getElementById("remove-node-stats").innerText = `当前物理存储日志包: ${nodeArchives.length} 个 | 占用存储: ${sizeStr}`;

    // 重置策略为 migrate
    const radios = document.getElementsByName("remove-node-action");
    radios.forEach(r => r.checked = (r.value === "migrate"));
    document.getElementById("group-target-node").style.display = "block";
    document.getElementById("remove-node-progress").style.display = "none";
    document.getElementById("btn-confirm-remove-node").disabled = false;

    // 填充目标候选节点列表：过滤掉自身
    const targetSelect = document.getElementById("remove-target-node");
    targetSelect.innerHTML = "";

    // 候选的 worker 节点 (排序：已用容量升序，优先推荐容量最低的存活节点)
    const candidateWorkers = nodes
      .filter(n => n && n.id !== id && n.role !== "manager" && n.status === "online")
      .sort((a, b) => (a.resource?.disk_used_mb || 0) - (b.resource?.disk_used_mb || 0));

    if (candidateWorkers.length > 0) {
      candidateWorkers.forEach((n, idx) => {
        const opt = document.createElement("option");
        opt.value = n.id;
        const usedMB = n.resource?.disk_used_mb || 0;
        const freeMB = n.resource?.disk_free_mb || 0;
        opt.text = `${idx === 0 ? '⭐ [推荐最低容量] ' : ''}${n.name || n.id} (${n.ip}:${n.port} - 已用: ${usedMB} MB, 剩余: ${freeMB} MB)`;
        targetSelect.appendChild(opt);
      });
    } else {
      const optEmpty = document.createElement("option");
      optEmpty.value = "";
      optEmpty.disabled = true;
      optEmpty.selected = true;
      optEmpty.text = "⚠️ 无其他在线业务存储节点可供迁移 (禁止迁移至管理节点系统盘)";
      targetSelect.appendChild(optEmpty);
    }

    this.openModal("modal-remove-node");
  },

  onRemoveActionChange() {
    const radios = document.getElementsByName("remove-node-action");
    let selectedAction = "migrate";
    for (const r of radios) {
      if (r.checked) {
        selectedAction = r.value;
        break;
      }
    }
    const groupTarget = document.getElementById("group-target-node");
    const targetSelect = document.getElementById("remove-target-node");
    if (selectedAction === "migrate") {
      groupTarget.style.display = "block";
      targetSelect.required = true;
    } else {
      groupTarget.style.display = "none";
      targetSelect.required = false;
    }
  },

  async confirmRemoveNode() {
    const id = document.getElementById("remove-node-id").value;
    if (!id) return;

    const radios = document.getElementsByName("remove-node-action");
    let action = "migrate";
    for (const r of radios) {
      if (r.checked) {
        action = r.value;
        break;
      }
    }

    const targetNodeSelect = document.getElementById("remove-target-node");
    const targetNodeID = targetNodeSelect ? targetNodeSelect.value : "";

    if (action === "migrate" && (!targetNodeID || targetNodeID === "manager_primary" || targetNodeID === "local")) {
      alert("⚠️ 当前无其他可用在线业务存储节点！日志只能保存在业务存储节点上，禁止迁移至管理节点系统盘。请先接入新业务节点或选择其他移除方式。");
      return;
    }

    const btn = document.getElementById("btn-confirm-remove-node");
    const progressBox = document.getElementById("remove-node-progress");
    btn.disabled = true;
    progressBox.style.display = "block";
    progressBox.innerText = action === "migrate" ? "⏳ 正在平滑迁移日志文件至目标业务节点并更新索引，请稍候..." : "⏳ 正在执行节点移除处置，请稍候...";

    try {
      const res = await this.api(`/api/nodes/${id}/remove`, "POST", {
        action: action,
        target_node_id: targetNodeID,
      });

      if (!res.ok) {
        const errText = await res.text();
        throw new Error(errText || "服务端返回异常");
      }

      const data = await res.json().catch(() => ({}));
      alert(`🎉 ${data.message || "节点已成功移除！"}`);

      this.closeModal("modal-remove-node");
      await this.refreshData();
    } catch (err) {
      alert(`❌ 移除节点失败: ${err.message}`);
    } finally {
      btn.disabled = false;
      progressBox.style.display = "none";
    }
  },

  async deleteNode(id) {
    this.openRemoveNodeModal(id);
  },

  openAgentScriptModal() {
    const host = window.location.host;
    const proto = window.location.protocol;
    const cmd = `curl -sSL ${proto}//${host}/api/agent/install.sh | bash`;
    document.getElementById("agent-script-cmd").innerText = cmd;
    this.openModal("modal-agent-script");
  },

  copyAgentCmd() {
    const text = document.getElementById("agent-script-cmd").innerText;
    navigator.clipboard.writeText(text).then(() => {
      alert("离线一键安装接入命令已复制到剪贴板！可在远程机器终端粘贴运行。");
    });
  },

  // ================= 用户与存储空间 =================

  async loadUsers() {
    try {
      const res = await this.api("/api/users");
      if (res.ok) {
        this.users = await res.json();
        this.renderUsers();
      }
    } catch (e) {
      console.error(e);
    }
  },

  renderUsers() {
    const tbody = document.querySelector("#table-users tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    this.users.forEach(u => {
      const tr = document.createElement("tr");
      const usedMB = (u.used_storage_bytes / (1024 * 1024)).toFixed(1);
      const quotaMB = u.space_quota_bytes > 0 ? (u.space_quota_bytes / (1024 * 1024)).toFixed(0) : "不限";
      let percent = 0;
      if (u.space_quota_bytes > 0) {
        percent = Math.min(100, Math.round((u.used_storage_bytes / u.space_quota_bytes) * 100));
      }

      const displayName = u.display_name ? this.escape(u.display_name) : '<span style="color: var(--text-dim);">-</span>';
      const remark = u.remark ? this.escape(u.remark) : '<span style="color: var(--text-dim);">-</span>';
      const statusBadge = u.status === "disabled"
        ? '<span class="badge badge-danger">已禁用</span>'
        : '<span class="badge badge-success">正常启用</span>';

      tr.innerHTML = `
        <td><strong>${this.escape(u.username)}</strong></td>
        <td>${displayName}</td>
        <td><span class="badge ${u.role === "admin" ? "badge-info" : "badge-muted"}">${u.role === "admin" ? "管理员" : "普通用户"}</span></td>
        <td>${statusBadge}</td>
        <td>${usedMB} MB</td>
        <td>${quotaMB === "不限" ? "不限" : quotaMB + " MB"}</td>
        <td style="width: 130px;">
          <div style="font-size: 11px; margin-bottom: 2px;">${percent}%</div>
          <div style="height: 6px; background: #334155; border-radius: 3px; overflow: hidden;">
            <div style="width: ${percent}%; height: 100%; background: ${percent > 85 ? "var(--danger)" : "var(--primary)"};"></div>
          </div>
        </td>
        <td style="max-width: 140px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;" title="${this.escape(u.remark || '')}">${remark}</td>
        <td>${new Date(u.created_at).toLocaleDateString()}</td>
        <td style="white-space: nowrap;">
          <div style="display: flex; gap: 6px; align-items: center;">
            <button class="btn btn-secondary btn-xs" onclick="app.openEditUserModal('${this.escape(u.username)}')" title="编辑该用户的角色、状态、配额及基本信息">✏️ 编辑</button>
            <button class="btn btn-secondary btn-xs" onclick="app.openChangePasswordModal('${this.escape(u.username)}')" title="修改该账号的登录密码">🔑 改密</button>
            ${u.username !== "admin" ? `
              <button class="btn btn-danger btn-xs" onclick="app.deleteUser('${this.escape(u.username)}')">删除空间</button>
            ` : '<span style="color: var(--text-dim); font-size: 11px;">默认管理员</span>'}
          </div>
        </td>
      `;
      tbody.appendChild(tr);
    });
  },

  openChangePasswordModal(targetUsername) {
    const target = targetUsername || this.currentUser?.username || "admin";
    const titleEl = document.getElementById("modal-change-password-title");
    if (titleEl) {
      if (!targetUsername || targetUsername === (this.currentUser?.username)) {
        titleEl.textContent = "🔑 修改个人登录密码";
      } else {
        titleEl.textContent = `🔑 修改用户【${targetUsername}】的密码`;
      }
    }
    const targetInput = document.getElementById("pwd-target-username");
    if (targetInput) targetInput.value = target;

    const curPwd = document.getElementById("pwd-current-password");
    if (curPwd) curPwd.value = "";
    const newPwd = document.getElementById("pwd-new-password");
    if (newPwd) newPwd.value = "";
    const cfmPwd = document.getElementById("pwd-confirm-password");
    if (cfmPwd) cfmPwd.value = "";

    this.openModal("modal-change-password");
  },

  async submitChangePassword() {
    const target = document.getElementById("pwd-target-username").value.trim();
    const currentPassword = document.getElementById("pwd-current-password").value;
    const newPassword = document.getElementById("pwd-new-password").value;
    const confirmPassword = document.getElementById("pwd-confirm-password").value;

    if (!currentPassword) {
      alert("请输入当前登录账号的原密码以确认身份");
      return;
    }
    if (!newPassword || newPassword.length < 6) {
      alert("新密码长度不能少于 6 位");
      return;
    }
    if (newPassword !== confirmPassword) {
      alert("两次输入的新密码不一致，请重新核对");
      return;
    }

    const btn = document.getElementById("btn-submit-change-pwd");
    if (btn) {
      btn.disabled = true;
      btn.textContent = "正在提交...";
    }

    try {
      const res = await this.api("/api/users/change-password", "POST", {
        target_username: target,
        current_password: currentPassword,
        new_password: newPassword
      });
      if (!res.ok) {
        throw new Error(await res.text());
      }
      const data = await res.json();
      this.closeModal("modal-change-password");
      this.showToast(data.message || "密码修改成功！", "success");
    } catch (e) {
      alert("修改密码失败: " + e.message);
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.textContent = "确认修改密码";
      }
    }
  },

  openCreateUserModal() {
    document.getElementById("user-username").value = "";
    document.getElementById("user-password").value = "";
    this.openModal("modal-user");
  },

  async submitUser() {
    const u = document.getElementById("user-username").value.trim();
    const p = document.getElementById("user-password").value;
    const r = document.getElementById("user-role-select").value;
    const q = parseInt(document.getElementById("user-quota-select").value, 10);

    try {
      const res = await this.api("/api/users", "POST", {
        username: u,
        password: p,
        role: r,
        space_quota_bytes: q,
      });
      if (!res.ok) {
        const err = await res.text();
        throw new Error(err);
      }
      this.closeModal("modal-user");
      this.loadUsers();
    } catch (e) {
      alert("创建用户失败: " + e.message);
    }
  },

  async deleteUser(username) {
    if (!confirm(`确定要彻底删除用户 ${username} 及其专属存储空间中的所有日志吗？`)) return;
    await this.api(`/api/users/${username}`, "DELETE");
    this.loadUsers();
  },

  openEditUserModal(username) {
    const user = this.users.find(u => u.username === username);
    if (!user) {
      alert("未找到该用户数据");
      return;
    }

    document.getElementById("edit-user-username").value = user.username;
    document.getElementById("edit-user-displayname").value = user.display_name || "";
    document.getElementById("edit-user-email").value = user.email || "";
    document.getElementById("edit-user-remark").value = user.remark || "";

    const roleSelect = document.getElementById("edit-user-role-select");
    const roleHint = document.getElementById("hint-edit-user-role");
    const statusSelect = document.getElementById("edit-user-status-select");
    const statusHint = document.getElementById("hint-edit-user-status");

    roleSelect.value = user.role || "user";
    statusSelect.value = user.status || "active";

    // 默认超级管理员 admin 的角色与状态防呆锁定
    if (user.username === "admin") {
      roleSelect.disabled = true;
      roleSelect.value = "admin";
      if (roleHint) roleHint.style.display = "inline";
      statusSelect.disabled = true;
      statusSelect.value = "active";
      if (statusHint) statusHint.style.display = "inline";
    } else {
      roleSelect.disabled = false;
      if (roleHint) roleHint.style.display = "none";
      statusSelect.disabled = false;
      if (statusHint) statusHint.style.display = "none";
    }

    // 配额档位回填
    const quotaSelect = document.getElementById("edit-user-quota-select");
    const customWrapper = document.getElementById("edit-user-custom-quota-wrapper");
    const customInput = document.getElementById("edit-user-custom-quota-mb");
    const presetValues = ["0", "1073741824", "5368709120", "10737418240", "53687091200", "107374182400"];
    const currentQuotaStr = String(user.space_quota_bytes || 0);

    if (presetValues.includes(currentQuotaStr)) {
      quotaSelect.value = currentQuotaStr;
      if (customWrapper) customWrapper.style.display = "none";
    } else {
      quotaSelect.value = "custom";
      if (customWrapper) customWrapper.style.display = "block";
      if (customInput) customInput.value = Math.round((user.space_quota_bytes || 0) / (1024 * 1024));
    }

    this.openModal("modal-edit-user");
  },

  onEditUserQuotaChange() {
    const quotaSelect = document.getElementById("edit-user-quota-select");
    const customWrapper = document.getElementById("edit-user-custom-quota-wrapper");
    if (quotaSelect && customWrapper) {
      customWrapper.style.display = quotaSelect.value === "custom" ? "block" : "none";
    }
  },

  async submitEditUser() {
    const username = document.getElementById("edit-user-username").value.trim();
    if (!username) return;

    const displayName = document.getElementById("edit-user-displayname").value.trim();
    const email = document.getElementById("edit-user-email").value.trim();
    const role = document.getElementById("edit-user-role-select").value;
    const status = document.getElementById("edit-user-status-select").value;
    const remark = document.getElementById("edit-user-remark").value.trim();

    let quotaBytes = 0;
    const quotaSelectVal = document.getElementById("edit-user-quota-select").value;
    if (quotaSelectVal === "custom") {
      const mbVal = parseFloat(document.getElementById("edit-user-custom-quota-mb").value || "0");
      quotaBytes = Math.max(0, Math.round(mbVal * 1024 * 1024));
    } else {
      quotaBytes = parseInt(quotaSelectVal, 10) || 0;
    }

    const btn = document.getElementById("btn-submit-edit-user");
    if (btn) {
      btn.disabled = true;
      btn.textContent = "保存中...";
    }

    try {
      const payload = {
        role: role,
        status: status,
        space_quota_bytes: quotaBytes,
        display_name: displayName,
        email: email,
        remark: remark,
      };

      const res = await this.api(`/api/users/${encodeURIComponent(username)}`, "PUT", payload);
      if (!res.ok) {
        const errText = await res.text();
        throw new Error(errText);
      }

      this.closeModal("modal-edit-user");
      this.showToast(`用户【${username}】属性修改成功！`, "success");
      this.loadUsers();
    } catch (e) {
      alert("修改用户属性失败: " + e.message);
    } finally {
      if (btn) {
        btn.disabled = false;
        btn.textContent = "💾 保存修改";
      }
    }
  },

  // ================= 日志上传与归档 =================

  setArchiveScope(scope) {
    this.archiveScope = scope;
    const btnAll = document.getElementById("btn-archive-scope-all");
    const btnMine = document.getElementById("btn-archive-scope-mine");
    if (btnAll && btnMine) {
      if (scope === "mine") {
        btnAll.classList.remove("btn-primary");
        btnAll.classList.add("btn-secondary");
        btnMine.classList.remove("btn-secondary");
        btnMine.classList.add("btn-primary");
      } else {
        btnMine.classList.remove("btn-primary");
        btnMine.classList.add("btn-secondary");
        btnAll.classList.remove("btn-secondary");
        btnAll.classList.add("btn-primary");
      }
    }
    this.loadArchives();
  },

  async loadArchives(silent = false) {
    try {
      const url = this.archiveScope === "mine" ? "/api/archives?scope=mine" : "/api/archives";
      const res = await this.api(url);
      if (res.ok) {
        const data = await res.json();
        this.archives = Array.isArray(data) ? data : [];
        this.renderArchives();

        const hasActiveTasks = this.archives.some(a => 
          (a.status !== "ready" && a.status !== "failed") || 
          (a.status === "ready" && (a.diagnose_status === "running" || (!a.has_report && a.diagnose_status !== "failed" && a.diagnose_status !== "completed")))
        );
        if (hasActiveTasks) {
          if (!this._archivePollTimer) {
            this._archivePollTimer = setTimeout(() => {
              this._archivePollTimer = null;
              this.loadArchives(true);
            }, 3000);
          }
        } else if (this._archivePollTimer) {
          clearTimeout(this._archivePollTimer);
          this._archivePollTimer = null;
        }
      }
    } catch (e) {
      if (!silent) console.error(e);
    }
  },

  renderArchives() {
    const renderTable = (tbodyId, isRecentOnly) => {
      const tbody = document.querySelector(tbodyId);
      if (!tbody) return;
      tbody.innerHTML = "";

      let list = isRecentOnly ? this.archives.slice(0, 5) : this.archives;

      // 按当前选定列执行排序
      if (!isRecentOnly && this.archiveSortCol) {
        list = [...list].sort((a, b) => {
          let valA = a[this.archiveSortCol];
          let valB = b[this.archiveSortCol];
          if (valA === undefined || valA === null) valA = "";
          if (valB === undefined || valB === null) valB = "";
          if (typeof valA === "string") valA = valA.toLowerCase();
          if (typeof valB === "string") valB = valB.toLowerCase();
          let cmp = 0;
          if (valA < valB) cmp = -1;
          else if (valA > valB) cmp = 1;
          return this.archiveSortDir === "asc" ? cmp : -cmp;
        });
      }

      if (!isRecentOnly && this.archiveFilterText) {
        const q = this.archiveFilterText.toLowerCase();
        list = list.filter(a => {
          if (a.filename && a.filename.toLowerCase().includes(q)) return true;
          if (a.remark && a.remark.toLowerCase().includes(q)) return true;
          if (a.tags && a.tags.some(t => t.toLowerCase().includes(q))) return true;
          return false;
        });
      }

      if (list.length === 0) {
        if (!isRecentOnly && this.archiveFilterText) {
          tbody.innerHTML = `<tr><td colspan="11" style="text-align: center; color: var(--text-dim); padding: 24px;">未找到匹配 “<strong>${this.escape(this.archiveFilterText)}</strong>” 的日志包，<a href="javascript:void(0)" onclick="app.clearArchiveFilter()" style="color: var(--primary); text-decoration: underline;">点击清空筛选条件</a></td></tr>`;
        } else {
          tbody.innerHTML = `<tr><td colspan="${isRecentOnly ? 7 : 11}" style="text-align: center; color: var(--text-dim); padding: 24px;">暂无日志归档包，请点击上方“上传日志包”按钮开始分析</td></tr>`;
        }
        return;
      }

      list.forEach(a => {
        const tr = document.createElement("tr");
        const sizeMB = (a.size / (1024 * 1024)).toFixed(2);
        const isReady = a.status === "ready";
        const isFailed = a.status === "failed";
        const isDiagnosing = isReady && (a.diagnose_status === "running" || (!a.has_report && a.diagnose_status !== "failed" && a.diagnose_status !== "completed"));
        const hasReport = isReady && (a.has_report || a.diagnose_status === "completed");

        let statusBadge = "";
        if (isFailed) {
          const errInfo = this.formatArchiveError(a.error_msg);
          statusBadge = `
            <div style="display: flex; flex-direction: column; gap: 4px; align-items: flex-start;">
              <span class="badge badge-danger">失败</span>
              <span class="archive-error-tag" onclick="app.showArchiveError('${a.id}')" title="点击查看详细失败原因与处置方案">
                ${errInfo.icon} ${this.escape(errInfo.title)}
              </span>
            </div>
          `;
        } else if (isDiagnosing) {
          statusBadge = '<span class="badge badge-info" style="display:inline-flex; align-items:center; gap:4px;"><span style="display:inline-block; width:8px; height:8px; border:2px solid currentColor; border-right-color:transparent; border-radius:50%; animation:spin 1s linear infinite;"></span>解包就绪/诊断中</span>';
        } else if (isReady) {
          statusBadge = '<span class="badge badge-success">分析就绪</span>';
        } else {
          statusBadge = '<span class="badge badge-warning">解包中...</span>';
        }

        let reportBtn = "";
        if (hasReport) {
          reportBtn = `<button class="btn btn-primary btn-sm" onclick="app.viewDiagnosis('${a.id}')">🛡️ 报告</button>`;
        } else if (isDiagnosing) {
          reportBtn = `<button class="btn btn-secondary btn-sm" disabled style="opacity:0.75; cursor:wait;" title="诊断分析正在后台执行中，稍候完成后将自动开放报告">⏳ 诊断中...</button>`;
        } else if (a.diagnose_status === "failed") {
          reportBtn = `<button class="btn btn-warning btn-sm" onclick="app.retryArchive('${a.id}')" title="后台诊断发生异常，点击可重试">⚠️ 重试诊断</button>`;
        } else {
          reportBtn = `<button class="btn btn-primary btn-sm" onclick="app.viewDiagnosis('${a.id}')">🛡️ 报告</button>`;
        }

        const storageNodeBadge = a.storage_node_name
          ? `<span class="badge badge-info" title="${this.escape(a.extract_path || '')}">💾 ${this.escape(a.storage_node_name)}</span>`
          : (a.assigned_worker ? `<span class="badge badge-info">${this.escape(a.assigned_worker)}</span>` : '<span class="badge badge-muted">管理节点本地</span>');

        const isManagerOrOwner = this.currentUser && (this.currentUser.role === "admin" || a.username === this.currentUser.username);

        if (isRecentOnly) {
          tr.innerHTML = `
            <td><strong>${this.escape(a.filename)}</strong></td>
            <td>${this.escape(a.username)}</td>
            <td>${sizeMB} MB</td>
            <td>${a.file_count || 0}</td>
            <td>${statusBadge}</td>
            <td>${new Date(a.upload_time).toLocaleString()}</td>
            <td>
              ${isReady ? `
                <button class="btn btn-secondary btn-sm" onclick="app.viewFiles('${a.id}')">📁 浏览</button>
                ${reportBtn}
                <button class="btn btn-secondary btn-sm" title="一键生成整包分享链接" onclick="app.shareArchive('${a.id}')">🔗 分享</button>
                <button class="btn btn-secondary btn-sm" title="下载原日志压缩包" onclick="app.downloadArchive('${a.id}')">📥 下载</button>
              ` : (a.status === 'failed' ? `
                <button class="btn btn-danger btn-sm" title="查看详细失败原因与解决方案" onclick="app.showArchiveError('${a.id}')">❓ 原因</button>
                ${isManagerOrOwner ? `<button class="btn btn-warning btn-sm" title="重新尝试解包与分析" onclick="app.retryArchive('${a.id}')">🔄 重试</button>` : ''}
              ` : '-')}
            </td>
          `;
        } else {
          let tagsHtml = "";
          if (a.tags && a.tags.length > 0) {
            tagsHtml = `<div style="display: flex; flex-wrap: wrap; gap: 4px; margin-bottom: 2px;">` +
              a.tags.map(t => `<span class="badge-tag" onclick="app.setArchiveTagFilter('${this.escape(t)}')" title="点击筛选此标签">🏷️ ${this.escape(t)}</span>`).join("") +
              `</div>`;
          } else {
            tagsHtml = `<div style="color: var(--text-dim); font-size: 11px; margin-bottom: 2px;">无标签</div>`;
          }
          let remarkHtml = "";
          if (a.remark) {
            remarkHtml = `<div class="archive-remark" title="${this.escape(a.remark)}">📝 ${this.escape(a.remark)}</div>`;
          }

          const pinBadge = a.pinned
            ? `<span class="badge badge-warning" style="${isManagerOrOwner ? 'cursor: pointer;' : ''}" onclick="${isManagerOrOwner ? `app.toggleArchivePin('${a.id}', false)` : ''}" title="已锁定保护：免除生命周期超期和磁盘高水位自愈清理。${isManagerOrOwner ? '点击可解除锁定' : ''}">🔒 已保护</span>`
            : `<span class="badge badge-muted" style="${isManagerOrOwner ? 'cursor: pointer;' : ''}" onclick="${isManagerOrOwner ? `app.toggleArchivePin('${a.id}', true)` : ''}" title="未锁定：受保留天数与紧急水位自愈清理管理。${isManagerOrOwner ? '点击可开启保护锁定' : ''}">未保护</span>`;

          tr.innerHTML = `
            <td>
              <div style="display: flex; align-items: center; gap: 6px;">
                ${pinBadge}
                <strong>${this.escape(a.filename)}</strong>
              </div>
            </td>
            <td><span class="badge badge-muted" style="font-size: 11px;">👤 ${this.escape(a.username || '-')}</span></td>
            <td>${tagsHtml}${remarkHtml}</td>
            <td><code>.${a.format}</code></td>
            <td>${sizeMB} MB</td>
            <td>${a.file_count || 0}</td>
            <td>${a.total_lines ? a.total_lines.toLocaleString() : 0}</td>
            <td>${storageNodeBadge}</td>
            <td>${statusBadge}</td>
            <td>${new Date(a.upload_time).toLocaleString()}</td>
            <td>
              ${isReady ? `
                <button class="btn btn-secondary btn-sm" onclick="app.viewFiles('${a.id}')">📁 浏览</button>
                ${reportBtn}
                <button class="btn btn-secondary btn-sm" title="一键生成整包分享链接" onclick="app.shareArchive('${a.id}')">🔗 分享</button>
                <button class="btn btn-secondary btn-sm" title="下载原日志压缩包" onclick="app.downloadArchive('${a.id}')">📥 下载</button>
              ` : ''}
              ${a.status === 'failed' ? `
                <button class="btn btn-danger btn-sm" title="查看详细失败原因与解决方案" onclick="app.showArchiveError('${a.id}')">❓ 原因</button>
                ${isManagerOrOwner ? `<button class="btn btn-warning btn-sm" title="重新尝试解包与分析" onclick="app.retryArchive('${a.id}')">🔄 重试</button>` : ''}
              ` : ''}
              ${isManagerOrOwner ? `
                <button class="btn btn-sm ${a.pinned ? 'btn-warning' : 'btn-secondary'}" title="${a.pinned ? '点击解除保护锁定' : '点击开启保护锁定 (免除自动清理)'}" onclick="app.toggleArchivePin('${a.id}', ${!a.pinned})">${a.pinned ? '🔓 解锁' : '🔒 保护'}</button>
                <button class="btn btn-secondary btn-sm" title="修改标签与备注" onclick="app.openEditArchiveMetaModal('${a.id}')">🏷️ 标记</button>
                <button class="btn btn-danger btn-sm" onclick="app.deleteArchive('${a.id}')">删除</button>
              ` : ''}
            </td>
          `;
        }
        tbody.appendChild(tr);
      });
    };

    renderTable("#table-recent-archives tbody", true);
    renderTable("#table-all-archives tbody", false);
  },

  formatArchiveError(errorMsg) {
    if (!errorMsg) {
      return {
        title: "分析失败",
        icon: "⚠️",
        detail: "系统未捕获到具体的异常描述信息。",
        solution: "建议直接点击“🔄 重新调度分析”，若仍失败请检查后台系统运行日志。"
      };
    }
    const lower = errorMsg.toLowerCase();
    if (lower.includes("no space left on device") || lower.includes("space left") || lower.includes("disk full") || lower.includes("存储空间不足") || lower.includes("磁盘空间不足")) {
      return {
        title: "磁盘存储空间不足",
        icon: "💾",
        detail: "目标节点存储磁盘或操作系统根分区已无剩余可用写入空间，无法完成大文件解压缩落盘。",
        solution: "建议处置方案：\n1. 清理目标节点磁盘无用文件或扩容 LVM 存储逻辑卷（如 lvextend）；\n2. 将日志归档存储路径配置或软链接至大容量物理数据盘（如专属挂载的 SSD/HDD 盘）；\n3. 完成磁盘空间扩充后，直接点击下方“🔄 重新调度分析”一键恢复分析！"
      };
    }
    if (lower.includes("permission denied") || lower.includes("access denied") || lower.includes("权限不足")) {
      return {
        title: "磁盘目录写入权限不足",
        icon: "🔒",
        detail: "分析进程缺少向目标数据存储目录写入或创建解压文件的系统读写权限。",
        solution: "建议处置方案：请检查目标节点运行用户的读写权限（如 chown/chmod 数据存储目录）后点击重试。"
      };
    }
    if (lower.includes("connection refused") || lower.includes("timeout") || lower.includes("no route to host") || lower.includes("network") || lower.includes("节点通信")) {
      return {
        title: "存储业务节点通信异常/离线",
        icon: "🌐",
        detail: "管理节点向分派的 Worker 存储节点发起通信调度时连接超时或被拒绝连接。",
        solution: "建议处置方案：请检查对应 Worker 节点服务运行状态与端口监听（8081/8082等），确认网络通畅后点击重试。"
      };
    }
    if (lower.includes("unexpected eof") || lower.includes("invalid header") || lower.includes("corrupted") || lower.includes("损坏") || lower.includes("unrecognized archive")) {
      return {
        title: "压缩文件损坏或格式不完整",
        icon: "📦",
        detail: "日志压缩包在上传传输过程中损坏、截断或解压算法无法识别文件头结构。",
        solution: "建议处置方案：请使用 tar/gzip 等工具检查原压缩包完整性，重新打包后重新上传。"
      };
    }
    if (lower.includes("killed") || lower.includes("out of memory") || lower.includes("oom")) {
      return {
        title: "系统内存耗尽 (OOM Killed)",
        icon: "⚡",
        detail: "解压或分析过程占用了过多系统内存被操作系统内核 OOM 保护机制强制终止。",
        solution: "建议处置方案：提升虚拟机/物理机内存容量，或配置系统 Swap 交换空间后重试。"
      };
    }
    return {
      title: "解包分析失败",
      icon: "⚠️",
      detail: errorMsg.length > 80 ? errorMsg.substring(0, 80) + "..." : errorMsg,
      solution: "建议处置方案：确认存储与系统运行环境正常后点击“🔄 重新调度分析”，或核对下方底层系统错误输出排查。"
    };
  },

  showArchiveError(archiveID) {
    const a = this.archives.find(item => item.id === archiveID);
    if (!a) return;
    const errInfo = this.formatArchiveError(a.error_msg);
    document.getElementById("archive-error-icon").innerText = errInfo.icon;
    document.getElementById("archive-error-title").innerText = errInfo.title;
    document.getElementById("archive-error-detail").innerText = errInfo.detail;
    document.getElementById("archive-error-solution").innerText = errInfo.solution;
    document.getElementById("archive-error-meta").innerText = `归档包: ${a.filename} | 存储节点: ${a.storage_node_name || a.assigned_worker || '本地存储'} | 上传时间: ${new Date(a.upload_time).toLocaleString()}`;
    document.getElementById("archive-error-raw").innerText = a.error_msg || "无底层详细报错信息";
    this.currentErrorArchiveID = a.id;
    this.openModal("modal-archive-error");
  },

  retryArchiveFromModal() {
    if (this.currentErrorArchiveID) {
      this.retryArchive(this.currentErrorArchiveID);
      this.closeModal("modal-archive-error");
    }
  },

  async retryArchive(id) {
    const res = await this.api(`/api/archives/${id}/retry`, "POST");
    if (res && res.error) {
      alert("重新调度分析失败: " + res.error);
      return;
    }
    this.loadArchives();
    setTimeout(() => this.loadArchives(), 2000);
    setTimeout(() => this.loadArchives(), 5000);
  },

  filterArchives(val) {
    this.archiveFilterText = (val || "").trim();
    const btnClear = document.getElementById("btn-clear-archive-filter");
    if (btnClear) {
      btnClear.style.display = this.archiveFilterText ? "inline-block" : "none";
    }
    this.renderArchives();
  },

  clearArchiveFilter() {
    this.archiveFilterText = "";
    const input = document.getElementById("archive-filter-input");
    if (input) input.value = "";
    const btnClear = document.getElementById("btn-clear-archive-filter");
    if (btnClear) btnClear.style.display = "none";
    this.renderArchives();
  },

  setArchiveTagFilter(tag) {
    const input = document.getElementById("archive-filter-input");
    if (input) input.value = tag;
    this.filterArchives(tag);
  },

  openEditArchiveMetaModal(id) {
    const a = this.archives.find(item => item.id === id);
    if (!a) return;
    document.getElementById("archive-meta-id").value = a.id;
    document.getElementById("archive-meta-filename").value = a.filename;
    const tagsInput = document.getElementById("archive-meta-tags");
    tagsInput.value = (a.tags || []).join(", ");
    tagsInput.classList.remove("input-error", "input-valid");
    const tip = document.getElementById("archive-meta-tag-tip");
    if (tip) {
      tip.style.display = "none";
      tip.innerText = "";
    }
    document.getElementById("archive-meta-remark").value = a.remark || "";
    this.openModal("modal-archive-meta");
  },

  async submitArchiveMeta() {
    const id = document.getElementById("archive-meta-id").value;
    const tagsInput = document.getElementById("archive-meta-tags");
    const tagsVal = tagsInput ? tagsInput.value.trim() : "";
    const remarkVal = document.getElementById("archive-meta-remark").value;

    if (!tagsVal) {
      alert("⚠️ 归档标签不能为空，标签为归档的唯一标识！");
      tagsInput?.focus();
      return;
    }

    try {
      const checkRes = await this.api(`/api/archives/check-tag?tag=${encodeURIComponent(tagsVal)}&exclude_id=${encodeURIComponent(id)}`);
      if (checkRes.ok) {
        const checkData = await checkRes.json();
        if (checkData.exists) {
          alert(`⚠️ 标签 “${checkData.tag || tagsVal}” 已被归档包 [${checkData.matched_filename || '其他归档'}] 占用，归档标签必须保持全系统唯一！`);
          tagsInput?.classList.add("input-error");
          tagsInput?.focus();
          return;
        }
      }
    } catch (e) {}

    const res = await this.api(`/api/archives/${id}`, "PUT", {
      tags: tagsVal,
      remark: remarkVal
    });

    if (!res.ok) {
      alert("更新标签备注失败: " + (await res.text()));
      return;
    }

    this.closeModal("modal-archive-meta");
    this.loadArchives();
  },

  // 归档标签实时查重与唯一性校验交互绑定
  bindTagValidation() {
    const uploadTagsInput = document.getElementById("upload-tags");
    const uploadTip = document.getElementById("upload-tag-tip");
    let uploadTimer = null;

    if (uploadTagsInput && uploadTip) {
      const checkUploadTag = async () => {
        const val = uploadTagsInput.value.trim();
        if (!val) {
          uploadTagsInput.classList.remove("input-error", "input-valid");
          uploadTip.style.display = "none";
          uploadTip.className = "";
          uploadTip.innerText = "";
          return;
        }

        // 优先本地快速比对现有归档
        const localDup = (this.archives || []).find(a => 
          (a.tags || []).some(t => t.trim().toLowerCase() === val.toLowerCase())
        );
        if (localDup) {
          uploadTagsInput.classList.add("input-error");
          uploadTagsInput.classList.remove("input-valid");
          uploadTip.className = "tag-tip-error";
          uploadTip.innerText = `⚠️ 标签 “${val}” 已被归档 [${localDup.filename}] 占用，标签作为唯一标识不能重复！`;
          uploadTip.style.display = "flex";
          return;
        }

        // 向后端精准核实
        try {
          const res = await this.api(`/api/archives/check-tag?tag=${encodeURIComponent(val)}`);
          if (res.ok) {
            const data = await res.json();
            if (data.exists) {
              uploadTagsInput.classList.add("input-error");
              uploadTagsInput.classList.remove("input-valid");
              uploadTip.className = "tag-tip-error";
              uploadTip.innerText = `⚠️ 标签 “${data.tag || val}” 已被归档 [${data.matched_filename || '已有归档'}] 占用，标签作为唯一标识不能重复！`;
              uploadTip.style.display = "flex";
              return;
            }
          }
        } catch (e) {}

        uploadTagsInput.classList.remove("input-error");
        uploadTagsInput.classList.add("input-valid");
        uploadTip.className = "tag-tip-valid";
        uploadTip.innerText = `✔ 标签 “${val}” 唯一可用`;
        uploadTip.style.display = "flex";
      };

      uploadTagsInput.addEventListener("input", () => {
        clearTimeout(uploadTimer);
        uploadTimer = setTimeout(checkUploadTag, 200);
      });
      uploadTagsInput.addEventListener("blur", checkUploadTag);
    }

    // 编辑弹窗中的标签查重
    const editTagsInput = document.getElementById("archive-meta-tags");
    const editTip = document.getElementById("archive-meta-tag-tip");
    let editTimer = null;

    if (editTagsInput && editTip) {
      const checkEditTag = async () => {
        const val = editTagsInput.value.trim();
        const currentId = document.getElementById("archive-meta-id")?.value;
        if (!val) {
          editTagsInput.classList.add("input-error");
          editTagsInput.classList.remove("input-valid");
          editTip.className = "tag-tip-error";
          editTip.innerText = "⚠️ 归档标签不能为空，标签为归档唯一标识！";
          editTip.style.display = "flex";
          return;
        }

        try {
          const res = await this.api(`/api/archives/check-tag?tag=${encodeURIComponent(val)}&exclude_id=${encodeURIComponent(currentId || "")}`);
          if (res.ok) {
            const data = await res.json();
            if (data.exists) {
              editTagsInput.classList.add("input-error");
              editTagsInput.classList.remove("input-valid");
              editTip.className = "tag-tip-error";
              editTip.innerText = `⚠️ 标签 “${data.tag || val}” 已被归档 [${data.matched_filename || '已有归档'}] 占用，不能重复！`;
              editTip.style.display = "flex";
              return;
            }
          }
        } catch (e) {}

        editTagsInput.classList.remove("input-error");
        editTagsInput.classList.add("input-valid");
        editTip.className = "tag-tip-valid";
        editTip.innerText = `✔ 标签可用`;
        editTip.style.display = "flex";
      };

      editTagsInput.addEventListener("input", () => {
        clearTimeout(editTimer);
        editTimer = setTimeout(checkEditTag, 200);
      });
      editTagsInput.addEventListener("blur", checkEditTag);
    }
  },

  async uploadFile(file) {
    const pBox = document.getElementById("upload-progress-box");
    const pBar = document.getElementById("upload-progress-bar");
    const pPercent = document.getElementById("upload-percent");
    const pName = document.getElementById("upload-filename");

    const onlineWorkers = (this.nodes || []).filter(n => n.role !== "manager" && n.status === "online");
    if (onlineWorkers.length === 0) {
      alert("⚠️ 上传失败：当前集群无任何在线可用的业务存储节点！\n\n日志包只能保存在业务存储节点上，严禁存入管理节点系统盘以避免系统盘被占满。\n请先接入并启动业务节点服务后再上传日志。");
      return;
    }

    const targetNodeSelect = document.getElementById("upload-target-node");
    const targetNodeID = targetNodeSelect ? targetNodeSelect.value : "auto";
    if (!targetNodeID || targetNodeID === "manager_primary" || targetNodeID === "local") {
      alert("⚠️ 上传失败：禁止选择管理节点系统盘存储日志！日志包只能保存在业务存储节点上以避免系统盘被占满。");
      return;
    }

    const tagsInput = document.getElementById("upload-tags");
    const remarkInput = document.getElementById("upload-remark");
    const tagsVal = tagsInput ? tagsInput.value.trim() : "";
    const remarkVal = remarkInput ? remarkInput.value.trim() : "";

    // 1. 强制必填标签校验
    if (!tagsVal) {
      alert("⚠️ 上传被拦截：必须输入归档标签！\n\n日志归档标签为系统唯一标识，请先输入唯一标签后再点击或拖拽上传。");
      tagsInput?.classList.add("input-error");
      tagsInput?.focus();
      const uploadTip = document.getElementById("upload-tag-tip");
      if (uploadTip) {
        uploadTip.className = "tag-tip-error";
        uploadTip.innerText = "⚠️ 归档标签为必填项，请输入唯一标签标识！";
        uploadTip.style.display = "flex";
      }
      return;
    }

    // 2. 本地快速查重校验
    const localDup = (this.archives || []).find(a => 
      (a.tags || []).some(t => t.trim().toLowerCase() === tagsVal.toLowerCase())
    );
    if (localDup) {
      alert(`⚠️ 上传被拦截：标签 “${tagsVal}” 已被现有归档包 [${localDup.filename}] 占用！\n\n归档标签为系统唯一标识，不可重复。请修改为唯一标签后再上传。`);
      tagsInput?.classList.add("input-error");
      tagsInput?.focus();
      return;
    }

    // 3. 服务端权威实时查重校验
    try {
      const checkRes = await this.api(`/api/archives/check-tag?tag=${encodeURIComponent(tagsVal)}`);
      if (checkRes.ok) {
        const checkData = await checkRes.json();
        if (checkData.exists) {
          alert(`⚠️ 上传被拦截：标签 “${checkData.tag || tagsVal}” 已被归档包 [${checkData.matched_filename || '已有归档'}] 占用！\n\n归档标签为系统唯一标识，不可重复。`);
          tagsInput?.classList.add("input-error");
          tagsInput?.focus();
          return;
        }
      }
    } catch (e) {}

    pBox.style.display = "block";
    pName.innerText = `正在上传: ${file.name} (${(file.size / (1024 * 1024)).toFixed(2)} MB)`;
    pBar.style.width = "0%";
    pPercent.innerText = "0%";

    const fd = new FormData();
    fd.append("file", file);
    fd.append("target_node_id", targetNodeID);
    fd.append("tags", tagsVal);
    if (remarkVal) fd.append("remark", remarkVal);

    const xhr = new XMLHttpRequest();
    xhr.open("POST", "/api/archives/upload");
    if (this.token) {
      xhr.setRequestHeader("Authorization", `Bearer ${this.token}`);
    }

    xhr.upload.onprogress = e => {
      if (e.lengthComputable) {
        const percent = Math.round((e.loaded / e.total) * 100);
        pBar.style.width = percent + "%";
        pPercent.innerText = percent + "%";
      }
    };

    xhr.onload = () => {
      pBox.style.display = "none";
      if (xhr.status >= 200 && xhr.status < 300) {
        this.toastSuccess(`🎉 日志包 [${file.name}] 上传成功！后台正在流式解包与诊断...`);
        if (tagsInput) {
          tagsInput.value = "";
          tagsInput.classList.remove("input-error", "input-valid");
        }
        if (remarkInput) remarkInput.value = "";
        const uploadTip = document.getElementById("upload-tag-tip");
        if (uploadTip) {
          uploadTip.style.display = "none";
          uploadTip.innerText = "";
        }
        this.loadArchives();
        // 自动轮询几次以跟进解压与诊断进度
        setTimeout(() => this.loadArchives(), 2000);
        setTimeout(() => this.loadArchives(), 5000);
      } else {
        this.toastError("上传失败: " + xhr.responseText);
      }
    };

    xhr.onerror = () => {
      pBox.style.display = "none";
      this.toastError("上传网络错误，请检查网络连通性");
    };

    xhr.send(fd);
  },

  async deleteArchive(id) {
    const a = (this.archives || []).find(item => item.id === id);
    if (a && a.pinned) {
      alert(`⚠️ 无法直接删除：日志归档包 [${a.filename}] 当前处于“保护锁定”状态！\n\n如需彻底清理删除，请先在操作列点击【🔓 解锁】解除保护后再执行删除。`);
      return;
    }
    const name = a ? a.filename : "该日志包";
    if (!confirm(`确定要彻底删除日志归档包 [${name}] 吗？\n\n注意：此操作将永久清理该归档包及其解压缩产生的所有日志文件、索引文件并释放占用的磁盘空间。`)) return;

    try {
      const res = await this.api(`/api/archives/${id}`, "DELETE");
      if (!res.ok) {
        alert("删除失败: " + (await res.text()));
        return;
      }
      this.loadArchives();
      // 延迟 1 秒后刷新节点列表与用户存储容量，展示释放后的最新磁盘空间
      setTimeout(() => {
        this.loadNodes();
        this.fetchMe();
      }, 1000);
    } catch (e) {
      alert("删除异常: " + e.message);
    }
  },

  async toggleArchivePin(id, pinned) {
    try {
      const res = await this.api("/api/archives/pin", "POST", { archive_id: id, pinned });
      if (!res.ok) {
        alert("切换保护状态失败: " + (await res.text()));
        return;
      }
      this.loadArchives();
    } catch (e) {
      alert("网络异常: " + e.message);
    }
  },

  async openRetentionModal() {
    if (this.currentUser && this.currentUser.role !== "admin") {
      alert("仅管理员可查看和配置全局存储生命周期与文件合并规则");
      return;
    }
    try {
      const res = await this.api("/api/settings/retention", "GET");
      if (res.ok) {
        const cfg = await res.json();
        document.getElementById("retention-auto-clean").checked = !!cfg.auto_clean_enabled;
        document.getElementById("retention-days").value = (cfg.retention_days !== undefined && cfg.retention_days !== null) ? cfg.retention_days : 180;
        document.getElementById("retention-high-watermark").value = cfg.high_watermark_percent || 85;
        document.getElementById("retention-emergency-watermark").value = cfg.emergency_watermark_percent || 92;
        document.getElementById("retention-target-watermark").value = cfg.target_watermark_percent || 75;
        document.getElementById("retention-exempt-tags").value = (cfg.exempt_tags && Array.isArray(cfg.exempt_tags)) ? cfg.exempt_tags.join(", ") : "";
        const customPrefixesInput = document.getElementById("retention-custom-prefixes");
        if (customPrefixesInput) {
          customPrefixesInput.value = (cfg.default_merge_prefixes && Array.isArray(cfg.default_merge_prefixes)) ? cfg.default_merge_prefixes.join(", ") : "";
        }
      }
      this.openModal("modal-retention-settings");
    } catch (e) {
      alert("获取配置失败: " + e.message);
    }
  },

  async saveRetentionSettings(e) {
    e.preventDefault();
    const rawTags = (document.getElementById("retention-exempt-tags").value || "").split(/[,，\n]+/);
    const exemptTags = Array.from(new Set(rawTags.map(t => t.trim()).filter(t => t.length > 0)));

    const rawPrefixes = (document.getElementById("retention-custom-prefixes")?.value || "").split(/[,，;\n]+/);
    const defaultMergePrefixes = Array.from(new Set(rawPrefixes.map(p => p.trim()).filter(p => p.length > 0)));

    const payload = {
      auto_clean_enabled: document.getElementById("retention-auto-clean").checked,
      retention_days: parseInt(document.getElementById("retention-days").value, 10) || 0,
      high_watermark_percent: parseInt(document.getElementById("retention-high-watermark").value, 10) || 85,
      emergency_watermark_percent: parseInt(document.getElementById("retention-emergency-watermark").value, 10) || 92,
      target_watermark_percent: parseInt(document.getElementById("retention-target-watermark").value, 10) || 75,
      exempt_tags: exemptTags,
      default_merge_prefixes: defaultMergePrefixes,
    };
    try {
      const res = await this.api("/api/settings/retention", "PUT", payload);
      if (!res.ok) {
        alert("保存失败: " + (await res.text()));
        return;
      }
      alert("✔ 存储生命周期与磁盘水位自愈配置保存成功！");
      this.closeModal("modal-retention-settings");
    } catch (err) {
      alert("保存异常: " + err.message);
    }
  },

  // ================= 一键生成分享链接与直达 =================

  async shareArchive(archiveID) {
    const archive = this.archives.find(a => a.id === archiveID) || (this.currentViewingArchiveID === archiveID ? { id: archiveID, filename: document.getElementById("file-browser-title")?.innerText || archiveID } : { id: archiveID, filename: archiveID });
    try {
      const res = await this.api("/api/shares", "POST", {
        archive_id: archiveID,
      });
      if (!res.ok) {
        throw new Error(await res.text());
      }
      const data = await res.json();
      const shareUrl = `${window.location.origin}${window.location.pathname}?archive_id=${encodeURIComponent(archiveID)}&share=${encodeURIComponent(data.share_id)}`;

      // 写入系统剪贴板
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(shareUrl).catch(() => {});
      }

      const descEl = document.getElementById("share-modal-target-desc");
      if (descEl) {
        descEl.innerHTML = `📦 完整日志包：<strong>${this.escape(data.archive_name || archive.filename || archiveID)}</strong>`;
      }
      const inputEl = document.getElementById("share-modal-url-input");
      if (inputEl) {
        inputEl.value = shareUrl;
      }
      const copyBtn = document.getElementById("btn-share-modal-copy");
      if (copyBtn) {
        copyBtn.innerText = "📋 复制链接";
        copyBtn.className = "btn btn-primary";
      }

      this.openModal("modal-share-link");
    } catch (e) {
      alert("生成分享链接失败: " + e.message);
    }
  },

  shareCurrentArchive() {
    if (!this.currentViewingArchiveID) {
      alert("当前未处于任何日志包浏览状态");
      return;
    }
    this.shareArchive(this.currentViewingArchiveID);
  },

  async shareCurrentLog() {
    if (!this.currentViewingArchiveID) {
      alert("当前未处于任何日志浏览状态");
      return;
    }
    if (!this.currentViewingFile || !this.currentViewingFile.relPath) {
      this.shareCurrentArchive();
      return;
    }

    const archiveID = this.currentViewingArchiveID;
    const relPath = this.currentViewingFile.relPath;
    const archive = this.archives.find(a => a.id === archiveID) || { id: archiveID, filename: "日志包" };

    try {
      const res = await this.api("/api/shares", "POST", {
        archive_id: archiveID,
        file_path: relPath,
      });
      if (!res.ok) {
        throw new Error(await res.text());
      }
      const data = await res.json();
      const shareUrl = `${window.location.origin}${window.location.pathname}?archive_id=${encodeURIComponent(archiveID)}&file=${encodeURIComponent(relPath)}&share=${encodeURIComponent(data.share_id)}`;

      // 写入系统剪贴板
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(shareUrl).catch(() => {});
      }

      const descEl = document.getElementById("share-modal-target-desc");
      if (descEl) {
        descEl.innerHTML = `📄 具体日志文件：<strong style="color: var(--primary);">${this.escape(relPath)}</strong> <br><span style="color: var(--text-dim); font-size: 11px;">所属日志包: ${this.escape(data.archive_name || archive.filename || archiveID)}</span>`;
      }
      const inputEl = document.getElementById("share-modal-url-input");
      if (inputEl) {
        inputEl.value = shareUrl;
      }
      const copyBtn = document.getElementById("btn-share-modal-copy");
      if (copyBtn) {
        copyBtn.innerText = "📋 复制链接";
        copyBtn.className = "btn btn-primary";
      }

      this.openModal("modal-share-link");
    } catch (e) {
      alert("生成文件分享链接失败: " + e.message);
    }
  },

  copyShareModalUrl() {
    const input = document.getElementById("share-modal-url-input");
    const btn = document.getElementById("btn-share-modal-copy");
    if (!input || !input.value) return;

    input.select();
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(input.value).then(() => {
        if (btn) {
          btn.innerText = "✅ 已复制到剪贴板！";
          btn.className = "btn btn-success";
          setTimeout(() => {
            if (btn) {
              btn.innerText = "📋 复制链接";
              btn.className = "btn btn-primary";
            }
          }, 2500);
        }
      }).catch(() => {
        document.execCommand("copy");
      });
    } else {
      document.execCommand("copy");
    }
  },

  openLoginFromShare() {
    this.openModal("modal-login");
  },

  // ================= 在线文件树与日志查看 =================

  async viewFiles(archiveID, targetFilePath = "") {
    this.currentViewingArchiveID = archiveID;
    this.currentViewingFile = null;
    this.browserFiles = [];
    this.viewerMatches = [];
    this.viewerMatchIndex = -1;
    this.expandedDirs = new Set();
    this.fileTreeRoot = null;
    this.currentTreeFilter = "";

    document.getElementById("viewer-filepath").innerText = "请从左侧选择文件...";
    document.getElementById("viewer-content").innerHTML = "";
    document.getElementById("viewer-meta").innerText = "";
    const dlBtn = document.getElementById("btn-download-current-file");
    if (dlBtn) dlBtn.style.display = "none";
    const shareFileBtn = document.getElementById("btn-share-current-file");
    if (shareFileBtn) shareFileBtn.style.display = "none";
    const statusBadge = document.getElementById("viewer-scroll-status");
    if (statusBadge) statusBadge.style.display = "none";

    const btnToggleCsv = document.getElementById("btn-toggle-csv-view");
    if (btnToggleCsv) btnToggleCsv.style.display = "none";
    const csvWrapper = document.getElementById("csv-viewer-wrapper");
    if (csvWrapper) csvWrapper.style.display = "none";
    const txtViewer = document.getElementById("viewer-content");
    if (txtViewer) {
      txtViewer.style.display = "flex";
      txtViewer.style.flexDirection = "column";
    }
    const txtSearch = document.getElementById("viewer-search-bar");
    if (txtSearch) txtSearch.style.display = "flex";
    this.csvState = {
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
    };
    this.openedTabs = [];
    this.renderViewerTabs();

    this.viewerStream = {
      loadedLines: [],
      baseStartLine: 1,
      renderedStartIdx: 0,
      topSpacerHeight: 0,
      isLoadingMore: false,
      hasMore: false,
      totalLines: 0,
      batchSize: 500,
      maxDomLines: 1200,
      pruneThreshold: 400,
    };
    this.currentFileLines = [];

    const filterInput = document.getElementById("browser-tree-filter");
    if (filterInput) filterInput.value = "";
    const searchKw = document.getElementById("archive-search-keyword");
    if (searchKw) searchKw.value = "";
    const searchSummary = document.getElementById("archive-search-summary");
    if (searchSummary) searchSummary.style.display = "none";
    const searchResults = document.getElementById("archive-search-results");
    if (searchResults) searchResults.innerHTML = '<div style="text-align: center; color: var(--text-dim); padding: 30px 10px; font-size: 12px;">输入关键词并在当前日志压缩包内执行全局搜索</div>';

    this.switchBrowserTab("tree");

    try {
      const res = await this.api(`/api/archives/${archiveID}/files`);
      if (!res.ok) {
        alert(await res.text());
        return;
      }
      const files = await res.json();
      this.browserFiles = (files || []).filter(f => !this.isInternalIndexFile(f.relative_path));
      const fileCountEl = document.getElementById("browser-file-count");
      if (fileCountEl) fileCountEl.innerText = this.browserFiles.filter(f => !f.is_directory).length;

      this.fileTreeRoot = this.buildFileTree(this.browserFiles);
      // 智能层级展开：小于 120 个文件时全展开；海量文件场景下仅展开前两层与目标文件链路，避免几万 DOM 节点卡死浏览器
      if (!this.expandedDirs) this.expandedDirs = new Set();
      this.expandedDirs.clear();

      if (this.browserFiles.length <= 120) {
        this.expandAllTreeDirs(false);
      } else {
        // 展开第一层子目录，其余层级保留折叠状态按需点击展开
        Object.values(this.fileTreeRoot.children || {}).forEach(c => {
          if (c.isDirectory && c.path) {
            this.expandedDirs.add(c.path);
          }
        });
      }

      // 若指定了目标文件，则优先打开目标文件；否则默认打开第一个非目录文件
      let fileToOpen = null;
      if (targetFilePath) {
        fileToOpen = this.browserFiles.find(f => !f.is_directory && f.relative_path === targetFilePath);
        if (!fileToOpen) {
          fileToOpen = this.browserFiles.find(f => !f.is_directory && (f.relative_path.endsWith(targetFilePath) || targetFilePath.endsWith(f.relative_path)));
        }
      }
      if (!fileToOpen) {
        fileToOpen = this.browserFiles.find(f => !f.is_directory);
      }

      if (fileToOpen) {
        this.ensureParentDirsExpanded(fileToOpen.relative_path);
      }

      this.renderFileTree(archiveID, this.browserFiles);

      if (fileToOpen) {
        this.loadFileContent(archiveID, fileToOpen.relative_path, fileToOpen.size);
      }

      // 检查并恢复用户偏好的全屏最大化状态
      const modal = document.getElementById("modal-file-browser");
      if (localStorage.getItem("fileBrowserMaximized") === "true") {
        modal?.classList.add("maximized");
        const icon = document.getElementById("icon-file-browser-maximize");
        const btn = document.getElementById("btn-file-browser-maximize");
        if (icon) icon.innerHTML = "&#x1F5D7;";
        if (btn) btn.title = "还原窗口大小 (支持双击标题栏还原)";
      } else {
        modal?.classList.remove("maximized");
        const icon = document.getElementById("icon-file-browser-maximize");
        const btn = document.getElementById("btn-file-browser-maximize");
        if (icon) icon.innerHTML = "⛶";
        if (btn) btn.title = "最大化占满浏览器 (支持双击标题栏最大化)";
      }

      this.openModal("modal-file-browser");
    } catch (e) {
      alert("获取文件树失败: " + e.message);
    }
  },

  switchBrowserTab(tab) {
    const btnTree = document.getElementById("tab-btn-tree");
    const btnSearch = document.getElementById("tab-btn-search");
    const tabTree = document.getElementById("browser-tab-tree");
    const tabSearch = document.getElementById("browser-tab-search");

    if (tab === "search") {
      btnTree?.classList.remove("active");
      btnSearch?.classList.add("active");
      if (tabTree) tabTree.style.display = "none";
      if (tabSearch) tabSearch.style.display = "flex";
      setTimeout(() => document.getElementById("archive-search-keyword")?.focus(), 50);
    } else {
      btnSearch?.classList.remove("active");
      btnTree?.classList.add("active");
      if (tabSearch) tabSearch.style.display = "none";
      if (tabTree) tabTree.style.display = "flex";
    }
  },

  // 构建目录层级树结构
  buildFileTree(files) {
    const root = {
      name: "",
      path: "",
      isDirectory: true,
      children: {},
      file: null,
      totalFiles: 0,
    };

    (files || []).forEach(f => {
      if (this.isInternalIndexFile(f.relative_path)) return;
      const cleanPath = (f.relative_path || "").replace(/^[./\\]+/, "");
      if (!cleanPath) return;

      const parts = cleanPath.split("/").filter(Boolean);
      let curr = root;
      let accPath = "";

      parts.forEach((part, idx) => {
        accPath = accPath ? `${accPath}/${part}` : part;
        const isLast = idx === parts.length - 1;

        if (!curr.children[part]) {
          curr.children[part] = {
            name: part,
            path: accPath,
            isDirectory: isLast ? !!f.is_directory : true,
            children: {},
            file: isLast && !f.is_directory ? f : null,
            totalFiles: 0,
          };
        } else if (isLast) {
          if (!f.is_directory) {
            curr.children[part].file = f;
            curr.children[part].isDirectory = false;
          }
        }
        curr = curr.children[part];
      });
    });

    function calcTotalFiles(node) {
      if (!node.isDirectory) return 1;
      let sum = 0;
      Object.values(node.children).forEach(child => {
        sum += calcTotalFiles(child);
      });
      node.totalFiles = sum;
      return sum;
    }
    calcTotalFiles(root);

    return root;
  },

  // 确保指定文件的所有父层级目录均已展开
  ensureParentDirsExpanded(filePath) {
    if (!this.expandedDirs) this.expandedDirs = new Set();
    const parts = (filePath || "").split("/").filter(Boolean);
    let acc = "";
    for (let i = 0; i < parts.length - 1; i++) {
      acc = acc ? `${acc}/${parts[i]}` : parts[i];
      this.expandedDirs.add(acc);
    }
  },

  // 全部展开目录树
  expandAllTreeDirs(doRender = true) {
    if (!this.expandedDirs) this.expandedDirs = new Set();
    if (!this.fileTreeRoot) return;
    const addDirs = (node) => {
      if (node.isDirectory && node.path) {
        this.expandedDirs.add(node.path);
      }
      Object.values(node.children || {}).forEach(addDirs);
    };
    addDirs(this.fileTreeRoot);
    if (doRender) {
      this.renderFileTree(this.currentViewingArchiveID, this.browserFiles, this.currentTreeFilter);
    }
  },

  // 全部折叠目录树
  collapseAllTreeDirs() {
    if (!this.expandedDirs) this.expandedDirs = new Set();
    this.expandedDirs.clear();
    if (this.currentViewingFile && this.currentViewingFile.relPath) {
      this.ensureParentDirsExpanded(this.currentViewingFile.relPath);
    }
    this.renderFileTree(this.currentViewingArchiveID, this.browserFiles, this.currentTreeFilter);
  },

  // 点击切换单个目录展开/折叠
  toggleDir(archiveID, dirPath) {
    if (!this.expandedDirs) this.expandedDirs = new Set();
    if (this.expandedDirs.has(dirPath)) {
      this.expandedDirs.delete(dirPath);
    } else {
      this.expandedDirs.add(dirPath);
    }
    this.renderFileTree(archiveID, this.browserFiles, this.currentTreeFilter);
  },

  // 过滤目录树（支持文件名和目录名匹配，匹配项父路径自动展开）
  filterFileTree(query) {
    this.currentTreeFilter = (query || "").trim();
    this.renderFileTree(this.currentViewingArchiveID, this.browserFiles, this.currentTreeFilter);
  },

  // 针对搜索关键字剪枝树结构
  pruneTree(node, query) {
    const q = (query || "").toLowerCase();
    const nameMatches = node.name.toLowerCase().includes(q) || (node.path && node.path.toLowerCase().includes(q));

    if (!node.isDirectory) {
      return nameMatches ? node : null;
    }

    const prunedChildren = {};
    let hasMatchingChild = false;

    Object.entries(node.children).forEach(([key, child]) => {
      const pruned = this.pruneTree(child, query);
      if (pruned) {
        prunedChildren[key] = pruned;
        hasMatchingChild = true;
      }
    });

    if (nameMatches || hasMatchingChild) {
      if (node.path) {
        this.expandedDirs.add(node.path);
      }
      return {
        ...node,
        children: prunedChildren
      };
    }
    return null;
  },

  // 关键字高亮渲染辅助函数 (先精确按正则分段，再独立转义，杜绝破坏 HTML 实体与 XSS 注入)
  highlightMatch(rawText, query) {
    if (!rawText) return "";
    if (!query || !query.trim()) return this.escape(rawText);
    const q = query.trim();
    const reg = new RegExp(this.escapeRegex(q), "gi");
    let result = "";
    let lastIndex = 0;
    let match;
    while ((match = reg.exec(rawText)) !== null) {
      result += this.escape(rawText.substring(lastIndex, match.index));
      result += `<mark class="v-match">${this.escape(match[0])}</mark>`;
      lastIndex = reg.lastIndex;
    }
    result += this.escape(rawText.substring(lastIndex));
    return result;
  },

  // 渲染层级目录树
  renderFileTree(archiveID, files, filterQuery = "") {
    const container = document.getElementById("file-tree-container");
    if (!container) return;
    container.innerHTML = "";

    if (!files || files.length === 0) {
      container.innerHTML = `<div style="padding: 16px; color: var(--text-dim); text-align: center; font-size: 12px;">无文件列表</div>`;
      return;
    }

    if (!this.fileTreeRoot) {
      this.fileTreeRoot = this.buildFileTree(files);
    }

    let displayRoot = this.fileTreeRoot;
    if (filterQuery) {
      displayRoot = this.pruneTree(this.fileTreeRoot, filterQuery);
      if (!displayRoot || Object.keys(displayRoot.children).length === 0) {
        container.innerHTML = `<div style="padding: 16px; color: var(--text-dim); text-align: center; font-size: 12px;">无匹配文件或目录</div>`;
        return;
      }
    }

    const sortedChildren = Object.values(displayRoot.children).sort((a, b) => {
      if (a.isDirectory !== b.isDirectory) {
        return a.isDirectory ? -1 : 1;
      }
      return a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' });
    });

    sortedChildren.forEach(child => {
      const el = this.renderTreeNode(archiveID, child, 0, filterQuery);
      if (el) container.appendChild(el);
    });
  },

  // 递归渲染目录或文件树节点
  renderTreeNode(archiveID, node, depth, filterQuery) {
    if (node.isDirectory) {
      const isExpanded = this.expandedDirs.has(node.path);
      const folderWrapper = document.createElement("div");
      folderWrapper.className = "file-tree-group";

      const row = document.createElement("div");
      row.className = `file-tree-item file-tree-folder ${isExpanded ? 'expanded' : ''}`;
      row.style.paddingLeft = `${8 + depth * 14}px`;

      const arrow = `<span class="tree-arrow">${isExpanded ? '▼' : '▶'}</span>`;
      const icon = `<span class="tree-icon">${isExpanded ? '📂' : '📁'}</span>`;
      const nameHtml = this.highlightMatch(node.name, filterQuery);
      const countBadge = `<span class="tree-badge">${node.totalFiles}</span>`;

      row.innerHTML = `${arrow}${icon}<span class="file-tree-name" title="${this.escape(node.path)}">${nameHtml}</span>${countBadge}`;

      row.addEventListener("click", (e) => {
        e.stopPropagation();
        this.toggleDir(archiveID, node.path);
      });

      folderWrapper.appendChild(row);

      if (isExpanded) {
        const childrenContainer = document.createElement("div");
        childrenContainer.className = "file-tree-children";

        const sortedChildren = Object.values(node.children).sort((a, b) => {
          if (a.isDirectory !== b.isDirectory) {
            return a.isDirectory ? -1 : 1;
          }
          return a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' });
        });

        sortedChildren.forEach(child => {
          const childEl = this.renderTreeNode(archiveID, child, depth + 1, filterQuery);
          if (childEl) {
            childrenContainer.appendChild(childEl);
          }
        });
        folderWrapper.appendChild(childrenContainer);
      }

      return folderWrapper;
    } else {
      const fileRow = document.createElement("div");
      fileRow.className = "file-tree-item file-tree-file";
      fileRow.style.paddingLeft = `${8 + depth * 14}px`;
      if (this.currentViewingFile && this.currentViewingFile.relPath === node.path) {
        fileRow.classList.add("active");
      }
      fileRow.dataset.path = node.path;

      const spacer = `<span class="tree-spacer"></span>`;
      const ext = node.name.split('.').pop().toLowerCase();
      let icon = "📄";
      if (["conf", "cfg", "ini", "yaml", "yml", "json", "toml", "xml"].includes(ext)) {
        icon = "⚙️";
      } else if (["log", "txt", "out", "err"].includes(ext)) {
        icon = "📝";
      } else if (["tar", "gz", "zip", "bz2", "xz"].includes(ext)) {
        icon = "📦";
      }

      const nameHtml = this.highlightMatch(node.name, filterQuery);
      const f = node.file;
      const sizeStr = f && f.size > 0 ? (f.size > 1024 * 1024 ? `${(f.size / (1024 * 1024)).toFixed(1)} MB` : `${(f.size / 1024).toFixed(1)} KB`) : '';
      const sizeBadge = sizeStr ? `<span class="tree-size" style="font-size: 10px; color: var(--text-dim); margin-right: 2px;">${sizeStr}</span>` : '';

      const downloadBtn = f ? `<button class="btn-tree-download" title="下载此文件 (${sizeStr})" onclick="event.stopPropagation(); app.downloadFile('${archiveID}', '${this.escape(node.path)}')">📥</button>` : '';

      fileRow.innerHTML = `${spacer}<span class="tree-icon">${icon}</span><span class="file-tree-name" title="${this.escape(node.path)}">${nameHtml}</span>${sizeBadge}${downloadBtn}`;

      fileRow.addEventListener("click", () => {
        document.querySelectorAll(".file-tree-file").forEach(el => el.classList.remove("active"));
        fileRow.classList.add("active");
        this.loadFileContent(archiveID, node.path, f ? f.size : 0);
      });

      return fileRow;
    }
  },

  // 压缩包内全局搜索
  // 压缩包内全局搜索 (按文件分组展示，支持点击具体文件查看该文件完整检索结果)
  async searchInsideArchive() {
    const kwInput = document.getElementById("archive-search-keyword");
    const keyword = (kwInput ? kwInput.value : "").trim();
    if (!keyword) {
      alert("请输入要检索的关键词");
      return;
    }

    const archiveID = this.currentViewingArchiveID;
    if (!archiveID) return;

    const level = document.getElementById("archive-search-level")?.value || "ALL";
    const isRegex = !!document.getElementById("archive-search-regex")?.checked;
    const caseSensitive = !!document.getElementById("archive-search-case")?.checked;
    const wholeWord = !!document.getElementById("archive-search-whole-word")?.checked;

    const resultsBox = document.getElementById("archive-search-results");
    const summaryBox = document.getElementById("archive-search-summary");
    const summaryText = document.getElementById("archive-search-summary-text");

    resultsBox.innerHTML = '<div style="text-align: center; color: var(--text-dim); padding: 30px 10px; font-size: 12px;">正在全包检索并聚合文件统计...</div>';
    if (summaryBox) summaryBox.style.display = "none";

    try {
      const res = await this.api("/api/search", "POST", {
        archive_id: archiveID,
        keyword,
        level,
        is_regex: isRegex,
        case_sensitive: caseSensitive,
        whole_word: wholeWord,
        context_lines: 1,
        page: 1,
        page_size: 500, // 扩大单次拉取量
      });

      if (!res.ok) {
        throw new Error(await res.text());
      }

      const data = await res.json();
      const hits = data.hits || [];
      const totalHits = data.total_hits || 0;

      // 保存当前包内搜索上下文，方便单文件“加载更多”
      this.archiveSearchContext = {
        archiveID,
        keyword,
        level,
        isRegex,
        caseSensitive,
        wholeWord,
        pageSize: 200,
      };

      // 按文件聚合初次返回的 hits
      const hitsByFile = {};
      hits.forEach(h => {
        if (!hitsByFile[h.file_path]) {
          hitsByFile[h.file_path] = [];
        }
        hitsByFile[h.file_path].push(h);
      });

      // 获取文件概要列表 (优先使用后端聚合的 file_summaries，保底提取 hits)
      let fileSummaries = data.file_summaries || [];
      if (fileSummaries.length === 0) {
        fileSummaries = Object.keys(hitsByFile).map(fp => ({
          file_path: fp,
          total_hits: hitsByFile[fp].length,
          max_level: this.detectHitsMaxLevel(hitsByFile[fp]),
        }));
      }

      if (summaryBox && summaryText) {
        summaryBox.style.display = "flex";
        summaryText.innerText = `在 ${fileSummaries.length} 个文件中匹配到 ${totalHits} 处 (耗时 ${data.cost_ms} ms)`;
      }

      if (fileSummaries.length === 0 || totalHits === 0) {
        resultsBox.innerHTML = '<div style="text-align: center; color: var(--text-dim); padding: 30px 10px; font-size: 12px;">未匹配到符合条件的日志行</div>';
        return;
      }

      resultsBox.innerHTML = "";
      fileSummaries.forEach((fs, idx) => {
        const fileHits = hitsByFile[fs.file_path] || [];
        const groupEl = this.createArchiveFileGroupElement(fs, fileHits, idx === 0);
        resultsBox.appendChild(groupEl);
      });
    } catch (e) {
      resultsBox.innerHTML = `<div style="text-align: center; color: var(--danger); padding: 20px 10px; font-size: 12px;">检索异常: ${this.escape(e.message)}</div>`;
    }
  },

  // 构造单个文件的搜索结果手风琴分组
  createArchiveFileGroupElement(fileSummary, initialHits, defaultExpanded = false) {
    const group = document.createElement("div");
    group.className = "archive-file-group" + (defaultExpanded ? " expanded" : "");
    group.dataset.filePath = fileSummary.file_path;
    group.dataset.totalHits = fileSummary.total_hits;
    group.dataset.loadedHits = initialHits.length;

    const fileName = fileSummary.file_path.split("/").pop();
    const dirPath = fileSummary.file_path.includes("/")
      ? fileSummary.file_path.substring(0, fileSummary.file_path.lastIndexOf("/"))
      : "";

    let levelBadge = "";
    if (fileSummary.max_level === "CRITICAL" || fileSummary.max_level === "FATAL") {
      levelBadge = '<span class="badge badge-danger" style="font-size: 9px; padding: 1px 4px;">CRITICAL</span>';
    } else if (fileSummary.max_level === "ERROR") {
      levelBadge = '<span class="badge badge-danger" style="font-size: 9px; padding: 1px 4px;">ERROR</span>';
    } else if (fileSummary.max_level === "WARN" || fileSummary.max_level === "WARNING") {
      levelBadge = '<span class="badge badge-warning" style="font-size: 9px; padding: 1px 4px;">WARN</span>';
    }

    group.innerHTML = `
      <div class="archive-file-group-header" title="${this.escape(fileSummary.file_path)}">
        <div class="archive-file-group-title">
          <span class="archive-file-group-toggle">▶</span>
          <span style="font-size: 13px;">📄</span>
          <span style="font-weight: 500;">${this.escape(fileName)}</span>
          ${dirPath ? `<span style="color: var(--text-dim); font-size: 11px; margin-left: 2px;">(${this.escape(dirPath)})</span>` : ''}
        </div>
        <div class="archive-file-group-badges">
          ${levelBadge}
          <span class="badge badge-info" style="font-size: 10px; padding: 1px 6px;">${fileSummary.total_hits} 处匹配</span>
        </div>
      </div>
      <div class="archive-file-group-body">
        <div class="archive-file-group-hits"></div>
        <div class="archive-file-group-loadmore" style="display: none;"></div>
      </div>
    `;

    const header = group.querySelector(".archive-file-group-header");
    const bodyHits = group.querySelector(".archive-file-group-hits");
    const loadMoreBtn = group.querySelector(".archive-file-group-loadmore");

    // 渲染已有命中行
    if (initialHits.length > 0) {
      initialHits.forEach(h => {
        bodyHits.appendChild(this.createArchiveHitItem(h));
      });
    }

    // 检查是否需要“加载更多”按钮
    this.updateFileGroupLoadMore(group, fileSummary.total_hits, initialHits.length);

    // 点击文件头部切换展开/折叠，并在展开且无结果时按需拉取
    header.addEventListener("click", async () => {
      const isExpanded = group.classList.toggle("expanded");
      if (isExpanded) {
        const loadedCount = parseInt(group.dataset.loadedHits || "0", 10);
        if (loadedCount === 0 && fileSummary.total_hits > 0) {
          await this.loadFileGroupHits(group, fileSummary.file_path, 1);
        }
      }
    });

    // 点击“加载更多”
    loadMoreBtn.addEventListener("click", async (e) => {
      e.stopPropagation();
      const loadedCount = parseInt(group.dataset.loadedHits || "0", 10);
      const nextPage = Math.floor(loadedCount / this.archiveSearchContext.pageSize) + 1;
      await this.loadFileGroupHits(group, fileSummary.file_path, nextPage);
    });

    return group;
  },

  // 渲染单个搜索命中条目
  createArchiveHitItem(h) {
    const item = document.createElement("div");
    item.className = "archive-hit-item";

    const keyword = this.archiveSearchContext?.keyword || "";
    const caseSensitive = this.archiveSearchContext?.caseSensitive || false;
    const isRegex = this.archiveSearchContext?.isRegex || false;
    const wholeWord = this.archiveSearchContext?.wholeWord || false;

    let highlightedSnippet = this.escape(h.content || "");
    if (keyword) {
      let pattern = isRegex ? keyword : this.escapeRegex(keyword);
      if (wholeWord) {
        pattern = `\\b(?:${pattern})\\b`;
      }
      try {
        const reg = new RegExp(`(${pattern})`, caseSensitive ? "g" : "gi");
        highlightedSnippet = highlightedSnippet.replace(reg, '<mark class="v-match">$1</mark>');
      } catch (e) {}
    }

    const levelBadge = h.level === "ERROR" || h.level === "FATAL" || h.level === "CRITICAL"
      ? '<span class="badge badge-danger" style="font-size: 9px; padding: 1px 4px;">' + h.level + '</span>'
      : (h.level === "WARN" ? '<span class="badge badge-warning" style="font-size: 9px; padding: 1px 4px;">WARN</span>' : '');

    item.innerHTML = `
      <div class="archive-hit-header">
        <span style="font-weight: 500; color: var(--primary);">第 ${h.line_number} 行</span>
        <div style="display: flex; gap: 6px; align-items: center;">
          ${h.timestamp ? `<span style="color: var(--text-dim); font-size: 10px;">${this.escape(h.timestamp)}</span>` : ''}
          ${levelBadge}
        </div>
      </div>
      <div class="archive-hit-snippet" title="${this.escape(h.content)}">${highlightedSnippet}</div>
    `;

    item.addEventListener("click", (e) => {
      e.stopPropagation();
      const archiveID = this.currentViewingArchiveID;
      this.ensureParentDirsExpanded(h.file_path);
      this.renderFileTree(archiveID, this.browserFiles, this.currentTreeFilter);
      this.loadFileContent(archiveID, h.file_path, 0, h.line_number, keyword);
    });

    return item;
  },

  // 按需拉取指定文件的匹配项
  async loadFileGroupHits(group, filePath, page) {
    if (!this.archiveSearchContext) return;
    const bodyHits = group.querySelector(".archive-file-group-hits");
    const loadMoreBtn = group.querySelector(".archive-file-group-loadmore");

    if (page === 1) {
      bodyHits.innerHTML = '<div style="text-align: center; color: var(--text-dim); padding: 15px; font-size: 11px;">正在加载文件匹配...</div>';
    } else {
      loadMoreBtn.innerText = "加载中...";
    }

    try {
      const res = await this.api("/api/search", "POST", {
        archive_id: this.archiveSearchContext.archiveID,
        file_path: filePath,
        keyword: this.archiveSearchContext.keyword,
        level: this.archiveSearchContext.level,
        is_regex: this.archiveSearchContext.isRegex,
        case_sensitive: this.archiveSearchContext.caseSensitive,
        whole_word: this.archiveSearchContext.wholeWord,
        context_lines: 1,
        page: page,
        page_size: this.archiveSearchContext.pageSize,
      });

      if (!res.ok) throw new Error(await res.text());
      const data = await res.json();
      const newHits = data.hits || [];

      if (page === 1) {
        bodyHits.innerHTML = "";
      }

      newHits.forEach(h => {
        bodyHits.appendChild(this.createArchiveHitItem(h));
      });

      const prevCount = page === 1 ? 0 : parseInt(group.dataset.loadedHits || "0", 10);
      const totalLoaded = prevCount + newHits.length;
      group.dataset.loadedHits = totalLoaded;
      group.dataset.totalHits = data.total_hits || group.dataset.totalHits;

      this.updateFileGroupLoadMore(group, parseInt(group.dataset.totalHits, 10), totalLoaded);
    } catch (err) {
      if (page === 1) {
        bodyHits.innerHTML = `<div style="text-align: center; color: var(--danger); padding: 10px; font-size: 11px;">加载失败: ${this.escape(err.message)}</div>`;
      } else {
        loadMoreBtn.innerText = "加载失败，点击重试";
      }
    }
  },

  // 更新“加载更多”按钮状态
  updateFileGroupLoadMore(group, totalHits, loadedHits) {
    const loadMoreBtn = group.querySelector(".archive-file-group-loadmore");
    if (!loadMoreBtn) return;
    if (loadedHits < totalHits) {
      loadMoreBtn.style.display = "block";
      loadMoreBtn.innerText = `⬇️ 加载更多本文件匹配 (已显示 ${loadedHits} / 共 ${totalHits} 条)`;
    } else {
      loadMoreBtn.style.display = "none";
    }
  },

  // 批量展开或折叠全部文件分组
  toggleAllArchiveFileGroups(expand) {
    const groups = document.querySelectorAll(".archive-file-group");
    groups.forEach(g => {
      if (expand) {
        g.classList.add("expanded");
        const loadedCount = parseInt(g.dataset.loadedHits || "0", 10);
        const totalHits = parseInt(g.dataset.totalHits || "0", 10);
        const filePath = g.dataset.filePath;
        if (loadedCount === 0 && totalHits > 0 && filePath) {
          this.loadFileGroupHits(g, filePath, 1);
        }
      } else {
        g.classList.remove("expanded");
      }
    });
  },

  detectHitsMaxLevel(hits) {
    let hasErr = false;
    let hasWarn = false;
    for (const h of hits) {
      const lvl = (h.level || "").toUpperCase();
      if (lvl === "CRITICAL" || lvl === "FATAL") return "CRITICAL";
      if (lvl === "ERROR") hasErr = true;
      if (lvl === "WARN" || lvl === "WARNING") hasWarn = true;
    }
    if (hasErr) return "ERROR";
    if (hasWarn) return "WARN";
    return "INFO";
  },

  // ================= 极速流式日志查看器 (无限下拉触底加载 + DOM滑动窗口防爆内存) =================

  // 加载具体文件内容 (支持跳转至指定行及高亮搜索词)
  async loadFileContent(archiveID, relPath, size = 0, targetLine = 0, highlightKeyword = "", startLine = 1, limit = 500) {
    const isCsvFile = relPath.toLowerCase().endsWith(".csv");
    const btnToggleCsv = document.getElementById("btn-toggle-csv-view");
    const csvWrapper = document.getElementById("csv-viewer-wrapper");
    const txtViewer = document.getElementById("viewer-content");
    const txtSearch = document.getElementById("viewer-search-bar");

    if (isCsvFile) {
      if (btnToggleCsv) {
        btnToggleCsv.style.display = "inline-flex";
        btnToggleCsv.innerHTML = `📄 切换至文本模式`;
        btnToggleCsv.className = "btn btn-secondary btn-sm";
      }
      if (csvWrapper) csvWrapper.style.display = "flex";
      if (txtViewer) txtViewer.style.display = "none";
      if (txtSearch) txtSearch.style.display = "none";
      limit = 0; // 传入 0 表示全量读取 CSV，最高支持 10 万行，避免分页切片截断破坏表格
      startLine = 1;
    } else {
      if (btnToggleCsv) btnToggleCsv.style.display = "none";
      if (csvWrapper) csvWrapper.style.display = "none";
      if (txtViewer) {
        txtViewer.style.display = "flex";
        txtViewer.style.flexDirection = "column";
      }
      if (txtSearch) txtSearch.style.display = "flex";
      this.csvState.active = false;
    }

    if (targetLine > 0) {
      startLine = Math.max(1, targetLine - 50);
      limit = Math.max(500, targetLine - startLine + 100);
      this.viewerTargetLine = targetLine;
    }

    // 若切换至全新文件且未携带搜索高亮，重置搜索输入框、过滤模式和命中集
    const isDifferentFile = !this.currentViewingFile || this.currentViewingFile.archiveID !== archiveID || this.currentViewingFile.relPath !== relPath;
    if (isDifferentFile && !highlightKeyword) {
      this.viewerFileSearchHits = [];
      this.viewerFileSearchIndex = -1;
      this.viewerIsFilterMode = false;
      this.viewerLevelFilter = "ALL";
      document.querySelectorAll(".v-level-pill").forEach(p => {
        p.classList.toggle("active", p.id === "pill-level-all");
      });
      const kwInput = document.getElementById("viewer-search-kw");
      if (kwInput) kwInput.value = "";
      const filterCheckbox = document.getElementById("viewer-search-filter-mode");
      if (filterCheckbox) filterCheckbox.checked = false;
      const counter = document.getElementById("viewer-search-counter");
      if (counter) counter.innerText = "0 / 0";
    }

    this.currentViewingFile = { archiveID, relPath, size };
    this.viewerMatches = [];
    this.viewerMatchIndex = -1;

    // 将当前文件加入或激活在多文件标签栏 (Tabs Bar)
    if (!this.openedTabs) this.openedTabs = [];
    const existingTabIndex = this.openedTabs.findIndex(t => t.archiveID === archiveID && t.relPath === relPath);
    if (existingTabIndex === -1) {
      const fileName = relPath.split("/").pop() || relPath;
      this.openedTabs.push({ archiveID, relPath, size, name: fileName });
    } else if (size > 0 && !this.openedTabs[existingTabIndex].size) {
      this.openedTabs[existingTabIndex].size = size;
    }
    this.renderViewerTabs();

    // 初始化流式与滑动窗口状态 (带 rAF 节流与固定行高加速，放宽上限保障原生流畅度)
    this.viewerStream = {
      loadedLines: [],          // 所有已加载的行纯文本
      baseStartLine: startLine, // loadedLines[0] 对应的实际文件行号
      renderedStartIdx: 0,      // DOM 当前第一个子节点在 loadedLines 中的下标
      topSpacerHeight: 0,       // 顶部被剪枝行的高度占位 (px)
      rowHeight: 22,            // 单行基准行高
      isLoadingMore: false,
      hasMore: false,
      totalLines: 0,
      batchSize: 500,
      maxDomLines: 3000,        // 放宽至 3000 行，99% 日志阅读免剪枝，零白屏、原生丝滑
      pruneThreshold: 500,      // 每次剪枝或恢复的批次大小
    };
    this.currentFileLines = [];

    const viewer = document.getElementById("viewer-content");
    viewer.innerHTML = `
      <div id="v-top-spacer" style="height: 0px; width: 100%; flex-shrink: 0;"></div>
      <div id="v-lines-container" style="display: flex; flex-direction: column; width: 100%;"></div>
      <div id="v-bottom-sentinel" class="v-sentinel">
        <span class="spinner-border spinner-border-sm" style="margin-right: 6px;"></span>正在读取日志文件内容...
      </div>
    `;
    viewer.scrollTop = 0;

    document.getElementById("viewer-filepath").innerText = relPath;
    document.getElementById("viewer-meta").innerText = size > 0 ? `大小: ${(size / 1024).toFixed(1)} KB` : "";

    const statusBadge = document.getElementById("viewer-scroll-status");
    if (statusBadge) {
      statusBadge.style.display = "inline-flex";
      statusBadge.className = "badge badge-info";
      statusBadge.innerText = "流式载入中...";
    }

    const dlBtn = document.getElementById("btn-download-current-file");
    if (dlBtn) {
      const fileName = relPath.split("/").pop() || "log.txt";
      dlBtn.style.display = "inline-flex";
      dlBtn.innerHTML = `📥 下载此文件 (${this.escape(fileName)})`;
    }

    const shareCurrentFileBtn = document.getElementById("btn-share-current-file");
    if (shareCurrentFileBtn) {
      shareCurrentFileBtn.style.display = "inline-flex";
    }

    // 嗅探当前文件是否匹配自定义时序图表解析规则
    this.checkFileChartRule(archiveID, relPath);

    try {
      const res = await this.api(`/api/archives/${archiveID}/file-content?path=${encodeURIComponent(relPath)}&start_line=${startLine}&limit=${limit}`);
      if (!res.ok) {
        const sentinel = document.getElementById("v-bottom-sentinel");
        if (sentinel) sentinel.innerHTML = `<span style="color: var(--danger);">读取文件失败: ${await res.text()}</span>`;
        if (statusBadge) statusBadge.style.display = "none";
        return;
      }
      const data = await res.json();
      const lines = data.lines || [];
      this.viewerStream.loadedLines = lines;
      this.viewerStream.hasMore = !!data.has_more;
      this.currentFileLines = lines;

      // 提取文件总行数
      const fileItem = this.browserFiles ? this.browserFiles.find(f => f.relative_path === relPath) : null;
      this.viewerStream.totalLines = (fileItem && fileItem.line_count > 0) ? fileItem.line_count : (data.total_lines || 0);

      const container = document.getElementById("v-lines-container");
      if (lines.length === 0) {
        const sentinel = document.getElementById("v-bottom-sentinel");
        if (sentinel) sentinel.innerHTML = `<span style="color: var(--text-dim);">该日志文件为空</span>`;
        if (statusBadge) statusBadge.style.display = "none";
        return;
      }

      if (!isCsvFile) {
        const fragment = document.createDocumentFragment();
        for (let i = 0; i < lines.length; i++) {
          const lineNo = this.viewerStream.baseStartLine + i;
          const lineDiv = this.createLineElement(lineNo, lines[i], targetLine);
          fragment.appendChild(lineDiv);
        }
        container.appendChild(fragment);
        if (container.firstElementChild) {
          const sampleH = container.firstElementChild.offsetHeight;
          if (sampleH >= 14 && sampleH <= 48) {
            this.viewerStream.rowHeight = sampleH;
          }
        }
        this.updateViewerStatusUI();
      } else {
        this.initCsvView(lines.join("\n"));
        if (statusBadge) {
          statusBadge.style.display = "inline-flex";
          statusBadge.className = "badge badge-primary";
          statusBadge.innerText = "CSV 表格视图";
        }
        const metaEl = document.getElementById("viewer-meta");
        if (metaEl) {
          const sizeStr = size > 0 ? `大小: ${(size / 1024).toFixed(1)} KB · ` : "";
          metaEl.innerText = `${sizeStr}CSV 表格共 ${this.csvState.rows.length.toLocaleString()} 行记录`;
        }
      }

      // 更新左侧目录树中的高亮选中状态与视口定位
      document.querySelectorAll(".file-tree-file").forEach(el => {
        if (el.dataset.path === relPath) {
          el.classList.add("active");
          el.scrollIntoView({ block: "nearest", behavior: "smooth" });
        } else {
          el.classList.remove("active");
        }
      });

      // 如果指定了目标行，平滑滚动定位并在弹窗过渡完成后再次校准
      if (targetLine > 0) {
        const scrollToTarget = () => {
          const targetEl = document.getElementById(`v-line-${targetLine}`);
          if (targetEl) {
            targetEl.scrollIntoView({ block: "center", behavior: "smooth" });
          }
        };
        setTimeout(scrollToTarget, 60);
        setTimeout(scrollToTarget, 250);
      }

      // 如果有指定的高亮关键词，自动填充至文件内搜索栏并触发匹配
      if (highlightKeyword) {
        const searchInput = document.getElementById("viewer-search-kw");
        if (searchInput && searchInput.value !== highlightKeyword) {
          searchInput.value = highlightKeyword;
          this.onViewerSearchInput();
        } else if (searchInput && searchInput.value === highlightKeyword) {
          const isCase = !!document.getElementById("viewer-search-case")?.checked;
          const isRegex = !!document.getElementById("viewer-search-regex")?.checked;
          const isWholeWord = !!document.getElementById("viewer-search-whole-word")?.checked;
          this.applyViewerSearchHighlights(highlightKeyword, isCase, isRegex, isWholeWord);
          if (targetLine > 0) {
            const targetEl = document.getElementById(`v-line-${targetLine}`);
            if (targetEl) {
              const markEl = targetEl.querySelector("mark.v-match");
              if (markEl) markEl.classList.add("v-match-active");
            }
          }
        }
      }
    } catch (e) {
      const sentinel = document.getElementById("v-bottom-sentinel");
      if (sentinel) sentinel.innerHTML = `<span style="color: var(--danger);">读取异常: ${this.escape(e.message)}</span>`;
      if (statusBadge) statusBadge.style.display = "none";
    }
  },

  // 创建单行 DOM 节点
  createLineElement(lineNo, text, highlightLine = 0) {
    const lineDiv = document.createElement("div");
    lineDiv.className = "v-line";
    lineDiv.id = `v-line-${lineNo}`;
    lineDiv.dataset.line = lineNo;
    if (highlightLine > 0 && lineNo === highlightLine) {
      lineDiv.classList.add("v-line-highlight");
    }

    // 智能识别日志级别并添加专属样式与左侧彩色装订边框 (全面支持分布式存储系统的各种错误级别标识)
    const upper = text.toUpperCase();
    if (upper.includes("ERROR") || upper.includes("FATAL") || upper.includes("CRIT") || upper.includes("ERR") || upper.includes("PANIC") || upper.includes("EMERG") || upper.includes("FAIL")) {
      lineDiv.classList.add("v-level-error");
    } else if (upper.includes("WARN")) {
      lineDiv.classList.add("v-level-warn");
    } else if (upper.includes("INFO")) {
      lineDiv.classList.add("v-level-info");
    }

    let textHtml = this.escape(text);
    if (!this.viewerIsFilterMode) {
      const searchInput = document.getElementById("viewer-search-kw");
      const keyword = (searchInput ? searchInput.value : "").trim();
      if (keyword) {
        const isCase = !!document.getElementById("viewer-search-case")?.checked;
        const isRegex = !!document.getElementById("viewer-search-regex")?.checked;
        try {
          const pattern = isRegex ? keyword : this.escapeRegex(keyword);
          const reg = new RegExp(`(${pattern})`, isCase ? "g" : "gi");
          textHtml = textHtml.replace(reg, '<mark class="v-match">$1</mark>');
        } catch (e) {}
      }
    }

    lineDiv.innerHTML = `<span class="v-line-no" onclick="app.onLineNumberClick(event, ${lineNo})" title="点击复制当前行内容">${lineNo}</span><span class="v-line-text">${textHtml}</span>`;
    return lineDiv;
  },

  // 更新查看器状态栏信息（已载入行数统计与触底流式状态）
  updateViewerStatusUI() {
    if (!this.viewerStream) return;
    const { baseStartLine, loadedLines, hasMore, totalLines, renderedStartIdx } = this.viewerStream;
    const container = document.getElementById("v-lines-container");
    const domCount = container ? container.children.length : 0;
    const startNo = baseStartLine + renderedStartIdx;
    const endNo = domCount > 0 ? (startNo + domCount - 1) : startNo;
    const totalLoaded = loadedLines.length;

    const totalStr = totalLines > 0 ? ` (共 ${totalLines.toLocaleString()} 行)` : '';
    const metaEl = document.getElementById("viewer-meta");
    if (metaEl) {
      metaEl.innerText = `已载入 ${totalLoaded.toLocaleString()} 行 · 视口第 ${startNo.toLocaleString()} ~ ${endNo.toLocaleString()} 行${totalStr}`;
    }

    const statusBadge = document.getElementById("viewer-scroll-status");
    const sentinel = document.getElementById("v-bottom-sentinel");

    if (!hasMore) {
      if (statusBadge) {
        statusBadge.style.display = "inline-flex";
        statusBadge.className = "badge badge-success";
        statusBadge.innerText = "已加载全部内容";
      }
      if (sentinel) {
        sentinel.innerHTML = `<span style="color: var(--text-dim); font-size: 11px;">✔ 已到达尾部，全部日志已就绪 (共 ${totalLoaded.toLocaleString()} 行)</span>`;
      }
    } else {
      if (statusBadge) {
        statusBadge.style.display = "inline-flex";
        statusBadge.className = "badge badge-primary";
        statusBadge.innerText = "下拉自动加载更多";
      }
      if (sentinel) {
        sentinel.innerHTML = `<span style="color: var(--text-muted); font-size: 11px;">⬇ 下拉至尾部自动加载更多日志...</span>`;
      }
    }
  },

  // 滚动事件：requestAnimationFrame 节流调度驱动触底自动加载 + 滑动窗口剪枝恢复
  onViewerScroll() {
    if (this._viewerScrollTicking) return;
    this._viewerScrollTicking = true;
    requestAnimationFrame(() => {
      this._viewerScrollTicking = false;
      this.handleViewerScroll();
    });
  },

  handleViewerScroll() {
    const viewer = document.getElementById("viewer-content");
    if (!viewer || !this.viewerStream || !this.currentViewingFile) return;

    const { scrollTop, clientHeight, scrollHeight } = viewer;

    // 1. 触底检测与自动拉取下一批日志
    if (scrollHeight - (scrollTop + clientHeight) < 400) {
      if (!this.viewerStream.isLoadingMore && this.viewerStream.hasMore) {
        this.loadNextBatchLines();
      }
    }

    // 2. 向下滚动过多时的 DOM 剪枝（软上限 3000 行，保留视口充足上下文）
    const container = document.getElementById("v-lines-container");
    if (container && container.children.length > this.viewerStream.maxDomLines) {
      this.pruneTopDomLines();
    }

    // 3. 向上滚动接近顶部或滚入占位区时的 DOM 恢复 (解决原绝对 scrollTop < 250 导致的向上滚动大片空白)
    const distFromRenderedTop = scrollTop - this.viewerStream.topSpacerHeight;
    if (distFromRenderedTop < 600 && this.viewerStream.renderedStartIdx > 0) {
      this.restoreTopDomLines();
    }
  },

  // 加载下一批日志行
  async loadNextBatchLines() {
    if (!this.viewerStream || this.viewerStream.isLoadingMore || !this.viewerStream.hasMore) return;
    this.viewerStream.isLoadingMore = true;

    const sentinel = document.getElementById("v-bottom-sentinel");
    if (sentinel) {
      sentinel.innerHTML = `<span class="spinner-border spinner-border-sm" style="margin-right: 6px;"></span>正在自动加载更多日志...`;
    }

    const nextStartLine = this.viewerStream.baseStartLine + this.viewerStream.loadedLines.length;
    const limit = this.viewerStream.batchSize;

    try {
      const res = await this.api(`/api/archives/${this.currentViewingFile.archiveID}/file-content?path=${encodeURIComponent(this.currentViewingFile.relPath)}&start_line=${nextStartLine}&limit=${limit}`);
      if (!res.ok) {
        if (sentinel) sentinel.innerHTML = `<span style="color: var(--danger);">加载失败: ${await res.text()}</span>`;
        return;
      }
      const data = await res.json();
      const newLines = data.lines || [];
      this.viewerStream.hasMore = !!data.has_more;

      if (newLines.length > 0) {
        const container = document.getElementById("v-lines-container");
        const fragment = document.createDocumentFragment();

        for (let i = 0; i < newLines.length; i++) {
          const lineNo = nextStartLine + i;
          const lineDiv = this.createLineElement(lineNo, newLines[i], 0);
          fragment.appendChild(lineDiv);
        }
        container.appendChild(fragment);

        this.viewerStream.loadedLines = this.viewerStream.loadedLines.concat(newLines);
        this.currentFileLines = this.viewerStream.loadedLines;

        // 剪枝检查
        if (container.children.length > this.viewerStream.maxDomLines) {
          this.pruneTopDomLines();
        }

        this.updateViewerStatusUI();

        // 若有活跃搜索词，更新高亮
        if (document.getElementById("viewer-search-kw")?.value) {
          this.onViewerSearchInput();
        }
      } else {
        this.viewerStream.hasMore = false;
        this.updateViewerStatusUI();
      }
    } catch (e) {
      if (sentinel) sentinel.innerHTML = `<span style="color: var(--danger);">自动加载异常: ${this.escape(e.message)}</span>`;
    } finally {
      this.viewerStream.isLoadingMore = false;
    }
  },

  // 剪除顶部多余 DOM 节点并增加占位垫片高度 (保留视口充分上下文)
  pruneTopDomLines() {
    const container = document.getElementById("v-lines-container");
    const topSpacer = document.getElementById("v-top-spacer");
    const viewer = document.getElementById("viewer-content");
    if (!container || !topSpacer || !viewer) return;

    const pruneCount = Math.min(this.viewerStream.pruneThreshold, container.children.length - 1500);
    if (pruneCount <= 0) return;

    const rowH = this.viewerStream.rowHeight || 22;
    const removedHeight = pruneCount * rowH;

    for (let i = 0; i < pruneCount; i++) {
      container.removeChild(container.firstChild);
    }

    this.viewerStream.renderedStartIdx += pruneCount;
    this.viewerStream.topSpacerHeight += removedHeight;
    topSpacer.style.height = `${this.viewerStream.topSpacerHeight}px`;

    this.updateViewerStatusUI();
  },

  // 向上滚动时平滑或快速恢复顶部剪除的 DOM 节点 (彻底根除空白)
  restoreTopDomLines() {
    const container = document.getElementById("v-lines-container");
    const topSpacer = document.getElementById("v-top-spacer");
    const viewer = document.getElementById("viewer-content");
    if (!container || !topSpacer || !viewer || this.viewerStream.renderedStartIdx <= 0) return;

    const rowH = this.viewerStream.rowHeight || 22;
    const currentScrollTop = viewer.scrollTop;
    const spacerHeight = this.viewerStream.topSpacerHeight;

    // 若用户直接拖动滚动条越过 spacer 边界深入上方（scrollTop 远小于 spacerHeight）
    if (currentScrollTop < spacerHeight - 100) {
      const targetIdx = Math.max(0, Math.floor(currentScrollTop / rowH));
      const restoreCount = this.viewerStream.renderedStartIdx - targetIdx;
      if (restoreCount > 0) {
        const newStartIdx = targetIdx;
        const fragment = document.createDocumentFragment();
        for (let i = 0; i < restoreCount; i++) {
          const idx = newStartIdx + i;
          const lineNo = this.viewerStream.baseStartLine + idx;
          const text = this.viewerStream.loadedLines[idx];
          const lineDiv = this.createLineElement(lineNo, text, 0);
          fragment.appendChild(lineDiv);
        }
        container.insertBefore(fragment, container.firstChild);
        this.viewerStream.renderedStartIdx = newStartIdx;
        this.viewerStream.topSpacerHeight = Math.max(0, newStartIdx * rowH);
        topSpacer.style.height = `${this.viewerStream.topSpacerHeight}px`;
        this.updateViewerStatusUI();
      }
      return;
    }

    // 平滑向上滚动恢复：按批次将上一批行插回顶部
    const restoreCount = Math.min(this.viewerStream.pruneThreshold, this.viewerStream.renderedStartIdx);
    if (restoreCount <= 0) return;

    const newStartIdx = this.viewerStream.renderedStartIdx - restoreCount;
    const fragment = document.createDocumentFragment();

    for (let i = 0; i < restoreCount; i++) {
      const idx = newStartIdx + i;
      const lineNo = this.viewerStream.baseStartLine + idx;
      const text = this.viewerStream.loadedLines[idx];
      const lineDiv = this.createLineElement(lineNo, text, 0);
      fragment.appendChild(lineDiv);
    }

    container.insertBefore(fragment, container.firstChild);

    const restoredHeight = restoreCount * rowH;
    this.viewerStream.renderedStartIdx = newStartIdx;
    this.viewerStream.topSpacerHeight = Math.max(0, this.viewerStream.topSpacerHeight - restoredHeight);
    topSpacer.style.height = `${this.viewerStream.topSpacerHeight}px`;

    // 补偿滚动高度，视觉上无任何闪烁跳跃
    viewer.scrollTop = currentScrollTop + restoredHeight;

    this.updateViewerStatusUI();
  },

  // ================= 文件内搜索 (全文件后端检索与过滤模式) =================

  onViewerSearchInput() {
    clearTimeout(this.viewerSearchDebounceTimer);
    const input = document.getElementById("viewer-search-kw");
    const keyword = (input ? input.value : "").trim();
    const isCase = !!document.getElementById("viewer-search-case")?.checked;
    const isRegex = !!document.getElementById("viewer-search-regex")?.checked;
    const isWholeWord = !!document.getElementById("viewer-search-whole-word")?.checked;
    const isFilter = !!document.getElementById("viewer-search-filter-mode")?.checked;
    const counter = document.getElementById("viewer-search-counter");

    if (!keyword) {
      this.viewerFileSearchHits = [];
      this.viewerFileSearchIndex = -1;
      if (counter) counter.innerText = "0 / 0";
      this.clearViewerDOMHighlights();

      if (isFilter) {
        const viewer = document.getElementById("viewer-content");
        if (viewer) {
          viewer.innerHTML = `
            <div style="text-align: center; color: var(--text-dim); padding: 50px 20px; font-size: 13px;">
              🔍 过滤模式已开启，请在上方输入搜索关键词以筛选日志行
            </div>
          `;
        }
      } else if (this.viewerIsFilterMode) {
        this.viewerIsFilterMode = false;
        if (this.currentViewingFile) {
          this.loadFileContent(this.currentViewingFile.archiveID, this.currentViewingFile.relPath, this.currentViewingFile.size);
        }
      }
      return;
    }

    if (counter) {
      counter.innerHTML = `<span class="spinner-border spinner-border-sm" style="width: 10px; height: 10px; border-width: 1.5px;"></span> 全文搜...`;
    }

    this.viewerSearchDebounceTimer = setTimeout(() => {
      this.executeViewerFileSearch(keyword, isCase, isRegex, isWholeWord, isFilter);
    }, 300);
  },

  async executeViewerFileSearch(keyword, isCase, isRegex, isWholeWord, isFilter, levelFilter = "") {
    if (!this.currentViewingFile) return;
    const counter = document.getElementById("viewer-search-counter");

    if (this.viewerSearchAbortCtrl) {
      this.viewerSearchAbortCtrl.abort();
    }
    this.viewerSearchAbortCtrl = new AbortController();

    const lvl = levelFilter || this.viewerLevelFilter || "ALL";

    try {
      const payload = {
        archive_id: this.currentViewingFile.archiveID,
        file_path: this.currentViewingFile.relPath,
        keyword: keyword || "",
        level: (lvl && lvl !== "ALL") ? lvl : "ALL",
        is_regex: isRegex,
        case_sensitive: isCase,
        whole_word: isWholeWord,
        page: 1,
        page_size: 1000,
        context_lines: 0
      };

      const res = await this.api("/api/search", "POST", payload, { signal: this.viewerSearchAbortCtrl.signal });
      if (!res.ok) {
        if (counter) counter.innerText = "搜索失败";
        return;
      }
      const data = await res.json();
      this.viewerFileSearchHits = data.hits || [];
      this.viewerIsFilterMode = isFilter;

      if (this.viewerFileSearchHits.length === 0) {
        this.viewerFileSearchIndex = -1;
        if (counter) counter.innerText = "0 / 0";
        this.clearViewerDOMHighlights();

        if (isFilter) {
          const viewer = document.getElementById("viewer-content");
          if (viewer) {
            const desc = keyword ? `包含 “${this.escape(keyword)}”` : `级别为 ${this.escape(lvl)}`;
            viewer.innerHTML = `
              <div style="text-align: center; color: var(--text-dim); padding: 50px 20px; font-size: 13px;">
                🔍 全文件未匹配到任何 ${desc} 的日志行
              </div>
            `;
          }
        }
        return;
      }

      // 确定首选激活的命中项
      let activeIndex = 0;
      if (this.viewerTargetLine > 0) {
        const foundIdx = this.viewerFileSearchHits.findIndex(h => h.line_number >= this.viewerTargetLine);
        if (foundIdx !== -1) {
          activeIndex = foundIdx;
        }
        this.viewerTargetLine = 0;
      } else if (!isFilter && this.viewerStream) {
        // 常规连续模式下，优先定位到当前视口可见区域或紧随其后的第一个匹配项
        const currentTopLine = this.viewerStream.baseStartLine + (this.viewerStream.renderedStartIdx || 0);
        const nextHitIdx = this.viewerFileSearchHits.findIndex(h => h.line_number >= currentTopLine);
        if (nextHitIdx !== -1) {
          activeIndex = nextHitIdx;
        }
      }
      this.viewerFileSearchIndex = activeIndex;

      const totalDisplay = (data.total > this.viewerFileSearchHits.length || this.viewerFileSearchHits.length >= 1000)
        ? `${this.viewerFileSearchHits.length}+`
        : `${this.viewerFileSearchHits.length}`;

      if (counter) {
        counter.innerText = `${activeIndex + 1} / ${totalDisplay}`;
      }

      if (isFilter) {
        // 过滤模式：仅显示包含关键字的日志
        this.renderViewerFilteredLines(keyword, isCase, isRegex, isWholeWord);
      } else {
        // 常规模式：高亮当前 DOM 视口中的匹配词，并平滑跳转至匹配行
        this.applyViewerSearchHighlights(keyword, isCase, isRegex, isWholeWord);
        const matchLine = this.viewerFileSearchHits[activeIndex].line_number;
        this.jumpToMatchLine(matchLine, keyword);
      }
    } catch (e) {
      if (e.name === 'AbortError') return;
      if (counter) counter.innerText = "搜索异常";
    }
  },

  onViewerFilterModeChange() {
    const isFilter = !!document.getElementById("viewer-search-filter-mode")?.checked;
    const input = document.getElementById("viewer-search-kw");
    const keyword = (input ? input.value : "").trim();
    const isCase = !!document.getElementById("viewer-search-case")?.checked;
    const isRegex = !!document.getElementById("viewer-search-regex")?.checked;
    const isWholeWord = !!document.getElementById("viewer-search-whole-word")?.checked;

    this.viewerIsFilterMode = isFilter;

    if (isFilter) {
      if (keyword || (this.viewerLevelFilter && this.viewerLevelFilter !== "ALL")) {
        this.executeViewerFileSearch(keyword, isCase, isRegex, isWholeWord, true, this.viewerLevelFilter);
      } else {
        const viewer = document.getElementById("viewer-content");
        if (viewer) {
          viewer.innerHTML = `
            <div style="text-align: center; color: var(--text-dim); padding: 50px 20px; font-size: 13px;">
              🔍 过滤模式已开启，请在上方输入搜索关键词或点击上方级别药丸以筛选日志行
            </div>
          `;
        }
      }
    } else {
      // 取消过滤模式：恢复常规连续滚动日志视图
      this.viewerLevelFilter = "ALL";
      document.querySelectorAll(".v-level-pill").forEach(p => {
        p.classList.toggle("active", p.id === "pill-level-all");
      });
      let jumpLine = 1;
      if (this.viewerFileSearchHits && this.viewerFileSearchIndex >= 0 && this.viewerFileSearchIndex < this.viewerFileSearchHits.length) {
        jumpLine = this.viewerFileSearchHits[this.viewerFileSearchIndex].line_number;
      }
      if (this.currentViewingFile) {
        this.loadFileContent(this.currentViewingFile.archiveID, this.currentViewingFile.relPath, this.currentViewingFile.size, jumpLine, keyword);
      }
    }
  },

  renderViewerFilteredLines(keyword, isCase, isRegex, isWholeWord) {
    const viewer = document.getElementById("viewer-content");
    if (!viewer) return;

    const hits = this.viewerFileSearchHits || [];
    const currentLvl = this.viewerLevelFilter || "ALL";

    if (hits.length === 0) {
      const desc = keyword ? `包含 “<strong>${this.escape(keyword)}</strong>”` : `级别为 <strong>${this.escape(currentLvl)}</strong>`;
      viewer.innerHTML = `
        <div style="text-align: center; color: var(--text-dim); padding: 50px 20px; font-size: 13px;">
          🔍 全文件未匹配到任何 ${desc} 的日志行
        </div>
      `;
      return;
    }

    let reg = null;
    if (keyword) {
      try {
        let pattern = isRegex ? keyword : this.escapeRegex(keyword);
        if (isWholeWord) {
          pattern = `\\b(?:${pattern})\\b`;
        }
        reg = new RegExp(`(${pattern})`, isCase ? "g" : "gi");
      } catch (e) {
        reg = null;
      }
    }

    const totalDisplay = (hits.length >= 1000) ? `${hits.length}+` : `${hits.length}`;
    let filterTip = "";
    if (keyword && currentLvl !== "ALL") {
      filterTip = `级别为 ${this.escape(currentLvl)} 且包含 “${this.escape(keyword)}”`;
    } else if (keyword) {
      filterTip = `包含 “${this.escape(keyword)}”`;
    } else if (currentLvl !== "ALL") {
      filterTip = `级别为 ${this.escape(currentLvl)}`;
    } else {
      filterTip = "全部";
    }

    let html = `
      <div class="v-filter-header">
        <span style="color: var(--primary); font-weight: 600;">
          ✨ 过滤模式生效中（${filterTip}）：全文件共匹配到 <strong>${totalDisplay}</strong> 行日志
        </span>
        <span style="color: var(--text-dim); font-size: 11px;">
          点击行号可快速复制，点击右侧「🔍 上下文」可返回连续视图查看前后日志
        </span>
      </div>
      <div id="v-filtered-lines-container" style="display: flex; flex-direction: column; width: 100%;">
    `;

    hits.forEach((h, idx) => {
      let replacedText = this.escape(h.content);
      if (reg) {
        reg.lastIndex = 0;
        replacedText = replacedText.replace(reg, '<mark class="v-match">$1</mark>');
      }
      const isCurrentActive = (idx === this.viewerFileSearchIndex);
      let levelClass = "";
      const upperContent = (h.content || "").toUpperCase();
      if (upperContent.includes("ERROR") || upperContent.includes("FATAL") || upperContent.includes("PANIC") || upperContent.includes("ERR") || upperContent.includes("CRIT") || upperContent.includes("EMERG") || upperContent.includes("FAIL")) {
        levelClass = "v-level-error";
      } else if (upperContent.includes("WARN")) {
        levelClass = "v-level-warn";
      } else if (upperContent.includes("INFO")) {
        levelClass = "v-level-info";
      }

      html += `
        <div class="v-line ${levelClass} ${isCurrentActive ? 'v-line-highlight' : ''}" id="v-filter-line-${h.line_number}" data-line="${h.line_number}" onclick="app.selectFilteredLine(${idx})">
          <span class="v-line-no" onclick="event.stopPropagation(); app.onLineNumberClick(event, ${h.line_number})" title="点击复制行号">${h.line_number}</span>
          <span class="v-line-text">${replacedText}</span>
          <span class="v-filter-ctx-btn" onclick="event.stopPropagation(); app.exitFilterAndJumpToLine(${h.line_number})" title="退出过滤模式并在连续日志中定位到此行">🔍 上下文</span>
        </div>
      `;
    });

    html += `</div>`;
    viewer.innerHTML = html;

    // 视口平滑定位到当前激活行
    if (this.viewerFileSearchIndex >= 0 && this.viewerFileSearchIndex < hits.length) {
      const activeLineNo = hits[this.viewerFileSearchIndex].line_number;
      const activeEl = document.getElementById(`v-filter-line-${activeLineNo}`);
      if (activeEl) {
        activeEl.scrollIntoView({ block: "center", behavior: "smooth" });
      }
    }
  },

  selectFilteredLine(idx) {
    if (!this.viewerFileSearchHits || idx < 0 || idx >= this.viewerFileSearchHits.length) return;
    this.viewerFileSearchIndex = idx;
    const counter = document.getElementById("viewer-search-counter");
    if (counter) {
      const isCapped = this.viewerFileSearchHits.length >= 1000;
      counter.innerText = `${idx + 1} / ${this.viewerFileSearchHits.length}${isCapped ? '+' : ''}`;
    }

    document.querySelectorAll("#viewer-content .v-line.v-line-highlight").forEach(el => el.classList.remove("v-line-highlight"));
    const lineNo = this.viewerFileSearchHits[idx].line_number;
    const targetEl = document.getElementById(`v-filter-line-${lineNo}`);
    if (targetEl) {
      targetEl.classList.add("v-line-highlight");
    }
  },

  exitFilterAndJumpToLine(lineNo) {
    const filterCheckbox = document.getElementById("viewer-search-filter-mode");
    if (filterCheckbox) filterCheckbox.checked = false;
    this.viewerIsFilterMode = false;
    this.viewerLevelFilter = "ALL";
    document.querySelectorAll(".v-level-pill").forEach(p => {
      p.classList.toggle("active", p.id === "pill-level-all");
    });

    const input = document.getElementById("viewer-search-kw");
    const keyword = (input ? input.value : "").trim();

    if (this.currentViewingFile) {
      this.loadFileContent(this.currentViewingFile.archiveID, this.currentViewingFile.relPath, this.currentViewingFile.size, lineNo, keyword);
    }
  },

  viewerSearchNext() {
    if (!this.viewerFileSearchHits || this.viewerFileSearchHits.length === 0) return;
    this.viewerFileSearchIndex = (this.viewerFileSearchIndex + 1) % this.viewerFileSearchHits.length;
    this.focusCurrentSearchHit();
  },

  viewerSearchPrev() {
    if (!this.viewerFileSearchHits || this.viewerFileSearchHits.length === 0) return;
    this.viewerFileSearchIndex = (this.viewerFileSearchIndex - 1 + this.viewerFileSearchHits.length) % this.viewerFileSearchHits.length;
    this.focusCurrentSearchHit();
  },

  focusCurrentSearchHit() {
    const hits = this.viewerFileSearchHits;
    const idx = this.viewerFileSearchIndex;
    if (!hits || idx < 0 || idx >= hits.length) return;

    const counter = document.getElementById("viewer-search-counter");
    if (counter) {
      const isCapped = hits.length >= 1000;
      counter.innerText = `${idx + 1} / ${hits.length}${isCapped ? '+' : ''}`;
    }

    const targetLine = hits[idx].line_number;
    const input = document.getElementById("viewer-search-kw");
    const keyword = (input ? input.value : "").trim();

    if (this.viewerIsFilterMode) {
      document.querySelectorAll("#viewer-content .v-line.v-line-highlight").forEach(el => el.classList.remove("v-line-highlight"));
      const targetEl = document.getElementById(`v-filter-line-${targetLine}`);
      if (targetEl) {
        targetEl.classList.add("v-line-highlight");
        targetEl.scrollIntoView({ block: "center", behavior: "smooth" });
      }
    } else {
      this.jumpToMatchLine(targetLine, keyword);
    }
  },

  jumpToMatchLine(targetLine, keyword) {
    const targetEl = document.getElementById(`v-line-${targetLine}`);
    if (targetEl) {
      document.querySelectorAll("#v-lines-container .v-line.v-line-highlight").forEach(el => el.classList.remove("v-line-highlight"));
      targetEl.classList.add("v-line-highlight");
      targetEl.scrollIntoView({ block: "center", behavior: "smooth" });

      // 激活其内部匹配标记
      document.querySelectorAll("#v-lines-container mark.v-match.v-match-active").forEach(m => m.classList.remove("v-match-active"));
      const markEl = targetEl.querySelector("mark.v-match");
      if (markEl) {
        markEl.classList.add("v-match-active");
      }
    } else if (this.currentViewingFile) {
      // 目标行未在当前视口中（如在第几万行），从服务端载入以该行为中心的新窗口
      this.loadFileContent(this.currentViewingFile.archiveID, this.currentViewingFile.relPath, this.currentViewingFile.size, targetLine, keyword);
    }
  },

  clearViewerDOMHighlights() {
    const lines = document.querySelectorAll("#v-lines-container .v-line");
    lines.forEach((lineEl) => {
      lineEl.classList.remove("v-line-highlight");
      const lineNo = parseInt(lineEl.dataset.line, 10);
      const textSpan = lineEl.querySelector(".v-line-text");
      if (textSpan && this.viewerStream) {
        const rawIdx = lineNo - this.viewerStream.baseStartLine;
        if (rawIdx >= 0 && this.viewerStream.loadedLines[rawIdx] !== undefined) {
          textSpan.innerText = this.viewerStream.loadedLines[rawIdx];
        }
      }
    });
  },

  applyViewerSearchHighlights(keyword, isCase, isRegex, isWholeWord) {
    this.clearViewerDOMHighlights();
    if (!keyword) return;

    let reg;
    try {
      let pattern = isRegex ? keyword : this.escapeRegex(keyword);
      if (isWholeWord) {
        pattern = `\\b(?:${pattern})\\b`;
      }
      reg = new RegExp(`(${pattern})`, isCase ? "g" : "gi");
    } catch (e) {
      return;
    }

    const lines = document.querySelectorAll("#v-lines-container .v-line");
    lines.forEach((lineEl) => {
      const lineNo = parseInt(lineEl.dataset.line, 10);
      const rawIdx = lineNo - this.viewerStream.baseStartLine;
      const raw = this.viewerStream ? this.viewerStream.loadedLines[rawIdx] : null;
      if (!raw || !reg.test(raw)) return;
      reg.lastIndex = 0;

      const textSpan = lineEl.querySelector(".v-line-text");
      if (!textSpan) return;

      const replaced = this.escape(raw).replace(reg, (match) => {
        return `<mark class="v-match">${match}</mark>`;
      });
      textSpan.innerHTML = replaced;
    });
  },

  onViewerSearchKeydown(event) {
    if (event.key === "Enter") {
      event.preventDefault();
      if (event.shiftKey) {
        this.viewerSearchPrev();
      } else {
        this.viewerSearchNext();
      }
    }
  },

  jumpToLineNo() {
    const input = document.getElementById("viewer-jump-lineno");
    const lineNo = parseInt(input ? input.value : "", 10);
    if (!lineNo || lineNo < 1) return;

    const targetEl = document.getElementById(`v-line-${lineNo}`);
    if (targetEl) {
      document.querySelectorAll(".v-line.v-line-highlight").forEach(el => el.classList.remove("v-line-highlight"));
      targetEl.classList.add("v-line-highlight");
      targetEl.scrollIntoView({ block: "center", behavior: "smooth" });
    } else if (this.currentViewingFile) {
      // 若当前行未在已渲染视口中，从服务端加载以该行为中心的新窗口
      this.loadFileContent(this.currentViewingFile.archiveID, this.currentViewingFile.relPath, 0, lineNo, "");
    }
  },

  // 跨页面或从搜索结果中打开日志查看器并直达指定行
  async openViewerAndJump(archiveID, relPath, lineNo, keyword = "") {
    await this.viewFiles(archiveID);
    this.ensureParentDirsExpanded(relPath);
    this.renderFileTree(archiveID, this.browserFiles, this.currentTreeFilter);
    this.loadFileContent(archiveID, relPath, 0, lineNo, keyword);
  },

  // 下载指定归档包内的具体日志文件
  downloadFile(archiveID, relPath) {
    if (!archiveID || !relPath) return;
    const tokenParam = this.token ? `&token=${encodeURIComponent(this.token)}` : '';
    const url = `/api/archives/${archiveID}/download-file?path=${encodeURIComponent(relPath)}${tokenParam}`;
    const a = document.createElement("a");
    a.href = url;
    a.download = relPath.split("/").pop() || "log_file";
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
  },

  // 下载原始日志归档压缩包
  downloadArchive(archiveID) {
    if (!archiveID) return;
    const tokenParam = this.token ? `?token=${encodeURIComponent(this.token)}` : '';
    const url = `/api/archives/${archiveID}/download${tokenParam}`;
    const a = document.createElement("a");
    a.href = url;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
  },

  downloadCurrentViewingFile() {
    if (this.currentViewingFile) {
      this.downloadFile(this.currentViewingFile.archiveID, this.currentViewingFile.relPath);
    }
  },

  downloadCurrentArchive() {
    if (this.currentViewingArchiveID) {
      this.downloadArchive(this.currentViewingArchiveID);
    }
  },

  // ================= CSV 结构化数据表格浏览、筛选与排序 =================

  // 工业级高容错 CSV / TSV 状态机解析器
  // 特性支持：
  // 1. 自动智能嗅探识别字段分隔符 (逗号, 分号, 制表符, 竖线)
  // 2. 移除 UTF-8 BOM (\uFEFF)
  // 3. RFC 4180 标准转义 ("") 与常见反斜杠转义 (\", \\)
  // 4. 字段内包含孤立/非首字符引号时（如 24" 屏幕、未加引的文字引号）作为字面文本处理，坚决不误入引用模式
  // 5. 跨行引号失控保护 (Runaway Quote Guard)，防止单行未闭合引号串联破坏后续上千行数据
  // 6. 表头自适应检测与所有数据行列数自动对齐补齐
  // 7. 支持增量追加模式 (isAppend: true)，联动大文件流式翻页不丢失首行数据
  parseCSV(text, options = {}) {
    if (!text || !text.trim()) return { headers: [], rows: [], delimiter: options.delimiter || "," };

    // 移除 UTF-8 BOM (\uFEFF)
    if (text.charCodeAt(0) === 0xFEFF) {
      text = text.slice(1);
    }

    // 1. 智能嗅探字段分隔符
    let delimiter = options.delimiter;
    if (!delimiter) {
      const sampleLines = text.split(/\r?\n/).slice(0, 10).filter(l => l.trim().length > 0);
      const candidates = [",", "\t", ";", "|"];
      let bestDelim = ",";
      let maxConsistency = -1;

      for (const d of candidates) {
        const counts = sampleLines.map(line => {
          let count = 0;
          let inQ = false;
          for (let j = 0; j < line.length; j++) {
            if (line[j] === '"') inQ = !inQ;
            else if (!inQ && line[j] === d) count++;
          }
          return count;
        });
        if (counts.length > 0 && counts[0] > 0) {
          const allSame = counts.every(c => c === counts[0]);
          if (allSame && counts[0] > maxConsistency) {
            maxConsistency = counts[0];
            bestDelim = d;
          } else if (!allSame && counts.filter(c => c === counts[0]).length >= counts.length * 0.7 && counts[0] > maxConsistency) {
            maxConsistency = counts[0];
            bestDelim = d;
          }
        }
      }
      delimiter = bestDelim;
    }

    const rows = [];
    let currentRow = [];
    let currentField = "";
    let insideQuotes = false;
    let fieldCharCount = 0;
    let quoteLineCount = 0;
    const maxQuoteSpanLines = 50; // 换行跨度保护：允许长文本跨行（最长 50 行），避免正常多行单元格被截断

    let i = 0;
    const len = text.length;

    while (i < len) {
      const char = text[i];
      const nextChar = i + 1 < len ? text[i + 1] : "";

      if (insideQuotes) {
        // 在引号包裹内部
        if (char === "\\" && nextChar === '"') {
          // 判定是转义闭合引号还是字面双引号
          let peekIdx = i + 2;
          while (peekIdx < len && (text[peekIdx] === " " || text[peekIdx] === "\t")) {
            peekIdx++;
          }
          const peekChar = peekIdx < len ? text[peekIdx] : "";
          if (peekChar === "" || peekChar === delimiter || peekChar === "\r" || peekChar === "\n") {
            // 正常闭合（反斜杠转义闭合）
            insideQuotes = false;
            i += 2;
            fieldCharCount += 2;
            continue;
          } else {
            // 字段内部字面引号
            currentField += '"';
            i += 2;
            fieldCharCount += 2;
            continue;
          }
        }

        if (char === '"') {
          if (nextChar === '"') {
            // RFC 4180 标准转义: "" -> "
            currentField += '"';
            i += 2;
            fieldCharCount += 2;
            continue;
          } else {
            // 判定是否闭合引号：后面跟随空白、分隔符、换行或到达末尾
            let peekIdx = i + 1;
            while (peekIdx < len && (text[peekIdx] === " " || text[peekIdx] === "\t")) {
              peekIdx++;
            }
            const peekChar = peekIdx < len ? text[peekIdx] : "";
            if (peekChar === "" || peekChar === delimiter || peekChar === "\r" || peekChar === "\n") {
              // 正常闭合
              insideQuotes = false;
              i++;
              fieldCharCount++;
              continue;
            } else {
              // 引号后紧跟普通字符，视为字段内的字面引号
              currentField += '"';
              i++;
              fieldCharCount++;
              continue;
            }
          }
        } else {
          if (char === "\n") {
            quoteLineCount++;
            if (quoteLineCount > maxQuoteSpanLines) {
              // 触发失控未闭合引号防崩保护，强制截断并自愈
              insideQuotes = false;
              quoteLineCount = 0;
              currentRow.push(currentField);
              currentField = "";
              rows.push(currentRow);
              currentRow = [];
              fieldCharCount = 0;
              i++;
              continue;
            }
          }
          currentField += char;
          fieldCharCount++;
          i++;
        }
      } else {
        // 在普通字段外部
        if (char === '"' && (fieldCharCount === 0 || currentField.trim() === "")) {
          // 仅在字段开头出现的引号才开启引用模式
          insideQuotes = true;
          currentField = "";
          quoteLineCount = 0;
          fieldCharCount = 0;
          i++;
        } else if (char === delimiter) {
          currentRow.push(currentField);
          currentField = "";
          fieldCharCount = 0;
          i++;
        } else if (char === "\r") {
          if (nextChar === "\n") {
            i++;
          }
          currentRow.push(currentField);
          currentField = "";
          rows.push(currentRow);
          currentRow = [];
          fieldCharCount = 0;
          i++;
        } else if (char === "\n") {
          currentRow.push(currentField);
          currentField = "";
          rows.push(currentRow);
          currentRow = [];
          fieldCharCount = 0;
          i++;
        } else {
          currentField += char;
          fieldCharCount++;
          i++;
        }
      }
    }

    if (currentField !== "" || currentRow.length > 0) {
      currentRow.push(currentField);
      rows.push(currentRow);
    }

    // 剔除末尾空行
    while (rows.length > 0) {
      const last = rows[rows.length - 1];
      if (last.length === 0 || (last.length === 1 && last[0].trim() === "")) {
        rows.pop();
      } else {
        break;
      }
    }

    if (rows.length === 0) return { headers: [], rows: [], delimiter };

    // 增量追加模式 (用于大文件从后端自动分页加载更多数据行)
    if (options.isAppend) {
      const targetCols = options.targetCols || (rows[0] ? rows[0].length : 0);
      for (let r = 0; r < rows.length; r++) {
        while (rows[r].length < targetCols) {
          rows[r].push("");
        }
      }
      return { rows, delimiter };
    }

    // 智能跳过开头的指定行数 (支持跳过前置元数据或注释行)
    const skipRows = Math.max(0, parseInt(options.skipRows || 0, 10));
    let processRows = rows;
    if (skipRows > 0) {
      processRows = rows.slice(skipRows);
    }

    if (processRows.length === 0) return { headers: [], rows: [], delimiter };

    // 初始载入：智能表头行识别 (避免第一行非表头或空标题行)
    let headerRowIdx = 0;
    let maxCols = 0;
    for (let r = 0; r < Math.min(processRows.length, 5); r++) {
      if (processRows[r].length > maxCols) {
        maxCols = processRows[r].length;
        headerRowIdx = r;
      }
    }

    let headers = processRows[headerRowIdx].map((h, idx) => h.trim() || `列 ${idx + 1}`);
    let dataRows = processRows.slice(headerRowIdx + 1);
    const targetCols = headers.length;

    // 智能多行断裂自愈机制 (Row Healing):
    // 若某些行字段数明显少于表头列数（通常是某单元格包含多行但未规范加引号，被物理换行截断后的延续行），
    // 自动将其无缝合并回上一行对应的单元格末尾，坚决不将其作为下一行展示，彻底杜绝数据错位！
    const healedRows = [];
    for (let r = 0; r < dataRows.length; r++) {
      const row = dataRows[r];
      if (healedRows.length > 0 && row.length < targetCols) {
        const prevRow = healedRows[healedRows.length - 1];
        if (prevRow.length < targetCols) {
          // 上一行列数尚不足，此行包含上一行后续缺失的列
          prevRow.push(...row);
        } else if (row.length === 1 && prevRow.length >= targetCols) {
          // 上一行列数已满，此行只有1个孤立字段，判定为上一行最后一个多行单元格的换行延续行
          prevRow[prevRow.length - 1] += "\n" + row[0];
        } else {
          healedRows.push(row);
        }
      } else {
        healedRows.push(row);
      }
    }

    // 针对仍有极少数列数不齐的边缘行，进行列数对齐补齐
    for (let r = 0; r < healedRows.length; r++) {
      const row = healedRows[r];
      while (row.length < targetCols) {
        row.push("");
      }
      if (row.length > targetCols) {
        // 若超出表头列数，动态扩展表头名
        while (headers.length < row.length) {
          headers.push(`列 ${headers.length + 1}`);
        }
      }
    }

    return { headers, rows: healedRows, delimiter };
  },

  // 修改跳过开头行数并刷新表格展示
  onCsvSkipRowsChange() {
    const input = document.getElementById("csv-skip-rows");
    const val = parseInt(input?.value || "0", 10);
    const skipRows = isNaN(val) ? 0 : Math.max(0, val);
    if (input) input.value = skipRows;
    if (this.csvState && this.csvState.rawText) {
      this.initCsvView(this.csvState.rawText, { skipRows });
    }
  },

  // 初始化并装载 CSV 数据至表格视图
  initCsvView(text, options = {}) {
    const skipInput = document.getElementById("csv-skip-rows");
    const currentSkip = options.skipRows !== undefined ? options.skipRows : parseInt(skipInput?.value || "0", 10);
    const skipRows = isNaN(currentSkip) ? 0 : Math.max(0, currentSkip);
    if (skipInput && options.skipRows !== undefined) {
      skipInput.value = skipRows;
    }

    const { headers, rows, delimiter } = this.parseCSV(text, { skipRows });
    const pageSizeVal = parseInt(document.getElementById("csv-page-size")?.value || "50", 10);
    this.csvState = {
      active: true,
      rawText: text,
      delimiter: delimiter || ",",
      headers,
      rows,
      filteredRows: [...rows],
      sortCol: -1,
      sortDir: "asc",
      filterText: "",
      filterCol: "__all__",
      skipRows,
      currentPage: 1,
      loadedPages: 1,
      pageSize: isNaN(pageSizeVal) ? 50 : pageSizeVal,
      totalPages: 1,
      isLoadingNextPage: false,
    };

    // 更新列数指示徽章
    const colsBadge = document.getElementById("csv-cols-badge");
    if (colsBadge) {
      colsBadge.innerText = `${headers.length} 列`;
    }

    // 初始化列筛选下拉框
    const colSelect = document.getElementById("csv-filter-column");
    if (colSelect) {
      colSelect.innerHTML = '<option value="__all__">全部数据列</option>';
      headers.forEach((h, idx) => {
        const opt = document.createElement("option");
        opt.value = idx;
        opt.textContent = `列 ${idx + 1}: ${h}`;
        colSelect.appendChild(opt);
      });
      colSelect.value = "__all__";
    }

    const filterInput = document.getElementById("csv-filter-input");
    if (filterInput) filterInput.value = "";

    this.applyCsvFilterAndSort();
    this.renderCsvTable();
  },

  // 复制单元格文本到剪贴板并展示轻量提示
  copyCsvCell(event, cellEl) {
    if (event) {
      event.stopPropagation();
    }
    if (!cellEl) return;
    const text = cellEl.getAttribute("data-full-text") ?? cellEl.innerText;
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).catch(() => {});
    }

    // 显示全局 Toast 提示
    let toast = document.querySelector(".csv-copy-toast");
    if (!toast) {
      toast = document.createElement("div");
      toast.className = "csv-copy-toast";
      document.body.appendChild(toast);
    }
    toast.innerText = "已复制单元格内容到剪贴板";
    toast.classList.add("show");
    if (this._csvToastTimer) clearTimeout(this._csvToastTimer);
    this._csvToastTimer = setTimeout(() => {
      toast.classList.remove("show");
    }, 1500);
  },

  // 导出当前表格（遵循当前筛选过滤与排序）为标准 CSV 文件
  exportCsvData() {
    if (!this.csvState || !this.csvState.headers) return;
    const { headers, filteredRows, delimiter } = this.csvState;
    const outDelimiter = delimiter || ",";

    const escapeCell = (val) => {
      let str = String(val ?? "");
      if (str.includes(outDelimiter) || str.includes('"') || str.includes("\n") || str.includes("\r")) {
        return `"${str.replace(/"/g, '""')}"`;
      }
      return str;
    };

    const lines = [];
    lines.push(headers.map(escapeCell).join(outDelimiter));
    for (const row of filteredRows) {
      lines.push(headers.map((_, idx) => escapeCell(row[idx] ?? "")).join(outDelimiter));
    }

    // 添加 UTF-8 BOM 以兼容 Excel 乱码问题
    const blob = new Blob(["\uFEFF" + lines.join("\r\n")], { type: "text/csv;charset=utf-8;" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    const origName = (this.currentViewingFile && this.currentViewingFile.relPath ? this.currentViewingFile.relPath.split("/").pop() : "table.csv").replace(/\.csv$/i, "");
    a.download = `${origName}_export_${filteredRows.length}rows.csv`;
    a.href = url;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    URL.revokeObjectURL(url);
  },

  // 重新全量载入 CSV 文件
  async reloadFullCsvData() {
    if (!this.currentViewingFile) return;
    const { archiveID, relPath, size } = this.currentViewingFile;
    await this.loadFileContent(archiveID, relPath, size, 0, "", 1, 0);
  },

  // 数据过滤与多模式列排序核心计算
  applyCsvFilterAndSort() {
    const { rows, filterText, filterCol, sortCol, sortDir } = this.csvState;
    const kw = (filterText || "").trim().toLowerCase();

    // 1. 过滤筛选
    let result = rows;
    if (kw) {
      result = rows.filter(row => {
        if (filterCol === "__all__") {
          return row.some(cell => String(cell ?? "").toLowerCase().includes(kw));
        } else {
          const idx = parseInt(filterCol, 10);
          const cell = row[idx];
          return String(cell ?? "").toLowerCase().includes(kw);
        }
      });
    }

    // 2. 智能多类型列排序
    if (sortCol >= 0) {
      result = [...result].sort((a, b) => {
        const valA = a[sortCol] !== undefined ? String(a[sortCol]).trim() : "";
        const valB = b[sortCol] !== undefined ? String(b[sortCol]).trim() : "";

        if (valA === "" && valB === "") return 0;
        if (valA === "") return 1;
        if (valB === "") return -1;

        // 尝试数值比较 (包括带逗号分隔的数值和百分比，如 98%, 1,234.5)
        const cleanA = valA.replace(/[%,\s]/g, "");
        const cleanB = valB.replace(/[%,\s]/g, "");
        const numA = Number(cleanA);
        const numB = Number(cleanB);
        const isNumA = cleanA !== "" && !isNaN(numA);
        const isNumB = cleanB !== "" && !isNaN(numB);

        let cmp = 0;
        if (isNumA && isNumB) {
          cmp = numA - numB;
        } else {
          // 尝试日期时间比较 (如 2026-09-14 12:00:00)
          const timeA = Date.parse(valA);
          const timeB = Date.parse(valB);
          if (!isNaN(timeA) && !isNaN(timeB) && valA.length >= 8 && valB.length >= 8) {
            cmp = timeA - timeB;
          } else {
            cmp = valA.localeCompare(valB, "zh-CN", { numeric: true });
          }
        }
        return sortDir === "desc" ? -cmp : cmp;
      });
    }

    this.csvState.filteredRows = result;

    // 分页计算
    const totalCount = result.length;
    const pageSize = this.csvState.pageSize;
    if (pageSize <= 0) {
      this.csvState.totalPages = 1;
      this.csvState.currentPage = 1;
    } else {
      this.csvState.totalPages = Math.max(1, Math.ceil(totalCount / pageSize));
      if (this.csvState.currentPage > this.csvState.totalPages) {
        this.csvState.currentPage = this.csvState.totalPages;
      }
      if (this.csvState.currentPage < 1) {
        this.csvState.currentPage = 1;
      }
    }
  },

  // 创建单条 CSV 数据行 DOM 节点
  createCsvRowElement(row, rowNo, headers, kw) {
    const tr = document.createElement("tr");
    tr.className = "csv-tr";
    let trHtml = `<td class="csv-td-idx">${rowNo}</td>`;

    headers.forEach((_, cIdx) => {
      const cellVal = row[cIdx] !== undefined ? String(row[cIdx]) : "";
      // 表格网格内展示时，将多行换行安全转换为单空格，防止换行撑破表格行高产生纵向或横向错位
      const displayVal = cellVal.replace(/\r?\n/g, " ");
      let cellHtml = this.escape(displayVal);

      // 识别并渲染状态标签
      const upperVal = cellVal.trim().toUpperCase();
      if (["OK", "SUCCESS", "TRUE", "PASS", "PASSED", "HEALTHY"].includes(upperVal)) {
        cellHtml = `<span class="csv-tag csv-tag-success">${cellHtml}</span>`;
      } else if (["ERROR", "FAIL", "FAILED", "CRITICAL", "FALSE", "UNHEALTHY", "DOWN"].includes(upperVal)) {
        cellHtml = `<span class="csv-tag csv-tag-danger">${cellHtml}</span>`;
      } else if (["WARN", "WARNING", "PENDING", "DEGRADED"].includes(upperVal)) {
        cellHtml = `<span class="csv-tag csv-tag-warning">${cellHtml}</span>`;
      } else if (["INFO"].includes(upperVal)) {
        cellHtml = `<span class="csv-tag csv-tag-info">${cellHtml}</span>`;
      } else if (kw) {
        // 筛选关键字高亮 (使用专门的 csv-match 类名)
        try {
          const reg = new RegExp(`(${this.escapeRegex(kw)})`, "gi");
          cellHtml = cellHtml.replace(reg, '<mark class="csv-match">$1</mark>');
        } catch (e) {}
      }

      const escapedFull = this.escape(cellVal);
      trHtml += `<td title="${escapedFull}" data-full-text="${escapedFull}" onclick="app.copyCsvCell(event, this)">${cellHtml}</td>`;
    });

    tr.innerHTML = trHtml;
    return tr;
  },

  // 渲染 CSV 表格 (首屏数据与全量表头渲染)
  renderCsvTable() {
    const { headers, filteredRows, rows, sortCol, sortDir, currentPage, pageSize, filterText } = this.csvState;
    const thead = document.getElementById("csv-table-thead");
    const tbody = document.getElementById("csv-table-tbody");
    if (!thead || !tbody) return;

    // 1. 渲染表头
    let theadHtml = "<tr>";
    theadHtml += `<th class="csv-th-idx">#</th>`;
    headers.forEach((h, idx) => {
      let sortClass = "";
      let sortIcon = "↕";
      if (idx === sortCol) {
        if (sortDir === "asc") {
          sortClass = " sorted-asc";
          sortIcon = "▲";
        } else {
          sortClass = " sorted-desc";
          sortIcon = "▼";
        }
      }
      theadHtml += `<th class="${sortClass}" onclick="app.sortCsvByColumn(${idx})" title="点击按此列排序">
        <div class="csv-th-content">
          <span>${this.escape(h)}</span>
          <span class="csv-sort-indicator">${sortIcon}</span>
        </div>
      </th>`;
    });
    theadHtml += "</tr>";
    thead.innerHTML = theadHtml;

    // 2. 初始页切片渲染
    let displayRows = filteredRows;
    let startRowIdx = 0;
    if (pageSize > 0) {
      startRowIdx = (currentPage - 1) * pageSize;
      displayRows = filteredRows.slice(startRowIdx, startRowIdx + pageSize);
    }

    // 3. 渲染数据行
    if (displayRows.length === 0) {
      const colSpan = headers.length + 1;
      tbody.innerHTML = `<tr><td colspan="${colSpan}" class="csv-empty-state">未找到匹配的 CSV 数据记录</td></tr>`;
      const sentinel = document.getElementById("csv-bottom-sentinel");
      if (sentinel) sentinel.innerHTML = "";
    } else {
      const kw = (filterText || "").trim();
      const fragment = document.createDocumentFragment();
      displayRows.forEach((row, rIdx) => {
        const rowNo = startRowIdx + rIdx + 1;
        const tr = this.createCsvRowElement(row, rowNo, headers, kw);
        fragment.appendChild(tr);
      });
      tbody.innerHTML = "";
      tbody.appendChild(fragment);
    }

    // 4. 更新底部分页状态与哨兵提示
    this.updateCsvPaginationUI();
  },

  // 更新 CSV 工具栏徽章、分页导航信息与底部触底哨兵
  updateCsvPaginationUI() {
    const { filteredRows, rows, loadedPages, totalPages, pageSize, headers } = this.csvState;

    // 更新列数徽章
    const colsBadge = document.getElementById("csv-cols-badge");
    if (colsBadge && headers) {
      colsBadge.innerText = `${headers.length} 列`;
    }

    // 更新工具栏行数徽章
    const badge = document.getElementById("csv-filter-badge");
    if (badge) {
      if (filteredRows.length !== rows.length) {
        badge.innerText = `筛选出 ${filteredRows.length.toLocaleString()} / ${rows.length.toLocaleString()} 行`;
        badge.className = "badge badge-warning";
      } else {
        badge.innerText = `共 ${rows.length.toLocaleString()} 行数据`;
        badge.className = "badge badge-info";
      }
    }

    // 计算已连续加载的数据总行数
    const displayedCount = pageSize > 0 ? Math.min(loadedPages * pageSize, filteredRows.length) : filteredRows.length;
    const pageInfo = document.getElementById("csv-page-info");
    if (pageInfo) {
      if (pageSize <= 0) {
        pageInfo.innerText = `全量显示模式 (共 ${filteredRows.length.toLocaleString()} 行)`;
      } else {
        pageInfo.innerText = `第 1 ~ ${loadedPages} / ${totalPages} 页 (已展示 ${displayedCount.toLocaleString()} / ${filteredRows.length.toLocaleString()} 行)`;
      }
    }

    const jumpInput = document.getElementById("csv-jump-page");
    if (jumpInput) {
      jumpInput.value = loadedPages;
      jumpInput.max = totalPages;
    }

    const btnFirst = document.getElementById("btn-csv-first");
    const btnPrev = document.getElementById("btn-csv-prev");
    const btnNext = document.getElementById("btn-csv-next");
    const btnLast = document.getElementById("btn-csv-last");
    if (btnFirst) btnFirst.disabled = loadedPages <= 1;
    if (btnPrev) btnPrev.disabled = loadedPages <= 1;
    if (btnNext) btnNext.disabled = loadedPages >= totalPages;
    if (btnLast) btnLast.disabled = loadedPages >= totalPages;

    // 更新触底哨兵提示
    const sentinel = document.getElementById("csv-bottom-sentinel");
    if (sentinel && filteredRows.length > 0) {
      if (pageSize <= 0 || loadedPages >= totalPages) {
        sentinel.className = "csv-bottom-sentinel finished";
        sentinel.innerHTML = `<span>✔ 已到达尾部，全部 ${filteredRows.length.toLocaleString()} 行数据已加载完毕</span>`;
      } else {
        sentinel.className = "csv-bottom-sentinel";
        sentinel.innerHTML = `<span>⬇ 向下滚动即可自动加载第 ${loadedPages + 1} 页数据...</span>`;
      }
    }
  },

  // CSV 表格区域滚动事件：向下滚动/下拉触底时自动追加加载后续页
  onCsvTableScroll() {
    const scrollEl = document.getElementById("csv-table-scroll");
    if (!scrollEl || !this.csvState || !this.csvState.active) return;

    const { scrollTop, scrollHeight, clientHeight } = scrollEl;
    // 触底检测 (距离底部小于 250px)
    if (scrollHeight - (scrollTop + clientHeight) < 250) {
      if (this.csvState.isLoadingNextPage) return;

      // 1. 如果前端还有后续页未追加
      if (this.csvState.pageSize > 0 && this.csvState.loadedPages < this.csvState.totalPages) {
        this.loadNextCsvPage();
      } else if (this.viewerStream && this.viewerStream.hasMore && !this.csvState.filterText) {
        // 2. 如果已展示完当前前端解析数据，且后端还有更多行，联动向后端拉取后续批次
        this.loadMoreCsvLinesFromBackend();
      }
    }
  },

  // 自动追加加载下一页 CSV 数据行 (Infinite Append)
  loadNextCsvPage() {
    const { filteredRows, headers, pageSize, totalPages, loadedPages, filterText } = this.csvState;
    if (loadedPages >= totalPages || this.csvState.isLoadingNextPage) return;

    this.csvState.isLoadingNextPage = true;
    const sentinel = document.getElementById("csv-bottom-sentinel");
    if (sentinel) {
      sentinel.className = "csv-bottom-sentinel loading";
      sentinel.innerHTML = `<span class="spinner-border spinner-border-sm" style="margin-right: 6px; width: 13px; height: 13px;"></span>正在自动加载第 ${loadedPages + 1} 页...`;
    }

    // 微小延迟保证滚动平滑自然
    setTimeout(() => {
      const nextPage = this.csvState.loadedPages + 1;
      const startIdx = (nextPage - 1) * pageSize;
      const nextSlice = filteredRows.slice(startIdx, startIdx + pageSize);

      const tbody = document.getElementById("csv-table-tbody");
      if (tbody && nextSlice.length > 0) {
        const kw = (filterText || "").trim();
        const fragment = document.createDocumentFragment();

        nextSlice.forEach((row, rIdx) => {
          const rowNo = startIdx + rIdx + 1;
          const tr = this.createCsvRowElement(row, rowNo, headers, kw);
          fragment.appendChild(tr);
        });
        tbody.appendChild(fragment);
      }

      this.csvState.loadedPages = nextPage;
      this.csvState.currentPage = nextPage;
      this.csvState.isLoadingNextPage = false;

      this.updateCsvPaginationUI();
    }, 50);
  },

  // 后端联动：当大文件超过初次拉取量时，触底自动向后端拉取后续数据行
  async loadMoreCsvLinesFromBackend() {
    if (!this.viewerStream || !this.viewerStream.hasMore || this.csvState.isLoadingNextPage || !this.currentViewingFile) return;

    this.csvState.isLoadingNextPage = true;
    const sentinel = document.getElementById("csv-bottom-sentinel");
    if (sentinel) {
      sentinel.className = "csv-bottom-sentinel loading";
      sentinel.innerHTML = `<span class="spinner-border spinner-border-sm" style="margin-right: 6px; width: 13px; height: 13px;"></span>正在从服务器拉取后续数据行...`;
    }

    try {
      const nextStartLine = this.viewerStream.baseStartLine + this.viewerStream.loadedLines.length;
      const res = await this.api(`/api/archives/${this.currentViewingFile.archiveID}/file-content?path=${encodeURIComponent(this.currentViewingFile.relPath)}&start_line=${nextStartLine}&limit=10000`);
      if (res.ok) {
        const data = await res.json();
        const newLines = data.lines || [];
        this.viewerStream.loadedLines.push(...newLines);
        this.viewerStream.hasMore = !!data.has_more;

        if (newLines.length > 0) {
          const parsed = this.parseCSV(newLines.join("\n"), {
            isAppend: true,
            delimiter: this.csvState.delimiter || ",",
            targetCols: this.csvState.headers ? this.csvState.headers.length : 0
          });
          if (parsed.rows && parsed.rows.length > 0) {
            this.csvState.rows.push(...parsed.rows);
            this.applyCsvFilterAndSort();
            this.csvState.isLoadingNextPage = false;
            this.loadNextCsvPage();
            return;
          }
        }
      }
    } catch (e) {
      console.warn("拉取更多 CSV 行失败:", e);
    }
    this.csvState.isLoadingNextPage = false;
    this.updateCsvPaginationUI();
  },

  // CSV 实时筛选输入
  onCsvFilterInput() {
    const input = document.getElementById("csv-filter-input");
    const colSelect = document.getElementById("csv-filter-column");
    this.csvState.filterText = input ? input.value : "";
    this.csvState.filterCol = colSelect ? colSelect.value : "__all__";
    this.csvState.currentPage = 1;
    this.csvState.loadedPages = 1;
    this.applyCsvFilterAndSort();
    this.renderCsvTable();
    const scrollContainer = document.getElementById("csv-table-scroll");
    if (scrollContainer) scrollContainer.scrollTop = 0;
  },

  // 清空 CSV 筛选
  clearCsvFilter() {
    const input = document.getElementById("csv-filter-input");
    const colSelect = document.getElementById("csv-filter-column");
    if (input) input.value = "";
    if (colSelect) colSelect.value = "__all__";
    this.csvState.filterText = "";
    this.csvState.filterCol = "__all__";
    this.csvState.currentPage = 1;
    this.csvState.loadedPages = 1;
    this.applyCsvFilterAndSort();
    this.renderCsvTable();
    const scrollContainer = document.getElementById("csv-table-scroll");
    if (scrollContainer) scrollContainer.scrollTop = 0;
  },

  // 按指定列排序 (三态循环：升序 -> 降序 -> 恢复默认)
  sortCsvByColumn(colIdx) {
    if (this.csvState.sortCol === colIdx) {
      if (this.csvState.sortDir === "asc") {
        this.csvState.sortDir = "desc";
      } else {
        this.csvState.sortCol = -1;
        this.csvState.sortDir = "asc";
      }
    } else {
      this.csvState.sortCol = colIdx;
      this.csvState.sortDir = "asc";
    }
    this.csvState.currentPage = 1;
    this.csvState.loadedPages = 1;
    this.applyCsvFilterAndSort();
    this.renderCsvTable();
    const scrollContainer = document.getElementById("csv-table-scroll");
    if (scrollContainer) scrollContainer.scrollTop = 0;
  },

  // 手动翻页
  setCsvPage(page) {
    if (page < 1) page = 1;
    if (page > this.csvState.totalPages) page = this.csvState.totalPages;
    if (page === this.csvState.currentPage) return;
    this.csvState.currentPage = page;
    this.csvState.loadedPages = page;
    this.renderCsvTable();
    const scrollContainer = document.getElementById("csv-table-scroll");
    if (scrollContainer) scrollContainer.scrollTop = 0;
  },

  // 切换每页条数
  onCsvPageSizeChange() {
    const sel = document.getElementById("csv-page-size");
    const val = parseInt(sel?.value || "50", 10);
    this.csvState.pageSize = isNaN(val) ? 50 : val;
    this.csvState.currentPage = 1;
    this.csvState.loadedPages = 1;
    this.applyCsvFilterAndSort();
    this.renderCsvTable();
    const scrollContainer = document.getElementById("csv-table-scroll");
    if (scrollContainer) scrollContainer.scrollTop = 0;
  },

  // 跳转指定页
  jumpToCsvPage() {
    const input = document.getElementById("csv-jump-page");
    if (!input) return;
    const page = parseInt(input.value, 10);
    if (!isNaN(page)) {
      this.setCsvPage(page);
    }
  },

  // 表格视图与纯文本查看器双向无损切换
  async toggleCsvViewMode() {
    if (!this.currentViewingFile || !this.currentViewingFile.relPath.toLowerCase().endsWith(".csv")) return;
    const isCurrentlyTable = this.csvState && this.csvState.active;
    const wrapper = document.getElementById("csv-viewer-wrapper");
    const txtViewer = document.getElementById("viewer-content");
    const txtSearch = document.getElementById("viewer-search-bar");
    const btn = document.getElementById("btn-toggle-csv-view");

    if (isCurrentlyTable) {
      // 切换至纯文本查看器模式
      this.csvState.active = false;
      if (wrapper) wrapper.style.display = "none";
      if (txtViewer) {
        txtViewer.style.display = "flex";
        txtViewer.style.flexDirection = "column";
      }
      if (txtSearch) txtSearch.style.display = "flex";
      if (btn) {
        btn.innerHTML = `📊 切换至表格模式`;
        btn.className = "btn btn-primary btn-sm";
      }

      // 确保文本视图内 DOM 节点完整对应已加载行
      this.syncTextLinesToViewer();

      // 恢复文本模式状态栏徽章与行数统计
      this.updateViewerStatusUI();
    } else {
      // 切换至表格模式
      this.csvState.active = true;
      if (wrapper) wrapper.style.display = "flex";
      if (txtViewer) txtViewer.style.display = "none";
      if (txtSearch) txtSearch.style.display = "none";
      if (btn) {
        btn.innerHTML = `📄 切换至文本模式`;
        btn.className = "btn btn-secondary btn-sm";
      }

      const statusBadge = document.getElementById("viewer-scroll-status");
      if (statusBadge) {
        statusBadge.style.display = "inline-flex";
        statusBadge.className = "badge badge-primary";
        statusBadge.innerText = "CSV 表格视图";
      }

      // 若文本模式下只加载了部分切片（hasMore），重新拉取全量数据以完整展现表格
      if (this.viewerStream && this.viewerStream.hasMore) {
        await this.reloadFullCsvData();
        return;
      }

      const metaEl = document.getElementById("viewer-meta");
      if (metaEl) {
        const size = this.currentViewingFile.size || 0;
        const sizeStr = size > 0 ? `大小: ${(size / 1024).toFixed(1)} KB · ` : "";
        metaEl.innerText = `${sizeStr}CSV 表格共 ${this.csvState.rows.length.toLocaleString()} 行记录`;
      }

      if (!this.csvState.headers || this.csvState.headers.length === 0) {
        const raw = (this.viewerStream && this.viewerStream.loadedLines) ? this.viewerStream.loadedLines.join("\n") : "";
        this.initCsvView(raw);
      } else {
        this.renderCsvTable();
      }
    }
  },

  // 确保文本模式下的 DOM 与 loadedLines 一致且行号完整
  syncTextLinesToViewer() {
    const container = document.getElementById("v-lines-container");
    if (!container || !this.viewerStream) return;

    const lines = this.viewerStream.loadedLines || [];
    if (lines.length === 0) {
      const sentinel = document.getElementById("v-bottom-sentinel");
      if (sentinel) sentinel.innerHTML = `<span style="color: var(--text-dim);">该日志文件为空</span>`;
      return;
    }

    // 如果容器内节点数与已加载行数不一致，全量重构文本行 DOM
    if (container.children.length !== lines.length) {
      const fragment = document.createDocumentFragment();
      for (let i = 0; i < lines.length; i++) {
        const lineNo = this.viewerStream.baseStartLine + i;
        const lineDiv = this.createLineElement(lineNo, lines[i], this.viewerTargetLine || 0);
        fragment.appendChild(lineDiv);
      }
      container.innerHTML = "";
      container.appendChild(fragment);
    }
  },

  // ================= 多文件浏览标签栏 (Tabs Bar) 管理 =================

  // 初始化标签栏事件监听（滚轮横向滚动、左右滚动更新、点击外部关闭下拉等）
  initViewerTabsEvents() {
    const tabsScroll = document.getElementById("viewer-tabs-scroll");
    if (tabsScroll) {
      // 鼠标滚轮垂直滑动 deltaY 转换为标签栏水平滚动，让用户用鼠标滚轮自如浏览所有标签
      tabsScroll.addEventListener("wheel", (e) => {
        if (e.deltaY !== 0) {
          e.preventDefault();
          tabsScroll.scrollLeft += e.deltaY;
          this.updateTabScrollButtons();
        }
      }, { passive: false });

      tabsScroll.addEventListener("scroll", () => {
        this.updateTabScrollButtons();
      });
    }

    // 窗口尺寸变化时重新计算滚动按钮状态
    window.addEventListener("resize", () => {
      this.updateTabScrollButtons();
    });

    // 点击页面其他区域自动收起标签下拉列表
    document.addEventListener("click", (e) => {
      const dropdown = document.getElementById("tab-list-dropdown");
      const toggleBtn = document.getElementById("btn-tab-dropdown-toggle");
      if (dropdown && dropdown.style.display !== "none") {
        if (!dropdown.contains(e.target) && (!toggleBtn || !toggleBtn.contains(e.target))) {
          this.closeTabListDropdown();
        }
      }
    });
  },

  // 更新左右滚动导航按钮可用状态
  updateTabScrollButtons() {
    const tabsScroll = document.getElementById("viewer-tabs-scroll");
    const btnLeft = document.getElementById("btn-tab-scroll-left");
    const btnRight = document.getElementById("btn-tab-scroll-right");
    if (!tabsScroll || !btnLeft || !btnRight) return;

    const maxScrollLeft = tabsScroll.scrollWidth - tabsScroll.clientWidth;
    const isOverflowing = maxScrollLeft > 2;

    if (!isOverflowing) {
      btnLeft.style.display = "none";
      btnRight.style.display = "none";
    } else {
      btnLeft.style.display = "inline-flex";
      btnRight.style.display = "inline-flex";
      btnLeft.disabled = tabsScroll.scrollLeft <= 2;
      btnRight.disabled = tabsScroll.scrollLeft >= maxScrollLeft - 2;
    }
  },

  // 向左滚动标签栏
  scrollTabsLeft() {
    const tabsScroll = document.getElementById("viewer-tabs-scroll");
    if (!tabsScroll) return;
    tabsScroll.scrollBy({ left: -220, behavior: "smooth" });
    setTimeout(() => this.updateTabScrollButtons(), 250);
  },

  // 向右滚动标签栏
  scrollTabsRight() {
    const tabsScroll = document.getElementById("viewer-tabs-scroll");
    if (!tabsScroll) return;
    tabsScroll.scrollBy({ left: 220, behavior: "smooth" });
    setTimeout(() => this.updateTabScrollButtons(), 250);
  },

  // 打开/关闭已打开文件下拉菜单
  toggleTabListDropdown(event) {
    if (event) event.stopPropagation();
    const dropdown = document.getElementById("tab-list-dropdown");
    if (!dropdown) return;

    if (dropdown.style.display !== "none") {
      this.closeTabListDropdown();
    } else {
      dropdown.style.display = "flex";
      const input = document.getElementById("tab-dropdown-search-input");
      if (input) {
        input.value = "";
      }
      this.renderTabListDropdown();
      if (input) {
        setTimeout(() => input.focus(), 50);
      }
    }
  },

  // 关闭已打开文件下拉菜单
  closeTabListDropdown() {
    const dropdown = document.getElementById("tab-list-dropdown");
    if (dropdown) dropdown.style.display = "none";
  },

  // 渲染已打开文件下拉列表项
  renderTabListDropdown(filterKeyword = "") {
    const container = document.getElementById("tab-list-dropdown-items");
    const countBadge = document.getElementById("tab-dropdown-total-count");
    if (!container) return;

    const totalCount = (this.openedTabs || []).length;
    if (countBadge) countBadge.innerText = totalCount;

    if (!this.openedTabs || this.openedTabs.length === 0) {
      container.innerHTML = '<div class="tab-list-empty">暂无打开的标签</div>';
      return;
    }

    const kw = (filterKeyword || "").trim().toLowerCase();
    const currentFile = this.currentViewingFile;
    let html = "";
    let matchCount = 0;

    this.openedTabs.forEach((tab, idx) => {
      const nameMatch = (tab.name || "").toLowerCase().includes(kw);
      const pathMatch = (tab.relPath || "").toLowerCase().includes(kw);
      if (kw && !nameMatch && !pathMatch) return;
      matchCount++;

      const isActive = currentFile && currentFile.archiveID === tab.archiveID && currentFile.relPath === tab.relPath;
      const isCsv = (tab.relPath || "").toLowerCase().endsWith(".csv");
      const isLog = (tab.relPath || "").toLowerCase().includes(".log");
      const icon = isCsv ? "📊" : (isLog ? "📋" : "📄");

      html += `<div class="tab-list-item${isActive ? ' active' : ''}" onclick="app.switchToTab(${idx}); app.closeTabListDropdown();" title="${this.escape(tab.relPath)}">
        <span class="tab-list-item-icon">${icon}</span>
        <div class="tab-list-item-info">
          <div class="tab-list-item-name">${this.escape(tab.name)}</div>
          <div class="tab-list-item-path">${this.escape(tab.relPath)}</div>
        </div>
        <button class="tab-list-item-close" onclick="event.stopPropagation(); app.closeTab(${idx}, event); app.renderTabListDropdown();" title="关闭此标签">✕</button>
      </div>`;
    });

    if (matchCount === 0) {
      container.innerHTML = '<div class="tab-list-empty">未匹配到相关打开文件</div>';
    } else {
      container.innerHTML = html;
      setTimeout(() => {
        const activeEl = container.querySelector(".tab-list-item.active");
        if (activeEl) {
          activeEl.scrollIntoView({ block: "nearest" });
        }
      }, 30);
    }
  },

  // 过滤下拉列表项
  filterTabListDropdown(keyword) {
    this.renderTabListDropdown(keyword);
  },

  // 关闭除当前查看文件外的其他所有标签
  closeOtherTabs() {
    if (!this.openedTabs || this.openedTabs.length <= 1) return;
    if (!this.currentViewingFile) {
      this.closeAllTabs();
      return;
    }

    this.openedTabs = this.openedTabs.filter(tab =>
      tab.archiveID === this.currentViewingFile.archiveID && tab.relPath === this.currentViewingFile.relPath
    );
    this.renderViewerTabs();
    this.closeTabListDropdown();
  },

  // 渲染多文件已打开标签列表
  renderViewerTabs() {
    const tabsBar = document.getElementById("viewer-tabs-bar");
    const tabsScroll = document.getElementById("viewer-tabs-scroll");
    const tabsActions = document.getElementById("viewer-tabs-actions");
    const countBadge = document.getElementById("tab-count-badge");
    const totalCount = document.getElementById("tab-dropdown-total-count");
    if (!tabsBar || !tabsScroll) return;

    if (!this.openedTabs || this.openedTabs.length === 0) {
      tabsBar.style.display = "none";
      if (tabsActions) tabsActions.style.display = "none";
      tabsScroll.innerHTML = "";
      this.closeTabListDropdown();
      return;
    }

    tabsBar.style.display = "flex";
    if (tabsActions) {
      tabsActions.style.display = "flex";
    }

    const tabLen = this.openedTabs.length;
    if (countBadge) countBadge.innerText = tabLen;
    if (totalCount) totalCount.innerText = tabLen;

    const currentFile = this.currentViewingFile;
    let html = "";
    this.openedTabs.forEach((tab, idx) => {
      const isActive = currentFile && currentFile.archiveID === tab.archiveID && currentFile.relPath === tab.relPath;
      const isCsv = tab.relPath.toLowerCase().endsWith(".csv");
      const isLog = tab.relPath.toLowerCase().includes(".log");
      const icon = isCsv ? "📊" : (isLog ? "📋" : "📄");

      html += `<div class="viewer-tab-item${isActive ? ' active' : ''}" onclick="app.switchToTab(${idx})" onauxclick="if(event.button===1){app.closeTab(${idx}, event)}" title="${this.escape(tab.relPath)} (支持滚轮滑动，中键或✕关闭)">
        <span class="viewer-tab-icon">${icon}</span>
        <span class="viewer-tab-title">${this.escape(tab.name)}</span>
        <span class="viewer-tab-close" onclick="app.closeTab(${idx}, event)" title="关闭标签页">✕</span>
      </div>`;
    });

    tabsScroll.innerHTML = html;

    // 刷新滚动按钮显示与禁用状态
    this.updateTabScrollButtons();

    // 若下拉菜单正处于打开状态，同步刷新其列表
    const dropdown = document.getElementById("tab-list-dropdown");
    if (dropdown && dropdown.style.display !== "none") {
      const kw = document.getElementById("tab-dropdown-search-input") ? document.getElementById("tab-dropdown-search-input").value : "";
      this.renderTabListDropdown(kw);
    }

    // 确保激活标签滚入当前视口
    setTimeout(() => {
      const activeEl = tabsScroll.querySelector(".viewer-tab-item.active");
      if (activeEl) {
        activeEl.scrollIntoView({ behavior: "smooth", block: "nearest", inline: "nearest" });
      }
      this.updateTabScrollButtons();
    }, 50);
  },

  // 快速切换至指定标签
  switchToTab(index) {
    if (!this.openedTabs || index < 0 || index >= this.openedTabs.length) return;
    const tab = this.openedTabs[index];
    if (this.currentViewingFile && this.currentViewingFile.archiveID === tab.archiveID && this.currentViewingFile.relPath === tab.relPath) {
      return;
    }
    this.loadFileContent(tab.archiveID, tab.relPath, tab.size || 0);
  },

  // 关闭单个标签
  closeTab(index, event) {
    if (event) event.stopPropagation();
    if (!this.openedTabs || index < 0 || index >= this.openedTabs.length) return;

    const closedTab = this.openedTabs[index];
    const isClosingActive = this.currentViewingFile && this.currentViewingFile.archiveID === closedTab.archiveID && this.currentViewingFile.relPath === closedTab.relPath;

    // 从列表中剔除
    this.openedTabs.splice(index, 1);

    if (isClosingActive) {
      if (this.openedTabs.length > 0) {
        // 自动激活相邻标签（优先当前位置或前一个）
        const nextIndex = Math.min(index, this.openedTabs.length - 1);
        const nextTab = this.openedTabs[nextIndex];
        this.loadFileContent(nextTab.archiveID, nextTab.relPath, nextTab.size || 0);
      } else {
        // 所有标签均已关闭，清空查看器
        this.clearViewerContent();
      }
    }

    this.renderViewerTabs();
  },

  // 关闭全部标签
  closeAllTabs() {
    this.openedTabs = [];
    this.closeTabListDropdown();
    this.clearViewerContent();
    this.renderViewerTabs();
  },

  // 清空主查看器内容（所有标签关闭时调用）
  clearViewerContent() {
    this.currentViewingFile = null;
    this.viewerMatches = [];
    this.viewerMatchIndex = -1;

    const pathEl = document.getElementById("viewer-filepath");
    if (pathEl) pathEl.innerText = "请从左侧选择文件查看";
    const metaEl = document.getElementById("viewer-meta");
    if (metaEl) metaEl.innerText = "";

    const txtViewer = document.getElementById("viewer-content");
    if (txtViewer) {
      txtViewer.innerHTML = `<div style="text-align: center; color: var(--text-dim); padding: 80px 20px; font-size: 13px;">请从左侧文件树选择文件或点击已打开的标签</div>`;
      txtViewer.style.display = "flex";
    }

    const csvWrapper = document.getElementById("csv-viewer-wrapper");
    if (csvWrapper) csvWrapper.style.display = "none";
    const txtSearch = document.getElementById("viewer-search-bar");
    if (txtSearch) txtSearch.style.display = "none";

    const btnToggleCsv = document.getElementById("btn-toggle-csv-view");
    if (btnToggleCsv) btnToggleCsv.style.display = "none";
    const btnChart = document.getElementById("btn-view-file-chart");
    if (btnChart) btnChart.style.display = "none";
    const dlBtn = document.getElementById("btn-download-current-file");
    if (dlBtn) dlBtn.style.display = "none";
    const statusBadge = document.getElementById("viewer-scroll-status");
    if (statusBadge) statusBadge.style.display = "none";

    // 取消左侧目录树激活高亮
    document.querySelectorAll(".file-tree-file.active").forEach(el => el.classList.remove("active"));
  },

  // ================= 故障诊断报告 =================

  async viewDiagnosis(archiveID) {
    const body = document.getElementById("diag-modal-body");
    body.innerHTML = "<p style='color: var(--text-muted);'>正在加载诊断报告...</p>";
    this.openModal("modal-diagnosis");

    try {
      const res = await this.api(`/api/reports/${archiveID}`);
      if (!res.ok) {
        body.innerHTML = "<p style='color: var(--warning);'>⚠️ 诊断报告生成中或不存在，请稍候刷新。</p>";
        return;
      }
      const rep = await res.json();
      this.renderDiagnosisReport(rep);
    } catch (e) {
      body.innerHTML = `<p style='color: var(--danger);'>加载失败: ${this.escape(e.message)}</p>`;
    }
  },

  renderDiagnosisReport(rep) {
    const body = document.getElementById("diag-modal-body");
    const fatalCount = rep.severity_summary?.FATAL || 0;
    const critCount = rep.severity_summary?.CRITICAL || 0;
    const warnCount = rep.severity_summary?.WARNING || 0;

    let scoreColor = "var(--success)";
    if (rep.health_score < 60) scoreColor = "var(--danger)";
    else if (rep.health_score < 85) scoreColor = "var(--warning)";

    let eventsHtml = "";
    if (rep.events && rep.events.length > 0) {
      eventsHtml = rep.events.map(ev => {
        const sevClass = ev.severity.toLowerCase();
        return `
          <div class="diag-event-item ${sevClass}">
            <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 6px;">
              <div>
                <span class="badge badge-${sevClass}">${ev.severity}</span>
                <strong style="margin-left: 8px;">${this.escape(ev.rule_name)}</strong>
                <span style="color: var(--text-dim); font-size: 11px; margin-left: 6px;">[组件: ${ev.storage_type}]</span>
              </div>
              <div style="display: flex; align-items: center; gap: 8px;">
                <button class="btn btn-xs" style="background: rgba(239, 68, 68, 0.1); color: #f87171; border: 1px solid rgba(239, 68, 68, 0.25); font-size: 10px; padding: 2px 6px; cursor: pointer;" onclick="app.openAddNoiseModal({ pattern: '${this.escape(ev.matched_content)}', filePath: '${this.escape(ev.file_path)}', storageType: '${this.escape(ev.storage_type)}', reason: '针对规则【${this.escape(ev.rule_name)}】手动标记误报' })" title="标记此类日志为非致命误报，后续AI分析将自动免疫过滤">🚫 标记误报</button>
                <span style="font-size: 11px; color: var(--text-dim);">${ev.timestamp || ''}</span>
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
            <div class="diag-suggestion">
              💡 <strong>专家排查处置指引:</strong> ${this.escape(ev.suggestion)}
            </div>
          </div>
        `;
      }).join("");
    } else {
      eventsHtml = `<div style="text-align: center; color: var(--success); padding: 30px;">
        <h2>🎉 未检出高危分布式系统故障特征</h2>
        <p style="margin-top: 8px; color: var(--text-muted); font-size: 13px;">该日志包各项运行指标平稳正常！</p>
      </div>`;
    }

    let mutationsHtml = "";
    if (rep.pattern_mutations && rep.pattern_mutations.length > 0) {
      mutationsHtml = `
        <div style="background: rgba(239, 68, 68, 0.06); border: 1px solid rgba(239, 68, 68, 0.25); border-radius: 8px; padding: 14px; margin-bottom: 20px;">
          <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 12px; flex-wrap: wrap; gap: 8px;">
            <div style="display: flex; align-items: center; gap: 8px;">
              <span style="font-size: 18px;">⚡</span>
              <strong style="color: #f87171; font-size: 14px;">归档内日志模式突变识别 (自动识别正常/异常时段模式突变)</strong>
              <span class="badge badge-danger">${rep.pattern_mutations.length} 处突变</span>
            </div>
            ${rep.ignored_noises && rep.ignored_noises.length > 0 ? `
              <span class="badge badge-success" style="font-size: 11px;">🛡️ 误报库已免疫过滤 ${rep.ignored_noises.length} 条假告警</span>
            ` : ''}
          </div>
          <div style="display: flex; flex-direction: column; gap: 10px;">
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
                      <strong style="font-size: 13px; color: #f1f5f9;">${this.escape(m.description)}</strong>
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
          <p style="font-size: 13px; color: #cbd5e1; max-width: 600px; margin: 0 auto 10px auto; line-height: 1.6;">
            点击右上角【启动 AI 根因推演】，系统将执行<strong>专有术语映射、业务流程投影并自动消噪免疫</strong>，生成端到端故障因果传播链路与专家排障处置指令。
          </p>
          <button class="btn btn-sm btn-primary btn-ai-sparkle" onclick="app.startAIDiagnosisStream('${rep.archive_id}')">✨ 立即生成 AI 深度诊断报告</button>
        </div>
      `;
    }

    body.innerHTML = `
      <div class="health-score-container">
        <div class="score-circle" style="border-color: ${scoreColor};">
          <div class="score-num" style="color: ${scoreColor};">${rep.health_score}</div>
          <div class="score-unit">系统健康分</div>
        </div>
        <div style="flex: 1;">
          <h3 style="font-size: 16px; margin-bottom: 6px;">归档日志: ${this.escape(rep.archive_name)}</h3>
          <p style="color: var(--text-muted); font-size: 13px; line-height: 1.5;">${this.escape(rep.summary_text)}</p>
          <div style="display: flex; gap: 14px; margin-top: 12px;">
            <span class="badge badge-fatal">致命致命 (FATAL): ${fatalCount}</span>
            <span class="badge badge-danger">严重错误 (CRITICAL): ${critCount}</span>
            <span class="badge badge-warning">警告异常 (WARNING): ${warnCount}</span>
          </div>
        </div>
      </div>

      <!-- ⚡ 归档内日志突变模式识别专区 -->
      ${mutationsHtml}

      <!-- 🤖 AI 智能根因分析与传播链 (RCA) 专区 -->
      <div class="ai-rca-card" id="diag-ai-card">
        <div class="ai-rca-header">
          <div style="display: flex; align-items: center; gap: 8px;">
            <span style="font-size: 16px;">🤖</span>
            <strong style="font-size: 13.5px; color: #f8fafc;">AI 专家深度根因与时序传播链推导 (RCA)</strong>
            <span class="badge badge-info" style="font-size: 10px; background: rgba(56, 189, 248, 0.15); color: #38bdf8;">消噪免疫 + 专有术语 + 状态机投影</span>
          </div>
          <button class="btn btn-sm btn-primary btn-ai-sparkle" id="btn-trigger-ai" onclick="app.startAIDiagnosisStream('${rep.archive_id}')">
            ${aiAnalysis ? '🔄 重新发起 AI 深度推演' : '✨ 启动 AI 根因推演'}
          </button>
        </div>
        <div class="ai-rca-body" id="diag-ai-content">
          ${aiContentHtml}
        </div>
      </div>

      <hr style="border: none; border-top: 1px solid var(--border-color); margin: 20px 0;">

      <h4 style="font-size: 14px; margin-bottom: 14px;">🔎 命中分布式系统故障特征事件 (共 ${rep.total_events} 处):</h4>
      <div>${eventsHtml}</div>

      <hr style="border: none; border-top: 1px solid var(--border-color); margin: 20px 0;">
      <div id="diag-templates-section">
        <h4 style="font-size: 14px; margin-bottom: 10px; color: #38bdf8;">🧩 通用日志模式模板挖掘与聚类降噪 (Drain Top Patterns):</h4>
        <div id="diag-templates-content" style="color: var(--text-dim); font-size: 12px;">正在挖掘分析高频模式...</div>
      </div>
    `;

    this.loadArchiveTemplates(rep.archive_id);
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
                onclick="app.openViewerAndJump('${this.escape(targetArchID)}', '${this.escape(sampleFile)}', ${sampleLine})"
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

  // 维护同包内逐层下钻状态
  diffSubCascade: {
    a: { selectedPath: "", pathStack: [] },
    b: { selectedPath: "", pathStack: [] },
  },

  initDiffSubCascade() {
    this.diffSubCascade = {
      a: { selectedPath: "", pathStack: [] },
      b: { selectedPath: "", pathStack: [] },
    };
  },

  getDiffSubSelectedPath(side) {
    if (this.diffSubCascade && this.diffSubCascade[side] && this.diffSubCascade[side].selectedPath) {
      return this.diffSubCascade[side].selectedPath;
    }
    const sel = document.getElementById(`diff-sub-archive-${side}`);
    return sel?.value || "";
  },

  resetDiffSubCascade(side) {
    if (!this.diffSubCascade) this.initDiffSubCascade();
    this.diffSubCascade[side] = { selectedPath: "", pathStack: [] };
    const container = document.getElementById(`diff-sub-levels-${side}`);
    if (container) {
      const selects = container.querySelectorAll("select");
      selects.forEach((sel, idx) => {
        if (idx === 0) {
          sel.selectedIndex = 0;
        } else {
          sel.remove();
        }
      });
    }
    const pathBar = document.getElementById(`diff-sub-path-bar-${side}`);
    if (pathBar) pathBar.style.display = "none";
    const resetBtn = document.getElementById(`btn-reset-cascade-${side}`);
    if (resetBtn) resetBtn.style.display = "none";
    const previewEl = document.getElementById(`diff-sub-preview-${side}`);
    if (previewEl) previewEl.style.display = "none";
  },

  updateDiffSubCascadeUI(side, isCurrentScope = false, meta = null) {
    if (!this.diffSubCascade) this.initDiffSubCascade();
    const curPath = this.diffSubCascade[side]?.selectedPath || "";
    const pathBar = document.getElementById(`diff-sub-path-bar-${side}`);
    const pathText = document.getElementById(`diff-sub-path-text-${side}`);
    const resetBtn = document.getElementById(`btn-reset-cascade-${side}`);
    const previewEl = document.getElementById(`diff-sub-preview-${side}`);

    if (!curPath) {
      if (pathBar) pathBar.style.display = "none";
      if (resetBtn) resetBtn.style.display = "none";
      if (previewEl) previewEl.style.display = "none";
      return;
    }

    if (resetBtn) resetBtn.style.display = "inline-block";

    const scopeLabel = isCurrentScope ? " [已锁定此层级全部文件]" : "";
    if (pathBar && pathText) {
      pathBar.style.display = "block";
      pathText.innerText = curPath + scopeLabel;
    }

    if (previewEl) {
      const parts = curPath.split("/");
      const depth = parts.length;
      let metaLine = `<span class="meta-item">📁 深度层级: <strong>第 ${depth} 层 (${this.escape(parts[parts.length - 1])})</strong></span>`;
      if (meta && meta.totalFiles !== undefined) {
        const sizeStr = meta.totalSize > 1024 * 1024 ? `${(meta.totalSize / (1024 * 1024)).toFixed(1)} MB` : `${(meta.totalSize / 1024).toFixed(1)} KB`;
        metaLine += `
          <span class="meta-item">📄 包含文件: <strong>${meta.totalFiles}</strong></span>
          <span class="meta-item">💾 递归大小: <strong>${sizeStr}</strong></span>
        `;
      }
      previewEl.innerHTML = `
        <div class="filename-full" title="${this.escape(curPath)}">🧩 ${this.escape(curPath)}${scopeLabel}</div>
        <div class="meta-line">
          ${metaLine}
        </div>
      `;
      previewEl.style.display = "flex";
    }
  },

  async loadDiffSubLevel(side, dirPath, levelIndex) {
    const parentID = document.getElementById("diff-parent-archive")?.value;
    if (!parentID) return;

    const container = document.getElementById(`diff-sub-levels-${side}`);
    if (!container) return;

    // 清理该层级及之后可能存在的多余下拉框
    const existingSelects = Array.from(container.querySelectorAll("select"));
    for (let i = levelIndex; i < existingSelects.length; i++) {
      if (i > 0) {
        existingSelects[i].remove();
      }
    }

    let targetSelect;
    if (levelIndex === 0) {
      targetSelect = document.getElementById(`diff-sub-archive-${side}`);
      if (!targetSelect) return;
      targetSelect.innerHTML = '<option value="">正在探测包内子包与节点...</option>';
    } else {
      targetSelect = document.createElement("select");
      targetSelect.className = "form-control";
      targetSelect.id = `diff-sub-archive-${side}-${levelIndex}`;
      targetSelect.style.fontFamily = "monospace";
      targetSelect.style.fontSize = "12px";
      targetSelect.style.marginTop = "6px";
      targetSelect.onchange = () => this.onDiffSubLevelChange(side, levelIndex);
      container.appendChild(targetSelect);
      targetSelect.innerHTML = '<option value="">正在扫描下一层级子目录...</option>';
    }

    try {
      const url = `/api/archives/${parentID}/sub-archives` + (dirPath ? `?dir=${encodeURIComponent(dirPath)}` : "");
      const res = await this.api(url);
      if (!res.ok) throw new Error(await res.text());
      const subs = await res.json();

      let optionsHtml = "";
      if (levelIndex === 0) {
        optionsHtml = '<option value="">-- 请选择内部子包/根节点 (第 1 层) --</option>';
      } else {
        const dirBasename = dirPath.split("/").pop() || dirPath;
        optionsHtml = `<option value="__CURRENT__">🎯 [选定当前层级全部: ${this.escape(dirBasename)}] (包含本目录所有文件及子文件夹)</option>`;
      }

      if (Array.isArray(subs) && subs.length > 0) {
        subs.forEach(s => {
          const sizeStr = s.total_size > 1024 * 1024 ? `${(s.total_size / (1024 * 1024)).toFixed(1)} MB` : `${(s.total_size / 1024).toFixed(1)} KB`;
          const nestedBadge = s.has_nested ? " [可继续下钻 ↳]" : "";
          const icon = s.has_nested ? "📁" : "📄";
          optionsHtml += `<option value="${this.escape(s.path)}" data-has-nested="${s.has_nested ? '1' : '0'}" data-files="${s.total_files}" data-size="${s.total_size}" data-name="${this.escape(s.name)}" title="${this.escape(s.path)} (${s.total_files} 文件, ${sizeStr})">${icon} ${this.escape(s.name)}${nestedBadge} (${s.total_files} 文件, ${sizeStr})</option>`;
        });
      } else if (levelIndex > 0) {
        // 无更深子目录，自动选定当前层
        targetSelect.innerHTML = optionsHtml;
        targetSelect.value = "__CURRENT__";
        this.onDiffSubLevelChange(side, levelIndex);
        return;
      } else {
        targetSelect.innerHTML = '<option value="">未检测到独立子包目录</option>';
        return;
      }

      targetSelect.innerHTML = optionsHtml;
    } catch (err) {
      targetSelect.innerHTML = `<option value="">加载失败: ${this.escape(err.message)}</option>`;
    }
  },

  onDiffSubLevelChange(side, levelIndex) {
    if (!this.diffSubCascade) this.initDiffSubCascade();

    const container = document.getElementById(`diff-sub-levels-${side}`);
    if (!container) return;
    const selects = Array.from(container.querySelectorAll("select"));
    const sel = selects[levelIndex];
    if (!sel) return;

    // 清理 levelIndex 之后的所有更深层下拉框
    for (let i = selects.length - 1; i > levelIndex; i--) {
      selects[i].remove();
    }

    const val = sel.value;
    const pathBar = document.getElementById(`diff-sub-path-bar-${side}`);
    const resetBtn = document.getElementById(`btn-reset-cascade-${side}`);
    const previewEl = document.getElementById(`diff-sub-preview-${side}`);

    if (!val) {
      if (levelIndex === 0) {
        this.diffSubCascade[side] = { selectedPath: "", pathStack: [] };
        if (pathBar) pathBar.style.display = "none";
        if (resetBtn) resetBtn.style.display = "none";
        if (previewEl) previewEl.style.display = "none";
      } else {
        const parentPath = this.diffSubCascade[side].pathStack[levelIndex - 1] || "";
        this.diffSubCascade[side].selectedPath = parentPath;
        this.diffSubCascade[side].pathStack = this.diffSubCascade[side].pathStack.slice(0, levelIndex);
        this.updateDiffSubCascadeUI(side);
      }
      return;
    }

    if (val === "__CURRENT__") {
      const parentPath = this.diffSubCascade[side].pathStack[levelIndex - 1] || "";
      this.diffSubCascade[side].selectedPath = parentPath;
      this.diffSubCascade[side].pathStack = this.diffSubCascade[side].pathStack.slice(0, levelIndex);
      this.updateDiffSubCascadeUI(side, true);
      return;
    }

    const opt = sel.options[sel.selectedIndex];
    const hasNested = opt?.getAttribute("data-has-nested") === "1";
    const totalFiles = opt?.getAttribute("data-files") || 0;
    const totalSize = parseInt(opt?.getAttribute("data-size") || "0", 10);
    const dirName = opt?.getAttribute("data-name") || val;

    this.diffSubCascade[side].selectedPath = val;
    this.diffSubCascade[side].pathStack = this.diffSubCascade[side].pathStack.slice(0, levelIndex);
    this.diffSubCascade[side].pathStack[levelIndex] = val;

    this.updateDiffSubCascadeUI(side, false, { totalFiles, totalSize, dirName });

    if (hasNested) {
      this.loadDiffSubLevel(side, val, levelIndex + 1);
    }
  },

  updateDiffSubArchivePreview(side) {
    this.updateDiffSubCascadeUI(side);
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

  async onDiffTimerangeArchiveChange() {
    const selArchive = document.getElementById("diff-timerange-archive");
    const archiveID = selArchive?.value;
    const selFile = document.getElementById("diff-timerange-file");
    const hintBox = document.getElementById("diff-timerange-hint-box");
    if (hintBox) hintBox.style.display = "none";

    if (!archiveID) {
      if (selFile) selFile.innerHTML = '<option value="">-- 请先选择日志归档包 --</option>';
      return;
    }

    if (selFile) selFile.innerHTML = '<option value="">⏳ 正在获取日志文件列表...</option>';

    try {
      const res = await this.api(`/api/archives/${archiveID}/files`);
      if (!res.ok) throw new Error(await res.text());
      const files = await res.json();

      const logFiles = (Array.isArray(files) ? files : []).filter(f => !f.is_directory);
      if (logFiles.length === 0) {
        if (selFile) selFile.innerHTML = '<option value="">未找到解压后的日志文件</option>';
        return;
      }

      let opts = '<option value="">-- 请选择日志文件 --</option>';
      logFiles.forEach(f => {
        const sizeStr = f.size > 1024 * 1024 ? `${(f.size / (1024 * 1024)).toFixed(1)} MB` : `${(f.size / 1024).toFixed(1)} KB`;
        opts += `<option value="${this.escape(f.relative_path)}" title="${this.escape(f.relative_path)} (${sizeStr})">📄 ${this.escape(f.relative_path)} (${sizeStr})</option>`;
      });

      if (selFile) {
        selFile.innerHTML = opts;
        if (logFiles.length > 0) {
          selFile.selectedIndex = 1;
          this.onDiffTimerangeFileChange();
        }
      }
    } catch (err) {
      if (selFile) selFile.innerHTML = `<option value="">加载文件列表失败: ${this.escape(err.message)}</option>`;
    }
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

    this.updateDiffParentPreview();
    this.initDiffSubCascade();
    this.resetDiffSubCascade('a');
    this.resetDiffSubCascade('b');

    if (!archiveID) {
      const selSubA = document.getElementById("diff-sub-archive-a");
      const selSubB = document.getElementById("diff-sub-archive-b");
      if (selSubA) selSubA.innerHTML = '<option value="">-- 请先选择外层日志包 --</option>';
      if (selSubB) selSubB.innerHTML = '<option value="">-- 请先选择外层日志包 --</option>';
      if (hint) hint.innerHTML = "";
      return;
    }

    const selSubA = document.getElementById("diff-sub-archive-a");
    const selSubB = document.getElementById("diff-sub-archive-b");
    if (selSubA) selSubA.innerHTML = '<option value="">正在探测包内子包与节点...</option>';
    if (selSubB) selSubB.innerHTML = '<option value="">正在探测包内子包与节点...</option>';
    if (hint) hint.innerHTML = "⏳ 正在扫描该压缩包内所有解压出来的独立子压缩包、多层嵌套包与子模块目录...";

    try {
      const res = await this.api(`/api/archives/${archiveID}/sub-archives`);
      if (!res.ok) throw new Error(await res.text());
      const subs = await res.json();

      if (!Array.isArray(subs) || subs.length === 0) {
        const emptyOpt = '<option value="">未检测到独立子包目录</option>';
        if (selSubA) selSubA.innerHTML = emptyOpt;
        if (selSubB) selSubB.innerHTML = emptyOpt;
        if (hint) {
          hint.innerHTML = '<span style="color: var(--warning);">⚠️ 该日志包内所有文件均直接平铺在根目录下，未检测到多个独立子包/节点模块。建议使用上方“跨日志包对比”模式。</span>';
        }
        return;
      }

      let subOpts = '<option value="">-- 请选择内部子包/根节点 (第 1 层) --</option>';
      subs.forEach(s => {
        const sizeStr = s.total_size > 1024 * 1024 ? `${(s.total_size / (1024 * 1024)).toFixed(1)} MB` : `${(s.total_size / 1024).toFixed(1)} KB`;
        const nestedBadge = s.has_nested ? " [可继续下钻 ↳]" : "";
        const icon = s.has_nested ? "📁" : "📄";
        subOpts += `<option value="${this.escape(s.path)}" data-has-nested="${s.has_nested ? '1' : '0'}" data-files="${s.total_files}" data-size="${s.total_size}" data-name="${this.escape(s.name)}" title="${this.escape(s.path)} (${s.total_files} 文件, ${sizeStr})">${icon} ${this.escape(s.name)}${nestedBadge} (${s.total_files} 文件, ${sizeStr})</option>`;
      });

      if (selSubA) selSubA.innerHTML = subOpts;
      if (selSubB) selSubB.innerHTML = subOpts;

      if (subs.length >= 2) {
        if (selSubA) {
          selSubA.selectedIndex = 1;
          this.onDiffSubLevelChange('a', 0);
        }
        if (selSubB) {
          selSubB.selectedIndex = 2;
          this.onDiffSubLevelChange('b', 0);
        }
        if (hint) {
          hint.innerHTML = `<span style="color: #34d399;">✔ 智能识别出该包内包含 <strong>${subs.length}</strong> 个内部子包/根节点，已自动为您预选前两项。若目录含深层嵌套，可在下方逐层继续下钻选择具体子模块。</span>`;
        }
      } else if (subs.length === 1) {
        if (selSubA) {
          selSubA.selectedIndex = 1;
          this.onDiffSubLevelChange('a', 0);
        }
        if (hint) {
          hint.innerHTML = `<span style="color: #fbbf24;">ℹ️ 该包仅探测到 1 个根级子模块 [${subs[0].name}]，您可点击继续下钻选择其内部不同的深层子模块进行同包对比。</span>`;
        }
      }
    } catch (err) {
      if (hint) hint.innerHTML = `<span style="color: var(--danger);">探测包内子包失败: ${this.escape(err.message)}</span>`;
    }
  },

  async executeDiffAnalysis() {
    const mode = document.querySelector('input[name="diff-mode"]:checked')?.value || "inter";
    let payload = {};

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
      resCard.style.display = "block";
      document.getElementById("diff-analyzed-at").innerText = `对比时间: ${new Date(data.analyzed_at).toLocaleTimeString()}`;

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
      document.getElementById("diff-stat-new-patterns").innerText = (data.new_templates ? data.new_templates.length : 0);

      document.getElementById("diff-summary-alert").innerText = data.summary_text;

      // 渲染独有新增异常模式
      const tbody = document.getElementById("diff-new-templates-tbody");
      if (data.new_templates && data.new_templates.length > 0) {
        tbody.innerHTML = data.new_templates.map(t => {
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
                   onclick="app.openViewerAndJump('${this.escape(targetArchID)}', '${this.escape(sampleFile)}', ${sampleLine})"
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

          return `
            <tr>
              <td><span class="badge badge-${lvl === 'error' || lvl === 'fatal' ? 'danger' : lvl === 'warn' ? 'warning' : 'muted'}">${t.level || 'INFO'}</span></td>
              <td><strong>${t.count}</strong> 次</td>
              <td><code style="color: #fbbf24; font-size: 11px; word-break: break-all;">${this.escape(t.pattern)}</code></td>
              <td>${sampleHtml}</td>
            </tr>
          `;
        }).join("");
      } else {
        tbody.innerHTML = `<tr><td colspan="4" style="text-align: center; color: var(--success); padding: 15px;">✔ 待测目标未见突发异质日志模式！</td></tr>`;
      }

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

  // ================= 日志全局检索 =================

  populateSearchArchiveSelect() {
    const sel = document.getElementById("search-archive-select");
    sel.innerHTML = '<option value="">-- 请选择日志包 --</option>';
    this.archives.forEach(a => {
      if (a.status === "ready") {
        const tagText = a.tags && a.tags.length > 0 ? ` [${a.tags.join(", ")}]` : "";
        sel.innerHTML += `<option value="${a.id}">${this.escape(a.filename)}${this.escape(tagText)} (${(a.size / (1024 * 1024)).toFixed(1)} MB)</option>`;
      }
    });
  },

  async doSearch(page = 1) {
    const archiveID = document.getElementById("search-archive-select").value;
    if (!archiveID) {
      alert("请先选择目标日志包");
      return;
    }

    const keyword = document.getElementById("search-keyword").value.trim();
    const level = document.getElementById("search-level").value;
    const filePath = document.getElementById("search-filepath").value.trim();
    const isRegex = document.getElementById("search-is-regex").checked;
    const caseSensitive = document.getElementById("search-case-sensitive").checked;
    const wholeWord = !!document.getElementById("search-whole-word")?.checked;
    const contextLines = parseInt(document.getElementById("search-context-lines").value, 10);

    const btn = document.getElementById("btn-exec-search");
    btn.disabled = true;
    btn.innerText = "检索中...";

    const resCard = document.getElementById("search-results-card");
    const hitsContainer = document.getElementById("search-hits-container");

    try {
      const res = await this.api("/api/search", "POST", {
        archive_id: archiveID,
        keyword,
        level,
        file_path: filePath,
        is_regex: isRegex,
        case_sensitive: caseSensitive,
        whole_word: wholeWord,
        context_lines: contextLines,
        page,
        page_size: 50,
      });

      if (!res.ok) {
        throw new Error(await res.text());
      }

      const data = await res.json();
      resCard.style.display = "block";
      document.getElementById("search-cost-badge").innerText = `耗时 ${data.cost_ms} ms`;
      document.getElementById("search-result-title").innerText = `检索结果 (找到 ${data.total_hits} 处匹配)`;

      if (keyword) {
        this.saveRecentSearch(keyword);
      }

      this.renderSearchHistogram(data.histogram, data.extracted_traces);
      this.renderSearchHits(data.hits, keyword, isRegex, caseSensitive, wholeWord);
    } catch (e) {
      this.toastError("检索失败: " + e.message);
    } finally {
      btn.disabled = false;
      btn.innerText = "🔎 执行检索";
    }
  },

  renderSearchHistogram(histogram, traces) {
    const histCard = document.getElementById("search-histogram-card");
    const chart = document.getElementById("search-histogram-chart");
    const traceChips = document.getElementById("search-trace-chips");
    const traceList = document.getElementById("search-trace-list");
    if (!histCard || !chart) return;

    if (!histogram || histogram.length === 0) {
      histCard.style.display = "none";
      return;
    }

    histCard.style.display = "block";
    let maxCount = 1;
    histogram.forEach(b => {
      if (b.total_count > maxCount) maxCount = b.total_count;
    });

    let barsHtml = `<div style="display: flex; align-items: flex-end; width: 100%; height: 80px; gap: 3px; padding-bottom: 20px; box-sizing: border-box; position: relative;">`;

    histogram.forEach((b, i) => {
      const heightPercent = Math.max(8, Math.round((b.total_count / maxCount) * 100));
      const timeShort = b.timestamp.length >= 16 ? b.timestamp.substring(11, 16) : b.timestamp;
      barsHtml += `
        <div style="flex: 1; height: 100%; display: flex; flex-direction: column; justify-content: flex-end; position: relative; cursor: pointer;" 
             title="时间: ${b.timestamp}\n总计: ${b.total_count} 条\nFATAL: ${b.fatal_count} | ERROR: ${b.error_count} | WARN: ${b.warn_count} | INFO: ${b.info_count}\n点击快速聚焦" 
             onclick="app.zoomHistogram('${b.timestamp}')">
          <div style="width: 100%; height: ${heightPercent}%; display: flex; flex-direction: column; border-radius: 2px; overflow: hidden; background: #334155;">
            ${b.fatal_count > 0 ? `<div style="height: ${(b.fatal_count / b.total_count)*100}%; background: #ef4444;"></div>` : ''}
            ${b.error_count > 0 ? `<div style="height: ${(b.error_count / b.total_count)*100}%; background: #f59e0b;"></div>` : ''}
            ${b.warn_count > 0 ? `<div style="height: ${(b.warn_count / b.total_count)*100}%; background: #fbbf24;"></div>` : ''}
            ${b.info_count > 0 ? `<div style="height: ${(b.info_count / b.total_count)*100}%; background: #38bdf8;"></div>` : ''}
          </div>
          ${i % Math.ceil(histogram.length / 6) === 0 ? `<span style="position: absolute; bottom: 0; left: 0; font-size: 10px; color: var(--text-dim); white-space: nowrap;">${timeShort}</span>` : ''}
        </div>
      `;
    });
    barsHtml += `</div>`;
    chart.innerHTML = barsHtml;

    // 渲染识别出的 TraceID
    if (traces && traces.length > 0) {
      traceChips.style.display = "block";
      traceList.innerHTML = traces.map(tr => `
        <button type="button" class="btn btn-secondary btn-xs" style="font-family: monospace; font-size: 11px; padding: 2px 8px; border-radius: 12px; background: rgba(56, 189, 248, 0.15); border-color: #38bdf8; color: #38bdf8;" onclick="app.drillDownTrace('${this.escape(tr)}')">
          🔗 ${this.escape(tr)}
        </button>
      `).join("");
    } else {
      traceChips.style.display = "none";
    }
  },

  drillDownTrace(traceID) {
    const kwInput = document.getElementById("search-keyword");
    if (kwInput) {
      kwInput.value = traceID;
      document.getElementById("search-is-regex").checked = false;
      document.getElementById("search-whole-word").checked = false;
      this.doSearch(1);
    }
  },

  zoomHistogram(timestamp) {
    if (!timestamp) return;
    const timeMatch = timestamp.substring(0, 16);
    const kwInput = document.getElementById("search-keyword");
    if (kwInput) {
      if (!kwInput.value.includes(timeMatch)) {
        kwInput.value = kwInput.value ? `${kwInput.value.trim()} ${timeMatch}` : timeMatch;
      }
      this.toastInfo(`已聚焦所选波峰时段 [${timeMatch}] 并联动检索`);
      this.doSearch(1);
    }
  },

  renderSearchHits(hits, keyword, isRegex = false, caseSensitive = false, wholeWord = false) {
    const container = document.getElementById("search-hits-container");
    container.innerHTML = "";

    if (!hits || hits.length === 0) {
      container.innerHTML = `<p style="text-align: center; color: var(--text-dim); padding: 30px;">未匹配到符合条件的日志行</p>`;
      return;
    }

    hits.forEach(h => {
      const div = document.createElement("div");
      div.className = "search-hit-item";

      // 自动提取 TraceID
      const traceMatch = h.content.match(/(?:trace_?id|request_?id|req_?id)[=:]\s*([a-zA-Z0-9_-]+)/i);
      const traceID = traceMatch ? traceMatch[1] : "";

      let highlighted = this.escape(h.content);
      if (keyword) {
        let pattern = isRegex ? keyword : this.escapeRegex(keyword);
        if (wholeWord) {
          pattern = `\\b(?:${pattern})\\b`;
        }
        try {
          const reg = new RegExp(`(${pattern})`, caseSensitive ? "g" : "gi");
          highlighted = highlighted.replace(reg, '<span class="highlight">$1</span>');
        } catch (e) {}
      }

      let ctxHtml = "";
      if (h.context_before && h.context_before.length > 0) {
        ctxHtml += `<div class="hit-context">${h.context_before.map(l => this.escape(l)).join("<br>")}</div>`;
      }
      ctxHtml += `<div class="hit-line-content">${highlighted}</div>`;
      if (h.context_after && h.context_after.length > 0) {
        ctxHtml += `<div class="hit-context">${h.context_after.map(l => this.escape(l)).join("<br>")}</div>`;
      }

      const searchArchID = h.archive_id || document.getElementById("search-archive-select")?.value || "";
      div.innerHTML = `
        <div class="hit-header">
          <span><code>${this.escape(h.file_path)} : 第 ${h.line_number} 行</code></span>
          <div style="display: flex; align-items: center; gap: 6px;">
            ${traceID ? `
              <button class="btn btn-xs" style="background: rgba(56, 189, 248, 0.15); color: #38bdf8; border: 1px solid #38bdf8;" title="点击穿透下钻此 TraceID 调用链" onclick="app.drillDownTrace('${this.escape(traceID)}')">🔗 Trace: ${this.escape(traceID)}</button>
            ` : ''}
            ${searchArchID ? `
              <button class="btn btn-primary btn-xs" title="在解包查看器中定位此行并阅读上下文" onclick="app.openViewerAndJump('${searchArchID}', '${this.escape(h.file_path)}', ${h.line_number}, '${this.escape(keyword || '')}')">👁️ 定位查看</button>
              <button class="btn btn-secondary btn-xs" title="下载此日志文件" onclick="app.downloadFile('${searchArchID}', '${this.escape(h.file_path)}')">📥 下载日志</button>
            ` : ''}
            <span class="badge ${h.level === "ERROR" || h.level === "FATAL" ? "badge-danger" : h.level === "WARN" ? "badge-warning" : "badge-muted"}">${h.level}</span>
            <span style="color: var(--text-dim); font-size: 11px; margin-left: 4px;">${h.timestamp || ""}</span>
          </div>
        </div>
        ${ctxHtml}
      `;
      container.appendChild(div);
    });
  },

  // ================= 规则管理 =================

  async loadRules() {
    try {
      const res = await this.api("/api/rules");
      if (res.ok) {
        this.rules = await res.json();
        this.renderRules();
      }
    } catch (e) {
      console.error(e);
    }
  },

  onRulesSearchInput(q) {
    this.rulesSearchQuery = (q || "").trim();
    this.rulesCurrentPage = 1;
    this.renderRules();
  },

  renderRules() {
    const tbody = document.querySelector("#table-rules tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    let list = this.rules || [];
    if (this.rulesSearchQuery) {
      const q = this.rulesSearchQuery.toLowerCase();
      list = list.filter(r => {
        return (r.name && r.name.toLowerCase().includes(q)) ||
               (r.pattern && r.pattern.toLowerCase().includes(q)) ||
               (r.storage_type && r.storage_type.toLowerCase().includes(q)) ||
               (r.description && r.description.toLowerCase().includes(q)) ||
               (r.suggestion && r.suggestion.toLowerCase().includes(q)) ||
               (r.file_path_pattern && r.file_path_pattern.toLowerCase().includes(q));
      });
    }

    const totalCount = list.length;
    const totalPages = Math.max(1, Math.ceil(totalCount / this.rulesPageSize));
    if (this.rulesCurrentPage > totalPages) this.rulesCurrentPage = totalPages;
    if (this.rulesCurrentPage < 1) this.rulesCurrentPage = 1;

    const start = (this.rulesCurrentPage - 1) * this.rulesPageSize;
    const pagedList = list.slice(start, start + this.rulesPageSize);

    if (pagedList.length === 0) {
      tbody.innerHTML = `<tr><td colspan="10" style="text-align: center; color: var(--text-dim); padding: 30px;">未找到匹配条件的故障规则</td></tr>`;
    } else {
      pagedList.forEach(r => {
        const tr = document.createElement("tr");
        const sevClass = (r.severity || "info").toLowerCase();
        const pathScope = r.file_path_pattern 
          ? `<code style="font-size: 11px; color: #38bdf8; background: rgba(56, 189, 248, 0.1); padding: 2px 6px; border-radius: 4px;">${this.escape(r.file_path_pattern)}</code>`
          : `<span class="badge badge-muted">全部日志</span>`;

        let mappingBadge = "";
        const mapKeys = r.value_mapping ? Object.keys(r.value_mapping) : [];
        if (mapKeys.length > 0) {
          const mapSummary = mapKeys.map(k => `${k} ➔ ${r.value_mapping[k]}`).join("\n");
          mappingBadge = `<div style="margin-top: 4px;"><span class="badge badge-info" style="font-size: 10px; cursor: help;" title="${this.escape(mapSummary)}">🔀 含 ${mapKeys.length} 组映射转换</span></div>`;
        }

        const descText = r.description ? `<div style="font-size: 12px; color: var(--text-primary); margin-bottom: 2px;">${this.escape(r.description)}</div>` : `<span style="color: var(--text-dim); font-size: 11px;">无描述模板</span>`;

        tr.innerHTML = `
          <td><strong>${this.escape(r.name)}</strong></td>
          <td><span class="badge badge-info">${r.storage_type}</span></td>
          <td><span class="badge badge-${sevClass}">${r.severity}</span></td>
          <td><code style="font-size: 11px;">${this.escape(r.pattern)}</code></td>
          <td>${pathScope}</td>
          <td><span class="badge badge-muted">${r.is_regex ? "正则" : "关键词"}</span></td>
          <td style="max-width: 260px;">${descText}${mappingBadge}</td>
          <td style="max-width: 260px; font-size: 12px; color: var(--text-muted);">${this.escape(r.suggestion)}</td>
          <td><span class="badge ${r.enabled ? "badge-success" : "badge-muted"}">${r.enabled ? "已启用" : "已禁用"}</span></td>
          <td>
            ${this.currentUser?.role === "admin" ? `
              <div style="display: flex; gap: 6px;">
                <button class="btn btn-secondary btn-sm" onclick="app.openEditRuleModal('${r.id}')">编辑</button>
                <button class="btn btn-danger btn-sm" onclick="app.deleteRule('${r.id}')">删除</button>
              </div>
            ` : '-'}
          </td>
        `;
        tbody.appendChild(tr);
      });
    }

    this.renderRulesPagination(totalCount, totalPages);
  },

  renderRulesPagination(totalCount, totalPages) {
    const container = document.getElementById("rules-pagination");
    if (!container) return;

    container.innerHTML = `
      <div style="display: flex; align-items: center; gap: 12px; flex-wrap: wrap;">
        <span>共 <strong>${totalCount}</strong> 条特征规则</span>
        <span>第 <strong>${this.rulesCurrentPage}</strong> / <strong>${totalPages}</strong> 页</span>
        <label style="display: inline-flex; align-items: center; gap: 4px; font-size: 12px; margin-bottom: 0;">
          每页显示:
          <select class="form-control form-control-sm" style="width: 75px; display: inline-block; padding: 2px 6px; height: 26px;" onchange="app.changeRulesPageSize(this.value)">
            <option value="10" ${this.rulesPageSize === 10 ? 'selected' : ''}>10 条</option>
            <option value="20" ${this.rulesPageSize === 20 ? 'selected' : ''}>20 条</option>
            <option value="50" ${this.rulesPageSize === 50 ? 'selected' : ''}>50 条</option>
          </select>
        </label>
      </div>
      <div style="display: flex; gap: 6px;">
        <button class="btn btn-secondary btn-sm" ${this.rulesCurrentPage <= 1 ? 'disabled style="opacity:0.5; cursor:not-allowed;"' : ''} onclick="app.changeRulesPage(${this.rulesCurrentPage - 1})">◀ 上一页</button>
        <button class="btn btn-secondary btn-sm" ${this.rulesCurrentPage >= totalPages ? 'disabled style="opacity:0.5; cursor:not-allowed;"' : ''} onclick="app.changeRulesPage(${this.rulesCurrentPage + 1})">下一页 ▶</button>
      </div>
    `;
  },

  changeRulesPage(page) {
    this.rulesCurrentPage = page;
    this.renderRules();
  },

  changeRulesPageSize(size) {
    this.rulesPageSize = parseInt(size, 10) || 10;
    this.rulesCurrentPage = 1;
    this.renderRules();
  },

  addRuleMappingRow(key = "", val = "") {
    const list = document.getElementById("rule-mapping-list");
    if (!list) return;
    const row = document.createElement("div");
    row.className = "rule-mapping-row";
    row.style = "display: flex; gap: 6px; align-items: center;";
    row.innerHTML = `
      <input type="text" class="form-control form-control-sm rule-map-key" placeholder="原值(如 0x15)" value="${this.escape(key)}" style="flex: 1; font-size: 12px; font-family: monospace;">
      <span style="color: var(--text-dim); font-size: 12px;">➔</span>
      <input type="text" class="form-control form-control-sm rule-map-val" placeholder="翻译结论(如 SCSI底层响应超时重置)" value="${this.escape(val)}" style="flex: 1.5; font-size: 12px;">
      <button type="button" class="btn btn-danger btn-xs" onclick="this.parentElement.remove()" style="padding: 2px 6px;">✕</button>
    `;
    list.appendChild(row);
  },

  openCreateRuleModal() {
    document.getElementById("rule-id").value = "";
    document.getElementById("rule-name").value = "";
    document.getElementById("rule-storage").value = "Ceph";
    document.getElementById("rule-severity").value = "FATAL";
    document.getElementById("rule-pattern").value = "";
    document.getElementById("rule-is-regex").checked = true;
    document.getElementById("rule-file-path-pattern").value = "";
    document.getElementById("rule-desc").value = "";
    document.getElementById("rule-suggestion").value = "";

    const mappingList = document.getElementById("rule-mapping-list");
    if (mappingList) mappingList.innerHTML = "";

    this.openModal("modal-rule");
  },

  openEditRuleModal(id) {
    const r = this.rules.find(item => item.id === id);
    if (!r) return;
    document.getElementById("rule-id").value = r.id;
    document.getElementById("rule-name").value = r.name || "";
    document.getElementById("rule-storage").value = r.storage_type || "Generic";
    document.getElementById("rule-severity").value = r.severity || "CRITICAL";
    document.getElementById("rule-pattern").value = r.pattern || "";
    document.getElementById("rule-is-regex").checked = !!r.is_regex;
    document.getElementById("rule-file-path-pattern").value = r.file_path_pattern || "";
    document.getElementById("rule-desc").value = r.description || "";
    document.getElementById("rule-suggestion").value = r.suggestion || "";

    const mappingList = document.getElementById("rule-mapping-list");
    if (mappingList) {
      mappingList.innerHTML = "";
      if (r.value_mapping && typeof r.value_mapping === "object") {
        Object.entries(r.value_mapping).forEach(([k, v]) => {
          this.addRuleMappingRow(k, v);
        });
      }
    }

    this.openModal("modal-rule");
  },

  async submitRule() {
    const id = document.getElementById("rule-id").value.trim();
    const name = document.getElementById("rule-name").value.trim();
    const storageType = document.getElementById("rule-storage").value;
    const severity = document.getElementById("rule-severity").value;
    const pattern = document.getElementById("rule-pattern").value.trim();
    const isRegex = document.getElementById("rule-is-regex").checked;
    const filePathPattern = document.getElementById("rule-file-path-pattern").value.trim();
    const desc = document.getElementById("rule-desc").value.trim();
    const sugg = document.getElementById("rule-suggestion").value.trim();

    // 收集 ValueMapping
    const mapping = {};
    document.querySelectorAll("#rule-mapping-list .rule-mapping-row").forEach(row => {
      const k = row.querySelector(".rule-map-key")?.value?.trim();
      const v = row.querySelector(".rule-map-val")?.value?.trim();
      if (k && v) {
        mapping[k] = v;
      }
    });

    try {
      const payload = {
        name,
        storage_type: storageType,
        severity,
        pattern,
        is_regex: isRegex,
        file_path_pattern: filePathPattern,
        description: desc,
        value_mapping: mapping,
        suggestion: sugg,
        enabled: true,
      };

      const url = id ? `/api/rules/${id}` : "/api/rules";
      const method = id ? "PUT" : "POST";
      const res = await this.api(url, method, payload);
      if (!res.ok) throw new Error(await res.text());
      this.closeModal("modal-rule");
      this.loadRules();
    } catch (e) {
      alert("保存规则失败: " + e.message);
    }
  },

  async deleteRule(id) {
    if (!confirm("确定要删除该故障规则吗？")) return;
    await this.api(`/api/rules/${id}`, "DELETE");
    this.loadRules();
  },

  exportRulesTemplate() {
    window.location.href = "/api/rules/export";
  },

  triggerImportRules() {
    const input = document.getElementById("input-import-rules");
    if (input) input.click();
  },

  async handleImportRulesFile(event) {
    const file = event.target.files && event.target.files[0];
    if (!file) return;
    const formData = new FormData();
    formData.append("file", file);

    try {
      const res = await this.api("/api/rules/import", "POST", formData);
      if (!res.ok) throw new Error(await res.text());
      const data = await res.json();
      alert(`✔ 规则导入成功！新增 ${data.added || 0} 条，更新 ${data.updated || 0} 条规则`);
      this.loadRules();
    } catch (e) {
      alert("导入规则失败: " + e.message);
    } finally {
      event.target.value = "";
    }
  },

  async resetDefaultRules() {
    if (!confirm("确定要恢复官方内置的 Ceph / HDFS / MinIO 预设规则库吗？")) return;
    await this.api("/api/rules/reset-defaults", "POST");
    this.loadRules();
  },

  // ================= 误报过滤规则独立页面管理 =================

  onNoiseSearchInput(q) {
    this.noiseSearchQuery = (q || "").trim();
    this.noiseCurrentPage = 1;
    this.renderNoisePageRules();
  },

  async loadNoiseRules() {
    try {
      const res = await this.api("/api/ai/noise");
      if (res.ok) {
        const rules = await res.json();
        this.cachedNoiseRules = Array.isArray(rules) ? rules : [];
        if (this._currentKnowledgeData) {
          this._currentKnowledgeData.noise_rules = this.cachedNoiseRules;
        }
        this.renderNoisePageRules();
        this.updateKnowledgeBadges();
      }
    } catch (e) {
      console.error("加载误报规则失败:", e);
    }
  },

  renderNoisePageRules() {
    const tbody = document.querySelector("#table-noise-page tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    let list = this.cachedNoiseRules || [];
    if (this.noiseSearchQuery) {
      const q = this.noiseSearchQuery.toLowerCase();
      list = list.filter(r => {
        return (r.pattern && r.pattern.toLowerCase().includes(q)) ||
               (r.file_path_pattern && r.file_path_pattern.toLowerCase().includes(q)) ||
               (r.reason && r.reason.toLowerCase().includes(q)) ||
               (r.match_type && r.match_type.toLowerCase().includes(q)) ||
               (r.storage_type && r.storage_type.toLowerCase().includes(q));
      });
    }

    const totalCount = list.length;
    const totalPages = Math.max(1, Math.ceil(totalCount / this.noisePageSize));
    if (this.noiseCurrentPage > totalPages) this.noiseCurrentPage = totalPages;
    if (this.noiseCurrentPage < 1) this.noiseCurrentPage = 1;

    const start = (this.noiseCurrentPage - 1) * this.noisePageSize;
    const pagedList = list.slice(start, start + this.noisePageSize);

    if (pagedList.length === 0) {
      tbody.innerHTML = `<tr><td colspan="7" style="text-align: center; color: var(--text-dim); padding: 30px;">未检索到匹配的误报过滤规则</td></tr>`;
    } else {
      pagedList.forEach(r => {
        const tr = document.createElement("tr");
        const mType = (r.match_type || 'exact').toLowerCase();
        let badgeHtml = '<span class="badge badge-success" style="font-size:10px;">exact O(1)</span>';
        if (mType === 'normalized') badgeHtml = '<span class="badge badge-primary" style="font-size:10px;">norm O(1)</span>';
        else if (mType === 'contains') badgeHtml = '<span class="badge badge-warning" style="font-size:10px;">contains</span>';
        else if (mType === 'prefix') badgeHtml = '<span class="badge badge-info" style="font-size:10px;">prefix</span>';
        else if (mType === 'regex') badgeHtml = '<span class="badge badge-secondary" style="font-size:10px;">regex</span>';

        const fileScope = (r.file_path_pattern && r.file_path_pattern.trim())
          ? `<code style="font-size: 11px; color: #60a5fa;" title="${this.escape(r.file_path_pattern)}">${this.escape(r.file_path_pattern)}</code>`
          : `<span style="color: var(--text-dim); font-size: 11px;">&lt;全局免检&gt;</span>`;

        tr.innerHTML = `
          <td>
            ${badgeHtml}
            <div style="font-size: 10px; color: var(--text-dim); margin-top: 3px; font-family: monospace;">${this.escape(r.id || '')}</div>
          </td>
          <td>
            <div style="max-height: 48px; overflow: hidden; text-overflow: ellipsis; white-space: pre-wrap; font-family: monospace; font-size: 11px; color: #f87171;" title="${this.escape(r.pattern)}">${this.escape(r.pattern)}</div>
          </td>
          <td>${fileScope}</td>
          <td style="font-size: 12px; color: var(--text-muted);">${this.escape(r.reason)}</td>
          <td><span class="badge badge-muted">${this.escape(r.storage_type || 'ALL')}</span></td>
          <td>
            <span class="badge ${r.enabled !== false ? 'badge-success' : 'badge-danger'}" style="font-size:10px; cursor:pointer;" onclick="app.toggleNoiseRuleEnabled('${this.escape(r.id || '')}', ${r.enabled === false})" title="点击切换启用状态">
              ${r.enabled !== false ? '已启用' : '已禁用'}
            </span>
          </td>
          <td>
            <div style="display: flex; gap: 4px;">
              <button class="btn btn-secondary btn-xs" onclick="app.openEditNoiseModalById('${this.escape(r.id || '')}')">编辑</button>
              <button class="btn btn-danger btn-xs" onclick="app.deleteNoiseRuleById('${this.escape(r.id || '')}')">删除</button>
            </div>
          </td>
        `;
        tbody.appendChild(tr);
      });
    }

    this.renderNoisePagination(totalCount, totalPages);
  },

  renderNoisePagination(totalCount, totalPages) {
    const container = document.getElementById("noise-pagination");
    if (!container) return;

    container.innerHTML = `
      <div style="display: flex; align-items: center; gap: 12px; flex-wrap: wrap;">
        <span>共 <strong>${totalCount}</strong> 条误报抑制规则</span>
        <span>第 <strong>${this.noiseCurrentPage}</strong> / <strong>${totalPages}</strong> 页</span>
        <label style="display: inline-flex; align-items: center; gap: 4px; font-size: 12px; margin-bottom: 0;">
          每页显示:
          <select class="form-control form-control-sm" style="width: 75px; display: inline-block; padding: 2px 6px; height: 26px;" onchange="app.changeNoisePageSize(this.value)">
            <option value="10" ${this.noisePageSize === 10 ? 'selected' : ''}>10 条</option>
            <option value="20" ${this.noisePageSize === 20 ? 'selected' : ''}>20 条</option>
            <option value="50" ${this.noisePageSize === 50 ? 'selected' : ''}>50 条</option>
          </select>
        </label>
      </div>
      <div style="display: flex; gap: 6px;">
        <button class="btn btn-secondary btn-sm" ${this.noiseCurrentPage <= 1 ? 'disabled style="opacity:0.5; cursor:not-allowed;"' : ''} onclick="app.changeNoisePage(${this.noiseCurrentPage - 1})">◀ 上一页</button>
        <button class="btn btn-secondary btn-sm" ${this.noiseCurrentPage >= totalPages ? 'disabled style="opacity:0.5; cursor:not-allowed;"' : ''} onclick="app.changeNoisePage(${this.noiseCurrentPage + 1})">下一页 ▶</button>
      </div>
    `;
  },

  changeNoisePage(page) {
    this.noiseCurrentPage = page;
    this.renderNoisePageRules();
  },

  changeNoisePageSize(size) {
    this.noisePageSize = parseInt(size, 10) || 10;
    this.noiseCurrentPage = 1;
    this.renderNoisePageRules();
  },

  openEditNoiseModalById(id) {
    const r = this.cachedNoiseRules.find(item => item.id === id);
    if (!r) return;
    const titleEl = document.getElementById("modal-noise-edit-title");
    if (titleEl) titleEl.textContent = `编辑误报抑制规则 (${r.id || '未知ID'})`;
    const idEl = document.getElementById("noise-edit-id");
    if (idEl) idEl.value = r.id || "";
    const matchTypeEl = document.getElementById("noise-edit-match-type");
    if (matchTypeEl) matchTypeEl.value = r.match_type || "exact";
    const fileEl = document.getElementById("noise-edit-filepath");
    if (fileEl) fileEl.value = r.file_path_pattern || "";
    const patternEl = document.getElementById("noise-edit-pattern");
    if (patternEl) patternEl.value = r.pattern || "";
    const storageTypeEl = document.getElementById("noise-edit-storage-type");
    if (storageTypeEl) storageTypeEl.value = r.storage_type || "ALL";
    const reasonEl = document.getElementById("noise-edit-reason");
    if (reasonEl) reasonEl.value = r.reason || "";
    const enabledEl = document.getElementById("noise-edit-enabled");
    if (enabledEl) enabledEl.checked = r.enabled !== false;

    this.onNoiseMatchTypeChange();
    this.openModal("modal-ai-noise-edit");
  },

  async deleteNoiseRuleById(id) {
    if (!id || !confirm(`确定要删除该误报抑制规则吗？\nID: ${id}\n删除后此特征将重新参与故障诊断与突变告警。`)) return;
    try {
      const res = await this.api(`/api/ai/noise?id=${encodeURIComponent(id)}`, "DELETE");
      if (!res.ok) throw new Error(await res.text());
      this.loadNoiseRules();
    } catch (e) {
      alert("删除误报规则失败: " + e.message);
    }
  },

  async toggleNoiseRuleEnabled(id, enabled) {
    const r = this.cachedNoiseRules.find(item => item.id === id);
    if (!r) return;
    try {
      const payload = {
        id: r.id,
        match_type: r.match_type || "exact",
        pattern: r.pattern,
        file_path_pattern: r.file_path_pattern || "",
        storage_type: r.storage_type || "ALL",
        reason: r.reason || "",
        enabled: enabled,
      };
      const res = await this.api("/api/ai/noise", "POST", payload);
      if (!res.ok) throw new Error(await res.text());
      this.loadNoiseRules();
    } catch (e) {
      alert("更新状态失败: " + e.message);
    }
  },

  importNoiseRules(event) {
    this.handleNoiseFileImport(event);
  },

  async resetDefaultRules() {
    if (!confirm("确定要恢复官方内置的 Ceph / HDFS / MinIO 预设规则库吗？")) return;
    await this.api("/api/rules/reset-defaults", "POST");
    this.loadRules();
  },

  // ================= 预处理与模式泛化定制规则管理 =================

  async loadPreprocessRules() {
    try {
      const res = await this.api("/api/preprocess/rules");
      if (res.ok) {
        this.preprocessRules = await res.json();
        this.renderPreprocessRules();
      }
    } catch (e) {
      console.error("加载预处理规则失败:", e);
    }
  },

  renderPreprocessRules() {
    const tbody = document.querySelector("#table-preprocess-rules tbody");
    if (!tbody) return;
    tbody.innerHTML = "";

    if (!this.preprocessRules || this.preprocessRules.length === 0) {
      tbody.innerHTML = `<tr><td colspan="8" style="text-align: center; color: var(--text-dim); padding: 20px;">暂无自定义预处理规则，点击右上角“添加预处理规则”创建</td></tr>`;
      return;
    }

    this.preprocessRules.forEach(r => {
      const tr = document.createElement("tr");
      const isMask = r.type === "mask";
      const typeBadge = isMask
        ? `<span class="badge badge-info" style="font-size: 11px;">🎭 变量掩码 (mask)</span>`
        : `<span class="badge badge-warning" style="font-size: 11px;">🏷️ 级别重映射 (level_mapping)</span>`;

      let targetHtml = "";
      if (isMask) {
        targetHtml = `<code style="color: #38bdf8; font-weight: 600;">${this.escape(r.target_value || "<*>")}</code>`;
      } else {
        const sevClass = (r.target_value || "ERROR").toLowerCase();
        targetHtml = `<span class="badge badge-${sevClass}">${this.escape(r.target_value)}</span>`;
      }

      const enabledBadge = r.enabled
        ? `<span class="badge badge-success" style="cursor: pointer;" onclick="app.togglePreprocessRule('${r.id}', false)" title="点击快速禁用">已启用</span>`
        : `<span class="badge badge-muted" style="cursor: pointer;" onclick="app.togglePreprocessRule('${r.id}', true)" title="点击快速启用">已禁用</span>`;

      tr.innerHTML = `
        <td><strong>${this.escape(r.name)}</strong></td>
        <td>${typeBadge}</td>
        <td><code style="font-size: 11px; color: #a5b4fc; background: rgba(99, 102, 241, 0.1); padding: 2px 6px; border-radius: 4px;">${this.escape(r.pattern)}</code></td>
        <td>${targetHtml}</td>
        <td><span style="font-family: monospace; font-size: 12px;">${r.priority ?? 10}</span></td>
        <td style="max-width: 260px; font-size: 12px; color: var(--text-muted);">${this.escape(r.description || "-")}</td>
        <td>${enabledBadge}</td>
        <td>
          ${this.currentUser?.role === "admin" ? `
            <div style="display: flex; gap: 6px;">
              <button class="btn btn-secondary btn-sm" onclick="app.openEditPreprocessRuleModal('${r.id}')">编辑</button>
              <button class="btn btn-danger btn-sm" onclick="app.deletePreprocessRule('${r.id}')">删除</button>
            </div>
          ` : '-'}
        </td>
      `;
      tbody.appendChild(tr);
    });
  },

  onPreprocessRuleTypeChange() {
    const type = document.getElementById("preprocess-rule-type").value;
    const targetLabel = document.getElementById("label-preprocess-target");
    const targetInput = document.getElementById("preprocess-rule-target");
    const helpText = document.getElementById("preprocess-target-help");

    if (type === "mask") {
      targetLabel.innerText = "目标替换掩码 *";
      targetInput.placeholder = "默认 <*>";
      if (!targetInput.value || targetInput.value === "ERROR" || targetInput.value === "FATAL" || targetInput.value === "WARN") {
        targetInput.value = "<*>";
      }
      helpText.innerHTML = "匹配到的模式部分将被泛化替换为此内容，通常固定为 <code>&lt;*&gt;</code>。";
    } else {
      targetLabel.innerText = "重映射日志级别 *";
      targetInput.placeholder = "如 ERROR, FATAL, WARN, INFO, DEBUG";
      if (!targetInput.value || targetInput.value === "<*>") {
        targetInput.value = "ERROR";
      }
      helpText.innerHTML = "当日志命中此正则表达式时，强制将日志级别提升或重定向为该级别（如 <code>ERROR</code>）。";
    }
  },

  openCreatePreprocessRuleModal() {
    document.getElementById("preprocess-rule-id").value = "";
    document.getElementById("preprocess-rule-name").value = "";
    document.getElementById("preprocess-rule-type").value = "mask";
    document.getElementById("preprocess-rule-priority").value = "10";
    document.getElementById("preprocess-rule-pattern").value = "";
    document.getElementById("preprocess-rule-target").value = "<*>";
    document.getElementById("preprocess-rule-desc").value = "";
    document.getElementById("preprocess-rule-enabled").checked = true;
    this.onPreprocessRuleTypeChange();
    this.openModal("modal-preprocess-rule");
  },

  openEditPreprocessRuleModal(id) {
    const r = this.preprocessRules.find(item => item.id === id);
    if (!r) return;
    document.getElementById("preprocess-rule-id").value = r.id;
    document.getElementById("preprocess-rule-name").value = r.name || "";
    document.getElementById("preprocess-rule-type").value = r.type || "mask";
    document.getElementById("preprocess-rule-priority").value = r.priority ?? 10;
    document.getElementById("preprocess-rule-pattern").value = r.pattern || "";
    document.getElementById("preprocess-rule-target").value = r.target_value || (r.type === "mask" ? "<*>" : "ERROR");
    document.getElementById("preprocess-rule-desc").value = r.description || "";
    document.getElementById("preprocess-rule-enabled").checked = !!r.enabled;
    this.onPreprocessRuleTypeChange();
    this.openModal("modal-preprocess-rule");
  },

  async submitPreprocessRule() {
    const id = document.getElementById("preprocess-rule-id").value.trim();
    const name = document.getElementById("preprocess-rule-name").value.trim();
    const type = document.getElementById("preprocess-rule-type").value;
    const priority = parseInt(document.getElementById("preprocess-rule-priority").value) || 10;
    const pattern = document.getElementById("preprocess-rule-pattern").value.trim();
    const targetValue = document.getElementById("preprocess-rule-target").value.trim();
    const description = document.getElementById("preprocess-rule-desc").value.trim();
    const enabled = document.getElementById("preprocess-rule-enabled").checked;

    if (!name || !pattern || !targetValue) {
      alert("请填写完整的规则名称、正则表达式和目标值！");
      return;
    }

    try {
      const payload = {
        name,
        type,
        priority,
        pattern,
        target_value: targetValue,
        description,
        enabled,
      };

      const url = id ? `/api/preprocess/rules/${id}` : "/api/preprocess/rules";
      const method = id ? "PUT" : "POST";
      const res = await this.api(url, method, payload);
      if (!res.ok) throw new Error(await res.text());

      this.closeModal("modal-preprocess-rule");
      this.loadPreprocessRules();
    } catch (e) {
      alert("保存预处理规则失败: " + e.message);
    }
  },

  async togglePreprocessRule(id, enabled) {
    const r = this.preprocessRules.find(item => item.id === id);
    if (!r) return;
    try {
      const payload = { ...r, enabled };
      const res = await this.api(`/api/preprocess/rules/${id}`, "PUT", payload);
      if (!res.ok) throw new Error(await res.text());
      this.loadPreprocessRules();
    } catch (e) {
      alert("更新规则状态失败: " + e.message);
    }
  },

  async deletePreprocessRule(id) {
    if (!confirm("确定要删除该预处理规则吗？删除后将不再对新聚类生效。")) return;
    try {
      const res = await this.api(`/api/preprocess/rules/${id}`, "DELETE");
      if (!res.ok) throw new Error(await res.text());
      this.loadPreprocessRules();
    } catch (e) {
      alert("删除规则失败: " + e.message);
    }
  },

  openPreprocessTestModal() {
    document.getElementById("preprocess-test-result-box").style.display = "none";
    if (!document.getElementById("preprocess-test-input").value) {
      this.fillPreprocessTestSample("err");
    }
    this.openModal("modal-preprocess-test");
  },

  fillPreprocessTestSample(type) {
    const input = document.getElementById("preprocess-test-input");
    if (type === "err") {
      input.value = "2026-09-13 14:15:20 [ERR] [client 192.168.1.102:44582] auth token signature invalid (err_code: -1004)";
    } else if (type === "crit") {
      input.value = "2026-09-13 14:18:02 [CRIT] heartbeat lost on storage osd.12 after 30000ms timeout";
    } else if (type === "tenant") {
      input.value = "2026-09-13 14:22:15 [INFO] tenant-882194 executed bucket object flush on cluster-node-1";
    } else if (type === "ceph") {
      input.value = "2026-09-13 14:25:01 [WRN] osd.4 reported 12 slow requests (> 30.0 sec) during backfill";
    }
  },

  async runPreprocessTest() {
    const rawLog = document.getElementById("preprocess-test-input").value.trim();
    if (!rawLog) {
      alert("请输入待试算的原始单行日志！");
      return;
    }

    try {
      const res = await this.api("/api/preprocess/test", "POST", { raw_log: rawLog });
      if (!res.ok) throw new Error(await res.text());
      const data = await res.json();

      const resultBox = document.getElementById("preprocess-test-result-box");
      const levelBadge = document.getElementById("preprocess-test-level-badge");
      const cleanedPre = document.getElementById("preprocess-test-cleaned");
      const matchedBox = document.getElementById("preprocess-test-matched-box");
      const matchedList = document.getElementById("preprocess-test-matched-list");

      resultBox.style.display = "block";

      const lvl = (data.extracted_level || "UNKNOWN").toUpperCase();
      const sevClass = lvl.toLowerCase();
      levelBadge.innerHTML = `<span class="badge badge-${sevClass}" style="font-size: 12px; padding: 4px 10px;">规范化级别: ${lvl}</span>`;

      cleanedPre.innerText = data.cleaned_log || "(空)";

      if (data.matched_rules && data.matched_rules.length > 0) {
        matchedBox.style.display = "block";
        matchedList.innerHTML = data.matched_rules.map(name =>
          `<span class="badge badge-info" style="font-size: 11px;">🎯 ${this.escape(name)}</span>`
        ).join("");
      } else {
        matchedBox.style.display = "none";
        matchedList.innerHTML = "";
      }
    } catch (e) {
      alert("清洗试算失败: " + e.message);
    }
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

    // 3. Top 5 峰值聚焦模式 (任意分组系列超过 15 个时自动开启 Top 5 保护，杜绝数十/数百条曲线全量光栅化卡顿)
    const hasExplicitFilter = this.activeChartState.selectedSeries && this.activeChartState.selectedSeries !== "__all__";
    const hasSearch = !!kw;
    const shouldTopFocus = this.activeChartState.isTop5Focus || (!hasExplicitFilter && !hasSearch && list.length > 15);
    if (shouldTopFocus && list.length > 5) {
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
    const visibleSeries = this.getVisibleSeries();
    const currentVal = this.activeChartState.selectedSeries || "__all__";

    // 1. 同步兜底隐藏的 select 元素
    if (sel) {
      sel.innerHTML = `<option value="__all__">展示当前组全部指标 (${visibleSeries.length})</option>`;
      visibleSeries.forEach(s => {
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
        triggerText.innerText = `展示当前组全部指标 (${visibleSeries.length})`;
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

    const visibleSeries = this.getVisibleSeries();
    const currentVal = this.activeChartState.selectedSeries || "__all__";
    const searchInput = document.getElementById("chart-series-search-input");
    const kw = searchInput ? (searchInput.value || "").trim().toLowerCase() : "";

    // 过滤选项
    let filtered = visibleSeries;
    if (kw) {
      filtered = visibleSeries.filter(s => {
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
        <span style="font-size: 11px; color: var(--text-dim);">${visibleSeries.length} 个</span>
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
    const visibleSeries = this.getVisibleSeries();
    if (triggerText) {
      if (seriesName === "__all__") {
        triggerText.innerText = `展示当前组全部指标 (${visibleSeries.length})`;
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

    const maxLegend = 10;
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
    if (!confirm("确定要手动将该告警标记为已解除恢复吗？")) return;
    try {
      const res = await this.api(`/api/alarms/${id}/resolve`, "POST");
      if (!res.ok) throw new Error(await res.text());
      await this.fetchAlarms();
      await this.fetchAlarmSummary();
    } catch (e) {
      alert("解除告警失败: " + e.message);
    }
  },

  async deleteAlarm(id) {
    if (!confirm("确定删除该告警记录吗？")) return;
    try {
      const res = await this.api(`/api/alarms/${id}`, "DELETE");
      if (!res.ok) throw new Error(await res.text());
      await this.fetchAlarms();
      await this.fetchAlarmSummary();
    } catch (e) {
      alert("删除告警失败: " + e.message);
    }
  },

  async clearResolvedAlarms() {
    if (!confirm("确定要清空所有状态为【已恢复】的历史告警记录吗？")) return;
    try {
      const res = await this.api(`/api/alarms/clear-resolved`, "POST");
      if (!res.ok) throw new Error(await res.text());
      const data = await res.json();
      alert("✅ " + data.message);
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

    this.openModal("modal-upgrade");
  },

  submitUpgradePackage(event) {
    if (event) event.preventDefault();
    const fileInput = document.getElementById("upgrade-file-input");
    if (!fileInput || !fileInput.files || fileInput.files.length === 0) {
      alert("请先选择升级安装包或独立二进制程序");
      return;
    }

    const file = fileInput.files[0];
    if (!confirm(`确认要将管理节点升级为安装包 [${file.name}] 吗？\n升级过程中将自动备份旧版本并执行平滑热重启。`)) {
      return;
    }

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

  // ================= 辅助工具 =================

  openModal(id) {
    const el = document.getElementById(id);
    if (el) {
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
    if (el) el.classList.remove("active");
    if (!document.querySelector(".modal-overlay.active")) {
      document.body.style.overflow = "";
    }
  },

  closeAllModals() {
    document.querySelectorAll(".modal-overlay.active").forEach(el => {
      el.classList.remove("active");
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
    // 1. 先抽取保护代码块，避免代码块内部符号被 Markdown 规则破坏
    const codeBlocks = [];
    let text = md.replace(/```([a-zA-Z0-9_-]*)\n([\s\S]*?)```/g, (match, lang, code) => {
      const id = `__CODE_BLOCK_${codeBlocks.length}__`;
      codeBlocks.push(`<pre style="background:#080c14; border:1px solid rgba(255,255,255,0.1); border-radius:6px; padding:12px; margin:10px 0; overflow-x:auto;"><code class="language-${lang}">${this.escape(code)}</code></pre>`);
      return id;
    });

    let html = this.escape(text);

    // 2. 行内代码与粗体
    html = html.replace(/`([^`\n]+)`/g, '<code style="color:#38bdf8; background:rgba(56,189,248,0.1); padding:2px 5px; border-radius:3px;">$1</code>');
    html = html.replace(/\*\*([^*\n]+)\*\*/g, '<strong>$1</strong>');

    // 3. 标题
    html = html.replace(/^#### (.*$)/gim, '<h5 style="color:#38bdf8; font-size:13px; margin: 12px 0 6px 0;">$1</h5>');
    html = html.replace(/^### (.*$)/gim, '<h4 style="color:#38bdf8; font-size:14px; margin: 14px 0 8px 0; border-bottom: 1px solid rgba(56,189,248,0.2); padding-bottom: 4px;">$1</h4>');
    html = html.replace(/^## (.*$)/gim, '<h3 style="color:#f8fafc; font-size:15px; margin: 16px 0 10px 0;">$1</h3>');

    // 4. 引用块 (> 或 &gt;)
    html = html.replace(/^(&gt;|>)\s*(.*$)/gim, '<blockquote style="border-left: 3px solid #38bdf8; padding: 6px 12px; margin: 8px 0; background: rgba(56,189,248,0.08); color: #cbd5e1; border-radius: 0 4px 4px 0;">$2</blockquote>');

    // 5. 无序列表 (-)
    html = html.replace(/^\s*-\s+(.*$)/gim, '<li style="margin-left: 20px; list-style-type: disc; margin-bottom: 4px;">$1</li>');

    // 6. 段落与换行
    html = html.replace(/\n\n/g, '<div style="height: 8px;"></div>');
    html = html.replace(/\n/g, '<br>');

    // 7. 还原被保护的代码块
    codeBlocks.forEach((block, idx) => {
      html = html.replace(`__CODE_BLOCK_${idx}__`, block);
    });

    return html;
  },

  async startAIDiagnosisStream(archiveID) {
    const contentEl = document.getElementById("diag-ai-content");
    const triggerBtn = document.getElementById("btn-trigger-ai");
    if (!contentEl) return;

    if (triggerBtn) {
      triggerBtn.disabled = true;
      triggerBtn.innerHTML = "⏳ AI 正在深度推演中...";
    }

    contentEl.innerHTML = `<div class="ai-streaming-cursor" style="color: #38bdf8; font-family: monospace;">正在启动企业级消噪免疫引擎并装配专有时序状态机...</div>`;

    let buffer = "";
    try {
      const token = localStorage.getItem("token") || "";
      const response = await fetch(`/api/reports/ai-stream/?archive_id=${encodeURIComponent(archiveID)}&token=${encodeURIComponent(token)}`);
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
      contentEl.innerHTML = `<div style="color: #ef4444; padding: 12px; background: rgba(239,68,68,0.1); border-radius: 4px;">❌ AI 流式分析异常: ${this.escape(err.message)}</div>`;
      if (triggerBtn) {
        triggerBtn.disabled = false;
        triggerBtn.innerHTML = "✨ 重试 AI 根因推演";
      }
    }
  },

  async markLogAsNoise(content, ruleName) {
    const preview = content.length > 80 ? content.substring(0, 80) + "..." : content;
    if (!confirm(`确定要将以下日志特征标记为【非致命误报】并加入白名单吗？\n\n“${preview}”\n\n标记后，后续 AI 大模型分析将自动对此类日志进行消噪免疫，绝不会将其误判为故障根因！`)) {
      return;
    }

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

  async openAIConfigModal() {
    try {
      const res = await this.api("/api/ai/config");
      if (!res.ok) throw new Error(await res.text());
      const cfg = await res.json();

      document.getElementById("ai-cfg-enabled").checked = cfg.enabled !== false;
      document.getElementById("ai-cfg-provider").value = cfg.provider || "mock";
      document.getElementById("ai-cfg-baseurl").value = cfg.base_url || "http://127.0.0.1:11434/v1";
      document.getElementById("ai-cfg-model").value = cfg.model || "deepseek-r1:70b";
      document.getElementById("ai-cfg-apikey").value = cfg.api_key || "";
      document.getElementById("ai-cfg-timeout").value = cfg.timeout_sec || 120;
      document.getElementById("ai-cfg-auto-critical").checked = !!cfg.auto_analyze_critical;

      this.onAIProviderChange();
      this.openModal("modal-ai-config");
    } catch (e) {
      alert("获取 AI 配置失败: " + e.message);
    }
  },

  onAIProviderChange() {
    const prov = document.getElementById("ai-cfg-provider").value;
    const urlGroup = document.getElementById("ai-cfg-baseurl-group");
    const keyGroup = document.getElementById("ai-cfg-apikey-group");
    const urlInput = document.getElementById("ai-cfg-baseurl");
    const modelInput = document.getElementById("ai-cfg-model");

    if (prov === "mock") {
      urlGroup.style.display = "none";
      keyGroup.style.display = "none";
      if (!modelInput.value) modelInput.value = "builtin-heuristic:v2";
    } else {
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
    }
  },

  async saveAIConfig() {
    const enabled = document.getElementById("ai-cfg-enabled").checked;
    const provider = document.getElementById("ai-cfg-provider").value;
    const baseURL = document.getElementById("ai-cfg-baseurl").value.trim();
    const model = document.getElementById("ai-cfg-model").value.trim();
    const apiKey = document.getElementById("ai-cfg-apikey").value.trim();
    const timeoutSec = parseInt(document.getElementById("ai-cfg-timeout").value, 10) || 120;
    const autoCrit = document.getElementById("ai-cfg-auto-critical").checked;

    try {
      const res = await this.api("/api/ai/config", "POST", {
        enabled,
        provider,
        base_url: baseURL,
        model,
        api_key: apiKey,
        timeout_sec: timeoutSec,
        auto_analyze_critical: autoCrit
      });
      if (!res.ok) throw new Error(await res.text());
      alert("✔ AI 大模型服务配置保存成功！");
      this.closeModal("modal-ai-config");
    } catch (e) {
      alert("保存失败: " + e.message);
    }
  },

  _currentKnowledgeData: null,

  async openAIKnowledgeModal() {
    try {
      const res = await this.api("/api/ai/knowledge");
      if (!res.ok) throw new Error(await res.text());
      this._currentKnowledgeData = await res.json();

      this.switchKnowledgeTab("glossary");
      this.openModal("modal-ai-knowledge");
    } catch (e) {
      alert("加载专有知识库失败: " + e.message);
    }
  },

  switchKnowledgeTab(tab) {
    this._currentKnowledgeTab = tab;
    const tabs = ["glossary", "workflows", "noise"];
    tabs.forEach(t => {
      const btn = document.getElementById(`btn-know-tab-${t}`);
      const pane = document.getElementById(`know-pane-${t}`);
      if (btn) {
        if (t === tab) btn.classList.add("active");
        else btn.classList.remove("active");
      }
      if (pane) pane.style.display = (t === tab ? 'block' : 'none');
    });

    this.updateKnowledgeBadges();

    const searchInput = document.getElementById("input-know-filter");
    const query = searchInput ? searchInput.value.trim() : "";
    this.filterKnowledgeContent(query);
  },

  updateKnowledgeBadges() {
    if (!this._currentKnowledgeData) return;
    const glossaryCount = (this._currentKnowledgeData.glossary || []).length;
    const workflowsCount = (this._currentKnowledgeData.workflows || []).length;
    const noiseCount = (this._currentKnowledgeData.noise_rules || []).length;

    const bGlossary = document.getElementById("badge-know-count-glossary");
    if (bGlossary) bGlossary.textContent = glossaryCount;
    const bWorkflows = document.getElementById("badge-know-count-workflows");
    if (bWorkflows) bWorkflows.textContent = workflowsCount;
    const bNoise = document.getElementById("badge-know-count-noise");
    if (bNoise) bNoise.textContent = noiseCount;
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
    } else if (tab === "noise") {
      let list = this._currentKnowledgeData.noise_rules || [];
      if (q) {
        list = list.filter(item => {
          return (item.pattern && item.pattern.toLowerCase().includes(q)) ||
                 (item.file_path_pattern && item.file_path_pattern.toLowerCase().includes(q)) ||
                 (item.reason && item.reason.toLowerCase().includes(q)) ||
                 (item.match_type && item.match_type.toLowerCase().includes(q)) ||
                 (item.storage_type && item.storage_type.toLowerCase().includes(q));
        });
      }
      this.renderAINoiseRules(list);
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

      tr.innerHTML = `
        <td style="vertical-align: top; padding: 10px 8px;">
          <strong style="color: #38bdf8; font-family: monospace; font-size: 13px;">${this.escape(t.term)}</strong>
        </td>
        <td style="vertical-align: top; padding: 10px 8px;">
          <div style="font-weight: 500; color: #f1f5f9; font-size: 12px; margin-bottom: 4px;">${this.escape(t.full_name || '-')}</div>
          <span class="kb-module-badge">${this.escape(t.module || '通用模块')}</span>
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

      item.innerHTML = `
        <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 8px;">
          <strong style="font-size: 14px; color: #34d399;">${this.escape(wf.name)} <code style="color: #94a3b8; font-size: 12px;">(${this.escape(wf.id)})</code></strong>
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
    if (!confirm(`确定要删除状态机流程【${wf.name} (${wf.id})】吗？\n删除后AI将不再依此流程进行时序断裂点匹配。`)) {
      return;
    }

    const workflowsList = this._currentKnowledgeData.workflows.filter((_, i) => i !== index);
    try {
      const res = await this.api("/api/ai/knowledge", "POST", { workflows: workflowsList });
      if (!res.ok) {
        throw new Error(await res.text());
      }
      this._currentKnowledgeData.workflows = workflowsList;
      this.renderAIWorkflows(workflowsList);
      this.updateKnowledgeBadges();
      this.showToast("状态机流程已删除", "success");
    } catch (e) {
      alert("删除失败: " + e.message);
    }
  },

  renderAINoiseRules(rules) {
    const tbody = document.querySelector("#table-ai-noise tbody");
    if (!tbody) return;
    tbody.innerHTML = "";
    if (!rules || rules.length === 0) {
      tbody.innerHTML = `<tr><td colspan="7" style="text-align: center; color: var(--text-dim); padding: 20px;">暂无抑制规则，可点击右上角新增</td></tr>`;
      return;
    }
    rules.forEach((r, idx) => {
      const tr = document.createElement("tr");
      const mType = (r.match_type || 'exact').toLowerCase();
      let badgeHtml = '<span class="badge badge-success" style="font-size:10px;">exact O(1)</span>';
      if (mType === 'normalized') badgeHtml = '<span class="badge badge-primary" style="font-size:10px;">norm O(1)</span>';
      else if (mType === 'contains') badgeHtml = '<span class="badge badge-warning" style="font-size:10px;">contains</span>';
      else if (mType === 'prefix') badgeHtml = '<span class="badge badge-info" style="font-size:10px;">prefix</span>';
      else if (mType === 'regex') badgeHtml = '<span class="badge badge-secondary" style="font-size:10px;">regex</span>';

      const fileScope = (r.file_path_pattern && r.file_path_pattern.trim())
        ? `<code style="font-size: 11px; color: #60a5fa;" title="${this.escape(r.file_path_pattern)}">${this.escape(r.file_path_pattern)}</code>`
        : `<span style="color: var(--text-dim); font-size: 11px;">&lt;全局生效&gt;</span>`;

      tr.innerHTML = `
        <td>
          ${badgeHtml}
          <div style="font-size: 10px; color: var(--text-dim); margin-top: 3px; font-family: monospace;">${this.escape(r.id || '')}</div>
        </td>
        <td>
          <div style="max-height: 48px; overflow: hidden; text-overflow: ellipsis; white-space: pre-wrap; font-family: monospace; font-size: 11px; color: #f87171;" title="${this.escape(r.pattern)}">${this.escape(r.pattern)}</div>
        </td>
        <td>${fileScope}</td>
        <td style="font-size: 12px; color: var(--text-muted);">${this.escape(r.reason)}</td>
        <td><span class="badge badge-muted">${this.escape(r.storage_type || 'ALL')}</span></td>
        <td>${r.enabled !== false ? '<span class="badge badge-success" style="font-size:10px;">启用</span>' : '<span class="badge badge-danger" style="font-size:10px;">禁用</span>'}</td>
        <td>
          <div style="display: flex; gap: 4px;">
            <button class="btn btn-secondary btn-xs" onclick="app.openEditNoiseModal(${idx})">编辑</button>
            <button class="btn btn-danger btn-xs" onclick="app.deleteNoiseRule('${this.escape(r.id || '')}', ${idx})">删除</button>
          </div>
        </td>
      `;
      tbody.appendChild(tr);
    });
  },

  onNoiseMatchTypeChange() {
    const mType = document.getElementById("noise-edit-match-type").value;
    const hint = document.getElementById("noise-pattern-hint");
    if (!hint) return;
    if (mType === "exact") hint.textContent = "✔ 纯哈希精准比对，O(1) 常数级纳秒响应";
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
    if (matchTypeEl) matchTypeEl.value = "exact";
    const fileEl = document.getElementById("noise-edit-filepath");
    if (fileEl) fileEl.value = (preload && preload.filePath) ? preload.filePath : "";
    const patternEl = document.getElementById("noise-edit-pattern");
    if (patternEl) patternEl.value = (preload && preload.pattern) ? preload.pattern : "";
    const storageTypeEl = document.getElementById("noise-edit-storage-type");
    if (storageTypeEl) storageTypeEl.value = (preload && preload.storageType) ? preload.storageType : "ALL";
    const reasonEl = document.getElementById("noise-edit-reason");
    if (reasonEl) reasonEl.value = (preload && preload.reason) ? preload.reason : "已知良性日志";
    const enabledEl = document.getElementById("noise-edit-enabled");
    if (enabledEl) enabledEl.checked = true;

    this.onNoiseMatchTypeChange();
    this.openModal("modal-ai-noise-edit");
  },

  openEditNoiseModal(index) {
    if (!this._currentKnowledgeData || !this._currentKnowledgeData.noise_rules) return;
    const r = this._currentKnowledgeData.noise_rules[index];
    if (!r) return;

    const titleEl = document.getElementById("modal-noise-edit-title");
    if (titleEl) titleEl.textContent = `编辑误报抑制规则 (${r.id || '未知ID'})`;
    const idEl = document.getElementById("noise-edit-id");
    if (idEl) idEl.value = r.id || "";
    const matchTypeEl = document.getElementById("noise-edit-match-type");
    if (matchTypeEl) matchTypeEl.value = r.match_type || "exact";
    const fileEl = document.getElementById("noise-edit-filepath");
    if (fileEl) fileEl.value = r.file_path_pattern || "";
    const patternEl = document.getElementById("noise-edit-pattern");
    if (patternEl) patternEl.value = r.pattern || "";
    const storageTypeEl = document.getElementById("noise-edit-storage-type");
    if (storageTypeEl) storageTypeEl.value = r.storage_type || "ALL";
    const reasonEl = document.getElementById("noise-edit-reason");
    if (reasonEl) reasonEl.value = r.reason || "";
    const enabledEl = document.getElementById("noise-edit-enabled");
    if (enabledEl) enabledEl.checked = r.enabled !== false;

    this.onNoiseMatchTypeChange();
    this.openModal("modal-ai-noise-edit");
  },

  async submitNoiseRule() {
    const pattern = document.getElementById("noise-edit-pattern").value.trim();
    if (!pattern) {
      alert("误打日志匹配特征 (Pattern) 不能为空");
      return;
    }

    const payload = {
      id: document.getElementById("noise-edit-id").value.trim(),
      match_type: document.getElementById("noise-edit-match-type").value,
      pattern: pattern,
      file_path_pattern: document.getElementById("noise-edit-filepath").value.trim(),
      storage_type: document.getElementById("noise-edit-storage-type").value.trim() || "ALL",
      reason: document.getElementById("noise-edit-reason").value.trim(),
      enabled: document.getElementById("noise-edit-enabled").checked
    };

    const btn = document.getElementById("btn-save-noise-rule");
    btn.disabled = true;
    btn.textContent = "保存中...";

    try {
      const res = await this.api("/api/ai/noise", "POST", payload);
      if (!res.ok) {
        throw new Error(await res.text());
      }
      const data = await res.json();
      this.closeModal("modal-ai-noise-edit");

      // 更新前端本地缓存
      if (!this._currentKnowledgeData) this._currentKnowledgeData = {};
      if (!this._currentKnowledgeData.noise_rules) this._currentKnowledgeData.noise_rules = [];
      const idx = this._currentKnowledgeData.noise_rules.findIndex(item => item.id === data.rule.id);
      if (idx >= 0) {
        this._currentKnowledgeData.noise_rules[idx] = data.rule;
      } else {
        this._currentKnowledgeData.noise_rules.push(data.rule);
      }
      this.renderAINoiseRules(this._currentKnowledgeData.noise_rules);

      // 更新顶部 badge 计数
      const badge = document.getElementById("badge-noise-count");
      if (badge) badge.textContent = `${this._currentKnowledgeData.noise_rules.length} 条`;
      this.updateKnowledgeBadges();

      alert("✔ " + (data.message || "误报规则保存成功！"));
    } catch (e) {
      alert("保存规则失败: " + e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = "保存规则";
    }
  },

  async deleteNoiseRule(id, index) {
    if (!confirm(`确定要彻底删除该误报抑制规则吗？\nID: ${id}`)) return;
    try {
      const res = await this.api(`/api/ai/noise?id=${encodeURIComponent(id)}`, "DELETE");
      if (!res.ok) throw new Error(await res.text());
      
      if (this._currentKnowledgeData && this._currentKnowledgeData.noise_rules) {
        this._currentKnowledgeData.noise_rules.splice(index, 1);
        this.renderAINoiseRules(this._currentKnowledgeData.noise_rules);
        const badge = document.getElementById("badge-noise-count");
        if (badge) badge.textContent = `${this._currentKnowledgeData.noise_rules.length} 条`;
        this.updateKnowledgeBadges();
      }
    } catch (e) {
      alert("删除失败: " + e.message);
    }
  },

  async downloadNoiseTemplate() {
    try {
      const res = await this.api("/api/ai/noise/template");
      if (!res.ok) {
        const text = await res.text();
        alert("下载模板失败: " + (text || res.statusText));
        return;
      }
      const blob = await res.blob();
      const disposition = res.headers.get("Content-Disposition") || "";
      let filename = "noise_rules_template.csv";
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
      a.href = `/api/ai/noise/template${tokenParam}`;
      a.download = "noise_rules_template.csv";
      document.body.appendChild(a);
      a.click();
      document.body.removeChild(a);
    }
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

    if (!confirm(`确定要从文件【${file.name}】批量导入误报抑制规则吗？\n同特征规则将自动合并更新。`)) {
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

      alert("✔ " + (data.message || `成功导入 ${data.total_imported || 0} 条规则！`));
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
    const module = (document.getElementById("glossary-edit-module").value || "").trim();
    const definition = (document.getElementById("glossary-edit-definition").value || "").trim();
    const failureImpact = (document.getElementById("glossary-edit-impact").value || "").trim();
    const patternsRaw = (document.getElementById("glossary-edit-patterns").value || "").trim();
    const origTerm = (document.getElementById("glossary-edit-original-term").value || "").trim();

    if (!term) {
      alert("术语或技术缩写 (Term) 不能为空");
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
      await this.saveCurrentKnowledge();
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
    if (!confirm(`确定要删除专有术语【${item.term}】吗？\n删除后 AI 诊断将不再自动关联其机理释义。`)) return;

    this._currentKnowledgeData.glossary.splice(index, 1);
    await this.saveCurrentKnowledge();
    const searchInput = document.getElementById("input-know-filter");
    const q = searchInput ? searchInput.value.trim() : "";
    this.filterKnowledgeContent(q);
    this.updateKnowledgeBadges();
    this.showToast("专有术语已删除", "success");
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

window.addEventListener("DOMContentLoaded", () => app.init());
