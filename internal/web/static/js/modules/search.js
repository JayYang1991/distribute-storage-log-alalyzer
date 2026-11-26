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
        const tagText = a.tags && a.tags.length > 0 ? ` [${a.tags.join(", ")}]` : "";
        sel.innerHTML += `<option value="${a.id}">${this.escape(a.filename)}${this.escape(tagText)} (${(a.size / (1024 * 1024)).toFixed(1)} MB)</option>`;
      }
    });
  },

  // 检索全局状态（支撑无限滚动流式加载与触底自动翻页）
  searchState: {
    archiveID: "",
    keyword: "",
    level: "ALL",
    filePath: "",
    isRegex: false,
    caseSensitive: false,
    wholeWord: false,
    contextLines: 2,
    currentPage: 1,
    pageSize: 50,
    totalHits: 0,
    renderedCount: 0,
    isLoadingMore: false,
    hasMore: false,
  },
  _searchScrollTicking: false,

  _resolveContextLines(raw, fallback = 2) {
    if (raw === undefined || raw === null || raw === "") {
      return fallback;
    }
    const parsed = parseInt(raw, 10);
    return Number.isFinite(parsed) && parsed >= 0 ? parsed : fallback;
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
    let contextLines = 2;

    if (append) {
      // 触底流式翻页：严格沿用已提交的当前查询上下文
      archiveID = this.searchState.archiveID || (this.currentViewingArchiveID) || (sel ? sel.value : "");
      keyword = this.searchState.keyword || "";
      terms = Array.isArray(this.searchState.terms) ? this.searchState.terms : [];
      operator = this.searchState.operator || "OR";
      filePath = this.searchState.filePath || "";
      filePaths = Array.isArray(this.searchState.filePaths) ? this.searchState.filePaths : [];
      startTime = this.searchState.startTime || "";
      endTime = this.searchState.endTime || "";
      level = this.searchState.level || "ALL";
      isRegex = !!this.searchState.isRegex;
      caseSensitive = !!this.searchState.caseSensitive;
      wholeWord = !!this.searchState.wholeWord;
      contextLines = this._resolveContextLines(this.searchState.contextLines, 2);
    } else if (overrides) {
      // Agent 或程序化调起：优先使用 overrides，允许空值彻底清空
      archiveID = overrides.archive_id || (this.currentViewingArchiveID) || (sel ? sel.value : "");
      terms = Array.isArray(overrides.terms) ? overrides.terms : [];
      operator = overrides.operator || "OR";
      filePaths = Array.isArray(overrides.file_paths) ? overrides.file_paths : [];
      startTime = overrides.start_time || "";
      endTime = overrides.end_time || "";
      keyword = (overrides.keyword !== undefined) ? overrides.keyword : "";
      level = (overrides.level !== undefined) ? overrides.level : "ALL";
      filePath = (overrides.file_path !== undefined) ? overrides.file_path : "";
      isRegex = (overrides.is_regex !== undefined) ? !!overrides.is_regex : false;
      caseSensitive = (overrides.case_sensitive !== undefined) ? !!overrides.case_sensitive : false;
      wholeWord = (overrides.whole_word !== undefined) ? !!overrides.whole_word : false;
      contextLines = this._resolveContextLines(overrides.context_lines, 2);

      // 同步回显到 UI 控件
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
        } else if (filePaths.length > 0) {
          fileElem.value = filePaths.join(", ");
        } else {
          fileElem.value = "";
        }
      }
      if (regexElem && overrides.is_regex !== undefined) regexElem.checked = isRegex;
      if (caseElem && overrides.case_sensitive !== undefined) caseElem.checked = caseSensitive;
      if (wholeElem && overrides.whole_word !== undefined) wholeElem.checked = wholeWord;
      if (ctxElem && overrides.context_lines !== undefined) ctxElem.value = contextLines;
    } else {
      // 用户手动点击检索或按回车
      const curArchiveID = (this.currentViewingArchiveID) || (sel ? sel.value : "");
      const curKw = kwElem ? kwElem.value.trim() : "";
      const curLevel = levelElem ? levelElem.value : "ALL";
      const curFilePath = fileElem ? fileElem.value.trim() : "";
      const curIsRegex = regexElem ? !!regexElem.checked : false;
      const curCaseSensitive = caseElem ? !!caseElem.checked : false;
      const curWholeWord = wholeElem ? !!wholeElem.checked : false;
      const curContextLines = this._resolveContextLines(ctxElem ? ctxElem.value : undefined, 2);

      const prevSnap = this.activeFormSnapshot;
      const isUnmodified = !!prevSnap &&
        prevSnap.archiveID === curArchiveID &&
        prevSnap.keyword === curKw &&
        prevSnap.level === curLevel &&
        prevSnap.filePath === curFilePath &&
        prevSnap.isRegex === curIsRegex &&
        prevSnap.caseSensitive === curCaseSensitive &&
        prevSnap.wholeWord === curWholeWord &&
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
      if (btn) {
        btn.disabled = true;
        btn.innerText = "检索中...";
      }
      this.searchState = {
        archiveID,
        keyword,
        terms,
        operator,
        filePath,
        filePaths,
        startTime,
        endTime,
        level,
        isRegex,
        caseSensitive,
        wholeWord,
        contextLines,
        currentPage: 1,
        pageSize: 50,
        totalHits: 0,
        renderedCount: 0,
        isLoadingMore: false,
        hasMore: false,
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
        contextLines: this._resolveContextLines(ctxElem ? ctxElem.value : undefined, 2),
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
      const payload = {
        archive_id: archiveID,
        keyword,
        terms: (terms && terms.length > 0) ? terms : undefined,
        operator: (terms && terms.length > 0) ? operator : undefined,
        level,
        file_path: filePath,
        file_paths: (filePaths && filePaths.length > 0) ? filePaths : undefined,
        start_time: startTime || undefined,
        end_time: endTime || undefined,
        is_regex: isRegex,
        case_sensitive: caseSensitive,
        whole_word: wholeWord,
        context_lines: contextLines,
        page,
        page_size: 50,
      };
      const res = await this.api("/api/search", "POST", payload);

      if (!res.ok) {
        throw new Error(await res.text());
      }

      const data = await res.json();
      if (resCard) resCard.style.display = "block";
      const costBadge = document.getElementById("search-cost-badge");
      if (costBadge) costBadge.innerText = `耗时 ${data.cost_ms} ms`;

      this.searchState.totalHits = data.total_hits || 0;
      this.searchState.currentPage = page;
      const hits = data.hits || [];
      this.searchState.renderedCount = append ? (this.searchState.renderedCount + hits.length) : hits.length;
      this.searchState.hasMore = this.searchState.renderedCount < this.searchState.totalHits;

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
        if (this.searchState.totalHits > 50) {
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
        this.renderSearchHits(hits, keyword, isRegex, caseSensitive, wholeWord, false);
      } else {
        this.renderSearchHits(hits, keyword, isRegex, caseSensitive, wholeWord, true);
      }

      this.updateSearchSentinel();
      this.renderSearchPagination(this.searchState.totalHits, page, 50);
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

  updateSearchSentinel() {
    const sentinel = document.getElementById("search-scroll-sentinel");
    if (!sentinel) return;
    if (this.searchState.totalHits === 0) {
      sentinel.style.display = "none";
      return;
    }
    sentinel.style.display = "block";
    if (this.searchState.hasMore) {
      sentinel.innerHTML = `
        <div style="display: flex; align-items: center; justify-content: center; gap: 8px; color: var(--text-dim); cursor: pointer;" onclick="app.loadNextSearchPage()">
          <span>🔽 向下滚动自动翻页，或点击直接加载下一批 (第 ${this.searchState.currentPage + 1} 页)</span>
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
    const view = document.getElementById("viewer-search-view");
    if (!view || !this.searchState) return;
    if (!this.searchState.hasMore || this.searchState.isLoadingMore) return;

    const { scrollTop, clientHeight, scrollHeight } = view;
    // 离底部小于 450px 时提前预加载下一批，实现无缝连贯滚动
    if (scrollHeight - (scrollTop + clientHeight) < 450) {
      this.loadNextSearchPage();
    }
  },

  loadNextSearchPage() {
    if (!this.searchState || !this.searchState.hasMore || this.searchState.isLoadingMore) return;
    const nextPage = this.searchState.currentPage + 1;
    this.doSearch(nextPage, true);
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

    let barsHtml = `<div style="display: flex; align-items: flex-end; width: 100%; height: 110px; gap: 3px; padding-bottom: 35px; box-sizing: border-box; position: relative;">`;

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
      start_time: startTime,
      end_time: endTime || startTime,
      level: curLevel,
      is_regex: curIsRegex,
      case_sensitive: curCaseSensitive,
      whole_word: curWholeWord,
      context_lines: curContextLines,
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
      start_time: "",
      end_time: "",
      level: curLevel,
      is_regex: curIsRegex,
      case_sensitive: curCaseSensitive,
      whole_word: curWholeWord,
      context_lines: curContextLines,
    };
    this.toastInfo("已清除时段聚焦，恢复全时段检索");
    this.doSearch(1, false, overrides);
  },

  _extractSearchHighlightTerms(keyword, isRegex = false) {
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

  renderSearchHits(hits, keyword, isRegex = false, caseSensitive = false, wholeWord = false, append = false) {
    const container = document.getElementById("search-hits-container");
    if (!container) return;

    if (!append) {
      container.innerHTML = "";
    }

    if (!hits || hits.length === 0) {
      if (!append) {
        container.innerHTML = `<p style="text-align: center; color: var(--text-dim); padding: 30px;">未匹配到符合条件的日志行</p>`;
      }
      return;
    }

    const frag = document.createDocumentFragment();
    hits.forEach(h => {
      const div = document.createElement("div");
      div.className = "search-hit-item";

      // 自动提取 TraceID
      const traceMatch = h.content.match(/(?:trace_?id|request_?id|req_?id)[=:]\s*([a-zA-Z0-9_-]+)/i);
      const traceID = traceMatch ? traceMatch[1] : "";

      let highlighted = this.escape(h.content);
      if (keyword) {
        const highlightTerms = this._extractSearchHighlightTerms(keyword, isRegex);
        let pattern = isRegex
          ? keyword
          : highlightTerms.map(t => this.escapeRegex(t)).join("|");
        if (pattern) {
          if (!isRegex && highlightTerms.length > 1) {
            pattern = `(?:${pattern})`;
          }
          if (wholeWord) {
            pattern = `\\b(?:${pattern})\\b`;
          }
          try {
            const reg = new RegExp(`(${pattern})`, caseSensitive ? "g" : "gi");
            highlighted = highlighted.replace(reg, '<span class="highlight">$1</span>');
          } catch (e) {}
        }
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
              <button class="btn btn-xs" style="background: rgba(56, 189, 248, 0.15); color: #38bdf8; border: 1px solid #38bdf8;" title="点击穿透下钻此 TraceID 调用链" data-trace="${this.escape(traceID)}" onclick="app.drillDownTrace(this.dataset.trace)">🔗 Trace: ${this.escape(traceID)}</button>
            ` : ''}
            ${searchArchID ? `
              <button class="btn btn-primary btn-xs" title="在解包查看器中定位此行并阅读上下文" onclick="app.openViewerAndJump(this.dataset.arch, this.dataset.path, parseInt(this.dataset.line, 10), this.dataset.kw)" data-arch="${this.escape(searchArchID)}" data-path="${this.escape(h.file_path)}" data-line="${h.line_number || 1}" data-kw="${this.escape(keyword || '')}">👁️ 定位查看</button>
              <button class="btn btn-secondary btn-xs" title="下载此日志文件" data-arch="${this.escape(searchArchID)}" data-path="${this.escape(h.file_path)}" onclick="app.downloadFile(this.dataset.arch, this.dataset.path)">📥 下载日志</button>
            ` : ''}
            <span class="badge ${h.level === "ERROR" || h.level === "FATAL" ? "badge-danger" : h.level === "WARN" ? "badge-warning" : "badge-muted"}">${h.level}</span>
            <span style="color: var(--text-dim); font-size: 11px; margin-left: 4px;">${h.timestamp || ""}</span>
          </div>
        </div>
        ${ctxHtml}
      `;
      frag.appendChild(div);
    });
    container.appendChild(frag);
  },

  renderSearchPagination(totalHits, currentPage, pageSize = 50) {
    const container = document.getElementById("search-pagination");
    if (!container) return;
    const totalPages = Math.ceil(totalHits / pageSize);
    if (totalPages <= 1) {
      container.innerHTML = "";
      return;
    }

    container.innerHTML = `
      <div style="display: flex; align-items: center; justify-content: space-between; width: 100%; gap: 12px; font-size: 12px; color: var(--text-dim); padding-top: 8px; border-top: 1px solid rgba(255, 255, 255, 0.06);">
        <div style="display: flex; align-items: center; gap: 8px;">
          <span>当前已加载至第 <b>${currentPage}</b> / ${totalPages} 页</span>
          <span style="color: var(--text-muted); font-size: 11px;">(已呈现 ${this.searchState ? this.searchState.renderedCount.toLocaleString() : 0} / ${totalHits.toLocaleString()} 条)</span>
        </div>
        <div style="display: flex; align-items: center; gap: 8px;">
          <button class="btn btn-secondary btn-xs" onclick="document.getElementById('viewer-search-view')?.scrollTo({top: 0, behavior: 'smooth'})" title="平滑滚动回到顶部">⬆ 回到顶部</button>
          ${currentPage < totalPages ? `
            <button class="btn btn-primary btn-xs" onclick="app.loadNextSearchPage()">加载下一批 (第 ${currentPage + 1} 页) ▶</button>
          ` : `
            <span class="badge badge-success" style="font-size: 11px;">已加载到底</span>
          `}
        </div>
      </div>
    `;
  },

  });
})();
