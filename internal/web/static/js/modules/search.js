// 分布式系统日志分析系统 - 日志全局检索引擎与时序直方图模块

(function() {
  const app = window.app || {};
  Object.assign(app, {
  // ================= 日志全局检索 =================

  populateSearchArchiveSelect() {
    const sel = document.getElementById("search-archive-select");
    sel.innerHTML = '<option value="">-- 请选择日志包 --</option>';
    this.archives.forEach(a => {
      if (a.status === "ready") {
        const remarkText = (a.remark || "").trim();
        const tagText = a.tags && a.tags.length > 0 ? ` [${a.tags.join(", ")}]` : "";
        const displayName = remarkText || a.filename;
        const sizeStr = (a.size / (1024 * 1024)).toFixed(1);
        const titleParts = [];
        if (remarkText) titleParts.push(`备注: ${remarkText}`);
        if (a.tags && a.tags.length > 0) titleParts.push(`标签: ${a.tags.join(", ")}`);
        if (a.filename) titleParts.push(`包名: ${a.filename}`);
        sel.innerHTML += `<option value="${a.id}" title="${this.escape(titleParts.join(" | "))}">${this.escape(displayName)}${this.escape(tagText)} (${sizeStr} MB)</option>`;
      }
    });
  },

  // 检索全局状态（支撑两级文件分组预览、文件内独立翻页与触底自动加载下一批文件）
  searchState: {
    archiveID: "",
    keyword: "",
    level: "ALL",
    filePath: "",
    isRegex: false,
    caseSensitive: false,
    wholeWord: false,
    compactMode: true,
    contextLines: 0,
    currentPage: 1,
    pageSize: 50,
    totalHits: 0,
    renderedCount: 0,
    isLoadingMore: false,
    hasMore: false,
    groupedMode: false,
    fileSort: "severity",
    filePage: 1,
    filePageSize: 20,
    perFilePreview: 10,
    totalFiles: 0,
    loadedFilesCount: 0,
    fileSummaries: [],
    allFileSummaries: [],
    fileGroupsMap: new Map(),
    focusedFilePath: "",
    filesNavFilter: "",
    filesNavShowAll: false,
  },
  _searchScrollTicking: false,
  _searchEpoch: 0,
  _searchLoadMoreController: null,
  _lastExpandedContextLines: 2,
  SEARCH_SINGLE_FILE_BATCH_SIZE: 50,
  SEARCH_SINGLE_FILE_MAX_DOM_ROWS: 200,
  SEARCH_SINGLE_FILE_WINDOW_STEP: 50,
  SEARCH_SCROLL_PRELOAD_MARGIN_PX: 450,
  SEARCH_WINDOW_BUFFER_PX: 350,

  _abortSearchFileLoadMore() {
    if (this._searchLoadMoreController) {
      try {
        this._searchLoadMoreController.abort();
      } catch (_) {}
      this._searchLoadMoreController = null;
    }
  },

  resetArchiveSearchState(archiveID = "") {
    this._searchEpoch = (this._searchEpoch || 0) + 1;
    this._abortSearchFileLoadMore();
    const compact = this.isSearchCompactMode();
    const ctxElem = document.getElementById("search-context-lines");
    const contextLines = compact ? 0 : this._resolveContextLines(ctxElem ? ctxElem.value : undefined, 0);

    this.searchState = {
      archiveID: archiveID || "",
      keyword: "",
      terms: [],
      operator: "OR",
      filePath: "",
      filePaths: [],
      startTime: "",
      endTime: "",
      level: "ALL",
      isRegex: false,
      caseSensitive: false,
      wholeWord: false,
      compactMode: compact,
      contextLines,
      currentPage: 1,
      pageSize: 50,
      totalHits: 0,
      renderedCount: 0,
      isLoadingMore: false,
      hasMore: false,
      groupedMode: false,
      fileSort: "severity",
      filePage: 1,
      filePageSize: 20,
      perFilePreview: 10,
      totalFiles: 0,
      loadedFilesCount: 0,
      fileSummaries: [],
      allFileSummaries: [],
      fileGroupsMap: new Map(),
      focusedFilePath: "",
      filesNavFilter: "",
      filesNavShowAll: false,
    };
    this.activeFormSnapshot = null;

    const sel = document.getElementById("search-archive-select");
    if (sel && archiveID) sel.value = archiveID;
    const kwEl = document.getElementById("search-keyword");
    if (kwEl) kwEl.value = "";
    const fpEl = document.getElementById("search-filepath");
    if (fpEl) fpEl.value = "";
    this.onSearchKeywordInput("");
    this.renderSearchQuickPresets();

    const emptyState = document.getElementById("search-empty-state");
    if (emptyState) emptyState.style.display = "flex";
    const resCard = document.getElementById("search-results-card");
    if (resCard) resCard.style.display = "none";
    const groupToolbar = document.getElementById("search-group-toolbar");
    if (groupToolbar) groupToolbar.style.display = "none";
    const filesNav = document.getElementById("search-files-nav");
    if (filesNav) filesNav.style.display = "none";
    const filesNavList = document.getElementById("search-files-nav-list");
    if (filesNavList) filesNavList.innerHTML = "";
    const filesNavFilter = document.getElementById("search-files-nav-filter");
    if (filesNavFilter) filesNavFilter.value = "";
    const focusBanner = document.getElementById("search-file-focus-banner");
    if (focusBanner) focusBanner.style.display = "none";
    const toggleHistBtn = document.getElementById("btn-toggle-search-histogram");
    if (toggleHistBtn) toggleHistBtn.style.display = "none";
    const floatNav = document.getElementById("search-floating-nav");
    if (floatNav) floatNav.style.display = "none";
    const hitsContainer = document.getElementById("search-hits-container");
    if (hitsContainer) hitsContainer.innerHTML = "";
    const histCard = document.getElementById("search-histogram-card");
    if (histCard) histCard.style.display = "none";
    const histChart = document.getElementById("search-histogram-chart");
    if (histChart) histChart.innerHTML = "";
    const histFilterBar = document.getElementById("search-histogram-filter-bar");
    if (histFilterBar) histFilterBar.style.display = "none";
    const histFilterText = document.getElementById("search-histogram-filter-text");
    if (histFilterText) histFilterText.innerText = "";
    const traceChips = document.getElementById("search-trace-chips");
    if (traceChips) traceChips.style.display = "none";
    const traceList = document.getElementById("search-trace-list");
    if (traceList) traceList.innerHTML = "";
    const sentinel = document.getElementById("search-scroll-sentinel");
    if (sentinel) {
      sentinel.style.display = "none";
      sentinel.innerHTML = "";
    }
    const pagination = document.getElementById("search-pagination");
    if (pagination) pagination.innerHTML = "";
    const titleBadge = document.getElementById("search-result-title");
    if (titleBadge) titleBadge.innerText = "检索结果";
    const costBadge = document.getElementById("search-cost-badge");
    if (costBadge) costBadge.innerText = "耗时 0 ms";
  },

  _resolveContextLines(raw, fallback = 0) {
    if (raw === undefined || raw === null || raw === "") {
      return fallback;
    }
    const parsed = parseInt(raw, 10);
    return Number.isFinite(parsed) && parsed >= 0 ? parsed : fallback;
  },

  isSearchCompactMode() {
    const compactElem = document.getElementById("search-compact-mode");
    if (compactElem) return !!compactElem.checked;
    if (this.searchState && typeof this.searchState.compactMode === "boolean") {
      return this.searchState.compactMode;
    }
    return true;
  },

  onSearchCompactModeChange(isCompact, triggerSearch = true) {
    const compact = !!isCompact;
    const compactElem = document.getElementById("search-compact-mode");
    const ctxElem = document.getElementById("search-context-lines");
    if (compactElem) compactElem.checked = compact;
    if (this.searchState) this.searchState.compactMode = compact;

    if (ctxElem) {
      if (compact) {
        const prev = this._resolveContextLines(ctxElem.value, 0);
        if (prev > 0) this._lastExpandedContextLines = prev;
        ctxElem.value = "0";
        ctxElem.disabled = true;
      } else {
        ctxElem.disabled = false;
        const cur = this._resolveContextLines(ctxElem.value, 0);
        if (cur === 0) {
          ctxElem.value = String(this._lastExpandedContextLines > 0 ? this._lastExpandedContextLines : 2);
        }
      }
    }

    const resCard = document.getElementById("search-results-card");
    if (triggerSearch && resCard && resCard.style.display !== "none" && this.searchState && this.searchState.archiveID) {
      if (this.searchState.focusedFilePath) {
        this.doSearch(1, false, {
          archive_id: this.searchState.archiveID,
          keyword: this.searchState.keyword,
          terms: this.searchState.terms,
          operator: this.searchState.operator,
          file_path: this.searchState.filePath,
          file_paths: [this.searchState.focusedFilePath],
          exact_file_paths: true,
          start_time: this.searchState.startTime,
          end_time: this.searchState.endTime,
          level: this.searchState.level,
          is_regex: this.searchState.isRegex,
          case_sensitive: this.searchState.caseSensitive,
          whole_word: this.searchState.wholeWord,
          compact_mode: compact,
          context_lines: compact ? 0 : this._resolveContextLines(ctxElem ? ctxElem.value : undefined, 2),
          _keepFocus: true,
          _skipSyncInputs: true,
        });
      } else {
        this.doSearch(1, false);
      }
    }
  },

  async doSearch(page = 1, append = false, overrides = null) {
    const sel = document.getElementById("search-archive-select");
    let archiveID = (overrides && overrides.archive_id) || (this.currentViewingArchiveID) || (sel ? sel.value : "");
    if (!archiveID && !append) {
      if (typeof this.toastError === "function") {
        this.toastError("请先选择目标日志包");
      } else {
        alert("请先选择目标日志包");
      }
      return false;
    }

    const kwElem = document.getElementById("search-keyword");
    const levelElem = document.getElementById("search-level");
    const fileElem = document.getElementById("search-filepath");
    const regexElem = document.getElementById("search-is-regex");
    const caseElem = document.getElementById("search-case-sensitive");
    const wholeElem = document.getElementById("search-whole-word");
    const ctxElem = document.getElementById("search-context-lines");
    const compactElem = document.getElementById("search-compact-mode");

    let keyword = "";
    let terms = [];
    let operator = "OR";
    let filePath = "";
    let filePaths = [];
    let startTime = "";
    let endTime = "";
    let level = "ALL";
    let isRegex = false;
    let caseSensitive = false;
    let wholeWord = false;
    let compactMode = true;
    let contextLines = 0;
    let exactFilePaths = false;
    let focusedFilePath = (this.searchState && this.searchState.focusedFilePath) || "";
    let fileSort = (document.getElementById("search-file-sort")?.value) || (this.searchState && this.searchState.fileSort) || "severity";

    if (append) {
      // 触底流式翻页：严格沿用已提交的当前查询上下文
      archiveID = this.searchState.archiveID || (this.currentViewingArchiveID) || (sel ? sel.value : "");
      keyword = this.searchState.keyword || "";
      terms = Array.isArray(this.searchState.terms) ? this.searchState.terms : [];
      operator = this.searchState.operator || "OR";
      filePath = this.searchState.filePath || "";
      filePaths = Array.isArray(this.searchState.filePaths) ? this.searchState.filePaths : [];
      exactFilePaths = !!this.searchState.exactFilePaths;
      startTime = this.searchState.startTime || "";
      endTime = this.searchState.endTime || "";
      level = this.searchState.level || "ALL";
      isRegex = !!this.searchState.isRegex;
      caseSensitive = !!this.searchState.caseSensitive;
      wholeWord = !!this.searchState.wholeWord;
      compactMode = typeof this.searchState.compactMode === "boolean" ? this.searchState.compactMode : true;
      contextLines = compactMode ? 0 : this._resolveContextLines(this.searchState.contextLines, 0);
      fileSort = this.searchState.fileSort || fileSort;
    } else if (overrides) {
      // Agent 或程序化调起：优先使用 overrides，允许空值彻底清空
      archiveID = overrides.archive_id || (this.currentViewingArchiveID) || (sel ? sel.value : "");
      terms = Array.isArray(overrides.terms) ? overrides.terms : [];
      operator = overrides.operator || "OR";
      filePaths = Array.isArray(overrides.file_paths) ? overrides.file_paths : [];
      exactFilePaths = !!overrides.exact_file_paths;
      startTime = overrides.start_time || "";
      endTime = overrides.end_time || "";
      keyword = (overrides.keyword !== undefined) ? overrides.keyword : "";
      level = (overrides.level !== undefined) ? overrides.level : "ALL";
      filePath = (overrides.file_path !== undefined) ? overrides.file_path : "";
      isRegex = (overrides.is_regex !== undefined) ? !!overrides.is_regex : false;
      caseSensitive = (overrides.case_sensitive !== undefined) ? !!overrides.case_sensitive : false;
      wholeWord = (overrides.whole_word !== undefined) ? !!overrides.whole_word : false;
      contextLines = this._resolveContextLines(overrides.context_lines, 0);
      compactMode = (overrides.compact_mode !== undefined) ? !!overrides.compact_mode : (contextLines === 0);
      if (compactMode) contextLines = 0;
      if (overrides.file_sort) fileSort = overrides.file_sort;
      if (!overrides._keepFocus) {
        focusedFilePath = overrides.focused_file_path || "";
      }

      // 同步回显到 UI 控件
      if (!overrides._skipSyncInputs) {
        if (kwElem) {
          if (overrides.keyword !== undefined) {
            kwElem.value = overrides.keyword;
          } else if (terms.length > 0) {
            kwElem.value = terms.join(operator === "AND" ? " AND " : " OR ");
          } else {
            kwElem.value = "";
          }
        }
        if (levelElem && overrides.level !== undefined) levelElem.value = overrides.level;
        if (fileElem) {
          if (overrides.file_path !== undefined) {
            fileElem.value = overrides.file_path;
          } else if (filePaths.length > 0 && !overrides._keepFocus) {
            fileElem.value = filePaths.join(", ");
          } else if (!overrides._keepFocus) {
            fileElem.value = "";
          }
        }
      }
      if (regexElem && overrides.is_regex !== undefined) regexElem.checked = isRegex;
      if (caseElem && overrides.case_sensitive !== undefined) caseElem.checked = caseSensitive;
      if (wholeElem && overrides.whole_word !== undefined) wholeElem.checked = wholeWord;
      if (compactElem) compactElem.checked = compactMode;
      if (ctxElem) {
        ctxElem.disabled = compactMode;
        if (compactMode || overrides.context_lines !== undefined) {
          ctxElem.value = String(contextLines);
        }
      }
    } else {
      focusedFilePath = "";
      // 用户手动点击检索或按回车
      const curArchiveID = (this.currentViewingArchiveID) || (sel ? sel.value : "");
      const curKw = kwElem ? kwElem.value.trim() : "";
      const curLevel = levelElem ? levelElem.value : "ALL";
      const curFilePath = fileElem ? fileElem.value.trim() : "";
      const curIsRegex = regexElem ? !!regexElem.checked : false;
      const curCaseSensitive = caseElem ? !!caseElem.checked : false;
      const curWholeWord = wholeElem ? !!wholeElem.checked : false;
      const curCompactMode = compactElem ? !!compactElem.checked : true;
      const rawCtx = this._resolveContextLines(ctxElem ? ctxElem.value : undefined, 0);
      const curContextLines = curCompactMode ? 0 : rawCtx;
      if (curCompactMode && ctxElem) {
        ctxElem.value = "0";
        ctxElem.disabled = true;
      }

      const prevSnap = this.activeFormSnapshot;
      const isUnmodified = !!prevSnap &&
        prevSnap.archiveID === curArchiveID &&
        prevSnap.keyword === curKw &&
        prevSnap.level === curLevel &&
        prevSnap.filePath === curFilePath &&
        prevSnap.isRegex === curIsRegex &&
        prevSnap.caseSensitive === curCaseSensitive &&
        prevSnap.wholeWord === curWholeWord &&
        prevSnap.compactMode === curCompactMode &&
        prevSnap.contextLines === curContextLines;

      if (isUnmodified && this.searchState && (
        (Array.isArray(this.searchState.terms) && this.searchState.terms.length > 0) ||
        (Array.isArray(this.searchState.filePaths) && this.searchState.filePaths.length > 0) ||
        this.searchState.startTime || this.searchState.endTime
      )) {
        // 表单未修改时：原样复用已提交的结构化查询语义 (保持 Agent OR/AND/多路径等查询意图)
        archiveID = curArchiveID;
        keyword = this.searchState.keyword || "";
        terms = Array.isArray(this.searchState.terms) ? this.searchState.terms : [];
        operator = this.searchState.operator || "OR";
        filePath = this.searchState.filePath || "";
        filePaths = Array.isArray(this.searchState.filePaths) ? this.searchState.filePaths : [];
        startTime = this.searchState.startTime || "";
        endTime = this.searchState.endTime || "";
        level = curLevel;
        isRegex = curIsRegex;
        caseSensitive = curCaseSensitive;
        wholeWord = curWholeWord;
        compactMode = curCompactMode;
        contextLines = curContextLines;
      } else {
        // 用户修改了表单控件或首次手动检索：明确切换为普通关键词查询，彻底清除旧 Agent 残留！
        archiveID = curArchiveID;
        keyword = curKw;
        level = curLevel;
        filePath = curFilePath;
        isRegex = curIsRegex;
        caseSensitive = curCaseSensitive;
        wholeWord = curWholeWord;
        compactMode = curCompactMode;
        contextLines = curContextLines;
        terms = []; // 彻底清除结构化多词残留，由用户输入的真实 keyword 生效
        operator = "OR";
        filePaths = [];
        startTime = "";
        endTime = "";
      }
    }

    const btn = document.getElementById("btn-exec-search");
    const resCard = document.getElementById("search-results-card");
    const hitsContainer = document.getElementById("search-hits-container");
    const sentinel = document.getElementById("search-scroll-sentinel");

    if (!append) {
      this._searchEpoch = (this._searchEpoch || 0) + 1;
      this._abortSearchFileLoadMore();
      if (btn) {
        btn.disabled = true;
        btn.innerText = "检索中...";
      }
      const prevAllSummaries = (overrides && overrides._keepFocus && this.searchState && Array.isArray(this.searchState.allFileSummaries))
        ? this.searchState.allFileSummaries
        : [];
      const prevNavFilter = (overrides && overrides._keepFocus && this.searchState) ? (this.searchState.filesNavFilter || "") : "";
      this.searchState = {
        archiveID,
        keyword,
        terms,
        operator,
        filePath,
        filePaths,
        exactFilePaths,
        startTime,
        endTime,
        level,
        isRegex,
        caseSensitive,
        wholeWord,
        compactMode,
        contextLines,
        currentPage: 1,
        pageSize: 50,
        totalHits: 0,
        renderedCount: 0,
        isLoadingMore: false,
        hasMore: false,
        groupedMode: false,
        fileSort,
        filePage: 1,
        filePageSize: 20,
        perFilePreview: focusedFilePath ? 50 : 10,
        totalFiles: 0,
        loadedFilesCount: 0,
        fileSummaries: [],
        allFileSummaries: prevAllSummaries,
        fileGroupsMap: new Map(),
        focusedFilePath,
        filesNavFilter: prevNavFilter,
        filesNavShowAll: false,
      };
      // 更新表单快照（记录此时 UI 控件的呈现值，用于判定下一次用户是否做了修改）
      this.activeFormSnapshot = {
        archiveID,
        keyword: kwElem ? kwElem.value.trim() : "",
        level: levelElem ? levelElem.value : "ALL",
        filePath: fileElem ? fileElem.value.trim() : "",
        isRegex: regexElem ? !!regexElem.checked : false,
        caseSensitive: caseElem ? !!caseElem.checked : false,
        wholeWord: wholeElem ? !!wholeElem.checked : false,
        compactMode,
        contextLines,
      };
      if (sentinel) {
        sentinel.style.display = "none";
        sentinel.innerHTML = "";
      }
    } else {
      this.searchState.isLoadingMore = true;
      if (sentinel) {
        sentinel.style.display = "block";
        sentinel.innerHTML = `<span class="spinner-border spinner-border-sm" style="margin-right: 6px;"></span>正在自动加载第 ${page} 页结果...`;
      }
    }

    try {
      const perFilePreview = this.searchState.perFilePreview || (focusedFilePath ? 50 : 10);
      const filePageSize = this.searchState.filePageSize || 20;
      const payload = {
        archive_id: archiveID,
        keyword,
        terms: (terms && terms.length > 0) ? terms : undefined,
        operator: (terms && terms.length > 0) ? operator : undefined,
        level,
        file_path: filePath,
        file_paths: (filePaths && filePaths.length > 0) ? filePaths : undefined,
        exact_file_paths: exactFilePaths || undefined,
        start_time: startTime || undefined,
        end_time: endTime || undefined,
        is_regex: isRegex,
        case_sensitive: caseSensitive,
        whole_word: wholeWord,
        context_lines: contextLines,
        page,
        page_size: 50,
        group_by_file: true,
        per_file_preview: perFilePreview,
        file_page: page,
        file_page_size: filePageSize,
        file_sort: fileSort,
      };
      const res = await this.api("/api/search", "POST", payload);

      if (!res.ok) {
        throw new Error(await res.text());
      }

      const data = await res.json();
      const emptyState = document.getElementById("search-empty-state");
      if (emptyState) emptyState.style.display = "none";
      const optsPopover = document.getElementById("search-options-popover");
      if (optsPopover) optsPopover.style.display = "none";
      const quickPopover = document.getElementById("search-quick-popover");
      if (quickPopover) quickPopover.style.display = "none";
      this.onSearchKeywordInput(keyword);
      if (resCard) resCard.style.display = "block";
      const costBadge = document.getElementById("search-cost-badge");
      if (costBadge) costBadge.innerText = `耗时 ${data.cost_ms} ms`;

      const isGroupedResp = Array.isArray(data.file_groups);
      this.searchState.groupedMode = isGroupedResp;
      const groupToolbar = document.getElementById("search-group-toolbar");
      const filesNav = document.getElementById("search-files-nav");
      const sortSel = document.getElementById("search-file-sort");

      if (isGroupedResp) {
        const groups = data.file_groups || [];
        this.searchState.totalHits = data.total_hits || 0;
        this.searchState.totalFiles = data.total_files || (Array.isArray(data.file_summaries) ? data.file_summaries.length : groups.length);
        this.searchState.filePage = data.file_page || page;
        this.searchState.filePageSize = data.file_page_size || filePageSize;
        this.searchState.currentPage = this.searchState.filePage;
        this.searchState.fileSort = data.file_sort || fileSort;
        this.searchState.truncated = !!data.truncated;
        this.searchState.excludedNoTimeCount = data.excluded_no_time_count || 0;
        if (sortSel) sortSel.value = this.searchState.fileSort;

        this.searchState.loadedFilesCount = append ? (this.searchState.loadedFilesCount + groups.length) : groups.length;
        const pageHitCount = groups.reduce((acc, g) => acc + ((g.hits && g.hits.length) || 0), 0);
        this.searchState.renderedCount = append ? (this.searchState.renderedCount + pageHitCount) : pageHitCount;
        this.searchState.hasMore = this.searchState.loadedFilesCount < this.searchState.totalFiles;

        if (Array.isArray(data.file_summaries)) {
          this.searchState.fileSummaries = data.file_summaries;
          if (!this.searchState.focusedFilePath) {
            this.searchState.allFileSummaries = data.file_summaries;
          }
        }
        if (groupToolbar) groupToolbar.style.display = this.searchState.totalFiles > 0 ? "flex" : "none";
      } else {
        if (groupToolbar) groupToolbar.style.display = "none";
        if (filesNav) filesNav.style.display = "none";
        this.searchState.totalHits = data.total_hits || 0;
        this.searchState.currentPage = page;
        const hits = data.hits || [];
        this.searchState.renderedCount = append ? (this.searchState.renderedCount + hits.length) : hits.length;
        this.searchState.hasMore = this.searchState.renderedCount < this.searchState.totalHits;
      }

      const titleBadge = document.getElementById("search-result-title");
      if (titleBadge) {
        let excludedTip = "";
        if (data.excluded_no_time_count && data.excluded_no_time_count > 0) {
          excludedTip = `，已排除 ${data.excluded_no_time_count.toLocaleString()} 条无有效时间戳记录`;
        }
        let timeTip = "";
        if (startTime || endTime) {
          timeTip = (startTime && endTime && startTime !== endTime)
            ? ` [已聚焦: ${startTime} ~ ${endTime}]`
            : ` [已聚焦: ${startTime || endTime}]`;
        }
        if (isGroupedResp) {
          const truncTip = data.truncated ? "（已达全局采集上限，可聚焦单文件查看完整命中）" : "";
          titleBadge.innerText = `全包检索结果 (共 ${this.searchState.totalFiles.toLocaleString()} 个文件命中 ${this.searchState.totalHits.toLocaleString()} 处，已展示 ${this.searchState.loadedFilesCount.toLocaleString()} 个文件${excludedTip})${truncTip}${timeTip}`;
        } else if (this.searchState.totalHits > 50) {
          titleBadge.innerText = `全包检索结果 (共 ${this.searchState.totalHits.toLocaleString()} 处匹配，已呈现 ${this.searchState.renderedCount.toLocaleString()} 条${excludedTip})${timeTip}`;
        } else {
          titleBadge.innerText = `全包检索结果 (共 ${this.searchState.totalHits.toLocaleString()} 处匹配${excludedTip})${timeTip}`;
        }
      }

      if (!append && keyword) {
        this.saveRecentSearch(keyword);
      }

      if (!append) {
        this.renderSearchHistogram(data.histogram, data.extracted_traces);
      }

      if (isGroupedResp) {
        if (!append) {
          this.renderSearchFilesNav();
        }
        this.renderSearchFileGroups(data.file_groups || [], keyword, isRegex, caseSensitive, wholeWord, append);
        this._syncSearchHasMoreState();
        const singleFilePath = this._getAutoScrollSingleFilePath();
        if (singleFilePath) {
          const singleEntry = this.searchState.fileGroupsMap.get(singleFilePath);
          this._updateSingleFileHeaderTitle(singleFilePath);
          this.updateSearchSentinel();
          this._renderSingleFilePagination(singleEntry);
        } else {
          this.updateSearchSentinel();
          this.renderSearchPagination(this.searchState.totalFiles, this.searchState.filePage, this.searchState.filePageSize, true);
        }
      } else {
        const hits = data.hits || [];
        this.renderSearchHits(hits, keyword, isRegex, caseSensitive, wholeWord, append);
        this.updateSearchSentinel();
        this.renderSearchPagination(this.searchState.totalHits, page, 50, false);
      }

      this.updateSearchFloatingNav();
      return true;
    } catch (e) {
      this.toastError("检索失败: " + e.message);
      if (sentinel) {
        sentinel.style.display = "block";
        sentinel.innerHTML = `<span style="color: var(--danger);">加载失败: ${this.escape(e.message)}</span>`;
      }
      return false;
    } finally {
      this.searchState.isLoadingMore = false;
      if (btn && !append) {
        btn.disabled = false;
        btn.innerText = "🔎 执行全包检索";
      }
    }
  },

  _getAutoScrollSingleFilePath() {
    const state = this.searchState;
    if (!state || !state.groupedMode) return "";
    if (state.focusedFilePath) return state.focusedFilePath;
    if (state.totalFiles === 1 && state.fileGroupsMap && state.fileGroupsMap.size === 1) {
      const iter = state.fileGroupsMap.keys().next();
      return iter && !iter.done ? (iter.value || "") : "";
    }
    return "";
  },

  _hasMoreInSingleFile(entry) {
    if (!entry) return false;
    const cachedLen = Array.isArray(entry.hits) ? entry.hits.length : (entry.loadedCount || 0);
    const renderedEnd = typeof entry.renderedEndIdx === "number" ? entry.renderedEndIdx : (entry.loadedCount || 0);
    return renderedEnd < cachedLen || (entry.loadedCount || 0) < (entry.totalHits || 0);
  },

  _findSearchFileGroupEl(filePath) {
    const c = document.getElementById("search-hits-container");
    if (!c || typeof c.querySelectorAll !== "function") return null;
    return Array.from(c.querySelectorAll(".search-file-group")).find(
      g => g.getAttribute?.("data-file-path") === filePath
    ) || null;
  },

  _syncSearchHasMoreState() {
    const state = this.searchState;
    if (!state) return;
    const singleFilePath = this._getAutoScrollSingleFilePath();
    if (singleFilePath && state.fileGroupsMap) {
      const entry = state.fileGroupsMap.get(singleFilePath);
      state.hasMore = this._hasMoreInSingleFile(entry);
      state.renderedCount = entry ? (entry.loadedCount || 0) : 0;
    } else if (state.groupedMode) {
      state.hasMore = (state.loadedFilesCount || 0) < (state.totalFiles || 0);
    }
  },

  _updateSingleFileHeaderTitle(filePath) {
    const titleBadge = document.getElementById("search-result-title");
    const state = this.searchState;
    if (!titleBadge || !state || !state.fileGroupsMap) return;
    const entry = state.fileGroupsMap.get(filePath);
    if (!entry) return;

    let excludedTip = "";
    if (state.excludedNoTimeCount && state.excludedNoTimeCount > 0) {
      excludedTip = `，已排除 ${state.excludedNoTimeCount.toLocaleString()} 条无有效时间戳记录`;
    }
    let timeTip = "";
    if (state.startTime || state.endTime) {
      timeTip = (state.startTime && state.endTime && state.startTime !== state.endTime)
        ? ` [已聚焦: ${state.startTime} ~ ${state.endTime}]`
        : ` [已聚焦: ${state.startTime || state.endTime}]`;
    }
    const isWindowed = entry.renderedStartIdx > 0 || entry.renderedEndIdx < entry.loadedCount;
    const domCount = Math.max(0, (entry.renderedEndIdx || 0) - (entry.renderedStartIdx || 0));
    const windowTip = isWindowed ? `，视口驻留 ${domCount.toLocaleString()} 条` : "";
    const truncTip = (entry.truncated || state.truncated) ? "（已达采集上限）" : "";
    const totalLabel = `${(entry.totalHits || 0).toLocaleString()}${entry.truncated ? "+" : ""}`;
    titleBadge.innerText = `单文件聚焦结果 (已加载 ${(entry.loadedCount || 0).toLocaleString()} / ${totalLabel} 处匹配${windowTip}${excludedTip})${truncTip}${timeTip}`;
  },

  _renderSingleFilePagination(entry) {
    const container = document.getElementById("search-pagination");
    if (!container) return;
    if (!entry) {
      container.innerHTML = "";
      return;
    }
    const batchSize = this.SEARCH_SINGLE_FILE_BATCH_SIZE || 50;
    const maxDom = this.SEARCH_SINGLE_FILE_MAX_DOM_ROWS || 200;
    const totalHits = entry.totalHits || 0;
    const loadedCount = entry.loadedCount || 0;
    const cachedLen = Array.isArray(entry.hits) ? entry.hits.length : loadedCount;
    const hasMore = this._hasMoreInSingleFile(entry);
    if (!hasMore && totalHits <= batchSize && cachedLen <= maxDom) {
      container.innerHTML = "";
      return;
    }

    const rStart = typeof entry.renderedStartIdx === "number" ? entry.renderedStartIdx : 0;
    const rEnd = typeof entry.renderedEndIdx === "number" ? entry.renderedEndIdx : loadedCount;
    const domCount = Math.max(0, rEnd - rStart);
    const winStart = domCount > 0 ? rStart + 1 : 0;
    const winEnd = domCount > 0 ? rEnd : 0;
    const remaining = Math.max(0, totalHits - loadedCount);
    const cachedRemaining = Math.max(0, cachedLen - rEnd);
    const nextBatch = cachedRemaining > 0
      ? Math.min(this.SEARCH_SINGLE_FILE_WINDOW_STEP || 50, cachedRemaining)
      : Math.min(batchSize, remaining);
    const nextBtnLabel = cachedRemaining > 0
      ? `向下滚动展示缓存 (+${nextBatch} 条) ▶`
      : `加载下一批 (+${nextBatch} 条) ▶`;
    const totalLabel = `${totalHits.toLocaleString()}${entry.truncated ? "+" : ""}`;

    container.innerHTML = `
      <div style="display: flex; align-items: center; justify-content: space-between; width: 100%; gap: 12px; font-size: 12px; color: var(--text-dim); padding-top: 8px; border-top: 1px solid rgba(255, 255, 255, 0.06);">
        <div style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap;">
          <span>当前视口第 <b>${winStart.toLocaleString()}</b>–<b>${winEnd.toLocaleString()}</b> 条</span>
          <span style="color: var(--text-muted); font-size: 11px;">(DOM 驻留 ${domCount.toLocaleString()} 条 · 已加载 ${loadedCount.toLocaleString()} / ${totalLabel} 条)</span>
        </div>
        <div style="display: flex; align-items: center; gap: 8px;">
          <button type="button" class="btn btn-secondary btn-xs" onclick="app.scrollSearchResultsTo('top')" title="回到检索结果顶部">⬆ 回到顶部</button>
          ${hasMore ? `
            <button type="button" class="btn btn-primary btn-xs" onclick="app.loadNextSearchPage()" ${entry.loading ? "disabled" : ""}>${entry.loading ? "⏳ 正在加载..." : nextBtnLabel}</button>
          ` : `
            <span class="badge badge-success" style="font-size: 11px;">已加载到底</span>
          `}
        </div>
      </div>
    `;
  },

  updateSearchSentinel() {
    const sentinel = document.getElementById("search-scroll-sentinel");
    if (!sentinel) return;
    if (this.searchState.totalHits === 0) {
      sentinel.style.display = "none";
      return;
    }
    const singleFilePath = this._getAutoScrollSingleFilePath();
    if (singleFilePath && this.searchState.fileGroupsMap) {
      const entry = this.searchState.fileGroupsMap.get(singleFilePath);
      if (!entry) {
        sentinel.style.display = "none";
        return;
      }
      sentinel.style.display = "block";
      const totalHits = entry.totalHits || 0;
      const loadedCount = entry.loadedCount || 0;
      const rStart = typeof entry.renderedStartIdx === "number" ? entry.renderedStartIdx : 0;
      const rEnd = typeof entry.renderedEndIdx === "number" ? entry.renderedEndIdx : loadedCount;
      const domCount = Math.max(0, rEnd - rStart);
      const isWindowed = rStart > 0 || rEnd < loadedCount;
      const totalLabel = `${totalHits.toLocaleString()}${entry.truncated ? "+" : ""}`;
      if (entry.loading) {
        sentinel.innerHTML = `<span class="spinner-border spinner-border-sm" style="margin-right: 6px;"></span>正在自动加载后续匹配内容（已加载 ${loadedCount.toLocaleString()} / ${totalLabel} 条）...`;
      } else if (entry.autoLoadPaused) {
        sentinel.innerHTML = `
          <div style="display: flex; align-items: center; justify-content: center; gap: 8px; color: #fbbf24; cursor: pointer;" onclick="app.loadNextSearchPage()">
            <span>⚠️ 自动加载已暂停（上次加载失败），点击重试加载后续内容（已加载 ${loadedCount.toLocaleString()} / ${totalLabel} 条）</span>
          </div>
        `;
      } else if (this._hasMoreInSingleFile(entry)) {
        const remaining = Math.max(0, totalHits - loadedCount);
        const cachedRemaining = Math.max(0, (Array.isArray(entry.hits) ? entry.hits.length : loadedCount) - rEnd);
        const detail = cachedRemaining > 0
          ? `视口第 ${(domCount > 0 ? rStart + 1 : 0).toLocaleString()}–${rEnd.toLocaleString()} 条，下方还有 ${cachedRemaining.toLocaleString()} 条缓存内容`
          : `已加载 ${loadedCount.toLocaleString()} / ${totalLabel} 条，剩余 ${remaining.toLocaleString()} 条`;
        sentinel.innerHTML = `
          <div style="display: flex; align-items: center; justify-content: center; gap: 8px; color: var(--text-dim); cursor: pointer;" onclick="app.loadNextSearchPage()">
            <span>🔽 向下滚动自动加载后续内容，或点击立即加载下一批（${detail}）</span>
          </div>
        `;
      } else {
        const windowHint = isWindowed
          ? `（已启用滑动窗口保护，当前 DOM 驻留 ${domCount.toLocaleString()} 条）`
          : "";
        sentinel.innerHTML = `
          <div style="color: var(--text-muted); font-size: 11.5px; padding: 4px 0;">
            ✔ 已完整加载当前文件全部 ${totalLabel} 处匹配结果${windowHint}
          </div>
        `;
      }
      return;
    }

    sentinel.style.display = "block";
    if (this.searchState.hasMore) {
      if (this.searchState.groupedMode) {
        const remainingFiles = Math.max(0, (this.searchState.totalFiles || 0) - (this.searchState.loadedFilesCount || 0));
        const nextFilePage = (this.searchState.filePage || 1) + 1;
        sentinel.innerHTML = `
          <div style="display: flex; align-items: center; justify-content: center; gap: 8px; color: var(--text-dim); cursor: pointer;" onclick="app.loadNextSearchPage()">
            <span>🔽 向下滚动自动加载下一批文件，或点击立即加载第 ${nextFilePage} 批文件（还剩 ${remainingFiles.toLocaleString()} 个命中文件）</span>
          </div>
        `;
      } else {
        sentinel.innerHTML = `
          <div style="display: flex; align-items: center; justify-content: center; gap: 8px; color: var(--text-dim); cursor: pointer;" onclick="app.loadNextSearchPage()">
            <span>🔽 向下滚动自动翻页，或点击直接加载下一批 (第 ${this.searchState.currentPage + 1} 页)</span>
          </div>
        `;
      }
    } else if (this.searchState.groupedMode) {
      sentinel.innerHTML = `
        <div style="color: var(--text-muted); font-size: 11.5px; padding: 4px 0;">
          ✔ 已展示全部 ${(this.searchState.totalFiles || 0).toLocaleString()} 个命中文件（共 ${this.searchState.totalHits.toLocaleString()} 处匹配；长文件可在卡片内单独展开更多）
        </div>
      `;
    } else {
      sentinel.innerHTML = `
        <div style="color: var(--text-muted); font-size: 11.5px; padding: 4px 0;">
          ✔ 已完整加载全部 ${this.searchState.totalHits.toLocaleString()} 处匹配结果
        </div>
      `;
    }
  },

  onSearchScroll() {
    if (this._searchScrollTicking) return;
    this._searchScrollTicking = true;
    requestAnimationFrame(() => {
      this._searchScrollTicking = false;
      this.handleSearchScroll();
    });
  },

  handleSearchScroll() {
    const view = document.getElementById("search-results-region") || document.getElementById("viewer-search-view");
    if (!view) return;
    this.updateSearchFloatingNav();
    if (!this.searchState) return;

    const singleFilePath = this._getAutoScrollSingleFilePath();
    if (singleFilePath && this.searchState.fileGroupsMap) {
      const entry = this.searchState.fileGroupsMap.get(singleFilePath);
      if (!entry) return;
      const groupEl = this._findSearchFileGroupEl(singleFilePath);
      this._syncSingleFileDomWindow(singleFilePath, view, groupEl);

      const { scrollTop, clientHeight, scrollHeight } = view;
      const distToBottom = scrollHeight - (scrollTop + clientHeight);
      if (distToBottom > 600 && entry.autoLoadPaused) {
        entry.autoLoadPaused = false;
        this.updateSearchSentinel();
      }
      const preloadMargin = this.SEARCH_SCROLL_PRELOAD_MARGIN_PX || 450;
      const isCollapsed = !!groupEl?.classList?.contains?.("collapsed");
      if (distToBottom < preloadMargin && !isCollapsed) {
        const cachedLen = Array.isArray(entry.hits) ? entry.hits.length : (entry.loadedCount || 0);
        if (entry.renderedEndIdx < cachedLen) {
          this._slideSingleFileWindowDown(singleFilePath, entry, groupEl, view);
        } else if (!entry.loading && !entry.autoLoadPaused && entry.loadedCount < entry.totalHits) {
          this.loadMoreInSearchFile(singleFilePath);
        }
      }
      return;
    }

    if (!this.searchState.hasMore || this.searchState.isLoadingMore) return;

    const { scrollTop, clientHeight, scrollHeight } = view;
    // 离底部小于 450px 时提前预加载下一批，实现无缝连贯滚动
    if (scrollHeight - (scrollTop + clientHeight) < (this.SEARCH_SCROLL_PRELOAD_MARGIN_PX || 450)) {
      this.loadNextSearchPage();
    }
  },

  scrollSearchResultsTo(target) {
    const region = document.getElementById("search-results-region") || document.getElementById("viewer-search-view");
    if (!region) return;
    const singleFilePath = this._getAutoScrollSingleFilePath();
    if (singleFilePath && this.searchState?.fileGroupsMap) {
      const entry = this.searchState.fileGroupsMap.get(singleFilePath);
      const groupEl = this._findSearchFileGroupEl(singleFilePath);
      if (entry && Array.isArray(entry.hits) && entry.hits.length > 0 && groupEl) {
        const maxDom = this.SEARCH_SINGLE_FILE_MAX_DOM_ROWS || 200;
        if (target !== "bottom" && entry.renderedStartIdx > 0) {
          this._renderSingleFileWindowSlice(singleFilePath, entry, groupEl, 0, Math.min(entry.hits.length, maxDom));
        } else if (target === "bottom" && entry.renderedEndIdx < entry.hits.length) {
          const end = entry.hits.length;
          const start = Math.max(0, end - maxDom);
          this._renderSingleFileWindowSlice(singleFilePath, entry, groupEl, start, end);
        }
      }
    }
    if (typeof region.scrollTo !== "function") return;
    const top = target === "bottom" ? region.scrollHeight : 0;
    region.scrollTo({ top, behavior: "smooth" });
  },

  updateSearchFloatingNav() {
    const nav = document.getElementById("search-floating-nav");
    const region = document.getElementById("search-results-region");
    const resCard = document.getElementById("search-results-card");
    if (!nav || !region) return;

    const hasVisibleResults = !resCard || resCard.style.display !== "none";
    const isScrollable = region.scrollHeight > region.clientHeight + 40;
    if (!hasVisibleResults || !isScrollable) {
      nav.style.display = "none";
      return;
    }

    nav.style.display = "inline-flex";
    const btnTop = document.getElementById("btn-search-float-top");
    const btnBottom = document.getElementById("btn-search-float-bottom");
    if (btnTop) btnTop.disabled = region.scrollTop < 80;
    if (btnBottom) btnBottom.disabled = (region.scrollHeight - region.scrollTop - region.clientHeight) < 60;
  },

  loadNextSearchPage() {
    if (!this.searchState) return;
    const singleFilePath = this._getAutoScrollSingleFilePath();
    if (singleFilePath && this.searchState.fileGroupsMap) {
      const entry = this.searchState.fileGroupsMap.get(singleFilePath);
      if (!entry || entry.loading) return;
      entry.autoLoadPaused = false;
      const cachedLen = Array.isArray(entry.hits) ? entry.hits.length : (entry.loadedCount || 0);
      if (entry.renderedEndIdx < cachedLen) {
        const view = document.getElementById("search-results-region") || document.getElementById("viewer-search-view");
        const groupEl = this._findSearchFileGroupEl(singleFilePath);
        this._slideSingleFileWindowDown(singleFilePath, entry, groupEl, view);
      } else if (entry.loadedCount < entry.totalHits) {
        this.loadMoreInSearchFile(singleFilePath);
      }
      return;
    }
    if (!this.searchState.hasMore || this.searchState.isLoadingMore) return;
    const nextPage = this.searchState.groupedMode
      ? ((this.searchState.filePage || 1) + 1)
      : ((this.searchState.currentPage || 1) + 1);
    this.doSearch(nextPage, true);
  },

  isSearchHistogramCollapsed() {
    try {
      return typeof localStorage !== "undefined" && localStorage.getItem("searchHistogramCollapsed") === "1";
    } catch (_) {
      return false;
    }
  },

  toggleSearchHistogram(forceCollapsed) {
    const histCard = document.getElementById("search-histogram-card");
    const btn = document.getElementById("btn-toggle-search-histogram");
    if (!histCard) return;
    const nextCollapsed = forceCollapsed !== undefined ? !!forceCollapsed : histCard.style.display !== "none";
    histCard.style.display = nextCollapsed ? "none" : "block";
    if (btn) {
      btn.innerText = nextCollapsed ? "📈 展开时序图 ▾" : "📈 隐藏时序图 ▴";
    }
    try {
      if (typeof localStorage !== "undefined") {
        localStorage.setItem("searchHistogramCollapsed", nextCollapsed ? "1" : "0");
      }
    } catch (_) {}
  },

  SEARCH_QUICK_PRESETS: [
    { label: "🚨 ERROR / FATAL", query: "ERROR | FATAL", title: "检索所有错误与致命崩溃日志" },
    { label: "⏱️ 超时与慢请求", query: "timeout | slow request", title: "检索超时与慢请求告警" },
    { label: "💥 崩溃与堆栈", query: "panic | segfault | backtrace", title: "检索进程崩溃、段错误与调用栈" },
    { label: "🔌 断连与异常", query: "down | disconnect | failed", title: "检索节点掉线、断连与失败事件" },
  ],

  renderSearchQuickPresetsHtml() {
    return this.SEARCH_QUICK_PRESETS.map(p => `
      <button type="button" class="search-preset-chip" data-kw="${this.escape(p.query)}" title="${this.escape(p.title)}" onclick="app.applySearchPreset(this.dataset.kw)">${this.escape(p.label)}</button>
    `).join("");
  },

  renderSearchQuickPresets() {
    const emptyPresets = document.getElementById("search-empty-presets");
    if (emptyPresets) {
      emptyPresets.innerHTML = this.renderSearchQuickPresetsHtml();
    }
  },

  applySearchPreset(kw) {
    const quickPopover = document.getElementById("search-quick-popover");
    if (quickPopover) quickPopover.style.display = "none";
    this.onSearchKeywordInput(kw);
    if (typeof this.fillAndSearch === "function") {
      this.fillAndSearch(kw);
    } else {
      const input = document.getElementById("search-keyword");
      if (input) input.value = kw;
      this.doSearch(1);
    }
  },

  onSearchKeywordInput(val) {
    const clearBtn = document.getElementById("btn-clear-search-keyword");
    if (clearBtn) {
      clearBtn.style.display = (val && String(val).trim()) ? "inline-flex" : "none";
    }
  },

  clearAndResetArchiveSearch() {
    const quickPopover = document.getElementById("search-quick-popover");
    if (quickPopover) quickPopover.style.display = "none";
    const levelEl = document.getElementById("search-level");
    if (levelEl) levelEl.value = "ALL";
    const archID = this.currentViewingArchiveID || document.getElementById("search-archive-select")?.value || "";
    this.resetArchiveSearchState(archID);
    const kwEl = document.getElementById("search-keyword");
    if (kwEl) kwEl.focus();
  },

  toggleSearchQuickPopover(event) {
    if (event) event.stopPropagation();
    const popover = document.getElementById("search-quick-popover");
    const optsPopover = document.getElementById("search-options-popover");
    if (optsPopover) optsPopover.style.display = "none";
    if (!popover) return;

    const isHidden = popover.style.display === "none" || !popover.style.display;
    if (isHidden) {
      const recents = Array.isArray(this.recentSearches) ? this.recentSearches : [];
      const recentHtml = recents.length > 0
        ? `
          <div>
            <div class="search-quick-section-title" style="display: flex; justify-content: space-between; align-items: center;">
              <span>⏱️ 最近检索</span>
              <span class="search-chip-clear" onclick="app.clearRecentSearches(); app.toggleSearchQuickPopover()" title="清空搜索历史">清空</span>
            </div>
            <div class="search-quick-chips-wrap">
              ${recents.map(kw => `<span class="search-chip" data-kw="${this.escape(kw)}" onclick="app.applySearchPreset(this.dataset.kw)">${this.escape(kw)}</span>`).join("")}
            </div>
          </div>
        `
        : "";
      popover.innerHTML = `
        <div>
          <div class="search-quick-section-title">⚡ 高频排障预设</div>
          <div class="search-quick-chips-wrap">${this.renderSearchQuickPresetsHtml()}</div>
        </div>
        ${recentHtml}
      `;
      popover.style.display = "flex";
      if (!this._searchQuickOutsideBound) {
        this._searchQuickOutsideBound = true;
        document.addEventListener("click", () => {
          const p = document.getElementById("search-quick-popover");
          if (p) p.style.display = "none";
        });
      }
    } else {
      popover.style.display = "none";
    }
  },

  toggleSearchOptionsPopover(event) {
    if (event) event.stopPropagation();
    const quickPopover = document.getElementById("search-quick-popover");
    if (quickPopover) quickPopover.style.display = "none";
    const popover = document.getElementById("search-options-popover");
    if (!popover) return;
    const isHidden = popover.style.display === "none" || !popover.style.display;
    popover.style.display = isHidden ? "flex" : "none";
    if (isHidden && !this._searchOptionsOutsideBound) {
      this._searchOptionsOutsideBound = true;
      document.addEventListener("click", () => {
        const p = document.getElementById("search-options-popover");
        if (p) p.style.display = "none";
      });
    }
  },

  renderSearchHistogram(histogram, traces) {
    const histCard = document.getElementById("search-histogram-card");
    const toggleBtn = document.getElementById("btn-toggle-search-histogram");
    const chart = document.getElementById("search-histogram-chart");
    const traceChips = document.getElementById("search-trace-chips");
    const traceList = document.getElementById("search-trace-list");
    if (!histCard || !chart) return;

    if (!histogram || histogram.length === 0) {
      histCard.style.display = "none";
      if (toggleBtn) toggleBtn.style.display = "none";
      return;
    }

    const collapsed = this.isSearchHistogramCollapsed();
    histCard.style.display = collapsed ? "none" : "block";
    if (toggleBtn) {
      toggleBtn.style.display = "inline-flex";
      toggleBtn.innerText = collapsed ? "📈 展开时序图 ▾" : "📈 隐藏时序图 ▴";
    }
    const filterBar = document.getElementById("search-histogram-filter-bar");
    const filterText = document.getElementById("search-histogram-filter-text");
    if (filterBar && filterText) {
      if (this.searchState && (this.searchState.startTime || this.searchState.endTime)) {
        filterBar.style.display = "flex";
        const st = this.searchState.startTime || "*";
        const et = this.searchState.endTime || "*";
        filterText.innerText = (st !== et) ? `${st} ~ ${et}` : st;
      } else {
        filterBar.style.display = "none";
      }
    }

    let maxCount = 1;
    histogram.forEach(b => {
      if (b.total_count > maxCount) maxCount = b.total_count;
    });

    const totalBuckets = histogram.length;
    // 动态确定刻度标签显示步长，确保展示 4~5 个关键时间点且每个点有充裕宽度排版年月日
    const labelStep = totalBuckets <= 4 ? 1 : Math.max(1, Math.floor((totalBuckets - 1) / 4));

    let barsHtml = `<div style="display: flex; align-items: flex-end; width: 100%; height: 68px; gap: 3px; padding-bottom: 24px; box-sizing: border-box; position: relative;">`;

    histogram.forEach((b, i) => {
      const heightPercent = Math.max(8, Math.round((b.total_count / maxCount) * 100));
      
      // 提取完整的年月日 (YYYY-MM-DD) 与具体时间 (HH:mm)
      let datePart = "";
      let timePart = "";
      if (b.timestamp && b.timestamp.length >= 10) {
        datePart = b.timestamp.substring(0, 10);
        if (b.timestamp.length >= 16) {
          timePart = b.timestamp.substring(11, 16);
        } else if (b.timestamp.length > 10) {
          timePart = b.timestamp.substring(11);
        }
      } else {
        datePart = b.timestamp || "";
      }

      // 是否在当前柱子下方渲染刻度标签 (首个、按步长间隔、以及最后一个)
      const shouldShowLabel = (i === 0) || (i % labelStep === 0 && i < totalBuckets - 1) || (i === totalBuckets - 1 && (totalBuckets - 1) % labelStep !== 0);

      let labelTransform = "translateX(-50%)";
      let labelLeft = "50%";
      if (i === 0) {
        labelTransform = "translateX(0)";
        labelLeft = "0";
      } else if (i === totalBuckets - 1) {
        labelTransform = "translateX(-100%)";
        labelLeft = "100%";
      }

      const bucketStart = b.start_time || b.timestamp;
      const bucketEnd = b.end_time || bucketStart;
      const timeSpanText = (bucketEnd && bucketEnd !== bucketStart) ? `${bucketStart} ~ ${bucketEnd}` : bucketStart;

      barsHtml += `
        <div style="flex: 1; height: 100%; display: flex; flex-direction: column; justify-content: flex-end; position: relative; cursor: pointer;" 
             title="📅 时段: ${this.escape(timeSpanText)}\n📊 总计: ${b.total_count} 条\n🔴 FATAL: ${b.fatal_count} | 🟠 ERROR: ${b.error_count} | 🟡 WARN: ${b.warn_count} | 🔵 INFO: ${b.info_count}\n💡 点击快速聚焦此波峰时段" 
             data-start="${this.escape(bucketStart)}"
             data-end="${this.escape(bucketEnd)}"
             onclick="app.zoomHistogram(this.dataset.start, this.dataset.end)">
          <div style="width: 100%; height: ${heightPercent}%; display: flex; flex-direction: column; border-radius: 2px; overflow: hidden; background: #334155; transition: opacity 0.15s;" onmouseover="this.style.opacity='0.8'" onmouseout="this.style.opacity='1'">
            ${b.fatal_count > 0 ? `<div style="height: ${(b.fatal_count / b.total_count)*100}%; background: #ef4444;"></div>` : ''}
            ${b.error_count > 0 ? `<div style="height: ${(b.error_count / b.total_count)*100}%; background: #f59e0b;"></div>` : ''}
            ${b.warn_count > 0 ? `<div style="height: ${(b.warn_count / b.total_count)*100}%; background: #fbbf24;"></div>` : ''}
            ${b.info_count > 0 ? `<div style="height: ${(b.info_count / b.total_count)*100}%; background: #38bdf8;"></div>` : ''}
          </div>
          ${shouldShowLabel ? `
            <div style="position: absolute; bottom: 0; left: ${labelLeft}; transform: ${labelTransform}; font-size: 10px; line-height: 1.25; color: var(--text-dim); text-align: center; white-space: nowrap; pointer-events: none; padding-top: 4px;">
              <div style="color: var(--text-main); font-weight: 500; font-family: monospace;">${this.escape(datePart)}</div>
              ${timePart ? `<div style="color: var(--text-muted); font-size: 9.5px; font-family: monospace;">${this.escape(timePart)}</div>` : ''}
            </div>
          ` : ''}
        </div>
      `;
    });
    barsHtml += `</div>`;
    chart.innerHTML = barsHtml;

    // 渲染识别出的 TraceID
    if (traces && traces.length > 0) {
      traceChips.style.display = "block";
      traceList.innerHTML = traces.map(tr => `
        <button type="button" class="btn btn-secondary btn-xs" style="font-family: monospace; font-size: 11px; padding: 2px 8px; border-radius: 12px; background: rgba(56, 189, 248, 0.15); border-color: #38bdf8; color: #38bdf8;" data-trace="${this.escape(tr)}" onclick="app.drillDownTrace(this.dataset.trace)">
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

  zoomHistogram(startTime, endTime) {
    if (!startTime) return;
    const kwInput = document.getElementById("search-keyword");
    const levelElem = document.getElementById("search-level");
    const fileElem = document.getElementById("search-filepath");
    const regexElem = document.getElementById("search-is-regex");
    const caseElem = document.getElementById("search-case-sensitive");
    const wholeElem = document.getElementById("search-whole-word");
    const ctxElem = document.getElementById("search-context-lines");

    const curKw = kwInput ? kwInput.value.trim() : ((this.searchState && this.searchState.keyword) || "");
    const curLevel = levelElem ? levelElem.value : ((this.searchState && this.searchState.level) || "ALL");
    const curFilePath = fileElem ? fileElem.value.trim() : ((this.searchState && this.searchState.filePath) || "");
    const curIsRegex = regexElem ? !!regexElem.checked : ((this.searchState && this.searchState.isRegex) || false);
    const curCaseSensitive = caseElem ? !!caseElem.checked : ((this.searchState && this.searchState.caseSensitive) || false);
    const curWholeWord = wholeElem ? !!wholeElem.checked : ((this.searchState && this.searchState.wholeWord) || false);
    const fallbackContextLines = this._resolveContextLines(this.searchState ? this.searchState.contextLines : undefined, 2);
    const curContextLines = this._resolveContextLines(ctxElem ? ctxElem.value : undefined, fallbackContextLines);

    const overrides = {
      archive_id: this.currentViewingArchiveID || (this.searchState && this.searchState.archiveID) || "",
      keyword: curKw,
      terms: (this.searchState && Array.isArray(this.searchState.terms)) ? this.searchState.terms : [],
      operator: (this.searchState && this.searchState.operator) ? this.searchState.operator : "OR",
      file_path: curFilePath,
      file_paths: (this.searchState && Array.isArray(this.searchState.filePaths)) ? this.searchState.filePaths : [],
      exact_file_paths: !!(this.searchState && this.searchState.exactFilePaths),
      start_time: startTime,
      end_time: endTime || startTime,
      level: curLevel,
      is_regex: curIsRegex,
      case_sensitive: curCaseSensitive,
      whole_word: curWholeWord,
      context_lines: curContextLines,
      _keepFocus: !!(this.searchState && this.searchState.focusedFilePath),
      _skipSyncInputs: !!(this.searchState && this.searchState.focusedFilePath),
    };

    const timeLabel = (endTime && endTime !== startTime) ? `${startTime} ~ ${endTime}` : startTime;
    this.toastInfo(`已聚焦所选波峰时段 [${timeLabel}] 并联动检索`);
    this.doSearch(1, false, overrides);
  },

  clearSearchTimeFilter() {
    if (!this.searchState) return;
    const kwInput = document.getElementById("search-keyword");
    const levelElem = document.getElementById("search-level");
    const fileElem = document.getElementById("search-filepath");
    const regexElem = document.getElementById("search-is-regex");
    const caseElem = document.getElementById("search-case-sensitive");
    const wholeElem = document.getElementById("search-whole-word");
    const ctxElem = document.getElementById("search-context-lines");

    const curKw = kwInput ? kwInput.value.trim() : ((this.searchState && this.searchState.keyword) || "");
    const curLevel = levelElem ? levelElem.value : ((this.searchState && this.searchState.level) || "ALL");
    const curFilePath = fileElem ? fileElem.value.trim() : ((this.searchState && this.searchState.filePath) || "");
    const curIsRegex = regexElem ? !!regexElem.checked : ((this.searchState && this.searchState.isRegex) || false);
    const curCaseSensitive = caseElem ? !!caseElem.checked : ((this.searchState && this.searchState.caseSensitive) || false);
    const curWholeWord = wholeElem ? !!wholeElem.checked : ((this.searchState && this.searchState.wholeWord) || false);
    const fallbackContextLines = this._resolveContextLines(this.searchState ? this.searchState.contextLines : undefined, 2);
    const curContextLines = this._resolveContextLines(ctxElem ? ctxElem.value : undefined, fallbackContextLines);

    const overrides = {
      archive_id: this.currentViewingArchiveID || (this.searchState && this.searchState.archiveID) || "",
      keyword: curKw,
      terms: (this.searchState && Array.isArray(this.searchState.terms)) ? this.searchState.terms : [],
      operator: (this.searchState && this.searchState.operator) ? this.searchState.operator : "OR",
      file_path: curFilePath,
      file_paths: (this.searchState && Array.isArray(this.searchState.filePaths)) ? this.searchState.filePaths : [],
      exact_file_paths: !!(this.searchState && this.searchState.exactFilePaths),
      start_time: "",
      end_time: "",
      level: curLevel,
      is_regex: curIsRegex,
      case_sensitive: curCaseSensitive,
      whole_word: curWholeWord,
      context_lines: curContextLines,
      _keepFocus: !!(this.searchState && this.searchState.focusedFilePath),
      _skipSyncInputs: !!(this.searchState && this.searchState.focusedFilePath),
    };
    this.toastInfo("已清除时段聚焦，恢复全时段检索");
    this.doSearch(1, false, overrides);
  },

  _extractSearchHighlightTerms(keyword, isRegex = false) {
    if (typeof this.parseSearchQueryExpression === "function") {
      return this.parseSearchQueryExpression(keyword, isRegex).terms;
    }
    const raw = String(keyword || "").trim();
    if (!raw) return [];
    if (isRegex) return [raw];
    if (raw.includes("&&")) {
      return raw.split("&&").map(s => s.trim()).filter(Boolean);
    }
    if (raw.includes(" | ")) {
      return raw.split(" | ").map(s => s.trim()).filter(Boolean);
    }
    return [raw];
  },

  _buildSearchHighlightReg(keyword, isRegex = false, caseSensitive = false, wholeWord = false) {
    const highlightTerms = keyword ? this._extractSearchHighlightTerms(keyword, isRegex) : [];
    if (highlightTerms.length === 0) return null;
    let pattern = isRegex
      ? keyword
      : highlightTerms.map(t => this.escapeRegex(t)).join("|");
    if (!pattern) return null;
    if (!isRegex && highlightTerms.length > 1) {
      pattern = `(?:${pattern})`;
    }
    if (wholeWord) {
      pattern = `\\b(?:${pattern})\\b`;
    }
    try {
      return new RegExp(`(${pattern})`, caseSensitive ? "g" : "gi");
    } catch (_) {
      return null;
    }
  },

  _renderSingleHitRowHtml(h, highlightReg, defaultArchID, keyword) {
    const traceMatch = (h.content || "").match(/(?:trace_?id|request_?id|req_?id)[=:]\s*([a-zA-Z0-9_-]+)/i);
    const traceID = traceMatch ? traceMatch[1] : "";

    let highlighted = this.escape(h.content);
    if (highlightReg) {
      highlightReg.lastIndex = 0;
      highlighted = highlighted.replace(highlightReg, '<span class="highlight">$1</span>');
    }

    const searchArchID = h.archive_id || defaultArchID;
    const lvl = (h.level || "INFO").toUpperCase();
    const levelClass = (lvl === "ERROR" || lvl === "FATAL" || lvl === "CRITICAL")
      ? "level-danger"
      : (lvl === "WARN" || lvl === "WARNING" ? "level-warning" : "level-info");
    const levelShort = lvl === "FATAL" || lvl === "CRITICAL" ? "F" : lvl === "ERROR" ? "E" : (lvl === "WARN" || lvl === "WARNING" ? "W" : "I");
    const hasContext = (Array.isArray(h.context_before) && h.context_before.length > 0) ||
      (Array.isArray(h.context_after) && h.context_after.length > 0);
    const jumpAttrs = `data-arch="${this.escape(searchArchID)}" data-path="${this.escape(h.file_path)}" data-line="${h.line_number || 1}" data-kw="${this.escape(keyword || "")}" onclick="app.openViewerAndJump(this.dataset.arch, this.dataset.path, parseInt(this.dataset.line, 10), this.dataset.kw)"`;

    if (!hasContext) {
      return `
        <div class="search-hit-row compact ${levelClass}">
          <span class="hit-lineno-link" title="点击在查看器中定位第 ${h.line_number || 1} 行" ${searchArchID ? jumpAttrs : ""}>:${h.line_number || 1}</span>
          <span class="hit-level-dot ${levelClass}" title="${this.escape(lvl)}">${levelShort}</span>
          ${h.timestamp ? `<span class="hit-compact-time">${this.escape(h.timestamp)}</span>` : ""}
          <span class="hit-compact-text" title="点击定位原文" ${searchArchID ? jumpAttrs : ""}>${highlighted}</span>
          <div class="hit-row-actions">
            ${traceID ? `<button class="btn btn-xs" style="background: rgba(56, 189, 248, 0.15); color: #38bdf8; border: 1px solid #38bdf8;" title="点击穿透下钻此 TraceID 调用链" data-trace="${this.escape(traceID)}" onclick="event.stopPropagation(); app.drillDownTrace(this.dataset.trace)">🔗 ${this.escape(traceID)}</button>` : ""}
            ${searchArchID ? `<button class="btn btn-primary btn-xs" title="在解包查看器中定位此行并阅读上下文" ${jumpAttrs}>👁️ 定位</button>` : ""}
          </div>
        </div>
      `;
    }

    let ctxHtml = "";
    if (h.context_before && h.context_before.length > 0) {
      ctxHtml += `<div class="hit-context">${h.context_before.map(l => this.escape(l)).join("<br>")}</div>`;
    }
    ctxHtml += `<div class="hit-line-content">${highlighted}</div>`;
    if (h.context_after && h.context_after.length > 0) {
      ctxHtml += `<div class="hit-context">${h.context_after.map(l => this.escape(l)).join("<br>")}</div>`;
    }

    return `
      <div class="search-hit-row with-context ${levelClass}">
        <div class="hit-header">
          <span class="hit-lineno-link" style="text-align: left; min-width: auto;" title="点击在查看器中定位第 ${h.line_number || 1} 行" ${searchArchID ? jumpAttrs : ""}><code>第 ${h.line_number || 1} 行</code></span>
          <div style="display: flex; align-items: center; gap: 6px;">
            ${traceID ? `<button class="btn btn-xs" style="background: rgba(56, 189, 248, 0.15); color: #38bdf8; border: 1px solid #38bdf8;" title="点击穿透下钻此 TraceID 调用链" data-trace="${this.escape(traceID)}" onclick="app.drillDownTrace(this.dataset.trace)">🔗 Trace: ${this.escape(traceID)}</button>` : ""}
            ${searchArchID ? `<button class="btn btn-primary btn-xs" title="在解包查看器中定位此行并阅读上下文" ${jumpAttrs}>👁️ 定位查看</button>` : ""}
            <span class="badge ${levelClass === "level-danger" ? "badge-danger" : levelClass === "level-warning" ? "badge-warning" : "badge-muted"}">${this.escape(lvl)}</span>
            <span style="color: var(--text-dim); font-size: 11px; margin-left: 4px;">${this.escape(h.timestamp || "")}</span>
          </div>
        </div>
        ${ctxHtml}
      </div>
    `;
  },

  _renderEmptySearchHitsState(container) {
    container.innerHTML = `
      <div style="text-align: center; color: var(--text-dim); padding: 28px 16px;">
        <div style="margin-bottom: 12px;">未匹配到符合条件的日志行，可尝试放宽条件或使用高频排障预设：</div>
        <div class="search-empty-presets">${this.renderSearchQuickPresetsHtml()}</div>
      </div>
    `;
  },

  _buildSearchGroupFooterHtml(filePath, loadedCount, totalHits, truncated, searchArchID, isLoading = false) {
    const remaining = Math.max(0, totalHits - loadedCount);
    if (remaining <= 0 && !truncated) return "";

    const nextBatch = Math.min(this.SEARCH_SINGLE_FILE_BATCH_SIZE || 50, remaining);
    const isFocusedThisFile = !!(this.searchState && this.searchState.focusedFilePath === filePath);
    const loadBtn = remaining > 0
      ? `<button type="button" class="btn btn-secondary btn-xs" data-path="${this.escape(filePath)}" onclick="app.loadMoreInSearchFile(this.dataset.path)" ${isLoading ? "disabled" : ""}>${isLoading ? "⏳ 正在加载..." : `🔽 加载本文件更多 (+${nextBatch} 条，剩余 ${remaining.toLocaleString()} 条)`}</button>`
      : isFocusedThisFile
        ? `<span style="color: #fbbf24;">⚠️ 已达单文件检索上限 (${totalHits.toLocaleString()} 条)，可缩小时间范围或打开原文查看</span>`
        : `<span style="color: #fbbf24;">⚠️ 全包模式已采集前 ${totalHits.toLocaleString()} 条，点击“只看此文件”可检索全部命中</span>`;
    const focusShortcut = (this.searchState && !this.searchState.focusedFilePath && this.searchState.totalFiles > 1)
      ? `<button type="button" class="btn btn-secondary btn-xs" data-path="${this.escape(filePath)}" onclick="app.focusSearchFile(this.dataset.path)" title="仅聚焦此文件，支持无限翻页">🎯 只看此文件</button>`
      : "";
    const openViewerShortcut = searchArchID
      ? `<button type="button" class="btn btn-secondary btn-xs" data-arch="${this.escape(searchArchID)}" data-path="${this.escape(filePath)}" onclick="app.openViewerAndJump(this.dataset.arch, this.dataset.path, 1, '')" title="在查看器中打开完整文件">📄 打开原文</button>`
      : "";

    return `
      <div class="search-file-group-footer">
        <div style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap;">${loadBtn}</div>
        <div style="display: flex; align-items: center; gap: 6px; flex-wrap: wrap;">${focusShortcut}${openViewerShortcut}</div>
      </div>
    `;
  },

  _levelBadgeClass(level) {
    const lvl = String(level || "").toUpperCase();
    if (lvl === "ERROR" || lvl === "FATAL" || lvl === "CRITICAL") return "level-danger";
    if (lvl === "WARN" || lvl === "WARNING") return "level-warning";
    return "level-info";
  },

  renderSearchFilesNav() {
    const navEl = document.getElementById("search-files-nav");
    const listEl = document.getElementById("search-files-nav-list");
    const titleEl = document.getElementById("search-files-nav-title");
    const focusBanner = document.getElementById("search-file-focus-banner");
    const filterInp = document.getElementById("search-files-nav-filter");
    if (!navEl || !listEl) return;

    const state = this.searchState || {};
    const summaries = (state.allFileSummaries && state.allFileSummaries.length > 0)
      ? state.allFileSummaries
      : (state.fileSummaries || []);

    if (!state.groupedMode || summaries.length === 0) {
      navEl.style.display = "none";
      listEl.innerHTML = "";
      if (focusBanner) focusBanner.style.display = "none";
      return;
    }

    navEl.style.display = "flex";
    if (titleEl) {
      titleEl.innerText = `📁 命中文件导航 (${summaries.length.toLocaleString()})`;
    }

    if (focusBanner) {
      if (state.focusedFilePath) {
        focusBanner.style.display = "flex";
        focusBanner.innerHTML = `
          <span>🎯 当前仅聚焦查看：<code style="color: #f8fafc;">${this.escape(state.focusedFilePath)}</code></span>
          <button type="button" class="btn btn-secondary btn-xs" onclick="app.clearSearchFileFocus()">✕ 返回全部 ${summaries.length.toLocaleString()} 个命中文件</button>
        `;
      } else {
        focusBanner.style.display = "none";
        focusBanner.innerHTML = "";
      }
    }

    if (filterInp && filterInp.value !== (state.filesNavFilter || "")) {
      filterInp.value = state.filesNavFilter || "";
    }

    const kw = (state.filesNavFilter || "").trim().toLowerCase();
    const filtered = kw
      ? summaries.filter(s => (s.file_path || "").toLowerCase().includes(kw))
      : summaries;

    if (filtered.length === 0) {
      listEl.innerHTML = `<span style="font-size: 11px; color: var(--text-dim); padding: 4px 0;">未找到包含 "${this.escape(kw)}" 的命中文件</span>`;
      return;
    }

    const maxChips = state.filesNavShowAll ? filtered.length : 60;
    const shown = filtered.slice(0, maxChips);
    const chipsHtml = shown.map(s => {
      const fp = s.file_path || "(未知文件)";
      const shortName = fp.split("/").pop() || fp;
      const lvlClass = this._levelBadgeClass(s.max_level);
      const isFocused = state.focusedFilePath && state.focusedFilePath === fp;
      const countTxt = `${(s.total_hits || 0).toLocaleString()}${s.truncated ? "+" : ""}`;
      return `
        <button type="button" class="search-file-chip${isFocused ? " active" : ""}" data-path="${this.escape(fp)}" title="${this.escape(fp)} (${countTxt} 条匹配 · ${this.escape(s.max_level || "INFO")})" onclick="app.jumpOrFocusSearchFile(this.dataset.path)">
          <span class="search-file-chip-dot ${lvlClass}"></span>
          <span class="search-file-chip-name">${this.escape(shortName)}</span>
          <span class="search-file-chip-count">${countTxt}</span>
        </button>
      `;
    }).join("");

    const moreBtn = (!state.filesNavShowAll && filtered.length > maxChips)
      ? `<button type="button" class="btn btn-secondary btn-xs" onclick="app.showAllSearchNavFiles()">展开全部 ${filtered.length.toLocaleString()} 个文件</button>`
      : "";

    listEl.innerHTML = chipsHtml + moreBtn;
  },

  showAllSearchNavFiles() {
    if (!this.searchState) return;
    this.searchState.filesNavShowAll = true;
    this.renderSearchFilesNav();
  },

  filterSearchFilesNav(kw) {
    if (!this.searchState) return;
    this.searchState.filesNavFilter = String(kw || "");
    this.renderSearchFilesNav();
  },

  jumpOrFocusSearchFile(filePath) {
    if (!filePath) return;
    const container = document.getElementById("search-hits-container");
    if (container && typeof container.querySelectorAll === "function") {
      const groups = Array.from(container.querySelectorAll(".search-file-group"));
      const targetGroup = groups.find(g => g.getAttribute?.("data-file-path") === filePath);
      if (targetGroup) {
        targetGroup.classList?.remove?.("collapsed");
        targetGroup.classList?.add?.("search-group-flash");
        if (typeof targetGroup.scrollIntoView === "function") {
          targetGroup.scrollIntoView({ behavior: "smooth", block: "start" });
        }
        setTimeout(() => targetGroup.classList?.remove?.("search-group-flash"), 1200);
        return;
      }
    }
    this.focusSearchFile(filePath);
  },

  focusSearchFile(filePath) {
    if (!filePath || !this.searchState) return;
    const state = this.searchState;
    state.focusedFilePath = filePath;
    const view = document.getElementById("search-results-region") || document.getElementById("viewer-search-view");
    if (view) view.scrollTop = 0;
    this.doSearch(1, false, {
      archive_id: state.archiveID,
      keyword: state.keyword,
      terms: state.terms,
      operator: state.operator,
      file_path: "",
      file_paths: [filePath],
      exact_file_paths: true,
      start_time: state.startTime,
      end_time: state.endTime,
      level: state.level,
      is_regex: state.isRegex,
      case_sensitive: state.caseSensitive,
      whole_word: state.wholeWord,
      compact_mode: state.compactMode,
      context_lines: state.contextLines,
      file_sort: state.fileSort,
      focused_file_path: filePath,
      _keepFocus: true,
      _skipSyncInputs: true,
    });
  },

  clearSearchFileFocus() {
    if (!this.searchState) return;
    const state = this.searchState;
    state.focusedFilePath = "";
    const view = document.getElementById("search-results-region") || document.getElementById("viewer-search-view");
    if (view) view.scrollTop = 0;
    this.doSearch(1, false, {
      archive_id: state.archiveID,
      keyword: state.keyword,
      terms: state.terms,
      operator: state.operator,
      file_path: state.filePath,
      file_paths: [],
      exact_file_paths: false,
      start_time: state.startTime,
      end_time: state.endTime,
      level: state.level,
      is_regex: state.isRegex,
      case_sensitive: state.caseSensitive,
      whole_word: state.wholeWord,
      compact_mode: state.compactMode,
      context_lines: state.contextLines,
      file_sort: state.fileSort,
      _keepFocus: false,
      _skipSyncInputs: true,
    });
  },

  setAllSearchGroupsCollapsed(collapsed) {
    const container = document.getElementById("search-hits-container");
    if (!container || typeof container.querySelectorAll !== "function") return;
    container.querySelectorAll(".search-file-group").forEach(g => {
      if (collapsed) {
        g.classList?.add?.("collapsed");
      } else {
        g.classList?.remove?.("collapsed");
      }
    });
  },

  onSearchFileSortChange(sortMode) {
    if (!this.searchState || !this.searchState.archiveID) return;
    const state = this.searchState;
    const mode = sortMode || "severity";
    state.fileSort = mode;
    if (state.focusedFilePath) {
      this.focusSearchFile(state.focusedFilePath);
      return;
    }
    this.doSearch(1, false, {
      archive_id: state.archiveID,
      keyword: state.keyword,
      terms: state.terms,
      operator: state.operator,
      file_path: state.filePath,
      file_paths: state.filePaths,
      exact_file_paths: state.exactFilePaths,
      start_time: state.startTime,
      end_time: state.endTime,
      level: state.level,
      is_regex: state.isRegex,
      case_sensitive: state.caseSensitive,
      whole_word: state.wholeWord,
      compact_mode: state.compactMode,
      context_lines: state.contextLines,
      file_sort: mode,
      _keepFocus: false,
      _skipSyncInputs: true,
    });
  },

  renderSearchFileGroups(fileGroups, keyword, isRegex = false, caseSensitive = false, wholeWord = false, append = false) {
    const container = document.getElementById("search-hits-container");
    if (!container) return;

    if (!append) {
      container.innerHTML = "";
      if (this.searchState && this.searchState.fileGroupsMap) {
        this.searchState.fileGroupsMap.clear();
      }
    }

    if (!fileGroups || fileGroups.length === 0) {
      if (!append) {
        this._renderEmptySearchHitsState(container);
      }
      return;
    }

    const highlightReg = this._buildSearchHighlightReg(keyword, isRegex, caseSensitive, wholeWord);
    const defaultArchID = (this.searchState && this.searchState.archiveID) || this.currentViewingArchiveID || document.getElementById("search-archive-select")?.value || "";
    const frag = document.createDocumentFragment();

    fileGroups.forEach(group => {
      const fp = group.file_path || "(未知文件)";
      const groupHits = Array.isArray(group.hits) ? group.hits : [];
      const totalHits = Number(group.total_hits || groupHits.length);
      const loadedCount = groupHits.length;
      const truncated = !!group.truncated;
      const searchArchID = (groupHits[0] && groupHits[0].archive_id) || defaultArchID;

      const maxInitial = this.SEARCH_SINGLE_FILE_MAX_DOM_ROWS || 200;
      const initialRendered = groupHits.slice(0, maxInitial);
      const defaultRowHeight = (this.searchState && this.searchState.contextLines > 0)
        ? (36 + this.searchState.contextLines * 36)
        : 28;
      const initialBottomSpacer = Math.max(0, groupHits.length - initialRendered.length) * defaultRowHeight;

      if (this.searchState && this.searchState.fileGroupsMap) {
        this.searchState.fileGroupsMap.set(fp, {
          totalHits,
          loadedCount,
          truncated,
          loading: false,
          autoLoadPaused: false,
          archID: searchArchID,
          hits: groupHits.slice(),
          renderedStartIdx: 0,
          renderedEndIdx: initialRendered.length,
          rowHeights: [],
          avgRowHeight: defaultRowHeight,
          topSpacerHeight: 0,
          bottomSpacerHeight: initialBottomSpacer,
        });
      }

      const rowsHtml = initialRendered.map(h => this._renderSingleHitRowHtml(h, highlightReg, defaultArchID, keyword)).join("");
      const footerHtml = this._buildSearchGroupFooterHtml(fp, loadedCount, totalHits, truncated, searchArchID, false);
      const lvlBadge = group.max_level
        ? `<span class="search-file-level-badge ${this._levelBadgeClass(group.max_level)}">${this.escape(group.max_level)}</span>`
        : "";
      const countLabel = loadedCount < totalHits
        ? `已展示 ${loadedCount.toLocaleString()} / ${totalHits.toLocaleString()}${truncated ? "+" : ""} 条`
        : `${totalHits.toLocaleString()}${truncated ? "+" : ""} 条`;
      const focusBtn = (this.searchState && !this.searchState.focusedFilePath && this.searchState.totalFiles > 1)
        ? `<button type="button" class="btn btn-secondary btn-xs" title="仅查看此文件的全部匹配" data-path="${this.escape(fp)}" onclick="event.stopPropagation(); app.focusSearchFile(this.dataset.path)">🎯 只看此文件</button>`
        : "";
      const dlBtn = searchArchID
        ? `<button type="button" class="btn btn-secondary btn-xs" title="下载此日志文件" data-arch="${this.escape(searchArchID)}" data-path="${this.escape(fp)}" onclick="event.stopPropagation(); app.downloadFile(this.dataset.arch, this.dataset.path)">📥 下载</button>`
        : "";

      const groupDiv = document.createElement("div");
      groupDiv.className = "search-file-group";
      groupDiv.setAttribute?.("data-file-path", fp);
      groupDiv.innerHTML = `
        <div class="search-file-group-header" onclick="this.parentElement.classList.toggle('collapsed')">
          <div class="search-file-group-title">
            <span class="search-file-group-chevron">▾</span>
            <span>📄</span>
            <span class="search-file-group-path" title="${this.escape(fp)}">${this.escape(fp)}</span>
            ${lvlBadge}
            <span class="search-file-group-count" data-count="${loadedCount}" data-total="${totalHits}">${countLabel}</span>
          </div>
          <div class="search-file-group-actions">${focusBtn}${dlBtn}</div>
        </div>
        <div class="search-file-group-body">
          <div class="search-rows-spacer search-rows-top-spacer" style="height: 0px;"></div>
          <div class="search-file-group-rows">${rowsHtml}</div>
          <div class="search-rows-spacer search-rows-bottom-spacer" style="height: ${initialBottomSpacer}px;"></div>
          ${footerHtml}
        </div>
      `;
      frag.appendChild(groupDiv);
    });

    container.appendChild(frag);
  },

  _measureRenderedRowHeights(rowsEl, entry) {
    if (!rowsEl || !rowsEl.children || !entry) return;
    if (!Array.isArray(entry.rowHeights)) entry.rowHeights = [];
    const startIdx = typeof entry.renderedStartIdx === "number" ? entry.renderedStartIdx : 0;
    const endIdx = typeof entry.renderedEndIdx === "number" ? entry.renderedEndIdx : (entry.loadedCount || 0);
    const count = Math.min(rowsEl.children.length, Math.max(0, endIdx - startIdx));
    if (count <= 0) return;

    let measuredSum = 0;
    let measuredCount = 0;
    for (let i = 0; i < count; i++) {
      const child = rowsEl.children[i];
      if (!child) continue;
      let h = 0;
      const rect = typeof child.getBoundingClientRect === "function" ? child.getBoundingClientRect() : null;
      if (i + 1 < count && rect && typeof rowsEl.children[i + 1]?.getBoundingClientRect === "function") {
        const nextRect = rowsEl.children[i + 1].getBoundingClientRect();
        if (nextRect && typeof nextRect.top === "number" && typeof rect.top === "number") {
          const stride = nextRect.top - rect.top;
          if (stride > 0 && isFinite(stride)) h = stride;
        }
      }
      if (h <= 0 && rect && rect.height > 0 && isFinite(rect.height)) {
        h = rect.height;
      }
      if (h <= 0 && child.offsetHeight > 0) {
        h = child.offsetHeight;
      }
      if (h > 0) {
        entry.rowHeights[startIdx + i] = h;
        measuredSum += h;
        measuredCount += 1;
      }
    }
    if (measuredCount > 0) {
      entry.avgRowHeight = Math.max(16, Math.round(measuredSum / measuredCount));
    }
  },

  _sumRowHeights(entry, fromIdx, toIdx) {
    const start = Math.max(0, fromIdx || 0);
    const end = Math.max(start, toIdx || 0);
    if (start >= end) return 0;
    const avg = (entry && entry.avgRowHeight > 0) ? entry.avgRowHeight : 28;
    const heights = (entry && Array.isArray(entry.rowHeights)) ? entry.rowHeights : [];
    let sum = 0;
    for (let i = start; i < end; i++) {
      sum += (heights[i] > 0 ? heights[i] : avg);
    }
    return Math.round(sum);
  },

  _findRowIndexByOffset(entry, targetPx) {
    const total = (entry && Array.isArray(entry.hits)) ? entry.hits.length : 0;
    if (total <= 0 || !targetPx || targetPx <= 0) return 0;
    const avg = (entry && entry.avgRowHeight > 0) ? entry.avgRowHeight : 28;
    const heights = (entry && Array.isArray(entry.rowHeights)) ? entry.rowHeights : [];
    let acc = 0;
    for (let i = 0; i < total; i++) {
      const h = heights[i] > 0 ? heights[i] : avg;
      if (acc + h > targetPx) return i;
      acc += h;
    }
    return Math.max(0, total - 1);
  },

  _updateSearchGroupFooterEl(groupEl, html) {
    if (!groupEl) return;
    const bodyEl = groupEl.querySelector?.(".search-file-group-body");
    if (!bodyEl) return;
    const existingFooter = bodyEl.querySelector?.(".search-file-group-footer");
    if (existingFooter) {
      if (html) {
        existingFooter.outerHTML = html;
      } else {
        existingFooter.remove?.();
      }
    } else if (html) {
      bodyEl.insertAdjacentHTML?.("beforeend", html);
    }
  },

  _updateSingleFileGroupDomMeta(filePath, entry, groupEl, isLoading = false) {
    if (!entry) return;
    const resolvedGroupEl = groupEl || this._findSearchFileGroupEl(filePath);
    if (resolvedGroupEl) {
      const countEl = resolvedGroupEl.querySelector?.(".search-file-group-count");
      if (countEl) {
        countEl.setAttribute?.("data-count", String(entry.loadedCount));
        countEl.innerText = entry.loadedCount < entry.totalHits
          ? `已展示 ${entry.loadedCount.toLocaleString()} / ${entry.totalHits.toLocaleString()}${entry.truncated ? "+" : ""} 条`
          : `${entry.totalHits.toLocaleString()}${entry.truncated ? "+" : ""} 条`;
      }
      this._updateSearchGroupFooterEl(
        resolvedGroupEl,
        this._buildSearchGroupFooterHtml(filePath, entry.loadedCount, entry.totalHits, entry.truncated, entry.archID, isLoading)
      );
    }
    if (filePath === this._getAutoScrollSingleFilePath()) {
      this._syncSearchHasMoreState();
      this._updateSingleFileHeaderTitle(filePath);
      this.updateSearchSentinel();
      this._renderSingleFilePagination(entry);
      this.updateSearchFloatingNav();
    }
  },

  _renderSingleFileWindowSlice(filePath, entry, groupEl, targetStart, targetEnd) {
    if (!entry || !Array.isArray(entry.hits) || !groupEl) return;
    const state = this.searchState || {};
    const total = entry.hits.length;
    const maxDom = this.SEARCH_SINGLE_FILE_MAX_DOM_ROWS || 200;
    let start = Math.max(0, Math.min(targetStart, total));
    let end = Math.max(start, Math.min(targetEnd, total));
    if (end - start > maxDom) {
      end = start + maxDom;
    }

    const rowsEl = groupEl.querySelector?.(".search-file-group-rows");
    const topSpacer = groupEl.querySelector?.(".search-rows-top-spacer");
    const bottomSpacer = groupEl.querySelector?.(".search-rows-bottom-spacer");
    const highlightReg = this._buildSearchHighlightReg(state.keyword, state.isRegex, state.caseSensitive, state.wholeWord);
    const sliceHits = entry.hits.slice(start, end);
    const rowsHtml = sliceHits.map(h => this._renderSingleHitRowHtml(h, highlightReg, state.archiveID, state.keyword)).join("");

    if (rowsEl) {
      rowsEl.innerHTML = rowsHtml;
    }
    entry.renderedStartIdx = start;
    entry.renderedEndIdx = end;
    this._measureRenderedRowHeights(rowsEl, entry);
    entry.topSpacerHeight = this._sumRowHeights(entry, 0, entry.renderedStartIdx);
    entry.bottomSpacerHeight = this._sumRowHeights(entry, entry.renderedEndIdx, total);
    if (topSpacer && topSpacer.style) topSpacer.style.height = `${entry.topSpacerHeight}px`;
    if (bottomSpacer && bottomSpacer.style) bottomSpacer.style.height = `${entry.bottomSpacerHeight}px`;

    this._updateSingleFileGroupDomMeta(filePath, entry, groupEl, !!entry.loading);
  },

  _pruneTopRowsIfNeeded(entry, rowsEl, topSpacer, view) {
    const maxDom = this.SEARCH_SINGLE_FILE_MAX_DOM_ROWS || 200;
    if (!entry || !rowsEl || !rowsEl.children || typeof rowsEl.removeChild !== "function") return;
    const renderedCount = (entry.renderedEndIdx || 0) - (entry.renderedStartIdx || 0);
    if (renderedCount <= maxDom) return;

    this._measureRenderedRowHeights(rowsEl, entry);
    const pruneCount = Math.min(renderedCount - maxDom, rowsEl.children.length);
    if (pruneCount <= 0) return;

    const anchorNode = rowsEl.children[pruneCount] || null;
    const anchorTopBefore = anchorNode?.getBoundingClientRect?.().top;

    for (let i = 0; i < pruneCount; i++) {
      const first = rowsEl.firstElementChild || rowsEl.firstChild || rowsEl.children[0];
      if (!first) break;
      rowsEl.removeChild(first);
    }

    entry.renderedStartIdx = (entry.renderedStartIdx || 0) + pruneCount;
    entry.topSpacerHeight = this._sumRowHeights(entry, 0, entry.renderedStartIdx);
    if (topSpacer && topSpacer.style) topSpacer.style.height = `${entry.topSpacerHeight}px`;

    const anchorTopAfter = anchorNode?.getBoundingClientRect?.().top;
    if (view && typeof anchorTopBefore === "number" && typeof anchorTopAfter === "number" && isFinite(anchorTopBefore) && isFinite(anchorTopAfter)) {
      const delta = anchorTopAfter - anchorTopBefore;
      if (Math.abs(delta) >= 1) {
        view.scrollTop = Math.max(0, (view.scrollTop || 0) + delta);
      }
    }
  },

  _pruneBottomRowsIfNeeded(entry, rowsEl, bottomSpacer) {
    const maxDom = this.SEARCH_SINGLE_FILE_MAX_DOM_ROWS || 200;
    if (!entry || !rowsEl || !rowsEl.children || typeof rowsEl.removeChild !== "function") return;
    const renderedCount = (entry.renderedEndIdx || 0) - (entry.renderedStartIdx || 0);
    if (renderedCount <= maxDom) return;

    this._measureRenderedRowHeights(rowsEl, entry);
    const pruneCount = Math.min(renderedCount - maxDom, rowsEl.children.length);
    if (pruneCount <= 0) return;

    for (let i = 0; i < pruneCount; i++) {
      const last = rowsEl.lastElementChild || rowsEl.lastChild || rowsEl.children[rowsEl.children.length - 1];
      if (!last) break;
      rowsEl.removeChild(last);
    }

    entry.renderedEndIdx = Math.max(entry.renderedStartIdx || 0, (entry.renderedEndIdx || 0) - pruneCount);
    const total = Array.isArray(entry.hits) ? entry.hits.length : (entry.loadedCount || 0);
    entry.bottomSpacerHeight = this._sumRowHeights(entry, entry.renderedEndIdx, total);
    if (bottomSpacer && bottomSpacer.style) bottomSpacer.style.height = `${entry.bottomSpacerHeight}px`;
  },

  _slideSingleFileWindowDown(filePath, entry, groupEl, view) {
    if (!entry || !Array.isArray(entry.hits) || !groupEl) return false;
    const total = entry.hits.length;
    if (entry.renderedEndIdx >= total) return false;
    const step = Math.min(this.SEARCH_SINGLE_FILE_WINDOW_STEP || 50, total - entry.renderedEndIdx);
    if (step <= 0) return false;

    const state = this.searchState || {};
    const rowsEl = groupEl.querySelector?.(".search-file-group-rows");
    const topSpacer = groupEl.querySelector?.(".search-rows-top-spacer");
    const bottomSpacer = groupEl.querySelector?.(".search-rows-bottom-spacer");
    const highlightReg = this._buildSearchHighlightReg(state.keyword, state.isRegex, state.caseSensitive, state.wholeWord);
    const sliceHits = entry.hits.slice(entry.renderedEndIdx, entry.renderedEndIdx + step);
    const rowsHtml = sliceHits.map(h => this._renderSingleHitRowHtml(h, highlightReg, state.archiveID, state.keyword)).join("");

    if (rowsEl && rowsHtml) {
      rowsEl.insertAdjacentHTML?.("beforeend", rowsHtml);
    }
    entry.renderedEndIdx += step;
    this._pruneTopRowsIfNeeded(entry, rowsEl, topSpacer, view);
    entry.bottomSpacerHeight = this._sumRowHeights(entry, entry.renderedEndIdx, total);
    if (bottomSpacer && bottomSpacer.style) bottomSpacer.style.height = `${entry.bottomSpacerHeight}px`;
    this._updateSingleFileGroupDomMeta(filePath, entry, groupEl, !!entry.loading);
    return true;
  },

  _slideSingleFileWindowUp(filePath, entry, groupEl, view) {
    if (!entry || !Array.isArray(entry.hits) || !groupEl) return false;
    if ((entry.renderedStartIdx || 0) <= 0) return false;
    const step = Math.min(this.SEARCH_SINGLE_FILE_WINDOW_STEP || 50, entry.renderedStartIdx);
    if (step <= 0) return false;

    const state = this.searchState || {};
    const rowsEl = groupEl.querySelector?.(".search-file-group-rows");
    const topSpacer = groupEl.querySelector?.(".search-rows-top-spacer");
    const bottomSpacer = groupEl.querySelector?.(".search-rows-bottom-spacer");
    const highlightReg = this._buildSearchHighlightReg(state.keyword, state.isRegex, state.caseSensitive, state.wholeWord);
    const prevStart = entry.renderedStartIdx - step;
    const sliceHits = entry.hits.slice(prevStart, entry.renderedStartIdx);
    const rowsHtml = sliceHits.map(h => this._renderSingleHitRowHtml(h, highlightReg, state.archiveID, state.keyword)).join("");

    const anchorNode = rowsEl ? (rowsEl.firstElementChild || rowsEl.firstChild || (rowsEl.children && rowsEl.children[0]) || null) : null;
    const anchorTopBefore = anchorNode?.getBoundingClientRect?.().top;

    if (rowsEl && rowsHtml) {
      rowsEl.insertAdjacentHTML?.("afterbegin", rowsHtml);
    }
    entry.renderedStartIdx = prevStart;
    this._measureRenderedRowHeights(rowsEl, entry);
    entry.topSpacerHeight = this._sumRowHeights(entry, 0, entry.renderedStartIdx);
    if (topSpacer && topSpacer.style) topSpacer.style.height = `${entry.topSpacerHeight}px`;

    const anchorTopAfter = anchorNode?.getBoundingClientRect?.().top;
    if (view && typeof anchorTopBefore === "number" && typeof anchorTopAfter === "number" && isFinite(anchorTopBefore) && isFinite(anchorTopAfter)) {
      const delta = anchorTopAfter - anchorTopBefore;
      if (Math.abs(delta) >= 1) {
        view.scrollTop = Math.max(0, (view.scrollTop || 0) + delta);
      }
    }

    this._pruneBottomRowsIfNeeded(entry, rowsEl, bottomSpacer);
    this._updateSingleFileGroupDomMeta(filePath, entry, groupEl, !!entry.loading);
    return true;
  },

  _syncSingleFileDomWindow(filePath, view, groupEl = null) {
    if (!view || !this.searchState?.fileGroupsMap) return;
    const entry = this.searchState.fileGroupsMap.get(filePath);
    if (!entry || !Array.isArray(entry.hits) || entry.hits.length === 0) return;
    const resolvedGroupEl = groupEl || this._findSearchFileGroupEl(filePath);
    if (!resolvedGroupEl || resolvedGroupEl.classList?.contains?.("collapsed")) return;

    const rowsEl = resolvedGroupEl.querySelector?.(".search-file-group-rows");
    const topSpacer = resolvedGroupEl.querySelector?.(".search-rows-top-spacer");
    if (!rowsEl) return;

    const total = entry.hits.length;
    const maxDom = this.SEARCH_SINGLE_FILE_MAX_DOM_ROWS || 200;
    const bufferPx = this.SEARCH_WINDOW_BUFFER_PX || 350;

    let rowsOriginTop = 0;
    const originEl = topSpacer || rowsEl;
    if (typeof view.getBoundingClientRect === "function" && typeof originEl.getBoundingClientRect === "function") {
      const vRect = view.getBoundingClientRect();
      const oRect = originEl.getBoundingClientRect();
      if (vRect && oRect && typeof vRect.top === "number" && typeof oRect.top === "number") {
        rowsOriginTop = (view.scrollTop || 0) + (oRect.top - vRect.top);
      }
    }

    const relViewTop = (view.scrollTop || 0) - rowsOriginTop;
    const relViewBottom = relViewTop + (view.clientHeight || 0);
    const renderedDomHeight =
      (typeof rowsEl.getBoundingClientRect === "function" && rowsEl.getBoundingClientRect()?.height) ||
      rowsEl.offsetHeight ||
      this._sumRowHeights(entry, entry.renderedStartIdx, entry.renderedEndIdx);
    const renderedTopPx = entry.topSpacerHeight || 0;
    const renderedBottomPx = renderedTopPx + renderedDomHeight;

    // 拖动滚动条大幅跳跃进占位垫片区：直接按偏移重绘目标窗口
    if (
      (entry.renderedStartIdx > 0 && relViewTop < renderedTopPx - 600) ||
      (entry.renderedEndIdx < total && relViewBottom > renderedBottomPx + 600)
    ) {
      const anchorIdx = this._findRowIndexByOffset(entry, Math.max(0, relViewTop));
      let targetStart = Math.max(0, anchorIdx - Math.floor(maxDom / 4));
      let targetEnd = Math.min(total, targetStart + maxDom);
      if (targetEnd - targetStart < maxDom && targetStart > 0) {
        targetStart = Math.max(0, targetEnd - maxDom);
      }
      this._renderSingleFileWindowSlice(filePath, entry, resolvedGroupEl, targetStart, targetEnd);
      return;
    }

    if (entry.renderedStartIdx > 0 && relViewTop < renderedTopPx + bufferPx) {
      this._slideSingleFileWindowUp(filePath, entry, resolvedGroupEl, view);
    } else if (entry.renderedEndIdx < total && relViewBottom > renderedBottomPx - bufferPx) {
      this._slideSingleFileWindowDown(filePath, entry, resolvedGroupEl, view);
    }
  },

  async loadMoreInSearchFile(filePath) {
    if (!filePath || !this.searchState || !this.searchState.fileGroupsMap) return;
    const entry = this.searchState.fileGroupsMap.get(filePath);
    if (!entry || entry.loading) return;

    const epoch = this._searchEpoch || 0;
    entry.loading = true;
    entry.autoLoadPaused = false;
    this._updateSingleFileGroupDomMeta(filePath, entry, null, true);

    const state = this.searchState;
    const batchSize = this.SEARCH_SINGLE_FILE_BATCH_SIZE || 50;
    const ctrl = (typeof AbortController === "function") ? new AbortController() : null;
    this._searchLoadMoreController = ctrl;
    let timedOut = false;
    const timeoutId = ctrl ? setTimeout(() => {
      timedOut = true;
      ctrl.abort();
    }, 25000) : null;

    try {
      const payload = {
        archive_id: state.archiveID,
        keyword: state.keyword || "",
        terms: (state.terms && state.terms.length > 0) ? state.terms : undefined,
        operator: (state.terms && state.terms.length > 0) ? state.operator : undefined,
        level: state.level || "ALL",
        file_path: "",
        file_paths: [filePath],
        exact_file_paths: true,
        start_time: state.startTime || undefined,
        end_time: state.endTime || undefined,
        is_regex: !!state.isRegex,
        case_sensitive: !!state.caseSensitive,
        whole_word: !!state.wholeWord,
        context_lines: state.contextLines || 0,
        page: 1,
        page_size: batchSize,
        offset: entry.loadedCount,
        group_by_file: false,
      };
      const res = ctrl
        ? await this.api("/api/search", "POST", payload, { signal: ctrl.signal })
        : await this.api("/api/search", "POST", payload);
      if ((this._searchEpoch || 0) !== epoch) return;
      if (!res.ok) {
        throw new Error(await res.text());
      }
      const data = await res.json();
      if ((this._searchEpoch || 0) !== epoch) return;
      const hits = data.hits || [];
      const prevLoadedCount = entry.loadedCount;
      if (!Array.isArray(entry.hits)) entry.hits = [];
      if (typeof entry.renderedStartIdx !== "number") entry.renderedStartIdx = 0;
      if (typeof entry.renderedEndIdx !== "number") entry.renderedEndIdx = prevLoadedCount;
      const wasAtTail = entry.renderedEndIdx === prevLoadedCount;

      entry.hits.push(...hits);
      entry.loadedCount += hits.length;
      if (typeof data.total_hits === "number") {
        if (!data.truncated) {
          entry.truncated = false;
          entry.totalHits = data.total_hits >= entry.loadedCount ? data.total_hits : entry.loadedCount;
        } else {
          entry.truncated = true;
          if (data.total_hits > entry.totalHits) {
            entry.totalHits = data.total_hits;
          }
        }
      }
      if (hits.length === 0) {
        entry.totalHits = entry.loadedCount;
        entry.truncated = false;
      }

      const groupEl = this._findSearchFileGroupEl(filePath);
      if (groupEl) {
        const rowsEl = groupEl.querySelector?.(".search-file-group-rows") || groupEl.querySelector?.(".search-file-group-body");
        const topSpacer = groupEl.querySelector?.(".search-rows-top-spacer");
        const bottomSpacer = groupEl.querySelector?.(".search-rows-bottom-spacer");
        const view = document.getElementById("search-results-region") || document.getElementById("viewer-search-view");
        if (wasAtTail) {
          const highlightReg = this._buildSearchHighlightReg(state.keyword, state.isRegex, state.caseSensitive, state.wholeWord);
          const rowsHtml = hits.map(h => this._renderSingleHitRowHtml(h, highlightReg, state.archiveID, state.keyword)).join("");
          if (rowsEl && rowsHtml) {
            rowsEl.insertAdjacentHTML?.("beforeend", rowsHtml);
          }
          entry.renderedEndIdx = entry.hits.length;
          this._pruneTopRowsIfNeeded(entry, rowsEl, topSpacer, view);
          entry.bottomSpacerHeight = 0;
          if (bottomSpacer && bottomSpacer.style) bottomSpacer.style.height = "0px";
        } else {
          entry.bottomSpacerHeight = this._sumRowHeights(entry, entry.renderedEndIdx, entry.hits.length);
          if (bottomSpacer && bottomSpacer.style) bottomSpacer.style.height = `${entry.bottomSpacerHeight}px`;
        }
      }

      entry.loading = false;
      this._updateSingleFileGroupDomMeta(filePath, entry, groupEl, false);
    } catch (e) {
      if ((this._searchEpoch || 0) !== epoch) return;
      entry.autoLoadPaused = true;
      entry.loading = false;
      if (typeof this.toastError === "function") {
        const errMsg = timedOut
          ? "加载文件更多匹配超时，请点击重试或使用「只看此文件」"
          : `加载文件更多匹配失败: ${(e && e.message) ? e.message : String(e)}`;
        this.toastError(errMsg);
      }
      this._updateSingleFileGroupDomMeta(filePath, entry, null, false);
    } finally {
      if (timeoutId !== null) clearTimeout(timeoutId);
      if (this._searchLoadMoreController === ctrl) {
        this._searchLoadMoreController = null;
      }
      entry.loading = false;
    }
  },

  renderSearchHits(hits, keyword, isRegex = false, caseSensitive = false, wholeWord = false, append = false) {
    const container = document.getElementById("search-hits-container");
    if (!container) return;

    if (!append) {
      container.innerHTML = "";
    }

    if (!hits || hits.length === 0) {
      if (!append) {
        this._renderEmptySearchHitsState(container);
      }
      return;
    }

    const highlightReg = this._buildSearchHighlightReg(keyword, isRegex, caseSensitive, wholeWord);
    const defaultArchID = (this.searchState && this.searchState.archiveID) || this.currentViewingArchiveID || document.getElementById("search-archive-select")?.value || "";
    const existingGroups = new Map();
    if (append && typeof container.querySelectorAll === "function") {
      container.querySelectorAll(".search-file-group").forEach(g => {
        const fp = g.getAttribute?.("data-file-path");
        if (fp) existingGroups.set(fp, g);
      });
    }

    const groupedHits = new Map();
    hits.forEach(h => {
      const fp = h.file_path || "(未知文件)";
      if (!groupedHits.has(fp)) groupedHits.set(fp, []);
      groupedHits.get(fp).push(h);
    });

    const frag = document.createDocumentFragment();
    groupedHits.forEach((fileHits, filePath) => {
      const rowsHtml = fileHits.map(h => this._renderSingleHitRowHtml(h, highlightReg, defaultArchID, keyword)).join("");
      const existingGroup = existingGroups.get(filePath);
      if (existingGroup) {
        const bodyEl = existingGroup.querySelector?.(".search-file-group-body");
        if (bodyEl) {
          bodyEl.insertAdjacentHTML("beforeend", rowsHtml);
        }
        const countEl = existingGroup.querySelector?.(".search-file-group-count");
        if (countEl) {
          const prevCount = parseInt(countEl.getAttribute?.("data-count") || "0", 10) || 0;
          const nextCount = prevCount + fileHits.length;
          countEl.setAttribute?.("data-count", String(nextCount));
          countEl.innerText = `${nextCount} 条`;
        }
        return;
      }

      const groupDiv = document.createElement("div");
      groupDiv.className = "search-file-group";
      groupDiv.setAttribute?.("data-file-path", filePath);
      const groupArchID = fileHits[0]?.archive_id || defaultArchID;

      groupDiv.innerHTML = `
        <div class="search-file-group-header" onclick="this.parentElement.classList.toggle('collapsed')">
          <div class="search-file-group-title">
            <span class="search-file-group-chevron">▾</span>
            <span>📄</span>
            <span class="search-file-group-path" title="${this.escape(filePath)}">${this.escape(filePath)}</span>
            <span class="search-file-group-count" data-count="${fileHits.length}">${fileHits.length} 条</span>
          </div>
          ${groupArchID ? `<button type="button" class="btn btn-secondary btn-xs" title="下载此日志文件" data-arch="${this.escape(groupArchID)}" data-path="${this.escape(filePath)}" onclick="event.stopPropagation(); app.downloadFile(this.dataset.arch, this.dataset.path)">📥 下载日志</button>` : ""}
        </div>
        <div class="search-file-group-body">${rowsHtml}</div>
      `;
      frag.appendChild(groupDiv);
    });
    container.appendChild(frag);
  },

  renderSearchPagination(totalItems, currentPage, pageSize = 50, isGrouped = false) {
    const container = document.getElementById("search-pagination");
    if (!container) return;
    const totalPages = Math.ceil(totalItems / pageSize);
    if (totalPages <= 1) {
      container.innerHTML = "";
      return;
    }

    const summaryText = isGrouped
      ? `(已呈现 ${this.searchState ? this.searchState.loadedFilesCount.toLocaleString() : 0} / ${totalItems.toLocaleString()} 个命中文件)`
      : `(已呈现 ${this.searchState ? this.searchState.renderedCount.toLocaleString() : 0} / ${totalItems.toLocaleString()} 条)`;
    const nextBtnLabel = isGrouped
      ? `加载下一批文件 (第 ${currentPage + 1} 页) ▶`
      : `加载下一批 (第 ${currentPage + 1} 页) ▶`;

    container.innerHTML = `
      <div style="display: flex; align-items: center; justify-content: space-between; width: 100%; gap: 12px; font-size: 12px; color: var(--text-dim); padding-top: 8px; border-top: 1px solid rgba(255, 255, 255, 0.06);">
        <div style="display: flex; align-items: center; gap: 8px;">
          <span>当前已加载至第 <b>${currentPage}</b> / ${totalPages} 页</span>
          <span style="color: var(--text-muted); font-size: 11px;">${summaryText}</span>
        </div>
        <div style="display: flex; align-items: center; gap: 8px;">
          <button class="btn btn-secondary btn-xs" onclick="(document.getElementById('search-results-region') || document.getElementById('viewer-search-view'))?.scrollTo({top: 0, behavior: 'smooth'})" title="平滑滚动回到顶部">⬆ 回到顶部</button>
          ${currentPage < totalPages ? `
            <button class="btn btn-primary btn-xs" onclick="app.loadNextSearchPage()">${nextBtnLabel}</button>
          ` : `
            <span class="badge badge-success" style="font-size: 11px;">已加载到底</span>
          `}
        </div>
      </div>
    `;
  },

  });
})();
